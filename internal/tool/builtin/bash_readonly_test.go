package builtin

import (
	"context"
	"encoding/json"
	"testing"
)

// 只读 bash 必须在 Preview 里标成 ReadOnly。
// 这是「-p 无 TTY 时 find/ls 一律被拒」的修复点：审批层看到 ReadOnly 就跳过。
func TestBashPreviewMarksReadOnlyCommands(t *testing.T) {
	b := &Bash{WorkDir: t.TempDir()}

	readOnly := []string{
		"find . -maxdepth 3 -type f -name '*.go'",
		"ls -la",
		"git status",
		"grep -rn foo .",
		"cat go.mod",
		"wc -l main.go",
	}
	for _, cmd := range readOnly {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		pv, err := b.Preview(context.Background(), raw)
		if err != nil {
			t.Fatalf("Preview(%q): %v", cmd, err)
		}
		if !pv.ReadOnly {
			t.Errorf("%q 应当被标记为只读，否则无 TTY 时会被拒", cmd)
		}
	}
}

// 会改环境的命令不能被标记只读。
func TestBashPreviewMarksWritesAsForeground(t *testing.T) {
	b := &Bash{WorkDir: t.TempDir()}

	writes := []string{
		"rm -rf node_modules",
		"echo hi > out.txt",
		"git commit -m x",
		"cat a | tee b",
		"mkdir -p x",
		"go build -o out .",
	}
	for _, cmd := range writes {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		pv, err := b.Preview(context.Background(), raw)
		if err != nil {
			t.Fatalf("Preview(%q): %v", cmd, err)
		}
		if pv.ReadOnly {
			t.Errorf("%q 会改环境，不该标记为只读", cmd)
		}
	}
}
