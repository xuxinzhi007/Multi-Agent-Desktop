package worktree

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func runGitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

// setupRepo 造一个有一个提交的真仓库，并建一份工作树。
func setupRepo(t *testing.T) (root, wtPath, branch string) {
	t.Helper()
	root = t.TempDir()
	runGitT(t, root, "init", "-q")
	runGitT(t, root, "config", "user.email", "t@example.com")
	runGitT(t, root, "config", "user.name", "t")
	runGitT(t, root, "checkout", "-q", "-b", "main")
	os.WriteFile(filepath.Join(root, "a.txt"), []byte("1\n"), 0o644)
	runGitT(t, root, "add", ".")
	runGitT(t, root, "commit", "-qm", "init")

	info, err := Add(context.Background(), root, "ui")
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	t.Cleanup(func() {
		// 工作树落在测试目录之外，必须自己收拾，否则会污染同级目录。
		_ = os.RemoveAll(filepath.Join(filepath.Dir(root), worktreeDirName, filepath.Base(root)))
	})
	return root, info.Path, info.Branch
}

// 只在工作树里提交、主仓没动 → fast-forward，主仓拿到新文件。
func TestMergeFastForward(t *testing.T) {
	root, wt, branch := setupRepo(t)

	os.WriteFile(filepath.Join(wt, "b.txt"), []byte("2\n"), 0o644)
	runGitT(t, wt, "add", ".")
	runGitT(t, wt, "commit", "-qm", "add b")

	res, err := Merge(context.Background(), wt)
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if !res.Merged || !res.FastFwd || res.Branch != branch || res.Into != "main" {
		t.Fatalf("结果不符：%+v", res)
	}
	if _, err := os.Stat(filepath.Join(root, "b.txt")); err != nil {
		t.Fatalf("主仓应已拿到 b.txt：%v", err)
	}
}

// 两边改同一行 → 冲突必须中止合并，主仓回到合并前，文件保持主仓版本。
// 这条对应"半个合并比没合并更危险"：绝不允许留下冲突标记在仓库里。
func TestMergeConflictAbortsAndLeavesRepoClean(t *testing.T) {
	root, wt, _ := setupRepo(t)

	os.WriteFile(filepath.Join(root, "a.txt"), []byte("main\n"), 0o644)
	runGitT(t, root, "add", ".")
	runGitT(t, root, "commit", "-qm", "main edit")

	os.WriteFile(filepath.Join(wt, "a.txt"), []byte("branch\n"), 0o644)
	runGitT(t, wt, "add", ".")
	runGitT(t, wt, "commit", "-qm", "branch edit")

	res, err := Merge(context.Background(), wt)
	if err == nil {
		t.Fatalf("应报冲突：%+v", res)
	}
	if len(res.Conflicts) != 1 || res.Conflicts[0] != "a.txt" {
		t.Fatalf("冲突清单 = %v", res.Conflicts)
	}
	// 主仓必须干净：没有 MERGE_HEAD、没有冲突标记。
	status := runGitT(t, root, "status", "--porcelain")
	if strings.TrimSpace(status) != "" {
		t.Fatalf("主仓不干净：%q", status)
	}
	if _, err := os.Stat(filepath.Join(root, ".git", "MERGE_HEAD")); err == nil {
		t.Fatal("MERGE_HEAD 还在，合并没有真正中止")
	}
	data, _ := os.ReadFile(filepath.Join(root, "a.txt"))
	if string(data) != "main\n" {
		t.Fatalf("主仓文件被改动：%q", data)
	}
}

// 工作树里有未提交改动时拒绝合并：否则合的是半个改动。
func TestMergeRejectsDirtyWorktree(t *testing.T) {
	_, wt, _ := setupRepo(t)
	os.WriteFile(filepath.Join(wt, "dirty.txt"), []byte("x\n"), 0o644)

	if _, err := Merge(context.Background(), wt); err == nil {
		t.Fatal("工作树脏时应拒绝合并")
	} else if !strings.Contains(err.Error(), "未提交") {
		t.Fatalf("错误信息要能指向原因：%v", err)
	}
}

// 主仓有未提交改动时同样拒绝：merge 会半途失败，报错还看不懂。
func TestMergeRejectsDirtyMain(t *testing.T) {
	root, wt, _ := setupRepo(t)
	os.WriteFile(filepath.Join(root, "a.txt"), []byte("uncommitted\n"), 0o644)

	_, err := Merge(context.Background(), wt)
	if err == nil || !strings.Contains(err.Error(), "主仓") {
		t.Fatalf("错误信息不对：%v", err)
	}
}

// 合回成功后清理：工作树目录和 mad/ 分支都要消失，主仓里的文件还在。
func TestCleanupMergedRemovesWorktreeAndBranch(t *testing.T) {
	root, wt, branch := setupRepo(t)
	os.WriteFile(filepath.Join(wt, "b.txt"), []byte("2\n"), 0o644)
	runGitT(t, wt, "add", ".")
	runGitT(t, wt, "commit", "-qm", "add b")

	res, err := Merge(context.Background(), wt)
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if !res.Merged {
		t.Fatalf("应已合回：%+v", res)
	}
	info := Info{Repo: root, Path: wt, Branch: branch}
	if err := CleanupMerged(context.Background(), info); err != nil {
		t.Fatalf("CleanupMerged: %v", err)
	}
	if _, err := os.Stat(wt); !os.IsNotExist(err) {
		t.Fatalf("工作树目录还应被删掉：%v", err)
	}
	if branchExists(root, branch) {
		t.Fatalf("合回后还应删除分支 %s", branch)
	}
	if _, err := os.Stat(filepath.Join(root, "b.txt")); err != nil {
		t.Fatalf("主仓应保留合回来的文件：%v", err)
	}
}

// 丢弃必须清掉目录和 mad/ 分支，主仓不受影响；未提交改动一并丢掉。
func TestDiscardRemovesWorktreeAndUnmergedBranch(t *testing.T) {
	root, wt, branch := setupRepo(t)
	os.WriteFile(filepath.Join(wt, "gone.txt"), []byte("x\n"), 0o644)
	runGitT(t, wt, "add", ".")
	runGitT(t, wt, "commit", "-qm", "will discard")
	os.WriteFile(filepath.Join(wt, "dirty.txt"), []byte("y\n"), 0o644)

	if err := Discard(context.Background(), Info{Repo: root, Path: wt, Branch: branch}); err != nil {
		t.Fatalf("Discard: %v", err)
	}
	if _, err := os.Stat(wt); !os.IsNotExist(err) {
		t.Fatalf("工作树目录没删：%v", err)
	}
	if branchExists(root, branch) {
		t.Fatalf("丢弃后分支 %s 还应删掉", branch)
	}
	if _, err := os.Stat(filepath.Join(root, "gone.txt")); !os.IsNotExist(err) {
		t.Fatal("主仓不该出现被丢弃的文件")
	}
}

// 不是 .mad-worktrees 下的路径必须拒绝，防止误删用户目录。
func TestDiscardRejectsUnmanagedPath(t *testing.T) {
	root := t.TempDir()
	runGitT(t, root, "init", "-q")
	runGitT(t, root, "config", "user.email", "t@example.com")
	runGitT(t, root, "config", "user.name", "t")
	os.WriteFile(filepath.Join(root, "a.txt"), []byte("1\n"), 0o644)
	runGitT(t, root, "add", ".")
	runGitT(t, root, "commit", "-qm", "init")
	other := t.TempDir()
	err := Discard(context.Background(), Info{Repo: root, Path: other, Branch: "mad/x"})
	if err == nil || !strings.Contains(err.Error(), "不受管理") {
		t.Fatalf("应拒绝不受管理的路径：%v", err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatalf("用户目录不该被删：%v", err)
	}
}

// 非 mad/ 分支即使路径碰巧能对上也不删。
func TestDiscardRejectsNonMadBranch(t *testing.T) {
	root, wt, _ := setupRepo(t)
	err := Discard(context.Background(), Info{Repo: root, Path: wt, Branch: "main"})
	if err == nil || !strings.Contains(err.Error(), "mad/") {
		t.Fatalf("应拒绝删除非 mad/ 分支：%v", err)
	}
	if _, err := os.Stat(wt); err != nil {
		t.Fatalf("拒绝后工作树应还在：%v", err)
	}
}

func TestInspectReportsDirtyAndAhead(t *testing.T) {
	root, wt, branch := setupRepo(t)
	os.WriteFile(filepath.Join(wt, "b.txt"), []byte("2\n"), 0o644)
	runGitT(t, wt, "add", ".")
	runGitT(t, wt, "commit", "-qm", "add b")
	os.WriteFile(filepath.Join(wt, "dirty.txt"), []byte("z\n"), 0o644)

	st, err := Inspect(context.Background(), wt)
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if st.Branch != branch || st.Into != "main" || !st.Dirty || st.Ahead != 1 {
		t.Fatalf("状态不符：%+v", st)
	}
	text := st.Explain()
	if !strings.Contains(text, "合回") || !strings.Contains(text, "丢弃") || !strings.Contains(text, "未提交") {
		t.Fatalf("说明应讲清合回/丢弃：%s", text)
	}
	_ = root
}
