package agent

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"multi-agent-desktop/internal/tool"
)

type listNotesTool struct {
	m       *Manager
	agentID string
}

func (*listNotesTool) Name() string { return "list_notes" }

func (*listNotesTool) Description() string {
	return "查本会话已挂上的笔记。默认只列出当前会话挂上的标题、来源（手动/自动）和正文摘要；带 query 时在已挂笔记里按标题、正文、标签做子串匹配。只有显式设置 all=true 才搜索全库。不要把知识库当成被压缩掉的对话或以前的结论。"
}

func (*listNotesTool) Writes() bool { return false }

func (*listNotesTool) Schema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"query": {"type": "string", "description": "可选。关键词，多个词用空格分隔，全部命中才算匹配。不填则列出当前范围内的笔记。"},
			"all": {"type": "boolean", "description": "可选。默认 false，只看本会话已挂上的笔记。true 时才搜索全库。无 query 时仍受 limit 限制，不会倾倒整库。"},
			"limit": {"type": "integer", "description": "可选。最多返回几条，默认 20，上限 50。"}
		},
		"additionalProperties": false
	}`)
}

// noteExcerpt 把正文压成一行，够判断这条笔记讲什么就行。
func noteExcerpt(body string, n int) string {
	s := strings.Join(strings.Fields(body), " ")
	rs := []rune(s)
	if len(rs) <= n {
		return s
	}
	return string(rs[:n]) + "…"
}

// matchNote 判断一条笔记是否命中全部关键词。标题、正文、标签任一包含即算该词命中。
func matchNote(note map[string]any, terms []string) bool {
	if len(terms) == 0 {
		return true
	}
	var b strings.Builder
	for _, key := range []string{"title", "body", "id"} {
		if s, ok := note[key].(string); ok {
			b.WriteString(s)
			b.WriteByte('\n')
		}
	}
	if tags, ok := note["tags"].([]string); ok {
		b.WriteString(strings.Join(tags, "\n"))
	}
	hay := strings.ToLower(b.String())
	for _, term := range terms {
		if !strings.Contains(hay, term) {
			return false
		}
	}
	return true
}

func attachedNoteSet(m *Manager, agentID string) map[string]bool {
	out := map[string]bool{}
	if m == nil || agentID == "" {
		return out
	}
	for _, id := range m.GetKnowledge(agentID) {
		if id != "" {
			out[id] = true
		}
	}
	return out
}

func noteSourceLabel(v any) string {
	s, _ := v.(string)
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "auto":
		return "自动"
	case "manual":
		return "手动"
	case "imported":
		return "导入"
	case "":
		return "未标注"
	default:
		return s
	}
}

func (t *listNotesTool) Execute(_ context.Context, raw json.RawMessage) tool.Result {
	var in struct {
		Query string `json:"query"`
		All   bool   `json:"all"`
		Limit int    `json:"limit"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			return tool.Fail("cannot parse arguments: %v", err)
		}
	}
	kb := t.m.NoteBook()
	if kb == nil {
		return tool.Fail("知识库没有接到当前进程，不要改 knowledge.jsonl")
	}
	notes := kb.ListNotes()
	scope := "本会话已挂上的笔记"
	if !in.All {
		attached := attachedNoteSet(t.m, t.agentID)
		var filtered []map[string]any
		for _, n := range notes {
			id, _ := n["id"].(string)
			if id != "" && attached[id] {
				filtered = append(filtered, n)
			}
		}
		notes = filtered
		if len(notes) == 0 {
			if in.Query != "" {
				return tool.OK("已挂笔记里没有匹配「" + in.Query + "」的条目。当前会话没有更多已挂笔记。若要搜索全库，设置 all=true。")
			}
			return tool.OK("当前会话没有挂上笔记。只有用户明确挂上的笔记才会进入提示或出现在这里。若要搜索全库，设置 all=true。")
		}
	} else {
		scope = "全库"
		if len(notes) == 0 {
			return tool.OK("知识库是空的")
		}
	}

	var terms []string
	for _, part := range strings.Fields(strings.ToLower(in.Query)) {
		terms = append(terms, part)
	}
	limit := in.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 50 {
		limit = 50
	}

	total := 0
	var lines []string
	for _, n := range notes {
		if !matchNote(n, terms) {
			continue
		}
		total++
		if len(lines) >= limit {
			continue
		}
		title, _ := n["title"].(string)
		if title == "" {
			title, _ = n["id"].(string)
		}
		line := "- " + title + "（" + noteSourceLabel(n["source"]) + "）"
		if body, ok := n["body"].(string); ok {
			if excerpt := noteExcerpt(body, 160); excerpt != "" {
				line += "：" + excerpt
			}
		}
		if tags, ok := n["tags"].([]string); ok && len(tags) > 0 {
			line += " [" + strings.Join(tags, ",") + "]"
		}
		lines = append(lines, line)
	}

	if total == 0 {
		if in.Query != "" {
			if in.All {
				return tool.OK("全库没有匹配「" + in.Query + "」的笔记。知识库里共 " + strconv.Itoa(len(notes)) + " 条。")
			}
			return tool.OK("已挂笔记里没有匹配「" + in.Query + "」的条目。当前范围内共 " + strconv.Itoa(len(notes)) + " 条。若要搜索全库，设置 all=true。")
		}
		return tool.OK("知识库是空的")
	}
	head := scope + "（" + strconv.Itoa(total) + " 条命中"
	if total > len(lines) {
		head += "，只显示前 " + strconv.Itoa(len(lines)) + " 条"
	}
	head += "）"
	return tool.OK(head + "\n" + strings.Join(lines, "\n"))
}

type saveNoteTool struct {
	m       *Manager
	agentID string
}

func (*saveNoteTool) Name() string { return "save_note" }

func (*saveNoteTool) Description() string {
	return "把一条笔记写入知识库。不会自动挂到当前会话，也不会发布到领域频道；之后的轮次默认不会带上它，除非用户在界面里把它挂上。参数 title、body，可选 tags（逗号分隔）。不要直接改 knowledge.jsonl。"
}

func (*saveNoteTool) Writes() bool { return true }

func (*saveNoteTool) Schema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"title": {"type": "string"},
			"body": {"type": "string"},
			"tags": {"type": "string"}
		},
		"required": ["title", "body"],
		"additionalProperties": false
	}`)
}

func (t *saveNoteTool) Execute(_ context.Context, raw json.RawMessage) tool.Result {
	var in struct {
		Title string `json:"title"`
		Body  string `json:"body"`
		Tags  string `json:"tags"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return tool.Fail("cannot parse arguments: %v", err)
	}
	in.Title = strings.TrimSpace(in.Title)
	in.Body = strings.TrimSpace(in.Body)
	if in.Title == "" || in.Body == "" {
		return tool.Fail("title and body are required")
	}
	kb := t.m.NoteBook()
	if kb == nil {
		return tool.Fail("知识库没有接到当前进程，不要改 knowledge.jsonl")
	}
	var tags []string
	for _, part := range strings.Split(in.Tags, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			tags = append(tags, part)
		}
	}
	saved, err := kb.SaveNote(in.Title, in.Body, tags)
	if err != nil {
		return tool.Fail("写入知识库失败：%v", err)
	}
	t.m.Emit("knowledge.changed", saved)
	return tool.OK("已写入知识库：「" + in.Title + "」（未挂到本会话，不会自动进入下一轮提示）")
}
