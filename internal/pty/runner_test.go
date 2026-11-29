package pty

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"multi-agent-desktop/internal/proc"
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

func TestShellDoesNotReadLoginFiles(t *testing.T) {
	_, args := shellFor()
	if len(args) == 0 {
		t.Fatal("no shell args")
	}
	if runtime.GOOS == "windows" {
		if args[0] != "-NoProfile" {
			t.Fatalf("args = %q, want -NoProfile", args)
		}
		return
	}
	flag := args[0]
	if strings.Contains(flag, "l") {
		t.Fatalf("shell flag %q is a login shell", flag)
	}
}

func TestRunRejectsHome(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	res := NewRunner(home).Run(context.Background(), "echo should-not-run")
	if res.ExitCode == 0 || strings.Contains(res.Stdout, "should-not-run") {
		t.Fatalf("command ran in home: %+v", res)
	}
	if !strings.Contains(res.Stderr, "工作目录") {
		t.Fatalf("stderr = %q", res.Stderr)
	}
}

func TestRunExitCode(t *testing.T) {
	cmd := "exit 3"
	if runtime.GOOS == "windows" {
		cmd = "exit 3"
	}
	res := NewRunner(t.TempDir()).Run(context.Background(), cmd)
	if res.ExitCode != 3 {
		t.Fatalf("exit = %d, stderr %q", res.ExitCode, res.Stderr)
	}
}

func TestRunInDeadlineKillsProcessAndLabelsTimeout(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	cmd := "sleep 30 & sleep 30"
	if runtime.GOOS == "windows" {
		cmd = "Start-Process -NoNewWindow powershell -ArgumentList '-NoProfile','-NonInteractive','-Command','Start-Sleep -Seconds 30'; Start-Sleep -Seconds 30"
	}
	res := NewRunner(dir).RunIn(ctx, dir, cmd)
	if time.Since(start) > 5*time.Second {
		t.Fatalf("超时没有杀掉进程组，耗时 %v", time.Since(start))
	}
	if !res.TimedOut || res.Canceled {
		t.Fatalf("timedOut=%v canceled=%v exit=%d, want timeout", res.TimedOut, res.Canceled, res.ExitCode)
	}
	if !strings.Contains(res.Stderr, "超时") || strings.Contains(res.Stderr, "已停止") {
		t.Fatalf("stderr = %q, want 超时", res.Stderr)
	}
}

func TestRunInCancelIsNotTimeout(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(80 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	res := NewRunner(dir).RunIn(ctx, dir, sleepCmd(30*time.Second))
	if time.Since(start) > 5*time.Second {
		t.Fatalf("取消没有杀掉进程，耗时 %v", time.Since(start))
	}
	if !res.Canceled || res.TimedOut {
		t.Fatalf("canceled=%v timedOut=%v exit=%d, want canceled", res.Canceled, res.TimedOut, res.ExitCode)
	}
	if !strings.Contains(res.Stderr, "已停止") || strings.Contains(res.Stderr, "超时") {
		t.Fatalf("stderr = %q, want 已停止", res.Stderr)
	}
}

func TestRunDefaultTimeoutKillsHungCommand(t *testing.T) {
	prev := proc.SetDefaultTimeout(250 * time.Millisecond)
	t.Cleanup(func() { proc.SetDefaultTimeout(prev) })
	dir := t.TempDir()
	start := time.Now()
	res := NewRunner(dir).RunIn(context.Background(), dir, sleepCmd(30*time.Second))
	if time.Since(start) > 5*time.Second {
		t.Fatalf("默认超时没有生效，耗时 %v", time.Since(start))
	}
	if !res.TimedOut || res.Canceled {
		t.Fatalf("timedOut=%v canceled=%v, want timeout", res.TimedOut, res.Canceled)
	}
	if !strings.Contains(res.Stderr, "超时") {
		t.Fatalf("stderr = %q", res.Stderr)
	}
}

func TestRunInStreamEmitsChunksWhileRunning(t *testing.T) {
	dir := t.TempDir()
	var mu sync.Mutex
	var chunks []string
	cmd := "printf 'one\\n'; " + sleepCmd(200*time.Millisecond) + "; printf 'two\\n'"
	if runtime.GOOS == "windows" {
		cmd = "Write-Output 'one'; " + sleepCmd(200*time.Millisecond) + "; Write-Output 'two'"
	}
	res := NewRunner(dir).RunInStream(context.Background(), dir, cmd, func(chunk string) {
		mu.Lock()
		chunks = append(chunks, chunk)
		mu.Unlock()
	})
	if res.ExitCode != 0 || res.TimedOut || res.Canceled {
		t.Fatalf("result = %+v", res)
	}
	mu.Lock()
	got := strings.Join(chunks, "")
	n := len(chunks)
	mu.Unlock()
	if !strings.Contains(got, "one") || !strings.Contains(got, "two") {
		t.Fatalf("流式输出不完整：%q (final stdout=%q)", got, res.Stdout)
	}
	if n < 2 {
		t.Fatalf("应当至少分两段推送，得到 %d 段：%q", n, chunks)
	}
}

func TestRunTimeoutKeepsOutputSoFar(t *testing.T) {
	dir := t.TempDir()
	r := NewRunner(dir)
	r.Timeout = 400 * time.Millisecond
	cmd := "printf 'hello-before-timeout\\n'; " + sleepCmd(30*time.Second)
	if runtime.GOOS == "windows" {
		cmd = "Write-Output 'hello-before-timeout'; " + sleepCmd(30*time.Second)
	}
	res := r.RunIn(context.Background(), dir, cmd)
	if !res.TimedOut {
		t.Fatalf("result = %+v", res)
	}
	if !strings.Contains(res.Stdout, "hello-before-timeout") && !strings.Contains(res.Stderr, "hello-before-timeout") {
		t.Fatalf("应当保留超时前的输出：stdout=%q stderr=%q", res.Stdout, res.Stderr)
	}
	if !strings.Contains(res.Stderr, "超时") {
		t.Fatalf("stderr = %q", res.Stderr)
	}
}
