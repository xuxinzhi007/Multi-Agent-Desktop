package llm

import (
	"context"
	"strings"
	"testing"
)

func TestDroppedProviderDoesNotReply(t *testing.T) {
	for _, provider := range []string{"", "mock", "ollama", "no-such"} {
		client := New(Config{Provider: provider, Model: "x"})
		_, err := client.Stream(context.Background(), nil)
		if err == nil {
			t.Fatalf("provider %q returned a stream", provider)
		}
		if provider == "mock" && !strings.Contains(err.Error(), "已移除") {
			t.Fatalf("mock: %v", err)
		}
		if provider == "" && !strings.Contains(err.Error(), "没有模型") {
			t.Fatalf("empty: %v", err)
		}
		if provider == "no-such" && !strings.Contains(err.Error(), "不认识的模型提供商") {
			t.Fatalf("unknown: %v", err)
		}
	}
}
