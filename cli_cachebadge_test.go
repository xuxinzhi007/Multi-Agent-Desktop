package main

// cli_cachebadge_test.go 验证前缀缓存命中数在 CLI 状态栏可见。

import (
	"strings"
	"testing"
)

func TestCLIStatusShowsCacheHitRate(t *testing.T) {
	m := burstTestModel(t)
	m.width = 200 // 状态栏按宽度截断，给足宽度让缓存徽标可见
	_, _ = m.Update(cliMsg{event: "agent.loop", data: map[string]any{
		"id":               m.agentID,
		"kind":             "done",
		"promptTokens":     1000,
		"cachedReadTokens": 800,
	}})
	if m.cachedTok != 800 || m.promptTok != 1000 {
		t.Fatalf("用量应被累计：cached=%d prompt=%d", m.cachedTok, m.promptTok)
	}
	if !strings.Contains(m.statusLine(), "缓存命中 80%") {
		t.Fatalf("状态栏应显示缓存命中率：\n%s", m.statusLine())
	}
}