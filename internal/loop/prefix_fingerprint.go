package loop

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"multi-agent-desktop/internal/llm"
	"multi-agent-desktop/internal/tool"
)

// 这个文件只做观测：给每轮请求的前缀算指纹，相邻两轮比对一次，
// 变了就发一条 prefix.change 事件。
//
// 目的单一：回答「这轮为什么没命中服务端前缀缓存」。
// 前缀缓存（prompt_cache_key）要求请求开头逐字节稳定；assemble 出来的
// 开头换了人就白花钱，而这件事从外部完全看不见 —— 只能靠指纹自己抓。
//
// 只读，不参与请求组装：context() 组装完之后调一次 notePrefix，
// 发不发事件都不影响发出去的内容。

// prefixInput 是参与指纹的那几段，按它们在请求里的顺序排：
// 静态 system → 摘要系统消息 → 历史 → SystemTail。
//
// SystemTail 排在历史之后，所以它变了不会让历史前缀失效；
// 单独给它一段指纹就是为了在变化时能指出「第几条 SystemTail 变了」，
// 而不是笼统报一句「前缀变了」。
type prefixInput struct {
	system  string
	summary string
	history []llm.Message
	tail    []llm.Message
}

// prefixProfile 是一轮前缀的指纹快照。
//
// 每段单独存一份指纹，比对时才能定位到具体是哪一段变了：
// system / summary / tail[i] / 工具集，各自独立。
// history 逐条存指纹，用来区分「只是在末尾追加」（正常，不算变化）
// 和「较早的内容被改写」（压缩、折叠水位推进，真的会让缓存失效）。
type prefixProfile struct {
	system  string
	summary string
	tail    []string
	history []string
	tools   string
	// toolNames 是有序的工具名，只用来在变化记录里说清加了/少了哪个工具。
	toolNames []string
	// total 是整个可缓存前缀（system + 摘要 + 历史）的指纹，仅作摘要比对。
	total string
	// fullKey 是整个可缓存前缀的完整 sha256 hex（64 字符）。
	//
	// total 只有 16 字符，够区分「同一会话相邻两轮」，但拿它去跨日志/账单
	// 反查容易撞。fullKey 是完整摘要，可以对上外部记录里的 key，
	// 也可以用来确认「两轮到底是不是同一个前缀」。见 Runner.PrefixCacheKey。
	fullKey string
}

// fingerprintHex 把若干段拼起来算 sha256，取前 8 字节的 hex。
// 8 字节足够区分「同一会话里相邻两轮」，不需要抗碰撞到密码学强度。
func fingerprintHex(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		// 段之间补分隔符，避免 ("ab","c") 与 ("a","bc") 撞成同一个指纹。
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	sum := h.Sum(nil)
	return hex.EncodeToString(sum[:8])
}

// fingerprintFull 与 fingerprintHex 同源，但返回完整的 64 字符 hex。
//
// 各段用 hash.Hash 流式 Write 进去，不做 strings.Join —— 这里每轮都会算一次
// system + 全部历史，先拼成一个大字符串会白复制一遍可能几十 KB 的内容。
func fingerprintFull(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		// 分隔符与 fingerprintHex 保持一致，两边的语义才是同一件事。
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// messageFingerprint 算一条消息的指纹。
//
// 除了 role/content，还带上工具调用与 toolID：它们同样是发出去的字节，
// 只算 content 会漏掉「工具调用被改写」这种同样致命的变化。
// Reasoning / Timestamp 不算：它们不构成 prompt 的稳定前缀。
func messageFingerprint(m llm.Message) string {
	parts := make([]string, 0, 4+2*len(m.ToolCalls)+len(m.Blocks))
	parts = append(parts, m.Role, m.Content, m.ToolID)
	for _, b := range m.Blocks {
		parts = append(parts, b.ID, b.MIME, b.Text)
	}
	for _, c := range m.ToolCalls {
		parts = append(parts, c.ID, c.Name, string(c.Input))
	}
	return fingerprintHex(parts...)
}

// toolSetFingerprint 算工具定义的指纹：有序的 name + description + schema。
//
// 工具定义变了是业界最常见的「意外缓存失效」原因 —— 模型侧的 prompt
// 开头就摊着工具声明，中间插进一个工具、或者改了某个 schema 的描述，
// 后面所有内容的前缀位置全变。所以这一段必须进指纹。
func toolSetFingerprint(specs []tool.Spec) (fp string, names []string) {
	names = make([]string, 0, len(specs))
	parts := make([]string, 0, len(specs)*3)
	for _, s := range specs {
		names = append(names, s.Name)
		parts = append(parts, s.Name, s.Description, string(s.Schema))
	}
	return fingerprintHex(parts...), names
}

// newPrefixProfile 给一轮前缀算快照。
func newPrefixProfile(in prefixInput, specs []tool.Spec) prefixProfile {
	p := prefixProfile{
		system:  fingerprintHex(in.system),
		summary: fingerprintHex(in.summary),
		tail:    make([]string, len(in.tail)),
		history: make([]string, len(in.history)),
	}
	parts := make([]string, 0, 2+len(in.history))
	parts = append(parts, "system", in.system, "summary", in.summary)
	for i, m := range in.tail {
		p.tail[i] = messageFingerprint(m)
	}
	for i, m := range in.history {
		p.history[i] = messageFingerprint(m)
		parts = append(parts, "msg", p.history[i])
	}
	// fullKey 是完整的 64 字符 cache key；total 只是它的前 16 字符，
	// 用来判断「有没有变」足够了，省掉第二次哈希。
	p.fullKey = fingerprintFull(parts...)
	p.total = shortFP(p.fullKey)
	p.tools, p.toolNames = toolSetFingerprint(specs)
	return p
}

// grewOnly 判断 cur 的历史是否只是 prev 之后追加了消息。
// 是的话前缀没被破坏：缓存还能命中前面那一段，不算变化。
func (prev prefixProfile) grewOnly(cur prefixProfile) bool {
	if len(cur.history) < len(prev.history) {
		return false
	}
	for i := range prev.history {
		if prev.history[i] != cur.history[i] {
			return false
		}
	}
	return true
}

// firstHistoryDiff 返回较早历史里第一个被改写的下标（0 基）；没改写返回 -1。
func (prev prefixProfile) firstHistoryDiff(cur prefixProfile) int {
	n := len(prev.history)
	if len(cur.history) < n {
		n = len(cur.history)
	}
	for i := 0; i < n; i++ {
		if prev.history[i] != cur.history[i] {
			return i
		}
	}
	if len(cur.history) < len(prev.history) {
		// 历史变短（压缩掉了尾巴）也算改写，指向第一个消失的位置。
		return len(cur.history)
	}
	return -1
}

// toolNamesDiff 说清工具集变化：加了哪些、少了哪些。
func (prev prefixProfile) toolNamesDiff(cur prefixProfile) string {
	has := func(list []string, name string) bool {
		for _, v := range list {
			if v == name {
				return true
			}
		}
		return false
	}
	var added, removed []string
	for _, n := range cur.toolNames {
		if !has(prev.toolNames, n) {
			added = append(added, n)
		}
	}
	for _, n := range prev.toolNames {
		if !has(cur.toolNames, n) {
			removed = append(removed, n)
		}
	}
	switch {
	case len(added) == 0 && len(removed) == 0:
		// 名字没变，那就是描述或 schema 改了。
		return "工具定义变了（工具名未变，某个工具的 description/schema 改了）"
	case len(added) > 0 && len(removed) > 0:
		return fmt.Sprintf("工具集变了（新增 %s，移除 %s）", strings.Join(added, "、"), strings.Join(removed, "、"))
	case len(added) > 0:
		return fmt.Sprintf("工具集变了（新增 %s）", strings.Join(added, "、"))
	default:
		return fmt.Sprintf("工具集变了（移除 %s）", strings.Join(removed, "、"))
	}
}

// diff 描述从 prev 到 cur 的前缀变化；返回空串表示「前缀没变」。
//
// 顺序刻意固定：静态 system 最致命（后面全部失效），排在最前。
// 只是末尾追加消息不产生任何记录 —— 那是正常的历史增长。
func (prev prefixProfile) diff(cur prefixProfile) string {
	var out []string

	if prev.system != cur.system {
		out = append(out, "静态 system 变了（整段前缀失效）")
	}
	if prev.summary != cur.summary {
		out = append(out, "摘要系统消息变了（分界点推进或摘要内容改写）")
	}

	tailN := len(prev.tail)
	if len(cur.tail) < tailN {
		tailN = len(cur.tail)
	}
	for i := 0; i < tailN; i++ {
		if prev.tail[i] != cur.tail[i] {
			out = append(out, fmt.Sprintf("第 %d 条 SystemTail 变了", i+1))
		}
	}
	switch {
	case len(cur.tail) > len(prev.tail):
		out = append(out, fmt.Sprintf("SystemTail 从 %d 条变成 %d 条（末尾新增 %d 条，历史前缀不受影响）",
			len(prev.tail), len(cur.tail), len(cur.tail)-len(prev.tail)))
	case len(cur.tail) < len(prev.tail):
		out = append(out, fmt.Sprintf("SystemTail 从 %d 条变成 %d 条（少了 %d 条）",
			len(prev.tail), len(cur.tail), len(prev.tail)-len(cur.tail)))
	}

	if prev.tools != cur.tools {
		out = append(out, prev.toolNamesDiff(cur))
	}

	if at := prev.firstHistoryDiff(cur); at >= 0 {
		out = append(out, fmt.Sprintf("较早的历史被改写（从第 %d 条消息起，压缩或折叠水位推进）", at+1))
	}

	if len(out) == 0 {
		// 总指纹不同但没定位到任何一段，且历史只是末尾增长 ——
		// 这是最正常的一轮：前缀原有部分逐字节没动，服务端仍能命中。
		if prev.grewOnly(cur) {
			return ""
		}
		// 其余情况兜底说一句，不假装没变。
		if prev.total != cur.total {
			return "前缀总指纹变了，但没有定位到具体是哪一段"
		}
		return ""
	}
	// 末尾带上前后两轮的 cache key 前缀：拿到这两个值就能去上游日志/账单里
	// 反查到底是不是同一个前缀。16 字符而不是 8 —— 8 字符在同一会话内
	// 反查容易撞，64 字符又糊屏。
	return strings.Join(out, "；") + fmt.Sprintf("（cache key %s → %s）", shortFP(prev.fullKey), shortFP(cur.fullKey))
}

// shortFPKeyLen 是展示用的 cache key 前缀长度。
const shortFPKeyLen = 16

func shortFP(fp string) string {
	if len(fp) > shortFPKeyLen {
		return fp[:shortFPKeyLen]
	}
	return fp
}

// notePrefix 是每轮 context() 组装完之后调用的观测钩子。
//
// 它只在「上一轮存在」且「前缀确实变了」时发事件；本轮没变就什么也不做。
// 历史只是末尾多了几条时不发 —— 历史增长是正常的，报了只会淹没真问题。
func (r *Runner) notePrefix(st *State, in prefixInput) {
	cur := newPrefixProfile(in, r.specs())

	r.prefixMu.Lock()
	prev := r.prefixPrev
	r.prefixPrev = &cur
	r.prefixMu.Unlock()

	if prev == nil {
		// 第一轮没有参照物，只记快照。
		return
	}
	change := prev.diff(cur)
	if change == "" {
		return
	}
	r.emit(Event{
		Kind: "prefix.change", Phase: st.Phase, Iter: st.Iteration,
		Reason:       "请求前缀变了，服务端前缀缓存从变化处开始失效",
		PrefixChange: change,
		PrefixKey:    cur.fullKey,
	})
}

// PrefixCacheKey 返回上一轮请求前缀的完整 cache key（64 字符 hex），
// 还没有算过任何一轮时返回空串。
//
// 它刻意不进事件流：正常情况下没人需要它，只有怀疑某一轮没命中前缀缓存时，
// 才把它和上游账单/日志里记的 cache key 对照（上游有给的话），
// 或者连着取两次看「这两轮到底是不是同一个前缀」。
// 只读，不影响请求内容。
func (r *Runner) PrefixCacheKey() string {
	r.prefixMu.Lock()
	defer r.prefixMu.Unlock()
	if r.prefixPrev == nil {
		return ""
	}
	return r.prefixPrev.fullKey
}

// resetPrefixProfile 在每次运行开始时清掉快照：
// 上一次运行的指纹拿来比这一轮的第一条消息，只会得到一条假的变化记录。
func (r *Runner) resetPrefixProfile() {
	r.prefixMu.Lock()
	r.prefixPrev = nil
	r.prefixMu.Unlock()
}
