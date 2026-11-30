package builtin

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"multi-agent-desktop/internal/tool"
)

// 目录里既没 go.mod 也没 package.json 时，verify 必须明确说「不知道该验什么」，
// 而不是回落 go 后报一句 does not contain main module。
//
// 旧行为实测：edit_file 改成功、verify 只花 64ms 就失败，
// 用户以为改完了，其实一次都没验证过。
func TestVerifyRefusesWhenNoProjectMarker(t *testing.T) {
	dir := t.TempDir()
	// 只放一个 .go 文件，不给 go.mod。
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	v := &Verify{WorkDir: dir}
	// 不显式给 scope：让工具自己推断，这才是模型不做额外指定时的真实路径。
	raw, _ := json.Marshal(map[string]any{})
	res := v.Execute(context.Background(), raw)

	if res.Status != tool.StatusError {
		t.Fatalf("应当失败，实际 %q：%s", res.Status, res.Content)
	}
	if !strings.Contains(res.Content, "go.mod") {
		t.Fatalf("错误里要说清楚缺什么：%s", res.Content)
	}
	if strings.Contains(res.Content, "does not contain main module") {
		t.Fatalf("不该把 go 的底层报错直接甩给用户：%s", res.Content)
	}
	if !res.Meta.BadArgs {
		t.Fatal("这属于「调用方式不对」，应当标 BadArgs 单独计额度")
	}
}

// 有 go.mod 时正常跑。
func TestVerifyRunsWithGoMod(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module t\n\ngo 1.21\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package t\n\nvar X = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	v := &Verify{WorkDir: dir}
	raw, _ := json.Marshal(map[string]any{"scope": "go"})
	res := v.Execute(context.Background(), raw)

	if res.Status != tool.StatusOK {
		t.Fatalf("应当通过，实际 %q：%s", res.Status, res.Content)
	}
}

// 显式给了 cmd 时，即使没有项目标记也要真的去跑——
// 旧顺序先校验 scope，非 Go/Node 目录里连 cmd 都被挡在门外。
func TestVerifyHonorsExplicitCmdWithoutMarker(t *testing.T) {
	dir := t.TempDir()

	v := &Verify{WorkDir: dir}
	raw, _ := json.Marshal(map[string]any{"cmd": "go list ./..."})
	res := v.Execute(context.Background(), raw)

	// 关键不是通过与否（目录没 go.mod 本来就该失败），
	// 而是它真的执行了这条命令，而不是被 scope 校验挡回去。
	if !strings.Contains(res.Content, "go list ./...") {
		t.Fatalf("显式 cmd 应当被执行：%s", res.Content)
	}
	if strings.Contains(res.Content, "不知道该验什么") {
		t.Fatalf("显式 cmd 不该被 scope 推断拦下：%s", res.Content)
	}
}

// 失败时必须给出可执行的线索，而不只是「几条命令多少毫秒」。
func TestVerifyFailureCarriesActionableDetail(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module t\n\ngo 1.21\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 故意写一个编译不过的文件。
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package t\n\nfunc F() { undefinedThing() }\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	v := &Verify{WorkDir: dir}
	raw, _ := json.Marshal(map[string]any{"scope": "go"})
	res := v.Execute(context.Background(), raw)

	if res.Status != tool.StatusError {
		t.Fatalf("应当失败，实际 %q：%s", res.Status, res.Content)
	}
	if !strings.Contains(res.Content, "undefined") {
		t.Fatalf("失败摘要里要带出具体错误，否则模型只能自己再跑一遍：%s", res.Content)
	}
}
