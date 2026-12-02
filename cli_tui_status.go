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
		default:
			if m.round > 1 {
				desc = fmt.Sprintf("正在规划下一步（第 %d 轮）…", m.round)
			} else {
				desc = "正在连接模型并思考…"
			}
		}
	}

	right := fmt.Sprintf(" %s · Esc 停止 · ^T 思考 · ^O 工具 ", humanDuration(elapsed))
	maxDesc := max(10, m.width-lipgloss.Width(right)-6)
	desc = clitui.FitWidth(desc, maxDesc)
	leftPlain := "  " + spin + " " + desc
	gap := max(1, m.width-lipgloss.Width(leftPlain)-lipgloss.Width(right))
	return m.theme.Accent.Render("  "+spin+" ") +
		m.theme.Text.Render(desc) +
		strings.Repeat(" ", gap) +
		m.theme.Muted.Render(right)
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

	right := " ^O 看详情 "
	hasScroll := m.vp.CanScroll()
	if hasScroll {
		right = " PgUp/PgDn 翻页 ·" + right
	}
	if !since.IsZero() {
		right = " " + humanDuration(time.Since(since)) + " ·" + strings.TrimSuffix(right, " ")
		right += " "
	}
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

func (m *cliModel) statusLine() string {
	view := m.sessionView()
	modelLabel := view.ModelLabel
	mode := view.ApprovalMode
	if mode == "" && m.pendingMode != "" {
		mode = string(m.pendingMode)
	}
	parts := []string{m.currentAgentName(), displayPath(m.cwd), modelLabel}
	if m.execDown {
		// 断连比什么都重要，排在最前，否则被 fitWidth 截掉等于没说。
		parts = append([]string{"⚠ 执行端断开·重连中"}, parts...)
	}
	if mode != "" {
		parts = append(parts, mode)
	}
	parts = append(parts, m.formatContextStatusBadge())
	if m.quotaText != "" {
		parts = append(parts, m.quotaText)
	}
	if subCnt := m.activeSubAgentCount(); subCnt > 0 {
		parts = append(parts, fmt.Sprintf("%d sub-agents", subCnt))
	}
	if totalTok := m.tokensIn + m.tokensOut; totalTok > 0 {
		parts = append(parts, fmt.Sprintf("耗 %s tok", formatCompactTokens(totalTok)))
	}
	// 只要开了会就能显示命中率：没命中时也写 0%。
	// 以前要求 cachedTok > 0 才显示，结果是「缓存完全没命中的时候它直接消失」，
	// 而这正是最需要知道出问题的时刻。
	// 命中率之后接意外失效次数：0 次时只留命中率，状态栏不加噪音。
	// 明细（最近一次意外失效重算了多少 token、预期重建几次）在 /usage。
	if s := m.cacheStatusSuffix(); s != "" {
		parts = append(parts, s)
	}
	if m.vp.HasSelection() {
		selTxt := m.vp.SelectedText()
		parts = append([]string{fmt.Sprintf("已选中 %d 字（Ctrl+C / y 复制 · Esc 取消）", utf8.RuneCountInString(selTxt))}, parts...)
	} else if m.copyNotice != "" && time.Now().Before(m.copyNoticeUntil) && m.prominentNotice() == "" {
		parts = append([]string{m.copyNotice}, parts...)
	}
	if m.crossWriteNotice != "" {
		parts = append([]string{m.crossWriteNotice}, parts...)
	}
	// 飞书未读要排在最前：它是「有东西等你处理」的信号，
	// 放在中间会被 fitWidth 截掉，等于没提示。
	if n := m.feishu.Unread(); n > 0 {
		parts = append([]string{fmt.Sprintf("✉ 飞书 %d（^F 看）", n)}, parts...)
	}
	left := strings.Join(parts, "  ·  ")

	// 右侧提示按「现在最需要知道什么」排。滚动提示只在真有东西
	// 滚不动/滚得动时才出：内容没超过视口时写「PgUp 滚动」是噪音。
	right := "/ 指令  ^K 模型  ^T 思考  ^O 详情"
	if m.busy {
		right = "Esc 停止  ^T 思考  ^O 详情  ^C 退出"
	}
	if m.vp.CanScroll() {
		right = "PgUp/PgDn 翻页  " + right
	}
	maxLeft := m.width - lipgloss.Width(right) - 2
	if maxLeft < 8 {
		return fitWidth(left, m.width)
	}
	left = fitWidth(left, maxLeft)
	gap := m.width - lipgloss.Width(left) - lipgloss.Width(right)
	if gap < 1 {
		return fitWidth(left, m.width)
	}
	return left + strings.Repeat(" ", gap) + right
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
