package main

import (
	"strings"
	"testing"
	"time"

	"multi-agent-desktop/internal/agent"
	"multi-agent-desktop/internal/llm"
)

// /tasks 在空闲时要如实说明，不要装作有任务在跑。
func TestCmdTasksSaysIdleWhenNothingRunning(t *testing.T) {
	mgr := agent.NewManager(llm.Config{}, func(string, any) {})
	t.Cleanup(mgr.Shutdown)

	m := readyCLIModel(t, mgr, testWorkDir(t))
	got := m.cmdTasks()
	if !strings.Contains(got, "没有在跑的任务") {
		t.Fatalf("空闲时应当如实说明：%s", got)
	}
}

// 状态要翻成人话，不要甩枚举值。
func TestStatusTextIsHumanReadable(t *testing.T) {
	cases := map[agent.Status]string{
		agent.StatusRunning: "运行中",
		agent.StatusQueued:  "排队中",
		agent.StatusBlocked: "等你处理",
		agent.StatusError:   "出错",
		agent.StatusIdle:    "空闲",
	}
	for st, want := range cases {
		if got := statusText(st); got != want {
			t.Errorf("statusText(%q) = %q, want %q", st, got, want)
		}
	}
}

// /tasks 要出现在指令表里，否则用户不知道它存在。
func TestTasksCommandIsRegistered(t *testing.T) {
	found := false
	for _, c := range cliSlashCommands() {
		if c.Name == "/tasks" {
			found = true
			if strings.TrimSpace(c.Hint) == "" {
				t.Fatal("/tasks 缺少提示文案")
			}
		}
	}
	if !found {
		t.Fatal("/tasks 没有注册到指令表")
	}
}

// 耗时要能算出来：运行中显示时长，空闲不显示。
func TestTaskElapsed(t *testing.T) {
	if got := taskElapsed(&agent.Agent{Status: agent.StatusIdle}); got != "" {
		t.Errorf("空闲不该有时长，实际 %q", got)
	}
	if got := taskElapsed(&agent.Agent{Status: agent.StatusRunning}); got != "" {
		t.Errorf("没有 StartedAt 时不该编一个时长，实际 %q", got)
	}
	started := time.Now().Add(-90 * time.Second).Unix()
	got := taskElapsed(&agent.Agent{Status: agent.StatusRunning, StartedAt: started})
	if !strings.HasPrefix(got, "1m") {
		t.Errorf("跑了 90 秒应当显示 1m30s 一类，实际 %q", got)
	}
}
