package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo"

	"multi-agent-desktop/internal/agent"
	"multi-agent-desktop/internal/approval"
	"multi-agent-desktop/internal/audit"
	"multi-agent-desktop/internal/channel"
	"multi-agent-desktop/internal/config"
	"multi-agent-desktop/internal/feishu"
	"multi-agent-desktop/internal/gateway"
	gwhost "multi-agent-desktop/internal/gateway/host"
	"multi-agent-desktop/internal/knowledge"
	"multi-agent-desktop/internal/llm"
	"multi-agent-desktop/internal/mcp"
	"multi-agent-desktop/internal/memory"
	"multi-agent-desktop/internal/plugin"
	"multi-agent-desktop/internal/proc"
	"multi-agent-desktop/internal/pty"
	"multi-agent-desktop/internal/scheduler"
	"multi-agent-desktop/internal/skill"
	"multi-agent-desktop/internal/tool"
	"multi-agent-desktop/internal/tool/builtin"
	"multi-agent-desktop/internal/wire"
	"multi-agent-desktop/internal/workdir"
)

// API 是暴露给前端的全部能力。`mygo generate` 据此生成 typed TS client。
// 这是单进程应用的后端服务层，所有方法通过 mygo.Bind 直接被前端调用。
// runtimeAPI 是这次启动造出来的会话入口。终端接飞书时用它，不另做一套。
var runtimeAPI *API

// executorLock 把独立执行端独占住。界面进程不拿这把锁。
var executorLock *feishu.Holder

type API struct {
	mgr        *agent.Manager
	runner     *pty.Runner
	channels   *channel.Manager
	kb         knowledge.Store
	settings   *config.Store
	bot        *feishu.Hub
	feishuHold *feishu.Holder
	gw         *gwhost.Host
	win        *mygo.Window
	imageDir   string
	shellMu    sync.Mutex
	shellBusy  map[string]bool
	// 设备授权是两段式：先拿验证码给用户看，再等他确认。
	authMu sync.Mutex
	auths  map[string]feishu.DeviceAuth
	// ownerProbes 防止启动时为同一个机器人重复问 WhoAmI。
	ownerMu     sync.Mutex
	ownerProbes map[string]bool
	// 图片下载结果缓存一小会儿，避免界面反复轮询重复下载。
	mediaMu sync.Mutex
	media   map[string]mediaBlob
	// 跨进程会话刷新去抖：桌面与 CLI 共用 sessions.db，别的进程新建的
	// 会话要刷新才进得了本进程名单；每次 ListAgents 都读库太重，限频。
	agentRefreshMu sync.Mutex
	agentRefreshAt time.Time
	// feishuPick 记每个飞书会话上次由哪个 agent 处理。
	// 连发消息时复用同一个执行体，否则历史会散在不同 agent 上，用户看到的就是接不上。
	feishuPick struct {
		mu     sync.Mutex
		byChat map[string]string
	}
	// keepAwakeMu 保护 keepAwakeOff：设置页「保持唤醒」开关持有的释放句柄。
	keepAwakeMu  sync.Mutex
	keepAwakeOff func()
}

// mediaBlob 是一条消息里的图片转成的 data URL。
type mediaBlob struct {
	url string
	at  time.Time
}

// Agent 是前端可见的会话视图。
type Agent = AgentView

// LLMConfig 是模型配置。
type LLMConfig = llm.Config

// ACPConfig 是外部 ACP Agent 的启动配置。
type ACPConfig = agent.ACPConfig

// PromptRequest 是一次对话请求。
type PromptRequest = agent.PromptRequest

// ShellResult 是命令执行结果。
type ShellResult = pty.Result

// ShellRequest 是一次 shell 执行。
type ShellRequest struct {
	AgentID string `json:"agentId"`
	Command string `json:"command"`
}

// CreateAgentRequest 是新建 agent 的参数。
type CreateAgentRequest struct {
	Name string `json:"name"`
	Role string `json:"role"`
	// Persona 是写进系统提示的职责指令；空则回落 Role。
	Persona string `json:"persona,omitempty"`
}

// AgentRuntimeRequest 是设置会话运行时的参数。
type AgentRuntimeRequest struct {
	AgentID string   `json:"agentId"`
	Runtime string   `json:"runtime"` // native | acp
	Name    string   `json:"name,omitempty"`
	Command string   `json:"command,omitempty"`
	Args    []string `json:"args,omitempty"`
	Env     []string `json:"env,omitempty"`
	Trace   bool     `json:"trace,omitempty"`
}

// SupervisorRequest 是新建「自动拆任务」会话的参数。
type SupervisorRequest struct {
	Name    string `json:"name"`
	Role    string `json:"role"`
	Goal    string `json:"goal"`
	WorkDir string `json:"workDir"`
}

// Events 推给前端。
var (
	AgentCreated = mygo.NewEvent[Agent]("agent.created")
	AgentProfile = mygo.NewEvent[Agent]("agent.profile")
	AgentDeleted = mygo.NewEvent[string]("agent.deleted")
	AgentStatus  = mygo.NewEvent[StatusEvent]("agent.status")
	AgentDelta   = mygo.NewEvent[DeltaEvent]("agent.delta")
	AgentMessage = mygo.NewEvent[MessageEvent]("agent.message")
	AgentError   = mygo.NewEvent[ErrorEvent]("agent.error")
	ToolStart    = mygo.NewEvent[ToolStartEvent]("tool.start")
	// loop 内工具调用与运行结局。循环真的在跑，界面必须能看到，
	// 否则「停止」和「预算用尽」都只发生在后台，用户完全无感。
	AgentTool = mygo.NewEvent[AgentToolEvent]("agent.tool")
	// 写意图：谁要改哪些文件，在落盘之前广播。并行的会话（含浏览器第二个窗口）
	// 靠它看见"有人正在改这个文件"，而不是等覆盖发生才发现。
	FileIntent     = mygo.NewEvent[FileIntentEvent]("agent.file.intent")
	AgentReasoning = mygo.NewEvent[AgentReasoningEvent]("agent.reasoning")
	AgentLoop      = mygo.NewEvent[AgentLoopEvent]("agent.loop")
	AgentStopped   = mygo.NewEvent[AgentStoppedEvent]("agent.stopped")
	AgentSteer     = mygo.NewEvent[SteerEvent]("agent.steer")
	ShellStart     = mygo.NewEvent[ShellEvent]("shell.start")
	ShellOutput    = mygo.NewEvent[ShellOutputEvent]("shell.output")
	ShellResult_   = mygo.NewEvent[ShellResultEvent]("shell.result")
	LLMConfigEvt   = mygo.NewEvent[LLMConfig]("llm.config")
	WorkDirEvt     = mygo.NewEvent[WorkDirEvent]("workdir")

	// 会话级配置变更：携带完整 AgentView，前端整体替换即可。
	AgentConfig = mygo.NewEvent[AgentView]("agent.config")
	// 频道事件（由 API 直接 Emit，不走 emitToWindow 的 map 协议）。
	ChannelCreated = mygo.NewEvent[channel.Channel]("channel.created")
	ChannelDeleted = mygo.NewEvent[string]("channel.deleted")
	ChannelMessage = mygo.NewEvent[channel.Message]("channel.message")
	// 知识库事件。
	KnowledgeChanged = mygo.NewEvent[knowledge.Note]("knowledge.changed")
	KnowledgeDeleted = mygo.NewEvent[string]("knowledge.deleted")
	// 上下文自动压缩的进度（start / done / failed）。这吓不只是一次模型调用，
	// 它真金白银花钱、还会把更早的对话换掉，界面上必须能看到。
	AgentCompact = mygo.NewEvent[wire.CompactEvent]("agent.compact")
	// 写操作审批：卡片出现、卡片结束。后端还会用 ListApprovals 补状态，
	// 保证界面刷新/重开后不会漏掉正在等的那一张。
	ToolApproval     = mygo.NewEvent[ApprovalView]("tool.approval")
	ToolApprovalDone = mygo.NewEvent[ApprovalDone]("tool.approval.done")
)

// 事件负载类型定义在 internal/wire，这里保留别名。
//
// 用别名而不是直接删：package main 里所有 `DeltaEvent{...}`、`*DeltaEvent`、
// 字段访问都原样编译，不必去改上百处字面量。同时 internal/agent 也能
// 导入 wire 拿到同一份定义，发送端和接收端从此共享类型。
type ApprovalView = wire.ApprovalView

type ApprovalDone = wire.ApprovalDone

func toApprovalView(v approval.View) ApprovalView {
	return ApprovalView{
		ID: v.ID, AgentID: v.AgentID, AgentName: v.AgentName,
		Tool: v.Tool, Title: v.Title, Detail: v.Detail, Diff: v.Diff,
		CreatedAt: v.CreatedAt, Root: v.Root, Sig: v.Sig,
		Why: v.Why, RootAgentID: v.RootAgentID, RootAgentName: v.RootAgentName,
		ParentID: v.ParentID,
	}
}

type StatusEvent = wire.StatusEvent

type ToolStartEvent = wire.ToolStartEvent

type AgentReasoningEvent = wire.AgentReasoningEvent

type FileIntentEvent = wire.FileIntentEvent

type AgentToolEvent = wire.AgentToolEvent

type AgentLoopEvent = wire.AgentLoopEvent

// AgentStoppedEvent 记录「为什么停」。用户按停止和预算用尽是两回事，
// 界面要能说清是哪一种，否则用户不知道为什么没跑完。
type AgentStoppedEvent = wire.AgentStoppedEvent

// SteerEvent 是用户在一轮还在跑时插话后立刻可见的回应：停下、接管或旁边先答一句。
type SteerEvent = wire.SteerEvent

// DeltaEvent 是流式输出片段。
type DeltaEvent = wire.DeltaEvent

// MessageEvent 是一条完整消息。
type MessageEvent = wire.MessageEvent

// ErrorEvent 是错误。
type ErrorEvent = wire.ErrorEvent

// ShellEvent 是命令开始。
type ShellEvent struct {
	AgentID string `json:"agentId"`
	Command string `json:"command"`
}

// ShellOutputEvent 是命令还在跑时的一段 stdout/stderr。
type ShellOutputEvent struct {
	AgentID string `json:"agentId"`
	Command string `json:"command"`
	Chunk   string `json:"chunk"`
}

// ShellResultEvent 是命令结果。
type ShellResultEvent struct {
	AgentID string      `json:"agentId"`
	Command string      `json:"command"`
	Result  ShellResult `json:"result"`
}

// WorkDirEvent 是工作目录变更。
type WorkDirEvent struct {
	Dir string `json:"dir"`
}

// ListAgents 返回所有会话。
// AgentView 是前端可见的会话视图（不含锁，可安全值拷贝）。
type AgentView struct {
	ID        string        `json:"id"`
	Name      string        `json:"name"`
	Role      string        `json:"role"`
	Color     string        `json:"color"`
	Status    string        `json:"status"`
	CreatedAt int64         `json:"createdAt"`
	Messages  []llm.Message `json:"messages"`
	QueueLen  int           `json:"queueLen"`
	Backend   string        `json:"backend"`
	// Runtime 是执行体：native（进程内 loop）或 acp（外部进程）。空数据按 native 输出。
	Runtime string     `json:"runtime"`
	ACP     *ACPConfig `json:"acp,omitempty"`
	// 运行时连接状态（只读、不落盘）："" | starting | running | idle | error。
	RuntimeState string `json:"runtimeState,omitempty"`
	RuntimeError string `json:"runtimeError,omitempty"`
	WorkDir      string `json:"workDir"`
	// ExtraDirs 是附加目录：文件工具可读写，shell 的 cwd 仍是 WorkDir。
	ExtraDirs []string   `json:"extraDirs,omitempty"`
	LLM       *LLMConfig `json:"llm,omitempty"`
	Knowledge []string   `json:"knowledge,omitempty"`
	// BlockedReason 是「在等人」的原因，仅 status == "blocked" 时有值
	BlockedReason string `json:"blockedReason,omitempty"`

	// 以下为本轮运行时指标，监控台据此显示「跑了多久 / 产出多少 / 在用什么工具」。
	StartedAt int64 `json:"startedAt,omitempty"`
	// QueuedAt 是进入排队的时刻。界面靠它区分「刚排队」和「卡住了」——
	// 两者长得一样，但前者等就行，后者必须重启。
	QueuedAt int64  `json:"queuedAt,omitempty"`
	LastTool string `json:"lastTool,omitempty"`
	Chars    int    `json:"chars,omitempty"`
	// Busy 非空时，这个会话正在该群里回答。
	Busy string `json:"busy,omitempty"`
	// Last 是最后一句非 system 内容，截断后给列表用。
	Last string `json:"last,omitempty"`
	// SeesImages 表示这个会话当前的模型能看图。界面不再用它提前结束发图。
	SeesImages bool `json:"seesImages,omitempty"`
	// Proposal 是一轮结束后建议改成的简介。
	Proposal string `json:"proposal,omitempty"`
	// ParentID 是创建它的会话。空表示用户自己建的。
	ParentID string `json:"parentId,omitempty"`
	// Depth 是派活的嵌套层数。用户自己建的会话为 0。
	Depth int `json:"depth,omitempty"`
	// Worktree 非空时，这个会话在独立 git 工作树里工作（路径 + 分支）。
	Worktree       string `json:"worktree,omitempty"`
	WorktreeBranch string `json:"worktreeBranch,omitempty"`
	// CtxCovered 是已经压缩成摘要的更早消息条数。这些消息还在对话里，
	// 只是不再原样发给模型。0 表示没压过。
	CtxCovered int `json:"ctxCovered,omitempty"`
}

// WorktreeOpResult 是合回或丢弃一次隔离工作树的结果。
type WorktreeOpResult struct {
	Agent       AgentView `json:"agent"`
	Action      string    `json:"action"`
	Message     string    `json:"message"`
	Merged      bool      `json:"merged,omitempty"`
	FastForward bool      `json:"fastForward,omitempty"`
	Branch      string    `json:"branch,omitempty"`
	Into        string    `json:"into,omitempty"`
	Conflicts   []string  `json:"conflicts,omitempty"`
}

func toAgentView(a *agent.Agent) AgentView {
	// Snapshot 在 agent 锁内拷贝，避免与 worker 的 append 竞争。
	s := a.Snapshot()
	return AgentView{
		ID:             s.ID,
		Name:           s.Name,
		Role:           s.Role,
		Color:          s.Color,
		Status:         string(s.Status),
		CreatedAt:      s.CreatedAt,
		Messages:       s.Messages,
		QueueLen:       s.QueueLen,
		Backend:        s.Backend,
		Runtime:        agent.DisplayRuntime(s.Runtime),
		ACP:            s.ACP.Copy(),
		RuntimeState:   s.RuntimeState(),
		RuntimeError:   s.RuntimeError(),
		WorkDir:        s.WorkDir,
		ExtraDirs:      append([]string(nil), s.ExtraDirs...),
		LLM:            llm.RedactedPtr(s.LLMCfg),
		Knowledge:      s.Knowledge,
		BlockedReason:  s.BlockedReason,
		StartedAt:      s.StartedAt,
		LastTool:       s.LastTool,
		Chars:          s.Chars,
		Busy:           s.BusyPlace,
		ParentID:       s.ParentID,
		Depth:          s.Depth,
		Worktree:       s.Worktree,
		WorktreeBranch: s.WorktreeBranch,
		SeesImages:     seesModel(s.LLMCfg),
		Proposal:       s.Proposal,
		CtxCovered:     s.Compacted(),
	}
}

func seesModel(cfg *llm.Config) bool {
	if cfg == nil {
		return false
	}
	return llm.SeesImages(cfg.Provider, cfg.Model)
}

func mapInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	default:
		return 0
	}
}

// agentViewFromMap 把 emitter 的 map 负载转成前端 AgentView。
// 全部使用 comma-ok，负载畸形时不 panic。
func agentViewFromMap(m map[string]any) AgentView {
	v := AgentView{}
	v.ID, _ = m["id"].(string)
	v.Name, _ = m["name"].(string)
	v.Role, _ = m["role"].(string)
	v.Color, _ = m["color"].(string)
	v.Status, _ = m["status"].(string)
	v.Backend, _ = m["backend"].(string)
	v.WorkDir, _ = m["workDir"].(string)
	if raw, ok := m["extraDirs"].([]string); ok {
		v.ExtraDirs = append([]string(nil), raw...)
	} else if raw, ok := m["extraDirs"].([]any); ok {
		for _, x := range raw {
			if str, ok := x.(string); ok {
				v.ExtraDirs = append(v.ExtraDirs, str)
			}
		}
	}
	v.Worktree, _ = m["worktree"].(string)
	v.WorktreeBranch, _ = m["worktreeBranch"].(string)
	if ids, ok := m["knowledge"].([]string); ok {
		v.Knowledge = ids
	}
	v.BlockedReason, _ = m["blockedReason"].(string)
	if s, ok := m["runtime"].(string); ok {
		v.Runtime = agent.DisplayRuntime(s)
	} else {
		v.Runtime = agent.RuntimeNative
	}
	v.ACP = acpConfigFromMap(m["acp"])
	v.RuntimeState, _ = m["runtimeState"].(string)
	v.RuntimeError, _ = m["runtimeError"].(string)
	v.Proposal, _ = m["proposal"].(string)
	v.ParentID, _ = m["parentId"].(string)
	v.Depth = mapInt(m["depth"])
	v.CtxCovered = mapInt(m["ctxCovered"])
	switch lc := m["llmCfg"].(type) {
	case *llm.Config:
		v.LLM = llm.RedactedPtr(lc)
	case llm.Config:
		cfg := llm.Redacted(lc)
		v.LLM = &cfg
	case map[string]any: // 防御：负载经过一次 JSON 编解码
		cfg := llm.Config{}
		cfg.Provider, _ = lc["provider"].(string)
		cfg.BaseURL, _ = lc["baseUrl"].(string)
		cfg.Model, _ = lc["model"].(string)
		v.LLM = &cfg
	}
	switch ts := m["createdAt"].(type) {
	case int64:
		v.CreatedAt = ts
	case float64: // 防御：若负载经过一次 JSON 编解码
		v.CreatedAt = int64(ts)
	case int:
		v.CreatedAt = int64(ts)
	}
	switch q := m["queueLen"].(type) {
	case int:
		v.QueueLen = q
	case float64:
		v.QueueLen = int(q)
	case int64:
		v.QueueLen = int(q)
	}
	if msgs, ok := m["messages"].([]llm.Message); ok {
		v.Messages = msgs
	} else {
		v.Messages = []llm.Message{}
	}
	v.SeesImages = seesModel(v.LLM)
	return v
}

// acpConfigFromMap 从 emitter 负载重建 ACP 配置；负载畸形时返回 nil，不 panic。
func acpConfigFromMap(raw any) *ACPConfig {
	switch c := raw.(type) {
	case *agent.ACPConfig:
		return c.Copy()
	case agent.ACPConfig:
		return c.Copy()
	case map[string]any:
		cfg := &ACPConfig{}
		cfg.Name, _ = c["name"].(string)
		cfg.Command, _ = c["command"].(string)
		cfg.Trace, _ = c["trace"].(bool)
		cfg.Args = toStringSlice(c["args"])
		cfg.Env = toStringSlice(c["env"])
		if cfg.Command == "" && cfg.Name == "" && len(cfg.Args) == 0 && len(cfg.Env) == 0 {
			return nil
		}
		return cfg
	}
	return nil
}

func toStringSlice(raw any) []string {
	switch list := raw.(type) {
	case []string:
		return append([]string(nil), list...)
	case []any:
		out := make([]string, 0, len(list))
		for _, x := range list {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

const agentMessagePage = 40

func messageTail(msgs []llm.Message, limit int) []llm.Message {
	if limit <= 0 || limit > 80 {
		limit = agentMessagePage
	}
	if len(msgs) > limit {
		msgs = msgs[len(msgs)-limit:]
	}
	return append([]llm.Message(nil), msgs...)
}

func lastSentence(msgs []llm.Message) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if m.Role == "system" || strings.TrimSpace(m.Content) == "" {
			continue
		}
		s := strings.TrimSpace(m.Content)
		if n := strings.IndexByte(s, '\n'); n >= 0 {
			s = s[:n]
		}
		s = visibleLine(strings.Join(strings.Fields(s), " "))
		r := []rune(s)
		if len(r) > 48 {
			return string(r[:48]) + "…"
		}
		return s
	}
	return ""
}

func visibleLine(s string) string {
	s = strings.TrimSpace(s)
	for i := 0; i < 6; i++ {
		if !(strings.HasPrefix(s, "[from ") || strings.HasPrefix(s, "[to ") || strings.HasPrefix(s, "[ch-") ||
			strings.HasPrefix(s, "[user]") || strings.HasPrefix(s, "[assistant]") || strings.HasPrefix(s, "[system]")) {
			break
		}
		j := strings.IndexByte(s, ']')
		if j < 0 {
			break
		}
		if strings.HasPrefix(s, "[ch-") {
			id := s[4:j]
			if id == "" {
				break
			}
			digits := true
			for _, r := range id {
				if r < '0' || r > '9' {
					digits = false
					break
				}
			}
			if !digits {
				break
			}
		}
		s = strings.TrimSpace(s[j+1:])
	}
	if k := strings.IndexAny(s, ":："); k > 0 && k <= 24 && !strings.Contains(s[:k], "\n") {
		rest := s[k:]
		_, size := utf8.DecodeRuneInString(rest)
		rest = strings.TrimSpace(rest[size:])
		if rest != "" {
			s = rest
		}
	}
	return s
}

func catalogView(v AgentView) AgentView {
	v.Last = lastSentence(v.Messages)
	v.Messages = []llm.Message{}
	return v
}

// ModelChoice 是模型列表里的一项。
//
// 只给模型名和一个可点击的完整配置：用户不需要理解「provider / baseUrl /
// apiKey / model」这四层结构，他只想「换个模型」。
type ModelChoice struct {
	Model    string `json:"model"`
	Provider string `json:"provider"`
	BaseURL  string `json:"baseUrl,omitempty"`
	// Local 表示本机能力（如豆包 CLI），不需要 Key
	Local bool `json:"local"`
	// Current 标记当前正在用的那个
	Current bool `json:"current"`
	// Ready 表示这一项现在就能用（凭据齐 / 本地服务）
	Ready bool `json:"ready"`
	// Reasoning 表示这个模型能思考。Qoder 用账号拉到的目录，没有目录时用内置表。
	Reasoning bool `json:"reasoning"`
	// Efforts 是这次拿到的思考档位。没有档位就不给界面编一套。
	Efforts []string `json:"efforts,omitempty"`
	Note    string   `json:"note,omitempty"`
}

func providerLabel(p string) string {
	switch p {
	case "deepseek":
		return "DeepSeek"
	case "openai":
		return "OpenAI"
	case "claude":
		return "Claude"
	case "qoder":
		return "Qoder"
	case "doubao":
		return "豆包（方舟 API）"
	case "doubao-cli":
		return "豆包 CLI（本机）"
	}
	return p
}

var knownProviderIDs = []string{"deepseek", "openai", "claude", "qoder", "doubao", "doubao-cli"}

func knownProvider(id string) bool {
	for _, p := range knownProviderIDs {
		if p == id {
			return true
		}
	}
	return false
}

// ProviderEndpoint 是设置里的一条厂商连接：保存过没有、现在是否生效、加载到哪些模型。
type ProviderEndpoint struct {
	Provider string   `json:"provider"`
	BaseURL  string   `json:"baseUrl,omitempty"`
	HasKey   bool     `json:"hasKey"`
	Saved    bool     `json:"saved"`
	OK       bool     `json:"ok"`
	Reason   string   `json:"reason,omitempty"`
	Quota    string   `json:"quota,omitempty"`
	Models   []string `json:"models,omitempty"`
}

func providerHasKey(list []llm.Config, id string) bool {
	for _, p := range list {
		if p.Provider == id && p.APIKey != "" {
			return true
		}
	}
	return false
}

func upsertProviderList(list []llm.Config, cfg llm.Config) []llm.Config {
	next := make([]llm.Config, 0, len(list)+1)
	replaced := false
	for _, p := range list {
		if p.Provider == cfg.Provider {
			next = append(next, cfg)
			replaced = true
			continue
		}
		next = append(next, p)
	}
	if !replaced {
		next = append(next, cfg)
	}
	return next
}

func reasonOf(err error) string {
	if errors.Is(err, llm.ErrNotConfigured) {
		return "未配置"
	}
	return "连不上服务，先启动它"
}

func ifStr(cond bool, s string) string {
	if cond {
		return s
	}
	return ""
}

// PrivacyGrant 是一项系统权限现在的状态。state 为 yes、no 或 unknown。
type PrivacyGrant struct {
	Kind  string `json:"kind"`
	State string `json:"state"`
}

// FeishuView 是设置页看到的一个飞书机器人。Secret 不回传。
type FeishuView struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Enabled     bool   `json:"enabled"`
	AppID       string `json:"appId"`
	HasSecret   bool   `json:"hasSecret"`
	HasUser     bool   `json:"hasUser"`
	AgentID     string `json:"agentId"`
	MentionOnly bool   `json:"mentionOnly"`
	// OwnerOpenID 是审批卡的会话 owner；ApproverOpenIDs 是额外白名单。
	// 两者都为空时审批一律拒绝，需要先授权一次飞书身份或手填 open_id。
	OwnerOpenID     string   `json:"ownerOpenId,omitempty"`
	ApproverOpenIDs []string `json:"approverOpenIds,omitempty"`
	Status          string   `json:"status"`
	Detail          string   `json:"detail,omitempty"`
	// UserName 是用户身份授权后问到的人名。
	UserName string `json:"userName,omitempty"`
	// UserExpire 是用户令牌到期时间（Unix 秒），0 表示没授权过。
	UserExpire int64 `json:"userExpire,omitempty"`
	// UserRead 是「用户身份现在能读到什么」的一次实测结论。
	UserRead string `json:"userRead,omitempty"`
}

// FeishuSave 是设置页提交的一个机器人。AppSecret 为空表示沿用已保存的值。ID 为空表示新建。
type FeishuSave struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Enabled     bool   `json:"enabled"`
	AppID       string `json:"appId"`
	AppSecret   string `json:"appSecret"`
	AgentID     string `json:"agentId"`
	MentionOnly bool   `json:"mentionOnly"`
	// OwnerOpenID / ApproverOpenIDs 留空表示沿用已保存的值。
	OwnerOpenID     string   `json:"ownerOpenId,omitempty"`
	ApproverOpenIDs []string `json:"approverOpenIds,omitempty"`
}

// FeishuScopeView 是这个机器人还缺的飞书权限。
// FeishuScopeItem 是一项权限的检查结果，界面上逐条列出来。
type FeishuScopeItem struct {
	Name     string `json:"name"`
	Ask      string `json:"ask"`
	Why      string `json:"why,omitempty"`
	OK       bool   `json:"ok"`
	Optional bool   `json:"optional,omitempty"`
}

type FeishuScopeView struct {
	OK      bool     `json:"ok"`
	Missing []string `json:"missing,omitempty"`
	URL     string   `json:"url,omitempty"`
	Detail  string   `json:"detail,omitempty"`
	// Granted 是已经拿到的全部权限名，「当前有哪些」用它。
	Granted []string `json:"granted,omitempty"`
	// Items 是逐项检查结果，界面上按必需/可选分组显示。
	Items []FeishuScopeItem `json:"items,omitempty"`
	// MissingWhy 和 Missing 一一对应，说明缺了会出现什么现象。
	MissingWhy []string `json:"missingWhy,omitempty"`
}

func scopeItems(rep feishu.ScopeReport) []FeishuScopeItem {
	src := feishu.ScopeItems(rep)
	out := make([]FeishuScopeItem, 0, len(src))
	for _, it := range src {
		out = append(out, FeishuScopeItem{Name: it.Name, Ask: it.Ask, Why: it.Why, OK: it.OK, Optional: it.Optional})
	}
	return out
}

func scopeView(rep feishu.ScopeReport) FeishuScopeView {
	view := FeishuScopeView{
		OK:         rep.OK,
		Missing:    rep.Missing,
		URL:        rep.URL,
		Granted:    rep.Granted,
		MissingWhy: rep.MissingWhy,
		Items:      scopeItems(rep),
	}
	if !rep.OK {
		view.Detail = "还有必需的权限没开通，开通后要发布版本，飞书才会放行。"
	}
	return view
}

func feishuConfig(cfg config.FeishuBot) feishu.Config {
	return feishu.Config{
		Enabled:         cfg.Enabled,
		AppID:           cfg.AppID,
		AppSecret:       cfg.AppSecret,
		AgentID:         cfg.AgentID,
		MentionOnly:     cfg.MentionOnly,
		UserAccess:      cfg.UserAccess,
		UserRefresh:     cfg.UserRefresh,
		UserExpire:      cfg.UserExpire,
		AllowChats:      cfg.AllowChats,
		OwnerOpenID:     cfg.OwnerOpenID,
		ApproverOpenIDs: cfg.ApproverOpenIDs,
		OnUserRefresh:   persistUserToken(cfg.ID),
	}
}

// persistUserToken 在用户令牌被自动刷新时写回配置。
// 不写回去的话，进程重启后又拿到过期的令牌，只能重新授权。
func persistUserToken(botID string) func(string, string, int64) {
	return func(access, refresh string, expire int64) {
		if botRefresher != nil {
			botRefresher(botID, access, refresh, expire)
		}
	}
}

// botRefresher 由 API 初始化时接上，避免 feishuConfig 依赖整个 API。
var botRefresher func(botID, access, refresh string, expire int64)

// skillStore 是技能库，界面和 agent 工具共用同一份。
var skillStore *skill.Store

// FeishuAuthView 是一次设备授权要展示给用户的东西。
// 用户在浏览器里确认 user_code 之后，才能把令牌取回来。
type FeishuAuthView struct {
	URL       string `json:"url"`
	Code      string `json:"code"`
	ExpiresIn int    `json:"expiresIn"`
}

// probeUserRead 用用户身份试读一次群消息，把结论做成一句能直接看的说明。
//
// 授权本身成功不代表能读群：可能这个账号不在任何群里，
// 也可能重定向 URL 没配好。与其让用户等半天，不如现在就说清。
func probeUserRead(ctx context.Context, cfg config.FeishuBot) string {
	c := feishu.Cred{
		AppID: cfg.AppID, Secret: cfg.AppSecret,
		UserToken: cfg.UserAccess, UserRefresh: cfg.UserRefresh, UserExpire: cfg.UserExpire,
	}
	probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	chats, err := feishu.ListChatsAs(probeCtx, c)
	if err != nil {
		return "用户身份已授权，但列群失败：" + err.Error()
	}
	var groups int
	var first string
	for _, ch := range chats {
		if ch.Kind == "p2p" {
			continue
		}
		groups++
		if first == "" {
			first = ch.ID
		}
	}
	if groups == 0 {
		return "用户身份已授权。这个账号当前不在任何群里，群消息暂时没有可读的。"
	}
	if first == "" {
		return fmt.Sprintf("用户身份已授权，能看到 %d 个群。", groups)
	}
	lines, err := feishu.HistoryAs(probeCtx, c, first, 0)
	if err != nil {
		if scope := strings.TrimSpace(err.Error()); strings.Contains(scope, "need scope") {
			return "用户身份已授权，但读群消息仍缺权限：" + scope
		}
		return "用户身份已授权，但读群消息失败：" + err.Error()
	}
	return fmt.Sprintf("用户身份已授权，能读 %d 个群的消息（刚试读了 %d 条）。", groups, len(lines))
}

// ProviderStatus 描述一个 provider 在当前设置下是否可用。
// 前端据此把「没配好的 provider」标出来，而不是等用户点了才报错。
type ProviderStatus struct {
	ID       string `json:"id"`
	Ready    bool   `json:"ready"`
	Reason   string `json:"reason,omitempty"`
	Model    string `json:"model,omitempty"`
	BaseURL  string `json:"baseUrl,omitempty"`
	HasKey   bool   `json:"hasKey"`
	IsGlobal bool   `json:"isGlobal"`
}

// SystemInfo 描述运行环境。
type SystemInfo struct {
	OS         string `json:"os"`
	Arch       string `json:"arch"`
	GoVersion  string `json:"goVersion"`
	MyGo       bool   `json:"mygo"`
	BuildStamp string `json:"buildStamp"`
	// Version 是打包时写进应用的版本号。界面不再写死一个字符串。
	Version string `json:"version"`
	// StaleBuild 为 true 表示源码比运行中的进程新：
	// 用户的改动还没生效，必须重启，否则看到的现象不代表当前代码。
	StaleBuild bool  `json:"staleBuild"`
	SourceTime int64 `json:"sourceTime,omitempty"`
}

var processStartedAt = time.Now().Unix()

// BuildStamp 在编译时注入，用来确认「界面跑的是哪一版后端」。
//
// 反复出现「代码改了但现象没变」的排查困境：mygo dev 只热重载前端，
// Go 改动必须重启进程才会重新编译。没有指纹时，无法区分
// 「修复无效」和「跑的是旧二进制」，只能靠猜。
// 用 `mygo build -ldflags "-X main.BuildStamp=$(date +%s)"` 注入；
// 开发时默认取进程启动时间也算一个可比较的参照。
var BuildStamp = "dev"

// StaleBuild 检查源码是否比本进程更新。
//
// 反复出现「代码改了但现象没变」：`mygo dev` 只热重载前端，
// Go 改动要重启进程才会重新编译。没有这个检查时，唯一的判断办法
// 是让用户手动重启碰运气，而重启后现象若仍然存在，
// 又分不清是「修复无效」还是「还是旧版」。
//
// 只比 .go 文件的修改时间，不碰二进制本身：开发时二进制在
// 临时目录，路径不稳定；源码是本进程正在跑的这份代码的源头。
func StaleBuild() (bool, int64) {
	self, err := os.Executable()
	if err != nil {
		return false, 0
	}
	exeInfo, err := os.Stat(self)
	if err != nil {
		return false, 0
	}
	exeTime := exeInfo.ModTime()

	wd, err := os.Getwd()
	if err != nil {
		return false, 0
	}
	// 打包后的 GUI 进程工作目录经常是 / 或用户主目录。
	// 从那里往下走会撞上桌面、文稿、下载，系统按文件夹逐个弹权限。
	if !sourceTree(wd) {
		return false, 0
	}

	var newest time.Time
	_ = filepath.WalkDir(wd, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		// 只看源码树，跳过 node_modules / .mygo / .git 这些噪音目录
		if d.IsDir() {
			name := d.Name()
			if name == "node_modules" || name == ".git" || name == ".mygo" || name == "test-results" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		if fi, err := d.Info(); err == nil && fi.ModTime().After(newest) {
			newest = fi.ModTime()
		}
		return nil
	})
	if newest.IsZero() {
		return false, 0
	}
	return newest.After(exeTime), newest.UnixMilli()
}

// sourceTree 只认开发时的源码目录。安装后的进程停在 / 或主目录时返回 false，
// 避免为了比对 .go 修改时间去扫用户的桌面和文稿。
func sourceTree(dir string) bool {
	if dir == "" || dir == "/" || dir == "." {
		return false
	}
	home, err := os.UserHomeDir()
	if err == nil && dir == home {
		return false
	}
	_, err = os.Stat(filepath.Join(dir, "go.mod"))
	return err == nil
}

// Diagnostics 是一次链路自检的结果。
//
// 为什么要这个：用户反馈「发出去一直排队」时，可能的原因有五六种
// （backend 配错、模型连不上、worker 死了、事件没派发、跑的是旧二进制）。
// 光看界面分不出是哪一种，只能靠猜和反复重启。
// 这里把每一项直接测出来摆在一起。
type Diagnostics struct {
	BuildStamp string `json:"buildStamp"`
	Provider   string `json:"provider"`
	Model      string `json:"model"`
	HasKey     bool   `json:"hasKey"`
	ModelOK    bool   `json:"modelOk"`
	ModelErr   string `json:"modelErr,omitempty"`
	ModelReply string `json:"modelReply,omitempty"`
	// StaleBuild 表示源码比运行中的进程新 —— 这时看到的现象不代表当前代码
	StaleBuild bool        `json:"staleBuild"`
	Agents     []AgentDiag `json:"agents"`
	Loops      []LoopDiag  `json:"loops"`
	CheckedAt  int64       `json:"checkedAt"`
}

// AgentDiag 是单个 agent 的运行状态摘要。
type AgentDiag struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Backend      string `json:"backend"`
	Status       string `json:"status"`
	QueueLen     int    `json:"queueLen"`
	MessageCount int    `json:"messageCount"`
	LastError    string `json:"lastError,omitempty"`
}

// LoopDiag 是某个 agent 的循环检查点状态，用于判断「停在哪一轮、为什么停」。
type LoopDiag struct {
	AgentID    string `json:"agentId"`
	Phase      string `json:"phase"`
	Iteration  int    `json:"iteration"`
	UsedIter   int    `json:"usedIter"`
	UsedTools  int    `json:"usedTools"`
	StopReason string `json:"stopReason,omitempty"`
	Checkpoint int64  `json:"checkpointAt"`
}

// ---- 知识库 ----

// KnowledgeNote 是前端可见的知识笔记。
type KnowledgeNote = knowledge.Note

// KnowledgeQuery 是知识库查询条件。
type KnowledgeQuery = knowledge.Query

// channelFeed 把频道经理接到会话内核的邀请名单上（ChannelRoster）。
type channelFeed struct {
	ch  *channel.Manager
	api *API
}

// emitChannelMessage 把频道消息送给主窗口。
func emitChannelMessage(msg channel.Message, wins ...*mygo.Window) {
	sent := make([]*mygo.Window, 0, len(wins))
	for _, w := range wins {
		if w == nil || w.IsDestroyed() {
			continue
		}
		dup := false
		for _, prev := range sent {
			if prev == w {
				dup = true
				break
			}
		}
		if dup {
			continue
		}
		sent = append(sent, w)
		ChannelMessage.Emit(w, msg)
	}
}

// getStr 从 map 安全取 string。
func getStr(m map[string]any, key string) string {
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}

// 每个 toXxx 把 emitter 的 map 负载解析成强类型 payload。
// 负载非法时返回 ok=false，不 panic；因此可在 win == nil 时单测。

func toAgentCreated(data any) (AgentView, bool) {
	// 发送端直接发 wire.AgentConfigEvent 时走这里（进程内链路）。
	// 这条快路径必须放在 map 分支前面：viewMap 已经返回结构体，
	// 不认它的话 agent.created / profile / config 会全部静默丢掉。
	if v, ok := data.(wire.AgentConfigEvent); ok {
		return agentViewFromConfig(v), true
	}
	m, ok := data.(map[string]any)
	if !ok {
		log.Printf("emit: agent.created: unexpected payload type %T", data)
		return AgentView{}, false
	}
	return agentViewFromMap(m), true
}

// agentViewFromConfig 是结构体到前端 AgentView 的转换，
// 与 agentViewFromMap 保持同一套语义（包括 Redacted 和 runtime 归一）。
func agentViewFromConfig(c wire.AgentConfigEvent) AgentView {
	v := AgentView{
		ID:             c.ID,
		Name:           c.Name,
		Role:           c.Role,
		Color:          c.Color,
		Status:         c.Status,
		CreatedAt:      c.CreatedAt,
		QueueLen:       c.QueueLen,
		Backend:        c.Backend,
		Runtime:        agent.DisplayRuntime(c.Runtime),
		ACP:            c.ACP.Copy(),
		RuntimeState:   c.RuntimeState,
		RuntimeError:   c.RuntimeError,
		WorkDir:        c.WorkDir,
		ExtraDirs:      append([]string(nil), c.ExtraDirs...),
		Worktree:       c.Worktree,
		WorktreeBranch: c.WorktreeBranch,
		Knowledge:      append([]string(nil), c.Knowledge...),
		BlockedReason:  c.BlockedReason,
		Proposal:       c.Proposal,
		ParentID:       c.ParentID,
		Depth:          c.Depth,
		CtxCovered:     c.CtxCovered,
		LLM:            llm.RedactedPtr(c.LLMCfg),
		Messages:       append([]llm.Message(nil), c.Messages...),
	}
	if v.Messages == nil {
		v.Messages = []llm.Message{}
	}
	v.SeesImages = seesModel(v.LLM)
	return v
}

func toAgentDeleted(data any) (string, bool) {
	// 进程内发送端现在直接发 wire.AgentDeletedEvent；先认结构体，
	// 再回落 map（跨进程 JSON 往返、旧版 runtime 两种形态都可能）。
	if ev, ok := data.(wire.AgentDeletedEvent); ok {
		if ev.ID == "" {
			log.Printf("emit: agent.deleted: empty id")
			return "", false
		}
		return ev.ID, true
	}
	m, ok := data.(map[string]any)
	if !ok {
		log.Printf("emit: agent.deleted: unexpected payload type %T", data)
		return "", false
	}
	id, ok := m["id"].(string)
	if !ok {
		log.Printf("emit: agent.deleted: unexpected id type %T", m["id"])
		return "", false
	}
	return id, true
}

func toAgentStatus(data any) (StatusEvent, bool) {
	// 发送端用 wire 类型直接传结构体时走这里（进程内链路），不必再解 map。
	if v, ok := data.(StatusEvent); ok {
		return v, v.ID != "" && v.Status != ""
	}
	m, ok := data.(map[string]any)
	if !ok {
		log.Printf("emit: agent.status: unexpected payload type %T", data)
		return StatusEvent{}, false
	}
	id, _ := m["id"].(string)
	var st string
	switch v := m["status"].(type) {
	case agent.Status:
		st = string(v)
	case string:
		st = v
	default:
		log.Printf("emit: agent.status: unexpected status type %T", m["status"])
	}
	if id == "" || st == "" {
		return StatusEvent{}, false
	}
	busy, _ := m["busy"].(string)
	return StatusEvent{ID: id, Status: st, Busy: busy}, true
}

func toAgentDelta(data any) (DeltaEvent, bool) {
	if v, ok := data.(DeltaEvent); ok {
		return v, v.ID != ""
	}
	m, ok := data.(map[string]any)
	if !ok {
		log.Printf("emit: agent.delta: unexpected payload type %T", data)
		return DeltaEvent{}, false
	}
	id, _ := m["id"].(string)
	delta, _ := m["delta"].(string)
	if id == "" {
		return DeltaEvent{}, false
	}
	return DeltaEvent{ID: id, Delta: delta, ChannelID: getStr(m, "channelId")}, true
}

func toAgentReasoning(data any) (AgentReasoningEvent, bool) {
	if v, ok := data.(AgentReasoningEvent); ok {
		return v, v.ID != "" && v.Reasoning != ""
	}
	m, ok := data.(map[string]any)
	if !ok {
		return AgentReasoningEvent{}, false
	}
	id, _ := m["id"].(string)
	reasoning, _ := m["reasoning"].(string)
	if id == "" || reasoning == "" {
		return AgentReasoningEvent{}, false
	}
	return AgentReasoningEvent{ID: id, Reasoning: reasoning}, true
}

func toApprovalEvent(data any) (ApprovalView, bool) {
	switch v := data.(type) {
	case approval.View:
		return toApprovalView(v), true
	case map[string]any:
		id, _ := v["id"].(string)
		if id == "" {
			return ApprovalView{}, false
		}
		out := ApprovalView{
			ID:            id,
			AgentID:       str(v["agentId"]),
			AgentName:     str(v["agentName"]),
			Tool:          str(v["tool"]),
			Title:         str(v["title"]),
			Detail:        str(v["detail"]),
			Diff:          str(v["diff"]),
			Root:          str(v["root"]),
			Sig:           str(v["sig"]),
			Why:           str(v["why"]),
			RootAgentID:   str(v["rootAgentId"]),
			RootAgentName: str(v["rootAgentName"]),
			ParentID:      str(v["parentId"]),
		}
		// 用 anyToInt64 而不是 .(int64)：桌面与 attach 链路里 payload 经 JSON
		// 往返，数字是 float64，裸断言会静默得到 0。
		out.CreatedAt = anyToInt64(v["createdAt"])
		return out, true
	}
	return ApprovalView{}, false
}

func toApprovalDone(data any) (ApprovalDone, bool) {
	switch v := data.(type) {
	case approval.Done:
		return ApprovalDone{ID: v.ID, Allow: v.Allow, Remember: v.Remember, Project: v.Project, Reason: v.Reason}, v.ID != ""
	case ApprovalDone:
		return v, v.ID != ""
	case map[string]any:
		id, _ := v["id"].(string)
		if id == "" {
			return ApprovalDone{}, false
		}
		out := ApprovalDone{ID: id, Reason: str(v["reason"])}
		out.Allow = asBool(v["allow"])
		out.Remember = asBool(v["remember"])
		out.Project = asBool(v["project"])
		return out, true
	}
	return ApprovalDone{}, false
}

func approvalDoneID(data any) (string, bool) {
	if d, ok := toApprovalDone(data); ok {
		return d.ID, true
	}
	if s, ok := data.(string); ok && s != "" {
		return s, true
	}
	return "", false
}

func asBool(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case string:
		return t == "true" || t == "1"
	default:
		return false
	}
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func toAgentTool(data any) (AgentToolEvent, bool) {
	if v, ok := data.(AgentToolEvent); ok {
		return v, v.ID != "" && v.Tool != "" && v.Phase != ""
	}
	m, ok := data.(map[string]any)
	if !ok {
		return AgentToolEvent{}, false
	}
	id, _ := m["id"].(string)
	tool, _ := m["tool"].(string)
	phase, _ := m["phase"].(string)
	if id == "" || tool == "" || phase == "" {
		return AgentToolEvent{}, false
	}
	status, _ := m["status"].(string)
	content, _ := m["content"].(string)
	callID, _ := m["callId"].(string)
	path, _ := m["path"].(string)
	diff, _ := m["diff"].(string)
	duration := 0
	switch v := m["durationMs"].(type) {
	case float64:
		duration = int(v)
	case int:
		duration = v
	case int64:
		duration = int(v)
	}
	return AgentToolEvent{
		ID: id, CallID: callID, Tool: tool, Phase: phase,
		Status: status, Content: content,
		DurationMS: duration, Path: path, Diff: diff,
	}, true
}

func toFileIntent(data any) (FileIntentEvent, bool) {
	if v, ok := data.(FileIntentEvent); ok {
		return v, v.AgentID != "" && len(v.Paths) > 0
	}
	m, ok := data.(map[string]any)
	if !ok {
		return FileIntentEvent{}, false
	}
	v := FileIntentEvent{}
	v.AgentID, _ = m["agentId"].(string)
	v.AgentName, _ = m["agentName"].(string)
	v.Tool, _ = m["tool"].(string)
	// 同 toApprovalEvent：跨进程时 at 是 float64。
	v.At = anyToInt64(m["at"])
	switch paths := m["paths"].(type) {
	case []string:
		v.Paths = paths
	case []any:
		for _, p := range paths {
			if s, ok := p.(string); ok {
				v.Paths = append(v.Paths, s)
			}
		}
	}
	if v.AgentID == "" || len(v.Paths) == 0 {
		return FileIntentEvent{}, false
	}
	return v, true
}

func toAgentLoop(data any) (AgentLoopEvent, bool) {
	if v, ok := data.(AgentLoopEvent); ok {
		return v, v.ID != "" && v.Kind != ""
	}
	m, ok := data.(map[string]any)
	if !ok {
		return AgentLoopEvent{}, false
	}
	id, _ := m["id"].(string)
	kind, _ := m["kind"].(string)
	if id == "" || kind == "" {
		return AgentLoopEvent{}, false
	}
	// 跨进程时 iter 是 float64，裸 .(int) 会把它变成 0。
	iter := anyToInt(m["iter"])
	reason, _ := m["reason"].(string)
	return AgentLoopEvent{ID: id, Kind: kind, Iter: iter, Reason: reason}, true
}

func toAgentStopped(data any) (AgentStoppedEvent, bool) {
	if v, ok := data.(AgentStoppedEvent); ok {
		return v, v.ID != ""
	}
	m, ok := data.(map[string]any)
	if !ok {
		return AgentStoppedEvent{}, false
	}
	id, _ := m["id"].(string)
	if id == "" {
		return AgentStoppedEvent{}, false
	}
	reason, _ := m["reason"].(string)
	// 跨进程时 iter / used 是 float64。这两个字段是用户看懂
	// 「为什么停」的唯一依据，丢成 0 等于把原因抹掉。
	iter := anyToInt(m["iter"])
	used := anyToInt(m["used"])
	return AgentStoppedEvent{ID: id, Reason: reason, Iter: iter, Used: used}, true
}

func toAgentSteer(data any) (SteerEvent, bool) {
	if v, ok := data.(SteerEvent); ok {
		return v, v.ID != "" && v.Text != ""
	}
	m, ok := data.(map[string]any)
	if !ok {
		log.Printf("emit: agent.steer: unexpected payload type %T", data)
		return SteerEvent{}, false
	}
	id, _ := m["id"].(string)
	intent, _ := m["intent"].(string)
	text, _ := m["text"].(string)
	if id == "" || text == "" {
		return SteerEvent{}, false
	}
	return SteerEvent{ID: id, Intent: intent, Text: text}, true
}

func toAgentMessage(data any) (MessageEvent, bool) {
	if v, ok := data.(MessageEvent); ok {
		return v, v.ID != ""
	}
	m, ok := data.(map[string]any)
	if !ok {
		log.Printf("emit: agent.message: unexpected payload type %T", data)
		return MessageEvent{}, false
	}
	id, _ := m["id"].(string)
	var msg llm.Message
	switch raw := m["message"].(type) {
	case llm.Message:
		msg = raw
	case map[string]any:
		buf, err := json.Marshal(raw)
		if err != nil || json.Unmarshal(buf, &msg) != nil {
			return MessageEvent{}, false
		}
	default:
		return MessageEvent{}, false
	}
	if id == "" {
		return MessageEvent{}, false
	}
	evt := MessageEvent{ID: id, Message: msg}
	// 用 anyToInt：跨进程链路里 token 数是 float64，
	// 裸 .(int) 会静默归零，界面上的用量显示就变成 0。
	evt.TokensIn = anyToInt(m["tokensIn"])
	evt.TokensOut = anyToInt(m["tokensOut"])
	if aside, ok := m["aside"].(bool); ok {
		evt.Aside = aside
	}
	return evt, true
}

func toAgentError(data any) (ErrorEvent, bool) {
	if v, ok := data.(ErrorEvent); ok {
		return v, v.ID != ""
	}
	m, ok := data.(map[string]any)
	if !ok {
		log.Printf("emit: agent.error: unexpected payload type %T", data)
		return ErrorEvent{}, false
	}
	id, _ := m["id"].(string)
	errMsg, _ := m["error"].(string)
	if id == "" {
		return ErrorEvent{}, false
	}
	return ErrorEvent{ID: id, Error: errMsg}, true
}

func toToolStart(data any) (ToolStartEvent, bool) {
	if v, ok := data.(ToolStartEvent); ok {
		return v, true
	}
	m, ok := data.(map[string]any)
	if !ok {
		log.Printf("emit: tool.start: unexpected payload type %T", data)
		return ToolStartEvent{}, false
	}
	return ToolStartEvent{
		ID:      getStr(m, "id"),
		AgentID: getStr(m, "agentId"),
		Tool:    getStr(m, "tool"),
		Target:  getStr(m, "target"),
	}, true
}

// AgentChannelReply 是 agent 回复到频道的事件。
type AgentChannelReply = wire.AgentChannelReply

// toAgentChannelReply 解析 agent.channel.reply 事件。
func toAgentChannelReply(data any) (AgentChannelReply, bool) {
	if v, ok := data.(AgentChannelReply); ok {
		return v, true
	}
	m, ok := data.(map[string]any)
	if !ok {
		log.Printf("emit: agent.channel.reply: unexpected payload type %T", data)
		return AgentChannelReply{}, false
	}
	return AgentChannelReply{
		ChannelID: getStr(m, "channelId"),
		AgentID:   getStr(m, "agentId"),
		AgentName: getStr(m, "agentName"),
		Text:      getStr(m, "text"),
	}, true
}

// notifyBlocked / notifyError 走系统通知中心。
//
// 应用不常在前台，把「有东西在等你」塞在窗口角落的活动流里没人会看到。
// 用系统通知，用户离开应用也能收到；点通知由 mygo 的 OnNotificationClick
// 回到应用（见 main 里的注册）。
// notificationsEnabled 由 main 置为 true；测试里保持 false，避免真弹系统通知。
var notificationsEnabled bool

func notifyBlocked(agentName, reason string) {
	if !notificationsEnabled || agentName == "" {
		return
	}
	if reason == "" {
		reason = "有任务需要你确认"
	}
	n := mygo.NewNotification(mygo.NotificationOptions{
		ID:       "blocked-" + agentName,
		Title:    agentName + " 在等你",
		Body:     reason,
		Group:    "multi-agent-desktop",
		Subtitle: "Agent 需要你的输入才能继续",
	})
	if err := n.Show(); err != nil {
		log.Printf("notification: %v", err)
	}
}

func notifyError(agentName, msg string) {
	if !notificationsEnabled || agentName == "" || msg == "" {
		return
	}
	n := mygo.NewNotification(mygo.NotificationOptions{
		ID:    "error-" + agentName,
		Title: agentName + " 出错了",
		Body:  msg,
		Group: "multi-agent-desktop",
	})
	if err := n.Show(); err != nil {
		log.Printf("notification: %v", err)
	}
}

// emitSpyHook 仅测试用：拿到每条派发往前端的事件名与负载，
// 用来断言「发消息真的产生并派发了回复事件」。
var emitSpyHook func(event string, data any)

// emitSpyMu 保护 emitSpyHook：worker goroutine 读取的同时测试会写入，裸包级变量会被 -race 判为数据竞争。
var emitSpyMu sync.RWMutex

func setEmitSpyHook(fn func(event string, data any)) {
	emitSpyMu.Lock()
	emitSpyHook = fn
	emitSpyMu.Unlock()
}

// emitToWindow 把 agent 事件派发到主窗口；win 为 nil 时只做负载解析（便于测试）。
func emitToWindow(win *mygo.Window, mgr *agent.Manager, chMgr *channel.Manager, event string, data any) {
	emitSpyMu.RLock()
	hook := emitSpyHook
	emitSpyMu.RUnlock()
	if hook != nil {
		hook(event, data)
	}

	if win != nil && !win.IsDestroyed() {
		switch event {
		case "agent.created":
			if v, ok := toAgentCreated(data); ok {
				AgentCreated.Emit(win, v)
			}
		case "agent.profile":
			if v, ok := toAgentCreated(data); ok {
				AgentProfile.Emit(win, v)
			}
		case "agent.config":
			if v, ok := toAgentCreated(data); ok {
				AgentConfig.Emit(win, v)
			}
		case "agent.deleted":
			if v, ok := toAgentDeleted(data); ok {
				if chMgr != nil {
					chMgr.RemoveMember(v)
				}
				AgentDeleted.Emit(win, v)
			}
		case "agent.status":
			if v, ok := toAgentStatus(data); ok {
				AgentStatus.Emit(win, v)
				// 只有「需要你处理」才打扰：进入 blocked 时发系统通知。
				// 其余状态变化在界面上看得到，不值得弹窗。
				if v.Status == string(agent.StatusBlocked) && mgr != nil {
					if a, ok := mgr.Get(v.ID); ok {
						sn := a.Snapshot()
						notifyBlocked(sn.Name, sn.BlockedReason)
					}
				}
			}
		case "agent.delta":
			if v, ok := toAgentDelta(data); ok {
				AgentDelta.Emit(win, v)
			}
		case "agent.message":
			if v, ok := toAgentMessage(data); ok {
				AgentMessage.Emit(win, v)
			}
		case "agent.error":
			if v, ok := toAgentError(data); ok {
				AgentError.Emit(win, v)
				if mgr != nil {
					if a, ok := mgr.Get(v.ID); ok {
						notifyError(a.Snapshot().Name, v.Error)
					}
				}
			}
		case "tool.start":
			if v, ok := toToolStart(data); ok {
				ToolStart.Emit(win, v)
			}
		case "agent.file.intent":
			if v, ok := toFileIntent(data); ok {
				FileIntent.Emit(win, v)
			}
		case "agent.tool":
			if v, ok := toAgentTool(data); ok {
				AgentTool.Emit(win, v)
			}
		case "agent.reasoning":
			if v, ok := toAgentReasoning(data); ok {
				AgentReasoning.Emit(win, v)
			}
		case "agent.loop":
			if v, ok := toAgentLoop(data); ok {
				AgentLoop.Emit(win, v)
			}
		case "agent.stopped":
			if v, ok := toAgentStopped(data); ok {
				AgentStopped.Emit(win, v)
			}
		case "agent.steer":
			if v, ok := toAgentSteer(data); ok {
				AgentSteer.Emit(win, v)
			}
		case "knowledge.changed":
			if n, ok := noteFromEvent(data); ok {
				KnowledgeChanged.Emit(win, n)
			}
		case "knowledge.deleted":
			if id, ok := data.(string); ok {
				KnowledgeDeleted.Emit(win, id)
			}
		case "shell.start":
			if v, ok := data.(ShellEvent); ok {
				ShellStart.Emit(win, v)
			}
		case "shell.output":
			if v, ok := data.(ShellOutputEvent); ok {
				ShellOutput.Emit(win, v)
			}
		case "shell.result":
			if v, ok := data.(ShellResultEvent); ok {
				ShellResult_.Emit(win, v)
			}
		case "llm.config":
			if v, ok := data.(LLMConfig); ok {
				LLMConfigEvt.Emit(win, v)
			}
		case "workdir":
			if v, ok := data.(WorkDirEvent); ok {
				WorkDirEvt.Emit(win, v)
			}
		case "channel.created":
			if v, ok := data.(channel.Channel); ok {
				ChannelCreated.Emit(win, v)
			}
		case "channel.deleted":
			if id, ok := data.(string); ok {
				ChannelDeleted.Emit(win, id)
			}
		case "channel.message":
			if v, ok := data.(channel.Message); ok {
				ChannelMessage.Emit(win, v)
			}
		case "agent.compact":
			// 负载已经是 wire.CompactEvent（runtime_backend 发的）。但跨进程
			// 路径上可能还是 map，统一经 PayloadMap 转一道再解，和
			// toAgentCreated 的快路径同一个思路。
			if mp := wire.PayloadMap(data); mp != nil {
				AgentCompact.Emit(win, wire.CompactEvent{
					ID:      payloadString(mp, "id"),
					Phase:   payloadString(mp, "phase"),
					Text:    payloadString(mp, "text"),
					Summary: payloadString(mp, "summary"),
				})
			}
		case "tool.approval":
			if v, ok := toApprovalEvent(data); ok {
				ToolApproval.Emit(win, v)
			}
		case "tool.approval.done":
			if v, ok := toApprovalDone(data); ok {
				ToolApprovalDone.Emit(win, v)
			}
		case "agent.channel.reply":
			if v, ok := toAgentChannelReply(data); ok {
				// 把 agent 回复写入频道历史
				if chMgr != nil {
					if msg, err := chMgr.AddMessage(v.ChannelID, v.AgentID, v.AgentName, v.Text); err == nil {
						emitChannelMessage(msg, win)
					}
				}
			}
		}
	}
}

// publish 把事件交给会话总线。执行端没有窗口，直接 Emit(nil) 会崩，
// 网页也就收不到这次操作的结果。总线再分给窗口和网页。
func (s *API) publish(event string, data any) {
	if s == nil || s.mgr == nil {
		return
	}
	s.mgr.Emit(event, data)
}

// planRunner 把计划任务接到现有会话队列；只入队 Prompt，不伪造回复，也不自动批准工具。
type planRunner struct{ mgr *agent.Manager }

func (r planRunner) Run(ctx context.Context, task *scheduler.Task) error {
	if task == nil || r.mgr == nil {
		return errors.New("调度任务无效")
	}
	return r.mgr.Prompt(ctx, agent.PromptRequest{AgentID: task.AgentID, Text: task.Prompt})
}

func main() {
	removeStaleBinary()
	cli := parseCLI(os.Args[0], os.Args[1:])
	if cmd := cli.releaseCommand(); cmd != "" {
		os.Exit(runReleaseCommand(cmd))
	}
	// 带了 CLI 专属参数却没 -headless：旧行为是默默进 GUI、挂着不输出，
	// 看起来就是假死。直接报参数错比让人等四十秒好。
	if flag, ok := LooksLikeCLIInvocation(cli, os.Args[1:]); ok {
		fmt.Fprintf(os.Stderr, "参数 %s 只在命令行模式有效，但没给 -headless。\n", flag)
		fmt.Fprintf(os.Stderr, "你是想跑：multi-agent-desktop -headless %s\n", strings.Join(os.Args[1:], " "))
		fmt.Fprintf(os.Stderr, "用 npm run cli 时已自带 -headless，见 npm run cli -- -h。\n")
		os.Exit(2)
	}
	if cli.Help {
		fmt.Print(cliUsage)
		return
	}
	cfg := llm.Config{}
	var mgr *agent.Manager
	var win *mygo.Window
	var api *API
	// gw 由 emit（可能在其它 goroutine 里被回调）读取，在构造阶段写入；
	// 用 atomic.Pointer 消除未同步读写的竞态。未就绪时 Load 返回 nil，
	// emit 安静丢弃事件，不阻塞、不改事件契约。
	var gwHost atomic.Pointer[gwhost.Host]

	// emitter 把 agent 事件转成 MyGo Event 发给前端
	var chMgr *channel.Manager
	emit := func(event string, data any) {
		if api != nil && api.bot != nil && (event == "agent.tool" || event == "agent.delta" || event == "agent.reasoning") {
			switch event {
			case "agent.tool":
				api.bot.NoteTool(data)
			case "agent.reasoning":
				api.bot.NoteReasoning(data)
			default:
				api.bot.NoteDelta(data)
			}
		}
		// 子任务进度写进父会话那张卡。没这条转发时 NoteSubtask 永远不会被调到，
		// 飞书里只会看到「派给 2 个子任务」然后一直停在「正在处理」。
		if api != nil && api.bot != nil && event == "agent.subtask" {
			api.bot.NoteSubtask(data)
		}
		if api != nil && api.bot != nil && event == "tool.approval" {
			if v, ok := toApprovalEvent(data); ok {
				detail := v.Detail
				if who := strings.TrimSpace(v.AgentName); who != "" {
					prefix := "申请方：" + who
					if v.RootAgentName != "" && v.RootAgentID != "" && v.RootAgentID != v.AgentID {
						prefix += "（属于主会话 " + v.RootAgentName + "）"
					}
					if detail != "" {
						detail = prefix + "\n" + detail
					} else {
						detail = prefix
					}
				}
				if w := strings.TrimSpace(v.Why); w != "" {
					if detail != "" {
						detail = w + "\n\n" + detail
					} else {
						detail = w
					}
				}
				api.bot.Ask(feishu.Ask{
					ID: v.ID, AgentID: v.AgentID, Tool: v.Tool, Title: v.Title, Detail: detail,
				})
			}
		}
		if api != nil && api.bot != nil && event == "tool.approval.done" {
			if id, ok := approvalDoneID(data); ok {
				api.bot.CloseAsk(id)
			}
		}
		// 全事件桥接给内嵌网关；渠道归属/是否回复由 Service 侧过滤。
		// 网关尚未就绪时安静丢弃，不阻塞 emit。
		if h := gwHost.Load(); h != nil {
			h.OnAgentEvent(event, data)
		}
		if h := cliIO.Load(); h != nil {
			h.write(event, data)
		}
		// agent.message 旁路进记忆库；异步、去重、限流，不阻塞 emit。
		if memBridge != nil {
			memBridge.OnAgentEvent(event, data)
		}
		emitToWindow(win, mgr, chMgr, event, data)
	}

	// 持久化到用户数据目录
	dataDir := mustDataDir()
	_ = os.MkdirAll(dataDir, 0o755)
	llm.UseQoderStore(filepath.Join(dataDir, "qoder-auth.json"))

	// 会话事件日志：单文件 SQLite，生命周期跟随桌面。打不开只降级，不阻断启动。
	if ms, memErr := memory.Open(filepath.Join(dataDir, "memory.db")); memErr != nil {
		log.Printf("memory: open failed: %v", memErr)
	} else {
		memStore = ms
		memBridge = memory.NewBridge(ms, memory.BridgeOptions{})
	}

	// 应用级设置（含 API Key）：独立配置文件，0600 权限，
	// 与 sessions.db 的会话历史分离，避免每次对话都重写凭据。
	settings, err := config.Open(filepath.Join(dataDir, config.FileName))
	if err != nil {
		log.Printf("load settings: %v", err)
		settings, _ = config.Open("") // 降级为内存配置，应用仍可启动
	}

	effective := config.ApplyEnv(settings.Get())
	builtin.SetSearch(builtin.SearchSettings{Provider: effective.Search.Provider, APIKey: effective.Search.APIKey})
	proc.SetDefaultTimeout(time.Duration(effective.CommandTimeoutMs) * time.Millisecond)
	if len(effective.Providers) == 0 && effective.LLM.Provider != "" {
		effective.Providers = []llm.Config{effective.LLM}
	}
	_ = settings.SetLLM(effective.LLM)

	if local, ok := llm.LocalQoder(); ok && !providerHasKey(effective.Providers, "qoder") {
		local.Model = ""
		if saved, err := settings.UpsertProvider(local); err != nil {
			log.Printf("save qoder login: %v", err)
		} else {
			effective.Providers = saved
		}
	}
	effective.LLM, effective.Providers = withoutRemovedLocalProviders(effective.LLM, effective.Providers)
	if err := settings.SetProviders(effective.Providers); err != nil {
		log.Printf("persist providers: %v", err)
	}
	_ = settings.SetLLM(effective.LLM)

	cfg = effective.LLM
	mgr = agent.NewManager(cfg, emit)
	mgr.SetMemory(memStore)
	mgr.SetWorktreeMode(effective.Worktree.ModeOrDefault())

	// 计划调度：任务持久化在桌面数据目录，30s 心跳；初始化失败只降级，不阻断桌面。
	if svc, planErr := scheduler.NewService(scheduler.Config{
		Path: filepath.Join(dataDir, "schedules.json"),
		AgentExists: func(id string) bool {
			_, ok := mgr.Get(id)
			return ok
		},
		Runner: planRunner{mgr: mgr},
	}); planErr != nil {
		log.Printf("scheduler: init failed: %v", planErr)
	} else {
		planSvc = svc
	}
	// 全局并发上限：每个会话跑起来就是一条模型流 + 一棵可能的工作树，
	// 不限量时一次 delegate 就能把机器拖死。测试不调这个，保持不限。
	mgr.SetMaxConcurrent(3)
	// 写操作审批与审计：生产路径必须有，测试里不装就是放行。
	center := approval.New(func(event string, data any) { emit(event, data) })
	center.SetProjectStore(approval.NewProjectStore(filepath.Join(dataDir, "project-allow.json")))
	mgr.SetApprovals(center)
	mgr.SetAudit(audit.Open(filepath.Join(dataDir, "audit.jsonl")))
	mgr.SetProviders(effective.Providers)
	// Qoder 的 access token 会自动刷新。刷新后把新 Key 写回已保存的厂商配置，
	// 否则 config 里长期躺着旧 Key，连接页和实际执行看到的是两把不同的 Key。
	llm.SetQoderRefreshHook(func(access string) {
		if access == "" {
			return
		}
		prev, ok := mgr.SavedProvider("qoder")
		if !ok || prev.APIKey == access || strings.HasPrefix(prev.APIKey, "pt-") {
			return
		}
		prev.APIKey = access
		if settings != nil {
			if saved, err := settings.UpsertProvider(prev); err == nil {
				mgr.SetProviders(saved)
				return
			}
		}
		mgr.SetProviders(upsertProviderList(mgr.Providers(), prev))
	})
	workDir := defaultWorkDir(dataDir)
	if effective.WorkDir != "" && !workdir.TooBroad(effective.WorkDir) {
		workDir = effective.WorkDir
	}
	stayInAppDir()
	runner := pty.NewRunner(workDir)
	mgr.SetWorkDir(workDir)
	channels := channel.NewManager()
	chMgr = channels

	if cli.Executor {
		if gatewayAlive(gatewayBase()) {
			log.Printf("执行端已在 %s", gatewayAddr())
			os.Exit(0)
		}
		holder, err := feishu.AcquireHub(filepath.Join(dataDir, "executor.lock"))
		if err != nil {
			log.Printf("执行端已经有了：%v", err)
			os.Exit(0)
		}
		executorLock = holder
	} else if attachableUI(cli) {
		if err := ensureDetachedExecutor(); err != nil {
			log.Printf("独立执行端没起来，这个进程暂时自己承担：%v", err)
		}
	}
	if cli.Headless && !cli.Executor && gatewayAlive(gatewayBase()) {
		cliRemote = newRemoteRuntime(gatewayBase())
		log.Printf("执行端在 %s，终端只作界面，退出不会停掉它", gatewayAddr())
	}
	if !cli.Headless && !cli.Executor && os.Getenv("MYGO_GENERATE") == "" && gatewayAlive(gatewayBase()) {
		desktopRemote = true
		log.Printf("执行端在 %s，这个窗口只作界面，退出不会停掉它", gatewayAddr())
	}
	var img string
	if cliRemote == nil && !desktopRemote {
		if err := os.MkdirAll(dataDir, 0755); err == nil {
			img = filepath.Join(dataDir, "images")
			_ = os.MkdirAll(img, 0o755)
			mgr.SetImageDir(img)
			// 工具输出原文：折叠后靠它还原，所以必须和会话数据在一起。
			mgr.SetObservDir(filepath.Join(dataDir, "observ"))
			if err := mgr.SetStore(filepath.Join(dataDir, "agents.json")); err != nil {
				log.Printf("load agents: %v", err)
			}
			// 会话读回来之后，把落盘的权限档装回审批中心。
			// 不做这一步，用户上次选的「自动」就白选了。
			migrateRemovedLocalSessions(mgr)
			mgr.RestorePermissions()
			seedRememberedChoices(settings, mgr)

			// 外部 MCP Server：后台拉起。首次 uv 可能要装依赖（几十秒），
			// 所以不能阻塞启动；失败只记进状态，不影响应用起不来。
			mcpMgr := mcp.NewManager()
			mgr.SetMCP(mcpMgr)
			initWD, _ := os.Getwd()
			mcpServers := discoverEcosystemMCPServers(initWD, toMCPServers(effective.MCP.Servers), effective.ImportExternalMCP)
			if feishuConfigured(settings) {
				mcpServers = withoutFeishuMCP(mcpServers)
			}
			if len(mcpServers) > 0 {
				markDone := mcpMgr.BeginStart()
				go func() {
					defer markDone()
					if feishuConfigured(settings) {
						hydrateFeishuCredsBeforeMCP(context.Background(), settings)
					}
					mcpMgr.StartAll(context.Background(), mcpServers)
					log.Printf("mcp 就绪：%s", mcpMgr.Describe())
				}()
			} else if feishuConfigured(settings) {
				go hydrateFeishuCredsBeforeMCP(context.Background(), settings)
			}
			if err := channels.SetStore(filepath.Join(dataDir, "channels.json")); err != nil {
				log.Printf("load channels: %v", err)
			}
		}
	}

	// 知识库：不在创建时整库注入。会话挂上笔记后，当轮系统提示只带这些笔记。
	var kbStore knowledge.Store
	if kb, err := knowledge.NewFileStore(filepath.Join(dataDir, "knowledge.jsonl")); err != nil {
		log.Printf("load knowledge: %v", err)
	} else {
		kbStore = kb
	}
	if kbStore == nil {
		kbStore = knowledge.NewMemoryStore()
	}
	mgr.SetKnowledge(&knowledgeProvider{store: kbStore})
	if sk, err := skill.NewStore(filepath.Join(dataDir, "skills")); err != nil {
		log.Printf("load skills: %v", err)
	} else {
		skillStore = sk
		mgr.SetSkills(sk)
	}
	mgr.SetExternalSkills(effective.ImportExternalSkills)
	mgr.SetExternalMCP(effective.ImportExternalMCP)
	mgr.SetPluginTools(func(workDir, agentID string) []tool.Tool {
		pm := plugin.NewManager()
		_ = pm.Load(plugin.DefaultGlobalDir(), plugin.WorkspacePluginDir(workDir))
		return pm.Tools(workDir, agentID)
	})
	mgr.SetExtraTools(func(string, string) []tool.Tool {
		if !feishuConfigured(settings) {
			return nil
		}
		return feishu.AgentTools(feishuAccountBook{settings})
	})

	api = &API{mgr: mgr, runner: runner, channels: channels, kb: kbStore, settings: settings, imageDir: img}
	runtimeAPI = api
	roster := &channelFeed{ch: channels, api: api}
	mgr.SetChannels(roster)
	cliSettings = settings
	// 界面不接过会话。执行端退出后由 ensureDetachedExecutor 再拉起同一个独立进程。
	if cli.Headless && cliRemote == nil {
		_ = listenGateway(api, mgr, dataDir, &gwHost)
	}
	if !cli.Headless && desktopRemote {
		go watchExecutor()
	}
	if !cli.Headless && !desktopRemote {
		if feishuConfigured(settings) {
			attachFeishuHub(api, dataDir)
			api.syncFeishu()
		}

		// 内嵌网关：桌面进程直接挂 HTTP/SSE。初始化或监听失败只记日志，
		// 绝不能阻断桌面启动；失败时网关指针为 nil，前端显示「未启用」。
		_ = listenGateway(api, mgr, dataDir, &gwHost)

		// 心跳在窗口创建前启动；任务只入队 Prompt，仍走现有审批与队列。
		if planSvc != nil {
			planSvc.Start(context.Background(), 30*time.Second)
		}
	}

	if cli.Headless {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
		if cli.Executor {
			if feishuConfigured(settings) {
				attachFeishuHub(api, dataDir)
				api.syncFeishu()
			}
			log.Printf("执行端在 %s。关掉桌面或终端都不会停掉这里", gatewayAddr())
			<-ctx.Done()
			stop()
			shutdownRuntime(api, mgr, gwHost.Load())
			return
		}
		err := runCLI(ctx, settings, mgr, cli)
		stop()
		shutdownRuntime(api, mgr, gwHost.Load())
		if err != nil && !errors.Is(err, context.Canceled) {
			var exitErr *cliExitError
			if errors.As(err, &exitErr) {
				os.Exit(exitErr.ExitCode())
			}
			log.Fatal(err)
		}
		return
	}

	mygo.Bind(api)

	mygo.App.OnQuit(func() {
		shutdownRuntime(api, mgr, gwHost.Load())
	})

	// 不在启动时申请通知授权。系统通知会弹出「通知」权限，
	// 而阻塞和报错已经在界面里可见。

	mygo.App.WhenReady(func() {
		win = continueDesktop(false, api)
	})

	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}

// listenGateway 让本进程成为执行端。地址已被占用就保持界面，不再绑第二次。
func listenGateway(api *API, mgr *agent.Manager, dataDir string, gwHost *atomic.Pointer[gwhost.Host]) error {
	if api == nil || mgr == nil || gwHost == nil {
		return errors.New("gateway: missing deps")
	}
	host, gwErr := gwhost.New(gwhost.Deps{
		Manager:   mgr,
		Approvals: mgr.Approvals(),
		DataDir:   dataDir,
		Invoke:    gateway.RPCInvoker(api),
	})
	if gwErr != nil {
		log.Printf("gateway: init failed: %v", gwErr)
		return gwErr
	}
	err := host.Start(gatewayAddr(), os.Getenv("MAD_GATEWAY_TOKEN"))
	if err != nil {
		log.Printf("gateway: listen %s failed: %v", gatewayAddr(), err)
	} else {
		log.Printf("gateway: listening on %s", gatewayAddr())
	}
	gwHost.Store(host)
	api.gw = gwHost.Load()
	return err
}

func watchExecutor() {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for range t.C {
		if gatewayAlive(gatewayBase()) {
			continue
		}
		if err := ensureDetachedExecutor(); err != nil {
			log.Printf("执行端还没回来：%v", err)
			continue
		}
		log.Printf("执行端已重新拉起，这个窗口仍然只是界面")
	}
}

// attachFeishuHub 只在执行端调用。已经有执行端时，这边不拨飞书。
func attachFeishuHub(api *API, dataDir string) {
	holdFeishuHub(api, dataDir, feishu.DefaultLockPath())
}

// holdFeishuHub 拿到长连接锁才拨号。锁在别的进程（通常是已经打开的终端）上时不连，
// 避免两个进程同时收同一条飞书消息。
func holdFeishuHub(api *API, dataDir, lockPath string) {
	if api == nil {
		return
	}
	holder, err := feishu.AcquireHub(lockPath)
	if err != nil {
		log.Printf("feishu: %v", err)
		return
	}
	api.feishuHold = holder
	api.bot = feishu.NewHub(feishuRuntimeHooks(api))
	api.bot.SetLog(filepath.Join(dataDir, "feishu-rooms.json"))
}

func openDesktopWindow(api *API) *mygo.Window {
	return openDesktopWindowAt(api, "/")
}

func openDesktopWindowAt(api *API, url string) *mygo.Window {
	if url == "" {
		url = "/"
	}
	w := mygo.NewWindow(mygo.WindowOptions{
		Title:           "Multi-Agent Desktop",
		Width:           1200,
		Height:          800,
		MinWidth:        800,
		MinHeight:       600,
		BackgroundColor: "#0a0c10",
		StateKey:        "main",
		URL:             url,
	})
	if api != nil {
		api.win = w
	}
	// 页面用不到摄像头、麦克风和定位。不挂这个回调时，
	// WebView 对应用自己的页面默认放行，安装后就会弹这些权限。
	denyPagePermissions(w)
	w.Page().OnDidFailLoad(func(e *mygo.LoadError) {
		log.Printf("页面没有打开：%s (%d) %s", e.URL, e.Code, e.Description)
	})
	return w
}

func denyPagePermissions(w *mygo.Window) {
	if w == nil {
		return
	}
	p := w.Page()
	if p == nil {
		return
	}
	p.SetPermissionHandler(func(mygo.PermissionRequest) bool { return false })
}

// defaultWorkDir 是没指定项目时的工作目录，落在应用自己的数据目录里。
// 不用用户主目录：从主目录跑命令会碰到桌面、文稿、下载，每处各弹一次权限。
func defaultWorkDir(dataDir string) string {
	dir := filepath.Join(dataDir, "workspace")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return dataDir
	}
	return dir
}

// stayInAppDir 在进程停在 / 或主目录时切到应用数据目录。
// 开发时工作目录是源码树，保持不动，过期检查才能看到 .go 文件。
func stayInAppDir() {
	wd, err := os.Getwd()
	if err == nil && sourceTree(wd) {
		return
	}
	if err == nil && wd != "" && wd != "/" && wd != "." && !workdir.TooBroad(wd) {
		return
	}
	_ = os.Chdir(mustDataDir())
}

func mustHome() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return "."
	}
	return home
}

// mcpBinRunnable 报告 bin 目录里的 -mcp 文件能不能当入口程序用。
//
// Unix 上看执行位；Windows 没有执行位这个概念，os.Stat 对普通 .exe/.bat
// 一律返回 0，按位判会把所有本机 MCP 全部当成不可执行而默默跳过。
func mcpBinRunnable(fi os.FileInfo) bool {
	if fi == nil || fi.IsDir() {
		return false
	}
	if runtime.GOOS == "windows" {
		return true
	}
	return fi.Mode()&0o111 != 0
}

// mustDataDir 返回用户数据目录（跨平台）。
func mustDataDir() string {
	home := mustHome()
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "multi-agent-desktop")
	case "windows":
		appdata := os.Getenv("APPDATA")
		if appdata == "" {
			appdata = filepath.Join(home, "AppData", "Roaming")
		}
		return filepath.Join(appdata, "multi-agent-desktop")
	default: // linux
		xdg := os.Getenv("XDG_DATA_HOME")
		if xdg == "" {
			xdg = filepath.Join(home, ".local", "share")
		}
		return filepath.Join(xdg, "multi-agent-desktop")
	}
}

// knowledgeProvider 把 knowledge.Store 适配成 agent.KnowledgeProvider，
// 让 agent 包不依赖具体存储实现。
type knowledgeProvider struct {
	store knowledge.Store
}

// maxKnowledgeLines 限制注入的全局笔记条数，避免 system prompt 无限膨胀。
const maxKnowledgeLines = 8

func (k *knowledgeProvider) NotesForSystemPrompt() []string {
	if k == nil || k.store == nil {
		return nil
	}
	notes := k.store.Query(knowledge.Query{Scope: "", Limit: maxKnowledgeLines})
	if len(notes) == 0 {
		return nil
	}
	out := make([]string, 0, len(notes))
	for _, n := range notes {
		title := n.Title
		if title == "" {
			title = n.ID
		}
		if body := strings.TrimSpace(n.Body); body != "" {
			out = append(out, title+": "+body)
		} else {
			out = append(out, title)
		}
	}
	return out
}

// View 实现 agent.KnowledgeProvider 接口。
//
// 返回 wire.KnowledgeNoteEvent 而不是 map：这个返回值直接就是
// knowledge.changed 的负载，以前用 map 时发送端与前端各写一份 key，
// 改字段漏一边不报错。
func (k *knowledgeProvider) SaveNote(title, body string, tags []string) (wire.KnowledgeNoteEvent, error) {
	if k == nil || k.store == nil {
		return wire.KnowledgeNoteEvent{}, fmt.Errorf("知识库未初始化")
	}
	saved, err := k.store.Upsert(knowledge.Note{Title: title, Body: body, Tags: tags, Source: "manual"})
	if err != nil {
		return wire.KnowledgeNoteEvent{}, err
	}
	return noteToWire(saved), nil
}

func (k *knowledgeProvider) UpdateNote(edit agent.NoteEdit) (wire.KnowledgeNoteEvent, error) {
	if k == nil || k.store == nil {
		return wire.KnowledgeNoteEvent{}, fmt.Errorf("知识库未初始化")
	}
	id := strings.TrimSpace(edit.ID)
	if id == "" {
		return wire.KnowledgeNoteEvent{}, fmt.Errorf("缺少笔记 id")
	}
	var found knowledge.Note
	ok := false
	for _, n := range k.store.Query(knowledge.Query{}) {
		if n.ID == id {
			found = n
			ok = true
			break
		}
	}
	if !ok {
		return wire.KnowledgeNoteEvent{}, fmt.Errorf("没有这条笔记")
	}
	if edit.SetTitle {
		found.Title = strings.TrimSpace(edit.Title)
	}
	if edit.SetBody {
		found.Body = strings.TrimSpace(edit.Body)
	}
	if edit.SetTags {
		found.Tags = edit.Tags
	}
	if strings.TrimSpace(found.Title) == "" || strings.TrimSpace(found.Body) == "" {
		return wire.KnowledgeNoteEvent{}, fmt.Errorf("标题和正文不能空")
	}
	saved, err := k.store.Upsert(found)
	if err != nil {
		return wire.KnowledgeNoteEvent{}, err
	}
	return noteToWire(saved), nil
}

func (k *knowledgeProvider) DeleteNote(id string) error {
	if k == nil || k.store == nil {
		return fmt.Errorf("知识库未初始化")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("缺少笔记 id")
	}
	if !k.store.Delete(id) {
		return fmt.Errorf("没有这条笔记")
	}
	return nil
}

func (k *knowledgeProvider) ListNotes() []map[string]any {
	if k == nil || k.store == nil {
		return nil
	}
	notes := k.store.Query(knowledge.Query{})
	out := make([]map[string]any, 0, len(notes))
	for _, n := range notes {
		w := noteToWire(n)
		out = append(out, map[string]any{
			"id": w.ID, "title": w.Title, "body": w.Body, "tags": w.Tags,
			"scope": w.Scope, "source": w.Source, "at": w.At, "updatedAt": w.UpdatedAt,
		})
	}
	return out
}

func noteToWire(n knowledge.Note) wire.KnowledgeNoteEvent {
	return wire.KnowledgeNoteEvent{
		ID:        n.ID,
		Title:     n.Title,
		Body:      n.Body,
		Tags:      n.Tags,
		Scope:     string(n.Scope),
		Source:    n.Source,
		At:        n.At,
		UpdatedAt: n.UpdatedAt,
	}
}

func noteFromEvent(data any) (knowledge.Note, bool) {
	buf, err := json.Marshal(data)
	if err != nil {
		return knowledge.Note{}, false
	}
	var n knowledge.Note
	if json.Unmarshal(buf, &n) != nil || n.ID == "" {
		return knowledge.Note{}, false
	}
	return n, true
}

// View 只返回本会话已挂上的笔记目录（标题 + 来源 + 标签），不返回正文，也不倾倒全库。
// 没有挂上任何笔记时返回空。budget 参数保留是为了接口稳定，目录本身很短，不再按字符预算裁剪。
func (k *knowledgeProvider) View(agentID, role string, knowledgeIDs []string, recentText string, budget int) (string, []string) {
	if k == nil || k.store == nil || len(knowledgeIDs) == 0 {
		return "", nil
	}
	want := make(map[string]struct{}, len(knowledgeIDs))
	order := make([]string, 0, len(knowledgeIDs))
	seenWant := map[string]bool{}
	for _, id := range knowledgeIDs {
		if id == "" || seenWant[id] {
			continue
		}
		seenWant[id] = true
		want[id] = struct{}{}
		order = append(order, id)
	}
	if len(order) == 0 {
		return "", nil
	}
	index := map[string]knowledge.Note{}
	for _, n := range k.store.Query(knowledge.Query{}) {
		if _, ok := want[n.ID]; ok {
			index[n.ID] = n
		}
	}
	var picked []knowledge.Note
	for _, id := range order {
		if n, ok := index[id]; ok {
			picked = append(picked, n)
		}
	}
	if len(picked) == 0 {
		return "", nil
	}
	const catalogLimit = 20
	ids := make([]string, 0, len(picked))
	for i, n := range picked {
		if i >= catalogLimit {
			break
		}
		ids = append(ids, n.ID)
	}
	return knowledge.Catalog(picked, catalogLimit), ids
}

// SkillView 是界面上的一条技能。正文只在打开时取。
type SkillView struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Body        string `json:"body,omitempty"`
	Scope       string `json:"scope,omitempty"`
	Source      string `json:"source,omitempty"`
	Path        string `json:"path,omitempty"`
	UpdatedAt   int64  `json:"updatedAt"`
}

// Capability 是一条能力：工具或技能，以及它现在能不能用。
type Capability struct {
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	Detail string `json:"detail"`
	Ready  bool   `json:"ready"`
	Why    string `json:"why,omitempty"`
}

// KeepAwakeState 是设置页「保持唤醒」开关的状态。
type KeepAwakeState struct {
	On bool `json:"on"`
}

// KeepAwake 开启「保持唤醒」：阻止系统自动休眠并保持屏幕常亮。
// 该能力默认关闭，因为它显著影响电池续航，必须由用户在设置里显式打开。
// 幂等：重复调用只保留一个系统级断言，不会叠加。
func (a *API) KeepAwake() KeepAwakeState {
	a.keepAwakeMu.Lock()
	defer a.keepAwakeMu.Unlock()
	if a.keepAwakeOff == nil {
		a.keepAwakeOff = mygo.Power.KeepAwake("设置里开启了保持唤醒", true)
	}
	return KeepAwakeState{On: a.keepAwakeOff != nil}
}

// StopAwake 关闭「保持唤醒」并释放系统断言，进程本身继续运行不受影响。
func (a *API) StopAwake() KeepAwakeState {
	a.keepAwakeMu.Lock()
	off := a.keepAwakeOff
	a.keepAwakeOff = nil
	a.keepAwakeMu.Unlock()
	if off != nil {
		off()
	}
	return KeepAwakeState{On: false}
}

// KeepAwakeStatus 返回开关当前状态，供设置页打开时对齐 UI（不改变任何状态）。
func (a *API) KeepAwakeStatus() KeepAwakeState {
	a.keepAwakeMu.Lock()
	defer a.keepAwakeMu.Unlock()
	return KeepAwakeState{On: a.keepAwakeOff != nil}
}

// toMCPServers 把设置里的 server 列表转成 mcp 包的配置。
//
// 两处结构刻意保持一致（JSON 字段名相同），这里只做一次显式转换，
// 而不是让 config 包去依赖 mcp 包。
func toMCPServers(in []config.MCPServer) []mcp.ServerConfig {
	out := make([]mcp.ServerConfig, 0, len(in))
	for _, s := range in {
		out = append(out, mcp.ServerConfig{
			Name:      s.Name,
			Command:   s.Command,
			Args:      s.Args,
			Env:       s.Env,
			Dir:       s.Dir,
			TimeoutMS: s.TimeoutMS,
		})
	}
	return out
}

func withoutFeishuMCP(list []mcp.ServerConfig) []mcp.ServerConfig {
	out := make([]mcp.ServerConfig, 0, len(list))
	for _, s := range list {
		name := strings.ToLower(strings.TrimSpace(s.Name))
		if name == "feishu" || name == "feishu-mcp" || strings.Contains(name, "feishu") {
			continue
		}
		out = append(out, s)
	}
	return out
}

func discoverEcosystemMCPServers(cwd string, base []mcp.ServerConfig, includeForeign bool) []mcp.ServerConfig {
	out := make([]mcp.ServerConfig, 0, len(base)+4)
	seenName := make(map[string]bool)
	seenBin := make(map[string]bool)

	register := func(cfg mcp.ServerConfig) {
		name := strings.TrimSpace(cfg.Name)
		cmd := strings.TrimSpace(cfg.Command)
		if name == "" || cmd == "" {
			return
		}
		key := strings.ToLower(name)
		binBase := strings.ToLower(filepath.Base(cmd))
		if seenName[key] {
			return
		}
		if binBase != "uv" && binBase != "npx" && binBase != "node" && binBase != "python" && binBase != "python3" && seenBin[binBase] {
			return
		}
		seenName[key] = true
		seenBin[binBase] = true
		if cfg.TimeoutMS <= 0 {
			cfg.TimeoutMS = 20000
		}
		out = append(out, cfg)
	}

	for _, s := range base {
		register(s)
	}

	home := mustHome()
	var jsonFiles []string
	if strings.TrimSpace(cwd) != "" {
		jsonFiles = append(jsonFiles,
			filepath.Join(cwd, ".mcp.json"),
			filepath.Join(cwd, ".cursor", "mcp.json"),
		)
	}
	jsonFiles = append(jsonFiles, filepath.Join(home, ".multi-agent-desktop", "mcp.json"))
	if includeForeign {
		jsonFiles = append(jsonFiles,
			filepath.Join(home, ".cursor", "mcp.json"),
			filepath.Join(home, ".claude.json"),
		)
	}

	for _, jf := range jsonFiles {
		raw, err := os.ReadFile(jf)
		if err != nil || len(raw) == 0 {
			continue
		}
		var doc struct {
			MCPServers map[string]struct {
				Command  string            `json:"command"`
				Args     []string          `json:"args"`
				Env      map[string]string `json:"env"`
				Cwd      string            `json:"cwd"`
				Disabled bool              `json:"disabled"`
			} `json:"mcpServers"`
		}
		if json.Unmarshal(raw, &doc) != nil || len(doc.MCPServers) == 0 {
			continue
		}
		for name, entry := range doc.MCPServers {
			if entry.Disabled || strings.TrimSpace(entry.Command) == "" {
				continue
			}
			register(mcp.ServerConfig{
				Name:    name,
				Command: entry.Command,
				Args:    entry.Args,
				Env:     entry.Env,
				Dir:     entry.Cwd,
			})
		}
	}

	binDirs := []string{filepath.Join(home, ".multi-agent-desktop", "bin")}
	if includeForeign {
		binDirs = append(binDirs, filepath.Join(home, "bin"))
	}
	for _, binDir := range binDirs {
		ents, err := os.ReadDir(binDir)
		if err != nil {
			continue
		}
		for _, e := range ents {
			if e.IsDir() || !strings.HasSuffix(e.Name(), "-mcp") {
				continue
			}
			full := filepath.Join(binDir, e.Name())
			fi, serr := os.Stat(full)
			if serr != nil || fi.IsDir() || !mcpBinRunnable(fi) {
				continue
			}
			shortName := strings.TrimSuffix(e.Name(), "-mcp")
			register(mcp.ServerConfig{
				Name:    shortName,
				Command: full,
			})
		}
	}
	return out
}
