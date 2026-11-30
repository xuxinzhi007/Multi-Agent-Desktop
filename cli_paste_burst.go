package main

// cli_paste_burst.go 处理 Windows 控制台的多行粘贴。
//
// 根因：Windows 上 bubbletea 走 Console API（conInputReader）逐条读 KEY_EVENT，
// bracketed paste 的 \x1b[200~ 标记根本到不了程序。粘贴被拆成逐字符消息，
// 每个换行都是一次 VK_RETURN → KeyEnter → SubmitMsg，于是“每一段都直接发出一条消息”。
//
// 修复：按节奏区分机器粘贴与人手打字。控制台粘贴的事件在同一批里连续送达，
// 相邻按键间隔是毫秒级；人手打字很难连续多键都低于 50ms。判定为粘贴突发时，
// Enter 一律转成换行留在草稿里，由用户再按一次 Enter 整体发送。

import (
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

const (
	// pasteBurstGap：相邻按键超过这个间隔就认为是人手输入，突发清零。
	// Windows 调度粒度约 15ms，50ms 能容忍偶发的处理延迟又不至于误判人手。
	pasteBurstGap = 50 * time.Millisecond
	// pasteBurstMinChars：突发里至少积累这么多字符，Enter 才按粘贴换行处理。
	// 配合“间隔 <50ms”双条件，误判需要人手连续 4 键都快于 50ms，几乎不可能；
	// 即便误判，后果也只是 Enter 变一次换行，再按一次即发送。
	pasteBurstMinChars = 4
)

// notePasteBurstKey 记录按键节奏。只统计真正落到输入框的按键
//（弹窗/审批/选择器消费掉的键到不了这里，突发会因间隔超时自然清零）。
func (m *cliModel) notePasteBurstKey(msg tea.KeyMsg) {
	now := time.Now()
	if now.Sub(m.pasteBurstLastKey) > pasteBurstGap {
		m.pasteBurstChars = 0
	}
	m.pasteBurstLastKey = now
	if msg.Paste {
		// bracketed paste 自带边界，不需要节奏猜测；也不要把紧随其后的
		// 真实 Enter 误吞掉。
		m.pasteBurstChars = 0
		return
	}
	switch msg.Type {
	case tea.KeyRunes:
		m.pasteBurstChars += len(msg.Runes)
	case tea.KeySpace:
		m.pasteBurstChars++
	}
}

func (m *cliModel) pasteBurstActive() bool {
	return m.pasteBurstChars >= pasteBurstMinChars && time.Since(m.pasteBurstLastKey) <= pasteBurstGap
}

// interceptPasteBurstEnter 把粘贴突发里的 Enter 转成换行。返回 true 表示按键已消费。
func (m *cliModel) interceptPasteBurstEnter(msg tea.KeyMsg) bool {
	if !m.pasteBurstActive() {
		return false
	}
	switch msg.Type {
	case tea.KeyEnter:
		if msg.Alt {
			return false // Alt+Enter 本来就是换行，交给编辑器
		}
		m.input = m.input.InsertText("\n")
		m.pasteBurstEnterAt = time.Now()
		// 首行很短的粘贴（如 "hi\n..."）后续行也要留在草稿里：
		// 一旦确认进入粘贴，突发保持到节奏中断为止。
		m.pasteBurstChars = max(m.pasteBurstChars, pasteBurstMinChars)
		m.suggest = m.suggest.Update(m.input.Value())
		lines := strings.Count(m.input.Value(), "\n") + 1
		m.copyNotice = fmt.Sprintf("已接收多行粘贴（%d 行）：换行已保留，按 Enter 一次性发送", lines)
		m.copyNoticeUntil = time.Now().Add(4 * time.Second)
		return true
	case tea.KeyCtrlJ:
		// 无 bracketed paste 的终端粘贴 CRLF 时，\r 已转成换行，
		// 吞掉紧随的 \n（Ctrl+J），避免一行变两行。
		if !m.pasteBurstEnterAt.IsZero() && time.Since(m.pasteBurstEnterAt) <= pasteBurstGap {
			return true
		}
	}
	return false
}