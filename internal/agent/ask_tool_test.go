package agent

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"

	"multi-agent-desktop/internal/llm"
	"multi-agent-desktop/internal/tool"
)

func TestAskAgentReturnsPeerReply(t *testing.T) {
	skipSlow(t)
	m := NewManager(llm.Config{Provider: "mock"}, func(string, any) {})
	a := m.Create("a", "甲", "r")
	b := m.Create("b", "乙", "r")
	b.Backend = "mock"

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	res := (&askAgentTool{m: m, fromID: a.ID}).Execute(ctx, []byte(`{"name":"乙","task":"看一下这段"}`))
	if res.Status != tool.StatusOK {
		t.Fatalf("status=%s content=%s", res.Status, res.Content)
	}
	if !strings.Contains(res.Content, "收到") {
		t.Fatalf("reply = %q", res.Content)
	}
}

func TestAskAgentReportsPeerFailure(t *testing.T) {
	m := NewManager(llm.Config{Provider: "mock"}, func(string, any) {})
	a := m.Create("a", "甲", "r")
	b := m.Create("b", "乙", "r")
	b.mu.Lock()
	b.Backend = "loop"
	b.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res := (&askAgentTool{m: m, fromID: a.ID}).Execute(ctx, []byte(`{"name":"乙","task":"看一下"}`))
	if res.Status == tool.StatusOK || !strings.Contains(res.Content, "异常结束") || !strings.Contains(res.Content, "还没有模型") {
		t.Fatalf("status=%s content=%s", res.Status, res.Content)
	}
}

func TestAskAgentReportsPeerGone(t *testing.T) {
	m := NewManager(llm.Config{Provider: "mock"}, func(string, any) {})
	a := m.Create("a", "甲", "r")
	b := m.Create("b", "乙", "r")
	close(b.done)
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		b.mu.Lock()
		gone := b.workerGone
		b.mu.Unlock()
		if gone {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	res := (&askAgentTool{m: m, fromID: a.ID}).Execute(context.Background(), []byte(`{"name":"乙","task":"看一下"}`))
	if res.Status == tool.StatusOK || !strings.Contains(res.Content, "会话已结束") {
		t.Fatalf("status=%s content=%s", res.Status, res.Content)
	}
}

func TestAskAgentAdoptsCallerWorkDir(t *testing.T) {
	skipSlow(t)
	m := NewManager(llm.Config{Provider: "mock"}, func(string, any) {})
	a := m.Create("a", "甲", "r")
	b := m.Create("b", "乙", "r")
	b.mu.Lock()
	b.Backend = "mock"
	b.mu.Unlock()
	if err := m.SetAgentWorkDir(a.ID, "/proj/caller"); err != nil {
		t.Fatal(err)
	}
	if err := m.SetAgentWorkDir(b.ID, "/proj/old"); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	res := (&askAgentTool{m: m, fromID: a.ID}).Execute(ctx, []byte(`{"name":"乙","task":"看一下这段"}`))
	if res.Status != tool.StatusOK {
		t.Fatalf("status=%s content=%s", res.Status, res.Content)
	}
	if got := b.EffectiveWorkDir(m); got != "/proj/caller" {
		t.Fatalf("workdir=%q, want caller repo", got)
	}
}

func TestAskAgentKeepsDirWhenCallerHasNone(t *testing.T) {
	skipSlow(t)
	m := NewManager(llm.Config{Provider: "mock"}, func(string, any) {})
	m.Create("a", "甲", "r")
	b := m.Create("b", "乙", "r")
	b.mu.Lock()
	b.Backend = "mock"
	b.mu.Unlock()
	if err := m.SetAgentWorkDir(b.ID, "/proj/old"); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	res := (&askAgentTool{m: m, fromID: "a"}).Execute(ctx, []byte(`{"name":"乙","task":"看一下这段"}`))
	if res.Status != tool.StatusOK {
		t.Fatalf("status=%s content=%s", res.Status, res.Content)
	}
	if got := b.EffectiveWorkDir(m); got != "/proj/old" {
		t.Fatalf("workdir=%q, want old repo kept", got)
	}
}

func TestAskAgentRejectsCycle(t *testing.T) {
	m := NewManager(llm.Config{Provider: "mock"}, func(string, any) {})
	a := m.Create("a", "甲", "r")
	b := m.Create("b", "乙", "r")
	if err := m.beginAsk(b.ID, a.ID); err != nil {
		t.Fatal(err)
	}
	res := (&askAgentTool{m: m, fromID: a.ID}).Execute(context.Background(), []byte(`{"name":"乙","task":"回来"}`))
	if res.Status == tool.StatusOK {
		t.Fatalf("cycle was allowed: %s", res.Content)
	}
}

func TestMessagesExtendRequiresPrefix(t *testing.T) {
	base := []llm.Message{{Role: "user", Content: "hi"}}
	if messagesExtend(base, []llm.Message{{Role: "user", Content: "hi"}}) {
		t.Fatal("same length should not extend")
	}
	if messagesExtend(base, []llm.Message{{Role: "user", Content: "other"}, {Role: "assistant", Content: "x"}}) {
		t.Fatal("different prefix should not extend")
	}
	longer := []llm.Message{{Role: "user", Content: "hi"}, {Role: "assistant", Content: "yo"}}
	if !messagesExtend(base, longer) {
		t.Fatal("longer prefix should extend")
	}
}

func TestAskAgentEmitsSubtaskProgressEvents(t *testing.T) {
	skipSlow(t)
	m, rec := newCollectingManager()
	t.Cleanup(m.drainTest)
	parent := m.Create("p", "主会话", "统筹")
	child := m.create("c", "data-workflow 阅读", "阅读", parent.ID)
	child.mu.Lock()
	child.Backend = "mock"
	child.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	res := (&askAgentTool{m: m, fromID: parent.ID}).Execute(ctx, mustAsk("data-workflow 阅读", "阅读仓库结构"))
	if res.Status != tool.StatusOK {
		t.Fatalf("ask: status=%s content=%s", res.Status, res.Content)
	}

	evs := rec.named("agent.subtask")
	var phases []string
	var sawName, sawTask bool
	for _, e := range evs {
		ph, _ := e.payload["phase"].(string)
		phases = append(phases, ph)
		if ph == "batch_start" {
			if pid, _ := e.payload["parentId"].(string); pid != parent.ID {
				t.Fatalf("batch_start parentId=%q, want %q", pid, parent.ID)
			}
			items, _ := e.payload["items"].([]any)
			if len(items) != 1 {
				t.Fatalf("batch_start items=%v", items)
			}
			it, _ := items[0].(map[string]any)
			if it["childId"] != child.ID || it["name"] != "data-workflow 阅读" {
				t.Fatalf("batch_start item=%v", it)
			}
			if act, _ := it["activity"].(string); strings.Contains(act, "阅读仓库结构") {
				sawTask = true
			}
			sawName = true
		}
	}
	joined := strings.Join(phases, ",")
	if !strings.Contains(joined, "batch_start") || !strings.Contains(joined, "child_done") || !strings.Contains(joined, "batch_done") {
		t.Fatalf("ask_agent 应发出与 delegate 相同的子任务阶段，实际 %v", phases)
	}
	if !sawName || !sawTask {
		t.Fatalf("batch_start 应带上子智能体名字和任务：%+v", evs)
	}
}

func TestAskAgentDoesNotRecreateWorktreeWhenAlreadyIsolated(t *testing.T) {
	skipSlow(t)
	repo := gitRepo(t)
	m := NewManager(llm.Config{Provider: "mock"}, func(string, any) {})
	parent := m.Create("a", "甲", "r")
	child := m.create("b", "乙", "r", parent.ID)
	child.mu.Lock()
	child.Backend = "mock"
	child.mu.Unlock()
	if err := m.SetAgentWorkDir(parent.ID, repo); err != nil {
		t.Fatal(err)
	}
	if err := m.SetAgentWorkDir(child.ID, repo); err != nil {
		t.Fatal(err)
	}
	if err := m.EnableWorktree(context.Background(), child.ID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.DisableWorktree(context.Background(), child.ID) })
	before := child.Snapshot()
	if before.Worktree == "" {
		t.Fatal("显式隔离应当已经建好工作树")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	res := (&askAgentTool{m: m, fromID: parent.ID}).Execute(ctx, []byte(`{"name":"乙","task":"看一下这段"}`))
	if res.Status != tool.StatusOK {
		t.Fatalf("status=%s content=%s", res.Status, res.Content)
	}
	after := child.Snapshot()
	if after.Worktree != before.Worktree || after.WorktreeBranch != before.WorktreeBranch {
		t.Fatalf("不该拆掉已有工作树再重建：before=%+v after=%+v", before, after)
	}
	if n := gitWorktreeCount(t, repo); n != 2 {
		t.Fatalf("应当只有主仓 + 一份工作树，实际 %d", n)
	}
}

func TestCreateAgentWithTaskKeepsSingleWorktreeWhenModeAll(t *testing.T) {
	repo := gitRepo(t)
	m := NewManager(llm.Config{Provider: "mock"}, func(string, any) {})
	m.SetWorktreeMode("all")
	parent := m.Create("a", "lead", "r")
	if err := m.SetAgentWorkDir(parent.ID, repo); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, a := range m.List() {
			if a.Snapshot().Worktree != "" {
				_ = m.DisableWorktree(context.Background(), a.ID)
			}
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	res := (&createAgentTool{m: m, fromID: parent.ID}).Execute(ctx, []byte(`{"name":"helper","role":"审查","task":"看一下"}`))
	if !strings.Contains(res.Content, "已创建") {
		t.Fatalf("content=%s", res.Content)
	}
	child, err := m.FindByName("helper")
	if err != nil {
		t.Fatal(err)
	}
	sn := child.Snapshot()
	if sn.Worktree == "" || sn.WorktreeBranch == "" {
		t.Fatalf("mode=all 应当给子会话建一份工作树：%+v", sn)
	}
	if sn.WorktreeBranch != "mad/helper" {
		t.Fatalf("create_agent+task 应保留第一份工作树，不该建成 mad/helper-2：%+v", sn)
	}
	// 父会话在 mode=all 下也会有一份，再加上子会话，一共 3 份检出（含主仓）。
	if n := gitWorktreeCount(t, repo); n != 3 {
		t.Fatalf("应当是主仓 + 父会话工作树 + 子会话工作树，实际 %d", n)
	}
}

func gitWorktreeCount(t *testing.T, repo string) int {
	t.Helper()
	cmd := exec.Command("git", "-C", repo, "worktree", "list", "--porcelain")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git worktree list: %v (%s)", err, out)
	}
	n := 0
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "worktree ") {
			n++
		}
	}
	return n
}
