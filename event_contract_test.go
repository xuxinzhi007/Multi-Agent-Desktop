package main

import (
	"encoding/json"
	"reflect"
	"testing"

	"multi-agent-desktop/internal/llm"
)

// 事件契约的固定网。
//
// 存在的理由：internal/agent 通过 emit(event string, data any) 发事件，
// 根包再用 toXxx(data any) 手工拆回强类型。发送端和接收端之间没有任何
// 编译期约束——给事件加字段要改三处（map 字面量、结构体、解码器），
// 漏改任何一处都不报错，只静默丢数据。
//
// 这份测试把「发送端塞什么 → 接收端得到什么」钉死，重构 emit 签名时
// 它必须原样通过。任何一条变红都说明可见行为变了，不是「测试太严」。

// eventCase 是一个事件的发送端负载与接收端期望。
type eventCase struct {
	name string
	// emitted 是 internal/agent 实际塞进 emit 的 map（进程内路径下的真实形态）。
	emitted map[string]any
	// decode 是根包当前用的解码器。
	decode func(any) (any, bool)
	// want 是解码后应当得到的强类型值。
	want any
	// wantWire 是发送端负载的 JSON 形状；为 nil 时取 want 的 JSON。
	// 只有「负载形状 ≠ 解码结果形状」的事件才单独写，例如 agent.deleted：
	// 发的是 {id}，解码出来是裸字符串。
	wantWire any
}

func eventContractCases() []eventCase {
	return []eventCase{
		{
			name:    "agent.delta",
			emitted: map[string]any{"id": "a1", "delta": "hi", "channelId": "ch1"},
			decode:  func(d any) (any, bool) { v, ok := toAgentDelta(d); return v, ok },
			want:    DeltaEvent{ID: "a1", Delta: "hi", ChannelID: "ch1"},
		},
		{
			name:    "agent.status",
			emitted: map[string]any{"id": "a1", "status": "running", "busy": "ch1"},
			decode:  func(d any) (any, bool) { v, ok := toAgentStatus(d); return v, ok },
			want:    StatusEvent{ID: "a1", Status: "running", Busy: "ch1"},
		},
		{
			name:    "agent.reasoning",
			emitted: map[string]any{"id": "a1", "reasoning": "think"},
			decode:  func(d any) (any, bool) { v, ok := toAgentReasoning(d); return v, ok },
			want:    AgentReasoningEvent{ID: "a1", Reasoning: "think"},
		},
		{
			name: "agent.tool",
			emitted: map[string]any{
				"id": "a1", "callId": "c1", "tool": "bash", "phase": "end",
				"status": "ok", "content": "out", "durationMs": 42,
				"path": "a.go", "diff": "+1",
			},
			decode: func(d any) (any, bool) { v, ok := toAgentTool(d); return v, ok },
			want: AgentToolEvent{
				ID: "a1", CallID: "c1", Tool: "bash", Phase: "end",
				Status: "ok", Content: "out", DurationMS: 42,
				Path: "a.go", Diff: "+1",
			},
		},
		{
			name:    "agent.loop",
			emitted: map[string]any{"id": "a1", "kind": "done", "iter": 3, "reason": "r"},
			decode:  func(d any) (any, bool) { v, ok := toAgentLoop(d); return v, ok },
			want:    AgentLoopEvent{ID: "a1", Kind: "done", Iter: 3, Reason: "r"},
		},
		{
			name:    "agent.stopped",
			emitted: map[string]any{"id": "a1", "reason": "budget", "iter": 2, "used": 10},
			decode:  func(d any) (any, bool) { v, ok := toAgentStopped(d); return v, ok },
			want:    AgentStoppedEvent{ID: "a1", Reason: "budget", Iter: 2, Used: 10},
		},
		{
			name:    "agent.steer",
			emitted: map[string]any{"id": "a1", "intent": "stop", "text": "stop now"},
			decode:  func(d any) (any, bool) { v, ok := toAgentSteer(d); return v, ok },
			want:    SteerEvent{ID: "a1", Intent: "stop", Text: "stop now"},
		},
		{
			name: "agent.message",
			emitted: map[string]any{
				"id":      "a1",
				"message": map[string]any{"role": "assistant", "content": "hi"},
				"tokensIn": 5, "tokensOut": 7, "aside": true,
			},
			decode: func(d any) (any, bool) { v, ok := toAgentMessage(d); return v, ok },
			want: MessageEvent{
				ID:       "a1",
				Message:  llm.Message{Role: "assistant", Content: "hi"},
				TokensIn: 5, TokensOut: 7, Aside: true,
			},
		},
		{
			name:    "agent.error",
			emitted: map[string]any{"id": "a1", "error": "boom"},
			decode:  func(d any) (any, bool) { v, ok := toAgentError(d); return v, ok },
			want:    ErrorEvent{ID: "a1", Error: "boom"},
		},
		{
			name: "agent.file.intent",
			emitted: map[string]any{
				"agentId": "a1", "agentName": "n", "tool": "write",
				"paths": []string{"a.go"}, "at": int64(123),
			},
			decode: func(d any) (any, bool) { v, ok := toFileIntent(d); return v, ok },
			want: FileIntentEvent{
				AgentID: "a1", AgentName: "n", Tool: "write",
				Paths: []string{"a.go"}, At: 123,
			},
		},
		{
			name:    "tool.start",
			emitted: map[string]any{"id": "a1", "agentId": "a1", "tool": "bash", "target": "x"},
			decode:  func(d any) (any, bool) { v, ok := toToolStart(d); return v, ok },
			want:    ToolStartEvent{ID: "a1", AgentID: "a1", Tool: "bash", Target: "x"},
		},
		{
			name: "agent.channel.reply",
			emitted: map[string]any{
				"channelId": "ch1", "agentId": "a1", "agentName": "n", "text": "hi",
			},
			decode: func(d any) (any, bool) { v, ok := toAgentChannelReply(d); return v, ok },
			want: AgentChannelReply{ChannelID: "ch1", AgentID: "a1", AgentName: "n", Text: "hi"},
		},
		{
			name:     "agent.deleted",
			emitted:  map[string]any{"id": "a1"},
			decode:   func(d any) (any, bool) { v, ok := toAgentDeleted(d); return v, ok },
			want:     "a1",
			wantWire: map[string]any{"id": "a1"},
		},
		{
			name: "tool.approval",
			emitted: map[string]any{
				"id": "c1", "agentId": "a1", "agentName": "n", "tool": "write",
				"title": "t", "detail": "d", "createdAt": int64(123),
			},
			decode: func(d any) (any, bool) { v, ok := toApprovalEvent(d); return v, ok },
			want: ApprovalView{
				ID: "c1", AgentID: "a1", AgentName: "n", Tool: "write",
				Title: "t", Detail: "d", CreatedAt: 123,
			},
		},
		{
			name: "tool.approval.done",
			emitted: map[string]any{
				"id": "c1", "allow": true, "remember": true, "reason": "ok",
			},
			decode: func(d any) (any, bool) { v, ok := toApprovalDone(d); return v, ok },
			want:   ApprovalDone{ID: "c1", Allow: true, Remember: true, Reason: "ok"},
		},
	}
}

// TestEventDecodeNativePath 固定进程内 emit 这条链路：payload 直接是
// map[string]any，数字保持 Go 原生类型（int / int64）。CLI 与内嵌 gateway 走这里。
func TestEventDecodeNativePath(t *testing.T) {
	for _, c := range eventContractCases() {
		c := c
		t.Run(c.name, func(t *testing.T) {
			got, ok := c.decode(c.emitted)
			if !ok {
				t.Fatalf("解码失败：解码器返回 ok=false，负载 %#v", c.emitted)
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("解码结果不符\n got: %#v\nwant: %#v", got, c.want)
			}
		})
	}
}

// TestEventWireFormatStable 固定线上的 JSON 形状。
//
// 判据：发送端负载经 JSON 编码后，必须和期望形状经 JSON 编码后完全一致。
// 任何 json tag 改动、字段改名、omitempty 增删都会立刻变红——
// 前端（src/ 里的 TS）读的就是这份形状。
func TestEventWireFormatStable(t *testing.T) {
	for _, c := range eventContractCases() {
		c := c
		t.Run(c.name, func(t *testing.T) {
			shape := c.want
			if c.wantWire != nil {
				shape = c.wantWire
			}
			fromWant, err := json.Marshal(shape)
			if err != nil {
				t.Fatalf("序列化期望值失败：%v", err)
			}
			fromEmitted, err := json.Marshal(c.emitted)
			if err != nil {
				t.Fatalf("序列化发送端负载失败：%v", err)
			}
			if !reflect.DeepEqual(jsonAny(t, fromWant), jsonAny(t, fromEmitted)) {
				t.Fatalf("线上形状不一致\n期望结构体: %s\n发送端负载: %s", fromWant, fromEmitted)
			}
		})
	}
}

// knownRemoteLoss 是「跨进程链路会丢的字段」登记表。
//
// 跨进程时（attach / headless / gateway），payload 经 JSON 编解码，
// 所有数字在接收端变成 float64。而几个解码器用 .(int) / .(int64) 取值，
// 对 float64 一律返回零值且不报错——字段就这么静默消失。
//
// 这张表不是「允许丢」，是「现在丢了几个、分别是哪些」的可数账本。
// 修好一处就删一行；表空了说明跨进程与进程内行为一致。
// 表与实际不符时测试会失败，逼你更新账本而不是假装没事。
//
// 历史：曾登记过 5 项（agent.message 的 TokensIn/TokensOut、agent.loop 的 Iter、
// agent.stopped 的 Iter/Used、agent.file.intent 的 At、tool.approval 的 CreatedAt），
// 全部因为解码器用 .(int) / .(int64) 从 JSON 往返后的 float64 取值。
// 已改走 anyToInt / anyToInt64，账本清空。
var knownRemoteLoss = map[string][]string{}

// TestEventRemotePathLossRegister 记录跨进程链路的字段丢失。
//
// 通过条件：实际丢的字段集合 == knownRemoteLoss 里登记的集合。
// 这既是缺陷账本，也是修复进度的度量——每修一处，表就短一行。
func TestEventRemotePathLossRegister(t *testing.T) {
	for _, c := range eventContractCases() {
		c := c
		t.Run(c.name, func(t *testing.T) {
			buf, err := json.Marshal(c.emitted)
			if err != nil {
				t.Fatalf("序列化失败：%v", err)
			}
			var roundTripped any
			if err := json.Unmarshal(buf, &roundTripped); err != nil {
				t.Fatalf("反序列化失败：%v", err)
			}
			got, ok := c.decode(roundTripped)
			if !ok {
				t.Fatalf("经 JSON 往返后解码失败，负载 %s", buf)
			}
			lost := lostFields(got, c.want)
			want := knownRemoteLoss[c.name]
			if !reflect.DeepEqual(lost, want) {
				t.Fatalf("跨进程丢失字段与登记表不符\n 实际丢失: %v\n 登记表:   %v\n"+
					"若已修复，请从 knownRemoteLoss 删掉对应项；若是新丢的，说明引入了新缺陷。\n 负载: %s",
					lost, want, buf)
			}
		})
	}
}

// lostFields 比较两个同类型值，返回期望有值但实际为零值的字段名。
func lostFields(got, want any) []string {
	vg, vw := reflect.ValueOf(got), reflect.ValueOf(want)
	if vg.Type() != vw.Type() || vg.Kind() != reflect.Struct {
		if !reflect.DeepEqual(got, want) {
			return []string{"<非结构体，整体不符>"}
		}
		return nil
	}
	var lost []string
	for i := 0; i < vw.NumField(); i++ {
		fw := vw.Field(i)
		fg := vg.Field(i)
		if fw.IsZero() {
			continue
		}
		// 嵌套结构体（如 llm.Message）单独递归，字段名带前缀。
		if fw.Kind() == reflect.Struct {
			for _, n := range lostFields(fg.Interface(), fw.Interface()) {
				lost = append(lost, vw.Type().Field(i).Name+"."+n)
			}
			continue
		}
		if fg.IsZero() {
			lost = append(lost, vw.Type().Field(i).Name)
		}
	}
	return lost
}

func jsonAny(t *testing.T, raw []byte) any {
	t.Helper()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("解析 JSON 失败：%v", err)
	}
	return v
}
