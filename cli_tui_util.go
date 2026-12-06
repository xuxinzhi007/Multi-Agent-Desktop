package main

// cli_tui_util.go 是路径、模型名和时长等展示用小函数。

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/mattn/go-runewidth"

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

// elidePath 从左边省略路径，只在前面加一个「…」。
//
// 跟 shortPath 那边从右边切正好相反：路径的尾部（项目名、子目录）才是人
// 认路靠的东西，头部往往是 D:\Users\...\tmp 这类完全一样的前缀。切尾巴
// 等于把唯一有信息量的那段切掉，屏幕上剩下几十个字符全在说“这是 D 盘”。
func elidePath(p string, maxCols int) string {
	return elideLeft(displayPath(p), maxCols)
}

// elideLeft 保留尾部、丢掉头部，用「…」开头。
//
// 给路径这类「越靠后越具体」的字符串用。跟 FitWidth（切尾巴）相反：
// 命令行、工具参数这种一行几十字的输入，用户要看的是最后那段。
func elideLeft(s string, maxCols int) string {
	if maxCols <= 0 {
		return ""
	}
	if runewidth.StringWidth(s) <= maxCols {
		return s
	}
	if maxCols <= 1 {
		return "…"
	}
	budget := maxCols - 1 // 给开头的「…」留一格
	runes := []rune(s)
	tail := make([]rune, 0, len(runes))
	used := 0
	for i := len(runes) - 1; i >= 0; i-- {
		w := runewidth.RuneWidth(runes[i])
		if used+w > budget {
			break
		}
		used += w
		tail = append(tail, runes[i])
	}
	for l, r := 0, len(tail)-1; l < r; l, r = l+1, r-1 {
		tail[l], tail[r] = tail[r], tail[l]
	}
	return "…" + string(tail)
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

// anyToInt64 与 anyToInt 同理，只是保留 int64。
//
// 单独一个函数是因为时间戳字段（At / CreatedAt）存的是 int64 毫秒：
// 用 anyToInt 会在 32 位平台上截断。跨进程链路里这些值反序列化后
// 是 float64，直接写 `.(int64)` 会断言失败并静默归零。
func anyToInt64(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int:
		return int64(n)
	case float64:
		return int64(n)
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
