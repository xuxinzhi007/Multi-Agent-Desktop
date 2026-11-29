package agent

// workdir.go 是全局与会话级工作目录、附加根和工作树隔离。

import (
	"context"
	"fmt"
	"log"

	"multi-agent-desktop/internal/workdir"
)

func (m *Manager) SetWorkDir(dir string) {
	m.mu.Lock()
	m.workDir = dir
	m.mu.Unlock()
}

// SetWorktreeMode 设置自动隔离的范围：children / all / off。
// children（默认）和 off 都不会在选目录时自动建工作树；all 才会。
func (m *Manager) SetWorktreeMode(mode string) {
	switch mode {
	case "all", "off", "children":
	default:
		// 非法值按默认 children：与空配置一样，不自动隔离。
		mode = "children"
	}
	m.mu.Lock()
	m.worktreeMode = mode
	m.mu.Unlock()
}

// autoIsolate 判断这个会话选目录时是否该自动开工作树。
//
// 只有 mode=all 才自动隔离。create_agent、飞书助手、普通子会话默认
// 共用父会话（或自己刚选的）那份检出；要隔离必须显式请求
// （delegate isolated、Supervisor、EnableWorktree / 文件夹弹层）。
func (m *Manager) autoIsolate() bool {
	m.mu.RLock()
	mode := m.worktreeMode
	m.mu.RUnlock()
	return mode == "all"
}

// SetAgentWorkDir 设置会话级工作目录（不影响其他会话）。
func (m *Manager) SetAgentWorkDir(id, dir string) error {
	a, ok := m.Get(id)
	if !ok {
		return fmt.Errorf("agent %s not found", id)
	}
	// 换目录等于离开隔离的工作树。先收掉它，否则会留下一个孤儿检出。
	if sn := a.Snapshot(); sn.Worktree != "" {
		m.disableWorktreeQuiet(id)
	}
	a.mu.Lock()
	a.WorkDir = dir
	a.mu.Unlock()
	m.syncApprovalRoots(a)
	m.goSave()

	// mode=all 时选目录会自动开工作树。失败静默——不是仓库、没有权限、
	// 目录太宽，都不该拦住"选目录"这件正事；写安全的版本校验仍会在共享检出时兜住覆盖。
	if dir != "" && m.autoIsolate() {
		if err := m.EnableWorktree(context.Background(), id); err != nil {
			log.Printf("auto worktree for %s: %v", id, err)
		}
	}
	return nil
}

// SetAgentExtraDirs 换这个会话主目录之外声明的工作区根。
//
// 校验和主目录一样严：不能是主目录/桌面/文稿/下载，必须真实存在。
// 这些根同时开放给文件读写、跨根检索和 bash 的可选 cwd。
func (m *Manager) SetAgentExtraDirs(id string, dirs []string) error {
	a, ok := m.Get(id)
	if !ok {
		return fmt.Errorf("agent %s not found", id)
	}
	main := a.EffectiveWorkDir(m)
	if main == "" {
		return fmt.Errorf("先给这个会话选一个主工作目录，再加工作区根")
	}
	roots, err := workdir.NewRoots(main, dirs...)
	if err != nil {
		return err
	}
	a.mu.Lock()
	a.ExtraDirs = append([]string(nil), roots[1:]...)
	a.mu.Unlock()
	m.syncApprovalRoots(a)
	m.emit("agent.config", a.viewMap())
	m.goSave()
	return nil
}

// EffectiveExtraDirs 是这个会话主目录之外声明的工作区根。
func (a *Agent) EffectiveExtraDirs() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.ExtraDirs...)
}

// WorkspaceRoots 返回这个会话当前的工作区根集合（主目录 + 附加根）。
// 主目录为空、或目录非法时退化为只含主目录的集合，调用方拿到的不会是碎的半组。
func (a *Agent) WorkspaceRoots(m *Manager) workdir.Roots {
	main := a.EffectiveWorkDir(m)
	if main == "" {
		return nil
	}
	roots, err := workdir.NewRoots(main, a.EffectiveExtraDirs()...)
	if err != nil {
		return workdir.Roots{main}
	}
	return roots
}

func (a *Agent) EffectiveWorkDir(m *Manager) string {
	a.mu.Lock()
	dir := a.WorkDir
	a.mu.Unlock()
	return dir
}

// defaultWorkDir 是全局工作目录，子会话没拿到父目录时的兵底。
func (m *Manager) defaultWorkDir() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.workDir
}
