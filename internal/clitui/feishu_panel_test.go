package clitui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

func feishuRoomsFixture() []FeishuRoom {
	return []FeishuRoom{
		{ID: "oc_a", Name: "产品群", Kind: "group", Lines: []FeishuLine{
			{ChatID: "oc_a", From: "张三", Text: "接口改完了吗", At: 1700000000},
		}},
		{ID: "oc_b", Name: "私聊·李四", Kind: "p2p", Lines: []FeishuLine{
			{ChatID: "oc_b", From: "李四", Text: "在吗", At: 1700000100},
		}},
	}
}

// 面板关着时来消息要记未读，状态栏才有东西显示。
func TestFeishuPanelCountsUnreadWhenClosed(t *testing.T) {
	p := NewFeishuPanel(DefaultTheme())
	p.Receive(FeishuLine{ChatID: "oc_a", From: "张三", Text: "一"}, feishuRoomsFixture())
	p.Receive(FeishuLine{ChatID: "oc_b", From: "李四", Text: "二"}, feishuRoomsFixture())
	if got := p.Unread(); got != 2 {
		t.Fatalf("未读数应为 2，实际 %d", got)
	}
}

// 打开面板看当前房间时，这个房间的新消息不该再记未读。
func TestFeishuPanelSkipsUnreadForActiveRoom(t *testing.T) {
	p := NewFeishuPanel(DefaultTheme())
	rooms := feishuRoomsFixture()
	p = p.Toggle(rooms, 80, 20)
	if got := p.Unread(); got != 0 {
		t.Fatalf("打开后当前房间应清零，实际 %d", got)
	}
	active := rooms[p.active]
	p.Receive(FeishuLine{ChatID: active.ID, From: "张三", Text: "新的"}, rooms)
	if got := p.Unread(); got != 0 {
		t.Fatalf("正在看的房间不应计未读，实际 %d", got)
	}
	other := "oc_b"
	if active.ID == "oc_b" {
		other = "oc_a"
	}
	p.Receive(FeishuLine{ChatID: other, From: "李四", Text: "别处"}, rooms)
	if got := p.Unread(); got != 1 {
		t.Fatalf("别的房间应计 1 条未读，实际 %d", got)
	}
}

// 切到另一个有未读的房间，那个房间的未读要被清掉。
func TestFeishuPanelSwitchClearsUnread(t *testing.T) {
	p := NewFeishuPanel(DefaultTheme())
	rooms := feishuRoomsFixture()
	// 两个房间都有未读：打开落在其中一个，另一个仍然挂着未读。
	p.Receive(FeishuLine{ChatID: "oc_a", From: "张三", Text: "一"}, rooms)
	p.Receive(FeishuLine{ChatID: "oc_b", From: "李四", Text: "二"}, rooms)
	p = p.Toggle(rooms, 80, 20)
	if p.Unread() != 1 {
		t.Fatalf("打开后应只剩另一个房间的 1 条未读，实际 %d", p.Unread())
	}
	p.HandleKey(tea.KeyMsg{Type: tea.KeyRight})
	if got := p.Unread(); got != 0 {
		t.Fatalf("切过去应清掉它的未读，实际还剩 %d", got)
	}
}

// Esc 要能关掉，主会话视图恢复。
func TestFeishuPanelEscCloses(t *testing.T) {
	p := NewFeishuPanel(DefaultTheme())
	p = p.Toggle(feishuRoomsFixture(), 80, 20)
	used := p.HandleKey(tea.KeyMsg{Type: tea.KeyEsc})
	if !used || p.Open() {
		t.Fatalf("Esc 应关面板，used=%v open=%v", used, p.Open())
	}
}

// 面板渲染要能看到消息正文，不能是空圆点。
func TestFeishuPanelViewShowsText(t *testing.T) {
	p := NewFeishuPanel(DefaultTheme())
	p = p.Toggle(feishuRoomsFixture(), 80, 20)
	view := p.View(20)
	for _, want := range []string{"飞书", "接口改完了吗"} {
		if !strings.Contains(view, want) {
			t.Fatalf("视图里缺 %q：\n%s", want, view)
		}
	}
}

// 没有房间时给提示，不能空白一片。
func TestFeishuPanelEmptyHint(t *testing.T) {
	p := NewFeishuPanel(DefaultTheme())
	p = p.Toggle(nil, 80, 20)
	if view := p.View(20); !strings.Contains(view, "还没有收到飞书消息") {
		t.Fatalf("空面板应给提示：\n%s", view)
	}
}

// 打开面板要直接跳到有未读的房间：用户按 ^F 就是为了看新消息。
func TestFeishuPanelOpensOnMostUnread(t *testing.T) {
	rooms := []FeishuRoom{
		{ID: "oc_a", Name: "产品群", Kind: "group", Lines: []FeishuLine{{Text: "旧的"}}},
		{ID: "oc_b", Name: "王五", Kind: "p2p", Lines: []FeishuLine{{Text: "新"}}},
	}
	p := NewFeishuPanel(DefaultTheme())
	p.Receive(FeishuLine{ChatID: "oc_b", From: "王五", Text: "新"}, rooms)
	p.Receive(FeishuLine{ChatID: "oc_b", From: "王五", Text: "又一条"}, rooms)
	p = p.Toggle(rooms, 70, 18)
	if p.rooms[p.active].ID != "oc_b" {
		t.Fatalf("应跳到有未读的房间，实际停在 %s", p.rooms[p.active].ID)
	}
	if p.Unread() != 0 {
		t.Fatalf("打开后未读应清零，实际 %d", p.Unread())
	}
}

// 面板要能看到房间列表和当前房间，不能只靠 ←/→ 猜。
func TestFeishuPanelShowsRoomTabs(t *testing.T) {
	rooms := feishuRoomsFixture()
	p := NewFeishuPanel(DefaultTheme())
	p = p.Toggle(rooms, 70, 18)
	view := p.View(18)
	for _, want := range []string{"产品群", "私聊·李四"} {
		if !strings.Contains(view, want) {
			t.Fatalf("标签栏里缺 %q：\n%s", want, view)
		}
	}
	if !strings.Contains(view, "[") || !strings.Contains(view, "]") {
		t.Fatalf("当前房间应有方块标记：\n%s", view)
	}
}

// 底部要有按键提示，否则用户不知道能干什么。
func TestFeishuPanelShowsKeyHints(t *testing.T) {
	p := NewFeishuPanel(DefaultTheme())
	p = p.Toggle(feishuRoomsFixture(), 70, 18)
	view := p.View(18)
	for _, want := range []string{"Esc 关闭", "滚轮", "PgUp/PgDn"} {
		if !strings.Contains(view, want) {
			t.Fatalf("按键提示里缺 %q：\n%s", want, view)
		}
	}
}

// 有未读时标题要报总数，让用户一眼看到有多少。
func TestFeishuPanelTitleShowsUnreadCount(t *testing.T) {
	rooms := feishuRoomsFixture()
	p := NewFeishuPanel(DefaultTheme())
	p.Receive(FeishuLine{ChatID: "oc_a", From: "张三", Text: "一"}, rooms)
	p.Receive(FeishuLine{ChatID: "oc_b", From: "李四", Text: "二"}, rooms)
	// 列表里没传 Unread，未读只存在于面板内部；Sync 再去一次让它落到房间上。
	p = p.Sync(rooms, 70, 18)
	view := p.View(18)
	if !strings.Contains(view, "条未读") {
		t.Fatalf("标题应报未读总数：\n%s", view)
	}
}

// 面板打开时滚轮要能滚，不能只认方向键。
func TestFeishuPanelHandlesMouseWheel(t *testing.T) {
	var lines []FeishuLine
	for i := 0; i < 80; i++ {
		lines = append(lines, FeishuLine{ChatID: "oc_a", From: "张三", Text: "消息内容占一行", At: 1700000000})
	}
	rooms := []FeishuRoom{{ID: "oc_a", Name: "产品群", Kind: "group", Lines: lines}}
	p := NewFeishuPanel(DefaultTheme())
	p = p.Toggle(rooms, 70, 18)

	before := p.offset
	used := p.HandleMouse(tea.MouseMsg{Action: tea.MouseActionPress, Button: tea.MouseButtonWheelDown})
	if !used {
		t.Fatal("滚轮应被面板消费")
	}
	if p.offset == before {
		t.Fatalf("滚轮下滚没生效：offset 仍是 %d", p.offset)
	}

	afterDown := p.offset
	p.HandleMouse(tea.MouseMsg{Action: tea.MouseActionPress, Button: tea.MouseButtonWheelUp})
	if p.offset >= afterDown {
		t.Fatalf("滚轮上滚没生效：%d -> %d", afterDown, p.offset)
	}
}

// 面板关着时不能吞掉滚轮：那时滚轮该给主 transcript。
func TestFeishuPanelIgnoresMouseWhenClosed(t *testing.T) {
	p := NewFeishuPanel(DefaultTheme())
	used := p.HandleMouse(tea.MouseMsg{Action: tea.MouseActionPress, Button: tea.MouseButtonWheelDown})
	if used {
		t.Fatal("面板关着时不该消费滚轮")
	}
}

// 超长群名要截断，否则一个标签就占满整行，后面的房间全看不见。
func TestFeishuPanelTruncatesLongRoomName(t *testing.T) {
	rooms := []FeishuRoom{
		{ID: "oc_a", Name: "Agent的执行小群 卢锐勇, 龙昌华, 汪林枫, 徐新志等9人", Kind: "group", Lines: []FeishuLine{{Text: "x"}}},
		{ID: "oc_b", Name: "产品群", Kind: "group", Lines: []FeishuLine{{Text: "y"}}},
	}
	p := NewFeishuPanel(DefaultTheme())
	p = p.Sync(rooms, 60, 16)
	view := p.View(16)
	if !strings.Contains(view, "产品群") {
		t.Fatalf("长群名挤掉了后面的房间：\n%s", view)
	}
	for _, ln := range strings.Split(view, "\n") {
		if lipgloss.Width(ln) > 60 {
			t.Fatalf("行超宽 %d：%q", lipgloss.Width(ln), ln)
		}
	}
}

// Sync 不能把调用方已经知道的未读抹掉。
func TestFeishuPanelSyncKeepsIncomingUnread(t *testing.T) {
	rooms := []FeishuRoom{
		{ID: "oc_a", Name: "产品群", Kind: "group", Unread: 5, Lines: []FeishuLine{{Text: "x"}}},
	}
	p := NewFeishuPanel(DefaultTheme())
	p = p.Sync(rooms, 70, 16)
	if got := p.Unread(); got != 5 {
		t.Fatalf("Sync 把传进来的未读抹了：%d", got)
	}
}

func longRoom(n int) []FeishuRoom {
	var lines []FeishuLine
	for i := 0; i < n; i++ {
		lines = append(lines, FeishuLine{ChatID: "oc_a", From: "张三", Text: "消息内容占一行", At: int64(1700000000 + i)})
	}
	return []FeishuRoom{{ID: "oc_a", Name: "产品群", Kind: "group", Lines: lines}}
}

// 内容超视口时要画滚动条，否则用户不知道自己在哪、还剩多少。
func TestFeishuPanelShowsScrollbar(t *testing.T) {
	p := NewFeishuPanel(DefaultTheme())
	p = p.Sync(longRoom(100), 60, 16)
	view := p.View(16)
	if !strings.Contains(view, "┃") || !strings.Contains(view, "│") {
		t.Fatalf("没有滚动条：\n%s", view)
	}
}

// 内容装得下时不该画滚动条，白占一列。
func TestFeishuPanelHidesScrollbarWhenFits(t *testing.T) {
	p := NewFeishuPanel(DefaultTheme())
	p = p.Sync(feishuRoomsFixture(), 70, 30)
	view := p.View(30)
	if strings.Contains(view, "┃") {
		t.Fatalf("内容装得下时不该有滚动条：\n%s", view)
	}
}

// 关键回归：滚到底不能超出，末尾不能出现空白。
func TestFeishuPanelScrollClampsAtBottom(t *testing.T) {
	p := NewFeishuPanel(DefaultTheme())
	p = p.Toggle(longRoom(100), 60, 16)
	// 连滚到底还继续滚，验证夹住不越界。
	for i := 0; i < 1000; i++ {
		p.HandleMouse(tea.MouseMsg{Action: tea.MouseActionPress, Button: tea.MouseButtonWheelDown})
	}
	lines := p.cachedLines()
	want := len(lines) - p.bodyHeight()
	if p.offset != want {
		t.Fatalf("滚到底后 offset 应为 %d，实际 %d（滚过头了）", want, p.offset)
	}
	// 最后一屏必须有内容，不能整屏空白。
	view := p.View(16)
	if !strings.Contains(view, "消息内容占一行") {
		t.Fatalf("滚到底看不到内容：\n%s", view)
	}
}

// 滚轮一次只走一行：跳太多会跨过想看的那句。
func TestFeishuPanelWheelStepsOneLine(t *testing.T) {
	p := NewFeishuPanel(DefaultTheme())
	p = p.Toggle(longRoom(100), 60, 16)
	before := p.offset
	p.HandleMouse(tea.MouseMsg{Action: tea.MouseActionPress, Button: tea.MouseButtonWheelDown})
	if p.offset-before != feishuWheelStep {
		t.Fatalf("滚轮步长应为 %d，实际 %d", feishuWheelStep, p.offset-before)
	}
}

// 折行结果要缓存：同一帧重复 View 不能重算。
func TestFeishuPanelCachesRenderedLines(t *testing.T) {
	p := NewFeishuPanel(DefaultTheme())
	p = p.Sync(longRoom(100), 60, 16)
	_ = p.View(16)
	first := p.lines
	if len(first) == 0 {
		t.Fatal("首次渲染应当填充缓存")
	}
	// 同一份数据换 slice 指针再渲染，缓存命中就不该重算。
	_ = p.View(16)
	if len(p.lines) != len(first) {
		t.Fatal("缓存行数变了")
	}
	if p.linesKey == "" {
		t.Fatal("缓存 key 应被记住")
	}
}

// 标题要报行号范围，让人知道看到第几行了。
func TestFeishuPanelTitleShowsLineRange(t *testing.T) {
	p := NewFeishuPanel(DefaultTheme())
	p = p.Sync(longRoom(100), 60, 16)
	view := p.View(16)
	if !strings.Contains(view, "/") || !strings.Contains(view, "-") {
		t.Fatalf("标题应显示行号范围：\n%s", view)
	}
}
