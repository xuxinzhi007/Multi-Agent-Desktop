package loop

import (
	"log"
	"strings"

	"multi-agent-desktop/internal/llm"
	"multi-agent-desktop/internal/tool"
)

// 折叠参数与 gp 的实测值一致，不在这里重新调：
//   - 最近 5 个「工具轮」原文保留（一轮 = 模型发起的一次工具调用批次）
//   - 只有超过 400 字节或 8 行的输出才折，小输出折了反而丢信息
const (
	// MaskWindowTurns 是保留原文的工具轮数（命令输出等用完即弃的）。
	MaskWindowTurns = 5
	// ReferenceWindowTurns 是参照类输出（read_file / restore_observation）保留原文的轮数。
	// 文件内容是整个编辑阶段都要反复参照的，和 bash 输出同速率折叠
	// 会逼模型在编辑中途 restore/重读——这是"总是去读文件"的直接机制。
	ReferenceWindowTurns = 10
	// MaskMinBytes / MaskMinLines 是折叠的最小门槛。
	MaskMinBytes = 400
	MaskMinLines = 8
	// MaskWaterlineTokenStep 是折叠边界每次推进的最小 token 增幅。
	// 折叠边界每轮都跟着「最近 5 轮」滑动的话，较早的工具输出历史每轮都在变，
	// 服务端前缀缓存就会失效。只有折叠区的 token 再涨这么多才推进一次边界，
	// 其余轮次沿用上次边界，历史字节稳定。20k 是缓存收益与上下文膨胀的折中。
	MaskWaterlineTokenStep = 20_000
)

// maskObservations 把较早的工具输出折叠成带 call_id 的占位符。
//
// 三条硬约束：
//  1. 只在组装请求时调用，结果**不回写** State.Messages —— 落盘的永远是原文，
//     折叠是"这一次请求怎么发"，不是"历史变成了什么"。
//  2. 只动 role=tool 的消息，user / assistant（含约束和决策）一字不动。
//  3. 折叠前先把原文留存到磁盘；否则 restore_observation 就是空头支票。
//
// observDir 为空时原样返回：没有留存能力就不允许折叠（宁可多花 token）。
//
// 本函数按「最近 windowTurns 轮」原地取边界，供测试与无需跨轮水位的路径使用；
// 真正的 loop 走 foldLive（见 loop.go），带上 State 上的跨轮水位。
func maskObservations(msgs []llm.Message, windowTurns int, observDir string) []llm.Message {
	if windowTurns <= 0 || observDir == "" || len(msgs) == 0 {
		return msgs
	}
	_, turnIndex := toolTurnIndex(msgs)
	if len(turnIndex) <= windowTurns {
		return msgs
	}
	// 保留最近 windowTurns 轮：cutoff 之前（含该轮之前）的消息可以折。
	cutoff := turnIndex[len(turnIndex)-windowTurns]
	refCutoff := 0
	if len(turnIndex) > ReferenceWindowTurns {
		refCutoff = turnIndex[len(turnIndex)-ReferenceWindowTurns]
	}
	return foldToolOutputs(msgs, cutoff, refCutoff, observDir)
}

// isReferenceTool 的报告类输出是整个任务都要参照的，折叠窗口更长。
func isReferenceTool(name string) bool {
	return name == "read_file" || name == "restore_observation"
}

// toolTurnIndex 找出所有工具轮（assistant 消息里带 ToolCalls 的那些），
// 返回 callID → 工具名映射，以及这些轮次在 msgs 里的下标。
func toolTurnIndex(msgs []llm.Message) (map[string]string, []int) {
	callName := make(map[string]string)
	turnIndex := make([]int, 0, len(msgs))
	for i, m := range msgs {
		if m.Role != "assistant" || len(m.ToolCalls) == 0 {
			continue
		}
		turnIndex = append(turnIndex, i)
		for _, tc := range m.ToolCalls {
			if tc.ID != "" {
				callName[tc.ID] = tc.Name
			}
		}
	}
	return callName, turnIndex
}

// foldToolOutputs 折叠 msgs 中下标 < cutoff 的可折 tool 消息，返回新切片（不改原切片）。
// 参照类输出（read_file / restore_observation）用更长的 refCutoff，其余用 cutoff。
func foldToolOutputs(msgs []llm.Message, cutoff, refCutoff int, observDir string) []llm.Message {
	callName, _ := toolTurnIndex(msgs)
	out := make([]llm.Message, len(msgs))
	copy(out, msgs)

	for i := 0; i < cutoff && i < len(out); i++ {
		m := out[i]
		if m.Role != "tool" || m.ToolID == "" {
			continue
		}
		eff := cutoff
		if isReferenceTool(callName[m.ToolID]) {
			eff = refCutoff
		}
		if i >= eff {
			continue
		}
		// 已经折过的不再处理（重复调用是纯浪费）。
		if strings.HasPrefix(m.Content, "[已折叠工具输出:") {
			continue
		}
		if !shouldMask(m.Content) {
			continue
		}
		if _, err := tool.SaveObservation(observDir, m.ToolID, []byte(m.Content)); err != nil {
			// 留存失败就不折：宁可这轮多花 token，也不能让模型以为能还原却打不开。
			log.Printf("loop: 折叠前留存原文失败 call=%s: %v", m.ToolID, err)
			continue
		}
		out[i].Content = tool.ObservationPlaceholder(callName[m.ToolID], m.ToolID, countLines(m.Content), len(m.Content))
	}
	return out
}

// foldableTokens 统计 msgs 中「绝对下标 < boundary、且真会被折叠」的 tool 原文 token 量。
// base 是 msgs 相对 State.Messages 的起点下标（即 SummaryCovered）。
func foldableTokens(msgs []llm.Message, base, boundary int) int {
	callName, _ := toolTurnIndex(msgs)
	total := 0
	for i, m := range msgs {
		if base+i >= boundary {
			break
		}
		if m.Role != "tool" || m.ToolID == "" {
			continue
		}
		if isReferenceTool(callName[m.ToolID]) {
			continue // 参照类不在 ephemeral 边界折，不计入水位
		}
		if strings.HasPrefix(m.Content, "[已折叠工具输出:") || !shouldMask(m.Content) {
			continue
		}
		total += llm.EstTokens(m.Content)
	}
	return total
}

// shouldMask 判断一段工具输出是否值得折叠。
func shouldMask(content string) bool {
	return len(content) > MaskMinBytes || countLines(content) > MaskMinLines
}

func countLines(s string) int {
	if s == "" {
		return 0
	}
	return strings.Count(s, "\n") + 1
}
