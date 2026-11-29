package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"multi-agent-desktop/internal/agent"
	"multi-agent-desktop/internal/approval"
	"multi-agent-desktop/internal/llm"
	"multi-agent-desktop/internal/skill"
)

func TestCmdSkillsShowsSourcesAndContextListsInjected(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("MAD_SKILL_DIRS", "")

	cwd := testWorkDir(t)
	writeTrialSkill(t, cwd, "ws-review", "工作区审查步骤\n\n先写测试。")
	if err := os.MkdirAll(filepath.Join(home, ".multi-agent-desktop", "skills", "mad-guide"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".multi-agent-desktop", "skills", "mad-guide", "SKILL.md"), []byte("---\nname: mad-guide\ndescription: 本应用指南\n---\n\nMAD body"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".cursor", "skills", "cursor-only"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".cursor", "skills", "cursor-only", "SKILL.md"), []byte("---\nname: cursor-only\ndescription: 外部技能\n---\n\nShould stay hidden"), 0o644); err != nil {
		t.Fatal(err)
	}

	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	mgr.SetApprovals(approval.New(func(string, any) {}))
	t.Cleanup(mgr.Shutdown)
	m := readyCLIModel(t, mgr, cwd)
	m.width, m.height = 120, 30

	out, prompt := m.cmdSkills("")
	if prompt != "" {
		t.Fatalf("listing should not submit a prompt, got %q", prompt)
	}
	if !strings.Contains(out, "ws-review") || !strings.Contains(out, "[工作区]") {
		t.Fatalf("/skills should label workspace source:\n%s", out)
	}
	if !strings.Contains(out, "mad-guide") || !strings.Contains(out, "[本应用]") {
		t.Fatalf("/skills should label MAD source:\n%s", out)
	}
	if strings.Contains(out, "cursor-only") {
		t.Fatalf("foreign skill should stay hidden by default:\n%s", out)
	}
	if !strings.Contains(out, "MAD_ENABLE_EXTERNAL_SKILLS=1") {
		t.Fatalf("/skills should tell the user how to opt in:\n%s", out)
	}

	ctx := m.cmdContext()
	if !strings.Contains(ctx, "本轮注入技能") || !strings.Contains(ctx, "ws-review") || !strings.Contains(ctx, "mad-guide") {
		t.Fatalf("/context should list this turn's injected skills:\n%s", ctx)
	}
	if strings.Contains(ctx, "cursor-only") {
		t.Fatalf("/context must not list foreign skills when they were not imported:\n%s", ctx)
	}
}

func TestCmdSkillsNameShowsFullBodyWithoutActivating(t *testing.T) {
	cwd := testWorkDir(t)
	marker := "VISIBLE-SKILL-BODY-MARKER-完整正文"
	writeTrialSkill(t, cwd, "review-flow", "检查步骤\n\n"+marker+"\n最后复查。")

	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	mgr.SetApprovals(approval.New(func(string, any) {}))
	t.Cleanup(mgr.Shutdown)
	m := readyCLIModel(t, mgr, cwd)
	m.width, m.height = 100, 28
	m.layout()

	_, cmd := m.execSlash("/skills", "review-flow")
	if cmd != nil {
		t.Fatal("/skills <name> without a task should show the body, not activate")
	}
	out := m.plainTranscript()
	if !strings.Contains(out, marker) {
		t.Fatalf("/skills <name> should show the full body:\n%s", out)
	}
	if !strings.Contains(out, "工作区") && !strings.Contains(out, skill.SourceLabel(skill.ScopeWorkspace)) {
		t.Fatalf("/skills <name> should show the source:\n%s", out)
	}
	if strings.Contains(out, "严格遵循") {
		t.Fatalf("viewing a skill should not claim 严格遵循:\n%s", out)
	}
}
