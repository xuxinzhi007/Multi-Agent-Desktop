package builtin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode"

	"multi-agent-desktop/internal/proc"
	"multi-agent-desktop/internal/shellguard"
	"multi-agent-desktop/internal/tool"
	"multi-agent-desktop/internal/workdir"
)

// Verify 在声称任务完成前跑一次可复现的检查（编译 / 类型检查），
// 把「模型说改完了」变成「有退出码和日志支撑的结论」。
//
// 治理要点：
//   - Writes() = false：只读验证语义，不进审批流，零审批成本。
//     绝不能让它弹出审批卡变成第二个 bash 审批墙。
//   - 默认命令区分 Go 与 TS：Go 侧 `go build ./...`；TS 侧读仓库根
//     config.yaml 的 verify 值。不能拿 TS 的 tsc 命令去验 Go 改动，
//     否则会误判「验过了」。
//   - 失败要回结构化失败：状态、退出码、实际命令、耗时、失败条目 / 包名、
//     前 20 行失败摘要。给模型看的 Content 是人可读摘要，结构化报告放 Meta。
type Verify struct {
	WorkDir   string
	ExtraDirs []string
}

const (
	verifyDefaultTimeoutSec = 180
	verifyMaxTimeoutSec     = 600
	verifyMaxSummaryLines   = 20
	verifyMaxOutput         = 64 << 10
	verifyRawTailBytes      = 4 << 10
)

func (*Verify) Name() string { return "verify" }

func (*Verify) Present() tool.PresentKind { return tool.PresentLog }

func (*Verify) CacheClass() tool.CacheClass { return tool.CacheStamp }

// Writes 恒为 false：验证是只读动作，不触发审批。
func (*Verify) Writes() bool { return false }

func (*Verify) Description() string {
	return "Verify the task actually works before claiming it is done. " +
		"This is the ONLY tool that proves completion: a passing verify is required before " +
		"reporting success — do NOT substitute a single bash run for it. Read-only, no approval prompt. " +
		"scope: \"go\" | \"ts\" | \"both\"; omit to infer from the working directory: " +
		"go.mod and package.json both present → both; only go.mod → go; only package.json → ts; neither → go. " +
		"Default commands: Go runs `go build`, `go vet`, and `go test` on packages changed in git (change-scoped, not a full ./... rebuild or -race/e2e suite); with no Go changes it falls back to `go build ./...`. " +
		"TypeScript uses the `verify:` command from config.yaml if present, otherwise a lightweight package.json `scripts.verify` or `npx tsc --noEmit`; " +
		"a lightweight `scripts.test` is added when present. Scripts that look like full e2e or `go test -race` are skipped as too heavy. " +
		"Independent Go and TypeScript steps run concurrently. " +
		"Failures are attributed: vet warnings in files you did not touch, and tests that also fail on a clean HEAD baseline " +
		"(re-run in a temporary worktree), are reported as pre-existing and do not fail the verify; " +
		"tests green on HEAD but red now are flagged as introduced by your change and must be fixed. " +
		"A pass only covers the commands listed in the report. The report names what this tier did not run; do not call that a full-suite green. " +
		"cmd: optional single build/test command overriding the default (go/npm/npx/pnpm/yarn/cargo/mvn/gradle/pytest/make prefixes only), restricted to the working directory; " +
		"when set, only that command runs and the result states that the default suite was skipped. " +
		"timeoutSec: default 180, upper bound 600."
}

func (*Verify) Schema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"scope": {"type": "string", "enum": ["go", "ts", "both"], "description": "Which check to run. Omit to infer from go.mod / package.json."},
			"cmd": {"type": "string", "description": "Optional single command overriding the default. Runs inside the working directory only."},
			"timeoutSec": {"type": "integer", "minimum": 1, "maximum": 600, "default": 180}
		},
		"additionalProperties": false
	}`)
}

// Timeout 让 Registry 的硬上限覆盖到 verify 的最长允许时间（600s），
// 否则 Registry 默认 120s 会把慢一点的编译误判成超时。
func (*Verify) Timeout() time.Duration { return verifyMaxTimeoutSec * time.Second }

type verifyInput struct {
	Scope      string `json:"scope,omitempty"`
	Cmd        string `json:"cmd,omitempty"`
	TimeoutSec int    `json:"timeoutSec,omitempty"`
}

// verifyStep 是一条待执行的检查。Direct 非空时直 exec（不经 shell）；
// 为空时 Command 是一段交给解释器的脚本。Check 标记 Go 默认步骤的种类
// （build / vet / test），失败归因只对 vet 和 test 生效。
type verifyStep struct {
	Kind    string
	Check   string
	Command string
	Direct  []string
}

// verifyCommand 是单条命令的结构化结局。
type verifyCommand struct {
	Kind       string   `json:"kind"`
	Command    string   `json:"command"`
	Status     string   `json:"status"` // ok / fail / timeout
	ExitCode   int      `json:"exitCode"`
	DurationMS int      `json:"durationMs"`
	ErrorCount int      `json:"errorCount,omitempty"`
	FailedPkgs []string `json:"failedPackages,omitempty"`
	ErrorLines []string `json:"errorLines,omitempty"`
	// RawTail 是失败/超时命令原始输出的尾部，解析漏掉的上下文留给模型看。
	RawTail string `json:"rawTail,omitempty"`
	// Preexisting 是有证据的存量问题（vet 告警在未改动文件里 / 测试在 HEAD 基线上同样红）。
	// 非空时步骤不计失败，但问题必须被看见。
	Preexisting []string `json:"preexisting,omitempty"`
	// Introduced 是基线（HEAD）上绿、现在红的测试：失败由本次改动引入，必须修。
	Introduced []string `json:"introduced,omitempty"`
}

// verifyReport 是整次 verify 的结构化结果。
type verifyReport struct {
	Scope      string          `json:"scope"`
	Status     string          `json:"status"` // ok / fail / timeout
	ExitCode   int             `json:"exitCode"`
	DurationMS int             `json:"durationMs"`
	Commands   []verifyCommand `json:"commands"`
	// ChangedTests 是本次改动涉及的测试文件。非空时"红变绿"要被人看见，
	// 它也是模型可以自证的线索（不是我改的断言，那就是别人改的）。
	ChangedTests []string `json:"changedTests,omitempty"`
	// Override 为 true 表示模型用 cmd 覆盖了默认套件，只跑了这一条。
	Override bool `json:"override,omitempty"`
}

// plan 解析入参，定出 scope 与要跑的步骤。默认命令不是硬编码一条：
// Go / TS 各自有默认命令，both 依序两条。
func (v *Verify) plan(in verifyInput) (scope string, steps []verifyStep, override string, err error) {
	scope = strings.TrimSpace(in.Scope)
	// override 优先：用户明确指定了要跑什么，就不需要推断，也不需要项目标记。
	// 旧顺序是先校验 scope，于是非 Go/Node 目录里连 cmd 都用不了。
	override = strings.TrimSpace(in.Cmd)
	if override != "" {
		if scope == "" {
			scope = inferScope(v.WorkDir)
			if scope == "none" {
				scope = "go" // 仅用于标注，不影响执行
			}
		}
		kind := "go"
		if scope == "ts" {
			kind = "ts"
		}
		return scope, []verifyStep{{Kind: kind, Command: override}}, override, nil
	}

	if scope == "" {
		scope = inferScope(v.WorkDir)
	}
	switch scope {
	case "go", "ts", "both":
	case "none":
		// 目录里既没 go.mod 也没 package.json。旧实现在这里回落 go，
		// 于是 go build ./... 永远报 “does not contain main module” 而直接失败——
		// 实测表现为「改了代码却永远验证不了」，且只花 64ms 就报错。
		return "", nil, "", fmt.Errorf("这个目录既不是 Go module（没有 go.mod）也不是 Node 项目（没有 package.json），不知道该验什么；在正确的项目根目录里重试，或用 cmd 显式指定一条检查命令")
	default:
		return "", nil, "", fmt.Errorf("scope must be go, ts or both, got %q", in.Scope)
	}

	override = strings.TrimSpace(in.Cmd)
	if override != "" {
		// 覆盖模式：只跑这一条命令。kind 取 scope 的首个语言用于标注。
		kind := "go"
		if scope == "ts" {
			kind = "ts"
		}
		return scope, []verifyStep{{Kind: kind, Command: override}}, override, nil
	}
	override = strings.TrimSpace(in.Cmd)
	if override != "" {
		// 覆盖模式：只跑这一条命令。kind 取 scope 的首个语言用于标注。
		kind := "go"
		if scope == "ts" {
			kind = "ts"
		}
		return scope, []verifyStep{{Kind: kind, Command: override}}, override, nil
	}
	switch scope {
	case "go":
		steps = append(steps, goVerifySteps(v.WorkDir)...)
		if st, ok := goTestStep(v.WorkDir); ok {
			steps = append(steps, st)
		}
	case "ts":
		steps = append(steps, tsNativeSteps(v.WorkDir)...)
	case "both":
		steps = append(steps, goVerifySteps(v.WorkDir)...)
		if st, ok := goTestStep(v.WorkDir); ok {
			steps = append(steps, st)
		}
		steps = append(steps, tsNativeSteps(v.WorkDir)...)
	}
	return scope, steps, "", nil
}

// goVerifySteps 是 Go 侧的有序默认检查：build / vet 都只跑本次改动涉及的包。
// 旧版 build 固定 ./...，哪怕只改一行也要冷缓存重编整个模块（实测 1m+）。
// 验证改动就该只编译改动的包（及其依赖）；下游包的编译破坏留给提交前的全量
// build / CI。没有 .go 改动时才回落 ./...（证明模块仍可编译）。两条都走 exec
// 直调，不经 shell；任一条失败整体判 fail。默认不跑全量 go test（太慢）。
func goVerifySteps(workDir string) []verifyStep {
	pkgs := affectedGoPackages(gitChangedFiles(workDir))
	buildArgs := []string{"go", "build"}
	buildCmd := "go build"
	if len(pkgs) > 0 {
		buildArgs = append(buildArgs, pkgs...)
		buildCmd += " " + strings.Join(pkgs, " ")
	} else {
		buildArgs = append(buildArgs, "./...")
		buildCmd += " ./..."
	}
	steps := []verifyStep{
		{Kind: "go", Check: "build", Command: buildCmd, Direct: buildArgs},
	}
	if len(pkgs) > 0 {
		steps = append(steps, verifyStep{
			Kind:    "go",
			Check:   "vet",
			Command: "go vet " + strings.Join(pkgs, " "),
			Direct:  append([]string{"go", "vet"}, pkgs...),
		})
	}
	return steps
}

// inferScope 按目录里的标记文件确定性推断语言范围。
func inferScope(workDir string) string {
	hasGo := fileExists(filepath.Join(workDir, "go.mod"))
	hasTS := fileExists(filepath.Join(workDir, "package.json"))
	switch {
	case hasGo && hasTS:
		return "both"
	case hasGo:
		return "go"
	case hasTS:
		return "ts"
	default:
		return "none"
	}
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

// verifyCmdDeniedReason 是 override 命令不在白名单时给模型的结构化说明。
// 引导它改走 bash：bash 是有审批的写/执行通道，verify 不背这个口子。
const verifyCmdDeniedReason = "verify 只接受构建/测试类命令（go build/test/vet/list/mod；" +
	"npm/pnpm/yarn test/lint/build/run build；npx tsc/eslint；cargo build/test/check/clippy；" +
	"mvn/gradle test/build/compile；python -m pytest；make）。其他命令请用 bash（会走审批）。"

// verifyCommandAllowed 用前缀白名单判断 override 是否属于构建/测试类命令。
// 返回空串表示放行；否则返回拒绝原因。
func verifyCommandAllowed(workDir, cmd string) (string, bool) {
	argv, ok := splitArgv(cmd)
	if !ok || len(argv) == 0 {
		return "cmd must be a single parseable command", false
	}
	bin := strings.TrimSuffix(strings.ToLower(argv[0]), ".exe")
	switch bin {
	case "go":
		if len(argv) < 2 || !stringIn(argv[1], "build", "test", "vet", "list", "mod") {
			return verifyCmdDeniedReason, false
		}
	case "npm", "pnpm", "yarn":
		if !pkgScriptAllowed(argv) {
			return verifyCmdDeniedReason, false
		}
	case "npx":
		if len(argv) < 2 || !stringIn(argv[1], "tsc", "eslint", "tslint", "biome") {
			return verifyCmdDeniedReason, false
		}
	case "cargo":
		if len(argv) < 2 || !stringIn(argv[1], "build", "test", "check", "clippy") {
			return verifyCmdDeniedReason, false
		}
	case "mvn":
		if len(argv) < 2 || !stringIn(argv[1], "test", "build", "compile") {
			return verifyCmdDeniedReason, false
		}
	case "gradle":
		if len(argv) < 2 || !stringIn(argv[1], "test", "build", "compile") {
			return verifyCmdDeniedReason, false
		}
	case "python", "python3", "py":
		if len(argv) < 3 || argv[1] != "-m" || argv[2] != "pytest" {
			return verifyCmdDeniedReason, false
		}
	case "make":
		if _, err := os.Stat(filepath.Join(workDir, "Makefile")); err != nil {
			return "make 仅在工作目录存在 Makefile 时允许", false
		}
	default:
		return verifyCmdDeniedReason, false
	}
	return "", true
}

// pkgScriptAllowed 放行包管理器的 test/lint/build，以及 `run test/lint/build`。
func pkgScriptAllowed(argv []string) bool {
	if len(argv) < 2 {
		return false
	}
	if stringIn(argv[1], "test", "lint", "build") {
		return true
	}
	return argv[1] == "run" && len(argv) >= 3 && stringIn(argv[2], "test", "lint", "build")
}

func stringIn(v string, all ...string) bool {
	for _, a := range all {
		if v == a {
			return true
		}
	}
	return false
}

// splitArgv 做引号感知的简单分词，只用于白名单前缀判断，不交给 shell 重组。
func splitArgv(s string) ([]string, bool) {
	var out []string
	var cur strings.Builder
	var single, double bool
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
	for _, r := range s {
		switch {
		case r == '\'' && !double:
			single = !single
		case r == '"' && !single:
			double = !double
		case unicode.IsSpace(r) && !single && !double:
			flush()
		default:
			cur.WriteRune(r)
		}
	}
	flush()
	if single || double {
		return nil, false
	}
	return out, true
}

var (
	goFailPkgRe = regexp.MustCompile(`^(?:#|FAIL)\s+(\S+)`)
	tsErrorRe   = regexp.MustCompile(`error TS\d+`)
)

func (v *Verify) Execute(ctx context.Context, raw json.RawMessage) tool.Result {
	var in verifyInput
	if err := json.Unmarshal(raw, &in); err != nil {
		res := tool.Fail("cannot parse arguments: %v", err)
		res.Meta.BadArgs = true
		return res
	}
	if workdir.TooBroad(v.WorkDir) {
		return tool.Fail("%s", workdir.RejectReason)
	}

	timeoutSec := in.TimeoutSec
	if timeoutSec <= 0 {
		timeoutSec = verifyDefaultTimeoutSec
	}
	if timeoutSec > verifyMaxTimeoutSec {
		timeoutSec = verifyMaxTimeoutSec
	}

	scope, steps, override, err := v.plan(in)
	if err != nil {
		res := tool.Fail("%v", err)
		res.Meta.BadArgs = true
		return res
	}

	if override != "" {
		// 覆盖命令的安全边界：单条命令、不允许换行链式拼接、前缀白名单、
		// 最后再过一遍毁盘黑名单。verify 零审批，绝不能变成第二个任意 shell。
		if strings.ContainsAny(override, "\n\r") {
			res := tool.Fail("cmd must be a single command; newlines are not allowed")
			res.Meta.BadArgs = true
			return res
		}
		if reason, ok := verifyCommandAllowed(v.WorkDir, override); !ok {
			res := tool.Fail("%s", reason)
			res.Meta.BadArgs = true
			return res
		}
		if blocked, reason := shellguard.Check(override); blocked {
			return tool.Result{
				Status:  tool.StatusDenied,
				Content: "operation blocked by policy: " + reason,
			}
		}
	}

	timeout := time.Duration(timeoutSec) * time.Second
	rep := verifyReport{
		Scope:        scope,
		ChangedTests: changedTestFiles(gitChangedFiles(v.WorkDir)),
		Override:     override != "",
	}
	start := time.Now()
	rep.Commands = v.runSteps(ctx, steps, timeout)
	rep.DurationMS = int(time.Since(start).Milliseconds())
	overall := "ok"
	overallCode := 0
	for _, vc := range rep.Commands {
		switch vc.Status {
		case "timeout":
			overall = "timeout"
		case "fail":
			if overall != "timeout" {
				overall = "fail"
			}
			overallCode = vc.ExitCode
		case "blocked":
			if overall == "ok" {
				overall = "blocked"
			}
		case "environment":
			if overall == "ok" || overall == "fail" {
				overall = "environment"
			}
		case "canceled":
			if overall == "ok" {
				overall = "fail"
			}
		}
	}
	rep.Status = overall
	rep.ExitCode = overallCode

	res := tool.Result{Content: renderVerifyReport(rep)}
	switch overall {
	case "ok":
		res.Status = tool.StatusOK
	case "timeout":
		res.Status = tool.StatusTimeout
	default:
		res.Status = tool.StatusError
	}
	res.Meta.ExitCode = overallCode
	res.Meta.DurationMS = rep.DurationMS
	res.Meta.Path = strings.Join(verifyCommands(rep.Commands), " | ")
	// 结构化报告放进 Meta：本工具不产生统一 diff，复用 Diff 字段承载 JSON 报告。
	if b, err := json.Marshal(rep); err == nil {
		res.Meta.Diff = string(b)
	}
	return res
}

// runSteps 跑一组检查：Go 与 TS 两组彼此独立，并发执行以缩短墙钟；
// 组内保持原有顺序（先 build 再 vet 再测）。一组失败不会取消另一组，
// 好让模型一次看到两侧的红。取消或超时仍走 ctx。
func (v *Verify) runSteps(ctx context.Context, steps []verifyStep, timeout time.Duration) []verifyCommand {
	out := make([]verifyCommand, len(steps))
	if len(steps) == 0 {
		return out
	}
	var goIdx, otherIdx []int
	for i, step := range steps {
		if step.Kind == "go" {
			goIdx = append(goIdx, i)
		} else {
			otherIdx = append(otherIdx, i)
		}
	}
	runGroup := func(idxs []int) {
		for _, i := range idxs {
			out[i] = v.runStep(ctx, steps[i], timeout)
		}
	}
	if len(goIdx) == 0 || len(otherIdx) == 0 {
		runGroup(append(goIdx, otherIdx...))
		return out
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); runGroup(goIdx) }()
	go func() { defer wg.Done(); runGroup(otherIdx) }()
	wg.Wait()
	return out
}

// runStep 跑单条检查，采集输出并解析失败摘要。
func (v *Verify) runStep(ctx context.Context, step verifyStep, timeout time.Duration) verifyCommand {
	execCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var cmd *exec.Cmd
	switch {
	case len(step.Direct) > 0:
		// 固定的 go build 直调，不经 shell：少一层转义，少一个注入面。
		cmd = exec.CommandContext(execCtx, step.Direct[0], step.Direct[1:]...)
	default:
		// 自由命令（config.yaml 的 verify 值 / 模型覆盖）必须经过解释器拆分：
		// Windows 用 cmd /c，其它平台用 sh -c。
		if runtime.GOOS == "windows" {
			cmd = exec.CommandContext(execCtx, "cmd", "/c", step.Command)
		} else {
			cmd = exec.CommandContext(execCtx, "sh", "-c", step.Command)
		}
	}
	cmd.Dir = v.WorkDir
	proc.Setup(cmd)

	var buf bytes.Buffer
	lw := &limitWriter{w: &buf, n: verifyMaxOutput}
	cmd.Stdout = lw
	cmd.Stderr = lw

	start := time.Now()
	runErr := cmd.Run()
	dur := int(time.Since(start).Milliseconds())
	out := buf.String()

	vc := verifyCommand{Kind: step.Kind, Command: step.Command, DurationMS: dur}

	// 先判 ctx：超时被杀时 runErr 是 signal: killed，顺序反了会把超时误报成退出码。
	// 取消与超时必须分开：停止时显示已停止，不要写成超时。
	if st, text := toolStatusFromContext(execCtx.Err()); st != "" {
		if st == tool.StatusCanceled {
			vc.Status = "canceled"
		} else {
			vc.Status = "timeout"
		}
		vc.ErrorLines = takeLines(strings.Split(out, "\n"), verifyMaxSummaryLines)
		if len(vc.ErrorLines) == 0 {
			vc.ErrorLines = []string{text}
		}
		vc.RawTail = tailOutput(out, verifyRawTailBytes)
		return vc
	}

	code := 0
	if runErr != nil {
		ee, ok := runErr.(*exec.ExitError)
		if !ok {
			if st, line := verifyEnvironmentStatus(out + "\n" + runErr.Error()); st != "" {
				vc.Status = st
				vc.ErrorLines = []string{line}
				vc.RawTail = tailOutput(out, verifyRawTailBytes)
				return vc
			}
			vc.Status = "fail"
			vc.ErrorLines = []string{runErr.Error()}
			vc.RawTail = tailOutput(out, verifyRawTailBytes)
			return vc
		}
		code = ee.ExitCode()
	}
	vc.ExitCode = code
	if code == 0 {
		vc.Status = "ok"
		return vc
	}

	if st, line := verifyEnvironmentStatus(out + "\n" + runErrString(runErr)); st != "" {
		vc.Status = st
		vc.ErrorLines = []string{line}
		vc.RawTail = tailOutput(out, verifyRawTailBytes)
		return vc
	}
	vc.Status = "fail"
	vc.FailedPkgs, vc.ErrorLines, vc.ErrorCount = parseFailure(step.Kind, out)
	vc.RawTail = tailOutput(out, verifyRawTailBytes)
	// 失败归因：存量问题（未触碰文件的 vet 告警 / HEAD 基线同样红的测试）
	// 不该逼模型去修无关代码；基线绿而现在红的测试要点名是本次引入。
	v.attributeFailure(ctx, step, &vc, out, timeout)
	return vc
}

func hostAccessDenied(s string) bool {
	return strings.Contains(s, "operation not permitted")
}

// verifyEnvironmentStatus 把读不了目录、磁盘满、命令不存在收成停机原因。
// 这类失败再跑一次也不会变成编译错误。
func verifyEnvironmentStatus(s string) (status, line string) {
	switch {
	case hostAccessDenied(s):
		return "blocked", "当前进程读不了工作区（operation not permitted）"
	case strings.Contains(s, "no space left on device") || strings.Contains(s, "ENOSPC"):
		return "environment", "磁盘满了，检查没有跑完"
	case strings.Contains(s, "executable file not found") || strings.Contains(s, "command not found"):
		return "environment", "检查要用的命令不存在"
	default:
		return "", ""
	}
}

func runErrString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// parseFailure 从编译 / 类型检查输出里挑失败包名与关键错误行。
func parseFailure(kind, out string) (pkgs []string, lines []string, errCount int) {
	pkgSeen := map[string]bool{}
	for _, raw := range strings.Split(out, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		switch kind {
		case "go":
			if m := goFailPkgRe.FindStringSubmatch(line); m != nil && !pkgSeen[m[1]] {
				pkgSeen[m[1]] = true
				pkgs = append(pkgs, m[1])
			}
			// 只看 error/FAIL 会漏掉 go 的另一种失败形态：
			// `pattern ./...: directory prefix . does not contain main module`
			// 这类不含 error 字样的行。它们是唯一的线索，不能丢。
			switch {
			case strings.Contains(line, "error"),
				strings.Contains(line, "FAIL"),
				strings.Contains(line, "pattern "),
				strings.Contains(line, "does not contain"),
				strings.Contains(line, "cannot find"),
				strings.Contains(line, "no Go files"),
				strings.Contains(line, "undefined:"),
				strings.Contains(line, "cannot use"):
				lines = append(lines, line)
			}
		default:
			if tsErrorRe.MatchString(line) {
				errCount++
				lines = append(lines, line)
			}
		}
	}
	lines = takeLines(lines, verifyMaxSummaryLines)
	return pkgs, lines, errCount
}

// renderVerifyReport 生成给模型看的人可读摘要。
func renderVerifyReport(rep verifyReport) string {
	var b strings.Builder
	verb := map[string]string{"ok": "通过", "fail": "失败", "timeout": "超时", "canceled": "已停止", "blocked": "没有跑起来", "environment": "没有跑起来"}[rep.Status]
	fmt.Fprintf(&b, "verify: %s（scope: %s，%d 条命令，共 %dms）", verb, rep.Scope, len(rep.Commands), rep.DurationMS)
	if rep.Status == "blocked" {
		b.WriteString("\n当前进程读不了工作区（operation not permitted）。检查没有执行，这不是编译错误。")
	}
	if rep.Override {
		b.WriteString("\n注意：本次只跑了覆盖命令（cmd），默认检查套件被跳过。")
	}

	if len(rep.ChangedTests) > 0 {
		fmt.Fprintf(&b, "\n注意：本次改动包含测试文件（%s）。测试从红变绿时，先确认是通过实现修好的，还是断言被放宽了。",
			strings.Join(rep.ChangedTests, ", "))
	}
	for _, vc := range rep.Commands {
		fmt.Fprintf(&b, "\n[%s] %s — ", vc.Kind, vc.Command)
		switch vc.Status {
		case "ok":
			if len(vc.Preexisting) > 0 {
				why := "告警都在这次没改的文件里"
				if strings.HasPrefix(vc.Command, "go test") {
					why = "基线复跑：这些测试在干净的 HEAD 上同样失败"
				}
				b.WriteString(fmt.Sprintf("exit %d，%dms — 仅存量问题，不计失败。%s：", vc.ExitCode, vc.DurationMS, why))
				for _, l := range vc.Preexisting {
					b.WriteString("\n  存量: " + l)
				}
			} else {
				b.WriteString(fmt.Sprintf("exit 0，%dms", vc.DurationMS))
			}
		case "timeout":
			b.WriteString(fmt.Sprintf("超时（%dms）", vc.DurationMS))
		default:
			detail := fmt.Sprintf("exit %d，%dms", vc.ExitCode, vc.DurationMS)
			if vc.ErrorCount > 0 {
				detail += fmt.Sprintf("，%d 个错误", vc.ErrorCount)
			}
			if len(vc.FailedPkgs) > 0 {
				detail += "，失败包：" + strings.Join(vc.FailedPkgs, ", ")
			}
			b.WriteString(detail)
		}
		if len(vc.Introduced) > 0 {
			b.WriteString("\n⚠ 基线（HEAD）上这些测试是通过的，失败由本次改动引入，必须修：" + strings.Join(vc.Introduced, ", "))
		}
		if len(vc.ErrorLines) > 0 {
			b.WriteString("\n失败摘要：")
			for _, l := range vc.ErrorLines {
				b.WriteString("\n  " + l)
			}
		}
		// 解析不出失败行时别静默：把原始尾巴贴出来。
		// 否则用户只看到「失败（3 条命令 64ms）」，不知道错在哪。
		if vc.Status != "ok" && len(vc.ErrorLines) == 0 {
			if tail := strings.TrimSpace(vc.RawTail); tail != "" {
				b.WriteString("\n失败输出：\n  " + strings.ReplaceAll(tail, "\n", "\n  "))
			} else {
				b.WriteString("\n失败输出：（命令没有任何输出就失败了，检查命令本身是否适用于这个目录）")
			}
		}
		if vc.Status != "ok" && vc.RawTail != "" {
			b.WriteString("\n原始输出尾部：\n  " + strings.ReplaceAll(vc.RawTail, "\n", "\n  "))
		}
	}

	if rep.Status == "ok" {
		b.WriteString("\n上面列出的检查通过，可以就这次改动声称完成。")
		if note := defaultTierNote(rep); note != "" {
			b.WriteString("\n" + note)
		}
		for _, vc := range rep.Commands {
			if len(vc.Preexisting) > 0 {
				b.WriteString("标注的存量问题与本次改动无关，不要顺手去修。")
				break
			}
		}
	} else if rep.Status == "blocked" {
		b.WriteString("\n不要把这次改动说成已经完成，也不要改代码来绕过这个错误。进程能读工作区之后再跑 verify。")
	} else if rep.Status == "environment" {
		b.WriteString("\n这是环境问题（磁盘满或命令不存在），不是这次改动的编译失败。不要改代码绕过，也不要宣称完成。")
	} else {
		b.WriteString("\n检查未通过：修复上面的失败后重新调用 verify，通过前不要声称完成。")
	}
	return b.String()
}

// defaultTierNote 说明这次默认档没跑什么。cmd 覆盖已经另有一句，这里不再叠。
func defaultTierNote(rep verifyReport) string {
	if rep.Override {
		return ""
	}
	var goTest, fullGoTest, ts bool
	for _, c := range rep.Commands {
		switch c.Kind {
		case "go":
			if strings.HasPrefix(c.Command, "go test") {
				goTest = true
				if strings.Contains(c.Command, "./...") {
					fullGoTest = true
				}
			}
		case "ts":
			ts = true
		}
	}
	var skip []string
	if goTest && !fullGoTest {
		skip = append(skip, "go test -race", "go test ./...")
	}
	if ts {
		skip = append(skip, "带 -race 或 e2e 的 npm run verify")
	}
	if len(skip) == 0 {
		return ""
	}
	return "没跑：" + strings.Join(skip, "、") + "。要这些用 npm run verify，或 verify 的 cmd。"
}

func verifyCommands(cmds []verifyCommand) []string {
	out := make([]string, 0, len(cmds))
	for _, c := range cmds {
		out = append(out, c.Command)
	}
	return out
}

func takeLines(lines []string, n int) []string {
	if len(lines) > n {
		lines = lines[:n]
	}
	return lines
}

// tailOutput 取输出末尾 n 字节；结论通常在末尾，和 Registry 截断口径一致。
func tailOutput(out string, n int) string {
	if len(out) <= n {
		return strings.TrimSpace(out)
	}
	return strings.TrimSpace(out[len(out)-n:])
}
