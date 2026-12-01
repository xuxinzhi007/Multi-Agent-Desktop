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

// RoomsSince 让假实现也支持增量：每次都全量返回，rev 恒定。
func (f *fakeFeishu) RoomsSince(since uint64) ([]feishu.Room, uint64) {
	return f.rooms, 1
}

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

// 终端接飞书不会替人回消息。
//
// 判定标准不是「没有任何写钩子」——收尾残留卡片确实需要 Patch/Reply。
// 真正的不变量是：能开一轮对话的钩子一个都不能有。
// Run 一挂，飞书来消息就会落到终端这个进程去做，主会话被占。
func TestCLIFeishuHooksNeverAnswerMessages(t *testing.T) {
	h := cliFeishuHooks()
	if h.Run != nil {
		t.Fatal("终端不能在飞书消息上跑模型")
	}
	if h.Working != nil {
		t.Fatal("终端不该新建处理中卡片")
	}
	if h.Actions != nil || h.Decide != nil {
		t.Fatal("终端不该处理审批按钮")
	}
	if h.Claim != nil {
		t.Fatal("终端不该给飞书消息分配会话")
	}
	if h.Dial == nil {
		t.Fatal("Dial 要挂上，否则连不上长连接")
	}
	// Patch / Reply 是收尾能力：上次进程被杀留下的卡片要靠它收掉。
	if h.Patch == nil {
		t.Fatal("缺少 Patch，残留卡片永远收不掉")
	}
}

// 长任务里 cell 不能无限涨：超上限要折叠，但保留最近的记录。
func TestTrimCellsFoldsOldRecords(t *testing.T) {
	m := newFeishuTestModel(t)
	for i := 0; i < maxLiveCells*2; i++ {
		m.cells = append(m.cells, transcriptCell{kind: cellUser, role: "你", raw: "第 N 轮", done: true})
	}
	m.trimCells()
	if len(m.cells) > maxLiveCells {
		t.Fatalf("折叠后仍超上限：%d > %d", len(m.cells), maxLiveCells)
	}
	// 第一条必须是折叠提示，而不是某轮真实内容。
	if !strings.Contains(m.cells[0].raw, "已折叠") {
		t.Fatalf("首条应是折叠提示：%q", m.cells[0].raw)
	}
	// 最新的记录必须还在。
	if len(m.cells) < 2 {
		t.Fatal("折叠把最新记录也切掉了")
	}
}

// 正在流式的 cell 不能被折掉，否则回答会凭空消失。
func TestTrimCellsKeepsRunningCell(t *testing.T) {
	m := newFeishuTestModel(t)
	for i := 0; i < maxLiveCells*2; i++ {
		m.cells = append(m.cells, transcriptCell{kind: cellUser, raw: "x", done: true})
	}
	// 末尾放一个还在跑的。
	m.cells = append(m.cells, transcriptCell{kind: cellAssistant, raw: "正在回答", done: false})
	lastIdx := len(m.cells) - 1
	m.trimCells()
	if m.cells[len(m.cells)-1].raw != "正在回答" {
		t.Fatal("流式中的 cell 被折叠了")
	}
	_ = lastIdx
}
