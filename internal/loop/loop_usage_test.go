package loop

// loop_usage_test.go 验证上游真实用量（含前缀缓存命中数）被累计进状态，
// 让「前缀缓存是否真的生效」变成一个可见的数，而不是感觉。

import (
	"context"
	"testing"

	"multi-agent-desktop/internal/llm"
)

func TestLoopAccumulatesCachedReadTokens(t *testing.T) {
	m := &scriptedModel{turns: []llm.Turn{
		{Text: "done", Usage: llm.Usage{PromptTokens: 1000, CachedReadTokens: 800, Source: "openai.usage"}},
	}}
	r, _ := newRunner(m, nil)
	out := r.Run(context.Background(), &State{ID: "usage"})
	if out.PromptTokens != 1000 {
		t.Fatalf("PromptTokens = %d, want 1000", out.PromptTokens)
	}
	if out.CachedReadTokens != 800 {
		t.Fatalf("CachedReadTokens = %d, want 800（前缀缓存命中数必须被记下来）", out.CachedReadTokens)
	}
}

func TestLoopIgnoresUnknownUsage(t *testing.T) {
	m := &scriptedModel{turns: []llm.Turn{
		{Text: "done", Usage: llm.Usage{Unknown: true}},
	}}
	r, _ := newRunner(m, nil)
	out := r.Run(context.Background(), &State{ID: "usage2"})
	if out.PromptTokens != 0 || out.CachedReadTokens != 0 {
		t.Fatalf("上游没给用量时不该编数字：%+v", out)
	}
}