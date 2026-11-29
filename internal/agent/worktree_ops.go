package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"multi-agent-desktop/internal/tool"
	"multi-agent-desktop/internal/worktree"
)

// worktreeMergeTool 把指定会话（默认当前会话）的隔离工作树合回主仓。
// 成功后删除工作树和 mad/ 分支，会话回到共享检出。
type worktreeMergeTool struct {
	m      *Manager
	fromID string
}

func (*worktreeMergeTool) Name() string { return "worktree_merge" }
func (*worktreeMergeTool) Writes() bool { return true }
func (*worktreeMergeTool) Description() string {
	return "Merge an isolated git worktree back into the repository's current branch, then remove the worktree directory and its mad/ branch. " +
		"Default target is this session; pass agentId to merge a child session's isolated worktree. " +
		"Requires both worktree and main checkout to be clean (no uncommitted changes); the tool will not commit for you. " +
		"On conflicts the merge is aborted and the main checkout is left unchanged. " +
		"Do not use this for shared-checkout children — they have no worktree to merge."
}
func (*worktreeMergeTool) Schema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"agentId": {"type": "string", "description": "Session whose isolated worktree should be merged. Defaults to the current session."}
		},
		"additionalProperties": false
	}`)
}

func (w *worktreeMergeTool) resolve(raw json.RawMessage) (string, error) {
	var in struct {
		AgentID string `json:"agentId"`
	}
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &in); err != nil {
			return "", fmt.Errorf("cannot parse arguments: %v", err)
		}
	}
	id := strings.TrimSpace(in.AgentID)
	if id == "" {
		id = w.fromID
	}
	if err := w.authorize(id); err != nil {
		return "", err
	}
	return id, nil
}

func (w *worktreeMergeTool) authorize(id string) error {
	if id == w.fromID {
		return nil
	}
	a, ok := w.m.Get(id)
	if !ok {
		return fmt.Errorf("找不到会话 %s", id)
	}
	if a.Snapshot().ParentID != w.fromID {
		return fmt.Errorf("只能合回自己或自己的子会话的隔离工作树")
	}
	return nil
}

func (w *worktreeMergeTool) Preview(ctx context.Context, raw json.RawMessage) (tool.Preview, error) {
	id, err := w.resolve(raw)
	if err != nil {
		return tool.Preview{}, err
	}
	st, ok, err := w.m.WorktreeStatus(ctx, id)
	if !ok {
		return tool.Preview{}, fmt.Errorf("会话 %s 没有隔离工作树，无需合回", id)
	}
	detail := fmt.Sprintf("把 %s 的分支 %s 合进主仓 %s（ff 优先，冲突则中止；成功后删除工作树和分支）", id, st.Branch, st.Into)
	if err != nil {
		detail += "；读取状态时有警告：" + err.Error()
	} else if st.Dirty || st.MainDirty {
		detail += "。注意：一侧工作区不干净时会拒绝合并。"
	}
	return tool.Preview{Title: "合回隔离工作树", Detail: detail}, nil
}

func (w *worktreeMergeTool) Execute(ctx context.Context, raw json.RawMessage) tool.Result {
	id, err := w.resolve(raw)
	if err != nil {
		return tool.Fail("%v", err)
	}
	res, err := w.m.MergeWorktree(ctx, id)
	if err != nil {
		out := tool.Fail("%v", err)
		if res.Repo != "" {
			out.Meta.Path = res.Repo
		}
		return out
	}
	how := "merge"
	if res.FastFwd {
		how = "fast-forward"
	}
	out := tool.OK(fmt.Sprintf("已把 %s 合进 %s（%s），并删除隔离工作树和分支。\n%s", res.Branch, res.Into, how, res.Output))
	out.Meta.Path = res.Repo
	return out
}

// worktreeDiscardTool 丢掉指定会话的隔离工作树和 mad/ 分支。
type worktreeDiscardTool struct {
	m      *Manager
	fromID string
}

func (*worktreeDiscardTool) Name() string { return "worktree_discard" }
func (*worktreeDiscardTool) Writes() bool { return true }
func (*worktreeDiscardTool) Description() string {
	return "Discard an isolated git worktree: delete the worktree directory and its mad/ branch. " +
		"Unmerged commits and uncommitted changes in that worktree are lost; the shared main checkout is not modified. " +
		"Default target is this session; pass agentId to discard a child session's isolated worktree. " +
		"Do not use this for shared-checkout children — they have no worktree to discard."
}
func (*worktreeDiscardTool) Schema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"agentId": {"type": "string", "description": "Session whose isolated worktree should be discarded. Defaults to the current session."}
		},
		"additionalProperties": false
	}`)
}

func (w *worktreeDiscardTool) resolve(raw json.RawMessage) (string, error) {
	var in struct {
		AgentID string `json:"agentId"`
	}
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &in); err != nil {
			return "", fmt.Errorf("cannot parse arguments: %v", err)
		}
	}
	id := strings.TrimSpace(in.AgentID)
	if id == "" {
		id = w.fromID
	}
	if id == w.fromID {
		return id, nil
	}
	a, ok := w.m.Get(id)
	if !ok {
		return "", fmt.Errorf("找不到会话 %s", id)
	}
	if a.Snapshot().ParentID != w.fromID {
		return "", fmt.Errorf("只能丢弃自己或自己的子会话的隔离工作树")
	}
	return id, nil
}

func (w *worktreeDiscardTool) Preview(ctx context.Context, raw json.RawMessage) (tool.Preview, error) {
	id, err := w.resolve(raw)
	if err != nil {
		return tool.Preview{}, err
	}
	st, ok, err := w.m.WorktreeStatus(ctx, id)
	if !ok {
		return tool.Preview{}, fmt.Errorf("会话 %s 没有隔离工作树", id)
	}
	detail := fmt.Sprintf("删除 %s 的工作树和分支 %s，未合回的提交会丢失；主仓不受影响", id, st.Branch)
	if err == nil && st.Ahead > 0 {
		detail += fmt.Sprintf("（相对 %s 超前 %d 个提交）", st.Into, st.Ahead)
	}
	return tool.Preview{Title: "丢弃隔离工作树", Detail: detail}, nil
}

func (w *worktreeDiscardTool) Execute(ctx context.Context, raw json.RawMessage) tool.Result {
	id, err := w.resolve(raw)
	if err != nil {
		return tool.Fail("%v", err)
	}
	st, _, _ := w.m.WorktreeStatus(ctx, id)
	if err := w.m.DiscardWorktree(ctx, id); err != nil {
		return tool.Fail("%v", err)
	}
	branch := st.Branch
	if branch == "" {
		branch = "mad/ 分支"
	}
	res := tool.OK(fmt.Sprintf("已丢弃会话 %s 的隔离工作树和分支 %s，未合回的改动已删除；会话已回到共享目录。", id, branch))
	if st.Repo != "" {
		res.Meta.Path = st.Repo
	}
	return res
}

func registerWorktreeTools(reg *tool.Registry, m *Manager, fromID string) {
	if reg == nil || m == nil || fromID == "" {
		return
	}
	reg.Register(&worktreeMergeTool{m: m, fromID: fromID})
	reg.Register(&worktreeDiscardTool{m: m, fromID: fromID})
}

// FormatWorktreeMerge 把合回结果说成人话，给 CLI / API 复用。
func FormatWorktreeMerge(res worktree.MergeResult) string {
	how := "merge"
	if res.FastFwd {
		how = "fast-forward"
	}
	msg := fmt.Sprintf("已把 %s 合进 %s（%s），并删除隔离工作树和分支。", res.Branch, res.Into, how)
	if strings.TrimSpace(res.Output) != "" {
		msg += "\n" + strings.TrimSpace(res.Output)
	}
	return msg
}
