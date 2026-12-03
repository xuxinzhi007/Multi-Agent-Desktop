package agent

import (
	"context"
	"encoding/json"
	"strings"

	"multi-agent-desktop/internal/tool"
	"multi-agent-desktop/internal/workdir"
)

type setProfileTool struct {
	m  *Manager
	id string
}

func (*setProfileTool) Name() string { return "set_profile" }

func (*setProfileTool) Description() string {
	return "修改自己的名字、简介、模型指令或工作目录。参数 name、role、persona、dir 至少填一个。role 是侧栏里给人看的那一行；persona 是写进你系统提示的职责指令，需要长规则时用 persona（role 一行放不下）。dir 必须是一个项目文件夹。不要改别人的资料。"
}

func (*setProfileTool) Writes() bool { return true }

func (*setProfileTool) Schema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"name": {"type": "string"},
			"role": {"type": "string"},
			"persona": {"type": "string"},
			"dir": {"type": "string"}
		},
		"additionalProperties": false
	}`)
}

func (t *setProfileTool) Execute(_ context.Context, raw json.RawMessage) tool.Result {
	var in struct {
		Name    string `json:"name"`
		Role    string `json:"role"`
		Persona string `json:"persona"`
		Dir     string `json:"dir"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return tool.Fail("cannot parse arguments: %v", err)
	}
	in.Name = strings.TrimSpace(in.Name)
	in.Role = strings.TrimSpace(in.Role)
	in.Persona = strings.TrimSpace(in.Persona)
	in.Dir = strings.TrimSpace(in.Dir)
	if in.Name == "" && in.Role == "" && in.Persona == "" && in.Dir == "" {
		return tool.Fail("name、role、persona、dir 至少填一个")
	}
	self, ok := t.m.Get(t.id)
	if !ok {
		return tool.Fail("当前会话已经不存在")
	}
	if in.Name != "" && in.Name != self.Snapshot().Name {
		if other, err := t.m.FindByName(in.Name); err == nil && other.ID != self.ID {
			return tool.Fail("已经有叫 %s 的会话", in.Name)
		}
	}
	if in.Dir != "" {
		if workdir.TooBroad(in.Dir) {
			return tool.Fail("%s", workdir.RejectReason)
		}
		if err := t.m.SetAgentWorkDir(self.ID, in.Dir); err != nil {
			return tool.Fail("%v", err)
		}
	}
	if in.Name != "" || in.Role != "" {
		if err := t.m.SetProfile(self.ID, in.Name, in.Role); err != nil {
			return tool.Fail("%v", err)
		}
	}
	if in.Persona != "" {
		if err := t.m.SetPersona(self.ID, in.Persona); err != nil {
			return tool.Fail("%v", err)
		}
	}
	t.m.Emit("agent.config", self.viewMap())
	sn := self.Snapshot()
	out := "已更新自己的资料：" + sn.Name + " · " + sn.Role
	if in.Persona != "" {
		out += "\n模型指令（persona）已更新。"
	}
	return tool.OK(out)
}
