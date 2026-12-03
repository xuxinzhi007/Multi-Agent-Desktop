package builtin

import (
	"context"
	"encoding/json"
	"fmt"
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

func (*RestoreObservation) PageLimit() int { return tool.ContentPageBytes }

func (*RestoreObservation) Description() string {
	return "Restore a contiguous page of an earlier tool call that was folded or truncated. " +
		"Pass the call_id from the placeholder. Each page fits in 48KB. " +
		"When more remains, the footer gives the next offset into the saved text; that offset is the first line not in this page."
}

func (*RestoreObservation) Writes() bool { return false }

func (*RestoreObservation) ConcurrencySafe() bool { return true }

func (*RestoreObservation) Schema() json.RawMessage {
	return json.RawMessage(`{
        "type": "object",
        "properties": {
            "call_id": {"type": "string", "description": "占位符里给出的 call_id"},
            "offset": {"type": "integer", "minimum": 0, "description": "从第几行开始（0 起）"},
            "limit": {"type": "integer", "minimum": 1, "maximum": 4000, "description": "最多返回多少行。默认尽量填满一页（不超过 2000 行，也不超过 48KB）"}
        },
        "required": ["call_id"],
        "additionalProperties": false
    }`)
}

func (r *RestoreObservation) Execute(ctx context.Context, raw json.RawMessage) tool.Result {
	var in struct {
		CallID string `json:"call_id"`
		Offset int    `json:"offset"`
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
	if start < 0 {
		start = 0
	}
	if start > len(lines) {
		start = len(lines)
	}
	limit := in.Limit
	if limit <= 0 {
		limit = 2000 // 默认与 read_file 的行数上限对齐，同时仍受一页字节预算约束。
	}
	if limit > 4000 {
		limit = 4000
	}
	maxEnd := start + limit
	if maxEnd > len(lines) {
		maxEnd = len(lines)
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
	if end < len(lines) {
		fmt.Fprintf(&sb, "... (%d 行未显示；用 offset=%d 继续)\n", len(lines)-end, end)
		res.Content = sb.String()
		res.Status = tool.StatusTruncated
		res.Meta.Truncated = true
	}
	return res
}

// 编译期确认实现的是 Tool 接口（ConcurrencySafe 是可选扩展，由 Registry 类型断言）。
var _ tool.Tool = (*RestoreObservation)(nil)
