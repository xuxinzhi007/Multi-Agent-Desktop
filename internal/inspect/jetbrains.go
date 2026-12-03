package inspect

import (
	"bufio"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Report 是一份项目检查。分类、文件、行号和说明都在这里，界面按编辑器来排。
type Report struct {
	Title      string     `json:"title"`
	Summary    string     `json:"summary"`
	Root       string     `json:"root"`
	Categories []Category `json:"categories"`
	Errors     int        `json:"errors"`
	Warnings   int        `json:"warnings"`
	Weak       int        `json:"weak"`
	Typos      int        `json:"typos"`
	Syntax     int        `json:"syntax"`
	Truncated  bool       `json:"truncated"`
}

type Category struct {
	Name     string `json:"name"`
	Files    []File `json:"files"`
	Errors   int    `json:"errors"`
	Warnings int    `json:"warnings"`
	Weak     int    `json:"weak"`
	Typos    int    `json:"typos"`
	Syntax   int    `json:"syntax"`
}

type File struct {
	Path     string    `json:"path"`
	Findings []Finding `json:"findings"`
}

type Finding struct {
	Severity   string `json:"severity"`
	Inspection string `json:"inspection"`
	Message    string `json:"message"`
	Line       int    `json:"line"`
}

var (
	groupRe = regexp.MustCompile(`<b>([^<]+)</b>(?:&nbsp;|\s)+(group|inspection)`)
	spanRe  = regexp.MustCompile(`<span style="margin:1px;(?:background:(#[0-9a-fA-F]{6}))?">([^<]*)</span>(?:&nbsp;|\s)*([^<]*)`)
	lineRe  = regexp.MustCompile(`<li>([^<]*?)\s*\(?行 <a href="file://([^"#]+)(?:#[^"]*)?">(\d+)</a>`)
)

var rootGroups = map[string]bool{
	"CSS": true, "Go": true, "JSON 和 JSON5": true,
	"JavaScript 和 TypeScript": true, "Markdown": true,
	"安全性": true, "校对": true, "常规": true, "GitHub 操作": true,
}

type hit struct {
	cat, insp, sev, msg, path string
	line                      int
	ord                       int
}

// ParseJetBrains 读 GoLand 导出的检查 HTML，压成一份去重后的报告。
// 导出里同一条问题会在摘要和每一片叶子上各写一遍，这里按文件、行号、说明合并。
func ParseJetBrains(r io.Reader) (Report, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	var (
		rep        Report
		category   = "其他"
		inspection string
		spanSev    string
		spanMsg    string
		inDesc     bool
		desc       []rawItem
		hits       = map[string]*hit{}
		seq        int
		typoKept   int
		firstPath  string
	)
	flush := func() {
		if !inDesc {
			return
		}
		inDesc = false
		for _, it := range desc {
			sev := "warning"
			if spanMsg != "" && it.msg == spanMsg && spanSev != "" {
				sev = spanSev
			}
			if category == "校对" {
				sev = "typo"
			}
			key := it.path + "\x00" + strconv.Itoa(it.line) + "\x00" + it.msg
			if old, ok := hits[key]; ok {
				if rank(sev) > rank(old.sev) {
					old.sev = sev
				}
				continue
			}
			if sev == "typo" && typoKept >= 80 {
				rep.Truncated = true
				rep.Typos++
				continue
			}
			if sev == "typo" {
				typoKept++
			}
			seq++
			hits[key] = &hit{cat: category, insp: inspection, sev: sev, msg: it.msg, path: it.path, line: it.line, ord: seq}
		}
		desc = desc[:0]
	}
	for sc.Scan() {
		line := sc.Text()
		if rep.Title == "" && strings.HasPrefix(strings.TrimSpace(line), "<h4>") {
			rep.Title = unescape(stripTags(line))
		}
		if rep.Summary == "" && strings.Contains(line, "个错误") && strings.Contains(line, "grayout") {
			rep.Summary = unescape(stripTags(line))
		}
		if m := groupRe.FindStringSubmatch(line); m != nil {
			name := unescape(m[1])
			if m[2] == "group" && rootGroups[name] {
				flush()
				category = name
			}
			if m[2] == "inspection" {
				inspection = name
			}
		}
		if m := spanRe.FindStringSubmatch(line); m != nil {
			flush()
			spanSev = sevColor(m[1], unescape(m[2]))
			spanMsg = cleanMsg(m[3])
		}
		if strings.Contains(line, `class="problem-description"`) {
			flush()
			inDesc = true
			continue
		}
		if inDesc {
			if m := lineRe.FindStringSubmatch(line); m != nil {
				p := trimKnown(m[2])
				if firstPath == "" {
					firstPath = m[2]
				}
				desc = append(desc, rawItem{msg: cleanMsg(m[1]), path: p, line: atoi(m[3])})
				continue
			}
			if strings.Contains(line, "</div>") {
				flush()
			}
		}
	}
	flush()
	if err := sc.Err(); err != nil {
		return Report{}, err
	}
	if rep.Title == "" {
		rep.Title = "项目检查"
	}
	rep.Root = commonRoot(firstPath)
	assemble(&rep, hits)
	if rep.Categories == nil {
		rep.Categories = []Category{}
	}
	return rep, nil
}

func assemble(rep *Report, hits map[string]*hit) {
	list := make([]*hit, 0, len(hits))
	for _, h := range hits {
		list = append(list, h)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ord < list[j].ord })
	catAt := map[string]int{}
	fileAt := map[string]int{}
	for _, h := range list {
		ci, ok := catAt[h.cat]
		if !ok {
			ci = len(rep.Categories)
			catAt[h.cat] = ci
			rep.Categories = append(rep.Categories, Category{Name: h.cat})
		}
		fk := h.cat + "\x00" + h.path
		fi, ok := fileAt[fk]
		if !ok {
			fi = len(rep.Categories[ci].Files)
			fileAt[fk] = fi
			rep.Categories[ci].Files = append(rep.Categories[ci].Files, File{Path: h.path})
		}
		rep.Categories[ci].Files[fi].Findings = append(rep.Categories[ci].Files[fi].Findings, Finding{
			Severity: h.sev, Inspection: h.insp, Message: h.msg, Line: h.line,
		})
		addCount(&rep.Categories[ci], h.sev)
		addReport(rep, h.sev)
	}
}

type rawItem struct {
	msg, path string
	line      int
}

func rank(sev string) int {
	switch sev {
	case "error":
		return 4
	case "syntax":
		return 3
	case "warning":
		return 2
	case "weak":
		return 1
	default:
		return 0
	}
}

func addCount(c *Category, sev string) {
	switch sev {
	case "error":
		c.Errors++
	case "weak":
		c.Weak++
	case "typo":
		c.Typos++
	case "syntax":
		c.Syntax++
	default:
		c.Warnings++
	}
}

func addReport(r *Report, sev string) {
	switch sev {
	case "error":
		r.Errors++
	case "weak":
		r.Weak++
	case "typo":
		r.Typos++
	case "syntax":
		r.Syntax++
	default:
		r.Warnings++
	}
}

func sevColor(bg, label string) string {
	switch strings.ToLower(bg) {
	case "#ffabab":
		return "error"
	case "#f2f794":
		return "warning"
	}
	if strings.Contains(label, "语法") {
		return "syntax"
	}
	if strings.Contains(label, "拼写") {
		return "typo"
	}
	if strings.Contains(label, "弱") {
		return "weak"
	}
	return "weak"
}

func cleanMsg(s string) string {
	s = unescape(s)
	s = strings.TrimSpace(s)
	return strings.TrimSpace(strings.TrimSuffix(s, "行"))
}

func unescape(s string) string {
	s = strings.ReplaceAll(s, "&nbsp;", " ")
	s = strings.ReplaceAll(s, "&#8209;", "-")
	s = strings.ReplaceAll(s, "&#39;", "'")
	s = strings.ReplaceAll(s, "&lt;", "<")
	s = strings.ReplaceAll(s, "&gt;", ">")
	s = strings.ReplaceAll(s, "&amp;", "&")
	return strings.Join(strings.Fields(s), " ")
}

func stripTags(s string) string {
	var b strings.Builder
	in := false
	for _, r := range s {
		switch {
		case r == '<':
			in = true
		case r == '>':
			in = false
		case !in:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func trimKnown(p string) string {
	const mark = "/multi-agent-desktop/"
	if i := strings.Index(p, mark); i >= 0 {
		return p[i+len(mark):]
	}
	return p
}

func commonRoot(abs string) string {
	const mark = "/multi-agent-desktop/"
	if i := strings.Index(abs, mark); i >= 0 {
		return abs[:i+len(mark)-1]
	}
	if i := strings.LastIndex(abs, "/"); i >= 0 {
		return abs[:i]
	}
	return ""
}

func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

// SourceWindow 取出文件里围绕 line 的一段，供检查页中间那栏当编辑器。
func SourceWindow(body string, line, radius int) (start int, lines []string) {
	if radius <= 0 {
		radius = 40
	}
	all := strings.Split(body, "\n")
	if len(all) == 0 {
		return 1, nil
	}
	if line < 1 {
		line = 1
	}
	if line > len(all) {
		line = len(all)
	}
	start = line - radius
	if start < 1 {
		start = 1
	}
	end := line + radius
	if end > len(all) {
		end = len(all)
	}
	return start, all[start-1 : end]
}
