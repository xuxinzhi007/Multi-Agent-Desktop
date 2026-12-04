package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"multi-agent-desktop/internal/agent"
	"multi-agent-desktop/internal/approval"
	"multi-agent-desktop/internal/llm"
	"multi-agent-desktop/internal/tool"
)

func waitCLIPending(t *testing.T, c *approval.Center) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for len(c.Pending()) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if len(c.Pending()) == 0 {
		t.Fatal("审批卡没有挂上")
	}
}

func TestCLIApprovalHydratesOnResume(t *testing.T) {
	center := approval.New(func(string, any) {})
	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	mgr.SetApprovals(center)
	t.Cleanup(mgr.Shutdown)

	cwd := testWorkDir(t)
	m := readyCLIModel(t, mgr, cwd)
	originID := m.agentID

	otherDir := testWorkDir(t)
	other := mgr.Create("other", "另一个", "")
	if err := mgr.SetAgentWorkDir(other.ID, otherDir); err != nil {
		t.Fatal(err)
	}

	// 默认是 auto，项目内的 ls 仍会挂卡。这里要的是一张能跟着会话走的卡。
	center.SetMode(originID, approval.ModeAsk)
	go func() {
		_, _ = center.Approve(context.Background(), originID, "当前", tool.Call{
			Name:    "bash",
			Input:   []byte(`{"command":"ls"}`),
			Preview: tool.Preview{Title: "列出文件", Detail: "ls"},
		})
	}()
	waitCLIPending(t, center)

	if out := m.cmdResume(other.ID); !strings.Contains(out, "切到") {
		t.Fatalf("/resume 失败：%q", out)
	}
	if m.approvals.Active() {
		t.Fatal("切走之后不应还显示不属于这个会话的卡")
	}
	if len(center.Pending()) != 1 {
		t.Fatalf("切走后后端卡不应丢失，pending=%d", len(center.Pending()))
	}

	if out := m.cmdResume(originID); !strings.Contains(out, "切到") {
		t.Fatalf("切回失败：%q", out)
	}
	if !m.approvals.Active() {
		t.Fatal("切回后待批卡应当重新出现")
	}
	cur, ok := m.approvals.Current()
	if !ok || cur.Tool != "bash" {
		t.Fatalf("切回后卡片不对：%+v", cur)
	}
}

func TestCLIApprovalShowsRequesterAndWhy(t *testing.T) {
	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	t.Cleanup(mgr.Shutdown)
	m := readyCLIModel(t, mgr, testWorkDir(t))
	m.width, m.height = 100, 28
	m.layout()

	m.onEvent(cliMsg{
		event: "tool.approval",
		data: map[string]any{
			"id":            "ap-why",
			"agentId":       m.agentID,
			"agentName":     "主会话",
			"tool":          "bash",
			"title":         "运行命令",
			"detail":        "ls -l",
			"why":           "当前是自动模式：工作区内改文件不用问，但执行命令仍需要你确认。",
			"rootAgentId":   m.agentID,
			"rootAgentName": "主会话",
		},
	})
	m.layout()
	view := m.View()
	if !strings.Contains(view, "申请方") || !strings.Contains(view, "当前会话") {
		t.Fatalf("卡片应标明申请方：\n%s", view)
	}
	if !strings.Contains(view, "执行命令仍需要你确认") {
		t.Fatalf("卡片应标明原因：\n%s", view)
	}
}

func TestCLIModeAutoKeepsBashUntilFull(t *testing.T) {
	center := approval.New(func(string, any) {})
	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	mgr.SetApprovals(center)
	t.Cleanup(mgr.Shutdown)
	dir := testWorkDir(t)
	m := readyCLIModel(t, mgr, dir)
	m.applyPermissionMode(approval.ModeAsk)
	center.SetRoots(m.agentID, dir, nil)

	done := make(chan bool, 1)
	go func() {
		ok, _ := center.Approve(context.Background(), m.agentID, "A", tool.Call{
			Name:  "bash",
			Input: []byte(`{"command":"ls"}`),
		})
		done <- ok
	}()
	waitCLIPending(t, center)
	_ = m.cmdMode("auto")
	if len(center.Pending()) != 1 {
		t.Fatal("切到 auto 不应放行还挂着的命令")
	}
	_ = m.cmdMode("full")
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("切到 full 应当放行还挂着的命令")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("切到 full 后命令卡没有被收口")
	}
}

func TestCLIApprovalDoneFromOtherSurfaceIsVisible(t *testing.T) {
	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	t.Cleanup(mgr.Shutdown)
	m := readyCLIModel(t, mgr, testWorkDir(t))
	m.width, m.height = 100, 28
	m.onEvent(cliMsg{
		event: "tool.approval",
		data: map[string]any{
			"id": "ap-remote", "agentId": m.agentID, "agentName": "主会话",
			"tool": "bash", "title": "运行命令", "detail": "ls",
		},
	})
	if !m.approvals.Active() {
		t.Fatal("应先挂上卡")
	}
	m.onEvent(cliMsg{
		event: "tool.approval.done",
		data:  map[string]any{"id": "ap-remote", "allow": false, "reason": "飞书拒绝"},
	})
	if m.approvals.Active() {
		t.Fatal("远端决定后卡片应收起")
	}
	found := false
	for _, c := range m.cells {
		if strings.Contains(c.raw, "已拒绝") && strings.Contains(c.raw, "飞书拒绝") {
			found = true
		}
	}
	if !found {
		t.Fatalf("对话里应留下拒绝结果：%+v", m.cells)
	}
}
