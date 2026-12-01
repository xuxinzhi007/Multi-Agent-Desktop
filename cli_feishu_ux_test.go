package main

import (
	"strings"
	"testing"

	"multi-agent-desktop/internal/config"
)

// /feishu 输错子命令时要把可选值列清楚，而不是只丢一句「用法」。
func TestFeishuUsageListsSubcommands(t *testing.T) {
	got := feishuUsage("stat")
	for _, want := range []string{"stat", "inbox", "status", "login", "logout"} {
		if !strings.Contains(got, want) {
			t.Fatalf("提示里缺 %q：\n%s", want, got)
		}
	}
}

// status 输出要有结构：一行一项，不要堆成一段。
func TestFeishuStatusIsStructured(t *testing.T) {
	cliSettings = &config.Store{}
	got := feishuStatusText()
	if !strings.Contains(got, "还没有配置飞书应用") {
		t.Fatalf("没配置时要说清楚下一步：\n%s", got)
	}
	for _, want := range []string{"App ID", "FEISHU_APP_ID"} {
		if !strings.Contains(got, want) {
			t.Fatalf("缺 %q：\n%s", want, got)
		}
	}
}

// 剩余时间要说得出来，不能只给一个时间戳。
func TestHumanLeft(t *testing.T) {
	cases := map[int64]string{
		30:     "30 秒",
		300:    "5 分钟",
		7200:   "2 小时",
		172800: "2 天",
		0:      "已过期",
		-100:   "已过期",
	}
	for sec, want := range cases {
		if got := humanLeft(sec); got != want {
			t.Fatalf("humanLeft(%d)=%q，期望 %q", sec, got, want)
		}
	}
}
