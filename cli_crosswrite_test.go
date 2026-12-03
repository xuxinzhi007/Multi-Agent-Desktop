package main

// cli_crosswrite_test.go 验证跨终端写意图在 CLI 状态栏可见：
// 另一个 Manager（模拟另一终端）记录写意图后，本会话状态栏应提示。

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"multi-agent-desktop/internal/agent"
	"multi-agent-desktop/internal/llm"
)

func TestCLIStatusShowsOtherTerminalWrites(t *testing.T) {
	dir := t.TempDir()
	store := filepath.Join(dir, "agents.json")

	m1 := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	if err := m1.SetStore(store); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m1.Shutdown)
	m2 := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	if err := m2.SetStore(store); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m2.Shutdown)

	a1 := m1.Create("s1", "终端一", "")
	a2 := m2.Create("s2", "终端二", "")

	m := newCLIModel(context.Background(), m1, a1.ID, dir, false)
	m.width, m.height = 120, 28

	// 另一终端开始改文件。
	m2.NoteWriteBoard(a2, []string{"internal/foo.go", "internal/bar.go"})

	notice := m.crossWriteStatus()
	if !strings.Contains(notice, "终端二") || !strings.Contains(notice, "internal/foo.go") {
		t.Fatalf("状态提示应点名另一会话与文件：%q", notice)
	}
	// 走一次 tick（真实运行里周期刷新），状态栏才带上缓存的警告。
	_, _ = m.Update(cliTickMsg(time.Now()))
	if !strings.Contains(m.statusLine(), "⚠") {
		t.Fatalf("状态栏应出现跨会话写警告：\n%s", m.statusLine())
	}

	// 对方回合结束 → 提示消失。
	m2.ClearWriteBoard(a2.ID)
	_, _ = m.Update(cliTickMsg(time.Now()))
	if m.crossWriteStatus() != "" {
		t.Fatal("对方清除后不该再提示")
	}
}