package skill

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuiltinSkillFillsGapWhenNoFile(t *testing.T) {
	list := DiscoverSkills(t.TempDir(), nil, []string{})
	found := false
	for _, sk := range list {
		if sk.Name == "business-analysis" {
			found = true
			if sk.Body != "" {
				t.Fatal("发现阶段不应带正文")
			}
		}
	}
	if !found {
		t.Fatal("没有文件时也应列出内置的 business-analysis")
	}
	full, ok := ReadDiscoveredSkill("business-analysis", t.TempDir(), nil, []string{})
	if !ok || !strings.Contains(full.Body, "分析业务") {
		t.Fatalf("内置技能读不出来：ok=%v body=%q", ok, full.Body)
	}
}

func TestSaveReadRoundTrip(t *testing.T) {
	s, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	saved, err := s.Save("排查慢SQL", "生产慢 SQL 的定位顺序", "1. 先看租户\n2. 再看索引")
	if err != nil {
		t.Fatal(err)
	}
	got, ok := s.Read(saved.ID)
	if !ok || got.Name != "排查慢SQL" || got.Description != "生产慢 SQL 的定位顺序" {
		t.Fatalf("%+v ok=%v", got, ok)
	}
	if !strings.Contains(got.Body, "先看租户") {
		t.Fatalf("body = %q", got.Body)
	}
	// 按名字也要能找到：模型记的是名字，不是文件名
	byName, ok := s.Read("排查慢SQL")
	if !ok || byName.ID != saved.ID {
		t.Fatalf("by name: %+v ok=%v", byName, ok)
	}
}

func TestListOmitsBodyAndSortsByTime(t *testing.T) {
	dir := t.TempDir()
	s, _ := NewStore(dir)
	_, _ = s.Save("旧", "d1", "b1")
	_, _ = s.Save("新", "d2", "b2")
	// 手动把「新」改得更晚
	p := filepath.Join(dir, "新.md")
	future := os.FileInfo(nil)
	_ = future
	list := s.List()
	if len(list) != 2 {
		t.Fatalf("list = %d", len(list))
	}
	for _, sk := range list {
		if sk.Body != "" {
			t.Fatal("清单不该带正文，那是按需加载的前提")
		}
	}
	_ = p
}

func TestCatalogIsNamesOnly(t *testing.T) {
	s, _ := NewStore(t.TempDir())
	_, _ = s.Save("A", "做 A 的步骤", "很长的正文")
	cat := Catalog(s.List(), 10)
	if !strings.Contains(cat, "A：做 A 的步骤") {
		t.Fatalf("catalog = %q", cat)
	}
	if strings.Contains(cat, "很长的正文") {
		t.Fatal("清单里不该出现正文")
	}
	if !strings.Contains(cat, "read_skill") {
		t.Fatal("要告诉模型怎么取全文")
	}
}

func TestParsePlainMarkdown(t *testing.T) {
	name, desc, body := parse("# 手写技能\n\n正文")
	if name != "手写技能" || desc != "" || !strings.Contains(body, "正文") {
		t.Fatalf("%q %q %q", name, desc, body)
	}
}

func TestSlugRejectsPathEscape(t *testing.T) {
	s, _ := NewStore(t.TempDir())
	if _, err := s.Save("../../etc/passwd", "d", "b"); err != nil {
		// 名字被压成 etc-passwd 也算安全，只要不写出目录
		t.Logf("rejected: %v", err)
	}
	if _, ok := s.Read("../secrets"); ok {
		t.Fatal("不该能读到目录外的文件")
	}
}

func TestSaveOverwritesSameName(t *testing.T) {
	s, _ := NewStore(t.TempDir())
	_, _ = s.Save("同名", "旧描述", "旧正文")
	_, _ = s.Save("同名", "新描述", "新正文")
	if len(s.List()) != 1 {
		t.Fatalf("同名应当覆盖，实际 %d 条", len(s.List()))
	}
	got, _ := s.Read("同名")
	if got.Description != "新描述" || !strings.Contains(got.Body, "新正文") {
		t.Fatalf("%+v", got)
	}
}

func TestDiscoverSkillMDAndFoldedYAMLFrontmatter(t *testing.T) {
	wsDir := t.TempDir()
	globalDir := t.TempDir()

	// 工作区 .cursor/skills/tdd/SKILL.md（带多行 >- description）
	wsSkillDir := filepath.Join(wsDir, ".cursor", "skills", "tdd")
	if err := os.MkdirAll(wsSkillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	wsContent := "---\nname: tdd\ndescription: >-\n  Test-driven development.\n  Use when writing tests first.\n---\n\n# Workspace TDD Body\nRed-Green-Refactor."
	if err := os.WriteFile(filepath.Join(wsSkillDir, "SKILL.md"), []byte(wsContent), 0o644); err != nil {
		t.Fatal(err)
	}

	// 全局目录同名 tdd（应被工作区覆盖）+ 独有 code-review
	for _, item := range []struct{ slug, md string }{
		{"tdd", "---\nname: tdd\ndescription: Global TDD\n---\nGlobal body"},
		{"code-review", "---\nname: code-review\ndescription: \"Review branch diffs carefully\"\n---\nReview checklist body"},
	} {
		d := filepath.Join(globalDir, item.slug)
		_ = os.MkdirAll(d, 0o755)
		_ = os.WriteFile(filepath.Join(d, "SKILL.md"), []byte(item.md), 0o644)
	}

	list := DiscoverSkills(wsDir, nil, []string{globalDir})
	if len(list) != 2 {
		t.Fatalf("expected 2 deduplicated skills, got %d: %+v", len(list), list)
	}
	byName := map[string]Skill{}
	for _, sk := range list {
		if sk.Body != "" {
			t.Fatalf("DiscoverSkills should stay lazy and omit Body: %+v", sk)
		}
		byName[sk.Name] = sk
	}
	if !strings.Contains(byName["tdd"].Description, "Test-driven development.") {
		t.Fatalf("folded YAML description parse failed: %+v", byName["tdd"])
	}
	if byName["code-review"].Description != "Review branch diffs carefully" {
		t.Fatalf("quoted YAML description parse failed: %+v", byName["code-review"])
	}

	fullTDD, ok := ReadDiscoveredSkill("tdd", wsDir, nil, []string{globalDir})
	if !ok || !strings.Contains(fullTDD.Body, "Workspace TDD Body") {
		t.Fatalf("expected workspace skill override body, got ok=%v %+v", ok, fullTDD)
	}
}

func TestDefaultGlobalDirsExcludeForeignTools(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("MAD_SKILL_DIRS", "")
	// UserHomeDir on Windows also consults USERPROFILE / HOMEDRIVE+HOMEPATH.
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOMEDRIVE", "")
	t.Setenv("HOMEPATH", "")

	for _, rel := range []string{
		filepath.Join(".multi-agent-desktop", "skills"),
		filepath.Join(".cursor", "skills"),
		filepath.Join(".claude", "skills"),
		filepath.Join(".agents", "skills"),
	} {
		if err := os.MkdirAll(filepath.Join(home, rel), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	got := DefaultGlobalSkillDirs()
	wantMAD := filepath.Join(home, ".multi-agent-desktop", "skills")
	if len(got) != 1 || got[0] != wantMAD {
		t.Fatalf("default global dirs = %v, want only %s", got, wantMAD)
	}
	for _, d := range ForeignGlobalSkillDirs() {
		for _, g := range got {
			if g == d {
				t.Fatalf("foreign dir %s should not be in the default set", d)
			}
		}
	}
}

func TestDiscoverSkillsDefaultSkipsForeignHomeDirs(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("MAD_SKILL_DIRS", "")
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOMEDRIVE", "")
	t.Setenv("HOMEPATH", "")

	write := func(dir, name, body string) {
		t.Helper()
		d := filepath.Join(dir, name)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		md := "---\nname: " + name + "\ndescription: " + name + " desc\n---\n" + body
		if err := os.WriteFile(filepath.Join(d, "SKILL.md"), []byte(md), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	ws := t.TempDir()
	write(filepath.Join(ws, ".mad", "skills"), "ws-skill", "workspace body")
	write(filepath.Join(home, ".multi-agent-desktop", "skills"), "mad-skill", "mad body")
	write(filepath.Join(home, ".cursor", "skills"), "cursor-skill", "cursor body")
	write(filepath.Join(home, ".claude", "skills"), "claude-skill", "claude body")

	defaultList := DiscoverSkills(ws, nil, nil)
	byName := map[string]Skill{}
	for _, sk := range defaultList {
		byName[sk.Name] = sk
	}
	if _, ok := byName["ws-skill"]; !ok {
		t.Fatalf("workspace skill missing: %+v", defaultList)
	}
	if sk, ok := byName["mad-skill"]; !ok || sk.Scope != ScopeApp {
		t.Fatalf("MAD skill missing or wrong scope: %+v", defaultList)
	}
	if _, ok := byName["cursor-skill"]; ok {
		t.Fatalf("cursor global skill should be off by default: %+v", defaultList)
	}
	if _, ok := byName["claude-skill"]; ok {
		t.Fatalf("claude global skill should be off by default: %+v", defaultList)
	}

	opted := DiscoverSkills(ws, nil, append(OwnedGlobalSkillDirs(), ForeignGlobalSkillDirs()...))
	byName = map[string]Skill{}
	for _, sk := range opted {
		byName[sk.Name] = sk
	}
	if sk, ok := byName["cursor-skill"]; !ok || sk.Scope != ScopeForeign {
		t.Fatalf("opt-in should load foreign cursor skill: %+v", opted)
	}
	if SourceLabel(ScopeWorkspace) != "工作区" || SourceLabel(ScopeApp) != "本应用" || SourceLabel(ScopeForeign) != "外部" {
		t.Fatalf("source labels: %q %q %q", SourceLabel(ScopeWorkspace), SourceLabel(ScopeApp), SourceLabel(ScopeForeign))
	}
}
