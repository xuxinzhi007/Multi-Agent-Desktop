package agent

import (
	"fmt"
	"strings"
	"testing"

	"multi-agent-desktop/internal/llm"
)

func mkMessages(n int) []llm.Message {
	out := make([]llm.Message, n)
	for i := range out {
		out[i] = llm.Message{Role: "user", Content: fmt.Sprintf("第 %d 条", i)}
	}
	return out
}

// 落盘要按 CtxCovered 裁掉已被摘要覆盖的消息。
// 这是单会话 2.8MB / 1899 条的直接来源：每轮整份序列化重写，且随对话线性增长。
func TestPersistCopyTrimsCoveredMessages(t *testing.T) {
	a := &Agent{
		ID:         "a1",
		Messages:   mkMessages(1000),
		CtxSummary: "更早的摘要",
		CtxCovered: 800,
	}

	cp := a.persistCopy()

	// 201 = 摘要头 + 覆盖点之后的 200 条原文。
	if got := len(cp.Messages); got != 201 {
		t.Fatalf("落盘应当是摘要头 + 200 条原文，实际 %d", got)
	}
	if !isCompactSummary(cp.Messages[0]) {
		t.Fatal("摘要必须留成首条消息，否则重启后上下文就断了")
	}
	if !strings.Contains(cp.Messages[0].Content, "更早的摘要") {
		t.Fatalf("摘要正文要完整保留：%q", cp.Messages[0].Content)
	}
	if cp.CtxCovered != 0 {
		t.Fatalf("裁剪后 Covered 应当归零（消息已对齐），实际 %d", cp.CtxCovered)
	}
	if !strings.Contains(cp.Messages[1].Content, "第 800 条") {
		t.Fatalf("摘要之后应当是覆盖点之后的原文，实际 %q", cp.Messages[1].Content)
	}
}

// 内存里的完整历史不能被改：/undo、/diff、会话回看都要用。
func TestPersistCopyLeavesLiveMessagesIntact(t *testing.T) {
	a := &Agent{
		ID:         "a1",
		Messages:   mkMessages(1000),
		CtxCovered: 800,
	}

	_ = a.persistCopy()

	if got := len(a.Messages); got != 1000 {
		t.Fatalf("内存历史必须保持完整，实际 %d", got)
	}
	if a.CtxCovered != 800 {
		t.Fatalf("内存里的 CtxCovered 不该被改，实际 %d", a.CtxCovered)
	}
}

// 保留段太短时不裁：裁剪会让会话回看一片空白。
func TestPersistCopyKeepsShortTail(t *testing.T) {
	a := &Agent{
		ID:         "a1",
		Messages:   mkMessages(150),
		CtxCovered: 100, // 只剩 50 条，少于 persistedKeepMessages
	}

	cp := a.persistCopy()
	if got := len(cp.Messages); got != 150 {
		t.Fatalf("尾巴太短时不该裁，实际 %d 条", got)
	}
}

// 没有摘要时一律不裁。
func TestPersistCopyDoesNotTrimWithoutCoverage(t *testing.T) {
	a := &Agent{ID: "a1", Messages: mkMessages(1000)}
	cp := a.persistCopy()
	if got := len(cp.Messages); got != 1000 {
		t.Fatalf("没有覆盖点时不该裁，实际 %d", got)
	}
}

// 覆盖点越界时不能 panic，也不能裁出空历史。
func TestPersistCopyHandlesOutOfRangeCovered(t *testing.T) {
	for _, covered := range []int{-1, 0, 1000, 5000} {
		a := &Agent{ID: "a1", Messages: mkMessages(1000), CtxCovered: covered}
		cp := a.persistCopy()
		if len(cp.Messages) == 0 {
			t.Fatalf("covered=%d 时裁出了空历史", covered)
		}
	}
}

// 裁剪后的历史仍能拼出完整上下文（摘要 + 尾巴），不能丢信息。
func TestTrimmedHistoryStillFormsContext(t *testing.T) {
	a := &Agent{
		ID:         "a1",
		Messages:   mkMessages(1000),
		CtxSummary: "之前聊了 800 条",
		CtxCovered: 800,
	}
	cp := a.persistCopy()

	// 裁剪后摘要变成首条消息，tail 从它之后开始。
	// 这样重启加载时「摘要 + 尾巴」仍然完整，推理侧看到的与裁剪前一致。
	if !isCompactSummary(cp.Messages[0]) {
		t.Fatalf("首条应当是压缩摘要，实际 %+v", cp.Messages[0])
	}
	if !strings.Contains(cp.Messages[0].Content, "之前聊了 800 条") {
		t.Fatalf("摘要正文丢了：%q", cp.Messages[0].Content)
	}
	if len(cp.Messages)-1 != 200 {
		t.Fatalf("摘要之后应当是 200 条原文，实际 %d", len(cp.Messages)-1)
	}
}

// Persona 与 HistoryRev 都要随落盘往返：Persona 丢了模型人格清空，
// HistoryRev 丢了翻页代际防护重启后失效。
func TestPersistRoundTripKeepsPersonaAndHistoryRev(t *testing.T) {
	a := &Agent{
		ID:         "a1",
		Name:       "甲",
		Role:       "简介",
		Persona:    "你是质量审判官",
		HistoryRev: 7,
	}
	saved := a.persistCopy()
	if saved.Persona != "你是质量审判官" || saved.HistoryRev != 7 {
		t.Fatalf("persistCopy 丢字段: persona=%q rev=%d", saved.Persona, saved.HistoryRev)
	}
	back := hydratePersisted(saved)
	if back.Persona != "你是质量审判官" || back.HistoryRev != 7 {
		t.Fatalf("hydratePersisted 丢字段: persona=%q rev=%d", back.Persona, back.HistoryRev)
	}
	if back.Role != "简介" {
		t.Fatalf("role 也该保留: %q", back.Role)
	}
}
