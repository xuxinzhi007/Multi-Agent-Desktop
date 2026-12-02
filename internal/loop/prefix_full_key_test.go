package loop

import (
	"fmt"
	"testing"
	"time"

	"multi-agent-desktop/internal/llm"
)

// ── 完整 cache key ──
//
// 这组测试只关心三件事：fullKey 稳定、对变化敏感、够快。
// diff 的原有行为（末尾追加不报）必须保持不变 —— 那是给界面看的文案，
// 而 fullKey 是给运维反查用的 key，两者职责不同。

// fullKey 必须定长 64（完整 sha256 hex）。
func TestPrefixFullKeyIs64HexSameForSameInput(t *testing.T) {
	in := prefixInput{
		system:  "你是受控的编码助手",
		summary: "摘要",
		history: []llm.Message{userMsg("改一下 a.go"), {Role: "assistant", Content: "好的"}},
		tail:    []llm.Message{sysMsg("权限模式：只读")},
	}

	a := newPrefixProfile(in, nil)
	b := newPrefixProfile(in, nil)

	if len(a.fullKey) != 64 {
		t.Fatalf("fullKey 长度 = %d，期望 64：%q", len(a.fullKey), a.fullKey)
	}
	if a.fullKey != b.fullKey {
		t.Fatalf("相同输入 fullKey 不同：%q vs %q", a.fullKey, b.fullKey)
	}
	if a.total != shortFP(a.fullKey) {
		t.Fatalf("total 应当是 fullKey 的前缀：total=%q fullKey=%q", a.total, a.fullKey)
	}
}

// 改一个字节，fullKey 必须变。
func TestPrefixFullKeyChangesOnOneByte(t *testing.T) {
	in := prefixInput{system: "sys", history: []llm.Message{userMsg("做点事")}}
	changed := in
	changed.history = []llm.Message{userMsg("做点事。")} // 只多一个句号

	a := newPrefixProfile(in, nil)
	b := newPrefixProfile(changed, nil)

	if a.fullKey == b.fullKey {
		t.Fatalf("改了一个字节 fullKey 却没变：%q", a.fullKey)
	}
}

// 末尾只追加历史：diff 仍然返回空串（原有行为不许改），但 fullKey 一定变了。
func TestPrefixFullKeyChangesOnHistoryAppendWhileDiffStaysQuiet(t *testing.T) {
	base := prefixInput{
		system:  "sys",
		history: []llm.Message{userMsg("第一步"), {Role: "assistant", Content: "做完了"}},
		tail:    []llm.Message{sysMsg("权限模式：只读")},
	}
	grown := base
	grown.history = append(append([]llm.Message{}, base.history...),
		userMsg("第二步"), llm.Message{Role: "assistant", Content: "再做完了"})

	prev := newPrefixProfile(base, nil)
	cur := newPrefixProfile(grown, nil)

	if got := prev.diff(cur); got != "" {
		t.Fatalf("末尾追加却报了变化（原有行为被改了）: %q", got)
	}
	if prev.fullKey == cur.fullKey {
		t.Fatalf("历史追加了 fullKey 却没变：%q", prev.fullKey)
	}
}

// 大历史下的性能护栏：500 条消息算一次 fullKey 必须在 50ms 内。
// 这条只是防「有人改回先 strings.Join 再哈希」这类回退，不追求机器无关的精度。
func TestPrefixFullKeyLargeHistoryIsFast(t *testing.T) {
	history := make([]llm.Message, 0, 500)
	for i := 0; i < 500; i++ {
		history = append(history, userMsg(fmt.Sprintf("第 %d 条消息，内容占位 %d", i, i)))
	}
	in := prefixInput{system: "sys", history: history}

	start := time.Now()
	p := newPrefixProfile(in, nil)
	elapsed := time.Since(start)

	if len(p.fullKey) != 64 {
		t.Fatalf("fullKey 长度 = %d，期望 64", len(p.fullKey))
	}
	if elapsed > 50*time.Millisecond {
		t.Fatalf("500 条历史算一次 fullKey 用了 %v，超过 50ms 上限", elapsed)
	}
}

// PrefixCacheKey 没算过任何一轮时返回空串，算过之后返回上一轮的完整 key。
func TestRunnerPrefixCacheKeyReflectsLastRound(t *testing.T) {
	r, _ := newRunner(&scriptedModel{}, nil)
	st := &State{ID: "p3"}

	if got := r.PrefixCacheKey(); got != "" {
		t.Fatalf("还没算过就该是空串，得到 %q", got)
	}

	in := prefixInput{system: "sys", history: []llm.Message{userMsg("做事")}}
	r.notePrefix(st, in)
	first := r.PrefixCacheKey()
	if len(first) != 64 {
		t.Fatalf("PrefixCacheKey 长度 = %d，期望 64：%q", len(first), first)
	}

	// 同一前缀再取一次，key 不变，说明「两轮是不是同一个前缀」能靠它确认。
	r.notePrefix(st, in)
	if got := r.PrefixCacheKey(); got != first {
		t.Fatalf("前缀没变却换了 key：%q vs %q", got, first)
	}

	r.resetPrefixProfile()
	if got := r.PrefixCacheKey(); got != "" {
		t.Fatalf("reset 之后应回到空串，得到 %q", got)
	}
}

// 事件里带的 PrefixKey 必须是当轮的完整 key（能拿去反查），且与 PrefixCacheKey 一致。
func TestRunnerPrefixChangeEventCarriesFullKey(t *testing.T) {
	r, em := newRunner(&scriptedModel{}, nil)
	st := &State{ID: "p4"}
	in := prefixInput{system: "sys", history: []llm.Message{userMsg("做事")}, tail: []llm.Message{sysMsg("权限模式：只读")}}

	r.resetPrefixProfile()
	r.notePrefix(st, in)
	in.tail = []llm.Message{sysMsg("权限模式：可写")}
	r.notePrefix(st, in)

	if len(em.events) != 1 {
		t.Fatalf("应发 1 条事件，收到 %d 条", len(em.events))
	}
	ev := em.events[0]
	if len(ev.PrefixKey) != 64 {
		t.Fatalf("事件的 PrefixKey 长度 = %d，期望 64：%q", len(ev.PrefixKey), ev.PrefixKey)
	}
	if ev.PrefixKey != r.PrefixCacheKey() {
		t.Fatalf("事件里的 key 与 PrefixCacheKey 不一致：%q vs %q", ev.PrefixKey, r.PrefixCacheKey())
	}
}
