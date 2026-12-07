package loop

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"

	"multi-agent-desktop/internal/llm"
	"multi-agent-desktop/internal/tool"
)

type stubReadTool struct {
	called atomic.Int32
}

func (*stubReadTool) Name() string        { return "read_file" }
func (*stubReadTool) Description() string { return "read file" }
func (*stubReadTool) Writes() bool        { return false }
func (*stubReadTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}}}`)
}
func (s *stubReadTool) Execute(_ context.Context, _ json.RawMessage) tool.Result {
	s.called.Add(1)
	return tool.OK("1\tpackage builtin\n2\t// ripgrep fast path")
}

type stubEditCodeTool struct{}

func (*stubEditCodeTool) Name() string        { return "edit_file" }
func (*stubEditCodeTool) Description() string { return "edit file" }
func (*stubEditCodeTool) Writes() bool        { return false }
func (*stubEditCodeTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}}}`)
}
func (*stubEditCodeTool) Execute(_ context.Context, raw json.RawMessage) tool.Result {
	var in struct {
		Path string `json:"path"`
	}
	_ = json.Unmarshal(raw, &in)
	res := tool.OK("edited " + in.Path)
	res.Meta.Path = in.Path
	return res
}

func TestAnswerIsNotRewritten(t *testing.T) {
	readTool := &stubReadTool{}
	reg := tool.NewRegistry()
	reg.Register(readTool)

	original := "证据在 grep.go 第 203 行。基于全栈实测，grep 耗时 12.4s。"
	m := &scriptedModel{turns: []llm.Turn{{Text: original}}}
	r, _ := newRunner(m, reg)
	st := r.Run(context.Background(), &State{
		Messages: []llm.Message{{Role: "user", Content: "这一行在哪"}},
	})
	if st.Phase != PhaseDone {
		t.Fatalf("phase = %s, reason = %s", st.Phase, st.StopReason)
	}
	if st.FinalText != original {
		t.Fatalf("回答应保持原文：%q", st.FinalText)
	}
	if readTool.called.Load() != 0 {
		t.Fatal("循环不应为了改写回答再去读文件")
	}
}

func TestDirtyCodeEditRequiresVerifyBeforeDone(t *testing.T) {
	v := &scriptedVerify{red: 0}
	reg := tool.NewRegistry()
	reg.Register(&stubEditCodeTool{})
	reg.Register(v)

	m := &scriptedModel{turns: []llm.Turn{
		{
			Calls: []tool.Call{{
				ID:    "e1",
				Name:  "edit_file",
				Input: json.RawMessage(`{"path":"src/StatusBar.tsx"}`),
			}},
		},
		{
			Text: "修改已完成。",
		},
	}}

	r, _ := newRunner(m, reg)
	st := r.Run(context.Background(), &State{
		Messages: []llm.Message{{Role: "user", Content: "修复 StatusBar"}},
	})

	if st.Phase != PhaseDone || st.FinalText != "修改已完成。" {
		t.Fatalf("原文应留下：phase=%s text=%q", st.Phase, st.FinalText)
	}
	if st.StopReason != unverifiedMark {
		t.Fatalf("没跑 verify 应标明还没验证：%q", st.StopReason)
	}
	if v.exe.Load() != 0 {
		t.Fatalf("不应替模型补跑 verify，实际 %d", v.exe.Load())
	}
}

// stubDelegateTool 模拟派活工具：自己不写文件，但回报「派出去的子任务改了代码」。
type stubDelegateTool struct{ wroteCode bool }

func (*stubDelegateTool) Name() string        { return "delegate" }
func (*stubDelegateTool) Description() string { return "delegate" }
func (*stubDelegateTool) Writes() bool        { return false }
func (*stubDelegateTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{}}`)
}
func (s *stubDelegateTool) Execute(context.Context, json.RawMessage) tool.Result {
	res := tool.OK("子任务已经跑完")
	res.Meta.WroteCode = s.wroteCode
	return res
}

// 子任务改了代码，父会话收尾时标明还没验证，不替它补跑 verify。
func TestDelegatedCodeChangesMarkUnverified(t *testing.T) {
	for _, c := range []struct {
		name      string
		wroteCode bool
		mark      bool
	}{
		{"子任务改了代码", true, true},
		{"子任务只做了调研", false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			v := &scriptedVerify{red: 0}
			reg := tool.NewRegistry()
			reg.Register(&stubDelegateTool{wroteCode: c.wroteCode})
			reg.Register(v)

			m := &scriptedModel{turns: []llm.Turn{
				{Calls: []tool.Call{{ID: "d1", Name: "delegate", Input: json.RawMessage(`{}`)}}},
				{Text: "子任务都做完了。"},
			}}

			r, _ := newRunner(m, reg)
			st := r.Run(context.Background(), &State{
				Messages: []llm.Message{{Role: "user", Content: "把这几处一起改了"}},
			})
			if st.Phase != PhaseDone || st.FinalText != "子任务都做完了。" {
				t.Fatalf("原文应留下：phase=%s text=%q", st.Phase, st.FinalText)
			}
			if marked := st.StopReason == unverifiedMark; marked != c.mark {
				t.Fatalf("标记=%v，期望 %v，reason=%q", marked, c.mark, st.StopReason)
			}
			if v.exe.Load() != 0 {
				t.Fatalf("不应替模型补跑 verify，实际 %d", v.exe.Load())
			}
		})
	}
}
