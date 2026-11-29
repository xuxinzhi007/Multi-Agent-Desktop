package main

import (
	"fmt"

	"multi-agent-desktop/internal/tool/builtin"
)

// SessionChangeFile 是检查器「改动」页里的一个文件。
type SessionChangeFile struct {
	Path      string `json:"path"`
	Source    string `json:"source"`
	Status    string `json:"status"`
	Staged    bool   `json:"staged,omitempty"`
	Untracked bool   `json:"untracked,omitempty"`
	Binary    bool   `json:"binary,omitempty"`
	Add       int    `json:"add,omitempty"`
	Del       int    `json:"del,omitempty"`
	Diff      string `json:"diff,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

// SessionChangesView 是某个会话当前工作区的改动快照。
// 与 CLI /diff 共用 Manager.SessionWorkspaceChanges：git 未提交改动看会话自己的检出，
// 本会话文件工具检查点补上未出现在 git 列表里的文件。
type SessionChangesView struct {
	AgentID        string              `json:"agentId"`
	WorkDir        string              `json:"workDir"`
	Branch         string              `json:"branch,omitempty"`
	IsGit          bool                `json:"isGit"`
	Isolated       bool                `json:"isolated"`
	Worktree       string              `json:"worktree,omitempty"`
	WorktreeBranch string              `json:"worktreeBranch,omitempty"`
	SharedCheckout bool                `json:"sharedCheckout"`
	ShellWarn      bool                `json:"shellWarn"`
	NoWorkDir      bool                `json:"noWorkDir"`
	EmptyReason    string              `json:"emptyReason,omitempty"`
	Files          []SessionChangeFile `json:"files"`
}

// SessionChanges 返回当前会话工作区的真实改动，供检查器「改动」页使用。
func (s *API) SessionChanges(agentID string) (SessionChangesView, error) {
	if s == nil || s.mgr == nil {
		return SessionChangesView{}, fmt.Errorf("没有会话内核")
	}
	ch, err := s.mgr.SessionWorkspaceChanges(agentID)
	if err != nil {
		return SessionChangesView{}, err
	}
	view := SessionChangesView{
		AgentID:        agentID,
		WorkDir:        ch.WorkDir,
		Branch:         ch.Branch,
		IsGit:          ch.IsGit,
		Isolated:       ch.Isolated,
		Worktree:       ch.Worktree,
		WorktreeBranch: ch.WorktreeBranch,
		SharedCheckout: ch.SharedCheckout,
		ShellWarn:      ch.ShellWarn,
		NoWorkDir:      ch.NoWorkDir,
		Files:          make([]SessionChangeFile, 0, len(ch.GitFiles)+len(ch.SessionFiles)),
	}
	for _, f := range ch.GitFiles {
		view.Files = append(view.Files, toSessionChangeFile(f))
	}
	for _, f := range ch.SessionFiles {
		view.Files = append(view.Files, toSessionChangeFile(f))
	}
	if len(view.Files) == 0 {
		switch {
		case view.NoWorkDir:
			view.EmptyReason = "这个会话还没有工作目录，无法查看改动。"
		case view.IsGit:
			view.EmptyReason = "当前检出没有未提交改动。"
		default:
			view.EmptyReason = "当前目录不是 git 仓库，本会话也还没有文件工具改动。"
		}
	}
	return view, nil
}

func toSessionChangeFile(f builtin.FileChange) SessionChangeFile {
	return SessionChangeFile{
		Path:      f.Path,
		Source:    f.Source,
		Status:    f.Status,
		Staged:    f.Staged,
		Untracked: f.Untracked,
		Binary:    f.Binary,
		Add:       f.Add,
		Del:       f.Del,
		Diff:      f.Diff,
		Truncated: f.Truncated,
	}
}
