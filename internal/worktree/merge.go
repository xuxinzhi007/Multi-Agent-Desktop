package worktree

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// MergeResult 描述一次"把工作树合回主干"的结局。
//
// 设计原则：宁可失败得干净，不许留下半个合并。
// 冲突时一律 merge --abort 回到合并前，把冲突文件清单交回去——
// 让人或模型去解决语义，工具不替它猜。
type MergeResult struct {
	Merged    bool     `json:"merged"`
	Repo      string   `json:"repo"`
	Branch    string   `json:"branch"`
	Into      string   `json:"into"`
	FastFwd   bool     `json:"fastForward"`
	Conflicts []string `json:"conflicts,omitempty"`
	Output    string   `json:"output,omitempty"`
}

// Merge 把 wtPath 所在工作树的分支合进主仓当前分支。
//
// 前置条件（任一不满足就明确报错，不自动 stash / 不自动 commit）：
//   - 工作树里没有未提交改动（否则合并的是半个改动）；
//   - 主仓里没有未提交改动（否则 merge 会被拒绝，报错还难懂）。
func Merge(ctx context.Context, wtPath string) (MergeResult, error) {
	repo, err := mainRepoOf(ctx, wtPath)
	if err != nil {
		return MergeResult{}, err
	}
	branch, err := git(ctx, wtPath, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return MergeResult{}, fmt.Errorf("读工作树分支失败：%w", err)
	}
	branch = strings.TrimSpace(branch)

	wtStatus, err := git(ctx, wtPath, "status", "--porcelain")
	if err != nil {
		return MergeResult{}, fmt.Errorf("读工作树状态失败：%w", err)
	}
	if strings.TrimSpace(wtStatus) != "" {
		return MergeResult{}, fmt.Errorf("工作树里还有未提交的改动；先 commit 再合回（工具不会替你提交）")
	}

	ref := MergeResult{Repo: repo, Branch: branch}

	into, err := git(ctx, repo, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return MergeResult{}, fmt.Errorf("读主仓分支失败：%w", err)
	}
	ref.Into = strings.TrimSpace(into)
	if ref.Into == branch {
		return MergeResult{}, fmt.Errorf("主仓当前就在 %s 分支上，不需要合并", branch)
	}

	mainStatus, err := git(ctx, repo, "status", "--porcelain")
	if err != nil {
		return MergeResult{}, fmt.Errorf("读主仓状态失败：%w", err)
	}
	if strings.TrimSpace(mainStatus) != "" {
		return MergeResult{}, fmt.Errorf("主仓里有未提交的改动，先处理（commit 或 stash）再合回")
	}

	// 先试 ff：线性历史最容易读懂，也最不容易出错。
	if out, ffErr := git(ctx, repo, "merge", "--ff-only", branch); ffErr == nil {
		ref.Merged = true
		ref.FastFwd = true
		ref.Output = strings.TrimSpace(out)
		return ref, nil
	}

	out, mergeErr := git(ctx, repo, "merge", "--no-ff", "-m", "merge "+branch, branch)
	if mergeErr == nil {
		ref.Merged = true
		ref.Output = strings.TrimSpace(out)
		return ref, nil
	}

	// 失败后必须区分"冲突"和"其它错误"：冲突要 abort + 交清单，
	// 其它错误（权限、锁）abort 也可能失败，原样把输出交回去。
	conflicted, _ := git(ctx, repo, "diff", "--name-only", "--diff-filter=U")
	ref.Conflicts = splitLines(conflicted)
	_, _ = git(ctx, repo, "merge", "--abort")
	if len(ref.Conflicts) > 0 {
		ref.Output = strings.TrimSpace(out)
		return ref, fmt.Errorf("合并冲突，已中止合并（主仓回到合并前状态）；冲突文件：%s",
			strings.Join(ref.Conflicts, ", "))
	}
	return ref, fmt.Errorf("合并失败：%s", strings.TrimSpace(out))
}

// mainRepoOf 从工作树路径反推主仓根。
//
// 在工作树里跑 rev-parse --show-toplevel 得到的是工作树自己，
// 必须用 --git-common-dir 拿到与主仓共享的 .git，再取它的父目录。
func mainRepoOf(ctx context.Context, wtPath string) (string, error) {
	out, err := git(ctx, wtPath, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", fmt.Errorf("%s 不是 git 工作树：%w", wtPath, err)
	}
	common := strings.TrimSpace(out)
	if common == "" {
		return "", fmt.Errorf("%s 不是 git 工作树", wtPath)
	}
	// --git-common-dir 在普通仓库里就是 <root>/.git
	if filepath.Base(common) != ".git" {
		return "", fmt.Errorf("%s 指向的公共目录不是 .git（%s）", wtPath, common)
	}
	return filepath.Dir(common), nil
}

func splitLines(s string) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if t := strings.TrimSpace(line); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// Status 描述一份隔离工作树相对于主仓当前分支的状况，给合回/丢弃前看清楚。
type Status struct {
	Repo       string   `json:"repo"`
	Path       string   `json:"path"`
	Branch     string   `json:"branch"`
	Into       string   `json:"into,omitempty"`
	Dirty      bool     `json:"dirty"`
	DirtyFiles []string `json:"dirtyFiles,omitempty"`
	Ahead      int      `json:"ahead"`
	Behind     int      `json:"behind"`
	MainDirty  bool     `json:"mainDirty"`
}

// Inspect 读取工作树和主仓的脏状态、超前/落后提交数。
// 路径不是工作树时返回错误，不猜测。
func Inspect(ctx context.Context, wtPath string) (Status, error) {
	repo, err := mainRepoOf(ctx, wtPath)
	if err != nil {
		return Status{}, err
	}
	branch, err := git(ctx, wtPath, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return Status{}, fmt.Errorf("读工作树分支失败：%w", err)
	}
	st := Status{
		Repo:   repo,
		Path:   wtPath,
		Branch: strings.TrimSpace(branch),
	}
	wtStatus, err := git(ctx, wtPath, "status", "--porcelain")
	if err != nil {
		return Status{}, fmt.Errorf("读工作树状态失败：%w", err)
	}
	st.DirtyFiles = splitLines(wtStatus)
	st.Dirty = len(st.DirtyFiles) > 0

	into, err := git(ctx, repo, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return st, fmt.Errorf("读主仓分支失败：%w", err)
	}
	st.Into = strings.TrimSpace(into)
	mainStatus, err := git(ctx, repo, "status", "--porcelain")
	if err != nil {
		return st, fmt.Errorf("读主仓状态失败：%w", err)
	}
	st.MainDirty = strings.TrimSpace(mainStatus) != ""

	if st.Into != "" && st.Branch != "" && st.Into != st.Branch {
		counts, countErr := git(ctx, repo, "rev-list", "--left-right", "--count", st.Into+"..."+st.Branch)
		if countErr == nil {
			var behind, ahead int
			if _, scanErr := fmt.Sscanf(strings.TrimSpace(counts), "%d %d", &behind, &ahead); scanErr == nil {
				st.Behind, st.Ahead = behind, ahead
			}
		}
	}
	return st, nil
}

// Explain 用中文说清这份工作树的状态，以及合回/丢弃会做什么。
func (s Status) Explain() string {
	var b strings.Builder
	fmt.Fprintf(&b, "独立工作树 %s（分支 %s）", s.Path, s.Branch)
	if s.Into != "" {
		fmt.Fprintf(&b, "，主仓当前在 %s", s.Into)
	}
	b.WriteByte('\n')
	if s.Dirty {
		fmt.Fprintf(&b, "工作树有 %d 个未提交改动，合回前需要先 commit（工具不会替你提交）。\n", len(s.DirtyFiles))
	} else {
		b.WriteString("工作树工作区干净。\n")
	}
	if s.MainDirty {
		b.WriteString("主仓有未提交改动，合回前需要先处理（commit 或 stash），否则会拒绝合并。\n")
	}
	if s.Into != "" && s.Branch != s.Into {
		fmt.Fprintf(&b, "相对 %s：超前 %d 个提交、落后 %d 个提交。\n", s.Into, s.Ahead, s.Behind)
	}
	b.WriteString("合回：把已提交的改动并入主仓当前分支（优先 fast-forward；冲突则中止，主仓回到合并前）。成功后删除这份工作树和 mad/ 分支。\n")
	b.WriteString("丢弃：删除工作树目录和 mad/ 分支，未合回的提交和未提交改动都会丢掉，主仓不受影响。")
	return b.String()
}

// CleanupMerged 在合回成功后收掉工作树并删除已合并的 mad/ 分支，不留目录和分支残骸。
func CleanupMerged(ctx context.Context, info Info) error {
	return removeManaged(ctx, info, false)
}

// Discard 丢掉一份由本应用管理的隔离工作树：强制删除目录，并删除对应的 mad/ 分支。
// 未提交改动和未合并提交都会丢失；调用方必须先向用户说清楚。
// 不是本应用建的路径（不在 .mad-worktrees 下、分支不是 mad/）会拒绝，以免误删用户目录。
func Discard(ctx context.Context, info Info) error {
	return removeManaged(ctx, info, true)
}

func removeManaged(ctx context.Context, info Info, forceBranch bool) error {
	if info.Path == "" && info.Branch == "" {
		return nil
	}
	if info.Repo == "" && info.Path != "" {
		if repo, err := mainRepoOf(ctx, info.Path); err == nil {
			info.Repo = repo
		}
	}
	if info.Path != "" && info.Repo != "" && !Managed(info.Repo, info.Path) {
		return fmt.Errorf("拒绝删除不受管理的路径：%s 不在该仓库的 .mad-worktrees 下", info.Path)
	}
	if info.Branch == "" && info.Path != "" {
		if br, err := git(ctx, info.Path, "rev-parse", "--abbrev-ref", "HEAD"); err == nil {
			info.Branch = strings.TrimSpace(br)
		}
	}
	// 先检查分支名，再删目录：否则误传 main 之类会把工作树先拆掉。
	if info.Branch != "" && !strings.HasPrefix(info.Branch, "mad/") {
		return fmt.Errorf("只会删除 mad/ 前缀的隔离分支，拒绝删除 %s", info.Branch)
	}
	removeErr := Remove(ctx, info)
	var branchErr error
	if info.Repo != "" && info.Branch != "" {
		branchErr = deleteManagedBranch(ctx, info.Repo, info.Branch, forceBranch)
	}
	if info.Path != "" {
		pruneEmptyWorktreeParents(info.Path)
	}
	if removeErr != nil {
		if branchErr != nil {
			return fmt.Errorf("%w；同时未能删除分支 %s：%v", removeErr, info.Branch, branchErr)
		}
		return removeErr
	}
	if branchErr != nil {
		return fmt.Errorf("工作树已删除，但未能删除分支 %s：%w", info.Branch, branchErr)
	}
	return nil
}

func deleteManagedBranch(ctx context.Context, repo, branch string, force bool) error {
	branch = strings.TrimSpace(branch)
	if branch == "" {
		return nil
	}
	if !strings.HasPrefix(branch, "mad/") {
		return fmt.Errorf("只会删除 mad/ 前缀的隔离分支，拒绝删除 %s", branch)
	}
	if !branchExists(repo, branch) {
		return nil
	}
	flag := "-d"
	if force {
		flag = "-D"
	}
	if _, err := git(ctx, repo, "branch", flag, branch); err != nil {
		if !force {
			// 合回后按理已经是祖先；若判定失败再强制删，避免留下 mad/ 残骸。
			if _, err2 := git(ctx, repo, "branch", "-D", branch); err2 == nil {
				return nil
			}
		}
		return err
	}
	return nil
}

func pruneEmptyWorktreeParents(path string) {
	// 路径形态：<仓库父目录>/.mad-worktrees/<仓库名>/<slug>
	dir := filepath.Dir(filepath.Clean(path))
	if filepath.Base(filepath.Dir(dir)) != worktreeDirName {
		return
	}
	_ = os.Remove(dir)               // 仓库名这一层，只有空才成功
	_ = os.Remove(filepath.Dir(dir)) // .mad-worktrees 本身，只有空才成功
}
