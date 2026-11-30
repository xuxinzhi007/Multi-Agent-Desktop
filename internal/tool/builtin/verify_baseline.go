package builtin

// verify 的失败归因：区分「本次改动引入的红」和「仓库本来就有的红」。
//
// 没有归因时，一条存量 vet 告警或存量失败测试会让 verify 永远红：
// 治理循环逼模型去修与任务无关的代码，实测把几分钟的小活拖成 10 分钟以上。
// 归因只认证据，不靠猜测：
//   - vet 告警是文件局部的静态检查。告警文件不在本次改动里 → 存量，标注但不计失败。
//   - 测试失败不能只看文件：改动可能打破未改动文件里的测试。所以疑似存量
//     （失败测试都定义在未改动的文件里）时，在 HEAD 的临时 detached worktree 里
//     只重跑这几条测试拿基线：基线也红 → 存量；基线绿 → 本次引入，必须修。
//     基线拿不到（没有 git / 没有提交 / 编译不过 / 超时）→ 不下结论，保持失败。

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"multi-agent-desktop/internal/proc"
)

const (
	// verifyMaxBaselineTests：失败测试太多时不做基线重跑——那通常不是存量问题，
	// 而是改动真的弄坏了一大片，重跑只会再烧一遍时间。
	verifyMaxBaselineTests = 20
	// verifyBaselineTimeout：基线只跑 -run 过滤后的几条测试，给 120s 足够；
	// 不能让它把 verify 本身拖成又一个长任务。
	verifyBaselineTimeout = 120 * time.Second
)

var (
	vetFileRe    = regexp.MustCompile(`(?m)^(\S+\.go):\d+(?::\d+)?:`)
	goFailTestRe = regexp.MustCompile(`--- FAIL:\s+(Test\w+|Example\w+|Fuzz\w+)`)
)

// attributeFailure 在 go vet / go test 失败后做归因。
// 证据充分时把步骤降级为 ok（存量问题写进 Preexisting）；
// 基线绿而现在红时写 Introduced，保持失败并让报告点名。
func (v *Verify) attributeFailure(ctx context.Context, step verifyStep, vc *verifyCommand, out string, timeout time.Duration) {
	if step.Kind != "go" || (step.Check != "vet" && step.Check != "test") {
		return
	}
	changed := gitChangedFiles(v.WorkDir)
	if len(changed) == 0 {
		return
	}
	changedSet := make(map[string]bool, len(changed))
	for _, f := range changed {
		changedSet[f] = true
	}
	switch step.Check {
	case "vet":
		attributeVet(vc, out, changedSet)
	case "test":
		v.attributeTests(ctx, vc, out, changedSet, timeout)
	}
}

// attributeVet：vet 告警全部落在未改动文件里 → 存量，不计失败。
// 只要有一条告警在改动文件里，整体保持失败（新代码不许带新告警）。
func attributeVet(vc *verifyCommand, out string, changedSet map[string]bool) {
	var lines []string
	seen := map[string]bool{}
	touched := false
	for _, raw := range strings.Split(out, "\n") {
		line := strings.TrimSpace(raw)
		m := vetFileRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		if changedSet[normalizeRelPath(m[1])] {
			touched = true
		}
		if !seen[line] {
			seen[line] = true
			lines = append(lines, line)
		}
	}
	if touched || len(lines) == 0 {
		return
	}
	vc.Preexisting = takeLines(lines, verifyMaxSummaryLines)
	vc.Status = "ok"
}

// normalizeRelPath 把输出里的文件路径折成 git status 的口径：
// Windows 的 `.\bad.go` / 反斜杠 / `./` 前缀都归一成 `bad.go`。
func normalizeRelPath(p string) string {
	p = filepath.ToSlash(p)
	return strings.TrimPrefix(p, "./")
}

// attributeTests：失败测试都在未改动文件里定义时，用 HEAD 基线重跑拿证据。
func (v *Verify) attributeTests(ctx context.Context, vc *verifyCommand, out string, changedSet map[string]bool, timeout time.Duration) {
	names := failedTestNames(out)
	if len(names) == 0 || len(names) > verifyMaxBaselineTests {
		return
	}
	dirs := v.failedPkgDirs(vc.FailedPkgs)
	if len(dirs) == 0 {
		return
	}
	for _, name := range names {
		file := findTestDefFile(v.WorkDir, dirs, name)
		if file == "" || changedSet[file] {
			return // 有失败测试定义在改动文件里：不猜，保持失败
		}
	}
	baseDir, cleanup, err := baselineWorktree(v.WorkDir)
	if err != nil {
		return
	}
	defer cleanup()

	pkgs := make([]string, 0, len(dirs))
	for _, d := range dirs {
		if d == "." {
			pkgs = append(pkgs, "./")
		} else {
			pkgs = append(pkgs, "./"+d)
		}
	}
	args := append([]string{"test", "-vet=off", "-run", "^(" + strings.Join(names, "|") + ")$"}, pkgs...)
	bctx, cancel := context.WithTimeout(ctx, min(timeout, verifyBaselineTimeout))
	defer cancel()
	cmd := exec.CommandContext(bctx, "go", args...)
	cmd.Dir = baseDir
	proc.Setup(cmd)
	bout, berr := cmd.CombinedOutput()
	if bctx.Err() != nil {
		return // 基线没跑完：不下结论
	}
	if berr == nil {
		// 基线全绿：这些失败是本次改动引入的，点名要求修。
		vc.Introduced = names
		return
	}
	baseSet := map[string]bool{}
	for _, n := range failedTestNames(string(bout)) {
		baseSet[n] = true
	}
	if len(baseSet) == 0 {
		return // 基线编译失败之类：证据不足，不下结论
	}
	var pre, introduced []string
	for _, n := range names {
		if baseSet[n] {
			pre = append(pre, n)
		} else {
			introduced = append(introduced, n)
		}
	}
	vc.Introduced = introduced
	if len(introduced) == 0 {
		vc.Preexisting = pre
		vc.Status = "ok"
	}
}

// failedTestNames 从 go test 输出里提取失败的顶层测试名（去重、保序）。
func failedTestNames(out string) []string {
	var names []string
	seen := map[string]bool{}
	for _, m := range goFailTestRe.FindAllStringSubmatch(out, -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			names = append(names, m[1])
		}
	}
	return names
}

// failedPkgDirs 把失败包名（module/path 形式）折成工作目录内的相对目录。
func (v *Verify) failedPkgDirs(pkgs []string) []string {
	mod := goModuleName(v.WorkDir)
	if mod == "" {
		return nil
	}
	var dirs []string
	seen := map[string]bool{}
	for _, p := range pkgs {
		var rel string
		switch {
		case p == mod:
			rel = "."
		case strings.HasPrefix(p, mod+"/"):
			rel = strings.TrimPrefix(p, mod+"/")
		default:
			continue
		}
		if !seen[rel] {
			seen[rel] = true
			dirs = append(dirs, rel)
		}
	}
	return dirs
}

func goModuleName(workDir string) string {
	data, err := os.ReadFile(filepath.Join(workDir, "go.mod"))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "module ") {
			return strings.TrimSpace(strings.TrimPrefix(line, "module "))
		}
	}
	return ""
}

// findTestDefFile 在候选包目录里找定义该测试的 *_test.go，返回相对 workDir 的路径。
func findTestDefFile(workDir string, dirs []string, name string) string {
	needle := "func " + name + "("
	for _, d := range dirs {
		entries, err := os.ReadDir(filepath.Join(workDir, filepath.FromSlash(d)))
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), "_test.go") {
				continue
			}
			rel := filepath.ToSlash(filepath.Join(d, e.Name()))
			data, err := os.ReadFile(filepath.Join(workDir, filepath.FromSlash(rel)))
			if err == nil && strings.Contains(string(data), needle) {
				return rel
			}
		}
	}
	return ""
}

// baselineWorktree 在 HEAD 上建一个临时 detached worktree 作为基线。
// 不碰工作区：未提交的改动原样留在原地。cleanup 负责回收。
func baselineWorktree(workDir string) (string, func(), error) {
	tmp, err := os.MkdirTemp("", "mad-verify-base-")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() {
		_ = exec.Command("git", "-C", workDir, "worktree", "remove", "--force", tmp).Run()
		_ = os.RemoveAll(tmp)
		_ = exec.Command("git", "-C", workDir, "worktree", "prune").Run()
	}
	cmd := exec.Command("git", "-C", workDir, "worktree", "add", "--detach", tmp, "HEAD")
	if out, err := cmd.CombinedOutput(); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("baseline worktree: %v: %s", err, out)
	}
	return tmp, cleanup, nil
}