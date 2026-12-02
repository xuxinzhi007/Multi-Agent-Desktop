package main

// cli_echo_ctx_test.go 锁住两个「同一件事有两份数、两份画法」的修复。
//
// ① 带图的用户消息被画两次：本地画的是「🖼 附图 ×1」横幅 + 正文，
//    执行端回传的 user 消息只有正文。以前拿 raw 整段比对，永远不相等，
//    于是又补了一条没有附图的，原来那条待发送也清不掉。
//
// ② 状态栏的 ctx 和自动压缩不是同一个数：压缩看循环这一轮的真实占用
//    （含所有工具记录），状态栏看终端本地消息估算。工具记录过线时
//    压缩已经跑了，状态栏还停在两成。

import (
	"strings"
	"testing"
)

// 带图的那一句：本地画横幅，回声只有正文，不能画第二遍。
func TestImagePromptEchoDoesNotDuplicate(t *testing.T) {
	m := burstTestModel(t)
	text := "看下这张截图有什么问题"
	label := formatAttachedImageLabel(1, text, false)
	m.cells = append(m.cells, transcriptCell{
		kind: cellUser, role: "你", raw: label, sent: text, done: true,
	})
	if n := countUserCells(m); n != 1 {
		t.Fatalf("前置：应有 1 条用户消息，got %d", n)
	}

	m.onEvent(cliMsg{event: "agent.message", data: map[string]any{
		"id": m.agentID,
		"message": map[string]any{
			"role":    "user",
			"content": text,
		},
	}})

	if n := countUserCells(m); n != 1 {
		t.Fatalf("回声不该再画一条：got %d 条用户消息", n)
	}
	last := m.cells[len(m.cells)-1]
	if last.kind != cellUser {
		t.Fatalf("本地那条应该是最后一条，got kind=%v", last.kind)
	}
	// 横幅还在：它就是「这张图发出去了」的凭据，被清掉等于没画。
	if !strings.Contains(last.raw, "附图") {
		t.Fatalf("本地那条的附图横幅不该消失：%q", last.raw)
	}
}

// 没带图的老路径也得照常去重（sent 为空时退回 raw）。
func TestPlainPromptEchoStillDeduped(t *testing.T) {
	m := burstTestModel(t)
	text := "普通的一句话"
	m.cells = append(m.cells, transcriptCell{kind: cellUser, role: "你", raw: text, done: true})

	m.onEvent(cliMsg{event: "agent.message", data: map[string]any{
		"id":      m.agentID,
		"message": map[string]any{"role": "user", "content": text},
	}})

	if n := countUserCells(m); n != 1 {
		t.Fatalf("普通消息的回声也不该重复：got %d", n)
	}
}

// 飞书进线（本地没画过）必须照常补一条，不能被去重逻辑吃掉。
func TestRemoteUserStillAddedWhenNotDrawnLocally(t *testing.T) {
	m := burstTestModel(t)
	m.onEvent(cliMsg{event: "agent.message", data: map[string]any{
		"id":      m.agentID,
		"message": map[string]any{"role": "user", "content": "飞书那边发的"},
	}})
	if n := countUserCells(m); n != 1 {
		t.Fatalf("本地没画过的消息要补一行：got %d", n)
	}
}

// 循环报的占用优先于本地估算，且和压缩同一个数。
func TestStatusUsesLoopContextUsage(t *testing.T) {
	m := burstTestModel(t)
	m.width = 200
	m.ctxStats.EstimatedTok = 26100
	m.ctxStats.WindowLimitTok = 131072

	m.onEvent(cliMsg{event: "agent.loop", data: map[string]any{
		"id": m.agentID, "kind": "ctx", "ctxUsed": 110000, "ctxLimit": 131072,
	}})

	// 110000/131072 = 83.9%，整数除法得 83。
	line := m.statusLine()
	if !strings.Contains(line, "83%") {
		t.Fatalf("状态栏该用循环报的 110000/131072（83%%）：\n%s", line)
	}
	if strings.Contains(line, "19%") || strings.Contains(line, "26.1k") {
		t.Fatalf("不该再用本地估算：\n%s", line)
	}
}

// 工具记录过线时（循环已触发压缩），状态栏要跟着报警而不是停在平静值。
func TestStatusWarnsWhenLoopContextNearLimit(t *testing.T) {
	m := burstTestModel(t)
	m.width = 200
	m.ctxStats.EstimatedTok = 26100
	m.ctxStats.WindowLimitTok = 131072

	m.onEvent(cliMsg{event: "agent.loop", data: map[string]any{
		"id": m.agentID, "kind": "ctx", "ctxUsed": 128000, "ctxLimit": 131072,
	}})

	line := m.statusLine()
	if !strings.Contains(line, "⚠") {
		t.Fatalf("接近上限时该有警示标记：\n%s", line)
	}
	if !strings.Contains(line, "97%") {
		t.Fatalf("应有 97%%：\n%s", line)
	}
}

// 切到别的会话后，上一个会话报的数不能继续用。
func TestLoopContextDropsOnAgentSwitch(t *testing.T) {
	m := burstTestModel(t)
	m.onEvent(cliMsg{event: "agent.loop", data: map[string]any{
		"id": m.agentID, "kind": "ctx", "ctxUsed": 100000, "ctxLimit": 131072,
	}})
	if _, _, ok := m.loopContext(); !ok {
		t.Fatal("前置：同一个会话应该拿得到")
	}
	m.agentID = "agent-other"
	if _, _, ok := m.loopContext(); ok {
		t.Fatal("切走后上一个会话的占用必须失效")
	}
}

// 别的会话的占用不能写进当前会话的徽标。
func TestLoopContextIgnoresOtherAgent(t *testing.T) {
	m := burstTestModel(t)
	m.onEvent(cliMsg{event: "agent.loop", data: map[string]any{
		"id": "agent-elsewhere", "kind": "ctx", "ctxUsed": 100000, "ctxLimit": 131072,
	}})
	if _, _, ok := m.loopContext(); ok {
		t.Fatal("别的会话的占用不该被采用")
	}
}

// 0 值的占用（窗口没配好时循环发不出数）不该把徽标打成 0%。
func TestLoopContextIgnoresZeroUsage(t *testing.T) {
	m := burstTestModel(t)
	m.onEvent(cliMsg{event: "agent.loop", data: map[string]any{
		"id": m.agentID, "kind": "ctx", "ctxUsed": 0, "ctxLimit": 0,
	}})
	if _, _, ok := m.loopContext(); ok {
		t.Fatal("无效的 0/0 不该被采用")
	}
}
