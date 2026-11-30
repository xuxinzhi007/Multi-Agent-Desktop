package main

// cli_agents_ui_test.go 验证子智能体交互面板与可点击标签：
// 取代"输 /agents <序号>"的命令式切换。

import (
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"multi-agent-desktop/internal/clitui"
)

func TestAgentsPickerOpensWithSubAgents(t *testing.T) {
	m := burstTestModel(t)
	root := m.agentID
	child := m.mgr.Create("child1", "子任务一", "")
	child.ParentID = root
	m.width, m.height = 120, 28

	if !m.openAgentsPicker() {
		t.Fatal("有子会话时应能打开面板")
	}
	if !m.picker.Active() || m.picker.Kind() != "agents" {
		t.Fatalf("面板应激活且 kind=agents：active=%v kind=%q", m.picker.Active(), m.picker.Kind())
	}
}

func TestAgentsPickerEmptyReturnsFalse(t *testing.T) {
	m := burstTestModel(t)
	// 只有主会话自己，collaborationAgents 含 root，仍会开面板（含当前）。
	// 这里验证无 mgr 时不开。
	m.mgr = nil
	if m.openAgentsPicker() {
		t.Fatal("无会话内核时不该开面板")
	}
}

func TestTabClickSwitchesSession(t *testing.T) {
	m := burstTestModel(t)
	root := m.agentID
	child := m.mgr.Create("child1", "子任务一", "")
	child.ParentID = root
	m.width, m.height = 120, 28
	m.layout()

	// 找到子标签的水平起点：root 标签宽 + 2 空格分隔。
	tabs := m.sessionTabs()
	if len(tabs) < 2 {
		t.Fatalf("应有 root+child 两个标签，got %d", len(tabs))
	}
	childX := 0
	for _, tab := range tabs {
		if tab.ID == child.ID {
			break
		}
		childX += clitui.TextWidth(m.tabLabel(tab)) + 2
	}
	hit, ok := m.tabAtX(childX)
	if !ok || hit.ID != child.ID {
		t.Fatalf("点击子标签位置应命中子会话：ok=%v hit=%+v", ok, hit)
	}

	// 模拟点击顶部标签栏（Y=0）。
	_, _ = m.Update(tea.MouseMsg{X: childX, Y: 0, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	if m.agentID != child.ID {
		t.Fatalf("点击标签应切到子会话，got %s", m.agentID)
	}
}
func TestSubAgentTelemetryUpdatesItem(t *testing.T) {
	m := burstTestModel(t)
	m.cells = append(m.cells, transcriptCell{
		kind: cellSubAgent, callID: "b1", done: false,
		subAgents: []subAgentItem{{ChildID: "c1", Name: "子任务", Status: "running"}},
	})
	_, _ = m.Update(cliMsg{event: "agent.subtask", data: map[string]any{
		"parentId": m.agentID, "batchId": "b1", "phase": "telemetry",
		"childId": "c1", "turns": 5, "promptTokens": 10000, "cachedReadTokens": 8000,
	}})
	it := m.cells[len(m.cells)-1].subAgents[0]
	if it.Turns != 5 || it.PromptTokens != 10000 || it.CachedTokens != 8000 {
		t.Fatalf("遥测应更新子任务项：%+v", it)
	}
}
