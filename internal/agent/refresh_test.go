package agent

// refresh_test.go 验证跨进程会话刷新：CLI（另一 Manager）新建并落盘的会话，
// 桌面 Manager 刷新后能看见——否则"/new 建的会话桌面上没有"。

import (
	"path/filepath"
	"testing"

	"multi-agent-desktop/internal/llm"
)

func TestRefreshFromStorePicksUpOtherProcessSession(t *testing.T) {
	dir := t.TempDir()
	store := filepath.Join(dir, "agents.json")

	// 桌面先启动，加载时目录里还没有这个会话。
	desktop := NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	if err := desktop.SetStore(store); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(desktop.Shutdown)

	// CLI（另一进程）新建会话并落盘。
	cli := NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	if err := cli.SetStore(store); err != nil {
		t.Fatal(err)
	}
	a := cli.Create("cli_new", "小新", "")
	cli.WaitSaves()
	t.Cleanup(cli.Shutdown)

	if _, ok := desktop.Get(a.ID); ok {
		t.Fatal("前置：刷新前桌面不该看见 CLI 新建的会话")
	}
	if n := desktop.RefreshFromStore(); n < 1 {
		t.Fatalf("刷新应补进新会话，got %d", n)
	}
	if _, ok := desktop.Get(a.ID); !ok {
		t.Fatal("刷新后桌面应能看见 CLI 新建的会话")
	}
}
