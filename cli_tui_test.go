package main

import (
	"strings"
	"testing"
)

func TestQoderLoginErrorPointsAtLogin(t *testing.T) {
	got := friendlyCLIError("qoder: 登录已过期，刷新没有成功。输入 /login 重新授权")
	if !strings.Contains(got, "/login") || strings.Contains(got, "选择已配置好凭证的模型") {
		t.Fatalf("提示应指向重新授权：%s", got)
	}
}

func TestSlashHelpListsCommands(t *testing.T) {
	text := slashHelp(cliSlashCommands())
	for _, name := range []string{"/help", "/new", "/resume", "/status", "/name", "/model", "/stop", "/quit"} {
		if !strings.Contains(text, name) {
			t.Fatalf("help missing %s\n%s", name, text)
		}
	}
}

func TestSplitSlash(t *testing.T) {
	name, arg := splitSlash("/new 前端")
	if name != "/new" || arg != "前端" {
		t.Fatalf("got %q %q", name, arg)
	}
	name, arg = splitSlash("/quit")
	if name != "/quit" || arg != "" {
		t.Fatalf("got %q %q", name, arg)
	}
}
