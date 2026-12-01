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
}

// feishuRooms 把 Hub 的房间记录转成面板要的形状。
func (m *cliModel) feishuRooms() []clitui.FeishuRoom {
	if m.feishuSrc == nil {
		return nil
	}
	rooms := m.feishuSrc.Rooms()
	out := make([]clitui.FeishuRoom, 0, len(rooms))
	for _, r := range rooms {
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
		out = append(out, clitui.FeishuRoom{
			ID:    r.ID,
			Name:  r.Name,
			Kind:  r.Kind,
			Lines: lines,
		})
	}
	return out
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
