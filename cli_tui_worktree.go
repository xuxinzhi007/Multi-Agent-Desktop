package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"multi-agent-desktop/internal/agent"
)

func (m *cliModel) cmdWorktree(arg string) string {
	if m.mgr == nil || m.agentID == "" {
		return "还没有当前会话"
	}
	cmd, rest, _ := strings.Cut(strings.TrimSpace(arg), " ")
	cmd = strings.ToLower(strings.TrimSpace(cmd))
	target := strings.TrimSpace(rest)
	switch cmd {
	case "", "status", "show":
		return m.worktreeStatusText(target)
	case "merge":
		return m.worktreeMerge(target)
	case "discard":
		return m.worktreeDiscard(target)
	default:
		return "用法：/worktree 查看隔离状态；/worktree merge [会话] 合回主干；/worktree discard [会话] 丢弃工作树和 mad/ 分支。未写会话时对当前会话操作；也可以填子会话的名字或 ID。"
	}
}

func (m *cliModel) resolveWorktreeTarget(arg string) (string, string) {
	if strings.TrimSpace(arg) == "" {
		return m.agentID, ""
	}
	id, err := resolveWorktreeAgent(m.mgr, m.agentID, arg)
	if err != nil {
		return "", err.Error()
	}
	return id, ""
}

// resolveWorktreeAgent 按 ID 或名字找当前会话或其子会话（合回/丢弃只允许这两类）。
func resolveWorktreeAgent(mgr *agent.Manager, selfID, arg string) (string, error) {
	arg = strings.TrimSpace(arg)
	if mgr == nil {
		return "", fmt.Errorf("没有会话内核")
	}
	if a, ok := mgr.Get(arg); ok {
		sn := a.Snapshot()
		if sn.ID == selfID || sn.ParentID == selfID {
			return sn.ID, nil
		}
		return "", fmt.Errorf("只能操作当前会话或它的子会话，不能操作 %s", sn.Name)
	}
	var matches []string
	for _, a := range mgr.List() {
		sn := a.Snapshot()
		if sn.Name != arg {
			continue
		}
		if sn.ID == selfID || sn.ParentID == selfID {
			matches = append(matches, sn.ID)
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) > 1 {
		return "", fmt.Errorf("有多个同名会话 %s，请改用 ID", arg)
	}
	return "", fmt.Errorf("没有这个会话：%s", arg)
}

func (m *cliModel) worktreeStatusText(arg string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	var b strings.Builder
	b.WriteString("工作树隔离\n")
	if arg != "" {
		id, errMsg := m.resolveWorktreeTarget(arg)
		if errMsg != "" {
			return errMsg
		}
		b.WriteString(formatWorktreeSession(ctx, m.mgr, id, "当前查询"))
		return strings.TrimRight(b.String(), "\n")
	}

	b.WriteString(formatWorktreeSession(ctx, m.mgr, m.agentID, "当前会话"))
	if isolated := isolatedChildren(m.mgr, m.agentID); len(isolated) > 0 {
		b.WriteString("\n已隔离的子会话：\n")
		for _, id := range isolated {
			b.WriteString(formatWorktreeSession(ctx, m.mgr, id, ""))
		}
		b.WriteString("合回某个子会话：/worktree merge <名字或ID>\n丢弃某个子会话：/worktree discard <名字或ID>\n")
	} else {
		b.WriteString("没有已隔离的子会话。默认子会话与当前会话共用同一份检出，不需要合回。\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

func (m *cliModel) worktreeMerge(arg string) string {
	id, errMsg := m.resolveWorktreeTarget(arg)
	if errMsg != "" {
		return errMsg
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	res, err := m.mgr.MergeWorktree(ctx, id)
	if err != nil {
		return err.Error()
	}
	return agent.FormatWorktreeMerge(res)
}

func (m *cliModel) worktreeDiscard(arg string) string {
	id, errMsg := m.resolveWorktreeTarget(arg)
	if errMsg != "" {
		return errMsg
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	st, ok, _ := m.mgr.WorktreeStatus(ctx, id)
	if !ok {
		return "这个会话没有隔离工作树，无需丢弃。"
	}
	if err := m.mgr.DiscardWorktree(ctx, id); err != nil {
		return err.Error()
	}
	branch := st.Branch
	if branch == "" {
		branch = "mad/ 分支"
	}
	return fmt.Sprintf("已丢弃隔离工作树和分支 %s，未合回的改动已删除；会话已回到共享目录。", branch)
}

func formatWorktreeSession(ctx context.Context, mgr *agent.Manager, id, label string) string {
	a, ok := mgr.Get(id)
	if !ok {
		return fmt.Sprintf("%s  找不到会话 %s\n", label, id)
	}
	sn := a.Snapshot()
	head := sn.Name + "  (" + sn.ID + ")"
	if label != "" {
		head = label + "  " + head
	}
	st, isolated, err := mgr.WorktreeStatus(ctx, id)
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n", head)
	if !isolated {
		fmt.Fprintf(&b, "  未隔离，与仓库共用检出：%s\n", shortPath(a.EffectiveWorkDir(mgr)))
		return b.String()
	}
	if err != nil {
		fmt.Fprintf(&b, "  已隔离（分支 %s，路径 %s），但读取状态失败：%s\n", st.Branch, shortPath(st.Path), err.Error())
		return b.String()
	}
	fmt.Fprintf(&b, "  %s\n", indentBlock(st.Explain(), "  "))
	return b.String()
}

func indentBlock(s, prefix string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return s
	}
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		if i == 0 {
			continue
		}
		lines[i] = prefix + line
	}
	return strings.Join(lines, "\n")
}

func isolatedChildren(mgr *agent.Manager, parentID string) []string {
	if mgr == nil || parentID == "" {
		return nil
	}
	var ids []string
	for _, a := range mgr.List() {
		sn := a.Snapshot()
		if sn.ParentID == parentID && sn.Worktree != "" {
			ids = append(ids, sn.ID)
		}
	}
	return ids
}

func worktreeStatusLine(mgr *agent.Manager, id, cwd string) string {
	if mgr == nil || id == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	st, ok, err := mgr.WorktreeStatus(ctx, id)
	if !ok {
		if n := len(isolatedChildren(mgr, id)); n > 0 {
			return fmt.Sprintf("有 %d 个已隔离的子会话（/worktree 查看，/worktree merge 合回）", n)
		}
		return ""
	}
	if err != nil {
		return fmt.Sprintf("已隔离 %s（读取状态失败）", st.Branch)
	}
	_ = cwd
	var bits []string
	if st.Branch != "" {
		bits = append(bits, "分支 "+st.Branch)
	}
	if st.Dirty {
		bits = append(bits, "有未提交改动")
	}
	if st.Ahead > 0 {
		bits = append(bits, fmt.Sprintf("超前 %d 个提交", st.Ahead))
	}
	bits = append(bits, "可用 /worktree merge 合回或 /worktree discard 丢弃")
	return "已隔离（" + strings.Join(bits, "，") + "）"
}
