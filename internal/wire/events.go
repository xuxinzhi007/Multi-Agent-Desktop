// Package wire 定义 agent 事件总线的负载类型。
//
// 为什么单独一个包：internal/agent 通过 Emitter 往外发事件，根包（package main）
// 再把它们解回强类型。结构体原先都定义在 package main 里，而 internal/agent
// 无法导入 main——于是发送端只能塞 map[string]any，接收端再手工拆回来。
// 结果是给一个事件加字段要改三处（map 字面量、结构体、解码器），
// 漏改任何一处都不报错，只静默丢数据。
//
// 放到 wire 之后，发送端和接收端共享同一份类型定义，编译器能兜住漏改。
//
// 边界：本包只允许依赖 internal/llm（MessageEvent 带 llm.Message）。
// 不得导入 internal/agent——agent 会导入本包，那会成环。
// 这也是 AgentView 留在 package main 的原因：它带 *agent.ACPConfig。
package wire

import (
	"encoding/json"

	"multi-agent-desktop/internal/llm"
)

// ApprovalView 是一张等待用户决定的写操作卡片。
type ApprovalView struct {
	ID        string `json:"id"`
	AgentID   string `json:"agentId"`
	AgentName string `json:"agentName"`
	Tool      string `json:"tool"`
	Title     string `json:"title"`
	Detail    string `json:"detail"`
	Diff      string `json:"diff,omitempty"`
	CreatedAt int64  `json:"createdAt"`
	// Root 是这次调用命中的工作区根；「以后都允许」按 工具 + 这个根 记忆。
	Root string `json:"root,omitempty"`
	// Sig 是 bash 的命令族签名；文件工具为空。
	Sig string `json:"sig,omitempty"`
	// Why 说明为什么现在要问（当前权限档 + 这次为什么不能自动放行）。
	Why string `json:"why,omitempty"`
	// RootAgentID / RootAgentName 是申请方所属的根会话；子会话申请时与 AgentID 不同。
	RootAgentID   string `json:"rootAgentId,omitempty"`
	RootAgentName string `json:"rootAgentName,omitempty"`
	ParentID      string `json:"parentId,omitempty"`
}

// ApprovalDone 是一张审批卡已经有结果。
type ApprovalDone struct {
	ID       string `json:"id"`
	Allow    bool   `json:"allow"`
	Remember bool   `json:"remember,omitempty"`
	Project  bool   `json:"project,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// StatusEvent 是 agent 状态变化。
type StatusEvent struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	// Busy 非空时，这个会话正在该群里回答。
	Busy string `json:"busy,omitempty"`
}

// ToolStartEvent 是工具调用开始。
type ToolStartEvent struct {
	ID      string `json:"id"`
	AgentID string `json:"agentId"`
	Tool    string `json:"tool"`
	Target  string `json:"target"`
}

// AgentReasoningEvent 是思考模式这一轮的推理文本。
type AgentReasoningEvent struct {
	ID        string `json:"id"`
	Reasoning string `json:"reasoning"`
}

// FileIntentEvent 是一次写操作的意图（审批已通过、尚未落盘）。
type FileIntentEvent struct {
	AgentID   string   `json:"agentId"`
	AgentName string   `json:"agentName"`
	Tool      string   `json:"tool"`
	Paths     []string `json:"paths"`
	At        int64    `json:"at"`
}

// AgentToolEvent 是一次 loop 内工具调用的开始或结束。
type AgentToolEvent struct {
	ID      string `json:"id"`
	CallID  string `json:"callId,omitempty"`
	Tool    string `json:"tool"`
	Phase   string `json:"phase"` // start | end
	Status  string `json:"status,omitempty"`
	Content string `json:"content,omitempty"`
	// DurationMS / Path / Diff 只有 end 阶段有：CLI 用它显示耗时与改动。
	DurationMS int    `json:"durationMs,omitempty"`
	Path       string `json:"path,omitempty"`
	Diff       string `json:"diff,omitempty"`
}

// AgentLoopEvent 是循环的一次结局（done / stopped / failed），
// 另兼作上下文用量上报（kind=ctx）。
//
// kind=ctx 那几个字段复用了同一个事件名而不是新开一种：前端订阅表
// 只认已有的十几种，多一种就多一处要同步（runtime_backend.go:117 注释）。
//
// promptTokens / cachedReadTokens / ctxUsed / ctxLimit / ctxBudget 是从
// internal/agent 实际 emit 点审计出来的，第一版结构体漏了，
// 改强类型时会静默丢掉。
type AgentLoopEvent struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	// Iter 加 omitempty：runtime_backend 的 kind=ctx 事件本来就不带 iter，
	// 不加的话线上会多出一个 iter:0，前端分不清「第 0 轮」和「没这一项」。
	Iter   int    `json:"iter,omitempty"`
	Reason string `json:"reason,omitempty"`
	// 以下两个只有 kind=done 有：这一轮烧了多少 token、命中多少缓存。
	PromptTokens     int `json:"promptTokens,omitempty"`
	CachedReadTokens int `json:"cachedReadTokens,omitempty"`
	// 以下三个只有 kind=ctx 有：上下文占用。
	CtxUsed   int    `json:"ctxUsed,omitempty"`
	CtxLimit  int    `json:"ctxLimit,omitempty"`
	CtxBudget string `json:"ctxBudget,omitempty"`
}

// AgentStoppedEvent 记录「为什么停」。用户按停止和预算用尽是两回事，
// 界面要能说清是哪一种，否则用户不知道为什么没跑完。
type AgentStoppedEvent struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
	// Iter / Used 加 omitempty：runtime_backend 的「用户停止」只发 id+reason，
	// 改造前就没有这两项。前端 useBackend 直接读 e.iter / e.used，
	// 多发一个 0 会让「用量未知」显示成「用了 0 轮」。
	Iter int `json:"iter,omitempty"`
	Used int `json:"used,omitempty"`
}

// SteerEvent 是用户在一轮还在跑时插话后立刻可见的回应：停下、接管或旁边先答一句。
type SteerEvent struct {
	ID     string `json:"id"`
	Intent string `json:"intent"`
	Text   string `json:"text"`
}

// DeltaEvent 是流式输出片段。
type DeltaEvent struct {
	ID        string `json:"id"`
	Delta     string `json:"delta"`
	ChannelID string `json:"channelId,omitempty"`
}

// MessageEvent 是一条完整消息。
type MessageEvent struct {
	ID        string      `json:"id"`
	Message   llm.Message `json:"message"`
	TokensIn  int         `json:"tokensIn,omitempty"`
	TokensOut int         `json:"tokensOut,omitempty"`
	// Aside 表示这是主任务还在跑时对旁问的单独回答，不能当成这一轮已经结束。
	Aside bool `json:"aside,omitempty"`
	// Partial 表示这是插话打断后的半截回放（runtime_backend.go:130）。
	Partial bool `json:"partial,omitempty"`
}

// ErrorEvent 是错误。
type ErrorEvent struct {
	ID    string `json:"id"`
	Error string `json:"error"`
}

// AgentChannelReply 是 agent 回复到频道的事件。
type AgentChannelReply struct {
	ChannelID string `json:"channelId"`
	AgentID   string `json:"agentId"`
	AgentName string `json:"agentName"`
	Text      string `json:"text"`
}

// AnyToInt 把事件负载里的数字转成 int。
//
// 事件负载可能来自两条链路：进程内直接传递（值是 int / int64），
// 或跨进程经 JSON 往返（所有数字变 float64）。跨进程时裸断言 .(int)
// 会静默拿到零值——字段就这么消失，而且不报错。
func AnyToInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	case json.Number:
		i, _ := n.Int64()
		return int(i)
	}
	return 0
}

// AnyToInt64 与 AnyToInt 同理，但保留 int64（时间戳字段用它，避免 32 位截断）。
func AnyToInt64(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int:
		return int64(n)
	case float64:
		return int64(n)
	case json.Number:
		i, _ := n.Int64()
		return i
	}
	return 0
}
