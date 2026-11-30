package diff

import (
	"strings"
	"testing"
)

// 只改一行时只能出现一行删除 + 一行新增。
// 旧实现只锚公共前后缀，中间整块标成删光再加回：改 1 行会渲染出几十行噪声。
func TestUnifiedKeepsSingleLineChangeMinimal(t *testing.T) {
	oldLines := make([]string, 40)
	for i := range oldLines {
		oldLines[i] = "line" + string(rune('a'+i%26))
	}
	newLines := append([]string(nil), oldLines...)
	newLines[20] = "CHANGED"

	out := Unified("x.go", strings.Join(oldLines, "\n")+"\n", strings.Join(newLines, "\n")+"\n", 3)

	if n := countPrefixed(out, "-"); n != 1 {
		t.Fatalf("改一行只该有 1 行删除，实际 %d：\n%s", n, out)
	}
	if n := countPrefixed(out, "+"); n != 1 {
		t.Fatalf("改一行只该有 1 行新增，实际 %d：\n%s", n, out)
	}
	if !strings.Contains(out, "-linev") && !strings.Contains(out, "-line"+string(rune('a'+20%26))) {
		t.Fatalf("删掉的应该是被改的那一行：\n%s", out)
	}
}

// 两处相距很远的改动要拆成两个 hunk，而不是中间全部重画。
func TestUnifiedSplitsDistantChanges(t *testing.T) {
	oldLines := make([]string, 60)
	for i := range oldLines {
		oldLines[i] = "row" + string(rune('A'+i%26))
	}
	newLines := append([]string(nil), oldLines...)
	newLines[5] = "TOP"
	newLines[50] = "BOTTOM"

	out := Unified("x.go", strings.Join(oldLines, "\n")+"\n", strings.Join(newLines, "\n")+"\n", 3)

	if n := countHunks(out); n != 2 {
		t.Fatalf("两处远距离改动应当产生 2 个 hunk，实际 %d：\n%s", n, out)
	}
	if n := countPrefixed(out, "-"); n != 2 {
		t.Fatalf("两处改动总共只该有 2 行删除，实际 %d：\n%s", n, out)
	}
}

// 纯新增不能产生删除行。
func TestUnifiedPureInsertHasNoDeletes(t *testing.T) {
	out := Unified("x.go", "a\nb\nc\n", "a\nb\nNEW\nc\n", 3)
	if n := countPrefixed(out, "-"); n != 0 {
		t.Fatalf("纯新增不该有删除行，实际 %d：\n%s", n, out)
	}
	if n := countPrefixed(out, "+"); n != 1 {
		t.Fatalf("纯新增应当有 1 行新增，实际 %d：\n%s", n, out)
	}
}

// 纯删除不能产生新增行。
func TestUnifiedPureDeleteHasNoInserts(t *testing.T) {
	out := Unified("x.go", "a\nb\nGONE\nc\n", "a\nb\nc\n", 3)
	if n := countPrefixed(out, "+"); n != 0 {
		t.Fatalf("纯删除不该有新增行，实际 %d：\n%s", n, out)
	}
	if n := countPrefixed(out, "-"); n != 1 {
		t.Fatalf("纯删除应当有 1 行删除，实际 %d：\n%s", n, out)
	}
}

// 内容相同返回空串。
func TestUnifiedIdenticalReturnsEmpty(t *testing.T) {
	if out := Unified("x.go", "same\n", "same\n", 3); out != "" {
		t.Fatalf("没有变化应当返回空串，实际：%q", out)
	}
}

// 超大文件不能把内存吃穿：退化成整块替换但仍要出结果。
func TestUnifiedHugeFileStaysBounded(t *testing.T) {
	oldLines := make([]string, 3000)
	newLines := make([]string, 3000)
	for i := range oldLines {
		oldLines[i] = "old" + string(rune('a'+i%26))
		newLines[i] = "new" + string(rune('a'+i%26))
	}
	out := Unified("big.go", strings.Join(oldLines, "\n")+"\n", strings.Join(newLines, "\n")+"\n", 3)
	if out == "" {
		t.Fatal("应当有 diff")
	}
	if n := strings.Count(out, "\n"); n > maxLines+40 {
		t.Fatalf("输出应当被截断到上限附近，实际 %d 行", n)
	}
}

// countHunks 数 hunk 头行（以 @@ 开头的行）。
// 不能直接 strings.Count(s, "@@")：一个头行里有前后两对 @@，会被算成 4。
func countHunks(s string) int {
	n := 0
	for _, ln := range strings.Split(s, "\n") {
		if strings.HasPrefix(ln, "@@") {
			n++
		}
	}
	return n
}

// countPrefixed 数正文里以指定前缀开头的行，排除 --- / +++ 文件头。
func countPrefixed(s, prefix string) int {
	n := 0
	for _, ln := range strings.Split(s, "\n") {
		if !strings.HasPrefix(ln, prefix) {
			continue
		}
		if strings.HasPrefix(ln, "--- ") || strings.HasPrefix(ln, "+++ ") {
			continue
		}
		n++
	}
	return n
}
