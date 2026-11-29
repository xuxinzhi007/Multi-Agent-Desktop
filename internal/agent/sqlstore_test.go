package agent

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"multi-agent-desktop/internal/llm"
)

func hasMessage(messages []llm.Message, content string) bool {
	for _, msg := range messages {
		if msg.Content == content {
			return true
		}
	}
	return false
}

func writeLegacyAgents(t *testing.T, path string, agents []map[string]any) {
	t.Helper()
	buf, err := json.Marshal(agents)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestMigrateFromJSONIdempotent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agents.json")
	writeLegacyAgents(t, path, []map[string]any{
		{
			"id":      "a1",
			"name":    "甲",
			"role":    "后端",
			"workDir": "/proj",
			"messages": []map[string]any{
				{"role": "user", "content": "hello from json"},
			},
			"llmCfg": map[string]any{"provider": "mock", "model": "m1"},
		},
		{
			"id":       "a2",
			"name":     "乙",
			"parentId": "a1",
			"messages": []map[string]any{
				{"role": "assistant", "content": "child note"},
			},
		},
	})

	m := NewManager(llm.Config{Provider: "mock"}, func(string, any) {})
	t.Cleanup(m.drainTest)
	if err := m.SetStore(path); err != nil {
		t.Fatal(err)
	}
	a1, ok := m.Get("a1")
	if !ok {
		t.Fatal("迁移后找不到 a1")
	}
	if a1.WorkDir != "/proj" || a1.Name != "甲" {
		t.Fatalf("a1 字段不对: workDir=%q name=%q", a1.WorkDir, a1.Name)
	}
	if len(a1.Messages) != 1 || a1.Messages[0].Content != "hello from json" {
		t.Fatalf("a1 历史没迁过来: %+v", a1.Messages)
	}
	if _, ok := m.Get("a2"); !ok {
		t.Fatal("迁移后找不到 a2")
	}

	bak := path + ".bak"
	if _, err := os.Stat(bak); err != nil {
		t.Fatalf("迁完应留下 agents.json.bak: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("迁成后 agents.json 应被改名为 .bak，避免旧程序继续当活文件写")
	}
	if _, err := os.Stat(filepath.Join(dir, sessionDBFileName)); err != nil {
		t.Fatalf("应写出 sessions.db: %v", err)
	}

	// 第二次打开不得把备份再导入一遍，也不得复制出行。
	m2 := NewManager(llm.Config{Provider: "mock"}, func(string, any) {})
	t.Cleanup(m2.drainTest)
	if err := m2.SetStore(path); err != nil {
		t.Fatal(err)
	}
	if got := len(m2.List()); got != 2 {
		t.Fatalf("第二次打开有 %d 个会话，期望 2", got)
	}

	// 即便有人又放回一份带新会话的 JSON，已迁移的库也不能被它覆盖。
	writeLegacyAgents(t, path, []map[string]any{
		{"id": "a1", "name": "甲", "messages": []any{}},
		{"id": "intruder", "name": "不该出现", "messages": []any{}},
	})
	m3 := NewManager(llm.Config{Provider: "mock"}, func(string, any) {})
	t.Cleanup(m3.drainTest)
	if err := m3.SetStore(path); err != nil {
		t.Fatal(err)
	}
	if _, ok := m3.Get("intruder"); ok {
		t.Fatal("已迁移后不应再从 agents.json 导入新会话")
	}
	if _, ok := m3.Get("a1"); !ok {
		t.Fatal("已有会话丢了")
	}
}

func TestMigrateCorruptJSONFailsSafe(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agents.json")
	if err := os.WriteFile(path, []byte("{not-json"), 0o600); err != nil {
		t.Fatal(err)
	}

	m := NewManager(llm.Config{Provider: "mock"}, func(string, any) {})
	t.Cleanup(m.drainTest)
	if err := m.SetStore(path); err == nil {
		t.Fatal("损坏的 JSON 应当让 SetStore 失败，而不是起一份空库")
	}
	if sessionDBExists(path) {
		t.Fatal("迁移失败时不应留下当成正式存档的 sessions.db")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("失败后 agents.json 必须还在")
	}

	// 修好 JSON 后应能迁入。
	writeLegacyAgents(t, path, []map[string]any{
		{"id": "ok", "name": "修好了", "messages": []any{}},
	})
	m2 := NewManager(llm.Config{Provider: "mock"}, func(string, any) {})
	t.Cleanup(m2.drainTest)
	if err := m2.SetStore(path); err != nil {
		t.Fatal(err)
	}
	if _, ok := m2.Get("ok"); !ok {
		t.Fatal("修好后应能迁入原来的会话")
	}
}

func TestFreshInstallWritesSQLiteNotJSON(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agents.json")
	m := NewManager(llm.Config{Provider: "mock"}, func(string, any) {})
	t.Cleanup(m.drainTest)
	if err := m.SetStore(path); err != nil {
		t.Fatal(err)
	}
	a := m.Create("n1", "新会话", "工程师")
	a.AppendSystemMessage("keep me")
	if err := m.Save(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("全新安装不应再写 agents.json")
	}
	if _, err := os.Stat(filepath.Join(dir, sessionDBFileName)); err != nil {
		t.Fatalf("全新安装应写 sessions.db: %v", err)
	}

	m2 := NewManager(llm.Config{Provider: "mock"}, func(string, any) {})
	t.Cleanup(m2.drainTest)
	if err := m2.SetStore(path); err != nil {
		t.Fatal(err)
	}
	back, ok := m2.Get("n1")
	if !ok {
		t.Fatal("从 sessions.db 读不回新会话")
	}
	if !hasMessage(back.Messages, "keep me") {
		t.Fatalf("历史读回不对: %+v", back.Messages)
	}
}

func TestSQLiteConcurrentAgentWrites(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agents.json")
	m := NewManager(llm.Config{Provider: "mock"}, func(string, any) {})
	t.Cleanup(m.drainTest)
	if err := m.SetStore(path); err != nil {
		t.Fatal(err)
	}
	const n = 8
	ids := make([]string, n)
	for i := 0; i < n; i++ {
		ids[i] = m.Create("", "并发", "r").ID
	}

	var wg sync.WaitGroup
	for i, id := range ids {
		id, i := id, i
		wg.Add(1)
		go func() {
			defer wg.Done()
			a, ok := m.Get(id)
			if !ok {
				t.Errorf("missing %s", id)
				return
			}
			a.AppendSystemMessage("msg-from-" + id)
			_ = m.SetAgentWorkDir(id, "/w/"+id)
			if i%2 == 0 {
				_ = m.Save()
			}
		}()
	}
	wg.Wait()
	if err := m.Save(); err != nil {
		t.Fatal(err)
	}

	got, err := ReadPersistedAgents(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != n {
		t.Fatalf("persisted = %d, want %d", len(got), n)
	}
	seen := map[string]bool{}
	for _, a := range got {
		seen[a.ID] = true
		if !hasMessage(a.Messages, "msg-from-"+a.ID) {
			t.Fatalf("%s 历史被覆盖或丢失: %+v", a.ID, a.Messages)
		}
		if a.WorkDir != "/w/"+a.ID {
			t.Fatalf("%s workDir=%q", a.ID, a.WorkDir)
		}
	}
	for _, id := range ids {
		if !seen[id] {
			t.Fatalf("缺会话 %s", id)
		}
	}

	m2 := NewManager(llm.Config{Provider: "mock"}, func(string, any) {})
	t.Cleanup(m2.drainTest)
	if err := m2.SetStore(path); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if _, ok := m2.Get(id); !ok {
			t.Fatalf("重载丢失 %s", id)
		}
	}
}

func TestSQLiteTwoManagersDoNotOverwrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agents.json")

	m1 := NewManager(llm.Config{Provider: "mock", Model: "m"}, func(string, any) {})
	t.Cleanup(m1.drainTest)
	if err := m1.SetStore(path); err != nil {
		t.Fatal(err)
	}
	a1 := m1.Create("p1", "进程一", "")
	a1.AppendSystemMessage("from-1")
	if err := m1.Save(); err != nil {
		t.Fatal(err)
	}

	m2 := NewManager(llm.Config{Provider: "mock", Model: "m"}, func(string, any) {})
	t.Cleanup(m2.drainTest)
	if err := m2.SetStore(path); err != nil {
		t.Fatal(err)
	}
	a2 := m2.Create("p2", "进程二", "")
	a2.AppendSystemMessage("from-2")
	if err := m2.Save(); err != nil {
		t.Fatal(err)
	}

	// 进程一再存一次：不能把进程二新建的会话盖掉。
	if err := m1.Save(); err != nil {
		t.Fatal(err)
	}

	saved, err := ReadPersistedAgents(path)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]*Agent{}
	for _, a := range saved {
		byID[a.ID] = a
	}
	if byID[a1.ID] == nil || !hasMessage(byID[a1.ID].Messages, "from-1") {
		t.Fatalf("进程一的会话丢了: %+v", saved)
	}
	if byID[a2.ID] == nil || !hasMessage(byID[a2.ID].Messages, "from-2") {
		t.Fatalf("进程二的会话丢了: %+v", saved)
	}
}

func TestSQLiteSaveDoesNotReviveDeletedSession(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agents.json")
	m1 := NewManager(llm.Config{Provider: "mock", Model: "m"}, func(string, any) {})
	t.Cleanup(m1.drainTest)
	if err := m1.SetStore(path); err != nil {
		t.Fatal(err)
	}
	a := m1.Create("gone", "将删除", "")
	if err := m1.Save(); err != nil {
		t.Fatal(err)
	}
	if !m1.Delete(a.ID) {
		t.Fatal("删除失败")
	}
	if err := m1.Save(); err != nil {
		t.Fatal(err)
	}

	m2 := NewManager(llm.Config{Provider: "mock", Model: "m"}, func(string, any) {})
	t.Cleanup(m2.drainTest)
	if err := m2.SetStore(path); err != nil {
		t.Fatal(err)
	}
	if _, ok := m2.Get(a.ID); ok {
		t.Fatal("已删除的会话不该再出现")
	}
}

func TestSQLiteTransactionRollbackLeavesRows(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agents.json")
	m := NewManager(llm.Config{Provider: "mock"}, func(string, any) {})
	t.Cleanup(m.drainTest)
	if err := m.SetStore(path); err != nil {
		t.Fatal(err)
	}
	m.Create("keep", "保留", "")
	if err := m.Save(); err != nil {
		t.Fatal(err)
	}

	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(sessionDBPath(path)))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO sessions(id, position, payload, updated_at) VALUES('ghost','9','{"id":"ghost"}', 1)`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}

	saved, err := ReadPersistedAgents(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(saved) != 1 || saved[0].ID != "keep" {
		t.Fatalf("回滚后存档被改写: %+v", saved)
	}
	for _, a := range saved {
		if a.ID == "ghost" {
			t.Fatal("回滚的行不应可见")
		}
	}
}

func TestReadPersistedAgentsJSONCompatibility(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agents.json")
	writeLegacyAgents(t, path, []map[string]any{
		{"id": "old", "name": "老会话", "messages": []map[string]any{{"role": "user", "content": "hi"}}},
	})
	// 尚未迁移时，诊断接口应直接读 JSON，不能顺手把文件迁走。
	got, err := ReadPersistedAgents(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != "old" || len(got[0].Messages) != 1 {
		t.Fatalf("读 JSON 兼容失败: %+v", got)
	}
	if sessionDBExists(path) {
		t.Fatal("只读诊断不应创建 sessions.db")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("只读诊断不应改名 agents.json")
	}
}
