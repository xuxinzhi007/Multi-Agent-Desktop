package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"multi-agent-desktop/internal/proc"
	"multi-agent-desktop/internal/tool"
)

func sleepCmd(d time.Duration) string {
	ms := d.Milliseconds()
	if ms < 1 {
		ms = 1
	}
	if runtime.GOOS == "windows" {
		return fmt.Sprintf("Start-Sleep -Milliseconds %d", ms)
	}
	return fmt.Sprintf("sleep %g", float64(ms)/1000)
}

func TestBashDefaultTimeoutKillsHungCommand(t *testing.T) {
	prev := proc.SetDefaultTimeout(250 * time.Millisecond)
	t.Cleanup(func() { proc.SetDefaultTimeout(prev) })

	b := &Bash{WorkDir: tmpDir(t)}
	start := time.Now()
	res := b.Execute(context.Background(), json.RawMessage(commandJSON(t, sleepCmd(30*time.Second))))
	elapsed := time.Since(start)
	if res.Status != tool.StatusTimeout {
		t.Fatalf("status=%q content=%q, want timeout", res.Status, res.Content)
	}
	if !strings.Contains(res.Content, "超时") || strings.Contains(res.Content, "已停止") {
		t.Fatalf("content=%q", res.Content)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("默认超时没有杀掉进程，耗时 %v", elapsed)
	}
}

func TestBashOptionalTimeoutStillLabeledTimeout(t *testing.T) {
	b := &Bash{WorkDir: tmpDir(t)}
	cmd := sleepCmd(30 * time.Second)
	res := b.Execute(context.Background(), json.RawMessage(fmt.Sprintf(`{"command":%q,"timeout_ms":200}`, cmd)))
	if res.Status != tool.StatusTimeout {
		t.Fatalf("status=%q want timeout, content=%q", res.Status, res.Content)
	}
	if !strings.Contains(res.Content, "超时") || strings.Contains(res.Content, "已停止") {
		t.Fatalf("content=%q", res.Content)
	}
}

func TestBashTimeoutKeepsOutputSoFar(t *testing.T) {
	b := &Bash{WorkDir: tmpDir(t)}
	cmd := `printf 'hello-before-timeout\n'; ` + sleepCmd(30*time.Second)
	if runtime.GOOS == "windows" {
		cmd = `Write-Output 'hello-before-timeout'; ` + sleepCmd(30*time.Second)
	}
	res := b.Execute(context.Background(), json.RawMessage(fmt.Sprintf(`{"command":%q,"timeout_ms":400}`, cmd)))
	if res.Status != tool.StatusTimeout {
		t.Fatalf("status=%q content=%q", res.Status, res.Content)
	}
	if !strings.Contains(res.Content, "超时") || !strings.Contains(res.Content, "hello-before-timeout") {
		t.Fatalf("应当同时给出超时说明和已有输出：%q", res.Content)
	}
}

func TestBashStreamsOutputWhileRunning(t *testing.T) {
	b := &Bash{WorkDir: tmpDir(t)}
	var chunks []string
	ctx := tool.WithOutputStream(context.Background(), func(chunk string) {
		chunks = append(chunks, chunk)
	})
	cmd := "printf 'one\\n'; " + sleepCmd(200*time.Millisecond) + "; printf 'two\\n'"
	if runtime.GOOS == "windows" {
		cmd = "Write-Output 'one'; " + sleepCmd(200*time.Millisecond) + "; Write-Output 'two'"
	}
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

func TestBashTimeoutKillsTrackedProcess(t *testing.T) {
	dir := tmpDir(t)
	pidFile := dir + string(os.PathSeparator) + "pid.txt"
	var cmd string
	if runtime.GOOS == "windows" {
		cmd = fmt.Sprintf(`$PID | Set-Content -Path %q; Start-Sleep -Seconds 30`, pidFile)
	} else {
		cmd = fmt.Sprintf(`echo $$ > %q; sleep 30`, pidFile)
	}
	b := &Bash{WorkDir: dir}
	res := b.Execute(context.Background(), json.RawMessage(fmt.Sprintf(`{"command":%q,"timeout_ms":400}`, cmd)))
	if res.Status != tool.StatusTimeout {
		t.Fatalf("status=%q content=%q", res.Status, res.Content)
	}
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("命令应在超时前写下 pid：%v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 {
		t.Fatalf("pid 文件内容无效：%q", raw)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !processAlive(pid) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("超时后进程 %d 仍在运行", pid)
}

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	if runtime.GOOS == "windows" {
		out, err := exec.Command("tasklist", "/FI", fmt.Sprintf("PID eq %d", pid), "/NH").Output()
		if err != nil {
			return false
		}
		s := string(out)
		return strings.Contains(s, strconv.Itoa(pid))
	}
	return exec.Command("kill", "-0", strconv.Itoa(pid)).Run() == nil
}
