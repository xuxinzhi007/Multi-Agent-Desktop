package agent

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"multi-agent-desktop/internal/llm"
	"multi-agent-desktop/internal/loop"
)

func TestUnknownBackendFails(t *testing.T) {
	m := newTestManager(t)
	a := m.CreateWithBackend("a", "A", "r", "nope")
	if err := m.SetAgentWorkDir(a.ID, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if err := m.Prompt(context.Background(), PromptRequest{AgentID: a.ID, Text: "hi"}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if a.Snapshot().Status == StatusError {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	sn := a.Snapshot()
	if sn.Status != StatusError || !strings.Contains(sn.LastError, "不认识的执行器") {
		t.Fatalf("status=%s last=%q", sn.Status, sn.LastError)
	}
}

func useEcho(m *Manager) {
	if m != nil && m.testModel == nil {
		m.testModel = loop.FixedModel{}
	}
}

func newTestManager(t *testing.T) *Manager {
	t.Helper()
	m := NewManager(llm.Config{Provider: "mock", Model: "global-model"}, func(string, any) {})
	t.Cleanup(m.drainTest)
	return m
}

func TestRootIDWalksParentToTop(t *testing.T) {
	m := newTestManager(t)
	root := m.Create("root", "根", "统筹")
	mid := m.create("mid", "中间", "", root.ID)
	leaf := m.create("leaf", "子会话", "", mid.ID)
	if got := m.RootID(leaf.ID); got != root.ID {
		t.Fatalf("RootID(leaf) = %s, want %s", got, root.ID)
	}
	if got := m.RootID("missing"); got != "missing" {
		t.Fatalf("RootID(missing) = %s", got)
	}
}

// ① Save/Load 必须完整往返 WorkDir + LLMCfg（四个白名单点不能漂移）。
func TestSaveLoadRoundTripSessionConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agents.json")

	m := newTestManager(t)
	if err := m.SetStore(path); err != nil {
		t.Fatalf("SetStore: %v", err)
	}
	a := m.Create("a1", "后端", "Go 专家")
	if err := m.SetAgentWorkDir("a1", "/tmp/project"); err != nil {
		t.Fatalf("SetAgentWorkDir: %v", err)
	}
	if err := m.SetAgentLLM("a1", llm.Config{Provider: "openai", BaseURL: "http://x", Model: "gpt-x"}); err != nil {
		t.Fatalf("SetAgentLLM: %v", err)
	}
	// SetAgent* 是异步 Save，这里再同步写一次保证落盘
	if err := m.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}
	_ = a

	m2 := newTestManager(t)
	if err := m2.SetStore(path); err != nil {
		t.Fatalf("reload SetStore: %v", err)
	}
	got, ok := m2.Get("a1")
	if !ok {
		t.Fatal("agent a1 not reloaded")
	}
	if got.WorkDir != "/tmp/project" {
		t.Errorf("WorkDir = %q, want /tmp/project", got.WorkDir)
	}
	if got.LLMCfg == nil {
		t.Fatal("LLMCfg lost on reload")
	}
	if got.LLMCfg.Provider != "openai" || got.LLMCfg.Model != "gpt-x" || got.LLMCfg.BaseURL != "http://x" {
		t.Errorf("LLMCfg = %+v", *got.LLMCfg)
	}
}

// ② 未设置会话级配置时回落到全局默认，且不解引用 nil。
func TestEffectiveConfigFallback(t *testing.T) {
	m := newTestManager(t)
	m.SetWorkDir("/global")
	a := m.Create("a1", "", "")

	if got := a.EffectiveWorkDir(m); got != "" {
		t.Errorf("EffectiveWorkDir = %q, want empty", got)
	}
	if got := a.EffectiveLLM(m); got.Model != "" || got.Provider != "" {
		t.Errorf("EffectiveLLM = %+v, want empty", got)
	}

	if err := m.SetAgentWorkDir("a1", "/local"); err != nil {
		t.Fatal(err)
	}
	if got := a.EffectiveWorkDir(m); got != "/local" {
		t.Errorf("EffectiveWorkDir = %q, want /local", got)
	}

	if err := m.SetAgentWorkDir("nope", "/x"); err == nil {
		t.Error("SetAgentWorkDir on missing agent should error")
	}
}

// ③ 队列串行：多条消息不会并发执行，且顺序保持。
func TestQueueSerialOrder(t *testing.T) {
	var mu sync.Mutex
	var order []string

	m := NewManager(llm.Config{Provider: "mock"}, func(event string, data any) {
		if event != "agent.message" {
			return
		}
		msg, ok := payloadMessage(data)
		if !ok || msg.Role != "user" {
			return
		}
		mu.Lock()
		order = append(order, msg.Content)
		mu.Unlock()
	})

	a := m.Create("a1", "T", "r")
	useEcho(m)
	a.Backend = "mock"
	for _, text := range []string{"one", "two", "three"} {
		if err := m.Prompt(context.Background(), PromptRequest{AgentID: a.ID, Text: text}); err != nil {
			t.Fatalf("Prompt(%s): %v", text, err)
		}
	}

	// mock 流式每 token 28ms，等队列清空即可（顺序断言才是重点）
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		a.mu.Lock()
		queueLen, status := a.QueueLen, a.Status
		a.mu.Unlock()
		if queueLen == 0 && status == StatusIdle {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	mu.Lock()
	defer mu.Unlock()
	want := []string{"one", "two", "three"}
	if len(order) != len(want) {
		t.Fatalf("order = %v, want %v", order, want)
	}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("order = %v, want %v", order, want)
		}
	}
}

// ④ Route 给目标消息加 [from X] 前缀。
func TestRoutePrefix(t *testing.T) {
	var mu sync.Mutex
	var seen []string

	m := NewManager(llm.Config{Provider: "mock"}, func(event string, data any) {
		if event != "agent.message" {
			return
		}
		msg, ok := payloadMessage(data)
		if !ok || msg.Role != "user" {
			return
		}
		mu.Lock()
		seen = append(seen, msg.Content)
		mu.Unlock()
	})

	m.Create("from", "A", "r")
	m.Create("to", "B", "r")
	if err := m.Route("from", "to", "hello"); err != nil {
		t.Fatalf("Route: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(seen)
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(seen) == 0 || !strings.Contains(seen[0], "A转给B：hello") {
		t.Fatalf("expected forward line, got %v", seen)
	}
}

// ⑤ 新会话不把 leftover 系统提示或知识库写进历史。
func TestKnowledgeInjection(t *testing.T) {
	m := newTestManager(t)
	m.SetKnowledge(&stubKnowledge{lines: []string{"约定: 用 Go 风格", "术语: agent=会话"}})
	a := m.Create("a1", "", "后端专家")
	if len(a.Messages) != 0 {
		t.Fatalf("new session should start with empty history, got %d messages: %+v", len(a.Messages), a.Messages)
	}

	m2 := newTestManager(t)
	m2.SetKnowledge(nil)
	b := m2.Create("a2", "", "后端专家")
	if len(b.Messages) != 0 {
		t.Fatalf("nil knowledge new session should also have empty history, got %+v", b.Messages)
	}
}

// 停止必须立刻生效：状态回到 idle，且不再有后续状态事件把它覆盖。
func TestStopReturnsToIdleAndStaysThere(t *testing.T) {
	var events []string
	mu := sync.Mutex{}
	m := NewManager(llm.Config{Provider: "mock"}, func(ev string, data any) {
		if ev != "agent.status" {
			return
		}
		s := payloadMap(data)
		v := fmt.Sprint(s["status"])
		mu.Lock()
		events = append(events, v)
		mu.Unlock()
	})

	a := m.Create("", "T", "r")
	useEcho(m)
	a.Backend = "mock"
	if err := m.Prompt(context.Background(), PromptRequest{AgentID: a.ID, Text: "hi"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}

	// 等它真的跑起来
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if a.Snapshot().Status == StatusRunning {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	if !m.Stop(a.ID) {
		t.Fatal("Stop 返回 false")
	}

	// 停止后状态必须是 idle，且之后不会再变回 running
	time.Sleep(400 * time.Millisecond)
	sn := a.Snapshot()
	if sn.Status != StatusIdle {
		t.Errorf("停止后状态 = %q, want idle（worker 可能在新状态事件里覆盖了它）", sn.Status)
	}

	mu.Lock()
	defer mu.Unlock()
	// 最后一条状态事件必须是 idle
	if len(events) == 0 || events[len(events)-1] != string(StatusIdle) {
		t.Errorf("最后一条状态事件 = %v, want 以 idle 结尾", events)
	}
}

// 停止后立刻发新消息必须能正常执行，不能被上一次的取消影响。
func TestPromptAfterStopWorks(t *testing.T) {
	m := NewManager(llm.Config{Provider: "mock"}, func(string, any) {})
	a := m.Create("", "T", "r")
	useEcho(m)
	a.Backend = "mock"

	if err := m.Prompt(context.Background(), PromptRequest{AgentID: a.ID, Text: "first"}); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if a.Snapshot().Status == StatusRunning {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	m.Stop(a.ID)

	if err := m.Prompt(context.Background(), PromptRequest{AgentID: a.ID, Text: "second"}); err != nil {
		t.Fatalf("Stop 后 Prompt 失败: %v", err)
	}

	deadline = time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		sn := a.Snapshot()
		if sn.Status == StatusIdle && len(sn.Messages) >= 2 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	sn := a.Snapshot()
	t.Fatalf("停止后新消息没跑完: status=%s messages=%d", sn.Status, len(sn.Messages))
}

func TestChannelTurnShowsBusyGroup(t *testing.T) {
	m := NewManager(llm.Config{Provider: "mock"}, func(string, any) {})
	a := m.Create("", "甲", "r")
	useEcho(m)
	a.Backend = "mock"
	if err := m.Prompt(context.Background(), PromptRequest{
		AgentID: a.ID, Text: "你好", ChannelID: "ch1", ChannelName: "设计群",
	}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if a.Snapshot().BusyPlace == "设计群" {
			m.Stop(a.ID)
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("忙处 = %q, want 设计群", a.Snapshot().BusyPlace)
}

func TestPrivateWaitsBehindChannelTurn(t *testing.T) {
	m := NewManager(llm.Config{Provider: "mock"}, func(string, any) {})
	a := m.Create("", "甲", "r")
	useEcho(m)
	a.Backend = "mock"
	if err := m.Prompt(context.Background(), PromptRequest{
		AgentID: a.ID, Text: "## 群聊上下文\n你: 你好", ChannelID: "ch1", ChannelName: "设计群",
	}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if a.Snapshot().Status == StatusRunning {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if a.Snapshot().Status != StatusRunning {
		t.Fatal("群这一轮没有跑起来")
	}
	if err := m.Prompt(context.Background(), PromptRequest{AgentID: a.ID, Text: "私下一句"}); err != nil {
		t.Fatal(err)
	}
	for _, msg := range a.Snapshot().Messages {
		if strings.Contains(msg.Content, "私下一句") {
			t.Fatal("私聊在群这一轮结束前就写进了会话")
		}
	}
	deadline = time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		sn := a.Snapshot()
		if sn.Status == StatusIdle {
			var priv, group bool
			for _, msg := range sn.Messages {
				if strings.Contains(msg.Content, "私下一句") {
					priv = true
				}
				if strings.Contains(msg.Content, "你好") || strings.Contains(msg.Content, "群聊上下文") {
					group = true
				}
			}
			if !priv {
				t.Fatal("群这一轮结束后私聊没有留下")
			}
			if group {
				t.Fatal("私聊里出现了群内容")
			}
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("没等到空闲，status=%s", a.Snapshot().Status)
}

func TestStopInterruptsCurrentTurn(t *testing.T) {
	m := NewManager(llm.Config{Provider: "mock"}, func(string, any) {})
	a := m.Create("", "甲", "r")
	useEcho(m)
	a.Backend = "mock"
	if err := m.Prompt(context.Background(), PromptRequest{
		AgentID: a.ID, Text: "你好", ChannelID: "ch1", ChannelName: "设计群",
	}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if a.Snapshot().Status == StatusRunning {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !m.Stop(a.ID) {
		t.Fatal("Stop 返回 false")
	}
	time.Sleep(300 * time.Millisecond)
	sn := a.Snapshot()
	if sn.Status != StatusIdle {
		t.Fatalf("停止后状态 = %s, want idle", sn.Status)
	}
	if sn.BusyPlace != "" {
		t.Fatalf("停止后仍标着忙：%s", sn.BusyPlace)
	}
	chars := sn.Chars
	time.Sleep(400 * time.Millisecond)
	if got := a.Snapshot().Chars; got != chars {
		t.Fatalf("停止后仍在产出：%d -> %d", chars, got)
	}
}

func TestStopDoesNotStopForward(t *testing.T) {
	m := newTestManager(t)
	from := m.Create("from", "甲", "r")
	to := m.Create("to", "乙", "r")
	ctx, cancel := context.WithCancel(context.Background())
	to.mu.Lock()
	to.cancel = cancel
	to.Status = StatusRunning
	to.mu.Unlock()
	m.noteRoute(from.ID, to.ID)
	if !m.Stop(from.ID) {
		t.Fatal("stop")
	}
	if ctx.Err() != nil {
		t.Fatal("Stop 不该停掉转发出去的会话")
	}
	cancel()
}

func TestStopRelatedAlsoStopsForwardAndChildren(t *testing.T) {
	m := newTestManager(t)
	from := m.Create("from", "甲", "r")
	to := m.Create("to", "乙", "r")
	child := m.create("child", "后台任务", "r", from.ID)
	ctxTo, cancelTo := context.WithCancel(context.Background())
	to.mu.Lock()
	to.cancel = cancelTo
	to.Status = StatusRunning
	to.mu.Unlock()
	ctxChild, cancelChild := context.WithCancel(context.Background())
	child.mu.Lock()
	child.cancel = cancelChild
	child.Status = StatusRunning
	child.mu.Unlock()
	m.noteRoute(from.ID, to.ID)
	if !m.StopRelated(from.ID) {
		t.Fatal("stop related")
	}
	if ctxTo.Err() == nil {
		t.Fatal("StopRelated 应停掉转发出去的会话")
	}
	if ctxChild.Err() == nil {
		t.Fatal("StopRelated 应停掉子会话")
	}
}

func TestRenamePersistsAcrossSave(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agents.json")
	m := newTestManager(t)
	if err := m.SetStore(path); err != nil {
		t.Fatal(err)
	}
	a := m.Create("a1", "甲", "前端")
	if len(a.Snapshot().Messages) != 0 {
		t.Fatalf("new session history = %+v, want empty", a.Snapshot().Messages)
	}
	if err := m.SetProfile(a.ID, "甲乙", "在修登录超时"); err != nil {
		t.Fatal(err)
	}
	m.waitSaves()
	m2 := newTestManager(t)
	if err := m2.SetStore(path); err != nil {
		t.Fatal(err)
	}
	b, ok := m2.Get("a1")
	if !ok {
		t.Fatal("missing")
	}
	sn := b.Snapshot()
	if sn.Name != "甲乙" || sn.Role != "在修登录超时" {
		t.Fatalf("name=%q role=%q", sn.Name, sn.Role)
	}
	if len(sn.Messages) != 0 {
		t.Fatalf("profile change should not rewrite history: %+v", sn.Messages)
	}
}

func TestUniqueAgentIDSkipsTaken(t *testing.T) {
	taken := map[string]*Agent{"agent-1": {}}
	if got := uniqueAgentID(1, taken); got != "agent-1-2" {
		t.Fatalf("id=%q", got)
	}
	if got := uniqueAgentID(2, taken); got != "agent-2" {
		t.Fatalf("id=%q", got)
	}
}

func TestTurnProposesUnpinnedBio(t *testing.T) {
	m := newTestManager(t)
	a := m.Create("", "甲", "前端")
	a.noteBio(m, "帮我看登录超时")
	sn := a.Snapshot()
	if sn.Role != "前端" {
		t.Fatalf("role should stay %q, got %q", "前端", sn.Role)
	}
	if sn.Proposal != "帮我看登录超时" {
		t.Fatalf("proposal=%q, want a suggestion that waits for yes", sn.Proposal)
	}
}

func TestSettleDoesNotCopyUserText(t *testing.T) {
	m := newTestManager(t)
	const role = "Go 专家，关注 API 设计、并发安全与查询效率"
	a := m.Create("", "甲", role)
	a.settle(m, PromptRequest{Text: "奇怪你刚刚还创建了一个agent 吗 ？"})
	sn := a.Snapshot()
	if sn.Role != role {
		t.Fatalf("role=%q", sn.Role)
	}
	if sn.Proposal != "" {
		t.Fatalf("proposal=%q", sn.Proposal)
	}
}

func TestPinnedBioStoresProposal(t *testing.T) {
	m := newTestManager(t)
	a := m.Create("", "甲", "前端")
	if err := m.SetProfile(a.ID, "甲", "我写的简介"); err != nil {
		t.Fatal(err)
	}
	a.noteBio(m, "这轮在查队列")
	sn := a.Snapshot()
	if sn.Role != "我写的简介" || sn.Proposal != "这轮在查队列" {
		t.Fatalf("role=%q proposal=%q", sn.Role, sn.Proposal)
	}
}

// 并发 Save：事务 / 串行写之下，读者永远不该看到半截存档。
func TestConcurrentSaveKeepsFileValid(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agents.json")
	m := newTestManager(t)
	if err := m.SetStore(path); err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, 6)
	for i := 0; i < 6; i++ {
		ids = append(ids, m.Create("", fmt.Sprintf("成员%d", i), "开发").ID)
	}

	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := m.Save(); err != nil {
				t.Errorf("Save: %v", err)
			}
		}()
	}
	wg.Wait()

	agents, err := ReadPersistedAgents(path)
	if err != nil {
		t.Fatalf("concurrent saves left unreadable store: %v", err)
	}
	if len(agents) != 6 {
		t.Fatalf("agents = %d, want 6", len(agents))
	}

	m2 := newTestManager(t)
	if err := m2.SetStore(path); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if _, ok := m2.Get(id); !ok {
			t.Fatalf("reload lost agent %s", id)
		}
	}
}

func TestCreateWithBackendInheritsSelectedModel(t *testing.T) {
	global := llm.Config{Provider: "qoder", Model: "Auto", APIKey: "k"}
	m := NewManager(global, func(string, any) {})
	a := m.CreateWithBackend("", "新会话", "通用", "loop")
	got := a.EffectiveLLM(m)
	if got.Provider != "qoder" || got.Model != "Auto" {
		t.Fatalf("新会话该继承当前模型，拿到 %+v", got)
	}
	if got.BaseURL == "" {
		t.Fatal("继承时该补上默认 BaseURL")
	}
}

func TestCreateWithBackendUsesSavedProviderWhenGlobalEmpty(t *testing.T) {
	m := NewManager(llm.Config{}, func(string, any) {})
	m.SetProviders([]llm.Config{{Provider: "qoder", Model: "DeepSeek-V4-Flash"}})
	a := m.CreateWithBackend("", "新会话", "通用", "loop")
	got := a.EffectiveLLM(m)
	if got.Provider != "qoder" || got.Model != "DeepSeek-V4-Flash" {
		t.Fatalf("该用已保存的模型，拿到 %+v", got)
	}
}

func TestCreateWithBackendWithoutGlobalModelStaysEmpty(t *testing.T) {
	m := NewManager(llm.Config{}, func(string, any) {})
	a := m.CreateWithBackend("", "新会话", "通用", "loop")
	if a.Snapshot().LLMCfg != nil {
		t.Fatalf("没有全局模型时不该伪造一份：%+v", *a.Snapshot().LLMCfg)
	}
}

func TestInternalCreateDoesNotInheritModel(t *testing.T) {
	global := llm.Config{Provider: "qoder", Model: "Auto", APIKey: "k"}
	m := NewManager(global, func(string, any) {})
	// 内部建子会话（delegate / learn / create_agent）由调用方显式设置模型，
	// create 本身不能悄悄钉住全局配置。
	a := m.create("", "子会话", "子任务", "")
	if a.Snapshot().LLMCfg != nil {
		t.Fatalf("内部 create 不该继承全局模型：%+v", *a.Snapshot().LLMCfg)
	}
}

func TestMaxConcurrentSlotAccounting(t *testing.T) {
	m := NewManager(llm.Config{Provider: "mock"}, func(string, any) {})
	m.SetMaxConcurrent(2)

	a := m.Create("", "", "r")
	req := PromptRequest{AgentID: a.ID}

	if !m.acquireSlot(a, req) {
		t.Fatal("第一个名额该拿到")
	}
	if !m.acquireSlot(a, req) {
		t.Fatal("第二个名额该拿到")
	}
	// 名额用尽后，acquireSlot 必须阻塞而不是继续放行。
	done := make(chan bool, 1)
	go func() { done <- m.acquireSlot(a, req) }()
	select {
	case <-done:
		t.Fatal("名额已满时不该再拿到")
	case <-time.After(80 * time.Millisecond):
	}

	m.releaseSlot()
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("释放后该拿到名额")
		}
	case <-time.After(time.Second):
		t.Fatal("释放后仍拿不到名额")
	}
}

func TestAcquireSlotRespectsCancel(t *testing.T) {
	m := NewManager(llm.Config{Provider: "mock"}, func(string, any) {})
	m.SetMaxConcurrent(1)
	a := m.Create("", "", "r")
	if !m.acquireSlot(a, PromptRequest{AgentID: a.ID}) {
		t.Fatal("首个名额该拿到")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if m.acquireSlot(a, PromptRequest{AgentID: a.ID, Ctx: ctx}) {
		t.Fatal("ctx 已取消时不该拿到名额")
	}
}

func TestMaxConcurrentZeroMeansUnlimited(t *testing.T) {
	m := NewManager(llm.Config{Provider: "mock"}, func(string, any) {})
	m.SetMaxConcurrent(0)
	if m.running != nil {
		t.Fatal("0 应当表示不限")
	}
	a := m.Create("", "", "r")
	for i := 0; i < 20; i++ {
		if !m.acquireSlot(a, PromptRequest{AgentID: a.ID}) {
			t.Fatal("不限并发时永远该拿到名额")
		}
	}
}
