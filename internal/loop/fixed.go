package loop

import (
	"context"
	"strings"
	"time"

	"multi-agent-desktop/internal/llm"
	"multi-agent-desktop/internal/tool"
)

// FixedModel 把上一句用户话原样交回。测试用来代替已移除的内置示例模型。
type FixedModel struct{}

func (FixedModel) Turn(ctx context.Context, msgs []llm.Message, _ []tool.Spec) (llm.Turn, error) {
	timer := time.NewTimer(150 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return llm.Turn{}, ctx.Err()
	case <-timer.C:
	}
	last := ""
	for _, msg := range msgs {
		if msg.Role == "user" && strings.TrimSpace(msg.Content) != "" {
			last = msg.Content
		}
	}
	if last == "" {
		last = "ok"
	}
	return llm.Turn{Text: "收到：" + last}, nil
}
