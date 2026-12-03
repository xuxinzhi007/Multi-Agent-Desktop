package approval

import (
	"path/filepath"
	"strings"

	"multi-agent-desktop/internal/workdir"
)

// commandStaysInWorkspace 判断一条命令的 cd 和带 .. / 绝对路径的参数
// 会不会离开已登记的工作区根。相对路径且不往上跳的，视为留在当前目录。
// 解析不出、或含 git push 时返回 false，调用方改为询问。
func commandStaysInWorkspace(roots workdir.Roots, command string) bool {
	if len(roots) == 0 || strings.TrimSpace(roots.Main()) == "" {
		return false
	}
	sigs, ok := commandSignatures(command)
	if !ok || containsNeverRemember(sigs) {
		return false
	}
	cwd := roots.Main()
	for _, seg := range bashSegments(command) {
		fields := strings.Fields(seg)
		if len(fields) == 0 {
			continue
		}
		if strings.EqualFold(fields[0], "cd") {
			if len(fields) < 2 {
				return false
			}
			next := resolveCmdPath(cwd, fields[1])
			if next == "" || !roots.Contains(next) {
				return false
			}
			cwd = next
			continue
		}
		for _, tok := range fields[1:] {
			if !pathTokenNeedsCheck(tok) {
				continue
			}
			abs := resolveCmdPath(cwd, tok)
			if abs == "" || !roots.Contains(abs) {
				return false
			}
		}
	}
	return true
}

func pathTokenNeedsCheck(tok string) bool {
	tok = strings.Trim(tok, `"'`)
	if tok == "" || strings.HasPrefix(tok, "-") {
		return false
	}
	if strings.HasPrefix(tok, "~") || filepath.IsAbs(tok) {
		return true
	}
	if len(tok) >= 2 && tok[1] == ':' {
		return true
	}
	for _, p := range strings.Split(filepath.ToSlash(tok), "/") {
		if p == ".." {
			return true
		}
	}
	return false
}

func resolveCmdPath(cwd, tok string) string {
	tok = strings.Trim(tok, `"'`)
	if tok == "" || strings.HasPrefix(tok, "~") {
		return ""
	}
	if filepath.IsAbs(tok) || (len(tok) >= 2 && tok[1] == ':') {
		return filepath.Clean(tok)
	}
	return filepath.Clean(filepath.Join(cwd, filepath.FromSlash(tok)))
}
