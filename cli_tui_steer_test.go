package main

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"

	"multi-agent-desktop/internal/agent"
	"multi-agent-desktop/internal/llm"
)

func withCLIColor(t *testing.T) {
	t.Helper()
	prev := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	t.Cleanup(func() { lipgloss.SetColorProfile(prev) })
}

func bannerFragments() []string {
	return []string{
		"已收下",
		"先回答你这句",
		"后台工作继续",
		"已接管当前这一轮",
		"插话：",
	}
}

func viewHasBanner(view string) string {
	for _, s := range bannerFragments() {
		if strings.Contains(view, s) {
			return s
		}
	}
	return ""
}

func queuedUserCell(m *cliModel, text string) (transcriptCell, bool) {
	want := strings.TrimSpace(text)
	for _, c := range m.cells {
		if c.kind == cellUser && strings.TrimSpace(c.raw) == want {
			return c, true
		}
	}
	return transcriptCell{}, false
}

func TestCLISteerTurnAcksIntent(t *testing.T) {
	withCLIColor(t)
	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	t.Cleanup(mgr.Shutdown)
	m := readyCLIModel(t, mgr, testWorkDir(t))
	m.width, m.height = 90, 28
	m.busy = true
	m.layout()

	_, _ = m.steerTurn("先改用另一个方案")
	m.layout()
	view := m.View()
	if hit := viewHasBanner(view); hit != "" {
		t.Fatalf("中途回车不应出现 %q：\n%s", hit, view)
	}
	c, ok := queuedUserCell(m, "先改用另一个方案")
	if !ok || !c.queued {
		t.Fatal("中途输入应立刻以灰显用户消息出现")
	}
	if !strings.Contains(m.renderCell(c), m.theme.Muted.Render("先改用另一个方案")) {
		t.Fatalf("排队中的用户消息应为灰色：\n%s", m.renderCell(c))
	}
	if !m.busy {
		t.Fatal("排队后不应结束这一轮")
	}

	_, _ = m.steerTurn("现在在干什么？")
	m.layout()
	view = m.View()
	if hit := viewHasBanner(view); hit != "" {
		t.Fatalf("中途问句不应出现 %q：\n%s", hit, view)
	}
	c, ok = queuedUserCell(m, "现在在干什么？")
	if !ok || !c.queued {
		t.Fatal("中途问句应排队并灰显，而不是另开旁问")
	}
	if !m.busy {
		t.Fatal("中途问句不应结束这一轮")
	}

	_, _ = m.steerTurn("停止")
	m.layout()
	view = m.View()
	if !strings.Contains(view, "已停止当前这一轮") {
		t.Fatalf("停止没有立刻可见的回应：\n%s", view)
	}
	// 前面两条仍在排队，打断后应变为继续工作
	if !m.busy {
		t.Fatal("还有排队消息时，停止当前轮后 busy 应保持")
	}
}

func TestCLIQueuedUserUndimsWhenInjected(t *testing.T) {
	withCLIColor(t)
	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	t.Cleanup(mgr.Shutdown)
	m := readyCLIModel(t, mgr, testWorkDir(t))
	m.width, m.height = 90, 28
	m.busy = true
	m.layout()

	q := "你现在能看到我的git 改动吗"
	_, _ = m.steerTurn(q)
	c, ok := queuedUserCell(m, q)
	if !ok || !c.queued {
		t.Fatal("中途问句应先以排队用户消息出现")
	}
	queuedView := m.renderCell(c)
	if !strings.Contains(queuedView, m.theme.Muted.Render(q)) {
		t.Fatalf("未并入前应为灰色：\n%s", queuedView)
	}
	if strings.Contains(m.View(), "插话") || viewHasBanner(m.View()) != "" {
		t.Fatalf("不应出现插话气泡或已收下一类文案：\n%s", m.View())
	}

	m.onEvent(cliMsg{
		event: "agent.message",
		data: map[string]any{
			"id":       m.agentID,
			"injected": true,
			"message":  llm.Message{Role: "user", Content: q},
		},
	})
	c, ok = queuedUserCell(m, q)
	if !ok || c.queued {
		t.Fatal("并入当前轮后应恢复为普通用户消息，且不重复追加一行")
	}
	var userCount int
	for _, cell := range m.cells {
		if cell.kind == cellUser && strings.TrimSpace(cell.raw) == q {
			userCount++
		}
	}
	if userCount != 1 {
		t.Fatalf("并入后用户消息重复了 %d 行", userCount)
	}
	got := m.renderCell(c)
	wantNormal := m.renderCell(transcriptCell{kind: cellUser, role: "你", raw: q, done: true})
	wantQueued := m.renderCell(transcriptCell{kind: cellUser, role: "你", raw: q, done: true, queued: true})
	if got != wantNormal {
		t.Fatalf("并入后应恢复为普通用户消息样式：\n%s", got)
	}
	if got == wantQueued {
		t.Fatalf("并入后不应再是灰显：\n%s", got)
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
		t.Fatal("旁问事件不该收掉主任务正在流式输出的那一条")
	}
	if m.cells[m.liveIdx].raw != "正在改文件…" {
		t.Fatalf("主任务流式文本被改写了: %q", m.cells[m.liveIdx].raw)
	}
	view := m.View()
	if strings.Contains(view, "现在还在改那个文件。") || strings.Contains(view, "插话") {
		t.Fatalf("不应再渲染单独的旁问助手回复：\n%s", view)
	}
	if !strings.Contains(view, "正在改文件…") {
		t.Fatalf("主任务流式文本消失了：\n%s", view)
	}
}

func TestCLISteerInterjectionStaysAboveLiveWork(t *testing.T) {
	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	t.Cleanup(mgr.Shutdown)
	m := readyCLIModel(t, mgr, testWorkDir(t))
	m.width, m.height = 100, 32
	m.busy = true
	m.cells = append(m.cells, transcriptCell{kind: cellUser, role: "你", raw: "请修复这个缺陷", done: true})
	m.liveWorkAt = len(m.cells)
	m.onEvent(cliMsg{
		event: "agent.reasoning",
		data:  map[string]any{"id": m.agentID, "reasoning": "先看当前改动。"},
	})
	if m.thinkIdx < 0 || m.liveWorkAt < 0 {
		t.Fatal("主任务思考簇没有建立")
	}

	_, _ = m.steerTurn("你现在还能看到我的消息吗")
	// 同一轮稍后的工具应插在仍在排队的用户消息前面，工作簇保持连续。
	m.onEvent(cliMsg{
		event: "agent.reasoning",
		data:  map[string]any{"id": m.agentID, "reasoning": "继续核对差异。"},
	})
	m.onEvent(cliMsg{
		event: "agent.tool",
		data: map[string]any{
			"id": m.agentID, "callId": "c1", "tool": "bash", "phase": "start",
			"content": "bash", "input": `{"command":"git diff"}`,
		},
	})
	m.onEvent(cliMsg{
		event: "agent.reasoning",
		data:  map[string]any{"id": m.agentID, "reasoning": "根据差异再改一处。"},
	})
	m.layout()

	userAt := -1
	var thinks, tools []int
	var kinds []string
	for i, c := range m.cells {
		switch c.kind {
		case cellUser:
			kinds = append(kinds, "user:"+c.raw)
			if c.raw == "你现在还能看到我的消息吗" {
				userAt = i
				if !c.queued {
					t.Fatal("尚未并入的中途消息应为排队灰显")
				}
			}
		case cellSystem:
			kinds = append(kinds, "system:"+c.raw)
			if viewHasBanner(c.raw) != "" {
				t.Fatalf("不应插入系统横幅：%q 顺序=%v", c.raw, kinds)
			}
		case cellAssistant:
			kinds = append(kinds, "assistant:"+c.role)
			if c.role == "插话" {
				t.Fatalf("不应出现插话助手气泡：顺序=%v", kinds)
			}
		case cellThink:
			kinds = append(kinds, "think")
			thinks = append(thinks, i)
		case cellTool:
			kinds = append(kinds, "tool:"+c.tool)
			tools = append(tools, i)
		default:
			kinds = append(kinds, "other")
		}
	}
	if userAt < 0 || len(thinks) == 0 || len(tools) == 0 {
		t.Fatalf("缺单元格：%v", kinds)
	}
	for _, i := range append(append([]int{}, thinks...), tools...) {
		if i > userAt {
			t.Fatalf("后续工作行应插在仍在排队的用户消息前面：顺序=%v", kinds)
		}
	}
	firstThink := m.cells[thinks[0]]
	if !strings.Contains(firstThink.raw, "先看当前改动。") || !strings.Contains(firstThink.raw, "继续核对差异。") {
		t.Fatalf("排队消息之后的思考应追加到原来那一块：%q 顺序=%v", firstThink.raw, kinds)
	}
	if len(thinks) != 2 {
		t.Fatalf("工具之后的新一轮思考应接在工作簇末尾，得到 2 块思考，实际=%d 顺序=%v", len(thinks), kinds)
	}
	if thinks[1] < tools[0] || thinks[1] > userAt {
		t.Fatalf("新一轮思考位置不对：顺序=%v", kinds)
	}
	if !strings.Contains(m.cells[thinks[1]].raw, "根据差异再改一处。") {
		t.Fatalf("新一轮思考内容不对：%q", m.cells[thinks[1]].raw)
	}
	view := m.View()
	if strings.Contains(view, "插话") || viewHasBanner(view) != "" {
		t.Fatalf("界面不应出现插话或已收下一类文案：\n%s", view)
	}
	idxUser := strings.Index(view, "你现在还能看到我的消息吗")
	idxThink := strings.Index(view, "思考中")
	if idxUser >= 0 && idxThink >= 0 && idxUser < idxThink {
		t.Fatalf("视图里排队的用户消息不应插进思考中间或上方工作簇里：\n%s", view)
	}
}

func TestCLIEscKeepsQueuedMessages(t *testing.T) {
	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	t.Cleanup(mgr.Shutdown)
	m := readyCLIModel(t, mgr, testWorkDir(t))
	m.width, m.height = 90, 28
	m.busy = true
	m.layout()

	_, _ = m.steerTurn("打断后接着看这句")
	_, _ = m.onKey(tea.KeyMsg{Type: tea.KeyEsc})
	m.layout()
	view := m.View()
	if !strings.Contains(view, "已停止当前轮。") && !strings.Contains(view, "已停止当前这一轮") {
		t.Fatalf("Esc 应停止当前轮：\n%s", view)
	}
	c, ok := queuedUserCell(m, "打断后接着看这句")
	if !ok || !c.queued {
		t.Fatal("Esc 后已排队的用户消息应保留")
	}
	if !m.busy {
		t.Fatal("还有排队消息时 Esc 后 busy 应保持，以便自动发出")
	}
	if hit := viewHasBanner(view); hit != "" {
		t.Fatalf("Esc 不应出现 %q：\n%s", hit, view)
	}
}

func TestCLIGitQuestionDoesNotOpenAsideOrJob(t *testing.T) {
	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	t.Cleanup(mgr.Shutdown)
	m := readyCLIModel(t, mgr, testWorkDir(t))
	m.width, m.height = 90, 28
	m.busy = true
	m.layout()

	_, _ = m.steerTurn("你现在能看到我的git 改动吗")
	m.layout()
	if len(mgr.List()) != 1 {
		t.Fatalf("中途问句不应自动开后台子会话，会话数=%d", len(mgr.List()))
	}
	view := m.View()
	if strings.Contains(view, "插话") || strings.Contains(view, "后台任务") || viewHasBanner(view) != "" {
		t.Fatalf("不应出现旁问气泡、后台任务或已收下文案：\n%s", view)
	}
	c, ok := queuedUserCell(m, "你现在能看到我的git 改动吗")
	if !ok || !c.queued {
		t.Fatal("该问句只应作为灰显用户消息排队")
	}
}
