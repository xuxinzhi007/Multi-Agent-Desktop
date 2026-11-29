package agent

import (
	"context"
	"fmt"
	"time"

	"multi-agent-desktop/internal/worktree"
)

// EnableWorktree 给一个会话开独立 git 工作树。
//
// 原工作目录必须是 git 仓库（或其子目录）。创建后 WorkDir 指向工作树，
// 这个会话后续的文件操作和 shell 都只落在它自己的分支上，
// 不会再和其他会话抢同一份检出。重复调用是幂等的。
func (m *Manager) EnableWorktree(ctx context.Context, id string) error {
	a, ok := m.Get(id)
	if !ok {
		return fmt.Errorf("agent %s not found", id)
	}
	sn := a.Snapshot()
	if sn.Worktree != "" {
		return nil
	}
	dir := sn.WorkDir
	if dir == "" {
		return fmt.Errorf("这个会话还没有文件夹，先选一个 git 仓库")
	}
	info, err := worktree.Add(ctx, dir, sn.Name)
	if err != nil {
		return err
	}

	a.mu.Lock()
	a.Worktree = info.Path
	a.WorktreeBranch = info.Branch
	a.WorktreeRepo = info.Repo
	a.WorktreeFrom = dir
	a.WorkDir = info.Path
	a.mu.Unlock()

	m.emit("agent.config", a.viewMap())
	m.goSave()
	return nil
}

// DisableWorktree 收掉工作树，把会话还原到原来的目录。
// 分支保留：里面可能还有没合并的提交。正在跑的一轮不会被主动打断，
// 下一轮开始前工具就会回到原目录。
//
// 解绑和物理删除分开：删目录失败（被占用、权限、仓库已移走）时，
// 会话仍须能回到原目录，否则用户被永久卡在隔离状态里关不掉。
// 删不掉的路径作为提示交回去，不吞掉。
func (m *Manager) DisableWorktree(ctx context.Context, id string) error {
	a, ok := m.Get(id)
	if !ok {
		return fmt.Errorf("agent %s not found", id)
	}
	sn := a.Snapshot()
	if sn.Worktree == "" {
		return nil
	}
	info := worktree.Info{Repo: sn.WorktreeRepo, Path: sn.Worktree, Branch: sn.WorktreeBranch}
	removeErr := worktree.Remove(ctx, info)

	a.mu.Lock()
	from := a.WorktreeFrom
	if from == "" {
		from = a.WorktreeRepo
	}
	a.WorkDir = from
	a.Worktree = ""
	a.WorktreeBranch = ""
	a.WorktreeRepo = ""
	a.WorktreeFrom = ""
	a.mu.Unlock()

	m.emit("agent.config", a.viewMap())
	m.goSave()
	if removeErr != nil {
		return fmt.Errorf("已回到原目录，但工作树没能自动删除：%w（路径 %s，可手动删）", removeErr, info.Path)
	}
	return nil
}

// WorktreeInfo 返回会话当前的工作树信息。没有隔离时 ok 为 false。
func (m *Manager) WorktreeInfo(id string) (worktree.Info, bool) {
	a, ok := m.Get(id)
	if !ok {
		return worktree.Info{}, false
	}
	sn := a.Snapshot()
	if sn.Worktree == "" {
		return worktree.Info{}, false
	}
	return worktree.Info{Repo: sn.WorktreeRepo, Path: sn.Worktree, Branch: sn.WorktreeBranch}, true
}

func (m *Manager) disableWorktreeQuiet(id string) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	_ = m.DisableWorktree(ctx, id)
}

// MergeWorktree 把这个会话的隔离工作树合回主仓当前分支。
// 成功后删除工作树目录和 mad/ 分支，会话回到原来的共享目录。
// 冲突或任一侧不干净时失败，主仓保持合并前状态，隔离也不解除。
func (m *Manager) MergeWorktree(ctx context.Context, id string) (worktree.MergeResult, error) {
	info, ok := m.WorktreeInfo(id)
	if !ok {
		return worktree.MergeResult{}, fmt.Errorf("这个会话没有隔离工作树，无需合回")
	}
	res, err := worktree.Merge(ctx, info.Path)
	if err != nil {
		return res, err
	}
	cleanErr := worktree.CleanupMerged(ctx, info)
	if unbindErr := m.unbindWorktree(id); unbindErr != nil && cleanErr == nil {
		cleanErr = unbindErr
	}
	if cleanErr != nil {
		return res, fmt.Errorf("已把 %s 合进 %s，但清理工作树失败：%w", res.Branch, res.Into, cleanErr)
	}
	return res, nil
}

// DiscardWorktree 丢掉这个会话的隔离工作树：删除目录和 mad/ 分支。
// 未合回的提交与未提交改动都会丢失；主仓不受影响。会话回到原来的共享目录。
func (m *Manager) DiscardWorktree(ctx context.Context, id string) error {
	info, ok := m.WorktreeInfo(id)
	if !ok {
		return fmt.Errorf("这个会话没有隔离工作树")
	}
	discardErr := worktree.Discard(ctx, info)
	unbindErr := m.unbindWorktree(id)
	if discardErr != nil {
		if unbindErr != nil {
			return fmt.Errorf("%w；会话也未能回到原目录：%v", discardErr, unbindErr)
		}
		return discardErr
	}
	return unbindErr
}

// WorktreeStatus 返回会话隔离工作树的状况。没有隔离时 ok 为 false。
func (m *Manager) WorktreeStatus(ctx context.Context, id string) (worktree.Status, bool, error) {
	info, ok := m.WorktreeInfo(id)
	if !ok {
		return worktree.Status{}, false, nil
	}
	st, err := worktree.Inspect(ctx, info.Path)
	if err != nil {
		// 目录可能已被手动删掉，仍把已记录的身份交回去。
		st = worktree.Status{Repo: info.Repo, Path: info.Path, Branch: info.Branch}
		return st, true, err
	}
	return st, true, nil
}

// unbindWorktree 只清会话上的工作树字段并回到原目录，不再碰磁盘。
// 合回/丢弃已经负责删目录和分支；这里只改绑定，避免再跑一次 Remove 留下半截状态。
func (m *Manager) unbindWorktree(id string) error {
	a, ok := m.Get(id)
	if !ok {
		return fmt.Errorf("agent %s not found", id)
	}
	a.mu.Lock()
	from := a.WorktreeFrom
	if from == "" {
		from = a.WorktreeRepo
	}
	a.WorkDir = from
	a.Worktree = ""
	a.WorktreeBranch = ""
	a.WorktreeRepo = ""
	a.WorktreeFrom = ""
	a.mu.Unlock()
	m.emit("agent.config", a.viewMap())
	m.goSave()
	return nil
}
