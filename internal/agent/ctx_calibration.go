package agent

import (
	"context"
	"sort"
	"sync"

	"multi-agent-desktop/internal/llm"
	"multi-agent-desktop/internal/loop"
	"multi-agent-desktop/internal/tool"
)

// 上下文占用率的校准：EstimateContextUsage 算出来的 token 是本地估的
// （llm.EstTokens 数汉字，对英文/代码密集的会话会偏），而上游响应里
// 的 prompt_tokens 是白纸黑字的真实输入量。这里把两者配成样本对，
// 用滚动中位数比率去修正展示用的百分比。
//
// 铁律不破：校准只修正「展示出来的估算值」，绝不回写 llm.Usage、
// 不改任何上报给上游或落盘的真实用量。样本里存的真实值都来自上游，
// 估算值只留在本地。

const (
	// ctxCalibCapacity 是每个 agentID 保留的样本对数上限（环形缓冲）。
	ctxCalibCapacity = 20
	// ctxCalibWindow 是算滚动系数时取最近几对。
	ctxCalibWindow = 5
	// ctxCalibMinSamples 是启用校准所需的最少样本对数。不足就保持 1.0，不瞎猜。
	ctxCalibMinSamples = 3
	// 系数夹持范围：样本里出现离谱值（比如上游报了缓存命中后的净输入）
	// 时，别把状态栏推到一个荒谬的数字上。
	ctxCalibFactorMin = 0.25
	ctxCalibFactorMax = 4.0
)

// ctxCalibSample 是一对「本地估算 token / 上游实测 prompt_tokens」。
type ctxCalibSample struct {
	Estimated int
	Actual    int
}

// ctxCalibrator 按 agentID 保存样本对，并发安全。
// 期望零值可用；byID 在第一次写入时初始化。
type ctxCalibrator struct {
	mu   sync.Mutex
	byID map[string][]ctxCalibSample
}

// record 追加一对样本；估算值或实测值不是正数就没有意义，直接丢弃。
func (c *ctxCalibrator) record(agentID string, estimated, actual int) {
	if c == nil || agentID == "" || estimated <= 0 || actual <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.byID == nil {
		c.byID = make(map[string][]ctxCalibSample)
	}
	kept := c.byID[agentID]
	// 先按容量截断再追加，避免切片无限增长。
	if len(kept) >= ctxCalibCapacity {
		kept = append([]ctxCalibSample(nil), kept[len(kept)-ctxCalibCapacity+1:]...)
	}
	kept = append(kept, ctxCalibSample{Estimated: estimated, Actual: actual})
	c.byID[agentID] = kept
}

// window 返回最近 ctxCalibWindow 对样本的副本。
func (c *ctxCalibrator) window(agentID string) []ctxCalibSample {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	kept := c.byID[agentID]
	if len(kept) > ctxCalibWindow {
		kept = kept[len(kept)-ctxCalibWindow:]
	}
	return append([]ctxCalibSample(nil), kept...)
}

// factor 返回 (校准系数, 参与计算的样本对数, 窗口内上游实测均值)。
//
// 口径：取最近 ctxCalibWindow 对样本的 actual/estimated 比率，取中位数。
// 用中位数而不是平均值，是因为单次调用可能因为缓存命中、上限截断、
// 或者这一轮历史被临时裁剪而严重偏离，平均值会被一两个极端值带偏，
// 中位数对这种离群点不敏感。样本少于 ctxCalibMinSamples 时返回 1.0。
func (c *ctxCalibrator) factor(agentID string) (float64, int, int) {
	win := c.window(agentID)
	n := len(win)
	if n == 0 {
		return 1.0, 0, 0
	}
	sum := 0
	ratios := make([]float64, 0, n)
	for _, s := range win {
		sum += s.Actual
		ratios = append(ratios, float64(s.Actual)/float64(s.Estimated))
	}
	avgActual := sum / n
	if n < ctxCalibMinSamples {
		return 1.0, n, avgActual
	}
	f := medianFloat(ratios)
	if f < ctxCalibFactorMin {
		f = ctxCalibFactorMin
	}
	if f > ctxCalibFactorMax {
		f = ctxCalibFactorMax
	}
	return f, n, avgActual
}

// medianFloat 返回中位数；偶数个时取中间两个的平均。
func medianFloat(vs []float64) float64 {
	if len(vs) == 0 {
		return 1
	}
	cp := append([]float64(nil), vs...)
	sort.Float64s(cp)
	n := len(cp)
	if n%2 == 1 {
		return cp[n/2]
	}
	return (cp[n/2-1] + cp[n/2]) / 2
}

// calibrator 取（必要时懒初始化）本 Manager 的校准器。
func (m *Manager) calibrator() *ctxCalibrator {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ctxCalib == nil {
		m.ctxCalib = &ctxCalibrator{}
	}
	return m.ctxCalib
}

// RecordContextUsage 记录一对「估算值 / 上游实测 prompt_tokens」样本。
//
// 上层在拿到上游 usage 后调用：estimated 用 EstimateContextUsage 返回的
// RawEstimatedTok（未经校准的原始估算），promptTokens 用 llm.Usage.PromptTokens
// （上游白纸黑字给的输入 token）。任何一侧不是正数（上游没给 usage、
// 会话还没内容）都会被忽略，绝不拿估算值去补真实值。
func (m *Manager) RecordContextUsage(agentID string, estimated, promptTokens int) {
	m.calibrator().record(agentID, estimated, promptTokens)
}

// ObserveContextUsage 是一次上游调用结束后的便捷入口：拿本地当前的原始估算
// 和这轮上游返回的 prompt_tokens 配成一对样本。promptTokens <= 0（上游没给
// usage）时什么也不做。
//
// 要记录的是「刚发出去那一轮」的估算值，所以最准的调用时机是一次运行的第一
// 个模型调用回来时（此时 EstimateContextUsage 反映的就是刚发的内容）。
func (m *Manager) ObserveContextUsage(agentID, workDir string, promptTokens int) {
	if m == nil || promptTokens <= 0 {
		return
	}
	stats := m.EstimateContextUsage(agentID, workDir)
	m.RecordContextUsage(agentID, stats.RawEstimatedTok, promptTokens)
}

// ContextCalibration 返回该会话当前的校准系数、参与计算的样本对数、
// 以及窗口内上游实测均值。样本不足时系数恒为 1.0，
// 调用方可据 samples 判断要不要展示校准相关文案。
func (m *Manager) ContextCalibration(agentID string) (factor float64, samples, avgPromptTokens int) {
	return m.calibrator().factor(agentID)
}

// ctxCalibModel 包一层循环用的模型，只做一件事：每轮运行的第一个模型调用
// 拿到上游 usage 之后，把「这次发出去的估算量」和「上游实测 prompt_tokens」
// 配成一对，喂给校准器。
//
// 只取一轮运行里的第一次调用：后续迭代的 prompt_tokens 里含着本轮新产生的
// 工具输出，而 EstimateContextUsage 算的是「还没跑这一轮」的内容，拿后几次
// 的实测值去比会把系数越推越偏。
//
// 它不改 llm.Turn / Usage 的任何字段，纯粹旁路观察。
type ctxCalibModel struct {
	inner   loop.Model
	m       *Manager
	agentID string
	workDir string
	once    sync.Once
}

// newCtxCalibModel 包住内层模型。只有内层本来就是流式模型时才把 TurnStream
// 也接出去：否则包装后会让循环误以为拿到了流式能力（循环用类型断言判断），
// 把一条非流式路径改道进流式分支。
func newCtxCalibModel(m *Manager, agentID, workDir string, inner loop.Model) loop.Model {
	if m == nil || inner == nil {
		return inner
	}
	base := &ctxCalibModel{inner: inner, m: m, agentID: agentID, workDir: workDir}
	if _, ok := inner.(loop.StreamModel); ok {
		// 指针嵌入：sync.Once 不能跟着结构体值被复制（vet copylocks）。
		return &ctxCalibStreamModel{ctxCalibModel: base}
	}
	return base
}

// observe 只在本轮第一次成功拿到实测 prompt_tokens 时记录一对样本。
func (c *ctxCalibModel) observe(turn llm.Turn) {
	if c == nil || turn.Usage.Unknown || turn.Usage.PromptTokens <= 0 {
		return
	}
	c.once.Do(func() {
		c.m.ObserveContextUsage(c.agentID, c.workDir, turn.Usage.PromptTokens)
	})
}

func (c *ctxCalibModel) Turn(ctx context.Context, msgs []llm.Message, tools []tool.Spec) (llm.Turn, error) {
	turn, err := c.inner.Turn(ctx, msgs, tools)
	if err == nil {
		c.observe(turn)
	}
	return turn, err
}

// ctxCalibStreamModel 给流式内层模型补上 TurnStream 转发。
// 单独一个类型是为了让非流式内层包装后仍然不是 loop.StreamModel。
type ctxCalibStreamModel struct {
	*ctxCalibModel
}

func (c *ctxCalibStreamModel) TurnStream(ctx context.Context, msgs []llm.Message, tools []tool.Spec, onDelta func(llm.Delta)) (llm.Turn, error) {
	sm := c.inner.(loop.StreamModel)
	turn, err := sm.TurnStream(ctx, msgs, tools, onDelta)
	if err == nil {
		c.observe(turn)
	}
	return turn, err
}
