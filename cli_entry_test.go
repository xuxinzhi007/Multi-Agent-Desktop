package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"multi-agent-desktop/internal/agent"
	"multi-agent-desktop/internal/approval"
	"multi-agent-desktop/internal/llm"
	"multi-agent-desktop/internal/tool"
)

func TestRejectBroadCLIDirBlocksHome(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		t.Skip("no home")
	}
	if err := rejectBroadCLIDir(home); err == nil {
		t.Fatal("用户主目录应当在启动时被拦住")
	}
}

func TestHeadlessApprovalWithoutTTYFailsClosed(t *testing.T) {
	var stdout, stderr bytes.Buffer
	center := approval.New(nil)
	h := &headlessIO{
		out:        &stdout,
		errOut:     &stderr,
		center:     center,
		forceNoTTY: true,
	}
	dir := t.TempDir()
	center.SetMode("a1", approval.ModeAsk)
	center.SetRoots("a1", dir, nil)

	done := make(chan struct{})
	go func() {
		defer close(done)
		allow, reason := center.Approve(context.Background(), "a1", "A", tool.Call{
			Name:    "bash",
			Input:   json.RawMessage(`{"command":"ls"}`),
			Preview: tool.Preview{Title: "运行 ls"},
		})
		if allow {
			t.Error("没有 TTY 时不该放行")
		}
		if !strings.Contains(reason, "没有交互终端") {
			t.Errorf("reason=%q", reason)
		}
	}()

	pending := waitApproval(t, center)
	h.decide(pending)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("审批没有结束")
	}
	if stdout.Len() != 0 {
		t.Fatalf("审批提示写进了 stdout：%q", stdout.String())
	}
	if !strings.Contains(stderr.String(), "没有交互终端") {
		t.Fatalf("stderr 应有拒绝说明：%q", stderr.String())
	}
	if !h.deniedNoTTY {
		t.Fatal("应当记下 deniedNoTTY")
	}
}

func waitApproval(t *testing.T, c *approval.Center) approval.View {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		pending := c.Pending()
		if len(pending) > 0 {
			return pending[0]
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("审批没有挂起")
	return approval.View{}
}

func TestCLISessionsOnlyInCurrentDir(t *testing.T) {
	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	t.Cleanup(mgr.Shutdown)
	dirA := t.TempDir()
	dirB := t.TempDir()
	a := mgr.Create("a", "仓库A", "")
	b := mgr.Create("b", "仓库B", "")
	if err := mgr.SetAgentWorkDir(a.ID, dirA); err != nil {
		t.Fatal(err)
	}
	if err := mgr.SetAgentWorkDir(b.ID, dirB); err != nil {
		t.Fatal(err)
	}
	if got := latestCLISessionInDir(mgr, dirA); got == nil || got.ID != a.ID {
		t.Fatalf("仓库 A 续接错了：%v", got)
	}
	if got := latestCLISessionInDir(mgr, dirB); got == nil || got.ID != b.ID {
		t.Fatalf("仓库 B 续接错了：%v", got)
	}
}

func TestCtrlCStopsTurnThenArmsExit(t *testing.T) {
	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	t.Cleanup(mgr.Shutdown)
	a := mgr.Create("a", "主", "")
	if err := mgr.SetAgentWorkDir(a.ID, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	m := newCLIModel(context.Background(), mgr, a.ID, a.EffectiveWorkDir(mgr), false)
	m.busy = true
	_, cmd := m.onKey(tea.KeyMsg{Type: tea.KeyCtrlC})
	if cmd != nil {
		t.Fatal("运行中 Ctrl+C 不该退出程序")
	}
	m.busy = false
	_, cmd = m.onKey(tea.KeyMsg{Type: tea.KeyCtrlC})
	if cmd != nil {
		t.Fatal("空闲第一次 Ctrl+C 不该退出")
	}
	if !strings.Contains(m.plainTranscript(), "再按一次退出") {
		t.Fatalf("应提示再按一次：%q", m.plainTranscript())
	}
	_, cmd = m.onKey(tea.KeyMsg{Type: tea.KeyCtrlC})
	if cmd == nil {
		t.Fatal("第二次 Ctrl+C 应当退出")
	}
}

func TestCLIUsagePrefersNpmRunCli(t *testing.T) {
	if !strings.Contains(cliUsage, "npm run cli") {
		t.Fatal("帮助应以 npm run cli 为例")
	}
	if !strings.Contains(cliUsage, "go run . -headless") {
		t.Fatal("帮助也应提到 go run . -headless")
	}
	if !strings.Contains(cliUsage, "npm run cli -- -resume") {
		t.Fatal("续接示例应以 npm run cli 为主")
	}
	first := strings.SplitN(strings.TrimSpace(cliUsage), "\n", 3)
	joined := strings.Join(first, "\n")
	if !strings.Contains(joined, "npm run cli") {
		t.Fatalf("第一条用法示例应是 npm run cli：%q", joined)
	}
	if strings.Contains(cliUsage, "mad                         在当前目录开会话") ||
		strings.HasPrefix(strings.TrimSpace(strings.TrimPrefix(cliUsage, "用法：")), "mad ") {
		t.Fatal("帮助不应再把 mad 当日常主入口")
	}
}

func TestCLISetupHintsUseNpmRunCli(t *testing.T) {
	var stderr bytes.Buffer
	printResumeHint(&headlessIO{errOut: &stderr}, "agent-1")
	hint := stderr.String()
	if !strings.Contains(hint, "npm run cli") {
		t.Fatalf("续接提示应以 npm run cli 为例：%q", hint)
	}
	if strings.Contains(hint, "mad -resume") && !strings.Contains(hint, "npm run cli") {
		t.Fatalf("续接提示不应只教 mad：%q", hint)
	}
}
