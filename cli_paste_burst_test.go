package main

// cli_paste_burst_test.go 验证 Windows 控制台多行粘贴不会被拆成多条消息。
// Windows 上 bubbletea 走 Console API，粘贴没有 bracketed paste 标记，
// 到达的是逐字符 KeyRunes + 每行一次 KeyEnter（VK_RETURN），间隔为机器速度。

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"multi-agent-desktop/internal/agent"
	"multi-agent-desktop/internal/llm"
)

// feedKey 按 bubbletea 的真实流程驱动：Update 之后执行返回的 cmd，
// 把产生的消息（如 SubmitMsg）再喂回模型。只执行一层，足够覆盖提交链路。
func feedKey(m *cliModel, msg tea.KeyMsg) {
	_, cmd := m.Update(msg)
	if cmd == nil {
		return
	}
	if out := cmd(); out != nil {
		_, _ = m.Update(out)
	}
}

// feedConsolePaste 模拟 Windows 控制台粘贴：逐字符 KeyRunes，换行是 KeyEnter。
func feedConsolePaste(m *cliModel, text string) {
	for _, r := range text {
		if r == '\n' {
			feedKey(m, tea.KeyMsg{Type: tea.KeyEnter})
			continue
		}
		feedKey(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
}

func burstTestModel(t *testing.T) *cliModel {
	t.Helper()
	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	mgr.SetImageDir(t.TempDir())
	t.Cleanup(mgr.Shutdown)
	m := readyCLIModel(t, mgr, testWorkDir(t))
	m.width, m.height = 120, 28
	m.layout()
	return m
}

func countUserCells(m *cliModel) int {
	n := 0
	for _, c := range m.cells {
		if c.kind == cellUser {
			n++
		}
	}
	return n
}

func TestConsoleMultilinePasteStaysOneDraft(t *testing.T) {
	m := burstTestModel(t)
	text := "# SOUL.md - 小新\n\n## 你是谁（人格底蕴）\n你就是小新，一个活生生存在的人。\n\n## 你怎么说话\n- 你说话短，像在微信上打字。\n- 你会用“嗯”“啊”“靠”这些词。"
	feedConsolePaste(m, text)

	if m.busy {
		t.Fatal("粘贴不应触发任何提交（busy=true 说明有消息被发出去了）")
	}
	if n := countUserCells(m); n != 0 {
		t.Fatalf("粘贴不应产生用户消息，got %d 条", n)
	}
	if got := m.input.Value(); got != text {
		t.Fatalf("整段粘贴应原样留在草稿里：\n got=%q\nwant=%q", got, text)
	}
	if !strings.Contains(m.copyNotice, "多行粘贴") {
		t.Fatalf("应提示用户粘贴已保留换行：%q", m.copyNotice)
	}

	// 停顿之后按 Enter：整段作为一条消息发出。
	m.pasteBurstLastKey = time.Now().Add(-time.Second)
	feedKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	if n := countUserCells(m); n != 1 {
		t.Fatalf("停顿后的 Enter 应把整段粘贴发成一条消息，got %d 条", n)
	}
	if m.input.Value() != "" {
		t.Fatalf("发送后草稿应清空：%q", m.input.Value())
	}
}

func TestConsolePasteShortLinesStillOneDraft(t *testing.T) {
	m := burstTestModel(t)
	// 首行很短、后续行也短：一旦确认进入粘贴，后续 Enter 都不许触发提交。
	feedConsolePaste(m, "第一段比较长一点\nhi\nok\n好")
	if m.busy || countUserCells(m) != 0 {
		t.Fatalf("短行粘贴也不应被拆成多条消息：busy=%v user=%d", m.busy, countUserCells(m))
	}
	if got := m.input.Value(); got != "第一段比较长一点\nhi\nok\n好" {
		t.Fatalf("短行粘贴草稿不完整：%q", got)
	}
}

func TestConsolePasteCRLFNoDoubleNewline(t *testing.T) {
	m := burstTestModel(t)
	// 无 bracketed paste 的 ANSI 终端粘贴 CRLF：\r → KeyEnter，\n → KeyCtrlJ。
	for _, r := range "第一行内容够长" {
		feedKey(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	feedKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	feedKey(m, tea.KeyMsg{Type: tea.KeyCtrlJ})
	for _, r := range "第二行内容" {
		feedKey(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	if got := m.input.Value(); got != "第一行内容够长\n第二行内容" {
		t.Fatalf("CRLF 粘贴应只留一个换行：%q", got)
	}
}

func TestConsolePasteSlashLineNotExecuted(t *testing.T) {
	m := burstTestModel(t)
	// 粘贴内容以 / 开头的行：不许被 suggest 的 Enter 分支当成斜杠命令执行。
	feedConsolePaste(m, "/help\n这是一段粘贴的正文，不是命令")
	if m.busy {
		t.Fatal("粘贴里的 /help 不应被执行")
	}
	if got := m.input.Value(); got != "/help\n这是一段粘贴的正文，不是命令" {
		t.Fatalf("粘贴应原样留在草稿：%q", got)
	}
	for _, c := range m.cells {
		if c.kind == cellSystem && strings.Contains(c.raw, "Ctrl+V / Alt+V 贴图") {
			t.Fatal("粘贴里的 /help 被当成命令执行了")
		}
	}
}

func TestHumanSpeedEnterStillSubmits(t *testing.T) {
	m := burstTestModel(t)
	// 人手速度：每键之间都有正常停顿（用时间戳模拟，避免测试 sleep）。
	for _, r := range "你好" {
		m.pasteBurstLastKey = time.Now().Add(-200 * time.Millisecond)
		feedKey(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	m.pasteBurstLastKey = time.Now().Add(-200 * time.Millisecond)
	feedKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	if n := countUserCells(m); n != 1 {
		t.Fatalf("人手输入 + Enter 应正常发送，got %d 条", n)
	}
}

func TestBracketedPasteThenQuickEnterStillSubmits(t *testing.T) {
	m := burstTestModel(t)
	// bracketed paste 自带边界：粘贴后用户立刻按 Enter 也应正常发送，
	// 不许被节奏检测误吞。
	feedKey(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("一段带\n换行的粘贴"), Paste: true})
	feedKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	if n := countUserCells(m); n != 1 {
		t.Fatalf("bracketed paste 后的 Enter 应正常发送，got %d 条", n)
	}
}

func TestSubmitResetsPasteBurst(t *testing.T) {
	m := burstTestModel(t)
	feedConsolePaste(m, "一段粘贴内容留在草稿")
	if m.pasteBurstChars == 0 {
		t.Fatal("粘贴后突发计数应非零")
	}
	m.pasteBurstLastKey = time.Now().Add(-time.Second)
	feedKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.pasteBurstChars != 0 {
		t.Fatal("提交后突发计数应清零")
	}
	// 紧接着快速敲字 + Enter（模拟下一条消息）不应被上一条的突发影响。
	for _, r := range "第二条" {
		feedKey(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	// 三个字符 < 阈值，Enter 正常发送。
	feedKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	if n := countUserCells(m); n != 2 {
		t.Fatalf("第二条消息应正常发送，got %d 条", n)
	}
}