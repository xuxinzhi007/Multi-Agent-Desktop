package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"multi-agent-desktop/internal/tool"
)

// 模拟一次真实开工前的「摸清现状」：在一个 3000 行的核心文件里找某个函数的定义，
// 再找出散落在 800 个文件里的全部调用点。两件事都超过一页，必须靠游标翻。
// 断言的是调查结论准不准，不是某个工具单条是否 ok。
const (
	czCoreLines   = 3000
	czDefLine     = 2417 // 定义落在第 2417 行，第二页之外
	czCallerFiles = 800
	czCallsPerFile = 5 // 每文件 5 条调用，总共 4000 条命中，必然超一页
	czFnName      = "TargetSymbol"
)

type czExpect struct {
	defFile string
	defLine int
	callers int
}

func czBuildProject(t *testing.T) (dir string, stamp *string) {
	t.Helper()
	dir = t.TempDir()
	s := "s1"
	stamp = &s

	os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module probe\n\ngo 1.21\n"), 0o644)

	core := filepath.Join(dir, "core")
	os.MkdirAll(core, 0o755)
	var sb strings.Builder
	sb.WriteString("package core\n")
	for i := 2; i <= czCoreLines; i++ {
		if i == czDefLine {
			sb.WriteString(fmt.Sprintf("func %s(a int, b string) (int, error) { return a, nil } // 定义\n", czFnName))
			continue
		}
		sb.WriteString(fmt.Sprintf("func coreHelper%04d(a int) int { return a + %d } // 填充行 中文\n", i, i))
	}
	os.WriteFile(filepath.Join(core, "core.go"), []byte(sb.String()), 0o644)

	callers := filepath.Join(dir, "callers")
	os.MkdirAll(callers, 0o755)
	pad := strings.Repeat("说明", 120)
	for i := 0; i < czCallerFiles; i++ {
		var fb strings.Builder
		fmt.Fprintf(&fb, "package callers\n\n// c%04d %s\n", i, pad)
		for j := 0; j < czCallsPerFile; j++ {
			fmt.Fprintf(&fb, "func C%04d_%d() int {\n\tv, _ := %s(%d, \"x\")\n\treturn v\n}\n", i, j, czFnName, i)
		}
		os.WriteFile(filepath.Join(callers, fmt.Sprintf("c%04d.go", i)), []byte(fb.String()), 0o644)
	}
	return dir, stamp
}

func czReg(t *testing.T, dir string, stamp *string) *tool.Registry {
	t.Helper()
	obs := filepath.Join(dir, "obs")
	os.MkdirAll(obs, 0o755)
	reg := tool.NewRegistry()
	reg.ObservDir = obs
	reg.WorktreeStamp = func() string { return *stamp }
	reg.Register(&ReadFile{WorkDir: dir})
	reg.Register(&Grep{WorkDir: dir})
	reg.Register(&Glob{WorkDir: dir})
	reg.Register(&RepoMap{WorkDir: dir})
	reg.Register(&RestoreObservation{ObservDir: obs})
	return reg
}

var (
	czCursorRe = regexp.MustCompile(`cursor=([^\s]+)`)
	czRangeRe  = regexp.MustCompile(`(?m)^\s*(\d+)\t`)
)

// czCollectGrep 一路翻页，把所有命中行收全。
func czCollectGrep(t *testing.T, reg *tool.Registry, args map[string]any, maxPages int, idPrefix string) (lines []string, pages int) {
	t.Helper()
	cursor := ""
	for pages < maxPages {
		a := map[string]any{}
		for k, v := range args {
			a[k] = v
		}
		if cursor != "" {
			// cursor 在 schema 里是 integer，传字符串会被参数校验拒掉。
			n, err := strconv.Atoi(cursor)
			if err != nil {
				t.Fatalf("游标不是数字：%q", cursor)
			}
			a["cursor"] = n
		}
		in, _ := json.Marshal(a)
		r := reg.Invoke(context.Background(), tool.Call{
			ID: fmt.Sprintf("%s-%d", idPrefix, pages), Name: "grep", Input: in})
		pages++
		if r.Status == tool.StatusError {
			t.Fatalf("第 %d 页报错（可能参数不合法）：%s", pages, headOf(r.Content, 200))
		}
		for _, ln := range strings.Split(r.Content, "\n") {
			if strings.Contains(ln, "范围：") || strings.Contains(ln, "覆盖：") ||
				strings.Contains(ln, "完整：") || strings.Contains(ln, "继续：") {
				continue
			}
			if strings.TrimSpace(ln) == "" {
				continue
			}
			lines = append(lines, ln)
		}
		if !strings.Contains(r.Content, "完整：否") {
			return lines, pages
		}
		m := czCursorRe.FindStringSubmatch(r.Content)
		if m == nil {
			t.Fatalf("第 %d 页未完却没给 cursor", pages)
		}
		next := strings.TrimSpace(m[1])
		if next == cursor {
			t.Fatalf("游标没前进：%q", next)
		}
		cursor = next
	}
	t.Fatalf("翻了 %d 页还没完，可能死循环", maxPages)
	return nil, pages
}

// czWalkRead 顺着 cursor 读完整个文件，返回 行号 -> 该行内容。
func czWalkRead(t *testing.T, reg *tool.Registry, path string, maxPages int) (map[int]string, int) {
	t.Helper()
	got := map[int]string{}
	cursor, pages := 0, 0
	for pages < maxPages {
		args := map[string]any{"path": path}
		if cursor > 0 {
			args["cursor"] = cursor
		}
		in, _ := json.Marshal(args)
		r := reg.Invoke(context.Background(), tool.Call{
			ID: fmt.Sprintf("rd-%d", pages), Name: "read_file", Input: in})
		pages++
		for _, ln := range strings.Split(r.Content, "\n") {
			m := czRangeRe.FindStringSubmatch(ln)
			if m == nil {
				continue
			}
			n, _ := strconv.Atoi(m[1])
			if _, dup := got[n]; dup {
				t.Fatalf("行 %d 重复返回", n)
			}
			got[n] = ln
		}
		if !strings.Contains(r.Content, "完整：否") {
			return got, pages
		}
		m := czCursorRe.FindStringSubmatch(r.Content)
		if m == nil {
			t.Fatalf("read_file 未完却没 cursor")
		}
		n, _ := strconv.Atoi(strings.TrimSpace(m[1]))
		if n <= cursor {
			t.Fatalf("read_file 游标没前进")
		}
		cursor = n
	}
	t.Fatalf("read_file 超 %d 页", maxPages)
	return nil, pages
}

// 主场景：先 grep 摸调用点，再 read_file 定位定义，最后核对结论。
func TestComplexLocateSymbol(t *testing.T) {
	dir, stamp := czBuildProject(t)
	reg := czReg(t, dir, stamp)

	// 第一步：grep 全仓库找这个符号，必须翻页。
	hits, gpages := czCollectGrep(t, reg,
		map[string]any{"pattern": czFnName, "path": ".", "include": "*_test.go"},
		40, "cg")
	_ = hits
	hits2, gpages2 := czCollectGrep(t, reg,
		map[string]any{"pattern": czFnName, "path": "."}, 40, "cg2")
	t.Logf("grep 翻页：第一次 %d 页 %d 行；第二次 %d 页 %d 行", gpages, len(hits), gpages2, len(hits2))

	if gpages2 < 2 {
		t.Logf("注意：%d 条命中一页就列完了，本次没考到翻页", len(hits2))
	}

	// 统计：定义 1 处（core/core.go），调用 czCallerFiles 处。
	uniq := map[string]bool{}
	for _, ln := range hits2 {
		uniq[strings.TrimSpace(ln)] = true
	}
	defHits, callHits := 0, 0
	callerSet := map[string]bool{}
	for ln := range uniq {
		if strings.Contains(ln, "func "+czFnName) {
			defHits++
			if !strings.Contains(ln, "core.go") {
				t.Fatalf("定义定位错了：%s", ln)
			}
		} else if strings.Contains(ln, czFnName+"(") {
			callHits++
			if m := regexp.MustCompile(`callers[\\/]c(\d{4})\.go`).FindStringSubmatch(ln); m != nil {
				callerSet[m[1]] = true
			}
		}
	}
	t.Logf("去重命中 %d 行 = 定义 %d 处 + 调用 %d 处，涉及调用文件 %d 个",
		len(uniq), defHits, callHits, len(callerSet))

	wantCalls := czCallerFiles * czCallsPerFile

	if defHits != 1 {
		t.Fatalf("结论错：定义应该正好 1 处，实际 %d", defHits)
	}
	if callHits != wantCalls {
		t.Fatalf("结论错：调用应该 %d 处，实际 %d", wantCalls, callHits)
	}
	if len(callerSet) != czCallerFiles {
		var miss []string
		for i := 0; i < czCallerFiles; i++ {
			k := fmt.Sprintf("%04d", i)
			if !callerSet[k] {
				miss = append(miss, k)
			}
		}
		sort.Strings(miss)
		if len(miss) > 8 {
			miss = miss[:8]
		}
		t.Fatalf("结论错：漏了 %d 个调用文件，例 %v", czCallerFiles-len(callerSet), miss)
	}

	// 第二步：去 core.go 精确定位定义在哪一行，得翻页。
	body, rpages := czWalkRead(t, reg, "core/core.go", 30)
	t.Logf("read_file core.go：%d 页，收到 %d 行", rpages, len(body))
	if len(body) != czCoreLines {
		t.Fatalf("读全性错：应 %d 行，实到 %d 行", czCoreLines, len(body))
	}
	found := -1
	for n, txt := range body {
		if strings.Contains(txt, "func "+czFnName) {
			if found != -1 {
				t.Fatalf("同一定义出现在两行：%d 和 %d", found, n)
			}
			found = n
		}
	}
	t.Logf("定位到定义：第 %d 行（期望 %d）", found, czDefLine)
	if found != czDefLine {
		t.Fatalf("定位错：定义在第 %d 行，报告第 %d 行", czDefLine, found)
	}
}

// 场景二：先看目录结构，再按结构缩小范围——repo_map / glob 参与调查。
func TestComplexSurveyLayout(t *testing.T) {
	dir, stamp := czBuildProject(t)
	reg := czReg(t, dir, stamp)

	in, _ := json.Marshal(map[string]any{"pattern": "**/*.go", "path": "."})
	r := reg.Invoke(context.Background(), tool.Call{ID: "gl1", Name: "glob", Input: in})
	n := 0
	for _, ln := range strings.Split(r.Content, "\n") {
		ln = strings.TrimSpace(ln)
		// 页脚里 “范围：pattern=**/*.go” 也以 .go 结尾，不算路径。
		if strings.Contains(ln, "：") {
			continue
		}
		if strings.HasSuffix(ln, ".go") {
			n++
		}
	}
	want := czCallerFiles + 1 // callers/c000..c799 + core/core.go
	t.Logf("glob 出 %d 个 .go（期望 %d）", n, want)
	if n != want {
		t.Fatalf("目录概览不准：%d != %d", n, want)
	}

	in2, _ := json.Marshal(map[string]any{"path": "core"})
	rm := reg.Invoke(context.Background(), tool.Call{ID: "rm1", Name: "repo_map", Input: in2})
	t.Logf("repo_map(core) 字节=%d 状态=%s 含目标符号=%v",
		len(rm.Content), rm.Status, strings.Contains(rm.Content, czFnName))
	// 一个文件 3000 个声明，地图只列前 12 个。关键不是把 3000 个都列出来，
	// 而是必须如实告诉模型「还有多少没列」——不能让它以为清单已经完整。
	if strings.Contains(rm.Content, czFnName) {
		t.Logf("注意：目标符号直接出现在前 12 条里，本次没考到「被藏」的情况")
	}
	if !strings.Contains(rm.Content, "未列出") {
		t.Fatalf("repo_map 静默丢了声明：没说还有多少没列；尾=%q", tailOf(rm.Content, 160))
	}

	// 点名后必须能把它顶到前面。
	inFocus, _ := json.Marshal(map[string]any{"path": "core", "focus": czFnName})
	rf := reg.Invoke(context.Background(), tool.Call{ID: "rm2", Name: "repo_map", Input: inFocus})
	t.Logf("repo_map(core, focus=%s) 含目标符号=%v", czFnName, strings.Contains(rf.Content, czFnName))
	if !strings.Contains(rf.Content, czFnName) {
		t.Fatalf("focus 点名了却没列出来；前 200 字节=%q", headOf(rf.Content, 200))
	}

	// 缩小到 core 后 grep 应该只剩定义一条。
	narrow, npages := czCollectGrep(t, reg, map[string]any{"pattern": czFnName, "path": "core"}, 10, "nw")
	t.Logf("收窄到 core：%d 页 %d 行", npages, len(narrow))
	if len(narrow) != 1 {
		t.Fatalf("收窄后应只剩 1 条定义，实际 %d 条", len(narrow))
	}
}

func headOf(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func tailOf(s string, n int) string {
	if len(s) > n {
		return s[len(s)-n:]
	}
	return s
}
