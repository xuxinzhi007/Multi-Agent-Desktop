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
	// 文案改成「命中 80%」（有意外失效时后面再挂「· 意外 N 次」）。
	if !strings.Contains(m.statusLine(), "命中 80%") {
		t.Fatalf("状态栏应显示缓存命中率：\n%s", m.statusLine())
	}
}

func TestWatchedTurnClearsWhenIdle(t *testing.T) {
	m := burstTestModel(t)
	m.busy = true
	m.phase = "streaming"
	m.ctxStats.EstimatedTok = 186500
	m.ctxStats.WindowLimitTok = 131300
	if !strings.Contains(m.activityLine(), "上下文超出窗口") {
		t.Fatalf("超出窗口时活动行应说明还在收尾：%s", m.activityLine())
	}
	if !strings.Contains(m.formatContextStatusBadge(), "超出") {
		t.Fatalf("徽标应标明超出：%s", m.formatContextStatusBadge())
	}
	m.onEvent(cliMsg{event: "agent.status", data: map[string]any{"id": m.agentID, "status": "idle"}})
	if m.busy || m.phase != "" {
		t.Fatalf("会话空闲后不该继续显示正在输出 busy=%v phase=%s", m.busy, m.phase)
	}
}

func TestStatusLineShowsQuota(t *testing.T) {
	m := burstTestModel(t)
	m.width = 240
	m.quotaText = "剩余 12 / 100 Credits"
	if !strings.Contains(m.statusLine(), "剩余 12 / 100 Credits") {
		t.Fatalf("状态栏应带上额度：%s", m.statusLine())
	}
}
