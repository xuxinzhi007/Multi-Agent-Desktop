package main

// cli_background_line_test.go 覆盖「主循环收尾、子任务还在跑」那一行提示。
//
// 背景：以前 activityLine 只在 m.busy 时画。子任务是在主循环里派出去的，
// 主循环一收尾 m.busy 就变 false，而子任务还在跑——这时候整屏和真的停下来
// 一模一样：转圈没了、计时没了、输入框能打字，实际上后台还在烧 token。
// 用户看到的就是「一片空白，以为它不干了」。

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
)

// 没有子任务时不能凭空多一行。
func TestBackgroundLineEmptyWithoutSubAgents(t *testing.T) {
	m := burstTestModel(t)
	if got := m.backgroundLine(); got != "" {
		t.Fatalf("没有在跑的子任务时不该有背景行：%q", got)
	}
}

// 子任务在跑、主循环已收尾 → 要有一行说清楚是谁在跑。
func TestBackgroundLineShowsRunningSubAgent(t *testing.T) {
	m := burstTestModel(t)
	m.cells = append(m.cells, transcriptCell{
		kind: cellSubAgent, callID: "b1", done: false, started: time.Now(),
		subAgents: []subAgentItem{{
			ChildID: "c1", Name: "查缓存", Status: "running", Activity: "正在读 markdown.go",
		}},
	})
	line := m.backgroundLine()
	if line == "" {
		t.Fatal("子任务在跑，应该有背景行")
	}
	plain := stripANSIForTest(line)
	for _, want := range []string{"后台还有 1 个子任务在跑", "查缓存", "正在读 markdown.go"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("背景行缺 %q：%q", want, plain)
		}
	}
	if w := lipgloss.Width(line); w > m.width {
		t.Fatalf("背景行超宽：%d > %d", w, m.width)
	}
}

// 子任务全结束（外层 cell done）→ 背景行必须消失，否则永远挂在那儿。
func TestBackgroundLineClearsWhenBatchDone(t *testing.T) {
	m := burstTestModel(t)
	m.cells = append(m.cells, transcriptCell{
		kind: cellSubAgent, callID: "b1", done: true, started: time.Now(),
		subAgents: []subAgentItem{{ChildID: "c1", Name: "查缓存", Status: "ok"}},
	})
	if got := m.backgroundLine(); got != "" {
		t.Fatalf("批次已结束，不该再有背景行：%q", got)
	}
}

// 内层状态已经落定、外层 cell 还没 done：这是汇总中的余量，也不该报在跑。
func TestBackgroundLineIgnoresFinishedItems(t *testing.T) {
	m := burstTestModel(t)
	m.cells = append(m.cells, transcriptCell{
		kind: cellSubAgent, callID: "b1", done: false, started: time.Now(),
		subAgents: []subAgentItem{
			{ChildID: "c1", Name: "甲", Status: "ok"},
			{ChildID: "c2", Name: "乙", Status: "error"},
		},
	})
	if got := m.backgroundLine(); got != "" {
		t.Fatalf("子项都结束了，不该再报在跑：%q", got)
	}
}

// 多个子任务时只报数量，首个名字当代表，不把整排名字铺在状态区。
func TestBackgroundLineCountsAllRunning(t *testing.T) {
	m := burstTestModel(t)
	m.cells = append(m.cells, transcriptCell{
		kind: cellSubAgent, callID: "b1", done: false, started: time.Now(),
		subAgents: []subAgentItem{
			{ChildID: "c1", Name: "甲", Status: "running"},
			{ChildID: "c2", Name: "乙", Status: "running"},
			{ChildID: "c3", Name: "丙", Status: "ok"},
		},
	})
	plain := stripANSIForTest(m.backgroundLine())
	if !strings.Contains(plain, "后台还有 2 个子任务在跑") {
		t.Fatalf("只该数还在跑的：%q", plain)
	}
	if strings.Contains(plain, "丙") {
		t.Fatalf("已结束的子任务不该出现在提示里：%q", plain)
	}
}

// busy 时画的是 activityLine（转圈 + 计时），不能两行一起出。
func TestViewDoesNotShowBackgroundLineWhileBusy(t *testing.T) {
	m := burstTestModel(t)
	m.busy = true
	m.cells = append(m.cells, transcriptCell{
		kind: cellSubAgent, callID: "b1", done: false, started: time.Now(),
		subAgents: []subAgentItem{{ChildID: "c1", Name: "查缓存", Status: "running"}},
	})
	m.layout()
	plain := stripANSIForTest(m.View())
	if strings.Contains(plain, "后台还有") {
		t.Fatal("忙的时候有 activityLine，不该再叠一行背景提示")
	}
}

// 主循环收尾、子任务还在跑 → 整屏里必须出现那行提示。
func TestViewShowsBackgroundLineWhenIdle(t *testing.T) {
	m := burstTestModel(t)
	m.busy = false
	m.cells = append(m.cells, transcriptCell{
		kind: cellSubAgent, callID: "b1", done: false, started: time.Now(),
		subAgents: []subAgentItem{{ChildID: "c1", Name: "查缓存", Status: "running"}},
	})
	m.layout()
	plain := stripANSIForTest(m.View())
	if !strings.Contains(plain, "后台还有") || !strings.Contains(plain, "查缓存") {
		t.Fatalf("空闲但有子任务在跑时，整屏该出现背景提示：%q", plain)
	}
}

// stripANSIForTest 去掉 CSI 序列，只为断言里看得见字。
func stripANSIForTest(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '[' {
			i += 2
			for i < len(s) && !(s[i] >= '@' && s[i] <= '~') {
				i++
			}
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
