package agent

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"multi-agent-desktop/internal/llm"
)

func TestSessionWorkspaceChangesUsesGitAndCheckpoints(t *testing.T) {
	dir := t.TempDir()
	gitInit(t, dir)
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("old\n"), 0o644)
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-qm", "init")

	m := NewManager(llm.Config{Provider: "mock", Model: "m"}, func(string, any) {})
	t.Cleanup(m.Shutdown)
	ag := m.Create("ws", "改动", "")
	if err := m.SetAgentWorkDir(ag.ID, dir); err != nil {
		t.Fatal(err)
	}

	// 文件工具检查点：a.txt 从 old 改到 mid，随后又用命令改成 new，并新增 bash.txt。
	m.beginFileCheckpoints(ag.ID)
	m.checkpointBeforeWrite(ag, []string{"a.txt"})
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("mid\n"), 0o644)
	m.noteShellInTurn(ag.ID)
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("new\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "bash.txt"), []byte("from bash\n"), 0o644)
	m.endFileCheckpoints(ag.ID)

	ch, err := m.SessionWorkspaceChanges(ag.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !ch.IsGit || ch.NoWorkDir || ch.WorkDir != dir {
		t.Fatalf("workdir 元数据不对：%+v", ch)
	}
	if !ch.SharedCheckout || ch.Isolated {
		t.Fatal("未隔离会话应标明共用检出")
	}
	paths := map[string]bool{}
	for _, f := range ch.GitFiles {
		paths[f.Path] = true
		if f.Path == "a.txt" && !strings.Contains(f.Diff, "+new") {
			t.Fatalf("git diff 应反映磁盘当前内容：\n%s", f.Diff)
		}
		if f.Path == "bash.txt" && !f.Untracked {
			t.Fatalf("bash.txt 应是未跟踪：%+v", f)
		}
	}
	if !paths["a.txt"] || !paths["bash.txt"] {
		t.Fatalf("git 列表应包含命令改动：%+v", ch.GitFiles)
	}
	// a.txt 已在 git 列表里，检查点那一份不应再重复。
	for _, f := range ch.SessionFiles {
		if f.Path == "a.txt" {
			t.Fatalf("已出现在未提交列表的文件不应再重复：%+v", ch.SessionFiles)
		}
	}

	text := FormatWorkspaceChanges(ch)
	for _, want := range []string{"当前检出", "a.txt", "bash.txt", "+new", "未提交改动"} {
		if !strings.Contains(text, want) {
			t.Fatalf("格式化文本缺少 %q：\n%s", want, text)
		}
	}
}

func TestSessionWorkspaceChangesFallsBackToCheckpoints(t *testing.T) {
	dir := t.TempDir()
	m := NewManager(llm.Config{Provider: "mock", Model: "m"}, func(string, any) {})
	t.Cleanup(m.Shutdown)
	ag := m.Create("ws", "无 git", "")
	if err := m.SetAgentWorkDir(ag.ID, dir); err != nil {
		t.Fatal(err)
	}
	m.beginFileCheckpoints(ag.ID)
	m.checkpointBeforeWrite(ag, []string{"note.txt"})
	os.WriteFile(filepath.Join(dir, "note.txt"), []byte("hi\n"), 0o644)
	m.endFileCheckpoints(ag.ID)

	ch, err := m.SessionWorkspaceChanges(ag.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ch.IsGit {
		t.Fatal("非 git 目录不应标成仓库")
	}
	if len(ch.GitFiles) != 0 || len(ch.SessionFiles) != 1 || ch.SessionFiles[0].Path != "note.txt" {
		t.Fatalf("应回退到会话检查点：git=%+v sess=%+v", ch.GitFiles, ch.SessionFiles)
	}
	text := FormatWorkspaceChanges(ch)
	if !strings.Contains(text, "不是 git 仓库") || !strings.Contains(text, "note.txt") || !strings.Contains(text, "+hi") {
		t.Fatalf("非 git 回退文本不对：\n%s", text)
	}
}

func TestSessionWorkspaceChangesEmptyAndMissing(t *testing.T) {
	m := NewManager(llm.Config{Provider: "mock", Model: "m"}, func(string, any) {})
	t.Cleanup(m.Shutdown)
	if _, err := m.SessionWorkspaceChanges("nope"); err == nil {
		t.Fatal("不存在的会话应报错")
	}
	ag := m.Create("ws", "空", "")
	ch, err := m.SessionWorkspaceChanges(ag.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !ch.NoWorkDir {
		t.Fatal("没选目录时应标明")
	}
	if got := FormatWorkspaceChanges(ch); !strings.Contains(got, "还没有工作目录") {
		t.Fatalf("空目录文案不对：%s", got)
	}

	dir := t.TempDir()
	gitInit(t, dir)
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("ok\n"), 0o644)
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-qm", "init")
	if err := m.SetAgentWorkDir(ag.ID, dir); err != nil {
		t.Fatal(err)
	}
	ch, err = m.SessionWorkspaceChanges(ag.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !ch.IsGit || len(ch.GitFiles)+len(ch.SessionFiles) != 0 {
		t.Fatalf("干净仓库应是空快照：%+v", ch)
	}
	if got := FormatWorkspaceChanges(ch); !strings.Contains(got, "没有未提交改动") {
		t.Fatalf("干净仓库文案不对：%s", got)
	}
}

func TestSessionWorkspaceChangesDoesNotMixWorktrees(t *testing.T) {
	repo := t.TempDir()
	gitInit(t, repo)
	os.WriteFile(filepath.Join(repo, "shared.txt"), []byte("base\n"), 0o644)
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-qm", "init")
	os.WriteFile(filepath.Join(repo, "shared.txt"), []byte("main dirty\n"), 0o644)

	wt := filepath.Join(t.TempDir(), "wt")
	runGit(t, repo, "worktree", "add", "-b", "mad/iso", wt)
	os.WriteFile(filepath.Join(wt, "only-wt.txt"), []byte("iso\n"), 0o644)

	m := NewManager(llm.Config{Provider: "mock", Model: "m"}, func(string, any) {})
	t.Cleanup(m.Shutdown)
	mainAg := m.Create("main", "主仓", "")
	isoAg := m.Create("iso", "工作树", "")
	if err := m.SetAgentWorkDir(mainAg.ID, repo); err != nil {
		t.Fatal(err)
	}
	if err := m.SetAgentWorkDir(isoAg.ID, wt); err != nil {
		t.Fatal(err)
	}
	isoAg.mu.Lock()
	isoAg.Worktree = wt
	isoAg.WorktreeBranch = "mad/iso"
	isoAg.mu.Unlock()

	mainCh, err := m.SessionWorkspaceChanges(mainAg.ID)
	if err != nil {
		t.Fatal(err)
	}
	isoCh, err := m.SessionWorkspaceChanges(isoAg.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !isoCh.Isolated || isoCh.SharedCheckout || isoCh.WorktreeBranch != "mad/iso" {
		t.Fatalf("隔离标记不对：%+v", isoCh)
	}
	mainPaths, isoPaths := map[string]bool{}, map[string]bool{}
	for _, f := range mainCh.GitFiles {
		mainPaths[f.Path] = true
	}
	for _, f := range isoCh.GitFiles {
		isoPaths[f.Path] = true
	}
	if !mainPaths["shared.txt"] || mainPaths["only-wt.txt"] {
		t.Fatalf("主仓混入了工作树或漏了自己的改动：%+v", mainCh.GitFiles)
	}
	if !isoPaths["only-wt.txt"] {
		t.Fatalf("工作树没看到自己的文件：%+v", isoCh.GitFiles)
	}
	for _, f := range isoCh.GitFiles {
		if f.Path == "shared.txt" && strings.Contains(f.Diff, "main dirty") {
			t.Fatalf("工作树混入了主仓 diff：\n%s", f.Diff)
		}
	}
}

func gitInit(t *testing.T, dir string) {
	t.Helper()
	runGit(t, dir, "init", "-q")
	runGit(t, dir, "config", "user.email", "t@example.com")
	runGit(t, dir, "config", "user.name", "t")
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}
