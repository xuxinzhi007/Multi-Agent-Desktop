package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"

	"multi-agent-desktop/internal/agent"
	"multi-agent-desktop/internal/approval"
	"multi-agent-desktop/internal/clitui"
	"multi-agent-desktop/internal/llm"
)

func TestPermissionModeSwitchExplainsItself(t *testing.T) {
	cwd := testWorkDir(t)
	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	mgr.SetApprovals(approval.New(func(string, any) {}))
	t.Cleanup(mgr.Shutdown)

	m := newCLIModel(context.Background(), mgr, "", cwd, false)
	m.width, m.height = 100, 24
	m.layout()

	// 还没有会话时 Shift+Tab 也要切，并写下说明，而不是静默无效。
	// 默认档是 auto，下一档是 full。
	m.cyclePermissionMode()
	m.layout()
	view := m.View()
	if !strings.Contains(view, "权限模式 → full") {
		t.Fatalf("切换后应在输入框上方给出模式说明：\n%s", view)
	}
	if !strings.Contains(view, "全部放开") || !strings.Contains(view, "不再询问") || !strings.Contains(view, "危险") {
		t.Fatalf("说明必须写出 full 的含义和危险性，不能只换一个名字：\n%s", view)
	}
	if m.pendingMode != approval.ModeFull {
		t.Fatalf("无会话时切换应记到 pendingMode，got %q", m.pendingMode)
	}

	m.applyPermissionMode(approval.ModePlan)
	m.showPermissionModeNotice(approval.ModePlan)
	m.layout()
	view = m.View()
	if !strings.Contains(view, "只读并做计划") || !strings.Contains(view, "切回 ask 或 auto") {
		t.Fatalf("plan 的说明不对：\n%s", view)
	}

	m.applyPermissionMode(approval.ModeReadOnly)
	m.showPermissionModeNotice(approval.ModeReadOnly)
	m.layout()
	view = m.View()
	if !strings.Contains(view, "权限模式 → readonly") || !strings.Contains(view, "只读") || !strings.Contains(view, "直接拒绝") {
		t.Fatalf("readonly 的说明不对：\n%s", view)
	}

	got := m.cmdMode("ask")
	if !strings.Contains(got, "谨慎模式") || !strings.Contains(got, "先确认") {
		t.Fatalf("/mode ask 应返回含义说明，got %q", got)
	}
}

func TestContextBadgeUsesResolvedModelWindowBeforeSession(t *testing.T) {
	mgr := agent.NewManager(llm.Config{}, func(string, any) {})
	t.Cleanup(mgr.Shutdown)
	mgr.SetProviders([]llm.Config{{
		Provider: "qoder",
		Model:    "DeepSeek-V4-Pro",
		APIKey:   "k",
	}})
	m := newCLIModel(context.Background(), mgr, "", t.TempDir(), false)
	m.width, m.height = 80, 24
	m.refreshContextStats()
	badge := m.formatContextStatusBadge()
	if strings.Contains(badge, "8.2k") {
		t.Fatalf("开场已显示 qoder 模型时，窗口不应回落成空配置的 8.2k：%s", badge)
	}
	if !strings.Contains(badge, "131.1k") {
		t.Fatalf("qoder 窗口应为 131.1k，实际 %s", badge)
	}
	if m.ctxStats.WindowLimitTok != 131072 {
		t.Fatalf("WindowLimitTok=%d, want 131072", m.ctxStats.WindowLimitTok)
	}

	raw := mgr.EstimateContextUsage("", m.cwd)
	if raw.WindowLimitTok != 8192 {
		t.Fatalf("对照：无会话时内核估算仍是 %d（空配置默认），覆盖层才应改成 131072", raw.WindowLimitTok)
	}
}

func TestSkillSlashShowsBodyToUser(t *testing.T) {
	cwd := testWorkDir(t)
	bodyMarker := "UNIQUE-SKILL-BODY-TOKEN-数据工作流正文应当对用户可见"
	writeTrialSkill(t, cwd, "data-workflow", "整理表格与校验字段的完整规范。\n\n"+bodyMarker+"\n"+strings.Repeat("细则。\n", 80))

	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	mgr.SetApprovals(approval.New(func(string, any) {}))
	t.Cleanup(mgr.Shutdown)
	m := readyCLIModel(t, mgr, cwd)
	m.width, m.height = 100, 28
	m.layout()

	sk, ok := m.mgr.ReadSkillFor(m.cwd, "data-workflow")
	if !ok {
		t.Fatal("没有读到测试技能 data-workflow")
	}
	display, prompt := skillActivationPayload(sk, "请整理这份月报")
	if !strings.Contains(prompt, bodyMarker) || !strings.Contains(prompt, `<skill name="data-workflow">`) {
		t.Fatalf("发给模型的提示词必须仍包含技能全文，got %q", prompt)
	}
	if strings.Contains(prompt, "严格遵循") {
		t.Fatalf("不应在用户看不见的情况下要求严格遵循：%q", prompt)
	}
	if !strings.Contains(display, bodyMarker) {
		t.Fatalf("界面展示必须能看到技能正文：%q", display)
	}
	if !strings.Contains(display, "使用技能 data-workflow") || !strings.Contains(display, "请整理这份月报") {
		t.Fatalf("界面应留下可扫描的技能提示：%q", display)
	}
	_, cmd := m.execSlash("/data-workflow", "请整理这份月报")
	if cmd == nil {
		t.Fatal("激活技能应提交给模型")
	}
	out := m.plainTranscript()
	view := m.View()
	if !strings.Contains(out, bodyMarker) && !strings.Contains(view, bodyMarker) {
		t.Fatalf("转录/界面应让用户看到技能正文：\n%s", out)
	}
	if !strings.Contains(out, "使用技能 data-workflow") {
		t.Fatalf("转录应留下使用技能的提示：\n%s", out)
	}
	if !strings.Contains(out, "请整理这份月报") {
		t.Fatalf("用户补充任务应仍可见：\n%s", out)
	}

	m.cells = append(m.cells, transcriptCell{kind: cellUser, role: "你", raw: prompt, done: true})
	m.rebuildViewport(true)
	m.layout()
	if !strings.Contains(m.View(), bodyMarker) && !strings.Contains(m.plainTranscript(), bodyMarker) {
		t.Fatal("回看历史时也应能看到技能正文")
	}
}

func TestClipboardDIBToPNGRoundTrip(t *testing.T) {
	width, height := 2, 2
	stride := 8
	dib := make([]byte, 40+stride*height)
	binary.LittleEndian.PutUint32(dib[0:4], 40)
	binary.LittleEndian.PutUint32(dib[4:8], uint32(width))
	binary.LittleEndian.PutUint32(dib[8:12], uint32(height))
	binary.LittleEndian.PutUint16(dib[12:14], 1)
	binary.LittleEndian.PutUint16(dib[14:16], 24)
	// 底行（屏幕下方）先写：蓝、白
	dib[40+0], dib[40+1], dib[40+2] = 255, 0, 0
	dib[40+3], dib[40+4], dib[40+5] = 255, 255, 255
	// 顶行：红、绿
	dib[40+8], dib[40+9], dib[40+10] = 0, 0, 255
	dib[40+11], dib[40+12], dib[40+13] = 0, 255, 0

	raw, err := clipboardDIBToPNG(dib)
	if err != nil {
		t.Fatalf("dib 转 png 失败：%v", err)
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("png 解码失败：%v", err)
	}
	if img.Bounds() != image.Rect(0, 0, 2, 2) {
		t.Fatalf("尺寸 %v", img.Bounds())
	}
	assertNRGBA(t, img, 0, 0, 255, 0, 0, 255)
	assertNRGBA(t, img, 1, 0, 0, 255, 0, 255)
	assertNRGBA(t, img, 0, 1, 0, 0, 255, 255)
	assertNRGBA(t, img, 1, 1, 255, 255, 255, 255)
}

func TestParseHDROPWidePaths(t *testing.T) {
	path := `C:\Users\ZhuanZ1\Pictures\shot.png`
	u := utf16.Encode([]rune(path))
	data := make([]byte, 20+(len(u)+1)*2)
	binary.LittleEndian.PutUint32(data[0:4], 20)
	binary.LittleEndian.PutUint32(data[16:20], 1)
	for i, r := range u {
		binary.LittleEndian.PutUint16(data[20+i*2:], r)
	}
	got := parseHDROPPaths(data)
	if len(got) != 1 || got[0] != path {
		t.Fatalf("parseHDROPPaths = %q, want %q", got, path)
	}
}

func TestCollapsedThinkingIsSingleLineAfterReplyStarts(t *testing.T) {
	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	t.Cleanup(mgr.Shutdown)
	m := readyCLIModel(t, mgr, testWorkDir(t))
	m.width, m.height = 90, 28
	m.busy = true
	m.layout()

	m.onEvent(cliMsg{event: "agent.reasoning", data: map[string]any{"id": m.agentID, "reasoning": "第一行思考\n"}})
	m.onEvent(cliMsg{event: "agent.reasoning", data: map[string]any{"id": m.agentID, "reasoning": "第二行思考\n"}})
	m.onEvent(cliMsg{event: "agent.delta", data: map[string]any{"id": m.agentID, "delta": "开始回答"}})
	m.layout()
	view := m.View()
	if !strings.Contains(view, "已思考") || !strings.Contains(view, "Ctrl+T 展开") {
		t.Fatalf("正文开始后思考应收成一行摘要：\n%s", view)
	}
	if strings.Contains(view, "第一行思考") {
		t.Fatalf("默认折叠后不应再摊开全部思考正文：\n%s", view)
	}
	if !strings.Contains(view, "第二行思考") {
		t.Fatalf("折叠摘要应保留最后一行思考预览：\n%s", view)
	}
}

func writeTrialSkill(t *testing.T, cwd, name, body string) {
	t.Helper()
	dir := filepath.Join(cwd, ".cursor", "skills", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	content := "---\nname: " + name + "\ndescription: 试用技能\n---\n\n" + body
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func assertNRGBA(t *testing.T, img image.Image, x, y int, r, g, b, a uint8) {
	t.Helper()
	pr, pg, pb, pa := img.At(x, y).RGBA()
	gotR, gotG, gotB, gotA := uint8(pr>>8), uint8(pg>>8), uint8(pb>>8), uint8(pa>>8)
	if gotR != r || gotG != g || gotB != b || gotA != a {
		t.Fatalf("pixel %d,%d = #%02x%02x%02x%02x, want #%02x%02x%02x%02x", x, y, gotR, gotG, gotB, gotA, r, g, b, a)
	}
}

func TestApprovalBarShowsRequestingAgent(t *testing.T) {
	th := clitui.DefaultTheme()
	ab := clitui.NewApprovalBar(80, th).Enqueue(clitui.ApprovalReq{
		ID:        "ap-child",
		Tool:      "bash",
		Title:     "运行命令",
		Detail:    "目录：C:\\Users\\ZhuanZ1\\Desktop\\.mad-worktrees\\Multi-Agent-Desktop\\data-workflow-2\ngit status",
		AgentID:   "child-1",
		AgentName: "data-workflow 阅读",
		AgentFrom: "子智能体「data-workflow 阅读」",
	})
	view := ab.View()
	if !strings.Contains(view, "需要审批") || !strings.Contains(view, "bash") {
		t.Fatalf("审批条缺少标题：\n%s", view)
	}
	if !strings.Contains(view, "申请方：子智能体「data-workflow 阅读」") {
		t.Fatalf("审批条必须标出发起的子智能体：\n%s", view)
	}

	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	mgr.SetApprovals(approval.New(func(string, any) {}))
	t.Cleanup(mgr.Shutdown)
	m := readyCLIModel(t, mgr, testWorkDir(t))
	m.width, m.height = 100, 28
	child := mgr.Create("child-1", "data-workflow 阅读", "阅读")
	// 绑到当前主会话，模拟 create_agent 建出来的持久子智能体
	child.ParentID = m.agentID
	m.busy = true
	m.onEvent(cliMsg{
		event: "tool.approval",
		data: map[string]any{
			"id":        "ap-2",
			"agentId":   child.ID,
			"agentName": "data-workflow 阅读",
			"tool":      "bash",
			"title":     "运行命令",
			"detail":    "pwd",
		},
	})
	m.layout()
	view = m.View()
	if !strings.Contains(view, "申请方：子智能体「data-workflow 阅读」") {
		t.Fatalf("父会话审批卡未标明子智能体：\n%s", view)
	}
	if !strings.Contains(view, "等待你确认子智能体「data-workflow 阅读」的工具权限") {
		t.Fatalf("活动行未标明是谁在申请：\n%s", view)
	}
}

func TestCreateAgentChildProgressAppearsInParentTUI(t *testing.T) {
	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	mgr.SetApprovals(approval.New(func(string, any) {}))
	t.Cleanup(mgr.Shutdown)
	m := readyCLIModel(t, mgr, testWorkDir(t))
	m.width, m.height = 100, 28
	m.busy = true
	m.layout()

	child := mgr.Create("child-wf", "data-workflow 阅读", "阅读")
	child.ParentID = m.agentID

	// create_agent / ask_agent 发出的既有 agent.subtask 事件
	m.onEvent(cliMsg{
		event: "agent.subtask",
		data: map[string]any{
			"parentId": m.agentID,
			"batchId":  "ask-child-1",
			"phase":    "batch_start",
			"items": []any{
				map[string]any{"childId": child.ID, "name": "data-workflow 阅读", "role": "阅读", "status": "running", "activity": "阅读仓库结构"},
			},
		},
	})
	m.layout()
	view := m.View()
	if !strings.Contains(view, "子智能体协作") || !strings.Contains(view, "data-workflow 阅读") {
		t.Fatalf("create_agent 路径也应出现子智能体树：\n%s", view)
	}
	if !strings.Contains(view, "阅读仓库结构") {
		t.Fatalf("应展示子任务当前进度：\n%s", view)
	}

	// 子智能体自己的工具事件要进同一棵树，而不是只剩父会话的 create_agent 行
	m.onEvent(cliMsg{
		event: "agent.tool",
		data: map[string]any{
			"id": child.ID, "tool": "grep", "phase": "start",
			"input": `{"pattern":"RunPrompt","path":"internal/agent"}`,
		},
	})
	m.layout()
	view = m.View()
	if !strings.Contains(view, `Search "RunPrompt" in internal/agent`) {
		t.Fatalf("子智能体工具进度未反映到父会话：\n%s", view)
	}

	m.onEvent(cliMsg{event: "agent.reasoning", data: map[string]any{"id": child.ID, "reasoning": "这段调用链还要再看一下"}})
	m.layout()
	if !strings.Contains(m.View(), "正在思考") {
		t.Fatalf("子智能体思考进度未反映到父会话：\n%s", m.View())
	}
	if strings.Contains(m.View(), "这段调用链还要再看一下") {
		t.Fatalf("子智能体思考正文不应整段摊进父会话：\n%s", m.View())
	}

	m.onEvent(cliMsg{
		event: "agent.subtask",
		data: map[string]any{
			"parentId": m.agentID, "batchId": "ask-child-1", "phase": "child_done",
			"childId": child.ID, "status": "ok", "durationMs": 1200, "summary": "已读完关键入口",
		},
	})
	m.onEvent(cliMsg{
		event: "agent.subtask",
		data:  map[string]any{"parentId": m.agentID, "batchId": "ask-child-1", "phase": "batch_done"},
	})
	m.layout()
	if !strings.Contains(m.View(), "已读完关键入口") {
		t.Fatalf("完成后应留下子智能体摘要：\n%s", m.View())
	}
}

func TestChildToolEventCreatesTreeWithoutPriorBatchStart(t *testing.T) {
	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	t.Cleanup(mgr.Shutdown)
	m := readyCLIModel(t, mgr, testWorkDir(t))
	m.width, m.height = 100, 24
	m.busy = true
	child := mgr.Create("c2", "帮手甲", "审查")
	child.ParentID = m.agentID

	m.onEvent(cliMsg{
		event: "agent.tool",
		data: map[string]any{
			"id": child.ID, "tool": "read_file", "phase": "start",
			"path": "main.go", "input": `{"path":"main.go"}`,
		},
	})
	m.layout()
	view := m.View()
	if !strings.Contains(view, "子智能体协作") || !strings.Contains(view, "帮手甲") {
		t.Fatalf("即使没有先收到 batch_start，子智能体工具事件也应撑起一棵树：\n%s", view)
	}
	if !strings.Contains(view, "Read main.go") {
		t.Fatalf("应显示子智能体正在读的文件：\n%s", view)
	}
}
