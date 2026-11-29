package agent

import (
	"fmt"
	"path/filepath"
	"strings"

	"multi-agent-desktop/internal/tool/builtin"
)

// WorkspaceChangeSet 是某个会话当前工作目录的真实改动：
// 优先是该检出相对 HEAD 的未提交 git 改动，再加上本会话文件工具检查点里
// 尚未出现在 git 列表中的文件（例如已经提交、或目录不是 git 仓库）。
// 只看这个会话自己的 EffectiveWorkDir，不会混入另一份检出。
type WorkspaceChangeSet struct {
	WorkDir        string
	Branch         string
	IsGit          bool
	Isolated       bool
	Worktree       string
	WorktreeBranch string
	SharedCheckout bool
	ShellWarn      bool
	NoWorkDir      bool
	GitFiles       []builtin.FileChange
	SessionFiles   []builtin.FileChange
}

// SessionWorkspaceChanges 返回当前会话工作区的改动快照，供 CLI /diff 和检查器共用。
func (m *Manager) SessionWorkspaceChanges(id string) (WorkspaceChangeSet, error) {
	var out WorkspaceChangeSet
	if m == nil {
		return out, fmt.Errorf("没有会话内核")
	}
	a, ok := m.Get(id)
	if !ok {
		return out, fmt.Errorf("会话不存在")
	}
	dir := a.EffectiveWorkDir(m)
	a.mu.Lock()
	wt, br := a.Worktree, a.WorktreeBranch
	a.mu.Unlock()

	out.WorkDir = dir
	out.Worktree = wt
	out.WorktreeBranch = br
	out.Isolated = strings.TrimSpace(wt) != "" || strings.TrimSpace(br) != ""
	out.NoWorkDir = strings.TrimSpace(dir) == ""
	out.SharedCheckout = dir != "" && !out.Isolated
	out.ShellWarn = m.LastTurnUsedShell(id)

	if dir != "" {
		git := builtin.CollectWorkDirChanges(dir)
		out.IsGit = git.IsGit
		out.Branch = git.Branch
		out.GitFiles = git.Files
	}

	sess, err := m.SessionFileChanges(id)
	if err != nil {
		return out, err
	}
	seen := make(map[string]bool, len(out.GitFiles))
	for _, f := range out.GitFiles {
		seen[filepath.ToSlash(f.Path)] = true
	}
	for _, f := range sess {
		p := filepath.ToSlash(f.Path)
		if out.IsGit && seen[p] {
			continue
		}
		add, del := sessionDiffStat(f.Diff)
		out.SessionFiles = append(out.SessionFiles, builtin.FileChange{
			Path:   p,
			Status: "session",
			Source: "session",
			Diff:   f.Diff,
			Add:    add,
			Del:    del,
		})
	}
	return out, nil
}

func sessionDiffStat(d string) (add, del int) {
	for _, line := range strings.Split(d, "\n") {
		if len(line) == 0 {
			continue
		}
		if strings.HasPrefix(line, "+++") || strings.HasPrefix(line, "---") {
			continue
		}
		switch line[0] {
		case '+':
			add++
		case '-':
			del++
		}
	}
	return add, del
}

// FormatWorkspaceChanges 把快照写成 CLI /diff 用的文本。
func FormatWorkspaceChanges(ch WorkspaceChangeSet) string {
	if ch.NoWorkDir && len(ch.GitFiles) == 0 && len(ch.SessionFiles) == 0 {
		return "这个会话还没有工作目录，无法查看改动。"
	}

	var b strings.Builder
	if ch.WorkDir != "" {
		fmt.Fprintf(&b, "当前检出  %s\n", ch.WorkDir)
		switch {
		case ch.Isolated && (ch.WorktreeBranch != "" || ch.Branch != ""):
			br := ch.WorktreeBranch
			if br == "" {
				br = ch.Branch
			}
			fmt.Fprintf(&b, "隔离工作树  分支 %s\n", br)
		case ch.IsGit && ch.Branch != "":
			fmt.Fprintf(&b, "分支  %s\n", ch.Branch)
		case !ch.IsGit:
			b.WriteString("当前目录不是 git 仓库\n")
		}
		if ch.SharedCheckout && ch.IsGit {
			b.WriteString("与其他会话共用这份检出，下面是这个目录里所有未提交改动，不限本会话。\n")
		}
	}

	writeFiles := func(title string, files []builtin.FileChange) {
		if len(files) == 0 {
			return
		}
		if b.Len() > 0 && !strings.HasSuffix(b.String(), "\n\n") {
			if !strings.HasSuffix(b.String(), "\n") {
				b.WriteByte('\n')
			}
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "%s  %d 个文件\n", title, len(files))
		for i, f := range files {
			if i > 0 {
				b.WriteByte('\n')
			}
			fmt.Fprintf(&b, "%s", f.Path)
			if f.Untracked {
				b.WriteString("  未跟踪")
			} else if f.Status != "" && f.Status != "modified" && f.Status != "session" {
				fmt.Fprintf(&b, "  %s", statusLabel(f.Status))
			}
			if f.Binary {
				b.WriteString("  二进制")
			} else if f.Add > 0 || f.Del > 0 {
				fmt.Fprintf(&b, "  +%d/-%d", f.Add, f.Del)
			}
			b.WriteByte('\n')
			if strings.TrimSpace(f.Diff) != "" {
				b.WriteString(strings.TrimRight(f.Diff, "\n"))
				b.WriteByte('\n')
			} else if f.Binary {
				b.WriteString("二进制文件，未展开文本 diff。\n")
			}
		}
	}

	writeFiles("未提交改动", ch.GitFiles)
	sessTitle := "本会话文件工具改动"
	if ch.IsGit && len(ch.GitFiles) > 0 {
		sessTitle = "本会话文件工具改动（未出现在上面的未提交列表里）"
	} else if !ch.IsGit {
		sessTitle = "本会话文件工具改动（与文件检查点相同，不依赖 Git）"
	}
	writeFiles(sessTitle, ch.SessionFiles)

	if len(ch.GitFiles) == 0 && len(ch.SessionFiles) == 0 {
		if b.Len() > 0 && !strings.HasSuffix(b.String(), "\n") {
			b.WriteByte('\n')
		}
		switch {
		case ch.IsGit:
			b.WriteString("当前检出没有未提交改动。")
		default:
			b.WriteString("本会话还没有文件工具改动。")
		}
		if ch.ShellWarn && !ch.IsGit {
			b.WriteString("\n命令造成的改动不在检查点里，可用 Git 查看。")
		}
		return strings.TrimRight(b.String(), "\n")
	}
	if ch.ShellWarn && !ch.IsGit {
		b.WriteString("\n命令改的文件不在检查点里，请用 Git 找回。")
	}
	return strings.TrimRight(b.String(), "\n")
}

func statusLabel(s string) string {
	switch s {
	case "added":
		return "新文件"
	case "deleted":
		return "已删除"
	case "renamed":
		return "已重命名"
	case "copied":
		return "已复制"
	case "untracked":
		return "未跟踪"
	case "conflict":
		return "冲突"
	default:
		return s
	}
}
