package agent

import (
	"context"
	"math"
	"testing"

	"multi-agent-desktop/internal/llm"
	"multi-agent-desktop/internal/tool"
)

func almostEq(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

// 样本不足 3 对时系数必须保持 1.0，不能拿一两个样本瞎猜。
func TestContextCalibrationFactorStaysOneWhenSamplesAreFew(t *testing.T) {
	m := newTestManager(t)
	if f, n, _ := m.ContextCalibration("a1"); f != 1.0 || n != 0 {
		t.Fatalf("没有样本：factor=%v samples=%d", f, n)
	}

	m.RecordContextUsage("a1", 1000, 1500) // 比率 1.5，但只有 1 对
	if f, n, _ := m.ContextCalibration("a1"); f != 1.0 || n != 1 {
		t.Fatalf("1 对样本：factor=%v samples=%d，应为 1.0/1", f, n)
	}

	m.RecordContextUsage("a1", 1000, 1500) // 2 对，仍不足 3
	if f, n, _ := m.ContextCalibration("a1"); f != 1.0 || n != 2 {
		t.Fatalf("2 对样本：factor=%v samples=%d，应为 1.0/2", f, n)
	}

	// 非法样本（上游没给 usage、或估算为 0）一律忽略，不污染样本数。
	m.RecordContextUsage("a1", 1000, 0)
	m.RecordContextUsage("a1", 0, 1200)
	if _, n, _ := m.ContextCalibration("a1"); n != 2 {
		t.Fatalf("非法样本被记进去了：samples=%d", n)
	}
}

// 稳定偏差时系数收敛到那个比率。
func TestContextCalibrationConvergesOnStableBias(t *testing.T) {
	m := newTestManager(t)
	for i := 0; i < 6; i++ {
		m.RecordContextUsage("a1", 1000, 1120) // 稳定偏低估 12%
	}
	f, n, avg := m.ContextCalibration("a1")
	if !almostEq(f, 1.12) {
		t.Fatalf("factor=%v，want 1.12", f)
	}
	if n != ctxCalibWindow {
		t.Fatalf("参与计算的样本 %d，want %d（最近 %d 对）", n, ctxCalibWindow, ctxCalibWindow)
	}
	if avg != 1120 {
		t.Fatalf("上游实测均值 %d，want 1120", avg)
	}

	// 每个会话各自独立校准，别串台。
	if f, n, _ := m.ContextCalibration("other"); f != 1.0 || n != 0 {
		t.Fatalf("另一个会话被带偏：factor=%v samples=%d", f, n)
	}
}

// 单个异常值不能把中位数带偏（平均值会被带偏）。
func TestContextCalibrationMedianIgnoresSingleOutlier(t *testing.T) {
	m := newTestManager(t)
	m.RecordContextUsage("a1", 1000, 1100)
	m.RecordContextUsage("a1", 1000, 1110)
	m.RecordContextUsage("a1", 1000, 1120)
	m.RecordContextUsage("a1", 1000, 9000) // 极端值：上游这次只报了缓存后的净输入之类
	m.RecordContextUsage("a1", 1000, 1130)

	f, _, _ := m.ContextCalibration("a1")
	if !almostEq(f, 1.12) {
		t.Fatalf("factor=%v，want 1.12（中位数应忽略 9.0 这个离群点）", f)
	}

	// 反向离群点同样不吃。
	m2 := newTestManager(t)
	m2.RecordContextUsage("b1", 1000, 1100)
	m2.RecordContextUsage("b1", 1000, 1120)
	m2.RecordContextUsage("b1", 1000, 300)
	// 三对比率 1.10 / 1.12 / 0.30，中位数落在 1.10。
	if f, _, _ := m2.ContextCalibration("b1"); !almostEq(f, 1.10) {
		t.Fatalf("factor=%v，want 1.10（中位数应忽略 0.30 这个离群点）", f)
	}
}

// 环形缓冲只保留最近 20 对，老样本不会永远压住新偏差。
func TestContextCalibrationRingBufferKeepsRecentSamples(t *testing.T) {
	m := newTestManager(t)
	for i := 0; i < ctxCalibCapacity*2; i++ {
		m.RecordContextUsage("a1", 1000, 500) // 早期全是 0.5
	}
	for i := 0; i < 3; i++ {
		m.RecordContextUsage("a1", 1000, 2000) // 最近三对是 2.0
	}
	if f, _, _ := m.ContextCalibration("a1"); !almostEq(f, 2.0) {
		t.Fatalf("factor=%v，want 2.0（只算最近 %d 对）", f, ctxCalibWindow)
	}
}

// EstimateContextUsage 必须把原始估算和校准后的展示值分开给出，
// 并且校准只影响展示，不改变 llm.EstMessages 那套口径。
func TestEstimateContextUsageAppliesCalibration(t *testing.T) {
	m := newTestManager(t)
	a := m.Create("a1", "主对话", "")
	if err := m.SetAgentLLM(a.ID, llm.Config{Provider: "openai", BaseURL: "http://x", APIKey: "k", Model: "qwen3-max"}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	a.mu.Lock()
	a.Messages = longTalk(20)
	a.mu.Unlock()

	raw := m.EstimateContextUsage(a.ID, dir)
	if raw.RawEstimatedTok != raw.EstimatedTok || raw.CalibrationFactor != 1.0 || raw.CalibrationSamples != 0 {
		t.Fatalf("没有样本时不该校准：raw=%d est=%d factor=%v samples=%d",
			raw.RawEstimatedTok, raw.EstimatedTok, raw.CalibrationFactor, raw.CalibrationSamples)
	}
	if raw.RawEstimatedTok <= 0 {
		t.Fatalf("原始估算应该是正数，got %d", raw.RawEstimatedTok)
	}

	// 拿「上游实测 = 估算 * 1.12」造三对样本。
	for i := 0; i < 3; i++ {
		m.RecordContextUsage(a.ID, raw.RawEstimatedTok, raw.RawEstimatedTok*112/100)
	}

	cal := m.EstimateContextUsage(a.ID, dir)
	if cal.RawEstimatedTok != raw.RawEstimatedTok {
		t.Fatalf("原始估算被改了：%d -> %d", raw.RawEstimatedTok, cal.RawEstimatedTok)
	}
	if math.Abs(cal.CalibrationFactor-1.12) > 0.01 {
		t.Fatalf("factor=%v，want ≈1.12", cal.CalibrationFactor)
	}
	if cal.CalibrationSamples != 3 {
		t.Fatalf("samples=%d，want 3", cal.CalibrationSamples)
	}
	if cal.UpstreamPromptTok != raw.RawEstimatedTok*112/100 {
		t.Fatalf("上游实测均值 %d，want %d", cal.UpstreamPromptTok, raw.RawEstimatedTok*112/100)
	}
	want := int(math.Round(float64(raw.RawEstimatedTok) * cal.CalibrationFactor))
	if cal.EstimatedTok != want || cal.EstimatedTok <= raw.RawEstimatedTok {
		t.Fatalf("校准后 %d，want %d（原始 %d）", cal.EstimatedTok, want, raw.RawEstimatedTok)
	}
	if cal.Percent <= raw.Percent {
		t.Fatalf("百分比没跟上：校准前 %d%%，校准后 %d%%", raw.Percent, cal.Percent)
	}
}

// usageModel 是只回 usage 的假模型，用来验收拉到的上游数字有没有被记录。
type usageModel struct {
	promptTokens int
	unknown      bool
	calls        int
}

func (u *usageModel) Turn(context.Context, []llm.Message, []tool.Spec) (llm.Turn, error) {
	u.calls++
	return llm.Turn{Text: "ok", Usage: llm.Usage{PromptTokens: u.promptTokens, Unknown: u.unknown, Source: "openai.usage"}}, nil
}

// 包装层只在第一次拿到实测值时报一对样本，后续迭代不再重复。
func TestCtxCalibModelRecordsFirstUpstreamUsageOnly(t *testing.T) {
	m := newTestManager(t)
	a := m.Create("a1", "主对话", "")
	if err := m.SetAgentLLM(a.ID, llm.Config{Provider: "openai", BaseURL: "http://x", APIKey: "k", Model: "qwen3-max"}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	a.mu.Lock()
	a.Messages = longTalk(20)
	a.mu.Unlock()

	inner := &usageModel{promptTokens: 5000}
	wrapped := newCtxCalibModel(m, a.ID, dir, inner)
	if _, ok := wrapped.(interface {
		TurnStream(context.Context, []llm.Message, []tool.Spec, func(llm.Delta)) (llm.Turn, error)
	}); ok {
		t.Fatal("内层不是流式模型，包装后也不该看起来像流式模型")
	}
	for i := 0; i < 3; i++ {
		if _, err := wrapped.Turn(context.Background(), nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	if inner.calls != 3 {
		t.Fatalf("调用次数 %d，want 3", inner.calls)
	}
	// 三次调用共享同一个包装体（=同一轮运行），只应记一对。
	if _, n, _ := m.ContextCalibration(a.ID); n != 1 {
		t.Fatalf("samples=%d，want 1（一轮只取第一次实测值）", n)
	}

	// 上游没给 usage 的回合不记录。
	silent := newCtxCalibModel(m, "a2", dir, &usageModel{promptTokens: 0, unknown: true})
	if _, err := silent.Turn(context.Background(), nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, n, _ := m.ContextCalibration("a2"); n != 0 {
		t.Fatalf("没给 usage 也记了样本：%d", n)
	}
}
