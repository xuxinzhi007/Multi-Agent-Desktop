// Package tool 提供受控的工具执行协议。
//
// 为什么不是简单的函数注册表：模型给出的调用是「不可信输入」。
// 参数可能非法、工具可能篡改文件、命令可能挂死、输出可能超长、
// 同一个调用可能被重复发起。每一种都要有明确的处理路径，
// 否则这些异常会以 panic 或静默失败的形式漏到主循环里。
package tool

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Status 是工具调用的结局。必须让模型能区分这几种情况 ——
// 只回一个字符串的话，它没法判断「该重试」还是「该换路」。
type Status string

const (
	StatusOK        Status = "ok"
	StatusError     Status = "error"     // 执行了但失败
	StatusDenied    Status = "denied"    // 用户拒绝
	StatusTimeout   Status = "timeout"   // 超时被杀
	StatusCanceled  Status = "canceled"  // 用户停止或上层取消
	StatusTruncated Status = "truncated" // 结果被截断
)

// Meta 是给 UI 和审计用的信息，不回填进模型上下文。
type Meta struct {
	DurationMS int  `json:"durationMs"`
	BytesRaw   int  `json:"bytesRaw"`
	BytesSent  int  `json:"bytesSent"`
	ExitCode   int  `json:"exitCode,omitempty"`
	Truncated  bool `json:"truncated"`
	Repeated   bool `json:"repeated,omitempty"`
	// BadArgs 表示这次失败是参数不合 schema，模型改一下写法就能重试。
	// 防打转要把它和「页面上真的做不到」分开，否则三次写错参数就把任务判死。
	BadArgs bool `json:"badArgs,omitempty"`
	// Path 是这次写操作改的文件（相对工作目录），Diff 是统一 diff 文本。
	// 只在文件写工具上有值，用来给审批卡和检查器看"到底改了什么"。
	Path string `json:"path,omitempty"`
	Diff string `json:"diff,omitempty"`
	// WroteCode 表示这次调用间接改了代码文件，但改动不是它自己写的
	// （派出去的子任务替它改了）。循环据此在收尾前要求 verify，
	// 和直接调用写文件工具同一个待遇。
	WroteCode bool `json:"wroteCode,omitempty"`
}

// Preview 是执行前能给用户看的说明。
//
// 写操作审批不能只弹「write_file 要写某个文件」——用户没有信息就没法判断。
// 所以工具在执行前先把标题、细节和 diff 交出来。
type Preview struct {
	Title  string `json:"title,omitempty"`
	Detail string `json:"detail,omitempty"`
	Diff   string `json:"diff,omitempty"`
	// Blocked 为 true 表示策略层直接拒绝，不必再问用户。
	Blocked bool   `json:"blocked,omitempty"`
	Reason  string `json:"reason,omitempty"`
	// ReadOnly 为 true 表示这一次调用实际上不改环境（例如只读的 bash）。
	// 工具级 Writes() 是静态能力，而一条 `find` 和一条 `rm -rf` 是两回事；
	// 无交互终端时审批一律拒绝，不区分的话只读命令也会被拒。
	ReadOnly bool `json:"readOnly,omitempty"`
}

// Previewer 可选实现：写操作执行前给出可读说明。
type Previewer interface {
	Preview(ctx context.Context, in json.RawMessage) (Preview, error)
}

// ConcurrencySaver 可选实现：显式声明该工具可以在同一轮里与其它调用并发执行。
//
// 判定必须由工具自己给，不能用 Writes() 取反：verify 虽然不写文件但会跑命令，
// web 持有浏览器共享状态，二者都必须串行。新增工具忘了实现时默认不安全，
// 不会因为「只读」就被误并发。
type ConcurrencySaver interface {
	ConcurrencySafe() bool
}

// Call 是模型发起的一次工具调用。
type Call struct {
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
	// Preview 由 Registry 在审批前填好，Approver 和界面直接读。
	Preview Preview `json:"preview,omitempty"`
}

// Result 是一次调用的结局。
type Result struct {
	CallID  string `json:"callId"`
	Status  Status `json:"status"`
	Content string `json:"content"`
	Image   []byte `json:"-"`
	Meta    Meta   `json:"meta"`
}

// OK 构造成功结果。
func OK(content string) Result { return Result{Status: StatusOK, Content: content} }

// Fail 构造失败结果。错误以结构化形式回给模型，不抛到主循环。
func Fail(format string, args ...any) Result {
	return Result{Status: StatusError, Content: fmt.Sprintf(format, args...)}
}

// Paged 表示结果是要照着读的连续原文（文件、检索、符号表、取回的观察原文）。
// 超预算时只保留前缀的完整行。日志类工具不实现它，仍走头尾切。
type Paged interface {
	PageLimit() int
}

// Tool 是一个可被模型调用的能力。
type Tool interface {
	Name() string
	Description() string
	// Schema 返回参数 JSON Schema。用于在执行前校验，而不是让工具自己 parse 时报错。
	Schema() json.RawMessage
	// Writes 为 true 时执行前需要用户批准。
	Writes() bool
	// Execute 执行工具。返回 error 表示工具实现本身有问题（该改代码），
	// 业务失败应通过 Result.Status 表达。
	Execute(ctx context.Context, in json.RawMessage) Result
}

// Registry 是唯一允许执行工具的入口。
//
// 所有治理逻辑集中在这里：查表、校验、去重、预算、审批、超时、截断。
// 任何绕过 Registry 直接调 Tool.Execute 的代码都等于绕过治理。
type Registry struct {
	mu    sync.RWMutex
	tools map[string]Tool
	// specsCache 是 Specs() 的稳定快照：Register 后清空，Specs() 按需重算。
	// loop 每轮都会要工具声明去组 prompt，重新生成 + 排序是纯 CPU 浪费，
	// 而且让 postChat 每轮重新 marshal 出完全相同的 tools 数组。
	specsCache []Spec
	seen       map[string]*seenEntry // 幂等键 -> 首个调用的结果与完成信号
	repeats    map[string]int        // 幂等键 -> 连续重复次数

	// Approver 在写操作执行前被调用。为 nil 表示不需要审批。
	Approver Approver
	// OnWrite 在写操作通过审批、真正执行之前被调用（只对 Writes() 为真的工具）。
	// 用途：把"谁要改哪些文件"广播出去，让并行的会话/界面在覆盖发生前就能看见。
	// 它不阻塞、失败不影响执行——观测永远不该让业务失败。
	OnWrite func(call Call)
	// MaxResultBytes 限制回填给模型的文本长度。0 表示用默认值。
	MaxResultBytes int
	// ObservDir 是观察原文的目录（会话数据目录）。非空时，被截断的输出会先
	// 原样落盘，模型之后能用 restore_observation 取回。空则退回「裁了就没了」。
	ObservDir string
	// Timeout 是单次工具执行的可选硬上限。0 表示注册表不再额外加帽，
	// 只跟父 ctx（用户取消 / 停止这一轮）走。bash 自己另有默认命令超时，
	// 见 proc.DefaultTimeout，不会因为这里是 0 就一直挂着。
	Timeout time.Duration
}

// seenEntry 记录一个幂等键的首个调用。
//
// ready 在首个调用结束时关闭：并发到来的同参数调用在这里等待，
// 而不是读到占位的空 Result{}。done 标记结果是否已经落定；
// 未 done 时 res 是零值，绝不允许回给模型。
type seenEntry struct {
	res   Result
	ready chan struct{}
	done  bool
}

const (
	DefaultMaxResultBytes = 8 << 10 // 8KB，日志类输出的头尾预算
	// ContentPageBytes 是要照着读的连续原文一页能有多大。
	// 和 read_file 对外承诺的量级相同，并给页脚留出位置。
	// 这类结果不再套 8KB 的头尾切：模型看到的必须是连续的一段。
	ContentPageBytes = 48 << 10
	// DefaultTimeout 与命令默认超时（proc.DefaultTimeout）同值，
	// 留给想给注册表显式加帽的调用方。注册表本身默认不再套这个上限。
	DefaultTimeout = 120 * time.Second
	// repeatLimit 是同一调用允许连续出现的次数。超过即拦截。
	repeatLimit = 3
)

// Approver 决定一次写操作是否放行。
// 返回 false 时调用挂起等待用户；当前实现是同步询问，返回 decided=false
// 表示「暂时无法决定」，调用会以 denied 结束并提示用户重试。
type Approver interface {
	Approve(ctx context.Context, c Call) (allowed bool, reason string)
}

// NewRegistry 造一个空注册表。
func NewRegistry() *Registry {
	return &Registry{
		tools:          map[string]Tool{},
		seen:           map[string]*seenEntry{},
		repeats:        map[string]int{},
		MaxResultBytes: DefaultMaxResultBytes,
	}
}

// Register 加入一个工具。后注册的同名工具会覆盖先前的（用于测试替身）。
func (r *Registry) Register(t Tool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.tools[t.Name()] = t
	// 工具表变了，Specs 快照作废，下一轮 Specs() 重新生成。
	r.specsCache = nil
}

func (r *Registry) Has(name string) bool {
	if r == nil {
		return false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.tools[name]
	return ok
}

func (r *Registry) Len() int {
	if r == nil {
		return 0
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.tools)
}

// CallConcurrencySaver 可选：同一个工具里，有的调用能并发，有的必须独占。
// bash 就是这样：只读查询可以跟别的读一起跑，写命令不行。
type CallConcurrencySaver interface {
	CallConcurrencySafe(in json.RawMessage) bool
}

// WriteTarget 报告这一次调用会改哪些路径。
// 返回空表示说不清（bash、未知工具）。说不清的写必须独占，不能跟别的写并行。
type WriteTarget interface {
	WritePaths(in json.RawMessage) []string
}

// ConcurrencySafe 报告名为 name 的工具是否可在同一轮内与其它调用并发执行。
// 工具不存在、或未显式实现 ConcurrencySafe() 一律返回 false ——
// 安全是白名单，不是「不是写操作就算只读」。
func (r *Registry) ConcurrencySafe(name string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	t, ok := r.tools[name]
	if !ok {
		return false
	}
	if cs, ok := t.(ConcurrencySaver); ok {
		return cs.ConcurrencySafe()
	}
	return false
}

// CallConcurrencySafe 按这一次调用的参数决定能不能进并发批。
// 工具实现了 CallConcurrencySaver 就以它为准，否则退回按工具名的白名单。
func (r *Registry) CallConcurrencySafe(c Call) bool {
	if r == nil {
		return false
	}
	r.mu.RLock()
	t, ok := r.tools[c.Name]
	r.mu.RUnlock()
	if !ok {
		return false
	}
	if cs, ok := t.(CallConcurrencySaver); ok {
		return cs.CallConcurrencySafe(c.Input)
	}
	if cs, ok := t.(ConcurrencySaver); ok {
		return cs.ConcurrencySafe()
	}
	return false
}

// WritePaths 返回这一次调用声明的写入路径。没实现或解析不出时是空。
func (r *Registry) WritePaths(c Call) []string {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	t, ok := r.tools[c.Name]
	r.mu.RUnlock()
	if !ok {
		return nil
	}
	wt, ok := t.(WriteTarget)
	if !ok {
		return nil
	}
	return wt.WritePaths(c.Input)
}

// Specs 返回所有工具的定义，供组装模型上下文时描述可用能力。
//
// 结果按名字排序并缓存：工具表在两次 Register 之间不变时，Specs 与排序结果也
// 逐字节不变，没必要每轮重新调 Name()/Description()/Schema() 再排一遍。返回副本，
// 调用方怎么改都不影响缓存与后续调用。
func (r *Registry) Specs() []Spec {
	r.mu.RLock()
	if r.specsCache != nil {
		out := append([]Spec(nil), r.specsCache...)
		r.mu.RUnlock()
		return out
	}
	r.mu.RUnlock()

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.specsCache != nil {
		return append([]Spec(nil), r.specsCache...)
	}
	out := make([]Spec, 0, len(r.tools))
	for _, t := range r.tools {
		out = append(out, Spec{
			Name:        t.Name(),
			Description: t.Description(),
			Schema:      t.Schema(),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	r.specsCache = out
	return append([]Spec(nil), out...)
}

// Spec 是给模型看的工具声明。
type Spec struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Schema      json.RawMessage `json:"schema"`
}

// fingerprint 是幂等键：同名 + 同参数即视为同一次调用。
func fingerprint(c Call) string {
	h := sha256.Sum256(c.Input)
	return c.Name + ":" + hex.EncodeToString(h[:8])
}

// Invoke 执行一次调用，走完整的七步治理流程。
//
// 顺序刻意这样安排：便宜的检查在前。
// 参数非法不该消耗预算，重复调用不该触发审批，
// 审批通过后超时了要算已用预算。
func (r *Registry) Invoke(ctx context.Context, c Call) Result {
	start := time.Now()

	r.mu.RLock()
	t, ok := r.tools[c.Name]
	r.mu.RUnlock()
	if !ok {
		return done(c, Fail("unknown tool %q", c.Name), start)
	}

	if msg := validate(t.Schema(), c.Input); msg != "" {
		// 参数错误是模型最常犯的错，必须带上具体字段让它自我修正
		res := Fail("invalid arguments for %s: %s", c.Name, msg)
		res.Meta.BadArgs = true
		return done(c, res, start)
	}

	fp := fingerprint(c)
	r.mu.Lock()
	for {
		entry, hit := r.seen[fp]
		if !hit {
			r.seen[fp] = &seenEntry{ready: make(chan struct{})}
			r.repeats[fp] = 1
			break
		}
		if entry.done {
			r.repeats[fp]++
			n := r.repeats[fp]
			if n >= repeatLimit {
				r.mu.Unlock()
				return done(c, Fail(
					"%s was called %d times with identical arguments and returned the same result. "+
						"Repeating it will not produce new information — change your approach or finish.",
					c.Name, n), start)
			}
			r.mu.Unlock()
			// 第 2 次没到拦截线：返回缓存结果，但附一句提示
			prev := entry.res
			prev.Meta.Repeated = true
			prev.CallID = c.ID
			prev.Content = prev.Content + "\n\n(note: you already called this with the same arguments; result is identical)"
			return done(c, prev, start)
		}
		// 首个同参数调用还在跑：占位期不能把空 Result{} 交出去。
		// 挂在完成信号上等它落定，再回到判定循环走「重复调用」逻辑。
		ready := entry.ready
		r.mu.Unlock()
		select {
		case <-ready:
		case <-ctx.Done():
			// 等待期间运行被取消：未跑完的调用不伪造成功，按既有失败风格回填。
			return done(c, Fail("cancelled"), start)
		}
		r.mu.Lock()
	}
	r.mu.Unlock()

	// 写操作先让工具交底：标题、命令、diff。没有这一步，审批只是盲签。
	if t.Writes() {
		if pv, ok := t.(Previewer); ok {
			preview, err := pv.Preview(ctx, c.Input)
			if err != nil {
				return done(c, Fail("%v", err), start)
			}
			if preview.Blocked {
				msg := "operation blocked by policy"
				if preview.Reason != "" {
					msg += ": " + preview.Reason
				}
				r.forget(fp)
				return done(c, Result{Status: StatusDenied, Content: msg}, start)
			}
			c.Preview = preview
		}
	}

	if t.Writes() && r.Approver != nil && !c.Preview.ReadOnly {
		allowed, reason := r.Approver.Approve(ctx, c)
		if !allowed {
			msg := "operation denied by user"
			if reason != "" {
				msg += ": " + reason
			}
			r.forget(fp)
			return done(c, Result{Status: StatusDenied, Content: msg}, start)
		}
	}

	if t.Writes() && r.OnWrite != nil && !c.Preview.ReadOnly {
		r.OnWrite(c)
	}

	timeout := r.Timeout
	if slow, ok := t.(interface{ Timeout() time.Duration }); ok && slow.Timeout() > 0 {
		if timeout <= 0 || slow.Timeout() < timeout {
			timeout = slow.Timeout()
		}
	}
	var execCtx context.Context
	var cancel context.CancelFunc
	if timeout > 0 {
		execCtx, cancel = context.WithTimeout(ctx, timeout)
	} else {
		execCtx, cancel = context.WithCancel(ctx)
	}
	defer cancel()

	res := t.Execute(execCtx, c.Input)

	if res.Status != StatusTimeout && res.Status != StatusCanceled && res.Status != StatusDenied {
		if st, text := statusFromContext(execCtx.Err()); st != "" {
			res = Result{Status: st, Content: text}
		}
	}

	res.CallID = c.ID
	res = r.truncate(t, res)

	r.mu.Lock()
	entry := r.seen[fp]
	if res.Status == StatusOK || res.Status == StatusTimeout {
		if entry == nil {
			entry = &seenEntry{ready: make(chan struct{})}
			r.seen[fp] = entry
		}
		entry.res = res
		entry.done = true
	} else {
		delete(r.seen, fp)
		delete(r.repeats, fp)
	}
	if entry != nil && entry.ready != nil {
		select {
		case <-entry.ready:
		default:
			close(entry.ready)
		}
	}
	r.mu.Unlock()

	return done(c, res, start)
}

// truncate 按工具种类裁结果。
//
// 连续原文（Paged）只留前缀的完整行，页脚不能指向被切掉的中间。
// 日志类仍留头尾：编译输出和命令结果的结论在末尾。
// 头尾两段要写明这不是连续原文，避免模型把它当成从第一行到最后一行。
func (r *Registry) truncate(t Tool, res Result) Result {
	limit := r.MaxResultBytes
	paged := false
	if p, ok := t.(Paged); ok {
		paged = true
		if pl := p.PageLimit(); pl > 0 {
			limit = pl
		}
	}
	if limit <= 0 {
		limit = DefaultMaxResultBytes
	}
	raw := len(res.Content)
	res.Meta.BytesRaw = raw
	if raw <= limit {
		res.Meta.BytesSent = raw
		return res
	}
	// 先留存完整原文，再裁。顺序不能反：裁过之后头尾之外的内容就找不回来了。
	saved := r.saveObservation(res)
	if paged {
		return truncatePrefix(res, limit, saved)
	}
	return truncateHeadTail(res, limit, saved)
}

func (r *Registry) saveObservation(res Result) bool {
	if r.ObservDir == "" || res.CallID == "" {
		return false
	}
	if _, err := SaveObservation(r.ObservDir, res.CallID, []byte(res.Content)); err != nil {
		log.Printf("tool: 留存观察原文失败 call=%s: %v", res.CallID, err)
		return false
	}
	return true
}

// truncatePrefix 只保留开头的完整行。模型看到的行号范围和下一次 offset 必须对得上。
func truncatePrefix(res Result, limit int, saved bool) Result {
	note := "\n... [内容超过单页预算，以上只保留连续前缀。请缩小范围重读]\n"
	if saved {
		note = fmt.Sprintf(
			"\n... [内容超过单页预算，以上只保留连续前缀。需要后续内容时调用 restore_observation(call_id=%q, offset=0)，按返回的 offset 继续]\n",
			res.CallID)
	}
	budget := limit - len(note)
	if budget < 1 {
		budget = limit
	}
	chunk := clipPrefixBytes(res.Content, budget)
	if i := strings.LastIndex(chunk, "\n"); i > 0 {
		chunk = chunk[:i+1]
	}
	res.Content = chunk + note
	res.Status = StatusTruncated
	res.Meta.Truncated = true
	res.Meta.BytesSent = len(res.Content)
	return res
}

// truncateHeadTail 给日志类输出留头尾。标记写明中间不在这段里。
func truncateHeadTail(res Result, limit int, saved bool) Result {
	raw := len(res.Content)
	var marker string
	if saved {
		marker = fmt.Sprintf(
			"\n\n... [中间省略 %s（原文共 %s）。这是头尾两段，不是连续原文。需要时调用 restore_observation(call_id=%q, offset=0)，按返回的 offset 从开头逐页取回] ...\n\n",
			HumanBytes(raw-limit), HumanBytes(raw), res.CallID)
	} else {
		marker = fmt.Sprintf(
			"\n\n... [中间省略 %s（原文共 %s）。这是头尾两段，不是连续原文。这次没有留存原文，请缩小范围重跑] ...\n\n",
			HumanBytes(raw-limit), HumanBytes(raw))
	}
	half := limit / 2
	res.Content = clipPrefixBytes(res.Content, half) + marker + clipSuffixBytes(res.Content, half)
	res.Status = StatusTruncated
	res.Meta.Truncated = true
	res.Meta.BytesSent = len(res.Content)
	return res
}

// clipPrefixBytes 取前 n 个字节，并退回到完整的 UTF-8 字符。
func clipPrefixBytes(s string, n int) string {
	if n >= len(s) {
		return s
	}
	if n < 0 {
		n = 0
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// clipSuffixBytes 取后 n 个字节，并前进到完整的 UTF-8 字符。
func clipSuffixBytes(s string, n int) string {
	if n >= len(s) {
		return s
	}
	i := len(s) - n
	if i < 0 {
		i = 0
	}
	for i < len(s) && !utf8.RuneStart(s[i]) {
		i++
	}
	return s[i:]
}

func done(c Call, res Result, start time.Time) Result {
	res.CallID = c.ID
	if res.Meta.DurationMS == 0 {
		res.Meta.DurationMS = int(time.Since(start).Milliseconds())
	}
	return res
}

// forget 清掉占位的幂等键。被拒或策略拦截的调用没有执行，
// 不该在缓存里留下一条空结果，否则模型重试会拿到假的「相同结果」。
// 同时关闭完成信号：可能挂在占位上等待的并发调用要被唤醒，
// 醒来后发现条目已删，按全新调用重新执行。
func (r *Registry) forget(fp string) {
	r.mu.Lock()
	if entry, hit := r.seen[fp]; hit && entry.ready != nil {
		select {
		case <-entry.ready:
		default:
			close(entry.ready)
		}
	}
	delete(r.seen, fp)
	delete(r.repeats, fp)
	r.mu.Unlock()
}

// Reset 清空去重状态。新一轮用户消息开始时调用，
// 否则上一轮同样的调用会被误判成「重复」。
func (r *Registry) Reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seen = map[string]*seenEntry{}
	r.repeats = map[string]int{}
}

// statusFromContext 把 ctx 的结束原因收成工具结局：超时是超时，取消是已停止。
// 两者不能混：取消再显示「超时」会让人以为是命令太慢而不是自己按了停止。
func statusFromContext(err error) (Status, string) {
	switch {
	case err == nil:
		return "", ""
	case errors.Is(err, context.DeadlineExceeded):
		return StatusTimeout, "超时"
	case errors.Is(err, context.Canceled):
		return StatusCanceled, "已停止"
	default:
		return "", ""
	}
}
