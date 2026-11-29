package llm

import (
	"strings"
	"testing"
)

func TestFenceUntrusted(t *testing.T) {
	if got := FenceUntrusted("channel", "  "); got != "" {
		t.Fatalf("empty body should be omitted, got %q", got)
	}
	got := FenceUntrusted("feishu", "甲：你好")
	for _, want := range []string{
		`<untrusted_context source="feishu" trust="untrusted">`,
		"甲：你好",
		"</untrusted_context>",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("fence=%q missing %q", got, want)
		}
	}
}
