package main

// cli_tui_submit.go 处理任务提交和运行中插入说明。

import (
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"multi-agent-desktop/internal/agent"
	"multi-agent-desktop/internal/clitui"
)

func (m *cliModel) submit(line string) (tea.Model, tea.Cmd) {
	return m.submitPrompt("", line)
}

func (m *cliModel) submitPrompt(display, line string) (tea.Model, tea.Cmd) {
	line = strings.TrimSpace(line)
	if line == "/" {
		m.pushSystem(slashHelp(m.cmds))
		m.layout()
		return m, nil
	}
	if line == "" && len(m.draftImages) == 0 {
		return m, nil
	}
	if m.approvals.Active() {
		if req, ok := m.approvals.Current(); ok {
			if !approvalLineRecognized(line) {
				m.pushSystem("请按 y 允许本次、a 本会话记住，或 n 拒绝。")
				m.layout()
				return m, nil
			}
			allow, rem := headlessDecision(line)
			m.applyApproval(req, clitui.ApprovalChoice{Allow: allow, Remember: rem})
			m.layout()
			return m, nil
		}
	}
	if strings.HasPrefix(line, "!") {
		return m.execBangCommand(line)
	}
	if strings.HasPrefix(line, "/") {
		name, arg := splitSlash(line)
		return m.execSlash(name, arg)
	}
	if m.busy {
		if m.compactCancel != nil {
			m.pushSystem("正在压缩上下文，请稍后再发。")
			m.layout()
			return m, nil
		}
		return m.steerTurn(line)
	}
	if err := m.ensureActiveSession(); err != nil {
		m.pushError(err.Error())
		m.layout()
		return m, nil
	}

	promptText, blocks, builtLabel, imgErr := m.takePromptImages(line)
	if imgErr != nil {
		m.pushError("图片保存失败：" + imgErr.Error())
		m.layout()
		return m, nil
	}
	userLabel := strings.TrimSpace(display)
	if userLabel == "" {
		userLabel = builtLabel
	} else if len(blocks) > 0 {
		userLabel = formatAttachedImageLabel(len(blocks), userLabel, m.currentModelSeesImages())
	}

	m.busy = true
	m.turnStart = time.Now()
	m.phase = "waiting"
	m.round = 1
	m.prepHint = ""
	m.liveIdx = -1
	m.thinkIdx = -1
	m.lastAssistantIdx = -1
	m.lastErr = ""
	m.cells = append(m.cells, transcriptCell{kind: cellUser, role: "你", raw: userLabel, done: true})
	m.liveWorkAt = len(m.cells)
	m.rebuildViewport(true)
	m.layout()

	id := m.agentID
	mgr := m.mgr
	ctx := m.ctx
	if m.remote != nil {
		if len(blocks) > 0 {
			return m, func() tea.Msg {
				return cliTurnDone{err: fmt.Errorf("执行端在另一边，图片请在那一边发")}
			}
		}
		return m, func() tea.Msg {
			if err := m.remote.Prompt(ctx, id, promptText); err != nil {
				return cliTurnDone{err: err}
			}
			return nil
		}
	}
	return m, func() tea.Msg {
		var err error
		if len(blocks) > 0 {
			_, err = mgr.RunBlocks(ctx, id, promptText, blocks)
		} else {
			_, err = mgr.RunPrompt(ctx, id, promptText)
		}
		return cliTurnDone{err: err}
	}
}

func (m *cliModel) steerTurn(line string) (tea.Model, tea.Cmd) {
	if m.mgr == nil || m.agentID == "" {
		m.pushSystem("这一轮还在运行，但还没有当前会话。")
		m.layout()
		return m, nil
	}
	promptText, blocks, userLabel, imgErr := m.takePromptImages(line)
	if imgErr != nil {
		m.pushError("图片保存失败：" + imgErr.Error())
		m.layout()
		return m, nil
	}
	if userLabel == "" {
		userLabel = promptText
	}
	intent := agent.ClassifySteer(promptText)
	stopNow := intent == agent.SteerStop || intent == agent.SteerStopAll
	m.cells = append(m.cells, transcriptCell{kind: cellUser, role: "你", raw: userLabel, done: true, queued: !stopNow})
	m.rebuildViewport(true)
	var err error
	if m.remote != nil {
		if len(blocks) > 0 {
			err = fmt.Errorf("执行端在另一边，图片请在那一边发")
		} else {
			err = m.remote.Prompt(m.ctx, m.agentID, promptText)
		}
	} else {
		err = m.mgr.Prompt(m.ctx, agent.PromptRequest{AgentID: m.agentID, Text: promptText, Blocks: blocks, Ctx: m.ctx})
	}
	if err != nil {
		m.pushError("没能插入这一轮：" + err.Error())
	} else if stopNow {
		m.finishLiveCells()
		if m.sessionStillWorking() {
			m.busy = true
			m.liveWorkAt = -1
		} else {
			m.busy = false
			m.phase = ""
			m.liveWorkAt = -1
		}
		m.pushSteerAck(agent.SteerAck(intent))
	}
	m.layout()
	return m, nil
}
