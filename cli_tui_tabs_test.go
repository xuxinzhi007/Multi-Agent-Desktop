package main

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"multi-agent-desktop/internal/agent"
	"multi-agent-desktop/internal/llm"
)

func TestCLISessionTabsSwitchAndEnterChild(t *testing.T) {
	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	t.Cleanup(mgr.Shutdown)
	dir := testWorkDir(t)
	m := readyCLIModel(t, mgr, dir)
	m.width, m.height = 100, 28
	if err := mgr.SetProfile(m.agentID, "主会话", ""); err != nil {
		t.Fatal(err)
	}
	other := mgr.CreateInheriting("", "另一会话", "")
	if err := mgr.SetAgentWorkDir(other.ID, dir); err != nil {
		t.Fatal(err)
	}
	child := mgr.Create("", "后台任务", "本对话的后台任务")
	child.ParentID = m.agentID
	if err := mgr.SetAgentWorkDir(child.ID, dir); err != nil {
		t.Fatal(err)
	}
	m.layout()

	bar := m.sessionTabBar()
	if !strings.Contains(bar, "主会话") || !strings.Contains(bar, "后台任务") || !strings.Contains(bar, "另一会话") {
		t.Fatalf("标签栏应列出主会话、子会话和同目录另一会话：\n%s", bar)
	}
	if !strings.Contains(bar, "[主会话]") {
		t.Fatalf("当前主会话应高亮：\n%s", bar)
	}
	if strings.Contains(bar, "↳") {
		t.Fatalf("子会话前缀不应再用 ↳（Windows Terminal 里看起来像 L）：\n%s", bar)
	}
	if !strings.Contains(bar, childTabPrefix+"后台任务") {
		t.Fatalf("子会话应使用 %q 前缀：\n%s", childTabPrefix, bar)
	}

	parentID := m.agentID
	out := m.cycleSessionTab(1)
	if m.agentID == parentID {
		t.Fatalf("Ctrl+PgDn 应切到下一个标签，仍停在 %s：%s", parentID, out)
	}
	// 下一个应是当前家族的子会话「后台任务」
	if got := currentTabName(m); got != "后台任务" {
		t.Fatalf("先应进入子会话，实际 %q（%s）", got, out)
	}
	if m.agentID == parentID {
		t.Fatal("进入子会话后 agentID 应是子会话")
	}

	// 再切一次到另一主会话，再切回来
	out = m.cycleSessionTab(1)
	if currentTabName(m) != "另一会话" {
		t.Fatalf("下一个应是另一会话，实际 %q（%s）", currentTabName(m), out)
	}

	back := m.cmdAgents("后台任务")
	if !strings.Contains(back, "切到 后台任务") {
		t.Fatalf("/agents 后台任务 应进入子会话：%s", back)
	}
	if currentTabName(m) != "后台任务" {
		t.Fatalf("进入子会话后当前标签 = %q", currentTabName(m))
	}

	// 快捷键路径：Ctrl+PgUp 从子会话回到主会话
	_, _ = m.onKey(tea.KeyMsg{Type: tea.KeyCtrlPgUp})
	if currentTabName(m) != "主会话" {
		t.Fatalf("Ctrl+PgUp 应从子会话回到主会话，实际 %q", currentTabName(m))
	}
}

func TestSessionTabKeepsFamilyWhenChildDirDiffers(t *testing.T) {
	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	t.Cleanup(mgr.Shutdown)
	dir := testWorkDir(t)
	m := readyCLIModel(t, mgr, dir)
	m.width, m.height = 120, 28
	if err := mgr.SetProfile(m.agentID, "主会话", ""); err != nil {
		t.Fatal(err)
	}
	child := mgr.Create("", "后台任务", "协助")
	child.ParentID = m.agentID
	other := t.TempDir()
	if err := mgr.SetAgentWorkDir(child.ID, other); err != nil {
		t.Fatal(err)
	}
	m.switchToAgent(child)
	bar := m.sessionTabBar()
	if !strings.Contains(bar, "主会话") || !strings.Contains(bar, "后台任务") {
		t.Fatalf("切到另一个目录的协助后，主会话不该从标签栏消失：\n%s", bar)
	}
}

func TestSessionTabsIncludeSessionWithoutFolder(t *testing.T) {
	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	t.Cleanup(mgr.Shutdown)
	dir := testWorkDir(t)
	m := readyCLIModel(t, mgr, dir)
	m.width, m.height = 120, 28
	loose := mgr.CreateInheriting("", "没有目录", "")
	var found bool
	for _, tab := range m.sessionTabs() {
		if tab.ID == loose.ID {
			found = true
		}
	}
	if !found {
		t.Fatal("没有文件夹的会话也在标签栏里，切换不看终端当前目录")
	}
}

func TestResumeListsSessionOutsideCwd(t *testing.T) {
	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	t.Cleanup(mgr.Shutdown)
	dir := testWorkDir(t)
	m := readyCLIModel(t, mgr, dir)
	away := mgr.CreateInheriting("", "别的目录", "")
	if err := mgr.SetAgentWorkDir(away.ID, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, a := range m.sessionsForSwitch() {
		if a.ID == away.ID {
			found = true
		}
	}
	if !found {
		t.Fatal("别的目录的会话没有出现在切换名单里")
	}
}

func currentTabName(m *cliModel) string {
	for _, tab := range m.sessionTabs() {
		if tab.ID == m.agentID {
			return tab.Name
		}
	}
	if a, ok := m.mgr.Get(m.agentID); ok {
		return a.Snapshot().Name
	}
	return m.agentID
}

func TestCLIDuplicateFinalMessageDoesNotRepeatAnswer(t *testing.T) {
	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	t.Cleanup(mgr.Shutdown)
	m := readyCLIModel(t, mgr, testWorkDir(t))
	m.width, m.height = 90, 28
	m.busy = true
	m.cells = append(m.cells, transcriptCell{kind: cellUser, role: "你", raw: "分析一下", done: true})

	answer := "这是完整的分析结论。"
	m.onEvent(cliMsg{event: "agent.delta", data: map[string]any{"id": m.agentID, "delta": answer}})
	if m.liveIdx < 0 {
		t.Fatal("流式输出没有进入 live cell")
	}
	m.onEvent(cliMsg{
		event: "agent.message",
		data: map[string]any{
			"id":      m.agentID,
			"message": llm.Message{Role: "assistant", Content: answer},
		},
	})
	// 模拟事件乱序：cliTurnDone 先清掉 liveIdx，随后又来一条带完整思考的终局消息。
	m.finishLiveCells()
	m.busy = false
	m.onEvent(cliMsg{
		event: "agent.message",
		data: map[string]any{
			"id": m.agentID,
			"message": llm.Message{
				Role:      "assistant",
				Content:   answer,
				Reasoning: strings.Repeat("思考一行\n", 43),
			},
		},
	})
	m.layout()
	got := m.plainTranscript()
	if n := strings.Count(got, answer); n != 1 {
		t.Fatalf("同一条终局回复出现了 %d 次，只要 1 次：\n%s", n, got)
	}
	if strings.Contains(got, "[思考]") || strings.Contains(m.View(), "已思考") {
		t.Fatalf("重复的终局消息不应再追加一整段思考：\n%s", got)
	}
}

func TestCLITurnDoneThenLateMessageDoesNotDuplicate(t *testing.T) {
	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	t.Cleanup(mgr.Shutdown)
	m := readyCLIModel(t, mgr, testWorkDir(t))
	m.width, m.height = 90, 28
	m.busy = true
	m.cells = append(m.cells, transcriptCell{kind: cellUser, role: "你", raw: "说明一下", done: true})
	answer := "已经改好了。"
	m.onEvent(cliMsg{event: "agent.delta", data: map[string]any{"id": m.agentID, "delta": answer}})
	// 先收到 cliTurnDone，再收到终局 agent.message。
	_, _ = m.Update(cliTurnDone{})
	m.onEvent(cliMsg{
		event: "agent.message",
		data: map[string]any{
			"id":      m.agentID,
			"message": llm.Message{Role: "assistant", Content: answer, Reasoning: "先想一遍再写。"},
		},
	})
	m.layout()
	got := m.plainTranscript()
	if n := strings.Count(got, answer); n != 1 {
		t.Fatalf("乱序终局消息把回复写了 %d 次：\n%s", n, got)
	}
}
