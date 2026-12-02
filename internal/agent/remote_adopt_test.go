package agent

import (
	"testing"

	"multi-agent-desktop/internal/llm"
)

func TestAdoptRemoteDoesNotStartASecondBrain(t *testing.T) {
	m := NewManager(llm.Config{Provider: "mock"}, func(string, any) {})
	t.Cleanup(func() {
		m.Shutdown()
	})
	m.AdoptRemote(RemoteSession{
		ID:       "agent-remote",
		Name:     "小新",
		Status:   StatusRunning,
		WorkDir:  "/tmp/proj",
		Messages: []llm.Message{{Role: "user", Content: "上一句"}},
	})
	a, ok := m.Get("agent-remote")
	if !ok {
		t.Fatal("名单里应有执行端的会话")
	}
	if a.Snapshot().Status != StatusRunning {
		t.Fatalf("状态应是执行端的：%s", a.Snapshot().Status)
	}
	if err := m.Save(); err != nil {
		t.Fatal(err)
	}
	m.NoteRemoteStatus("agent-remote", string(StatusIdle))
	if a.Snapshot().Status != StatusIdle {
		t.Fatalf("状态应跟着执行端走：%s", a.Snapshot().Status)
	}
	m.AdoptRemote(RemoteSession{
		ID:   "agent-remote",
		Name: "小新",
		LLM:  &llm.Config{Provider: "qoder", Model: "GLM-5.3-Flash"},
	})
	if got := a.EffectiveLLM(m); got.Provider != "qoder" || got.Model != "GLM-5.3-Flash" {
		t.Fatalf("后到的模型应写进已有快照：%+v", got)
	}
	m.AppendRemoteMessage("agent-remote", llm.Message{Role: "assistant", Content: "答完了"})
	msgs := a.Snapshot().Messages
	if len(msgs) != 2 || msgs[1].Content != "答完了" {
		t.Fatalf("回复应补进快照：%+v", msgs)
	}
}
