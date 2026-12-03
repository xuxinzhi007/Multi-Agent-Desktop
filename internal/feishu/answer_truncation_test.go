package feishu

import (
	"context"
	"strings"
	"testing"
)

// 连接断开时不能把已生成的内容抹掉。
//
// 实测：一条跑了几分钟、已经写出结论的回答，因为长连接抖了一下，
// 卡片被整块重写成「服务已经停了，这一轮没有做完」——
// 用户以为全丢了，实际上只是连接断了。
func TestDropRunKeepsGeneratedContent(t *testing.T) {
	var painted []string
	s := New(Hooks{
		Roster: func() []Named { return []Named{{ID: "a1", Name: "主会话", Status: "running"}} },
		Working: func(_ context.Context, _, _, _, _, _ string) (string, error) {
			return "om_card", nil
		},
		Patch: func(_ context.Context, _, _, _, text, _ string) error {
			painted = append(painted, text)
			return nil
		},
	})
	s.cfg = Config{AppID: "cli", AppSecret: "sec", AgentID: "a1"}
	s.throttleInterval = 0

	run, err := s.reserve("a1", "om_user", "oc", func() {})
	if err != nil {
		t.Fatal(err)
	}
	run.card = "om_card"
	s.addLine("a1", "这是已经跑出来的结论，不能因为断线就没了")

	s.dropRun()

	if len(painted) == 0 {
		t.Fatal("dropRun 应当重绘卡片")
	}
	last := painted[len(painted)-1]
	if !strings.Contains(last, "已经跑出来的结论") {
		t.Fatalf("已生成的内容被抹掉了：\n%s", last)
	}
	// 引用常量而不是抄文案：状态行措辞会调整，测试该守的是「补上了状态」。
	if !strings.Contains(last, droppedLine) {
		t.Fatalf("应当补上断线状态：\n%s", last)
	}
}

// appendStatusLine 是「追加」不是「覆盖」。
func TestAppendStatusLineKeepsBody(t *testing.T) {
	got := appendStatusLine("结论一\n结论二\n", droppedLine)
	if !strings.Contains(got, "结论一") || !strings.Contains(got, "结论二") {
		t.Fatalf("正文丢了：\n%s", got)
	}
	if !strings.HasSuffix(got, droppedLine) {
		t.Fatalf("状态应当在末尾：\n%s", got)
	}
	if strings.Contains(got, "\n\n\n") {
		t.Fatalf("不该留下多余空行：%q", got)
	}
}

func TestAppendStatusLineEmptyBody(t *testing.T) {
	if got := appendStatusLine("", droppedLine); got != droppedLine {
		t.Fatalf("空正文时应当只给状态，实际 %q", got)
	}
}

// 1500 字的回答不该被砍到 600：卡片本身能装 4000 字。
//
// 旧阈值让一条正常长度的回答丢掉 60% 内容，而「展开全文」大多数人不会点，
// 表现为「回答莫名其妙被截断」。
func TestFoldAnswerKeepsTypicalLengthIntact(t *testing.T) {
	text := strings.Repeat("这是一个关于排查问题的完整回答。", 100) // 约 1600 字
	head, folded := foldAnswer(text)
	if folded {
		t.Fatalf("1600 字的回答不该折叠（阈值 %d）：%s", foldThreshold, head)
	}
	if head != text {
		t.Fatal("未折叠时必须原样返回")
	}
}

// 真正超长时才折叠，且头部要留够内容。
func TestFoldAnswerFoldsOnlyVeryLong(t *testing.T) {
	text := strings.Repeat("超长内容。", 1000) // 5000 字
	head, folded := foldAnswer(text)
	if !folded {
		t.Fatalf("5000 字应当折叠（阈值 %d）", foldThreshold)
	}
	if n := len([]rune(strings.TrimSuffix(head, "…"))); n < 1500 {
		t.Fatalf("头部至少要留 1500 字，实际 %d", n)
	}
}

// 已经写出最终答案的轮次，断线不能把它改写成「服务已经停了」。
//
// 实测：回答已经完整显示在卡片上，几秒后变成一句「服务停了，这一轮没有做完」。
// 根因是长连接进入 connecting（正常重连）时也走 dropRun。
func TestFinalizedRunSurvivesDisconnect(t *testing.T) {
	var painted []string
	s := New(Hooks{
		Roster: func() []Named { return []Named{{ID: "a1", Name: "主会话", Status: "running"}} },
		Working: func(_ context.Context, _, _, _, _, _ string) (string, error) {
			return "om_card", nil
		},
		Patch: func(_ context.Context, _, _, _, text, _ string) error {
			painted = append(painted, text)
			return nil
		},
	})
	s.cfg = Config{AppID: "cli", AppSecret: "sec", AgentID: "a1"}
	s.throttleInterval = 0

	run, err := s.reserve("a1", "om_user", "oc", func() {})
	if err != nil {
		t.Fatal(err)
	}
	run.card = "om_card"
	s.addLine("a1", "完整的回答内容")
	// 模拟：最终答案已经画上去、run 已定稿。
	s.mu.Lock()
	run.closed = true
	run.finalized = true
	s.mu.Unlock()

	before := len(painted)
	s.dropRun()

	for _, p := range painted[before:] {
		if strings.Contains(p, droppedLine) {
			t.Fatalf("已定稿的轮次不该被改写成失败：\n%s", p)
		}
	}
}
