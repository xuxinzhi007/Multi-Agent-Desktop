package clitui

import (
	"strings"
	"testing"
)

func TestCollapseBlankRunsFoldsRuns(t *testing.T) {
	in := []string{"a", "", "", "", "", "b", "   ", "\x1b[90m\x1b[0m", "c"}
	got := collapseBlankRuns(in, 1)
	want := []string{"a", "", "b", "", "c"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("折叠结果不对\n got=%q\nwant=%q", got, want)
	}
}

func TestCollapseBlankRunsTrimsTail(t *testing.T) {
	got := collapseBlankRuns([]string{"a", "", "  ", ""}, 1)
	if len(got) != 1 || got[0] != "a" {
		t.Fatalf("尾部空行没清掉：%q", got)
	}
}

func TestCollapseBlankRunsKeepsSingleBlankBetweenCells(t *testing.T) {
	got := collapseBlankRuns([]string{"x", "", "y"}, 1)
	if len(got) != 3 || got[1] != "" {
		t.Fatalf("单个空行不该被吃掉：%q", got)
	}
}

func TestCollapseBlankRunsNormalizesWhitespaceOnly(t *testing.T) {
	got := collapseBlankRuns([]string{"x", "      ", "y"}, 1)
	if got[1] != "" {
		t.Fatalf("空白行应归一成空字符串，实际 %q", got[1])
	}
}

// 这是本轮真正要防的回归：一串 cell 各自带着自己的空行，拼起来不能在
// 屏幕上留下半屏空白。渲染路径再多，出口只有 expandItems 一处。
func TestExpandItemsNeverYieldsBlankWall(t *testing.T) {
	items := []string{
		"line\n\n\n\n",
		"",
		"\n\n\n",
		"tail",
	}
	lines := expandItems(items)
	run := 0
	for _, ln := range lines {
		if strings.TrimSpace(ln) == "" {
			run++
			if run > maxBlankRun {
				t.Fatalf("出现 %d 行连续空白：%q", run, lines)
			}
			continue
		}
		run = 0
	}
}
