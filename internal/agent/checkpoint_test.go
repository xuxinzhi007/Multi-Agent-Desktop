package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"multi-agent-desktop/internal/llm"
)

func TestFileCheckpointsDiffAndUndo(t *testing.T) {
	dir := t.TempDir()
	aPath := filepath.Join(dir, "a.txt")
	bPath := filepath.Join(dir, "b.txt")
	if err := os.WriteFile(aPath, []byte("A-orig"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bPath, []byte("B-orig"), 0o644); err != nil {
		t.Fatal(err)
	}

	m := NewManager(llm.Config{Provider: "mock", Model: "m"}, func(string, any) {})
	t.Cleanup(m.Shutdown)
	ag := m.Create("ck", "检查点", "")
	if err := m.SetAgentWorkDir(ag.ID, dir); err != nil {
		t.Fatal(err)
	}

	m.beginFileCheckpoints(ag.ID)
	m.checkpointBeforeWrite(ag, []string{"a.txt", "b.txt"})
	if err := os.WriteFile(aPath, []byte("A-new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bPath, []byte("B-new"), 0o644); err != nil {
		t.Fatal(err)
	}
	m.endFileCheckpoints(ag.ID)

	out, err := m.SessionFileDiff(ag.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "A-orig") || !strings.Contains(out, "A-new") {
		t.Fatalf("/diff 没有 a.txt 的内容：\n%s", out)
	}
	if !strings.Contains(out, "B-orig") || !strings.Contains(out, "B-new") {
		t.Fatalf("/diff 没有 b.txt 的内容：\n%s", out)
	}

	n, shell, err := m.UndoLastTurnFiles(ag.ID)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("撤回文件数 = %d, want 2", n)
	}
	if shell {
		t.Fatal("这一轮没有跑命令，不该有 shell 警告")
	}
	gotA, _ := os.ReadFile(aPath)
	gotB, _ := os.ReadFile(bPath)
	if string(gotA) != "A-orig" || string(gotB) != "B-orig" {
		t.Fatalf("撤回后内容不对：a=%q b=%q", gotA, gotB)
	}
}

func TestUndoWarnsWhenShellRan(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "gone.txt")
	if err := os.WriteFile(target, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := NewManager(llm.Config{Provider: "mock", Model: "m"}, func(string, any) {})
	t.Cleanup(m.Shutdown)
	ag := m.Create("ck", "检查点", "")
	if err := m.SetAgentWorkDir(ag.ID, dir); err != nil {
		t.Fatal(err)
	}

	m.beginFileCheckpoints(ag.ID)
	m.noteShellInTurn(ag.ID)
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	m.endFileCheckpoints(ag.ID)

	n, shell, err := m.UndoLastTurnFiles(ag.ID)
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("命令删的文件不在检查点里，n=%d", n)
	}
	if !shell {
		t.Fatal("应当提示命令改动不在检查点里")
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatal("命令删掉的文件不该被检查点悄悄变回来")
	}
}

func TestCheckpointCreatesAndRemovesNewFile(t *testing.T) {
	dir := t.TempDir()
	m := NewManager(llm.Config{Provider: "mock", Model: "m"}, func(string, any) {})
	t.Cleanup(m.Shutdown)
	ag := m.Create("ck", "检查点", "")
	if err := m.SetAgentWorkDir(ag.ID, dir); err != nil {
		t.Fatal(err)
	}
	m.beginFileCheckpoints(ag.ID)
	m.checkpointBeforeWrite(ag, []string{"new.txt"})
	if err := os.WriteFile(filepath.Join(dir, "new.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	m.endFileCheckpoints(ag.ID)
	if _, _, err := m.UndoLastTurnFiles(ag.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "new.txt")); !os.IsNotExist(err) {
		t.Fatal("新建文件撤回后应当被删掉")
	}
}
