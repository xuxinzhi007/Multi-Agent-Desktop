package agent

import (
	"strings"
	"testing"
)

// 群聊回复是公开的，系统提示必须明确约束：不跑工具确认状态、
// 不写本机路径/进程号/文件体积、不把工具输出当答案。
//
// 实测事故：在百人群里被 @ 一句「电脑关机」，回答里贴出了
// agents.json.bak 的 6.06MB、两个后端进程的 PID 与 CPU 占用、绝对路径。
func TestFeishuGroupPromptForbidsLocalDetails(t *testing.T) {
	for _, want := range []string{
		"群里其他人也能看到",
		"直接回答被问到的那件事",
		"不写本机细节",
		"进程 ID",
		"绝对路径",
		"工具输出当答案",
	} {
		if !strings.Contains(feishuPublicPrompt, want) {
			t.Fatalf("群聊公开约束缺 %q：\n%s", want, feishuPublicPrompt)
		}
	}
}

// 被 @ 才接话的群也要应用公开约束——旧实现只在「主动接话」时加，
// 于是 modeMention 的群里照样把本机细节贴出去。
func TestFeishuGroupPromptAppliedInMentionMode(t *testing.T) {
	m := newTestManager(t)
	a := m.CreateInheriting("", "主对话", "工程师")

	sys := loopSystemForTurn(m, a, turnPromptOpts{
		WorkDir:     t.TempDir(),
		Role:        a.Role,
		Text:        "电脑关机",
		FeishuOn:    true,
		FeishuJoin:  false, // 被 @ 才接话
		FeishuGroup: true,
	})
	if !strings.Contains(sys, "不写本机细节") {
		t.Fatalf("被 @ 才接话的群也必须约束输出：\n%s", sys)
	}
}

// 私聊不加这条约束：那是自己的屏幕，不至于要隐藏路径。
func TestFeishuPrivateChatHasNoPublicConstraint(t *testing.T) {
	m := newTestManager(t)
	a := m.CreateInheriting("", "主对话", "工程师")

	sys := loopSystemForTurn(m, a, turnPromptOpts{
		WorkDir:  t.TempDir(),
		Role:     a.Role,
		Text:     "看下这个仓库",
		FeishuOn: true,
	})
	if strings.Contains(sys, "不写本机细节") {
		t.Fatalf("私聊不该被公开约束限制：\n%s", sys)
	}
}

// 非飞书回合（本地 CLI / 桌面）完全不受影响。
func TestNonFeishuTurnUnaffected(t *testing.T) {
	m := newTestManager(t)
	a := m.CreateInheriting("", "主对话", "工程师")

	sys := loopSystemForTurn(m, a, turnPromptOpts{
		WorkDir: t.TempDir(),
		Role:    a.Role,
		Text:    "重构这块",
	})
	if strings.Contains(sys, "群里其他人也能看到") {
		t.Fatalf("非飞书回合不该出现群聊约束：\n%s", sys)
	}
}

// 旧提示里那句「用这台电脑上的工具去做」是泄露的直接诱因，不该再出现。
func TestFeishuPromptNoLongerPushesTools(t *testing.T) {
	got := loopSystemPromptDynamic("/tmp/x", nil, true)
	if strings.Contains(got, "用这台电脑上的工具去做") {
		t.Fatalf("不该再鼓励无条件用工具：\n%s", got)
	}
	if !strings.Contains(got, "飞书") {
		t.Fatalf("仍要说明本轮回合来源：\n%s", got)
	}
}
