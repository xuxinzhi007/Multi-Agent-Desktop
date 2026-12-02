package main

// cli_cache_stats.go 把「缓存命中率」从一个累计平均数，拆成能分辨
// 「预期失效」与「意外失效」的逐轮样本。
//
// 为什么需要拆：promptTok/cachedTok 是累计值，只能给出一个百分比。
// 91% 到底是「一直稳稳命中」还是「偶发几次前缀全废、其余都命中」，
// 累计值分不出来——而后者才是要排查的问题。压缩（compact）会让前缀
// 必然重建，那几次没命中属于预期，不该算在意外里。
//
// 这一层是叠加的：promptTok/cachedTok 的语义不变（子代理那行还在用），
// 新统计只额外记每轮样本。

import (
	"fmt"
	"strings"
	"time"
)

// cacheSampleCap 是环形缓冲的容量：保留最近 50 轮，不无限增长。
const cacheSampleCap = 50

// cacheTurnSample 是一轮模型调用的缓存读数。
type cacheTurnSample struct {
	At             time.Time
	PromptTok      int  // 本轮 prompt_tokens（上游真实用量）
	CachedTok      int  // 本轮命中前缀缓存的 token
	MissTok        int  // 本轮没命中的 token（PromptTok - CachedTok）
	Compacted      bool // 本轮因上下文压缩重建了前缀 → 预期失效
	ToolsetChanged bool // 本轮工具集与上一轮不同（前缀天然会变）
}

// cacheStats 是逐轮缓存样本的环形缓冲，加上派生出来的计数。
type cacheStats struct {
	samples [cacheSampleCap]cacheTurnSample
	n       int // 累计写入轮数（既定位环形下标，也是总请求数）

	missCount     int           // 意外失效次数
	expectedCount int           // 预期重建次数（压缩）
	lastMissAt    time.Time     // 最近一次意外失效
	lastMissTok   int           // 最近一次意外失效重算了多少 token
	lastMissGap   time.Duration // 最近一次意外失效距上一次意外失效多久（首次为 0）
	prevMissAt    time.Time     // 上一次意外失效（算间隔用）
	lastExpAt     time.Time     // 最近一次预期重建
	lastExpTok    int           // 最近一次预期重建时没命中的 token 量
}

// cacheUnexpectedMissRatio 是「算意外失效」的门槛：一轮里没命中的部分
// 占到 prompt 的一半以上，才认为前缀基本被重写了。
//
// 为什么不用「只要有未命中就记」：每轮新增的用户消息、工具结果本来就不在
// 缓存里，命中率天然到不了 100%。按字面记的话每轮都是意外，状态栏永远写着
// 「意外 200 次」，等于没信息。真正的意外是「整段前缀对不上了」。
const cacheUnexpectedMissRatio = 50

// classifyCacheTurn 决定这一轮算预期失效还是意外失效。
//
// compacted 为真时前缀是被我们自己清掉的，命中不了是必然的，记 expected；
// 否则只有「大段前缀没命中」才算意外（缓存过期、提示词漂移等），
// 本轮新增内容带来的那点未命中属于正常开销。
func classifyCacheTurn(promptTok, cachedTok int, compacted bool) (expected bool, missTok int) {
	if promptTok < 0 {
		promptTok = 0
	}
	if cachedTok < 0 {
		cachedTok = 0
	}
	if cachedTok > promptTok {
		cachedTok = promptTok
	}
	return compacted, promptTok - cachedTok
}

// isUnexpectedMiss 判断这一轮未命中是否够格算意外。
func isUnexpectedMiss(promptTok, missTok int) bool {
	if missTok <= 0 || promptTok <= 0 {
		return false
	}
	return missTok*100 >= promptTok*cacheUnexpectedMissRatio
}

// record 收一轮样本：写进环形缓冲，并更新预期/意外计数。
func (c *cacheStats) record(s cacheTurnSample) {
	expected, miss := classifyCacheTurn(s.PromptTok, s.CachedTok, s.Compacted)
	s.MissTok = miss
	if s.At.IsZero() {
		s.At = time.Now()
	}
	c.samples[c.n%cacheSampleCap] = s
	c.n++
	switch {
	case expected:
		c.expectedCount++
		c.lastExpAt = s.At
		c.lastExpTok = miss
	case isUnexpectedMiss(s.PromptTok, miss):
		c.missCount++
		if !c.prevMissAt.IsZero() {
			c.lastMissGap = s.At.Sub(c.prevMissAt)
		} else {
			c.lastMissGap = 0
		}
		c.lastMissAt = s.At
		c.lastMissTok = miss
		c.prevMissAt = s.At
	}
}

// recent 按时间顺序返回目前缓存着的样本（最旧在前）。
func (c *cacheStats) recent() []cacheTurnSample {
	n := c.n
	if n > cacheSampleCap {
		n = cacheSampleCap
	}
	out := make([]cacheTurnSample, 0, n)
	start := c.n - n
	for i := start; i < c.n; i++ {
		out = append(out, c.samples[i%cacheSampleCap])
	}
	return out
}

// totalRequests 是本次会话记录到的轮次数。
func (c *cacheStats) totalRequests() int { return c.n }

// hitRate 是样本区间内的命中占比（0~100）。没有样本时返回 -1。
func (c *cacheStats) hitRate() int {
	sum, hit := 0, 0
	for _, s := range c.recent() {
		sum += s.PromptTok
		hit += s.CachedTok
	}
	if sum <= 0 {
		return -1
	}
	return hit * 100 / sum
}

// formatCacheAgo 把「多久以前」写成人话，粒度到秒/分/小时。
func formatCacheAgo(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%d 秒前", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%d 分钟前", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%d 小时前", int(d.Hours()))
	default:
		return fmt.Sprintf("%d 天前", int(d.Hours()/24))
	}
}

// formatCacheGap 把两轮失效之间的间隔写成人话。
func formatCacheGap(d time.Duration) string {
	if d <= 0 {
		return "首次"
	}
	if d < time.Minute {
		return fmt.Sprintf("%d 秒", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%d 分钟", int(d.Minutes()))
	}
	return fmt.Sprintf("%d 小时", int(d.Hours()))
}

// toolsetSignature 是本轮可见工具集的指纹：技能、MCP、插件工具的规模。
// 任何一项变了，系统提示里那一段就变了，前缀缓存必然对不上。
func (m *cliModel) toolsetSignature() string {
	st := m.ctxStats
	return fmt.Sprintf("%d/%d/%d", st.SkillCount, st.MCPToolCount, st.PluginToolCnt)
}

// recordCacheTurn 记一轮的缓存读数（在 agent.loop 的 done 事件上调用）。
func (m *cliModel) recordCacheTurn(promptTok, cachedTok int, at time.Time) {
	sig := m.toolsetSignature()
	changed := m.lastToolsetSig != "" && m.lastToolsetSig != sig
	m.lastToolsetSig = sig
	m.cache.record(cacheTurnSample{
		At:             at,
		PromptTok:      promptTok,
		CachedTok:      cachedTok,
		Compacted:      m.cacheCompactPending,
		ToolsetChanged: changed,
	})
	m.cacheCompactPending = false
}

// cacheStatusSuffix 是状态栏那一小段：命中 91% · 意外 2 次。
// 意外为 0 时只留命中率，别在状态栏上加噪音。
func (m *cliModel) cacheStatusSuffix() string {
	if m.promptTok <= 0 {
		return ""
	}
	pct := m.cachedTok * 100 / m.promptTok
	if pct > 100 {
		pct = 100
	}
	if m.cache.missCount > 0 {
		return fmt.Sprintf("命中 %d%% · 意外 %d 次", pct, m.cache.missCount)
	}
	return fmt.Sprintf("命中 %d%%", pct)
}

// cmdUsage 是 /usage 的缓存明细段：把「为什么是 91%」讲清楚。
func (m *cliModel) cmdUsage() string {
	var b strings.Builder
	b.WriteString("缓存用量\n")
	if m.promptTok <= 0 && m.cache.totalRequests() == 0 {
		b.WriteString("  还没有数据：等这一轮跑完（上游返回真实用量后才记样本）。\n")
		return strings.TrimRight(b.String(), "\n")
	}

	pct := 0
	if m.promptTok > 0 {
		pct = m.cachedTok * 100 / m.promptTok
		if pct > 100 {
			pct = 100
		}
	}
	fmt.Fprintf(&b, "  命中占比   %d%%（累计输入 %s tok，命中 %s tok）\n",
		pct, formatCompactTokens(m.promptTok), formatCompactTokens(m.cachedTok))
	fmt.Fprintf(&b, "  总请求数   %d 轮", m.cache.totalRequests())
	if recent := m.cache.recent(); len(recent) > 0 {
		fmt.Fprintf(&b, "（下面统计基于最近 %d 轮）", len(recent))
		if r := m.cache.hitRate(); r >= 0 {
			fmt.Fprintf(&b, " · 最近 %d 轮命中 %d%%", len(recent), r)
		}
	}
	b.WriteString("\n")

	now := time.Now()
	if m.cache.missCount == 0 {
		b.WriteString("  意外失效   0 次（前缀一直稳，没有白重算的 token）\n")
	} else {
		line := fmt.Sprintf("  意外失效   %d 次 · 最近一次 %s，重算 %s tok",
			m.cache.missCount, formatCacheAgo(now.Sub(m.cache.lastMissAt)), formatCompactTokens(m.cache.lastMissTok))
		if !m.cache.lastMissAt.IsZero() && m.cache.lastMissGap > 0 {
			line += fmt.Sprintf("（距上一次意外失效 %s）", formatCacheGap(m.cache.lastMissGap))
		}
		b.WriteString(line + "\n")
	}

	if m.cache.expectedCount == 0 {
		b.WriteString("  预期重建   0 次（这期间没有压缩过上下文）\n")
	} else {
		fmt.Fprintf(&b, "  预期重建   %d 次 · 最近一次 %s（压缩后前缀必然重建，不算意外，涉及 %s tok）\n",
			m.cache.expectedCount, formatCacheAgo(now.Sub(m.cache.lastExpAt)), formatCompactTokens(m.cache.lastExpTok))
	}

	// 工具集变化不是失效本身，但它会让前缀对不上，说明白免得被当成意外。
	changed := 0
	for _, s := range m.cache.recent() {
		if s.ToolsetChanged {
			changed++
		}
	}
	if changed > 0 {
		fmt.Fprintf(&b, "  工具集变化 最近 %d 轮里有 %d 轮工具集变了（新装插件、MCP 起停都会重建前缀）\n",
			len(m.cache.recent()), changed)
	}
	return strings.TrimRight(b.String(), "\n")
}
