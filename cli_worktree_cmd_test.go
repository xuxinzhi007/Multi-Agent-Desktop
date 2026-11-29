package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"multi-agent-desktop/internal/agent"
	"multi-agent-desktop/internal/llm"
)

func TestWorktreeSlashCommandListed(t *testing.T) {
	var found bool
	for _, c := range cliSlashCommands() {
		if c.Name == "/worktree" {
			found = true
			if !strings.Contains(c.Hint, "合回") && !strings.Contains(c.Hint, "丢弃") {
				t.Fatalf("/worktree 说明应提到合回或丢弃：%q", c.Hint)
			}
		}
	}
	if !found {
		t.Fatal("指令表应包含 /worktree")
	}
	args := slashArgItems(cliSlashCommands())["/worktree"]
	var names []string
	for _, it := range args {
		names = append(names, it.Name)
	}
	joined := strings.Join(names, " ")
	if !strings.Contains(joined, "merge") || !strings.Contains(joined, "discard") {
		t.Fatalf("/worktree 二级候选应包含 merge 和 discard：%v", names)
	}
}

func TestCmdWorktreeMergeAndDiscardLoop(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("没有 git")
	}
	repo := t.TempDir()
	runGitCmd(t, repo, "init", "-q")
	runGitCmd(t, repo, "config", "user.email", "t@example.com")
	runGitCmd(t, repo, "config", "user.name", "t")
	runGitCmd(t, repo, "checkout", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, repo, "add", ".")
	runGitCmd(t, repo, "commit", "-qm", "init")

	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	t.Cleanup(mgr.Shutdown)
	a := mgr.Create("p1", "主会话", "测试")
	if err := mgr.SetAgentWorkDir(a.ID, repo); err != nil {
		t.Fatal(err)
	}
	m := newCLIModel(context.Background(), mgr, a.ID, repo, false)

	out := m.cmdWorktree("")
	if !strings.Contains(out, "未隔离") {
		t.Fatalf("默认应说明未隔离：%s", out)
	}

	if err := mgr.EnableWorktree(context.Background(), a.ID); err != nil {
		t.Fatal(err)
	}
	sn := mustAgentSnap(t, mgr, a.ID)
	if err := os.WriteFile(filepath.Join(sn.Worktree, "b.txt"), []byte("2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, sn.Worktree, "add", ".")
	runGitCmd(t, sn.Worktree, "commit", "-qm", "add b")

	status := m.cmdWorktree("")
	if !strings.Contains(status, "已隔离") && !strings.Contains(status, "独立工作树") && !strings.Contains(status, sn.WorktreeBranch) {
		t.Fatalf("状态应标明已隔离：%s", status)
	}
	if !strings.Contains(status, "合回") || !strings.Contains(status, "丢弃") {
		t.Fatalf("状态应说明合回/丢弃会做什么：%s", status)
	}

	merged := m.cmdWorktree("merge")
	if !strings.Contains(merged, "合进") && !strings.Contains(merged, "已把") {
		t.Fatalf("合回结果异常：%s", merged)
	}
	if _, err := os.Stat(filepath.Join(repo, "b.txt")); err != nil {
		t.Fatalf("主仓应拿到合回文件：%v", err)
	}
	if mustAgentSnap(t, mgr, a.ID).Worktree != "" {
		t.Fatal("合回后当前会话应解除隔离")
	}

	if err := mgr.EnableWorktree(context.Background(), a.ID); err != nil {
		t.Fatal(err)
	}
	sn = mustAgentSnap(t, mgr, a.ID)
	if err := os.WriteFile(filepath.Join(sn.Worktree, "gone.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, sn.Worktree, "add", ".")
	runGitCmd(t, sn.Worktree, "commit", "-qm", "will discard")
	discarded := m.cmdWorktree("discard")
	if !strings.Contains(discarded, "已丢弃") {
		t.Fatalf("丢弃结果异常：%s", discarded)
	}
	if _, err := os.Stat(filepath.Join(repo, "gone.txt")); !os.IsNotExist(err) {
		t.Fatal("丢弃不应把文件留在主仓")
	}
	if mustAgentSnap(t, mgr, a.ID).Worktree != "" {
		t.Fatal("丢弃后应解除隔离")
	}
}

func TestCmdWorktreeUsage(t *testing.T) {
	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	t.Cleanup(mgr.Shutdown)
	a := mgr.Create("p1", "主会话", "测试")
	m := newCLIModel(context.Background(), mgr, a.ID, t.TempDir(), false)
	out := m.cmdWorktree("??")
	if !strings.Contains(out, "用法") {
		t.Fatalf("未知子命令应给出用法：%s", out)
	}
}

func mustAgentSnap(t *testing.T, mgr *agent.Manager, id string) *agent.Agent {
	t.Helper()
	a, ok := mgr.Get(id)
	if !ok {
		t.Fatalf("missing agent %s", id)
	}
	return a.Snapshot()
}

func runGitCmd(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v (%s)", args, err, out)
	}
}
