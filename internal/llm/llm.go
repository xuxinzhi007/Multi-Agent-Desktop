package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// Message 是对话历史里的一条。
//
// ToolCalls / ToolID 让工具调用可以留在同一条历史里，
// 而不是另建一套结构 —— 已有存档（含从 agents.json 迁来的 sessions.db）里有几千条老消息，
// 新字段带 omitempty 可平滑反序列化，不需要迁移脚本。
type Message struct {
	Role      string     `json:"role"` // system | user | assistant | tool
	Content   string     `json:"content"`
	Blocks    []Block    `json:"blocks,omitempty"`    // 图和旁边的字，按原顺序。空则这条只有 Content
	ToolCalls []ToolCall `json:"toolCalls,omitempty"` // role=assistant 时模型发起的调用
	ToolID    string     `json:"toolId,omitempty"`    // role=tool 时对应哪个调用
	Timestamp int64      `json:"timestamp,omitempty"` // Unix 秒
	Reasoning string     `json:"reasoning,omitempty"` // 思考模式的推理，不并进 content
}

// ToolCall 是模型请求的一次工具调用。
type ToolCall struct {
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

// Chunk 是流式返回的一个片段。
//
// 除正文以外，CLI 通道还会带回推理、工具开始/结束和最终结果。
// 这些字段对 HTTP provider 恒为空，不影响既有调用方。
type Chunk struct {
	Delta     string `json:"delta,omitempty"`
	Done      bool   `json:"done,omitempty"`
	Err       string `json:"error,omitempty"`
	TokensIn  int    `json:"tokensIn,omitempty"`
	TokensOut int    `json:"tokensOut,omitempty"`
	// Reasoning 是思考模式的推理增量（豆包 CLI 的 thinking block）。
	Reasoning string `json:"reasoning,omitempty"`
	// Tool / ToolPhase / ToolStatus / Content 描述 CLI 自己发起的工具调用。
	Tool       string `json:"tool,omitempty"`
	ToolPhase  string `json:"toolPhase,omitempty"` // start | end
	ToolStatus string `json:"toolStatus,omitempty"`
	Content    string `json:"content,omitempty"`
	// CallID 把同一次工具调用的 start 和 end 串起来。
	// 没有它，界面只能按工具名猜配对，会多出一堆「tool / tool」的假记录。
	CallID string `json:"callId,omitempty"`
	// Path 是这次工具调用碰到的文件（file_path / path / notebook_path）。
	// 界面据此判断「这次真的改了哪个文件」，并去取 diff。
	Path string `json:"path,omitempty"`
	// Input 是工具入参原文（截断）。详情面板用它展示「到底想做什么」。
	Input string `json:"input,omitempty"`
	// Final 是 result 事件里的最终答案。正文没流出来时用它兜底。
	Final string `json:"final,omitempty"`
}

// Client 是一个流式对话客户端。实现必须支持 ctx 取消。
type Client interface {
	Name() string
	Stream(ctx context.Context, msgs []Message) (<-chan Chunk, error)
}

// Config 描述一个 provider 的接入参数。
type Config struct {
	Provider string `json:"provider"` // qoder | openai | deepseek | claude | doubao | doubao-cli
	BaseURL  string `json:"baseUrl"`
	APIKey   string `json:"apiKey"`
	Model    string `json:"model"`
	// Thinking 是这一轮的推理强度。low / medium / high / xhigh。
	// off 关掉。空值和 on 按 medium。
	Thinking string `json:"thinking,omitempty"`
	// ContextWindow 是这次请求能用的上下文长度。0 表示按 provider 的默认窗口。
	ContextWindow int `json:"contextWindow,omitempty"`
	// MaxOutputTokens 是单轮输出上限（0 用 provider 默认）。
	// 代码编辑的工具参数可能很大，上限太低会被截断（对齐 pi：调高 + 可配）。
	MaxOutputTokens int `json:"maxOutputTokens,omitempty"`
	// SessionKey 是当轮所属会话标识（不落盘），供支持服务端会话前缀缓存的 provider 生成稳定 session_id。
	SessionKey string `json:"-"`
}

var ErrNotConfigured = errors.New("llm: provider not configured")

// ErrMissingAPIKey 表示选了需要鉴权的 provider 却没有填 Key。
// 单独一个错误值，前端可以据此给出「先填 Key」的明确提示，
// 而不是让用户对着一个卡住的请求猜。
var ErrMissingAPIKey = errors.New("llm: API Key 未填写")

// StreamTimeout 是一次对话请求的硬上限。
//
// 必须存在：外部 provider 卡住（网络黑洞、错误配置、限流挂起）时，
// http.Client 的默认行为是永不返回，worker goroutine 会永久阻塞，
// 队列里所有消息就一直停在「排队中」——用户完全没法自救。
const StreamTimeout = 120 * time.Second

// DefaultDoubaoBaseURL 是火山方舟（豆包）的 OpenAI 兼容入口。
// 它的协议是 /api/v3/chat/completions，不是 /v1，所以路径单独拼。
const DefaultDoubaoBaseURL = "https://ark.cn-beijing.volces.com/api/v3"

// reasoningLive 标出每条消息的 reasoning 会不会真的发往上游。
//
// 这是「历史思考链算不算上下文」的唯一一份规矩：发请求时按它清空
// （dropStaleReasoning），压缩算预算时也按它计数（estLive）。两处必须用
// 同一个判断，否则窗口占用率就是虚的——把根本不上行的思考链计进预算，
// 压缩会提前触发，而压缩一次就把服务端的会话前缀缓存整段打掉，那一轮
// 按 miss 全额计费。占位是假的大，钱是真花的。
//
// 只留最后一条 assistant：
//
// 一次 run 里用户只说一句，后面是几十次「助手→工具」的循环。按「上一条
// user 之后全留」的口径，这几十轮的思考都会被当成「还在这一轮」而每轮
// 重发一遍，实测能占到整个窗口的三成。它们对应的文件早就读完了、命令
// 早跑完了，tool_calls 和工具结果都还在消息里，事实链没断，缺的只是
// 「当时怎么想的」。
//
// DeepSeek 文档（Thinking Mode）说带 tools 时历史 reasoning [should] 回传，
// 用词是 should 不是 must，不回传不会 400；不带 tools 时则明确会被忽略。
// 而它拼进上下文就意味着每轮按输入计费——这里省的是真钱。
func reasoningLive(msgs []Message) []bool {
	lastUser, lastAssistant := -1, -1
	for i := range msgs {
		switch msgs[i].Role {
		case "user":
			lastUser = i
		case "assistant":
			lastAssistant = i
		}
	}
	live := make([]bool, len(msgs))
	// 只保留「最后一条 user 之后」的那一条 assistant：那才是这次请求在接着的
	// 那一轮。若它反而在最后一条 user 之前，说明新问题已经提出来了，
	// 上一轮的思考就是纯历史，不该再发。
	if lastAssistant > lastUser {
		live[lastAssistant] = true
	}
	return live
}

// dropStaleReasoning 去掉除最后一条之外所有 assistant 的思考全文。
//
// 留下的那一条是这次请求要接续的：它若带 tool_calls，紧跟着的 tool 结果
// 需要 reasoning_content 才接得上。
func dropStaleReasoning(msgs []Message) []Message {
	live := reasoningLive(msgs)
	changed := false
	for i := range msgs {
		if !live[i] && msgs[i].Reasoning != "" {
			changed = true
			break
		}
	}
	if !changed {
		return msgs
	}
	out := append([]Message(nil), msgs...)
	for i := range out {
		if !live[i] {
			out[i].Reasoning = ""
		}
	}
	return out
}

// Redacted 返回一份去掉 API Key 的副本。磁盘上的配置不动，只用于交给窗口。
func Redacted(cfg Config) Config {
	cfg.APIKey = ""
	return cfg
}

// RedactedPtr 同上。cfg 为 nil 时保持 nil，表示这个会话还没选模型。
func RedactedPtr(cfg *Config) *Config {
	if cfg == nil {
		return nil
	}
	c := Redacted(*cfg)
	return &c
}

// IsRemovedLocalProvider 识别旧配置里的本地模型，供启动迁移与明确报错使用。
func IsRemovedLocalProvider(name string) bool {
	return name == "llamacpp" || name == "ollama"
}

// DroppedProvider 是不能再调用的提供商。本地模型和内置示例都在这里，调用方只读这一句。
func DroppedProvider(name string) (string, bool) {
	switch name {
	case "llamacpp", "ollama":
		return name + " 本地模型已移除，请改用 Qoder 或其他已保存的云端模型", true
	case "mock":
		return "内置示例模型已移除，请选择已保存的模型", true
	default:
		return "", false
	}
}

// IsLocalProvider 表示仍支持的本机能力：豆包 CLI 复用本机登录，不需要 API Key。
func IsLocalProvider(name string) bool {
	return name == DoubaoCLIProvider
}

// ApplyDefaults 补齐 provider 的默认 BaseURL / Model / Provider 本身。
//
// 单独导出：New 与 NewChatModel 是两条独立路径，默认值只写一份，
// 免得改了一处忘了另一处（loop 走 ChatModel，聊天走 Client）。
func ApplyDefaults(cfg Config) Config {
	switch cfg.Provider {
	case "qoder":
		if cfg.BaseURL == "" {
			cfg.BaseURL = DefaultQoderBaseURL
		}
		if cfg.Model == "" {
			cfg.Model = DefaultQoderModel
		}
	case "doubao":
		if cfg.BaseURL == "" {
			cfg.BaseURL = DefaultDoubaoBaseURL
		}
	case DoubaoCLIProvider:
		// CLI 不用地址和 Key，模型 ID 来自 `doubao model list`。
		if cfg.Model == "" {
			cfg.Model = DefaultDoubaoCLIModel
		}
	}
	return cfg
}

// httpClient 是所有 provider 共用的连接池。
//
// 必须共用：每轮都 New 一个 client，如果每个实例自带一个 *http.Client，
// 连接池仍然每轮重建，服务端主动关掉旧连接后下一条请求就可能撞上
// `server closed idle connection`。池只有一份，才能跨会话、跨轮次复用已经建好的连接。
var httpClient = &http.Client{}

// New 按配置造 client。空提供商、已移除的提供商、不认识的名字都返回会报错的客户端，不编回复。
func New(cfg Config) Client {
	if reason, dropped := DroppedProvider(cfg.Provider); dropped {
		return &rejectedClient{name: cfg.Provider, reason: reason}
	}
	if cfg.Provider == "" {
		return &rejectedClient{reason: "这个会话还没有模型"}
	}
	switch cfg.Provider {
	case "openai", "deepseek", "claude":
		return &openAICompat{name: cfg.Provider, cfg: cfg, client: httpClient}
	case "doubao":
		cfg = ApplyDefaults(cfg)
		return &openAICompat{name: cfg.Provider, cfg: cfg, client: httpClient}
	case "qoder":
		cfg = ApplyDefaults(cfg)
		return &qoderClient{cfg: cfg, client: httpClient}
	default:
		return &unknownProviderClient{provider: cfg.Provider}
	}
}

type rejectedClient struct {
	name   string
	reason string
}

func (c *rejectedClient) Name() string {
	if c.name != "" {
		return c.name
	}
	return "rejected"
}
func (c *rejectedClient) Stream(context.Context, []Message) (<-chan Chunk, error) {
	return nil, errors.New(c.reason)
}

func rejectProvider(name string) error {
	if name == "" {
		return errors.New("这个会话还没有模型")
	}
	if reason, dropped := DroppedProvider(name); dropped {
		return errors.New(reason)
	}
	return nil
}

type unknownProviderClient struct{ provider string }

func (c *unknownProviderClient) Name() string { return c.provider }
func (c *unknownProviderClient) Stream(context.Context, []Message) (<-chan Chunk, error) {
	return nil, fmt.Errorf("不认识的模型提供商 %q，没有调用模型", c.provider)
}
