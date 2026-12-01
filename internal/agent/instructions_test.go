package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeRel(t *testing.T, root, rel, body string) {
	t.Helper()
	path := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLoadInstructionsReadsRulesAndStopsAtGitRoot(t *testing.T) {
	parent := t.TempDir()
	repo := filepath.Join(parent, "repo")
	sub := filepath.Join(repo, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeRel(t, parent, "AGENTS.md", "父目录的规范不该进来")
	writeRel(t, repo, "AGENTS.md", "仓库根规范")
	writeRel(t, repo, "sub/CLAUDE.md", "子目录规范")
	writeRel(t, repo, ".cursor/rules/always.mdc", "---\nalwaysApply: true\n---\n禁止手改生成文件\n")
	writeRel(t, repo, ".cursor/rules/globs.mdc", "---\nalwaysApply: false\nglobs: *.go\n---\n这条不该进每一轮\n")

	global := filepath.Join(t.TempDir(), "AGENTS.md")
	if err := os.WriteFile(global, []byte("全局规范"), 0o644); err != nil {
		t.Fatal(err)
	}

	label, body := loadInstructions(sub, global)
	for _, want := range []string{"禁止手改生成文件", "全局规范", "仓库根规范", "子目录规范"} {
		if !strings.Contains(body, want) {
			t.Fatalf("缺少 %q\nlabel=%s\nbody=%s", want, label, body)
		}
	}
	if strings.Contains(body, "父目录的规范不该进来") || strings.Contains(body, "这条不该进每一轮") {
		t.Fatalf("装进了不该进的规范：\n%s", body)
	}
	if !strings.Contains(label, "always.mdc") {
		t.Fatalf("标签里应该有规则文件名：%s", label)
	}
}

func TestLoadInstructionsTruncatesPastBudget(t *testing.T) {
	repo := t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeRel(t, repo, "AGENTS.md", strings.Repeat("甲", instructionBudgetBytes))
	label, body := loadInstructions(repo, "")
	if !strings.Contains(body, "已截断") || !strings.Contains(label, "AGENTS.md") {
		t.Fatalf("超预算应截断并点名文件：label=%s bodyLen=%d", label, len(body))
	}
	if len(body) > instructionBudgetBytes+80 {
		t.Fatalf("截断后仍远超预算：%d", len(body))
	}
}
