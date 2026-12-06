package main

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"

	"multi-agent-desktop/internal/llm"
	"multi-agent-desktop/internal/wire"
)

// 这批测试固定「后半事件」的线上形状与消费端可见的 key。
//
// 背景：event_contract_test.go 只钉住了 14 个走 toXxx 解码器的事件。
// 剩下 5 个（agent.config/profile/created、agent.subtask、agent.compact、
// knowledge.changed、agent.deleted）的消费端不经过解码器，而是直接
// `data.(map[string]any)` 按 key 取值——cli_tui、headless、飞书、
// gateway 都是这个写法。
//
// 于是这里有一个真实的、已经踩过的坑：把发送端从 map 改成结构体后，
// 那些消费点的类型断言全部失败、静默走空值分支，界面只是少东西、不报错。
// 飞书的 NoteDelta / NoteReasoning / NoteSubtask / NoteTool 就是这么被
// 打坏过一次。
//
// 所以这组测试的判据不是「结构体好不好看」，而是：
//  1. 结构体序列化出的 key 集合 == 改造前 map 字面量的 key 集合；
//  2. 经 wire.PayloadMap（消费端现在的统一入口）读出来的值 == 原值。
//
// 第 1 条改字段名就红，第 2 条改类型/丢字段就红。

// jsonKeys 返回一个值编码为 JSON 后的顶层 key（已排序）。
func jsonKeys(t *testing.T, v any) []string {
	t.Helper()
	buf, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("序列化失败：%v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(buf, &m); err != nil {
		t.Fatalf("不是 JSON 对象：%s", buf)
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func sameKeys(t *testing.T, got, want []string, what string) {
	t.Helper()
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("%s 的 key 集合变了\n got: %v\nwant: %v", what, got, want)
	}
}

// TestAgentConfigEventShape 钉住 viewMap 的 25 个 key。
//
// 这三种事件（agent.config / agent.profile / agent.created）发的是同一份
// 会话快照，接收方拿它整份替换本地视图。少一个 key 不会报错，
// 只会让前端那个字段变成 undefined / 零值。
func TestAgentConfigEventShape(t *testing.T) {
	// 故意不写 omitempty：零值也要出 key，否则「字段是空」和「没有这个字段」
	// 在接收端无法区分。所以零值结构体的 key 集合就是权威列表。
	want := []string{
		"acp", "backend", "blockedReason", "color", "createdAt", "ctxCovered",
		"depth", "extraDirs", "id", "knowledge", "llmCfg", "messages", "name",
		"parentId", "persona", "proposal", "queueLen", "role", "runtime",
		"runtimeError", "runtimeState", "status", "workDir", "worktree",
		"worktreeBranch",
	}
	sameKeys(t, jsonKeys(t, wire.AgentConfigEvent{}), want, "AgentConfigEvent")

	// 值层面：结构体带着真实数据走一遍 PayloadMap，消费端读到的是原值。
	ev := wire.AgentConfigEvent{
		ID:             "a1",
		Name:           "甲",
		Role:           "r",
		Persona:        "p",
		Color:          "c",
		Status:         "running",
		CreatedAt:      123,
		Messages:       []llm.Message{{Role: "user", Content: "hi"}},
		QueueLen:       2,
		Backend:        "b",
		Runtime:        "native",
		ACP:            &wire.ACPConfig{Command: "cmd", Args: []string{"x"}},
		RuntimeState:   "idle",
		RuntimeError:   "",
		WorkDir:        "/w",
		ExtraDirs:      []string{"/e"},
		Worktree:       "/t",
		WorktreeBranch: "br",
		ParentID:       "p1",
		Depth:          1,
		LLMCfg:         &llm.Config{Provider: "zhipu", Model: "m"},
		Knowledge:      []string{"k1"},
		BlockedReason:  "why",
		Proposal:       "prop",
		CtxCovered:     7,
	}
	m := wire.PayloadMap(ev)
	if m == nil {
		t.Fatal("PayloadMap 返回 nil")
	}
	checks := map[string]any{
		"id": "a1", "name": "甲", "status": "running", "queueLen": float64(2),
		"workDir": "/w", "worktree": "/t", "worktreeBranch": "br",
		"parentId": "p1", "depth": float64(1), "blockedReason": "why",
		"proposal": "prop", "ctxCovered": float64(7), "runtimeState": "idle",
	}
	for k, wantV := range checks {
		if m[k] != wantV {
			t.Fatalf("%s = %#v, want %#v", k, m[k], wantV)
		}
	}
	// 嵌套对象要能被消费端继续按 map 读（agentViewFromMap 的 acp 分支）。
	acp, ok := m["acp"].(map[string]any)
	if !ok || acp["command"] != "cmd" {
		t.Fatalf("acp 没转成 map：%#v", m["acp"])
	}
	// 消息也要能按 map 读（cli_attach 的 agent.message 分支）。
	msgs, ok := m["messages"].([]any)
	if !ok || len(msgs) != 1 {
		t.Fatalf("messages 形状变了：%#v", m["messages"])
	}
}

// TestSubtaskEventShape 钉住 agent.subtask。
//
// 这个事件有 5 种 phase，每种只带自己那几个字段，所以除了
// parentId/batchId/phase 之外全部 omitempty。消费者（cli_tui 的子智能体树、
// 飞书卡片的子任务块）读的就是这些 key，多一个不会坏，少一个就少一行。
func TestSubtaskEventShape(t *testing.T) {
	// 最小负载：只有三个必有字段。
	sameKeys(t, jsonKeys(t, wire.SubtaskEvent{}), []string{"batchId", "parentId", "phase"},
		"SubtaskEvent 最小形状")

	// batch_start：cli_tui 从这个 items 里建树。
	full := wire.SubtaskEvent{
		ParentID:         "p1",
		BatchID:          "b1",
		Phase:            "batch_start",
		ChildID:          "c1",
		Status:           "running",
		DurationMS:       42,
		Summary:          "s",
		Items:            []wire.SubtaskItem{{ChildID: "c1", Name: "n", Role: "r", Mode: "m", Transient: true, Branch: "br", Status: "running", Activity: "a"}},
		Tool:             "bash",
		Input:            "in",
		Turns:            3,
		PromptTokens:     5,
		CachedReadTokens: 6,
	}
	m := wire.PayloadMap(full)
	if m["parentId"] != "p1" || m["batchId"] != "b1" || m["phase"] != "batch_start" {
		t.Fatalf("三个必有字段不对：%#v", m)
	}
	if m["durationMs"] != float64(42) {
		t.Fatalf("durationMs = %#v", m["durationMs"])
	}
	items, ok := m["items"].([]any)
	if !ok || len(items) != 1 {
		t.Fatalf("items 形状变了：%#v", m["items"])
	}
	it, ok := items[0].(map[string]any)
	if !ok {
		t.Fatalf("items[0] 不是 map：%#v", items[0])
	}
	// cli_tui onSubtaskEvent 逐个读这些 key，少一个就少一列显示。
	for _, k := range []string{"childId", "name", "role", "mode", "branch", "status", "activity"} {
		if _, has := it[k]; !has {
			t.Fatalf("items[0] 缺 key %q：%#v", k, it)
		}
	}
	if it["transient"] != true {
		t.Fatalf("transient = %#v", it["transient"])
	}
}

// TestCompactEventShape 钉住 agent.compact。
// cli_tui / headless 读 id、phase、text；status 从来没发过，这里只确认
// 结构体没把它凭空加出来（加了会让 cli_tui 的 `st != "error"` 判断走错分支）。
func TestCompactEventShape(t *testing.T) {
	sameKeys(t, jsonKeys(t, wire.CompactEvent{}), []string{"id", "phase"}, "CompactEvent 最小形状")
	sameKeys(t, jsonKeys(t, wire.CompactEvent{Text: "t", Summary: "s"}),
		[]string{"id", "phase", "summary", "text"}, "CompactEvent 全量形状")

	m := wire.PayloadMap(wire.CompactEvent{ID: "a1", Phase: "done", Text: "压缩完"})
	if m["id"] != "a1" || m["phase"] != "done" || m["text"] != "压缩完" {
		t.Fatalf("值不对：%#v", m)
	}
	if _, has := m["status"]; has {
		t.Fatalf("compact 不该带 status：%#v", m)
	}
}

// TestKnowledgeNoteEventShape 钉住 knowledge.changed。
//
// 接收端把它当整条笔记用（根包 noteFromEvent 解成 knowledge.Note，
// 前端按 Note 类型读）。所以八项必须都在，不能 omitempty：
// 缺 at 会显得「刚创建」，缺 tags 会让「有标签」变成「没标签」。
func TestKnowledgeNoteEventShape(t *testing.T) {
	sameKeys(t, jsonKeys(t, wire.KnowledgeNoteEvent{}),
		[]string{"at", "body", "id", "scope", "source", "tags", "title", "updatedAt"},
		"KnowledgeNoteEvent")

	ev := wire.KnowledgeNoteEvent{
		ID: "n1", Title: "t", Body: "b", Tags: []string{"x"},
		Scope: "project", Source: "manual", At: 100, UpdatedAt: 200,
	}
	// 必须能解回 knowledge.Note —— 根包 noteFromEvent 走的就是这条路。
	n, ok := noteFromEvent(ev)
	if !ok {
		t.Fatal("noteFromEvent 解不出来")
	}
	if n.ID != "n1" || n.Title != "t" || n.At != 100 || n.UpdatedAt != 200 || n.Source != "manual" {
		t.Fatalf("解出来的笔记不对：%#v", n)
	}
	// 跨进程路径：JSON 往返后仍要解得出来。
	got, ok := noteFromEvent(wire.PayloadMap(ev))
	if !ok || got.ID != "n1" || got.At != 100 {
		t.Fatalf("经 map 后解不出来：%#v ok=%v", got, ok)
	}
}

// TestAgentDeletedEventShape 钉住 agent.deleted。
//
// 发送端发 {id}，解码器返回裸字符串（前端 event<string>）。这个
// 「负载形状 ≠ 解码结果形状」的差异由 event_contract_test.go 的 wantWire 管，
// 这里只固定结构体本身的形状。
func TestAgentDeletedEventShape(t *testing.T) {
	sameKeys(t, jsonKeys(t, wire.AgentDeletedEvent{}), []string{"id"}, "AgentDeletedEvent")
	if id, ok := toAgentDeleted(wire.AgentDeletedEvent{ID: "a1"}); !ok || id != "a1" {
		t.Fatalf("结构体负载解不出来：%q ok=%v", id, ok)
	}
	// 老形态（map）必须继续可用：跨进程与旧 runtime 都发 map。
	if id, ok := toAgentDeleted(map[string]any{"id": "a1"}); !ok || id != "a1" {
		t.Fatalf("map 负载解不出来：%q ok=%v", id, ok)
	}
}
