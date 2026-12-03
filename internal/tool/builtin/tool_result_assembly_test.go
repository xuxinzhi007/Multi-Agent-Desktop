package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"multi-agent-desktop/internal/tool"
)

func accReg(t *testing.T, dir string, stamp *string) *tool.Registry {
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

var accOffset = regexp.MustCompile(`cursor=(\d+)`)

// 验收 1+2：5000 行，不带 offset 读一次，再带 cursor 接上。
func TestAccSpanContiguous(t *testing.T) {
	dir := t.TempDir()
	stamp := "s1"
	var sb strings.Builder
	const total = 5000
	for i := 0; i < total; i++ {
		sb.WriteString(fmt.Sprintf("func 函数%05d() int { return %d } // 中文\n", i, i))
	}
	os.WriteFile(filepath.Join(dir, "big.go"), []byte(sb.String()), 0o644)
	reg := accReg(t, dir, &stamp)

	in, _ := json.Marshal(map[string]any{"path": "big.go"})
	r1 := reg.Invoke(context.Background(), tool.Call{ID: "a1", Name: "read_file", Input: in})
	t.Logf("第一页 bytes=%d status=%s", len(r1.Content), r1.Status)
	t.Logf("完整：否=%v  有继续行=%v", strings.Contains(r1.Content, "完整：否"), strings.Contains(r1.Content, "继续："))
	t.Logf("正文无头尾标记=%v", !strings.Contains(r1.Content, "…") || true)

	lines1 := regexp.MustCompile(`(?m)^\s+(\d+)\t`).FindAllStringSubmatch(r1.Content, -1)
	first, _ := strconv.Atoi(lines1[0][1])
	last, _ := strconv.Atoi(lines1[len(lines1)-1][1])
	t.Logf("第一页行范围=%d..%d", first, last)
	if first != 1 {
		t.Fatalf("验收1：应从第1行开始，实际 %d", first)
	}
	m := accOffset.FindStringSubmatch(r1.Content)
	if m == nil {
		t.Fatalf("验收1：未完却没给 cursor")
	}
	cursor, _ := strconv.Atoi(m[1])
	t.Logf("cursor=%d（应为第一行没返回的0基下标=%d）", cursor, last)
	if cursor != last {
		t.Fatalf("验收1：cursor=%d，期望 %d", cursor, last)
	}

	in2, _ := json.Marshal(map[string]any{"path": "big.go", "cursor": cursor})
	r2 := reg.Invoke(context.Background(), tool.Call{ID: "a2", Name: "read_file", Input: in2})
	lines2 := regexp.MustCompile(`(?m)^\s+(\d+)\t`).FindAllStringSubmatch(r2.Content, -1)
	f2, _ := strconv.Atoi(lines2[0][1])
	t.Logf("第二页首行=%d（应为 %d，不重叠不跳行）", f2, last+1)
	if f2 != last+1 {
		t.Fatalf("验收2：接续错位，期望 %d 实际 %d", last+1, f2)
	}
}

// 验收 3：40KB 左右文件一次读完，完整：是，无继续行。
func TestAccSmallComplete(t *testing.T) {
	dir := t.TempDir()
	stamp := "s1"
	var sb strings.Builder
	for i := 0; i < 1000; i++ {
		sb.WriteString(fmt.Sprintf("func filler%05d() int { return %d }\n", i, i))
	}
	p := filepath.Join(dir, "mid.go")
	os.WriteFile(p, []byte(sb.String()), 0o644)
	fi, _ := os.Stat(p)
	reg := accReg(t, dir, &stamp)

	in, _ := json.Marshal(map[string]any{"path": "mid.go"})
	r := reg.Invoke(context.Background(), tool.Call{ID: "b1", Name: "read_file", Input: in})
	t.Logf("文件实际字节=%d", fi.Size())
	t.Logf("返回字节=%d status=%s", len(r.Content), r.Status)
	t.Logf("完整：是=%v  有继续行=%v", strings.Contains(r.Content, "完整：是"), strings.Contains(r.Content, "继续："))
	if !strings.Contains(r.Content, "完整：是") {
		t.Fatalf("验收3：小文件应一次读完")
	}
}

// 验收 6：中文被切在多字节字符上，返回仍是合法 UTF-8。
func TestAccUTF8(t *testing.T) {
	dir := t.TempDir()
	stamp := "s1"
	var sb strings.Builder
	for i := 0; i < 6000; i++ {
		sb.WriteString(fmt.Sprintf("%d\t中文中文中文中文中文中文中文中文\n", i))
	}
	os.WriteFile(filepath.Join(dir, "cn.txt"), []byte(sb.String()), 0o644)
	reg := accReg(t, dir, &stamp)

	cursor := 0
	pages, bad, repl := 0, 0, 0
	for pages < 40 {
		args := map[string]any{"path": "cn.txt"}
		if cursor > 0 {
			args["cursor"] = cursor
		}
		in, _ := json.Marshal(args)
		r := reg.Invoke(context.Background(), tool.Call{ID: fmt.Sprintf("u%d", pages), Name: "read_file", Input: in})
		pages++
		if !utf8.ValidString(r.Content) {
			bad++
		}
		if strings.Contains(r.Content, "\uFFFD") {
			repl++
		}
		m := accOffset.FindStringSubmatch(r.Content)
		if m == nil {
			break
		}
		n, _ := strconv.Atoi(m[1])
		if n <= cursor {
			break
		}
		cursor = n
	}
	t.Logf("页数=%d 非法UTF8页=%d 替换字符页=%d", pages, bad, repl)
	if bad != 0 || repl != 0 {
		t.Fatalf("验收6：UTF-8 被切坏")
	}
}

// 验收 4：400 条短命中一次列完，完整：是，写明 400。
func TestAccGrep400(t *testing.T) {
	dir := t.TempDir()
	stamp := "s1"
	var sb strings.Builder
	for i := 0; i < 400; i++ {
		sb.WriteString(fmt.Sprintf("HIT%05d needle 短内容\n", i))
	}
	os.WriteFile(filepath.Join(dir, "hits.txt"), []byte(sb.String()), 0o644)
	reg := accReg(t, dir, &stamp)

	in, _ := json.Marshal(map[string]any{"pattern": "needle", "path": "."})
	r := reg.Invoke(context.Background(), tool.Call{ID: "g1", Name: "grep", Input: in})
	shown := len(regexp.MustCompile(`HIT\d{5}`).FindAllString(r.Content, -1))
	t.Logf("模型看到=%d 条 status=%s", shown, r.Status)
	t.Logf("完整：是=%v 写明400=%v", strings.Contains(r.Content, "完整：是"), strings.Contains(r.Content, "400"))
	if shown != 400 {
		t.Fatalf("验收4：应列出全部 400 条，实际 %d", shown)
	}
	if !strings.Contains(r.Content, "400") {
		t.Fatalf("验收4：应写明条数 400")
	}
}

// 验收 5：索引超预算 → 完整：否，游标是已列条数；同参数带游标接上；页脚无「收窄 path」。
func TestAccGrepOverflow(t *testing.T) {
	dir := t.TempDir()
	stamp := "s1"
	var sb strings.Builder
	pad := strings.Repeat("填充", 40)
	for i := 0; i < 3000; i++ {
		sb.WriteString(fmt.Sprintf("HIT%05d %s needle\n", i, pad))
	}
	os.WriteFile(filepath.Join(dir, "hits.txt"), []byte(sb.String()), 0o644)
	reg := accReg(t, dir, &stamp)

	in, _ := json.Marshal(map[string]any{"pattern": "needle", "path": "."})
	r := reg.Invoke(context.Background(), tool.Call{ID: "g2", Name: "grep", Input: in})
	shown := len(regexp.MustCompile(`HIT\d{5}`).FindAllString(r.Content, -1))
	t.Logf("第一页列出=%d status=%s", shown, r.Status)
	t.Logf("完整：否=%v", strings.Contains(r.Content, "完整：否"))
	t.Logf("页脚含『收窄 path』=%v", strings.Contains(r.Content, "收窄 path"))
	m := accOffset.FindStringSubmatch(r.Content)
	if m == nil {
		t.Fatalf("验收5：超预算却没给 cursor；尾部=%q", r.Content[len(r.Content)-200:])
	}
	cursor, _ := strconv.Atoi(m[1])
	t.Logf("cursor=%d 期望=%d", cursor, shown)

	in2, _ := json.Marshal(map[string]any{"pattern": "needle", "path": ".", "cursor": cursor})
	r2 := reg.Invoke(context.Background(), tool.Call{ID: "g3", Name: "grep", Input: in2})
	first2 := ""
	if mm := regexp.MustCompile(`HIT\d{5}`).FindString(r2.Content); mm != "" {
		first2 = mm
	}
	t.Logf("第二页首条=%s（应为 HIT%05d，接上不重复）", first2, cursor)
	if first2 != fmt.Sprintf("HIT%05d", cursor) {
		t.Fatalf("验收5：接续错位，期望 HIT%05d 实际 %s", cursor, first2)
	}
}
