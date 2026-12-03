package agent

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func gitRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("没有 git，跳过 worktree 集成测试")
	}
	dir := t.TempDir()
	// 行尾必须固定：仓库继承全局 core.autocrlf=true 时，checkout 会把 LF
	// 换成 CRLF，工作树里的字节就和测试算的 sha1 不一致，按内容版本写入会
	// 被判成 STALE_WRITE。测试要的是同一个字节。
	for _, args := range [][]string{
		{"init", "-q"},
		{"config", "user.email", "test@example.com"},
		{"config", "user.name", "test"},
		{"config", "core.autocrlf", "false"},
		{"config", "core.eol", "lf"},
	} {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, out)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "a.txt"}, {"commit", "-q", "-m", "init"}} {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, out)
		}
	}
	return dir
}

func TestEnableWorktreeSwitchesWorkDirAndPersists(t *testing.T) {
	repo := gitRepo(t)
	store := filepath.Join(t.TempDir(), "agents.json")

	m := newTestManager(t)
	if err := m.SetStore(store); err != nil {
		t.Fatal(err)
	}
	m.Create("a1", "worktree-agent", "测试")
	if err := m.SetAgentWorkDir("a1", repo); err != nil {
		t.Fatal(err)
	}
	if err := m.EnableWorktree(context.Background(), "a1"); err != nil {
		t.Fatalf("EnableWorktree: %v", err)
	}
	sn := m.List()[0].Snapshot()
	if sn.Worktree == "" || sn.WorktreeBranch == "" {
		t.Fatalf("worktree 字段没写进去：%+v", sn)
	}
	if sn.WorkDir != sn.Worktree {
		t.Fatalf("WorkDir 应当指向工作树：%q vs %q", sn.WorkDir, sn.Worktree)
	}
	if _, err := os.Stat(sn.Worktree); err != nil {
		t.Fatalf("工作树目录不存在：%v", err)
	}

	// 幂等：再开一次不新建目录
	if err := m.EnableWorktree(context.Background(), "a1"); err != nil {
		t.Fatalf("第二次 EnableWorktree: %v", err)
	}

	if err := m.Save(); err != nil {
		t.Fatal(err)
	}
	m2 := newTestManager(t)
	if err := m2.SetStore(store); err != nil {
		t.Fatal(err)
	}
	got, ok := m2.Get("a1")
	if !ok {
		t.Fatal("agent 没重新加载")
	}
	if got.Worktree != sn.Worktree || got.WorktreeBranch != sn.WorktreeBranch || got.WorktreeRepo != sn.WorktreeRepo {
		t.Fatalf("worktree 字段丢失：%+v", got.Snapshot())
	}
	if got.WorkDir != sn.Worktree {
		t.Fatalf("WorkDir 没跟着持久化：%q", got.WorkDir)
	}
}

func TestDisableWorktreeRestoresDir(t *testing.T) {
	repo := gitRepo(t)
	m := newTestManager(t)
	m.Create("a1", "worker", "测试")
	if err := m.SetAgentWorkDir("a1", repo); err != nil {
		t.Fatal(err)
	}
	if err := m.EnableWorktree(context.Background(), "a1"); err != nil {
		t.Fatal(err)
	}
	path := m.List()[0].Snapshot().Worktree

	if err := m.DisableWorktree(context.Background(), "a1"); err != nil {
		t.Fatal(err)
	}
	sn := m.List()[0].Snapshot()
	if sn.Worktree != "" || sn.WorktreeBranch != "" {
		t.Fatalf("关闭后字段没清：%+v", sn)
	}
	if sn.WorkDir != repo {
		t.Fatalf("应当还原原目录：%q want %q", sn.WorkDir, repo)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("工作树目录没删：%v", err)
	}
}

func TestSetAgentWorkDirDoesNotAutoIsolateChildren(t *testing.T) {
	repo := gitRepo(t)
	m := newTestManager(t)
	parent := m.Create("p", "主会话", "测试")
	if err := m.SetAgentWorkDir(parent.ID, repo); err != nil {
		t.Fatal(err)
	}
	child := m.create("c", "子会话", "测试", parent.ID)
	if err := m.SetAgentWorkDir(child.ID, repo); err != nil {
		t.Fatal(err)
	}
	sn := child.Snapshot()
	if sn.Worktree != "" || sn.WorkDir != repo {
		t.Fatalf("默认模式不该自动隔离子会话：%+v", sn)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(repo), ".mad-worktrees")); !os.IsNotExist(err) {
		t.Fatalf("不该出现 .mad-worktrees：%v", err)
	}
}

func TestSetAgentWorkDirAutoIsolatesWhenModeAll(t *testing.T) {
	repo := gitRepo(t)
	m := newTestManager(t)
	m.SetWorktreeMode("all")
	a := m.Create("a1", "会话", "测试")
	if err := m.SetAgentWorkDir(a.ID, repo); err != nil {
		t.Fatal(err)
	}
	sn := a.Snapshot()
	if sn.Worktree == "" || sn.WorktreeBranch == "" {
		t.Fatalf("mode=all 应当自动建工作树：%+v", sn)
	}
	if sn.WorkDir != sn.Worktree {
		t.Fatalf("WorkDir 应当指向工作树：%q vs %q", sn.WorkDir, sn.Worktree)
	}
	t.Cleanup(func() { _ = m.DisableWorktree(context.Background(), a.ID) })
}

func TestMergeWorktreeReturnsToSharedCheckout(t *testing.T) {
	repo := gitRepo(t)
	m := newTestManager(t)
	m.Create("a1", "worker", "测试")
	if err := m.SetAgentWorkDir("a1", repo); err != nil {
		t.Fatal(err)
	}
	if err := m.EnableWorktree(context.Background(), "a1"); err != nil {
		t.Fatal(err)
	}
	sn := m.List()[0].Snapshot()
	if err := os.WriteFile(filepath.Join(sn.Worktree, "b.txt"), []byte("b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitAt(t, sn.Worktree, "add", ".")
	runGitAt(t, sn.Worktree, "commit", "-qm", "add b")

	res, err := m.MergeWorktree(context.Background(), "a1")
	if err != nil {
		t.Fatalf("MergeWorktree: %v", err)
	}
	if !res.Merged {
		t.Fatalf("应已合回：%+v", res)
	}
	sn = m.List()[0].Snapshot()
	if sn.Worktree != "" || sn.WorkDir != repo {
		t.Fatalf("合回后应回到共享目录：%+v", sn)
	}
	if _, err := os.Stat(filepath.Join(repo, "b.txt")); err != nil {
		t.Fatalf("主仓应拿到合回的文件：%v", err)
	}
	if branchExistsAt(t, repo, res.Branch) {
		t.Fatalf("合回后应删除分支 %s", res.Branch)
	}
}

func TestDiscardWorktreeDoesNotTouchMain(t *testing.T) {
	repo := gitRepo(t)
	m := newTestManager(t)
	m.Create("a1", "worker", "测试")
	if err := m.SetAgentWorkDir("a1", repo); err != nil {
		t.Fatal(err)
	}
	if err := m.EnableWorktree(context.Background(), "a1"); err != nil {
		t.Fatal(err)
	}
	sn := m.List()[0].Snapshot()
	branch := sn.WorktreeBranch
	path := sn.Worktree
	if err := os.WriteFile(filepath.Join(path, "gone.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitAt(t, path, "add", ".")
	runGitAt(t, path, "commit", "-qm", "discard me")

	if err := m.DiscardWorktree(context.Background(), "a1"); err != nil {
		t.Fatalf("DiscardWorktree: %v", err)
	}
	sn = m.List()[0].Snapshot()
	if sn.Worktree != "" || sn.WorkDir != repo {
		t.Fatalf("丢弃后应回到共享目录：%+v", sn)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("工作树目录没删：%v", err)
	}
	if branchExistsAt(t, repo, branch) {
		t.Fatalf("丢弃后分支 %s 还应删掉", branch)
	}
	if _, err := os.Stat(filepath.Join(repo, "gone.txt")); !os.IsNotExist(err) {
		t.Fatal("主仓不该出现被丢弃的文件")
	}
}

func TestMergeWorktreeRejectsDirtyParent(t *testing.T) {
	repo := gitRepo(t)
	m := newTestManager(t)
	m.Create("a1", "worker", "测试")
	if err := m.SetAgentWorkDir("a1", repo); err != nil {
		t.Fatal(err)
	}
	if err := m.EnableWorktree(context.Background(), "a1"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("dirty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := m.MergeWorktree(context.Background(), "a1")
	if err == nil || !strings.Contains(err.Error(), "主仓") {
		t.Fatalf("主仓脏时应拒绝合回：%v", err)
	}
	sn := m.List()[0].Snapshot()
	if sn.Worktree == "" {
		t.Fatal("拒绝合回后不应解除隔离")
	}
	t.Cleanup(func() { _ = m.DiscardWorktree(context.Background(), "a1") })
}

func TestMergeWorktreeNoIsolationIsError(t *testing.T) {
	m := newTestManager(t)
	m.Create("a1", "shared", "测试")
	if _, err := m.MergeWorktree(context.Background(), "a1"); err == nil {
		t.Fatal("没有隔离时合回应报错")
	}
}

func runGitAt(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v (%s)", args, err, out)
	}
}

func branchExistsAt(t *testing.T, repo, branch string) bool {
	t.Helper()
	cmd := exec.Command("git", "-C", repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	return cmd.Run() == nil
}
