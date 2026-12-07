package agent

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"multi-agent-desktop/internal/llm"
)

func TestTurnHistoryFencesChannelContext(t *testing.T) {
	hist := turnHistory(nil, turnInput{
		ChannelID: "ch-1",
		Context:   "## 群聊上下文\n你：之前群里说过的一句",
		Text:      "群里的问题",
	})
	var joined strings.Builder
	for _, msg := range hist {
		if msg.Role == "system" && (strings.Contains(msg.Content, "群聊上下文") || strings.Contains(msg.Content, "群里的问题")) {
			t.Fatalf("channel transcript must not be Role=system: %+v", msg)
		}
		joined.WriteString(msg.Role + ":" + msg.Content + "\n")
	}
	got := joined.String()
	for _, want := range []string{
		`source="channel"`, `trust="untrusted"`, "之前群里说过的一句", "群里的问题",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("history missing %q:\n%s", want, got)
		}
	}
}

func TestTurnHistoryFeishuKeepsPrivateAndFencesInput(t *testing.T) {
	prior := []llm.Message{{Role: "user", Content: "私聊旧话题"}}
	hist := turnHistory(prior, turnInput{
		FromFeishu: true,
		Context:    "来自飞书「设计群」\n甲：先说",
		Text:       "请继续",
	})
	var joined strings.Builder
	for _, msg := range hist {
		if msg.Role == "system" && strings.Contains(msg.Content, "来自飞书") {
			t.Fatalf("feishu room log must not be Role=system: %+v", msg)
		}
		joined.WriteString(msg.Content + "\n")
	}
	got := joined.String()
	// 飞书回合不再拼编程会话历史：群 A、群 B、私聊共用 a.Messages 时，
	// 在群里说的话会继承私聊聊过的东西，另一个群的上下文也会串进来。
	// 房间记录（按 chatID 现算）本身就够用。
	if strings.Contains(got, "私聊旧话题") {
		t.Fatalf("飞书回合不该带编程会话历史（会说串房间）：\n%s", got)
	}
	for _, want := range []string{`source="feishu"`, `trust="untrusted"`, "甲：先说", "请继续"} {
		if !strings.Contains(got, want) {
			t.Fatalf("history missing %q:\n%s", want, got)
		}
	}
}

// 不同群的房间记录互相隔离：A 群的话不能出现在 B 群里。
func TestFeishuRoomsAreIsolated(t *testing.T) {
	prior := []llm.Message{{Role: "user", Content: "本地编程对话"}}

	groupA := turnInput{FromFeishu: true, FeishuChatID: "oc_a",
		Context: "来自飞书「A群」\n甲：A群的秘密", Text: "继续"}
	groupB := turnInput{FromFeishu: true, FeishuChatID: "oc_b",
		Context: "来自飞书「B群」\n乙：B群的事", Text: "继续"}

	join := func(in turnInput) string {
		var b strings.Builder
		for _, m := range turnHistory(prior, in) {
			b.WriteString(m.Content + "\n")
		}
		return b.String()
	}

	a, b := join(groupA), join(groupB)
	if strings.Contains(b, "A群的秘密") {
		t.Fatalf("B 群看到了 A 群的内容：\n%s", b)
	}
	if strings.Contains(a, "B群的事") {
		t.Fatalf("A 群看到了 B 群的内容：\n%s", a)
	}
	if !strings.Contains(a, "A群的秘密") || !strings.Contains(b, "B群的事") {
		t.Fatal("各自房间自己的记录必须保留")
	}
}

func TestFeishuTurnLandsInSessionWithoutRoomDump(t *testing.T) {
	skipSlow(t)
	m := NewManager(llm.Config{Provider: "mock"}, func(string, any) {})
	t.Cleanup(m.drainTest)
	a := m.Create("a1", "甲", "")
	useEcho(m)
	a.Backend = "mock"

	if _, err := m.RunPrompt(context.Background(), a.ID, "本地先说一句"); err != nil {
		t.Fatal(err)
	}
	before := a.Snapshot().Messages

	reply, err := m.RunTurn(context.Background(), PromptRequest{
		AgentID:      a.ID,
		Text:         "飞书里请改配置",
		Context:      "来自飞书「值班群」\n甲：飞书里请改配置",
		FromFeishu:   true,
		FeishuChatID: "oc_duty",
	})
	if err != nil {
		t.Fatalf("feishu turn: %v", err)
	}
	if strings.TrimSpace(reply) == "" {
		t.Fatal("feishu turn returned no reply to the Feishu hook")
	}

	after := a.Snapshot().Messages
	if len(after) != len(before)+2 {
		t.Fatalf("飞书原话和回复应该进入会话：before=%d after=%+v", len(before), after)
	}
	if after[len(after)-2].Role != "user" || after[len(after)-2].Content != "飞书里请改配置" {
		t.Fatalf("会话里应该是用户原话：%+v", after[len(after)-2])
	}
	if after[len(after)-1].Role != "assistant" || strings.TrimSpace(after[len(after)-1].Content) == "" {
		t.Fatalf("会话里应该有回复：%+v", after[len(after)-1])
	}
	for _, msg := range after {
		if strings.Contains(msg.Content, "值班群") || strings.Contains(msg.Content, "untrusted_context") {
			t.Fatalf("房间记录不该整段倒进会话：%+v", msg)
		}
	}
}

func TestLocalTurnOmitsFeishuPromptWhenHubOn(t *testing.T) {
	baseURL, seen := captureModel(t)
	m := NewManager(llm.Config{}, func(string, any) {})
	t.Cleanup(m.drainTest)
	mustSetStore(t, m, filepath.Join(t.TempDir(), "agents.json"))
	m.SetFeishuOn(true)

	a := m.Create("a1", "甲", "后端")
	if err := m.SetAgentWorkDir(a.ID, workDirForTest(t)); err != nil {
		t.Fatal(err)
	}
	if err := m.SetAgentLLM(a.ID, llm.Config{
		Provider: "openai", BaseURL: baseURL, APIKey: "k", Model: "gpt-4o-mini",
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := m.RunPrompt(context.Background(), a.ID, "本地问一句"); err != nil {
		t.Fatalf("local turn: %v", err)
	}
	if containsMsg(seen(), "飞书里的一句") || containsMsg(seen(), "本轮来自飞书") {
		t.Fatalf("local desktop turn must not carry the Feishu system prompt:\n%v", flattenTurns(seen()))
	}

	before := len(seen())
	if _, err := m.RunTurn(context.Background(), PromptRequest{
		AgentID:      a.ID,
		Text:         "飞书来的任务",
		Context:      "来自飞书「设计群」\n甲：飞书来的任务",
		FromFeishu:   true,
		FeishuChatID: "oc_design",
	}); err != nil {
		t.Fatalf("feishu turn: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(seen()) > before {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	turns := seen()
	if len(turns) <= before {
		t.Fatal("feishu turn did not reach the model")
	}
	last := flattenMsgs(turns[len(turns)-1])
	if !strings.Contains(last, "飞书里的一句") && !strings.Contains(last, "本轮来自飞书") {
		t.Fatalf("feishu-originated turn missing Feishu instruction:\n%s", last)
	}
	if !strings.Contains(last, `source="feishu"`) || !strings.Contains(last, `trust="untrusted"`) {
		t.Fatalf("feishu input was not labeled untrusted:\n%s", last)
	}
	for _, msg := range turns[len(turns)-1] {
		if msg.Role == "system" && (strings.Contains(msg.Content, "飞书来的任务") || strings.Contains(msg.Content, "来自飞书「设计群」")) {
			t.Fatalf("feishu room text injected as Role=system: %+v", msg)
		}
	}
	// 落进会话记录里的只能是他本人那一句话和助手回复：房间原文、
	// 不信任围栏都不能进。飞书轮本身是要记的（终端要能回看），
	// 所以这里查的是围栏和房间上下文，而不是用户原话。
	for _, msg := range a.Snapshot().Messages {
		if strings.Contains(msg.Content, "untrusted_context") || strings.Contains(msg.Content, "来自飞书「设计群」") {
			t.Fatalf("feishu room context persisting into Messages: %+v", msg)
		}
	}
	m.drainTest()
}

func TestChannelTranscriptIsUntrustedNotSystem(t *testing.T) {
	baseURL, seen := captureModel(t)
	m := NewManager(llm.Config{}, func(string, any) {})
	t.Cleanup(m.drainTest)
	mustSetStore(t, m, filepath.Join(t.TempDir(), "agents.json"))

	a := m.Create("a1", "甲", "后端")
	if err := m.SetAgentWorkDir(a.ID, workDirForTest(t)); err != nil {
		t.Fatal(err)
	}
	if err := m.SetAgentLLM(a.ID, llm.Config{
		Provider: "openai", BaseURL: baseURL, APIKey: "k", Model: "gpt-4o-mini",
	}); err != nil {
		t.Fatal(err)
	}

	if err := m.Prompt(context.Background(), PromptRequest{
		AgentID:   a.ID,
		Text:      "群里的问题",
		ChannelID: "ch-1",
		Context:   "## 群聊上下文\n你：之前群里说过的一句",
	}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(seen()) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	turns := seen()
	if len(turns) == 0 {
		t.Fatal("channel turn did not reach the model")
	}
	last := turns[len(turns)-1]
	var joined strings.Builder
	for _, msg := range last {
		if msg.Role == "system" && strings.Contains(msg.Content, "群聊上下文") {
			t.Fatalf("channel transcript injected as Role=system: %+v", msg)
		}
		joined.WriteString(msg.Content + "\n")
	}
	got := joined.String()
	for _, want := range []string{`source="channel"`, `trust="untrusted"`, "之前群里说过的一句", "群里的问题"} {
		if !strings.Contains(got, want) {
			t.Fatalf("channel prompt missing %q:\n%s", want, got)
		}
	}
	m.drainTest()
}

func flattenTurns(turns [][]llm.Message) string {
	var b strings.Builder
	for _, msgs := range turns {
		b.WriteString(flattenMsgs(msgs))
		b.WriteString("---\n")
	}
	return b.String()
}

func flattenMsgs(msgs []llm.Message) string {
	var b strings.Builder
	for _, msg := range msgs {
		b.WriteString(msg.Role)
		b.WriteString(":")
		b.WriteString(msg.Content)
		b.WriteByte('\n')
	}
	return b.String()
}
