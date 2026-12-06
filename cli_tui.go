package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/atotto/clipboard"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"multi-agent-desktop/internal/agent"
	"multi-agent-desktop/internal/approval"
	"multi-agent-desktop/internal/clitui"
	"multi-agent-desktop/internal/llm"
	"multi-agent-desktop/internal/plugin"
	"multi-agent-desktop/internal/x2logs"
)

var writeClipboard = clipboard.WriteAll
var readClipboardImage = defaultReadClipboardImage

type cliMsg struct {
	event string
	data  any
}

type cliTurnDone struct {
	err error
}

type cliTickMsg time.Time

// uiPump 把后台命令的增量输出送进 bubbletea，避免模型值拷贝丢掉发送函数。
type uiPump struct {
	mu sync.Mutex
	fn func(tea.Msg)
}

func (p *uiPump) Set(fn func(tea.Msg)) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.fn = fn
	p.mu.Unlock()
}

func (p *uiPump) Send(msg tea.Msg) {
	if p == nil {
		return
	}
	p.mu.Lock()
	fn := p.fn
	p.mu.Unlock()
	if fn != nil {
		fn(msg)
	}
}

type slashCmd struct {
	Name  string
	Args  string
	Hint  string
	Group string // 归组展示用；留空归入“其他”
}

// 系统指令的分组与展示顺序，帮助页与补全按此归类。
var slashGroupOrder = []string{
	"会话", "上下文", "工作区与代码", "模型与权限", "扩展与协作", "帮助", "开放技能", "外部插件", "其他",
}

func cliSlashCommands() []slashCmd {
	return []slashCmd{
		{Name: "/help", Hint: "列出指令与快捷键", Group: "帮助"},
		{Name: "/status", Hint: "查看工作区、Git、会话、上下文与生态状态", Group: "工作区与代码"},
		{Name: "/tasks", Hint: "列出主对话与所有子会话的状态、当前工具、已跑时长、排队数", Group: "工作区与代码"},
		{Name: "/context", Hint: "查看上下文窗口占用拆解、AGENTS.md 与挂载能力", Group: "上下文"},
		{Name: "/compact", Args: "[保留重点]", Hint: "智能压缩历史消息以释放上下文窗口", Group: "上下文"},
		{Name: "/undo", Args: "[chat|files|both]", Hint: "撤回上一轮：只撤对话 / 只撤文件 / 都撤", Group: "上下文"},
		{Name: "/diff", Hint: "查看当前检出的未提交改动，以及本会话文件工具改过的内容", Group: "工作区与代码"},
		{Name: "/review", Args: "[范围]", Hint: "对当前改动执行严格代码审查", Group: "工作区与代码"},
		{Name: "/init", Hint: "扫描当前仓库自动生成或更新 AGENTS.md", Group: "工作区与代码"},
		{Name: "/skills", Args: "[reload|<技能名>]", Hint: "列出技能及来源；/skills <名> 查看正文，/<名> 激活", Group: "扩展与协作"},
		{Name: "/mcp", Hint: "查看已连接 MCP 服务、状态与工具列表", Group: "扩展与协作"},
		{Name: "/feishu", Args: "[inbox|status|login|logout]", Hint: "看飞书新消息（主会话不受影响），或查看身份、在浏览器重新登录", Group: "扩展与协作"},
		{Name: "/doctor", Hint: "自检模型连通性、工具链、规则与 MCP/Skills", Group: "模型与权限"},
		{Name: "/export", Args: "[路径.md]", Hint: "将当前会话导出为 Markdown 文件", Group: "上下文"},
		{Name: "/new", Args: "[名字]", Hint: "在当前目录新建会话", Group: "会话"},
		{Name: "/resume", Args: "[名字|ID]", Hint: "列出或切换到已有主会话；进子会话用标签或 /agents", Group: "会话"},
		{Name: "/name", Args: "<名字>", Hint: "修改当前会话名称", Group: "会话"},
		{Name: "/model", Args: "[provider/model]", Hint: "交互式切换提供商与模型（同 Ctrl+K）", Group: "模型与权限"},
		{Name: "/login", Hint: "重新授权 Qoder。登录过期时换模型名无效", Group: "模型与权限"},
		{Name: "/worktree", Args: "[merge|discard] [会话]", Hint: "查看、合回或丢弃显式隔离的 git 工作树", Group: "工作区与代码"},
		{Name: "/add-dir", Args: "[目录|-|clear]", Hint: "把另一个目录挂进当前会话（额外工作区根）", Group: "工作区与代码"},
		{Name: "/mode", Args: "[ask|auto|full|readonly|plan]", Hint: "切换审批模式。Shift+Tab：谨慎 → 自动 → 全部放开 → 只读 → 计划", Group: "模型与权限"},
		{Name: "/agents", Args: "[名字|ID|序号]", Hint: "查看或进入当前对话的子会话", Group: "扩展与协作"},
		{Name: "/plugins", Args: "[reload|init <名>]", Hint: "查看、热重载或新建可执行插件", Group: "扩展与协作"},
		{Name: "/paste", Args: "[图片路径|clear]", Hint: "备用贴图：快捷键到不了时再读剪贴板或指定路径（首选 Ctrl+V / Alt+V）", Group: "工作区与代码"},
		{Name: "/think", Hint: "展开或折叠思考过程全文（同 Ctrl+T）", Group: "上下文"},
		{Name: "/tools", Hint: "打开工具与改动详情（同 Ctrl+O）", Group: "扩展与协作"},
		{Name: "/copy", Args: "[序号]", Hint: "复制最近回复或第 N 段代码", Group: "上下文"},
		{Name: "/clear", Hint: "清空当前屏幕转录（保留会话）", Group: "会话"},
		{Name: "/stop", Hint: "停止当前正在看的这一轮（同 Esc）", Group: "会话"},
		{Name: "/quit", Hint: "退出终端", Group: "会话"},
	}
}

func slashHelp(cmds []slashCmd) string {
	groups := make(map[string][]slashCmd, len(slashGroupOrder))
	for _, c := range cmds {
		g := c.Group
		if g == "" {
			g = "其他"
		}
		groups[g] = append(groups[g], c)
	}
	var b strings.Builder
	b.WriteString("控制面  /mode  /diff  /undo  /resume  /compact  /status  /new  /model  /stop  /quit\n指令（输入 `/` 后用 ↑↓ 选择 · 直接敲字符过滤 · Tab 补全 · `!<命令>` 直跑本地 Shell · `/<技能名>` 激活技能）\n")
	for _, g := range slashGroupOrder {
		items, ok := groups[g]
		if !ok {
			continue
		}
		writeSlashGroup(&b, g, items)
	}
	b.WriteString("\n快捷键  Enter 发送 · Shift+Tab 切权限 · Ctrl+PgUp/PgDn 切换会话标签 · Ctrl+K 切模型 · Ctrl+V / Alt+V 贴图 · Ctrl+T 展开思考 · Ctrl+O 工具详情 · Ctrl+C/y 复制选中 · Esc 停止")
	return b.String()
}

func writeSlashGroup(b *strings.Builder, title string, items []slashCmd) {
	limit := 12
	if title == "开放技能" || title == "外部插件" {
		limit = 8
	}
	fmt.Fprintf(b, "\n【%s】%d 项\n", title, len(items))
	for i, c := range items {
		if i >= limit {
			fmt.Fprintf(b, "  … 其余 %d 项 · 输入 `/` 加关键词过滤查看\n", len(items)-i)
			break
		}
		label := c.Name
		if c.Args != "" {
			label += " " + c.Args
		}
		// 用显示宽度对齐列；标签过长时把说明另起一行，避免中英混排把提示列挤歪。
		if clitui.TextWidth(label) > 26 {
			fmt.Fprintf(b, "  %s\n      %s\n", label, c.Hint)
			continue
		}
		fmt.Fprintf(b, "  %s%s\n", clitui.PadRight(label, 28), c.Hint)
	}
}

type cellKind int

const (
	cellSystem cellKind = iota
	cellBanner
	cellUser
	cellThink
	cellAssistant
	cellTool
	cellSubAgent
	cellError
)

type subAgentItem struct {
	ChildID  string
	Name     string
	Role     string
	Mode     string
	Branch   string
	Status   string
	Activity string
	Summary  string
	Duration time.Duration
	// 遥测（对齐 pi）：这个子任务跑了多少轮 / 输入 token / 缓存命中。
	Turns        int
	PromptTokens int
	CachedTokens int
}

type transcriptCell struct {
	kind      cellKind
	role      string
	raw       string
	callID    string
	tool      string
	title     string
	path      string
	input     string
	output    string
	status    string
	diff      string
	via       string // 这次调用出自哪个子任务；主会话自己的调用为空
	exitCode  *int
	trunc     bool
	subAgents []subAgentItem
	duration  time.Duration
	started   time.Time
	done      bool
	queued    bool // 中途排队、尚未并进当前轮的用户消息，先灰显
	// sent 是这一句真正发出去的正文。带图时 raw 里多了「🖼 附图 ×1」那行横幅，
	// 回传的 user 消息只有正文：拿 raw 去比对永远不相等，同一句就会被画两次
	// （本地那条删不掉，回声又补一条没附图的）。显示用 raw，比对用 sent。
	sent       string
	cacheWidth int
	cachedView string
}

const maxInitialTranscriptMsgs = 120

var spinFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

type cliModel struct {
	mgr          *agent.Manager
	uiPump       *uiPump
	plugins      *plugin.Manager
	agentID      string
	ctx          context.Context
	theme        clitui.Theme
	vp           clitui.VScroll
	input        clitui.Editor
	suggest      clitui.Suggest
	picker       clitui.Picker
	approvals    clitui.ApprovalBar
	toolModal    clitui.ToolModal
	feishu       clitui.FeishuPanel
	feishuSrc    feishuSource
	feishuOffWhy string // 没接上 Hub 的原因（已有进程占着锁等）
	// feishuRev / feishuCache 是飞书房间的增量同步状态：
	// 只把变过的房间重新转换，其余复用，避免每来一条消息就全量重建。
	feishuRev        uint64
	feishuCache      []clitui.FeishuRoom
	cmds             []slashCmd
	cells            []transcriptCell
	tools            []clitui.ToolRecord
	liveIdx          int
	thinkIdx         int
	lastAssistantIdx int
	liveWorkAt       int // 本轮思考/工具/流式回复这一簇的起点；插话插在它前面
	width            int
	height           int
	inputTop         int
	lastRenderW      int
	busy             bool
	turnStart        time.Time
	phase            string // waiting | thinking | tool | streaming
	round            int
	prepHint         string
	compactCancel    context.CancelFunc // /compact 正在后台跑时非空，Esc 用它取消
	compactAborted   bool               // 用户按了 Esc：结果回来时按「已取消」说，不当成出错
	expandThink      bool
	bannerFrame      int
	spin             int
	tokensIn         int
	tokensOut        int
	cwd              string
	lastErr          string
	draftImages      []draftImage
	nextImageID      int
	copyNotice       string
	copyNoticeUntil  time.Time
	ctxStats         agent.ContextStats
	// 循环这一轮自己报的上下文占用（与自动压缩同一个数）。
	// loopCtxAgent 记它是哪个会话报的：切走后自然失效，不用手清。
	loopCtxAgent string
	loopCtxUsed  int
	loopCtxLimit int
	remote       *remoteRuntime
	quotaText    string
	quotaAt      time.Time
	quotaBusy    bool
	pathCacheAt  time.Time
	pathCacheDir string
	pathCache    []clitui.SuggestItem
	starter      string
	wantModel    string
	pendingMode  approval.Mode
	quitArmed    bool
	quitArmedAt  time.Time
	// Windows 控制台粘贴无 bracketed paste，靠按键节奏识别粘贴突发（见 cli_paste_burst.go）
	pasteBurstChars   int
	pasteBurstLastKey time.Time
	pasteBurstEnterAt time.Time
	crossWriteNotice  string // 别的终端会话正在改的文件（跨进程写意图板）
	promptTok         int    // 累计输入 token（上游真实用量）
	cachedTok         int    // 累计命中前缀缓存的输入 token
	execDown          bool   // attach 的执行端断了，正在自动重连
	// 逐轮缓存样本（区分预期/意外失效），见 cli_cache_stats.go。
	cache               cacheStats
	cacheCompactPending bool // 本轮发生过压缩：下一次 done 记预期重建
	lastToolsetSig      string
	// paints 是每个会话已经画出来的画面。切走时放下，切回来原样接上。
	// 存档只在还没有这幅画面、或这幅画面没跟上新消息时才用来重放。
	paints map[string]sessionPaint
}

func newCLIModel(ctx context.Context, mgr *agent.Manager, agentID, cwd string, resume bool, wantModel ...string) *cliModel {
	th := clitui.DefaultTheme()
	plugMgr := plugin.NewManager()
	_ = plugMgr.Load(plugin.DefaultGlobalDir(), plugin.WorkspacePluginDir(cwd))
	if mgr != nil {
		mgr.SetPluginTools(plugMgr.Tools)
	}
	cmds := buildAllSlashCommands(plugMgr, mgr, cwd)
	items := slashSuggestItems(cmds)
	m := &cliModel{
		mgr:              mgr,
		uiPump:           &uiPump{},
		plugins:          plugMgr,
		agentID:          agentID,
		ctx:              ctx,
		theme:            th,
		vp:               clitui.NewVScroll(80, 18),
		input:            clitui.NewEditor(80, th),
		suggest:          clitui.NewSuggest(80, items, th).SetArgItems(slashArgItems(cmds)),
		picker:           clitui.NewPicker(80, th),
		approvals:        clitui.NewApprovalBar(80, th),
		toolModal:        clitui.NewToolModal(th),
		feishu:           clitui.NewFeishuPanel(th),
		cmds:             cmds,
		liveIdx:          -1,
		thinkIdx:         -1,
		lastAssistantIdx: -1,
		liveWorkAt:       -1,
		width:            80,
		height:           24,
		cwd:              cwd,
		paints:           map[string]sessionPaint{},
	}
	m.suggest = m.suggest.SetPathLister(m.workspacePathCandidates)

	if len(wantModel) > 0 {
		m.wantModel = strings.TrimSpace(wantModel[0])
	}
	if m.agentID == "" && mgr != nil && resume {
		if id, err := startCLISession(mgr, "", cwd, true, m.wantModel); err == nil {
			m.agentID = id
		} else {
			m.pushError("会话没起来：" + err.Error())
		}
	} else if m.agentID != "" && m.wantModel != "" {
		if err := applyCLIModel(mgr, m.agentID, m.wantModel); err != nil {
			m.pushError(err.Error())
		}
	} else if m.wantModel != "" {
		if _, err := lookupCLIModel(mgr, m.wantModel); err != nil {
			m.pushError(err.Error())
		}
	}

	if m.agentID == "" || mgr == nil {
		m.bannerFrame = 0
		m.cells = append(m.cells, transcriptCell{kind: cellBanner})
		m.pushSystem(m.sessionView().OpeningLine)
	} else if a, ok := mgr.Get(m.agentID); ok {
		m.syncAgentState(a, true)
		m.loadPendingApprovals()
	} else {
		m.agentID = ""
		m.pushSystem("没有这个会话。用 /resume 选择，或 /new 新建。")
	}
	m.refreshContextStats()
	m.layout()
	return m
}

func (m *cliModel) syncAgentState(a *agent.Agent, banner bool) {
	sn := a.Snapshot()
	if cur := a.EffectiveWorkDir(m.mgr); validDir(cur) {
		m.cwd = cur
		if m.mgr != nil {
			m.mgr.SetWorkDir(cur)
		}
	} else if m.cwd != "" && m.mgr != nil {
		_ = m.mgr.SetAgentWorkDir(sn.ID, m.cwd)
	}
	if banner {
		m.bannerFrame = 0
		m.cells = append(m.cells, transcriptCell{kind: cellBanner})
	}

	type storedToolOut struct {
		status string
		body   string
	}
	toolResults := make(map[string]storedToolOut)
	for _, msg := range sn.Messages {
		if msg.Role == "tool" && msg.ToolID != "" {
			st, body := parseStoredToolMsg(msg.Content)
			toolResults[msg.ToolID] = storedToolOut{status: st, body: body}
		}
	}

	var turns []llm.Message
	for _, msg := range sn.Messages {
		if msg.Role != "user" && msg.Role != "assistant" && msg.Role != "system" {
			continue
		}
		if strings.TrimSpace(msg.Content) == "" && strings.TrimSpace(msg.Reasoning) == "" && len(msg.ToolCalls) == 0 {
			continue
		}
		turns = append(turns, msg)
	}
	if omitted := len(turns) - maxInitialTranscriptMsgs; omitted > 0 {
		m.cells = append(m.cells, transcriptCell{
			kind: cellSystem,
			raw:  fmt.Sprintf("已省略更早的 %d 条可见消息以保证终端流畅（会话完整上下文仍保留在磁盘中）", omitted),
			done: true,
		})
		turns = turns[omitted:]
	}
	for _, msg := range turns {
		switch msg.Role {
		case "user":
			if agent.IsCompactSummaryContent(msg.Content) {
				// 压缩摘要已注入模型上下文；对话流里折成一行，不全文灌屏。
				m.cells = append(m.cells, transcriptCell{
					kind: cellSystem,
					raw:  fmt.Sprintf("📦 前序上下文已压缩为摘要（%d 字，已注入模型上下文）", len([]rune(msg.Content))),
					done: true,
				})
				continue
			}
			m.cells = append(m.cells, transcriptCell{kind: cellUser, role: "你", raw: msg.Content, done: true})
		case "system":
			raw := strings.TrimSpace(msg.Content)
			kind := cellSystem
			if strings.HasPrefix(raw, "运行错误") {
				kind = cellError
			}
			m.cells = append(m.cells, transcriptCell{kind: kind, raw: raw, done: true})
		case "assistant":
			reasoning := msg.Reasoning
			content := msg.Content
			if strings.TrimSpace(reasoning) == "" && strings.Contains(content, "<think>") {
				reasoning, content = splitInlineThinkTags(content)
			}
			if strings.TrimSpace(reasoning) != "" {
				m.cells = append(m.cells, transcriptCell{
					kind: cellThink,
					raw:  reasoning,
					done: true,
				})
			}
			// 直播是思考 → 正文 → 工具。倒过来切会话时，长回复会掉到视口底部，盖住后面的工具行。
			if strings.TrimSpace(content) != "" {
				m.cells = append(m.cells, transcriptCell{kind: cellAssistant, role: sn.Name, raw: content, done: true})
			}
			for _, tc := range msg.ToolCalls {
				rawIn := strings.TrimSpace(string(tc.Input))
				p, synthDiff := synthesizeInputDiff(tc.Name, rawIn)
				tr := toolResults[tc.ID]
				st := tr.status
				if st == "" {
					st = "ok"
				}
				if st != "ok" && st != "truncated" {
					synthDiff = ""
				}
				callKey := tc.ID
				if callKey == "" {
					callKey = tc.Name
				}
				m.cells = append(m.cells, transcriptCell{
					kind:   cellTool,
					callID: callKey,
					tool:   tc.Name,
					path:   p,
					input:  rawIn,
					output: tr.body,
					status: st,
					diff:   synthDiff,
					done:   true,
				})
				m.tools = append(m.tools, clitui.ToolRecord{
					CallID: callKey,
					Tool:   tc.Name,
					Path:   p,
					Status: st,
					Input:  rawIn,
					Output: tr.body,
					Diff:   synthDiff,
				})
			}
		}
	}
	m.refreshContextStats()
	m.rebuildViewport(true)
}

func parseStoredToolMsg(raw string) (status, body string) {
	s := strings.TrimSpace(raw)
	status = "ok"
	if strings.HasPrefix(s, "<tool_output") {
		if idx := strings.IndexByte(s, '>'); idx > 0 {
			head := s[:idx]
			if k := strings.Index(head, `status="`); k >= 0 {
				rest := head[k+len(`status="`):]
				if q := strings.IndexByte(rest, '"'); q >= 0 {
					status = rest[:q]
				}
			}
			s = s[idx+1:]
			s = strings.TrimSuffix(strings.TrimSpace(s), "</tool_output>")
		}
	}
	return status, strings.TrimSpace(s)
}

func splitInlineThinkTags(content string) (think, clean string) {
	var thinks []string
	rest := content
	for {
		start := strings.Index(rest, "<think>")
		if start < 0 {
			break
		}
		afterStart := rest[start+len("<think>"):]
		end := strings.Index(afterStart, "</think>")
		if end < 0 {
			thinks = append(thinks, strings.TrimSpace(afterStart))
			rest = rest[:start]
			break
		}
		if blk := strings.TrimSpace(afterStart[:end]); blk != "" {
			thinks = append(thinks, blk)
		}
		rest = rest[:start] + afterStart[end+len("</think>"):]
	}
	return strings.Join(thinks, "\n"), strings.TrimSpace(rest)
}

func synthesizeInputDiff(toolName, rawInput string) (path, diff string) {
	if rawInput == "" {
		return "", ""
	}
	var in map[string]any
	if err := json.Unmarshal([]byte(rawInput), &in); err != nil {
		return "", ""
	}
	getStr := func(keys ...string) string {
		for _, k := range keys {
			if s, ok := in[k].(string); ok && s != "" {
				return s
			}
		}
		return ""
	}
	path = strings.TrimSpace(getStr("path", "file_path"))
	switch toolName {
	case "edit_file":
		oldTxt := getStr("oldText", "old_string", "old")
		newTxt := getStr("newText", "new_string", "new")
		if oldTxt == "" && newTxt == "" {
			return path, ""
		}
		var b strings.Builder
		if oldTxt != "" {
			for _, ln := range strings.Split(strings.TrimRight(oldTxt, "\n"), "\n") {
				b.WriteString("-" + ln + "\n")
			}
		}
		if newTxt != "" {
			for _, ln := range strings.Split(strings.TrimRight(newTxt, "\n"), "\n") {
				b.WriteString("+" + ln + "\n")
			}
		}
		return path, strings.TrimRight(b.String(), "\n")
	case "apply_patch":
		patch := getStr("patch", "diff")
		if path == "" && patch != "" {
			for _, ln := range strings.Split(patch, "\n") {
				if strings.HasPrefix(ln, "*** Update File: ") {
					path = strings.TrimSpace(strings.TrimPrefix(ln, "*** Update File: "))
					break
				}
				if strings.HasPrefix(ln, "+++ b/") {
					path = strings.TrimSpace(strings.TrimPrefix(ln, "+++ b/"))
					break
				}
			}
		}
		return path, patch
	case "write_file":
		content := getStr("content")
		if content == "" {
			return path, ""
		}
		lines := strings.Split(strings.TrimRight(content, "\n"), "\n")
		var b strings.Builder
		limit := min(len(lines), 30)
		for i := 0; i < limit; i++ {
			b.WriteString("+" + lines[i] + "\n")
		}
		return path, strings.TrimRight(b.String(), "\n")
	}
	return path, ""
}

type cliStarterMsg string

func (m *cliModel) Init() tea.Cmd {
	if s := strings.TrimSpace(m.starter); s != "" {
		m.starter = ""
		return tea.Batch(cliTick(), func() tea.Msg { return cliStarterMsg(s) })
	}
	return cliTick()
}

func cliTick() tea.Cmd {
	return tea.Tick(120*time.Millisecond, func(t time.Time) tea.Msg {
		return cliTickMsg(t)
	})
}

type cliQuotaMsg struct{ text string }

// quotaCmd 隔几分钟问一次 Qoder 剩余额度。文案和桌面设置页同一条接口。
func (m *cliModel) quotaCmd() tea.Cmd {
	if m.quotaBusy || (!m.quotaAt.IsZero() && time.Since(m.quotaAt) < 5*time.Minute) {
		return nil
	}
	view := m.sessionView()
	if view.Model.Provider != "qoder" || view.Model.APIKey == "" {
		return nil
	}
	m.quotaBusy = true
	key := view.Model.APIKey
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		text, err := llm.QoderAccountStatus(ctx, key)
		if err != nil {
			text = ""
		}
		return cliQuotaMsg{text: strings.TrimSpace(text)}
	}
}

func (m *cliModel) pushSystem(text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	m.cells = append(m.cells, transcriptCell{kind: cellSystem, raw: text, done: true})
	m.rebuildViewport(true)
}

func (m *cliModel) pushError(text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	m.cells = append(m.cells, transcriptCell{kind: cellError, raw: text, done: true})
	m.rebuildViewport(true)
}

func isLiveWorkCell(c transcriptCell) bool {
	switch c.kind {
	case cellThink, cellTool, cellSubAgent:
		return true
	case cellAssistant:
		return c.role != "插话"
	default:
		return false
	}
}

func (m *cliModel) trailingLiveWorkStart() int {
	i := len(m.cells)
	for i > 0 && isLiveWorkCell(m.cells[i-1]) {
		i--
	}
	return i
}

func (m *cliModel) conversationInsertAt() int {
	if m.liveWorkAt >= 0 && m.liveWorkAt <= len(m.cells) {
		return m.liveWorkAt
	}
	return m.trailingLiveWorkStart()
}

func (m *cliModel) shiftLiveIndexes(at, n int) {
	if n == 0 {
		return
	}
	if m.liveWorkAt >= at {
		m.liveWorkAt += n
	}
	if m.thinkIdx >= at {
		m.thinkIdx += n
	}
	if m.liveIdx >= at {
		m.liveIdx += n
	}
	if m.lastAssistantIdx >= at {
		m.lastAssistantIdx += n
	}
}

func (m *cliModel) insertConversationCells(cells ...transcriptCell) {
	if len(cells) == 0 {
		return
	}
	at := m.conversationInsertAt()
	if at >= len(m.cells) {
		m.cells = append(m.cells, cells...)
		if m.liveWorkAt >= at {
			m.liveWorkAt += len(cells)
		}
		return
	}
	next := make([]transcriptCell, 0, len(m.cells)+len(cells))
	next = append(next, m.cells[:at]...)
	next = append(next, cells...)
	next = append(next, m.cells[at:]...)
	m.cells = next
	m.shiftLiveIndexes(at, len(cells))
}

func isTrailingQueuedUser(c transcriptCell) bool {
	return c.kind == cellUser && c.queued
}

func (m *cliModel) workAppendAt() int {
	i := len(m.cells)
	for i > 0 && isTrailingQueuedUser(m.cells[i-1]) {
		i--
	}
	return i
}

func (m *cliModel) appendWorkCell(c transcriptCell) int {
	at := m.workAppendAt()
	started := m.liveWorkAt < 0
	if at >= len(m.cells) {
		if started {
			m.liveWorkAt = len(m.cells)
		}
		m.cells = append(m.cells, c)
		return len(m.cells) - 1
	}
	next := make([]transcriptCell, 0, len(m.cells)+1)
	next = append(next, m.cells[:at]...)
	next = append(next, c)
	next = append(next, m.cells[at:]...)
	m.cells = next
	m.shiftLiveIndexes(at, 1)
	if started {
		m.liveWorkAt = at
	}
	return at
}

func (m *cliModel) syncWorkCellView(idx int) {
	if idx < 0 || idx >= len(m.cells) {
		return
	}
	if idx != len(m.cells)-1 {
		m.rebuildViewport(false)
		return
	}
	m.vp = m.vp.AppendItem(m.renderCellCached(idx))
}

// echoesOpenUser 判断这条用户消息是不是界面上还没结束的那一句。
// 同一句已经在末尾、后面还没有写完的回复，就是本地提交的回声，不能再加一行。
func (m *cliModel) echoesOpenUser(content string) bool {
	want := strings.TrimSpace(content)
	if want == "" {
		return true
	}
	for i := len(m.cells) - 1; i >= 0; i-- {
		if m.cells[i].kind != cellUser {
			continue
		}
		if strings.TrimSpace(m.userEchoText(m.cells[i])) != want {
			return false
		}
		for j := i + 1; j < len(m.cells); j++ {
			c := m.cells[j]
			if c.kind == cellAssistant && c.done && strings.TrimSpace(c.raw) != "" {
				return false
			}
		}
		return true
	}
	return false
}

func (m *cliModel) noteRemoteUser(content string) {
	content = strings.TrimSpace(content)
	if content == "" {
		return
	}
	m.finishLiveCells()
	m.busy = true
	if m.turnStart.IsZero() {
		m.turnStart = time.Now()
	}
	if m.phase == "" {
		m.phase = "waiting"
	}
	// 网页上发来的一句是新的一轮，接在已经画出来的内容后面。
	// 插到当前工具块前面的话，视口停在底部，这句就看不见。
	m.appendWorkCell(transcriptCell{kind: cellUser, role: "你", raw: content, done: true})
	m.liveWorkAt = len(m.cells)
	m.rebuildViewport(true)
}

// userEchoText 是这句用户消息真正发出去的正文，回声比对只能用它。
func (m *cliModel) userEchoText(c transcriptCell) string {
	if s := strings.TrimSpace(c.sent); s != "" {
		return s
	}
	return c.raw
}

func (m *cliModel) acceptQueuedUser(content string) bool {
	want := strings.TrimSpace(content)
	if want == "" {
		return false
	}
	for i := range m.cells {
		if m.cells[i].kind != cellUser || !m.cells[i].queued {
			continue
		}
		if strings.TrimSpace(m.userEchoText(m.cells[i])) != want {
			continue
		}
		m.cells[i].queued = false
		m.cells[i].cacheWidth = 0
		m.cells[i].cachedView = ""
		m.liveWorkAt = i + 1
		return true
	}
	return false
}

func (m *cliModel) hasQueuedUser() bool {
	for _, c := range m.cells {
		if c.kind == cellUser && c.queued {
			return true
		}
	}
	return false
}

func (m *cliModel) sessionStillWorking() bool {
	if m.hasQueuedUser() {
		return true
	}
	if m.mgr == nil || m.agentID == "" {
		return false
	}
	a, ok := m.mgr.Get(m.agentID)
	if !ok {
		return false
	}
	switch a.Snapshot().Status {
	case agent.StatusRunning, agent.StatusQueued, agent.StatusBlocked:
		return true
	}
	return false
}

func isStopSteerAck(text string) bool {
	s := strings.TrimSpace(text)
	s = strings.TrimPrefix(s, "插话：")
	return strings.HasPrefix(s, "已停止当前这一轮") || strings.HasPrefix(s, "已停止当前工作和相关子会话")
}

func (m *cliModel) pushSteerAck(text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	at := m.conversationInsertAt()
	if at > 0 && m.cells[at-1].kind == cellSystem && m.cells[at-1].raw == text {
		return
	}
	m.insertConversationCells(transcriptCell{kind: cellSystem, raw: text, done: true})
	m.rebuildViewport(true)
}

func (m *cliModel) plainTranscript() string {
	var b strings.Builder
	for _, c := range m.cells {
		switch c.kind {
		case cellBanner:
			info := m.currentBannerInfo()
			fmt.Fprintf(&b, "[欢迎] %s  %s\n", info.WorkDir, info.Model)
		case cellUser:
			fmt.Fprintf(&b, "你\n%s\n", visibleUserTranscript(c.raw))
		case cellAssistant, cellSystem:
			fmt.Fprintf(&b, "%s\n", c.raw)
		case cellThink:
			fmt.Fprintf(&b, "[思考] %s\n", c.raw)
		case cellError:
			fmt.Fprintf(&b, "错误：%s\n", c.raw)
		case cellTool:
			fmt.Fprintf(&b, "→ %s %s %s\n", c.tool, c.title, c.status)
		}
	}
	return b.String()
}

func (m *cliModel) renderCell(c transcriptCell) string {
	w := max(16, m.paintWidth()-4)
	switch c.kind {
	case cellBanner:
		return clitui.RenderBanner(m.currentBannerInfo(), m.width, m.bannerFrame, m.theme)

	case cellSystem:
		bar := m.theme.Border.Render("│ ")
		var lines []string
		for _, ln := range strings.Split(c.raw, "\n") {
			for _, seg := range clitui.WrapPlain(ln, w) {
				lines = append(lines, bar+m.theme.Muted.Render(seg))
			}
		}
		return strings.Join(lines, "\n")

	case cellError:
		bar := m.theme.Err.Render("▎ ")
		var lines []string
		for _, ln := range strings.Split(friendlyCLIError(c.raw), "\n") {
			for _, seg := range clitui.WrapPlain(ln, w) {
				if strings.HasPrefix(ln, "提示：") {
					lines = append(lines, bar+m.theme.Warn.Render(seg))
				} else {
					lines = append(lines, bar+m.theme.Err.Render(seg))
				}
			}
		}
		return strings.Join(lines, "\n")

	case cellUser:
		// 用户消息用整块底色，像聊天里自己发出去的气泡：助手的话是白底正文，
		// 用户的话是铺满宽度的一块色块。区分靠「块」而不是靠“换个颜色”，
		// 色弱、16 色、录屏降采样下同样分得开（做法参考 pi 的 userMessageBg）。
		style := m.theme.UserBg
		label := m.theme.UserRole.Render("你")
		segs := func(seg string) string { return seg }
		if c.queued {
			// 排队中的消息整块压暗：底色透一阶，正文和标题都走 Muted。
			// 不能只靠底色变浅，暗色主题下两阶背景几乎看不出差别。
			style = m.theme.UserBgDim
			label = m.theme.Muted.Render("你")
			segs = func(seg string) string { return m.theme.Muted.Render(seg) }
		}
		inner := max(8, m.paintWidth()-4)
		body := []string{label}
		rawLines := strings.Split(visibleUserTranscript(c.raw), "\n")
		folded := rawLines
		if len(rawLines) > 10 {
			folded = append(append([]string{}, rawLines[:4]...), fmt.Sprintf("后面还有 %d 行，先收起来了", len(rawLines)-4))
		}
		for _, ln := range folded {
			for _, seg := range clitui.WrapPlain(ln, inner) {
				body = append(body, segs(seg))
			}
		}
		// Width 是内容宽，左右 padding 各 1。总宽停在 paintWidth，最后一列留给终端擦行。
		return style.Width(max(10, m.paintWidth()-2)).Padding(0, 1, 0, 1).Render(strings.Join(body, "\n"))

	case cellThink:
		return m.renderThinkCell(c, w)

	case cellAssistant:
		role := c.role
		if role == "" {
			role = m.currentAgentName()
		}
		state := ""
		if !c.done {
			state = " " + m.theme.Accent.Render(spinFrames[m.spin%len(spinFrames)])
		}
		// 助手消息：圆点 + 角色名，正文不缩进（工具块才缩两格），也不用竖条。
		// 和用户消息的整块底色形成两种完全不同的形状：块 vs 白底。
		head := m.theme.AgentRole.Render("⏺ ") + m.theme.AgentRole.Render(role) + state
		body := clitui.RenderMarkdown(c.raw, w, m.theme)
		if body == "" && !c.done {
			body = m.theme.Muted.Render("正在生成…")
		}
		return head + "\n" + body

	case cellTool:
		return m.renderToolCell(c, w)

	case cellSubAgent:
		return m.renderSubAgentCell(c, w)
	}
	return c.raw
}

func (m *cliModel) renderSubAgentCell(c transcriptCell, w int) string {
	running, okCnt, errCnt := 0, 0, 0
	for _, it := range c.subAgents {
		switch it.Status {
		case "running", "":
			running++
		case "ok":
			okCnt++
		default:
			errCnt++
		}
	}
	headIcon := m.theme.Accent.Render(spinFrames[m.spin%len(spinFrames)])
	statusSummary := fmt.Sprintf("%d 运行中", running)
	if running == 0 {
		if errCnt > 0 {
			headIcon = m.theme.Warn.Render("⏺")
			statusSummary = fmt.Sprintf("完成 %d · 失败 %d", okCnt, errCnt)
		} else {
			headIcon = m.theme.Ok.Render("⏺")
			statusSummary = fmt.Sprintf("全部完成 (%d)", okCnt)
		}
	} else if okCnt+errCnt > 0 {
		statusSummary = fmt.Sprintf("%d 运行中 · %d 已完成", running, okCnt+errCnt)
	}
	dur := c.duration
	if !c.done && !c.started.IsZero() {
		dur = time.Since(c.started)
	}
	durPart := ""
	if dur >= 100*time.Millisecond {
		durPart = " · " + humanDuration(dur)
	}

	var rows []string
	rows = append(rows, fmt.Sprintf("  %s %s %s",
		headIcon,
		m.theme.ToolName.Render("子智能体协作"),
		m.theme.Muted.Render("("+statusSummary+durPart+")"),
	))

	for i, it := range c.subAgents {
		branch := "├─"
		if i == len(c.subAgents)-1 {
			branch = "└─"
		}
		var stIcon string
		switch it.Status {
		case "running", "":
			stIcon = m.theme.Accent.Render(spinFrames[(m.spin+i)%len(spinFrames)])
		case "ok":
			stIcon = m.theme.Ok.Render("✓")
		default:
			stIcon = m.theme.Err.Render("✗")
		}
		meta := ""
		if l := subAgentModeLabel(it); l != "" {
			meta = " [" + l + "]"
		}
		detail := it.Activity
		if it.Status != "running" && it.Status != "" && it.Summary != "" {
			detail = it.Summary
		}
		if detail == "" {
			detail = "等待调度…"
		}
		durItem := ""
		if it.Duration > 0 {
			durItem = " (" + humanDuration(it.Duration) + ")"
		}
		if it.PromptTokens > 0 {
			cache := ""
			if it.CachedTokens > 0 {
				cache = fmt.Sprintf(" R%d%%", it.CachedTokens*100/it.PromptTokens)
			}
			durItem += fmt.Sprintf(" · %d轮 ↑%s%s", it.Turns, formatCompactTokens(it.PromptTokens), cache)
		}
		namePart := m.theme.AgentRole.Render(clitui.FitWidth(it.Name, 22)) + m.theme.Muted.Render(meta)
		detailStyle := m.theme.Muted
		if it.Status == "error" {
			detailStyle = m.theme.Err
		} else if it.Status == "running" || it.Status == "" {
			detailStyle = m.theme.Text
		}
		// 宽度按实际前缀算，不再拍一个 w-28：名字一长（子智能体名字经常很长），
		// 估计值就不够用，活动描述和轮数会被挤成一堆甚至顶出去。
		durPart := m.theme.Muted.Render(durItem)
		prefix := "    " + m.theme.Border.Render(branch) + " " + stIcon + " " + namePart + "  "
		maxDetail := max(10, w-lipgloss.Width(prefix)-lipgloss.Width(durPart)-1)
		rows = append(rows, prefix+detailStyle.Render(clitui.FitWidth(detail, maxDetail))+durPart)
	}
	return strings.Join(rows, "\n")
}

func (m *cliModel) renderThinkCell(c transcriptCell, w int) string {
	var wrapped []string
	for _, ln := range strings.Split(strings.TrimSpace(c.raw), "\n") {
		ln = strings.TrimSpace(ln)
		if ln == "" {
			continue
		}
		wrapped = append(wrapped, clitui.WrapPlain(ln, max(16, w-4))...)
	}
	dur := c.duration
	if !c.done && !c.started.IsZero() {
		dur = time.Since(c.started)
	}
	durTag := ""
	if dur >= 100*time.Millisecond {
		durTag = " " + humanDuration(dur)
	}

	if !c.done {
		head := fmt.Sprintf("  %s 思考中%s", spinFrames[m.spin%len(spinFrames)], durTag)
		if len(wrapped) > 0 {
			head += fmt.Sprintf(" · 共 %d 行（Ctrl+T 展开全文）", len(wrapped))
		}
		if !m.expandThink {
			return m.theme.ThinkBar.Render(head)
		}
		lines := []string{m.theme.ThinkBar.Render(head)}
		bar := m.theme.ThinkBar.Render("    │ ")
		for _, ln := range wrapped {
			lines = append(lines, bar+m.theme.ThinkText.Render(ln))
		}
		return strings.Join(lines, "\n")
	}

	if !m.expandThink {
		head := fmt.Sprintf("  💭 已思考%s（%d 行 · Ctrl+T 展开）", durTag, max(1, len(wrapped)))
		return m.theme.ThinkBar.Render(head)
	}

	head := fmt.Sprintf("  💭 思考过程%s（%d 行 · Ctrl+T 收起）", durTag, len(wrapped))
	lines := []string{m.theme.ThinkBar.Render(head)}
	bar := m.theme.ThinkBar.Render("    │ ")
	for _, ln := range wrapped {
		lines = append(lines, bar+m.theme.ThinkText.Render(ln))
	}
	return strings.Join(lines, "\n")
}

func liveOutputTail(s string, n int) string {
	s = strings.TrimRight(s, "\n")
	if s == "" || n <= 0 {
		return ""
	}
	lines := strings.Split(s, "\n")
	if len(lines) <= n {
		return strings.Join(lines, "\n")
	}
	return strings.Join(lines[len(lines)-n:], "\n")
}

func (m *cliModel) renderToolCell(c transcriptCell, w int) string {
	icon := m.theme.Accent.Render(spinFrames[m.spin%len(spinFrames)])
	if c.done {
		switch c.status {
		case "", "ok", "truncated":
			icon = m.theme.Ok.Render("⏺")
		case "cancelled":
			icon = m.theme.Warn.Render("⊘")
		default:
			icon = m.theme.Err.Render("✗")
		}
	}
	verb, target := semanticToolCall(c.tool, c.path, c.title, c.input)
	// 先把行尾的固定段拼出来：时长、子任务署名。它们短、含义确定，
	// 不该为了迁就中间那串参数被挤掉。
	tail := ""
	if !c.done && !c.started.IsZero() {
		if el := time.Since(c.started); el >= 200*time.Millisecond {
			tail += "  " + m.theme.Muted.Render(humanDuration(el))
		}
	} else if c.done && c.duration > 0 {
		tail += "  " + m.theme.Muted.Render(humanDuration(c.duration))
	}
	if c.via != "" {
		tail += "  " + m.theme.Muted.Render("· 子任务 "+c.via)
	}

	hend := "  " + icon + " " + m.theme.ToolName.Render(verb)

	// 结果摘要的宽度先留出来。以前这里是 target 先贪完，摘要只剩两三个
	// 字符——屏幕上就是「886ms Id …」这种看不懂的半截尾巴。倒过来算：
	// 摘要能放进一行就给它整块位置，放不进才退化成省略号，而不是被切剩。
	var outcome string
	if c.done {
		outcome = summarizeToolOutcome(c)
	}
	reserve := 0
	if outcome != "" {
		reserve = min(lipgloss.Width(outcome), 36) + 3 // " · " + 摘要
	}
	targetBudget := w - lipgloss.Width(hend) - lipgloss.Width(tail) - reserve - 1

	line := hend
	if target != "" {
		switch {
		case targetBudget >= 8:
			line += " " + m.theme.Text.Render(clitui.FitWidth(target, targetBudget))
		case targetBudget >= 3 && lipgloss.Width(target) > targetBudget:
			// 只剩几格时宁可写一个省略号，也不要两个字的碎片：
			// 「…」至少说明“还有东西被省了”，碎片只会让人以为是原文。
			line += " " + m.theme.Text.Render("…")
		}
	}
	line += tail
	if outcome != "" {
		if remain := w - lipgloss.Width(line) - 5; remain >= 6 {
			line += " · " + m.theme.Muted.Render(clitui.FitWidth(outcome, remain))
		}
	}
	// 行内 diff 预览只留很短一截：内容靠行号和 +/- 表达（已经不挂竖条、
	// 不铺底色），不再是一屏色墙；完整改动按 Ctrl+O。
	if c.done && strings.TrimSpace(c.diff) != "" {
		const diffPreviewLines = 6
		rows := clitui.RenderDiffRows(c.diff, max(12, w-4), diffPreviewLines, "   ", "…（还有 %d 行，Ctrl+O 看完整改动）", false, m.theme)
		for _, row := range rows {
			line += "\n" + row
		}
	}

	return line
}

func semanticToolCall(toolName, path, title, rawInput string) (verb, target string) {
	var in map[string]any
	if rawInput != "" {
		_ = json.Unmarshal([]byte(rawInput), &in)
	}
	getStr := func(keys ...string) string {
		for _, k := range keys {
			if s, ok := in[k].(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
		return ""
	}
	switch toolName {
	case "read_file":
		p := path
		if p == "" {
			p = getStr("path", "file_path")
		}
		return "Read", p
	case "grep":
		pat := getStr("pattern")
		scope := getStr("path")
		if pat != "" && scope != "" {
			return "Search", fmt.Sprintf("%q in %s", pat, scope)
		}
		if pat != "" {
			return "Search", fmt.Sprintf("%q", pat)
		}
		return "Search", firstLine(title)
	case "glob":
		pat := getStr("pattern")
		if pat != "" {
			return "Glob", pat
		}
		return "Glob", firstLine(title)
	case "repo_map":
		p := getStr("path")
		if p == "" {
			p = "."
		}
		return "RepoMap", p
	case "edit_file":
		if path != "" {
			return "Edit", path
		}
		return "Edit", getStr("path", "file_path")
	case "write_file":
		if path != "" {
			return "Write", path
		}
		return "Write", getStr("path", "file_path")
	case "apply_patch":
		if path != "" {
			return "Patch", path
		}
		return "Patch", firstLine(title)
	case "bash":
		cmd := getStr("command", "cmd")
		if cmd == "" {
			cmd = strings.TrimPrefix(firstLine(title), "bash ")
		}
		return "Bash", firstLine(cmd)
	case "create_agent":
		name := getStr("name")
		task := getStr("task", "role")
		if name != "" && task != "" {
			return "创建子智能体", name + " · " + firstLine(task)
		}
		if name != "" {
			return "创建子智能体", name
		}
		return "创建子智能体", firstLine(title)
	case "ask_agent":
		name := getStr("name")
		task := getStr("task")
		if name != "" && task != "" {
			return "询问子智能体", name + " · " + firstLine(task)
		}
		if name != "" {
			return "询问子智能体", name
		}
		return "询问子智能体", firstLine(title)
	case "verify":
		cmd := getStr("cmd", "scope")
		if cmd == "" {
			cmd = "project checks"
		}
		return "Verify", firstLine(cmd)
	case "web_search":
		q := getStr("query", "q")
		return "联网搜索", firstLine(q)
	case "web_fetch":
		u := getStr("url")
		return "抓网页", firstLine(u)
	case "web":
		op := getStr("op")
		u := getStr("url", "ref")
		return "Web", strings.TrimSpace(op + " " + u)
	default:
		t := path
		if t == "" && title != "" && title != toolName {
			t = strings.TrimSpace(strings.TrimPrefix(firstLine(title), toolName))
		}
		return toolName, t
	}
}

func summarizeToolOutcome(c transcriptCell) string {
	out := strings.TrimSpace(c.output)
	if c.status != "" && c.status != "ok" && c.status != "truncated" {
		if out != "" {
			return c.status + ": " + firstLine(out)
		}
		return c.status
	}
	switch c.tool {
	case "read_file":
		if out == "" {
			return "已读取文件"
		}
		lines := strings.Count(out, "\n") + 1
		if c.trunc {
			return fmt.Sprintf("读取 %d 行（已截断，Ctrl+O 看全文）", lines)
		}
		return fmt.Sprintf("读取 %d 行", lines)
	case "grep":
		if out == "" || out == "(no matches)" {
			return "0 处命中"
		}
		body := out
		if i := strings.Index(body, "\n范围："); i >= 0 {
			body = body[:i]
		}
		lines := strings.Split(strings.TrimSpace(body), "\n")
		hits := len(lines)
		if strings.Contains(out, "完整：否") {
			return fmt.Sprintf("命中 %d+ 处（已达上限）", max(1, hits))
		}
		return fmt.Sprintf("命中 %d 处", hits)
	case "glob":
		if out == "" || out == "(no matches)" {
			return "0 个文件"
		}
		body := out
		if i := strings.Index(body, "\n范围："); i >= 0 {
			body = body[:i]
		}
		lines := strings.Split(strings.TrimSpace(body), "\n")
		cnt := len(lines)
		if strings.Contains(out, "完整：否") {
			return fmt.Sprintf("匹配 %d+ 个文件", max(1, cnt))
		}
		return fmt.Sprintf("匹配 %d 个文件", cnt)
	case "edit_file", "write_file", "apply_patch":
		if c.diff != "" {
			add, del := 0, 0
			for _, ln := range strings.Split(c.diff, "\n") {
				if strings.HasPrefix(ln, "+") && !strings.HasPrefix(ln, "+++") {
					add++
				} else if strings.HasPrefix(ln, "-") && !strings.HasPrefix(ln, "---") {
					del++
				}
			}
			return fmt.Sprintf("变更 +%d -%d 行", add, del)
		}
		if out != "" {
			return firstLine(out)
		}
		return "已写入"
	case "bash", "verify":
		code := 0
		if c.exitCode != nil {
			code = *c.exitCode
		}
		if out == "" {
			return fmt.Sprintf("exit %d", code)
		}
		lines := strings.Count(out, "\n") + 1
		if lines == 1 {
			return firstLine(out)
		}
		return fmt.Sprintf("%s（共 %d 行，Ctrl+O 详情）", firstLine(out), lines)
	default:
		if out != "" {
			return firstLine(out)
		}
		return ""
	}
}

func (m *cliModel) renderCellCached(idx int) string {
	c := &m.cells[idx]
	if c.done && c.cacheWidth == m.width && c.cachedView != "" {
		return c.cachedView
	}
	out := m.renderCell(*c)
	if c.done {
		c.cacheWidth = m.width
		c.cachedView = out
	} else {
		c.cacheWidth = 0
		c.cachedView = ""
	}
	return out
}

// maxLiveCells 是内存里保留的 cell 上限。长任务跑几个小时会累积上千个
// cell，每个都带着原文和渲染缓存；不设上限进程只会一路涨。
//
// 超出的部分不是丢掉，而是折叠成一条摘要——用户仍然知道「前面还有内容」，
// 只是不再逐条渲染。要回看完整历史走 /export 或 /resume。
const maxLiveCells = 600

// trimCells 把过老的 cell 折成一条提示，控制内存和每帧遍历量。
//
// 只折叠已经结束的：正在流式的 cell 被折掉就等于回答消失了。
func (m *cliModel) trimCells() {
	if len(m.cells) <= maxLiveCells {
		return
	}
	keep := maxLiveCells * 3 / 4
	cut := len(m.cells) - keep
	// 从后往前找切点意义不大；直接确认 cut 之前的都已经结束。
	for cut > 0 && !m.cells[cut].done {
		cut--
	}
	if cut <= 0 {
		return
	}
	dropped := cut
	folded := transcriptCell{
		kind: cellSystem,
		raw:  fmt.Sprintf("（更早的 %d 条记录已折叠以控制内存。要看完整历史用 /export 导出，或在会话里 /resume 重开）", dropped),
		done: true,
	}
	rest := append([]transcriptCell{folded}, m.cells[cut:]...)
	m.cells = rest
	// 所有这些索引都跟着细胞一起挪了，全部重算。
	m.liveIdx = -1
	m.thinkIdx = -1
	m.lastAssistantIdx = -1
	m.liveWorkAt = -1
}

// rebuildViewport 重绘输出区。scrollBottom 为 true 时强制跳到最新（用户发送、
// 切换会话、斜杠结果等明确的“看最新”动作）。流式/工具/子任务更新必须传 false：
// VScroll 只在用户本来就贴底跟随时报底，上翻后不会被拽回去。
func (m *cliModel) rebuildViewport(scrollBottom bool) {
	m.trimCells()
	rendered := make([]string, 0, len(m.cells))
	for i := range m.cells {
		rendered = append(rendered, m.renderCellCached(i))
	}
	m.lastRenderW = m.paintWidth()
	m.vp = m.vp.SetItems(rendered)
	if scrollBottom {
		m.vp = m.vp.GotoBottom()
	}
}

func (m *cliModel) refreshActiveCells() {
	if m.lastRenderW != m.paintWidth() || m.vp.ItemCount() != len(m.cells) {
		m.rebuildViewport(false)
		return
	}
	for i := range m.cells {
		if !m.cells[i].done {
			m.vp = m.vp.ReplaceItem(i, m.renderCellCached(i))
		}
	}
}

func (m *cliModel) layout() {
	// m.width/m.height 只由 tea.WindowSizeMsg 写入，就是终端真实尺寸。
	// 这里过去把小于下限的值写回 m.width/m.height，等于把「渲染用的最小尺寸」
	// 冒充成「终端尺寸」：终端只有 15 列时 m.width 被抬到 20，
	// 子组件按 20 列排版、终端只有 15 列，每行都超出后自己折行，
	// 屏幕行数于是比 m.height 多，底部状态栏被顶出去。
	// 钳制只对子组件有意义，留在局部变里。
	// 子组件按可画宽度排，不抬到 20。抬高后每行都比终端宽，出口再裁就会把色块裁断。
	w := m.paintWidth()
	h := max(8, m.height)
	m.input = m.input.SetWidth(w)
	m.suggest = m.suggest.SetWidth(w)
	m.picker = m.picker.SetWidth(w)
	m.approvals = m.approvals.SetWidth(w)

	// 状态栏现在可能不止一行（宽度不够就折行，而不是把段丢掉），
	// 所以高度必须实算。写死 1 的话，折成两行时会多占一行，
	// finishFrame 从顶部裁——用户看到的就是对话被凭空吃掉一行。
	statusH := m.statusHeight()
	hintH := 0
	if m.hintVisible() {
		hintH = 1
	}
	if m.toolModal.Open() {
		modalH := max(4, h-statusH)
		m.toolModal = m.toolModal.Sync(m.tools, w, modalH)
		return
	}
	if m.feishu.Open() {
		modalH := max(4, h-statusH)
		m.feishu.Resize(w, modalH)
		return
	}

	activityH := 0
	if m.busy || m.backgroundLine() != "" {
		// 活动行 / 背景行各占 1 行，上面再留 1 行空；两行都要从视口里扣。
		// 不扣的话整屏会多出一行，finishFrame 从顶部裁，用户看到的是内容被凭空吃掉。
		activityH = 2
	}
	tabH := m.sessionTabBarHeight()
	draftImgH := m.draftImagesHeight()
	noticeH := m.prominentNoticeHeight()

	inputH := m.input.Height()
	overlayH := m.suggest.Height()
	if m.approvals.Active() {
		overlayH = m.approvals.Height()
	} else if m.picker.Active() {
		overlayH = m.picker.Height()
	}
	maxBottom := h - statusH - hintH - activityH - tabH - draftImgH - noticeH - 2
	if inputH+overlayH > maxBottom {
		overlayH = max(0, maxBottom-inputH)
	}
	vpH := max(1, h-statusH-hintH-activityH-tabH-draftImgH-noticeH-inputH-overlayH)
	m.inputTop = tabH + vpH + activityH + overlayH + draftImgH + noticeH
	if m.lastRenderW != w || m.vp.ItemCount() != len(m.cells) {
		m.rebuildViewport(false)
	}
	m.vp = m.vp.SetSize(w, vpH)
}

// viewportOriginY 是对话视口在整屏里的起始行。鼠标事件是屏幕坐标，
// 交给 VScroll 前要减掉顶部标签栏，否则划选会落到下一行，甚至变成「已选中 0 字」。
func (m *cliModel) viewportOriginY() int {
	bar := m.sessionTabBar()
	if bar == "" {
		return 0
	}
	return strings.Count(bar, "\n") + 1
}

func (m *cliModel) clickInput(msg tea.MouseMsg) bool {
	if msg.Action != tea.MouseActionPress || msg.Button != tea.MouseButtonLeft {
		return false
	}
	y := msg.Y - m.inputTop
	if y < 0 || y >= m.input.Height() {
		return false
	}
	m.input = m.input.Click(msg.X, y)
	return true
}

func (m *cliModel) mouseInViewport(msg tea.MouseMsg) tea.MouseMsg {
	msg.Y -= m.viewportOriginY()
	return msg
}

func (m *cliModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.layout()
		return m, nil
	case cliQuotaMsg:
		m.quotaBusy = false
		m.quotaAt = time.Now()
		m.quotaText = msg.text
		return m, nil
	case cliTickMsg:
		dirty := false
		if m.bannerFrame < clitui.BannerMaxFrame {
			m.bannerFrame++
			if m.bannerFrame >= clitui.BannerMaxFrame {
				m.settleBanner()
			} else {
				dirty = true
			}
		}
		if m.busy {
			m.spin++
			dirty = true
		}
		if m.copyNotice != "" && time.Now().After(m.copyNoticeUntil) {
			m.copyNotice = ""
		}
		if cw := m.crossWriteStatus(); cw != m.crossWriteNotice {
			m.crossWriteNotice = cw
			dirty = true
		}
		if dirty {
			m.refreshActiveCells()
		}
		if cmd := m.quotaCmd(); cmd != nil {
			return m, tea.Batch(cliTick(), cmd)
		}
		return m, cliTick()
	case clitui.SelectionCopiedMsg:
		if strings.TrimSpace(msg.Text) != "" {
			if err := copyToClipboardWithOSC52(msg.Text); err != nil {
				m.copyNotice = "复制失败: " + firstLine(err.Error())
			} else {
				m.copyNotice = fmt.Sprintf("✓ 已复制 (%d 字)", utf8.RuneCountInString(msg.Text))
			}
			m.copyNoticeUntil = time.Now().Add(3 * time.Second)
		}
		return m, nil
	case cliBangOutputMsg:
		m.onBangOutput(msg)
		m.layout()
		return m, nil
	case cliBangResultMsg:
		m.onBangResult(msg)
		return m, nil
	case cliCompactProgressMsg:
		m.onCompactProgress(msg)
		return m, nil
	case cliCompactDoneMsg:
		m.onCompactDone(msg)
		return m, nil
	case cliQoderLoginMsg:
		m.busy = m.sessionStillWorking()
		m.prepHint = ""
		if msg.err != nil {
			m.pushError(friendlyCLIError(msg.err.Error()))
		} else {
			m.pushSystem(m.saveQoderLogin(msg.cfg))
		}
		m.layout()
		return m, nil
	case cliFeishuDoneMsg:
		m.busy = m.sessionStillWorking()
		m.prepHint = ""
		if msg.err != nil {
			m.pushError("飞书登录失败：" + msg.err.Error())
		} else {
			m.pushSystem(msg.text)
		}
		m.layout()
		return m, nil
	case cliMsg:
		m.onEvent(msg)
		m.layout()
		return m, nil
	case cliTurnDone:
		m.finishLiveCells()
		m.busy = m.sessionStillWorking()
		m.liveWorkAt = -1
		m.refreshContextStats()
		if msg.err != nil && msg.err.Error() != m.lastErr {
			m.lastErr = msg.err.Error()
			m.pushError(msg.err.Error())
		}
		m.layout()
		return m, nil
	case cliStarterMsg:
		return m.submit(string(msg))
	case clitui.SubmitMsg:
		line := strings.TrimSpace(m.input.Value())
		m.input = m.input.PushHistory(line).Reset()
		m.pasteBurstChars = 0
		m.suggest = m.suggest.Close()
		m.layout()
		return m.submit(line)
	case tea.MouseMsg:
		// 覆盖层优先：面板开着时滚轮、点击都属于面板，
		// 不能穿到底下去动主会话的 transcript。
		if m.feishu.HandleMouse(msg) {
			m.layout()
			return m, nil
		}
		if m.toolModal.Open() {
			return m, nil
		}
		if m.handleDraftAttachmentMouse(msg) {
			return m, nil
		}
		if m.clickInput(msg) {
			m.layout()
			return m, nil
		}
		// 点击顶部会话标签直接切换（不用输命令）。
		if msg.Action == tea.MouseActionPress && msg.Button == tea.MouseButtonLeft && msg.Y < m.viewportOriginY() {
			if tab, ok := m.tabAtX(msg.X); ok && m.mgr != nil && tab.ID != m.agentID {
				if a, ok := m.mgr.Get(tab.ID); ok {
					m.pushSystem(m.switchToAgent(a))
					m.layout()
				}
				return m, nil
			}
		}
		var cmd tea.Cmd
		m.vp, cmd = m.vp.Update(m.mouseInViewport(msg))
		return m, cmd
	case tea.KeyMsg:
		return m.onKey(msg)
	}
	return m, nil
}

func (m *cliModel) finishLiveCells() {
	if m.thinkIdx >= 0 && m.thinkIdx < len(m.cells) {
		c := &m.cells[m.thinkIdx]
		if !c.done && !c.started.IsZero() && c.duration <= 0 {
			c.duration = time.Since(c.started)
		}
		c.done = true
		c.cacheWidth = 0
		c.cachedView = ""
	}
	if m.liveIdx >= 0 && m.liveIdx < len(m.cells) {
		m.cells[m.liveIdx].done = true
		m.cells[m.liveIdx].cacheWidth = 0
		m.cells[m.liveIdx].cachedView = ""
		m.lastAssistantIdx = m.liveIdx
	}
	m.thinkIdx = -1
	m.liveIdx = -1
	m.rebuildViewport(false)
}

// absorbDuplicateAssistant 吃掉同一轮里重复的最终 agent.message。
// 流式输出收进 live cell 后，cliTurnDone 可能先把 liveIdx 清掉，随后到达的
// 终局消息若再追加思考+正文，就会在「主对话」里看到两份相同回复。

func (m *cliModel) currentTurnAssistantIdx() int {
	lastUser := -1
	for i, c := range m.cells {
		if c.kind == cellUser {
			lastUser = i
		}
	}
	if m.liveIdx > lastUser && m.liveIdx < len(m.cells) && m.cells[m.liveIdx].kind == cellAssistant && m.cells[m.liveIdx].role != "插话" {
		return m.liveIdx
	}
	if m.lastAssistantIdx > lastUser && m.lastAssistantIdx < len(m.cells) && m.cells[m.lastAssistantIdx].kind == cellAssistant && m.cells[m.lastAssistantIdx].role != "插话" {
		return m.lastAssistantIdx
	}
	for i := len(m.cells) - 1; i > lastUser; i-- {
		if m.cells[i].kind == cellAssistant && m.cells[i].role != "插话" {
			return i
		}
	}
	return -1
}

func (m *cliModel) absorbDuplicateAssistant(content string) bool {
	want := strings.TrimSpace(content)
	if want == "" {
		return false
	}
	idx := m.currentTurnAssistantIdx()
	if idx < 0 {
		return false
	}
	have := strings.TrimSpace(m.cells[idx].raw)
	if have == "" {
		return false
	}
	if have != want && !strings.HasPrefix(want, have) && !strings.HasPrefix(have, want) {
		return false
	}
	if want != have {
		m.cells[idx].raw = content
	}
	m.cells[idx].done = true
	m.cells[idx].cacheWidth = 0
	m.cells[idx].cachedView = ""
	m.lastAssistantIdx = idx
	if m.liveIdx == idx {
		m.liveIdx = -1
	}
	m.rebuildViewport(false)
	return true
}

func (m *cliModel) cmdPlugins(arg string) string {
	arg = strings.TrimSpace(arg)
	if arg == "reload" {
		if err := m.reloadPlugins(); err != nil {
			return fmt.Sprintf("插件已重载（共 %d 个），部分清单有告警：%v", len(m.plugins.List()), err)
		}
		return fmt.Sprintf("已重新扫描并加载 %d 个插件（%d 条自定义 / 指令）", len(m.plugins.List()), len(m.plugins.Commands()))
	}
	if strings.HasPrefix(arg, "init ") || arg == "init" {
		name := strings.TrimSpace(strings.TrimPrefix(arg, "init"))
		if name == "" {
			return "用法：/plugins init <插件名>（例如 /plugins init git-check）"
		}
		dir, err := plugin.InitScaffold(m.cwd, name)
		if err != nil {
			return "创建插件脚手架失败：" + err.Error()
		}
		_ = m.reloadPlugins()
		return fmt.Sprintf("已生成插件脚手架：%s\n现在可以直接输入 /%s 测试，或编辑 plugin.json 与 bin/run.sh 扩展功能。", shortPath(dir), strings.TrimPrefix(name, "/"))
	}

	if m.plugins == nil || len(m.plugins.List()) == 0 {
		return fmt.Sprintf("当前未加载任何外部插件。\n  全局目录：%s\n  项目目录：%s\n  快速新建：输入 /plugins init my-plugin 一键生成可执行插件模板",
			shortPath(plugin.DefaultGlobalDir()), shortPath(plugin.WorkspacePluginDir(m.cwd)))
	}
	var b strings.Builder
	b.WriteString("已加载插件\n")
	for i, lp := range m.plugins.List() {
		ver := lp.Manifest.Version
		if ver == "" {
			ver = "dev"
		}
		fmt.Fprintf(&b, "  %d  %-16s v%-8s [%s]  %d 命令 / %d 工具  %s\n",
			i+1, lp.Manifest.Name, ver, lp.Scope, len(lp.Manifest.Commands), len(lp.Manifest.Tools), lp.Manifest.Description)
	}
	b.WriteString("用法：/plugins reload 热重载 · /plugins init <名> 新建插件模板")
	return b.String()
}

func (m *cliModel) cmdAddDir(arg string) string {
	if m.mgr == nil || m.agentID == "" {
		return "还没有当前会话"
	}
	a, ok := m.mgr.Get(m.agentID)
	if !ok {
		return "会话不在了"
	}
	arg = strings.TrimSpace(arg)
	cur := a.EffectiveExtraDirs()
	if arg == "" {
		if len(cur) == 0 {
			return "附加工作区根：无（用法：/add-dir <目录> 添加，/add-dir clear 清空）"
		}
		var b strings.Builder
		b.WriteString("附加工作区根\n")
		for i, d := range cur {
			fmt.Fprintf(&b, "  %d  %s\n", i+1, shortPath(d))
		}
		return strings.TrimRight(b.String(), "\n")
	}
	if arg == "clear" || arg == "-" {
		if err := m.mgr.SetAgentExtraDirs(m.agentID, nil); err != nil {
			return err.Error()
		}
		return "已清空附加工作区根"
	}
	if strings.HasPrefix(arg, "-") {
		abs, err := expandUserPath(strings.TrimSpace(strings.TrimPrefix(arg, "-")))
		if err != nil {
			return err.Error()
		}
		var next []string
		for _, d := range cur {
			if d != abs {
				next = append(next, d)
			}
		}
		if err := m.mgr.SetAgentExtraDirs(m.agentID, next); err != nil {
			return err.Error()
		}
		return "已移除 " + shortPath(abs)
	}
	abs, err := expandUserPath(arg)
	if err != nil {
		return "路径不对：" + err.Error()
	}
	next := append(cur, abs)
	if err := m.mgr.SetAgentExtraDirs(m.agentID, next); err != nil {
		return err.Error()
	}
	return "已添加工作区根 " + shortPath(abs)
}

func (m *cliModel) cmdMode(arg string) string {
	if m.mgr == nil || m.mgr.Approvals() == nil {
		return "当前未启用审批中心"
	}
	arg = strings.ToLower(strings.TrimSpace(arg))
	if arg == "" {
		cur := m.currentPermissionMode()
		return fmt.Sprintf("当前审批模式：%s。%s（可选 ask / auto / full / readonly / plan）", cur, permissionModeNotice(cur))
	}
	switch arg {
	case "ask", "auto", "readonly", "full", "plan":
		next := approval.ParseMode(arg)
		m.applyPermissionMode(next)
		m.showPermissionModeNotice(next)
		return permissionModeNotice(next)
	default:
		return "未知审批模式：" + arg + "（可选 ask / auto / full / readonly / plan）"
	}
}

func (m *cliModel) cmdCopy(arg string) string {
	var last string
	for i := len(m.cells) - 1; i >= 0; i-- {
		if m.cells[i].kind == cellAssistant && strings.TrimSpace(m.cells[i].raw) != "" {
			last = m.cells[i].raw
			break
		}
	}
	if last == "" {
		return "还没有可复制的助手回复"
	}
	target := last
	label := "最近回复"
	if strings.TrimSpace(arg) != "" {
		n, err := strconv.Atoi(strings.TrimSpace(arg))
		blocks := clitui.ExtractCodeBlocks(last)
		if err != nil || n < 1 || n > len(blocks) {
			return fmt.Sprintf("代码段序号无效（当前回复共 %d 段代码）", len(blocks))
		}
		target = blocks[n-1]
		label = fmt.Sprintf("第 %d 段代码", n)
	}
	if err := copyToClipboardWithOSC52(target); err != nil {
		return "写入剪贴板失败：" + err.Error()
	}
	return fmt.Sprintf("已复制%s（%d 字节）", label, len(target))
}

func copyToClipboardWithOSC52(text string) error {
	sysErr := writeClipboard(text)
	// 同时兼容终端 OSC-52 剪贴板透传（iTerm2 / Ghostty / WezTerm / Cursor 终端 / SSH）
	if fi, err := os.Stdout.Stat(); err == nil && (fi.Mode()&os.ModeCharDevice) != 0 && len(text) <= 74994 {
		b64 := base64.StdEncoding.EncodeToString([]byte(text))
		_, _ = fmt.Fprintf(os.Stdout, "\x1b]52;c;%s\x07", b64)
	}
	return sysErr
}

func (m *cliModel) onEvent(msg cliMsg) {
	// 别的会话如果已经有一幅画面，事件写进那幅画面，不改当前屏幕。
	// 子会话仍走原来的活动行：父会话上看的是子任务摘要，不是它的全文。
	if id := transcriptSessionID(msg); id != "" && id != m.agentID && m.hasPaint(id) && !m.isChildAgent(id) && !m.hasSubAgentItem(id) {
		defer m.borrowPaint(id)()
	}
	switch msg.event {
	case "runtime.down":
		m.busy = false
		m.phase = ""
		m.finishLiveCells()
		m.execDown = true
		m.pushSystem("执行端暂时连不上，正在重试。这个终端没有接手会话。")
	case "runtime.up":
		m.execDown = false
		m.pushSystem("执行端回来了，接着说。")
	case "runtime.resync":
		// 重连时发现的缺口补不回来了：补发缓冲只有 256 条，执行端重启还会把
		// 事件号归零。丢的是对话本身，而屏幕上看不出任何异常，只是少了几轮。
		// 所以发现缺口就拿执行端上的记录重建当前会话。
		reason, _ := msg.data.(map[string]any)
		why, _ := reason["reason"].(string)
		if why == "" {
			why = "与执行端的事件流对不上了"
		}
		m.resyncFromExecutor(why)
	case "feishu.inbound":
		// 飞书来了消息：只更新面板和未读标记，不动主会话。
		line, ok := msg.data.(clitui.FeishuLine)
		if !ok {
			return
		}
		m.feishu.Receive(line, m.feishuRooms())
		if m.feishu.Open() {
			m.feishu = m.feishu.Sync(m.feishuRooms(), m.width, max(4, m.height-1))
		}
	case "agent.compact":
		// 一轮当中窗口快满了，循环自己压了一次。这是一次真实的模型调用，
		// 开始时在状态行说一声，结束后把结果留在对话流里。
		mp, ok := msg.data.(map[string]any)
		if !ok {
			return
		}
		if id, _ := mp["id"].(string); id != m.agentID {
			return
		}
		text, _ := mp["text"].(string)
		switch ph, _ := mp["phase"].(string); ph {
		case "start":
			m.prepHint = text
		default:
			m.prepHint = ""
			m.pushSystem(text)
			m.refreshContextStats()
			// 压缩成功/退回裁剪都意味着前缀被重写：下一轮 done 记「预期失效」。
			if st, _ := mp["status"].(string); st != "error" {
				m.cacheCompactPending = true
			}
		}

	case "agent.status":
		mp, ok := msg.data.(map[string]any)
		if !ok {
			return
		}
		id, _ := mp["id"].(string)
		if id != m.agentID {
			return
		}
		st := ""
		switch v := mp["status"].(type) {
		case string:
			st = v
		case agent.Status:
			st = string(v)
		}
		switch st {
		case string(agent.StatusIdle), string(agent.StatusDone), string(agent.StatusError):
			m.busy = false
			m.phase = ""
			m.prepHint = ""
			m.finishLiveCells()
		case string(agent.StatusRunning), string(agent.StatusQueued):
			// 飞书进线不经过本地提交，不在这里记 busy 的话，
			// 思考计时和转圈只在下一段正文到来时跳一下，看起来像卡住。
			if !m.busy {
				m.busy = true
				if m.turnStart.IsZero() {
					m.turnStart = time.Now()
				}
			}
		}
	case "agent.loop":
		if mp, ok := msg.data.(map[string]any); ok {
			id, _ := mp["id"].(string)
			if id != "" && id != m.agentID {
				return
			}
			switch v := mp["round"].(type) {
			case int:
				if v > m.round {
					m.round = v
				}
			case float64:
				if int(v) > m.round {
					m.round = int(v)
				}
			}
			ph, _ := mp["phase"].(string)
			switch ph {
			case "think":
				if m.phase != "thinking" && m.phase != "streaming" {
					m.phase = "waiting"
				}
			case "act":
				m.phase = "tool"
				m.prepHint = ""
			}
			if kind, _ := mp["kind"].(string); kind == "done" {
				pt := anyToInt(mp["promptTokens"])
				ct := anyToInt(mp["cachedReadTokens"])
				m.promptTok += pt
				m.cachedTok += ct
				// 累计值照旧（子代理那行还在用），这里再叠一份逐轮样本，
				// 用来分辨「预期失效（压缩）」和「意外失效」。
				if pt > 0 {
					m.recordCacheTurn(pt, ct, time.Now())
				}
			}
			// 循环开工前报的上下文占用。自动压缩就是按这个数判的，所以
			// 状态栏也只能用它：本地拿 Messages 估出来的数不含这一轮循环里
			// 堆起来的工具记录，压缩已经触发时它可能还停在两成。
			if kind, _ := mp["kind"].(string); kind == "ctx" {
				used := anyToInt(mp["ctxUsed"])
				limit := anyToInt(mp["ctxLimit"])
				if used > 0 && limit > 0 {
					m.loopCtxAgent = m.agentID
					m.loopCtxUsed = used
					m.loopCtxLimit = limit
				}
			}
		}

	case "agent.reasoning":
		v, ok := toAgentReasoning(msg.data)
		if !ok || v.Reasoning == "" {
			return
		}
		if v.ID != m.agentID {
			if m.isChildAgent(v.ID) || m.hasSubAgentItem(v.ID) {
				m.touchSubAgentActivity(v.ID, "正在思考…")
			}
			return
		}
		trimmed := strings.TrimSpace(v.Reasoning)
		if strings.HasPrefix(trimmed, "▸ ") {
			m.prepHint = strings.TrimPrefix(trimmed, "▸ ")
			m.phase = "thinking"
			return
		}
		m.phase = "thinking"
		m.prepHint = ""
		if m.thinkIdx < 0 || m.thinkIdx >= len(m.cells) {
			m.thinkIdx = m.appendWorkCell(transcriptCell{
				kind:    cellThink,
				raw:     v.Reasoning,
				started: time.Now(),
			})
			m.syncWorkCellView(m.thinkIdx)
			return
		}
		m.cells[m.thinkIdx].raw += v.Reasoning
		m.vp = m.vp.ReplaceItem(m.thinkIdx, m.renderCellCached(m.thinkIdx))

	case "agent.delta":
		v, ok := toAgentDelta(msg.data)
		if !ok || v.Delta == "" {
			return
		}
		if v.ID != m.agentID {
			if m.isChildAgent(v.ID) || m.hasSubAgentItem(v.ID) {
				m.touchSubAgentActivity(v.ID, "正在输出回复…")
			}
			return
		}
		m.phase = "streaming"
		m.prepHint = ""
		if m.thinkIdx >= 0 && m.thinkIdx < len(m.cells) {
			c := &m.cells[m.thinkIdx]
			if !c.done && !c.started.IsZero() && c.duration <= 0 {
				c.duration = time.Since(c.started)
			}
			c.done = true
			c.cacheWidth = 0
			c.cachedView = ""
			m.vp = m.vp.ReplaceItem(m.thinkIdx, m.renderCellCached(m.thinkIdx))
			m.thinkIdx = -1
		}
		if m.liveIdx < 0 || m.liveIdx >= len(m.cells) {
			m.liveIdx = m.appendWorkCell(transcriptCell{
				kind: cellAssistant,
				role: m.currentAgentName(),
			})
			m.syncWorkCellView(m.liveIdx)
		}
		m.cells[m.liveIdx].raw += v.Delta
		m.vp = m.vp.ReplaceItem(m.liveIdx, m.renderCellCached(m.liveIdx))

	case "agent.steer":
		v, ok := toAgentSteer(msg.data)
		if !ok || v.ID != m.agentID || v.Text == "" {
			return
		}
		if !isStopSteerAck(v.Text) {
			return
		}
		m.pushSteerAck(v.Text)

	case "agent.message":
		v, ok := toAgentMessage(msg.data)
		if !ok || v.ID != m.agentID {
			return
		}
		if v.Message.Role == "user" {
			if m.acceptQueuedUser(v.Message.Content) {
				m.rebuildViewport(false)
				return
			}
			// 本地提交时界面已经画过这一行，事件只是回声。
			// 飞书进线没有那一行，不补上的话这一轮的工具和回复会悬在半空。
			if m.echoesOpenUser(v.Message.Content) {
				return
			}
			m.noteRemoteUser(v.Message.Content)
			return
		}
		if v.Message.Role != "assistant" {
			return
		}
		if v.Aside {
			// 中途回车不再走旁问机器人；若仍收到旧事件，不另开一条助手回复。
			return
		}
		if v.TokensIn > 0 || v.TokensOut > 0 {
			m.tokensIn += v.TokensIn
			m.tokensOut += v.TokensOut
		}
		msgContent := v.Message.Content
		inlineThink := ""
		if strings.Contains(msgContent, "<think>") {
			inlineThink, msgContent = splitInlineThinkTags(msgContent)
		}
		if m.absorbDuplicateAssistant(msgContent) {
			return
		}
		if m.liveIdx >= 0 && m.liveIdx < len(m.cells) {
			if inlineThink != "" && (m.liveIdx == 0 || m.cells[m.liveIdx-1].kind != cellThink) {
				thinkCell := transcriptCell{kind: cellThink, raw: inlineThink, done: true}
				m.cells = append(m.cells[:m.liveIdx], append([]transcriptCell{thinkCell}, m.cells[m.liveIdx:]...)...)
				m.liveIdx++
			}
			if msgContent != "" {
				m.cells[m.liveIdx].raw = msgContent
			}
			m.cells[m.liveIdx].done = true
			m.cells[m.liveIdx].cacheWidth = 0
			m.cells[m.liveIdx].cachedView = ""
			m.liveIdx = -1
			m.rebuildViewport(false)
			return
		}
		if v.Message.Reasoning != "" || inlineThink != "" {
			hasThink := len(m.cells) > 0 && m.cells[len(m.cells)-1].kind == cellThink
			if !hasThink {
				th := v.Message.Reasoning
				if th == "" {
					th = inlineThink
				}
				m.appendWorkCell(transcriptCell{kind: cellThink, raw: th, done: true})
			}
		}
		if msgContent != "" {
			m.appendWorkCell(transcriptCell{
				kind: cellAssistant,
				role: m.currentAgentName(),
				raw:  msgContent,
				done: true,
			})
			m.rebuildViewport(false)
		}

	case "agent.error":
		v, ok := toAgentError(msg.data)
		if !ok || v.ID != m.agentID || v.Error == "" || v.Error == m.lastErr {
			return
		}
		m.lastErr = v.Error
		m.pushError(v.Error)

	case "agent.subtask":
		m.onSubtaskEvent(msg.data)

	case "agent.tool":
		m.onToolEvent(msg.data)

	case "tool.approval":
		v, ok := toApprovalEvent(msg.data)
		if !ok || !m.approvalBelongsHere(v.AgentID, v.RootAgentID) {
			return
		}
		m.enqueueApproval(v)

	case "tool.approval.done":
		d, ok := toApprovalDone(msg.data)
		if !ok {
			return
		}
		var cur clitui.ApprovalReq
		had := m.approvals.Has(d.ID)
		if had {
			for _, q := range m.approvals.Queue() {
				if q.ID == d.ID {
					cur = q
					break
				}
			}
		}
		m.approvals = m.approvals.Remove(d.ID)
		if had {
			m.pushSystem(approvalDoneLine(d, cur.Tool, cur.Title))
		}
	}
}

func (m *cliModel) onToolEvent(data any) {
	v, ok := toAgentTool(data)
	if !ok {
		return
	}
	if v.ID != m.agentID {
		if m.isChildAgent(v.ID) || m.hasSubAgentItem(v.ID) {
			m.observeChildTool(v, data)
		}
		return
	}
	// 主工具本身如果已经有实时子智能体树在展示，不再重复塞一条冗余工具行
	if (v.Tool == "delegate" || v.Tool == "create_agent" || v.Tool == "ask_agent") && m.hasActiveSubAgentCell() {
		if v.Phase == "end" || v.Phase == "start" {
			return
		}
	}
	rawMap, _ := data.(map[string]any)
	inputStr, _ := rawMap["input"].(string)
	outputStr, _ := rawMap["output"].(string)
	if outputStr == "" && v.Phase == "end" {
		outputStr = v.Content
	}
	trunc, _ := rawMap["truncated"].(bool)
	// via 非空：这是临时子任务在主会话目录里写文件后转过来的结果，不是主会话自己的调用。
	via, _ := rawMap["via"].(string)
	var exitCode *int
	if rawMap != nil {
		switch ec := rawMap["exitCode"].(type) {
		case int:
			exitCode = &ec
		case float64:
			n := int(ec)
			exitCode = &n
		}
	}

	m.finishLiveCells()
	callKey := v.CallID
	if callKey == "" {
		callKey = v.Tool
	}
	switch v.Phase {
	case "output":
		chunk := outputStr
		if chunk == "" {
			chunk = v.Content
		}
		if chunk == "" {
			return
		}
		for i := len(m.cells) - 1; i >= 0; i-- {
			c := &m.cells[i]
			if c.kind != cellTool || c.done {
				continue
			}
			if (v.CallID != "" && c.callID == v.CallID) || (v.CallID == "" && c.tool == v.Tool) {
				c.output += chunk
				c.cacheWidth = 0
				c.cachedView = ""
				m.rebuildViewport(false)
				return
			}
		}
	case "start":
		m.phase = "tool"
		m.prepHint = ""
		for i := len(m.cells) - 1; i >= 0; i-- {
			c := &m.cells[i]
			if c.kind == cellTool && !c.done && v.CallID != "" && c.callID == v.CallID {
				if v.Content != "" {
					c.title = v.Content
				}
				if v.Path != "" {
					c.path = v.Path
				}
				if inputStr != "" {
					c.input = inputStr
				}
				m.upsertToolRecord(callKey, v, inputStr, "", nil, 0, false)
				m.rebuildViewport(false)
				return
			}
		}
		m.appendWorkCell(transcriptCell{
			kind:    cellTool,
			callID:  callKey,
			tool:    v.Tool,
			title:   v.Content,
			path:    v.Path,
			input:   inputStr,
			started: time.Now(),
		})
		m.upsertToolRecord(callKey, v, inputStr, "", nil, 0, false)
		m.rebuildViewport(false)

	case "end":
		dur := time.Duration(v.DurationMS) * time.Millisecond
		matched := false
		for i := len(m.cells) - 1; i >= 0; i-- {
			c := &m.cells[i]
			if c.kind != cellTool || c.done {
				continue
			}
			if (v.CallID != "" && c.callID == v.CallID) || (v.CallID == "" && c.tool == v.Tool) {
				if dur <= 0 && !c.started.IsZero() {
					dur = time.Since(c.started)
				}
				c.done = true
				c.status = v.Status
				c.duration = dur
				if v.Path != "" {
					c.path = v.Path
				}
				if inputStr != "" && c.input == "" {
					c.input = inputStr
				}
				if outputStr != "" {
					c.output = outputStr
				}
				if exitCode != nil {
					c.exitCode = exitCode
				}
				if trunc {
					c.trunc = true
				}
				if v.Diff != "" {
					c.diff = v.Diff
				} else if c.diff == "" && (c.status == "" || c.status == "ok" || c.status == "truncated") {
					_, c.diff = synthesizeInputDiff(c.tool, c.input)
					v.Diff = c.diff
				}
				matched = true
				break
			}
		}
		if !matched {
			m.appendWorkCell(transcriptCell{
				kind:     cellTool,
				callID:   callKey,
				tool:     v.Tool,
				title:    v.Content,
				path:     v.Path,
				input:    inputStr,
				output:   outputStr,
				status:   v.Status,
				diff:     v.Diff,
				via:      via,
				exitCode: exitCode,
				trunc:    trunc,
				duration: dur,
				done:     true,
			})
		}
		m.upsertToolRecord(callKey, v, inputStr, outputStr, exitCode, dur, trunc)
		// 子任务转来的写入不代表主会话这一步做完了：子任务还在跑，状态留给 batch_done 去改。
		if via == "" && m.runningToolCount() == 0 {
			m.phase = "analyzing"
		}
		m.rebuildViewport(false)
	}
}

func (m *cliModel) runningToolCount() int {
	n := 0
	for i := len(m.cells) - 1; i >= 0; i-- {
		if m.cells[i].kind == cellUser {
			break
		}
		if m.cells[i].kind == cellTool && !m.cells[i].done {
			n++
		}
	}
	return n
}

func (m *cliModel) upsertToolRecord(key string, v AgentToolEvent, input, output string, exitCode *int, dur time.Duration, trunc bool) {
	for i := len(m.tools) - 1; i >= 0; i-- {
		r := &m.tools[i]
		if key != "" && r.CallID == key {
			if v.Tool != "" && v.Tool != "tool" {
				r.Tool = v.Tool
			}
			if v.Content != "" && r.Title == "" {
				r.Title = v.Content
			}
			if v.Path != "" {
				r.Path = v.Path
			}
			if v.Status != "" {
				r.Status = v.Status
			}
			if input != "" {
				r.Input = input
			}
			if output != "" {
				r.Output = output
			}
			if v.Diff != "" {
				r.Diff = v.Diff
			}
			if exitCode != nil {
				r.ExitCode = exitCode
			}
			if dur > 0 {
				r.Duration = dur
			}
			if trunc {
				r.Trunc = true
			}
			return
		}
	}
	m.tools = append(m.tools, clitui.ToolRecord{
		CallID:   key,
		Tool:     v.Tool,
		Title:    v.Content,
		Path:     v.Path,
		Status:   v.Status,
		Input:    input,
		Output:   output,
		Diff:     v.Diff,
		ExitCode: exitCode,
		Duration: dur,
		Trunc:    trunc,
	})
}

func (m *cliModel) View() string {
	// 状态栏每段自己带色，这里不再整体套一层前景色：
	// 外层样式会在段与段之间插 reset，把外层的颜色冲掉，
	// 反而是「套了却没用、还顺手吃掉中间留白」的写法。
	status := m.statusLine()
	if m.toolModal.Open() {
		modalH := max(1, m.height-1)
		return m.finishFrame(m.toolModal.View(modalH) + "\n" + status)
	}
	if m.feishu.Open() {
		modalH := max(1, m.height-1)
		return m.finishFrame(m.feishu.View(modalH) + "\n" + status)
	}
	var parts []string
	if bar := m.sessionTabBar(); bar != "" {
		parts = append(parts, bar)
	}
	parts = append(parts, m.vp.View())
	// 正文和底部之间留一空行。紧贴着写，活动行像是正文的最后一行，
	// 整屏字看下来就是一大片挤在一起；空一行才看得出“这是另一块”。
	if m.busy {
		parts = append(parts, "", m.activityLine())
	} else if bg := m.backgroundLine(); bg != "" {
		// 主循环收尾了、子任务还在跑。这时候不画一行的话，界面和真的
		// 停下来一模一样：转圈没了、计时没了、输入框也能打字，而子任务
		// 还在烧 token。给一行静态交代，别让“还在跑”长成一片空白。
		parts = append(parts, "", bg)
	}
	if m.approvals.Active() {
		if av := m.approvals.View(); av != "" {
			parts = append(parts, av)
		}
	} else if m.picker.Active() {
		if pv := m.picker.View(); pv != "" {
			parts = append(parts, pv)
		}
	} else if m.suggest.Visible() {
		if sv := m.suggest.View(); sv != "" {
			parts = append(parts, sv)
		}
	}
	if len(m.draftImages) > 0 {
		parts = append(parts, m.draftImagesView())
	}
	if nv := m.prominentNoticeView(); nv != "" {
		parts = append(parts, nv)
	}
	// 快捷键放输入框上方、状态放下方：两者是「能干什么」和「现在什么样」，
	// 本来就该分开。以前硬塞在同一行左右两端，宽度一紧就互相挤。
	if hl := m.hintLine(); hl != "" {
		parts = append(parts, hl)
	}
	parts = append(parts, m.input.View())
	parts = append(parts, m.statusLines()...)
	out := strings.Join(parts, "\n")
	return m.finishFrame(out)
}

// paintWidth 是一行可以放字的列数。终端最后一列不放字。
//
// 写满最后一列后光标停在待换行。渲染器对没变的行只发一个换行，待换行被多吃掉一行，
// 快速上下滚动时画面就错开。最后一列留给渲染器擦掉，短行的旧尾巴也由它清掉。
func (m *cliModel) paintWidth() int {
	if m.width <= 1 {
		return max(1, m.width)
	}
	return m.width - 1
}

// finishFrame 是整屏唯一的出口：裁到可画宽度、补高到终端行数。
// 宽于可画宽度的行会让终端自己折行，实际行数比 m.height 多，底部被顶出去。
func (m *cliModel) finishFrame(out string) string {
	cols, h := m.paintWidth(), max(1, m.height)
	lines := strings.Split(out, "\n")
	var pad string
	for i, ln := range lines {
		ln = clitui.NormalizeLine(ln)
		cw := lipgloss.Width(ln)
		if cw > cols {
			ln = clitui.TruncateWidth(ln, cols)
			cw = lipgloss.Width(ln)
		}
		if cw < cols {
			if pad == "" {
				pad = strings.Repeat(" ", cols)
			}
			ln += pad[:cols-cw]
		}
		lines[i] = ln
	}
	if len(lines) > h {
		lines = lines[len(lines)-h:]
	}
	if len(lines) < h {
		if pad == "" {
			pad = strings.Repeat(" ", cols)
		}
		for len(lines) < h {
			lines = append(lines, pad)
		}
	}
	return strings.Join(lines, "\n")
}

func friendlyCLIError(raw string) string {
	msg := strings.TrimSpace(raw)
	low := strings.ToLower(msg)
	if strings.Contains(low, "connection refused") {
		return "错误：" + msg + "\n提示：当前连接的模型服务未启动或端口不可达 → 按 Ctrl+K 或输入 /model 立即切换到可用模型。"
	}
	if strings.Contains(msg, "/login") || strings.Contains(msg, "重新授权") || strings.Contains(msg, "登录已过期") {
		return "错误：" + msg + "\n提示：输入 /login 重新授权 Qoder。换模型名不会更换这把登录。"
	}
	if strings.Contains(low, "401") || strings.Contains(low, "unauthorized") || strings.Contains(msg, "Key") || strings.Contains(msg, "没有模型") {
		return "错误：" + msg + "\n提示：按 Ctrl+K 或输入 /model 选择已配置好凭证的模型。"
	}
	return "错误：" + msg
}

// slashPickerKinds 登记“空参数时需要交互选择”的指令，新增一款只要在这里加一行。
// /mode 走的是二级参数补全（ask/auto/full/readonly/plan），不进这里；/model、/resume 的选择器带状态徽标，保留。
func (m *cliModel) isChildAgent(childID string) bool {
	if childID == "" || m.agentID == "" {
		return false
	}
	if m.mgr != nil {
		cur := childID
		for i := 0; i < 32 && cur != ""; i++ {
			a, ok := m.mgr.Get(cur)
			if !ok {
				break
			}
			p := a.Snapshot().ParentID
			if p == "" || p == cur {
				break
			}
			if p == m.agentID {
				return true
			}
			cur = p
		}
	}
	for i := len(m.cells) - 1; i >= 0; i-- {
		if m.cells[i].kind == cellSubAgent {
			for _, it := range m.cells[i].subAgents {
				if it.ChildID == childID {
					return true
				}
			}
		}
	}
	return false
}

func (m *cliModel) hasActiveSubAgentCell() bool {
	for i := len(m.cells) - 1; i >= 0; i-- {
		if m.cells[i].kind == cellUser {
			break
		}
		if m.cells[i].kind == cellSubAgent {
			return true
		}
	}
	return false
}

func (m *cliModel) activeSubAgentCount() int {
	n := 0
	for i := len(m.cells) - 1; i >= 0; i-- {
		if m.cells[i].kind == cellSubAgent && !m.cells[i].done {
			for _, it := range m.cells[i].subAgents {
				if it.Status == "" || it.Status == "running" {
					n++
				}
			}
		}
	}
	return n
}

// runningSubAgents 收集「还没结束」的子任务，并给出最早一个的开工时间。
//
// 与 activeSubAgentCount 同一个口径（外层 cell 未 done、内层状态是
// running 或空），只是把条目本身也带出来：主循环收尾后界面还得能说出
// 「是谁在跑」而不只是一个数字。
func (m *cliModel) runningSubAgents() ([]subAgentItem, time.Time) {
	var out []subAgentItem
	var since time.Time
	for i := len(m.cells) - 1; i >= 0; i-- {
		c := &m.cells[i]
		if c.kind != cellSubAgent || c.done {
			continue
		}
		for _, it := range c.subAgents {
			if it.Status != "" && it.Status != "running" {
				continue
			}
			out = append(out, it)
			if !c.started.IsZero() && (since.IsZero() || c.started.Before(since)) {
				since = c.started
			}
		}
	}
	return out, since
}

func (m *cliModel) enqueueApproval(v ApprovalView) {
	if v.ID == "" {
		return
	}
	m.approvals = m.approvals.Enqueue(clitui.ApprovalReq{
		ID: v.ID, Tool: v.Tool, Title: v.Title,
		Detail: v.Detail, Diff: v.Diff, Root: v.Root, Why: v.Why,
		AgentID: v.AgentID, AgentName: v.AgentName,
		AgentFrom: m.approvalAgentLabel(v.AgentID, v.AgentName),
	})
}

func (m *cliModel) loadPendingApprovals() {
	m.approvals = m.approvals.Clear()
	if m.mgr == nil || m.mgr.Approvals() == nil {
		return
	}
	for _, v := range m.mgr.Approvals().Pending() {
		if !m.approvalBelongsHere(v.AgentID, v.RootAgentID) {
			continue
		}
		m.enqueueApproval(toApprovalView(v))
	}
}

func (m *cliModel) approvalBelongsHere(agentID, rootID string) bool {
	if m.agentID == "" || agentID == m.agentID || rootID == m.agentID {
		return true
	}
	return m.isChildAgent(agentID)
}

func approvalDoneLine(d ApprovalDone, tool, title string) string {
	act := "已拒绝"
	if d.Allow && d.Project {
		act = "已允许，本项目总是允许"
	} else if d.Allow && d.Remember {
		act = "已允许并记住（本会话）"
	} else if d.Allow {
		act = "已允许"
	}
	if d.Reason != "" && !d.Allow {
		act += "（" + d.Reason + "）"
	}
	return fmt.Sprintf("%s · %s %s", act, tool, firstLine(title))
}

func (m *cliModel) approvalAgentLabel(agentID, agentName string) string {
	name := strings.TrimSpace(agentName)
	if name == "" && m.mgr != nil && agentID != "" {
		if a, ok := m.mgr.Get(agentID); ok {
			name = strings.TrimSpace(a.Snapshot().Name)
		}
	}
	if agentID != "" && agentID == m.agentID {
		if name == "" {
			return "当前会话"
		}
		return "当前会话「" + name + "」"
	}
	if agentID != "" && (m.isChildAgent(agentID) || m.hasSubAgentItem(agentID)) {
		if name == "" {
			name = "未命名"
		}
		return "子智能体「" + name + "」"
	}
	if name != "" {
		return "会话「" + name + "」"
	}
	return ""
}

func (m *cliModel) hasSubAgentItem(childID string) bool {
	if childID == "" {
		return false
	}
	for i := len(m.cells) - 1; i >= 0; i-- {
		if m.cells[i].kind != cellSubAgent {
			continue
		}
		for _, it := range m.cells[i].subAgents {
			if it.ChildID == childID {
				return true
			}
		}
	}
	return false
}

func (m *cliModel) childAgentDisplayName(childID string) string {
	if m.mgr != nil && childID != "" {
		if a, ok := m.mgr.Get(childID); ok {
			if name := strings.TrimSpace(a.Snapshot().Name); name != "" {
				return name
			}
		}
	}
	for i := len(m.cells) - 1; i >= 0; i-- {
		if m.cells[i].kind != cellSubAgent {
			continue
		}
		for _, it := range m.cells[i].subAgents {
			if it.ChildID == childID && it.Name != "" {
				return it.Name
			}
		}
	}
	return childID
}

func (m *cliModel) ensureSubAgentItem(childID, activity string) {
	if childID == "" {
		return
	}
	if m.hasSubAgentItem(childID) {
		if activity != "" {
			m.touchSubAgentActivity(childID, activity)
		}
		return
	}
	item := subAgentItem{
		ChildID:  childID,
		Name:     m.childAgentDisplayName(childID),
		Status:   "running",
		Activity: activity,
	}
	if item.Activity == "" {
		item.Activity = "正在工作…"
	}
	for i := len(m.cells) - 1; i >= 0; i-- {
		c := &m.cells[i]
		if c.kind == cellUser {
			break
		}
		if c.kind == cellSubAgent && !c.done {
			c.subAgents = append(c.subAgents, item)
			c.cacheWidth = 0
			c.cachedView = ""
			m.phase = "subagent"
			m.rebuildViewport(false)
			return
		}
	}
	m.phase = "subagent"
	m.cells = append(m.cells, transcriptCell{
		kind:      cellSubAgent,
		callID:    "ask-" + childID,
		subAgents: []subAgentItem{item},
		started:   time.Now(),
	})
	m.rebuildViewport(false)
}

func (m *cliModel) touchSubAgentActivity(childID, activity string) {
	if childID == "" || strings.TrimSpace(activity) == "" {
		return
	}
	for i := len(m.cells) - 1; i >= 0; i-- {
		c := &m.cells[i]
		if c.kind != cellSubAgent {
			continue
		}
		for j := range c.subAgents {
			if c.subAgents[j].ChildID == childID {
				c.subAgents[j].Activity = activity
				if c.subAgents[j].Status == "" {
					c.subAgents[j].Status = "running"
				}
				c.cacheWidth = 0
				c.cachedView = ""
				m.rebuildViewport(false)
				return
			}
		}
	}
	m.ensureSubAgentItem(childID, activity)
}

func (m *cliModel) observeChildTool(v AgentToolEvent, data any) {
	rawMap, _ := data.(map[string]any)
	inStr, _ := rawMap["input"].(string)
	outStr, _ := rawMap["output"].(string)
	if outStr == "" && v.Phase == "end" {
		outStr = v.Content
	}
	verb, target := semanticToolCall(v.Tool, v.Path, v.Content, inStr)
	act := verb
	if target != "" {
		act += " " + target
	}
	if v.Phase != "start" {
		if sum := firstLine(outStr); sum != "" {
			act += " · " + sum
		}
	}
	m.ensureSubAgentItem(v.ID, act)
}

func (m *cliModel) updateSubAgentActivity(childID, toolName, path, title, input string) {
	verb, target := semanticToolCall(toolName, path, title, input)
	act := verb
	if target != "" {
		act += " " + target
	}
	for i := len(m.cells) - 1; i >= 0; i-- {
		c := &m.cells[i]
		if c.kind != cellSubAgent {
			continue
		}
		for j := range c.subAgents {
			if c.subAgents[j].ChildID == childID {
				c.subAgents[j].Activity = act
				c.cacheWidth = 0
				c.cachedView = ""
				m.rebuildViewport(false)
				return
			}
		}
	}
	m.ensureSubAgentItem(childID, act)
}

func (m *cliModel) onSubtaskEvent(data any) {
	mp, ok := data.(map[string]any)
	if !ok {
		return
	}
	parentID, _ := mp["parentId"].(string)
	if parentID == "" || parentID != m.agentID {
		return
	}
	batchID, _ := mp["batchId"].(string)
	phase, _ := mp["phase"].(string)
	m.finishLiveCells()

	switch phase {
	case "batch_start":
		m.phase = "subagent"
		rawItems, _ := mp["items"].([]any)
		var items []subAgentItem
		for _, r := range rawItems {
			im, ok := r.(map[string]any)
			if !ok {
				continue
			}
			cid, _ := im["childId"].(string)
			name, _ := im["name"].(string)
			role, _ := im["role"].(string)
			mode, _ := im["mode"].(string)
			branch, _ := im["branch"].(string)
			st, _ := im["status"].(string)
			act, _ := im["activity"].(string)
			items = append(items, subAgentItem{
				ChildID:  cid,
				Name:     name,
				Role:     role,
				Mode:     mode,
				Branch:   branch,
				Status:   st,
				Activity: act,
			})
		}
		m.cells = append(m.cells, transcriptCell{
			kind:      cellSubAgent,
			callID:    batchID,
			subAgents: items,
			started:   time.Now(),
		})
		m.rebuildViewport(false)

	case "step":
		childID, _ := mp["childId"].(string)
		toolName, _ := mp["tool"].(string)
		path, _ := mp["path"].(string)
		title, _ := mp["title"].(string)
		input, _ := mp["input"].(string)
		m.updateSubAgentActivity(childID, toolName, path, title, input)

	case "telemetry":
		childID, _ := mp["childId"].(string)
		turns := anyToInt(mp["turns"])
		pt := anyToInt(mp["promptTokens"])
		ct := anyToInt(mp["cachedReadTokens"])
		for i := len(m.cells) - 1; i >= 0; i-- {
			c := &m.cells[i]
			if c.kind != cellSubAgent || (batchID != "" && c.callID != batchID) {
				continue
			}
			for j := range c.subAgents {
				if c.subAgents[j].ChildID == childID {
					c.subAgents[j].Turns = turns
					c.subAgents[j].PromptTokens = pt
					c.subAgents[j].CachedTokens = ct
					c.cacheWidth = 0
					c.cachedView = ""
					m.rebuildViewport(false)
					return
				}
			}
		}

	case "child_done":
		childID, _ := mp["childId"].(string)
		st, _ := mp["status"].(string)
		summary, _ := mp["summary"].(string)
		var dur time.Duration
		switch d := mp["durationMs"].(type) {
		case int:
			dur = time.Duration(d) * time.Millisecond
		case int64:
			dur = time.Duration(d) * time.Millisecond
		case float64:
			dur = time.Duration(d) * time.Millisecond
		}
		for i := len(m.cells) - 1; i >= 0; i-- {
			c := &m.cells[i]
			if c.kind != cellSubAgent || (batchID != "" && c.callID != batchID) {
				continue
			}
			for j := range c.subAgents {
				if c.subAgents[j].ChildID == childID {
					c.subAgents[j].Status = st
					c.subAgents[j].Duration = dur
					if summary != "" {
						c.subAgents[j].Summary = summary
					}
					c.cacheWidth = 0
					c.cachedView = ""
					m.rebuildViewport(false)
					return
				}
			}
		}

	case "batch_done":
		for i := len(m.cells) - 1; i >= 0; i-- {
			c := &m.cells[i]
			if c.kind != cellSubAgent || (batchID != "" && c.callID != batchID) {
				continue
			}
			if !c.started.IsZero() {
				c.duration = time.Since(c.started)
			}
			c.done = true
			c.cacheWidth = 0
			c.cachedView = ""
			break
		}
		m.phase = "analyzing"
		m.rebuildViewport(false)
	}
}

func (m *cliModel) cmdLogs(arg string) (string, string) {
	store := x2logs.NewCredStore("")
	trimmed := strings.TrimSpace(arg)
	if trimmed == "" || trimmed == "status" {
		info, baseURL, valid := store.Status()
		var b strings.Builder
		b.WriteString("ACK 服务日志（devops.x2robot.com）\n")
		fmt.Fprintf(&b, "  平台地址  %s\n", baseURL)
		fmt.Fprintf(&b, "  凭据路径  %s\n", store.Path())
		if info.ExpiresAt == 0 && info.OpenID == "" {
			b.WriteString("  鉴权状态  未配置（用 /logs auth <BearerToken> 设置）\n")
		} else {
			st := "✓ 有效"
			if !valid {
				st = "✗ 已过期"
			}
			rem := time.Until(time.Unix(info.ExpiresAt, 0)).Round(time.Minute)
			fmt.Fprintf(&b, "  鉴权状态  %s · %s (%s) · 到期 %s（%s）\n",
				st, info.Name, info.OpenID, time.Unix(info.ExpiresAt, 0).Format("2006-01-02 15:04"), rem)
		}
		b.WriteString("  快捷用法  /logs auth <BearerToken>  |  /logs data-service eps-xxx")
		return b.String(), ""
	}
	if strings.HasPrefix(trimmed, "auth ") || trimmed == "auth" {
		tok := strings.TrimSpace(strings.TrimPrefix(trimmed, "auth"))
		if tok == "" {
			return "用法：/logs auth <BearerToken>", ""
		}
		info, err := store.SaveToken(tok, "")
		if err != nil {
			return "保存日志凭证失败：" + err.Error(), ""
		}
		return fmt.Sprintf("✓ 已更新 ACK 日志凭证：%s (%s)，有效期至 %s",
			info.Name, info.OpenID, time.Unix(info.ExpiresAt, 0).Format("2006-01-02 15:04:05")), ""
	}
	prompt := fmt.Sprintf("请使用 x2_query_logs 工具在 devops.x2robot.com 查询 ACK 服务日志并分析结果：%s（若未指明环境默认查 ns-cloud-prod）", trimmed)
	return "", prompt
}

// subAgentModeLabel 说明一个子任务在哪儿干活：有分支的是独立工作树，
// 没分支的要么只读，要么直接改主会话的目录。
func subAgentModeLabel(it subAgentItem) string {
	switch {
	case it.Branch != "":
		return "独立工作树 " + it.Branch
	case it.Mode == "read":
		return "只读检索"
	case it.Mode == "write":
		return "就地修改"
	}
	return ""
}

func (m *cliModel) cmdAgents(arg string) string {
	arg = strings.TrimSpace(arg)
	if arg != "" {
		list := m.collaborationAgents()
		target := m.findCollaborationAgent(arg, list)
		if target == nil {
			return "没有这个会话：" + arg + "。用 /agents 查看，或用 Ctrl+PgUp/PgDn 切换标签。"
		}
		return m.switchToAgent(target)
	}
	var all []subAgentItem
	seen := make(map[string]bool)
	for _, c := range m.cells {
		if c.kind != cellSubAgent {
			continue
		}
		for _, it := range c.subAgents {
			key := it.ChildID
			if key == "" {
				key = it.Name
			}
			if !seen[key] {
				seen[key] = true
				all = append(all, it)
			}
		}
	}
	if m.mgr != nil && m.agentID != "" {
		for _, a := range m.mgr.List() {
			sn := a.Snapshot()
			if sn.ParentID == m.agentID && !seen[sn.ID] {
				seen[sn.ID] = true
				all = append(all, subAgentItem{
					ChildID: sn.ID,
					Name:    sn.Name,
					Role:    sn.Role,
					Branch:  sn.WorktreeBranch,
					Status:  string(sn.Status),
				})
			}
		}
	}
	if len(all) == 0 {
		return "当前主对话暂无派生子智能体。进行中再发一件新任务会开到后台子会话，然后可用 Ctrl+PgUp/PgDn 或 /agents <名字> 切进去。"
	}
	var b strings.Builder
	b.WriteString("主对话协作子智能体\n")
	for i, it := range all {
		st := it.Status
		if st == "" {
			st = "running"
		}
		extra := ""
		if l := subAgentModeLabel(it); l != "" {
			extra = "  [" + l + "]"
		}
		detail := it.Summary
		if detail == "" {
			detail = it.Activity
		}
		fmt.Fprintf(&b, "  %d  %-16s %-8s%s  %s\n", i+1, it.Name, st, extra, detail)
	}
	b.WriteString("\n输入 /agents <名字、ID 或序号> 进入该会话，也可用 Ctrl+PgUp/PgDn 切换标签。已隔离的子会话可用 /worktree merge <名字或ID> 合回主干，或 /worktree discard <名字或ID> 丢弃（会删除工作树和 mad/ 分支）。共用检出的子会话不需要合回。")
	return strings.TrimRight(b.String(), "\n")
}

func newOrderedEventForwarder(sink func(cliMsg)) (send func(string, any), shutdown func()) {
	ch := make(chan cliMsg, 1024)
	done := make(chan struct{})
	closed := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case ev := <-ch:
				sink(ev)
			case <-closed:
				for {
					select {
					case ev := <-ch:
						sink(ev)
					default:
						return
					}
				}
			}
		}
	}()
	send = func(event string, data any) {
		select {
		case <-closed:
			return
		default:
		}
		select {
		case ch <- cliMsg{event: event, data: data}:
		case <-closed:
		}
	}
	shutdown = func() {
		close(closed)
		<-done
	}
	return send, shutdown
}

func runTermUI(ctx context.Context, h *headlessIO, mgr *agent.Manager, agentID, cwd string, resume bool, starter string, wantModel ...string) error {
	if mgr == nil {
		return fmt.Errorf("没有会话内核")
	}
	redirectCLILog()
	m := newCLIModel(ctx, mgr, agentID, cwd, resume, wantModel...)
	m.starter = starter
	m.remote = cliRemote
	if m.remote != nil && m.agentID != "" {
		m.pullRemoteTranscript(m.agentID)
		if a, ok := m.mgr.Get(m.agentID); ok {
			m.cells = nil
			m.tools = nil
			m.liveIdx = -1
			m.thinkIdx = -1
			m.lastAssistantIdx = -1
			m.liveWorkAt = -1
			m.syncAgentState(a, true)
		}
		m.pushSystem("已接到正在运行的执行端。这边看的是同一份会话。")
	}
	m.feishuSrc = h.feishu
	m.feishuOffWhy = h.feishuOff
	p := tea.NewProgram(m, tea.WithAltScreen(), tea.WithMouseCellMotion(), tea.WithContext(ctx))
	m.uiPump.Set(func(msg tea.Msg) { p.Send(msg) })
	send, stopForwarder := newOrderedEventForwarder(func(ev cliMsg) {
		p.Send(ev)
	})
	h.send = send
	if m.remote != nil {
		go m.remote.stream(ctx, func(event string, data any) {
			m.absorbRemote(event, data)
			h.write(event, data)
		})
	}
	defer func() {
		h.send = nil
		stopForwarder()
	}()
	_, err := p.Run()
	printResumeHint(h, m.agentID)
	return err
}

func redirectCLILog() {
	path := filepath.Join(os.TempDir(), "mad-cli.log")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	log.SetOutput(f)
}
