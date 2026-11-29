package memory

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"multi-agent-desktop/internal/tool"
)

// searchTool 是模型可调用的会话日志检索入口。默认只查当前会话的事件记录。
type searchTool struct {
	store     *Store
	sessionID string
}

// NewSearchTool 构造 memory_search 工具。sessionID 是当前会话，作为默认检索范围；
// store 为 nil 时调用会返回失败文案。
func NewSearchTool(s *Store, sessionID string) tool.Tool {
	return &searchTool{store: s, sessionID: strings.TrimSpace(sessionID)}
}

func (*searchTool) Name() string { return "memory_search" }

func (*searchTool) Description() string {
	return "检索会话日志：自动记下的说过的话、做过的事，不是长期记忆、以前的结论或知识库。默认只查当前会话；带 query 按关键词搜，不带 query 只返回本会话最近几条，不会倾倒全部会话。要查某个其它会话请传入 agentId；要查全部会话请设置 all=true 并提供 query。命中会标注会话与时间，只是当时的记录，不要用它还原被压缩掉的对话。"
}

func (*searchTool) Writes() bool { return false }

func (*searchTool) Schema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"query": {"type": "string", "description": "关键词，支持中文。留空时只返回当前范围内的最近记录；范围是全部会话时必须提供 query，不会倾倒全部日志。"},
			"agentId": {"type": "string", "description": "可选。只检索该会话的日志。不填则默认当前会话。"},
			"all": {"type": "boolean", "description": "可选。默认 false。true 时在全部会话日志中搜索，必须同时提供 query。"},
			"limit": {"type": "integer", "description": "可选。最多返回几条，默认 8，上限 30。", "minimum": 1, "maximum": 30}
		},
		"additionalProperties": false
	}`)
}

func (t *searchTool) Execute(ctx context.Context, raw json.RawMessage) tool.Result {
	var in struct {
		Query   string `json:"query"`
		AgentID string `json:"agentId"`
		All     bool   `json:"all"`
		Limit   int    `json:"limit"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			return tool.Fail("cannot parse arguments: %v", err)
		}
	}
	if t.store == nil {
		return tool.Fail("会话日志库没有接到当前进程")
	}

	query := strings.TrimSpace(in.Query)
	limit := in.Limit
	if limit <= 0 {
		limit = 8
	}
	if limit > 30 {
		limit = 30
	}

	scopeID, scopeLabel, ok, msg := resolveLogScope(t.sessionID, strings.TrimSpace(in.AgentID), in.All, query)
	if !ok {
		return tool.OK(msg)
	}

	events, err := t.store.SearchEvents(ctx, query, scopeID, limit)
	if err != nil {
		return tool.Fail("检索会话日志失败：%v", err)
	}
	if len(events) == 0 {
		return tool.OK(emptyLogMessage(query, scopeLabel, in.All && strings.TrimSpace(in.AgentID) == ""))
	}
	return tool.OK(formatLogHits(events, scopeLabel, query))
}

// resolveLogScope 决定检索范围。默认当前会话；显式 agentId 查指定会话；
// all=true 且未指定 agentId 时查全部，但空 query 不得倾倒全库。
func resolveLogScope(currentID, agentID string, all bool, query string) (scopeID, label string, ok bool, msg string) {
	if agentID != "" {
		if agentID == currentID {
			return agentID, "当前会话 " + agentID, true, ""
		}
		return agentID, "指定会话 " + agentID, true, ""
	}
	if all {
		if query == "" {
			return "", "", false, "搜索全部会话日志需要提供 query，空查询不会列出全部记录。"
		}
		return "", "全部会话", true, ""
	}
	if currentID != "" {
		return currentID, "当前会话 " + currentID, true, ""
	}
	return "", "", false, "没有当前会话范围，未搜索全部日志。请提供 agentId，或设置 all=true 并带上 query。"
}

func emptyLogMessage(query, scopeLabel string, searchedAll bool) string {
	if query == "" {
		return "当前范围内还没有日志记录。范围=" + scopeLabel + "。"
	}
	msg := "没有匹配「" + query + "」的日志记录。范围=" + scopeLabel + "。命中只是当时的记录，不是结论。"
	if !searchedAll {
		msg += "若要查其它会话，设置 all=true 或传入 agentId。"
	}
	return msg
}

func formatLogHits(events []Event, scopeLabel, query string) string {
	var b strings.Builder
	if query == "" {
		fmt.Fprintf(&b, "会话日志（%d 条最近记录，只是当时的记录，不是结论；范围=%s）\n", len(events), scopeLabel)
	} else {
		fmt.Fprintf(&b, "会话日志命中（%d 条，只是当时的记录，不是结论；范围=%s）\n", len(events), scopeLabel)
	}
	for _, e := range events {
		session := strings.TrimSpace(e.AgentID)
		if session == "" {
			session = "未标注会话"
		}
		fmt.Fprintf(&b, "- [%s] %s（会话 %s）：%s\n", formatLogTime(e.CreatedAt), eventTitle(e), session, excerpt(e.Content, 160))
	}
	return strings.TrimRight(b.String(), "\n")
}

var logZone = func() *time.Location {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		return time.Local
	}
	return loc
}()

func formatLogTime(sec int64) string {
	if sec <= 0 {
		return "时间未知"
	}
	return time.Unix(sec, 0).In(logZone).Format("2006-01-02 15:04 MST")
}
