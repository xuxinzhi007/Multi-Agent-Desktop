package main

// cli_tui_session.go 处理 /new、/resume、/model 以及对应选择器。

import (
	"context"
	"fmt"
	"strings"
	"time"

	"multi-agent-desktop/internal/agent"
	"multi-agent-desktop/internal/approval"
	"multi-agent-desktop/internal/clitui"
	"multi-agent-desktop/internal/llm"
)

func (m *cliModel) cmdNew(name string) string {
	if m.mgr == nil {
		return "没有会话内核"
	}
	a := m.mgr.CreateInheriting("", name, "")
	if m.cwd != "" {
		if err := m.mgr.SetAgentWorkDir(a.ID, m.cwd); err != nil {
			return "会话建了，但目录没设上：" + err.Error()
		}
	}
	m.agentID = a.ID
	if err := applyCLIModel(m.mgr, a.ID, m.wantModel); err != nil {
		return "会话建了，但模型没设上：" + err.Error()
	}
	// 视图必须真的切到新会话：清掉旧转录、同步状态、重排。
	// 旧版只改了 m.agentID，界面还停在旧会话，用户以为新会话“丢了”。
	m.switchToAgent(a)
	return "新建会话 " + a.Snapshot().Name + "（" + shortPath(m.cwd) + "）  " + a.ID
}

func (m *cliModel) cmdResume(arg string) string {
	if m.mgr == nil {
		return "没有会话内核"
	}
	m.syncRemoteCatalog()
	list := m.sessionsForSwitch()
	if arg == "" {
		if len(list) == 0 {
			return "还没有会话。用 /new 新建，或先发一条任务。"
		}
		var b strings.Builder
		b.WriteString("会话\n")
		for _, a := range list {
			sn := a.Snapshot()
			mark := " "
			if sn.ID == m.agentID {
				mark = "*"
			}
			name := sn.Name
			if sn.ParentID != "" {
				name = childTabPrefix + name
			}
			dir := shortPath(a.EffectiveWorkDir(m.mgr))
			fmt.Fprintf(&b, "%s %-16s %-20s %-8s %s\n", mark, name, sn.ID, sn.Status, dir)
		}
		return strings.TrimRight(b.String(), "\n")
	}
	arg = strings.TrimSpace(arg)
	if a, ok := m.mgr.Get(arg); ok {
		return m.switchToAgent(a)
	}
	if a, err := m.mgr.FindByName(strings.TrimPrefix(arg, childTabPrefix)); err == nil {
		return m.switchToAgent(a)
	}
	return "没有这个会话：" + arg
}

func (m *cliModel) cmdSession() string {
	if m.mgr == nil || m.agentID == "" {
		return "还没有当前会话"
	}
	a, ok := m.mgr.Get(m.agentID)
	if !ok {
		return "会话不在了"
	}
	sn := a.Snapshot()
	cfg := m.mgr.LLMConfigFor(sn.ID)
	model := cfg.Provider
	if cfg.Model != "" {
		model += "/" + cfg.Model
	}
	mode := "none"
	if m.mgr.Approvals() != nil {
		mode = string(m.mgr.Approvals().ModeOf(sn.ID))
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s  (%s)\n主目录  %s\n", sn.Name, sn.ID, shortPath(a.EffectiveWorkDir(m.mgr)))
	if extra := a.EffectiveExtraDirs(); len(extra) > 0 {
		fmt.Fprintf(&b, "附加根  %s\n", strings.Join(extra, ", "))
	}
	if sn.Worktree != "" {
		fmt.Fprintf(&b, "工作树  已隔离  %s（%s）；/worktree merge 合回，/worktree discard 丢弃\n", sn.WorktreeBranch, shortPath(sn.Worktree))
	} else if n := len(isolatedChildren(m.mgr, sn.ID)); n > 0 {
		fmt.Fprintf(&b, "工作树  本会话未隔离；有 %d 个已隔离的子会话，见 /worktree\n", n)
	} else {
		b.WriteString("工作树  未隔离，与仓库共用检出\n")
	}
	fmt.Fprintf(&b, "模型    %s\n审批    %s\n状态    %s", model, mode, sn.Status)
	return b.String()
}

func (m *cliModel) cmdName(arg string) string {
	if m.mgr == nil || m.agentID == "" {
		return "还没有当前会话"
	}
	if strings.TrimSpace(arg) == "" {
		return "用法：/name 名字"
	}
	if err := m.mgr.SetProfile(m.agentID, arg, ""); err != nil {
		return err.Error()
	}
	return "已改名 " + arg
}

func (m *cliModel) cmdModel(arg string) string {
	if m.mgr == nil {
		return "没有会话内核"
	}
	list := m.mgr.Providers()
	if strings.TrimSpace(arg) == "" {
		if len(list) == 0 {
			return "还没有已保存的模型"
		}
		var b strings.Builder
		b.WriteString("模型\n")
		for i, c := range list {
			fmt.Fprintf(&b, "  %d  %-14s %s\n", i+1, c.Provider, c.Model)
		}
		return strings.TrimRight(b.String(), "\n")
	}
	if m.agentID == "" {
		cfg, err := lookupCLIModel(m.mgr, arg)
		if err != nil {
			return err.Error()
		}
		m.wantModel = strings.TrimSpace(arg)
		m.invalidateBannerCache()
		return "已记下 " + cfg.Provider + "/" + cfg.Model + "，发出第一条任务时使用"
	}
	if err := applyCLIModel(m.mgr, m.agentID, arg); err != nil {
		return err.Error()
	}
	cfg := m.mgr.LLMConfigFor(m.agentID)
	m.wantModel = strings.TrimSpace(arg)
	m.invalidateBannerCache()
	return "已切换 " + cfg.Provider + "/" + cfg.Model
}

func (m *cliModel) cmdStop() string {
	if m.agentID == "" || (m.mgr == nil && m.remote == nil) {
		return "还没有当前会话"
	}
	if m.compactCancel != nil {
		// 正在跑的是 /compact，不是一轮对话。收尾在 onCompactDone 里做。
		m.compactAborted = true
		m.compactCancel()
		return "正在取消压缩，历史不会变。"
	}
	if !m.stopCurrent() {
		return "没有正在跑的这一轮"
	}
	m.busy = false
	m.finishLiveCells()
	return "已停止"
}

func (m *cliModel) currentAgentName() string {
	if m.mgr != nil && m.agentID != "" {
		if a, ok := m.mgr.Get(m.agentID); ok {
			if name := a.Snapshot().Name; name != "" {
				return name
			}
		}
	}
	return "Assistant"
}

var slashPickerKinds = map[string]string{
	"/model":  "model",
	"/resume": "resume",
	"/undo":   "undo",
}

func (m *cliModel) tryOpenSlashPicker(slashName string) bool {
	kind, ok := slashPickerKinds[strings.TrimSpace(slashName)]
	if !ok {
		return false
	}
	switch kind {
	case "model":
		return m.openModelPicker()
	case "resume":
		return m.openResumePicker()
	case "mode":
		return m.openModePicker()
	case "undo":
		return m.openUndoPicker()
	}
	return false
}

func (m *cliModel) openModelPicker() bool {
	if m.mgr == nil {
		return false
	}
	list := m.mgr.Providers()
	if len(list) == 0 {
		return false
	}
	cur := llm.Config{}
	if view := m.sessionView(); view.HasModel {
		cur = llm.ApplyDefaults(view.Model)
	}

	var currentItems, readyItems []clitui.PickerItem
	seen := make(map[string]bool)

	for _, p := range list {
		eff := llm.ApplyDefaults(p)

		models := candidateModelsForProvider(p)
		if len(models) == 0 && eff.Model != "" {
			models = []string{eff.Model}
		}
		for _, mod := range models {
			key := eff.Provider + "/" + mod
			if seen[key] {
				continue
			}
			seen[key] = true

			cfg := eff
			cfg.Model = mod
			isCurrent := cur.Provider == cfg.Provider && cur.Model == mod

			badge := "✓ 可用"
			hint := cfg.Provider
			if isCurrent {
				badge = "● 当前"
			}

			it := clitui.PickerItem{
				ID:      key,
				Label:   cfg.Provider + " / " + shortModel(mod),
				Badge:   badge,
				Hint:    hint,
				Current: isCurrent,
				Data:    cfg,
			}
			if isCurrent {
				currentItems = append(currentItems, it)
			} else {
				readyItems = append(readyItems, it)
			}
		}
	}

	items := append(currentItems, readyItems...)
	if len(items) == 0 {
		return false
	}
	m.suggest = m.suggest.Close()
	m.picker = m.picker.Open("model", "切换模型", items)
	return true
}

func candidateModelsForProvider(p llm.Config) []string {
	eff := llm.ApplyDefaults(p)
	var out []string
	seen := make(map[string]bool)
	add := func(names ...string) {
		for _, n := range names {
			n = strings.TrimSpace(n)
			if n != "" && !seen[n] {
				seen[n] = true
				out = append(out, n)
			}
		}
	}
	if p.Model != "" {
		add(p.Model)
	}
	switch eff.Provider {
	case "qoder":
		add(llm.QoderModelNames()...)
	case "deepseek":
		add("deepseek-chat", "deepseek-reasoner")
	case "openai":
		add("gpt-4o", "gpt-4.1", "gpt-4.1-mini", "o3-mini")
	case "claude":
		add("claude-sonnet-4-5", "claude-opus-4-1", "claude-3-5-haiku-latest")
	case llm.DoubaoCLIProvider:
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		if metas, err := llm.ListDoubaoCLIModels(ctx); err == nil {
			for _, mt := range metas {
				add(mt.Name)
			}
		}
		cancel()
		add(llm.DefaultDoubaoCLIModel)
	}
	if eff.Model != "" {
		add(eff.Model)
	}
	return out
}

func (m *cliModel) openModePicker() bool {
	if m.mgr == nil || m.mgr.Approvals() == nil {
		return false
	}
	cur := m.currentPermissionMode()
	modes := []struct {
		mode approval.Mode
		hint string
	}{
		{approval.ModeAsk, "修改文件或执行命令前弹窗询问"},
		{approval.ModeAuto, "工作区内改文件直接执行，命令仍要询问"},
		{approval.ModeFull, "写文件和命令都直接执行，不再询问"},
		{approval.ModeReadOnly, "纯只读分析，禁止任何文件修改或命令执行"},
	}
	items := make([]clitui.PickerItem, 0, len(modes))
	for _, it := range modes {
		badge := ""
		if it.mode == cur {
			badge = "● 当前"
		}
		items = append(items, clitui.PickerItem{
			ID:      string(it.mode),
			Label:   string(it.mode),
			Badge:   badge,
			Current: it.mode == cur,
			Hint:    it.hint,
		})
	}
	m.suggest = m.suggest.Close()
	m.picker = m.picker.Open("mode", "切换写操作审批模式", items)
	return true
}

func (m *cliModel) openResumePicker() bool {
	if m.mgr == nil {
		return false
	}
	m.syncRemoteCatalog()
	list := m.sessionsForSwitch()
	if len(list) == 0 {
		return false
	}
	var items []clitui.PickerItem
	for _, a := range list {
		// 当前会话不进切换名单：选了也是原地不动，只会把数字键的第一格
		// 占掉，按「1」想切到另一个会话时反而没反应。
		if a.Snapshot().ID == m.agentID {
			continue
		}
		state := ""
		if sessionBusy(a.Snapshot().Status) {
			state = "正在跑"
		}
		items = append(items, m.sessionPickerItem(a, state))
	}
	if len(items) == 0 {
		return false
	}
	m.suggest = m.suggest.Close()
	m.picker = m.picker.Open("resume", "切换会话", items)
	return true
}

func sessionBusy(st agent.Status) bool {
	switch st {
	case agent.StatusRunning, agent.StatusQueued, agent.StatusBlocked:
		return true
	}
	return false
}

func (m *cliModel) sessionPickerItem(a *agent.Agent, state string) clitui.PickerItem {
	sn := a.Snapshot()
	badge := state
	if sn.ID == m.agentID {
		if badge != "" {
			badge = "● " + badge
		} else {
			badge = "● 当前"
		}
	}
	dir := shortPath(a.EffectiveWorkDir(m.mgr))
	hint := fmt.Sprintf("%s · %d 条消息", dir, len(sn.Messages))
	if state != "" {
		hint = state + " · " + dir
	}
	return clitui.PickerItem{
		ID:      sn.ID,
		Label:   sn.Name,
		Badge:   badge,
		Current: sn.ID == m.agentID,
		Hint:    hint,
	}
}

func (m *cliModel) onPickerChosen(kind string, item clitui.PickerItem) {
	switch kind {
	case "model":
		cfg, ok := item.Data.(llm.Config)
		if !ok || m.mgr == nil {
			return
		}
		label := cfg.Provider
		if cfg.Model != "" {
			label += "/" + cfg.Model
		}
		m.wantModel = label
		if m.agentID == "" {
			rememberUserModel(m.mgr, cfg)
			m.lastErr = ""
			m.invalidateBannerCache()
			m.pushSystem("已记下 " + label + "，发出第一条任务时使用")
			return
		}
		if err := m.mgr.SetAgentLLM(m.agentID, cfg); err != nil {
			m.pushError(err.Error())
			return
		}
		rememberUserModel(m.mgr, m.mgr.LLMConfigFor(m.agentID))
		m.lastErr = ""
		m.invalidateBannerCache()
		m.pushSystem("已切换模型 → " + label)

	case "mode":
		m.invalidateBannerCache()
		m.pushSystem(m.cmdMode(item.ID))

	case "resume":
		if m.mgr != nil {
			if a, ok := m.mgr.Get(item.ID); ok {
				m.pushSystem(m.switchToAgent(a))
				break
			}
		}
		m.pushSystem(m.cmdResume(item.ID))
	case "agents":
		if m.mgr != nil {
			if a, ok := m.mgr.Get(item.ID); ok {
				m.pushSystem(m.switchToAgent(a))
			}
		}
	case "undo":
		m.pushSystem(m.cmdUndo(item.ID))
	}
}

func (m *cliModel) openUndoPicker() bool {
	items := []clitui.PickerItem{
		{ID: "chat", Label: "只撤对话", Hint: "文件改动保留"},
		{ID: "files", Label: "只撤文件", Hint: "对话记录保留，文件回到本轮写入前"},
		{ID: "both", Label: "都撤", Hint: "撤回上一轮对话和文件工具改动"},
	}
	m.suggest = m.suggest.Close()
	m.picker = m.picker.Open("undo", "撤回上一轮", items)
	return true
}

func (m *cliModel) switchToAgent(target *agent.Agent) string {
	if target == nil {
		return "没有这个会话"
	}
	sn := target.Snapshot()
	m.pullRemoteTranscript(sn.ID)
	note := ""
	orig := target.EffectiveWorkDir(m.mgr)
	busy := sessionBusy(sn.Status)
	if busy {
		if orig != "" && validDir(orig) {
			m.cwd = orig
			if m.mgr != nil {
				m.mgr.SetWorkDir(orig)
			}
		}
		note = "。这一轮还在跑，直接输入会并进当前这一轮"
	} else if orig != "" && !validDir(orig) {
		note = fmt.Sprintf("（原目录 %s 已不存在，回退到 %s）", orig, shortPath(m.cwd))
		if m.cwd != "" {
			_ = m.mgr.SetAgentWorkDir(sn.ID, m.cwd)
		}
	} else if orig != "" && validDir(orig) {
		m.cwd = orig
		if m.mgr != nil {
			m.mgr.SetWorkDir(orig)
		}
	}
	if m.agentID != "" && m.agentID != sn.ID {
		m.rememberPaint(m.agentID)
	}
	m.agentID = sn.ID
	if m.recallPaint(sn.ID) {
		m.approvals = m.approvals.Clear()
		ensureAgentModelReady(m.mgr, target)
		m.loadPendingApprovals()
		m.invalidateBannerCache()
		m.layout()
		return "切到 " + sn.Name + "  " + sn.ID + "（" + shortPath(m.cwd) + "）" + note
	}
	m.cells = nil
	m.tools = nil
	m.liveIdx = -1
	m.thinkIdx = -1
	m.lastAssistantIdx = -1
	m.liveWorkAt = -1
	m.lastErr = ""
	m.phase = ""
	m.prepHint = ""
	m.approvals = m.approvals.Clear()
	ensureAgentModelReady(m.mgr, target)
	m.syncAgentState(target, false)
	m.loadPendingApprovals()
	st := target.Snapshot().Status
	m.busy = st == agent.StatusRunning || st == agent.StatusQueued || st == agent.StatusBlocked
	if m.busy {
		if started := target.Snapshot().StartedAt; started > 0 {
			m.turnStart = time.Unix(started, 0)
		} else {
			m.turnStart = time.Now()
		}
		// 存档里的思考和工具已经画出来了。再用 waiting 会写成「正在连接模型并思考」，像界面空了。
		m.phase = "resume"
	} else {
		m.turnStart = time.Time{}
	}
	m.invalidateBannerCache()
	m.layout()
	return "切到 " + sn.Name + "  " + sn.ID + "（" + shortPath(m.cwd) + "）" + note
}

type sessionTab struct {
	ID     string
	Name   string
	Status string
	Child  bool
}

func (m *cliModel) conversationRootID() string {
	if m.mgr == nil || m.agentID == "" {
		return m.agentID
	}
	return m.mgr.RootID(m.agentID)
}

func (m *cliModel) sessionTabs() []sessionTab {
	if m.mgr == nil {
		return nil
	}
	root := m.conversationRootID()
	var out []sessionTab
	seen := map[string]bool{}
	add := func(a *agent.Agent) {
		if a == nil {
			return
		}
		sn := a.Snapshot()
		if sn.ID == "" || seen[sn.ID] {
			return
		}
		seen[sn.ID] = true
		out = append(out, sessionTab{ID: sn.ID, Name: sn.Name, Status: string(sn.Status), Child: sn.ParentID != ""})
	}
	if a, ok := m.mgr.Get(root); ok {
		add(a)
		for _, c := range childrenOf(m.mgr, root) {
			add(c)
		}
	}
	dir := m.cwd
	if a, ok := m.mgr.Get(root); ok {
		if d := a.EffectiveWorkDir(m.mgr); d != "" {
			dir = d
		}
	}
	for _, a := range cliSessionsInDir(m.mgr, dir) {
		add(a)
	}
	for _, a := range m.mgr.List() {
		if sessionBusy(a.Snapshot().Status) {
			add(a)
		}
	}
	if m.agentID != "" {
		if a, ok := m.mgr.Get(m.agentID); ok {
			add(a)
		}
	}
	return out
}

// sessionsForSwitch 是切换名单：当前这一家、同一目录的主会话，然后才是别的目录。
// 以前只列当前目录的主会话，别的目录和协助在命令行里等于没有。
func (m *cliModel) sessionsForSwitch() []*agent.Agent {
	if m.mgr == nil {
		return nil
	}
	var out []*agent.Agent
	seen := map[string]bool{}
	add := func(a *agent.Agent) {
		if a == nil {
			return
		}
		sn := a.Snapshot()
		if sn.ID == "" || seen[sn.ID] {
			return
		}
		seen[sn.ID] = true
		out = append(out, a)
	}
	root := m.conversationRootID()
	if a, ok := m.mgr.Get(root); ok {
		add(a)
		for _, c := range childrenOf(m.mgr, root) {
			add(c)
		}
	}
	dir := m.cwd
	if a, ok := m.mgr.Get(root); ok {
		if d := a.EffectiveWorkDir(m.mgr); d != "" {
			dir = d
		}
	}
	for _, a := range cliSessionsInDir(m.mgr, dir) {
		add(a)
		for _, c := range childrenOf(m.mgr, a.Snapshot().ID) {
			add(c)
		}
	}
	var rest []*agent.Agent
	for _, a := range m.mgr.List() {
		sn := a.Snapshot()
		if seen[sn.ID] {
			continue
		}
		rest = append(rest, a)
	}
	for i := 0; i < len(rest); i++ {
		for j := i + 1; j < len(rest); j++ {
			if sessionActivity(rest[j]) > sessionActivity(rest[i]) {
				rest[i], rest[j] = rest[j], rest[i]
			}
		}
	}
	for _, a := range rest {
		add(a)
	}
	return out
}

func childrenOf(mgr *agent.Manager, parentID string) []*agent.Agent {
	if mgr == nil || parentID == "" {
		return nil
	}
	var out []*agent.Agent
	for _, a := range mgr.List() {
		if a.Snapshot().ParentID == parentID {
			out = append(out, a)
		}
	}
	for i := 0; i < len(out); i++ {
		for j := i + 1; j < len(out); j++ {
			if out[j].Snapshot().CreatedAt < out[i].Snapshot().CreatedAt {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

func (m *cliModel) sessionTabBarHeight() int {
	if len(m.sessionTabs()) == 0 {
		return 0
	}
	return 1
}

// childTabPrefix 标出子会话。不用 ↳：在 Windows Terminal 和不少中文字体里看起来像 L，
// 会把「data-workflow」读成「Ldata-workflow」。前面留空格，避免和下一个名字粘在一起。
const childTabPrefix = "> "

// tabLabel 是标签的纯文本（与渲染一致），供点击命中测试复用。
func (m *cliModel) tabLabel(tab sessionTab) string {
	label := strings.TrimSpace(tab.Name)
	if label == "" {
		label = tab.ID
	}
	if tab.Child {
		label = childTabPrefix + label
	}
	switch tab.Status {
	case string(agent.StatusRunning), string(agent.StatusQueued), string(agent.StatusBlocked):
		label += "…"
	}
	if tab.ID == m.agentID {
		label = "[" + label + "]"
	}
	return label
}

// tabAtX 按水平位置命中一个标签（标签间用两个空格分隔）。
func (m *cliModel) tabAtX(x int) (sessionTab, bool) {
	cx := 0
	for _, tab := range m.sessionTabs() {
		w := clitui.TextWidth(m.tabLabel(tab))
		if x >= cx && x < cx+w {
			return tab, true
		}
		cx += w + 2
	}
	return sessionTab{}, false
}

func (m *cliModel) sessionTabBar() string {
	tabs := m.sessionTabs()
	if len(tabs) == 0 || m.paintWidth() <= 0 {
		return ""
	}
	var styled []string
	var plainParts []string
	for _, tab := range tabs {
		label := m.tabLabel(tab)
		if tab.ID == m.agentID {
			styled = append(styled, m.theme.Accent.Render(label))
		} else {
			styled = append(styled, m.theme.Muted.Render(label))
		}
		plainParts = append(plainParts, label)
	}
	plain := strings.Join(plainParts, "  ")
	hintPlain := ""
	if len(tabs) > 1 {
		hintPlain = "  Ctrl+G 面板·点击切换"
	}
	if clitui.TextWidth(plain+hintPlain) > m.paintWidth() {
		return fitWidth(plain, m.paintWidth())
	}
	out := strings.Join(styled, "  ")
	if hintPlain != "" {
		out += m.theme.Muted.Render(hintPlain)
	}
	if pad := m.paintWidth() - clitui.TextWidth(plain+hintPlain); pad > 0 {
		out += strings.Repeat(" ", pad)
	}
	return out
}

func (m *cliModel) cycleSessionTab(delta int) string {
	tabs := m.sessionTabs()
	if len(tabs) == 0 {
		return "还没有可切换的会话"
	}
	if len(tabs) == 1 {
		return "当前目录只有这一个会话。子会话出现后可用 Ctrl+PgUp/PgDn 切进去。"
	}
	idx := 0
	for i, tab := range tabs {
		if tab.ID == m.agentID {
			idx = i
			break
		}
	}
	n := len(tabs)
	next := tabs[(idx+delta%n+n)%n]
	if next.ID == m.agentID {
		return "已经在这个会话"
	}
	a, ok := m.mgr.Get(next.ID)
	if !ok {
		return "没有这个会话：" + next.Name
	}
	return m.switchToAgent(a)
}

func (m *cliModel) collaborationAgents() []*agent.Agent {
	if m.mgr == nil {
		return nil
	}
	root := m.conversationRootID()
	var out []*agent.Agent
	if root != "" {
		if a, ok := m.mgr.Get(root); ok {
			out = append(out, a)
		}
	}
	if root != "" {
		out = append(out, childrenOf(m.mgr, root)...)
	}
	return out
}

// openAgentsPicker 开一个可交互的子智能体面板：↑↓ 选择、Enter 进入、Esc 返回。
// 取代“输 /agents <序号>”的命令式切换；每行带实时状态与正在做的事。
func (m *cliModel) openAgentsPicker() bool {
	list := m.collaborationAgents()
	if len(list) == 0 {
		return false
	}
	act := map[string]string{}
	for _, c := range m.cells {
		if c.kind != cellSubAgent {
			continue
		}
		for _, it := range c.subAgents {
			if it.Activity != "" {
				act[it.ChildID] = it.Activity
			}
		}
	}
	var items []clitui.PickerItem
	for _, a := range list {
		sn := a.Snapshot()
		badge := string(sn.Status)
		if sn.ID == m.agentID {
			badge = "● 当前"
		}
		hint := act[sn.ID]
		if hint == "" {
			hint = sn.LastTool
		}
		if hint == "" {
			hint = sn.Role
		}
		label := sn.Name
		if sn.ParentID != "" {
			label = childTabPrefix + label
		}
		items = append(items, clitui.PickerItem{
			ID:      sn.ID,
			Label:   label,
			Badge:   badge,
			Current: sn.ID == m.agentID,
			Hint:    hint,
		})
	}
	m.suggest = m.suggest.Close()
	m.picker = m.picker.Open("agents", "子智能体 · ↑↓ 选择 · Enter 进入 · Esc 返回", items)
	return true
}

func (m *cliModel) findCollaborationAgent(arg string, list []*agent.Agent) *agent.Agent {
	arg = strings.TrimSpace(arg)
	if arg == "" || m.mgr == nil {
		return nil
	}
	if a, ok := m.mgr.Get(arg); ok {
		return a
	}
	if a, err := m.mgr.FindByName(arg); err == nil {
		return a
	}
	for _, a := range list {
		sn := a.Snapshot()
		if sn.ID == arg || sn.Name == arg {
			return a
		}
	}
	for _, tab := range m.sessionTabs() {
		if tab.ID == arg || tab.Name == arg {
			if a, ok := m.mgr.Get(tab.ID); ok {
				return a
			}
		}
	}
	var n int
	if _, err := fmt.Sscanf(arg, "%d", &n); err == nil && n >= 1 && n <= len(list) {
		return list[n-1]
	}
	return nil
}

func latestBackgroundJobName(mgr *agent.Manager, parentID string) string {
	if mgr == nil || parentID == "" {
		return ""
	}
	var best *agent.Agent
	for _, a := range mgr.List() {
		sn := a.Snapshot()
		if sn.ParentID != parentID {
			continue
		}
		if !strings.HasPrefix(sn.Name, "后台任务") {
			continue
		}
		if best == nil || sn.CreatedAt >= best.Snapshot().CreatedAt {
			best = a
		}
	}
	if best == nil {
		return ""
	}
	return best.Snapshot().Name
}

// sessionPaint 是一个会话当时的画面，不是从消息重新排出来的。
type sessionPaint struct {
	cells            []transcriptCell
	tools            []clitui.ToolRecord
	liveIdx          int
	thinkIdx         int
	lastAssistantIdx int
	liveWorkAt       int
	phase            string
	prepHint         string
	busy             bool
	turnStart        time.Time
	round            int
	pos              clitui.ScrollPos
	msgN             int
}

func transcriptSessionID(msg cliMsg) string {
	switch msg.event {
	case "agent.reasoning", "agent.delta", "agent.message", "agent.tool", "agent.error", "agent.steer", "agent.compact", "agent.status":
	default:
		return ""
	}
	mp, ok := msg.data.(map[string]any)
	if !ok {
		return ""
	}
	id, _ := mp["id"].(string)
	return id
}

func (m *cliModel) hasPaint(id string) bool {
	if m == nil || m.paints == nil || id == "" {
		return false
	}
	_, ok := m.paints[id]
	return ok
}

func (m *cliModel) messageCount(id string) int {
	if m == nil || m.mgr == nil || id == "" {
		return 0
	}
	a, ok := m.mgr.Get(id)
	if !ok {
		return 0
	}
	return len(a.Snapshot().Messages)
}

func cloneCells(in []transcriptCell) []transcriptCell {
	out := make([]transcriptCell, len(in))
	for i := range in {
		out[i] = in[i]
		if in[i].subAgents != nil {
			out[i].subAgents = append([]subAgentItem(nil), in[i].subAgents...)
		}
	}
	return out
}

func (m *cliModel) rememberPaint(id string) {
	if m == nil || id == "" {
		return
	}
	if m.paints == nil {
		m.paints = map[string]sessionPaint{}
	}
	m.paints[id] = sessionPaint{
		cells:            cloneCells(m.cells),
		tools:            append([]clitui.ToolRecord(nil), m.tools...),
		liveIdx:          m.liveIdx,
		thinkIdx:         m.thinkIdx,
		lastAssistantIdx: m.lastAssistantIdx,
		liveWorkAt:       m.liveWorkAt,
		phase:            m.phase,
		prepHint:         m.prepHint,
		busy:             m.busy,
		turnStart:        m.turnStart,
		round:            m.round,
		pos:              m.vp.Pos(),
		msgN:             m.messageCount(id),
	}
}

// recallPaint 放回已有画面。存档里的消息比这幅画面多，说明中间有事件没写进来，交回重放。
func (m *cliModel) recallPaint(id string) bool {
	if !m.hasPaint(id) {
		return false
	}
	p := m.paints[id]
	if m.messageCount(id) > p.msgN {
		delete(m.paints, id)
		return false
	}
	m.cells = cloneCells(p.cells)
	m.tools = append([]clitui.ToolRecord(nil), p.tools...)
	m.liveIdx = p.liveIdx
	m.thinkIdx = p.thinkIdx
	m.lastAssistantIdx = p.lastAssistantIdx
	m.liveWorkAt = p.liveWorkAt
	m.phase = p.phase
	m.prepHint = p.prepHint
	m.busy = p.busy
	m.turnStart = p.turnStart
	m.round = p.round
	m.rebuildViewport(false)
	m.vp = m.vp.SetPos(p.pos)
	return true
}

// borrowPaint 把当前屏幕换成 id 的画面，函数返回时换回来。
// 调用方在返回的函数执行前，现有事件处理会写进那一幅画面。
func (m *cliModel) borrowPaint(id string) func() {
	home := m.agentID
	m.rememberPaint(home)
	m.agentID = id
	if !m.recallPaint(id) {
		m.agentID = home
		m.recallPaint(home)
		return func() {}
	}
	return func() {
		m.rememberPaint(id)
		m.agentID = home
		m.recallPaint(home)
	}
}
