package main

// cli_tui_util.go 是路径、模型名和时长等展示用小函数。

import (
	"fmt"
	"os"
	"strings"
	"time"

	"multi-agent-desktop/internal/clitui"
)

func shortModel(s string) string {
	if i := strings.LastIndex(s, "/"); i >= 0 {
		s = s[i+1:]
	}
	s = strings.TrimSuffix(s, ".gguf")
	if s == "" {
		return "默认模型"
	}
	return fitWidth(s, 28)
}

func shortPath(p string) string {
	return fitWidth(displayPath(p), 40)
}

// displayPath 把家目录收成 ~，不截断。状态栏要能看清当前目录。
func displayPath(p string) string {
	if p == "" {
		return "."
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" && strings.HasPrefix(p, home) {
		p = "~" + strings.TrimPrefix(p, home)
	}
	return p
}

func fitWidth(s string, maxCols int) string {
	return clitui.FitWidth(s, maxCols)
}

func renderDiff(diff string, width, maxLines int) string {
	return clitui.RenderDiffBlock(diff, width, maxLines, clitui.DefaultTheme())
}

// anyToInt 把事件负载里的数字（int 或 JSON 反序列化后的 float64）转成 int。
func anyToInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	}
	return 0
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return strings.TrimSpace(s[:i])
	}
	return s
}

func humanDuration(d time.Duration) string {
	if d <= 0 {
		return "0s"
	}
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	if d < time.Minute {
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
}
