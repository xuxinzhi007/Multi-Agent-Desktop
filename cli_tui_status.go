package main

// cli_tui_status.go 渲染状态栏、活动行和 banner 数据。

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/charmbracelet/lipgloss"

	"multi-agent-desktop/internal/clitui"
)

func (m *cliModel) activityLine() string {
	spin := spinFrames[m.spin%len(spinFrames)]
	elapsed := time.Duration(0)
	if !m.turnStart.IsZero() {
		elapsed = time.Since(m.turnStart)
	}

	var desc string
	if m.approvals.Active() {
		desc = "等待你确认工具权限（y/a/p/n）…"
		if req, ok := m.approvals.Current(); ok {
			if who := strings.TrimSpace(req.AgentFrom); who != "" {
				desc = "等待你确认" + who + "的工具权限（y/a/p/n）…"
			}
		}
	} else if m.prepHint != "" {
		desc = m.prepHint
	} else {
		switch m.phase {
		case "subagent":
			cnt := m.activeSubAgentCount()
			if cnt > 0 {
				desc = fmt.Sprintf("子智能体并行协助中（%d 个运行中）…", cnt)
			} else {
				desc = "正在汇总子智能体结果…"
			}
		case "thinking":
			desc = "正在思考与推理…"
		case "tool":
			var active []string
			for i := len(m.cells) - 1; i >= 0; i-- {
				if m.cells[i].kind == cellUser {
					break
				}
				if m.cells[i].kind == cellTool && !m.cells[i].done {
					v, t := semanticToolCall(m.cells[i].tool, m.cells[i].path, m.cells[i].title, m.cells[i].input)
					if t != "" {
						active = append(active, v+" "+t)
					} else {
						active = append(active, v)
					}
				}
			}
			if len(active) > 1 {
				desc = fmt.Sprintf("正在并发执行 %d 个工具（%s）…", len(active), active[0])
			} else if len(active) == 1 {
				desc = "正在执行 " + active[0] + "…"
			} else {
				desc = "正在执行工具…"
			}
		case "analyzing":
			if m.round > 1 {
				desc = fmt.Sprintf("正在分析工具结果（第 %d 轮）…", m.round)
			} else {
				desc = "正在汇总工具结果…"
			}
		case "streaming":
			desc = "正在输出回复…"
			if m.ctxStats.WindowLimitTok > 0 && m.ctxStats.EstimatedTok > m.ctxStats.WindowLimitTok {
				desc = "正文已经出来了，上下文超出窗口，正在等这一轮收尾…"
			}
		case "resume":
			desc = "这一轮还在跑…"
		default:
			if m.round > 1 {
				desc = fmt.Sprintf("正在规划下一步（第 %d 轮）…", m.round)
			} else {
				desc = "正在连接模型并思考…"
			}
		}
	}

	// 描述先按「留给计时」的余量裁。裁完再接计时，两边都不会超宽。
	// 计时不跨在右端对齐，而是紧跟描述：它修饰的是「这件正在进行的事」，
	// 放到屏幕另一头就不归它管了。
	var tailW int
	if !m.turnStart.IsZero() {
		tailW = lipgloss.Width(humanDuration(elapsed)) + 2
	}
	desc = clitui.FitWidth(desc, max(10, m.width-tailW-6))

	// 活动行只讲「在干什么」和「多久了」，不再往右端钉一排快捷键。
	//
	// 以前右端钉着「1m33s · Esc 停止 · ^T 思考 · ^O 工具」：屏一宽，
	// 描述和它中间就是一大片空白，看着像两个不相干的东西被硬拽到两端；
	// 而那几条快捷键下面状态栏右端又写了一遍，文案还不一样（工具/详情）。
	// 现在计时紧跟在描述后面，快捷键统一收到状态栏一处。
	line := m.theme.Accent.Render("  "+spin+" ") + m.theme.Text.Render(desc)
	if !m.turnStart.IsZero() {
		line += "  " + m.theme.Muted.Render(humanDuration(elapsed))
	}
	return line
}

func (m *cliModel) backgroundLine() string {
	items, since := m.runningSubAgents()
	if len(items) == 0 {
		return ""
	}
	first := strings.TrimSpace(items[0].Name)
	if first == "" {
		first = "子任务"
	}
	desc := fmt.Sprintf("后台还有 %d 个子任务在跑（%s", len(items), first)
	if act := strings.TrimSpace(items[0].Activity); act != "" {
		desc += " · " + act
	}
	desc += "）…"

	var rparts []string
	if !since.IsZero() {
		rparts = append(rparts, humanDuration(time.Since(since)))
	}
	if m.vp.CanScroll() {
		rparts = append(rparts, "PgUp/PgDn 翻页")
	}
	rparts = append(rparts, "^O 看详情")
	right := "  " + strings.Join(rparts, " · ") + "  "
	maxDesc := max(10, m.width-lipgloss.Width(right)-6)
	desc = clitui.FitWidth(desc, maxDesc)
	const mark = "◌"
	leftPlain := "  " + mark + " " + desc
	gap := max(1, m.width-lipgloss.Width(leftPlain)-lipgloss.Width(right))
	return m.theme.Muted.Render("  "+mark+" ") +
		m.theme.Text.Render(desc) +
		strings.Repeat(" ", gap) +
		m.theme.Muted.Render(right)
}

func (m *cliModel) sessionView() cliView {
	return resolveCLIView(m.mgr, m.agentID, m.cwd, m.wantModel)
}

func (m *cliModel) ensureActiveSession() error {
	if m.mgr == nil {
		return fmt.Errorf("没有会话内核")
	}
	if m.agentID != "" {
		if _, ok := m.mgr.Get(m.agentID); !ok {
			return fmt.Errorf("当前会话不存在，用 /resume 或 /new。")
		}
		if err := applyCLIModel(m.mgr, m.agentID, m.wantModel); err != nil {
			return err
		}
		m.consumePendingPermissionMode()
		return nil
	}
	id, err := startCLISession(m.mgr, "", m.cwd, false, m.wantModel)
	if err != nil {
		if id == "" {
			return fmt.Errorf("会话没起来：%s", err.Error())
		}
		// 会话已建但 -m 没绑上：仍然记下 id，把错误交给调用方。
		m.agentID = id
		m.consumePendingPermissionMode()
		return err
	}
	m.agentID = id
	m.consumePendingPermissionMode()
	return nil
}

// crossWriteStatus 读跨进程写意图板，提示别的终端会话正在改的文件。
func (m *cliModel) crossWriteStatus() string {
	if m.mgr == nil {
		return ""
	}
	intents := m.mgr.OtherWriteIntents(m.agentID)
	if len(intents) == 0 {
		return ""
	}
	it := intents[0]
	shown := it.Paths
	if len(shown) > 2 {
		shown = shown[:2]
	}
	label := strings.Join(shown, ", ")
	if len(it.Paths) > 2 {
		label += fmt.Sprintf(" 等%d文件", len(it.Paths))
	}
	name := it.AgentName
	if name == "" {
		name = it.AgentID
	}
	return fmt.Sprintf("⚠ 「%s」正在改 %s", name, label)
}

// statusSeg 是状态栏里的一小段。分段渲染而不是拼成一整串再统一上色，
// 是为了让「什么值得先看」在颜色上分得出来：模型、还在跑的子智能体、
// 超限的 ctx 要一眼能看见，目录和分隔符不该抢注意力。全都一个灰，
// 十几项铺满一行就是一团模糊，主次和留白一起没了。
type statusSeg struct {
	text string
	st   lipgloss.Style
	w    int
	// fixed 标「捷径提示」，总是排在末行右端，不参与折行竞争。
	fixed bool
	// prio 决定折行时谁排到第一行：越高越靠上。
	// 以前没有这个字段，靠「从左到右，装不下就跳过」——结果取决于
	// 撰写顺序而不是重要性：模型名和目录排在后面，宽度一紧就整段
	// 消失，用户看到的就是「我的模型呢、我的路径呢」。
	prio int
}

// 优先级：钱和告警最高，计数最低。模型、会话名、目录都比计数高——
// 「我在哪个会话、拿什么模型、在哪个目录」是一眼就要看到的，
// 而耗了多少 token 是最可以往后放的。
const (
	prioTokens = 10
	prioHit    = 20
	prioSub    = 25
	prioMode   = 30
	prioDir    = 40
	prioName   = 45
	prioModel  = 50
	prioCtx    = 60
	prioQuota  = 80
	prioAlert  = 100
)

func statusSegOf(text string, st lipgloss.Style) statusSeg {
	return statusSeg{text: text, st: st, w: lipgloss.Width(text), prio: prioName}
}

func statusSegAt(text string, st lipgloss.Style, prio int) statusSeg {
	s := statusSegOf(text, st)
	s.prio = prio
	return s
}

func statusSegMust(text string, st lipgloss.Style) statusSeg {
	return statusSegAt(text, st, prioAlert)
}

func statusSegFixed(text string, st lipgloss.Style) statusSeg {
	s := statusSegAt(text, st, prioMode)
	s.fixed = true
	return s
}

// statusSep 是左侧各项之间的分隔。两侧各两格，比单个「·」松。
const statusSep = "  ·  "

// wrapSegs 按预算把段折成多行，一段都不丢。
//
// 以前是「装不下就整段跳过」。后果是：窄一点终端上会话名、目录、模型名
// 轮流凭空消失，用户问的是「我的模型呢、我的路径呢」——而不是「太挤了」。
// 那些恰恰是最常被确认的信息，为了整洁把它们丢掉是假的整洁。
// 现在超了就往下一行放：屏幕上多一两行，但该有的都在。
//
// 只有一种截短：单段自己就比整行还宽（超长路径之类），只截它一个。
func wrapSegs(segs []statusSeg, budget int, sep string, th clitui.Theme) []string {
	if len(segs) == 0 {
		return nil
	}
	if budget < 8 {
		budget = 8
	}
	sepW := lipgloss.Width(sep)
	sepTxt := th.Border.Render(sep)

	var lines []string
	var b strings.Builder
	w, n := 0, 0
	flush := func() {
		if n > 0 {
			lines = append(lines, b.String())
			b.Reset()
			w, n = 0, 0
		}
	}
	for _, s := range segs {
		if s.text == "" {
			continue
		}
		if n > 0 && w+s.w+sepW > budget {
			flush()
		}
		if n > 0 {
			b.WriteString(sepTxt)
			w += sepW
		}
		txt := s.text
		if w+s.w > budget {
			if room := budget - w; room >= 6 {
				txt = clitui.FitWidth(txt, room)
			}
		}
		b.WriteString(s.st.Render(txt))
		w += lipgloss.Width(txt)
		n++
	}
	flush()
	return lines
}

// statusWrapCount 算出这批段折行后占几行，只算宽度、不渲染。
//
// 折行规则必须和 wrapSegs 一字不差，否则 layout 扣的行数与实际画出来的
// 对不上，finishFrame 就会从顶部裁掉一行对话。所以两边共用同一套判据：
// 「加了分隔符就超」才换行，单段超整行时只截它自己。
//
// 为什么不用 wrapSegs 数行：那里每次都要 lipgloss.Render，而 layout 每帧
// 都会跑。1600 条消息的会话里，多出来的那几次 Render 足以把帧预算吃掉。
func statusWrapCount(segs []statusSeg, budget, sepW int) int {
	if budget < 8 {
		budget = 8
	}
	lines, w, n := 0, 0, 0
	for _, s := range segs {
		if s.text == "" {
			continue
		}
		if n > 0 && w+s.w+sepW > budget {
			lines++
			w, n = 0, 0
		}
		if n > 0 {
			w += sepW
		}
		txtW := s.w
		if w+txtW > budget {
			if room := budget - w; room >= 6 {
				txtW = min(txtW, room)
			}
		}
		w += txtW
		n++
	}
	if n > 0 {
		lines++
	}
	return lines
}

// statusEdge 是状态栏左右各留的边，和 statusLines / hintLine 保持一致。
func statusEdge(width int) (string, int) {
	edge := "  "
	avail := width - len(edge)*2
	if avail < 12 {
		edge = ""
		avail = max(1, width)
	}
	return edge, avail
}

func fitStatusSegs(segs []statusSeg, budget int, sep string, th clitui.Theme) (string, int) {
	lines := wrapSegs(segs, budget, sep, th)
	if len(lines) == 0 {
		return "", 0
	}
	w := 0
	for _, ln := range lines {
		w = max(w, lipgloss.Width(ln))
	}
	return strings.Join(lines, "\n"), w
}

// statusLeftSegs 按「出事时最先要看到」的顺序排。
func (m *cliModel) statusLeftSegs() []statusSeg {
	t := m.theme
	view := m.sessionView()
	var segs []statusSeg
	// 断连、飞书未读、跨会话写警告都排前面：它们都是「有东西等你处理」，
	// 挤在后面会被预算整段丢掉，等于没提示。
	if m.execDown {
		segs = append(segs, statusSegMust("⚠ 执行端断开 · 重连中", t.Err))
	}
	if n := m.feishu.Unread(); n > 0 {
		segs = append(segs, statusSegMust(fmt.Sprintf("✉ 飞书 %d（^F 看）", n), t.Accent))
	}
	if m.crossWriteNotice != "" {
		segs = append(segs, statusSegAt(m.crossWriteNotice, t.Warn, prioAlert))
	}
	if m.vp.HasSelection() {
		selTxt := m.vp.SelectedText()
		// 文案比原来短一截（去掉「/ y」和括号）：这行要在窄终端也活得下来。
		segs = append(segs, statusSegMust(fmt.Sprintf("已选中 %d 字 · ^C 复制 · Esc 取消", utf8.RuneCountInString(selTxt)), t.Warn))
	} else if m.copyNotice != "" && time.Now().Before(m.copyNoticeUntil) && m.prominentNotice() == "" {
		segs = append(segs, statusSegMust(m.copyNotice, t.Ok))
	}

	segs = append(segs, statusSegAt(m.currentAgentName(), t.Badge, prioName))
	// 目录给完整路径，不再截到 32 列。以前截是因为整屏只有一行，不截就会
	// 把别的段挤没；现在能折行，截它等于白白丢掉用户最想确认的信息。
	// 真长到一行放不下时，wrapSegs 会让它单独占一行。
	segs = append(segs, statusSegAt(displayPath(m.cwd), t.Muted, prioDir))
	if view.ModelLabel != "" {
		// 模型名给亮色：换没换模型是这一栏里最常被确认的一件事。
		segs = append(segs, statusSegAt(view.ModelLabel, t.Accent, prioModel))
	}
	mode := view.ApprovalMode
	if mode == "" && m.pendingMode != "" {
		mode = string(m.pendingMode)
	}
	if mode != "" {
		segs = append(segs, statusSegAt(mode, t.Muted, prioMode))
	}
	ctxText, ctxSev := m.contextStatusText()
	ctxStyle := t.Muted
	switch ctxSev {
	case 1:
		ctxStyle = t.Warn
	case 2:
		ctxStyle = t.Err
	}
	segs = append(segs, statusSegAt(ctxText, ctxStyle, prioCtx))

	// 余额是钱，比「耗了多少 tok」重要得多：以前它排在中间，宽度一紧
	// 就被后面的段挤掉，反而留下无所谓的计数。优先级拉到 ctx 之上。
	if m.quotaText != "" {
		segs = append(segs, statusSegAt(m.quotaText, t.Muted, prioQuota))
	}
	if subCnt := m.activeSubAgentCount(); subCnt > 0 {
		segs = append(segs, statusSegAt(fmt.Sprintf("%d 个子智能体", subCnt), t.Accent, prioSub))
	}
	if totalTok := m.tokensIn + m.tokensOut; totalTok > 0 {
		segs = append(segs, statusSegAt("耗 "+formatCompactTokens(totalTok)+" tok", t.Muted, prioTokens))
	}
	// 命中率只要开了会话就显示，没命中时也写 0%：缓存彻底不命中正是
	// 最需要知道出问题的时刻。意外失效次数挂在后面，0 次时不加噪音。
	if s := m.cacheStatusSuffix(); s != "" {
		segs = append(segs, statusSegAt(s, t.Muted, prioHit))
	}
	// 不按 prio 排序：会话名 · 目录 · 模型 · 模式 · ctx · 余额… 这个顺序是
	// 看惯了的。重排虽然能保证重要的在前，但宽度一变位置就跳，找东西得
	// 重新扫一遍。宽度不够就折行，位置不动。
	return segs
}

// loopContext 返回循环这一轮自己报的占用。它是压缩判定用的同一个数，
// 所以拿到就必须优先用它；只有切到别的会话、或还没跑过一轮时才退回
// 本地估算。两条口径差得不少：本地只算会话历史，循环还包含这一轮所有
// 工具结果。
func (m *cliModel) loopContext() (used, limit int, ok bool) {
	if m.loopCtxAgent == "" || m.loopCtxAgent != m.agentID {
		return 0, 0, false
	}
	if m.loopCtxUsed <= 0 || m.loopCtxLimit <= 0 {
		return 0, 0, false
	}
	return m.loopCtxUsed, m.loopCtxLimit, true
}

// contextStatusText 返回 ctx 徽标文案与严重度（0 正常 / 1 偏高 / 2 超窗）。
// 窄终端只留百分比：绝对 token 数一长就把额度和命中率整段挤掉，
// 屏幕上于是只剩它自己，反而看不见更该报警的东西。
func (m *cliModel) contextStatusText() (string, int) {
	used, limit, live := m.loopContext()
	if !live {
		st := m.ctxStats
		if st.WindowLimitTok <= 0 {
			m.refreshContextStats()
			st = m.ctxStats
		}
		if st.WindowLimitTok <= 0 {
			return "ctx 0%", 0
		}
		used, limit = st.EstimatedTok, st.WindowLimitTok
	}
	pct := used * 100 / limit
	switch {
	case used > limit:
		return "⚠ ctx 超出", 2
	case pct >= 85:
		return fmt.Sprintf("⚠ ctx %d%%", pct), 1
	case m.width < 120:
		return fmt.Sprintf("ctx %d%%", pct), 0
	}
	return fmt.Sprintf("ctx %d%% (%s/%s)", pct, formatCompactTokens(used), formatCompactTokens(limit)), 0
}

// statusRightSegs 是快捷键提示，越靠前越重要。
func (m *cliModel) statusRightSegs() []statusSeg {
	t := m.theme
	var segs []statusSeg
	// 右侧是固定装饰：不参与拥挤时的丢弃竞争，放不下就从哪里断掉。
	if m.vp.CanScroll() {
		segs = append(segs, statusSegFixed("PgUp/PgDn 翻页", t.Muted))
	}
	if m.busy {
		segs = append(segs, statusSegFixed("Esc 停止", t.Muted))
		segs = append(segs, statusSegFixed("^T 思考", t.Muted))
		segs = append(segs, statusSegFixed("^O 详情", t.Muted))
		segs = append(segs, statusSegFixed("^C 退出", t.Muted))
		return segs
	}
	segs = append(segs, statusSegFixed("/ 指令", t.Muted))
	segs = append(segs, statusSegFixed("^K 模型", t.Muted))
	segs = append(segs, statusSegFixed("^T 思考", t.Muted))
	segs = append(segs, statusSegFixed("^O 详情", t.Muted))
	return segs
}

// statusLines 把状态渲染成一到几行，一段都不丢。
//
// 以前整屏只有一行：宽度一不够就开始整段丢，于是模型名、目录、会话名
// 轮流凭空消失。用户要的不是「别挤」，而是「这些都要看得见」——
// 一行放不下就往下排，屏幕上多一两行不算什么，丢信息才是真问题。
func (m *cliModel) statusLines() []string {
	edge := "  "
	avail := m.paintWidth() - len(edge)*2
	if avail < 12 {
		edge = ""
		avail = max(1, m.paintWidth())
	}
	out := wrapSegs(m.statusLeftSegs(), avail, statusSep, m.theme)
	lines := make([]string, 0, len(out))
	for _, ln := range out {
		lines = append(lines, edge+ln+edge)
	}
	if len(lines) == 0 {
		return nil
	}
	return lines
}

// statusLine 是 statusLines 的单串形式，留给「只要一段文本」的调用方。
func (m *cliModel) statusLine() string {
	return strings.Join(m.statusLines(), "\n")
}

// statusHeight 是状态栏占的实际行数，layout 必须扣它而不是写死 1。
// 这里只算宽度不渲染：layout 每帧都跑，渲染代价不能压在它身上。
func (m *cliModel) statusHeight() int {
	_, avail := statusEdge(m.paintWidth())
	if n := statusWrapCount(m.statusLeftSegs(), avail, lipgloss.Width(statusSep)); n > 0 {
		return n
	}
	return 1
}

// hintVisible 判断快捷键行在不在，同样不渲染。
func (m *cliModel) hintVisible() bool {
	return len(m.statusRightSegs()) > 0
}

// hintLine 是快捷键提示，单独一行放在输入框上方。
//
// 快捷键和状态是两类东西：状态是「现在什么样」，捷径是「能干什么」。
// 以前硬塞在同一行左右两端，宽度一紧就互相挤；现在各占各的地方。
func (m *cliModel) hintLine() string {
	segs := m.statusRightSegs()
	if len(segs) == 0 {
		return ""
	}
	edge := "  "
	avail := m.width - len(edge)*2
	if avail < 12 {
		edge = ""
		avail = max(1, m.width)
	}
	lines := wrapSegs(segs, avail, statusSep, m.theme)
	if len(lines) == 0 {
		return ""
	}
	// 靠右站：快捷键是「能干什么」，贴着右沿比吊在左边更好扫，
	// 也不跟左边实时变动的输入打架。折行时只对齐最后一行。
	last := lines[len(lines)-1]
	pad := m.width - len(edge)*2 - lipgloss.Width(last)
	if pad < 0 {
		pad = 0
	}
	return edge + strings.Repeat(" ", pad) + last + edge
}

func (m *cliModel) currentBannerInfo() clitui.BannerInfo {
	view := m.sessionView()
	info := clitui.BannerInfo{
		WorkDir:   shortPath(m.cwd),
		Model:     view.ModelLabel,
		Mode:      view.ApprovalMode,
		ExtraDirs: view.ExtraDirs,
	}
	if info.Mode == "" && m.pendingMode != "" {
		info.Mode = string(m.pendingMode)
	}
	if info.Mode == "" {
		info.Mode = "ask"
	}
	if m.plugins != nil {
		info.PluginCount = len(m.plugins.List())
	}
	return info
}

func (m *cliModel) invalidateBannerCache() {
	for i := range m.cells {
		if m.cells[i].kind == cellBanner {
			m.cells[i].cacheWidth = 0
			m.cells[i].cachedView = ""
		}
	}
}

func (m *cliModel) settleBanner() {
	m.bannerFrame = clitui.BannerMaxFrame
	for i := range m.cells {
		if m.cells[i].kind == cellBanner {
			m.cells[i].done = true
			m.cells[i].cacheWidth = 0
			m.cells[i].cachedView = ""
			if m.vp.ItemCount() == len(m.cells) {
				m.vp = m.vp.ReplaceItem(i, m.renderCellCached(i))
			}
		}
	}
}
