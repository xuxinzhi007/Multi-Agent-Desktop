package main

import (
	"context"
	"strings"
	"testing"

	"multi-agent-desktop/internal/agent"
	"multi-agent-desktop/internal/clitui"
	"multi-agent-desktop/internal/feishu"
	"multi-agent-desktop/internal/llm"
)

// fakeFeishu 冒充 Hub，给 TUI 提供房间列表。
type fakeFeishu struct{ rooms []feishu.Room }

func (f *fakeFeishu) Rooms() []feishu.Room { return f.rooms }

func newFeishuTestModel(t *testing.T) *cliModel {
	t.Helper()
	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	t.Cleanup(mgr.Shutdown)
	a := mgr.Create("feishu-case", "本地", "")
	m := newCLIModel(context.Background(), mgr, a.ID, t.TempDir(), false)
	m.width, m.height = 120, 30
	return m
}

// 飞书来消息：只加未读标记，主会话 transcript 不能被动到。
func TestFeishuInboundMarksUnreadWithoutTouchingSession(t *testing.T) {
	m := newFeishuTestModel(t)
	m.feishuSrc = &fakeFeishu{rooms: []feishu.Room{
		{ID: "oc_a", Name: "产品群", Kind: "group"},
	}}
	before := len(m.cells)

	m.onEvent(cliMsg{event: "feishu.inbound", data: clitui.FeishuLine{
		ChatID: "oc_a", ChatName: "产品群", ChatKind: "group", From: "张三", Text: "接口改完了吗",
	}})

	if got := m.feishu.Unread(); got != 1 {
		t.Fatalf("应当记 1 条未读，实际 %d", got)
	}
	if len(m.cells) != before {
		t.Fatalf("主会话 transcript 不该被飞书消息改动：前 %d 后 %d", before, len(m.cells))
	}
	if !strings.Contains(m.statusLine(), "飞书 1") {
		t.Fatalf("状态栏应有未读标记：\n%s", m.statusLine())
	}
}

// 打开面板就能看到消息，Esc 之后回到主会话视图，会话还是原来那个。
func TestFeishuInboxOpensAndCloses(t *testing.T) {
	m := newFeishuTestModel(t)
	m.feishuSrc = &fakeFeishu{rooms: []feishu.Room{
		{ID: "oc_a", Name: "产品群", Kind: "group", Messages: []feishu.Line{
			{From: "张三", Text: "接口改完了吗", At: 1700000000},
		}},
	}}
	agentBefore := m.agentID

	model, _ := m.openFeishu()
	m = model.(*cliModel)
	if !m.feishu.Open() {
		t.Fatal("面板应当打开")
	}
	view := m.feishu.View(max(4, m.height-1))
	if !strings.Contains(view, "接口改完了吗") {
		t.Fatalf("面板里应能看到消息：\n%s", view)
	}
	m.feishu = m.feishu.Close()
	if m.agentID != agentBefore {
		t.Fatalf("看飞书不该切走会话：%s → %s", agentBefore, m.agentID)
	}
}

// 没接上 Hub 时要说清楚原因，不能静默无反应。
func TestFeishuInboxExplainsWhyOff(t *testing.T) {
	m := newFeishuTestModel(t)
	m.feishuOffWhy = "飞书已被 multi-agent-desktop 占用"
	before := len(m.cells)
	model, _ := m.openFeishu()
	m = model.(*cliModel)
	if len(m.cells) == before {
		t.Fatal("没接上时要给出提示")
	}
	found := false
	for _, c := range m.cells[before:] {
		if strings.Contains(c.raw, "占用") {
			found = true
		}
	}
	if !found {
		t.Fatal("提示里要说明被谁占用")
	}
}

// 终端接飞书必须是只读的：任何写钩子挂上都会让飞书那边多出回复。
func TestCLIFeishuHooksAreReadOnly(t *testing.T) {
	h := cliFeishuHooks()
	if h.Run != nil || h.Reply != nil || h.Working != nil || h.Patch != nil ||
		h.React != nil || h.Actions != nil {
		t.Fatalf("终端不该挂任何写钩子：%+v", h)
	}
	if h.Dial == nil {
		t.Fatal("Dial 要挂上，否则连不上长连接")
	}
}
