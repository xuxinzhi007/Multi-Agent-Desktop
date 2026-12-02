package loop

import (
	"strings"
	"testing"

	"multi-agent-desktop/internal/llm"
	"multi-agent-desktop/internal/tool"
)

// ── 指纹比对的四种局面 ──
//
// 这组测试只关心「能不能说清是哪一段变了」，不关心哈希算法本身：
// 断言都落在 diff 的文案上，避免把实现细节焊死。

func sysMsg(s string) llm.Message { return llm.Message{Role: "system", Content: s} }
func userMsg(s string) llm.Message {
	return llm.Message{Role: "user", Content: s}
}

// ①两轮完全相同 → 不报变化
func TestPrefixFingerprintStableAcrossIdenticalRounds(t *testing.T) {
	in := prefixInput{
		system:  "你是受控的编码助手",
		summary: "",
		history: []llm.Message{userMsg("改一下 a.go"), {Role: "assistant", Content: "好的"}},
		tail:    []llm.Message{sysMsg("权限模式：只读")},
	}
	specs := []tool.Spec{{Name: "read_file", Description: "读文件", Schema: []byte(`{"type":"object"}`)}}

	prev := newPrefixProfile(in, specs)
	cur := newPrefixProfile(in, specs)

	if got := prev.diff(cur); got != "" {
		t.Fatalf("两轮完全相同却报了变化: %q", got)
	}
}

// ②SystemTail 某条内容变了 → 必须点名是第几条
func TestPrefixFingerprintNamesChangedSystemTail(t *testing.T) {
	base := prefixInput{
		system:  "你是受控的编码助手",
		history: []llm.Message{userMsg("做点事")},
		tail: []llm.Message{
			sysMsg("权限模式：只读"),
			sysMsg("技能清单：a、b"),
			sysMsg("渠道提示：飞书"),
		},
	}
	changed := base
	changed.tail = []llm.Message{
		base.tail[0],
		sysMsg("技能清单：a、b、c"), // 第 2 条变了
		base.tail[2],
	}

	change := newPrefixProfile(base, nil).diff(newPrefixProfile(changed, nil))

	if !strings.Contains(change, "第 2 条 SystemTail 变了") {
		t.Fatalf("没有点名第 2 条 SystemTail: %q", change)
	}
	if strings.Contains(change, "第 1 条") || strings.Contains(change, "第 3 条") {
		t.Fatalf("误报了没变的 SystemTail: %q", change)
	}
}

// ③静态 System 变了 → 必须报静态变了（这一段变了后面全部失效，最致命）
func TestPrefixFingerprintReportsStaticSystemChange(t *testing.T) {
	base := prefixInput{
		system:  "你是受控的编码助手",
		history: []llm.Message{userMsg("做点事")},
		tail:    []llm.Message{sysMsg("权限模式：只读")},
	}
	changed := base
	changed.system = "你是受控的编码助手。" // 多一个句号也是变了

	change := newPrefixProfile(base, nil).diff(newPrefixProfile(changed, nil))

	if !strings.Contains(change, "静态 system 变了") {
		t.Fatalf("没有报静态 system 变化: %q", change)
	}
}

// ④只在末尾追加消息 → 不报变化（历史增长是正常的）
func TestPrefixFingerprintIgnoresHistoryAppend(t *testing.T) {
	base := prefixInput{
		system:  "你是受控的编码助手",
		history: []llm.Message{userMsg("第一步"), {Role: "assistant", Content: "做完了"}},
		tail:    []llm.Message{sysMsg("权限模式：只读")},
	}
	grown := base
	grown.history = append(append([]llm.Message{}, base.history...),
		userMsg("第二步"), llm.Message{Role: "assistant", Content: "再做完了"})

	change := newPrefixProfile(base, nil).diff(newPrefixProfile(grown, nil))

	if change != "" {
		t.Fatalf("只是末尾追加却报了变化: %q", change)
	}
}

// 补充：工具集变了要能说清加了/少了哪个；工具名没变但 schema 改了也要报。
func TestPrefixFingerprintReportsToolSetChange(t *testing.T) {
	in := prefixInput{system: "sys", history: []llm.Message{userMsg("做事")}}
	before := []tool.Spec{{Name: "read_file", Description: "读文件", Schema: []byte(`{"type":"object"}`)}}

	added := []tool.Spec{
		{Name: "read_file", Description: "读文件", Schema: []byte(`{"type":"object"}`)},
		{Name: "bash", Description: "跑命令", Schema: []byte(`{"type":"object"}`)},
	}
	change := newPrefixProfile(in, before).diff(newPrefixProfile(in, added))
	if !strings.Contains(change, "新增 bash") {
		t.Fatalf("没报出新增的工具: %q", change)
	}

	schemaChanged := []tool.Spec{{Name: "read_file", Description: "读文件（改了描述）", Schema: []byte(`{"type":"object"}`)}}
	change = newPrefixProfile(in, before).diff(newPrefixProfile(in, schemaChanged))
	if !strings.Contains(change, "工具定义变了") {
		t.Fatalf("工具名未变但描述改了没报: %q", change)
	}
}

// 补充：较早的历史被改写（压缩/折叠水位推进）要报，不能跟「末尾追加」混为一谈。
func TestPrefixFingerprintReportsRewrittenHistory(t *testing.T) {
	base := prefixInput{
		system:  "sys",
		history: []llm.Message{userMsg("第一步"), {Role: "assistant", Content: "做完了"}, userMsg("第二步")},
	}
	rewritten := base
	rewritten.history = []llm.Message{userMsg("第一步"), {Role: "assistant", Content: "已经被折叠了"}, userMsg("第二步")}

	change := newPrefixProfile(base, nil).diff(newPrefixProfile(rewritten, nil))

	if !strings.Contains(change, "较早的历史被改写") {
		t.Fatalf("历史改写没被报出来: %q", change)
	}
}

// 补充：Runner 一侧的接线 —— 首轮不报，第二轮前缀变了才发一条 prefix.change。
func TestRunnerEmitsPrefixChangeEvent(t *testing.T) {
	r, em := newRunner(&scriptedModel{}, nil)
	st := &State{ID: "p1"}
	in := prefixInput{system: "sys", history: []llm.Message{userMsg("做事")}, tail: []llm.Message{sysMsg("权限模式：只读")}}

	r.resetPrefixProfile()
	r.notePrefix(st, in) // 第一轮：没有参照物，不报
	if len(em.events) != 0 {
		t.Fatalf("首轮不该发事件，收到 %d 条", len(em.events))
	}

	in.tail = []llm.Message{sysMsg("权限模式：可写")}
	r.notePrefix(st, in)
	if len(em.events) != 1 {
		t.Fatalf("第二轮应发 1 条事件，收到 %d 条", len(em.events))
	}
	ev := em.events[0]
	if ev.Kind != "prefix.change" {
		t.Fatalf("kind = %q", ev.Kind)
	}
	if !strings.Contains(ev.PrefixChange, "第 1 条 SystemTail 变了") {
		t.Fatalf("prefixChange 没点名: %q", ev.PrefixChange)
	}

	// 第三轮内容不变：不再发。
	r.notePrefix(st, in)
	if len(em.events) != 1 {
		t.Fatalf("没变化却发了事件，共 %d 条", len(em.events))
	}
}

// 补充：resetPrefixProfile 之后不会拿上一次运行的指纹来比这一轮的第一条。
func TestRunnerPrefixResetAvoidsFalseChange(t *testing.T) {
	r, em := newRunner(&scriptedModel{}, nil)
	st := &State{ID: "p2"}
	a := prefixInput{system: "sys-a", history: []llm.Message{userMsg("旧运行")}}
	r.notePrefix(st, a)

	r.resetPrefixProfile()
	b := prefixInput{system: "sys-b", history: []llm.Message{userMsg("新运行")}}
	r.notePrefix(st, b)

	if len(em.events) != 0 {
		t.Fatalf("重置后第一轮不该报变化: %d 条", len(em.events))
	}
}
