package loop

// loop_truncation_test.go 验证输出截断优雅恢复（对齐 pi）：
// 工具参数不完整不硬失败整轮，引导拆小重试；连续多次截断才停。

import (
	"context"
	"strings"
	"testing"

	"multi-agent-desktop/internal/llm"
)

func TestTruncatedToolCallRetriesInsteadOfFailing(t *testing.T) {
	m := &scriptedModel{turns: []llm.Turn{
		{Truncated: true, TruncatedTools: []string{"write_file"}},
		{Text: "改小了，完成"},
	}}
	r, _ := newRunner(m, nil)
	out := r.Run(context.Background(), &State{ID: "trunc"})
	if out.Phase != PhaseDone {
		t.Fatalf("截断后应重试并完成，got phase=%s reason=%s", out.Phase, out.StopReason)
	}
	var sawNudge bool
	for _, msg := range out.Messages {
		if strings.Contains(msg.Content, "输出截断") && strings.Contains(msg.Content, "write_file") {
			sawNudge = true
		}
	}
	if !sawNudge {
		t.Fatal("应注入点名被截断工具的拆小重试提示")
	}
}

func TestRepeatedTruncationEventuallyStops(t *testing.T) {
	m := &scriptedModel{turns: []llm.Turn{
		{Truncated: true, TruncatedTools: []string{"apply_patch"}},
	}}
	r, _ := newRunner(m, nil)
	out := r.Run(context.Background(), &State{ID: "trunc2"})
	if out.Phase != PhaseFailed {
		t.Fatalf("连续截断超上限应停下交给人，got phase=%s", out.Phase)
	}
	if !strings.Contains(out.StopReason, "截断") {
		t.Fatalf("停止理由应说明截断：%s", out.StopReason)
	}
}