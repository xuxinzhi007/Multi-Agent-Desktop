package builtin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"multi-agent-desktop/internal/diff"
	"multi-agent-desktop/internal/proc"
	"multi-agent-desktop/internal/shellguard"
	"multi-agent-desktop/internal/tool"
	"multi-agent-desktop/internal/workdir"
)

// Bash 在指定工作目录执行 shell 命令。
//
// 治理要点（每一条都对应一种真实事故）：
//   - 超时后杀整个进程组，否则孙进程会继续持有 stdout，"停止"形同虚设
//   - 输出上限，否则一条 find / 就能撑爆上下文
//   - 非零退出码不是错误，是结果；模型需要看到 stderr 才能自我修正
type Bash struct {
	// WorkDir 是命令的默认工作目录（主根）。不传 cwd 时命令在这里跑。
	WorkDir string
	// ExtraDirs 是主根之外声明的工作区根；cwd 只能落在这些根或主根内。
	ExtraDirs []string
	// Timeout 是这条工具实例的硬上限。0（默认）表示用进程默认
	// （通常 120 秒，可由 config.json 的 commandTimeoutMs 改）。
	// 调用参数 timeout_ms 可以再覆盖这一次。
	Timeout time.Duration
	// MaxOutput 限制 stdout+stderr 合计采集的字节数。
	MaxOutput int
}

func (*Bash) Name() string { return "bash" }

func (*Bash) Present() tool.PresentKind { return tool.PresentLog }

func (*Bash) CacheClass() tool.CacheClass { return tool.CacheRerun }

func (*Bash) Description() string {
	shell := "a POSIX shell (zsh -dfc, or sh -c)"
	if runtime.GOOS == "windows" {
		shell = "PowerShell (-NoProfile -NonInteractive). Do not use bash syntax such as && or heredocs unless you know they work in PowerShell"
	}
	return "Run " + shell + ". Returns stdout and stderr as the command runs (streamed). " +
		"Optional cwd sets the working directory for this command; it must stay inside a declared workspace root, " +
		"otherwise the command is rejected. " +
		"Commands are capped at 120 seconds by default (or config commandTimeoutMs); " +
		"pass timeout_ms to raise or lower the cap for this call. " +
		"On timeout the process group is killed and the output so far is returned with status timeout. " +
		"Prefer read_file/write_file/edit_file for file operations — " +
		"they are validated and reversible. " +
		"Read-only commands (ls, git status, git log, curl without a request body, upload, or -o) " +
		"should be issued together in one turn when they do not depend on each other; they run concurrently. " +
		"Writes, POST/PUT/PATCH/DELETE, and any command that depends on a previous result stay one at a time."
}

// CallConcurrencySafe 只读查询可以跟同一轮的其它读一起跑。写命令独占。
func (*Bash) CallConcurrencySafe(in json.RawMessage) bool {
	var args struct {
		Command string `json:"command"`
	}
	if json.Unmarshal(in, &args) != nil {
		return false
	}
	return shellguard.IsReadOnlyQuery(args.Command)
}

func (*Bash) Writes() bool { return true }

func (*Bash) Schema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"command": {"type": "string"},
			"description": {"type": "string"},
			"cwd": {"type": "string", "description": "Working directory for this command; must be inside a declared workspace root. Defaults to the main root."},
			"timeout_ms": {"type": "integer", "description": "Optional cap in milliseconds for this call. Omit to use the default (120000 ms, or config.json commandTimeoutMs). Raise this for long builds or tests."}
		},
		"required": ["command"],
		"additionalProperties": false
	}`)
}

// Preview 给审批卡看：要跑什么命令、在哪个目录。
// 明显毁盘的写法在这里就拦掉，不浪费用户一次点击。
func (b *Bash) Preview(ctx context.Context, raw json.RawMessage) (tool.Preview, error) {
	var in struct {
		Command string `json:"command"`
		Cwd     string `json:"cwd"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return tool.Preview{}, fmt.Errorf("cannot parse arguments: %v", err)
	}
	cmd := strings.TrimSpace(in.Command)
	if cmd == "" {
		return tool.Preview{}, fmt.Errorf("command must not be empty")
	}
	if blocked, reason := shellguard.Check(cmd); blocked {
		return tool.Preview{Blocked: true, Reason: reason}, nil
	}
	dir, err := b.resolveCwd(in.Cwd)
	if err != nil {
		return tool.Preview{}, err
	}
	if dir == "" {
		dir = "(未设置)"
	}
	// 只读命令不需要审批：无交互终端时审批一律按拒绝，不区分的话
	// 一句 `find . -name '*.go'` 也会被拒，模型只能降级成逐文件读。
	return tool.Preview{
		Title:    "运行命令",
		Detail:   "目录：" + dir + "\n" + cmd,
		ReadOnly: shellguard.IsReadOnly(cmd),
	}, nil
}

// resolveCwd 解析本次命令的工作目录：空回落主根；非空必须落在某个已声明根内。
// 校验顺序与 workdir.Roots.ResolveDir 一致（Abs → EvalSymlinks → 双重 Contains）。
func (b *Bash) resolveCwd(cwd string) (string, error) {
	if workdir.TooBroad(b.WorkDir) {
		return "", fmt.Errorf("%s", workdir.RejectReason)
	}
	roots, err := buildRoots(b.WorkDir, b.ExtraDirs)
	if err != nil {
		return "", err
	}
	return roots.ResolveDir(cwd)
}

func (b *Bash) Execute(ctx context.Context, raw json.RawMessage) tool.Result {
	var in struct {
		Command     string `json:"command"`
		Description string `json:"description"`
		Cwd         string `json:"cwd"`
		TimeoutMS   int    `json:"timeout_ms"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return tool.Fail("cannot parse arguments: %v", err)
	}
	if strings.TrimSpace(in.Command) == "" {
		return tool.Fail("command must not be empty")
	}
	if blocked, reason := shellguard.Check(in.Command); blocked {
		return tool.Result{Status: tool.StatusDenied, Content: "operation blocked by policy: " + reason}
	}
	dir, err := b.resolveCwd(in.Cwd)
	if err != nil {
		return tool.Fail("%v", err)
	}
	// 命令跑完后对比代码工作区签名：sed / 重定向等改了代码文件时标上 WroteCode，
	// 循环收尾就会要求 verify，不能只认 write_file / edit_file。
	before := codeWorktreeFingerprint(dir)
	stamp := func(res tool.Result) tool.Result {
		if bashWroteCode(dir, before) {
			res.Meta.WroteCode = true
		}
		return res
	}

	timeout := b.Timeout
	if in.TimeoutMS > 0 {
		timeout = time.Duration(in.TimeoutMS) * time.Millisecond
	} else {
		timeout = proc.EffectiveTimeout(timeout)
	}
	execCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := proc.CommandContext(execCtx, in.Command)
	if dir != "" {
		cmd.Dir = dir
	}
	// 关键：独立进程组 + 取消时杀整组。
	// shell 派生的子进程不会随父进程退出而退出，
	// 不杀组的话取消 ctx 之后管道仍然打开，上层就永远等不到关闭。
	proc.Setup(cmd)

	var buf bytes.Buffer
	limit := b.MaxOutput
	if limit <= 0 {
		limit = 64 << 10
	}
	// 用 limitWriter 而不是 bytes.Buffer 直接接管道：
	// 超大输出（比如 cat 一个二进制文件）会把内存吃掉
	lw := &limitWriter{w: &buf, n: limit}
	sw := newStreamWriter(execCtx, lw)
	cmd.Stdout = sw
	cmd.Stderr = sw
	defer sw.Flush()

	start := time.Now()
	runErr := cmd.Run()
	dur := int(time.Since(start).Milliseconds())

	out := buf.String()
	code := 0
	if runErr != nil {
		// 先看 ctx：超时被杀时 runErr 是 "signal: killed"，
		// 它同样满足 *exec.ExitError，所以顺序不能反 ——
		// 反了就会把「超时」误报成「退出码 -1」，模型会以为是命令写错了
		// 而不是执行超时，于是重试同一个命令。
		if st, text := toolStatusFromContext(execCtx.Err()); st != "" {
			content := text
			if out != "" {
				content = text + "\n" + out
			}
			return stamp(tool.Result{
				Status:  st,
				Content: content,
				Meta:    tool.Meta{DurationMS: dur},
			})
		}
		if ee, ok := runErr.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			return stamp(tool.Fail("cannot start command: %v", runErr))
		}
	}

	if out == "" {
		out = "(no output)"
	}
	if code != 0 {
		// 非零退出不是「工具坏了」，是「命令失败了」。
		// 明确告诉模型退出码，它才知道该改参数还是该换命令。
		if strings.Contains(out, "operation not permitted") {
			out = "当前进程读不了工作目录（operation not permitted）。这不是命令写错，也不是文件不存在。\n" + out
		}
		return stamp(tool.Result{
			Status:  tool.StatusOK,
			Content: fmt.Sprintf("exit code %d\n%s", code, out),
			Meta:    tool.Meta{DurationMS: dur, ExitCode: code},
		})
	}
	return stamp(tool.Result{
		Status:  tool.StatusOK,
		Content: out,
		Meta:    tool.Meta{DurationMS: dur},
	})

}

// limitWriter 只接受前 n 个字节，其余丢弃并标记。
type limitWriter struct {
	w       *bytes.Buffer
	n       int
	dropped int
}

func (l *limitWriter) Write(p []byte) (int, error) {
	remain := l.n - l.w.Len()
	if remain <= 0 {
		l.dropped += len(p)
		return len(p), nil
	}
	if len(p) > remain {
		l.w.Write(p[:remain])
		l.dropped += len(p) - remain
		return len(p), nil
	}
	return l.w.Write(p)
}

// streamWriter 一边采集完整输出，一边把增量推给界面。
type streamWriter struct {
	mu      sync.Mutex
	lim     *limitWriter
	ctx     context.Context
	pending []byte
}

func newStreamWriter(ctx context.Context, lim *limitWriter) *streamWriter {
	return &streamWriter{lim: lim, ctx: ctx}
}

func (s *streamWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	before := s.lim.w.Len()
	n, err := s.lim.Write(p)
	if kept := s.lim.w.Len() - before; kept > 0 {
		s.pending = append(s.pending, s.lim.w.Bytes()[before:]...)
		s.flushLocked(false)
	}
	return n, err
}

func (s *streamWriter) Flush() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.flushLocked(true)
}

func (s *streamWriter) flushLocked(all bool) {
	if len(s.pending) == 0 {
		return
	}
	if !all {
		i := bytes.LastIndexByte(s.pending, '\n')
		if i < 0 && len(s.pending) < 1024 {
			return
		}
		if i >= 0 {
			tool.EmitOutput(s.ctx, string(s.pending[:i+1]))
			s.pending = append([]byte(nil), s.pending[i+1:]...)
			return
		}
	}
	tool.EmitOutput(s.ctx, string(s.pending))
	s.pending = nil
}

// safePath 把模型给的路径解析成绝对路径，并限制在工作目录内。
//
// 不做这个检查的话，模型可以 read_file("/etc/passwd")。
// 它不是恶意，只是不知道边界在哪 —— 所以边界必须由代码强制。
//
// 多根走 rootsPath；这里保留单根形式，调用方没给附加目录时行为不变。
func safePath(workDir, p string) (string, error) {
	return rootsPath(workDir, nil, p)
}

// buildRoots 由主目录 + 附加目录构造一组工作区根。构造失败（过宽、不存在）
// 时调用方按边界错误返回。
func buildRoots(workDir string, extra []string) (workdir.Roots, error) {
	return workdir.NewRoots(workDir, extra...)
}

// rootsPath 在主目录 + 附加目录这组边界内解析路径。
func rootsPath(workDir string, extra []string, p string) (string, error) {
	if workDir == "" {
		if strings.TrimSpace(p) == "" {
			return "", fmt.Errorf("path must not be empty")
		}
		return filepath.Clean(p), nil
	}
	roots, err := buildRoots(workDir, extra)
	if err != nil {
		return "", err
	}
	return roots.Resolve(p)
}

// ReadFile 读取文本文件，带行号。
//
// 行号是刻意加的：模型拿到行号才能在 edit_file 里精确定位。
// 不带行号的 read_file 会让后续编辑变成"猜位置"。
//
// 没写 limit 时范围是整份文件。格式化之后超过展示预算就停在完整行上，
// 游标是没出现的第一行。显式 limit 划定的区间读完即算完整。
const readPageReserve = 480

type ReadFile struct {
	WorkDir string
	// ExtraDirs 是主根之外声明的工作区根。
	ExtraDirs []string
	// Scope 是文件读取版本所属的 Agent；空值保留无会话作用域的兼容行为。
	Scope string
}

func (*ReadFile) Name() string                { return "read_file" }
func (*ReadFile) Writes() bool                { return false }
func (*ReadFile) Present() tool.PresentKind   { return tool.PresentSpan }
func (*ReadFile) CacheClass() tool.CacheClass { return tool.CacheScan }
func (*ReadFile) Description() string {
	return "Read a text file (with line numbers) or an image file (png/jpeg/gif/webp, returned visually to multimodal models). " +
		"The text you see is one contiguous span. When the footer says 完整：否, pass cursor back to this same tool; " +
		"cursor is the first line not in this page (0-based, same as offset). Do not call restore_observation to continue a read. " +
		"Everything returned stays in context and is re-processed every later turn."
}

// ConcurrencySafe 显式声明：文件本身只读，版本表由互斥锁保护，可在同一轮并发执行。
func (*ReadFile) ConcurrencySafe() bool { return true }

func (*ReadFile) Schema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"path": {"type": "string"},
			"offset": {"type": "integer", "minimum": 0, "description": "0-based line index. Same value as cursor."},
			"cursor": {"type": "integer", "minimum": 0, "description": "Same as offset: the first line not yet returned."},
			"limit": {"type": "integer", "minimum": 1}
		},
		"required": ["path"],
		"additionalProperties": false
	}`)
}

func (r *ReadFile) Execute(ctx context.Context, raw json.RawMessage) tool.Result {
	var in struct {
		Path   string `json:"path"`
		Offset int    `json:"offset"`
		Cursor *int   `json:"cursor"`
		Limit  int    `json:"limit"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return tool.Fail("cannot parse arguments: %v", err)
	}
	abs, err := rootsPath(r.WorkDir, r.ExtraDirs, in.Path)
	if err != nil {
		return tool.Fail("%v", err)
	}

	data, err := os.ReadFile(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return tool.Fail("file not found: %s", in.Path)
		}
		return tool.Fail("cannot read %s: %v", in.Path, err)
	}
	if mime := detectSupportedImage(abs, data); mime != "" {
		if len(data) > 8<<20 {
			return tool.Fail("image %s exceeds 8MB limit (%d bytes)", in.Path, len(data))
		}
		res := tool.OK(fmt.Sprintf("image %s (%s, %d bytes)", in.Path, mime, len(data)))
		res.Image = data
		res.Meta.Path = displayPath(in.Path)
		return res
	}
	if bytes.IndexByte(data[:min(len(data), 512)], 0) >= 0 {
		return tool.Fail("%s looks like a binary file; use bash with an appropriate tool", in.Path)
	}

	lines := strings.Split(string(data), "\n")
	// 末尾换行会切出一个空元素，去掉
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}

	start := in.Offset
	if in.Cursor != nil {
		start = *in.Cursor
	}
	if start < 0 {
		start = 0
	}
	if start > len(lines) {
		start = len(lines)
	}
	rangeEnd := len(lines)
	if in.Limit > 0 && start+in.Limit < rangeEnd {
		rangeEnd = start + in.Limit
	}

	// 按模型真正看到的字节停，停在完整行上。游标就是这里的 end。
	// 版本提示也算在这一页里：它附在内容末尾，漏算就会让注册表再裁一次，
	// 被裁掉的行会被当成数据行扣掉游标，下一页就重复。
	hint := versionHintScoped(r.Scope, abs)
	page := tool.ContentPageBytes - readPageReserve - len(hint)
	if page < 64 {
		page = 64
	}
	var sb strings.Builder
	end := start
	for end < rangeEnd {
		line := fmt.Sprintf("%6d\t%s\n", end+1, lines[end])
		if sb.Len() == 0 && len(line) > page {
			line = clipReadLine(line, page)
			sb.WriteString(line)
			end++
			break
		}
		if sb.Len() > 0 && sb.Len()+len(line) > page {
			break
		}
		sb.WriteString(line)
		end++
	}
	if start >= end {
		sb.WriteString("(empty range)\n")
	}
	// 版本随内容一起回给模型：它必须有机会把 ifVersion 带回来。
	res := tool.OK(sb.String() + hint)
	scope := "path=" + in.Path
	if in.Limit > 0 {
		scope += fmt.Sprintf(" offset=%d limit=%d", start, in.Limit)
	}
	res.Coverage = tool.Coverage{
		Active:   true,
		Span:     true,
		Scope:    scope,
		Covered:  fmt.Sprintf("第 %d–%d 行，文件共 %d 行", start+1, end, len(lines)),
		Complete: end >= rangeEnd,
		Cursor:   strconv.Itoa(end),
		Skip:     start,
	}
	return res
}

// clipReadLine 把超长的一行收到本页预算内，并停在完整字符上。
func clipReadLine(line string, budget int) string {
	if budget < 8 {
		budget = 8
	}
	note := " … [此行超过一页，只保留前缀]\n"
	keep := budget - len(note)
	if keep < 1 {
		keep = 1
	}
	cut := line
	if len(cut) > keep {
		cut = cut[:keep]
	}
	for len(cut) > 0 && !utf8.ValidString(cut) {
		cut = cut[:len(cut)-1]
	}
	return cut + note
}

// WriteFile 写入整个文件。
//
// 明确的写操作，所以 Writes() = true，执行前需要审批。
// 不做"自动创建目录"以外的智能推断 —— 模型应该自己说清楚要写什么。
type WriteFile struct {
	WorkDir   string
	ExtraDirs []string
	Scope     string
}

func (*WriteFile) Name() string { return "write_file" }
func (*WriteFile) Writes() bool { return true }
func (*WriteFile) WritePaths(in json.RawMessage) []string {
	var args struct {
		Path string `json:"path"`
	}
	if json.Unmarshal(in, &args) != nil {
		return nil
	}
	return []string{args.Path}
}
func (*WriteFile) Description() string {
	return "Write content to a file, replacing it entirely. Creates parent directories. " +
		"Use ONLY for new files or small full rewrites. To change part of an existing file, prefer edit_file " +
		"(small unique anchor) or apply_patch (multiple small hunks) — writing a whole large file in one call " +
		"can exceed the output limit and get truncated."
}

func (*WriteFile) Schema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"path": {"type": "string"},
			"content": {"type": "string"},
			"ifVersion": {"type": "string", "description": "read_file 返回的 file version；给出时会被校验，防止覆盖别人在你读过之后的改动"}
		},
		"required": ["path", "content"],
		"additionalProperties": false
	}`)
}

// Preview 先算出「会改成什么样」，审批卡和检查器都靠它。
func (w *WriteFile) Preview(ctx context.Context, raw json.RawMessage) (tool.Preview, error) {
	var in struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return tool.Preview{}, fmt.Errorf("cannot parse arguments: %v", err)
	}
	abs, err := rootsPath(w.WorkDir, w.ExtraDirs, in.Path)
	if err != nil {
		return tool.Preview{}, err
	}
	before, _ := os.ReadFile(abs)
	detail := fmt.Sprintf("覆盖 %s：%d 字节 → %d 字节", in.Path, len(before), len(in.Content))
	if _, err := os.Stat(abs); os.IsNotExist(err) {
		detail = fmt.Sprintf("新建 %s：%d 字节", in.Path, len(in.Content))
	}
	return tool.Preview{
		Title:  "写入文件",
		Detail: detail,
		Diff:   diff.Unified(displayPath(in.Path), string(before), in.Content, 3),
	}, nil
}

func (w *WriteFile) Execute(ctx context.Context, raw json.RawMessage) tool.Result {
	var in struct {
		Path      string `json:"path"`
		Content   string `json:"content"`
		IfVersion string `json:"ifVersion"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return tool.Fail("cannot parse arguments: %v", err)
	}
	abs, err := rootsPath(w.WorkDir, w.ExtraDirs, in.Path)
	if err != nil {
		return tool.Fail("%v", err)
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return tool.Fail("cannot create parent directory: %v", err)
	}
	before, _ := os.ReadFile(abs)
	// 已存在的文件才校验版本；新建文件没有"旧版本"可比，直接放行。
	if _, statErr := os.Stat(abs); statErr == nil {
		if _, err := writeGuardScoped(w.Scope, abs, in.IfVersion); err != nil {
			return tool.Fail("%v", err)
		}
	}
	if err := os.WriteFile(abs, []byte(in.Content), 0o644); err != nil {
		return tool.Fail("cannot write %s: %v", in.Path, err)
	}
	rememberWriteScoped(w.Scope, abs)
	content := fmt.Sprintf("wrote %d bytes to %s", len(in.Content), in.Path)
	if note := goDiagnoseNote(ctx, displayPath(in.Path), in.Content, abs); note != "" {
		content += "\n" + note
	}
	res := tool.OK(content)
	res.Meta.Path = displayPath(in.Path)
	res.Meta.Diff = diff.Unified(displayPath(in.Path), string(before), in.Content, 3)
	return res
}

// EditFile 精确替换。
//
// 要求 oldText 在文件里唯一出现 —— 不唯一就报错而不是"替换第一个"。
// 后者是最容易造成静默错误的操作：模型以为改对了，实际改了另一处。
type EditFile struct {
	WorkDir   string
	ExtraDirs []string
	Scope     string
}

func (*EditFile) Name() string { return "edit_file" }
func (*EditFile) Writes() bool { return true }
func (*EditFile) WritePaths(in json.RawMessage) []string {
	var args struct {
		Path string `json:"path"`
	}
	if json.Unmarshal(in, &args) != nil {
		return nil
	}
	return []string{args.Path}
}
func (*EditFile) Description() string {
	return "Replace an exact string in a file. oldText must appear exactly once. " +
		"Copy it from read_file output. If it differs from the file only in line endings, trailing whitespace " +
		"or one uniform indentation shift, the edit is still applied when that match is unique, and the result says so."
}

func (*EditFile) Schema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"path": {"type": "string"},
			"oldText": {"type": "string"},
			"newText": {"type": "string"},
			"ifVersion": {"type": "string", "description": "read_file 返回的 file version；给出时会被校验，防止覆盖别人在你读过之后的改动"}
		},
		"required": ["path", "oldText", "newText"],
		"additionalProperties": false
	}`)
}

type editPlan struct {
	Path   string
	Abs    string
	Before string
	After  string
	// Hit 记下锚点是逐字节命中还是放宽命中，审批卡和工具结果都要说明。
	Hit anchorHit
}

// plan 做所有只读校验，算出替换后的全文。
// Preview 和 Execute 共用，保证「审批时看到的」就是「真要写的」。
func (e *EditFile) plan(raw json.RawMessage) (editPlan, error) {
	var in struct {
		Path      string `json:"path"`
		OldText   string `json:"oldText"`
		NewText   string `json:"newText"`
		IfVersion string `json:"ifVersion"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return editPlan{}, fmt.Errorf("cannot parse arguments: %v", err)
	}
	if in.OldText == "" {
		return editPlan{}, fmt.Errorf("oldText must not be empty")
	}
	if in.OldText == in.NewText {
		return editPlan{}, fmt.Errorf("oldText and newText are identical; nothing to do")
	}
	abs, err := rootsPath(e.WorkDir, e.ExtraDirs, in.Path)
	if err != nil {
		return editPlan{}, err
	}
	if _, err := writeGuardScoped(e.Scope, abs, in.IfVersion); err != nil {
		return editPlan{}, relGuardError(in.Path, abs, err)
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return editPlan{}, fmt.Errorf("cannot read %s: %v", in.Path, err)
	}
	src := string(data)
	hit, miss := locateAnchor(src, in.OldText, in.NewText)
	switch {
	case miss == nil:
	case miss.Count == 0:
		return editPlan{}, fmt.Errorf(
			"oldText not found in %s. Read the file again and copy the exact text, "+
				"including whitespace and indentation.%s", in.Path, nearbyExcerpt(src, in.OldText, 5))
	case miss.Tier == tierExact:
		return editPlan{}, fmt.Errorf(
			"oldText appears %d times in %s; it must be unique. "+
				"Include more surrounding context to disambiguate.", miss.Count, in.Path)
	default:
		return editPlan{}, fmt.Errorf("%s: %s", in.Path, miss.ambiguity("oldText"))
	}
	return editPlan{
		Path:   in.Path,
		Abs:    abs,
		Before: src,
		After:  hit.apply(src),
		Hit:    hit,
	}, nil
}

func (e *EditFile) Preview(ctx context.Context, raw json.RawMessage) (tool.Preview, error) {
	p, err := e.plan(raw)
	if err != nil {
		return tool.Preview{}, err
	}
	detail := fmt.Sprintf("编辑 %s：%d 字节 → %d 字节", p.Path, len(p.Before), len(p.After))
	if note := p.Hit.previewNote(); note != "" {
		detail += "\n" + note
	}
	return tool.Preview{
		Title:  "编辑文件",
		Detail: detail,
		Diff:   diff.Unified(displayPath(p.Path), p.Before, p.After, 3),
	}, nil
}

func (e *EditFile) Execute(ctx context.Context, raw json.RawMessage) tool.Result {
	p, err := e.plan(raw)
	if err != nil {
		return tool.Fail("%v", err)
	}
	if err := os.WriteFile(p.Abs, []byte(p.After), 0o644); err != nil {
		return tool.Fail("cannot write %s: %v", p.Path, err)
	}
	rememberWriteScoped(e.Scope, p.Abs)
	content := fmt.Sprintf("edited %s (%d bytes -> %d bytes)", p.Path, len(p.Before), len(p.After))
	if note := p.Hit.note(); note != "" {
		content += "\n" + note
	}
	if note := goDiagnoseNote(ctx, displayPath(p.Path), p.After, p.Abs); note != "" {
		content += "\n" + note
	}
	res := tool.OK(content)
	res.Meta.Path = displayPath(p.Path)
	res.Meta.Diff = diff.Unified(displayPath(p.Path), p.Before, p.After, 3)
	return res
}

// displayPath 把相对路径统一成 slash，diff 头里不出现反斜杠。
func displayPath(p string) string {
	return strings.ReplaceAll(filepath.ToSlash(p), "\\", "/")
}

// Register 把 4 个原语工具装进注册表。
func Register(r *tool.Registry, workDir string) {
	RegisterRoots(r, workDir, nil, "")
}

// RegisterRoots 装文件、搜索与 shell 工具。extra 是主根之外声明的工作区根：
// 文件工具与跨根检索覆盖整组根；bash 默认在主根跑，可用 cwd 切到某个已声明根内。
// 无会话调用方走这里，作用域为空。
func RegisterRoots(r *tool.Registry, workDir string, extra []string, observDir string) {
	RegisterRootsScoped(r, workDir, extra, "", observDir)
}

// RegisterRootsScoped 与 RegisterRoots 相同，但把 read → write 的版本状态放进
// 指定 Agent 的作用域，避免一个会话的读写替另一个会话刷新过期检查。
func RegisterRootsScoped(r *tool.Registry, workDir string, extra []string, scope, observDir string) {
	r.Register(&ReadFile{WorkDir: workDir, ExtraDirs: extra, Scope: scope})
	r.Register(&WriteFile{WorkDir: workDir, ExtraDirs: extra, Scope: scope})
	r.Register(&EditFile{WorkDir: workDir, ExtraDirs: extra, Scope: scope})
	r.Register(&Bash{WorkDir: workDir, ExtraDirs: extra})
	r.Register(&Grep{WorkDir: workDir, ExtraDirs: extra})
	r.Register(&Glob{WorkDir: workDir, ExtraDirs: extra})
	r.Register(&ApplyPatch{WorkDir: workDir, ExtraDirs: extra, Scope: scope})
	r.Register(&Verify{WorkDir: workDir, ExtraDirs: extra})
	r.Register(&RepoMap{WorkDir: workDir, ExtraDirs: extra, Scope: scope})
	r.Register(&Changeset{WorkDir: workDir, ExtraDirs: extra})
	r.Register(&WorktreeMerge{WorkDir: workDir, ExtraDirs: extra})
	r.Register(&RestoreObservation{ObservDir: observDir})
	r.Register(&WebFetch{})
	r.Register(&WebSearch{})
}

func detectSupportedImage(path string, data []byte) string {
	if len(data) < 8 {
		return ""
	}
	ct := http.DetectContentType(data)
	switch ct {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return ct
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp":
		if bytes.HasPrefix(data, []byte("RIFF")) && len(data) >= 12 && string(data[8:12]) == "WEBP" {
			return "image/webp"
		}
	}
	return ""
}

func toolStatusFromContext(err error) (tool.Status, string) {
	switch {
	case err == nil:
		return "", ""
	case errors.Is(err, context.DeadlineExceeded):
		return tool.StatusTimeout, "超时"
	case errors.Is(err, context.Canceled):
		return tool.StatusCanceled, "已停止"
	default:
		return "", ""
	}
}
