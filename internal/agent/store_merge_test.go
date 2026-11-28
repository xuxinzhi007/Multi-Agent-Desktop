package agent

import (
	"path/filepath"
	"testing"

	"multi-agent-desktop/internal/llm"
)

func TestSaveMergesSessionsFromTwoProcesses(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agents.json")

	m1 := NewManager(llm.Config{Provider: "mock", Model: "m"}, func(string, any) {})
	t.Cleanup(m1.Shutdown)
	if err := m1.SetStore(path); err != nil {
		t.Fatal(err)
	}
	a1 := m1.Create("p1", "进程一", "")
	if err := m1.Save(); err != nil {
		t.Fatal(err)
	}

	m2 := NewManager(llm.Config{Provider: "mock", Model: "m"}, func(string, any) {})
	t.Cleanup(m2.Shutdown)
	if err := m2.SetStore(path); err != nil {
		t.Fatal(err)
	}
	a2 := m2.Create("p2", "进程二", "")
	if err := m2.Save(); err != nil {
		t.Fatal(err)
	}

	// 进程一再存一次：不能把进程二新建的会话盖掉。
	if err := m1.Save(); err != nil {
		t.Fatal(err)
	}

	m3 := NewManager(llm.Config{Provider: "mock", Model: "m"}, func(string, any) {})
	t.Cleanup(m3.Shutdown)
	if err := m3.SetStore(path); err != nil {
		t.Fatal(err)
	}
	if _, ok := m3.Get(a1.ID); !ok {
		t.Fatalf("进程一的会话 %s 丢了", a1.ID)
	}
	if _, ok := m3.Get(a2.ID); !ok {
		t.Fatalf("进程二的会话 %s 丢了", a2.ID)
	}
}

func TestSaveDoesNotReviveDeletedSession(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agents.json")

	m1 := NewManager(llm.Config{Provider: "mock", Model: "m"}, func(string, any) {})
	t.Cleanup(m1.Shutdown)
	if err := m1.SetStore(path); err != nil {
		t.Fatal(err)
	}
	a := m1.Create("gone", "将删除", "")
	if err := m1.Save(); err != nil {
		t.Fatal(err)
	}
	if !m1.Delete(a.ID) {
		t.Fatal("删除失败")
	}
	if err := m1.Save(); err != nil {
		t.Fatal(err)
	}

	m2 := NewManager(llm.Config{Provider: "mock", Model: "m"}, func(string, any) {})
	t.Cleanup(m2.Shutdown)
	if err := m2.SetStore(path); err != nil {
		t.Fatal(err)
	}
	if _, ok := m2.Get(a.ID); ok {
		t.Fatal("已删除的会话不该再出现")
	}
}
