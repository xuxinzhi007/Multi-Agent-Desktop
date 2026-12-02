package builtin

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"multi-agent-desktop/internal/tool"
)

func newVerifyRegistry(t *testing.T, dir string) *tool.Registry {
	t.Helper()
	r := tool.NewRegistry()
	RegisterRoots(r, dir, nil, "")
	return r
}

// repoRoot 从测试目录（internal/tool/builtin）回到仓库根，供需要真实模块的用例使用。
func repoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Clean(filepath.Join(wd, "..", "..", ".."))
}

// (c) 默认 scope 路径不带 cmd：即使审批人全部拒绝，verify 也不进审批墙。
func TestVerifySkipsApproval(t *testing.T) {
	r := newVerifyRegistry(t, tmpDir(t))
	r.Approver = denyApprover{}

	res := r.Invoke(context.Background(), tool.Call{
		ID: "c1", Name: "verify", Input: json.RawMessage(`{}`),
	})
	if res.Status == tool.StatusDenied {
		t.Fatalf("verify default path must not require approval, got denied: %s", res.Content)
	}
}

// 通过：白名单内的 go 命令真实跑成功，状态 ok、退出码 0。
func TestVerifySuccess(t *testing.T) {
	v := &Verify{WorkDir: repoRoot(t)}

	in, _ := json.Marshal(verifyInput{Cmd: "go list ./internal/tool/..."})
	res := v.Execute(context.Background(), in)
	if res.Status != tool.StatusOK {
		t.Fatalf("status = %q, want ok: %s", res.Status, res.Content)
	}
	if res.Meta.ExitCode != 0 {
		t.Fatalf("exitCode = %d, want 0", res.Meta.ExitCode)
	}
	if !strings.Contains(res.Content, "exit 0") {
		t.Fatalf("content = %q", res.Content)
	}

	rep := decodeVerifyReport(t, res)
	if rep.Status != "ok" || len(rep.Commands) != 1 {
		t.Fatalf("report = %+v", rep)
	}
	if rep.Commands[0].Status != "ok" {
		t.Fatalf("command = %+v", rep.Commands[0])
	}
}

// (b) go test 在白名单内，放行并真实执行成功。
// 用临时通过模块，避免内层 go test 递归跑回本包测试。
func TestVerifyAllowsGoTest(t *testing.T) {
	skipSlow(t)
	dir := tempPassModule(t)
	v := &Verify{WorkDir: dir}

	in, _ := json.Marshal(verifyInput{Cmd: "go test ./..."})
	res := v.Execute(context.Background(), in)
	if res.Status != tool.StatusOK {
		t.Fatalf("status = %q, want ok: %s", res.Status, res.Content)
	}
	if res.Meta.ExitCode != 0 {
		t.Fatalf("exitCode = %d, want 0", res.Meta.ExitCode)
	}
}

// 失败：非零退出要解析出失败摘要，状态是 error 而不是 ok。
func TestVerifyFailureParsesSummary(t *testing.T) {
	// 单元层：合成 Go / TS 输出，验证失败包名与错误条目解析。
	goPkgs, goLines, _ := parseFailure("go", "# m/internal/foo\n./main.go:3:5: error: undeclared: x\nFAIL\tm/internal/foo\n")
	if len(goPkgs) == 0 || !strings.Contains(strings.Join(goLines, "\n"), "undeclared") {
		t.Fatalf("go parse = pkgs=%v lines=%v", goPkgs, goLines)
	}
	_, tsLines, tsCount := parseFailure("ts", "src/a.ts(1,1): error TS2304: Cannot find name 'x'.\nsrc/b.ts(2,2): error TS2305: ...\n")
	if tsCount != 2 || len(tsLines) != 2 {
		t.Fatalf("ts parse = count=%d lines=%v", tsCount, tsLines)
	}

	// 执行层：空模块目录里 go test 必然失败，回结构化失败而不是 panic。
	dir := tmpDir(t)
	v := &Verify{WorkDir: dir}
	in, _ := json.Marshal(verifyInput{Cmd: "go test ./..."})
	res := v.Execute(context.Background(), in)
	if res.Status != tool.StatusError {
		t.Fatalf("status = %q, want error: %s", res.Status, res.Content)
	}
	if res.Meta.ExitCode != 1 {
		t.Fatalf("exitCode = %d, want 1", res.Meta.ExitCode)
	}
	rep := decodeVerifyReport(t, res)
	if rep.Status != "fail" {
		t.Fatalf("report status = %q", rep.Status)
	}
	if len(rep.Commands[0].ErrorLines) == 0 && rep.Commands[0].RawTail == "" {
		t.Fatalf("expected failure output, report = %+v", rep.Commands[0])
	}
}

// 超时：短 timeout 加长命令必须回 timeout 状态，不能混进普通失败。
// 白名单在 Execute 层；这里直接跑 runner，验证超时判定路径。
func TestVerifyTimeout(t *testing.T) {
	dir := tmpDir(t)
	v := &Verify{WorkDir: dir}

	var script string
	if runtime.GOOS == "windows" {
		// timeout 在带重定向的自动化终端里会直接报 Input redirection is not supported；
		// ping 的每次回包间隔提供可取消的真实等待，适合验证 runStep 的超时分支。
		script = "ping 127.0.0.1 -n 4 >nul"
	} else {
		script = "sleep 3"
	}
	step := verifyStep{Kind: "ts", Command: script}
	vc := v.runStep(context.Background(), step, time.Second)

	if vc.Status != "timeout" {
		t.Fatalf("status = %q, want timeout: %+v", vc.Status, vc)
	}
}

// 超长输出由 Registry 统一截断：verify 自己不另搞一套截断口径，
// 行为与其它工具一致（StatusTruncated + Meta.Truncated）。
func TestVerifyOutputTruncatedByRegistry(t *testing.T) {
	skipSlow(t)
	dir := tempFailModule(t)
	r := tool.NewRegistry()
	r.MaxResultBytes = 512
	RegisterRoots(r, dir, nil, "")

	in, _ := json.Marshal(verifyInput{Cmd: "go test ./..."})
	res := r.Invoke(context.Background(), tool.Call{
		ID: "c1", Name: "verify", Input: in,
	})

	if res.Status != tool.StatusTruncated {
		t.Fatalf("status = %q, want truncated: %s", res.Status, res.Content)
	}
	if !res.Meta.Truncated || res.Meta.BytesRaw <= 512 {
		t.Fatalf("meta = %+v", res.Meta)
	}
	if res.Meta.BytesSent >= res.Meta.BytesRaw {
		t.Fatalf("sent %d should be < raw %d", res.Meta.BytesSent, res.Meta.BytesRaw)
	}
}

// (a) 非构建/测试类命令被白名单拒绝，且根本不执行。
func TestVerifyRejectsUnwhitelistedCommand(t *testing.T) {
	dir := tmpDir(t)
	marker := filepath.Join(dir, "marker-dir")
	if err := os.MkdirAll(marker, 0o755); err != nil {
		t.Fatal(err)
	}
	v := &Verify{WorkDir: dir}

	in, _ := json.Marshal(verifyInput{Cmd: "rm -rf " + marker})
	res := v.Execute(context.Background(), in)

	if res.Status != tool.StatusError || !res.Meta.BadArgs {
		t.Fatalf("status = %q meta = %+v, want bad-args failure", res.Status, res.Meta)
	}
	if !strings.Contains(res.Content, "bash") {
		t.Fatalf("reject reason should point to bash: %s", res.Content)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("rejected command must not have executed; marker dir is gone")
	}
}

// scope 推断：按 go.mod / package.json 确定性落档。
func TestVerifyInferScope(t *testing.T) {
	cases := []struct {
		name    string
		goMod   bool
		pkgJSON bool
		want    string
	}{
		// 两种标记都没有时不再回落 go：回落会让 go build ./... 报
		// “does not contain main module” 而直接失败，表现为「改了代码却永远验证不了」。
		// 现在返回 none，由 plan 报一句人话。
		{"neither returns none", false, false, "none"},
		{"go only", true, false, "go"},
		{"ts only", false, true, "ts"},
		{"both", true, true, "both"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := tmpDir(t)
			if tc.goMod {
				os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module m\n"), 0o644)
			}
			if tc.pkgJSON {
				os.WriteFile(filepath.Join(dir, "package.json"), []byte("{}\n"), 0o644)
			}
			if got := inferScope(dir); got != tc.want {
				t.Fatalf("inferScope = %q, want %q", got, tc.want)
			}
		})
	}
}

// 默认命令选择：Go 是 build+vet 两条有序直调；TS 读 config.yaml；both 依序三者。
func TestVerifyDefaultCommands(t *testing.T) {
	t.Run("go default builds; vet and test follow git changes", func(t *testing.T) {
		dir := tmpDir(t)
		os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module m\n"), 0o644)
		v := &Verify{WorkDir: dir}

		scope, steps, _, err := v.plan(verifyInput{Scope: "go"})
		if err != nil {
			t.Fatal(err)
		}
		// 没有 git 改动：只 build，不跑无的放矢的全量 vet。
		if scope != "go" || len(steps) != 1 || steps[0].Command != "go build ./..." {
			t.Fatalf("scope=%s steps=%+v", scope, steps)
		}

		// 有改动：build + 改动包 vet + 改动包 test，都直调不经 shell。
		runGit(t, dir, "init", "-q")
		runGit(t, dir, "config", "user.email", "t@example.com")
		runGit(t, dir, "config", "user.name", "t")
		os.WriteFile(filepath.Join(dir, "a.go"), []byte("package m\n"), 0o644)
		runGit(t, dir, "add", ".")
		runGit(t, dir, "commit", "-qm", "init")
		os.WriteFile(filepath.Join(dir, "a.go"), []byte("package m\n\nvar X = 1\n"), 0o644)
		_, steps, _, err = v.plan(verifyInput{Scope: "go"})
		if err != nil {
			t.Fatal(err)
		}
		if len(steps) != 3 {
			t.Fatalf("有改动时应 build+vet+test：%+v", steps)
		}
		if steps[1].Check != "vet" || steps[2].Check != "test" {
			t.Fatalf("步骤顺序/种类错：%+v", steps)
		}
		for _, s := range steps {
			if len(s.Direct) == 0 {
				t.Fatal("go default steps should run direct without shell")
			}
		}
	})

	t.Run("ts default reads config.yaml", func(t *testing.T) {
		dir := tmpDir(t)
		os.WriteFile(filepath.Join(dir, "package.json"), []byte("{}\n"), 0o644)
		os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("verify: \"npx tsc --noEmit\"\n"), 0o644)
		v := &Verify{WorkDir: dir}

		_, steps, _, err := v.plan(verifyInput{Scope: "ts"})
		if err != nil {
			t.Fatal(err)
		}
		if steps[0].Command != "npx tsc --noEmit" {
			t.Fatalf("ts default command = %q", steps[0].Command)
		}
	})

	t.Run("both runs build then ts; vet follows git changes", func(t *testing.T) {
		dir := tmpDir(t)
		os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module m\n"), 0o644)
		os.WriteFile(filepath.Join(dir, "package.json"), []byte("{}\n"), 0o644)
		os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("verify: \"npx tsc --noEmit\"\n"), 0o644)
		v := &Verify{WorkDir: dir}

		_, steps, _, err := v.plan(verifyInput{Scope: "both"})
		if err != nil {
			t.Fatal(err)
		}
		// 无 git 改动：build + ts，没有 vet。
		if len(steps) != 2 {
			t.Fatalf("steps = %+v", steps)
		}
		if steps[0].Kind != "go" || steps[1].Kind != "ts" {
			t.Fatalf("steps = %+v", steps)
		}
	})
}

// 覆盖命令拒绝换行（单条命令边界）。
func TestVerifyRejectsMultilineOverride(t *testing.T) {
	dir := tmpDir(t)
	v := &Verify{WorkDir: dir}
	in, _ := json.Marshal(verifyInput{Cmd: "go build ./...\nrm -rf x"})
	res := v.Execute(context.Background(), in)
	if !res.Meta.BadArgs {
		t.Fatalf("status = %q meta = %+v", res.Status, res.Meta)
	}
}

// 工具对外声明的超时上限必须是 600s，Registry 不会用默认 120s 误杀编译。
func TestVerifyTimeoutCeiling(t *testing.T) {
	v := &Verify{WorkDir: tmpDir(t)}
	if got := v.Timeout(); got != verifyMaxTimeoutSec*time.Second {
		t.Fatalf("timeout = %v, want %v", got, verifyMaxTimeoutSec*time.Second)
	}
}

// tempFailModule 造一个必然失败、且输出超长的最小 Go 模块，供截断用例使用。
func tempFailModule(t *testing.T) string {
	t.Helper()
	dir := tmpDir(t)
	os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module m\n\ngo 1.21\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644)
	testSrc := "package main\n\nimport (\n\t\"strings\"\n\t\"testing\"\n)\n\nfunc TestHuge(t *testing.T) {\n\tt.Fatal(strings.Repeat(\"x\", 4000))\n}\n"
	os.WriteFile(filepath.Join(dir, "main_test.go"), []byte(testSrc), 0o644)
	return dir
}

// tempPassModule 造一个测试全绿的最小 Go 模块，供 go test 放行用例使用。
func tempPassModule(t *testing.T) string {
	t.Helper()
	dir := tmpDir(t)
	os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module m\n\ngo 1.21\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644)
	testSrc := "package main\n\nimport \"testing\"\n\nfunc TestOk(t *testing.T) {}\n"
	os.WriteFile(filepath.Join(dir, "main_test.go"), []byte(testSrc), 0o644)
	return dir
}

func decodeVerifyReport(t *testing.T, res tool.Result) verifyReport {
	t.Helper()
	var rep verifyReport
	if err := json.Unmarshal([]byte(res.Meta.Diff), &rep); err != nil {
		t.Fatalf("structured report in Meta invalid: %v; meta.Diff=%q", err, res.Meta.Diff)
	}
	return rep
}

func TestVerifyOverrideNotesDefaultSuiteSkipped(t *testing.T) {
	dir := tmpDir(t)
	os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module m\n\ngo 1.22\n"), 0o644)
	v := &Verify{WorkDir: dir}
	in, _ := json.Marshal(verifyInput{Cmd: "go list ./..."})
	res := v.Execute(context.Background(), in)
	if res.Status != tool.StatusOK {
		t.Fatalf("status=%s content=%s", res.Status, res.Content)
	}
	if !strings.Contains(res.Content, "默认检查套件被跳过") {
		t.Fatalf("覆盖命令的结果应写明默认套件被跳过：%s", res.Content)
	}
	if !strings.Contains(res.Content, "go list ./...") {
		t.Fatalf("应写出实际跑的覆盖命令：%s", res.Content)
	}
}

func TestVerifyRunsGoAndTSGroupsInParallel(t *testing.T) {
	v := &Verify{WorkDir: tmpDir(t)}
	// 不用 PowerShell：它单次启动就要 200-400ms，两个进程的启动成本
	// 把个 600ms 阈值顶到边缘，负载一高就抖。cmd 启动 ~30ms，
	// ping -n 2 ≈ 1s：并发 ≈ 1.05s，串行 ≈ 2.1s，阈值 1.6s 留足余量。
	sleep := "sleep 0.5"
	threshold := 900 * time.Millisecond
	if runtime.GOOS == "windows" {
		sleep = "ping -n 2 127.0.0.1 > nul"
		threshold = 1600 * time.Millisecond
	}
	steps := []verifyStep{
		{Kind: "go", Command: sleep},
		{Kind: "ts", Command: sleep},
	}
	start := time.Now()
	out := v.runSteps(context.Background(), steps, 8*time.Second)
	elapsed := time.Since(start)
	if len(out) != 2 {
		t.Fatalf("results = %d", len(out))
	}
	for i, vc := range out {
		if vc.Status != "ok" {
			t.Fatalf("step %d status=%s lines=%v", i, vc.Status, vc.ErrorLines)
		}
	}
	if elapsed > threshold {
		t.Fatalf("Go 与 TS 应并发，墙钟 %s 过长（串行约两倍）", elapsed)
	}
}

func TestVerifyReportNamesTheLightTier(t *testing.T) {
	text := renderVerifyReport(verifyReport{
		Scope: "both", Status: "ok",
		Commands: []verifyCommand{
			{Kind: "go", Command: "go test -vet=off ./internal/tool/builtin", Status: "ok", DurationMS: 10, Preexisting: []string{"TestOld"}},
			{Kind: "ts", Command: "npx tsc --noEmit", Status: "ok", DurationMS: 10},
		},
	})
	if strings.Contains(text, "全部检查通过") {
		t.Fatalf("不应再说全部通过：\n%s", text)
	}
	for _, want := range []string{"就这次改动声称完成", "go test -race", "go test ./...", "e2e", "干净的 HEAD", "TestOld"} {
		if !strings.Contains(text, want) {
			t.Fatalf("报告缺 %q：\n%s", want, text)
		}
	}
	over := renderVerifyReport(verifyReport{Status: "ok", Override: true, Commands: []verifyCommand{{Kind: "go", Command: "go test ./...", Status: "ok"}}})
	if strings.Contains(over, "没跑：") {
		t.Fatalf("cmd 覆盖不应再列默认档没跑什么：\n%s", over)
	}
}
