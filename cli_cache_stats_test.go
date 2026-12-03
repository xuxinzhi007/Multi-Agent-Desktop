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
//
// 旧规则的断言是「第一轮 8000/1000 与第三轮 3000/0 都算意外，共 2 次」，
// 依据是「未命中占本轮 prompt ≥ 50%」。这个口径换掉了，原因有两条：
//  1. 第一轮没有上一轮可做参照，任何命中率都谈不上「意外」，旧规则却直接判了；
//  2. 第三轮 prompt 从 8000 掉到 3000（压缩/裁剪），前缀本来就不成立，
//     旧规则靠「未命中 100%」误判成意外。
// 新规则只认「上一轮整个 prompt 是本轮前缀，本轮却没命中其中大部分」。
func TestCacheStatsUnexpectedMissCountAndGap(t *testing.T) {
	var c cacheStats
	t0 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	// 第一轮：没有参照物，永远不记意外。
	c.record(cacheTurnSample{At: t0, PromptTok: 8000, CachedTok: 1000})
	// 正常增长：命中 7900 ≥ 上轮 8000 的 70%，不算意外。
	c.record(cacheTurnSample{At: t0.Add(time.Minute), PromptTok: 8000, CachedTok: 7900})
	// 第一次真失效：上轮 8000 只命中 100。
	c.record(cacheTurnSample{At: t0.Add(2 * time.Minute), PromptTok: 8200, CachedTok: 100})
	// 恢复正常。
	c.record(cacheTurnSample{At: t0.Add(3 * time.Minute), PromptTok: 8300, CachedTok: 8100})
	// 第二次真失效。
	c.record(cacheTurnSample{At: t0.Add(5 * time.Minute), PromptTok: 9000, CachedTok: 200})

	if c.missCount != 2 {
		t.Fatalf("应有 2 次意外失效（首轮无参照、正常增长、压缩轮都不计），得到 %d", c.missCount)
	}
	// 白重算量按 prevPromptTok - CachedTok 算：上轮 8300，本轮命中 200。
	// 旧规则这里会记 PromptTok - CachedTok = 8800，把本轮新增的 700 也算成白重算，虚高。
	if c.lastMissTok != 8100 {
		t.Fatalf("最近一次意外失效白重算量应为 8100，得到 %d", c.lastMissTok)
	}
	if c.lastMissGap != 3*time.Minute {
		t.Fatalf("距上次意外失效应为 3 分钟，得到 %v", c.lastMissGap)
	}
	if !c.lastMissAt.Equal(t0.Add(5 * time.Minute)) {
		t.Fatalf("最近一次意外失效时间不对：%v", c.lastMissAt)
	}
}

// 正常增长轮不算意外：本轮只比上轮多了一点新内容，上轮前缀基本全命中。
//
// 原来这个用例叫 TestCacheStatsSmallMissIsNotUnexpected，断言「本轮未命中
// 2000/8000 = 25% < 50%，不算意外」。那个语义在新规则下已经不成立了——
// 单轮没有参照量时无从判断，所以改名并改成两轮对比。真正要守住的是：
// prompt 稳定增长、命中紧跟其后时不能刷意外。
func TestCacheStatsNormalGrowthIsNotUnexpected(t *testing.T) {
	var c cacheStats
	now := time.Now()
	c.record(cacheTurnSample{At: now, PromptTok: 8000, CachedTok: 7800})
	// 上轮 8000 是前缀，本轮命中 7900 ≥ 8000*70%，只是新增 300 token 在缓存外。
	c.record(cacheTurnSample{At: now.Add(time.Second), PromptTok: 8200, CachedTok: 7900})
	if c.missCount != 0 {
		t.Fatalf("正常增长不该计意外，得到 %d 次", c.missCount)
	}
	if c.recent()[1].MissTok != 300 {
		t.Fatalf("样本仍要记下未命中的绝对值 300，得到 %d", c.recent()[1].MissTok)
	}
}

// 长上下文里前缀被打掉的真实场景：上轮 300k，本轮 310k，命中只有 20k。
//
// 旧规则算「未命中 290k / prompt 310k = 93%」也能报，所以这个用例旧规则碰巧
// 通过；但它守的是新规则的核心语义（参照量是 prevPromptTok），必须留着。
func TestCacheStatsLostPrefixWithLargeContext(t *testing.T) {
	var c cacheStats
	now := time.Now()
	c.record(cacheTurnSample{At: now, PromptTok: 300000, CachedTok: 290000})
	c.record(cacheTurnSample{At: now.Add(time.Second), PromptTok: 310000, CachedTok: 20000})
	if c.missCount != 1 {
		t.Fatalf("命中 20000 < 上轮 300000 的 70%%，应判为意外，得到 %d 次", c.missCount)
	}
	if c.lastMissTok != 280000 {
		t.Fatalf("白重算量应为 300000-20000=280000，得到 %d", c.lastMissTok)
	}
}

// 旧规则真正漏报的场景：上轮 300k，本轮 310k，命中 200k（本该命中 300k）。
//
// 旧规则算「未命中 110k / prompt 310k = 35% < 50%」→ 报不出来，可前缀其实
// 已经被打掉、几十万 token 白重算了。新规则用 prevPromptTok 做参照：
// 200k < 300k*70% = 210k → 立刻判为意外。这个用例就是换算法的理由本身。
func TestCacheStatsPartialPrefixLossIsCaught(t *testing.T) {
	var c cacheStats
	now := time.Now()
	c.record(cacheTurnSample{At: now, PromptTok: 300000, CachedTok: 290000})
	c.record(cacheTurnSample{At: now.Add(time.Second), PromptTok: 310000, CachedTok: 200000})
	if c.missCount != 1 {
		t.Fatalf("命中 200000 < 210000，前缀已断，应判为意外；旧 50%% 规则会漏报，得到 %d 次", c.missCount)
	}
	if c.lastMissTok != 100000 {
		t.Fatalf("白重算量应为 300000-200000=100000，得到 %d", c.lastMissTok)
	}
}

// 前缀完好、只是正常长了一截：上轮 300k，本轮 310k，命中 305k → 不是意外。
func TestCacheStatsHealthyGrowthWithLargeContext(t *testing.T) {
	var c cacheStats
	now := time.Now()
	c.record(cacheTurnSample{At: now, PromptTok: 300000, CachedTok: 290000})
	c.record(cacheTurnSample{At: now.Add(time.Second), PromptTok: 310000, CachedTok: 305000})
	if c.missCount != 0 {
		t.Fatalf("命中 305000 ≥ 210000，不该判意外，得到 %d 次", c.missCount)
	}
	if c.expectedCount != 0 {
		t.Fatalf("也不是预期重建，得到 %d 次", c.expectedCount)
	}
}

// 压缩轮：prompt 变小，前缀不成立，记预期重建而不是意外。
// 即使不显式带 Compacted 标记（prompt 变小这一条也足以否掉），也不该报意外。
func TestCacheStatsCompactedShrinkIsNotUnexpected(t *testing.T) {
	var c cacheStats
	now := time.Now()
	c.record(cacheTurnSample{At: now, PromptTok: 300000, CachedTok: 290000})
	c.record(cacheTurnSample{At: now.Add(time.Second), PromptTok: 200000, CachedTok: 0, Compacted: true})
	if c.missCount != 0 {
		t.Fatalf("压缩轮不该计意外，得到 %d 次", c.missCount)
	}
	if c.expectedCount != 1 {
		t.Fatalf("压缩轮应记 1 次预期重建，得到 %d", c.expectedCount)
	}
	// prompt 变小本身就否掉前缀：去掉 Compacted 标记也不该报意外。
	var c2 cacheStats
	c2.record(cacheTurnSample{At: now, PromptTok: 300000, CachedTok: 290000})
	c2.record(cacheTurnSample{At: now.Add(time.Second), PromptTok: 200000, CachedTok: 0})
	if c2.missCount != 0 {
		t.Fatalf("prompt 变小（裁剪）不该计意外，得到 %d 次", c2.missCount)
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
	// 旧规则下这两轮各算一次意外（未命中 800/1000 = 80% ≥ 50%），共 2 次。
	// 新规则第一轮没有参照量不记，所以为了拿到「意外 2 次」得先垫一轮正常
	// 命中做参照，再让后两轮各断一次前缀。
	m.cache.record(cacheTurnSample{At: time.Now(), PromptTok: 1000, CachedTok: 950})
	m.cache.record(cacheTurnSample{At: time.Now(), PromptTok: 1000, CachedTok: 200})
	m.cache.record(cacheTurnSample{At: time.Now(), PromptTok: 1000, CachedTok: 200})
	if s := m.cacheStatusSuffix(); s != "命中 91% · 意外 2 次" {
		t.Fatalf("有意外时应带次数，得到 %q", s)
	}
	if line := m.statusLine(); !strings.Contains(line, "命中 91% · 意外 2 次") {
		t.Fatalf("状态栏应包含新的缓存段：%s", line)
	}
}

// /usage（挂在 /context 里）：明细要有意外/预期/总请求数/命中分布。
//
// 旧用例只记两轮（10000/1000 + 压缩轮），靠「未命中 90% ≥ 50%」拿到 1 次意外。
// 新规则里第一轮没有参照量不记意外，所以先垫一轮正常命中做参照，再让下一轮
// 断掉前缀，最后加压缩轮——总轮数因此从 2 变 3，断言数值随之更新。
func TestCmdUsageShowsBreakdown(t *testing.T) {
	m := burstTestModel(t)
	t0 := time.Now().Add(-3 * time.Minute)
	m.promptTok, m.cachedTok = 10000, 9000
	m.cache.record(cacheTurnSample{At: t0.Add(-10 * time.Minute), PromptTok: 10000, CachedTok: 9500})
	// 上轮 10000 只命中 1000 < 7000 → 前缀被打掉，意外失效 1 次。
	m.cache.record(cacheTurnSample{At: t0.Add(-5 * time.Minute), PromptTok: 11000, CachedTok: 1000})
	m.cache.record(cacheTurnSample{At: t0, PromptTok: 12000, CachedTok: 0, Compacted: true})

	out := m.cmdUsage()
	for _, want := range []string{"缓存用量", "意外失效   1 次", "预期重建   1 次", "总请求数   3 轮", "命中分布"} {
		if !strings.Contains(out, want) {
			t.Fatalf("/usage 应包含 %q：\n%s", want, out)
		}
	}
	if !strings.Contains(m.cmdContext(), "缓存用量") {
		t.Fatalf("/context 里应带上缓存段：\n%s", m.cmdContext())
	}
}

// 命中率直方图：档位固定，每轮按 CachedTok/PromptTok 落进一档。
func TestCacheHitHistogramBuckets(t *testing.T) {
	var c cacheStats
	now := time.Now()
	// 5% → 0-10%；30% → 10-50%；70% → 50-90%；95% → 90-99%；100% → 99%+
	for i, s := range []struct{ prompt, cached int }{
		{1000, 50}, {1000, 300}, {1000, 700}, {1000, 950}, {1000, 1000},
	} {
		c.record(cacheTurnSample{At: now.Add(time.Duration(i) * time.Second), PromptTok: s.prompt, CachedTok: s.cached})
	}
	hist := c.hitHistogram()
	if len(hist) != len(cacheHitBuckets) {
		t.Fatalf("直方图档位数应为 %d，得到 %d", len(cacheHitBuckets), len(hist))
	}
	for i, got := range hist {
		if got != 1 {
			t.Fatalf("第 %d 档（%s）应计 1 轮，得到 %d 轮：%v", i, cacheHitBuckets[i].label, got, hist)
		}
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
