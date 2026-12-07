package inspect

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"go/format"
	"go/parser"
	"go/scanner"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Scan 在本进程里检查一个项目目录，不读 GoLand 导出。
// 有 go.mod 就跑 go vet，有 tsconfig 就跑 tsc。其余分类直接读文件。
func Scan(root string) (Report, error) {
	root = filepath.Clean(root)
	st, err := os.Stat(root)
	if err != nil || !st.IsDir() {
		return Report{}, errors.New("没有这个项目目录")
	}
	var notes []note
	var ran []string
	seenRun := map[string]bool{}
	addRun := func(k string) {
		if k == "" || seenRun[k] {
			return
		}
		seenRun[k] = true
		ran = append(ran, k)
	}
	if fileExists(filepath.Join(root, "go.mod")) {
		addRun("Go")
		notes = append(notes, checkGo(root)...)
	}
	if ts := tsconfig(root); ts != "" {
		addRun("JavaScript 和 TypeScript")
		notes = append(notes, checkTS(root, ts)...)
	}
	fileNotes, kinds := walkFiles(root)
	notes = append(notes, fileNotes...)
	for _, k := range kinds {
		addRun(k)
	}
	rep := reportFrom(root, notes)
	rep.Title = "项目检查"
	if len(ran) == 0 {
		rep.Summary = "这个目录里没有可检查的项目文件"
	} else {
		rep.Summary = "已检查 " + strings.Join(ran, "、")
	}
	return rep, nil
}

type note struct {
	cat, insp, sev, msg, path string
	line                      int
}

func reportFrom(root string, notes []note) Report {
	hits := map[string]*hit{}
	typos := 0
	for i, n := range notes {
		if n.sev == "typo" {
			typos++
			if typos > 80 {
				continue
			}
		}
		if n.line < 1 {
			n.line = 1
		}
		key := n.path + "\x00" + itoa(n.line) + "\x00" + n.msg
		if prev, ok := hits[key]; ok {
			if rank(n.sev) > rank(prev.sev) {
				prev.sev = n.sev
			}
			continue
		}
		hits[key] = &hit{
			cat: n.cat, insp: n.insp, sev: n.sev, msg: n.msg, path: n.path, line: n.line, ord: i,
		}
	}
	rep := Report{Root: root}
	assemble(&rep, hits)
	if rep.Categories == nil {
		rep.Categories = []Category{}
	}
	if typos > 80 {
		rep.Truncated = true
		rep.Typos += typos - 80
	}
	return rep
}

func checkGo(root string) []note {
	var out []note
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "vet", "./...")
	cmd.Dir = root
	raw, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return []note{{cat: "Go", insp: "go vet", sev: "warning", msg: "go vet 没有在时限内跑完", path: "go.mod", line: 1}}
	}
	out = append(out, parseGoDiag(root, raw)...)
	if err != nil && len(out) == 0 && len(bytes.TrimSpace(raw)) > 0 {
		msg := string(bytes.TrimSpace(raw))
		if len(msg) > 180 {
			msg = msg[:180]
		}
		out = append(out, note{cat: "Go", insp: "go vet", sev: "warning", msg: msg, path: "go.mod", line: 1})
	}
	return out
}

var goDiagRe = regexp.MustCompile(`(?m)^(.+\.go):(\d+):\d+:\s*(.+)$`)

func parseGoDiag(root string, raw []byte) []note {
	var out []note
	for _, m := range goDiagRe.FindAllStringSubmatch(string(raw), -1) {
		p := m[1]
		if filepath.IsAbs(p) {
			if rel, err := filepath.Rel(root, p); err == nil {
				p = rel
			}
		}
		p = filepath.ToSlash(strings.TrimPrefix(p, "./"))
		msg := strings.TrimSpace(m[3])
		sev := "warning"
		if strings.Contains(msg, "syntax") || strings.HasPrefix(msg, "expected") {
			sev = "syntax"
		}
		out = append(out, note{cat: "Go", insp: "go vet", sev: sev, msg: msg, path: p, line: atoi(m[2])})
	}
	return out
}

func tsconfig(root string) string {
	for _, name := range []string{"tsconfig.app.json", "tsconfig.json"} {
		if fileExists(filepath.Join(root, name)) {
			return name
		}
	}
	return ""
}

func checkTS(root, cfg string) []note {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "npx", "--no-install", "tsc", "-p", cfg, "--noEmit", "--pretty", "false")
	cmd.Dir = root
	raw, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return []note{{cat: "JavaScript 和 TypeScript", insp: "tsc", sev: "warning", msg: "tsc 没有在时限内跑完", path: cfg, line: 1}}
	}
	notes := parseTSDiag(raw)
	if err != nil && len(notes) == 0 {
		msg := strings.TrimSpace(string(raw))
		if msg == "" {
			msg = "tsc 没有跑起来"
		}
		if len(msg) > 180 {
			msg = msg[:180]
		}
		notes = append(notes, note{cat: "JavaScript 和 TypeScript", insp: "tsc", sev: "warning", msg: msg, path: cfg, line: 1})
	}
	return notes
}

var tsDiagRe = regexp.MustCompile(`(?m)^(.+?)\((\d+),\d+\):\s*(error|warning)\s+\S+:\s*(.+)$`)

func parseTSDiag(raw []byte) []note {
	var out []note
	for _, m := range tsDiagRe.FindAllStringSubmatch(string(raw), -1) {
		sev := "error"
		if m[3] == "warning" {
			sev = "warning"
		}
		out = append(out, note{
			cat: "JavaScript 和 TypeScript", insp: "tsc", sev: sev,
			msg: strings.TrimSpace(m[4]), path: filepath.ToSlash(m[1]), line: atoi(m[2]),
		})
	}
	return out
}

func walkFiles(root string) ([]note, []string) {
	var notes []note
	seen := map[string]bool{}
	cssDefs := map[string]bool{}
	var cssFiles []string
	n := 0
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "vendor", "dist", "build", ".inspect":
				return filepath.SkipDir
			}
			return nil
		}
		n++
		if n > 4000 {
			return filepath.SkipAll
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		ext := strings.ToLower(filepath.Ext(path))
		switch ext {
		case ".go", ".json", ".css", ".md", ".yml", ".yaml", ".ts", ".tsx", ".js", ".jsx", ".env":
		default:
			if !strings.Contains(rel, ".github/workflows/") {
				return nil
			}
		}
		b, err := os.ReadFile(path)
		if err != nil || len(b) > 1<<20 {
			return nil
		}
		switch ext {
		case ".go":
			seen["Go"] = true
			notes = append(notes, checkGoFile(rel, b)...)
		case ".json":
			if strings.HasSuffix(rel, "package-lock.json") || strings.HasSuffix(rel, "-lock.json") {
				return nil
			}
			seen["JSON 和 JSON5"] = true
			if nte := checkJSON(rel, b); nte != nil {
				notes = append(notes, *nte)
			}
		case ".css":
			seen["CSS"] = true
			cssFiles = append(cssFiles, rel)
			notes = append(notes, checkCSSSyntax(rel, string(b))...)
			for _, name := range cssDefRe.FindAllStringSubmatch(string(b), -1) {
				cssDefs[name[1]] = true
			}
		case ".md":
			seen["Markdown"] = true
			seen["校对"] = true
			notes = append(notes, checkMarkdown(root, rel, string(b))...)
		case ".yml", ".yaml":
			if strings.HasPrefix(rel, ".github/workflows/") {
				seen["GitHub 操作"] = true
				if nte := checkWorkflow(rel, string(b)); nte != nil {
					notes = append(notes, *nte)
				}
			}
		}
		if ext == ".go" || ext == ".ts" || ext == ".tsx" || ext == ".js" || ext == ".jsx" || ext == ".env" || ext == ".yml" || ext == ".yaml" {
			if nte := checkSecret(rel, b); nte != nil {
				seen["安全性"] = true
				notes = append(notes, *nte)
			}
		}
		return nil
	})
	for _, rel := range cssFiles {
		b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			continue
		}
		for _, name := range cssUseRe.FindAllStringSubmatch(string(b), -1) {
			if cssDefs[name[1]] {
				continue
			}
			line := lineOf(string(b), name[0])
			notes = append(notes, note{
				cat: "CSS", insp: "自定义属性", sev: "warning",
				msg: "用了没有定义的 --" + name[1], path: rel, line: line,
			})
		}
	}
	var kinds []string
	for _, k := range []string{"Go", "JSON 和 JSON5", "CSS", "Markdown", "校对", "GitHub 操作", "安全性"} {
		if seen[k] {
			kinds = append(kinds, k)
		}
	}
	return notes, kinds
}

func checkGoFile(rel string, src []byte) []note {
	fset := token.NewFileSet()
	_, err := parser.ParseFile(fset, rel, src, parser.ParseComments)
	if err != nil {
		line, msg := 1, err.Error()
		var el scanner.ErrorList
		if errors.As(err, &el) && len(el) > 0 {
			line = el[0].Pos.Line
			msg = el[0].Msg
		}
		return []note{{cat: "Go", insp: "语法", sev: "syntax", msg: msg, path: rel, line: line}}
	}
	formatted, err := format.Source(src)
	if err != nil || bytes.Equal(formatted, src) {
		return nil
	}
	line := firstDiffLine(src, formatted)
	return []note{{
		cat: "Go", insp: "gofmt", sev: "weak",
		msg: "gofmt 会改这个文件，第一处不同在第 " + itoa(line) + " 行", path: rel, line: line,
	}}
}

// firstDiffLine 逐行比对两份源码，返回第一处不同的行号（从 1 开始）。
// 只差在行数上时，返回多出来的那一行。
func firstDiffLine(got, want []byte) int {
	a := bytes.Split(got, []byte("\n"))
	b := bytes.Split(want, []byte("\n"))
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	for i := 0; i < n; i++ {
		if !bytes.Equal(a[i], b[i]) {
			return i + 1
		}
	}
	return n + 1
}

func checkJSON(rel string, src []byte) *note {
	body := src
	if allowsJSONComments(rel) {
		body = stripJSONComments(src)
	}
	var v any
	err := json.Unmarshal(body, &v)
	if err == nil {
		return nil
	}
	line := 1
	var se *json.SyntaxError
	if errors.As(err, &se) && se.Offset > 0 {
		line = 1 + bytes.Count(body[:se.Offset], []byte("\n"))
	}
	return &note{cat: "JSON 和 JSON5", insp: "语法", sev: "syntax", msg: err.Error(), path: rel, line: line}
}

// allowsJSONComments 只放宽 TypeScript 那一系自己的配置文件。
// tsconfig.json / tsconfig.app.json 这类文件按官方 schema 就允许注释，
// 拿严格 JSON 去解会把本来合法的文件报成语法错误。
func allowsJSONComments(rel string) bool {
	base := rel
	if i := strings.LastIndex(base, "/"); i >= 0 {
		base = base[i+1:]
	}
	if !strings.HasSuffix(base, ".json") {
		return false
	}
	name := strings.TrimSuffix(base, ".json")
	return name == "tsconfig" || name == "jsconfig" || strings.HasPrefix(name, "tsconfig.")
}

// stripJSONComments 把 // 和 /* */ 注释改成空格，换行保留，
// 这样字节偏移和行号仍然对得上原文件，报错行不会跑偏。
func stripJSONComments(src []byte) []byte {
	out := append([]byte(nil), src...)
	inStr, esc := false, false
	for i := 0; i < len(out); {
		c := out[i]
		if inStr {
			switch {
			case esc:
				esc = false
			case c == '\\':
				esc = true
			case c == '"':
				inStr = false
			}
			i++
			continue
		}
		if c == '"' {
			inStr = true
			i++
			continue
		}
		if c == '/' && i+1 < len(out) && out[i+1] == '/' {
			for i < len(out) && out[i] != '\n' {
				out[i] = ' '
				i++
			}
			continue
		}
		if c == '/' && i+1 < len(out) && out[i+1] == '*' {
			out[i], out[i+1] = ' ', ' '
			i += 2
			for i < len(out) {
				if out[i] == '*' && i+1 < len(out) && out[i+1] == '/' {
					out[i], out[i+1] = ' ', ' '
					i += 2
					break
				}
				if out[i] != '\n' {
					out[i] = ' '
				}
				i++
			}
			continue
		}
		i++
	}
	return out
}

var (
	cssDefRe = regexp.MustCompile(`--([A-Za-z0-9_-]+)\s*:`)
	cssUseRe = regexp.MustCompile(`var\(\s*--([A-Za-z0-9_-]+)`)
)

func checkCSSSyntax(rel, body string) []note {
	depth := 0
	line := 1
	bad := 0
	for _, r := range body {
		if r == '\n' {
			line++
		}
		switch r {
		case '{':
			depth++
		case '}':
			depth--
			if depth < 0 {
				bad = line
				depth = 0
			}
		}
	}
	if bad > 0 {
		return []note{{cat: "CSS", insp: "语法", sev: "syntax", msg: "花括号对不上", path: rel, line: bad}}
	}
	if depth > 0 {
		return []note{{cat: "CSS", insp: "语法", sev: "syntax", msg: "花括号没有闭合", path: rel, line: line}}
	}
	return nil
}

var mdLinkRe = regexp.MustCompile(`\[[^\]]+\]\(([^)\s]+)\)`)

func checkMarkdown(root, rel, body string) []note {
	var out []note
	fence := 0
	fenceLine := 1
	line := 1
	for _, r := range body {
		if r == '\n' {
			line++
		}
	}
	lines := strings.Split(body, "\n")
	for i, ln := range lines {
		if strings.HasPrefix(strings.TrimSpace(ln), "```") {
			fence++
			fenceLine = i + 1
		}
		if strings.Contains(ln, "的的") || strings.Contains(ln, "了了") {
			out = append(out, note{cat: "校对", insp: "重复用词", sev: "typo", msg: "这句话里有叠在一起的虚词", path: rel, line: i + 1})
		}
	}
	if fence%2 == 1 {
		out = append(out, note{cat: "Markdown", insp: "代码围栏", sev: "syntax", msg: "代码围栏没有闭合", path: rel, line: fenceLine})
	}
	dir := filepath.Dir(filepath.Join(root, filepath.FromSlash(rel)))
	for _, m := range mdLinkRe.FindAllStringSubmatch(body, -1) {
		target := m[1]
		if strings.Contains(target, "://") || strings.HasPrefix(target, "#") || strings.HasPrefix(target, "mailto:") {
			continue
		}
		target = strings.SplitN(target, "#", 2)[0]
		if target == "" {
			continue
		}
		abs := filepath.Join(dir, filepath.FromSlash(target))
		if _, err := os.Stat(abs); err != nil {
			out = append(out, note{cat: "Markdown", insp: "链接", sev: "warning", msg: "链接的文件不存在：" + target, path: rel, line: lineOf(body, m[0])})
		}
	}
	_ = line
	return out
}

func checkWorkflow(rel, body string) *note {
	if strings.Contains(body, "\non:") || strings.HasPrefix(body, "on:") || strings.Contains(body, "\njobs:") || strings.HasPrefix(body, "jobs:") {
		return nil
	}
	return &note{cat: "GitHub 操作", insp: "工作流", sev: "warning", msg: "工作流里没有 on 或 jobs", path: rel, line: 1}
}

var secretRes = []*regexp.Regexp{
	regexp.MustCompile(`-----BEGIN (?:RSA |OPENSSH |EC )?PRIVATE KEY-----`),
	regexp.MustCompile(`AKIA[0-9A-Z]{16}`),
}

func checkSecret(rel string, src []byte) *note {
	if isFixturePath(rel) {
		return nil
	}
	s := string(src)
	for _, re := range secretRes {
		if loc := re.FindStringIndex(s); loc != nil {
			return &note{
				cat: "安全性", insp: "密钥", sev: "warning",
				msg: "文件里有像密钥的内容", path: rel, line: 1 + bytes.Count(src[:loc[0]], []byte("\n")),
			}
		}
	}
	return nil
}

// isFixturePath 认测试夹具：_test.go 和 testdata/ 里的文件。
// 那里的密钥字串是拿来测扫描器的，报出来只会盖掉真问题；
// 代价是粘贴进测试文件的真密钥也不会被这里看到，那种靠人工评审和仓库级扫描器援。
func isFixturePath(rel string) bool {
	base := rel
	if i := strings.LastIndex(rel, "/"); i >= 0 {
		base = rel[i+1:]
	}
	if strings.HasSuffix(base, "_test.go") {
		return true
	}
	return rel == "testdata" || strings.HasPrefix(rel, "testdata/") || strings.Contains(rel, "/testdata/")
}

func lineOf(body, frag string) int {
	i := strings.Index(body, frag)
	if i < 0 {
		return 1
	}
	return 1 + strings.Count(body[:i], "\n")
}

func fileExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}

func itoa(n int) string { return strconv.Itoa(n) }
