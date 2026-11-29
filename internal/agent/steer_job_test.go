package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"multi-agent-desktop/internal/llm"
	"multi-agent-desktop/internal/loop"
	"multi-agent-desktop/internal/tool"
)

func TestStopFocusedDoesNotStopChild(t *testing.T) {
	m := newTestManager(t)
	parent := m.Create("p", "甲", "r")
	child := m.create("c", "后台任务", "r", parent.ID)
	ctxP, cancelP := context.WithCancel(context.Background())
	parent.mu.Lock()
	parent.cancel = cancelP
	parent.Status = StatusRunning
	parent.mu.Unlock()
	ctxC, cancelC := context.WithCancel(context.Background())
	child.mu.Lock()
	child.cancel = cancelC
	child.Status = StatusRunning
	child.mu.Unlock()

	if !m.Stop(parent.ID) {
		t.Fatal("Stop parent")
	}
	if ctxP.Err() == nil {
		t.Fatal("父会话应已停止")
	}
	if ctxC.Err() != nil {
		t.Fatal("只停当前会话时，子会话应继续跑")
	}
	cancelC()
}

func TestSteerStopAllStopsChild(t *testing.T) {
	m := newTestManager(t)
	parent := m.Create("p", "甲", "r")
	child := m.create("c", "后台任务", "r", parent.ID)
	ctxP, cancelP := context.WithCancel(context.Background())
	parent.mu.Lock()
	parent.cancel = cancelP
	parent.Status = StatusRunning
	parent.turnEphemeral = false
	parent.mu.Unlock()
	ctxC, cancelC := context.WithCancel(context.Background())
	child.mu.Lock()
	child.cancel = cancelC
	child.Status = StatusRunning
	child.mu.Unlock()

	if err := m.Prompt(context.Background(), PromptRequest{AgentID: parent.ID, Text: "全部停止"}); err != nil {
		t.Fatal(err)
	}
	if ctxP.Err() == nil {
		t.Fatal("全部停止应停掉当前会话")
	}
	if ctxC.Err() == nil {
		t.Fatal("全部停止应停掉子会话")
	}
}

func TestMidTurnTextQueuesOnParentWithoutSpawningChild(t *testing.T) {
	slowStarted := make(chan struct{})
	slowDone := make(chan struct{})
	model := &e2eScriptModel{turns: []llm.Turn{
		{Calls: []tool.Call{{ID: "c1", Name: "slow", Input: json.RawMessage(`{"a":"x"}`)}}},
		{Text: "收到排队消息"},
	}}
	m, a := newSteerE2E(t, model,
		&e2eTool{name: "slow", d: 400 * time.Millisecond, content: "slow-out", started: slowStarted, done: slowDone},
	)
	t.Cleanup(m.drainTest)

	if err := m.Prompt(context.Background(), PromptRequest{AgentID: a.ID, Text: "跑起来"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-slowStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("慢工具没有启动")
	}

	jobText := "另外帮我写一份使用说明"
	if ClassifySteer(jobText) != SteerJob {
		t.Fatalf("ClassifySteer(%q) = %q, want job", jobText, ClassifySteer(jobText))
	}
	if err := m.Prompt(context.Background(), PromptRequest{AgentID: a.ID, Text: jobText}); err != nil {
		t.Fatal(err)
	}

	select {
	case <-slowDone:
	case <-time.After(2 * time.Second):
		t.Fatal("排队消息把正在跑的工具取消了")
	}

	for _, cand := range m.List() {
		if cand.Snapshot().ParentID == a.ID {
			t.Fatalf("中途消息不应自动开后台子会话：%s", cand.Snapshot().Name)
		}
	}

	waitForE2E(t, 3*time.Second, func() bool { return a.Snapshot().Status == StatusIdle })

	var sawUser bool
	for _, msg := range a.Snapshot().Messages {
		if msg.Role == "user" && msg.Content == jobText {
			sawUser = true
		}
	}
	if !sawUser {
		t.Fatal("新任务应作为用户消息排进当前会话，而不是开到后台")
	}
	for _, msg := range e2eToolMessages(a.Snapshot().Messages) {
		if strings.Contains(msg.Content, string(loop.StatusCancelled)) {
			t.Fatalf("父会话在飞的工具被取消了: %q", msg.Content)
		}
	}
}

func TestMidTurnGitQuestionDoesNotSpawnBackgroundJob(t *testing.T) {
	slowStarted := make(chan struct{})
	slowDone := make(chan struct{})
	model := &e2eScriptModel{turns: []llm.Turn{
		{Calls: []tool.Call{{ID: "c1", Name: "slow", Input: json.RawMessage(`{"a":"x"}`)}}},
		{Text: "主任务做完了"},
	}}
	m, a := newSteerE2E(t, model,
		&e2eTool{name: "slow", d: 400 * time.Millisecond, content: "slow-out", started: slowStarted, done: slowDone},
	)
	t.Cleanup(m.drainTest)

	if err := m.Prompt(context.Background(), PromptRequest{AgentID: a.ID, Text: "跑起来"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-slowStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("慢工具没有启动")
	}
	q := "你现在能看到我的git 改动吗"
	if err := m.Prompt(context.Background(), PromptRequest{AgentID: a.ID, Text: q}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-slowDone:
	case <-time.After(2 * time.Second):
		t.Fatal("排队问题把正在跑的工具取消了")
	}
	waitForE2E(t, 3*time.Second, func() bool { return a.Snapshot().Status == StatusIdle })

	for _, cand := range m.List() {
		if cand.Snapshot().ParentID == a.ID {
			t.Fatalf("中途问句不应自动开后台任务：%s", cand.Snapshot().Name)
		}
	}
	var sawUser, sawAside bool
	for _, msg := range a.Snapshot().Messages {
		if msg.Role == "user" && msg.Content == q {
			sawUser = true
		}
		if strings.Contains(msg.Content, "已收下") || strings.Contains(msg.Content, "先回答你这句") {
			sawAside = true
		}
	}
	if !sawUser {
		t.Fatal("问句应作为用户消息排进当前会话")
	}
	if sawAside {
		t.Fatal("不应出现已收下/先回答你这句一类系统提示")
	}
}
