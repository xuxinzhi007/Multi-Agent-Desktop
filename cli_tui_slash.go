package main

// cli_tui_slash.go 分发斜杠指令并维护补全清单。

import (
	"context"
	"fmt"
	tea "github.com/charmbracelet/bubbletea"
	"io/fs"
	"multi-agent-desktop/internal/agent"
	"multi-agent-desktop/internal/clitui"
	"multi-agent-desktop/internal/plugin"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

func splitSlash(line string) (string, string) {
	fields := strings.SplitN(strings.TrimSpace(line), " ", 2)
	if len(fields) == 1 {
		return fields[0], ""
	}
	return fields[0], strings.TrimSpace(fields[1])
}

// trailingSlashCommand 判断输入是否刚好停在“/cmd + 空格”，用于自动拉起该指令的参数选择器。
// 返回去掉首尾空白后的指令名。这样新增交互式指令不必再在按键处理里加分支。
func trailingSlashCommand(v string) (string, bool) {
	if !strings.HasSuffix(v, " ") {
		return "", false
	}
	t := strings.TrimSpace(v)
	if t == "" || t == "/" || strings.Contains(t, " ") || !strings.HasPrefix(t, "/") {
		return "", false
	}
	return t, true
}

func (m *cliModel) execSlash(name, arg string) (tea.Model, tea.Cmd) {
	m.suggest = m.suggest.Close()
	// 不带参数的交互式指令（/model、/resume、/mode）统一在这里拉起选择器。
	if strings.TrimSpace(arg) == "" && m.tryOpenSlashPicker(name) {
		m.layout()
		return m, nil
	}
	switch name {
	case "/quit", "/exit":
		return m, tea.Quit
	case "/help":
		m.pushSystem(slashHelp(m.cmds))
	case "/status":
		m.pushSystem(m.cmdStatus())
	case "/tasks":
		m.pushSystem(m.cmdTasks())
	case "/context":
		m.pushSystem(m.cmdContext())
	case "/compact":
		return m.startCompact(arg)
	case "/undo":
		m.pushSystem(m.cmdUndo(arg))
	case "/diff":
		m.pushSystem(m.cmdDiff(arg))
	case "/review":
		m.layout()
		return m.submit(m.cmdReview(arg))
	case "/init":
		m.layout()
		return m.submit(m.cmdInitRepo())
	case "/skills":
		trimmed := strings.TrimSpace(arg)
		if m.mgr != nil && trimmed != "" && trimmed != "reload" {
			skName, extra := splitSlash(trimmed)
			if sk, ok := m.mgr.ReadSkillFor(m.cwd, skName); ok {
				if strings.TrimSpace(extra) == "" {
					m.pushSystem(formatSkillView(sk))
					m.layout()
					return m, nil
				}
				return m.submitSkill(sk, extra)
			}
		}
		out, prompt := m.cmdSkills(arg)
		if out != "" {
			m.pushSystem(out)
		}
		if prompt != "" {
			m.layout()
			return m.submit(prompt)
		}
	case "/mcp":
		m.pushSystem(m.cmdMCP())
	case "/feishu":
		return m.startFeishu(arg)
	case "/doctor":
		m.pushSystem(m.cmdDoctor())
	case "/cost":
		// 已合并进 /context：窗口占用、消息数、实耗本来就是同一份读数。
		m.pushSystem("/cost 已合并进 /context（窗口占用、消息数与累计 tok 都在那里）。")
	case "/export":
		m.pushSystem(m.cmdExport(arg))
	case "/new":
		m.pushSystem(m.cmdNew(arg))
	case "/resume":
		m.pushSystem(m.cmdResume(arg))
	case "/session":
		// 已合并进 /status：它本来就是把目录、Git、会话、上下文、生态拼在一起，
		// 再留一个只印会话块的指令，等于同一份信息两个入口。
		m.pushSystem("/session 已合并进 /status（/status 里就有会话名、ID、模型、审批与主目录）。")
	case "/name":
		m.pushSystem(m.cmdName(arg))
	case "/model":
		m.pushSystem(m.cmdModel(arg))
	case "/login":
		return m.startQoderLogin()
	case "/cd":
		// 已从指令表移除：会话中途换主目录会让上下文里的路径、规则与技能目录全部错位，
		// 换目录就在目标目录下启动 cli；要同时访问别的目录用 /add-dir。
		m.pushSystem("/cd 已移除：换工作目录请在目标目录下启动 cli（当前 " + shortPath(m.cwd) + "）；需要同时访问别的目录用 /add-dir <目录>。")
	case "/worktree":
		m.pushSystem(m.cmdWorktree(arg))
	case "/add-dir":
		m.pushSystem(m.cmdAddDir(arg))
	case "/mode":
		m.pushSystem(m.cmdMode(arg))
	case "/agents":
		if strings.TrimSpace(arg) == "" && m.openAgentsPicker() {
			m.layout()
			return m, nil
		}
		m.pushSystem(m.cmdAgents(arg))
	case "/logs":
		out, prompt := m.cmdLogs(arg)
		if out != "" {
			m.pushSystem(out)
		}
		if prompt != "" {
			m.layout()
			return m.submit(prompt)
		}
	case "/plugins":
		m.pushSystem(m.cmdPlugins(arg))
	case "/paste":
		m.pushSystem(m.cmdPaste(arg))
	case "/think":
		m.toggleThinkExpanded()
		if m.expandThink {
			m.pushSystem("已展开思考过程全文（Ctrl+T 可再次收起）。")
		} else {
			m.pushSystem("已收起思考过程为摘要（Ctrl+T 可展开全文）。")
		}
	case "/tools":
		m.toolModal = m.toolModal.Toggle(m.tools, m.width, max(4, m.height-1))
	case "/copy":
		m.pushSystem(m.cmdCopy(arg))
	case "/clear":
		m.cells = nil
		m.liveIdx = -1
		m.thinkIdx = -1
		m.lastAssistantIdx = -1
		m.liveWorkAt = -1
		m.pushSystem("已清空屏幕（会话历史仍保留，/new 可开新会话）。")
	case "/stop":
		m.pushSystem(m.cmdStop())
	default:
		if m.plugins != nil && m.plugins.HasCommand(name) {
			out, err := m.plugins.ExecCommand(m.ctx, name, arg, m.cwd, m.agentID)
			if err != nil {
				m.pushError(err.Error())
				m.layout()
				return m, nil
			}
			if strings.TrimSpace(out.Output) != "" {
				m.pushSystem(out.Output)
			}
			if strings.TrimSpace(out.Prompt) != "" {
				m.layout()
				return m.submit(out.Prompt)
			}
			m.layout()
			return m, nil
		}
		if sk, extra, ok := m.tryInvokeSkillSlash(name, arg); ok {
			return m.submitSkill(sk, extra)
		}
		msg := "未知指令 " + name + "，/help 看系统命令，/skills 看已发现技能，或用 /plugins init <名> 创建插件"
		// 技能在列表里出现过、执行时却读不到：说明目录刚变过。明确说出来，
		// 别让用户以为“这个技能点了没反应”。
		if listed, group := findSlashCommand(m.cmds, name); listed && group == "开放技能" {
			msg = "技能 " + name + " 在技能清单里，但这次没能加载它的 SKILL.md（可能刚被移动或删除）。试 /skills reload 重新扫描。"
		} else if cand, score, ok := clitui.BestMatch(slashSuggestItems(m.cmds), name); ok && score >= clitui.MatchWordBoundary {
			msg = fmt.Sprintf("未知指令 %s，是不是想用 %s？%s", name, cand.Name, cand.Hint)
		}
		m.pushSystem(msg)
	}
	m.layout()
	return m, nil
}

func expandUserPath(arg string) (string, error) {
	p := strings.TrimSpace(arg)
	if strings.HasPrefix(p, "~") {
		if home, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(home, strings.TrimPrefix(p, "~"))
		}
	}
	return filepath.Abs(p)
}

func buildAllSlashCommands(pm *plugin.Manager, mgr *agent.Manager, cwd string) []slashCmd {
	base := cliSlashCommands()
	existing := make(map[string]bool, len(base))
	for _, c := range base {
		existing[c.Name] = true
	}
	if pm != nil {
		for _, bc := range pm.Commands() {
			if existing[bc.Spec.Name] {
				continue
			}
			hint := cleanSlashHint(bc.Spec.Hint)
			if hint == "" {
				hint = "自定义插件命令"
			}
			existing[bc.Spec.Name] = true
			base = append(base, slashCmd{
				Name:  bc.Spec.Name,
				Args:  bc.Spec.Args,
				Hint:  hint,
				Group: "外部插件",
			})
		}
	}
	if mgr != nil {
		for _, sk := range mgr.ListSkillsFor(cwd) {
			if !isSafeSlashSkillName(sk.Name) {
				continue
			}
			slash := "/" + sk.Name
			if existing[slash] {
				continue
			}
			existing[slash] = true
			hint := cleanSlashHint(sk.Description)
			if hint == "" {
				hint = "开放技能（SKILL.md）"
			}
			base = append(base, slashCmd{
				Name:  slash,
				Args:  "[任务说明]",
				Hint:  hint,
				Group: "开放技能",
			})
		}
	}
	return base
}

func (m *cliModel) reloadSkillsAndPlugins() {
	_ = m.reloadPlugins()
	m.refreshContextStats()
}

func (m *cliModel) reloadPlugins() error {
	if m.plugins == nil {
		m.plugins = plugin.NewManager()
	}
	err := m.plugins.Load(plugin.DefaultGlobalDir(), plugin.WorkspacePluginDir(m.cwd))
	m.cmds = buildAllSlashCommands(m.plugins, m.mgr, m.cwd)
	m.suggest = clitui.NewSuggest(m.width, slashSuggestItems(m.cmds), m.theme).
		SetArgItems(slashArgItems(m.cmds)).
		SetArgLister(m.dynamicArgItems).
		SetPathLister(m.workspacePathCandidates)
	return err
}

// slashArgItems 注册“命令 → 二级候选”：/skills 后面补技能名，/mode 后面补模式值。
// 这些候选原本靠参数方括号 `[reload|<技能名>]` 表达，现在改成空格之后才展开的子菜单。
func slashArgItems(cmds []slashCmd) map[string][]clitui.SuggestItem {
	arg := make(map[string][]clitui.SuggestItem, 6)
	var skills []clitui.SuggestItem
	for _, c := range cmds {
		if c.Group != "开放技能" {
			continue
		}
		skills = append(skills, clitui.SuggestItem{
			Name: strings.TrimPrefix(c.Name, "/"),
			Hint: c.Hint,
			Kind: "技能",
		})
	}
	if len(skills) > 0 {
		arg["/skills"] = append([]clitui.SuggestItem{
			{Name: "reload", Hint: "重新扫描技能目录", Kind: "子命令"},
		}, skills...)
	}
	arg["/plugins"] = []clitui.SuggestItem{
		{Name: "reload", Hint: "热重载全部插件", Kind: "子命令"},
		{Name: "init", Args: "<名>", Hint: "生成一个可执行插件脚手架", Kind: "子命令"},
	}
	arg["/mode"] = []clitui.SuggestItem{
		{Name: "ask", Hint: "写文件或跑命令前询问", Kind: "模式"},
		{Name: "auto", Hint: "项目内改文件直接执行，命令仍要询问", Kind: "模式"},
		{Name: "full", Hint: "写文件和命令都直接执行，不再询问", Kind: "模式"},
		{Name: "readonly", Hint: "纯只读，禁止修改", Kind: "模式"},
		{Name: "plan", Hint: "只阅读并给出计划，写操作直接拒绝", Kind: "模式"},
	}
	arg["/worktree"] = []clitui.SuggestItem{
		{Name: "merge", Hint: "把隔离工作树合回主仓当前分支，成功后删除工作树和分支", Kind: "子命令"},
		{Name: "discard", Hint: "丢弃隔离工作树和 mad/ 分支，未合回的改动会丢失", Kind: "子命令"},
	}
	arg["/paste"] = []clitui.SuggestItem{{Name: "clear", Hint: "清空待发送的附图", Kind: "子命令"}}
	arg["/add-dir"] = []clitui.SuggestItem{{Name: "clear", Hint: "清空所有附加目录", Kind: "子命令"}}
	arg["/feishu"] = []clitui.SuggestItem{
		{Name: "inbox", Hint: "看飞书新消息（主会话不受影响）", Kind: "子命令"},
		{Name: "status", Hint: "当前用的是哪个飞书身份、令牌什么时候过期", Kind: "子命令"},
		{Name: "login", Hint: "在浏览器重新登录个人身份（浏览器授权）", Kind: "子命令"},
		{Name: "logout", Hint: "退出个人身份，之后走应用身份", Kind: "子命令"},
	}
	arg["/undo"] = []clitui.SuggestItem{
		{Name: "chat", Hint: "只撤回对话记录，保留文件改动", Kind: "子命令"},
		{Name: "files", Hint: "只回退文件改动，保留对话", Kind: "子命令"},
		{Name: "both", Hint: "对话和文件都撤回", Kind: "子命令"},
	}
	return arg
}

// dynamicArgItems 给“参数确实有待选集合”的指令提供二级候选：目前只有 /resume 的会话列表。
// 路径类参数（/cd、/add-dir、/export、/paste）不在这里做目录选择——选路径统一走 @，
// 两个入口做同一件事只会增加学习成本；这些命令的参数按自由文本直接执行。
func (m *cliModel) dynamicArgItems(cmd, partial string, limit int) []clitui.SuggestItem {
	if cmd == "/resume" {
		return m.sessionCandidates(partial, limit)
	}
	return nil
}

func (m *cliModel) sessionCandidates(partial string, limit int) []clitui.SuggestItem {
	if m.mgr == nil {
		return nil
	}
	var items []clitui.SuggestItem
	for _, a := range cliSessionsInDir(m.mgr, m.cwd) {
		sn := a.Snapshot()
		if sn.ID == m.agentID {
			continue
		}
		hint := string(sn.Status) + " · " + shortPath(a.EffectiveWorkDir(m.mgr))
		items = append(items, clitui.SuggestItem{Name: sn.Name, Hint: hint, Kind: "会话"})
		items = append(items, clitui.SuggestItem{Name: sn.ID, Hint: hint, Kind: "会话"})
		if len(items) >= limit {
			break
		}
	}
	return items
}

// workspacePathCandidates 给 @ 路径补全提供数据：优先 ripgrep（尊重 .gitignore），
// 没装 rg 时退回受限目录遍历。结果按工作目录缓存 5 秒，避免每次按键都重扫仓库。
func (m *cliModel) workspacePathCandidates(_ string, _ int) []clitui.SuggestItem {
	if strings.TrimSpace(m.cwd) == "" {
		return nil
	}
	if m.pathCacheDir != m.cwd || time.Since(m.pathCacheAt) > 5*time.Second {
		m.pathCache = listWorkspacePaths(m.cwd)
		m.pathCacheDir = m.cwd
		m.pathCacheAt = time.Now()
	}
	return m.pathCache
}

func listWorkspacePaths(cwd string) []clitui.SuggestItem {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "rg", "--files")
	cmd.Dir = cwd
	out, err := cmd.Output()
	if err != nil {
		return walkWorkspacePaths(cwd)
	}
	var items []clitui.SuggestItem
	seenDir := make(map[string]bool)
	add := func(raw string) {
		p := strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/"), "./")
		if p == "" {
			return
		}
		if i := strings.LastIndex(p, "/"); i > 0 {
			dir := p[:i] + "/"
			if !seenDir[dir] {
				seenDir[dir] = true
				items = append(items, clitui.SuggestItem{Name: dir, Kind: "目录"})
			}
		}
		items = append(items, clitui.SuggestItem{Name: p, Kind: "文件"})
	}
	for _, ln := range strings.Split(string(out), "\n") {
		if len(items) >= 3000 {
			break
		}
		add(ln)
	}
	return items
}

func walkWorkspacePaths(cwd string) []clitui.SuggestItem {
	var items []clitui.SuggestItem
	seenDir := make(map[string]bool)
	skip := map[string]bool{".git": true, "node_modules": true, "dist": true, "build": true, ".idea": true, "test-results": true}
	_ = filepath.WalkDir(cwd, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, rerr := filepath.Rel(cwd, path)
		if rerr != nil || rel == "." {
			return nil
		}
		rel = strings.ReplaceAll(rel, "\\", "/")
		if d.IsDir() {
			if skip[d.Name()] {
				return fs.SkipDir
			}
			if strings.Count(rel, "/") < 3 {
				items = append(items, clitui.SuggestItem{Name: rel + "/", Kind: "目录"})
			}
			return nil
		}
		if i := strings.LastIndex(rel, "/"); i > 0 {
			dir := rel[:i] + "/"
			if !seenDir[dir] {
				seenDir[dir] = true
				items = append(items, clitui.SuggestItem{Name: dir, Kind: "目录"})
			}
		}
		items = append(items, clitui.SuggestItem{Name: rel, Kind: "文件"})
		if len(items) >= 3000 {
			return fs.SkipAll
		}
		return nil
	})
	return items
}

// slashSuggestItems 把指令表转成补全项，补全菜单与“未知指令”提示共用同一份数据。
// 参数签名留在 Args 里供底部“用法”行使用，列表行只显示名字与一句短描述。
func slashSuggestItems(cmds []slashCmd) []clitui.SuggestItem {
	items := make([]clitui.SuggestItem, 0, len(cmds))
	for _, c := range cmds {
		kind := ""
		switch c.Group {
		case "开放技能":
			kind = "技能"
		case "外部插件":
			kind = "插件"
		}
		items = append(items, clitui.SuggestItem{
			Name: c.Name,
			Args: c.Args,
			Hint: cleanSlashHint(c.Hint),
			Kind: kind,
		})
	}
	return items
}

// findSlashCommand 按名字在指令表里查来源分组，用于区分“不存在的指令”和“存在但没跑起来的技能”。
func findSlashCommand(cmds []slashCmd, name string) (bool, string) {
	n := "/" + strings.TrimPrefix(strings.TrimSpace(name), "/")
	for _, c := range cmds {
		if c.Name == n {
			return true, c.Group
		}
	}
	return false, ""
}

// cleanSlashHint 把技能/插件描述压成适合列表显示的一行：去换行、折叠空白、去掉开头的列表符号。
func cleanSlashHint(s string) string {
	s = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, "\r", " "), "\n", " "))
	s = strings.TrimLeft(s, "#-*·• \t")
	return strings.Join(strings.Fields(s), " ")
}
