package loop

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var (
	citePathLine = regexp.MustCompile(`([\w./\\-]+\.(?:go|ts|tsx|js|css|md))(?::(\d+)|[^\n]{0,16}第\s*(\d+)\s*行)`)
	citeFence    = regexp.MustCompile("(?s)```([a-zA-Z0-9]*)\n(.*?)```")
	citeQuote    = regexp.MustCompile("(?:返回|工具返回|报错)[^\\n]{0,40}[「\"`]([^」\"`\\n]{8,160})[」\"`]")
	citeIntro    = regexp.MustCompile(`第\s*\d+\s*行|证据|实锤|根因|实现|实测`)
	citeProposal = regexp.MustCompile(`修复方案|补丁|改成这样`)
	citePercent  = regexp.MustCompile(`覆盖率[^0-9%]{0,12}(\d+\.\d+%)`)
	citeArrow    = regexp.MustCompile(`→\s*(.{12,160})`)
)

// ungroundedCitations 找出回答里写成证据、但本轮工具输出里没有的引用。
// 没有行号、没有「这是文件里的代码」的句子不查。
func ungroundedCitations(text, evidence string) []string {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	var miss []string
	seen := map[string]bool{}
	add := func(s string) {
		if s == "" || seen[s] || len(miss) >= 6 {
			return
		}
		seen[s] = true
		miss = append(miss, s)
	}
	flat := squash(evidence)
	for _, m := range citePathLine.FindAllStringSubmatch(text, -1) {
		path := m[1]
		n := m[2]
		if n == "" {
			n = m[3]
		}
		line, err := strconv.Atoi(n)
		if err != nil || line <= 0 {
			continue
		}
		if !evidenceHasLine(evidence, path, line) {
			add(fmt.Sprintf("%s 第 %d 行", filepath.Base(path), line))
		}
	}
	idxs := citeFence.FindAllStringSubmatchIndex(text, -1)
	for _, loc := range idxs {
		lang := text[loc[2]:loc[3]]
		body := text[loc[4]:loc[5]]
		if lang == "diff" || citeFenceIsProposal(text, loc[0], body) {
			continue
		}
		headStart := loc[0] - 800
		if headStart < 0 {
			headStart = 0
		}
		head := text[headStart:loc[0]]
		if !citeIntro.MatchString(head) && !citePathLine.MatchString(body) {
			continue
		}
		for _, line := range strings.Split(body, "\n") {
			line = strings.TrimSpace(line)
			if !citeLineWorthChecking(line) {
				continue
			}
			if !strings.Contains(flat, squash(line)) {
				add("代码对不上本轮读到的原文：" + clipCite(line))
				break
			}
		}
	}
	for _, m := range citeQuote.FindAllStringSubmatch(text, -1) {
		q := strings.TrimSpace(m[1])
		if q == "" || strings.Contains(evidence, q) {
			continue
		}
		add("这句不在本轮工具输出里：" + clipCite(q))
	}
	if citePercent.MatchString(text) {
		for _, m := range citePercent.FindAllStringSubmatch(text, -1) {
			if !strings.Contains(evidence, m[1]) {
				add("覆盖率 " + m[1] + " 不在本轮工具输出里")
			}
		}
	}
	for _, m := range citeArrow.FindAllStringSubmatch(text, -1) {
		got := strings.Trim(strings.TrimSpace(m[1]), "\"「」`")
		if len([]rune(got)) < 12 || strings.Contains(evidence, got) {
			continue
		}
		add("这句结果不在本轮工具输出里：" + clipCite(got))
	}
	return miss
}

func citeFenceIsProposal(text string, fenceAt int, body string) bool {
	headStart := fenceAt - 80
	if headStart < 0 {
		headStart = 0
	}
	if citeProposal.MatchString(text[headStart:fenceAt]) {
		return true
	}
	plus, minus, other := 0, 0, 0
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		switch {
		case strings.HasPrefix(line, "+"), strings.HasPrefix(line, "-"):
			if strings.HasPrefix(line, "+") {
				plus++
			} else {
				minus++
			}
		default:
			other++
		}
	}
	return plus+minus > 0 && plus+minus >= other
}

func evidenceHasLine(evidence, path string, line int) bool {
	base := filepath.Base(path)
	if base == "" || base == "." {
		return false
	}
	if !strings.Contains(evidence, base) && !strings.Contains(evidence, path) {
		return false
	}
	re := regexp.MustCompile(`(?m)(?:^|\n)\s*` + strconv.Itoa(line) + `\t|:` + strconv.Itoa(line) + `:`)
	return re.MatchString(evidence)
}

func citeLineWorthChecking(line string) bool {
	if len([]rune(line)) < 12 {
		return false
	}
	switch line {
	case "...", "…":
		return false
	}
	if strings.HasPrefix(line, "+") || strings.HasPrefix(line, "-") || strings.HasPrefix(line, "diff ") {
		return false
	}
	for _, r := range line {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			return true
		}
	}
	return false
}

func squash(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func clipCite(s string) string {
	r := []rune(s)
	if len(r) > 80 {
		return string(r[:80]) + "…"
	}
	return s
}
