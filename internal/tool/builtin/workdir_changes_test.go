package builtin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCollectWorkDirChangesCleanAndDirty(t *testing.T) {
	dir := t.TempDir()
	runGit(t, dir, "init", "-q")
	runGit(t, dir, "config", "user.email", "t@example.com")
	runGit(t, dir, "config", "user.name", "t")
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello\n"), 0o644)
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-qm", "init")

	clean := CollectWorkDirChanges(dir)
	if !clean.IsGit {
		t.Fatal("应识别为 git 仓库")
	}
	if len(clean.Files) != 0 {
		t.Fatalf("干净仓库不应列出改动：%+v", clean.Files)
	}

	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello\nworld\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "new.txt"), []byte("fresh\n"), 0o644)

	got := CollectWorkDirChanges(dir)
	if !got.IsGit || got.Branch == "" {
		t.Fatalf("IsGit/Branch = %+v", got)
	}
	byPath := map[string]FileChange{}
	for _, f := range got.Files {
		byPath[f.Path] = f
	}
	mod, ok := byPath["a.txt"]
	if !ok || !strings.Contains(mod.Diff, "+world") {
		t.Fatalf("a.txt 应有真实 diff：%+v", mod)
	}
	if mod.Status != "modified" || mod.Add == 0 {
		t.Fatalf("a.txt 状态不对：%+v", mod)
	}
	fresh, ok := byPath["new.txt"]
	if !ok || !fresh.Untracked || !strings.Contains(fresh.Diff, "+fresh") {
		t.Fatalf("new.txt 应是带 diff 的未跟踪文件：%+v", fresh)
	}
}

func TestCollectWorkDirChangesOutsideGit(t *testing.T) {
	got := CollectWorkDirChanges(t.TempDir())
	if got.IsGit || len(got.Files) != 0 {
		t.Fatalf("非 git 目录应老实说不是仓库：%+v", got)
	}
}

func TestCollectWorkDirChangesIsolatedWorktree(t *testing.T) {
	repo := t.TempDir()
	runGit(t, repo, "init", "-q")
	runGit(t, repo, "config", "user.email", "t@example.com")
	runGit(t, repo, "config", "user.name", "t")
	os.WriteFile(filepath.Join(repo, "shared.txt"), []byte("base\n"), 0o644)
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-qm", "init")

	// 主仓改 shared.txt，隔离工作树不应把这份改动算进来。
	os.WriteFile(filepath.Join(repo, "shared.txt"), []byte("main dirty\n"), 0o644)

	wt := filepath.Join(t.TempDir(), "wt")
	runGit(t, repo, "worktree", "add", "-b", "mad/iso", wt)
	os.WriteFile(filepath.Join(wt, "only-wt.txt"), []byte("worktree only\n"), 0o644)
	os.WriteFile(filepath.Join(wt, "shared.txt"), []byte("base\nwt edit\n"), 0o644)

	main := CollectWorkDirChanges(repo)
	iso := CollectWorkDirChanges(wt)

	mainPaths, isoPaths := map[string]bool{}, map[string]bool{}
	for _, f := range main.Files {
		mainPaths[f.Path] = true
	}
	for _, f := range iso.Files {
		isoPaths[f.Path] = true
	}
	if !mainPaths["shared.txt"] {
		t.Fatalf("主仓应看到 shared.txt：%+v", main.Files)
	}
	if mainPaths["only-wt.txt"] {
		t.Fatalf("主仓不应混入工作树未跟踪文件：%+v", main.Files)
	}
	if !isoPaths["only-wt.txt"] || !isoPaths["shared.txt"] {
		t.Fatalf("工作树应看到自己的改动：%+v", iso.Files)
	}
	for _, f := range iso.Files {
		if f.Path == "shared.txt" && strings.Contains(f.Diff, "main dirty") {
			t.Fatalf("工作树 diff 混入了主仓内容：\n%s", f.Diff)
		}
		if f.Path == "shared.txt" && !strings.Contains(f.Diff, "wt edit") {
			t.Fatalf("工作树 diff 没有自己的改动：\n%s", f.Diff)
		}
	}
	if strings.Contains(iso.Branch, "mad/iso") == false && iso.Branch != "mad/iso" {
		t.Fatalf("工作树分支 = %q", iso.Branch)
	}
}

func TestCollectWorkDirChangesSubdirPrefix(t *testing.T) {
	repo := t.TempDir()
	runGit(t, repo, "init", "-q")
	runGit(t, repo, "config", "user.email", "t@example.com")
	runGit(t, repo, "config", "user.name", "t")
	os.MkdirAll(filepath.Join(repo, "pkg"), 0o755)
	os.WriteFile(filepath.Join(repo, "pkg", "in.txt"), []byte("in\n"), 0o644)
	os.WriteFile(filepath.Join(repo, "out.txt"), []byte("out\n"), 0o644)
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-qm", "init")

	os.WriteFile(filepath.Join(repo, "pkg", "in.txt"), []byte("in changed\n"), 0o644)
	os.WriteFile(filepath.Join(repo, "out.txt"), []byte("out changed\n"), 0o644)

	sub := CollectWorkDirChanges(filepath.Join(repo, "pkg"))
	if len(sub.Files) != 1 || sub.Files[0].Path != "in.txt" {
		t.Fatalf("子目录只应看到自己的相对路径：%+v", sub.Files)
	}
	if !strings.Contains(sub.Files[0].Diff, "in changed") {
		t.Fatalf("子目录 diff 不对：\n%s", sub.Files[0].Diff)
	}
}

func TestCollectWorkDirChangesBinaryUntracked(t *testing.T) {
	dir := t.TempDir()
	runGit(t, dir, "init", "-q")
	runGit(t, dir, "config", "user.email", "t@example.com")
	runGit(t, dir, "config", "user.name", "t")
	os.WriteFile(filepath.Join(dir, "README"), []byte("x\n"), 0o644)
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-qm", "init")
	os.WriteFile(filepath.Join(dir, "blob.bin"), append([]byte("PNG"), 0, 1, 2, 3), 0o644)

	got := CollectWorkDirChanges(dir)
	if len(got.Files) != 1 || !got.Files[0].Binary || !got.Files[0].Untracked {
		t.Fatalf("二进制未跟踪文件应如实标注：%+v", got.Files)
	}
	if strings.Contains(got.Files[0].Diff, "\x00") {
		t.Fatal("二进制不应展开成文本 diff")
	}
}
