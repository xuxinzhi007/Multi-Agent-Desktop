package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"multi-agent-desktop/internal/tool"
)

func TestZZDumpRepoMap3(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module probe\n\ngo 1.21\n"), 0o644)
	os.MkdirAll(filepath.Join(dir, "core"), 0o755)
	var sb strings.Builder
	sb.WriteString("package core\n")
	for i := 2; i <= 3000; i++ {
		if i == 2417 {
			sb.WriteString("func TargetSymbol(a int, b string) (int, error) { return a, nil }\n")
			continue
		}
		sb.WriteString(fmt.Sprintf("func coreHelper%04d(a int) int { return a + %d }\n", i, i))
	}
	os.WriteFile(filepath.Join(dir, "core", "core.go"), []byte(sb.String()), 0o644)
	reg := tool.NewRegistry()
	reg.WorktreeStamp = func() string { return "s" }
	reg.Register(&RepoMap{WorkDir: dir})
	for _, args := range []map[string]any{
		{"path": "core"},
		{"path": "core", "focus": "TargetSymbol"},
		{"path": "core", "maxLines": 400},
	} {
		in, _ := json.Marshal(args)
		r := reg.Invoke(context.Background(), tool.Call{ID: "z", Name: "repo_map", Input: in})
		fmt.Printf("\n=== ARGS %v STATUS %s BYTES %d ===\n%s\n", args, r.Status, len(r.Content), r.Content)
	}
}
