package main

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"

	"multi-agent-desktop/internal/agent"
	"multi-agent-desktop/internal/llm"
)

// 每帧的每一行都写到可画宽度，也就是终端宽度减 1。
//
// 最后一列不放字，渲染器才能擦掉行尾，也不会把光标留在待换行。
// 可画宽度之内仍要补满，否则上一帧更长的内容会留在行尾。
func TestCLIViewPadsEveryRowToTerminalWidth(t *testing.T) {
	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	t.Cleanup(mgr.Shutdown)
	m := readyCLIModel(t, mgr, testWorkDir(t))
	m.width, m.height = 100, 30
	m.layout()

	view := m.View()
	lines := strings.Split(view, "\n")
	if len(lines) != m.height {
		t.Fatalf("视图行数 %d != 终端高度 %d", len(lines), m.height)
	}
	want := m.paintWidth()
	for i, ln := range lines {
		if w := lipgloss.Width(ln); w != want {
			t.Fatalf("第 %d 行宽 %d != 可画宽度 %d：%q", i, w, want, ln)
		}
		if strings.Contains(ln, "\x1b_") {
			t.Fatalf("第 %d 行不该再带帧标记：%q", i, ln)
		}
	}
}

// 超宽的行必须被截断，不能原样交给终端。
//
// 终端遇到比窗口宽的行会自己折成两行，于是实际屏幕行数 = m.height + 溢出数，
// 底部状态栏被顶出可视区、顶行被滚掉——看上去就是一大片空白加错位。
// 只「补宽」不「裁宽」是之前那个版本的漏洞，这个用例把它钉住。
func TestCLIViewTruncatesOverWideRows(t *testing.T) {
	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	t.Cleanup(mgr.Shutdown)
	m := readyCLIModel(t, mgr, testWorkDir(t))
	m.width, m.height = 60, 20
	m.layout()

	// 真实类型的中文长行 + 制表符 + 裸回车：三种都会让宽度算得比实际窄。
	long := strings.Repeat("中文长行会超宽\t尾巴\r", 12)
	view := m.finishFrame(long + "\n" + "短行")
	lines := strings.Split(view, "\n")
	if len(lines) != m.height {
		t.Fatalf("行数 %d != 终端高 %d", len(lines), m.height)
	}
	want := m.paintWidth()
	for i, ln := range lines {
		if w := lipgloss.Width(ln); w != want {
			t.Fatalf("第 %d 行宽 %d != 可画宽度 %d：%q", i, w, want, ln)
		}
		if strings.ContainsRune(ln, '\t') || strings.ContainsRune(ln, '\r') {
			t.Fatalf("第 %d 行还带着 \\t 或 \\r：%q", i, ln)
		}
	}
}

// 终端比下限还窄/矮时，m.width 不能被抬上去。
//
// 被抬上去就等于拿「渲染用最小尺寸」冒充「终端真实尺寸」，
// 子组件按 20 列排版，而终端只有十几列，每行都折行。
func TestCLILayoutKeepsRawTerminalSize(t *testing.T) {
	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	t.Cleanup(mgr.Shutdown)
	m := readyCLIModel(t, mgr, testWorkDir(t))
	m.width, m.height = 15, 5
	m.layout()
	if m.width != 15 || m.height != 5 {
		t.Fatalf("layout 把终端尺寸改成了 %dx%d，应该保持 15x5", m.width, m.height)
	}
	lines := strings.Split(m.View(), "\n")
	if len(lines) != 5 {
		t.Fatalf("行数 %d != 终端高 5", len(lines))
	}
	for i, ln := range lines {
		if w := lipgloss.Width(ln); w != m.paintWidth() {
			t.Fatalf("第 %d 行宽 %d != 可画宽度 %d：%q", i, w, m.paintWidth(), ln)
		}
	}
}
