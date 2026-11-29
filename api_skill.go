package main

// 技能与能力清单。

import (
	"fmt"
	"strings"

	"multi-agent-desktop/internal/skill"
	"multi-agent-desktop/internal/workdir"
)

func skillViewOf(sk skill.Skill) SkillView {
	scope := sk.Scope
	if scope == "" {
		scope = skill.ScopeApp
	}
	return SkillView{
		ID:          sk.ID,
		Name:        sk.Name,
		Description: sk.Description,
		Body:        sk.Body,
		Scope:       scope,
		Source:      skill.SourceLabel(scope),
		Path:        sk.Path,
		UpdatedAt:   sk.UpdatedAt,
	}
}

func (s *API) skillsWorkDir(agentID string) string {
	if s != nil && s.mgr != nil {
		if a, ok := s.mgr.Get(agentID); ok {
			if dir := a.EffectiveWorkDir(s.mgr); strings.TrimSpace(dir) != "" {
				return dir
			}
		}
	}
	if s != nil {
		return s.GetWorkDir()
	}
	return ""
}

// ListSkills 返回当前工作区可见的全部技能（不含正文），并标明来源。
// agentID 非空时按该会话的工作目录扫描；否则用应用默认工作目录。
func (s *API) ListSkills(agentID string) []SkillView {
	var list []skill.Skill
	if s != nil && s.mgr != nil {
		list = s.mgr.ListSkillsFor(s.skillsWorkDir(agentID))
	} else if skillStore != nil {
		list = skillStore.List()
	}
	out := make([]SkillView, 0, len(list))
	for _, sk := range list {
		v := skillViewOf(sk)
		v.Body = ""
		out = append(out, v)
	}
	return out
}

// ReadSkill 取一条技能的全文。优先按当前会话工作区的发现规则读取。
func (s *API) ReadSkill(id string, agentID string) (SkillView, error) {
	if s != nil && s.mgr != nil {
		if sk, ok := s.mgr.ReadSkillFor(s.skillsWorkDir(agentID), id); ok {
			return skillViewOf(sk), nil
		}
	}
	if skillStore == nil {
		return SkillView{}, fmt.Errorf("技能库还没准备好")
	}
	sk, ok := skillStore.Read(id)
	if !ok {
		return SkillView{}, fmt.Errorf("没有这条技能")
	}
	return skillViewOf(sk), nil
}

// SaveSkill 新建或改写一条技能。同名覆盖。
func (s *API) SaveSkill(name, description, body string) (SkillView, error) {
	if skillStore == nil {
		return SkillView{}, fmt.Errorf("技能库还没准备好")
	}
	sk, err := skillStore.Save(name, description, body)
	if err != nil {
		return SkillView{}, err
	}
	return skillViewOf(sk), nil
}

// DeleteSkill 删掉一条技能。
func (s *API) DeleteSkill(id string) error {
	if skillStore == nil {
		return fmt.Errorf("技能库还没准备好")
	}
	return skillStore.Delete(id)
}

// SkillDir 返回技能文件所在目录，用户可以直接用编辑器改。
func (s *API) SkillDir() string {
	if skillStore == nil {
		return ""
	}
	return skillStore.Dir()
}

// AgentCapabilities 列出这个会话此刻真正拥有的能力。
// 界面上「它能干什么」不该靠用户猜，也不该把没装上的能力算进去。
func (s *API) AgentCapabilities(agentID string) []Capability {
	a, ok := s.mgr.Get(agentID)
	if !ok {
		return nil
	}
	sn := a.Snapshot()
	dir := a.EffectiveWorkDir(s.mgr)
	hasDir := dir != "" && !workdir.TooBroad(dir)
	hasModel := sn.LLMCfg != nil && sn.LLMCfg.Provider != "" && sn.LLMCfg.Provider != "mock"
	if !hasModel {
		base := s.mgr.LLMConfig()
		hasModel = base.Provider != "" && base.Provider != "mock"
	}

	fileWhy := "这个会话还没有可用的文件夹"
	out := []Capability{}
	add := func(name, kind, detail string, ready bool, why string) {
		if !ready && why == "" {
			why = fileWhy
		}
		out = append(out, Capability{Name: name, Kind: kind, Detail: detail, Ready: ready, Why: why})
	}
	add("read_file", "工具", "读工作目录内的文件", hasDir, "")
	add("write_file", "工具", "写文件，写前给 diff 并等审批", hasDir, "")
	add("edit_file", "工具", "按片段改文件，写前给 diff", hasDir, "")
	add("bash", "工具", "在工作目录执行命令，60 秒上限，危险命令前置拦截", hasDir, "")
	add("web_fetch", "工具", "无头抓取 HTTP/HTTPS 网页正文与链接（无需浏览器窗口）", true, "")
	add("list_agents", "工具", "看现在有哪些会话", true, "")
	add("ask_agent", "工具", "把任务交给已有会话并等回复", hasModel, "这个会话还没有模型")
	add("create_agent", "工具", "建子会话；名额满时复用空闲子会话", hasModel, "这个会话还没有模型")
	add("delegate", "工具", "把任务切成 1-3 块并行做，各自独立工作树", hasDir && sn.Depth < 2, "没有文件夹，或已到嵌套上限")
	add("list_notes", "工具", "查知识库", true, "")
	add("save_note", "工具", "把结论写进知识库", true, "")
	add("set_profile", "工具", "改自己的名字、简介、目录", true, "")
	skills := []skill.Skill{}
	if s.mgr != nil {
		skills = s.mgr.ListSkillsFor(dir)
	} else if skillStore != nil {
		skills = skillStore.List()
	}
	if len(skills) > 0 || skillStore != nil {
		add("read_skill", "工具", "取技能全文", true, "")
	}
	if skillStore != nil {
		add("save_skill", "工具", "把可复用步骤沉淀成技能", true, "")
	}
	for _, sk := range skills {
		d := sk.Description
		if d == "" {
			d = "（没有描述）"
		}
		src := skill.SourceLabel(sk.Scope)
		add(sk.Name, "技能", src+" · "+d, true, "")
	}
	return out
}
