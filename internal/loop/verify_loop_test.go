package loop

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"

	"multi-agent-desktop/internal/llm"
	"multi-agent-desktop/internal/tool"
)

// failingVerify 是一个永远红的 verify 替身：只需要名字和失败结果。
type failingVerify struct{ n *atomic.Int32 }

func (f *failingVerify) Name() string        { return "verify" }
func (f *failingVerify) Description() string { return "verify" }
func (f *failingVerify) Writes() bool        { return false }
func (f *failingVerify) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{}}`)
}

// verifyCall 必须带空参数：tc() 默认塞 {"a":"x"}，会被 schema 校验拦下，
// 那样测的就变成"参数错误"，而不是"验证失败"。
func verifyCall() tool.Call {
	return tool.Call{ID: "v1", Name: "verify", Input: json.RawMessage(`{}`)}
}

func (f *failingVerify) Execute(ctx context.Context, in json.RawMessage) tool.Result {
	f.n.Add(1)
	return tool.Fail("verify: 失败（scope: go，2 条命令）\n失败摘要：\n  broker.go:52: undefined: replayLimit")
}

// 连续 3 次 verify 失败必须停下来交给人，而不是让模型一直重试。
// 这条是"改完不验"的唯一硬约束：模型可以说完成，但红是它自己跑出来的。
func TestVerifyFailuresStopAfterThree(t *testing.T) {
	var calls atomic.Int32
	reg := tool.NewRegistry()
	reg.Register(&failingVerify{n: &calls})
	m := &scriptedModel{turns: []llm.Turn{{Calls: []tool.Call{verifyCall()}}}}
	r, _ := newRunner(m, reg)

	st := r.Run(context.Background(), &State{Messages: []llm.Message{{Role: "user", Content: "改一下"}}})
	if st.Phase != PhaseFailed {
		t.Fatalf("phase = %s, 应在三次后失败：%s", st.Phase, st.StopReason)
	}
	if !strings.Contains(st.StopReason, "verify 连续 3 次未通过") {
		t.Fatalf("停止理由要说清原因：%q", st.StopReason)
	}
	if n := calls.Load(); n != 3 {
		t.Fatalf("verify 应只跑了 3 次，实际 %d", n)
	}
}

func TestVerifyEnvironmentStopsImmediately(t *testing.T) {
	cases := []struct {
		out    string
		reason string
	}{
		{"go: open go.mod: operation not permitted", "读不了工作区"},
		{"write /tmp/x: no space left on device", "磁盘满了"},
		{"exec: \"go\": executable file not found in $PATH", "命令不存在"},
	}
	for _, tc := range cases {
		var calls atomic.Int32
		_, reason := tool.HostStop(tc.out)
		if !strings.Contains(reason, tc.reason) {
			t.Fatalf("%q 没有被 HostStop 认出来：%q", tc.out, reason)
		}
		reg := tool.NewRegistry()
		reg.Register(&textVerify{n: &calls, text: tc.out, stop: reason})
		m := &scriptedModel{turns: []llm.Turn{{Calls: []tool.Call{verifyCall()}}}}
		r, _ := newRunner(m, reg)
		st := r.Run(context.Background(), &State{Messages: []llm.Message{{Role: "user", Content: "改一下"}}})
		if st.Phase != PhaseFailed || !strings.Contains(st.StopReason, tc.reason) {
			t.Fatalf("%q 应立刻停：phase=%s reason=%q", tc.out, st.Phase, st.StopReason)
		}
		if n := calls.Load(); n != 1 {
			t.Fatalf("%q 不应再试，实际跑了 %d 次", tc.out, n)
		}
	}
}

type textVerify struct {
	n    *atomic.Int32
	text string
	stop string
}

func (f *textVerify) Name() string        { return "verify" }
func (f *textVerify) Description() string { return "verify" }
func (f *textVerify) Writes() bool        { return false }
func (f *textVerify) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{}}`)
}
func (f *textVerify) Execute(context.Context, json.RawMessage) tool.Result {
	f.n.Add(1)
	return tool.Result{Status: tool.StatusError, Content: f.text, Meta: tool.Meta{HostStop: f.stop}}
}

// 失败事实要写回上下文：模型下一轮必须能看见"它红了"，而不是靠系统提示自觉。
func TestVerifyFailureIsInjectedIntoContext(t *testing.T) {
	var calls atomic.Int32
	reg := tool.NewRegistry()
	reg.Register(&failingVerify{n: &calls})
	m := &scriptedModel{turns: []llm.Turn{
		{Calls: []tool.Call{verifyCall()}},
		{Text: "改好了"},
	}}
	r, _ := newRunner(m, reg)
	st := r.Run(context.Background(), &State{Messages: []llm.Message{{Role: "user", Content: "改一下"}}})
	if st.Phase != PhaseDone {
		t.Fatalf("第二轮收尾应正常结束：%s", st.StopReason)
	}
	m.mu.Lock()
	seen := append([]llm.Message(nil), m.seen...)
	m.mu.Unlock()
	found := false
	for _, msg := range seen {
		if strings.Contains(msg.Content, "verify 未通过") && strings.Contains(msg.Content, "broker.go:52") {
			found = true
		}
	}
	if !found {
		t.Fatalf("第二轮请求里应包含失败摘要，实际消息：%+v", seen)
	}
}

// scriptedVerify 前 red 次返回失败，之后返回成功。
type scriptedVerify struct {
	exe atomic.Int32
	red int32
}

func (s *scriptedVerify) Name() string        { return "verify" }
func (s *scriptedVerify) Description() string { return "verify" }
func (s *scriptedVerify) Writes() bool        { return false }
func (s *scriptedVerify) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{}}`)
}
func (s *scriptedVerify) Execute(ctx context.Context, in json.RawMessage) tool.Result {
	if s.exe.Add(1) <= s.red {
		return tool.Fail("verify: 失败")
	}
	return tool.OK("verify: 通过")
}

// 变绿后清零：红 2 次 → 绿 1 次，之后重复调用只会被注册表按"打转"拦下，
// 不能被误报成"verify 连续三次未通过"——那个理由会把方向指错。
func TestVerifyFailsResetAfterGreen(t *testing.T) {
	reg := tool.NewRegistry()
	reg.Register(&scriptedVerify{red: 2})
	m := &scriptedModel{turns: []llm.Turn{{Calls: []tool.Call{verifyCall()}}}}
	r, _ := newRunner(m, reg)

	b := DefaultBudget()
	b.MaxIterations = 8
	st := r.Run(context.Background(), &State{
		Messages: []llm.Message{{Role: "user", Content: "改一下"}},
		Budget:   b,
	})
	if strings.Contains(st.StopReason, "verify 连续") {
		t.Fatalf("中间绿过一次，不该算连续失败：%s", st.StopReason)
	}
	if st.Phase == PhaseDone {
		t.Fatalf("模型一直在重复调用，不该正常收尾：%s", st.Phase)
	}
}

type stubBashTool struct{ wrote bool }

func (*stubBashTool) Name() string        { return "bash" }
func (*stubBashTool) Description() string { return "bash" }
func (*stubBashTool) Writes() bool        { return true }
func (*stubBashTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"command":{"type":"string"}}}`)
}
func (s *stubBashTool) Execute(context.Context, json.RawMessage) tool.Result {
	res := tool.OK("ok")
	res.Meta.WroteCode = s.wrote
	return res
}

func bashCall() tool.Call {
	return tool.Call{ID: "b1", Name: "bash", Input: json.RawMessage(`{"command":"sed -i s/a/b/ main.go"}`)}
}

func editCall(path string) tool.Call {
	return tool.Call{ID: "e1", Name: "edit_file", Input: json.RawMessage(`{"path":"` + path + `"}`)}
}

// 改了代码却从不调用 verify：不能进入完成态。口头收尾会被反复拦下，满三次交给人。
func TestCannotFinishWithoutPassingVerify(t *testing.T) {
	v := &scriptedVerify{red: 0}
	reg := tool.NewRegistry()
	reg.Register(&stubEditCodeTool{})
	reg.Register(v)

	m := &scriptedModel{turns: []llm.Turn{
		{Calls: []tool.Call{editCall("main.go")}},
		{Text: "改好了，做完了。"},
	}}
	r, _ := newRunner(m, reg)
	st := r.Run(context.Background(), &State{Messages: []llm.Message{{Role: "user", Content: "改一下"}}})
	if st.Phase == PhaseDone {
		t.Fatalf("未跑 verify 却完成了：phase=%s text=%q", st.Phase, st.FinalText)
	}
	if st.Phase != PhaseFailed || !strings.Contains(st.StopReason, "尚未通过 verify") {
		t.Fatalf("应在多次未验证收尾后交人：phase=%s reason=%q", st.Phase, st.StopReason)
	}
	if v.exe.Load() != 0 {
		t.Fatalf("本用例不应真正跑到 verify，实际 %d 次", v.exe.Load())
	}
}

// 失败的 verify 不能清 dirty：之后再口头收尾仍不算完成。
func TestCannotFinishAfterFailedVerify(t *testing.T) {
	v := &scriptedVerify{red: 99}
	reg := tool.NewRegistry()
	reg.Register(&stubEditCodeTool{})
	reg.Register(v)

	m := &scriptedModel{turns: []llm.Turn{
		{Calls: []tool.Call{editCall("main.go")}},
		{Calls: []tool.Call{verifyCall()}},
		{Text: "虽然红了，但改好了。"},
	}}
	r, _ := newRunner(m, reg)
	st := r.Run(context.Background(), &State{Messages: []llm.Message{{Role: "user", Content: "改一下"}}})
	if st.Phase == PhaseDone {
		t.Fatalf("verify 失败后口头收尾不应完成：text=%q", st.FinalText)
	}
	// 可能先因 verify 连红三次停下，也可能因多次未通过就收尾停下；两种都表示没放行。
	if st.Phase != PhaseFailed {
		t.Fatalf("phase=%s reason=%q，应失败而不是完成", st.Phase, st.StopReason)
	}
}

// 通过的 verify 之后允许正常收尾。
func TestPassingVerifyAllowsDone(t *testing.T) {
	v := &scriptedVerify{red: 0}
	reg := tool.NewRegistry()
	reg.Register(&stubEditCodeTool{})
	reg.Register(v)

	m := &scriptedModel{turns: []llm.Turn{
		{Calls: []tool.Call{editCall("main.go")}},
		{Calls: []tool.Call{verifyCall()}},
		{Text: "verify 通过，做完了。"},
	}}
	r, _ := newRunner(m, reg)
	st := r.Run(context.Background(), &State{Messages: []llm.Message{{Role: "user", Content: "改一下"}}})
	if st.Phase != PhaseDone {
		t.Fatalf("通过 verify 后应完成：phase=%s reason=%q", st.Phase, st.StopReason)
	}
	if v.exe.Load() != 1 {
		t.Fatalf("verify 次数 = %d，期望 1", v.exe.Load())
	}
	if !strings.Contains(st.FinalText, "做完了") {
		t.Fatalf("finalText = %q", st.FinalText)
	}
}

// 一次拦截不够：第一次口头收尾被拦后，第二次仍不能完成。
func TestSecondVerbalFinishAfterNudgeStillBlocked(t *testing.T) {
	v := &scriptedVerify{red: 0}
	reg := tool.NewRegistry()
	reg.Register(&stubEditCodeTool{})
	reg.Register(v)

	m := &scriptedModel{turns: []llm.Turn{
		{Calls: []tool.Call{editCall("pkg/a.go")}},
		{Text: "做完了。"},
		{Text: "还是做完了。"},
	}}
	r, _ := newRunner(m, reg)
	st := r.Run(context.Background(), &State{Messages: []llm.Message{{Role: "user", Content: "改一下"}}})
	if st.Phase == PhaseDone {
		t.Fatalf("第二次口头收尾被放行了：text=%q", st.FinalText)
	}
	if v.exe.Load() != 0 {
		t.Fatalf("不应跑到 verify，实际 %d", v.exe.Load())
	}
}

// bash / sed 改了代码文件时，也要过 verify，不能只认 write_file / edit_file。
func TestBashWroteCodeRequiresVerifyBeforeDone(t *testing.T) {
	v := &scriptedVerify{red: 0}
	reg := tool.NewRegistry()
	reg.Register(&stubBashTool{wrote: true})
	reg.Register(v)

	m := &scriptedModel{turns: []llm.Turn{
		{Calls: []tool.Call{bashCall()}},
		{Text: "用 sed 改好了。"},
	}}
	r, _ := newRunner(m, reg)
	st := r.Run(context.Background(), &State{Messages: []llm.Message{{Role: "user", Content: "改一下"}}})
	if st.Phase == PhaseDone {
		t.Fatalf("bash 改代码后未 verify 就完成了：text=%q", st.FinalText)
	}

	// 对照：bash 没改代码文件时，口头收尾可以直接完成。
	v2 := &scriptedVerify{red: 0}
	reg2 := tool.NewRegistry()
	reg2.Register(&stubBashTool{wrote: false})
	reg2.Register(v2)
	m2 := &scriptedModel{turns: []llm.Turn{
		{Calls: []tool.Call{bashCall()}},
		{Text: "只是跑了测试。"},
	}}
	r2, _ := newRunner(m2, reg2)
	st2 := r2.Run(context.Background(), &State{Messages: []llm.Message{{Role: "user", Content: "跑一下"}}})
	if st2.Phase != PhaseDone {
		t.Fatalf("bash 未改代码时应允许完成：phase=%s reason=%q", st2.Phase, st2.StopReason)
	}
	if v2.exe.Load() != 0 {
		t.Fatalf("未改代码不应被要求 verify，实际 %d", v2.exe.Load())
	}
}
