package agent

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// instructionBudgetBytes 是一轮里项目规范的上限，按字节。
// 始终生效的规则先占预算，放不下的文件从后面截，并写明路径。
const instructionBudgetBytes = 32 << 10

type instructionPiece struct {
	label string
	body  string
}

// loadInstructions 收集这一轮要给模型看的项目规范。
//
// 顺序：仓库根 .cursor/rules 里 alwaysApply 的规则，然后是全局
// ~/.multi-agent-desktop/AGENTS.md，再从 git 根走到当前目录的
// AGENTS.md / CLAUDE.md / .cursorrules。不读仓库外面的文件。
// 带 globs、没有 alwaysApply 的规则不进每一轮。
func loadInstructions(workDir, globalPath string) (label, body string) {
	workDir = strings.TrimSpace(workDir)
	if workDir == "" {
		return "", ""
	}
	root := gitRootDir(workDir)
	var pieces []instructionPiece
	pieces = append(pieces, alwaysApplyRules(root)...)
	if text := readTextFile(globalPath); text != "" {
		pieces = append(pieces, instructionPiece{label: filepath.Base(globalPath), body: text})
	}
	for _, dir := range chainDirs(root, workDir) {
		for _, name := range []string{"AGENTS.md", "CLAUDE.md", ".cursorrules"} {
			if text := readTextFile(filepath.Join(dir, name)); text != "" {
				pieces = append(pieces, instructionPiece{label: name, body: text})
			}
		}
	}
	return joinInstructions(pieces)
}

func defaultGlobalInstructionsPath() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".multi-agent-desktop", "AGENTS.md")
}

func gitRootDir(start string) string {
	dir := filepath.Clean(start)
	for {
		st, err := os.Stat(filepath.Join(dir, ".git"))
		if err == nil && (st.IsDir() || st.Mode().IsRegular()) {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return filepath.Clean(start)
		}
		dir = parent
	}
}

func chainDirs(root, work string) []string {
	root = filepath.Clean(root)
	work = filepath.Clean(work)
	var up []string
	for d := work; ; {
		up = append(up, d)
		if d == root {
			break
		}
		parent := filepath.Dir(d)
		if parent == d {
			break
		}
		d = parent
	}
	for i, j := 0, len(up)-1; i < j; i, j = i+1, j-1 {
		up[i], up[j] = up[j], up[i]
	}
	return up
}

func alwaysApplyRules(root string) []instructionPiece {
	dir := filepath.Join(root, ".cursor", "rules")
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(ents))
	for _, e := range ents {
		if e.IsDir() {
			continue
		}
		if strings.HasSuffix(strings.ToLower(e.Name()), ".mdc") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	var out []instructionPiece
	for _, name := range names {
		raw := readTextFile(filepath.Join(dir, name))
		apply, body := mdcAlwaysApply(raw)
		if !apply || strings.TrimSpace(body) == "" {
			continue
		}
		out = append(out, instructionPiece{label: name, body: body})
	}
	return out
}

func mdcAlwaysApply(raw string) (bool, string) {
	text := strings.TrimSpace(raw)
	if !strings.HasPrefix(text, "---") {
		return false, ""
	}
	rest := strings.TrimPrefix(text, "---")
	rest = strings.TrimPrefix(rest, "\r\n")
	rest = strings.TrimPrefix(rest, "\n")
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return false, ""
	}
	fm := rest[:end]
	body := strings.TrimSpace(rest[end+4:])
	apply := false
	for _, line := range strings.Split(fm, "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "alwaysApply: true" || line == "alwaysApply:true" {
			apply = true
		}
	}
	if !apply {
		return false, ""
	}
	return true, body
}

func readTextFile(path string) string {
	if strings.TrimSpace(path) == "" {
		return ""
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func joinInstructions(pieces []instructionPiece) (label, body string) {
	var labels []string
	var b strings.Builder
	left := instructionBudgetBytes
	for _, p := range pieces {
		chunk := p.body
		if chunk == "" {
			continue
		}
		sep := 0
		if b.Len() > 0 {
			sep = 2
		}
		need := sep + len(chunk)
		if need > left {
			room := left - sep
			if room > 0 {
				if b.Len() > 0 {
					b.WriteString("\n\n")
				}
				b.WriteString(clipBytes(chunk, room))
				b.WriteString("\n...[项目规范过长已截断] " + p.label)
				labels = append(labels, p.label)
			}
			break
		}
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString(chunk)
		labels = append(labels, p.label)
		left -= need
	}
	return strings.Join(labels, ", "), b.String()
}

func clipBytes(s string, n int) string {
	if n <= 0 || len(s) <= n {
		return s
	}
	for n > 0 && !utf8Start(s[n]) {
		n--
	}
	if n <= 0 {
		return ""
	}
	return s[:n]
}

func utf8Start(b byte) bool { return b&0xC0 != 0x80 }
