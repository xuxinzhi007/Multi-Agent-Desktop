package main

// cli_status_priority_test.go 锁住状态栏的排版规则。
//
// 走过两条弯路，这里一次钉死，别再反复：
//
//  1. 最早按「从左到右，装不下就跳过」丢段。丢谁取决于撰写顺序，
//     余额排在「耗 N tok」前面就先被挤掉，用户看到的是「我的余额呢」。
//  2. 改成按 prio 丢段。余额保住了，但模型名、目录、会话名照样会
//     整段消失——用户看到的又变成「我的模型呢、我的路径呢」。
//
// 真正的修法不是「按重要性决定丢谁」，而是**根本不丢**：一行放不下
// 就折到下一行。状态栏多占一两行，换来的是「该有的都在」。这些用例
// 锁的是这个：任意宽度下所有段都能在 statusLine() 里找到。

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
)

// 窄到 72 列，模型名、目录、会话名、余额、ctx 一个都不能少。
func TestStatusKeepsEverySegWhenNarrow(t *testing.T) {
	m := burstTestModel(t)
	m.quotaText = "剩余 12 / 100 Credits"
	m.tokensIn, m.tokensOut = 123456, 45678
	m.promptTok, m.cachedTok = 100000, 90000
	m.cwd = `C:\Users\Z\Desktop\Multi-Agent-Desktop`

	for _, w := range []int{160, 120, 100, 80, 72} {
		m.width = w
		line := m.statusLine()
		for _, want := range []string{
			m.currentAgentName(),
			"Multi-Agent-Desktop",
			"剩余 12 / 100 Credits",
			"ctx",
			"命中",
		} {
			if !strings.Contains(line, want) {
				t.Fatalf("宽 %d 时「%s」不见了，说明还在丢段：\n%s", w, want, line)
			}
		}
	}
}

// 一行装不下就折行，而不是挤成一团或截断。
func TestStatusWrapsInsteadOfTruncating(t *testing.T) {
	m := burstTestModel(t)
	m.width = 72
	m.quotaText = "剩余 12 / 100 Credits"
	m.tokensIn = 123456
	m.promptTok, m.cachedTok = 100000, 93000
	m.cwd = `C:\Users\Z\Desktop\Multi-Agent-Desktop`

	lines := m.statusLines()
	if len(lines) < 2 {
		t.Fatalf("72 列塞不下全部段，应该折成多行，实际 %d 行：%v", len(lines), lines)
	}
	for i, ln := range lines {
		// 每行都要在终端宽度内，否则终端自己折行，行数就对不上了。
		if w := lipgloss.Width(ln); w > m.width {
			t.Fatalf("第 %d 行宽 %d 超过终端 %d 列：%q", i, w, m.width, ln)
		}
		if strings.TrimSpace(ln) == "" {
			t.Fatalf("第 %d 行是空行：%v", i, lines)
		}
	}
}

// 宽屏时状态栏只占一行，不能因为能折行就随便折。
func TestStatusStaysOneLineWhenRoomy(t *testing.T) {
	m := burstTestModel(t)
	m.width = 240
	m.quotaText = "剩余 12 / 100 Credits"
	m.tokensIn = 1000
	m.promptTok, m.cachedTok = 1000, 900

	if n := len(m.statusLines()); n != 1 {
		t.Fatalf("240 列放得下，应该只占一行，实际 %d 行：%v", n, m.statusLines())
	}
}

// 段的相对顺序不因宽度变化而跳：会话名在目录之前，缩窄也一样。
// 位置一跳，眼睛就得重新扫一遍才找得到模型。
func TestSegOrderStable(t *testing.T) {
	m := burstTestModel(t)
	m.cwd = `C:\Users\Z\Desktop\Multi-Agent-Desktop`

	order := func(w int) (int, int) {
		m.width = w
		line := m.statusLine()
		return strings.Index(line, m.currentAgentName()), strings.Index(line, "Multi-Agent-Desktop")
	}
	nw, nd := order(240)
	zw, zd := order(80)
	if nw < 0 || nd < 0 || zw < 0 || zd < 0 {
		t.Fatalf("某宽度下有段不见了：wide=(%d,%d) narrow=(%d,%d)", nw, nd, zw, zd)
	}
	if nw > nd || zw > zd {
		t.Fatalf("会话名应始终在目录之前：wide=(%d,%d) narrow=(%d,%d)", nw, nd, zw, zd)
	}
}

// 告警是最该出现的，任何宽度下都不许消失。
func TestAlertSurvivesAnyWidth(t *testing.T) {
	m := burstTestModel(t)
	m.quotaText = "剩余 12 / 100 Credits"
	m.tokensIn = 123456
	m.promptTok, m.cachedTok = 100000, 90000
	m.crossWriteNotice = "⚠ 别的终端正在写这个会话"

	for _, w := range []int{240, 120, 80, 60} {
		m.width = w
		line := m.statusLine()
		if !strings.Contains(line, "⚠") {
			t.Fatalf("宽 %d 时跨会话写警告消失了：\n%s", w, line)
		}
	}
}

// 快捷键单独一行放在输入框上方，不再和状态挤在同一行。
func TestHintsLiveOnTheirOwnLine(t *testing.T) {
	m := burstTestModel(t)
	m.width = 120

	hint := m.hintLine()
	if hint == "" {
		t.Fatal("快捷键行不该为空")
	}
	if !strings.Contains(hint, "^K 模型") {
		t.Fatalf("快捷键行应有 ^K 模型：%q", hint)
	}
	// 快捷键不能在状态行里重复出现，否则又是两处不一致的老问题。
	if strings.Contains(m.statusLine(), "^K 模型") {
		t.Fatalf("快捷键不该同时出现在状态行：\n%s", m.statusLine())
	}
}

// 快捷键文案只有一处定义：^O 一律叫「详情」，不许一处写「工具」。
func TestHintWordingConsistent(t *testing.T) {
	m := burstTestModel(t)
	m.width = 160
	m.busy = true
	all := m.hintLine() + "\n" + m.statusLine()
	if strings.Contains(all, "^O 工具") {
		t.Fatalf("^O 的文案应统一为「详情」：\n%s", all)
	}
	if !strings.Contains(m.hintLine(), "^O 详情") {
		t.Fatalf("忙碌时应有 ^O 详情：%q", m.hintLine())
	}
}
