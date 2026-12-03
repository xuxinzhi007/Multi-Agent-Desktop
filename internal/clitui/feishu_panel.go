package clitui

import (
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// FeishuLine 是一条已经落库的飞书消息，只带终端显示需要的字段。
type FeishuLine struct {
	ChatID   string
	ChatName string
	ChatKind string
	From     string
	Text     string
	At       int64
}

// FeishuPanel 是终端里的飞书消息视图。
//
// 它不是会话：不切换 agent、不动主会话的 transcript，只是一个覆盖层。
// 主会话照常跑，飞书消息在旁边收着，按 ^F 或 /feishu 才把这层拉出来看。
type FeishuPanel struct {
	open   bool
	rooms  []FeishuRoom
	active int
	unread map[string]int
	width  int
	height int
	theme  Theme
	// scroll 只对当前房间生效，切房间时归零。
	offset int

	// 折行缓存。View 每帧都会调，而滚轮一次就是好几个事件；
	// 不缓存的话每帧把全部消息重新折一遍，长会话直接卡住。
	lines     []string
	linesKey  string
	linesWide int
}

// FeishuRoom 是一个飞书群或私聊及其已收消息。
type FeishuRoom struct {
	ID     string
	Name   string
	Kind   string
	Unread int
	Lines  []FeishuLine
}

func NewFeishuPanel(theme Theme) FeishuPanel {
	return FeishuPanel{theme: theme, unread: map[string]int{}}
}

func (p FeishuPanel) Open() bool { return p.open }

// Unread 是所有房间未读之和，状态栏用它出标记。
func (p FeishuPanel) Unread() int {
	n := 0
	for _, v := range p.unread {
		n += v
	}
	return n
}

// Receive 收一条飞书消息。面板开着且正看着这个房间时不算未读。
func (p *FeishuPanel) Receive(line FeishuLine, rooms []FeishuRoom) {
	if p.unread == nil {
		p.unread = map[string]int{}
	}
	viewing := p.open && len(p.rooms) > 0 && p.active < len(p.rooms) && p.rooms[p.active].ID == line.ChatID
	if !viewing {
		p.unread[line.ChatID]++
	}
	p.rooms = rooms
	p.syncActive(line.ChatID)
	p.syncUnread()
}

// syncActive 保持当前选中的房间不因为新房间插到前面而跳走。
func (p *FeishuPanel) syncActive(chatID string) {
	if chatID != "" && !p.open {
		return
	}
	for i, r := range p.rooms {
		if r.ID == chatID {
			p.active = i
			return
		}
	}
	if p.active >= len(p.rooms) {
		p.active = max(0, len(p.rooms)-1)
	}
}

// syncUnread 把未读数写回房间列表，渲染时直接用。
func (p *FeishuPanel) syncUnread() {
	for i := range p.rooms {
		p.rooms[i].Unread = p.unread[p.rooms[i].ID]
	}
}

// MarkAllRead 打开面板时清掉当前房间的未读。
func (p FeishuPanel) MarkAllRead() FeishuPanel {
	if len(p.rooms) == 0 || p.active >= len(p.rooms) {
		return p
	}
	if p.unread == nil {
		p.unread = map[string]int{}
	}
	p.unread[p.rooms[p.active].ID] = 0
	p.syncUnread()
	return p
}

func (p FeishuPanel) Toggle(rooms []FeishuRoom, width, height int) FeishuPanel {
	if p.open {
		p.open = false
		return p
	}
	p.rooms = rooms
	p.width = width
	p.height = height
	p.open = true
	p.offset = 0
	p.syncUnread()
	// 打开时先跳到未读最多的房间。用户按 ^F 就是因为看到「有 N 条未读」，
	// 结果面板停在一个没动静的会话上，还得自己换过去，这一步是白费的。
	if best, n := p.mostUnread(); n > 0 {
		p.active = best
	} else if p.active >= len(p.rooms) {
		p.active = max(0, len(p.rooms)-1)
	}
	return p.MarkAllRead()
}

// mostUnread 找出未读最多的房间下标和条数。
func (p FeishuPanel) mostUnread() (int, int) {
	best, bestN := -1, 0
	for i, r := range p.rooms {
		if r.Unread > bestN {
			best, bestN = i, r.Unread
		}
	}
	return best, bestN
}

// Resize 只改尺寸，不碰房间数据。
//
// layout 每帧都会调，如果这里重建 rooms，就等于每帧去 Hub 拷一遍
// 全部消息，滚轮一密集整个界面就开始卡。
func (p *FeishuPanel) Resize(width, height int) {
	p.width = width
	p.height = height
}

func (p FeishuPanel) Sync(rooms []FeishuRoom, width, height int) FeishuPanel {
	// 传进来的 Unread 是调用方已知的未读（比如从 Hub 读的历史）。
	// 不能直接盖：面板自己又收了几条时，那几项只在 unread map 里。
	if p.unread == nil {
		p.unread = map[string]int{}
	}
	for _, r := range rooms {
		if r.Unread > p.unread[r.ID] {
			p.unread[r.ID] = r.Unread
		}
	}
	p.rooms = rooms
	p.width = width
	p.height = height
	p.syncUnread()
	if p.active >= len(p.rooms) {
		p.active = max(0, len(p.rooms)-1)
	}
	return p
}

func (p FeishuPanel) Close() FeishuPanel {
	p.open = false
	return p
}

// HandleMouse 接滚轮。面板是覆盖层，滚轮不能穿到底下的主 transcript。
// 返回值表示事件是否被面板吃掉了。
func (p *FeishuPanel) HandleMouse(msg tea.MouseMsg) bool {
	if !p.open {
		return false
	}
	if msg.Action != tea.MouseActionPress {
		return true
	}
	switch msg.Button {
	case tea.MouseButtonWheelUp:
		p.scroll(-feishuWheelStep)
	case tea.MouseButtonWheelDown:
		p.scroll(feishuWheelStep)
	}
	// 面板开着时，点击也不该落到底下的正文上。
	return true
}

func (p *FeishuPanel) HandleKey(msg tea.KeyMsg) bool {
	if !p.open {
		return false
	}
	page := max(3, p.bodyHeight()-2)
	switch msg.String() {
	case "esc", "q", "ctrl+f":
		p.open = false
	case "left", "[", "shift+tab":
		p.switchRoom(-1)
	case "right", "]", "tab":
		p.switchRoom(1)
	case "up", "k":
		p.scroll(-1)
	case "down", "j":
		p.scroll(1)
	case "pgup", "ctrl+u":
		p.scroll(-page)
	case "pgdown", "ctrl+d", " ":
		p.scroll(page)
	case "home", "g":
		p.offset = 0
	case "end", "G":
		p.offset = 1 << 20
		p.scroll(0)
	}
	// 面板开着时吞掉所有按键：否则 j/k 会同时打到下面的输入框。
	return true
}

// switchRoom 换房间时清未读并回到最新消息。
func (p *FeishuPanel) switchRoom(delta int) {
	if len(p.rooms) == 0 {
		return
	}
	p.active = (p.active + delta + len(p.rooms)) % len(p.rooms)
	p.offset = 0
	if p.unread == nil {
		p.unread = map[string]int{}
	}
	p.unread[p.rooms[p.active].ID] = 0
	p.syncUnread()
}

// feishuWheelStep 是滚轮一格的滚动行数。
//
// 主 transcript 用 3 是为了快速掠过工具输出；面板里一行就是一条消息的
// 一部分，一次跳 3 行很容易跨过想看的那句，读起来就是「滚过头」。
const feishuWheelStep = 1

// feishuChrome 是面板里不参与滚动的固定行：
// 上框、标题、标签、分隔、提示、下框。
const feishuChrome = 6

func (p *FeishuPanel) scroll(delta int) {
	lines := p.cachedLines()
	// 上限必须和 View 用同一个 bodyHeight 算，否则 clamp 出来的位置
	// 比实际能显示的多，看起来就是「滚过头、末尾一片空白」。
	maxOff := max(0, len(lines)-p.bodyHeight())
	p.offset += delta
	if p.offset < 0 {
		p.offset = 0
	}
	if p.offset > maxOff {
		p.offset = maxOff
	}
}

func (p FeishuPanel) bodyHeight() int {
	return max(1, p.height-feishuChrome)
}

// renderLines 把当前房间的消息摊成可滚动的行。
// cachedLines 返回当前房间的折行结果，宽度和内容都没变时直接复用。
//
// View 每帧都要这份数据，滚轮一次能触发好几个 View。不缓存的话
// 每帧都把全部消息重新折一遍，长会话滚起来就是一顿一顿的。
func (p *FeishuPanel) cachedLines() []string {
	key := p.linesSignature()
	if key == p.linesKey && len(p.lines) > 0 {
		return p.lines
	}
	p.lines = p.renderLines()
	p.linesKey = key
	p.linesWide = len(p.lines)
	return p.lines
}

// linesSignature 概括「折行结果会变」的条件：哪个房间、多少条消息、多宽。
//
// 不掺全文：拼一遍长消息比重新折行还慢，缓存就白做了。
// 末条的时间戳加长度足够区分「又来了新消息」与「同一条重绘」。
func (p FeishuPanel) linesSignature() string {
	if len(p.rooms) == 0 || p.active >= len(p.rooms) {
		return "empty"
	}
	room := p.rooms[p.active]
	n := len(room.Lines)
	if n == 0 {
		return room.ID + "|0"
	}
	last := room.Lines[n-1]
	return fmt.Sprintf("%s|%d|%d|%d|%d", room.ID, n, p.width, last.At, len(last.Text))
}

func (p FeishuPanel) renderLines() []string {
	if len(p.rooms) == 0 {
		return []string{p.theme.Muted.Render("还没有收到飞书消息。")}
	}
	room := p.rooms[p.active]
	if len(room.Lines) == 0 {
		return []string{p.theme.Muted.Render("这个会话还没有消息。")}
	}
	// 折行宽度必须和 View 里实际给正文的列数一致，否则每条都会被
	// fitCell 再裁一次，行尾多出没必要的 …。
	// 算：外框 2 + 左边距 1 + 滚动条及其空格 2 + 正文缩进 2。
	innerW := max(12, p.width-7)
	var out []string
	for i, ln := range room.Lines {
		if i > 0 {
			// 分隔线比空行更能让人一眼看出「这是另一条」，
			// 又不像满宽横线那么抢眼。
			out = append(out, p.theme.Muted.Render(" "+strings.Repeat("·", min(innerW, 3))))
		}
		out = append(out, " "+p.headLine(ln))
		body := strings.TrimRight(ln.Text, "\n")
		if strings.TrimSpace(body) == "" {
			body = "[空消息]"
		}
		for _, para := range strings.Split(body, "\n") {
			if strings.TrimSpace(para) == "" {
				out = append(out, "")
				continue
			}
			// 正文缩进两格：长消息滚过抬头之后，还能从左边缩进
			// 看出这段仍然属于上面那个人，不会和别人的话串起来。
			for _, row := range wrapPlain(para, innerW) {
				out = append(out, "  "+row)
			}
		}
	}
	return out
}

// headLine 拼一条消息的抬头：时间用弱色，发送人用强调色。
//
// 抬头和正文都用普通色时，一屏消息会糊成一片，找「谁说的」要逐行读。
func (p FeishuPanel) headLine(ln FeishuLine) string {
	who := strings.TrimSpace(ln.From)
	if who == "" {
		who = "有人"
	}
	at := ""
	if ln.At > 0 {
		at = time.Unix(ln.At, 0).Format("15:04")
	}
	if at == "" {
		return p.theme.Accent.Render(who)
	}
	return p.theme.Muted.Render(at) + "  " + p.theme.Accent.Render(who)
}

// wrapPlain 按显示宽度折行。中文按两列算，交给 lipgloss 的宽度即可。
func wrapPlain(s string, width int) []string {
	if width <= 0 {
		return []string{s}
	}
	var out []string
	cur := ""
	curW := 0
	for _, r := range s {
		rw := lipgloss.Width(string(r))
		if curW+rw > width && cur != "" {
			out = append(out, cur)
			cur = ""
			curW = 0
		}
		cur += string(r)
		curW += rw
	}
	if cur != "" {
		out = append(out, cur)
	}
	if len(out) == 0 {
		out = append(out, "")
	}
	return out
}

// roomTabs 把房间画成一行标签。
//
// 只有 ←/→ 时用户不知道有几个会话、现在在第几个，得逐个按过去才知道。
// 标签直接摆出来，当前房间反白、有未读的带数字。
// roomTabMaxName 是标签里名字的最大列宽。群名常带一串成员名字，
// 不截断的话一个标签就能把整行占满，后面的房间全看不见。
const roomTabMaxName = 16

// roomTabs 把房间画成一行标签。
//
// 只有 ←/→ 时用户不知道有几个会话、现在在第几个，得逐个按过去才知道。
// 名字过长按列宽截断并补 ...，未读带着数字。
func (p FeishuPanel) roomTabs(width int) string {
	if len(p.rooms) == 0 {
		return ""
	}
	var tabs []string
	for i, r := range p.rooms {
		name := strings.TrimSpace(r.Name)
		if name == "" {
			name = r.ID
		}
		if w := lipgloss.Width(name); w > roomTabMaxName {
			name = clipCols(name, roomTabMaxName-1) + "…"
		}
		label := name
		if r.Kind == "p2p" {
			label = "@" + name
		}
		if r.Unread > 0 {
			label = fmt.Sprintf("%s %d", label, r.Unread)
		}
		if i == p.active {
			label = "[" + label + "]"
		}
		tabs = append(tabs, label)
	}
	return FitWidth(strings.Join(tabs, " "), max(10, width))
}

// clipCols 按显示列宽截断，不把全角字符切一半。
func clipCols(s string, cols int) string {
	if cols <= 0 {
		return ""
	}
	w := 0
	for i, r := range s {
		rw := lipgloss.Width(string(r))
		if w+rw > cols {
			return s[:i]
		}
		w += rw
	}
	return s
}

func (p *FeishuPanel) View(height int) string {
	p.height = height
	if height <= 0 || p.width <= 0 {
		return ""
	}
	innerW := max(10, p.width-2)
	lines := p.cachedLines()

	bodyH := max(1, height-feishuChrome)
	maxOff := max(0, len(lines)-bodyH)
	off := min(p.offset, maxOff)

	var rows []string
	border := p.theme.Border.Render
	bar := p.theme.Border.Render("│")
	rows = append(rows, border("╭"+strings.Repeat("─", innerW)+"╮"))

	// 标题行：名字 + 未读总数 + 当前滚动位置。
	title := " 飞书"
	if len(p.rooms) == 0 {
		title += " · 没有会话"
	}
	if n := p.Unread(); n > 0 {
		title += fmt.Sprintf(" · %d 条未读", n)
	}
	if len(lines) > bodyH {
		// 用行号而不是页码：页码需要心算「第 3/7 页还剩几页」，
		// 行号直接告诉你「看到第几行了、一共多少行」。
		title += fmt.Sprintf("  %d-%d/%d", off+1, min(off+bodyH, len(lines)), len(lines))
	}
	rows = append(rows, bar+fitCell(p.theme.Badge.Render(title), innerW)+bar)

	// 标签行。
	if tabs := p.roomTabs(innerW); tabs != "" {
		rows = append(rows, bar+fitCell(" "+p.highlightTabs(tabs), innerW)+bar)
	} else {
		rows = append(rows, bar+fitCell(p.theme.Muted.Render(" 收到消息后这里会列出群和私聊"), innerW)+bar)
	}
	rows = append(rows, bar+border(strings.Repeat("─", innerW))+bar)

	// 正文 + 右侧滚动条。滚动条只在内容超出视口时占一列，
	// 否则它会把每行都挤窄一列，纯属浪费。
	pb := p.scrollbar(bodyH, off, maxOff, len(lines))
	for i := 0; i < bodyH; i++ {
		ln := ""
		if off+i < len(lines) {
			ln = " " + lines[off+i]
		}
		// innerW-2 留一格空隙给内容和滚动条之间，贴在一起会看不清边界。
		cell := fitCell(ln, innerW-2)
		rows = append(rows, bar+cell+" "+pb[i]+bar)
	}

	// 提示行：把三种滚动方式都写上，只写 ↑/↓ 会让用滚轮的人以为不支持。
	hint := " ←/→ 换会话   ↑/↓·滚轮   PgUp/PgDn   Esc 关闭"
	if len(p.rooms) <= 1 {
		hint = " ↑/↓·滚轮   PgUp/PgDn   Esc 关闭"
	}
	rows = append(rows, bar+fitCell(p.theme.Muted.Render(hint), innerW)+bar)
	rows = append(rows, border("╰"+strings.Repeat("─", innerW)+"╯"))

	if len(rows) > height {
		rows = rows[:height]
	}
	return strings.Join(rows, "\n")
}

// scrollbar 画出这一屏对应的滚动条，返回每行一格（含样式）。
//
// 不画的话用户不知道自己在哪、还有多少没看；滚到底也分不清是
// 「已经最后一条」还是「滚不动了」。块状字符比 | 更容易看出比例。
func (p FeishuPanel) scrollbar(bodyH, off, maxOff, total int) []string {
	out := make([]string, bodyH)
	blank := strings.Repeat(" ", 1)
	if maxOff <= 0 || bodyH <= 0 {
		for i := range out {
			out[i] = blank
		}
		return out
	}
	// thumb 高度按可见比例算，最少 1 格，不然短视口下会消失。
	thumb := max(1, bodyH*bodyH/total)
	if thumb > bodyH {
		thumb = bodyH
	}
	// thumb 顶部位置按滚动进度映射到剩余空间。
	top := 0
	if maxOff > 0 {
		top = off * (bodyH - thumb) / maxOff
	}
	for i := range out {
		if i >= top && i < top+thumb {
			out[i] = p.theme.Accent.Render("┃")
		} else {
			out[i] = p.theme.Muted.Render("│")
		}
	}
	return out
}

// highlightTabs 把当前房间的 [名字] 换成反白，其余保持弱色。
func (p FeishuPanel) highlightTabs(tabs string) string {
	start := strings.Index(tabs, "[")
	end := strings.Index(tabs, "]")
	if start < 0 || end <= start {
		return p.theme.Muted.Render(tabs)
	}
	before := tabs[:start]
	cur := tabs[start : end+1]
	after := tabs[end+1:]
	return p.theme.Muted.Render(before) + p.theme.MenuSel.Render(cur) + p.theme.Muted.Render(after)
}
