package agent

import (
	"encoding/json"

	"multi-agent-desktop/internal/llm"
	"multi-agent-desktop/internal/wire"
)

// payloadMap 把事件负载统一成 map[string]any，供测试收集器使用。
//
// 为什么需要：发送端现在传的是 wire 结构体（强类型），而测试收集器
// 历史上写的是 data.(map[string]any)。不统一的话断言会失败，收集器
// 静默拿到 nil，测试看着通过实际什么都没验——这比失败更糟。
//
// 生产代码不许用这个函数：那种「统一成 map」的做法正是这次重构要
// 消灭的东西。它只解决测试侧断言兼容。
func payloadMap(data any) map[string]any {
	if m, ok := data.(map[string]any); ok {
		return m
	}
	if data == nil {
		return nil
	}
	buf, err := json.Marshal(data)
	if err != nil {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(buf, &m); err != nil {
		return nil
	}
	return m
}

// payloadMessage 从事件负载里取 message 字段。
//
// 负载是 map 时 message 可能是 llm.Message（进程内）或 map（JSON 往返后）；
// 负载是 wire.MessageEvent 时直接就有强类型字段。三种情况都覆盖。
func payloadMessage(data any) (llm.Message, bool) {
	if v, ok := data.(wire.MessageEvent); ok {
		return v.Message, true
	}
	m := payloadMap(data)
	if m == nil {
		return llm.Message{}, false
	}
	switch raw := m["message"].(type) {
	case llm.Message:
		return raw, true
	case map[string]any:
		var msg llm.Message
		buf, err := json.Marshal(raw)
		if err != nil {
			return llm.Message{}, false
		}
		if err := json.Unmarshal(buf, &msg); err != nil {
			return llm.Message{}, false
		}
		return msg, true
	}
	return llm.Message{}, false
}
