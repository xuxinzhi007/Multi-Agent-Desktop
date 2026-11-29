package main

import (
	"strings"
	"testing"

	"multi-agent-desktop/internal/agent"
	"multi-agent-desktop/internal/llm"
)

func TestCLISteerTurnAcksIntent(t *testing.T) {
	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	t.Cleanup(mgr.Shutdown)
	m := readyCLIModel(t, mgr, testWorkDir(t))
	m.width, m.height = 90, 28
	m.busy = true
	m.layout()

	_, _ = m.steerTurn("先改用另一个方案")
	m.layout()
	view := m.View()
	if !strings.Contains(view, "已接管当前这一轮") {
		t.Fatalf("接管插话没有立刻可见的回应：\n%s", view)
	}
	if strings.Contains(view, "已并入当前这一轮") {
		t.Fatal("仍在使用旧的「已并入」提示")
	}
	if !m.busy {
		t.Fatal("接管后不应结束这一轮")
	}

	_, _ = m.steerTurn("现在在干什么？")
	m.layout()
	view = m.View()
	if !strings.Contains(view, "后台工作继续") {
		t.Fatalf("旁问没有立刻可见的回应：\n%s", view)
	}
	if !m.busy {
		t.Fatal("旁问不应结束这一轮")
	}

	_, _ = m.steerTurn("停止")
	m.layout()
	view = m.View()
	if !strings.Contains(view, "已停止当前工作") {
		t.Fatalf("停止没有立刻可见的回应：\n%s", view)
	}
	if m.busy {
		t.Fatal("停止后 busy 应为 false")
	}
}

func TestCLIOnEventAsideDoesNotFinalizeLiveStream(t *testing.T) {
	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	t.Cleanup(mgr.Shutdown)
	m := readyCLIModel(t, mgr, testWorkDir(t))
	m.width, m.height = 90, 28
	m.busy = true
	m.onEvent(cliMsg{
		event: "agent.delta",
		data:  map[string]any{"id": m.agentID, "delta": "正在改文件…"},
	})
	if m.liveIdx < 0 {
		t.Fatal("主任务流式输出没有进入 live cell")
	}
	m.onEvent(cliMsg{
		event: "agent.message",
		data: map[string]any{
			"id":    m.agentID,
			"aside": true,
			"message": llm.Message{
				Role:    "assistant",
				Content: "现在还在改那个文件。",
			},
		},
	})
	m.layout()
	if m.liveIdx < 0 {
		t.Fatal("旁问回答不该收掉主任务正在流式输出的那一条")
	}
	if m.cells[m.liveIdx].raw != "正在改文件…" {
		t.Fatalf("主任务流式文本被改写了: %q", m.cells[m.liveIdx].raw)
	}
	view := m.View()
	if !strings.Contains(view, "现在还在改那个文件。") {
		t.Fatalf("旁问回答没有出现在对话里：\n%s", view)
	}
	if !strings.Contains(view, "正在改文件…") {
		t.Fatalf("主任务流式文本消失了：\n%s", view)
	}
}
