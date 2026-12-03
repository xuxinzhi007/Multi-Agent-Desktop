package feishu

import (
	"strings"
	"testing"
)

func TestSanitizeKeepsPathsAndPID(t *testing.T) {
	in := "日志在 /Users/xuxinzhi/Documents/gowork/data-service/app.log ，进程 PID 12345"
	got := sanitize(in)
	if got != in {
		t.Fatalf("内部排障要保留原文：%q", got)
	}
	if strings.Contains(got, "<本机路径>") || strings.Contains(got, "进程号已隐藏") {
		t.Fatalf("不该再打占位符：%s", got)
	}
}
