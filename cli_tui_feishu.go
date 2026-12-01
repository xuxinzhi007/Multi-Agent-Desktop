package main

import (
	"multi-agent-desktop/internal/clitui"
	"multi-agent-desktop/internal/feishu"

	tea "github.com/charmbracelet/bubbletea"
)

// feishuSource 是终端看飞书消息需要的最小能力。
//
// TUI 不直接依赖 Hub：CLI 里 Hub 可能没接上（没配置、或被桌面占着锁），
// 这时飞书面板显示「未接上」，其余功能照常。测试也能塞一个假实现。
type feishuSource interface {
	Rooms() []feishu.Room
	RoomsSince(since uint64) ([]feishu.Room, uint64)
}

// feishuRooms 把 Hub 的房间记录转成面板要的形状。
//
// 走增量：只把变过的房间重新转一遍，其余复用上次的结果。
// 群多、消息密的时候这能把每次刷新的开销压到常数级。
func (m *cliModel) feishuRooms() []clitui.FeishuRoom {
	if m.feishuSrc == nil {
		return nil
	}
	changed, rev := m.feishuSrc.RoomsSince(m.feishuRev)
	if len(changed) == 0 && m.feishuCache != nil {
		return m.feishuCache
	}
	m.feishuRev = rev

	// 按 ID 合并：变过的整块替换，没变的保持原对象。
	byID := make(map[string]clitui.FeishuRoom, len(m.feishuCache)+len(changed))
	order := make([]string, 0, len(m.feishuCache)+len(changed))
	for _, r := range m.feishuCache {
		byID[r.ID] = r
		order = append(order, r.ID)
	}
	for _, r := range changed {
		if _, ok := byID[r.ID]; !ok {
			order = append(order, r.ID)
		}
		byID[r.ID] = toPanelRoom(r)
	}
	out := make([]clitui.FeishuRoom, 0, len(order))
	for _, id := range order {
		out = append(out, byID[id])
	}
	m.feishuCache = out
	return out
}

// toPanelRoom 把 feishu.Room 转成面板用的形状。
func toPanelRoom(r feishu.Room) clitui.FeishuRoom {
	lines := make([]clitui.FeishuLine, 0, len(r.Messages))
	for _, ln := range r.Messages {
		lines = append(lines, clitui.FeishuLine{
			ChatID:   r.ID,
			ChatName: r.Name,
			ChatKind: r.Kind,
			From:     ln.From,
			Text:     ln.Text,
			At:       ln.At,
		})
	}
	return clitui.FeishuRoom{ID: r.ID, Name: r.Name, Kind: r.Kind, Lines: lines}
}

// openFeishu 打开飞书面板。没接上 Hub 时说明原因，不静默。
func (m *cliModel) openFeishu() (tea.Model, tea.Cmd) {
	if m.feishuSrc == nil {
		m.pushSystem("这个进程没接上飞书。" + m.feishuOffReason())
		m.layout()
		return m, nil
	}
	rooms := m.feishuRooms()
	if len(rooms) == 0 {
		// 空面板不是一个可停留的地方：告诉用户接下来会发生什么，
		// 而不是把一个什么都没有的覆盖层推上去让他不知道该按什么。
		m.pushSystem("飞书已接上，还没有收到新消息。\n" +
			"  · 有群或个人给你发消息时，状态栏会出现「✉ 飞书 N」\n" +
			"  · 按 ^F 或运行 /feishu inbox 可以随时回看已收记录\n" +
			"  · 终端只看不回复，主会话不会被飞书消息打断")
		m.layout()
		return m, nil
	}
	m.feishu = m.feishu.Toggle(rooms, m.width, max(4, m.height-1))
	m.layout()
	return m, nil
}

// feishuOffReason 解释为什么没接上，帮用户判断该去桌面还是改配置。
func (m *cliModel) feishuOffReason() string {
	switch {
	case m.feishuOffWhy != "":
		return m.feishuOffWhy
	case !feishuConfigured(cliSettings):
		return "先在桌面端填好 App ID / App Secret，或设置 FEISHU_APP_ID / FEISHU_APP_SECRET。"
	default:
		return "配置看起来是全的，重启终端试试。"
	}
}
