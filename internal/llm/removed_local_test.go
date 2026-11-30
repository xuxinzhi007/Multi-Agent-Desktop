package llm

import (
	"context"
	"strings"
	"testing"
)

func TestRemovedLocalProviderDoesNotFallIntoMock(t *testing.T) {
	for _, provider := range []string{"llamacpp", "ollama"} {
		t.Run(provider, func(t *testing.T) {
			client := New(Config{Provider: provider, Model: "old"})
			if client.Name() != provider {
				t.Fatalf("Name=%q", client.Name())
			}
			if _, err := client.Stream(context.Background(), []Message{{Role: "user", Content: "hi"}}); err == nil || !strings.Contains(err.Error(), "已移除") {
				t.Fatalf("旧 Stream 路径应明确报错，实际 %v", err)
			}
			if _, err := NewChatModel(Config{Provider: provider, Model: "old"}).Turn(context.Background(), []Message{{Role: "user", Content: "hi"}}, nil); err == nil || !strings.Contains(err.Error(), "已移除") {
				t.Fatalf("旧 ChatModel 路径应明确报错，实际 %v", err)
			}
		})
	}
}
