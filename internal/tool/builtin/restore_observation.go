package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"multi-agent-desktop/internal/tool"
)

// RestoreObservation 取回被折叠或截断的工具输出原文。
//
// 它存在的理由：上下文里只留一个占位符，模型需要细节时能按 call_id 拿回原文，
// 而不必重新执行一次 bash（重跑可能更慢，也可能已经不复现）。
type RestoreObservation struct {
	// ObservDir 是会话数据目录，原文在 <dir>/observations/<call_id>.txt。
	ObservDir string
}

func (*RestoreObservation) Name() string { return "restore_observation" }

func (*RestoreObservation) Present() tool.PresentKind { return tool.PresentSpan }

func (*RestoreObservation) Description() string {
	return "Read back text that was folded out of the conversation or saved because a log was longer than the display budget. " +
		"Pass the call_id from the placeholder or the log footer. This does not continue a new read_file or grep. " +
		"When the footer says 完整：否, pass cursor (same as offset) back to this tool."
}

func (*RestoreObservation) Writes() bool { return false }

func (*RestoreObservation) ConcurrencySafe() bool { return true }

func (*RestoreObservation) Schema() json.RawMessage {
	return json.RawMessage(`{
        "type": "object",
        "properties": {
            "call_id": {"type": "string", "description": "占位符里给出的 call_id"},
            "offset": {"type": "integer", "minimum": 0, "description": "从第几行开始（0 起）。与 cursor 相同。"},
            "cursor": {"type": "integer", "minimum": 0, "description": "与 offset 相同：这一页没出现的第一行。"},
            "limit": {"type": "integer", "minimum": 1, "maximum": 4000, "description": "最多返回多少行。不填则一直读到原文结尾或展示预算。"}
        },
        "required": ["call_id"],
        "additionalProperties": false
    }`)
}

func (r *RestoreObservation) Execute(ctx context.Context, raw json.RawMessage) tool.Result {
	var in struct {
		CallID string `json:"call_id"`
		Offset int    `json:"offset"`
		Cursor *int   `json:"cursor"`
		Limit  int    `json:"limit"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return tool.Fail("cannot parse arguments: %v", err)
	}
	if strings.TrimSpace(in.CallID) == "" {
		return tool.Fail("call_id 不能为空；占位符里的那串就是它")
	}

	data, err := tool.ReadObservation(r.ObservDir, in.CallID)
	if err != nil {
		return tool.Fail("%v", err)
	}

	lines := strings.Split(string(data), "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}

	start := in.Offset
	if in.Cursor != nil {
		start = *in.Cursor
	}
	if start < 0 {
		start = 0
	}
	if start > len(lines) {
		start = len(lines)
	}
	maxEnd := len(lines)
	if in.Limit > 0 {
		limit := in.Limit
		if limit > 4000 {
			limit = 4000
		}
		if start+limit < maxEnd {
			maxEnd = start + limit
		}
	}
	const reserve = 220
	budget := tool.ContentPageBytes - reserve
	if budget < 64 {
		budget = 64
	}
	var body strings.Builder
	end := start
	for end < maxEnd {
		line := fmt.Sprintf("%6d\t%s\n", end+1, lines[end])
		if body.Len() > 0 && body.Len()+len(line) > budget {
			break
		}
		body.WriteString(line)
		end++
	}
	var sb strings.Builder
	last := end
	if last < start {
		last = start
	}
	fmt.Fprintf(&sb, "(原文共 %d 行 / %s，下面第 %d–%d 行)\n", len(lines), tool.HumanBytes(len(data)), start+1, last)
	sb.WriteString(body.String())
	res := tool.OK(sb.String())
	res.Coverage = tool.Coverage{
		Active:   true,
		Span:     true,
		Scope:    "call_id=" + in.CallID,
		Covered:  fmt.Sprintf("第 %d–%d 行，原文共 %d 行", start+1, last, len(lines)),
		Complete: end >= maxEnd,
		Cursor:   strconv.Itoa(end),
		Skip:     start,
	}
	return res
}

// 编译期确认实现的是 Tool 接口（ConcurrencySafe 是可选扩展，由 Registry 类型断言）。
var _ tool.Tool = (*RestoreObservation)(nil)
