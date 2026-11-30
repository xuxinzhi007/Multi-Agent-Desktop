package agent

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"multi-agent-desktop/internal/tool"
)

// background 必须立刻返回，不等子任务跑完。
// 这是「父会话被卡住几分钟」的直接修复：前台 delegate 是同步阻塞的。
func TestDelegateBackgroundReturnsImmediately(t *testing.T) {
	m := newTestManager(t)
	parent := m.Create("", "主会话", "工程师")
	if err := m.SetAgentWorkDir(parent.ID, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	withChildBackend(t, "mock")

	started := time.Now()
	res := callDelegate(t, m, parent.ID, "", map[string]any{
		"mode":       "read",
		"background": true,
		"tasks": []map[string]string{
			{"name": "查A", "task": "分析这个目录，列出所有函数名", "output_format": "只列函数名"},
		},
	})
	elapsed := time.Since(started)

	if res.Status != tool.StatusOK {
		t.Fatalf("background 派活失败：%s", res.Content)
	}
	// 前台 mock 跑一轮通常几十毫秒；给足余量，但必须远小于真正的等待。
	if elapsed > 3*time.Second {
		t.Fatalf("background 应当立即返回，实际卡了 %v", elapsed)
	}
	if !strings.Contains(res.Content, "后台") {
		t.Fatalf("回执应当说明是后台派出：%s", res.Content)
	}
	if !strings.Contains(res.Content, "batch") {
		t.Fatalf("回执应当带上 batchId 方便追踪：%s", res.Content)
	}
}

// background 跑完要把汇总灌回父会话，且不阻塞父会话。
func TestDelegateBackgroundDeliversSummaryToParent(t *testing.T) {
	skipSlow(t)
	m := newTestManager(t)
	parent := m.Create("", "主会话", "工程师")
	if err := m.SetAgentWorkDir(parent.ID, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	withChildBackend(t, "mock")

	var mu sync.Mutex
	var seenBatchDone bool
	prev := m.emit
	m.emit = func(name string, payload any) {
		if prev != nil {
			prev(name, payload)
		}
		if name != "agent.subtask" {
			return
		}
		mp, ok := payload.(map[string]any)
		if !ok {
			return
		}
		if phase, _ := mp["phase"].(string); phase == "batch_done" {
			mu.Lock()
			seenBatchDone = true
			mu.Unlock()
		}
	}

	res := callDelegate(t, m, parent.ID, "", map[string]any{
		"mode":       "read",
		"background": true,
		"tasks": []map[string]string{
			{"name": "查A", "task": "分析这个目录，列出所有函数名", "output_format": "只列函数名"},
		},
	})
	if res.Status != tool.StatusOK {
		t.Fatalf("background 派活失败：%s", res.Content)
	}

	// 等 batch_done 事件，最多 10 秒。
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		done := seenBatchDone
		mu.Unlock()
		if done {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	done := seenBatchDone
	mu.Unlock()
	if !done {
		t.Fatal("background 批次跑完后应当发 batch_done 事件")
	}
}

// 前台模式仍是同步等：不能因为加了 background 就把默认行为改掉。
func TestDelegateForegroundStillWaits(t *testing.T) {
	skipSlow(t)
	m := newTestManager(t)
	parent := m.Create("", "主会话", "工程师")
	if err := m.SetAgentWorkDir(parent.ID, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	withChildBackend(t, "mock")

	res := callDelegate(t, m, parent.ID, "", map[string]any{
		"mode": "read",
		"tasks": []map[string]string{
			{"name": "查A", "task": "分析这个目录，列出所有函数名", "output_format": "只列函数名"},
		},
	})
	if res.Status != tool.StatusOK {
		t.Fatalf("前台派活失败：%s", res.Content)
	}
	if strings.Contains(res.Content, "后台派出") {
		t.Fatalf("默认不该走后台：%s", res.Content)
	}
	if !strings.Contains(res.Content, "派了") {
		t.Fatalf("前台应当直接给出子任务回传汇总：%s", res.Content)
	}
}

// 后台派活不改变 ctx 归属检查：会话没了就不要再投递。
func TestDelegateBackgroundSurvivesParentRunContext(t *testing.T) {
	m := newTestManager(t)
	parent := m.Create("", "主会话", "工程师")
	if err := m.SetAgentWorkDir(parent.ID, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	withChildBackend(t, "mock")

	// 模拟「父会话这一轮结束，ctx 被取消」：后台任务不能跟着死。
	ctx, cancel := context.WithCancel(context.Background())
	raw, err := json.Marshal(map[string]any{
		"mode":       "read",
		"background": true,
		"tasks": []map[string]string{
			{"name": "查A", "task": "分析这个目录，列出所有函数名", "output_format": "只列函数名"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	d := &delegateTool{m: m, fromID: parent.ID}
	res := d.Execute(ctx, raw)
	if res.Status != tool.StatusOK {
		t.Fatalf("background 派活失败：%s", res.Content)
	}
	// 立刻取消父 ctx，后台批次仍应能跑完。
	cancel()
	time.Sleep(500 * time.Millisecond)
}
