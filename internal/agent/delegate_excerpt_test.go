package agent

import (
	"strings"
	"testing"

	"multi-agent-desktop/internal/llm"
)

func TestToolExcerptsTravelWithTheChildResult(t *testing.T) {
	got := withToolExcerpts([]llm.Message{
		{Role: "tool", Content: "    38\tfunc AgentTools(book AccountBook) []tool.Tool {"},
		{Role: "assistant", Content: "已注册"},
	}, "飞书工具都在 AgentTools 里。")
	if !strings.Contains(got, "工具原文") || !strings.Contains(got, "func AgentTools(book AccountBook)") {
		t.Fatalf("回传应带上读到的原文：%s", got)
	}
	if !strings.Contains(got, "飞书工具都在 AgentTools 里") {
		t.Fatalf("结论还在：%s", got)
	}
	if got := withToolExcerpts(nil, "只有结论"); got != "只有结论" {
		t.Fatalf("没有工具输出时不该加空段：%s", got)
	}
}
