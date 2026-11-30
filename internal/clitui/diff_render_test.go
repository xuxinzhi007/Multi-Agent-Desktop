package clitui

// diff_render_test.go 验证 diff 行渲染不依赖整行背景填充。
// 背景：整行背景色在非 truecolor 环境会被降采样成饱和色块 + 黑字，
// 整屏不可读（用户实测截图）。前景色 + 左侧色条在任何 profile 下都可读。

import (
	"strings"
	"testing"
)

const sampleDiff = `--- a/f.go
+++ b/f.go
@@ -1,3 +1,3 @@
 package m
-var Old = 1
+var New = 2
`

func TestDiffRowsNoBackgroundFill(t *testing.T) {
	rows := RenderDiffRows(sampleDiff, 60, 20, "  ", "…（还有 %d 行）", false, DefaultTheme())
	if len(rows) == 0 {
		t.Fatal("应渲染出 diff 行")
	}
	var sawAdd, sawDel bool
	for _, r := range rows {
		// 任何背景 SGR（48;2;… / 48;5;… / 4x）都不许出现：
		// 背景填充正是色墙的来源。
		if strings.Contains(r, "\x1b[48;") || strings.Contains(r, "\x1b[4") {
			t.Fatalf("diff 行不许带背景色填充：%q", r)
		}
		if strings.Contains(r, "var New = 2") {
			sawAdd = true
		}
		if strings.Contains(r, "var Old = 1") {
			sawDel = true
		}
	}
	if !sawAdd || !sawDel {
		t.Fatalf("增删行内容都应可见：%v", rows)
	}
}

func TestDiffRowsTruncationHint(t *testing.T) {
	rows := RenderDiffRows(sampleDiff, 60, 2, "  ", "…（还有 %d 行）", false, DefaultTheme())
	last := rows[len(rows)-1]
	if !strings.Contains(last, "还有") {
		t.Fatalf("超出 maxLines 应给截断提示：%q", last)
	}
}
// 制表符必须展开：Go 代码 diff 带 \t，runewidth 算 0 列而终端按制表位跳，
// 不展开会让整行文字错位 scattered（用户实测截图）。
func TestDiffRowsExpandsTabs(t *testing.T) {
	diff := "--- a/f.go\n+++ b/f.go\n@@ -1,2 +1,2 @@\n func f() {\n-\told()\n+\tnew()\n"
	rows := RenderDiffRows(diff, 60, 20, "  ", "", false, DefaultTheme())
	for _, r := range rows {
		if strings.ContainsRune(r, '\t') {
			t.Fatalf("diff 行不该再含制表符：%q", r)
		}
	}
	var sawNew bool
	for _, r := range rows {
		if strings.Contains(r, "new()") {
			sawNew = true
		}
	}
	if !sawNew {
		t.Fatalf("展开后内容仍应可见：%v", rows)
	}
}
