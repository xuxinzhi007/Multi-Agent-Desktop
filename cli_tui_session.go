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
	m.busy = false
	m.liveIdx = -1
	m.thinkIdx = -1
	m.tools = nil
	m.approvals = m.approvals.Clear()
	m.lastErr = ""
	m.invalidateBannerCache()
	return "新建会话 " + a.Snapshot().Name + "（" + shortPath(m.cwd) + "）  " + a.ID
}

func (m *cliModel) cmdResume(arg string) string {
	if m.mgr == nil {
		return "没有会话内核"
	}
	list := cliSessionsInDir(m.mgr, m.cwd)
	if arg == "" {
		if len(list) == 0 {
			return "这个目录还没有会话。用 /new 新建，或先发一条任务。"
		}
		var b strings.Builder
		b.WriteString("会话\n")
		for _, a := range list {
			sn := a.Snapshot()
			mark := " "
			if sn.ID == m.agentID {
				mark = "*"
			}
			dir := shortPath(a.EffectiveWorkDir(m.mgr))
			fmt.Fprintf(&b, "%s %-14s %-20s %-8s %s\n", mark, sn.Name, sn.ID, sn.Status, dir)
		}
		return strings.TrimRight(b.String(), "\n")
	}
	var target *agent.Agent
	if a, ok := m.mgr.Get(arg); ok && a.Snapshot().ParentID == "" {
		target = a
	} else {
		for _, a := range m.mgr.List() {
			sn := a.Snapshot()
			if sn.ParentID != "" {
				continue
			}
			if sn.ID == arg || sn.Name == arg {
				target = a
				break
			}
		}
	}
	if target == nil {
		return "没有这个会话：" + arg
	}
	sn := target.Snapshot()
	m.agentID = sn.ID
	m.cells = nil
	m.tools = nil
	m.liveIdx = -1
	m.thinkIdx = -1
	m.approvals = m.approvals.Clear()
	m.loadPendingApprovals()
	note := ""
	orig := target.EffectiveWorkDir(m.mgr)
	if orig != "" && !validDir(orig) {
		note = fmt.Sprintf("（原目录 %s 已不存在，回退到 %s）", orig, shortPath(m.cwd))
		if m.cwd != "" {
			_ = m.mgr.SetAgentWorkDir(sn.ID, m.cwd)
		}
	}
	ensureAgentModelReady(m.mgr, target)
	m.syncAgentState(target, false)
	return "切到 " + sn.Name + "  " + sn.ID + "（" + shortPath(m.cwd) + "）" + note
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
	if m.mgr == nil || m.agentID == "" {
		return "还没有当前会话"
	}
	if m.compactCancel != nil {
		// 正在跑的是 /compact，不是一轮对话。收尾在 onCompactDone 里做。
		m.compactAborted = true
		m.compactCancel()
		return "正在取消压缩，历史不会变。"
	}
	if !m.mgr.Stop(m.agentID) {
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

	var currentItems, readyItems, offlineItems []clitui.PickerItem
	seen := make(map[string]bool)

	for _, p := range list {
		eff := llm.ApplyDefaults(p)
		isLocal := eff.Provider == "llamacpp" || eff.Provider == "ollama"
		localOnline := !isLocal || probeLocalEndpoint(eff.BaseURL, 60*time.Millisecond)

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
			} else if isLocal && !localOnline {
				badge = "⚠ 未启动"
				hint = eff.BaseURL
			} else if isLocal {
				badge = "✓ 本地"
				hint = eff.BaseURL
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
			} else if isLocal && !localOnline {
				offlineItems = append(offlineItems, it)
			} else {
				readyItems = append(readyItems, it)
			}
		}
	}

	items := append(append(currentItems, readyItems...), offlineItems...)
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
	case "ollama", "llamacpp":
		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
		if names, err := llm.ListModels(ctx, eff); err == nil {
			add(names...)
		}
		cancel()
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
		{approval.ModeAsk, "修改文件或执行命令前弹窗询问（推荐日常开发）"},
		{approval.ModeAuto, "工作区内文件编辑自动放行，命令仍会询问"},
		{approval.ModeFull, "全部放开：所有工具和命令都不再询问（危险）"},
		{approval.ModeReadOnly, "纯只读分析，禁止任何文件修改或命令执行"},
		{approval.ModePlan, "只阅读并给出计划，不写文件、不跑会改环境的命令"},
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
	list := cliSessionsInDir(m.mgr, m.cwd)
	var items []clitui.PickerItem
	for _, a := range list {
		sn := a.Snapshot()
		badge := ""
		if sn.ID == m.agentID {
			badge = "● 当前"
		}
		dir := shortPath(a.EffectiveWorkDir(m.mgr))
		items = append(items, clitui.PickerItem{
			ID:      sn.ID,
			Label:   sn.Name,
			Badge:   badge,
			Current: sn.ID == m.agentID,
			Hint:    fmt.Sprintf("%s · %d 条消息", dir, len(sn.Messages)),
		})
	}
	if len(items) == 0 {
		return false
	}
	m.suggest = m.suggest.Close()
	m.picker = m.picker.Open("resume", "切换历史主对话", items)
	return true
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
			m.lastErr = ""
			m.invalidateBannerCache()
			m.pushSystem("已记下 " + label + "，发出第一条任务时使用")
			return
		}
		if err := m.mgr.SetAgentLLM(m.agentID, cfg); err != nil {
			m.pushError(err.Error())
			return
		}
		m.lastErr = ""
		m.invalidateBannerCache()
		m.pushSystem("已切换模型 → " + label)

	case "mode":
		m.invalidateBannerCache()
		m.pushSystem(m.cmdMode(item.ID))

	case "resume":
		m.pushSystem(m.cmdResume(item.ID))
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
