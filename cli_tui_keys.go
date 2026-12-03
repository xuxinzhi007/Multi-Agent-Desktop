package main

// cli_tui_keys.go 处理按键、审批确认和提交前的交互。

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"

	"multi-agent-desktop/internal/clitui"
)

func (m *cliModel) toggleThinkExpanded() {
	m.expandThink = !m.expandThink
	for i := range m.cells {
		if m.cells[i].kind == cellThink {
			m.cells[i].cacheWidth = 0
			m.cells[i].cachedView = ""
		}
	}
	m.rebuildViewport(false)
}

func (m *cliModel) copyActiveSelection() bool {
	if !m.vp.HasSelection() {
		return false
	}
	txt := m.vp.SelectedText()
	m.vp = m.vp.ClearSelection()
	if strings.TrimSpace(txt) == "" {
		return true
	}
	if err := copyToClipboardWithOSC52(txt); err != nil {
		m.copyNotice = "复制失败: " + firstLine(err.Error())
	} else {
		m.copyNotice = fmt.Sprintf("✓ 已复制 (%d 字)", utf8.RuneCountInString(txt))
	}
	m.copyNoticeUntil = time.Now().Add(3 * time.Second)
	return true
}

func (m *cliModel) onKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if msg.String() == "ctrl+c" {
		if m.copyActiveSelection() {
			m.layout()
			return m, nil
		}
		if m.busy && m.agentID != "" && (m.mgr != nil || m.remote != nil) {
			if m.stopCurrent() {
				m.busy = false
				m.finishLiveCells()
				m.pushSystem("已停止")
			}
			m.quitArmed = false
			m.layout()
			return m, nil
		}
		if m.quitArmed && time.Since(m.quitArmedAt) < 3*time.Second {
			return m, tea.Quit
		}
		m.quitArmed = true
		m.quitArmedAt = time.Now()
		m.pushSystem("再按一次退出")
		m.layout()
		return m, nil
	}
	m.quitArmed = false
	if m.vp.HasSelection() {
		switch msg.String() {
		case "ctrl+y":
			m.copyActiveSelection()
			m.layout()
			return m, nil
		case "y":
			if strings.TrimSpace(m.input.Value()) == "" {
				m.copyActiveSelection()
				m.layout()
				return m, nil
			}
		case "esc":
			m.vp = m.vp.ClearSelection()
			m.layout()
			return m, nil
		}
	}
	if m.bannerFrame < clitui.BannerMaxFrame {
		m.settleBanner()
	}
	if m.toolModal.Open() {
		var used bool
		m.toolModal, used = m.toolModal.HandleKey(msg)
		if used {
			m.layout()
			return m, nil
		}
	}
	if m.feishu.HandleKey(msg) {
		m.layout()
		return m, nil
	}
	if msg.String() == "ctrl+f" && !m.picker.Active() && !m.approvals.Active() {
		return m.openFeishu()
	}
	if msg.String() == "ctrl+o" {
		m.toolModal = m.toolModal.Toggle(m.tools, m.width, max(4, m.height-1))
		m.layout()
		return m, nil
	}
	if msg.String() == "ctrl+t" {
		m.toggleThinkExpanded()
		m.layout()
		return m, nil
	}
	if msg.String() == "ctrl+k" {
		m.openModelPicker()
		m.layout()
		return m, nil
	}
	if msg.String() == "ctrl+g" && !m.picker.Active() {
		if !m.openAgentsPicker() {
			m.pushSystem("当前主对话还没有子智能体。")
		}
		m.layout()
		return m, nil
	}
	if msg.String() == "shift+tab" {
		m.cyclePermissionMode()
		m.layout()
		return m, nil
	}
	if !m.toolModal.Open() && !m.approvals.Active() && !m.picker.Active() && isSessionTabKey(msg) {
		out := m.cycleSessionTab(sessionTabDelta(msg))
		if out != "" {
			m.pushSystem(out)
		}
		m.layout()
		return m, nil
	}
	if isClipboardImageHotkey(msg) {
		m.handleClipboardPaste(msg.String())
		m.layout()
		return m, nil
	}
	if m.approvals.Active() {
		cur, _ := m.approvals.Current()
		var choice *clitui.ApprovalChoice
		var used bool
		m.approvals, choice, used = m.approvals.HandleKey(msg)
		if choice != nil && cur.ID != "" {
			m.applyApproval(cur, *choice)
		}
		if used {
			m.layout()
			return m, nil
		}
	}
	if m.picker.Active() {
		prevKind := m.picker.Kind()
		var chosen *clitui.PickerItem
		var used bool
		m.picker, chosen, _, used = m.picker.HandleKey(msg)
		if chosen != nil {
			m.onPickerChosen(prevKind, *chosen)
		}
		if used {
			m.layout()
			return m, nil
		}
	}
	if msg.Type == tea.KeyEsc {
		if m.suggest.Visible() {
			m.suggest = m.suggest.Close()
			m.layout()
			return m, nil
		}
		if m.compactCancel != nil {
			// 取消后 CompactSession 会带着 ctx 错误返回，收尾在 onCompactDone 里做。
			m.compactAborted = true
			m.compactCancel()
			m.prepHint = "正在取消压缩…"
			m.layout()
			return m, nil
		}
		if m.busy && m.agentID != "" && (m.mgr != nil || m.remote != nil) {
			if m.stopCurrent() {
				m.finishLiveCells()
				if m.sessionStillWorking() {
					m.busy = true
					m.liveWorkAt = -1
				} else {
					m.busy = false
					m.liveWorkAt = -1
				}
				m.pushSystem("已停止当前轮。")
			}
			m.layout()
			return m, nil
		}
		if strings.TrimSpace(m.input.Value()) != "" {
			m.input = m.input.Reset()
			m.suggest = m.suggest.Close()
			m.layout()
			return m, nil
		}
	}
	// 粘贴突发检测必须在 suggest 的 Enter 分支之前：否则粘贴内容里以 / 开头的行
	// 会被当成斜杠命令直接执行。
	m.notePasteBurstKey(msg)
	if m.interceptPasteBurstEnter(msg) {
		m.layout()
		return m, nil
	}
	if m.suggest.Visible() {
		switch msg.String() {
		case "up":
			m.suggest = m.suggest.CursorUp()
			return m, nil
		case "down":
			m.suggest = m.suggest.CursorDown()
			return m, nil
		case "tab":
			if sel, ok := m.suggest.Selected(); ok {
				if m.suggest.Mode() == clitui.ModeCommand && m.tryOpenSlashPicker(sel.Name) {
					m.input = m.input.Reset()
					m.suggest = m.suggest.Close()
					m.layout()
					return m, nil
				}
				m.input = m.input.SetValue(m.suggest.Completion(sel))
				m.suggest = m.suggest.Update(m.input.Value())
				m.layout()
			}
			return m, nil
		case "enter":
			// 一级命令：输入不是完整写法时 Enter 只补全，避免 /cl 直接跑成 /clear。
			// 二级参数 / @ 路径：Enter 也是采用候选；路径已补到实项后再次 Enter 就是发送。
			raw := strings.TrimSpace(m.input.Value())
			if raw == "" {
				return m, nil
			}
			// 命令名已完整（或参数已定稿）→ 直接执行，把已敲的参数原样带过去。
			// 这条必须先于“补全”判断：否则 `/compact ` 这种带尾空格的输入会因为
			// 补全值多一个空格而永远判不相等，Enter 变成死键。
			if m.suggest.Mode() != clitui.ModePath && m.suggest.ExecutesOnEnter() {
				name, arg := splitSlash(raw)
				m.input = m.input.PushHistory(raw).Reset()
				m.suggest = m.suggest.Close()
				m.layout()
				return m.execSlash(name, arg)
			}
			sel, ok := m.suggest.Selected()
			if !ok {
				// 没有高亮项（匹配把握不足）：不替用户猜，关掉补全按原样提交。
				m.suggest = m.suggest.Close()
				m.input = m.input.PushHistory(raw).Reset()
				m.layout()
				return m.submit(raw)
			}
			comp := m.suggest.Completion(sel)
			if strings.EqualFold(raw, strings.TrimSpace(comp)) {
				if !m.suggest.InPathMode() {
					name, arg := splitSlash(raw)
					m.input = m.input.PushHistory(sel.Name).Reset()
					m.suggest = m.suggest.Close()
					m.layout()
					return m.execSlash(name, arg)
				}
				// 路径已补全到实项：按 Enter 就是发送这条消息
				m.input = m.input.PushHistory(raw).Reset()
				m.suggest = m.suggest.Close()
				m.layout()
				return m.submit(raw)
			}
			m.input = m.input.SetValue(comp)
			m.suggest = m.suggest.Update(m.input.Value())
			m.layout()
			return m, nil
		}
	}
	switch msg.String() {
	case "pgup", "pgdown":
		var cmd tea.Cmd
		m.vp, cmd = m.vp.Update(msg)
		return m, cmd
	}
	if m.interceptBracketedImagePaste(msg) {
		m.layout()
		return m, nil
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	m.syncDraftImagesWithInput()
	curVal := m.input.Value()
	if cmdName, ok := trailingSlashCommand(curVal); ok && m.tryOpenSlashPicker(cmdName) {
		m.input = m.input.Reset()
		m.suggest = m.suggest.Close()
		m.layout()
		return m, cmd
	}
	m.suggest = m.suggest.Update(curVal)
	m.layout()
	return m, cmd
}

func (m *cliModel) applyApproval(req clitui.ApprovalReq, c clitui.ApprovalChoice) {
	if m.mgr == nil || m.mgr.Approvals() == nil {
		m.pushError("没有审批中心")
		return
	}
	reason := ""
	if !c.Allow {
		reason = "终端拒绝"
	}
	var err error
	if c.Project {
		err = m.mgr.Approvals().ApplyProject(req.ID, reason)
	} else {
		err = m.mgr.Approvals().Decide(req.ID, c.Allow, c.Remember, reason)
	}
	if err != nil {
		m.pushError(err.Error())
		return
	}
	// 成功后再从队列拿掉，失败时卡片还在，可以重试。
	// Decide 若已同步把 done 事件送进界面，队列已被收起并写过结果行，这里不再重复。
	if m.approvals.Has(req.ID) {
		m.approvals = m.approvals.Remove(req.ID)
		d := ApprovalDone{ID: req.ID, Allow: c.Allow, Remember: c.Remember, Project: c.Project}
		if !c.Allow {
			d.Reason = reason
		}
		m.pushSystem(approvalDoneLine(d, req.Tool, req.Title))
	}
}

func isSessionTabKey(msg tea.KeyMsg) bool {
	switch msg.String() {
	case "ctrl+tab", "shift+ctrl+tab", "ctrl+pgdown", "ctrl+pgup":
		return true
	default:
		return false
	}
}

func sessionTabDelta(msg tea.KeyMsg) int {
	switch msg.String() {
	case "shift+ctrl+tab", "ctrl+pgup":
		return -1
	default:
		return 1
	}
}
