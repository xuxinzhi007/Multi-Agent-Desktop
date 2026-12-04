package approval

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestProjectStorePersistsSegmentSignatures(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "project-allow.json")
	store := NewProjectStore(path)
	root := filepath.Join(dir, "repo")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := store.Allow(root, "bash", "go test"); err != nil {
		t.Fatal(err)
	}
	if err := store.Allow(root, "bash", "ls"); err != nil {
		t.Fatal(err)
	}
	if err := store.Allow(root, "bash", "git push"); err != nil {
		t.Fatal(err)
	}
	if store.Has(root, "bash", "git push") {
		t.Fatal("git push 不得写入本项目总是允许")
	}
	if !store.HasAll(root, "bash", []string{"go test", "ls"}) {
		t.Fatal("应按段记住 go test 与 ls")
	}
	if store.Has(root, "bash", "go") {
		t.Fatal("不能只按首 token 放行 go")
	}

	// 换一个仓库不得共享
	other := filepath.Join(dir, "other")
	if err := os.Mkdir(other, 0o755); err != nil {
		t.Fatal(err)
	}
	if store.Has(other, "bash", "go test") {
		t.Fatal("项目放行不得跨仓库共享")
	}

	// 重开文件仍在
	store2 := NewProjectStore(path)
	if !store2.Has(root, "bash", "go test") {
		t.Fatal("落盘后应能读回")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	// Windows 不保留 Unix 的 0600 位，写进去也会读成 0666。
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("清单权限应为 0600，得到 %o", info.Mode().Perm())
	}
}

func TestProjectAllowUsedByCenter(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "repo")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	c := New(nil)
	c.SetMode("a1", ModeAsk)
	c.SetRoots("a1", root, nil)
	c.SetProjectStore(NewProjectStore(filepath.Join(dir, "allow.json")))

	done := make(chan bool, 1)
	go func() {
		ok, _ := c.Approve(context.Background(), "a1", "A", bashCall("go test ./internal/approval"))
		done <- ok
	}()
	pending := waitPending(t, c)
	if err := c.ApplyProject(pending.ID, ""); err != nil {
		t.Fatal(err)
	}
	if ok := <-done; !ok {
		t.Fatal("第一次应被允许")
	}

	ok, _ := c.Approve(context.Background(), "a1", "A", bashCall("go test ./foo"))
	if !ok {
		t.Fatal("同项目同命令族应不再询问")
	}
	if n := len(c.Pending()); n != 0 {
		t.Fatalf("不应再挂审批卡，pending=%d", n)
	}

	// 同项目的 git push 仍要问
	go func() { _, _ = c.Approve(context.Background(), "a1", "A", bashCall("git push")) }()
	push := waitPending(t, c)
	_ = c.Decide(push.ID, false, false, "test")
}

func TestPlanModeAllowsReadDeniesWrite(t *testing.T) {
	dir := t.TempDir()
	c := New(nil)
	c.SetMode("a1", ModePlan)
	c.SetRoots("a1", dir, nil)

	ok, reason := c.Approve(context.Background(), "a1", "A", bashCall("git status"))
	if !ok {
		t.Fatalf("计划模式应放行只读命令：%s", reason)
	}
	ok, reason = c.Approve(context.Background(), "a1", "A", bashCall("rm -rf tmp"))
	if ok {
		t.Fatal("计划模式不应允许 rm")
	}
	if reason == "" {
		t.Fatal("拒绝应给出原因")
	}
	ok, _ = c.Approve(context.Background(), "a1", "A", fileCall("write_file", filepath.Join(dir, "a.txt")))
	if ok {
		t.Fatal("计划模式不应允许写文件")
	}
}
