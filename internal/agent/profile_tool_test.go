package agent

import (
	"context"
	"testing"

	"multi-agent-desktop/internal/llm"
	"multi-agent-desktop/internal/tool"
)

func TestSetProfileUpdatesSelf(t *testing.T) {
	m := NewManager(llm.Config{}, func(string, any) {})
	a := m.Create("a", "甲", "旧简介")
	res := (&setProfileTool{m: m, id: a.ID}).Execute(context.Background(), []byte(`{"name":"前端","role":"负责这个仓库的界面","dir":"/tmp/proj"}`))
	if res.Status != tool.StatusOK {
		t.Fatal(res.Content)
	}
	sn := a.Snapshot()
	if sn.Name != "前端" || sn.Role != "负责这个仓库的界面" || sn.WorkDir != "/tmp/proj" {
		t.Fatalf("name=%q role=%q dir=%q", sn.Name, sn.Role, sn.WorkDir)
	}
	if !sn.BioPinned {
		t.Fatal("agent-written bio should stay")
	}
}

func TestSetProfileRejectsBroadDir(t *testing.T) {
	m := NewManager(llm.Config{}, func(string, any) {})
	a := m.Create("a", "甲", "r")
	res := (&setProfileTool{m: m, id: a.ID}).Execute(context.Background(), []byte(`{"dir":"/"}`))
	if res.Status == tool.StatusOK {
		t.Fatal(res.Content)
	}
}

func TestSetProfileSetsPersona(t *testing.T) {
	m := NewManager(llm.Config{}, func(string, any) {})
	a := m.Create("a", "甲", "旧简介")
	res := (&setProfileTool{m: m, id: a.ID}).Execute(context.Background(),
		[]byte(`{"role":"侧栏简介","persona":"你是质量审判官。只找真实问题，不吹彩虹屁。"}`))
	if res.Status != tool.StatusOK {
		t.Fatal(res.Content)
	}
	sn := a.Snapshot()
	if sn.Role != "侧栏简介" || sn.Persona != "你是质量审判官。只找真实问题，不吹彩虹屁。" {
		t.Fatalf("role=%q persona=%q", sn.Role, sn.Persona)
	}
}

// persona 与 role 解耦：只写模型指令，不能把侧栏简介顶掉。
func TestSetPersonaKeepsRole(t *testing.T) {
	m := NewManager(llm.Config{}, func(string, any) {})
	a := m.Create("a", "甲", "侧栏简介")
	if err := m.SetPersona(a.ID, "你是审判官"); err != nil {
		t.Fatal(err)
	}
	sn := a.Snapshot()
	if sn.Role != "侧栏简介" || sn.Persona != "你是审判官" {
		t.Fatalf("role=%q persona=%q", sn.Role, sn.Persona)
	}
}
