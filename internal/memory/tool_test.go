package memory

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestMemorySearchToolEmpty(t *testing.T) {
	s := mustOpen(t)
	tool := NewSearchTool(s, "sess-a")

	res := tool.Execute(context.Background(), json.RawMessage(`{"query": "不存在的东西"}`))
	if res.Status != "ok" {
		t.Fatalf("空结果应返回 ok 文案，status=%s content=%s", res.Status, res.Content)
	}
	if !strings.Contains(res.Content, "没有匹配") || !strings.Contains(res.Content, "当前会话 sess-a") {
		t.Fatalf("空结果应标明当前会话范围：%q", res.Content)
	}
	if strings.Contains(res.Content, "长期记忆") || strings.Contains(res.Content, "以前的结论") {
		t.Fatalf("空结果不应把日志说成结论：%q", res.Content)
	}
}

func TestMemorySearchToolDefaultsToCurrentSession(t *testing.T) {
	ctx := context.Background()
	s := mustOpen(t)

	if _, err := s.AppendEvent(ctx, Event{
		Kind: "message", Source: "agent", AgentID: "sess-a",
		Content:   "本会话要交夹爪方案评审材料",
		CreatedAt: time.Now().Unix(),
	}); err != nil {
		t.Fatalf("AppendEvent a: %v", err)
	}
	if _, err := s.AppendEvent(ctx, Event{
		Kind: "message", Source: "agent", AgentID: "sess-b",
		Content:   "另一个会话也在谈评审材料，不应默认出现",
		CreatedAt: time.Now().Unix(),
	}); err != nil {
		t.Fatalf("AppendEvent b: %v", err)
	}
	if _, err := s.UpsertNote(ctx, Note{Title: "评审安排", Body: "周三下午三点评审", Source: "manual"}); err != nil {
		t.Fatalf("UpsertNote: %v", err)
	}
	if _, err := s.PutFact(ctx, Fact{Subject: "评审", Predicate: "时间", Object: "周三下午三点"}); err != nil {
		t.Fatalf("PutFact: %v", err)
	}

	tool := NewSearchTool(s, "sess-a")
	res := tool.Execute(ctx, json.RawMessage(`{"query": "评审", "limit": 8}`))
	if res.Status != "ok" {
		t.Fatalf("Execute 失败：%s", res.Content)
	}
	if !strings.Contains(res.Content, "会话日志命中") || !strings.Contains(res.Content, "不是结论") {
		t.Fatalf("结果应标明这是日志命中而不是结论：%s", res.Content)
	}
	if !strings.Contains(res.Content, "范围=当前会话 sess-a") {
		t.Fatalf("结果应标明当前会话范围：%s", res.Content)
	}
	if !strings.Contains(res.Content, "本会话要交夹爪方案评审材料") {
		t.Fatalf("应命中当前会话日志：%s", res.Content)
	}
	if !strings.Contains(res.Content, "会话 sess-a") {
		t.Fatalf("命中应标注会话：%s", res.Content)
	}
	if strings.Contains(res.Content, "另一个会话也在谈评审材料") {
		t.Fatalf("默认范围不应带出其它会话：%s", res.Content)
	}
	if strings.Contains(res.Content, "周三下午三点") {
		t.Fatalf("工具不应把笔记或事实表当作结论返回：%s", res.Content)
	}
}

func TestMemorySearchToolEmptyQueryDoesNotDumpGlobal(t *testing.T) {
	ctx := context.Background()
	s := mustOpen(t)
	if _, err := s.AppendEvent(ctx, Event{
		Kind: "message", Source: "agent", AgentID: "sess-a",
		Content:   "本会话最近一句",
		CreatedAt: time.Now().Unix(),
	}); err != nil {
		t.Fatalf("AppendEvent a: %v", err)
	}
	if _, err := s.AppendEvent(ctx, Event{
		Kind: "message", Source: "agent", AgentID: "sess-b",
		Content:   "其它会话不该被空查询倒出",
		CreatedAt: time.Now().Unix(),
	}); err != nil {
		t.Fatalf("AppendEvent b: %v", err)
	}

	tool := NewSearchTool(s, "sess-a")
	res := tool.Execute(ctx, json.RawMessage(`{}`))
	if res.Status != "ok" {
		t.Fatalf("空查询应返回 ok：%s", res.Content)
	}
	if !strings.Contains(res.Content, "本会话最近一句") || !strings.Contains(res.Content, "范围=当前会话 sess-a") {
		t.Fatalf("空查询应只列出本会话最近日志：%s", res.Content)
	}
	if strings.Contains(res.Content, "其它会话不该被空查询倒出") {
		t.Fatalf("空查询不得倾倒全部会话：%s", res.Content)
	}

	allEmpty := tool.Execute(ctx, json.RawMessage(`{"all": true}`))
	if allEmpty.Status != "ok" {
		t.Fatalf("all=true 的空查询应返回 ok 说明：%s", allEmpty.Content)
	}
	if !strings.Contains(allEmpty.Content, "需要提供 query") || strings.Contains(allEmpty.Content, "其它会话不该被空查询倒出") {
		t.Fatalf("all=true 且无 query 不得倾倒全部日志：%s", allEmpty.Content)
	}

	noSession := NewSearchTool(s, "")
	orphaned := noSession.Execute(ctx, json.RawMessage(`{"query": "一句"}`))
	if orphaned.Status != "ok" {
		t.Fatalf("无当前会话时应返回 ok 说明：%s", orphaned.Content)
	}
	if !strings.Contains(orphaned.Content, "没有当前会话范围") || strings.Contains(orphaned.Content, "其它会话不该被空查询倒出") {
		t.Fatalf("缺少会话范围时不得回落全局搜索：%s", orphaned.Content)
	}
}

func TestMemorySearchToolExplicitBroaderScope(t *testing.T) {
	ctx := context.Background()
	s := mustOpen(t)
	now := time.Now().Unix()
	if _, err := s.AppendEvent(ctx, Event{
		Kind: "message", Source: "agent", AgentID: "sess-a",
		Content: "本会话也提到夹爪方案", CreatedAt: now,
	}); err != nil {
		t.Fatalf("AppendEvent a: %v", err)
	}
	if _, err := s.AppendEvent(ctx, Event{
		Kind: "message", Source: "agent", AgentID: "sess-b",
		Content: "另一会话的夹爪方案讨论", CreatedAt: now,
	}); err != nil {
		t.Fatalf("AppendEvent b: %v", err)
	}

	tool := NewSearchTool(s, "sess-a")
	all := tool.Execute(ctx, json.RawMessage(`{"query": "夹爪", "all": true}`))
	if all.Status != "ok" {
		t.Fatalf("all=true 失败：%s", all.Content)
	}
	if !strings.Contains(all.Content, "范围=全部会话") {
		t.Fatalf("应标明全部会话范围：%s", all.Content)
	}
	if !strings.Contains(all.Content, "本会话也提到夹爪方案") || !strings.Contains(all.Content, "另一会话的夹爪方案讨论") {
		t.Fatalf("all=true 应能查到其它会话：%s", all.Content)
	}

	other := tool.Execute(ctx, json.RawMessage(`{"query": "夹爪", "agentId": "sess-b"}`))
	if other.Status != "ok" {
		t.Fatalf("指定会话失败：%s", other.Content)
	}
	if !strings.Contains(other.Content, "范围=指定会话 sess-b") {
		t.Fatalf("应标明指定会话范围：%s", other.Content)
	}
	if !strings.Contains(other.Content, "另一会话的夹爪方案讨论") {
		t.Fatalf("应命中指定会话：%s", other.Content)
	}
	if strings.Contains(other.Content, "本会话也提到夹爪方案") {
		t.Fatalf("指定会话不应带出当前会话：%s", other.Content)
	}
}

func TestMemorySearchToolCopyIsSessionLog(t *testing.T) {
	desc := NewSearchTool(mustOpen(t), "sess-a").Description()
	for _, banned := range []string{"查跨会话的长期记忆", "沉淀笔记、事实条目"} {
		if strings.Contains(desc, banned) {
			t.Fatalf("工具说明仍把日志说成第二大脑：%q in %s", banned, desc)
		}
	}
	if !strings.Contains(desc, "不是长期记忆") {
		t.Fatalf("工具说明应明确这不是长期记忆：%s", desc)
	}
	for _, want := range []string{"会话日志", "默认只查当前会话", "all=true"} {
		if !strings.Contains(desc, want) {
			t.Fatalf("工具说明缺少 %q：%s", want, desc)
		}
	}
}

func TestMemorySearchFindsAutoLoggedEvent(t *testing.T) {
	ctx := context.Background()
	s := mustOpen(t)
	// 模拟产品已有的自动写入：会话消息进入 events/FTS，而不是被关掉。
	if _, err := s.AppendEvent(ctx, Event{
		Kind: "message", Source: "agent", AgentID: "sess-a",
		Content:   "用户刚才说下周交夹爪方案",
		Meta:      `{"role":"user"}`,
		CreatedAt: time.Now().Unix(),
	}); err != nil {
		t.Fatalf("AppendEvent: %v", err)
	}

	res := NewSearchTool(s, "sess-a").Execute(ctx, json.RawMessage(`{"query": "夹爪方案"}`))
	if res.Status != "ok" {
		t.Fatalf("Execute 失败：%s", res.Content)
	}
	if !strings.Contains(res.Content, "用户刚才说下周交夹爪方案") {
		t.Fatalf("自动写入的日志应能被本会话检索到：%s", res.Content)
	}
	if !strings.Contains(res.Content, "用户消息") {
		t.Fatalf("命中应带上角色标题：%s", res.Content)
	}
}

func TestMemorySearchToolNilStore(t *testing.T) {
	tool := NewSearchTool(nil, "sess-a")
	res := tool.Execute(context.Background(), json.RawMessage(`{"query": "x"}`))
	if res.Status == "ok" {
		t.Fatal("nil store 应返回失败结果")
	}
	if !strings.Contains(res.Content, "会话日志库没有接到当前进程") {
		t.Fatalf("失败文案不符：%q", res.Content)
	}
}

func TestFormatLogTimeUsesShanghai(t *testing.T) {
	// 1700000000 = 2023-11-14 22:13:20 UTC = 2023-11-15 06:13 CST。
	got := formatLogTime(1700000000)
	if !strings.Contains(got, "2023-11-15 06:13") {
		t.Fatalf("日志时间应按 Asia/Shanghai 标注，got %q", got)
	}
}
