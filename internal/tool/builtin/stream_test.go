package builtin

import (
	"context"
	"encoding/json"
	"runtime"
	"strings"
	"testing"
	"time"

	"multi-agent-desktop/internal/tool"
)

func TestBashDefaultHasNoTimeoutCap(t *testing.T) {
	b := &Bash{WorkDir: tmpDir(t)}
	// 默认不再套 60 秒硬上限：一条超过 1 秒的命令应正常跑完。
	cmd := `sleep 1; echo done`
	if runtime.GOOS == "windows" {
		cmd = "Start-Sleep -Seconds 1; Write-Output done"
	}
	start := time.Now()
	res := b.Execute(context.Background(), json.RawMessage(commandJSON(t, cmd)))
	if res.Status != tool.StatusOK {
		t.Fatalf("status=%q content=%q", res.Status, res.Content)
	}
	if !strings.Contains(res.Content, "done") {
		t.Fatalf("content=%q", res.Content)
	}
	if elapsed := time.Since(start); elapsed < 900*time.Millisecond {
		t.Fatalf("命令太快结束（%v），测试本身不可靠", elapsed)
	}
}

func TestBashOptionalTimeoutStillLabeledTimeout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("进程组语义不同")
	}
	b := &Bash{WorkDir: tmpDir(t)}
	res := b.Execute(context.Background(), json.RawMessage(`{"command":"sleep 30","timeout_ms":200}`))
	if res.Status != tool.StatusTimeout {
		t.Fatalf("status=%q want timeout", res.Status)
	}
	if !strings.Contains(res.Content, "超时") || strings.Contains(res.Content, "已停止") {
		t.Fatalf("content=%q", res.Content)
	}
}

func TestBashStreamsOutputWhileRunning(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("用 POSIX 分段输出验证流式")
	}
	b := &Bash{WorkDir: tmpDir(t)}
	var chunks []string
	ctx := tool.WithOutputStream(context.Background(), func(chunk string) {
		chunks = append(chunks, chunk)
	})
	cmd := "printf 'one\\n'; sleep 0.2; printf 'two\\n'"
	res := b.Execute(ctx, json.RawMessage(commandJSON(t, cmd)))
	if res.Status != tool.StatusOK {
		t.Fatalf("status=%q content=%q", res.Status, res.Content)
	}
	got := strings.Join(chunks, "")
	if !strings.Contains(got, "one") || !strings.Contains(got, "two") {
		t.Fatalf("流式输出不完整：%q", got)
	}
	if len(chunks) < 2 {
		t.Fatalf("应当至少分两段推送，得到 %d 段：%q", len(chunks), chunks)
	}
}
