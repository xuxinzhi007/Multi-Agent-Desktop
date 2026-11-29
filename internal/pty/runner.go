package pty

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"sync"
	"time"

	"multi-agent-desktop/internal/proc"
	"multi-agent-desktop/internal/workdir"
)

// Result 是一次命令执行的产出。
type Result struct {
	Stdout   string `json:"stdout"`
	Stderr   string `json:"stderr"`
	ExitCode int    `json:"exitCode"`
	TimedOut bool   `json:"timedOut,omitempty"`
	Canceled bool   `json:"canceled,omitempty"`
}

// Runner 在指定工作目录执行命令。
type Runner struct {
	mu      sync.Mutex
	dir     string
	Timeout time.Duration
}

func NewRunner(dir string) *Runner {
	return &Runner{dir: dir}
}

func (r *Runner) SetDir(dir string) {
	r.mu.Lock()
	r.dir = dir
	r.mu.Unlock()
}

func (r *Runner) Dir() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.dir
}

func shellFor() (string, []string) {
	return proc.Shell()
}

// Run 执行一条命令并等待完成。ctx 取消会杀整个进程组。
func (r *Runner) Run(ctx context.Context, command string) Result {
	return r.RunInStream(ctx, r.Dir(), command, nil)
}

// RunIn 在指定目录执行，不改 Runner 记住的目录。
func (r *Runner) RunIn(ctx context.Context, dir, command string) Result {
	return r.RunInStream(ctx, dir, command, nil)
}

// RunInStream 与 RunIn 相同，但命令跑着时会把 stdout/stderr 增量交给 onOutput。
func (r *Runner) RunInStream(ctx context.Context, dir, command string, onOutput func(string)) Result {
	if dir == "" {
		return Result{Stderr: "这个会话还没有文件夹\n", ExitCode: -1}
	}
	if workdir.TooBroad(dir) {
		return Result{Stderr: workdir.RejectReason + "\n", ExitCode: -1}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	timeout := proc.EffectiveTimeout(r.timeout())
	execCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := proc.CommandContext(execCtx, command)
	cmd.Dir = dir
	proc.Setup(cmd)

	var stdout, stderr syncBuffer
	swOut := newLiveWriter(&stdout, onOutput)
	swErr := newLiveWriter(&stderr, onOutput)
	cmd.Stdout = swOut
	cmd.Stderr = swErr
	defer swOut.Flush()
	defer swErr.Flush()

	err := cmd.Run()
	if st := execCtx.Err(); st != nil {
		out, errOut := stdout.String(), stderr.String()
		if errors.Is(st, context.DeadlineExceeded) {
			return Result{Stdout: out, Stderr: "超时\n" + errOut, TimedOut: true}
		}
		return Result{Stdout: out, Stderr: "已停止\n" + errOut, Canceled: true}
	}
	code := 0
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		} else {
			code = -1
			fmt.Fprintf(&stderr, "\n[exec] %v", err)
		}
	}

	return Result{Stdout: stdout.String(), Stderr: stderr.String(), ExitCode: code}
}

func (r *Runner) timeout() time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.Timeout
}

// syncBuffer 是给同一命令的 stdout/stderr 用的并发安全缓冲。
type syncBuffer struct {
	mu sync.Mutex
	b  []byte
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.b = append(s.b, p...)
	return len(p), nil
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return string(s.b)
}

// liveWriter 一边写入完整缓冲，一边按行（或满 1KB）把增量交给界面。
type liveWriter struct {
	mu      sync.Mutex
	buf     *syncBuffer
	emit    func(string)
	pending []byte
}

func newLiveWriter(buf *syncBuffer, emit func(string)) *liveWriter {
	return &liveWriter{buf: buf, emit: emit}
}

func (w *liveWriter) Write(p []byte) (int, error) {
	n, err := w.buf.Write(p)
	if w.emit == nil || n == 0 {
		return n, err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.pending = append(w.pending, p[:n]...)
	w.flushLocked(false)
	return n, err
}

func (w *liveWriter) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.flushLocked(true)
}

func (w *liveWriter) flushLocked(all bool) {
	if w.emit == nil || len(w.pending) == 0 {
		return
	}
	if !all {
		i := bytes.LastIndexByte(w.pending, '\n')
		if i < 0 && len(w.pending) < 1024 {
			return
		}
		if i >= 0 {
			w.emit(string(w.pending[:i+1]))
			w.pending = append([]byte(nil), w.pending[i+1:]...)
			return
		}
	}
	w.emit(string(w.pending))
	w.pending = nil
}
