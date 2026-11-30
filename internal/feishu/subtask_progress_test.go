package feishu

import (
	"context"
	"strings"
	"testing"
)

// 子任务进度要写进父会话那张卡：之前飞书只看得到「派给 2 个子任务」，
// 之后卡片一直停在「正在处理」，用户不知道子任务是活着还是卡住。
func TestNoteSubtaskRendersProgressIntoParentCard(t *testing.T) {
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
	// 关掉节流：测试要看到每一次重绘，不等合并。
	s.throttleInterval = 0
	run, err := s.reserve("a1", "om_user", "oc", func() {})
	if err != nil {
		t.Fatal(err)
	}
	run.card = "om_card"

	s.NoteSubtask(map[string]any{
		"parentId": "a1",
		"batchId":  "b1",
		"phase":    "batch_start",
		"items": []any{
			map[string]any{"childId": "c1", "name": "选手A", "mode": "read"},
			map[string]any{"childId": "c2", "name": "选手B", "mode": "write"},
		},
	})
	s.NoteSubtask(map[string]any{
		"parentId": "a1", "batchId": "b1", "phase": "step", "childId": "c1", "tool": "read_file",
	})
	s.NoteSubtask(map[string]any{
		"parentId": "a1", "batchId": "b1", "phase": "child_done", "childId": "c1", "status": "ok",
	})

	if len(painted) == 0 {
		t.Fatal("子任务事件应当触发卡片重绘")
	}
	last := painted[len(painted)-1]
	for _, want := range []string{"选手A", "选手B", "✅", "⏳"} {
		if !strings.Contains(last, want) {
			t.Fatalf("卡片应当显示子任务进度，缺 %q：\n%s", want, last)
		}
	}
	// 子任务用短工具词，不铺原始工具名。
	if strings.Contains(last, "read_file") {
		t.Fatalf("子任务状态行不该出现原始工具名：\n%s", last)
	}
}

// 没有派活时不要往卡片里塞空块。
func TestNoteSubtaskIgnoresUnknownParent(t *testing.T) {
	s := New(Hooks{})
	// 不该 panic，也不该产生任何输出。
	s.NoteSubtask(map[string]any{"parentId": "nobody", "batchId": "b", "phase": "batch_start"})
}

// /agents 在飞书里是「子任务还在不在跑」的唯一入口。
func TestAgentsLineListsChildren(t *testing.T) {
	s := New(Hooks{
		Roster: func() []Named { return []Named{{ID: "a1", Name: "主会话"}} },
		Children: func(id string) []Named {
			if id != "a1" {
				return nil
			}
			return []Named{{ID: "c1", Name: "选手A", Status: "running"}}
		},
	})
	s.cfg = Config{AgentID: "a1"}
	got := s.agentsLine("oc")
	if !strings.Contains(got, "选手A") {
		t.Fatalf("/agents 应当列出子任务：%s", got)
	}
}

func TestAgentsLineEmpty(t *testing.T) {
	s := New(Hooks{
		Roster:   func() []Named { return []Named{{ID: "a1", Name: "主会话"}} },
		Children: func(string) []Named { return nil },
	})
	s.cfg = Config{AgentID: "a1"}
	if got := s.agentsLine("oc"); !strings.Contains(got, "没有派子任务") {
		t.Fatalf("没有子任务时应当如实说明：%s", got)
	}
}

// /mode 不带参数只报当前档；带参数才切，且只认全名。
func TestModeLineReportsAndSwitches(t *testing.T) {
	cur := "auto"
	s := New(Hooks{
		Roster: func() []Named { return []Named{{ID: "a1", Name: "主会话"}} },
		Mode:   func(string) string { return cur },
		SetMode: func(_ string, m string) (bool, string) {
			switch m {
			case "ask", "auto", "full", "readonly", "plan":
				cur = m
				return true, m
			}
			return false, ""
		},
	})
	s.cfg = Config{AgentID: "a1"}

	if got := s.modeLine("oc", ""); !strings.Contains(got, "auto") {
		t.Fatalf("不带参数应当报当前档：%s", got)
	}
	if got := s.modeLine("oc", "full"); !strings.Contains(got, "full") {
		t.Fatalf("应当切到 full：%s", got)
	}
	if got := s.modeLine("oc", "2"); !strings.Contains(got, "没有") {
		t.Fatalf("序号不该被接受，飞书里对应错就是授予了更宽的权限：%s", got)
	}
}

// /context 回一行可读的占用。
func TestContextLineUsesHook(t *testing.T) {
	s := New(Hooks{
		Roster:  func() []Named { return []Named{{ID: "a1", Name: "主会话"}} },
		Context: func(string) string { return "上下文 5k/131k tok（4%）" },
	})
	s.cfg = Config{AgentID: "a1"}
	if got := s.contextLine("oc"); !strings.Contains(got, "131k") {
		t.Fatalf("/context 应当回占用：%s", got)
	}
}

// 帮助里要列出新命令，否则用户不知道 /agents 存在。
func TestCommandHelpMentionsNewCommands(t *testing.T) {
	for _, want := range []string{"/agents", "/context", "/mode"} {
		if !strings.Contains(commandHelp, want) {
			t.Fatalf("帮助里缺 %s：\n%s", want, commandHelp)
		}
	}
}
