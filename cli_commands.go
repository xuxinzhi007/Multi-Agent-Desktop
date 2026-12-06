package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"multi-agent-desktop/internal/agent"
	"multi-agent-desktop/internal/approval"
	"multi-agent-desktop/internal/clitui"
	"multi-agent-desktop/internal/feishu"
	"multi-agent-desktop/internal/llm"
	"multi-agent-desktop/internal/proc"
	"multi-agent-desktop/internal/skill"
)

// cliCompactDoneMsg 是 /compact 跑完的结果。压缩是一次真实的模型调用，
// 在后台跑，跑完再回到界面。
type cliCompactDoneMsg struct {
	agentID string
	res     agent.CompactResult
	err     error
	took    time.Duration
}

type cliCompactProgressMsg struct {
	step, steps, chars int
}

type cliQoderLoginMsg struct {
	cfg llm.Config
	err error
}

type cliFeishuDoneMsg struct {
	text string
	err  error
}

type cliBangResultMsg struct {
	cmd      string
	callID   string
	output   string
	exitCode int
	duration time.Duration
	err      error
}

type cliBangOutputMsg struct {
	callID string
	chunk  string
}

type bangStreamWriter struct {
	mu      sync.Mutex
	buf     *bytes.Buffer
	pending []byte
	pump    *uiPump
	callID  string
	cmd     string
}

func (w *bangStreamWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n, err := w.buf.Write(p)
	w.pending = append(w.pending, p...)
	w.flushLocked(false)
	return n, err
}

func (w *bangStreamWriter) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.flushLocked(true)
}

func (w *bangStreamWriter) flushLocked(all bool) {
	if len(w.pending) == 0 || w.pump == nil {
		if all {
			w.pending = nil
		}
		return
	}
	chunk := ""
	if !all {
		i := bytes.LastIndexByte(w.pending, '\n')
		if i < 0 && len(w.pending) < 1024 {
			return
		}
		if i >= 0 {
			chunk = string(w.pending[:i+1])
			w.pending = append([]byte(nil), w.pending[i+1:]...)
		} else {
			chunk = string(w.pending)
			w.pending = nil
		}
	} else {
		chunk = string(w.pending)
		w.pending = nil
	}
	if chunk != "" {
		w.pump.Send(cliBangOutputMsg{callID: w.callID, chunk: chunk})
	}
}

func formatCompactTokens(n int) string {
	if n >= 1000000 {
		return fmt.Sprintf("%.1fM", float64(n)/1000000.0)
	}
	if n >= 1000 {
		return fmt.Sprintf("%.1fk", float64(n)/1000.0)
	}
	return fmt.Sprintf("%d", n)
}

func (m *cliModel) refreshContextStats() {
	if m.mgr == nil {
		return
	}
	m.ctxStats = m.mgr.EstimateContextUsage(m.agentID, m.cwd)
	m.applyResolvedContextWindow()
}

// applyResolvedContextWindow 用状态栏同一份已解析模型来定窗口。
// 发第一条消息前还没有会话，EstimateContextUsage 会落到空配置的 8192，
// 但开场已经能显示 qoder/DeepSeek-V4-Pro 这类模型，窗口不该写成 8.2k。
func (m *cliModel) applyResolvedContextWindow() {
	view := m.sessionView()
	if !view.HasModel {
		return
	}
	limit := llm.ContextLimit(llm.ApplyDefaults(view.Model))
	if limit <= 0 {
		return
	}
	st := m.ctxStats
	if st.WindowLimitTok == limit {
		return
	}
	st.WindowLimitTok = limit
	if st.WindowLimitTok > 0 {
		st.Percent = (st.EstimatedTok * 100) / st.WindowLimitTok
		if st.Percent > 100 {
			st.Percent = 100
		}
	}
	m.ctxStats = st
}

func (m *cliModel) formatContextStatusBadge() string {
	used, limit := 0, 0
	if u, l, ok := m.loopContext(); ok {
		// 与自动压缩同源：循环报多少就显示多少。
		used, limit = u, l
	} else {
		st := m.ctxStats
		if st.WindowLimitTok <= 0 {
			m.refreshContextStats()
			st = m.ctxStats
		}
		if st.WindowLimitTok <= 0 {
			return "ctx 0%"
		}
		used, limit = st.EstimatedTok, st.WindowLimitTok
	}
	pct := 0
	if limit > 0 {
		pct = (used * 100) / limit
	}
	prefix := "ctx"
	if used > limit {
		prefix = "⚠ ctx 超出"
	} else if pct >= 85 {
		prefix = "⚠ ctx"
	}
	return fmt.Sprintf("%s %d%% (%s/%s)",
		prefix,
		pct,
		formatCompactTokens(used),
		formatCompactTokens(limit),
	)
}

func permissionModeNotice(mode approval.Mode) string {
	switch mode {
	case approval.ModeReadOnly:
		return "权限模式 → readonly：只读，写操作会直接拒绝，不会再询问。"
	case approval.ModePlan:
		return "权限模式 → plan：计划。只读命令可以执行，写文件和会改环境的命令会直接拒绝。"
	case approval.ModeFull:
		return "权限模式 → full：全部放开，所有工具和命令都会直接执行、不再询问。此档危险，用完请切回 ask 或 auto。"
	case approval.ModeAuto:
		return "权限模式 → auto：工作区内的文件编辑可自动放行，命令和其他写操作仍要询问。"
	case approval.ModeAsk:
		return "权限模式 → ask：谨慎模式，写操作和命令执行前都会先确认。"
	default:
		return "权限模式 → " + string(mode)
	}
}

func (m *cliModel) currentPermissionMode() approval.Mode {
	if m.pendingMode != "" {
		return m.pendingMode
	}
	if m.mgr != nil && m.mgr.Approvals() != nil && m.agentID != "" {
		return m.mgr.Approvals().ModeOf(m.agentID)
	}
	return approval.ModeAuto
}

func (m *cliModel) applyPermissionMode(next approval.Mode) {
	if m.agentID != "" {
		m.setPermissionMode(next)
		return
	}
	m.pendingMode = next
	m.invalidateBannerCache()
}

func (m *cliModel) consumePendingPermissionMode() {
	if m.pendingMode == "" || m.agentID == "" {
		return
	}
	m.setPermissionMode(m.pendingMode)
	m.pendingMode = ""
}

func (m *cliModel) showPermissionModeNotice(mode approval.Mode) {
	m.copyNotice = permissionModeNotice(mode)
	m.copyNoticeUntil = time.Now().Add(5 * time.Second)
}

func (m *cliModel) prominentNotice() string {
	if m.copyNotice == "" || time.Now().After(m.copyNoticeUntil) {
		return ""
	}
	if strings.HasPrefix(m.copyNotice, "权限模式") {
		return m.copyNotice
	}
	return ""
}

func (m *cliModel) prominentNoticeHeight() int {
	if m.prominentNotice() == "" {
		return 0
	}
	return 1
}

func (m *cliModel) prominentNoticeView() string {
	text := m.prominentNotice()
	if text == "" {
		return ""
	}
	return m.theme.Warn.Render(clitui.FitWidth("  "+text, m.width))
}

func (m *cliModel) cyclePermissionMode() {
	if m.mgr == nil || m.mgr.Approvals() == nil {
		return
	}
	cur := m.currentPermissionMode()
	next := approval.NextMode(cur)
	m.applyPermissionMode(next)
	m.showPermissionModeNotice(next)
}

func (m *cliModel) setPermissionMode(next approval.Mode) {
	if m.mgr == nil || m.agentID == "" {
		return
	}
	if c := m.mgr.Approvals(); c != nil {
		c.SetMode(m.agentID, next)
		c.ResolvePendingForMode(m.agentID, next)
	}
	m.mgr.SetPermissionMode(m.agentID, string(next))
	rememberUserPermission(string(next))
	m.invalidateBannerCache()
}

func (m *cliModel) execBangCommand(rawCmd string) (tea.Model, tea.Cmd) {
	cmdText := strings.TrimSpace(strings.TrimPrefix(rawCmd, "!"))
	if cmdText == "" {
		m.pushSystem("用法：!<本地Shell命令>，例如 `!git status` 或 `!go test ./...`")
		m.layout()
		return m, nil
	}
	m.cells = append(m.cells, transcriptCell{
		kind: cellUser,
		role: "你",
		raw:  "! " + cmdText,
		done: true,
	})
	m.rebuildViewport(true)
	m.layout()

	callID := fmt.Sprintf("bang-%d", time.Now().UnixNano())
	m.cells = append(m.cells, transcriptCell{
		kind:    cellTool,
		callID:  callID,
		tool:    "bash",
		title:   cmdText,
		input:   fmt.Sprintf(`{"command":%q}`, cmdText),
		started: time.Now(),
	})
	m.rebuildViewport(true)
	m.layout()

	cwd := m.cwd
	parentCtx := m.ctx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	pump := m.uiPump
	return m, func() tea.Msg {
		start := time.Now()
		cctx, cancel := context.WithCancel(parentCtx)
		defer cancel()
		c := proc.CommandContext(cctx, cmdText)
		if cwd != "" {
			c.Dir = cwd
		}
		proc.Setup(c)
		var out bytes.Buffer
		lw := &bangStreamWriter{buf: &out, pump: pump, callID: callID, cmd: cmdText}
		c.Stdout = lw
		c.Stderr = lw
		err := c.Run()
		lw.Flush()
		code := 0
		if err != nil {
			if ee, ok := err.(*exec.ExitError); ok {
				code = ee.ExitCode()
			} else {
				code = 1
			}
		}
		return cliBangResultMsg{
			cmd:      cmdText,
			callID:   callID,
			output:   strings.TrimRight(out.String(), "\n"),
			exitCode: code,
			duration: time.Since(start),
			err:      err,
		}
	}
}

func (m *cliModel) onBangOutput(msg cliBangOutputMsg) {
	if msg.callID == "" || msg.chunk == "" {
		return
	}
	for i := len(m.cells) - 1; i >= 0; i-- {
		c := &m.cells[i]
		if c.kind == cellTool && c.callID == msg.callID && !c.done {
			c.output += msg.chunk
			c.cacheWidth = 0
			c.cachedView = ""
			m.rebuildViewport(false)
			return
		}
	}
}

func (m *cliModel) onBangResult(msg cliBangResultMsg) {
	st := "ok"
	if msg.err != nil {
		st = "error"
	}
	ec := msg.exitCode
	out := msg.output
	if len(out) > 16000 {
		out = out[:16000] + "\n... [输出过长已截断]"
	}
	callID := msg.callID
	if callID == "" {
		callID = fmt.Sprintf("bang-%d", time.Now().UnixNano())
	}
	matched := false
	for i := len(m.cells) - 1; i >= 0; i-- {
		c := &m.cells[i]
		if c.kind == cellTool && c.callID == callID {
			c.output = out
			c.status = st
			c.exitCode = &ec
			c.duration = msg.duration
			c.done = true
			c.cacheWidth = 0
			c.cachedView = ""
			matched = true
			break
		}
	}
	if !matched {
		m.cells = append(m.cells, transcriptCell{
			kind:     cellTool,
			callID:   callID,
			tool:     "bash",
			title:    msg.cmd,
			input:    fmt.Sprintf(`{"command":%q}`, msg.cmd),
			output:   out,
			status:   st,
			exitCode: &ec,
			duration: msg.duration,
			done:     true,
		})
	}
	m.tools = append(m.tools, clitui.ToolRecord{
		CallID:   callID,
		Tool:     "bash",
		Title:    msg.cmd,
		Status:   st,
		Output:   out,
		ExitCode: &ec,
		Duration: msg.duration,
	})
	m.rebuildViewport(false)
	m.layout()
}

func (m *cliModel) cmdContext() string {
	m.refreshContextStats()
	st := m.ctxStats
	const barWidth = 20
	filled := (st.Percent * barWidth) / 100
	if filled > barWidth {
		filled = barWidth
	}
	bar := "[" + strings.Repeat("█", filled) + strings.Repeat("░", barWidth-filled) + "]"

	guide := "未检测到（可用 /init 生成 AGENTS.md）"
	if st.GuideFile != "" {
		guide = st.GuideFile + "（已自动注入动态上下文）"
	}

	var b strings.Builder
	fmt.Fprintf(&b, "上下文窗口占用  %s %d%%（约 %s / %s tokens）\n",
		bar, st.Percent, formatCompactTokens(st.EstimatedTok), formatCompactTokens(st.WindowLimitTok))
	fmt.Fprintf(&b, "  历史消息    %d 条（可用 /compact 压缩，/undo 撤回上一轮，/clear 清屏）\n", st.Messages)
	// 上面的占用只算真正会发给模型的部分，这里说清楚是哪一部分。
	switch {
	case st.Compacted > 0:
		fmt.Fprintf(&b, "  发给模型    摘要 1 份 + 最近 %d 条原文（更早的 %d 条已压缩成摘要，对话记录里仍然保留）\n", st.SentMessages, st.Compacted)
	case st.SentMessages < st.Messages:
		fmt.Fprintf(&b, "  发给模型    最近 %d 条（更早的 %d 条这一轮带不上；/compact 可以把它们压成摘要带上）\n", st.SentMessages, st.Messages-st.SentMessages)
	default:
		fmt.Fprintf(&b, "  发给模型    全部 %d 条原文（占到窗口约四分之三时会自动压缩较早的部分）\n", st.SentMessages)
	}
	fmt.Fprintf(&b, "  项目规范    %s\n", guide)
	if st.InjectedNoteCount == 0 {
		fmt.Fprintf(&b, "  本轮注入笔记  无（只注入本会话已挂上的笔记，不会带上全库或自动结论）\n")
	} else {
		fmt.Fprintf(&b, "  本轮注入笔记  %d 条：%s\n", st.InjectedNoteCount, strings.Join(st.InjectedNotes, "、"))
	}
	fmt.Fprintf(&b, "  会话日志    不自动注入提示；要用 memory_search 检索本会话记录（显式 all=true 才查其它会话）\n")
	fmt.Fprintf(&b, "  已挂载能力  技能 %d 项（仅索引头，按需懒加载正文） · MCP 工具 %d 个 · 插件工具 %d 个\n",
		st.SkillCount, st.MCPToolCount, st.PluginToolCnt)
	if len(st.InjectedSkills) == 0 {
		fmt.Fprintf(&b, "  本轮注入技能  无（系统提示只放已发现技能的名字和描述，正文用 read_skill 按需取）\n")
	} else {
		shown := st.InjectedSkills
		suffix := ""
		if st.SkillCount > len(shown) {
			suffix = fmt.Sprintf("（另有 %d 项仅可通过 read_skill 按名读取）", st.SkillCount-len(shown))
		}
		fmt.Fprintf(&b, "  本轮注入技能  %d 项：%s%s\n", len(shown), strings.Join(shown, "、"), suffix)
	}
	if m.tokensIn+m.tokensOut > 0 {
		fmt.Fprintf(&b, "  本会话实耗  输入 %s tok · 输出 %s tok\n",
			formatCompactTokens(m.tokensIn), formatCompactTokens(m.tokensOut))
	}
	// 原来 /cost 的窗口与轮次统计并到这里：窗口占用、消息数、实耗本来就是同一份读数，
	// 分两条指令只会让人少看一半。
	fmt.Fprintf(&b, "  估算       窗口约 %s / %s tokens（%d%% · %d 条消息）\n",
		formatCompactTokens(st.EstimatedTok), formatCompactTokens(st.WindowLimitTok), st.Percent, st.Messages)
	// 缓存明细也挂在这里（/cost 已并进本指令）：命中率背后到底是
	// 「压缩导致的预期重建」还是「意外失效」，只有分段才看得出。
	b.WriteString(m.cmdUsage())
	b.WriteString("\n")
	return strings.TrimRight(b.String(), "\n")
}

// startCompact 发起 /compact。
//
// 压缩要问一次模型，长对话要几十秒。以前它在界面线程里同步跑，这段时间整个
// 终端是卡死的；而且模型调用失败时会悄悄换成本地拼的几行字，所以「瞬间完成」
// 的那几次其实根本没有问模型。现在放到后台跑，状态行显示进度，Esc 可以取消。
func (m *cliModel) startCompact(arg string) (tea.Model, tea.Cmd) {
	if m.mgr == nil || m.agentID == "" {
		m.pushSystem("没有压缩：还没有当前会话。")
		m.layout()
		return m, nil
	}
	if m.busy {
		m.pushSystem("这一轮还在运行，按 Esc 或输入 /stop 停止后再压缩。")
		m.layout()
		return m, nil
	}
	parent := m.ctx
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	pump := m.uiPump
	ctx = agent.WithCompactProgress(ctx, func(step, steps, chars int) {
		if pump != nil {
			pump.Send(cliCompactProgressMsg{step: step, steps: steps, chars: chars})
		}
	})
	m.compactCancel = cancel
	m.compactAborted = false
	m.busy = true
	m.turnStart = time.Now()
	m.phase = "waiting"
	m.prepHint = "正在让模型把较早的对话写成摘要（Esc 取消，历史不会丢）…"
	m.layout()

	mgr, id, start := m.mgr, m.agentID, time.Now()
	return m, func() tea.Msg {
		res, err := mgr.CompactSession(ctx, id, arg)
		return cliCompactDoneMsg{agentID: id, res: res, err: err, took: time.Since(start)}
	}
}

func (m *cliModel) onCompactProgress(msg cliCompactProgressMsg) {
	if msg.steps <= 0 {
		msg.steps = 1
	}
	if msg.step <= 0 {
		msg.step = 1
	}
	m.prepHint = fmt.Sprintf("正在写摘要 %d/%d · 已生成 %d 字（Esc 取消，历史不会丢）", msg.step, msg.steps, msg.chars)
	m.layout()
}

func (m *cliModel) onCompactDone(msg cliCompactDoneMsg) {
	if m.compactCancel != nil {
		m.compactCancel()
		m.compactCancel = nil
	}
	cancelled := msg.err != nil && (m.compactAborted || errors.Is(msg.err, context.Canceled))
	m.compactAborted = false
	m.busy = false
	m.prepHint = ""
	if msg.agentID != m.agentID {
		// 压缩期间切到了别的会话：结果属于那个会话，这里不重画。
		m.layout()
		return
	}
	switch {
	case cancelled:
		m.pushSystem("已取消压缩，历史没有变化。")
	case msg.err != nil:
		m.pushSystem("没有压缩：" + msg.err.Error())
	default:
		if a, ok := m.mgr.Get(m.agentID); ok {
			m.cells = nil
			m.liveIdx = -1
			m.thinkIdx = -1
			m.syncAgentState(a, false)
		}
		m.refreshContextStats()
		var b strings.Builder
		fmt.Fprintf(&b, "✓ 已压缩：%d 条 → 摘要 + 最近 %d 条原文（%s，窗口 %d%%）",
			msg.res.Before, msg.res.After-1, humanDuration(msg.took), m.ctxStats.Percent)
		if msg.res.Backup != "" {
			fmt.Fprintf(&b, "\n完整记录已备份：%s", filepath.Base(msg.res.Backup))
		}
		// 摘要已注入上下文供模型接续，不在对话流里全文灌屏（原来整份摘要刷一屏噪音）。
		if n := len([]rune(strings.TrimSpace(msg.res.Summary))); n > 0 {
			fmt.Fprintf(&b, "\n摘要 %d 字已注入上下文；写漏了直接告诉模型补上。", n)
		}
		m.pushSystem(b.String())
	}
	m.refreshContextStats()
	m.layout()
}
func (m *cliModel) startQoderLogin() (tea.Model, tea.Cmd) {
	if m.busy && m.sessionStillWorking() {
		m.pushSystem("这一轮还在运行，结束后再输入 /login。")
		m.layout()
		return m, nil
	}
	m.busy = true
	m.prepHint = "在浏览器确认 Qoder 授权"
	m.pushSystem("正在打开浏览器。确认之后登录会写回当前会话，不用再换模型名。")
	m.layout()
	ctx := m.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	return m, func() tea.Msg {
		cfg, err := llm.AuthorizeQoder(ctx, openExternal)
		return cliQoderLoginMsg{cfg: cfg, err: err}
	}
}

func (m *cliModel) saveQoderLogin(cfg llm.Config) string {
	cfg.Provider = "qoder"
	if cfg.BaseURL == "" {
		cfg.BaseURL = llm.DefaultQoderBaseURL
	}
	model := cfg.Model
	if m.mgr != nil && m.agentID != "" {
		if cur := m.mgr.LLMConfigFor(m.agentID); cur.Provider == "qoder" && cur.Model != "" {
			model = cur.Model
		}
	}
	if model == "" {
		model = llm.DefaultQoderModel
	}
	cfg.Model = model
	if cliSettings != nil {
		if saved, err := cliSettings.UpsertProvider(cfg); err == nil && m.mgr != nil {
			m.mgr.SetProviders(saved)
		}
	}
	if m.mgr != nil {
		if m.agentID != "" {
			_ = m.mgr.SetAgentLLM(m.agentID, cfg)
		}
		m.mgr.ApplyProviderCreds("qoder", cfg.APIKey, cfg.BaseURL)
	}
	return "Qoder 已重新授权，当前模型仍是 qoder/" + model + "。可以直接继续。"
}

func openExternal(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	_ = cmd.Start()
}

func (m *cliModel) startFeishu(arg string) (tea.Model, tea.Cmd) {
	cmd, _ := splitSlash(arg)
	if cmd == "" {
		cmd = "status"
	}
	switch cmd {
	case "inbox", "msgs", "消息":
		return m.openFeishu()
	case "status":
		m.pushSystem(feishuStatusText())
		m.layout()
		return m, nil
	case "logout":
		m.pushSystem(feishuLogout())
		m.layout()
		return m, nil
	case "login":
		if m.busy {
			m.pushSystem("这一轮还在运行，结束后再登录飞书。")
			m.layout()
			return m, nil
		}
		acc, ok := feishuAccountBook{cliSettings}.Account()
		if !ok {
			m.pushSystem("还没有飞书应用。先在桌面端填写 App ID 和 App Secret，或设置 FEISHU_APP_ID / FEISHU_APP_SECRET。")
			m.layout()
			return m, nil
		}
		d, err := feishu.StartDeviceAuth(m.ctx, acc.AppID, acc.Secret)
		if err != nil {
			m.pushSystem("飞书登录失败：" + err.Error())
			m.layout()
			return m, nil
		}
		_ = exec.Command("open", d.VerifyURL).Start()
		m.busy = true
		m.prepHint = "在浏览器确认飞书授权，验证码 " + d.UserCode + "（Esc 不可中断这一步）"
		m.pushSystem("打开授权页：" + d.VerifyURL + "\n验证码 " + d.UserCode)
		m.layout()
		book := feishuAccountBook{cliSettings}
		return m, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), d.Expires)
			defer cancel()
			access, refresh, exp, err := feishu.WaitDeviceAuth(ctx, acc.AppID, acc.Secret, d)
			if err != nil {
				return cliFeishuDoneMsg{err: err}
			}
			who, _ := feishu.WhoAmI(context.Background(), feishu.Cred{AppID: acc.AppID, Secret: acc.Secret, UserToken: access, UserRefresh: refresh, UserExpire: exp.Unix()})
			book.SaveTokens(acc.BotID, access, refresh, exp.Unix(), who.OpenID, who.Name)
			name := who.Name
			if name == "" {
				name = who.OpenID
			}
			return cliFeishuDoneMsg{text: "飞书个人身份已生效：" + name}
		}
	default:
		m.pushSystem(feishuUsage(cmd))
		m.layout()
		return m, nil
	}
}

// feishuUsage 是输错子命令时的提示。
//
// 不只说「不认识」，还要把可选值连解释一起摆出来：用户输错的场合，
// 十有八九是不知道到底有哪几个。
func feishuUsage(bad string) string {
	var b strings.Builder
	if bad != "" {
		fmt.Fprintf(&b, "没有 /feishu %s 这个子命令。\n\n", bad)
	}
	b.WriteString("用法：/feishu <子命令>\n")
	b.WriteString("  inbox    看飞书新消息（主会话不受影响，等同 ^F）\n")
	b.WriteString("  status   当前飞书身份、令牌什么时候过期（默认）\n")
	b.WriteString("  login    在浏览器登录个人身份\n")
	b.WriteString("  logout   退出个人身份，之后走应用身份")
	return b.String()
}

// feishuStatusText 是 /feishu status 在终端里的样子。
//
// 不复用工具返回值：那段文案是给模型读的，堆在终端里既没对齐也没重点。
// 终端这里只回答三个问题：我是谁、还能用多久、过期了该怎么办。
func feishuStatusText() string {
	acc, ok := feishuAccountBook{cliSettings}.Account()
	if !ok || acc.AppID == "" {
		return "还没有配置飞书应用。\n" +
			"  · 在桌面端设置里填 App ID / App Secret\n" +
			"  · 或设置环境变量 FEISHU_APP_ID / FEISHU_APP_SECRET\n" +
			"配好后 /feishu login 拿个人身份。"
	}

	var b strings.Builder
	b.WriteString("飞书接入\n")
	fmt.Fprintf(&b, "  应用     %s\n", acc.AppID)

	// 身份：有未过期的个人令牌就是 user，否则只能以机器人身份发消息。
	now := time.Now().Unix()
	userReady := acc.Access != "" && (acc.Expire <= 0 || acc.Expire > now)
	if userReady {
		// 名字存在凭据库里（/feishu login 时从 WhoAmI 拿的），配置里不一定有。
		// 拿不到就不把 open_id 拉到括号里：下一行已经列了，写两遍只是噪音。
		if who := userDisplayName(acc.AppID, acc.Name); who != "" {
			fmt.Fprintf(&b, "  身份     个人（%s）\n", who)
		} else {
			b.WriteString("  身份     个人\n")
		}
	} else {
		b.WriteString("  身份     机器人（应用身份）\n")
	}

	switch {
	case acc.Expire <= 0:
		b.WriteString("  令牌     无个人令牌\n")
	case acc.Expire <= now:
		fmt.Fprintf(&b, "  令牌     已过期（%s）\n", shortTime(acc.Expire))
	default:
		fmt.Fprintf(&b, "  令牌     %s 到期（还剩 %s）\n", shortTime(acc.Expire), humanLeft(acc.Expire-now))
	}

	if acc.OpenID != "" {
		fmt.Fprintf(&b, "  open_id  %s\n", acc.OpenID)
	}

	b.WriteString("\n")
	if userReady {
		b.WriteString("  看新消息    /feishu inbox（或 ^F）\n")
		b.WriteString("  换回机器人  /feishu logout\n")
	} else {
		b.WriteString("  现在只能以机器人身份说话，收不到发给你的私聊。\n")
		b.WriteString("  运行 /feishu login 用个人身份（会打开浏览器授权）。")
	}
	return strings.TrimRight(b.String(), "\n")
}

// userDisplayName 找出当前登录用户的显示名。
// 配置里没有时回退到凭据库：/feishu login 会把 WhoAmI 拿到的名字存进去。
func userDisplayName(appID, fromConfig string) string {
	if s := strings.TrimSpace(fromConfig); s != "" {
		return s
	}
	for _, acc := range feishu.ReadAllMCPAccounts(feishu.DefaultMCPStorePath()) {
		if acc.AppID == appID && strings.TrimSpace(acc.Name) != "" {
			return strings.TrimSpace(acc.Name)
		}
	}
	return ""
}

// shortTime 把 Unix 秒排成本地时间，不带上时区尾巴。
func shortTime(unix int64) string {
	return time.Unix(unix, 0).Format("2006-01-02 15:04")
}

// humanLeft 把剩余秒数说成人话。
func humanLeft(sec int64) string {
	switch {
	case sec <= 0:
		return "已过期"
	case sec < 60:
		return fmt.Sprintf("%d 秒", sec)
	case sec < 3600:
		return fmt.Sprintf("%d 分钟", sec/60)
	case sec < 86400:
		return fmt.Sprintf("%d 小时", sec/3600)
	default:
		return fmt.Sprintf("%d 天", sec/86400)
	}
}

func feishuLogout() string {
	acc, ok := feishuAccountBook{cliSettings}.Account()
	if !ok {
		return "当前没有飞书个人身份。"
	}
	feishuAccountBook{cliSettings}.SaveTokens(acc.BotID, "", "", 0, acc.OpenID, acc.Name)
	return "已清除个人令牌，之后飞书主动调用走应用身份。重新登录：/feishu login"
}

func (m *cliModel) cmdUndo(arg string) string {
	if m.mgr == nil || m.agentID == "" {
		return "还没有当前会话"
	}
	mode := strings.ToLower(strings.TrimSpace(arg))
	switch mode {
	case "", "both", "all", "都撤":
		mode = "both"
	case "chat", "talk", "对话", "只撤对话":
		mode = "chat"
	case "files", "file", "文件", "只撤文件":
		mode = "files"
	default:
		return "用法：/undo chat（只撤对话）、/undo files（只撤文件）或 /undo both（都撤）"
	}
	var parts []string
	if mode == "files" || mode == "both" {
		n, shell, err := m.mgr.UndoLastTurnFiles(m.agentID)
		if err != nil {
			return err.Error()
		}
		if n == 0 {
			parts = append(parts, "没有可撤回的文件改动")
		} else {
			parts = append(parts, fmt.Sprintf("已撤回 %d 个文件，内容已恢复到该轮写入前", n))
		}
		if shell {
			parts = append(parts, "命令改的文件不在检查点里，请用 Git 找回")
		}
	}
	if mode == "chat" || mode == "both" {
		removed, err := m.mgr.UndoLastTurn(m.agentID)
		if err != nil {
			if len(parts) == 0 {
				return err.Error()
			}
			parts = append(parts, err.Error())
		} else {
			parts = append(parts, fmt.Sprintf("已撤回上一轮对话（移除 %d 条记录）", removed))
		}
		if a, ok := m.mgr.Get(m.agentID); ok {
			m.cells = nil
			m.liveIdx = -1
			m.thinkIdx = -1
			m.syncAgentState(a, false)
		}
		m.refreshContextStats()
	}
	if len(parts) == 0 {
		return "没有可撤回的内容"
	}
	return "✓ " + strings.Join(parts, "。")
}

func (m *cliModel) cmdStatus() string {
	m.refreshContextStats()
	var b strings.Builder
	b.WriteString("工作区与运行状态\n")
	fmt.Fprintf(&b, "  目录    %s\n", m.cwd)
	if branch, dirty := gitQuickSummary(m.cwd); branch != "" {
		fmt.Fprintf(&b, "  Git     %s（%s）\n", branch, dirty)
	}
	// 附加工作区根原来只在 /session 里显示，合并后在这里给出来，一条都不少。
	if m.agentID != "" && m.mgr != nil {
		if a, ok := m.mgr.Get(m.agentID); ok {
			if extra := a.EffectiveExtraDirs(); len(extra) > 0 {
				fmt.Fprintf(&b, "  附加根  %s\n", strings.Join(extra, ", "))
			}
		}
	}
	fmt.Fprintf(&b, "  会话    %s\n", m.cmdSession())
	if line := worktreeStatusLine(m.mgr, m.agentID, m.cwd); line != "" {
		fmt.Fprintf(&b, "  工作树  %s\n", line)
	}
	fmt.Fprintf(&b, "  上下文  %d%% (%s / %s)\n",
		m.ctxStats.Percent,
		formatCompactTokens(m.ctxStats.EstimatedTok),
		formatCompactTokens(m.ctxStats.WindowLimitTok),
	)
	mcpDesc := "未连接"
	if m.mgr != nil && m.mgr.MCP() != nil {
		sts := m.mgr.MCP().Status()
		ready := 0
		for _, s := range sts {
			if s.State == "ready" {
				ready++
			}
		}
		mcpDesc = fmt.Sprintf("%d/%d 就绪（共 %d 个工具，/mcp 查看详情）", ready, len(sts), m.mgr.MCP().Tools())
	}
	fmt.Fprintf(&b, "  生态    Skills %d 项 · MCP %s", m.ctxStats.SkillCount, mcpDesc)
	return b.String()
}

func gitQuickSummary(cwd string) (branch string, dirtyDesc string) {
	if strings.TrimSpace(cwd) == "" {
		return "", ""
	}
	cctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	brOut, err := exec.CommandContext(cctx, "git", "-C", cwd, "rev-parse", "--abbrev-ref", "HEAD").Output()
	if err != nil {
		return "", ""
	}
	branch = strings.TrimSpace(string(brOut))
	stOut, _ := exec.CommandContext(cctx, "git", "-C", cwd, "status", "--porcelain").Output()
	lines := strings.Split(strings.TrimSpace(string(stOut)), "\n")
	if len(lines) == 1 && lines[0] == "" {
		return branch, "工作树干净"
	}
	return branch, fmt.Sprintf("%d 个变更文件", len(lines))
}

func (m *cliModel) cmdDiff(arg string) string {
	if m.mgr == nil || m.agentID == "" {
		return "还没有当前会话"
	}
	ch, err := m.mgr.SessionWorkspaceChanges(m.agentID)
	if err != nil {
		return err.Error()
	}
	_ = arg
	return agent.FormatWorkspaceChanges(ch)
}

func (m *cliModel) cmdReview(arg string) string {
	target := strings.TrimSpace(arg)
	if target == "" {
		return "请对当前工作区的未提交改动（先用 bash 运行 `git status --short` 和 `git diff` 获取真实改动）执行严格的代码审查：重点检查正确性缺陷、边界条件、并发/资源泄漏、安全隐患以及是否符合项目规范（AGENTS.md），按严重级别给出具体文件行号与修改建议。"
	}
	return fmt.Sprintf("请针对 `%s` 的代码改动执行严格的代码审查（先用 git diff 获取真实变更），按严重级别列出潜在 Bug、回归风险与改进建议。", target)
}

func (m *cliModel) cmdInitRepo() string {
	return "请扫描当前仓库的目录结构、构建配置（如 go.mod / package.json / Makefile）与核心模块分层，在项目根目录生成或更新一份精炼实用的 `AGENTS.md`，包含：常用构建测试命令、目录职责边界、核心代码规范与注意事项。"
}

func (m *cliModel) cmdExport(arg string) string {
	target := strings.TrimSpace(arg)
	if target == "" {
		name := "session"
		if m.agentID != "" {
			name = m.agentID
		}
		baseDir := m.cwd
		if baseDir == "" {
			baseDir = "."
		}
		target = filepath.Join(baseDir, name+".md")
	} else if ep, err := expandUserPath(target); err == nil {
		target = ep
	}
	content := m.plainTranscript()
	if strings.TrimSpace(content) == "" {
		return "当前没有可导出的对话内容"
	}
	if err := os.WriteFile(target, []byte(content), 0o644); err != nil {
		return "导出失败：" + err.Error()
	}
	return fmt.Sprintf("✓ 已导出会话记录至 %s（%d 字节）", target, len(content))
}

func (m *cliModel) cmdSkills(arg string) (string, string) {
	if m.mgr == nil {
		return "没有会话内核", ""
	}
	trimmed := strings.TrimSpace(arg)
	if trimmed == "reload" {
		m.reloadSkillsAndPlugins()
		list := m.mgr.ListSkillsFor(m.cwd)
		return fmt.Sprintf("✓ 已重新扫描技能目录，当前共发现 %d 项可用技能。", len(list)), ""
	}
	if trimmed != "" {
		skName, _ := splitSlash(trimmed)
		return fmt.Sprintf("未找到技能 %q（输入 /skills 查看全部已发现技能）", skName), ""
	}

	list := m.mgr.ListSkillsFor(m.cwd)
	if len(list) == 0 {
		return skillDiscoveryHelp(m.externalSkillsOn()), ""
	}
	var ws, app, foreign []skill.Skill
	for _, sk := range list {
		switch sk.Scope {
		case skill.ScopeWorkspace:
			ws = append(ws, sk)
		case skill.ScopeForeign:
			foreign = append(foreign, sk)
		default:
			app = append(app, sk)
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "已发现技能（共 %d 项 · `/skills <技能名>` 查看正文，`/<技能名> [任务说明]` 激活）\n", len(list))
	renderGroup := func(title string, items []skill.Skill, limit int) {
		if len(items) == 0 {
			return
		}
		fmt.Fprintf(&b, "\n  %s (%d):\n", title, len(items))
		for i, sk := range items {
			if limit > 0 && i >= limit {
				fmt.Fprintf(&b, "    … 其余 %d 项可通过 `/<技能名>` 自动补全查看\n", len(items)-i)
				break
			}
			desc := sk.Description
			if desc == "" {
				desc = "（无描述）"
			}
			src := skill.SourceLabel(sk.Scope)
			fmt.Fprintf(&b, "    /%-22s [%s] %s\n", sk.Name, src, clitui.FitWidth(desc, max(20, m.width-42)))
		}
	}
	renderGroup("工作区技能", ws, 20)
	renderGroup("本应用技能", app, 24)
	renderGroup("已选入的外部技能", foreign, 24)
	fmt.Fprintf(&b, "\n%s", skillSourceFootnote(m.externalSkillsOn()))
	return strings.TrimRight(b.String(), "\n"), ""
}

const skillBodyPreviewLines = 12

func buildSkillActivationPrompt(sk skill.Skill, userExtra string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "按以下技能说明《%s》执行任务：\n\n<skill name=%q>\n%s\n</skill>\n", sk.Name, sk.Name, strings.TrimSpace(sk.Body))
	if strings.TrimSpace(userExtra) != "" {
		fmt.Fprintf(&b, "\n当前任务与补充上下文：\n%s", strings.TrimSpace(userExtra))
	} else {
		b.WriteString("\n请结合当前会话上下文与工作区状态开始执行该技能流程。")
	}
	return b.String()
}

func skillActivationPayload(sk skill.Skill, userExtra string) (display, prompt string) {
	prompt = buildSkillActivationPrompt(sk, userExtra)
	return formatSkillUserDisplay(sk, userExtra, false), prompt
}

func formatSkillUserDisplay(sk skill.Skill, userExtra string, expand bool) string {
	var b strings.Builder
	name := strings.TrimSpace(sk.Name)
	fmt.Fprintf(&b, "使用技能 %s", name)
	if src := skill.SourceLabel(sk.Scope); src != "" && sk.Scope != "" {
		fmt.Fprintf(&b, " · %s", src)
	}
	if d := strings.TrimSpace(firstLine(sk.Description)); d != "" {
		fmt.Fprintf(&b, " · %s", d)
	}
	extra := strings.TrimSpace(userExtra)
	if extra != "" {
		fmt.Fprintf(&b, "\n%s", extra)
	}
	body := strings.TrimSpace(sk.Body)
	if body == "" {
		return b.String()
	}
	lines := strings.Split(body, "\n")
	if !expand && len(lines) > skillBodyPreviewLines {
		fmt.Fprintf(&b, "\n\n技能说明（共 %d 行，已展开前 %d 行；输入 /skills %s 查看全文）：\n%s\n…",
			len(lines), skillBodyPreviewLines, name, strings.Join(lines[:skillBodyPreviewLines], "\n"))
		return b.String()
	}
	fmt.Fprintf(&b, "\n\n技能说明：\n%s", body)
	return b.String()
}

func formatSkillView(sk skill.Skill) string {
	var b strings.Builder
	fmt.Fprintf(&b, "技能 %s · %s\n", strings.TrimSpace(sk.Name), skill.SourceLabel(sk.Scope))
	if d := strings.TrimSpace(sk.Description); d != "" {
		fmt.Fprintf(&b, "%s\n", d)
	}
	if path := strings.TrimSpace(sk.Path); path != "" {
		fmt.Fprintf(&b, "文件：%s\n", path)
	}
	body := strings.TrimSpace(sk.Body)
	if body == "" {
		b.WriteString("\n（没有正文）")
		return b.String()
	}
	fmt.Fprintf(&b, "\n%s", body)
	return strings.TrimRight(b.String(), "\n")
}

func compactSkillUserText(raw string) (string, bool) {
	if !strings.Contains(raw, "<skill name=") {
		return "", false
	}
	sk := skill.Skill{}
	const prefix = `<skill name="`
	if i := strings.Index(raw, prefix); i >= 0 {
		rest := raw[i+len(prefix):]
		if j := strings.Index(rest, `"`); j >= 0 {
			sk.Name = rest[:j]
			rest = rest[j+1:]
			if k := strings.Index(rest, ">"); k >= 0 {
				rest = rest[k+1:]
			}
			if end := strings.Index(rest, "</skill>"); end >= 0 {
				sk.Body = strings.TrimSpace(rest[:end])
			}
		}
	}
	if strings.TrimSpace(sk.Name) == "" {
		if i := strings.Index(raw, "《"); i >= 0 {
			if j := strings.Index(raw[i+len("《"):], "》"); j >= 0 {
				sk.Name = raw[i+len("《") : i+len("《")+j]
			}
		}
	}
	if strings.TrimSpace(sk.Name) == "" {
		sk.Name = "技能"
	}
	extra := ""
	if i := strings.Index(raw, "当前任务与补充上下文："); i >= 0 {
		extra = strings.TrimSpace(raw[i+len("当前任务与补充上下文："):])
	}
	return formatSkillUserDisplay(sk, extra, false), true
}

func skillDiscoveryHelp(externalOn bool) string {
	var b strings.Builder
	b.WriteString("未发现已安装技能。\n默认扫描目录（工作区 + 本应用）：\n")
	b.WriteString("  工作区: .mad/skills/*/SKILL.md · .cursor/skills/*/SKILL.md · .claude/skills/*/SKILL.md · .agents/skills/*/SKILL.md\n")
	b.WriteString("  本应用: 应用数据目录/skills · ~/.multi-agent-desktop/skills\n")
	b.WriteString(skillSourceFootnote(externalOn))
	return b.String()
}

func skillSourceFootnote(externalOn bool) string {
	if externalOn {
		return "来源含已选入的外部全局目录（~/.cursor/skills、~/.claude/skills、~/.agents/skills）。设 MAD_DISABLE_EXTERNAL_SKILLS=1 可关闭。"
	}
	return "其他工具的全局目录（~/.cursor/skills、~/.claude/skills、~/.agents/skills）默认不扫描。若要纳入，在配置里打开 importExternalSkills，或设置 MAD_ENABLE_EXTERNAL_SKILLS=1。"
}

func mcpDiscoveryHelp(externalOn bool) string {
	var b strings.Builder
	b.WriteString("当前未连接任何 MCP Server。\n默认读取：工作区 .mcp.json（及 .cursor/mcp.json）、本应用配置、~/.multi-agent-desktop/mcp.json（及 ~/.multi-agent-desktop/bin/*-mcp）。\n")
	if externalOn {
		b.WriteString("已选入其他工具的全局配置（~/.cursor/mcp.json、~/.claude.json、~/bin/*-mcp）。设 MAD_DISABLE_EXTERNAL_MCP=1 可关闭。")
	} else {
		b.WriteString("其他工具的全局配置（~/.cursor/mcp.json、~/.claude.json、~/bin/*-mcp）默认不导入。若要纳入，在配置里打开 importExternalMCP，或设置 MAD_ENABLE_EXTERNAL_MCP=1。")
	}
	return b.String()
}

func (m *cliModel) externalSkillsOn() bool {
	if m == nil || m.mgr == nil {
		return false
	}
	return m.mgr.ExternalSkills()
}

func (m *cliModel) externalMCPOn() bool {
	if m == nil || m.mgr == nil {
		return false
	}
	return m.mgr.ExternalMCP()
}

func visibleUserTranscript(raw string) string {
	if label, ok := compactSkillUserText(raw); ok {
		return label
	}
	return raw
}

func (m *cliModel) tryInvokeSkillSlash(slashName, arg string) (skill.Skill, string, bool) {
	if m.mgr == nil {
		return skill.Skill{}, "", false
	}
	name := strings.TrimPrefix(strings.TrimSpace(slashName), "/")
	if name == "" {
		return skill.Skill{}, "", false
	}
	sk, ok := m.mgr.ReadSkillFor(m.cwd, name)
	if !ok {
		return skill.Skill{}, "", false
	}
	return sk, arg, true
}

func (m *cliModel) submitSkill(sk skill.Skill, extra string) (tea.Model, tea.Cmd) {
	display, prompt := skillActivationPayload(sk, extra)
	m.layout()
	return m.submitPrompt(display, prompt)
}

func (m *cliModel) cmdMCP() string {
	if m.mgr == nil || m.mgr.MCP() == nil {
		return "MCP 管理器未初始化"
	}
	sts := m.mgr.MCP().Status()
	bySrv := m.mgr.MCP().ToolsByServer()
	if len(sts) == 0 {
		return mcpDiscoveryHelp(m.externalMCPOn())
	}
	sort.Slice(sts, func(i, j int) bool { return sts[i].Name < sts[j].Name })
	var b strings.Builder
	fmt.Fprintf(&b, "MCP 服务状态（共 %d 个服务 · %d 个工具）\n", len(sts), m.mgr.MCP().Tools())
	for _, s := range sts {
		icon := "…"
		switch s.State {
		case "ready":
			icon = "✓"
		case "failed":
			icon = "✗"
		}
		fmt.Fprintf(&b, "  %s %-14s [%-8s] %2d 个工具  (%s)\n", icon, s.Name, s.State, s.Tools, filepath.Base(s.Command))
		if s.Error != "" {
			fmt.Fprintf(&b, "      错误: %s\n", firstLine(s.Error))
		} else if tools := bySrv[s.Name]; len(tools) > 0 {
			joined := strings.Join(tools, ", ")
			fmt.Fprintf(&b, "      工具: %s\n", clitui.FitWidth(joined, max(30, m.width-14)))
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func (m *cliModel) cmdDoctor() string {
	var b strings.Builder
	b.WriteString("环境诊断（Doctor）\n")

	// 1. 模型健康度
	if m.mgr != nil && m.agentID != "" {
		cfg := llm.ApplyDefaults(m.mgr.LLMConfigFor(m.agentID))
		if cfg.Provider == "" || cfg.Provider == "mock" {
			b.WriteString("  ! 模型      尚未配置真实大模型（按 Ctrl+K 选择）\n")
		} else {
			fmt.Fprintf(&b, "  ✓ 模型      %s/%s\n", cfg.Provider, cfg.Model)
		}
	}

	// 2. 工作区与规则文档
	if validDir(m.cwd) {
		guideFile, _ := agent.LoadWorkspaceGuide(m.cwd)
		if guideFile != "" {
			fmt.Fprintf(&b, "  ✓ 工作区    %s（已识别 %s）\n", m.cwd, guideFile)
		} else {
			fmt.Fprintf(&b, "  ✓ 工作区    %s（无 AGENTS.md，可用 /init 生成）\n", m.cwd)
		}
	} else {
		fmt.Fprintf(&b, "  ✗ 工作区    目录不可用 (%s)\n", m.cwd)
	}

	// 3. 基础 CLI 工具链
	for _, bin := range []struct{ name, desc string }{
		{"git", "版本控制与 worktree 隔离"},
		{"rg", "Ripgrep 极速代码检索"},
	} {
		if p, err := exec.LookPath(bin.name); err == nil {
			fmt.Fprintf(&b, "  ✓ %-9s %s (%s)\n", bin.name, p, bin.desc)
		} else {
			fmt.Fprintf(&b, "  ! %-9s 未安装（%s 将退回内置 Go 实现）\n", bin.name, bin.desc)
		}
	}

	// 4. MCP & Skills & Plugins
	m.refreshContextStats()
	mcpReady, mcpFail := 0, 0
	if m.mgr != nil && m.mgr.MCP() != nil {
		for _, s := range m.mgr.MCP().Status() {
			if s.State == "ready" {
				mcpReady++
			} else if s.State == "failed" {
				mcpFail++
			}
		}
	}
	mcpIcon := "✓"
	if mcpFail > 0 {
		mcpIcon = "!"
	}
	fmt.Fprintf(&b, "  %s MCP       %d 就绪 · %d 失败 · 共 %d 个工具（/mcp 查看）\n", mcpIcon, mcpReady, mcpFail, m.ctxStats.MCPToolCount)
	fmt.Fprintf(&b, "  ✓ Skills    已索引 %d 项开放技能（/skills 查看）", m.ctxStats.SkillCount)
	return b.String()
}

func isSafeSlashSkillName(name string) bool {
	if name == "" || len(name) > 48 {
		return false
	}
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r >= 0x4e00 && r <= 0x9fff {
			continue
		}
		return false
	}
	return true
}

// cmdTasks 列主对话与所有子会话的实时状态。
//
// /agents（切会话）只回答「有哪些会话」，/status 回答「当前这个会话怎么样」，
// 但长任务里真正要问的是「现在到底哪几个在跑、跑到哪一步、卡了多久」。
// 这三件事原来得在标签栏、状态行、检查器之间来回看。
func (m *cliModel) cmdTasks() string {
	if m.mgr == nil {
		return "没有会话内核"
	}
	root := m.conversationRootID()
	if root == "" {
		root = m.agentID
	}
	var b strings.Builder
	b.WriteString("运行中的任务\n")

	rows := 0
	add := func(a *agent.Agent, label string) {
		sn := a.Snapshot()
		if sn.Status == agent.StatusIdle {
			return
		}
		rows++
		mark := "·"
		switch sn.Status {
		case agent.StatusRunning:
			mark = "▶"
		case agent.StatusQueued:
			mark = "⏳"
		case agent.StatusBlocked:
			mark = "⏸"
		case agent.StatusError:
			mark = "✗"
		}
		line := fmt.Sprintf("  %s %-16s %s", mark, label, statusText(sn.Status))
		if d := taskElapsed(sn); d != "" {
			line += "  " + d
		}
		if sn.QueueLen > 0 {
			line += fmt.Sprintf("  排队 %d", sn.QueueLen)
		}
		if sn.Status == agent.StatusBlocked && strings.TrimSpace(sn.BlockedReason) != "" {
			line += "  " + sn.BlockedReason
		}
		b.WriteString(line + "\n")

		// 正在跑的子会话多给一行「在干什么」。主对话自己的当前工具
		// 已经在状态行里，但切走之后看不到，这里统一给出。
		if sn.ID == m.agentID {
			if act := m.currentToolLabel(); act != "" {
				b.WriteString("      当前 " + act + "\n")
			}
		}
	}

	if a, ok := m.mgr.Get(root); ok {
		add(a, "主对话 "+a.Snapshot().Name)
	}
	for _, c := range childrenOf(m.mgr, root) {
		add(c, "子会话 "+c.Snapshot().Name)
	}

	if rows == 0 {
		b.WriteString("  没有在跑的任务。\n")
		// 空闲时也把最近一轮的结果说清楚，否则用户不知道上一步到哪了。
		if m.toolCallCount() > 0 {
			fmt.Fprintf(&b, "  本次共 %d 次工具调用\n", m.toolCallCount())
		}
		return strings.TrimRight(b.String(), "\n")
	}
	if m.toolCallCount() > 0 {
		fmt.Fprintf(&b, "\n  本次共 %d 次工具调用\n", m.toolCallCount())
	}
	return strings.TrimRight(b.String(), "\n")
}

// statusText 把会话状态翻成中文。与界面提示保持同一套说法。
func statusText(st agent.Status) string {
	switch st {
	case agent.StatusRunning:
		return "运行中"
	case agent.StatusQueued:
		return "排队中"
	case agent.StatusBlocked:
		return "等你处理"
	case agent.StatusError:
		return "出错"
	default:
		return "空闲"
	}
}

// taskElapsed 回本轮已经跑了多久。没在跑时为空。
func taskElapsed(sn *agent.Agent) string {
	if sn.Status != agent.StatusRunning && sn.Status != agent.StatusBlocked {
		return ""
	}
	if sn.StartedAt <= 0 {
		return ""
	}
	d := time.Since(time.Unix(sn.StartedAt, 0))
	if d < 0 {
		return ""
	}
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
}

// currentToolLabel 是当前正在跑的工具描述。空表示没有活跃工具。
func (m *cliModel) currentToolLabel() string {
	for i := len(m.cells) - 1; i >= 0; i-- {
		c := m.cells[i]
		if c.kind == cellTool && !c.done {
			label := strings.TrimSpace(c.title)
			if label == "" {
				label = c.role
			}
			return label
		}
	}
	return ""
}

// toolCallCount 是本次进程内跑过的工具次数。
func (m *cliModel) toolCallCount() int {
	n := 0
	for _, c := range m.cells {
		if c.kind == cellTool {
			n++
		}
	}
	return n
}
