package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/mattn/go-isatty"

	"multi-agent-desktop/internal/agent"
	"multi-agent-desktop/internal/approval"
	gwhost "multi-agent-desktop/internal/gateway/host"
)

var cliIO atomic.Pointer[headlessIO]

var newDesktopWindow = openDesktopWindow

func continueDesktop(headless bool, api *API) *mygo.Window {
	if headless {
		return nil
	}
	return newDesktopWindow(api)
}

// cliArgs 是 CLI 启动参数。
//
// 目录语义按终端工具惯例：**在哪个目录启动就以哪个目录为准**，只有显式
// -C/--cd（或第一段位置参数）才切。这样 `cd ~/proj && app -headless` 就是
// 最常规的用法，不需要先"新建会话再选目录"。
type cliArgs struct {
	Headless bool
	// Executor 是独立执行端：只听网关、管会话和飞书，不打开窗口，也不进终端。
	Executor bool
	Help     bool
	AgentID  string
	Dir      string
	Prompt   string
	// Task 是位置参数拼成的任务。目录只认 -C，不再把第一段位置参数当目录。
	Task   string
	Resume bool
	// Model 支持三种写法：序号(1)、provider 名(deepseek)、provider/model。
	Model string
	// OutputFormat 是一次性提问（-p / 无 TTY）的输出格式：text（默认）或 json。
	OutputFormat string
	// Permission 是一次性提问的审批档（--permission）：空 = 跟随会话默认。
	Permission string
}

// parseCLI 结合可执行文件名解析参数：叫 mad / mad.exe 时默认就是 CLI 模式。
func parseCLI(argv0 string, args []string) cliArgs {
	c := parseCLIArgs(args)
	if isMadCommand(argv0) {
		c.Headless = true
	}
	return c
}

// cliOnlyFlags 是只在 CLI 模式里有意义的参数。
// 带了这些却没 -headless 时，旧行为是默默进桌面 GUI、挂在 runloop 上、
// 四十秒没有任何输出——表现为「假死」，分不清是卡了还是没反应。
var cliOnlyFlags = []string{"-p", "--prompt", "-agent", "--agent", "-resume", "--resume", "-o", "--output-format", "-permission", "--permission"}

// LooksLikeCLIInvocation 判断这组参数看起来是不是想跑 CLI，但漏了 -headless。
func LooksLikeCLIInvocation(c cliArgs, args []string) (string, bool) {
	if c.Headless {
		return "", false
	}
	for _, a := range args {
		for _, f := range cliOnlyFlags {
			if a == f || strings.HasPrefix(a, f+"=") {
				return f, true
			}
		}
	}
	return "", false
}

func isMadCommand(argv0 string) bool {
	base := strings.ToLower(filepath.Base(argv0))
	base = strings.TrimSuffix(base, ".exe")
	return base == "mad"
}

func parseCLIArgs(args []string) cliArgs {
	var c cliArgs
	var positional []string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-headless", "--headless":
			c.Headless = true
		case "-executor", "--executor":
			c.Executor = true
			c.Headless = true
		case "-agent", "--agent":
			if i+1 < len(args) {
				i++
				c.AgentID = args[i]
			}
		case "-C", "--cd", "--dir":
			if i+1 < len(args) {
				i++
				c.Dir = args[i]
			}
		case "-p", "--prompt":
			if i+1 < len(args) {
				i++
				c.Prompt = args[i]
			}
		case "-m", "--model":
			if i+1 < len(args) {
				i++
				c.Model = args[i]
			}
		case "-resume", "--resume":
			c.Resume = true
		case "-o", "--output-format":
			if i+1 < len(args) {
				i++
				c.OutputFormat = args[i]
			}
		case "-permission", "--permission":
			if i+1 < len(args) {
				i++
				c.Permission = args[i]
			}
		case "--json":
			c.OutputFormat = "json"
		case "-h", "--help":
			c.Help = true
		default:
			if strings.HasPrefix(args[i], "--output-format=") {
				c.OutputFormat = strings.TrimPrefix(args[i], "--output-format=")
			} else if strings.HasPrefix(args[i], "--permission=") {
				c.Permission = strings.TrimPrefix(args[i], "--permission=")
			} else if !strings.HasPrefix(args[i], "-") {
				positional = append(positional, args[i])
			}
		}
	}
	c.Task = strings.TrimSpace(strings.Join(positional, " "))
	return c
}

func (c cliArgs) oneShot() bool {
	return strings.TrimSpace(c.Prompt) != ""
}

func (c cliArgs) taskText() string {
	if s := strings.TrimSpace(c.Prompt); s != "" {
		return s
	}
	return strings.TrimSpace(c.Task)
}

func (c cliArgs) jsonOut() bool {
	switch strings.ToLower(strings.TrimSpace(c.OutputFormat)) {
	case "json":
		return true
	default:
		return false
	}
}

func (c cliArgs) outputFormat() (string, error) {
	s := strings.ToLower(strings.TrimSpace(c.OutputFormat))
	switch s {
	case "", "text":
		return "text", nil
	case "json":
		return "json", nil
	default:
		return "", fmt.Errorf("不支持的输出格式 %q（可用 text 或 json）", c.OutputFormat)
	}
}

// workDir 把 -C / 位置参数 / 当前进程目录收敛成一个绝对路径。
func (c cliArgs) workDir() string {
	if c.Dir != "" {
		if abs, err := filepath.Abs(c.Dir); err == nil {
			return abs
		}
	}
	if wd, err := os.Getwd(); err == nil {
		return wd
	}
	return ""
}

type headlessIO struct {
	out          io.Writer
	errOut       io.Writer
	in           *bufio.Reader
	inFile       *os.File
	center       *approval.Center
	send         func(event string, data any)
	mu           sync.Mutex
	sawDelta     bool
	sawReasoning bool
	deniedNoTTY  bool
	forceNoTTY   bool
	jsonMode     bool
	finalText    string

	// 长任务没有界面可看，只能靠这几行计数判断「在干活 / 卡死 / 快完了」。
	startedAt time.Time
	round     int
	toolCalls int
	lastTool  string
	lastBeat  time.Time
	// verifyFailed / verifyDetail 记录最后一次 verify 的结果。
	// 收尾时如果它失败了，要说清楚「验证没过」而不是静默结束。
	verifyFailed bool
	verifyDetail string

	// feishu 是本进程接上的飞书 Hub（可能为 nil），feishuOff 记没接上时的原因。
	// TUI 靠它看消息；一次性 -p 不接。
	feishu    feishuSource
	feishuOff string
}

func (h *headlessIO) inputIsTTY() bool {
	if h == nil || h.forceNoTTY {
		return false
	}
	if h.inFile != nil {
		return isatty.IsTerminal(h.inFile.Fd())
	}
	return false
}

func (h *headlessIO) write(event string, data any) {
	if h == nil {
		return
	}
	if h.send != nil {
		h.send(event, data)
		return
	}
	switch event {
	case "agent.reasoning":
		if v, ok := toAgentReasoning(data); ok && v.Reasoning != "" {
			h.mu.Lock()
			if strings.HasPrefix(v.Reasoning, "▸ ") {
				if h.errOut != nil {
					fmt.Fprintf(h.errOut, "%s", v.Reasoning)
				}
			} else if !h.sawReasoning {
				h.sawReasoning = true
				if h.errOut != nil {
					fmt.Fprintf(h.errOut, "▸ 思考中…\n")
				}
			}
			h.mu.Unlock()
		}
	case "agent.tool":
		if v, ok := toAgentTool(data); ok {
			h.mu.Lock()
			if h.errOut != nil {
				if v.Phase == "start" {
					h.toolCalls++
					h.lastTool = v.Tool
					h.lastBeat = time.Now()
					label := strings.TrimSpace(v.Content)
					if label == "" {
						label = v.Tool
					}
					// 计数跟耗时一起打：长任务里用户判断「是不是卡死了」就靠这一行。
					if h.jsonMode || h.startedAt.IsZero() {
						fmt.Fprintf(h.errOut, "▸ %s\n", label)
					} else {
						fmt.Fprintf(h.errOut, "▸ [%s] 工具 #%d %s\n",
							humanSince(h.startedAt), h.toolCalls, label)
					}
					if v.Tool == "verify" {
						h.verifyFailed = v.Status == "error" || v.Status == "timeout"
						h.verifyDetail = firstLine(v.Content)
					}
				} else if v.Status == "error" || v.Status == "timeout" {
					// 错误详情就在 v.Content 里。只打 status 等于把「为什么失败」扔了：
					// 实测模型只能自己猜越界还是参数错，用户更无从判断。
					reason := firstLine(v.Content)
					if reason == "" {
						fmt.Fprintf(h.errOut, "✗ %s (%s)\n", v.Tool, v.Status)
					} else {
						fmt.Fprintf(h.errOut, "✗ %s (%s)：%s\n", v.Tool, v.Status, clipRunes(reason, 200))
					}
				} else if v.Diff != "" {
					// 没有界面的模式下，这是唯一能看到「到底改了什么」的地方。
					// 走 stderr：stdout 只留模型的回答，管道下游不会被改动明细污染。
					raw, _ := data.(map[string]any)
					via, _ := raw["via"].(string)
					fmt.Fprint(h.errOut, plainDiffBlock(v.Path, via, v.Diff, plainDiffMaxLines))
				}
			}
			h.mu.Unlock()
		}
	case "agent.delta":
		if v, ok := toAgentDelta(data); ok && v.Delta != "" {
			h.mu.Lock()
			h.sawDelta = true
			h.lastBeat = time.Now()
			if !h.jsonMode && h.out != nil {
				fmt.Fprintf(h.out, "%s", v.Delta)
			}
			h.mu.Unlock()
		}
	case "agent.message":
		if v, ok := toAgentMessage(data); ok && v.Message.Role == "assistant" && v.Message.Content != "" {
			h.mu.Lock()
			if v.Aside {
				if !h.jsonMode && h.out != nil {
					fmt.Fprintf(h.out, "\n%s\n", v.Message.Content)
				}
				h.mu.Unlock()
				break
			}
			already := h.sawDelta
			h.sawDelta = false
			h.sawReasoning = false
			if v.Message.Content != "" {
				h.finalText = v.Message.Content
			}
			if !h.jsonMode && h.out != nil {
				if already {
					fmt.Fprintf(h.out, "\n")
				} else {
					fmt.Fprintf(h.out, "%s\n", v.Message.Content)
				}
			}
			h.mu.Unlock()
		}
	case "agent.error":
		if v, ok := toAgentError(data); ok && v.Error != "" {
			h.mu.Lock()
			h.sawDelta = false
			h.sawReasoning = false
			if !h.jsonMode {
				target := h.errOut
				if target == nil {
					target = h.out
				}
				if target != nil {
					fmt.Fprintf(target, "\n错误：%s\n", v.Error)
				}
			}
			h.mu.Unlock()
		}
	case "agent.compact":
		// 一轮当中自动压缩了上下文。没有界面的模式下也要说一声，走 stderr。
		if mp, ok := data.(map[string]any); ok {
			if text, _ := mp["text"].(string); text != "" && h.errOut != nil {
				h.mu.Lock()
				fmt.Fprintf(h.errOut, "▸ %s\n", text)
				h.mu.Unlock()
			}
		}
	case "tool.approval":
		h.decide(data)
	}
}

func (h *headlessIO) decide(data any) {
	v, ok := toApprovalEvent(data)
	if !ok || h.center == nil {
		return
	}
	h.mu.Lock()
	// 放行之前要能看到这次到底要做什么：谁发起的、具体内容、要写进去的改动。
	var b strings.Builder
	fmt.Fprintf(&b, "\n审批 %s %s", v.ID, v.Tool)
	if v.AgentName != "" {
		fmt.Fprintf(&b, "  （%s）", v.AgentName)
	}
	fmt.Fprintf(&b, "\n%s\n", v.Title)
	if d := strings.TrimSpace(v.Detail); d != "" && d != strings.TrimSpace(v.Title) {
		fmt.Fprintf(&b, "%s\n", clipLines(d, 12))
	}
	if body, _, _, _ := plainDiffBody(v.Diff, plainDiffMaxLines); body != "" {
		b.WriteString(body)
	}
	b.WriteString("[y 允许本次 / a 本会话记住 / p 本项目总是允许 / n 拒绝] ")
	prompt := b.String()
	out := h.errOut
	if out == nil {
		out = h.out
	}
	if !h.inputIsTTY() {
		fmt.Fprint(out, prompt)
		fmt.Fprint(out, "当前没有交互终端，已拒绝这次审批。\n")
		h.deniedNoTTY = true
		h.mu.Unlock()
		_ = h.center.Decide(v.ID, false, false, "没有交互终端，审批已拒绝")
		return
	}
	for {
		fmt.Fprint(out, prompt)
		line, err := h.readLineLocked()
		if err != nil {
			h.mu.Unlock()
			_ = h.center.Decide(v.ID, false, false, "终端读取失败")
			return
		}
		ans := parseApprovalLine(line)
		if ans == approvalNone {
			fmt.Fprint(out, "请按 y 允许本次、a 本会话记住、p 本项目总是允许，或 n 拒绝。\n")
			continue
		}
		h.mu.Unlock()
		allow := ans == approvalYes || ans == approvalRemember || ans == approvalProject
		reason := ""
		if !allow {
			reason = "终端拒绝"
		}
		if ans == approvalProject {
			_ = h.center.ApplyProject(v.ID, reason)
		} else {
			_ = h.center.Decide(v.ID, allow, ans == approvalRemember, reason)
		}
		return
	}
}

// plainDiffMaxLines 是纯文本模式下一次改动最多打出来的行数。
// 再长就刷屏了；完整改动在文件里，用 git diff 看。
const plainDiffMaxLines = 40

// plainDiffBody 把统一 diff 整理成适合直接打到终端的几行：去掉 `--- a/` `+++ b/` 文件头，
// 最多留 maxLines 行。返回正文、增删行数、没显示的行数。
func plainDiffBody(diff string, maxLines int) (body string, added, removed, hidden int) {
	if strings.TrimSpace(diff) == "" {
		return "", 0, 0, 0
	}
	var b strings.Builder
	shown := 0
	for _, ln := range strings.Split(strings.TrimRight(diff, "\n"), "\n") {
		ln = strings.TrimRight(ln, "\r")
		if strings.HasPrefix(ln, "--- a/") || strings.HasPrefix(ln, "+++ b/") || ln == "" {
			continue
		}
		switch ln[0] {
		case '+':
			added++
		case '-':
			removed++
		}
		if shown >= maxLines {
			hidden++
			continue
		}
		shown++
		b.WriteString("  ")
		b.WriteString(ln)
		b.WriteByte('\n')
	}
	if hidden > 0 {
		fmt.Fprintf(&b, "  …（还有 %d 行没显示）\n", hidden)
	}
	return b.String(), added, removed, hidden
}

// plainDiffBlock 是一次写入的完整输出：一行标题（路径、增删行数、哪个子任务改的）加正文。
func plainDiffBlock(path, via, diff string, maxLines int) string {
	body, added, removed, _ := plainDiffBody(diff, maxLines)
	if body == "" {
		return ""
	}
	if path == "" {
		path = "文件"
	}
	head := fmt.Sprintf("✎ %s (+%d -%d)", path, added, removed)
	if via != "" {
		head += " · 子任务 " + via
	}
	return head + "\n" + body
}

// clipLines 最多留 n 行，多出来的折成一句说明。
func clipLines(s string, n int) string {
	lines := strings.Split(s, "\n")
	if len(lines) <= n {
		return s
	}
	return strings.Join(lines[:n], "\n") + fmt.Sprintf("\n…（还有 %d 行）", len(lines)-n)
}

type approvalAnswer int

const (
	approvalNone approvalAnswer = iota
	approvalYes
	approvalRemember
	approvalProject
	approvalNo
)

func parseApprovalLine(line string) approvalAnswer {
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return approvalYes
	case "always", "a":
		return approvalRemember
	case "p", "project":
		return approvalProject
	case "n", "no":
		return approvalNo
	default:
		return approvalNone
	}
}

// headlessDecision 保留给旧测试；未识别的输入不再当成拒绝。
func headlessDecision(line string) (allow, remember bool) {
	switch parseApprovalLine(line) {
	case approvalYes:
		return true, false
	case approvalRemember:
		return true, true
	default:
		return false, false
	}
}

func approvalLineRecognized(line string) bool {
	return parseApprovalLine(line) != approvalNone
}

func (h *headlessIO) printf(format string, args ...any) {
	if h == nil || h.out == nil {
		return
	}
	h.mu.Lock()
	fmt.Fprintf(h.out, format, args...)
	h.mu.Unlock()
}

func (h *headlessIO) readLine() (string, error) {
	if h == nil {
		return "", io.EOF
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.readLineLocked()
}

func (h *headlessIO) readLineLocked() (string, error) {
	if h.in == nil {
		return "", io.EOF
	}
	s, err := h.in.ReadString('\n')
	if len(s) == 0 && err != nil {
		return "", err
	}
	return strings.TrimRight(s, "\r\n"), nil
}

func headlessTerminal(h *headlessIO) bool {
	if h == nil || h.out == nil {
		return false
	}
	f, ok := h.out.(*os.File)
	if !ok {
		return false
	}
	return isatty.IsTerminal(f.Fd())
}

func waitCLIMCP(ctx context.Context, mgr *agent.Manager) {
	if mgr == nil || mgr.MCP() == nil {
		return
	}
	wctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	mgr.MCP().WaitReady(wctx)
}

func runHeadless(ctx context.Context, h *headlessIO, mgr *agent.Manager, args cliArgs) error {
	cwd := args.workDir()
	if err := rejectBroadCLIDir(cwd); err != nil {
		return err
	}
	if err := ensureCLIModelConfigured(h, mgr); err != nil {
		return err
	}
	if mgr != nil && cwd != "" {
		// 全局工作目录跟着启动目录走：子会话、审批根、shell cwd 都从这里派生。
		mgr.SetWorkDir(cwd)
	}

	// -p：一次性提问，打印结果就退出，不进 TUI（对齐 claude -p / codex exec）。
	// 没有 -p、也没有终端时，位置参数的任务同样按一次性处理。
	oneShot := args.oneShot() || (args.taskText() != "" && !headlessTerminal(h))
	if oneShot && cliRemote != nil {
		return finishCLIResult(h, args, "", "", fmt.Errorf("执行端已在 %s，一次性提问不会在这边另跑。直接进终端界面", gatewayAddr()))
	}
	if oneShot {
		if format, ferr := args.outputFormat(); ferr != nil {
			return finishCLIResult(h, args, "", "", ferr)
		} else if format == "json" && h != nil {
			h.jsonMode = true
		}
		if err := ctx.Err(); err != nil {
			return finishCLIResult(h, args, "", "", err)
		}
		id, err := ensureCLIAgent(mgr, args.AgentID, cwd, args.Resume)
		if err != nil {
			return finishCLIResult(h, args, "", "", err)
		}
		if err := applyCLIModel(mgr, id, args.Model); err != nil {
			return finishCLIResult(h, args, id, "", err)
		}
		if err := applyCLIPermission(mgr, id, args.Permission); err != nil {
			return finishCLIResult(h, args, id, "", err)
		}
		waitCLIMCP(ctx, mgr)
		// 长任务里模型可能连续几分钟不输出任何东西（长思考、上游慢）。
		// 没有心跳时用户分不清「在干活」还是「卡死了」。
		stopBeat := startHeadlessHeartbeat(h)
		text, err := mgr.RunPrompt(ctx, id, args.taskText())
		stopBeat()
		if h != nil && h.deniedNoTTY {
			if err == nil {
				err = errApprovalNoTTY
			}
		}
		if text == "" && h != nil {
			text = h.finalText
		}
		h.reportVerifyOutcome()
		return finishCLIResult(h, args, id, text, err)
	}

	if headlessTerminal(h) {
		// 只在自己就是执行端时接飞书。接到别人的执行端时，飞书在那边。
		if cliRemote == nil {
			stopFeishu := startCLIFeishu(runtimeAPI, h)
			defer stopFeishu()
		} else {
			if err := adoptRemoteSessions(ctx, mgr, cliRemote); err != nil && h != nil && h.errOut != nil {
				fmt.Fprintf(h.errOut, "没能读到执行端的会话：%s\n", err.Error())
			}
			h.feishuOff = "飞书由正在运行的执行端接管"
		}
		return runTermUI(ctx, h, mgr, args.AgentID, cwd, args.Resume, args.taskText(), args.Model)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	id := args.AgentID
	if args.Resume || id != "" {
		var err error
		id, err = ensureCLIAgent(mgr, args.AgentID, cwd, args.Resume)
		if err != nil {
			return err
		}
		if err := applyCLIModel(mgr, id, args.Model); err != nil {
			return err
		}
	}
	waitCLIMCP(ctx, mgr)
	out := io.Writer(io.Discard)
	if h != nil && h.out != nil {
		out = h.out
	}
	if id != "" {
		fmt.Fprintf(out, "会话 %s（%s）\n", id, shortPath(cwd))
	} else {
		fmt.Fprintf(out, "当前目录 %s（发出第一条消息后才会建会话）\n", shortPath(cwd))
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		fmt.Fprint(out, "> ")
		line, err := h.readLine()
		if err != nil {
			if errors.Is(err, io.EOF) {
				printResumeHint(h, id)
				return nil
			}
			return err
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if line == "/" || line == "/help" {
			fmt.Fprintln(out, slashHelp(cliSlashCommands()))
			continue
		}
		if line == "/quit" || line == "/exit" {
			printResumeHint(h, id)
			return nil
		}
		if id == "" {
			var err error
			id, err = ensureCLIAgent(mgr, "", cwd, false)
			if err != nil {
				fmt.Fprintf(out, "错误：%s\n", err.Error())
				continue
			}
			if err := applyCLIModel(mgr, id, args.Model); err != nil {
				fmt.Fprintf(out, "错误：%s\n", err.Error())
				continue
			}
		}
		if _, err := mgr.RunPrompt(ctx, id, line); err != nil {
			fmt.Fprintf(out, "错误：%s\n", err.Error())
			if ctx.Err() != nil {
				return ctx.Err()
			}
		}
	}
}

var (
	shutdownTrace   *[]string
	shutdownTraceMu sync.Mutex
)

func noteShutdown(step string) {
	shutdownTraceMu.Lock()
	defer shutdownTraceMu.Unlock()
	if shutdownTrace == nil {
		return
	}
	*shutdownTrace = append(*shutdownTrace, step)
}

func shutdownRuntime(api *API, mgr *agent.Manager, gw *gwhost.Host) {
	if api != nil && api.bot != nil {
		api.bot.CloseLive()
		api.bot.Sync(nil)
	}
	if api != nil && api.feishuHold != nil {
		api.feishuHold.Close()
		api.feishuHold = nil
	}
	if planSvc != nil {
		planSvc.Stop()
	}
	if memBridge != nil {
		memBridge.Close()
	}
	if memStore != nil {
		_ = memStore.Close()
	}
	noteShutdown("gateway")
	if gw != nil {
		closeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = gw.Close(closeCtx)
		cancel()
	}
	noteShutdown("manager")
	if mgr != nil {
		if mcps := mgr.MCP(); mcps != nil {
			mcps.Close()
		}
		mgr.Shutdown()
	}
}

const cliUsage = `用法：
  mad                              在当前目录开始（已配置过模型即可直接交代任务）
  mad "任务"                       位置参数是任务（不是目录）
  mad -p "问题"                    只问一次，打完结果退出
  mad -p "问题" --output-format json
                                 只问一次，stdout 只打一条 JSON（适合脚本）
  mad -resume                      接着当前目录最近的会话
  mad -C <目录>                    切到指定目录（默认是当前目录）
  mad version                      看版本。有更新时会写出 mad update
  mad update                       换成 GitHub 上的最新版
  mad -h                           看这段

交互模式（有终端）：
  Shift+Tab 或 /mode 切换审批档：ask → auto → full → readonly → plan
  进度、工具行、改动明细都打在 stderr；stdout 只留模型回答。
  长任务可以用 Esc 停当前这一轮，队列里没跑的会一并清掉。

脚本模式（-p，没有交互终端）：
  写操作、bash 都需要审批，而无终端时审批一律按拒绝，不会偷偷放行。
  只读命令（ls / find / grep / git status / cat 等）自动放行。
  要跑会改环境的命令，先把这个会话改成 auto：
    mad -p "任务" --permission auto
  或把会话档位写进配置（会随会话保存）。

退出码：
  0  成功
  1  未分类失败
  2  参数错误
  3  被审批拒绝
  4  无交互终端且操作需要审批

在仓库里开发：npm run cli（等价于 go run . -headless）。
`

// reportVerifyOutcome 在 verify 没过时说清楚。
//
// 以前 verify 失败只打一行 「✗ verify (error)」就结束了：模型改完就停、
// 人不知道验证没过、也不知道下一步该不该重跑。长任务的收尾门禁不能是黑洞。
func (h *headlessIO) reportVerifyOutcome() {
	if h == nil || h.errOut == nil {
		return
	}
	h.mu.Lock()
	failed := h.verifyFailed
	detail := h.verifyDetail
	h.mu.Unlock()
	if !failed {
		return
	}
	if strings.Contains(detail, "operation not permitted") || strings.Contains(detail, "读不了工作区") {
		fmt.Fprintf(h.errOut, "⚠ 检查没有跑起来：当前进程读不了工作区。这不是编译失败，改代码绕不过去。\n")
		if detail != "" {
			fmt.Fprintf(h.errOut, "   %s\n", detail)
		}
		return
	}
	line := "⚠ 验证未通过，这一轮的改动还不算完成。"
	if detail != "" {
		line += "\n   " + detail
	}
	line += "\n   可以接着说「把 verify 跑绿」让它继续修。"
	fmt.Fprintf(h.errOut, "%s\n", line)
}

// humanSince 把「从 started 到现在」压成一段短时长，用在一行里。
func humanSince(started time.Time) string {
	d := time.Since(started)
	if d < time.Second {
		return "0s"
	}
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
}

// startHeadlessHeartbeat 每 15 秒打一行进度。静默太久才打，
// 正常跑得快的任务不会看到这些行。返回的函数停心跳。
func startHeadlessHeartbeat(h *headlessIO) func() {
	if h == nil || h.errOut == nil || h.jsonMode {
		return func() {}
	}
	const interval = 15 * time.Second
	done := make(chan struct{})
	var once sync.Once

	h.mu.Lock()
	if h.startedAt.IsZero() {
		h.startedAt = time.Now()
	}
	h.lastBeat = time.Now()
	h.mu.Unlock()

	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				h.mu.Lock()
				// 刚有输出就不重复：心跳是「静默太久」的信号，不是计时器。
				idle := time.Since(h.lastBeat)
				tools := h.toolCalls
				last := h.lastTool
				elapsed := humanSince(h.startedAt)
				h.lastBeat = time.Now()
				h.mu.Unlock()
				if idle < interval {
					continue
				}
				line := fmt.Sprintf("… [%s] 仍在进行：已调用 %d 次工具", elapsed, tools)
				if last != "" {
					line += "，最近 " + last
				}
				fmt.Fprintf(h.errOut, "%s\n", line)
			}
		}
	}()

	return func() { once.Do(func() { close(done) }) }
}

// clipRunes 按字符数截断，避免把多字节字符切坏。
func clipRunes(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if n <= 0 || len(r) <= n {
		return string(r)
	}
	return string(r[:n]) + "…"
}
