package agent

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"multi-agent-desktop/internal/llm"
	"multi-agent-desktop/internal/loop"
	"multi-agent-desktop/internal/tool"
)

// e2eScriptModel 按剧本回 Turn，记录每一轮看到的消息，供断言插话是否进了下一轮。
type e2eScriptModel struct {
	mu    sync.Mutex
	turns []llm.Turn
	calls int
	seen  [][]llm.Message
}

func (m *e2eScriptModel) Turn(_ context.Context, msgs []llm.Message, _ []tool.Spec) (llm.Turn, error) {
	m.mu.Lock()
	m.seen = append(m.seen, append([]llm.Message(nil), msgs...))
	n := m.calls
	m.calls++
	m.mu.Unlock()
	if n >= len(m.turns) {
		return llm.Turn{Text: "done"}, nil
	}
	return m.turns[n], nil
}

// e2eTool 可脚本化快慢的测试工具：started/done 用来同步执行区间，ctx 取消时返回失败。
type e2eTool struct {
	name    string
	d       time.Duration
	content string
	started chan struct{}
	done    chan struct{}
}

func (t *e2eTool) Name() string        { return t.name }
func (t *e2eTool) Description() string { return "e2e tool" }
func (t *e2eTool) Writes() bool        { return false }
func (t *e2eTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"a":{"type":"string"}}}`)
}
func (t *e2eTool) Execute(ctx context.Context, _ json.RawMessage) tool.Result {
	if t.started != nil {
		close(t.started)
	}
	select {
	case <-time.After(t.d):
	case <-ctx.Done():
		return tool.Fail("cancelled")
	}
	if t.done != nil {
		close(t.done)
	}
	return tool.OK(t.content)
}
func (t *e2eTool) ConcurrencySafe() bool { return true }

func newSteerE2E(t *testing.T, model *e2eScriptModel, tools ...tool.Tool) (*Manager, *Agent) {
	t.Helper()
	m := NewManager(llm.Config{Provider: "mock"}, func(string, any) {})
	m.testModel = model
	m.testTools = tools
	a := m.Create("e2e", "甲", "r")
	if err := m.SetAgentWorkDir(a.ID, workDirForTest(t)); err != nil {
		t.Fatal(err)
	}
	return m, a
}

func waitForE2E(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("条件未在超时内成立")
}

func e2eToolMessages(msgs []llm.Message) []llm.Message {
	var out []llm.Message
	for _, msg := range msgs {
		if msg.Role == "tool" {
			out = append(out, msg)
		}
	}
	return out
}

// ① 中途回车只排队：等正在跑的工具结束再并进同一轮，不取消、不另开模型。
func TestE2EQueuedMidTurnWaitsForInFlightTools(t *testing.T) {
	slowStarted := make(chan struct{})
	slowDone := make(chan struct{})
	model := &e2eScriptModel{turns: []llm.Turn{
		{Calls: []tool.Call{{ID: "c1", Name: "slow", Input: json.RawMessage(`{"a":"x"}`)}}},
		{Text: "收到排队消息"},
	}}
	m, a := newSteerE2E(t, model,
		&e2eTool{name: "slow", d: 400 * time.Millisecond, content: "slow-out", started: slowStarted, done: slowDone},
	)

	if err := m.Prompt(context.Background(), PromptRequest{AgentID: a.ID, Text: "跑起来"}); err != nil {
		t.Fatal(err)
	}

	select {
	case <-slowStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("慢工具没有启动")
	}

	if err := m.Prompt(context.Background(), PromptRequest{AgentID: a.ID, Text: "先别跑那个"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-slowDone:
	case <-time.After(2 * time.Second):
		t.Fatal("排队消息把正在跑的工具取消了")
	}

	waitForE2E(t, 3*time.Second, func() bool { return a.Snapshot().Status == StatusIdle })

	sn := a.Snapshot()
	toolMsgs := e2eToolMessages(sn.Messages)
	if len(toolMsgs) != 1 {
		t.Fatalf("tool 消息 = %d, want 1: %+v", len(toolMsgs), toolMsgs)
	}
	if !strings.Contains(toolMsgs[0].Content, "slow-out") {
		t.Fatalf("工具应跑完并保留结果: %q", toolMsgs[0].Content)
	}
	if strings.Contains(toolMsgs[0].Content, string(loop.StatusCancelled)) {
		t.Fatalf("排队不应把工具标成 cancelled: %q", toolMsgs[0].Content)
	}

	model.mu.Lock()
	if len(model.seen) < 2 {
		t.Fatalf("工具结束后应再问一轮模型，调用次数 = %d", len(model.seen))
	}
	second := append([]llm.Message(nil), model.seen[1]...)
	model.mu.Unlock()
	var sawSteer bool
	for _, msg := range second {
		if msg.Role == "user" && msg.Content == "先别跑那个" {
			sawSteer = true
		}
	}
	if !sawSteer {
		t.Fatal("同一轮下一拍模型调用没带上排队的用户消息")
	}

	a.mu.Lock()
	ch := a.steerCh
	a.mu.Unlock()
	if ch != nil {
		t.Fatal("run 结束后 steerCh 没有清空")
	}
}

func TestE2ESteerKeepsCompletedResult(t *testing.T) {
	fastDone := make(chan struct{})
	slowStarted := make(chan struct{})
	model := &e2eScriptModel{turns: []llm.Turn{
		{Calls: []tool.Call{
			{ID: "c1", Name: "fast", Input: json.RawMessage(`{"a":"x"}`)},
			{ID: "c2", Name: "slow", Input: json.RawMessage(`{"a":"x"}`)},
		}},
		{Text: "done"},
	}}
	m, a := newSteerE2E(t, model,
		&e2eTool{name: "fast", d: 30 * time.Millisecond, content: "fast-out", done: fastDone},
		&e2eTool{name: "slow", d: 400 * time.Millisecond, content: "slow-out", started: slowStarted},
	)

	if err := m.Prompt(context.Background(), PromptRequest{AgentID: a.ID, Text: "跑起来"}); err != nil {
		t.Fatal(err)
	}

	<-fastDone
	if err := m.Prompt(context.Background(), PromptRequest{AgentID: a.ID, Text: "方向改一下"}); err != nil {
		t.Fatal(err)
	}

	waitForE2E(t, 3*time.Second, func() bool { return a.Snapshot().Status == StatusIdle })

	sn := a.Snapshot()
	var sawFast, sawCancel, sawSlowOut bool
	for _, msg := range e2eToolMessages(sn.Messages) {
		if strings.Contains(msg.Content, "fast-out") {
			sawFast = true
		}
		if strings.Contains(msg.Content, string(loop.StatusCancelled)) {
			sawCancel = true
		}
		if strings.Contains(msg.Content, "slow-out") {
			sawSlowOut = true
		}
	}
	if !sawFast {
		t.Fatal("已完成的快工具结果丢了")
	}
	if sawCancel {
		t.Fatal("排队不应取消还在跑的慢工具")
	}
	if !sawSlowOut {
		t.Fatal("慢工具应跑完并保留结果")
	}

	model.mu.Lock()
	if len(model.seen) < 2 {
		t.Fatalf("工具结束后应再问一轮模型，调用次数 = %d", len(model.seen))
	}
	second := append([]llm.Message(nil), model.seen[1]...)
	model.mu.Unlock()
	var nextFast, nextSlow, nextUser bool
	for _, msg := range second {
		if strings.Contains(msg.Content, "fast-out") {
			nextFast = true
		}
		if strings.Contains(msg.Content, "slow-out") {
			nextSlow = true
		}
		if msg.Role == "user" && msg.Content == "方向改一下" {
			nextUser = true
		}
	}
	if !nextFast || !nextSlow || !nextUser {
		t.Fatalf("下一拍应带上两个工具结果和排队消息: fast=%v slow=%v user=%v", nextFast, nextSlow, nextUser)
	}
}

// ③ 连发两条中途消息：都排进当前会话同一轮，不自动开后台子会话，在飞的工具继续。
func TestE2EDoubleSteerKeepsBothMessages(t *testing.T) {
	slowStarted := make(chan struct{})
	slowDone := make(chan struct{})
	model := &e2eScriptModel{turns: []llm.Turn{
		{Calls: []tool.Call{{ID: "c1", Name: "slow", Input: json.RawMessage(`{"a":"x"}`)}}},
		{Text: "done"},
	}}
	m, a := newSteerE2E(t, model,
		&e2eTool{name: "slow", d: 400 * time.Millisecond, content: "slow-out", started: slowStarted, done: slowDone},
	)
	t.Cleanup(m.drainTest)

	if err := m.Prompt(context.Background(), PromptRequest{AgentID: a.ID, Text: "跑起来"}); err != nil {
		t.Fatal(err)
	}
	<-slowStarted

	if err := m.Prompt(context.Background(), PromptRequest{AgentID: a.ID, Text: "插话一"}); err != nil {
		t.Fatal(err)
	}
	if err := m.Prompt(context.Background(), PromptRequest{AgentID: a.ID, Text: "插话二"}); err != nil {
		t.Fatal(err)
	}

	select {
	case <-slowDone:
	case <-time.After(2 * time.Second):
		t.Fatal("排队消息把正在跑的工具取消了")
	}

	waitForE2E(t, 3*time.Second, func() bool { return a.Snapshot().Status == StatusIdle })

	var sawOne, sawTwo bool
	for _, msg := range a.Snapshot().Messages {
		if msg.Role == "user" && msg.Content == "插话一" {
			sawOne = true
		}
		if msg.Role == "user" && msg.Content == "插话二" {
			sawTwo = true
		}
	}
	for _, cand := range m.List() {
		if cand.Snapshot().ParentID == a.ID {
			t.Fatalf("中途消息不应自动开后台子会话：%s", cand.Snapshot().Name)
		}
	}
	for _, msg := range e2eToolMessages(a.Snapshot().Messages) {
		if strings.Contains(msg.Content, string(loop.StatusCancelled)) {
			t.Fatalf("在飞的工具被取消了: %q", msg.Content)
		}
	}
	if !sawOne || !sawTwo {
		t.Fatalf("两条排队消息都应并进当前会话: one=%v two=%v\n%+v", sawOne, sawTwo, a.Snapshot().Messages)
	}
}

func TestEnqueueWithoutSteerChannelDoesNotPanic(t *testing.T) {
	m := NewManager(llm.Config{Provider: "mock"}, func(string, any) {})
	a := m.Create("n", "T", "r")
	useEcho(m)
	a.Backend = "mock"

	for i := 0; i < 2; i++ {
		if err := m.Prompt(context.Background(), PromptRequest{AgentID: a.ID, Text: "x"}); err != nil {
			t.Fatal(err)
		}
	}

	a.mu.Lock()
	ch := a.steerCh
	a.mu.Unlock()
	if ch != nil {
		t.Fatal("未跑 loop 时 steerCh 应为 nil")
	}
}

type fixedAsideModel struct{ text string }

func (m *fixedAsideModel) Turn(context.Context, []llm.Message, []tool.Spec) (llm.Turn, error) {
	return llm.Turn{Text: m.text}, nil
}

// 停止短语不能再折进这一轮当新的提示，循环应立刻结束。
func TestE2ESteerStopDoesNotContinueLoop(t *testing.T) {
	slowStarted := make(chan struct{})
	model := &e2eScriptModel{turns: []llm.Turn{
		{Calls: []tool.Call{{ID: "c1", Name: "slow", Input: json.RawMessage(`{"a":"x"}`)}}},
		{Text: "不该再出现"},
	}}
	m, a := newSteerE2E(t, model,
		&e2eTool{name: "slow", d: 5 * time.Second, content: "slow-out", started: slowStarted},
	)

	if err := m.Prompt(context.Background(), PromptRequest{AgentID: a.ID, Text: "跑起来"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-slowStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("慢工具没有启动")
	}
	if err := m.Prompt(context.Background(), PromptRequest{AgentID: a.ID, Text: "停止"}); err != nil {
		t.Fatal(err)
	}
	waitForE2E(t, 3*time.Second, func() bool { return a.Snapshot().Status == StatusIdle })

	model.mu.Lock()
	n := len(model.seen)
	model.mu.Unlock()
	if n >= 2 {
		t.Fatalf("停止后不应再问模型，调用次数 = %d", n)
	}
	for _, msg := range a.Snapshot().Messages {
		if msg.Role == "user" && msg.Content == "停止" {
			t.Fatal("停止短语被折进了主循环历史")
		}
		if msg.Role == "assistant" && msg.Content == "不该再出现" {
			t.Fatal("停止后循环仍给出了下一轮回复")
		}
	}
}

// 中途问句只排队，不另开旁问模型，也不取消正在跑的工具；工具结束后并进同一轮。
func TestE2ESteerAsideDoesNotCancelInFlightTools(t *testing.T) {
	slowStarted := make(chan struct{})
	slowDone := make(chan struct{})
	model := &e2eScriptModel{turns: []llm.Turn{
		{Calls: []tool.Call{{ID: "c1", Name: "slow", Input: json.RawMessage(`{"a":"x"}`)}}},
		{Text: "主任务做完了"},
	}}
	m, a := newSteerE2E(t, model,
		&e2eTool{name: "slow", d: 400 * time.Millisecond, content: "slow-out", started: slowStarted, done: slowDone},
	)
	m.testAside = &fixedAsideModel{text: "不该再调模型。"}

	if err := m.Prompt(context.Background(), PromptRequest{AgentID: a.ID, Text: "跑起来"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-slowStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("慢工具没有启动")
	}
	if err := m.Prompt(context.Background(), PromptRequest{AgentID: a.ID, Text: "现在在干什么？"}); err != nil {
		t.Fatal(err)
	}

	select {
	case <-slowDone:
	case <-time.After(2 * time.Second):
		t.Fatal("排队消息把正在跑的工具取消了")
	}

	waitForE2E(t, 3*time.Second, func() bool { return a.Snapshot().Status == StatusIdle })

	var sawToolOK, sawUser, sawMain, sawAside bool
	for _, msg := range a.Snapshot().Messages {
		if strings.Contains(msg.Content, "slow-out") {
			sawToolOK = true
		}
		if msg.Role == "user" && msg.Content == "现在在干什么？" {
			sawUser = true
		}
		if strings.Contains(msg.Content, "消息已收到") || strings.Contains(msg.Content, "不该再调模型") {
			sawAside = true
		}
		if msg.Role == "assistant" && msg.Content == "主任务做完了" {
			sawMain = true
		}
		if strings.Contains(msg.Content, string(loop.StatusCancelled)) {
			t.Fatalf("排队不应把工具标成 cancelled: %q", msg.Content)
		}
	}
	if sawAside {
		t.Fatal("中途问句不应再产生单独的旁问回复")
	}
	if !sawToolOK || !sawUser || !sawMain {
		t.Fatalf("缺结果: tool=%v user=%v main=%v\n%+v", sawToolOK, sawUser, sawMain, a.Snapshot().Messages)
	}
	model.mu.Lock()
	var inNext bool
	if len(model.seen) >= 2 {
		for _, msg := range model.seen[1] {
			if msg.Role == "user" && msg.Content == "现在在干什么？" {
				inNext = true
			}
		}
	}
	model.mu.Unlock()
	if !inNext {
		t.Fatal("问句应在工具结束后进入同一轮的下一拍模型调用")
	}
}

func TestE2EStopThenSendsQueuedMessages(t *testing.T) {
	slowStarted := make(chan struct{})
	model := &e2eScriptModel{turns: []llm.Turn{
		{Calls: []tool.Call{{ID: "c1", Name: "slow", Input: json.RawMessage(`{"a":"x"}`)}}},
		{Text: "收到排队消息"},
	}}
	m, a := newSteerE2E(t, model,
		&e2eTool{name: "slow", d: 5 * time.Second, content: "slow-out", started: slowStarted},
	)

	if err := m.Prompt(context.Background(), PromptRequest{AgentID: a.ID, Text: "跑起来"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-slowStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("慢工具没有启动")
	}
	if err := m.Prompt(context.Background(), PromptRequest{AgentID: a.ID, Text: "打断后接着看这句"}); err != nil {
		t.Fatal(err)
	}
	if !m.Stop(a.ID) {
		t.Fatal("Stop 失败")
	}

	waitForE2E(t, 3*time.Second, func() bool { return a.Snapshot().Status == StatusIdle })

	var sawUser, sawReply bool
	for _, msg := range a.Snapshot().Messages {
		if msg.Role == "user" && msg.Content == "打断后接着看这句" {
			sawUser = true
		}
		if msg.Role == "assistant" && msg.Content == "收到排队消息" {
			sawReply = true
		}
	}
	if !sawUser || !sawReply {
		t.Fatalf("打断后排队消息应自动发出：user=%v reply=%v\n%+v", sawUser, sawReply, a.Snapshot().Messages)
	}
	model.mu.Lock()
	n := len(model.seen)
	var inNext bool
	if n >= 2 {
		for _, msg := range model.seen[1] {
			if msg.Role == "user" && msg.Content == "打断后接着看这句" {
				inNext = true
			}
		}
	}
	model.mu.Unlock()
	if n < 2 || !inNext {
		t.Fatalf("打断后应自动开始下一轮并带上排队消息，调用次数=%d inNext=%v", n, inNext)
	}
}
