package clitui

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"github.com/charmbracelet/lipgloss"
	xansi "github.com/charmbracelet/x/ansi"
	"github.com/mattn/go-runewidth"
)

type Theme struct {
	UserBar  lipgloss.Style
	UserRole lipgloss.Style
	// UserBg 是用户消息的整块背景色。角色区分靠「块」而不是靠色：
	// 用户的话是铺满宽度的一块底色，助手的话是白底正文，形状上就不一样，
	// 不依赖颜色分辨（色弱、16 色、录屏降采样下都成立）。
	UserBg    lipgloss.Style
	UserBgDim lipgloss.Style // 尚未并进当前轮、排队中的用户消息
	AgentBar  lipgloss.Style
	AgentRole lipgloss.Style
	ThinkBar  lipgloss.Style
	ThinkText lipgloss.Style
	ToolBar   lipgloss.Style
	ToolName  lipgloss.Style
	Ok        lipgloss.Style
	Err       lipgloss.Style
	Warn      lipgloss.Style
	Accent    lipgloss.Style
	Text      lipgloss.Style
	Muted     lipgloss.Style
	Border    lipgloss.Style
	Prompt    lipgloss.Style
	Cursor    lipgloss.Style
	MenuSel   lipgloss.Style
	Heading   lipgloss.Style
	CodeSpan  lipgloss.Style
	CodeFence lipgloss.Style
	CodeKw    lipgloss.Style
	CodeStr   lipgloss.Style
	CodeCom   lipgloss.Style
	CodeNum   lipgloss.Style
	Quote     lipgloss.Style
	DiffAdd  lipgloss.Style
	DiffDel  lipgloss.Style
	DiffHunk lipgloss.Style
	// DiffAddWord / DiffDelWord 是单行修改里的词级高亮（反显）。
	// 一行换一行时，整行染色看不出到底改了哪个词；把改动的词反显出来，
	// 一眼就能看出是改了条件还是改了参数（做法对齐 pi 的 renderDiff）。
	DiffAddWord lipgloss.Style
	DiffDelWord lipgloss.Style
	// DiffAddBg / DiffDelBg 是整行背景色。只给前景色时，一整屏 + 号看起来
	// 就是一片跳动的高亮，分不清哪些是一行、哪些是代码本来的加号。
	DiffAddBg  lipgloss.Style
	DiffDelBg  lipgloss.Style
	DiffLineNo lipgloss.Style
	StatusBg   lipgloss.Style
	Badge      lipgloss.Style
}

func DefaultTheme() Theme {
	cyan := lipgloss.AdaptiveColor{Light: "#0E7490", Dark: "#67E8F9"}
	violet := lipgloss.AdaptiveColor{Light: "#6D28D9", Dark: "#C4B5FD"}
	emerald := lipgloss.AdaptiveColor{Light: "#047857", Dark: "#6EE7B7"}
	rose := lipgloss.AdaptiveColor{Light: "#BE123C", Dark: "#FDA4AF"}
	amber := lipgloss.AdaptiveColor{Light: "#B45309", Dark: "#FCD34D"}
	slate := lipgloss.AdaptiveColor{Light: "#64748B", Dark: "#94A3B8"}
	border := lipgloss.AdaptiveColor{Light: "#CBD5E1", Dark: "#475569"}
	fg := lipgloss.AdaptiveColor{Light: "#0F172A", Dark: "#E2E8F0"}
	codeBg := lipgloss.AdaptiveColor{Light: "#F1F5F9", Dark: "#1E293B"}
	// 背景色要够淡：终端里背景块一重，文字反而看不清，而且和选中态撞色。
	addBg := lipgloss.AdaptiveColor{Light: "#DCFCE7", Dark: "#0F2E1F"}
	delBg := lipgloss.AdaptiveColor{Light: "#FFE4E6", Dark: "#3B1219"}

	return Theme{
		UserBar:   lipgloss.NewStyle().Foreground(cyan),
		UserRole:  lipgloss.NewStyle().Foreground(cyan).Bold(true),
		UserBg:    lipgloss.NewStyle().Background(lipgloss.AdaptiveColor{Light: "#E0E7FF", Dark: "#1E2A45"}),
		UserBgDim: lipgloss.NewStyle().Background(lipgloss.AdaptiveColor{Light: "#F1F5F9", Dark: "#1A1F2B"}),
		AgentBar:   lipgloss.NewStyle().Foreground(violet),
		AgentRole:  lipgloss.NewStyle().Foreground(violet).Bold(true),
		ThinkBar:   lipgloss.NewStyle().Foreground(slate),
		ThinkText:  lipgloss.NewStyle().Foreground(slate).Italic(true),
		ToolBar:    lipgloss.NewStyle().Foreground(amber),
		ToolName:   lipgloss.NewStyle().Foreground(fg).Bold(true),
		Ok:         lipgloss.NewStyle().Foreground(emerald).Bold(true),
		Err:        lipgloss.NewStyle().Foreground(rose).Bold(true),
		Warn:       lipgloss.NewStyle().Foreground(amber).Bold(true),
		Accent:     lipgloss.NewStyle().Foreground(cyan),
		Text:       lipgloss.NewStyle().Foreground(fg),
		Muted:      lipgloss.NewStyle().Foreground(slate),
		Border:     lipgloss.NewStyle().Foreground(border),
		Prompt:     lipgloss.NewStyle().Foreground(cyan).Bold(true),
		Cursor:     lipgloss.NewStyle().Reverse(true),
		MenuSel:    lipgloss.NewStyle().Foreground(cyan).Bold(true),
		Heading:    lipgloss.NewStyle().Foreground(violet).Bold(true),
		CodeSpan:   lipgloss.NewStyle().Foreground(amber).Background(codeBg),
		CodeFence:  lipgloss.NewStyle().Foreground(slate),
		CodeKw:     lipgloss.NewStyle().Foreground(violet).Bold(true),
		CodeStr:    lipgloss.NewStyle().Foreground(emerald),
		CodeCom:    lipgloss.NewStyle().Foreground(slate).Italic(true),
		CodeNum:    lipgloss.NewStyle().Foreground(amber),
		Quote:      lipgloss.NewStyle().Foreground(slate).Italic(true),
		DiffAdd:    lipgloss.NewStyle().Foreground(emerald),
		DiffDel:    lipgloss.NewStyle().Foreground(rose),
		DiffHunk:   lipgloss.NewStyle().Foreground(cyan),
		DiffAddBg:   lipgloss.NewStyle().Foreground(emerald).Background(addBg),
		DiffDelBg:   lipgloss.NewStyle().Foreground(rose).Background(delBg),
		DiffAddWord: lipgloss.NewStyle().Foreground(emerald).Reverse(true),
		DiffDelWord: lipgloss.NewStyle().Foreground(rose).Reverse(true),
		DiffLineNo: lipgloss.NewStyle().Foreground(slate),
		StatusBg:   lipgloss.NewStyle().Foreground(slate),
		Badge:      lipgloss.NewStyle().Foreground(cyan).Bold(true),
	}
}

func RenderMarkdown(md string, width int, th Theme) string {
	if strings.TrimSpace(md) == "" {
		return ""
	}
	if width < 16 {
		width = 16
	}
	raw := strings.Split(strings.ReplaceAll(md, "\r\n", "\n"), "\n")
	var out []string
	inCode := false
	codeLang := ""
	var codeLines []string

	flushCode := func() {
		out = append(out, renderCodeBlock(codeLang, codeLines, width, th)...)
		codeLines = nil
		codeLang = ""
	}

	for _, ln := range raw {
		trim := strings.TrimSpace(ln)
		if strings.HasPrefix(trim, "```") {
			if inCode {
				flushCode()
				inCode = false
			} else {
				inCode = true
				codeLang = strings.TrimSpace(strings.TrimPrefix(trim, "```"))
			}
			continue
		}
		if inCode {
			codeLines = append(codeLines, ln)
			continue
		}
		if trim == "---" || trim == "***" || trim == "___" {
			out = append(out, th.Border.Render(strings.Repeat("─", min(width, 48))))
			continue
		}
		if lvl, rest := parseHeading(ln); lvl > 0 {
			prefix := strings.Repeat("#", lvl) + " "
			for _, wln := range WrapPlain(rest, max(8, width-len(prefix))) {
				out = append(out, th.Heading.Render(prefix+wln))
				prefix = strings.Repeat(" ", lvl+1)
			}
			continue
		}
		if strings.HasPrefix(trim, ">") {
			q := strings.TrimSpace(strings.TrimPrefix(trim, ">"))
			bar := th.Border.Render("▎ ")
			for _, wln := range WrapPlain(q, max(8, width-2)) {
				out = append(out, bar+th.Quote.Render(wln))
			}
			continue
		}
		if indent, bullet, item, ok := parseListItem(ln); ok {
			lead := strings.Repeat(" ", indent) + th.Accent.Render(bullet) + " "
			leadW := xansi.StringWidth(lead)
			sub := strings.Repeat(" ", leadW)
			wrapped := WrapPlain(item, max(8, width-leadW))
			for i, wln := range wrapped {
				p := lead
				if i > 0 {
					p = sub
				}
				out = append(out, p+renderInline(wln, th))
			}
			continue
		}
		if trim == "" {
			out = append(out, "")
			continue
		}
		for _, wln := range WrapPlain(ln, width) {
			out = append(out, renderInline(wln, th))
		}
	}
	if inCode {
		flushCode()
	}
	return strings.Join(out, "\n")
}

func ExtractCodeBlocks(md string) []string {
	raw := strings.Split(strings.ReplaceAll(md, "\r\n", "\n"), "\n")
	var blocks []string
	var cur []string
	inCode := false
	for _, ln := range raw {
		if strings.HasPrefix(strings.TrimSpace(ln), "```") {
			if inCode {
				blocks = append(blocks, strings.Join(cur, "\n"))
				cur = nil
				inCode = false
			} else {
				inCode = true
			}
			continue
		}
		if inCode {
			cur = append(cur, ln)
		}
	}
	if inCode && len(cur) > 0 {
		blocks = append(blocks, strings.Join(cur, "\n"))
	}
	return blocks
}

func renderCodeBlock(lang string, lines []string, width int, th Theme) []string {
	boxW := max(12, width-2)
	title := "code"
	if lang != "" {
		title = lang
	}
	head := "╭─ " + title + " "
	if rem := boxW - xansi.StringWidth(head); rem > 0 {
		head += strings.Repeat("─", rem)
	}
	var out []string
	out = append(out, th.CodeFence.Render(head))
	bar := th.CodeFence.Render("│ ")
	codeW := max(8, boxW-2)
	for _, ln := range lines {
		ln = strings.ReplaceAll(ln, "\t", "  ")
		for _, seg := range WrapPlain(ln, codeW) {
			out = append(out, bar+highlightLine(seg, lang, th))
		}
	}
	if len(lines) == 0 {
		out = append(out, bar)
	}
	out = append(out, th.CodeFence.Render("╰"+strings.Repeat("─", max(1, boxW-1))))
	return out
}

var codeKeywords = map[string]struct{}{
	"func": {}, "return": {}, "if": {}, "else": {}, "for": {}, "range": {},
	"switch": {}, "case": {}, "default": {}, "type": {}, "struct": {}, "interface": {},
	"package": {}, "import": {}, "var": {}, "const": {}, "defer": {}, "go": {},
	"select": {}, "chan": {}, "map": {}, "nil": {}, "true": {}, "false": {},
	"err": {}, "error": {}, "string": {}, "int": {}, "bool": {}, "any": {},
	"function": {}, "let": {}, "async": {}, "await": {}, "export": {}, "from": {},
	"class": {}, "def": {}, "self": {}, "None": {}, "pub": {}, "fn": {}, "mut": {},
	"impl": {}, "use": {}, "match": {}, "SELECT": {}, "FROM": {}, "WHERE": {},
}

func highlightLine(line, lang string, th Theme) string {
	trim := strings.TrimSpace(line)
	if strings.HasPrefix(trim, "//") || (strings.HasPrefix(trim, "#") && lang != "md" && lang != "markdown") {
		return th.CodeCom.Render(line)
	}
	if lang == "diff" || lang == "patch" {
		switch {
		case strings.HasPrefix(line, "+"):
			return th.DiffAdd.Render(line)
		case strings.HasPrefix(line, "-"):
			return th.DiffDel.Render(line)
		case strings.HasPrefix(line, "@@"):
			return th.DiffHunk.Render(line)
		}
	}
	runes := []rune(line)
	var b strings.Builder
	for i := 0; i < len(runes); {
		r := runes[i]
		if i+1 < len(runes) && r == '/' && runes[i+1] == '/' {
			b.WriteString(th.CodeCom.Render(string(runes[i:])))
			break
		}
		if r == '"' || r == '\'' || r == '`' {
			q := r
			j := i + 1
			for j < len(runes) {
				if runes[j] == '\\' && j+1 < len(runes) {
					j += 2
					continue
				}
				if runes[j] == q {
					j++
					break
				}
				j++
			}
			b.WriteString(th.CodeStr.Render(string(runes[i:j])))
			i = j
			continue
		}
		if unicode.IsLetter(r) || r == '_' {
			j := i + 1
			for j < len(runes) && (unicode.IsLetter(runes[j]) || unicode.IsDigit(runes[j]) || runes[j] == '_') {
				j++
			}
			word := string(runes[i:j])
			if _, ok := codeKeywords[word]; ok {
				b.WriteString(th.CodeKw.Render(word))
			} else {
				b.WriteString(th.Text.Render(word))
			}
			i = j
			continue
		}
		if unicode.IsDigit(r) {
			j := i + 1
			for j < len(runes) && (unicode.IsDigit(runes[j]) || runes[j] == '.' || runes[j] == 'x') {
				j++
			}
			b.WriteString(th.CodeNum.Render(string(runes[i:j])))
			i = j
			continue
		}
		b.WriteRune(r)
		i++
	}
	return b.String()
}

func renderInline(s string, th Theme) string {
	var b strings.Builder
	for len(s) > 0 {
		if idx := strings.IndexByte(s, '`'); idx == 0 {
			if end := strings.IndexByte(s[1:], '`'); end >= 0 {
				b.WriteString(th.CodeSpan.Render(" " + s[1:1+end] + " "))
				s = s[2+end:]
				continue
			}
		}
		if strings.HasPrefix(s, "**") {
			if end := strings.Index(s[2:], "**"); end > 0 {
				b.WriteString(th.Text.Bold(true).Render(s[2 : 2+end]))
				s = s[4+end:]
				continue
			}
		}
		next := len(s)
		if i := strings.IndexByte(s[1:], '`'); i >= 0 && i+1 < next {
			next = i + 1
		}
		if i := strings.Index(s[1:], "**"); i >= 0 && i+1 < next {
			next = i + 1
		}
		b.WriteString(th.Text.Render(s[:next]))
		s = s[next:]
	}
	return b.String()
}

func parseHeading(s string) (int, string) {
	trim := strings.TrimLeft(s, " ")
	if len(s)-len(trim) > 3 || !strings.HasPrefix(trim, "#") {
		return 0, ""
	}
	lvl := 0
	for lvl < len(trim) && trim[lvl] == '#' {
		lvl++
	}
	if lvl > 6 || lvl >= len(trim) || trim[lvl] != ' ' {
		return 0, ""
	}
	return lvl, strings.TrimSpace(trim[lvl+1:])
}

func parseListItem(s string) (indent int, bullet, rest string, ok bool) {
	trimmed := strings.TrimLeft(s, " ")
	indent = len(s) - len(trimmed)
	for _, p := range []string{"- ", "* ", "+ "} {
		if strings.HasPrefix(trimmed, p) {
			return indent, "•", strings.TrimSpace(trimmed[len(p):]), true
		}
	}
	i := 0
	for i < len(trimmed) && trimmed[i] >= '0' && trimmed[i] <= '9' {
		i++
	}
	if i > 0 && i+1 < len(trimmed) && (trimmed[i] == '.' || trimmed[i] == ')') && trimmed[i+1] == ' ' {
		return indent, trimmed[:i+1], strings.TrimSpace(trimmed[i+2:]), true
	}
	return 0, "", "", false
}

// NormalizeLine 把制表符按 4 列展开、丢掉裸回车。
//
// runewidth 和 xansi 都把 \t 算成 0 列，而终端是按制表位跳格的：
// 带 tab 的工具输出、系统提示、粘贴文本一律「算得比实际窄」，
// 于是宽度检查通过、终端上却超出一截被折行，整块内容往下错位。
// 裸 \r 更直接：光标被拉回行首，把已经写好的字覆盖掉。
// 宽度度量与终端行为对齐只能在一个地方做，放在这里让所有换行/截断共用。
func NormalizeLine(s string) string {
	if strings.IndexByte(s, '\t') < 0 && strings.IndexByte(s, '\r') < 0 {
		return s
	}
	if strings.IndexByte(s, '\r') >= 0 {
		s = strings.ReplaceAll(s, "\r", "")
	}
	return strings.ReplaceAll(s, "\t", "    ")
}

// TruncateWidth 按显示列宽硬截断，保留 ANSI 序列。
// 最终输出前必须能用它把超宽行切掉——超出终端宽度的行会被终端自己折成两行，
// 屏幕行数于是比声明的行数多，底部状态栏被顶出可视区。
func TruncateWidth(s string, maxCols int) string {
	if maxCols <= 0 {
		return s
	}
	if xansi.StringWidth(s) <= maxCols {
		return s
	}
	return xansi.Truncate(s, maxCols, "")
}

func WrapPlain(s string, width int) []string {
	s = NormalizeLine(s)
	if width <= 0 {
		return []string{s}
	}
	if xansi.StringWidth(s) <= width {
		return []string{s}
	}
	var out []string
	var cur []rune
	curW := 0
	for _, r := range s {
		rw := runewidth.RuneWidth(r)
		if curW > 0 && curW+rw > width {
			out = append(out, string(cur))
			cur = []rune{r}
			curW = rw
			continue
		}
		cur = append(cur, r)
		curW += rw
	}
	if len(cur) > 0 || len(out) == 0 {
		out = append(out, string(cur))
	}
	return out
}

func PrefixBlock(bar, body string) string {
	lines := strings.Split(strings.TrimRight(body, "\n"), "\n")
	for i, ln := range lines {
		lines[i] = bar + ln
	}
	return strings.Join(lines, "\n")
}

func RenderDiffBlock(diff string, width, maxLines int, th Theme) string {
	bar := th.Border.Render("  │ ")
	rows := RenderDiffRows(diff, max(10, width-4), maxLines, bar, "…（还有 %d 行，Ctrl+O 看完整改动）", true, th)
	return strings.Join(rows, "\n")
}

// diffEntry 是 diff 里的一行：'+' 新增、'-' 删除、' ' 上下文、
// '~' hunk 位置、'o' 被省略掉的上下文。
type diffEntry struct {
	kind byte
	text string
}

// diffContextKeep 是每个改动块两侧各保留的上下文行数。
const diffContextKeep = 2

// foldDiffContext 把过长的未改动上下文压成一条「⋮ N 行未改动」。
//
// 展开区只有二十来行预算，而原来是按原始顺序切的：前面那段没改动的
// import / struct 上下文就能把真正的改动挤进「还有 N 行」，展开之后
// 看着几乎一片空白，还得再按 Ctrl+O 才看得到改了什么。
func foldDiffContext(entries []diffEntry, keep int) []diffEntry {
	if keep < 0 {
		keep = 0
	}
	out := make([]diffEntry, 0, len(entries))
	for i := 0; i < len(entries); {
		if entries[i].kind != ' ' {
			out = append(out, entries[i])
			i++
			continue
		}
		j := i
		for j < len(entries) && entries[j].kind == ' ' {
			j++
		}
		if run := j - i; run > keep*2 {
			out = append(out, entries[i:i+keep]...)
			out = append(out, diffEntry{kind: 'o', text: fmt.Sprintf("⋮ %d 行未改动", run-keep*2)})
			out = append(out, entries[j-keep:j]...)
		} else {
			out = append(out, entries[i:j]...)
		}
		i = j
	}
	return out
}

// hunkTitle 把 "@@ -89,6 +89,9 @@ func f()" 收成 "-89,6 +89,9 · func f()"。
// 只放一个 ⋮ 看不出跳到了哪儿；带上位置和所在函数，才知道这处改动落在哪。
func hunkTitle(ln string) string {
	s := strings.TrimSpace(strings.TrimPrefix(ln, "@@"))
	i := strings.Index(s, "@@")
	if i < 0 {
		return ln
	}
	rng := strings.TrimSpace(s[:i])
	rest := strings.TrimSpace(s[i+2:])
	if rest == "" {
		return rng
	}
	return rng + " · " + rest
}

// diffGitPath 从 "diff --git a/x.go b/x.go" 里取文件名。
// 文件名带空格时按字段切会错位，所以优先按 " b/" 切。
func diffGitPath(ln string) string {
	rest := strings.TrimSpace(strings.TrimPrefix(ln, "diff --git "))
	if i := strings.LastIndex(rest, " b/"); i >= 0 {
		return strings.TrimSpace(rest[i+3:])
	}
	parts := strings.Fields(rest)
	if len(parts) == 0 {
		return ""
	}
	return strings.TrimPrefix(parts[len(parts)-1], "b/")
}

func RenderDiffRows(diff string, innerW, maxLines int, prefix, moreFmt string, showHunkHeader bool, th Theme) []string {
	rawLines := strings.Split(strings.TrimRight(diff, "\n"), "\n")
	if len(rawLines) == 0 || strings.TrimSpace(diff) == "" {
		return nil
	}
	var entries []diffEntry
	oldLine, newLine := 0, 0
	hasNums := false

	for _, ln := range rawLines {
		// Go 代码行带制表符：runewidth 把 \t 算 0 列，终端却按制表位跳，
		// 宽度算错会让截断/补齐错位，整行文字 scattered。先展开成空格。
		ln = expandDiffTabs(ln)
		switch {
		case strings.HasPrefix(ln, "diff --git "):
			// 多文件 patch 里这几行头原来整段跳过，第二个文件从哪开始完全看不出来，
			// 看着像同一份文件的改动接着往下排。
			if p := diffGitPath(ln); p != "" && len(entries) > 0 {
				entries = append(entries, diffEntry{kind: 'o', text: ""})
				entries = append(entries, diffEntry{kind: 'o', text: "▸ " + p})
			}
			continue
		case strings.HasPrefix(ln, "index "),
			strings.HasPrefix(ln, "--- "),
			strings.HasPrefix(ln, "+++ "),
			strings.HasPrefix(ln, `\ No newline`):
			continue
		case strings.HasPrefix(ln, "@@"):
			if o, n, ok := parseHunkStart(ln); ok {
				if showHunkHeader {
					entries = append(entries, diffEntry{kind: '~', text: ln})
				} else if len(entries) > 0 {
					// 只放一个 ⋮ 看不出跳到了哪儿，带上 hunk 位置和所在函数。
					entries = append(entries, diffEntry{kind: '~', text: "⋮ " + hunkTitle(ln)})
				}
				oldLine, newLine, hasNums = o, n, true
			} else {
				entries = append(entries, diffEntry{kind: '~', text: ln})
			}
		case strings.HasPrefix(ln, "-"):
			if hasNums {
				entries = append(entries, diffEntry{kind: '-', text: fmt.Sprintf("%4d %s", oldLine, ln)})
				oldLine++
			} else {
				entries = append(entries, diffEntry{kind: '-', text: "  " + ln})
			}
		case strings.HasPrefix(ln, "+"):
			if hasNums {
				entries = append(entries, diffEntry{kind: '+', text: fmt.Sprintf("%4d %s", newLine, ln)})
				newLine++
			} else {
				entries = append(entries, diffEntry{kind: '+', text: "  " + ln})
			}
		default:
			body := strings.TrimPrefix(ln, " ")
			if hasNums {
				entries = append(entries, diffEntry{kind: ' ', text: fmt.Sprintf("%4d  %s", newLine, body)})
				oldLine++
				newLine++
			} else {
				entries = append(entries, diffEntry{kind: ' ', text: "   " + body})
			}
		}
	}
	// 先把没改动的长上下文压成 ⋮，预算才能落到真正的改动上。
	entries = foldDiffContext(entries, diffContextKeep)
	if len(entries) == 0 {
		return nil
	}

	// 先把 entries 展开成「输出单元」：一个单元是 1 行或 2 行。
	//
	// 标准 unified diff 的顺序是「先一串删除、再一串新增」，不是 -/+ 相邻交替。
	// 按 entries[i] 与 entries[i+1] 硬配，真实 diff 里下一次几乎总是另一行删除，
	// 词级高亮一次都不会触发。所以按「删除块 ↔ 新增块」整体逐一对应，
	// 多出来的单独成行——和 pi 的 renderDiff 同一种拆法。
	type diffChunk struct {
		lines []string
		n     int // 消耗的 entry 数，用于「还有 N 行」的计数
	}
	var chunks []diffChunk
	one := func(e diffEntry) diffChunk {
		return diffChunk{lines: []string{prefix + renderDiffEntry(e, max(8, innerW), th)}, n: 1}
	}
	for i := 0; i < len(entries); {
		e := entries[i]
		if e.kind != '-' {
			chunks = append(chunks, one(e))
			i++
			continue
		}
		j := i
		for j < len(entries) && entries[j].kind == '-' {
			j++
		}
		k := j
		for k < len(entries) && entries[k].kind == '+' {
			k++
		}
		dels, adds := entries[i:j], entries[j:k]
		pairs := min(len(dels), len(adds))
		for p := 0; p < pairs; p++ {
			// 宽判断必须算剥掉 ANSI 后的列宽：xansi/runewidth 对转义序列
			// 会把每个字节当成一个字符，一串 SGR 就能让“超宽”误判，
			// 词级高亮于是永远退回整行染色。
			if del, add, ok := intraLineHighlight(dels[p].text, adds[p].text, th); ok &&
				xansi.StringWidth(del) <= innerW && xansi.StringWidth(add) <= innerW {
				chunks = append(chunks, diffChunk{lines: []string{prefix + del, prefix + add}, n: 2})
				continue
			}
			chunks = append(chunks, diffChunk{
				lines: []string{
					prefix + renderDiffEntry(dels[p], max(8, innerW), th),
					prefix + renderDiffEntry(adds[p], max(8, innerW), th),
				},
				n: 2,
			})
		}
		for p := pairs; p < len(dels); p++ {
			chunks = append(chunks, one(dels[p]))
		}
		for p := pairs; p < len(adds); p++ {
			chunks = append(chunks, one(adds[p]))
		}
		i = k
	}

	var out []string
	used := 0
	for _, c := range chunks {
		// 一个单元要么整块输出、要么整块留在「还有 N 行」里，
		// 不能把一对词级高亮拆成上下两行不一样的状态。
		if maxLines > 0 && len(out)+len(c.lines) > maxLines {
			if moreFmt != "" {
				out = append(out, prefix+th.Muted.Render(fmt.Sprintf(moreFmt, len(entries)-used)))
			}
			break
		}
		out = append(out, c.lines...)
		used += c.n
	}
	return out
}

// renderDiffEntry 按 pi 的做法渲染一行：符号 + 行号在行首、只用前景色，不加竖条。
// 每行都挂「▎」等于把每行变成一张有边框的小卡片，一屏十几行下来就是一片
// 色墙，眼睛找不到真正改了哪里；pi 只靠「+/- 的颜色 + 行号」两件事就够。
func renderDiffEntry(e diffEntry, width int, th Theme) string {
	text := FitWidth(e.text, width)
	switch e.kind {
	case '+':
		return th.DiffAdd.Render(text)
	case '-':
		return th.DiffDel.Render(text)
	case '~':
		return th.DiffHunk.Render(text)
	default:
		return th.Muted.Render(text)
	}
}

// diffIntraMaxRunes 是词级比对的上限。超过就整行染色：
// 长行逐词比的代价和收益不成比例，两行差异过大时高亮只会满屏闪。
const diffIntraMaxRunes = 400

// intraLineHighlight 把「一行换一行」拆成相等 / 删除 / 新增的词段，
// 删除段在旧行反显、新增段在新行反显，其余部分保持原色。
func intraLineHighlight(oldText, newText string, th Theme) (string, string, bool) {
	oldBody, newBody := diffBody(oldText), diffBody(newText)
	if oldBody == "" || newBody == "" {
		return "", "", false
	}
	if len([]rune(oldBody))+len([]rune(newBody)) > diffIntraMaxRunes {
		return "", "", false
	}
	ops := lcsWordOps(splitDiffTokens(oldBody), splitDiffTokens(newBody))
	var del, add strings.Builder
	changed := false
	for _, op := range ops {
		switch op.kind {
		case '-':
			changed = true
			del.WriteString(th.DiffDelWord.Render(op.text))
		case '+':
			changed = true
			add.WriteString(th.DiffAddWord.Render(op.text))
		default:
			del.WriteString(th.DiffDel.Render(op.text))
			add.WriteString(th.DiffAdd.Render(op.text))
		}
	}
	if !changed {
		return "", "", false
	}
	return diffPrefix(oldText) + del.String(), diffPrefix(newText) + add.String(), true
}

// diffBody 去掉行首的「+/- 行号 」前缀，只留代码本体。
func diffBody(line string) string {
	_, body, _ := splitDiffLine(line)
	return body
}

func diffPrefix(line string) string {
	head, _, _ := splitDiffLine(line)
	return head
}

// splitDiffLine 把 "1389 -\tw := m.width" 切成（"1389 -", "\tw := m.width", true）。
//
// 行号在前、符号在后面，是 RenderDiffRows 自己拼的格式（"%4d %s"）；
// 没有行号时是 "  -xxx"，两种都要认。不能把符号留给正文：
// 否则词级高亮会把 "-" 和 "+" 当成改动内容反显，每行都多一个高亮方块。
func splitDiffLine(line string) (head, body string, ok bool) {
	i := 0
	for i < len(line) && line[i] == ' ' {
		i++
	}
	numStart := i
	for i < len(line) && line[i] >= '0' && line[i] <= '9' {
		i++
	}
	if i > numStart && i < len(line) && line[i] == ' ' {
		i++
	}
	if i >= len(line) {
		return "", line, false
	}
	switch line[i] {
	case '+', '-', ' ':
		return line[:i+1], line[i+1:], true
	}
	return "", line, false
}

// splitDiffTokens 把代码切成可比较的片段：连续的字母/数字/下划线/汉字、
// 连续的空白、其余单个字符。切得比单词细一点，"m.width" 能拆成
// m / . / width，改的是字段名还是变量名一眼能看出。
func splitDiffTokens(s string) []string {
	var out []string
	var cur strings.Builder
	kind := byte(0)
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
	for _, r := range s {
		var k byte
		switch {
		case r == ' ' || r == '\t':
			k = 's'
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_':
			k = 'w'
		default:
			k = 'p'
		}
		if k != kind {
			flush()
			kind = k
		}
		cur.WriteRune(r)
		if k == 'p' {
			flush()
		}
	}
	flush()
	return out
}

type wordOp struct {
	kind byte // '=' / '-' / '+'
	text string
}

// diffWordCap 是两侧各自允许的片段数上限，超过就退化成整行替换。
const diffWordCap = 240

func lcsWordOps(a, b []string) []wordOp {
	if len(a) > diffWordCap || len(b) > diffWordCap {
		return []wordOp{{kind: '-', text: strings.Join(a, "")}, {kind: '+', text: strings.Join(b, "")}}
	}
	n, m := len(a), len(b)
	tbl := make([][]int, n+1)
	for i := range tbl {
		tbl[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			switch {
			case a[i] == b[j]:
				tbl[i][j] = tbl[i+1][j+1] + 1
			case tbl[i+1][j] >= tbl[i][j+1]:
				tbl[i][j] = tbl[i+1][j]
			default:
				tbl[i][j] = tbl[i][j+1]
			}
		}
	}
	var ops []wordOp
	push := func(kind byte, text string) {
		if text == "" {
			return
		}
		if len(ops) > 0 && ops[len(ops)-1].kind == kind {
			ops[len(ops)-1].text += text
			return
		}
		ops = append(ops, wordOp{kind: kind, text: text})
	}
	i, j := 0, 0
	for i < n && j < m {
		switch {
		case a[i] == b[j]:
			push('=', a[i])
			i++
			j++
		case tbl[i+1][j] >= tbl[i][j+1]:
			push('-', a[i])
			i++
		default:
			push('+', b[j])
			j++
		}
	}
	for ; i < n; i++ {
		push('-', a[i])
	}
	for ; j < m; j++ {
		push('+', b[j])
	}
	return ops
}

func parseHunkStart(ln string) (oldStart, newStart int, ok bool) {
	// @@ -91,4 +91,5 @@ optional heading
	rest := strings.TrimSpace(strings.TrimPrefix(ln, "@@"))
	end := strings.Index(rest, "@@")
	if end >= 0 {
		rest = strings.TrimSpace(rest[:end])
	}
	parts := strings.Fields(rest)
	if len(parts) < 2 || !strings.HasPrefix(parts[0], "-") || !strings.HasPrefix(parts[1], "+") {
		return 0, 0, false
	}
	parseNum := func(tok string) (int, bool) {
		tok = strings.TrimLeft(tok, "-+")
		if comma := strings.IndexByte(tok, ','); comma >= 0 {
			tok = tok[:comma]
		}
		n, err := strconv.Atoi(tok)
		if err != nil {
			return 0, false
		}
		return n, true
	}
	o, ok1 := parseNum(parts[0])
	n, ok2 := parseNum(parts[1])
	return o, n, ok1 && ok2
}

// padCell 把一行补到固定宽度。保留给需要等宽背景的场景；
// diff 行渲染已改为前景色 + 色条，不再用背景填充（见 RenderDiffRows）。
func padCell(s string, cols int) string {
	w := runewidth.StringWidth(s)
	if cols <= 0 || w >= cols {
		return s
	}
	return s + strings.Repeat(" ", cols-w)
}

// expandDiffTabs 把制表符按 8 列制表位展开成空格。
// runewidth 与终端对 \t 的宽度口径不一致，不展开会让 diff 行截断/补齐错位。
func expandDiffTabs(s string) string {
	if !strings.ContainsRune(s, '\t') {
		return s
	}
	var b strings.Builder
	col := 0
	for _, r := range s {
		if r == '\t' {
			n := 8 - col%8
			b.WriteString(strings.Repeat(" ", n))
			col += n
			continue
		}
		b.WriteRune(r)
		col += runewidth.RuneWidth(r)
	}
	return b.String()
}

func FitWidth(s string, maxCols int) string {
	s = NormalizeLine(s)
	if maxCols <= 0 || runewidth.StringWidth(s) <= maxCols {
		return s
	}
	if maxCols <= 3 {
		return strings.Repeat(".", maxCols)
	}
	var b strings.Builder
	used := 0
	for _, r := range s {
		w := runewidth.RuneWidth(r)
		if used+w > maxCols-1 {
			break
		}
		b.WriteRune(r)
		used += w
	}
	return b.String() + "…"
}
