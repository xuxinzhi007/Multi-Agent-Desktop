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

// 全维度验收：把「扫描类工具 + 一页预算 + 游标 + 工作区变化」放在一起考。
// 断言的是模型拿到的东西够不够用、准不准，不是某个工具单条 ok 不 ok。

const fullPage = tool.ContentPageBytes

func fullReg(t *testing.T, dir string, stamp *string) *tool.Registry {
	t.Helper()
	obs := filepath.Join(dir, "obs")
	if err := os.MkdirAll(obs, 0o755); err != nil {
		t.Fatal(err)
	}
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

// pageFooter 把一页拆成正文行和四行页脚。
type pageFooter struct {
	body     []string
	scope    string
	covered  string
	complete bool
	hasFull  bool // 出现了「完整：」这一行
	cont     string
	cursor   string
	status   tool.Status
	bytes    int
}

var fullCursorRe = regexp.MustCompile(`cursor=([^\s。，,]+)`)

func parsePage(res tool.Result) pageFooter {
	p := pageFooter{status: res.Status, bytes: len(res.Content)}
	for _, ln := range strings.Split(res.Content, "\n") {
		switch {
		case strings.HasPrefix(ln, "范围："):
			p.scope = strings.TrimPrefix(ln, "范围：")
		case strings.HasPrefix(ln, "覆盖："):
			p.covered = strings.TrimPrefix(ln, "覆盖：")
		case strings.HasPrefix(ln, "完整："):
			p.hasFull = true
			p.complete = strings.TrimPrefix(ln, "完整：") == "是"
		case strings.HasPrefix(ln, "继续："):
			p.cont = strings.TrimPrefix(ln, "继续：")
			if m := fullCursorRe.FindStringSubmatch(p.cont); m != nil {
				p.cursor = m[1]
			}
		default:
			if strings.TrimSpace(ln) != "" {
				p.body = append(p.body, ln)
			}
		}
	}
	return p
}

// walk 把一次扫描按游标翻到底。build 负责按游标造参数，pick 负责从正文抽标识。
// 返回所有抽到的标识（按出现顺序）和页数。
func walk(t *testing.T, name string, maxPages int, build func(cursor string) map[string]any, pick func([]string) []string) (ids []string, pages int) {
	t.Helper()
	dir := "" // 占位，实际由调用方闭包持有
	_ = dir
	return nil, 0
}

func toInt(t *testing.T, s string) int {
	t.Helper()
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		t.Fatalf("游标不是整数：%q", s)
	}
	return n
}

// ---------- read_file：连续原文、页大小、UTF-8、零缺口零重复 ----------

func TestFullReadFileWalk(t *testing.T) {
	dir := t.TempDir()
	stamp := "s1"
	const total = 6000
	var sb strings.Builder
	for i := 0; i < total; i++ {
		sb.WriteString(fmt.Sprintf("行%05d 中文内容 abcdefghijklmnopqrstuvwxyz 尾巴\n", i))
	}
	os.WriteFile(filepath.Join(dir, "big.go"), []byte(sb.String()), 0o644)
	reg := fullReg(t, dir, &stamp)

	numRe := regexp.MustCompile(`(?m)^\s*(\d+)\t`)
	seen := map[int]bool{}
	cursor, pages := 0, 0
	order := []int{}
	for pages < 60 {
		args := map[string]any{"path": "big.go"}
		if cursor > 0 {
			args["cursor"] = cursor
		}
		in, _ := json.Marshal(args)
		r := reg.Invoke(context.Background(), tool.Call{ID: fmt.Sprintf("rf%d", pages), Name: "read_file", Input: in})
		pages++
		p := parsePage(r)

		if p.bytes > fullPage {
			t.Fatalf("第 %d 页 %d 字节，超出一页预算 %d", pages, p.bytes, fullPage)
		}
		if !utf8.ValidString(r.Content) || strings.Contains(r.Content, "\uFFFD") {
			t.Fatalf("第 %d 页 UTF-8 被切坏", pages)
		}
		// 页脚必须完整出现，不能因为裁剪把四行挤掉。
		if !p.hasFull {
			t.Fatalf("第 %d 页没有「完整：」页脚；尾=%q", pages, tailOf(r.Content, 200))
		}
		for _, m := range numRe.FindAllStringSubmatch(r.Content, -1) {
			n := toInt(t, m[1])
			if n < 1 || n > total {
				t.Fatalf("第 %d 页出现越界行号 %d", pages, n)
			}
			if seen[n] {
				t.Fatalf("行 %d 在整条游标路径上出现了两次", n)
			}
			seen[n] = true
			order = append(order, n)
		}
		if p.complete {
			break
		}
		if p.cursor == "" {
			t.Fatalf("第 %d 页未完却没给 cursor", pages)
		}
		next := toInt(t, p.cursor)
		if next <= cursor {
			t.Fatalf("cursor 没前进：%d -> %d", cursor, next)
		}
		if r.Status != tool.StatusTruncated {
			t.Fatalf("第 %d 页未完但 status=%s，应该是 truncated", pages, r.Status)
		}
		cursor = next
	}

	if len(seen) != total {
		t.Fatalf("覆盖不全：%d/%d 行", len(seen), total)
	}
	// 顺序必须是严格递增的连续行号，否则模型会读到重复/跳行。
	for i := 1; i < len(order); i++ {
		if order[i] != order[i-1]+1 {
			t.Fatalf("行序断裂：第 %d 个是 %d，前一个是 %d", i, order[i], order[i-1])
		}
	}
	if order[0] != 1 || order[len(order)-1] != total {
		t.Fatalf("起止不对：%d..%d", order[0], order[len(order)-1])
	}
	t.Logf("read_file：%d 页，覆盖 %d/%d 行，页大小上限内，UTF-8 全合法", pages, len(seen), total)
}

// ---------- grep：命中分页、零重复、命中总数守恒 ----------

func TestFullGrepWalk(t *testing.T) {
	dir := t.TempDir()
	stamp := "s1"
	const (
		files = 400
		per   = 8 // 总共 3200 条命中
	)
	pad := strings.Repeat("填充", 40)
	os.MkdirAll(filepath.Join(dir, "src"), 0o755)
	for i := 0; i < files; i++ {
		var fb strings.Builder
		fmt.Fprintf(&fb, "package src\n\n// %s\n", pad)
		for j := 0; j < per; j++ {
			fmt.Fprintf(&fb, "var V%03d_%d = needle%d\n", i, j, i*per+j)
		}
		os.WriteFile(filepath.Join(dir, "src", fmt.Sprintf("f%03d.go", i)), []byte(fb.String()), 0o644)
	}
	reg := fullReg(t, dir, &stamp)

	hitRe := regexp.MustCompile(`needle(\d+)`)
	seen := map[string]bool{}
	cursor, pages := 0, 0
	for pages < 80 {
		args := map[string]any{"pattern": "needle", "path": "src", "regex": true}
		if cursor > 0 {
			args["cursor"] = cursor
		}
		in, _ := json.Marshal(args)
		r := reg.Invoke(context.Background(), tool.Call{ID: fmt.Sprintf("gw%d", pages), Name: "grep", Input: in})
		pages++
		if r.Status == tool.StatusError {
			t.Fatalf("第 %d 页报错：%s", pages, headOf(r.Content, 200))
		}
		p := parsePage(r)
		if p.bytes > fullPage {
			t.Fatalf("第 %d 页 %d 字节，超一页预算", pages, p.bytes)
		}
		if !p.hasFull {
			t.Fatalf("第 %d 页缺页脚；尾=%q", pages, tailOf(r.Content, 200))
		}
		for _, m := range hitRe.FindAllStringSubmatch(r.Content, -1) {
			if seen[m[1]] {
				t.Fatalf("命中 needle%s 重复出现", m[1])
			}
			seen[m[1]] = true
		}
		if p.complete {
			break
		}
		if p.cursor == "" {
			t.Fatalf("第 %d 页未完却没 cursor", pages)
		}
		next := toInt(t, p.cursor)
		if next <= cursor {
			t.Fatalf("cursor 没前进 %d -> %d", cursor, next)
		}
		cursor = next
	}

	if len(seen) != files*per {
		t.Fatalf("命中不守恒：%d/%d", len(seen), files*per)
	}
	t.Logf("grep：%d 页，命中 %d/%d 条，无重复", pages, len(seen), files*per)
}

// ---------- glob：路径游标、零重复、全覆盖 ----------

func TestFullGlobWalk(t *testing.T) {
	dir := t.TempDir()
	stamp := "s1"
	const total = 2500
	base := filepath.Join(dir, "tree", "deep")
	os.MkdirAll(base, 0o755)
	for i := 0; i < total; i++ {
		p := filepath.Join(base, fmt.Sprintf("file_%05d_with_a_long_name.txt", i))
		os.WriteFile(p, []byte("x\n"), 0o644)
	}
	reg := fullReg(t, dir, &stamp)

	seen := map[string]bool{}
	cursor, pages := "", 0
	for pages < 40 {
		args := map[string]any{"pattern": "**/*.txt", "path": "tree"}
		if cursor != "" {
			args["cursor"] = cursor
		}
		in, _ := json.Marshal(args)
		r := reg.Invoke(context.Background(), tool.Call{ID: fmt.Sprintf("gl%d", pages), Name: "glob", Input: in})
		pages++
		p := parsePage(r)
		if p.bytes > fullPage {
			t.Fatalf("第 %d 页 %d 字节，超一页预算", pages, p.bytes)
		}
		if !p.hasFull {
			t.Fatalf("第 %d 页缺页脚；尾=%q", pages, tailOf(r.Content, 200))
		}
		for _, ln := range p.body {
			ln = strings.TrimSpace(ln)
			if !strings.HasSuffix(ln, ".txt") {
				continue
			}
			if seen[ln] {
				t.Fatalf("路径重复：%s", ln)
			}
			seen[ln] = true
		}
		if p.complete {
			break
		}
		if p.cursor == "" {
			t.Fatalf("第 %d 页未完却没给路径游标；继续行=%q", pages, p.cont)
		}
		if p.cursor <= cursor {
			t.Fatalf("路径游标没前进：%q -> %q", cursor, p.cursor)
		}
		cursor = p.cursor
	}
	if len(seen) != total {
		miss := []string{}
		for i := 0; i < total && len(miss) < 5; i++ {
			k := fmt.Sprintf("file_%05d_with_a_long_name.txt", i)
			found := false
			for s := range seen {
				if strings.HasSuffix(s, k) {
					found = true
					break
				}
			}
			if !found {
				miss = append(miss, k)
			}
		}
		t.Fatalf("glob 覆盖不全：%d/%d，缺例 %v", len(seen), total, miss)
	}
	t.Logf("glob：%d 页，覆盖 %d/%d 个路径，无重复", pages, len(seen), total)
}

// ---------- repo_map：页大小、翻页全覆盖、被截声明必须如实报告 ----------

func TestFullRepoMapPages(t *testing.T) {
	dir := t.TempDir()
	stamp := "s1"
	const files = 200
	base := filepath.Join(dir, "pkg")
	os.MkdirAll(base, 0o755)
	for i := 0; i < files; i++ {
		var fb strings.Builder
		fmt.Fprintf(&fb, "package pkg\n\n")
		for j := 0; j < 12; j++ {
			fmt.Fprintf(&fb, "func Fn%03d_%02d(a int) int { return a }\n", i, j)
		}
		os.WriteFile(filepath.Join(base, fmt.Sprintf("m%03d.go", i)), []byte(fb.String()), 0o644)
	}
	reg := fullReg(t, dir, &stamp)

	seenFile := map[string]bool{}
	cursor, pages := 0, 0
	for pages < 40 {
		args := map[string]any{"path": "pkg"}
		if cursor > 0 {
			args["cursor"] = cursor
		}
		in, _ := json.Marshal(args)
		r := reg.Invoke(context.Background(), tool.Call{ID: fmt.Sprintf("rm%d", pages), Name: "repo_map", Input: in})
		pages++
		p := parsePage(r)
		if p.bytes > fullPage {
			t.Fatalf("第 %d 页 %d 字节，超一页预算", pages, p.bytes)
		}
		if !p.hasFull {
			t.Fatalf("第 %d 页缺页脚；尾=%q", pages, tailOf(r.Content, 200))
		}
		for _, ln := range p.body {
			if m := regexp.MustCompile(`m(\d{3})\.go`).FindStringSubmatch(ln); m != nil {
				seenFile[m[1]] = true
			}
		}
		if p.complete {
			break
		}
		if p.cursor == "" {
			t.Fatalf("第 %d 页未完却没 cursor；继续行=%q", pages, p.cont)
		}
		next := toInt(t, p.cursor)
		if next <= cursor {
			t.Fatalf("游标没前进 %d -> %d", cursor, next)
		}
		cursor = next
	}
	if len(seenFile) != files {
		t.Fatalf("翻页后仍有文件没出现：%d/%d", len(seenFile), files)
	}
	if pages < 2 {
		t.Fatalf("样本不足以考翻页，只有 %d 页", pages)
	}
	t.Logf("repo_map：%d 页，出现全部 %d 个文件", pages, len(seenFile))
}

func TestFullRepoMapHonesty(t *testing.T) {
	dir := t.TempDir()
	stamp := "s1"
	const syms = 3000
	const defLine = 2417
	os.MkdirAll(filepath.Join(dir, "core"), 0o755)
	var sb strings.Builder
	sb.WriteString("package core\n")
	for i := 2; i <= syms; i++ {
		if i == defLine {
			sb.WriteString("func BuriedSymbol(a int) int { return a }\n")
			continue
		}
		sb.WriteString(fmt.Sprintf("func Helper%04d(a int) int { return a }\n", i))
	}
	os.WriteFile(filepath.Join(dir, "core", "one.go"), []byte(sb.String()), 0o644)
	reg := fullReg(t, dir, &stamp)

	in, _ := json.Marshal(map[string]any{"path": "core"})
	r := reg.Invoke(context.Background(), tool.Call{ID: "hon1", Name: "repo_map", Input: in})
	p := parsePage(r)

	if strings.Contains(r.Content, "BuriedSymbol") {
		t.Fatalf("前置不成立：目标符号不该出现在前 12 条里")
	}
	// 被每文件上限截掉的声明，必须明说，不能让模型以为清单完整了。
	if p.complete {
		t.Fatalf("静默截断：列了 12/3000 个声明却报「完整：是」；覆盖=%q", p.covered)
	}
	if !regexp.MustCompile(`\d+/\d+`).MatchString(p.covered) {
		t.Fatalf("覆盖行没报出「已列/总数」；覆盖=%q", p.covered)
	}
	if !strings.Contains(p.cont, "focus") {
		t.Fatalf("继续行没指向 focus/read_file；继续=%q", p.cont)
	}
	t.Logf("诚实降级：覆盖=%q 继续=%q", p.covered, p.cont)

	// 点名必须能把它捞出来。
	inF, _ := json.Marshal(map[string]any{"path": "core", "focus": "BuriedSymbol"})
	rf := reg.Invoke(context.Background(), tool.Call{ID: "hon2", Name: "repo_map", Input: inF})
	if !strings.Contains(rf.Content, "BuriedSymbol") {
		t.Fatalf("focus 点名了仍看不到；前 200 字节=%q", headOf(rf.Content, 200))
	}
}

// ---------- restore_observation：按游标续读原文 ----------

func TestFullRestoreWalk(t *testing.T) {
	dir := t.TempDir()
	stamp := "s1"
	reg := fullReg(t, dir, &stamp)
	obsDir := filepath.Join(dir, "obs", tool.ObservationsDir)
	os.MkdirAll(obsDir, 0o755)
	const total = 4000
	var sb strings.Builder
	for i := 0; i < total; i++ {
		sb.WriteString(fmt.Sprintf("原文行%05d 一段比较长的内容内容内容内容内容内容\n", i))
	}
	os.WriteFile(filepath.Join(obsDir, "obs1.txt"), []byte(sb.String()), 0o644)

	numRe := regexp.MustCompile(`(?m)\t?原文行(\d{5})`)
	seen := map[int]bool{}
	cursor, pages := 0, 0
	for pages < 40 {
		args := map[string]any{"call_id": "obs1"}
		if cursor > 0 {
			args["cursor"] = cursor
		}
		in, _ := json.Marshal(args)
		r := reg.Invoke(context.Background(), tool.Call{ID: fmt.Sprintf("ro%d", pages), Name: "restore_observation", Input: in})
		pages++
		if r.Status == tool.StatusError {
			t.Fatalf("第 %d 页报错：%s", pages, headOf(r.Content, 200))
		}
		p := parsePage(r)
		if p.bytes > fullPage {
			t.Fatalf("第 %d 页 %d 字节，超一页预算", pages, p.bytes)
		}
		for _, m := range numRe.FindAllStringSubmatch(r.Content, -1) {
			n := toInt(t, m[1])
			if seen[n] {
				t.Fatalf("原文行 %d 重复", n)
			}
			seen[n] = true
		}
		if p.complete {
			break
		}
		if p.cursor == "" {
			t.Fatalf("第 %d 页未完却没 cursor；继续=%q", pages, p.cont)
		}
		next := toInt(t, p.cursor)
		if next <= cursor {
			t.Fatalf("游标没前进")
		}
		cursor = next
	}
	if len(seen) != total {
		t.Fatalf("原文覆盖不全：%d/%d", len(seen), total)
	}
	t.Logf("restore_observation：%d 页，覆盖 %d/%d 行", pages, len(seen), total)
}

// ---------- 工作区变化：游标不能失效，不能跳行 ----------

func TestFullCursorSurvivesEdit(t *testing.T) {
	dir := t.TempDir()
	stamp := "s1"
	const total = 5000
	var sb strings.Builder
	for i := 0; i < total; i++ {
		sb.WriteString(fmt.Sprintf("行%05d 内容内容内容内容内容内容内容内容\n", i))
	}
	p := filepath.Join(dir, "big.go")
	os.WriteFile(p, []byte(sb.String()), 0o644)
	reg := fullReg(t, dir, &stamp)

	numRe := regexp.MustCompile(`(?m)^\s*(\d+)\t`)
	in, _ := json.Marshal(map[string]any{"path": "big.go"})
	r1 := reg.Invoke(context.Background(), tool.Call{ID: "e1", Name: "read_file", Input: in})
	p1 := parsePage(r1)
	if p1.complete {
		t.Fatalf("前置不成立：第一页就读完了，考不到续读")
	}
	seen := map[int]bool{}
	last := 0
	for _, m := range numRe.FindAllStringSubmatch(r1.Content, -1) {
		n := toInt(t, m[1])
		seen[n] = true
		if n > last {
			last = n
		}
	}
	cursor := toInt(t, p1.cursor)
	if cursor != last {
		t.Fatalf("游标应等于最后一行行号 %d，实际 %d", last, cursor)
	}

	// 人在这期间改了文件：末尾追加。指纹必须跟着变。
	sb.WriteString("追加行 APPENDED 内容\n")
	os.WriteFile(p, []byte(sb.String()), 0o644)
	stamp = "s2"

	// 从改文件前的游标接着读到底。每一页只读一次，行号不许重复。
	cur := cursor
	for page := 0; page < 20; page++ {
		a := map[string]any{"path": "big.go", "cursor": cur}
		ai, _ := json.Marshal(a)
		rr := reg.Invoke(context.Background(), tool.Call{ID: fmt.Sprintf("e%d", 2+page), Name: "read_file", Input: ai})
		pp := parsePage(rr)
		if pp.bytes > fullPage {
			t.Fatalf("改文件后第 %d 页 %d 字节，超一页预算", page+1, pp.bytes)
		}
		for _, m := range numRe.FindAllStringSubmatch(rr.Content, -1) {
			n := toInt(t, m[1])
			if seen[n] {
				t.Fatalf("改文件后第 %d 页出现重复行 %d（游标失效）", page+1, n)
			}
			seen[n] = true
		}
		if pp.complete {
			break
		}
		if pp.cursor == "" {
			t.Fatalf("第 %d 页未完却没 cursor", page+1)
		}
		next := toInt(t, pp.cursor)
		if next <= cur {
			t.Fatalf("游标没前进 %d -> %d", cur, next)
		}
		cur = next
	}
	// 中途改了文件，追加的那一行也必须能被读到。
	if !seenContainsLine(t, dir, "APPENDED", seen) {
		t.Fatalf("改文件后追加的内容始终没被读到，覆盖 %d 行", len(seen))
	}
	t.Logf("改文件后仍能从 cursor=%d 续读，无重复无跳行，覆盖 %d 行", cursor, len(seen))
}

func seenContainsLine(t *testing.T, dir, needle string, seen map[int]bool) bool {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "big.go"))
	if err != nil {
		return false
	}
	lines := strings.Split(string(b), "\n")
	for i, ln := range lines {
		if strings.Contains(ln, needle) && seen[i+1] {
			return true
		}
	}
	return false
}

// ---------- 工作区变化：清单类翻页要如实说「重扫了」 ----------

func TestFullRescanFlagOnChange(t *testing.T) {
	dir := t.TempDir()
	stamp := "s1"
	// 命中行本身要够多，才能撑过一页（页预算 48KB）。
	// 每条命中约 40 字节，2000 条约 80KB，必然要翻页。
	const files = 2000
	base := filepath.Join(dir, "many")
	os.MkdirAll(base, 0o755)
	pad := strings.Repeat("说明", 100)
	for i := 0; i < files; i++ {
		body := fmt.Sprintf("package many\n\n// %s\nvar X%04d = needle\n", pad, i)
		os.WriteFile(filepath.Join(base, fmt.Sprintf("m%04d.go", i)), []byte(body), 0o644)
	}
	reg := fullReg(t, dir, &stamp)

	in, _ := json.Marshal(map[string]any{"pattern": "needle", "path": "many"})
	r1 := reg.Invoke(context.Background(), tool.Call{ID: "rs1", Name: "grep", Input: in})
	p1 := parsePage(r1)
	if p1.complete || p1.cursor == "" {
		t.Fatalf("前置不成立：没有翻页的余地（complete=%v cursor=%q）", p1.complete, p1.cursor)
	}

	// 翻页途中新增一个会排在前面的文件：跳过条数已不对应原序列。
	os.WriteFile(filepath.Join(base, "a0000.go"),
		[]byte("package many\n\nvar NEW = needle\n"), 0o644)
	stamp = "s2"

	cur, _ := strconv.Atoi(p1.cursor)
	in2, _ := json.Marshal(map[string]any{"pattern": "needle", "path": "many", "cursor": cur})
	r2 := reg.Invoke(context.Background(), tool.Call{ID: "rs2", Name: "grep", Input: in2})
	p2 := parsePage(r2)

	// 契约：换了工作区还带旧游标，必须告诉模型这是重扫、跳过了多少。
	if !strings.Contains(p2.covered, "重扫") && !strings.Contains(p2.cont, "重扫") {
		t.Fatalf("工作区变了却没说重扫；覆盖=%q 继续=%q", p2.covered, p2.cont)
	}
	newSeen := strings.Contains(r2.Content, "a0000.go")
	t.Logf("重扫提示：覆盖=%q；新增文件本页可见=%v", p2.covered, newSeen)
}

// ---------- 从头重扫：必须被拦住并给出游标 ----------

func TestFullNoRestartMidScan(t *testing.T) {
	dir := t.TempDir()
	stamp := "s1"
	// 路径要足够多、足够长，才能超过一页（48KB）。每行约 40 字节。
	const files = 2500
	base := filepath.Join(dir, "many")
	os.MkdirAll(base, 0o755)
	for i := 0; i < files; i++ {
		os.WriteFile(filepath.Join(base, fmt.Sprintf("file_%05d_with_a_long_name.txt", i)), []byte("x\n"), 0o644)
	}
	reg := fullReg(t, dir, &stamp)

	in, _ := json.Marshal(map[string]any{"pattern": "**/*.txt", "path": "many"})
	r1 := reg.Invoke(context.Background(), tool.Call{ID: "nr1", Name: "glob", Input: in})
	p1 := parsePage(r1)
	if p1.complete {
		t.Skip("样本不足以产生未完成状态")
	}

	r2 := reg.Invoke(context.Background(), tool.Call{ID: "nr2", Name: "glob", Input: in})
	if r2.Status != tool.StatusError {
		t.Fatalf("不带游标从头重扫居然成功了；状态=%s 头=%q", r2.Status, firstLine(r2.Content))
	}
	if !strings.Contains(r2.Content, "cursor=") {
		t.Fatalf("拦截了却没告诉模型该带什么游标：%q", firstLine(r2.Content))
	}
	if !r2.Meta.NoProgress {
		t.Fatalf("重扫拦截应标 NoProgress，否则循环会当成有进展")
	}
	t.Logf("拦截文案：%q", firstLine(r2.Content))
}
