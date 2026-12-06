package agent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"multi-agent-desktop/internal/llm"
	"multi-agent-desktop/internal/tool"
	"multi-agent-desktop/internal/wire"
)

type memNotes struct {
	items []map[string]any
}

func (m *memNotes) View(_ string, _ string, ids []string, _ string, _ int) (string, []string) {
	if len(ids) == 0 {
		return "", nil
	}
	want := map[string]bool{}
	for _, id := range ids {
		if id != "" {
			want[id] = true
		}
	}
	var lines []string
	var picked []string
	for _, n := range m.items {
		id, _ := n["id"].(string)
		if !want[id] {
			continue
		}
		title, _ := n["title"].(string)
		if title == "" {
			title = id
		}
		lines = append(lines, "- "+title)
		picked = append(picked, id)
	}
	if len(lines) == 0 {
		return "", nil
	}
	return "本会话已挂上的笔记：\n" + strings.Join(lines, "\n"), picked
}

// noteWire 把测试里的 map 笔记转成发送端用的强类型负载。
//
// items 仍存 map：NoteBook 的 ListNotes/View 本来就返回 map，
// 只有 SaveNote/UpdateNote 的返回值要直接当 knowledge.changed 的负载发出去。
func noteWire(n map[string]any) wire.KnowledgeNoteEvent {
	ev := wire.KnowledgeNoteEvent{}
	ev.ID, _ = n["id"].(string)
	ev.Title, _ = n["title"].(string)
	ev.Body, _ = n["body"].(string)
	ev.Source, _ = n["source"].(string)
	ev.Tags, _ = n["tags"].([]string)
	return ev
}

func (m *memNotes) SaveNote(title, body string, tags []string) (wire.KnowledgeNoteEvent, error) {
	n := map[string]any{"id": "note-1", "title": title, "body": body, "tags": tags, "source": "manual"}
	m.items = append(m.items, n)
	return noteWire(n), nil
}

func (m *memNotes) UpdateNote(edit NoteEdit) (wire.KnowledgeNoteEvent, error) {
	for i, n := range m.items {
		id, _ := n["id"].(string)
		if id != edit.ID {
			continue
		}
		if edit.SetTitle {
			n["title"] = edit.Title
		}
		if edit.SetBody {
			n["body"] = edit.Body
		}
		if edit.SetTags {
			n["tags"] = edit.Tags
		}
		m.items[i] = n
		return noteWire(n), nil
	}
	return wire.KnowledgeNoteEvent{}, errNoNote
}

func (m *memNotes) DeleteNote(id string) error {
	for i, n := range m.items {
		got, _ := n["id"].(string)
		if got != id {
			continue
		}
		m.items = append(m.items[:i], m.items[i+1:]...)
		return nil
	}
	return errNoNote
}

var errNoNote = errors.New("没有这条笔记")

func (m *memNotes) ListNotes() []map[string]any { return m.items }

func TestSaveNoteEmitsAndLists(t *testing.T) {
	var gotEvent string
	var got map[string]any
	m := NewManager(llm.Config{}, func(event string, data any) {
		gotEvent = event
		got = payloadMap(data)
	})
	kb := &memNotes{}
	m.SetKnowledge(kb)

	res := (&saveNoteTool{m: m}).Execute(context.Background(), []byte(`{"title":"一条约定","body":"用 save_note","tags":"约定, 后端"}`))
	if res.Status != tool.StatusOK {
		t.Fatal(res.Content)
	}
	if gotEvent != "knowledge.changed" || got["title"] != "一条约定" {
		t.Fatalf("event=%s data=%v", gotEvent, got)
	}
	listed := (&listNotesTool{m: m}).Execute(context.Background(), []byte(`{"all":true}`))
	if listed.Status != tool.StatusOK || !strings.Contains(listed.Content, "一条约定") {
		t.Fatalf("%s %s", listed.Status, listed.Content)
	}
	if !strings.Contains(listed.Content, "手动") {
		t.Fatalf("list_notes should label source: %s", listed.Content)
	}
	hidden := (&listNotesTool{m: m}).Execute(context.Background(), nil)
	if hidden.Status != tool.StatusOK || !strings.Contains(hidden.Content, "没有挂上笔记") {
		t.Fatalf("no-query default must not dump the library: %s %s", hidden.Status, hidden.Content)
	}
}

func TestSaveNoteDoesNotAutoAttach(t *testing.T) {
	m := NewManager(llm.Config{}, func(string, any) {})
	a := m.Create("a", "甲", "r")
	m.SetKnowledge(&memNotes{})
	res := (&saveNoteTool{m: m, agentID: a.ID}).Execute(context.Background(), []byte(`{"title":"约定","body":"下次还用这个修法"}`))
	if res.Status != tool.StatusOK {
		t.Fatal(res.Content)
	}
	if !strings.Contains(res.Content, "未挂到本会话") {
		t.Fatalf("result should say it was not attached: %s", res.Content)
	}
	if got := a.Snapshot().Knowledge; len(got) != 0 {
		t.Fatalf("save_note must not auto-attach: knowledge=%v", got)
	}
}

func TestSaveNoteWithoutStoreFails(t *testing.T) {
	m := NewManager(llm.Config{}, func(string, any) {})
	res := (&saveNoteTool{m: m}).Execute(context.Background(), []byte(`{"title":"a","body":"b"}`))
	if res.Status == tool.StatusOK {
		t.Fatal(res.Content)
	}
}

func listWith(t *testing.T, items []map[string]any, arg string) tool.Result {
	t.Helper()
	m := NewManager(llm.Config{}, func(string, any) {})
	m.SetKnowledge(&memNotes{items: items})
	var raw []byte
	if arg != "" {
		raw = []byte(arg)
	}
	return (&listNotesTool{m: m}).Execute(context.Background(), raw)
}

func TestListNotesQueryMatchesTitleBodyTags(t *testing.T) {
	items := []map[string]any{
		{"id": "n1", "title": "发布流程", "body": "先跑 make api 再提交", "tags": []string{"后端"}},
		{"id": "n2", "title": "前端约定", "body": "组件名用 PascalCase", "tags": []string{"前端"}},
	}
	if got := listWith(t, items, `{"all":true,"query":"make api"}`); !strings.Contains(got.Content, "发布流程") || strings.Contains(got.Content, "前端约定") {
		t.Fatalf("按正文匹配失败: %s", got.Content)
	}
	if got := listWith(t, items, `{"all":true,"query":"pascalcase"}`); !strings.Contains(got.Content, "前端约定") {
		t.Fatalf("按正文大小写无关匹配失败: %s", got.Content)
	}
	if got := listWith(t, items, `{"all":true,"query":"后端"}`); !strings.Contains(got.Content, "发布流程") || strings.Contains(got.Content, "前端约定") {
		t.Fatalf("按标签匹配失败: %s", got.Content)
	}
	if got := listWith(t, items, `{"all":true,"query":"后端 前端"}`); !strings.Contains(got.Content, "0 条") && !strings.Contains(got.Content, "没有匹配") {
		t.Fatalf("多词应与关系，不该同时命中: %s", got.Content)
	}
}

func TestListNotesQueryMissExplains(t *testing.T) {
	items := []map[string]any{{"id": "n1", "title": "发布流程", "body": "x"}}
	got := listWith(t, items, `{"all":true,"query":"不存在的词"}`)
	if got.Status != tool.StatusOK || !strings.Contains(got.Content, "没有匹配") || !strings.Contains(got.Content, "共 1 条") {
		t.Fatalf("%s %s", got.Status, got.Content)
	}
}

func TestListNotesShowsExcerptAndLimit(t *testing.T) {
	var items []map[string]any
	for _, id := range []string{"n1", "n2", "n3"} {
		items = append(items, map[string]any{"id": id, "title": "笔记" + id, "body": "正文内容"})
	}
	got := listWith(t, items, `{"all":true,"limit":2}`)
	if !strings.Contains(got.Content, "3 条命中") || !strings.Contains(got.Content, "只显示前 2 条") {
		t.Fatalf("limit 提示缺失: %s", got.Content)
	}
	if !strings.Contains(got.Content, "正文内容") {
		t.Fatalf("没带正文摘要: %s", got.Content)
	}
}

func TestListNotesDefaultsToAttached(t *testing.T) {
	m := NewManager(llm.Config{}, func(string, any) {})
	a := m.Create("a", "甲", "r")
	items := []map[string]any{
		{"id": "n1", "title": "已挂约定", "body": "只应出现在默认列表", "source": "manual"},
		{"id": "n2", "title": "全库噪音", "body": "不应出现在默认列表", "source": "auto"},
	}
	m.SetKnowledge(&memNotes{items: items})
	if err := m.AttachNote(a.ID, "n1"); err != nil {
		t.Fatal(err)
	}
	got := (&listNotesTool{m: m, agentID: a.ID}).Execute(context.Background(), nil)
	if got.Status != tool.StatusOK {
		t.Fatal(got.Content)
	}
	if !strings.Contains(got.Content, "已挂约定") || !strings.Contains(got.Content, "手动") {
		t.Fatalf("default list should show attached manual note: %s", got.Content)
	}
	if strings.Contains(got.Content, "全库噪音") {
		t.Fatalf("default list must not dump unattached notes: %s", got.Content)
	}
	all := (&listNotesTool{m: m, agentID: a.ID}).Execute(context.Background(), []byte(`{"all":true}`))
	if !strings.Contains(all.Content, "已挂约定") || !strings.Contains(all.Content, "全库噪音") || !strings.Contains(all.Content, "自动") {
		t.Fatalf("all=true should search the library and label source: %s", all.Content)
	}
	if !strings.Contains(got.Content, "id n1") {
		t.Fatalf("列表要带 id，否则改不了删不了: %s", got.Content)
	}
}

func TestUpdateDeleteAndAttachNote(t *testing.T) {
	var events []string
	m := NewManager(llm.Config{}, func(event string, _ any) {
		events = append(events, event)
	})
	a := m.Create("a", "甲", "r")
	kb := &memNotes{items: []map[string]any{{"id": "n1", "title": "旧标题", "body": "旧正文", "source": "manual"}}}
	m.SetKnowledge(kb)

	upd := (&updateNoteTool{m: m, agentID: a.ID}).Execute(context.Background(), []byte(`{"id":"n1","body":"新正文"}`))
	if upd.Status != tool.StatusOK || kb.items[0]["body"] != "新正文" || kb.items[0]["title"] != "旧标题" {
		t.Fatalf("update: %s items=%v", upd.Content, kb.items)
	}
	att := (&attachNoteTool{m: m, agentID: a.ID}).Execute(context.Background(), []byte(`{"id":"n1"}`))
	if att.Status != tool.StatusOK || len(a.Snapshot().Knowledge) != 1 {
		t.Fatalf("attach: %s knowledge=%v", att.Content, a.Snapshot().Knowledge)
	}
	del := (&deleteNoteTool{m: m, agentID: a.ID}).Execute(context.Background(), []byte(`{"id":"n1"}`))
	if del.Status != tool.StatusOK || len(kb.items) != 0 || len(a.Snapshot().Knowledge) != 0 {
		t.Fatalf("delete: %s items=%v knowledge=%v", del.Content, kb.items, a.Snapshot().Knowledge)
	}
	joined := strings.Join(events, ",")
	if !strings.Contains(joined, "knowledge.changed") || !strings.Contains(joined, "knowledge.deleted") || !strings.Contains(joined, "agent.config") {
		t.Fatalf("events: %s", joined)
	}
}
