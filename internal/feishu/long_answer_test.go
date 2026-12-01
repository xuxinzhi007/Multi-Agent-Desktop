package feishu

import (
	"strings"
	"testing"
)

// 长回答不能被砍掉：卡片放得下的部分进卡片，其余拆成续篇。
// 飞书卡片有 4000 字硬上限，但消息条数没有——多消息比「展开全文」按钮可靠。
func TestSplitForCardKeepsEverything(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 300; i++ {
		b.WriteString("这是第几段内容，用来把回答撑长。\n\n")
	}
	text := b.String()

	head, rest := splitForCard(text)
	if len(rest) == 0 {
		t.Fatal("超长回答应当拆出续篇")
	}
	joined := head + strings.Join(rest, "")
	if stripSpace(joined) != stripSpace(text) {
		t.Fatalf("拆分会丢内容：原文 %d 字，拼回 %d 字",
			len([]rune(stripSpace(text))), len([]rune(stripSpace(joined))))
	}
}

// 短回答原样返回，不拆。
func TestSplitForCardShortUnchanged(t *testing.T) {
	text := "一句话就能说完的结论。"
	head, rest := splitForCard(text)
	if head != text || len(rest) != 0 {
		t.Fatalf("短回答不该被拆：head=%q rest=%v", head, rest)
	}
}

// 每段都不超过卡片上限。
func TestSplitForCardRespectsLimit(t *testing.T) {
	text := strings.Repeat("很长的一段内容，没有空行分隔。", 500)
	head, rest := splitForCard(text)
	if n := len([]rune(head)); n > cardMaxRunes {
		t.Fatalf("卡片段超限：%d > %d", n, cardMaxRunes)
	}
	for i, p := range rest {
		if n := len([]rune(p)); n > cardMaxRunes {
			t.Fatalf("续篇 %d 超限：%d > %d", i, n, cardMaxRunes)
		}
	}
}

// 优先在段落边界切，续篇读起来是完整段落。
func TestSplitForCardCutsAtParagraphBoundary(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 200; i++ {
		b.WriteString("段落内容。\n\n")
	}
	head, _ := splitForCard(b.String())
	trimmed := strings.TrimRight(head, "\n")
	if !strings.HasSuffix(trimmed, "。") {
		t.Fatalf("应当在句子或段落边界收尾，实际结尾 %q", tail(trimmed, 20))
	}
}

// 没有任何断点时也要硬切，不能丢内容、不能死循环。
func TestSplitForCardHardCutWhenNoBreak(t *testing.T) {
	text := strings.Repeat("无断点长文本", 1000)
	head, rest := splitForCard(text)
	if head == "" || len(rest) == 0 {
		t.Fatal("没有断点时也要拆出来")
	}
	joined := head + strings.Join(rest, "")
	if joined != text {
		t.Fatal("硬切不能丢内容")
	}
}

func stripSpace(s string) string {
	return strings.ReplaceAll(s, " ", "")
}

func tail(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[len(r)-n:])
}
