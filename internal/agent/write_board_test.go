package agent

// write_board_test.go 验证跨进程写意图板：两个独立 Manager（模拟两个终端）
// 共享同一数据目录时，能看到对方正在改的文件；自己的不重复提示；回合结束清除。

import (
	"path/filepath"
	"testing"
	"time"

	"multi-agent-desktop/internal/llm"
)

func boardManager(t *testing.T, dir string) *Manager {
	t.Helper()
	m := NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	if err := m.SetStore(filepath.Join(dir, "agents.json")); err != nil {
		t.Fatalf("SetStore: %v", err)
	}
	t.Cleanup(m.Shutdown)
	return m
}

func TestWriteBoardVisibleAcrossManagers(t *testing.T) {
	dir := t.TempDir()
	m1 := boardManager(t, dir)
	m2 := boardManager(t, dir)
	a1 := m1.Create("s1", "终端一", "")
	a2 := m2.Create("s2", "终端二", "")

	m1.NoteWriteBoard(a1, []string{"internal/foo.go", "internal/bar.go"})

	got := m2.OtherWriteIntents(a2.ID)
	if len(got) != 1 {
		t.Fatalf("终端二应看到终端一的写意图，got %d", len(got))
	}
	if got[0].AgentID != "s1" || len(got[0].Paths) != 2 {
		t.Fatalf("意图内容不对：%+v", got[0])
	}
}

func TestWriteBoardExcludesSelf(t *testing.T) {
	dir := t.TempDir()
	m := boardManager(t, dir)
	a := m.Create("s1", "本会话", "")
	m.NoteWriteBoard(a, []string{"x.go"})
	if got := m.OtherWriteIntents(a.ID); len(got) != 0 {
		t.Fatalf("同进程同会话不该提示自己：%+v", got)
	}
}

func TestWriteBoardClearOnTurnEnd(t *testing.T) {
	dir := t.TempDir()
	m1 := boardManager(t, dir)
	m2 := boardManager(t, dir)
	a1 := m1.Create("s1", "终端一", "")
	a2 := m2.Create("s2", "终端二", "")

	m1.NoteWriteBoard(a1, []string{"x.go"})
	m1.ClearWriteBoard(a1.ID)
	if got := m2.OtherWriteIntents(a2.ID); len(got) != 0 {
		t.Fatalf("回合结束后应清除：%+v", got)
	}
}

func TestWriteBoardStaleEntriesIgnored(t *testing.T) {
	dir := t.TempDir()
	m1 := boardManager(t, dir)
	m2 := boardManager(t, dir)
	a1 := m1.Create("s1", "终端一", "")
	a2 := m2.Create("s2", "终端二", "")

	m1.NoteWriteBoard(a1, []string{"x.go"})
	// 把时间戳改成很久以前（模拟崩溃进程留下的陈旧条目）。
	p := m1.writeBoardPath()
	_ = withStoreLock(m1.store, func() error {
		b := readWriteBoard(p)
		it := b.Intents["s1"]
		it.At = time.Now().Add(-writeBoardTTL - time.Minute).Unix()
		b.Intents["s1"] = it
		return writeWriteBoard(p, b)
	})
	if got := m2.OtherWriteIntents(a2.ID); len(got) != 0 {
		t.Fatalf("陈旧条目应被忽略：%+v", got)
	}
}
