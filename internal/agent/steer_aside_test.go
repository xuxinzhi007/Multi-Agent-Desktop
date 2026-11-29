package agent

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"multi-agent-desktop/internal/llm"
	"multi-agent-desktop/internal/loop"
	"multi-agent-desktop/internal/tool"
)

func TestAsideSystemPromptContract(t *testing.T) {
	for _, want := range []string{
		"一两句",
		"不要接管",
		"不要调用工具",
		"真实工作目录",
		"不要声称看不到",
		"不要让用户把文件贴过来",
		"收尾",
	} {
		if !strings.Contains(asideSystemPrompt, want) {
			t.Errorf("asideSystemPrompt 缺少 %q：%s", want, asideSystemPrompt)
		}
	}
}

func TestAsideInjectNoteContract(t *testing.T) {
	for _, want := range []string{
		"[旁问]",
		"已经单独回答并展示给用户",
		"只继续原来的主任务",
		"不要在任何对用户可见的回复里再回答",
		"引用",
		"纠正",
		"即使刚才的回答不完整或不对",
		"不要把这段当成收尾",
	} {
		if !strings.Contains(asideInjectNote, want) {
			t.Errorf("asideInjectNote 缺少 %q：%s", want, asideInjectNote)
		}
	}
}

func TestIsSteerStateQuestionPresenceAndStatus(t *testing.T) {
	yes := []string{
		"你现在还能看到我的消息吗",
		"还能看到我的消息吗？",
		"跑到哪了",
		"现在跑到哪儿了？",
		"还在吗",
		"你在吗",
		"现在在干什么？",
		"are you there?",
		"can you see my message",
		"你现在能看到我的git 改动吗",
		"现在的检查情况是什么样子了",
		"能看到改动吗",
		"本地有没有改动",
	}
	for _, s := range yes {
		if !IsSteerStateQuestion(s) {
			t.Errorf("IsSteerStateQuestion(%q) = false, want true", s)
		}
		if ClassifySteer(s) != SteerAside {
			t.Errorf("ClassifySteer(%q) = %q, want aside", s, ClassifySteer(s))
		}
	}
	no := []string{
		"这个方案可行吗",
		"这个函数是干什么的？",
		"还能用吗？",
		"文件还在吗",
		"顺便问一下现在几点了？",
	}
	for _, s := range no {
		if IsSteerStateQuestion(s) {
			t.Errorf("IsSteerStateQuestion(%q) = true, want false", s)
		}
	}
}

func TestSteerStatusReplyUsesLiveTools(t *testing.T) {
	m := NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	t.Cleanup(m.drainTest)
	a := m.Create("p", "主对话", "r")
	a.mu.Lock()
	a.Status = StatusRunning
	a.turnPhase = "tool"
	a.upsertLiveToolLocked("c1", "bash", "bash", `{"command":"git diff internal/agent/steer_aside.go"}`)
	a.mu.Unlock()

	got := m.steerStatusReply(a)
	if !strings.Contains(got, "能看到，消息已收到。") {
		t.Fatalf("应声明消息已收到：%q", got)
	}
	if !strings.Contains(got, "bash") || !strings.Contains(got, "git diff") {
		t.Fatalf("应带上正在跑的工具和命令：%q", got)
	}
	if strings.Contains(got, "看不到") {
		t.Fatalf("状态回答不应声称看不到：%q", got)
	}
}

type recordingAsideModel struct {
	mu    sync.Mutex
	seen  [][]llm.Message
	text  string
	calls int
}

func (m *recordingAsideModel) Turn(_ context.Context, msgs []llm.Message, _ []tool.Spec) (llm.Turn, error) {
	m.mu.Lock()
	m.seen = append(m.seen, append([]llm.Message(nil), msgs...))
	m.calls++
	m.mu.Unlock()
	return llm.Turn{Text: m.text}, nil
}

func TestCompleteAsideIncludesWorkdirAndToolHistory(t *testing.T) {
	rec := &recordingAsideModel{text: "这个方案可以继续。"}
	m := NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	t.Cleanup(m.drainTest)
	m.testAside = rec
	a := m.Create("p", "主对话", "r")
	dir := workDirForTest(t)
	if err := m.SetAgentWorkDir(a.ID, dir); err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	a.Messages = []llm.Message{
		{Role: "user", Content: "请改这个文件"},
		{Role: "assistant", Content: "", ToolCalls: []llm.ToolCall{{ID: "c1", Name: "bash"}}},
		{Role: "tool", ToolID: "c1", Content: "diff --git a/foo.go b/foo.go\n+hello"},
	}
	a.LastTool = "bash"
	a.mu.Unlock()

	got, err := m.completeAside(context.Background(), a, llm.Message{Role: "user", Content: "这个方案可行吗"})
	if err != nil {
		t.Fatal(err)
	}
	if got != "这个方案可以继续。" {
		t.Fatalf("reply = %q", got)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.seen) != 1 || len(rec.seen[0]) == 0 {
		t.Fatalf("没有记录到旁问的模型输入：%+v", rec.seen)
	}
	sys := rec.seen[0][0]
	if sys.Role != "system" {
		t.Fatalf("第一条应是系统提示：%+v", sys)
	}
	if !strings.Contains(sys.Content, asideSystemPrompt) {
		t.Fatalf("系统提示应包含旁问约定：%q", sys.Content)
	}
	if !strings.Contains(sys.Content, dir) {
		t.Fatalf("系统提示应带上真实工作目录 %q：%q", dir, sys.Content)
	}
	if !strings.Contains(sys.Content, "本地工作区") && !strings.Contains(sys.Content, "本地仓库") {
		t.Fatalf("系统提示应说明这就是本地仓库：%q", sys.Content)
	}
	var sawTool bool
	for _, msg := range rec.seen[0] {
		if msg.Role == "tool" && strings.Contains(msg.Content, "foo.go") {
			sawTool = true
		}
	}
	if !sawTool {
		t.Fatalf("旁问上下文应包含近期工具结果，不应裁掉：%+v", rec.seen[0])
	}
}

func TestAnswerAsideInjectsNoteAfterAnswer(t *testing.T) {
	m := NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	t.Cleanup(m.drainTest)
	m.testAside = &recordingAsideModel{text: "这个方案可以继续。"}
	a := m.Create("p", "主对话", "r")
	if err := m.SetAgentWorkDir(a.ID, workDirForTest(t)); err != nil {
		t.Fatal(err)
	}
	user := llm.Message{Role: "user", Content: "这个方案可行吗", Timestamp: time.Now().Unix()}
	req := PromptRequest{AgentID: a.ID, Text: user.Content}
	m.answerAside(a, req, user)

	injected := a.takeAside()
	if len(injected) != 3 {
		t.Fatalf("注入消息数 = %d, want 3: %+v", len(injected), injected)
	}
	if injected[0].Role != "user" || injected[0].Content != user.Content {
		t.Fatalf("第一条应是用户旁问：%+v", injected[0])
	}
	if injected[1].Role != "assistant" || injected[1].Content != "这个方案可以继续。" {
		t.Fatalf("第二条应是旁问短答：%+v", injected[1])
	}
	if injected[2].Role != "system" || injected[2].Content != asideInjectNote {
		t.Fatalf("最后一条应是加强后的注入说明：%+v", injected[2])
	}
}

type countingAsideModel struct {
	mu    sync.Mutex
	calls int
}

func (m *countingAsideModel) Turn(_ context.Context, _ []llm.Message, _ []tool.Spec) (llm.Turn, error) {
	m.mu.Lock()
	m.calls++
	m.mu.Unlock()
	return llm.Turn{Text: "不应该再调模型"}, nil
}

func TestStatusAsideAnswersFromRuntimeWithoutModel(t *testing.T) {
	slowStarted := make(chan struct{})
	slowDone := make(chan struct{})
	model := &e2eScriptModel{turns: []llm.Turn{
		{Calls: []tool.Call{{ID: "c1", Name: "slow", Input: []byte(`{"a":"x"}`)}}},
		{Text: "主任务做完了"},
	}}
	aside := &countingAsideModel{}
	m, a := newSteerE2E(t, model, &e2eTool{name: "slow", d: 400 * time.Millisecond, content: "slow-out", started: slowStarted, done: slowDone})
	t.Cleanup(m.drainTest)
	m.testAside = aside

	if err := m.Prompt(context.Background(), PromptRequest{AgentID: a.ID, Text: "跑起来"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-slowStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("慢工具没有启动")
	}
	q := "你现在还能看到我的消息吗"
	if err := m.Prompt(context.Background(), PromptRequest{AgentID: a.ID, Text: q}); err != nil {
		t.Fatal(err)
	}

	aside.mu.Lock()
	calls := aside.calls
	aside.mu.Unlock()
	if calls != 0 {
		t.Fatalf("中途问句不应再调旁问模型，calls=%d", calls)
	}

	select {
	case <-slowDone:
	case <-time.After(2 * time.Second):
		t.Fatal("排队问句把正在跑的工具取消了")
	}
	waitForE2E(t, 3*time.Second, func() bool { return a.Snapshot().Status == StatusIdle })

	var sawUser, sawAside, sawMain bool
	for _, msg := range a.Snapshot().Messages {
		if msg.Role == "user" && msg.Content == q {
			sawUser = true
		}
		if strings.Contains(msg.Content, "能看到，消息已收到。") || strings.Contains(msg.Content, "不应该再调模型") {
			sawAside = true
		}
		if msg.Role == "assistant" && msg.Content == "主任务做完了" {
			sawMain = true
		}
	}
	if !sawUser || !sawMain {
		t.Fatalf("问句应并进当前会话并由主轮继续：user=%v main=%v", sawUser, sawMain)
	}
	if sawAside {
		t.Fatal("不应再出现单独的旁问回复")
	}
	model.mu.Lock()
	var inNext bool
	if len(model.seen) >= 2 {
		for _, msg := range model.seen[1] {
			if msg.Role == "user" && msg.Content == q {
				inNext = true
			}
		}
	}
	model.mu.Unlock()
	if !inNext {
		t.Fatal("问句应在工具结束后进入同一轮的下一拍模型调用")
	}
}

func TestMainTurnAfterAsideDoesNotEmitVisibleCorrection(t *testing.T) {
	slowStarted := make(chan struct{})
	slowDone := make(chan struct{})
	model := &e2eScriptModel{turns: []llm.Turn{
		{Calls: []tool.Call{{ID: "c1", Name: "slow", Input: []byte(`{"a":"x"}`)}}},
		{Text: "主任务做完了"},
	}}
	aside := &countingAsideModel{}
	m, a := newSteerE2E(t, model, &e2eTool{name: "slow", d: 400 * time.Millisecond, content: "slow-out", started: slowStarted, done: slowDone})
	t.Cleanup(m.drainTest)
	m.testAside = aside

	if err := m.Prompt(context.Background(), PromptRequest{AgentID: a.ID, Text: "跑起来"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-slowStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("慢工具没有启动")
	}
	q := "这个方案可行吗"
	if err := m.Prompt(context.Background(), PromptRequest{AgentID: a.ID, Text: q}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-slowDone:
	case <-time.After(2 * time.Second):
		t.Fatal("排队消息把正在跑的工具取消了")
	}
	waitForE2E(t, 3*time.Second, func() bool { return a.Snapshot().Status == StatusIdle })

	aside.mu.Lock()
	calls := aside.calls
	aside.mu.Unlock()
	if calls != 0 {
		t.Fatalf("中途问句不应再调旁问模型，calls=%d", calls)
	}

	var sawUser, sawMain, sawAside, sawNote bool
	for _, msg := range a.Snapshot().Messages {
		if msg.Role == "user" && msg.Content == q {
			sawUser = true
		}
		if msg.Role == "assistant" && msg.Content == "主任务做完了" {
			sawMain = true
		}
		if strings.Contains(msg.Content, "这个方案可以继续。") || strings.Contains(msg.Content, "纠正一下") {
			sawAside = true
		}
		if strings.Contains(msg.Content, "[旁问]") {
			sawNote = true
		}
	}
	if !sawUser || !sawMain {
		t.Fatalf("问句应并进当前会话，主轮继续完成：user=%v main=%v", sawUser, sawMain)
	}
	if sawAside || sawNote {
		t.Fatal("不应再出现旁问短答、纠正文案或[旁问]注入说明")
	}
}

func TestSteerStateReplyForScreenshotQuestions(t *testing.T) {
	m := NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	t.Cleanup(m.drainTest)
	a := m.Create("p", "主对话", "r")
	dir := gitRepoWithUncommitted(t, "foo.go", "package foo\n")
	if err := m.SetAgentWorkDir(a.ID, dir); err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	a.Status = StatusRunning
	a.turnPhase = "tool"
	a.upsertLiveToolLocked("c1", "verify", "Verify both", `{"scope":"all"}`)
	a.mu.Unlock()

	aside := &countingAsideModel{}
	m.testAside = aside

	gitQ := "你现在能看到我的git 改动吗"
	got := m.steerStateReply(a, gitQ)
	if !strings.Contains(got, "能看到。") {
		t.Fatalf("git 改动问答应以能看到开头：%q", got)
	}
	if !strings.Contains(got, "foo.go") || !strings.Contains(got, "未提交") {
		t.Fatalf("应按真实工作区改动回答，提到文件和未提交：%q", got)
	}
	if strings.Contains(got, "看不到") || strings.Contains(got, "provider") || strings.Contains(got, "上游状态") {
		t.Fatalf("不应猜测或带上游错误：%q", got)
	}

	checkQ := "现在的检查情况是什么样子了"
	got = m.steerStateReply(a, checkQ)
	if !strings.Contains(got, "能看到，消息已收到。") {
		t.Fatalf("检查情况应先确认消息已收到：%q", got)
	}
	if !strings.Contains(strings.ToLower(got), "verify") {
		t.Fatalf("检查情况应说明当前正在跑 verify：%q", got)
	}

	user := llm.Message{Role: "user", Content: gitQ}
	m.answerAside(a, PromptRequest{AgentID: a.ID, Text: gitQ}, user)
	user2 := llm.Message{Role: "user", Content: checkQ}
	m.answerAside(a, PromptRequest{AgentID: a.ID, Text: checkQ}, user2)
	aside.mu.Lock()
	calls := aside.calls
	aside.mu.Unlock()
	if calls != 0 {
		t.Fatalf("这两句都应按真实状态回答，不应调模型，calls=%d", calls)
	}
}

func TestSteerGitChangeReplyCleanRepo(t *testing.T) {
	m := NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	t.Cleanup(m.drainTest)
	a := m.Create("p", "主对话", "r")
	dir := gitRepoWithUncommitted(t, "", "")
	if err := m.SetAgentWorkDir(a.ID, dir); err != nil {
		t.Fatal(err)
	}
	got := m.steerStateReply(a, "你现在能看到我的git 改动吗")
	if !strings.Contains(got, "没有未提交的 git 改动") {
		t.Fatalf("干净仓库应明确说没有未提交改动：%q", got)
	}
}

type failingAsideModel struct {
	err error
}

func (m failingAsideModel) Turn(_ context.Context, _ []llm.Message, _ []tool.Spec) (llm.Turn, error) {
	return llm.Turn{}, m.err
}

func TestCompleteAsideFailureHidesProviderError(t *testing.T) {
	raw := `qoder: 上游状态 400: {"code":"provider_error","message":"boom"}`
	m := NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	t.Cleanup(m.drainTest)
	m.testAside = failingAsideModel{err: fmt.Errorf("%s", raw)}
	a := m.Create("p", "主对话", "r")
	if err := m.SetAgentWorkDir(a.ID, workDirForTest(t)); err != nil {
		t.Fatal(err)
	}
	user := llm.Message{Role: "user", Content: "这个方案可行吗", Timestamp: time.Now().Unix()}
	m.answerAside(a, PromptRequest{AgentID: a.ID, Text: user.Content}, user)
	var reply string
	for _, msg := range a.takeAside() {
		if msg.Role == "assistant" {
			reply = msg.Content
		}
	}
	if reply != asideModelFailReply {
		t.Fatalf("失败时应只给短句，得到 %q", reply)
	}
	for _, bad := range []string{"qoder", "400", "provider_error", "{", "上游状态", raw} {
		if strings.Contains(reply, bad) {
			t.Fatalf("失败回答不应泄露 %q：%q", bad, reply)
		}
	}
}

func gitRepoWithUncommitted(t *testing.T, file, content string) string {
	t.Helper()
	dir := workDirForTest(t)
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	run("init", "-q")
	run("config", "user.email", "t@example.com")
	run("config", "user.name", "t")
	run("checkout", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("init\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", ".")
	run("commit", "-qm", "init")
	if file != "" {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		run("add", file)
	}
	return dir
}

var _ loop.Model = (*recordingAsideModel)(nil)
var _ loop.Model = (*countingAsideModel)(nil)
var _ loop.Model = failingAsideModel{}
