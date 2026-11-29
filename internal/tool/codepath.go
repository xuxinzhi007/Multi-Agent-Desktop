package tool

import (
	"path/filepath"
	"strings"
)

// CodeExtensions 是「改了就要验」的代码文件后缀。
// 循环收尾门禁、shell 改动检测、包测试选择都用同一份名单，避免各写一份慢慢漂。
var CodeExtensions = map[string]bool{
	".go": true, ".ts": true, ".tsx": true, ".js": true, ".jsx": true,
	".mjs": true, ".cjs": true, ".py": true, ".rs": true, ".c": true,
	".cc": true, ".cpp": true, ".h": true, ".java": true, ".kt": true,
	".swift": true, ".vue": true, ".svelte": true, ".css": true,
}

// IsCodePath 判断一个路径是不是代码文件。改了这类文件，收尾前就要 verify。
func IsCodePath(p string) bool {
	return CodeExtensions[strings.ToLower(filepath.Ext(strings.TrimSpace(p)))]
}
