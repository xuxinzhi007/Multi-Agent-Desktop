package main

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	"path/filepath"

	"multi-agent-desktop/internal/agent"
	"multi-agent-desktop/internal/approval"
	"multi-agent-desktop/internal/clitui"
	"multi-agent-desktop/internal/config"
	"multi-agent-desktop/internal/llm"
	"multi-agent-desktop/internal/loop"
)

func TestEnsureCLIAgentCreatesOneInCwd(t *testing.T) {
	cwd := testWorkDir(t)
	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	t.Cleanup(mgr.Shutdown)

	id, err := ensureCLIAgent(mgr, "", cwd, false)
	if err != nil {
		t.Fatalf("ensureCLIAgent: %v", err)
	}
	a, ok := mgr.Get(id)
	if !ok {
		t.Fatal("会话没建出来")
	}
	if got := a.EffectiveWorkDir(mgr); got != cwd {
		t.Fatalf("会话目录 = %q，want %q", got, cwd)
	}
	if len(mgr.List()) != 1 {
		t.Fatalf("只该有 1 个会话，实际 %d", len(mgr.List()))
	}
}

func TestEnsureCLIAgentResumesExisting(t *testing.T) {
	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	t.Cleanup(mgr.Shutdown)
	cwd := testWorkDir(t)
	other := testWorkDir(t)
	oldOther := mgr.Create("agent-old", "别的仓库", "后端")
	if err := mgr.SetAgentWorkDir(oldOther.ID, other); err != nil {
		t.Fatal(err)
	}
	first := mgr.Create("agent-first", "先开会话", "后端")
	if err := mgr.SetAgentWorkDir(first.ID, cwd); err != nil {
		t.Fatal(err)
	}
	latest := mgr.Create("agent-latest", "最近会话", "后端")
	if err := mgr.SetAgentWorkDir(latest.ID, cwd); err != nil {
		t.Fatal(err)
	}
	if err := mgr.ShowTurn(latest.ID, "继续", nil, "好"); err != nil {
		t.Fatal(err)
	}

	id, err := ensureCLIAgent(mgr, "", cwd, true)
	if err != nil {
		t.Fatalf("ensureCLIAgent: %v", err)
	}
	if id != latest.ID {
		t.Fatalf("-resume 拿到了 %s，want 当前目录最近的 %s", id, latest.ID)
	}
}

func TestEnsureCLIAgentResumeStaysInCwd(t *testing.T) {
	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	t.Cleanup(mgr.Shutdown)
	other := testWorkDir(t)
	a := mgr.Create("elsewhere", "别处", "")
	if err := mgr.SetAgentWorkDir(a.ID, other); err != nil {
		t.Fatal(err)
	}
	if _, err := ensureCLIAgent(mgr, "", testWorkDir(t), true); err == nil {
		t.Fatal("当前目录没有会话时，-resume 不该接到别的目录")
	}
}

func TestCLIModelNewCarriesWorkDir(t *testing.T) {
	cwd := testWorkDir(t)
	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	t.Cleanup(mgr.Shutdown)

	m := newCLIModel(context.Background(), mgr, "", cwd, false)
	out := m.plainTranscript()
	if !strings.Contains(out, cwd) && !strings.Contains(out, shortPath(cwd)) && !strings.Contains(out, "当前目录") {
		t.Fatalf("开场没写当前目录：%q", out)
	}
	if m.agentID != "" {
		t.Fatal("发出第一条消息前不该建会话")
	}
	if len(mgr.List()) != 0 {
		t.Fatalf("秒退也不该留下空会话，实际 %d", len(mgr.List()))
	}

	out = m.cmdNew("第二个")
	if !strings.Contains(out, cwd) && !strings.Contains(out, shortPath(cwd)) && !strings.Contains(out, "当前目录") {
		t.Fatalf("/new 没带目录：%q", out)
	}
	a2, ok := mgr.Get(m.agentID)
	if !ok {
		t.Fatal("/new 没建会话")
	}
	if got := a2.EffectiveWorkDir(mgr); got != cwd {
		t.Fatalf("/new 的目录 = %q，want %q", got, cwd)
	}
}

func TestCLIOpeningShowsSavedModelWithoutSession(t *testing.T) {
	cwd := testWorkDir(t)
	saved := llm.Config{Provider: "deepseek", APIKey: "sk-test", Model: "deepseek-chat"}
	mgr := agent.NewManager(saved, func(string, any) {})
	t.Cleanup(mgr.Shutdown)
	mgr.SetProviders([]llm.Config{saved})

	m := newCLIModel(context.Background(), mgr, "", cwd, false)
	m.width, m.height = 120, 28
	m.layout()
	if m.agentID != "" {
		t.Fatal("发出第一条消息前不该建会话")
	}
	if len(mgr.List()) != 0 {
		t.Fatalf("开场不该留下空会话，实际 %d", len(mgr.List()))
	}

	wantLabel := "deepseek/deepseek-chat"
	line := m.statusLine()
	if !strings.Contains(line, wantLabel) {
		t.Fatalf("状态栏应显示已保存模型 %s：%q", wantLabel, line)
	}
	if strings.Contains(line, "未选模型") {
		t.Fatalf("已保存模型时状态栏不该写未选模型：%q", line)
	}
	if !strings.Contains(line, shortPath(cwd)) && !strings.Contains(line, cwd) {
		t.Fatalf("状态栏应显示当前目录：%q", line)
	}

	info := m.currentBannerInfo()
	banner := clitui.RenderBanner(info, 96, clitui.BannerMaxFrame, m.theme)
	if info.Model != wantLabel {
		t.Fatalf("banner 模型 = %q，want %q", info.Model, wantLabel)
	}
	if !strings.Contains(banner, wantLabel) {
		t.Fatalf("banner 应显示已保存模型：\n%s", banner)
	}
	if strings.Contains(banner, "未选模型") {
		t.Fatalf("已保存模型时 banner 不该写未选模型：\n%s", banner)
	}

	out := m.plainTranscript()
	if strings.Contains(out, "还没有会话") || strings.Contains(out, "请先 /new") || strings.Contains(out, "或用 /new 新建") {
		t.Fatalf("开场不该把建会话当成门槛：%q", out)
	}
	wantLine := "当前目录 " + shortPath(cwd) + "，模型 " + wantLabel + "。直接交代任务即可。"
	if !strings.Contains(out, wantLine) {
		t.Fatalf("开场文案不符，want %q，got %q", wantLine, out)
	}

	_, _ = m.submit("做一件事")
	if len(mgr.List()) != 1 {
		t.Fatalf("提交第一条任务后应正好有 1 个会话，实际 %d", len(mgr.List()))
	}
	got := mgr.LLMConfigFor(m.agentID)
	if got.Provider != "deepseek" || got.Model != "deepseek-chat" {
		t.Fatalf("新建会话未用开场显示的默认模型：%+v", got)
	}
}

func TestSeedRememberedChoicesSeparately(t *testing.T) {
	st, err := config.Open(filepath.Join(t.TempDir(), "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	mgr := agent.NewManager(llm.Config{}, func(string, any) {})
	t.Cleanup(mgr.Shutdown)
	older := mgr.Create("old", "旧", "")
	mgr.SetPermissionMode(older.ID, string(approval.ModeFull))
	if err := mgr.SetAgentLLM(older.ID, llm.Config{Provider: "qoder", Model: "GLM-5.3-Flash"}); err != nil {
		t.Fatal(err)
	}
	newer := mgr.Create("new", "新", "")
	if err := mgr.SetAgentLLM(newer.ID, llm.Config{Provider: "qoder", Model: "DeepSeek-V4-Pro"}); err != nil {
		t.Fatal(err)
	}
	mgr.SetPreferredPermission("")
	mgr.SetLLMConfig(llm.Config{})

	seedRememberedChoices(st, mgr)

	if got := mgr.LLMConfig(); got.Provider != "qoder" || got.Model != "DeepSeek-V4-Pro" {
		t.Fatalf("模型应取最近一条有模型的会话：%+v", got)
	}
	if mgr.PreferredPermission() != string(approval.ModeFull) {
		t.Fatalf("审批档应取最近一条有档位的会话，空档不能挡住 full：%q", mgr.PreferredPermission())
	}
	saved := st.Get()
	if saved.LLM.Model != "DeepSeek-V4-Pro" || saved.PermissionMode != string(approval.ModeFull) {
		t.Fatalf("落盘应分开记住：llm=%+v mode=%q", saved.LLM, saved.PermissionMode)
	}
}

func TestCLIOpeningKeepsLastModeAndModel(t *testing.T) {
	cwd := testWorkDir(t)
	mgr := agent.NewManager(llm.Config{Provider: "qoder", Model: "GLM-5.3-Flash"}, func(string, any) {})
	t.Cleanup(mgr.Shutdown)
	mgr.SetProviders([]llm.Config{{Provider: "deepseek", APIKey: "sk-test", Model: "deepseek-chat"}})
	mgr.SetApprovals(approval.New(func(string, any) {}))
	mgr.SetPreferredPermission(string(approval.ModeFull))

	m := newCLIModel(context.Background(), mgr, "", cwd, false)
	m.width, m.height = 120, 28
	m.layout()
	line := m.statusLine()
	if !strings.Contains(line, "qoder/GLM-5.3-Flash") || !strings.Contains(line, "full") {
		t.Fatalf("开场应带上次的模型和审批档：%q", line)
	}
	_, _ = m.submit("做一件事")
	got := mgr.LLMConfigFor(m.agentID)
	if got.Provider != "qoder" || got.Model != "GLM-5.3-Flash" {
		t.Fatalf("新建会话没用上次的模型：%+v", got)
	}
	if mgr.Approvals().ModeOf(m.agentID) != approval.ModeFull {
		t.Fatalf("新建会话没用上次的审批档：%s", mgr.Approvals().ModeOf(m.agentID))
	}
}

func TestCLIStatusUsesTheSessionModel(t *testing.T) {
	cwd := testWorkDir(t)
	saved := llm.Config{Provider: "qoder", APIKey: "sk-test", Model: "DeepSeek-V4-Flash"}
	mgr := agent.NewManager(saved, func(string, any) {})
	t.Cleanup(mgr.Shutdown)
	mgr.SetProviders([]llm.Config{saved})
	a := mgr.Create("critic", "The Critic", "r")
	if err := mgr.SetAgentLLM(a.ID, llm.Config{Provider: "qoder", Model: "GLM-5.3-Flash"}); err != nil {
		t.Fatal(err)
	}
	m := newCLIModel(context.Background(), mgr, a.ID, cwd, false)
	if got := m.sessionView().ModelLabel; got != "qoder/GLM-5.3-Flash" {
		t.Fatalf("状态栏数据应是这个会话的模型，got %q", got)
	}

	blank := mgr.Create("empty", "空的", "r")
	m.agentID = blank.ID
	if got := m.sessionView().ModelLabel; got != "未选模型" {
		t.Fatalf("会话没选模型时不该拿全局默认顶上，got %q", got)
	}
}

func TestCLIOpeningWithoutProvidersShowsNoModel(t *testing.T) {
	cwd := testWorkDir(t)
	mgr := agent.NewManager(llm.Config{}, func(string, any) {})
	t.Cleanup(mgr.Shutdown)

	m := newCLIModel(context.Background(), mgr, "", cwd, false)
	m.width, m.height = 120, 28
	m.layout()
	if len(mgr.List()) != 0 {
		t.Fatalf("无配置时开场也不该建会话，实际 %d", len(mgr.List()))
	}
	line := m.statusLine()
	if !strings.Contains(line, "未选模型") {
		t.Fatalf("没有可用配置时状态栏应提示未选模型：%q", line)
	}
	info := m.currentBannerInfo()
	banner := clitui.RenderBanner(info, 96, clitui.BannerMaxFrame, m.theme)
	if info.Model != "未选模型" {
		t.Fatalf("没有可用配置时 banner 模型 = %q", info.Model)
	}
	if !strings.Contains(banner, "未选模型（按 Ctrl+K 选择）") {
		t.Fatalf("没有可用配置时 banner 应提示按 Ctrl+K 选择：\n%s", banner)
	}
	out := m.plainTranscript()
	if strings.Contains(out, "还没有会话") || strings.Contains(out, "或用 /new 新建") {
		t.Fatalf("无配置开场也不该要求先 /new：%q", out)
	}
	if !strings.Contains(out, "当前目录") || !strings.Contains(out, "直接交代任务即可") {
		t.Fatalf("无配置开场仍应提示可直接交代任务：%q", out)
	}

	var stderr bytes.Buffer
	err := ensureCLIModelConfigured(&headlessIO{forceNoTTY: true, errOut: &stderr}, mgr)
	if err == nil {
		t.Fatal("无厂商且无 TTY 时应走到未配置错误")
	}
	if !strings.Contains(err.Error(), "还没有配置模型") {
		t.Fatalf("应保留向导/未配置错误：%v", err)
	}
	if !strings.Contains(err.Error(), "运行 mad") {
		t.Fatalf("未配置报错应让人运行 mad：%v", err)
	}
}

func TestResolveCLIViewIsSharedByOpeningAndStatus(t *testing.T) {
	cwd := testWorkDir(t)
	saved := llm.Config{Provider: "deepseek", APIKey: "sk-test", Model: "deepseek-chat"}
	mgr := agent.NewManager(saved, func(string, any) {})
	t.Cleanup(mgr.Shutdown)
	mgr.SetProviders([]llm.Config{saved})

	view := resolveCLIView(mgr, "", cwd, "")
	if !view.HasModel || view.ModelLabel != "deepseek/deepseek-chat" {
		t.Fatalf("view = %+v", view)
	}
	if view.AgentID != "" {
		t.Fatal("解析开场数据不该创建或绑定会话")
	}
	if len(mgr.List()) != 0 {
		t.Fatalf("resolveCLIView 不该建会话，实际 %d", len(mgr.List()))
	}
	if view.OpeningLine != "当前目录 "+shortPath(cwd)+"，模型 deepseek/deepseek-chat。直接交代任务即可。" {
		t.Fatalf("OpeningLine = %q", view.OpeningLine)
	}

	m := newCLIModel(context.Background(), mgr, "", cwd, false)
	m.width, m.height = 120, 28
	m.layout()
	if m.sessionView() != view && (m.sessionView().ModelLabel != view.ModelLabel || m.sessionView().OpeningLine != view.OpeningLine) {
		t.Fatalf("TUI 没有复用同一份解析：view=%+v session=%+v", view, m.sessionView())
	}
	if !strings.Contains(m.statusLine(), view.ModelLabel) {
		t.Fatalf("状态栏应渲染 view.ModelLabel：%q", m.statusLine())
	}
	if m.currentBannerInfo().Model != view.ModelLabel {
		t.Fatalf("banner 应渲染同一模型：%q", m.currentBannerInfo().Model)
	}
}

func TestCLIWantModelAppliesOnFirstSubmit(t *testing.T) {
	cwd := testWorkDir(t)
	mgr := agent.NewManager(llm.Config{}, func(string, any) {})
	t.Cleanup(mgr.Shutdown)
	mgr.SetProviders([]llm.Config{
		{Provider: "deepseek", APIKey: "sk-test", Model: "deepseek-chat"},
		{Provider: "openai", APIKey: "sk-test", Model: "gpt-4o"},
	})

	m := newCLIModel(context.Background(), mgr, "", cwd, false, "openai")
	m.width, m.height = 120, 28
	m.layout()
	if m.agentID != "" || len(mgr.List()) != 0 {
		t.Fatal("带 -m 开场也不该预先建会话")
	}
	view := m.sessionView()
	if !strings.Contains(view.ModelLabel, "openai") || !strings.Contains(view.ModelLabel, "gpt-4o") {
		t.Fatalf("开场应显示 -m 指定的模型：%q", view.ModelLabel)
	}
	if strings.Contains(m.statusLine(), "未选模型") {
		t.Fatalf("已指定模型时状态栏不该写未选模型：%q", m.statusLine())
	}
	if !strings.Contains(m.plainTranscript(), view.OpeningLine) {
		t.Fatalf("开场文案应含 -m 模型：%q", m.plainTranscript())
	}

	_, _ = m.submit("做一件事")
	if len(mgr.List()) != 1 {
		t.Fatalf("提交后应正好有 1 个会话，实际 %d", len(mgr.List()))
	}
	got := mgr.LLMConfigFor(m.agentID)
	if got.Provider != "openai" || got.Model != "gpt-4o" {
		t.Fatalf("新建会话未用 -m 指定的模型：%+v", got)
	}
}

func TestCLIModelCommandRemembersBeforeSession(t *testing.T) {
	cwd := testWorkDir(t)
	mgr := agent.NewManager(llm.Config{}, func(string, any) {})
	t.Cleanup(mgr.Shutdown)
	mgr.SetProviders([]llm.Config{
		{Provider: "deepseek", APIKey: "sk-test", Model: "deepseek-chat"},
		{Provider: "openai", APIKey: "sk-test", Model: "gpt-4o"},
	})
	m := newCLIModel(context.Background(), mgr, "", cwd, false)
	out := m.cmdModel("openai")
	if strings.Contains(out, "先 /new") || strings.Contains(out, "/resume") {
		t.Fatalf("没有会话时 /model 不该要求先建会话：%q", out)
	}
	if !strings.Contains(out, "已记下") || !strings.Contains(out, "openai") {
		t.Fatalf("应记下待用模型：%q", out)
	}
	if len(mgr.List()) != 0 {
		t.Fatal("/model 不该因此建会话")
	}
	if !strings.Contains(m.sessionView().ModelLabel, "openai") {
		t.Fatalf("状态数据应显示记下的模型：%q", m.sessionView().ModelLabel)
	}
	_, _ = m.submit("做一件事")
	got := mgr.LLMConfigFor(m.agentID)
	if got.Provider != "openai" || got.Model != "gpt-4o" {
		t.Fatalf("第一条任务未用记下的模型：%+v", got)
	}
}

func TestRunHeadlessOneShotPrompt(t *testing.T) {
	cwd := testWorkDir(t)
	var stdout, stderr bytes.Buffer
	h := &headlessIO{out: &stdout, errOut: &stderr}
	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(event string, data any) {
		h.write(event, data)
	})
	t.Cleanup(mgr.Shutdown)
	a := mgr.Create("agent-cli", "甲", "后端")
	mgr.SetTestModel(loop.FixedModel{})
	a.Backend = "mock"
	if err := mgr.SetAgentWorkDir(a.ID, cwd); err != nil {
		t.Fatal(err)
	}

	err := runHeadless(context.Background(), h, mgr, cliArgs{Prompt: "你好", Dir: cwd, AgentID: a.ID})
	if err != nil {
		t.Fatalf("runHeadless -p: %v", err)
	}
	if !strings.Contains(stdout.String(), "收到：你好") {
		t.Fatalf("一次性提问应打印回答：stdout=%q stderr=%q", stdout.String(), stderr.String())
	}
	if len(mgr.List()) != 1 {
		t.Fatalf("-p 应保持原会话，实际 %d", len(mgr.List()))
	}
}

func TestRunHeadlessInstantEOFLeavesNoSession(t *testing.T) {
	cwd := testWorkDir(t)
	var stdout bytes.Buffer
	h := &headlessIO{
		out:    &stdout,
		errOut: io.Discard,
		in:     bufio.NewReader(strings.NewReader("")),
	}
	mgr := agent.NewManager(llm.Config{Provider: "deepseek", APIKey: "sk-test", Model: "deepseek-chat"}, func(string, any) {})
	t.Cleanup(mgr.Shutdown)
	mgr.SetProviders([]llm.Config{{Provider: "deepseek", APIKey: "sk-test", Model: "deepseek-chat"}})

	if err := runHeadless(context.Background(), h, mgr, cliArgs{Dir: cwd}); err != nil {
		t.Fatalf("空输入退出应成功：%v", err)
	}
	if len(mgr.List()) != 0 {
		t.Fatalf("秒退不该留下空会话，实际 %d：%q", len(mgr.List()), stdout.String())
	}
}

func TestRunCLICanceledDoesNotNeedFeishu(t *testing.T) {
	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	t.Cleanup(mgr.Shutdown)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := runCLI(ctx, nil, mgr, cliArgs{Prompt: "hi", Dir: testWorkDir(t)})
	if err == nil {
		t.Fatal("已取消的上下文应返回错误")
	}
	if len(mgr.List()) != 0 {
		t.Fatalf("取消的一次性任务不该留下会话，实际 %d", len(mgr.List()))
	}
}
