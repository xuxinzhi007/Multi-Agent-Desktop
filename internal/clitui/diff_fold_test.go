package clitui

// diff_fold_test.go 验证 diff 展开区的预算真的花在改动上。
// 背景：展开区只有二十来行，原来是按原始顺序切的。一段没改动的
// import / struct 上下文就能把真正的改动全挤进「还有 N 行」，
// 展开之后几乎一片空白，还得再按 Ctrl+O（用户实测截图）。

import (
	"strings"
	"testing"
)

// 前面 12 行未改动上下文，改动夹在中间，后面再来 12 行未改动。
const ctxHeavyDiff = `--- a/f.go
+++ b/f.go
@@ -10,15 +10,16 @@
 	"net/http"
 	"os"
 	"strings"
 	"time"
 	"unicode"
 	"bytes"
 	"fmt"
 	"io"
 	"sort"
 	"sync"
 	"errors"
 	"context"
-	"old/pkg"
+	"new/pkg"
+	"sync/atomic"
 	"os/exec"
 	"strconv"
 	"path/filepath"
 	"testing"
 	"reflect"
 	"runtime"
 	"math"
 	"regexp"
 	"strings"
	"bufio"
`

func TestDiffRowsFoldLongContext(t *testing.T) {
	rows := RenderDiffRows(ctxHeavyDiff, 80, 24, "  ", "…（还有 %d 行）", false, DefaultTheme())
	joined := strings.Join(rows, "\n")
	if !strings.Contains(joined, "行未改动") {
		t.Fatalf("长段未改动上下文应折成「⋮ N 行未改动」：%v", rows)
	}
}

// 关键回归：改动必须在默认预算内直接可见，不用再按 Ctrl+O。
func TestDiffRowsChangeVisibleWithinBudget(t *testing.T) {
	rows := RenderDiffRows(ctxHeavyDiff, 80, 24, "  ", "…（还有 %d 行）", false, DefaultTheme())
	var sawAdd bool
	for _, r := range rows {
		if strings.Contains(r, "sync/atomic") {
			sawAdd = true
		}
	}
	if !sawAdd {
		t.Fatalf("改动行应在展开预算内可见，实际被上下文挤掉了：%v", rows)
	}
}

func TestFoldDiffContextKeepsEdges(t *testing.T) {
	in := []diffEntry{
		{kind: ' ', text: "c1"},
		{kind: ' ', text: "c2"},
		{kind: ' ', text: "c3"},
		{kind: ' ', text: "c4"},
		{kind: ' ', text: "c5"},
		{kind: ' ', text: "c6"},
		{kind: '+', text: "changed"},
		{kind: ' ', text: "c7"},
		{kind: ' ', text: "c8"},
	}
	out := foldDiffContext(in, 2)
	var kinds []byte
	for _, e := range out {
		kinds = append(kinds, e.kind)
	}
	// 前 6 行上下文：保留前 2 行、中间 2 行折成 ⋮、保留后 2 行。
	want := "  o  +  "
	if string(kinds) != want {
		t.Fatalf("折叠形状不对：得到 %q 期望 %q（out=%v）", string(kinds), want, out)
	}
	if !strings.Contains(out[2].text, "2 行未改动") {
		t.Fatalf("省略条数应是 6-2*2=2：%q", out[2].text)
	}
}

func TestFoldDiffContextShortRunUntouched(t *testing.T) {
	in := []diffEntry{
		{kind: ' ', text: "c1"},
		{kind: '+', text: "x"},
		{kind: ' ', text: "c2"},
	}
	out := foldDiffContext(in, 2)
	if len(out) != 3 {
		t.Fatalf("短上下文不该被折：%v", out)
	}
}

func TestHunkTitle(t *testing.T) {
	got := hunkTitle("@@ -61,6 +62,9 @@ type remoteRuntime struct {")
	want := "-61,6 +62,9 · type remoteRuntime struct {"
	if got != want {
		t.Fatalf("hunk 标题：得到 %q 期望 %q", got, want)
	}
	if got := hunkTitle("@@ -1 +1 @@"); got != "-1 +1" {
		t.Fatalf("无函数上下文时应只留位置：%q", got)
	}
}

func TestDiffRowsHunkCarriesLocation(t *testing.T) {
	// 两个 hunk：第二个之前那段必须告诉人跳到了哪，而不是光一个 ⋮。
	diff := `--- a/f.go
+++ b/f.go
@@ -10,2 +10,2 @@
-a
+b
@@ -40,2 +40,3 @@ func later() {
 c
+d
`
	rows := RenderDiffRows(diff, 80, 24, "  ", "", false, DefaultTheme())
	var sawLoc bool
	for _, r := range rows {
		if strings.Contains(r, "-40,2") && strings.Contains(r, "func later()") {
			sawLoc = true
		}
	}
	if !sawLoc {
		t.Fatalf("跳过一段时应带上 hunk 位置与所在函数：%v", rows)
	}
}

func TestDiffRowsMultiFileDivider(t *testing.T) {
	diff := `diff --git a/one.go b/one.go
--- a/one.go
+++ b/one.go
@@ -1,1 +1,1 @@
-a
+b
diff --git a/two.go b/two.go
--- a/two.go
+++ b/two.go
@@ -1,1 +1,2 @@
 c
+d
`
	rows := RenderDiffRows(diff, 80, 24, "  ", "", false, DefaultTheme())
	joined := strings.Join(rows, "\n")
	if !strings.Contains(joined, "▸ two.go") {
		t.Fatalf("多文件 patch 应标出第二个文件的起点：%v", rows)
	}
}

func TestDiffGitPath(t *testing.T) {
	cases := map[string]string{
		"diff --git a/cli_attach.go b/cli_attach.go":     "cli_attach.go",
		"diff --git a/dir/x y.go b/dir/x y.go":           "dir/x y.go",
		"diff --git a/only.go b/only.go":                 "only.go",
	}
	for in, want := range cases {
		if got := diffGitPath(in); got != want {
			t.Fatalf("diffGitPath(%q)：得到 %q 期望 %q", in, got, want)
		}
	}
}
