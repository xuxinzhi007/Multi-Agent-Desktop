package main

// cli_cache_stats_test.go 覆盖逐轮缓存样本的三种判定：
// 压缩轮记预期重建、正常命中轮什么都不记、未命中轮记意外并算间隔。

import (
	"strings"
	"testing"
	"time"
)

// 压缩触发的重建是必然的，不该算进意外失效。
func TestCacheStatsCompactTurnIsExpectedNotUnexpected(t *testing.T) {
	var c cacheStats
	c.record(cacheTurnSample{At: time.Now(), PromptTok: 12000, CachedTok: 0, Compacted: true})

	if c.expectedCount != 1 {
		t.Fatalf("压缩轮应记 1 次预期重建，得到 %d", c.expectedCount)
	}
	if c.missCount != 0 {
		t.Fatalf("压缩轮不应记意外失效，得到 %d 次", c.missCount)
	}
	if c.lastExpTok != 12000 {
		t.Fatalf("预期重建应记下重算量 12000，得到 %d", c.lastExpTok)
	}
	if !c.lastMissAt.IsZero() {
		t.Fatalf("压缩轮不该写意外失效时间：%v", c.lastMissAt)
	}
}

// 正常命中轮（命中率低于 100% 也算命中）不产生任何失效计数。
func TestCacheStatsHitTurnProducesNoMiss(t *testing.T) {
	var c cacheStats
	now := time.Now()
	c.record(cacheTurnSample{At: now, PromptTok: 10000, CachedTok: 9000})
	c.record(cacheTurnSample{At: now.Add(time.Second), PromptTok: 10000, CachedTok: 9500})

	if c.missCount != 0 || c.expectedCount != 0 {
		t.Fatalf("命中轮不该记失效：miss=%d expected=%d", c.missCount, c.expectedCount)
	}
	if got := c.hitRate(); got != 92 { // (9000+9500)/(10000+10000)=92.5 → 92
		t.Fatalf("命中占比应为 92，得到 %d", got)
	}
	if c.totalRequests() != 2 {
		t.Fatalf("总请求数应为 2，得到 %d", c.totalRequests())
	}
}

// 未命中轮记意外，并记录「距上次意外多久」「这次重算了多少 token」。
// 阈值：没命中的部分要占到这一轮 prompt 的一半以上才算意外。
func TestCacheStatsUnexpectedMissCountAndGap(t *testing.T) {
	var c cacheStats
	t0 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	c.record(cacheTurnSample{At: t0, PromptTok: 8000, CachedTok: 1000})
	// 只差一小截（本轮新增内容）不算意外，否则状态栏永远是「意外 N 次」。
	c.record(cacheTurnSample{At: t0.Add(time.Minute), PromptTok: 8000, CachedTok: 7900})
	c.record(cacheTurnSample{At: t0.Add(5 * time.Minute), PromptTok: 3000, CachedTok: 0})

	if c.missCount != 2 {
		t.Fatalf("应有 2 次意外失效（小尾巴未命中不计），得到 %d", c.missCount)
	}
	if c.lastMissTok != 3000 {
		t.Fatalf("最近一次意外失效重算量应为 3000，得到 %d", c.lastMissTok)
	}
	if c.lastMissGap != 5*time.Minute {
		t.Fatalf("距上次意外失效应为 5 分钟，得到 %v", c.lastMissGap)
	}
	if !c.lastMissAt.Equal(t0.Add(5 * time.Minute)) {
		t.Fatalf("最近一次意外失效时间不对：%v", c.lastMissAt)
	}
}

// 小尾巴未命中（< 50%）不够格算意外：正常轮次只有新增内容在缓存外。
func TestCacheStatsSmallMissIsNotUnexpected(t *testing.T) {
	var c cacheStats
	c.record(cacheTurnSample{At: time.Now(), PromptTok: 8000, CachedTok: 6000})
	if c.missCount != 0 {
		t.Fatalf("25%% 的未命中也计意外就成噪音了，得到 %d 次", c.missCount)
	}
	if c.recent()[0].MissTok != 2000 {
		t.Fatalf("样本仍要记下未命中的绝对值，得到 %d", c.recent()[0].MissTok)
	}
}

// 环形缓冲只保留最近 50 轮，且总数照记。
func TestCacheStatsRingBufferKeepsLast50(t *testing.T) {
	var c cacheStats
	for i := 0; i < 60; i++ {
		c.record(cacheTurnSample{At: time.Now(), PromptTok: 100 + i, CachedTok: 90})
	}
	if got := len(c.recent()); got != cacheSampleCap {
		t.Fatalf("环形缓冲应只留 %d 轮，得到 %d", cacheSampleCap, got)
	}
	if c.totalRequests() != 60 {
		t.Fatalf("总请求数应为 60，得到 %d", c.totalRequests())
	}
	if c.recent()[cacheSampleCap-1].PromptTok != 159 {
		t.Fatalf("最近的样本应是第 60 轮（prompt=159），得到 %d", c.recent()[cacheSampleCap-1].PromptTok)
	}
}

// 状态栏：有意外时带次数，没意外时只留命中率。
func TestCacheStatusSuffixShape(t *testing.T) {
	m := burstTestModel(t)
	m.width = 220
	m.promptTok, m.cachedTok = 1000, 910
	if s := m.cacheStatusSuffix(); s != "命中 91%" {
		t.Fatalf("没有意外时只该显示命中率，得到 %q", s)
	}
	m.cache.record(cacheTurnSample{At: time.Now(), PromptTok: 1000, CachedTok: 200})
	m.cache.record(cacheTurnSample{At: time.Now(), PromptTok: 1000, CachedTok: 200})
	if s := m.cacheStatusSuffix(); s != "命中 91% · 意外 2 次" {
		t.Fatalf("有意外时应带次数，得到 %q", s)
	}
	if line := m.statusLine(); !strings.Contains(line, "命中 91% · 意外 2 次") {
		t.Fatalf("状态栏应包含新的缓存段：%s", line)
	}
}

// /usage（挂在 /context 里）：明细要有意外/预期/总请求数。
func TestCmdUsageShowsBreakdown(t *testing.T) {
	m := burstTestModel(t)
	t0 := time.Now().Add(-3 * time.Minute)
	m.promptTok, m.cachedTok = 10000, 9000
	m.cache.record(cacheTurnSample{At: t0.Add(-10 * time.Minute), PromptTok: 10000, CachedTok: 1000})
	m.cache.record(cacheTurnSample{At: t0, PromptTok: 12000, CachedTok: 0, Compacted: true})

	out := m.cmdUsage()
	for _, want := range []string{"缓存用量", "意外失效   1 次", "预期重建   1 次", "总请求数   2 轮"} {
		if !strings.Contains(out, want) {
			t.Fatalf("/usage 应包含 %q：\n%s", want, out)
		}
	}
	if !strings.Contains(m.cmdContext(), "缓存用量") {
		t.Fatalf("/context 里应带上缓存段：\n%s", m.cmdContext())
	}
}

// 压缩事件之后的 done 才算预期重建；正常 done 不设这个标记。
func TestCompactEventMarksNextTurnExpected(t *testing.T) {
	m := burstTestModel(t)
	m.onEvent(cliMsg{event: "agent.compact", data: map[string]any{
		"id": m.agentID, "phase": "", "text": "已压缩 12 条消息",
	}})
	if !m.cacheCompactPending {
		t.Fatal("压缩完成后应标记下一次 done 为预期重建")
	}
	_, _ = m.Update(cliMsg{event: "agent.loop", data: map[string]any{
		"id": m.agentID, "kind": "done", "promptTokens": 9000, "cachedReadTokens": 0,
	}})
	if m.cache.expectedCount != 1 || m.cache.missCount != 0 {
		t.Fatalf("压缩后的那一轮应记预期重建：expected=%d miss=%d", m.cache.expectedCount, m.cache.missCount)
	}
	if m.cacheCompactPending {
		t.Fatal("标记用掉之后应清掉")
	}
}
