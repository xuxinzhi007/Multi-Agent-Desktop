package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo"

	"multi-agent-desktop/internal/agent"
	"multi-agent-desktop/internal/approval"
	"multi-agent-desktop/internal/channel"
	"multi-agent-desktop/internal/config"
	"multi-agent-desktop/internal/knowledge"
	"multi-agent-desktop/internal/llm"
	"multi-agent-desktop/internal/loop"
	"multi-agent-desktop/internal/tool"
)

// newTestAPI 构造一个不连真实窗口的 API。
// 事件发到零值 Window：mygo 只在 Encode/入队时用到它，
// 零值未销毁、无 native 句柄，push 是安全 no-op（真正的 nil 会 panic）。
func newTestAPI(t *testing.T) *API {
	t.Helper()
	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "global-m"}, func(string, any) {})
	t.Cleanup(func() {
		for _, a := range mgr.List() {
			mgr.Stop(a.ID)
			mgr.Delete(a.ID)
		}
		// 排干在飞的异步落盘：后台写盘协程必须在 TempDir 清理前退出，
		// 否则 .tmp/rename 会落在目录被 RemoveAll 之后，报 directory not empty。
		mgr.WaitSaves()
		// 还要把 sessions.db 的句柄放了：Windows 上 WAL 文件被打开时删不掉，
		// TempDir 的 RemoveAll 会报 “The process cannot access the file”。
		mgr.CloseStore()
	})
	return &API{
		mgr:      mgr,
		channels: channel.NewManager(),
		win:      &mygo.Window{},
	}
}

// newWiredTestAPI 让 emitter 真正走 emitToWindow，
// 用于验证「事件 → 频道」这条链路（newTestAPI 的 emitter 是空函数，跑不到）。
func newWiredTestAPI(t *testing.T) *API {
	t.Helper()
	chMgr := channel.NewManager()
	var mgr *agent.Manager
	win := &mygo.Window{}
	mgr = agent.NewManager(llm.Config{Provider: "mock"}, func(ev string, data any) {
		emitToWindow(win, mgr, chMgr, ev, data)
	})
	t.Cleanup(func() {
		for _, a := range mgr.List() {
			mgr.Stop(a.ID)
			mgr.Delete(a.ID)
		}
		mgr.WaitSaves()
		mgr.CloseStore()
	})
	dir := t.TempDir()
	mgr.SetImageDir(dir)
	return &API{mgr: mgr, channels: chMgr, win: win, imageDir: dir}
}

// stopAll 停掉所有 agent，避免测试结束时仍有 goroutine 跑 mock 流。
func stopAll(t *testing.T, s *API) {
	t.Helper()
	for _, a := range s.mgr.List() {
		s.mgr.Stop(a.ID)
	}
	// Stop 只取消当前这一轮，worker 协程仍活着（会话还能继续用）。测试收尾
	// 必须把会话真正删掉：Delete 会 close(done)，worker 才会退出；否则下一个
	// 用例的 t.Cleanup 写内存时，这里的 worker 还在读，-race 就报在
	// execute/cancel 附近（根包 TestRouteShowsForwardInBothSessions 就是这样）。
	for _, a := range s.mgr.List() {
		s.mgr.Delete(a.ID)
	}
	s.mgr.WaitWorkers()
	s.mgr.WaitSaves()
	s.mgr.CloseStore()
}

// ListModelsFor 必须用【已保存的凭据】，不接受前端草稿。
// 曾经的实现只在前端 provider 为空时才回落全局，
// 结果用户在设置里配好 Key，会话里的模型按钮仍然报「需要配置」。
func TestListModelsForUsesSavedCredentials(t *testing.T) {
	tests := []struct {
		name      string
		globalCfg llm.Config
		provider  string
		want      []string
		wantErr   error
		wantInErr string
	}{
		{
			name:      "mock 不再是可选模型",
			globalCfg: llm.Config{Provider: "mock"},
			wantErr:   llm.ErrNotConfigured,
		},
		{
			name:      "空 provider 不是模型",
			globalCfg: llm.Config{},
			wantErr:   llm.ErrNotConfigured,
		},
		{
			name:      "provider 已配好但缺 BaseURL",
			globalCfg: llm.Config{Provider: "openai", APIKey: "sk-x"},
			wantErr:   llm.ErrNotConfigured,
			wantInErr: "Base URL",
		},
		{
			name:      "provider 已配好但缺 APIKey",
			globalCfg: llm.Config{Provider: "deepseek", BaseURL: "https://api.deepseek.com"},
			wantErr:   llm.ErrNotConfigured,
			wantInErr: "API Key",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mgr := agent.NewManager(llm.Config{}, func(string, any) {})
			mgr.Create("a1", "A1", "r")
			if tc.globalCfg.Provider != "" {
				if err := mgr.SetAgentLLM("a1", tc.globalCfg); err != nil {
					t.Fatal(err)
				}
			}
			s := &API{mgr: mgr, channels: channel.NewManager(), win: &mygo.Window{}}

			models, err := s.ListModelsFor(context.Background(), "a1", tc.provider)
			if tc.wantErr != nil {
				if err == nil {
					t.Fatalf("期望错误 %v，实际得到 %v", tc.wantErr, models)
				}
				if !errors.Is(err, tc.wantErr) {
					t.Errorf("错误 = %v, want 包含 %v", err, tc.wantErr)
				}
				if tc.wantInErr != "" && !strings.Contains(err.Error(), tc.wantInErr) {
					t.Errorf("错误信息 %q 应当包含 %q，让用户知道该填什么", err, tc.wantInErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ListModelsFor: %v", err)
			}
			if len(models) != len(tc.want) {
				t.Fatalf("models = %v, want %v", models, tc.want)
			}
		})
	}
}

func TestDoubaoCLIProviderNeedsNoCredentials(t *testing.T) {
	mgr := agent.NewManager(llm.Config{Provider: "mock"}, func(string, any) {})
	mgr.Create("a1", "A1", "r")
	s := &API{mgr: mgr, channels: channel.NewManager(), win: &mygo.Window{}}
	_, err := s.ListModelsFor(context.Background(), "a1", llm.DoubaoCLIProvider)
	if errors.Is(err, llm.ErrNotConfigured) {
		t.Fatalf("豆包 CLI 不该要求填 API Key，实际: %v", err)
	}
}

// ProvidersStatus 要如实反映「配好了没有」。
func TestProvidersStatus(t *testing.T) {
	mgr := agent.NewManager(llm.Config{
		Provider: "deepseek",
		BaseURL:  "https://api.deepseek.com",
		APIKey:   "sk-x",
		Model:    "deepseek-chat",
	}, func(string, any) {})
	s := &API{mgr: mgr, channels: channel.NewManager(), win: &mygo.Window{}}

	byID := map[string]ProviderStatus{}
	for _, st := range s.ProvidersStatus() {
		byID[st.ID] = st
	}

	if _, ok := byID["llamacpp"]; ok {
		t.Error("llamacpp 已移除，不该再出现在列表里")
	}
	if _, ok := byID["mock"]; ok {
		t.Error("mock 已下线，不该再出现在列表里")
	}
	if byID["ollama"].ID != "" {
		t.Error("ollama 已移除，不该再出现在列表里")
	}
	ds := byID["deepseek"]
	if !ds.Ready || !ds.HasKey || ds.Model != "deepseek-chat" {
		t.Errorf("deepseek 已配齐，状态 = %+v", ds)
	}
	oa := byID["openai"]
	if oa.Ready {
		t.Errorf("openai 没配，不该是 ready: %+v", oa)
	}
	if !strings.Contains(oa.Reason, "Base URL") {
		t.Errorf("openai 的未就绪原因 = %q, 应当提示缺 Base URL", oa.Reason)
	}
}

func TestSaveProviderKeepsList(t *testing.T) {
	s := newTestAPI(t)
	st, err := config.Open(filepath.Join(t.TempDir(), config.FileName))
	if err != nil {
		t.Fatal(err)
	}
	s.settings = st
	ctx := context.Background()
	dead := "http://127.0.0.1:1"
	if _, err := s.SaveProvider(ctx, llm.Config{Provider: "openai", BaseURL: dead, APIKey: "sk-test"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveProvider(ctx, llm.Config{Provider: "deepseek", BaseURL: dead, APIKey: "sk-1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveProvider(ctx, llm.Config{Provider: "deepseek", BaseURL: dead}); err != nil {
		t.Fatal(err)
	}
	got, ok := s.mgr.SavedProvider("deepseek")
	if !ok || got.APIKey != "sk-1" {
		t.Fatalf("deepseek = %+v ok=%v", got, ok)
	}
	saved := 0
	for _, row := range s.ListProviderEndpoints(ctx) {
		if !row.Saved {
			continue
		}
		saved++
		if row.OK {
			t.Fatalf("%s 连的是关闭端口，不该生效", row.Provider)
		}
	}
	if saved != 2 {
		t.Fatalf("saved = %d", saved)
	}
	again, err := config.Open(st.Path())
	if err != nil {
		t.Fatal(err)
	}
	if len(again.Get().Providers) != 2 {
		t.Fatalf("disk providers = %+v", again.Get().Providers)
	}
}

// TC-001/007 的 API 层 —— SetAgentWorkDir / SetAgentLLM 返回更新后的 AgentView，
// 且不影响其他会话；GetAgentConfig 反映会话级覆盖。
func TestAPISessionConfig(t *testing.T) {
	s := newTestAPI(t)
	defer stopAll(t, s)
	s.mgr.SetWorkDir("/global")

	a1, _ := s.CreateAgent(CreateAgentRequest{Name: "A1", Role: "r"})
	a2, _ := s.CreateAgent(CreateAgentRequest{Name: "A2", Role: "r"})

	v1, err := s.SetAgentWorkDir(a1.ID, "/tmp/a1")
	if err != nil {
		t.Fatalf("SetAgentWorkDir(%q, \"/tmp/a1\"): %v", a1.ID, err)
	}
	if v1.WorkDir != "/tmp/a1" {
		t.Errorf("SetAgentWorkDir(%q): view.WorkDir = %q, want %q", a1.ID, v1.WorkDir, "/tmp/a1")
	}
	if v2, _ := s.mgr.Get(a2.ID); v2.EffectiveWorkDir(s.mgr) != "" {
		t.Errorf("SetAgentWorkDir(%q): sibling a2 WorkDir = %q, want empty",
			a1.ID, v2.EffectiveWorkDir(s.mgr))
	}

	cfg := LLMConfig{Provider: "openai", BaseURL: "http://x", Model: "agent-m"}
	v1, err = s.SetAgentLLM(a1.ID, cfg)
	if err != nil {
		t.Fatalf("SetAgentLLM(%q, %+v): %v", a1.ID, cfg, err)
	}
	if v1.LLM == nil || v1.LLM.Model != "agent-m" {
		t.Errorf("SetAgentLLM(%q): view.LLM = %+v, want Model=agent-m", a1.ID, v1.LLM)
	}
	if got := s.GetAgentConfig(a1.ID); got.Model != "agent-m" {
		t.Errorf("GetAgentConfig(%q).Model = %q, want %q", a1.ID, got.Model, "agent-m")
	}
	// 要守的不变量是「a1 的会话级覆盖不泄漏给 a2」。
	// a2 继承全局默认模型是对的（否则新会话开出来就没模型，第一轮必失败），
	// 所以这里断言的是「不等于 a1 那份」，而不是「必须为空」。
	if got := s.GetAgentConfig(a2.ID); got.Model == "agent-m" {
		t.Errorf("GetAgentConfig(%q) = %+v，a1 的会话级模型泄漏给了兄弟会话", a2.ID, got)
	}

	keyed := LLMConfig{Provider: "openai", BaseURL: "http://x", APIKey: "sk-live", Model: "agent-m"}
	if _, err := s.SetAgentLLM(a1.ID, keyed); err != nil {
		t.Fatalf("SetAgentLLM with key: %v", err)
	}
	if got := s.GetAgentConfig(a1.ID); got.APIKey != "" {
		t.Errorf("GetAgentConfig APIKey = %q, want empty", got.APIKey)
	}
	if got := s.mgr.LLMConfigFor(a1.ID); got.APIKey != "sk-live" {
		t.Errorf("stored APIKey = %q, want sk-live", got.APIKey)
	}
	if _, err := s.SetAgentLLM(a1.ID, LLMConfig{Provider: "openai", BaseURL: "http://x", Model: "agent-m"}); err != nil {
		t.Fatalf("SetAgentLLM blank key: %v", err)
	}
	if got := s.mgr.LLMConfigFor(a1.ID); got.APIKey != "sk-live" {
		t.Errorf("blank save wiped APIKey, got %q", got.APIKey)
	}
	s.SetLLMConfig(LLMConfig{Provider: "openai", APIKey: "sk-global", Model: "g"})
	if got := s.GetLLMConfig(); got.APIKey != "" || got.Model != "g" {
		t.Errorf("GetLLMConfig = %+v, want model g and no key", got)
	}
	s.SetLLMConfig(LLMConfig{Provider: "openai", Model: "g2"})
	if got := s.mgr.LLMConfig(); got.APIKey != "sk-global" || got.Model != "g2" {
		t.Errorf("blank global save = %+v, want key kept and model g2", got)
	}

	// 对不存在的会话必须返回错误，不能 panic。
	if _, err := s.SetAgentWorkDir("NOPE", "/x"); err == nil {
		t.Error("SetAgentWorkDir(\"NOPE\") = nil error, want error")
	}
	if _, err := s.SetAgentLLM("NOPE", cfg); err == nil {
		t.Error("SetAgentLLM(\"NOPE\") = nil error, want error")
	}
}

// 网页连的执行端没有窗口。这些操作必须把事件送到总线上，不能在 Emit(nil) 上崩掉。
func TestNilWindowStillPublishes(t *testing.T) {
	var got []string
	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "m"}, func(ev string, _ any) {
		got = append(got, ev)
	})
	t.Cleanup(func() {
		for _, a := range mgr.List() {
			mgr.Stop(a.ID)
			mgr.Delete(a.ID)
		}
		mgr.WaitSaves()
		mgr.CloseStore()
	})
	s := &API{mgr: mgr, channels: channel.NewManager()}
	a, err := s.CreateAgent(CreateAgentRequest{Name: "网页", Role: "r"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetAgentWorkDir(a.ID, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	s.SetLLMConfig(LLMConfig{Provider: "mock", Model: "m2"})
	s.CreateChannel("房间", nil, "discuss")
	for _, ev := range []string{"agent.config", "llm.config", "channel.created"} {
		if !slices.Contains(got, ev) {
			t.Errorf("nil window dropped %s, got %v", ev, got)
		}
	}
}

// TC-022 —— AttachNoteToAgent 改引用集合（不再追加 system message）。
// attach 幂等；detach 可撤销；引用集合能过 Save/Load 往返。
func TestAttachNoteToAgent(t *testing.T) {
	s := newTestAPI(t)
	defer stopAll(t, s)
	s.kb = newTestKB(t)
	a, _ := s.CreateAgent(CreateAgentRequest{Name: "A1", Role: "r"})

	note, err := s.UpsertNote(KnowledgeNote{Title: "约定", Body: "用 Go 风格"})
	if err != nil {
		t.Fatalf("UpsertNote: %v", err)
	}

	before := len(a.Messages)

	// attach 一次：Knowledge 含该 ID，Messages 不变
	v, err := s.AttachNoteToAgent(note.ID, a.ID)
	if err != nil {
		t.Fatalf("AttachNoteToAgent(%q, %q): %v", note.ID, a.ID, err)
	}
	if len(v.Messages) != before {
		t.Errorf("attach 后 len(Messages) = %d, want %d（不应追加 system message）", len(v.Messages), before)
	}
	if !containsID(v.Knowledge, note.ID) {
		t.Errorf("attach 后 Knowledge = %v, want 含 %q", v.Knowledge, note.ID)
	}

	// attach 同一条两次：幂等，只出现一次
	if _, err := s.AttachNoteToAgent(note.ID, a.ID); err != nil {
		t.Fatalf("second attach: %v", err)
	}
	ids := s.GetAgentKnowledge(a.ID)
	if n := countID(ids, note.ID); n != 1 {
		t.Errorf("重复 attach 后 %q 出现 %d 次, want 1", note.ID, n)
	}

	// Save/Load 往返：引用集合不丢
	// 手动建目录并在清理前等待异步落盘，避免与 t.TempDir 的 RemoveAll 竞争
	tmpDir, err := os.MkdirTemp("", "mad-attach-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() {
		_ = s.mgr.Save() // 同步落盘，确保没有在途写
		time.Sleep(50 * time.Millisecond)
		_ = os.RemoveAll(tmpDir)
	})
	store := filepath.Join(tmpDir, "agents.json")
	if err := s.mgr.SetStore(store); err != nil {
		t.Fatalf("SetStore: %v", err)
	}
	s.mgr.Save()
	if got := s.GetAgentKnowledge(a.ID); !containsID(got, note.ID) {
		t.Errorf("Save 后 Knowledge = %v, want 含 %q", got, note.ID)
	}

	// detach 撤销（先同步落盘，避免 TempDir 清理时异步 Save 仍在写）
	_ = s.mgr.Save()
	v2, err := s.DetachNoteFromAgent(note.ID, a.ID)
	if err != nil {
		t.Fatalf("DetachNoteFromAgent: %v", err)
	}
	if containsID(v2.Knowledge, note.ID) {
		t.Errorf("detach 后 Knowledge = %v, want 不含 %q", v2.Knowledge, note.ID)
	}

	// 异常路径
	if _, err := s.AttachNoteToAgent("ghost", a.ID); err == nil {
		t.Error("AttachNoteToAgent(\"ghost\") = nil error, want error")
	}
	if _, err := s.AttachNoteToAgent(note.ID, "NOPE"); err == nil {
		t.Error("AttachNoteToAgent(note, \"NOPE\") = nil error, want error")
	}

	// 收尾：同步落盘后把 store 清空，避免异步 Save 与 TempDir 清理竞争
	_ = s.mgr.Save()
	_ = s.mgr.SetStore("")
}

func containsID(ids []string, want string) bool { return countID(ids, want) > 0 }

func countID(ids []string, want string) int {
	n := 0
	for _, id := range ids {
		if id == want {
			n++
		}
	}
	return n
}

// TC-024 —— 0 成员频道仍然记录消息，且 SendToChannel 不报错。
func TestSendToChannelNoMembers(t *testing.T) {
	s := newTestAPI(t)
	defer stopAll(t, s)

	ch := s.CreateChannel("空频道", nil, "")
	if err := s.SendToChannel(context.Background(), ch.ID, "user", "你", "hello"); err != nil {
		t.Fatalf("SendToChannel(%q) with 0 members: %v", ch.ID, err)
	}
	got, ok := s.channels.Get(ch.ID)
	if !ok {
		t.Fatalf("Get(%q) not found after SendToChannel", ch.ID)
	}
	if len(got.Messages) != 1 {
		t.Fatalf("SendToChannel(%q): len(Messages) = %d, want 1", ch.ID, len(got.Messages))
	}
	if got.Messages[0].Text != "hello" || got.Messages[0].FromName != "你" {
		t.Errorf("SendToChannel(%q): Messages[0] = %+v, want text=hello fromName=你", ch.ID, got.Messages[0])
	}
}

// TC-026 —— 单个接收者失败不中断其他成员，错误合并返回；消息仍落库。
//
// 为了让"接收者失败"可确定性构造，这里把 channel 成员留成一个已被删除的
// agent ID（Manager.Get 必然失败）——比"把队列灌满再抢时间"更稳定：
// 队列是 32 缓冲且 worker 持续消费，灌满本身是有竞态的。
func TestSendToChannelPartialFailureKeepsOthers(t *testing.T) {
	s := newTestAPI(t)
	defer stopAll(t, s)

	gone, _ := s.CreateAgent(CreateAgentRequest{Name: "Gone", Role: "r"})
	healthy, _ := s.CreateAgent(CreateAgentRequest{Name: "Healthy", Role: "r"})

	ch := s.CreateChannel("g", []string{gone.ID, healthy.ID}, "")
	if _, err := s.channels.SetSpeaker(ch.ID, healthy.ID); err != nil {
		t.Fatalf("SetSpeaker: %v", err)
	}
	// 直接删 manager 里的 agent，但保留频道成员（模拟"成员表与 agent 表不一致"），
	// 这样 SendToChannel 的 Prompt 会稳定返回 "agent ... not found"。
	if ok := s.mgr.Delete(gone.ID); !ok {
		t.Fatalf("mgr.Delete(%q) = false, want true", gone.ID)
	}

	err := s.SendToChannel(context.Background(), ch.ID, "user", "你", "hi")
	if err == nil {
		t.Fatalf("SendToChannel(%q) with a missing recipient: err = nil, want merged error", ch.ID)
	}
	if !strings.Contains(err.Error(), "部分成员未能接收") {
		t.Errorf("SendToChannel(%q): error = %q, want containing %q", ch.ID, err, "部分成员未能接收")
	}
	if !strings.Contains(err.Error(), gone.ID) {
		t.Errorf("SendToChannel(%q): error = %q, want it to mention missing agent %q", ch.ID, err, gone.ID)
	}

	// 消息必须已落库（即使有成员失败）。
	got, ok := s.channels.Get(ch.ID)
	if !ok {
		t.Fatalf("Get(%q) not found after SendToChannel", ch.ID)
	}
	if len(got.Messages) != 1 {
		t.Errorf("SendToChannel(%q) with a failing member: len(Messages) = %d, want 1", ch.ID, len(got.Messages))
	}

	// 健康的成员必须仍然被投递。群里的原文不写进他的私聊。
	var delivered bool
	for _, d := range got.Messages[0].Deliveries {
		if d.AgentID == healthy.ID && d.Status == "delivered" {
			delivered = true
		}
	}
	if !delivered {
		t.Fatalf("healthy delivery = %+v, want delivered", got.Messages[0].Deliveries)
	}
	deadline := time.Now().Add(8 * time.Second)
	saw := false
	for time.Now().Before(deadline) {
		a, _ := s.mgr.Get(healthy.ID)
		sn := a.Snapshot()
		if sn.Status == agent.StatusRunning || sn.BusyPlace != "" {
			saw = true
		}
		if sn.Status == agent.StatusError || (saw && sn.Status == agent.StatusIdle) {
			for _, m := range sn.Messages {
				if strings.Contains(m.Content, "hi") || strings.Contains(m.Content, "群聊上下文") {
					t.Fatalf("群消息写进了私聊：%q", m.Content)
				}
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	a, _ := s.mgr.Get(healthy.ID)
	t.Fatalf("SendToChannel(%q): healthy agent %q did not finish the channel turn (status=%s messages=%+v)",
		ch.ID, healthy.ID, a.Snapshot().Status, messagesOf(a))
}

// TC-028 —— 删 agent 后频道成员被清理，List 中也不再有该 agent。
func TestDeleteAgentRemovesChannelMember(t *testing.T) {
	s := newTestAPI(t)
	defer stopAll(t, s)

	a1, _ := s.CreateAgent(CreateAgentRequest{Name: "A1", Role: "r"})
	a2, _ := s.CreateAgent(CreateAgentRequest{Name: "A2", Role: "r"})
	ch := s.CreateChannel("g", []string{a1.ID, a2.ID}, "")

	if ok := s.DeleteAgent(a1.ID); !ok {
		t.Fatalf("DeleteAgent(%q) = false, want true", a1.ID)
	}

	got, ok := s.channels.Get(ch.ID)
	if !ok {
		t.Fatalf("Get(%q) not found after DeleteAgent", ch.ID)
	}
	if len(got.Members) != 1 || got.Members[0] != a2.ID {
		t.Errorf("DeleteAgent(%q): members = %v, want [%s]", a1.ID, got.Members, a2.ID)
	}
	for _, a := range s.ListAgents() {
		if a.ID == a1.ID {
			t.Errorf("DeleteAgent(%q): agent still listed", a1.ID)
		}
	}
}

// toXxx 纯函数：畸形负载返回 ok=false 而非 panic（win==nil 可测的契约）。
func TestEventPayloadDecoders(t *testing.T) {
	malformed := []any{"string", 42, nil, struct{}{}}
	for _, payload := range malformed {
		if v, ok := toAgentCreated(payload); ok {
			t.Errorf("toAgentCreated(%#v) = (%+v, true), want ok=false", payload, v)
		}
		if v, ok := toAgentDeleted(payload); ok {
			t.Errorf("toAgentDeleted(%#v) = (%q, true), want ok=false", payload, v)
		}
		if v, ok := toAgentStatus(payload); ok {
			t.Errorf("toAgentStatus(%#v) = (%+v, true), want ok=false", payload, v)
		}
		if v, ok := toAgentDelta(payload); ok {
			t.Errorf("toAgentDelta(%#v) = (%+v, true), want ok=false", payload, v)
		}
		if v, ok := toAgentMessage(payload); ok {
			t.Errorf("toAgentMessage(%#v) = (%+v, true), want ok=false", payload, v)
		}
		if v, ok := toAgentError(payload); ok {
			t.Errorf("toAgentError(%#v) = (%+v, true), want ok=false", payload, v)
		}
		if v, ok := toToolStart(payload); ok {
			t.Errorf("toToolStart(%#v) = (%+v, true), want ok=false", payload, v)
		}
	}
}

// agent.created 负载必须把 workDir / llmCfg 映射到 AgentView。
func TestToAgentCreatedMapsSessionConfig(t *testing.T) {
	cfg := &llm.Config{Provider: "openai", BaseURL: "http://x", Model: "m"}
	payload := map[string]any{
		"id":        "a1",
		"name":      "A1",
		"role":      "r",
		"color":     "#fff",
		"status":    "idle",
		"createdAt": int64(1700000000),
		"messages":  []llm.Message{{Role: "user", Content: "hi"}},
		"queueLen":  0,
		"backend":   "mock",
		"workDir":   "/tmp/w",
		"llmCfg":    cfg,
	}

	v, ok := toAgentCreated(payload)
	if !ok {
		t.Fatalf("toAgentCreated(%+v) = ok=false, want true", payload)
	}
	if v.WorkDir != "/tmp/w" {
		t.Errorf("toAgentCreated: WorkDir = %q, want %q", v.WorkDir, "/tmp/w")
	}
	if v.LLM == nil || v.LLM.Model != "m" || v.LLM.Provider != "openai" {
		t.Errorf("toAgentCreated: LLM = %+v, want %+v", v.LLM, cfg)
	}
	if v.CreatedAt != 1700000000 {
		t.Errorf("toAgentCreated: CreatedAt = %d, want 1700000000", v.CreatedAt)
	}
	if len(v.Messages) != 1 || v.Messages[0].Content != "hi" {
		t.Errorf("toAgentCreated: Messages = %+v, want one user message", v.Messages)
	}
}

// nil llmCfg 必须映射成 nil（这个会话还没选模型）。
func TestToAgentCreatedNilLLM(t *testing.T) {
	v, ok := toAgentCreated(map[string]any{"id": "a1", "llmCfg": nil, "messages": []llm.Message{}})
	if !ok {
		t.Fatal("toAgentCreated with llmCfg=nil = ok=false, want true")
	}
	if v.LLM != nil {
		t.Errorf("toAgentCreated with llmCfg=nil: LLM = %+v, want nil", v.LLM)
	}
}

// agent.message 解码必须带出 tokensIn/tokensOut。
func TestToAgentMessageTokens(t *testing.T) {
	payload := map[string]any{
		"id":        "a1",
		"message":   llm.Message{Role: "assistant", Content: "ok"},
		"tokensIn":  12,
		"tokensOut": 34,
	}
	evt, ok := toAgentMessage(payload)
	if !ok {
		t.Fatalf("toAgentMessage(%+v) = ok=false, want true", payload)
	}
	if evt.TokensIn != 12 || evt.TokensOut != 34 {
		t.Errorf("toAgentMessage: tokens = (%d, %d), want (12, 34)", evt.TokensIn, evt.TokensOut)
	}
	if evt.Message.Content != "ok" {
		t.Errorf("toAgentMessage: Message.Content = %q, want %q", evt.Message.Content, "ok")
	}
}

// knowledgeProvider 适配层：限制注入条数、空正文只出标题、nil 安全。
func TestKnowledgeProviderNotesForSystemPrompt(t *testing.T) {
	kb := newTestKB(t)

	var none knowledgeProvider
	if got := none.NotesForSystemPrompt(); got != nil {
		t.Errorf("zero knowledgeProvider.NotesForSystemPrompt() = %v, want nil", got)
	}

	if got := (&knowledgeProvider{store: kb}).NotesForSystemPrompt(); got != nil {
		t.Errorf("empty store NotesForSystemPrompt() = %v, want nil (no empty section)", got)
	}

	for i := 0; i < maxKnowledgeLines+4; i++ {
		if _, err := kb.Upsert(knowledgeNoteAt(i)); err != nil {
			t.Fatalf("Upsert #%d: %v", i, err)
		}
	}
	lines := (&knowledgeProvider{store: kb}).NotesForSystemPrompt()
	if len(lines) != maxKnowledgeLines {
		t.Fatalf("NotesForSystemPrompt(): len = %d, want capped %d", len(lines), maxKnowledgeLines)
	}
	for i, line := range lines {
		if line == "" {
			t.Errorf("NotesForSystemPrompt(): line %d is empty", i)
		}
	}
}

func TestKnowledgeProviderViewAttachedOnly(t *testing.T) {
	kb := newTestKB(t)
	attached, err := kb.Upsert(knowledge.Note{ID: "keep", Title: "已挂约定", Body: "只应出现在目录里", Source: "manual"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kb.Upsert(knowledge.Note{ID: "noise", Title: "全库噪音", Body: "不应出现在目录里", Source: "auto"}); err != nil {
		t.Fatal(err)
	}
	prov := &knowledgeProvider{store: kb}

	block, ids := prov.View("a1", "后端", nil, "随便问问", 1600)
	if block != "" || len(ids) != 0 {
		t.Fatalf("no attachments should not dump the library: block=%q ids=%v", block, ids)
	}

	block, ids = prov.View("a1", "后端", []string{attached.ID, "missing"}, "", 1600)
	if len(ids) != 1 || ids[0] != "keep" {
		t.Fatalf("ids=%v, want only attached keep", ids)
	}
	if !strings.Contains(block, "已挂约定") || !strings.Contains(block, "手动") {
		t.Fatalf("catalog should list attached title and source: %q", block)
	}
	if strings.Contains(block, "全库噪音") {
		t.Fatalf("catalog must not include unattached notes: %q", block)
	}
	if strings.Contains(block, "可查的知识") {
		t.Fatalf("catalog wording should no longer describe a whole-library index: %q", block)
	}
}

// TC-029 —— SendToChannel 只推频道消息，不重复创建频道；
// 成员回复走 agent.message（频道 Messages 只有用户那一条）。
func TestSendToChannelDoesNotDuplicateChannel(t *testing.T) {
	s := newTestAPI(t)
	defer stopAll(t, s)

	a, _ := s.CreateAgent(CreateAgentRequest{Name: "A1", Role: "r"})
	if raw, ok := s.mgr.Get(a.ID); ok {
		s.mgr.SetTestModel(loop.FixedModel{})
		raw.Backend = "mock"
	}
	ch := s.CreateChannel("g", []string{a.ID}, "")
	if _, err := s.channels.SetSpeaker(ch.ID, a.ID); err != nil {
		t.Fatalf("SetSpeaker: %v", err)
	}

	if got := len(s.ListChannels()); got != 1 {
		t.Fatalf("CreateChannel: len(ListChannels()) = %d, want 1", got)
	}
	if err := s.SendToChannel(context.Background(), ch.ID, "user", "你", "hi"); err != nil {
		t.Fatalf("SendToChannel(%q): %v", ch.ID, err)
	}
	if got := len(s.ListChannels()); got != 1 {
		t.Errorf("SendToChannel(%q): len(ListChannels()) = %d, want 1 (no duplicate channel)", ch.ID, got)
	}

	got, _ := s.channels.Get(ch.ID)
	if len(got.Messages) != 1 {
		t.Fatalf("SendToChannel(%q): len(Messages) = %d, want 1 (only the user message)", ch.ID, len(got.Messages))
	}
	if got.Messages[0].FromID != "user" {
		t.Errorf("SendToChannel(%q): Messages[0].FromID = %q, want %q", ch.ID, got.Messages[0].FromID, "user")
	}

	// 成员的回复写回群，不写进私聊。
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		raw, _ := s.mgr.Get(a.ID)
		sn := raw.Snapshot()
		if sn.Status == agent.StatusIdle && sn.Chars > 0 {
			for _, m := range sn.Messages {
				if strings.Contains(m.Content, "hi") || strings.Contains(m.Content, "群聊上下文") {
					t.Fatalf("群消息写进了私聊：%q", m.Content)
				}
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	raw, _ := s.mgr.Get(a.ID)
	t.Fatalf("agent %q did not finish (status=%s Messages=%+v)", a.ID, raw.Snapshot().Status, messagesOf(raw))
}

// TestChannelReplyLandsInChannel —— 群聊回复必须写回频道。
// 这条测试在修复 PromptRequest.ChannelID 之前是红的：
// agent 跑了 150+ delta，但频道里始终只有用户那一条。
func TestChannelReplyLandsInChannel(t *testing.T) {
	s := newWiredTestAPI(t)
	defer stopAll(t, s)

	a, _ := s.CreateAgent(CreateAgentRequest{Name: "A1", Role: "后端"})
	if raw, ok := s.mgr.Get(a.ID); ok {
		s.mgr.SetTestModel(loop.FixedModel{})
		raw.Backend = "mock"
	}
	ch := s.CreateChannel("测试群", []string{a.ID}, "")
	if _, err := s.channels.SetSpeaker(ch.ID, a.ID); err != nil {
		t.Fatalf("SetSpeaker: %v", err)
	}

	if err := s.SendToChannel(context.Background(), ch.ID, "user", "你", "hello"); err != nil {
		t.Fatalf("SendToChannel: %v", err)
	}

	// 等 agent 跑完（mock 流会发很多 delta）
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		got, _ := s.channels.Get(ch.ID)
		if len(got.Messages) >= 2 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	got, _ := s.channels.Get(ch.ID)
	if len(got.Messages) != 2 {
		t.Fatalf("频道消息数 = %d, want 2（用户 1 + agent 1）", len(got.Messages))
	}
	if got.Messages[0].FromID != "user" {
		t.Errorf("第 1 条 fromID = %q, want user", got.Messages[0].FromID)
	}
	if got.Messages[1].FromID != a.ID {
		t.Errorf("第 2 条 fromID = %q, want %q（agent 的回复应写回频道）", got.Messages[1].FromID, a.ID)
	}
	if got.Messages[1].Text == "" {
		t.Error("第 2 条 text 为空")
	}
}

// TestSendToChannelTranscriptExcludesCurrent —— transcript 不应重复包含本轮消息。
func TestSendToChannelTranscriptExcludesCurrent(t *testing.T) {
	s := newWiredTestAPI(t)
	defer stopAll(t, s)

	a, _ := s.CreateAgent(CreateAgentRequest{Name: "A1", Role: "后端"})
	if raw, ok := s.mgr.Get(a.ID); ok {
		s.mgr.SetTestModel(loop.FixedModel{})
		raw.Backend = "mock"
	}
	ch := s.CreateChannel("测试群", []string{a.ID}, "")
	if _, err := s.channels.SetSpeaker(ch.ID, a.ID); err != nil {
		t.Fatalf("SetSpeaker: %v", err)
	}

	if err := s.SendToChannel(context.Background(), ch.ID, "user", "你", "第一句"); err != nil {
		t.Fatalf("SendToChannel: %v", err)
	}
	// 等第一条回复落库
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		got, _ := s.channels.Get(ch.ID)
		if len(got.Messages) >= 2 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	// 发第二条，检查 agent 的 user message 里「第二句」只出现一次
	if err := s.SendToChannel(context.Background(), ch.ID, "user", "你", "第二句"); err != nil {
		t.Fatalf("SendToChannel #2: %v", err)
	}
	deadline = time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		got, _ := s.channels.Get(ch.ID)
		if len(got.Messages) >= 4 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	// 从 agent 历史里找含「第二句」的 user 消息
	raw, ok := s.mgr.Get(a.ID)
	if !ok {
		t.Fatal("agent 不存在")
	}
	snap := raw.Snapshot()
	for _, m := range snap.Messages {
		if strings.Contains(m.Content, "第二句") || strings.Contains(m.Content, "第一句") || strings.Contains(m.Content, "群聊上下文") {
			t.Fatalf("群消息写进了私聊：%q", m.Content)
		}
	}
}

// TC-040 —— mock 对话结束后 agent 必须回到 idle，不能卡在 blocked。
//
// 曾经 demoTrail 在每轮 mock 对话里伪造 tool.start 事件，前端收到后调
// blockAgent 把 agent 标成「在等人」，而真实审批流不存在，永远无人解除。
// demoTrail 删除后这个假状态不应再出现。
func TestMockPromptDoesNotLeaveAgentBlocked(t *testing.T) {
	s := newWiredTestAPI(t)
	defer stopAll(t, s)

	a, _ := s.CreateAgent(CreateAgentRequest{Name: "A", Role: "后端"})
	if raw, ok := s.mgr.Get(a.ID); ok {
		s.mgr.SetTestModel(loop.FixedModel{})
		raw.Backend = "mock"
	}
	if err := s.PromptAgent(context.Background(), PromptRequest{AgentID: a.ID, Text: "你好"}); err != nil {
		t.Fatalf("PromptAgent: %v", err)
	}

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		got, ok := s.mgr.Get(a.ID)
		if !ok {
			t.Fatal("agent 消失")
		}
		sn := got.Snapshot()
		if sn.Status == agent.StatusBlocked {
			t.Fatalf("agent 卡在 blocked（reason=%q）：mock 路径不应产生假审批状态", sn.BlockedReason)
		}
		if sn.Status == agent.StatusIdle && len(sn.Messages) >= 2 {
			return // 正常收尾
		}
		time.Sleep(50 * time.Millisecond)
	}
	got, _ := s.mgr.Get(a.ID)
	t.Fatalf("等待 mock 对话完成超时，最终状态 = %s", got.Snapshot().Status)
}

func TestGroupReplyStaysOutOfPrivate(t *testing.T) {
	s := newWiredTestAPI(t)
	defer stopAll(t, s)

	speaker, _ := s.CreateAgent(CreateAgentRequest{Name: "甲", Role: "后端"})
	other, _ := s.CreateAgent(CreateAgentRequest{Name: "乙", Role: "前端"})
	for _, id := range []string{speaker.ID, other.ID} {
		if raw, ok := s.mgr.Get(id); ok {
			s.mgr.SetTestModel(loop.FixedModel{})
			raw.Backend = "mock"
		}
	}
	ch := s.CreateChannel("设计群", []string{speaker.ID, other.ID}, "")
	if _, err := s.channels.SetSpeaker(ch.ID, speaker.ID); err != nil {
		t.Fatalf("SetSpeaker: %v", err)
	}
	if err := s.SendToChannel(context.Background(), ch.ID, "user", "你", "你好"); err != nil {
		t.Fatalf("SendToChannel: %v", err)
	}

	deadline := time.Now().Add(10 * time.Second)
	var got channel.Channel
	for time.Now().Before(deadline) {
		got, _ = s.channels.Get(ch.ID)
		if len(got.Messages) >= 2 {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if len(got.Messages) != 2 {
		t.Fatalf("群消息数 = %d, want 2（用户原文 + 恰好一个成员）", len(got.Messages))
	}
	if got.Messages[0].Text != "你好" || got.Messages[0].FromName != "你" {
		t.Fatalf("群原文 = %+v, want 你/你好", got.Messages[0])
	}
	if got.Messages[1].FromID != speaker.ID {
		t.Fatalf("接话人 = %s, want %s", got.Messages[1].FromID, speaker.ID)
	}
	time.Sleep(200 * time.Millisecond)
	got, _ = s.channels.Get(ch.ID)
	if len(got.Messages) != 2 {
		t.Fatalf("接话后又多了消息，条数 = %d", len(got.Messages))
	}

	raw, _ := s.mgr.Get(speaker.ID)
	for _, m := range raw.Snapshot().Messages {
		if strings.Contains(m.Content, "你好") || strings.Contains(m.Content, "群聊上下文") {
			t.Fatalf("私聊里出现群内容：%q", m.Content)
		}
	}
	otherRaw, _ := s.mgr.Get(other.ID)
	for _, m := range otherRaw.Snapshot().Messages {
		if strings.Contains(m.Content, "你好") || strings.Contains(m.Content, "群聊上下文") {
			t.Fatalf("未被点名的私聊里出现群内容：%q", m.Content)
		}
	}
}

func TestPrivateSendDoesNotTouchChannels(t *testing.T) {
	s := newWiredTestAPI(t)
	defer stopAll(t, s)

	a, _ := s.CreateAgent(CreateAgentRequest{Name: "甲", Role: "后端"})
	if raw, ok := s.mgr.Get(a.ID); ok {
		s.mgr.SetTestModel(loop.FixedModel{})
		raw.Backend = "mock"
	}
	ch := s.CreateChannel("设计群", []string{a.ID}, "")
	if _, err := s.channels.AddMessage(ch.ID, "user", "你", "已有的群消息"); err != nil {
		t.Fatal(err)
	}
	before, _ := s.channels.Get(ch.ID)
	if err := s.PromptAgent(context.Background(), PromptRequest{AgentID: a.ID, Text: "只对你说"}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		raw, _ := s.mgr.Get(a.ID)
		sn := raw.Snapshot()
		if sn.Status == agent.StatusIdle && len(sn.Messages) >= 2 {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	after, _ := s.channels.Get(ch.ID)
	if len(after.Messages) != len(before.Messages) {
		t.Fatalf("私发后群消息数 = %d, want %d", len(after.Messages), len(before.Messages))
	}
	raw, _ := s.mgr.Get(a.ID)
	var saw bool
	for _, m := range raw.Snapshot().Messages {
		if m.Role == "user" && m.Content == "只对你说" {
			saw = true
		}
		if strings.Contains(m.Content, "已有的群消息") || strings.Contains(m.Content, "群聊上下文") {
			t.Fatalf("私聊里出现群内容：%q", m.Content)
		}
	}
	if !saw {
		t.Fatal("私聊里没有「只对你说」")
	}
}

func TestRouteShowsForwardInBothSessions(t *testing.T) {
	s := newTestAPI(t)
	defer stopAll(t, s)

	from, _ := s.CreateAgent(CreateAgentRequest{Name: "A", Role: "r"})
	to, _ := s.CreateAgent(CreateAgentRequest{Name: "B", Role: "r"})
	for _, id := range []string{from.ID, to.ID} {
		if raw, ok := s.mgr.Get(id); ok {
			s.mgr.SetTestModel(loop.FixedModel{})
			raw.Backend = "mock"
		}
	}
	ch := s.CreateChannel("设计群", []string{from.ID, to.ID}, "")
	before, _ := s.channels.Get(ch.ID)
	if err := s.RouteAgent(from.ID, to.ID, "hello"); err != nil {
		t.Fatal(err)
	}
	want := "A转给B：hello"
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		raw, _ := s.mgr.Get(to.ID)
		for _, m := range raw.Snapshot().Messages {
			if strings.Contains(m.Content, want) {
				goto both
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("接收方会话里没有转发")
both:
	fromRaw, _ := s.mgr.Get(from.ID)
	var fromSaw bool
	for _, m := range fromRaw.Snapshot().Messages {
		if strings.Contains(m.Content, want) {
			fromSaw = true
		}
	}
	if !fromSaw {
		t.Fatalf("发送方会话 = %+v, want 含 %s", messagesOf(fromRaw), want)
	}
	after, _ := s.channels.Get(ch.ID)
	if len(after.Messages) != len(before.Messages) {
		t.Fatalf("转发后群消息数 = %d, want %d", len(after.Messages), len(before.Messages))
	}
}

func TestListAgentsKeepsHistoryOffTheWire(t *testing.T) {
	s := newTestAPI(t)
	defer stopAll(t, s)
	view, _ := s.CreateAgent(CreateAgentRequest{Name: "A", Role: "r"})
	a, ok := s.mgr.Get(view.ID)
	if !ok {
		t.Fatal("created agent missing")
	}
	for i := 0; i < 5; i++ {
		a.AppendSystemMessage(fmt.Sprintf("note-%d", i))
	}
	full := a.Snapshot().Messages
	listed := s.ListAgents()
	if len(listed) != 1 {
		t.Fatalf("list = %d, want 1", len(listed))
	}
	if len(listed[0].Messages) != 0 {
		t.Fatalf("list messages = %d, want 0", len(listed[0].Messages))
	}
	page := s.AgentMessages(view.ID, 2)
	if len(page) != 2 || page[1].Content != full[len(full)-1].Content {
		t.Fatalf("page = %+v, want last two of %d", page, len(full))
	}
	path := filepath.Join(t.TempDir(), "agents.json")
	if err := s.mgr.SetStore(path); err != nil {
		t.Fatal(err)
	}
	if err := s.mgr.Save(); err != nil {
		t.Fatal(err)
	}
	saved, err := agent.ReadPersistedAgents(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(saved) != 1 {
		t.Fatalf("persisted agents = %d, want 1", len(saved))
	}
	joined := ""
	for _, msg := range saved[0].Messages {
		joined += msg.Content
	}
	if !strings.Contains(joined, "note-0") || !strings.Contains(joined, "note-4") {
		t.Fatal("session store dropped history")
	}
}

func TestHistoryPageWalksBackwardByIndex(t *testing.T) {
	s := newTestAPI(t)
	defer stopAll(t, s)
	view, _ := s.CreateAgent(CreateAgentRequest{Name: "A", Role: "r"})
	a, ok := s.mgr.Get(view.ID)
	if !ok {
		t.Fatal("created agent missing")
	}
	for i := 0; i < 60; i++ {
		a.AppendSystemMessage(fmt.Sprintf("n-%d", i))
	}
	tail := s.AgentMessages(view.ID, 40)
	if len(tail) != 40 || tail[0].ViewIndex != 20 || tail[39].Content != "n-59" {
		t.Fatalf("tail = %d start %d last %q", len(tail), tail[0].ViewIndex, tail[len(tail)-1].Content)
	}
	older := s.AgentMessagesBefore(view.ID, tail[0].ViewIndex, 40)
	if len(older) != 20 || older[0].ViewIndex != 0 || older[19].ViewIndex != 19 {
		t.Fatalf("older = %+v", older)
	}
	if older[len(older)-1].ViewIndex >= tail[0].ViewIndex {
		t.Fatal("older page overlaps the tail")
	}
	if again := s.AgentMessagesBefore(view.ID, older[0].ViewIndex, 40); len(again) != 0 {
		t.Fatalf("at the start got %d", len(again))
	}
	raw, err := json.Marshal(tail[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"viewIndex":20`) {
		t.Fatalf("page json = %s", raw)
	}
}

func TestLastSentenceTruncates(t *testing.T) {
	got := lastSentence([]llm.Message{
		{Role: "system", Content: "sys"},
		{Role: "assistant", Content: strings.Repeat("字", 60) + "\nmore"},
	})
	if n := len([]rune(got)); n != 49 {
		t.Fatalf("last = %q (%d runes), want 49", got, n)
	}
}

func TestGroupImageStaysOutOfPrivate(t *testing.T) {
	s := newWiredTestAPI(t)
	defer stopAll(t, s)
	speaker, _ := s.CreateAgent(CreateAgentRequest{Name: "甲", Role: "后端"})
	other, _ := s.CreateAgent(CreateAgentRequest{Name: "乙", Role: "前端"})
	for _, id := range []string{speaker.ID, other.ID} {
		raw, _ := s.mgr.Get(id)
		s.mgr.SetTestModel(loop.FixedModel{})
		raw.Backend = "mock"
		raw.LLMCfg = &llm.Config{Provider: "mock", Model: "gpt-4o"}
	}
	ch := s.CreateChannel("设计群", []string{speaker.ID, other.ID}, "")
	if _, err := s.channels.SetSpeaker(ch.ID, speaker.ID); err != nil {
		t.Fatal(err)
	}
	png := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 1}
	err := s.SendChannelImages(context.Background(), ch.ID, "user", "你", "看这个报错", []llm.ImageIn{{
		MIME: "image/png",
		Data: base64.StdEncoding.EncodeToString(png),
	}})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	var got channel.Channel
	for time.Now().Before(deadline) {
		got, _ = s.channels.Get(ch.ID)
		if len(got.Messages) >= 2 {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if len(got.Messages) < 2 || len(got.Messages[0].Blocks) == 0 || got.Messages[0].Blocks[0].ID == "" {
		t.Fatalf("群消息 = %+v", got.Messages)
	}
	id := got.Messages[0].Blocks[0].ID
	raw, _ := s.mgr.Get(speaker.ID)
	for _, m := range raw.Snapshot().Messages {
		if strings.Contains(m.Content, id) || strings.Contains(m.Content, "看这个报错") {
			t.Fatalf("私聊里出现群内容：%q", m.Content)
		}
		for _, b := range m.Blocks {
			if b.ID == id {
				t.Fatalf("私聊里出现群图 %s", id)
			}
		}
		if m.Role == "user" {
			t.Fatalf("群这一轮写成了私信：%+v", m)
		}
	}
}

func TestGroupBlindDoesNotPost(t *testing.T) {
	s := newWiredTestAPI(t)
	defer stopAll(t, s)
	speaker, _ := s.CreateAgent(CreateAgentRequest{Name: "甲", Role: "后端"})
	raw, _ := s.mgr.Get(speaker.ID)
	s.mgr.SetTestModel(loop.FixedModel{})
	raw.Backend = "mock"
	raw.LLMCfg = &llm.Config{Provider: "qoder", Model: "Qwen3.8-Max"}
	ch := s.CreateChannel("设计群", []string{speaker.ID}, "")
	if _, err := s.channels.SetSpeaker(ch.ID, speaker.ID); err != nil {
		t.Fatal(err)
	}
	png := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 1}
	err := s.SendChannelImages(context.Background(), ch.ID, "user", "你", "看这个报错", []llm.ImageIn{{
		MIME: "image/png",
		Data: base64.StdEncoding.EncodeToString(png),
	}})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := s.channels.Get(ch.ID)
	if len(got.Messages) == 0 {
		t.Fatal("图和文字没有发出去")
	}
}

func TestLastSentenceStripsInternalMarks(t *testing.T) {
	got := lastSentence([]llm.Message{{Role: "user", Content: "[ch-1794486860541966000] 你: 在吗"}})
	if got != "在吗" {
		t.Fatalf("got %q", got)
	}
}

// mustJSON 拼工具参数。
//
// 手写 {"path":"…"} 在 Windows 上会碎：路径里的反斜杠是非法 JSON 转义，
// 解析失败后参数为空，审批中心拿不到路径就当越界，永不放行。
// 路径要靠 json.Marshal 才能正确转义。
func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	return b
}

// waitPendingCard 等一张审批卡真正挂上；挂不上直接失败。
func waitPendingCard(t *testing.T, c *approval.Center) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for len(c.Pending()) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if len(c.Pending()) == 0 {
		t.Fatal("审批卡没有挂上")
	}
}

// 切权限模式时，还挂着的审批卡要立刻有结果，不能继续等到超时。
// auto 放行项目内的文件编辑；命令卡留着，切到 full 才全部放行；readonly 一律拒绝。
func TestSetAgentPermissionResolvesPendingCards(t *testing.T) {
	s := newTestAPI(t)
	defer stopAll(t, s)
	a, _ := s.CreateAgent(CreateAgentRequest{Name: "A", Role: "r"})
	s.mgr.SetApprovals(approval.New(nil))
	c := s.mgr.Approvals()
	root := t.TempDir()
	c.SetRoots(a.ID, root, nil)
	c.SetMode(a.ID, approval.ModeAsk)
	inRoot := filepath.Join(root, "a.txt")

	// (a) 先在 ask 下挂卡，再切 auto：根内编辑立刻放行（越界的不会静默放掉）。
	{
		cp := mustJSON(t, map[string]string{"path": inRoot})
		done := make(chan bool, 1)
		go func() {
			ok, _ := c.Approve(context.Background(), a.ID, a.Name, tool.Call{
				Name:  "edit_file",
				Input: cp,
			})
			done <- ok
		}()
		waitPendingCard(t, c)
		if _, err := s.SetAgentPermission(a.ID, "auto"); err != nil {
			t.Fatal(err)
		}
		select {
		case got := <-done:
			if !got {
				t.Fatal("auto 应当放行文件编辑卡")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("auto 下文件编辑卡没有被立刻处理")
		}
	}

	// (b) git push 不在自动档里：切到 auto 后仍然 pending；随后显式决定清掉。
	{
		done := make(chan bool, 1)
		go func() {
			ok, _ := c.Approve(context.Background(), a.ID, a.Name, tool.Call{
				Name:  "bash",
				Input: []byte(`{"command":"git push"}`),
			})
			done <- ok
		}()
		waitPendingCard(t, c)
		if _, err := s.SetAgentPermission(a.ID, "auto"); err != nil {
			t.Fatal(err)
		}
		if len(c.Pending()) != 1 {
			t.Fatalf("git push 在 auto 下应当仍 pending，pending=%d", len(c.Pending()))
		}
		pending := c.Pending()[0]
		if err := c.Decide(pending.ID, false, false, ""); err != nil {
			t.Fatal(err)
		}
		<-done
	}

	// (c) 先在 ask 下挂上卡，再切 readonly：立刻拒绝。
	{
		if _, err := s.SetAgentPermission(a.ID, "ask"); err != nil {
			t.Fatal(err)
		}
		done := make(chan bool, 1)
		go func() {
			ok, _ := c.Approve(context.Background(), a.ID, a.Name, tool.Call{
				Name:  "bash",
				Input: []byte(`{"command":"ls"}`),
			})
			done <- ok
		}()
		waitPendingCard(t, c)
		if _, err := s.SetAgentPermission(a.ID, "readonly"); err != nil {
			t.Fatal(err)
		}
		select {
		case got := <-done:
			if got {
				t.Fatal("readonly 应当拒绝 bash 卡")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("readonly 下卡片没有被立刻处理")
		}
	}
}

// 不认识的模式回到默认档 auto；auto 仍不放行 bash 与越界写，因此不是全放行。
func TestSetAgentPermissionRejectsUnknownMode(t *testing.T) {
	s := newTestAPI(t)
	defer stopAll(t, s)
	s.mgr.SetApprovals(approval.New(nil))
	c := s.mgr.Approvals()
	a, _ := s.CreateAgent(CreateAgentRequest{Name: "A", Role: "r"})
	got, err := s.SetAgentPermission(a.ID, "sudo-everything")
	if err != nil {
		t.Fatal(err)
	}
	if got != "auto" {
		t.Fatalf("未知模式应当落到默认档 auto，实际 %q", got)
	}
	// 回落 auto 不等于全放行：bash 没有记忆时仍要审批，挂得上卡。
	go func() {
		_, _ = c.Approve(context.Background(), a.ID, a.Name, tool.Call{
			Name:  "bash",
			Input: []byte(`{"command":"ls"}`),
		})
	}()
	waitPendingCard(t, c)
}

func TestSetAgentPermissionAutoKeepsOutOfRootWrite(t *testing.T) {
	s := newTestAPI(t)
	defer stopAll(t, s)
	a, _ := s.CreateAgent(CreateAgentRequest{Name: "A", Role: "r"})
	s.mgr.SetApprovals(approval.New(nil))
	c := s.mgr.Approvals()
	c.SetRoots(a.ID, t.TempDir(), nil)
	outside := filepath.Join(t.TempDir(), "out.txt")
	done := make(chan bool, 1)
	go func() {
		ok, _ := c.Approve(context.Background(), a.ID, a.Name, tool.Call{
			Name:  "edit_file",
			Input: mustJSON(t, map[string]string{"path": outside}),
		})
		done <- ok
	}()
	waitPendingCard(t, c)
	if _, err := s.SetAgentPermission(a.ID, "auto"); err != nil {
		t.Fatal(err)
	}
	if len(c.Pending()) != 1 {
		t.Fatalf("越界写在 auto 下应当仍 pending，pending=%d", len(c.Pending()))
	}
	select {
	case <-done:
		t.Fatal("越界写不应因切到 auto 被放行")
	case <-time.After(50 * time.Millisecond):
	}
}

func TestToApprovalDoneParsesStructAndMap(t *testing.T) {
	d, ok := toApprovalDone(approval.Done{ID: "ap-1", Allow: true, Remember: true, Reason: "本会话"})
	if !ok || !d.Allow || !d.Remember || d.ID != "ap-1" {
		t.Fatalf("struct 解析失败：%+v ok=%v", d, ok)
	}
	d, ok = toApprovalDone(map[string]any{"id": "ap-2", "allow": true, "project": true})
	if !ok || !d.Allow || !d.Project || d.ID != "ap-2" {
		t.Fatalf("map 解析失败：%+v ok=%v", d, ok)
	}
	if id, ok := approvalDoneID("ap-3"); !ok || id != "ap-3" {
		t.Fatalf("字符串 id 应兼容：%q ok=%v", id, ok)
	}
}

// 名字唯一是防串话规则（"名字和你相同的才是你"）的地基：
// 用户入口创建必须拒绝重名，而不是建出两个谁也说不清自己是谁的会话。
func TestCreateAgentRejectsDuplicateName(t *testing.T) {
	s := newTestAPI(t)
	if _, err := s.CreateAgent(CreateAgentRequest{Name: "A1", Role: "r"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateAgent(CreateAgentRequest{Name: "A1", Role: "r"}); err == nil {
		t.Fatal("重名创建被放行")
	}
	// 改名也不能改成别人正在用的名字。
	_, _ = s.CreateAgent(CreateAgentRequest{Name: "B1", Role: "r"})
	if _, err := s.SetAgentProfile("B1", "A1", "r"); err == nil {
		t.Fatal("改名撞名被放行")
	}
}
