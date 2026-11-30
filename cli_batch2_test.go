package main

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"multi-agent-desktop/internal/agent"
	"multi-agent-desktop/internal/approval"
	"multi-agent-desktop/internal/clitui"
	"multi-agent-desktop/internal/llm"
)

func TestPermissionModeCycleIncludesPlan(t *testing.T) {
	cwd := testWorkDir(t)
	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	mgr.SetApprovals(approval.New(func(string, any) {}))
	t.Cleanup(mgr.Shutdown)
	m := readyCLIModel(t, mgr, cwd)

	// 先落到 ask，再走完整一圈，避免默认档变化把断言打散。
	m.applyPermissionMode(approval.ModeAsk)
	seen := []approval.Mode{}
	for i := 0; i < 5; i++ {
		m.cyclePermissionMode()
		seen = append(seen, mgr.Approvals().ModeOf(m.agentID))
	}
	want := []approval.Mode{approval.ModeAuto, approval.ModeFull, approval.ModeReadOnly, approval.ModePlan, approval.ModeAsk}
	if len(seen) != len(want) {
		t.Fatalf("Shift+Tab 循环次数不对：%v want %v", seen, want)
	}
	for i, got := range seen {
		if got != want[i] {
			t.Fatalf("Shift+Tab 第 %d 步是 %s，want %s（全程 %v）", i+1, got, want[i], seen)
		}
	}
	foundFull, foundPlan := false, false
	for _, got := range seen {
		if got == approval.ModeFull {
			foundFull = true
		}
		if got == approval.ModePlan {
			foundPlan = true
		}
	}
	if !foundFull || !foundPlan {
		t.Fatalf("Shift+Tab 循环里必须同时有 full 和 plan：%v", seen)
	}
	if a, ok := mgr.Get(m.agentID); !ok || a.Snapshot().PermissionMode != string(mgr.Approvals().ModeOf(m.agentID)) {
		t.Fatal("循环切换必须同时落到会话上，否则豆包下一轮读不到")
	}

	if got := m.cmdMode("plan"); !strings.Contains(got, "plan") {
		t.Fatalf("/mode plan 输出异常：%q", got)
	}
	if mgr.Approvals().ModeOf(m.agentID) != approval.ModePlan {
		t.Fatalf(" /mode plan 未生效：%s", mgr.Approvals().ModeOf(m.agentID))
	}
	if got := m.cmdMode("full"); !strings.Contains(got, "full") || !strings.Contains(got, "危险") {
		t.Fatalf("/mode full 应说明全部放开且危险：%q", got)
	}
	if mgr.Approvals().ModeOf(m.agentID) != approval.ModeFull {
		t.Fatalf("/mode full 未生效：%s", mgr.Approvals().ModeOf(m.agentID))
	}
}

func TestApprovalBarProjectKey(t *testing.T) {
	th := clitui.DefaultTheme()
	ab := clitui.NewApprovalBar(70, th).Enqueue(clitui.ApprovalReq{ID: "ap-1", Tool: "bash", Title: "go test", Root: "/tmp/proj"})
	view := ab.View()
	for _, want := range []string{"y 允许本次", "a 本会话记住", "p 本项目总是允许", "n 拒绝"} {
		if !strings.Contains(view, want) {
			t.Fatalf("审批条缺少 %q:\n%s", want, view)
		}
	}
	_, choice, used := ab.HandleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("p")})
	if !used || choice == nil || !choice.Allow || !choice.Project || choice.Remember {
		t.Fatalf("p 应为本项目总是允许：%+v used=%v", choice, used)
	}
	// 未声明的按键仍只是占用，不当成拒绝
	ab = clitui.NewApprovalBar(70, th).Enqueue(clitui.ApprovalReq{ID: "ap-2", Tool: "bash", Title: "ls", Root: "/tmp/proj"})
	_, choice, used = ab.HandleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})
	if !used || choice != nil {
		t.Fatalf("其他字母不得当成拒绝：choice=%+v used=%v", choice, used)
	}
}

func TestToolOutputPhaseAppendsLive(t *testing.T) {
	m := &cliModel{width: 80, height: 24, theme: clitui.DefaultTheme(), agentID: "a1", liveIdx: -1, thinkIdx: -1}
	m.onToolEvent(map[string]any{"id": "a1", "callId": "c1", "tool": "bash", "phase": "start", "content": "echo"})
	m.onToolEvent(map[string]any{"id": "a1", "callId": "c1", "tool": "bash", "phase": "output", "output": "hello\n"})
	m.onToolEvent(map[string]any{"id": "a1", "callId": "c1", "tool": "bash", "phase": "output", "output": "world\n"})
	var out string
	for _, c := range m.cells {
		if c.kind == cellTool && c.callID == "c1" {
			out = c.output
			if c.done {
				t.Fatal("流式输出期间工具行不应结束")
			}
		}
	}
	if out != "hello\nworld\n" {
		t.Fatalf("增量输出拼接错误：%q", out)
	}
	m.onToolEvent(map[string]any{"id": "a1", "callId": "c1", "tool": "bash", "phase": "end", "status": "ok", "output": "hello\nworld\n"})
	found := false
	for _, c := range m.cells {
		if c.kind == cellTool && c.callID == "c1" {
			found = c.done && c.output == "hello\nworld\n"
		}
	}
	if !found {
		t.Fatal("结束事件应保留完整输出")
	}
}

func TestLiveToolCellShowsStreamingOutput(t *testing.T) {
	m := &cliModel{width: 80, height: 24, theme: clitui.DefaultTheme(), agentID: "a1", liveIdx: -1, thinkIdx: -1}
	m.cells = []transcriptCell{{
		kind:    cellTool,
		callID:  "c1",
		tool:    "bash",
		title:   "echo",
		input:   `{"command":"echo"}`,
		output:  "hello from a running command\nsecond line\n",
		started: time.Now().Add(-time.Second),
	}}
	running := m.renderToolCell(m.cells[0], 72)
	if strings.Contains(running, "second line") {
		t.Fatalf("运行中默认工具行不应展开多行输出：\n%s", running)
	}
	if strings.Count(running, "\n") != 0 {
		t.Fatalf("运行中工具行高度应保持一行：\n%s", running)
	}
	m.cells[0].done = true
	m.cells[0].status = "ok"
	m.cells[0].duration = 15 * time.Millisecond
	done := m.renderToolCell(m.cells[0], 72)
	if strings.Contains(done, "second line") || strings.Count(done, "\n") != 0 {
		t.Fatalf("结束后默认工具行仍应是一行摘要：\n%s", done)
	}
	if strings.Count(done, "\n") != 0 {
		t.Fatalf("结束后工具行高度应保持一行：\n%s", done)
	}
	if m.cells[0].output != "hello from a running command\nsecond line\n" {
		t.Fatalf("完整输出仍应保存在单元格里：%q", m.cells[0].output)
	}
}

func TestLiveOutputTailKeepsLastLines(t *testing.T) {
	in := "a\nb\nc\nd\ne\n"
	got := liveOutputTail(in, 3)
	if got != "c\nd\ne" {
		t.Fatalf("got %q", got)
	}
	if liveOutputTail("", 3) != "" {
		t.Fatal("empty")
	}
}

func TestDoubaoBannerNoLongerIgnoresPermissionMode(t *testing.T) {
	cwd := testWorkDir(t)
	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	mgr.SetApprovals(approval.New(func(string, any) {}))
	t.Cleanup(mgr.Shutdown)
	m := readyCLIModel(t, mgr, cwd)
	_ = m.cmdMode("ask")
	info := m.currentBannerInfo()
	if strings.Contains(info.Mode, "不受权限模式控制") {
		t.Fatalf("状态栏不该再写不受控制：%q", info.Mode)
	}
}
