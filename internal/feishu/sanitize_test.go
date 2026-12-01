package feishu

import (
	"strings"
	"testing"
)

func TestSanitizeStripsWindowsPaths(t *testing.T) {
	got := sanitize("结果是 C:\\Users\\张三\\app.log 里出错")
	if strings.Contains(got, "C:\\Users") || strings.Contains(got, "app.log") {
		t.Fatalf("路径没抹掉：%s", got)
	}
	if !strings.Contains(got, redactPath) {
		t.Fatalf("应换成占位符：%s", got)
	}
}

func TestSanitizeStripsUnixPaths(t *testing.T) {
	got := sanitize("日志在 /var/log/app.log 和 /home/alice/x")
	if strings.Contains(got, "/var/log") || strings.Contains(got, "/home/alice") {
		t.Fatalf("路径没抹掉：%s", got)
	}
	if !strings.Contains(got, redactPath) {
		t.Fatalf("应换成占位符：%s", got)
	}
}

func TestSanitizeStripsPID(t *testing.T) {
	got := sanitize("进程 PID 12345 占用高")
	if strings.Contains(got, "12345") {
		t.Fatalf("PID 没抹掉：%s", got)
	}
	if !strings.Contains(got, redactPID) {
		t.Fatalf("应换成占位符：%s", got)
	}
}

// 斜杠命令和普通数字不能被误伤。
func TestSanitizeKeepsNormalText(t *testing.T) {
	got := sanitize("正常回答：用 /status 看状态，版本号 3.14")
	if !strings.Contains(got, "/status") || !strings.Contains(got, "3.14") {
		t.Fatalf("误伤正常内容：%s", got)
	}
}

// 替换是幂等的：占位符不会再被命中。
func TestSanitizeIsIdempotent(t *testing.T) {
	once := sanitize("C:\\Users\\a 和 /var/log")
	twice := sanitize(once)
	if once != twice {
		t.Fatalf("第二次脱敏变了：%q -> %q", once, twice)
	}
}
