package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"multi-agent-desktop/internal/llm"
	"multi-agent-desktop/internal/skill"
)

func writeSkillMD(t *testing.T, dir, name, desc, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, name), 0o755); err != nil {
		t.Fatal(err)
	}
	md := "---\nname: " + name + "\ndescription: " + desc + "\n---\n\n" + body
	if err := os.WriteFile(filepath.Join(dir, name, "SKILL.md"), []byte(md), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestListSkillsForDefaultsSkipForeignGlobals(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("MAD_SKILL_DIRS", "")

	ws := t.TempDir()
	writeSkillMD(t, filepath.Join(ws, ".cursor", "skills"), "ws-review", "workspace review", "ws body")
	writeSkillMD(t, filepath.Join(home, ".multi-agent-desktop", "skills"), "mad-guide", "mad guide", "mad body")
	writeSkillMD(t, filepath.Join(home, ".cursor", "skills"), "cursor-only", "cursor skill", "cursor body")

	m := newTestManager(t)
	store, err := skill.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Save("app-note", "app skill", "app body"); err != nil {
		t.Fatal(err)
	}
	m.SetSkills(store)

	list := m.ListSkillsFor(ws)
	byName := map[string]skill.Skill{}
	for _, sk := range list {
		byName[sk.Name] = sk
	}
	if sk, ok := byName["ws-review"]; !ok || sk.Scope != skill.ScopeWorkspace {
		t.Fatalf("workspace skill: %+v", list)
	}
	if sk, ok := byName["mad-guide"]; !ok || skill.SourceLabel(sk.Scope) != "本应用" {
		t.Fatalf("MAD skill: %+v", list)
	}
	if _, ok := byName["app-note"]; !ok {
		t.Fatalf("app store skill missing: %+v", list)
	}
	if _, ok := byName["cursor-only"]; ok {
		t.Fatalf("foreign skill should be off by default: %+v", list)
	}

	m.SetExternalSkills(true)
	list = m.ListSkillsFor(ws)
	byName = map[string]skill.Skill{}
	for _, sk := range list {
		byName[sk.Name] = sk
	}
	if sk, ok := byName["cursor-only"]; !ok || sk.Scope != skill.ScopeForeign {
		t.Fatalf("opt-in should include foreign skill: %+v", list)
	}
}

func TestEstimateContextUsageIncludesSkillCatalogTokens(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("MAD_SKILL_DIRS", "")
	m := newTestManager(t)
	a := m.Create("a1", "主对话", "")
	if err := m.SetAgentLLM(a.ID, llm.Config{Provider: "openai", BaseURL: "http://x", APIKey: "k", Model: "qwen3-max"}); err != nil {
		t.Fatal(err)
	}
	ws := t.TempDir()
	writeSkillMD(t, filepath.Join(ws, ".mad", "skills"), "cataloged-skill", "a unique catalog phrase 技能清单标记", "body stays lazy")

	beforeDir := t.TempDir()
	before := m.EstimateContextUsage(a.ID, beforeDir)
	if !skillListed(before.InjectedSkills, "business-analysis") {
		t.Fatalf("没有技能文件时仍应列出内置技能：%+v", before.InjectedSkills)
	}

	after := m.EstimateContextUsage(a.ID, ws)
	if !skillListed(after.InjectedSkills, "cataloged-skill") || !skillListed(after.InjectedSkills, "business-analysis") {
		t.Fatalf("injected skills = %v count=%d", after.InjectedSkills, after.SkillCount)
	}
	beforeCat := skill.Catalog(m.ListSkillsFor(beforeDir), 40)
	afterCat := skill.Catalog(m.ListSkillsFor(ws), 40)
	if !strings.Contains(afterCat, "cataloged-skill") {
		t.Fatalf("catalog missing skill: %q", afterCat)
	}
	wantDelta := llm.EstTokens(afterCat) - llm.EstTokens(beforeCat)
	if after.EstimatedTok-before.EstimatedTok != wantDelta {
		t.Fatalf("token delta = %d, want %d (before=%d after=%d)",
			after.EstimatedTok-before.EstimatedTok, wantDelta, before.EstimatedTok, after.EstimatedTok)
	}
}

func skillListed(names []string, want string) bool {
	for _, name := range names {
		if name == want {
			return true
		}
	}
	return false
}
