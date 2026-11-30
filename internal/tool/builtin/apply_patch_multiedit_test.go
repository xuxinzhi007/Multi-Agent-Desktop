package builtin

// apply_patch_multiedit_test.go 验证同一文件多处不连续改动一次提交。
// 背景：旧版每个文件只许一条锚点，模型被迫「一大段 oldText 硬包」或拆多轮，
// 实测产生 300+ 行的工具机制内耗。edits 数组按序应用，整批仍先验后写。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"multi-agent-desktop/internal/tool"
)

// 两处不相邻的改动，一个条目一次落盘。
func TestApplyPatchMultiEditOneCall(t *testing.T) {
	dir := tmpDir(t)
	writeFile(t, dir, "f.go", "package m\n\nfunc A() int { return 1 }\n\n// middle\n\nfunc B() int { return 2 }\n")

	a := &ApplyPatch{WorkDir: dir}
	res := invoke(t, a, applyPatchJSON(`[
		{"path":"f.go","op":"update","edits":[
			{"oldText":"func A() int { return 1 }","newText":"func A() int { return 10 }"},
			{"oldText":"func B() int { return 2 }","newText":"func B() int { return 20 }"}
		]}
	]`))
	if res.Status != tool.StatusOK {
		t.Fatalf("多处改动应一次成功：%s", res.Content)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "f.go"))
	got := string(data)
	if !strings.Contains(got, "return 10") || !strings.Contains(got, "return 20") {
		t.Fatalf("两处都应落盘：%q", got)
	}
	if !strings.Contains(got, "// middle") {
		t.Fatalf("中间未改动内容应原样保留：%q", got)
	}
}

// 后一条锚点依赖前一条的结果：按序应用必须支持。
func TestApplyPatchMultiEditSequentialDependency(t *testing.T) {
	dir := tmpDir(t)
	writeFile(t, dir, "f.txt", "alpha\n")

	a := &ApplyPatch{WorkDir: dir}
	res := invoke(t, a, applyPatchJSON(`[
		{"path":"f.txt","op":"update","edits":[
			{"oldText":"alpha","newText":"beta"},
			{"oldText":"beta","newText":"gamma"}
		]}
	]`))
	if res.Status != tool.StatusOK {
		t.Fatalf("按序应用应成功：%s", res.Content)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "f.txt"))
	if string(data) != "gamma\n" {
		t.Fatalf("content = %q", data)
	}
}

// 第二条锚点有歧义：整批拒绝，第一条也不许落盘。
func TestApplyPatchMultiEditAtomicRejection(t *testing.T) {
	dir := tmpDir(t)
	writeFile(t, dir, "f.txt", "one\ntwo\ntwo\n")

	a := &ApplyPatch{WorkDir: dir}
	res := invoke(t, a, applyPatchJSON(`[
		{"path":"f.txt","op":"update","edits":[
			{"oldText":"one","newText":"ONE"},
			{"oldText":"two","newText":"TWO"}
		]}
	]`))
	if res.Status == tool.StatusOK {
		t.Fatalf("歧义锚点必须拒绝：%s", res.Content)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "f.txt"))
	if string(data) != "one\ntwo\ntwo\n" {
		t.Fatalf("整批拒绝时一个字节都不许写：%q", data)
	}
	if !strings.Contains(res.Content, "edits[1]") {
		t.Fatalf("错误应点名是第几条锚点：%s", res.Content)
	}
}

// edits 与 oldText/newText 混用：拒绝，避免语义不清。
func TestApplyPatchMultiEditMixedFormsRejected(t *testing.T) {
	dir := tmpDir(t)
	writeFile(t, dir, "f.txt", "x\n")
	a := &ApplyPatch{WorkDir: dir}
	res := invoke(t, a, applyPatchJSON(`[
		{"path":"f.txt","op":"update","oldText":"x","newText":"y","edits":[{"oldText":"x","newText":"z"}]}
	]`))
	if res.Status != tool.StatusError {
		t.Fatalf("混用两种写法应拒绝：%s", res.Content)
	}
}