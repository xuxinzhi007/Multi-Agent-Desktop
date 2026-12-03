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

// 验收 2（全量）：read_file 用 cursor 一路翻到底，覆盖 1..N 无缺口无重复。
func TestAccSpanFullWalk(t *testing.T) {
	dir := t.TempDir()
	stamp := "s1"
	var sb strings.Builder
	const total = 5000
	for i := 0; i < total; i++ {
		sb.WriteString(fmt.Sprintf("行%05d 中文内容 abcdefghijklmnopqrstuvwxyz\n", i))
	}
	os.WriteFile(filepath.Join(dir, "big.go"), []byte(sb.String()), 0o644)
	reg := accReg(t, dir, &stamp)

	numRe := regexp.MustCompile(`(?m)^\s+(\d+)\t`)
	seen := map[int]bool{}
	cursor, pages := 0, 0
	for pages < 60 {
		args := map[string]any{"path": "big.go"}
		if cursor > 0 {
			args["cursor"] = cursor
		}
		in, _ := json.Marshal(args)
		r := reg.Invoke(context.Background(), tool.Call{ID: fmt.Sprintf("w%d", pages), Name: "read_file", Input: in})
		pages++
		for _, m := range numRe.FindAllStringSubmatch(r.Content, -1) {
			n, _ := strconv.Atoi(m[1])
			if n < 1 || n > total {
				t.Fatalf("越界行号 %d", n)
			}
			if seen[n] {
				t.Fatalf("验收2：行 %d 重复出现", n)
			}
			seen[n] = true
		}
		if !strings.Contains(r.Content, "完整：否") {
			break
		}
		m := accOffset.FindStringSubmatch(r.Content)
		if m == nil {
			t.Fatalf("未完却没 cursor")
		}
		n, _ := strconv.Atoi(m[1])
		if n <= cursor {
			t.Fatalf("cursor 没前进：%d -> %d", cursor, n)
		}
		cursor = n
	}
	t.Logf("页数=%d 覆盖行数=%d/%d", pages, len(seen), total)
	if len(seen) != total {
		t.Fatalf("验收2：缺口，只覆盖 %d/%d", len(seen), total)
	}
}

// 验收 5（全量）：grep 3000 条命中断言逐页接上，直到列完，条数守恒。
func TestAccGrepFullWalk(t *testing.T) {
	dir := t.TempDir()
	stamp := "s1"
	var sb strings.Builder
	pad := strings.Repeat("填充", 40)
	for i := 0; i < 3000; i++ {
		sb.WriteString(fmt.Sprintf("HIT%05d %s needle\n", i, pad))
	}
	os.WriteFile(filepath.Join(dir, "hits.txt"), []byte(sb.String()), 0o644)
	reg := accReg(t, dir, &stamp)

	hitRe := regexp.MustCompile(`HIT\d{5}`)
	seen := map[string]bool{}
	cursor, pages := 0, 0
	for pages < 80 {
		args := map[string]any{"pattern": "needle", "path": ".", "include": "*.txt"}
		if cursor > 0 {
			args["cursor"] = cursor
		}
		in, _ := json.Marshal(args)
		r := reg.Invoke(context.Background(), tool.Call{ID: fmt.Sprintf("gw%d", pages), Name: "grep", Input: in})
		pages++
		got := hitRe.FindAllString(r.Content, -1)
		for _, h := range got {
			if seen[h] {
				t.Fatalf("验收5：%s 重复", h)
			}
			seen[h] = true
		}
		if !strings.Contains(r.Content, "完整：否") {
			break
		}
		m := accOffset.FindStringSubmatch(r.Content)
		if m == nil {
			t.Fatalf("未完却没 cursor")
		}
		n, _ := strconv.Atoi(m[1])
		if n <= cursor {
			t.Fatalf("cursor 没前进 %d -> %d", cursor, n)
		}
		cursor = n
		_ = got
	}
	t.Logf("页数=%d 去重命中=%d/3000", pages, len(seen))
	if len(seen) != 3000 {
		t.Fatalf("验收5：缺口，只列 %d/3000", len(seen))
	}
}

// 验收 7：glob 游标按路径推进，走完不重不漏。
func TestAccGlobCursor(t *testing.T) {
	dir := t.TempDir()
	stamp := "s1"
	base := filepath.Join(dir, "many")
	os.MkdirAll(base, 0o755)
	const total = 600
	for i := 0; i < total; i++ {
		p := filepath.Join(base, fmt.Sprintf("f%04d.txt", i))
		os.WriteFile(p, []byte("x\n"), 0o644)
	}
	// 让输出撑过一页：加长文件名。
	reg := accReg(t, dir, &stamp)

	seen := map[string]bool{}
	cursor, pages := "", 0
	for pages < 40 {
		args := map[string]any{"pattern": "**/*.txt", "path": "many"}
		if cursor != "" {
			args["cursor"] = cursor
		}
		in, _ := json.Marshal(args)
		r := reg.Invoke(context.Background(), tool.Call{ID: fmt.Sprintf("c%d", pages), Name: "glob", Input: in})
		pages++
		for _, line := range strings.Split(r.Content, "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "范围：") || strings.HasPrefix(line, "覆盖：") ||
				strings.HasPrefix(line, "完整：") || strings.HasPrefix(line, "继续：") {
				continue
			}
			if !strings.HasSuffix(line, ".txt") {
				continue
			}
			if seen[line] {
				t.Fatalf("验收7：%s 重复", line)
			}
			seen[line] = true
		}
		if !strings.Contains(r.Content, "完整：否") {
			break
		}
		if mm := regexp.MustCompile(`cursor=(.+)$`).FindStringSubmatch(strings.TrimSpace(r.Content)); mm == nil {
			t.Fatalf("验收7：未完却没 cursor")
		} else {
			cursor = strings.TrimSpace(mm[1])
		}
	}
	t.Logf("页数=%d 去重路径=%d/%d", pages, len(seen), total)
	if len(seen) != total {
		t.Fatalf("验收7：缺口 %d 条，样本=%v", total-len(seen), sampleKeys(seen))
	}
}

func sampleKeys(m map[string]bool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
		if len(out) >= 3 {
			break
		}
	}
	sort.Strings(out)
	return out
}

// 验收 8：未扫完时同范围不带游标重扫会被拦。
func TestAccNoRestartMidScan(t *testing.T) {
	dir := t.TempDir()
	stamp := "s1"
	var sb strings.Builder
	pad := strings.Repeat("填充", 40)
	for i := 0; i < 3000; i++ {
		sb.WriteString(fmt.Sprintf("HIT%05d %s needle\n", i, pad))
	}
	os.WriteFile(filepath.Join(dir, "hits.txt"), []byte(sb.String()), 0o644)
	reg := accReg(t, dir, &stamp)

	in, _ := json.Marshal(map[string]any{"pattern": "needle", "path": ".", "include": "*.txt"})
	r := reg.Invoke(context.Background(), tool.Call{ID: "n1", Name: "grep", Input: in})
	if !strings.Contains(r.Content, "完整：否") {
		t.Fatalf("前置：第一次应未完")
	}
	r2 := reg.Invoke(context.Background(), tool.Call{ID: "n2", Name: "grep", Input: in})
	t.Logf("第二次不带游标 status=%s 内容=%q", r2.Status, firstLine(r2.Content))
	t.Logf("被拦=%v 给了cursor=%v", r2.Status == tool.StatusError, strings.Contains(r2.Content, "cursor="))
	if r2.Status != tool.StatusError || !strings.Contains(r2.Content, "cursor=") {
		t.Fatalf("验收8：没拦从头重扫")
	}
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// 验收 9：restore_observation 用 cursor 续读不重不漏。
func TestAccRestoreCursor(t *testing.T) {
	dir := t.TempDir()
	stamp := "s1"
	reg := accReg(t, dir, &stamp)
	obs := filepath.Join(dir, "obs", tool.ObservationsDir)
	os.MkdirAll(obs, 0o755)
	var sb strings.Builder
	const total = 4000
	for i := 0; i < total; i++ {
		sb.WriteString(fmt.Sprintf("原始行%05d 内容内容内容内容内容内容内容\n", i))
	}
	os.WriteFile(filepath.Join(obs, "c9.txt"), []byte(sb.String()), 0o644)

	numRe := regexp.MustCompile(`(?m)\t原始行(\d{5})`)
	seen := map[int]bool{}
	cursor, pages := 0, 0
	for pages < 40 {
		args := map[string]any{"call_id": "c9"}
		if cursor > 0 {
			args["cursor"] = cursor
		}
		in, _ := json.Marshal(args)
		r := reg.Invoke(context.Background(), tool.Call{ID: fmt.Sprintf("r%d", pages), Name: "restore_observation", Input: in})
		pages++
		for _, m := range numRe.FindAllStringSubmatch(r.Content, -1) {
			n, _ := strconv.Atoi(m[1])
			if seen[n] {
				t.Fatalf("验收9：行 %d 重复", n)
			}
			seen[n] = true
		}
		if !strings.Contains(r.Content, "完整：否") {
			break
		}
		m := accOffset.FindStringSubmatch(r.Content)
		if m == nil {
			t.Fatalf("验收9：未完却没 cursor")
		}
		n, _ := strconv.Atoi(m[1])
		if n <= cursor {
			t.Fatalf("验收9：cursor 没前进")
		}
		cursor = n
	}
	t.Logf("restore 页数=%d 覆盖=%d/%d", pages, len(seen), total)
	if len(seen) != total {
		t.Fatalf("验收9：缺口，覆盖 %d/%d", len(seen), total)
	}
}

// 验收 10：verify 同参数、工作区没变 → 重放；工作区变了 → 重跑。
func TestAccVerifyStamp(t *testing.T) {
	dir := t.TempDir()
	stamp := "v1"
	os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module probe\n\ngo 1.21\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "a.go"), []byte("package probe\n\nfunc A() int { return 1 }\n"), 0o644)
	reg := tool.NewRegistry()
	reg.WorktreeStamp = func() string { return stamp }
	reg.Register(&Verify{WorkDir: dir})

	in, _ := json.Marshal(map[string]any{"scope": "go"})
	r1 := reg.Invoke(context.Background(), tool.Call{ID: "v1a", Name: "verify", Input: in})
	t.Logf("第一次 status=%s 重放=%v", r1.Status, r1.Meta.Repeated || strings.Contains(r1.Content, "重放"))
	if r1.Status == tool.StatusError {
		body := r1.Content
		if len(body) > 300 {
			body = body[:300]
		}
		t.Fatalf("验收10：前置失败，verify 报错：%s", body)
	}

	r2 := reg.Invoke(context.Background(), tool.Call{ID: "v1b", Name: "verify", Input: in})
	replay := strings.Contains(r2.Content, "重放")
	t.Logf("工作区未变：重放=%v noProgress=%v", replay, r2.Meta.NoProgress)
	if !replay {
		t.Fatalf("验收10：同指纹应重放")
	}

	stamp = "v2"
	os.WriteFile(filepath.Join(dir, "a.go"), []byte("package probe\n\nfunc A() int { return 2 }\n"), 0o644)
	r3 := reg.Invoke(context.Background(), tool.Call{ID: "v1c", Name: "verify", Input: in})
	rerun := !strings.Contains(r3.Content, "重放")
	t.Logf("工作区已变：重跑=%v status=%s", rerun, r3.Status)
	if !rerun {
		t.Fatalf("验收10：指纹变了却没重跑")
	}
}
