// Package approval 把写操作的审批从「同步 if」变成一条可等待的队列。
//
// 循环在 worker goroutine 里跑，审批必须能跨 goroutine：worker 挂起等，
// 用户在界面上点允许或拒绝，再把结果送回。等待期间按 ctx 取消，
// 所以「停止」不会留下一个永远挂着的审批。
package approval

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"multi-agent-desktop/internal/shellguard"
	"multi-agent-desktop/internal/tool"
	"multi-agent-desktop/internal/workdir"
)

// View 是发给界面的一张审批卡。
type View struct {
	ID        string `json:"id"`
	AgentID   string `json:"agentId"`
	AgentName string `json:"agentName"`
	Tool      string `json:"tool"`
	Title     string `json:"title"`
	Detail    string `json:"detail"`
	Diff      string `json:"diff,omitempty"`
	CreatedAt int64  `json:"createdAt"`
	// Root 是这次调用命中的工作区根（绝对路径）；拿不到根时为空。
	// 「以后都允许」按 工具 + 这个根 记忆，落盘时带回 Manager。
	Root string `json:"root,omitempty"`
	// Sig 是 bash 的命令族签名（如 "go test"）；文件工具为空。
	// 签名解析不出时为空，这条调用不入记忆。
	Sig string `json:"sig,omitempty"`
	// Why 用一句话说清为什么现在要问：当前档位，以及这次为什么不能自动放行。
	Why string `json:"why,omitempty"`
	// RootAgentID / RootAgentName 是这张卡所属的根会话。子会话申请时，
	// AgentID 仍是申请方，根会话用来标明「属于谁」。
	RootAgentID   string `json:"rootAgentId,omitempty"`
	RootAgentName string `json:"rootAgentName,omitempty"`
	// ParentID 是申请方的直接父会话；根会话为空。
	ParentID string `json:"parentId,omitempty"`
}

// Done 是一张卡已经有结果时发给界面的收尾事件。
// 任一侧（桌面、终端、飞书）决定后都会发，另一侧用它收起按钮并展示结果。
type Done struct {
	ID       string `json:"id"`
	Allow    bool   `json:"allow"`
	Remember bool   `json:"remember,omitempty"`
	Project  bool   `json:"project,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// Identity 是申请方在会话树里的位置，由 Manager 在挂卡时补上。
type Identity struct {
	RootID   string
	RootName string
	ParentID string
}

// SessionPersister 把「本会话允许」落到会话存档。只在用户勾选记住时调用，
// 恢复存档走 AllowTool，不会再进这里。
type SessionPersister func(agentID, toolName, rootKey, sig string)

// IdentityLookup 按申请方会话查出根会话和父会话。查找失败时各字段可为空。
type IdentityLookup func(agentID string) Identity

// Mode 是这个会话的权限模式。
//
// 五档语义不重叠，各自对应真实场景：
//   - ask：谨慎模式，每次写操作都问；
//   - auto：默认档，语义对标 Claude Code 的 acceptEdits——只自动放行
//     工作区根内的文件编辑类工具（write_file / edit_file / apply_patch）；
//     bash 与其他写操作不享受自动放行，仍走审批队列；
//   - full：全部放开，写文件和命令都不再询问。对标 bypassPermissions，
//     不是 auto：auto 仍会为 bash / 风险操作挂卡；
//   - readonly：只读，写操作直接拒，不问也不等人；
//   - plan：计划模式，可以读和提出计划，但不能写文件、也不能跑会改环境的命令。
//     只读命令（ls / git status / git diff 等）直接放行；动手要先切回 ask 或 auto。
//
// 注意：full 放开的是审批，不是沙箱。工作目录仍是工具层的硬边界（文件工具不出目录，
// bash 的 cwd 就是它），审批模式不应该能把这条边界放开。
// 无论哪一档，shellguard 对危险命令的拦截都照旧生效（在工具层 Preview /
// Execute 里各查一次；审批中心在放行前也会再查一次，不削弱它）。
type Mode string

const (
	ModeAsk      Mode = "ask"
	ModeAuto     Mode = "auto"
	ModeFull     Mode = "full"
	ModeReadOnly Mode = "readonly"
	ModePlan     Mode = "plan"
)

// ParseMode 把界面传来的字符串收成合法模式。
// 空值与不认识的值回落 auto（新会话 / 未配置会话的默认体验）；
// 已经显式存了 ask / readonly 的会话不会被这里改写——SetMode 落盘的原值
// 仍是合法档，只有缺配置或脏数据才会落到默认档。
func ParseMode(s string) Mode {
	switch Mode(strings.ToLower(strings.TrimSpace(s))) {
	case ModeAsk:
		return ModeAsk
	case ModeFull:
		return ModeFull
	case ModeReadOnly:
		return ModeReadOnly
	case ModePlan:
		return ModePlan
	default:
		return ModeAuto
	}
}

// CycleModes 是 Shift+Tab 与「下一档」的顺序：信任先升后降。
// ask → auto → full → readonly → plan，再回到 ask。
func CycleModes() []Mode {
	return []Mode{ModeAsk, ModeAuto, ModeFull, ModeReadOnly, ModePlan}
}

// NextMode 返回循环里的下一档。不认识的值按 ParseMode 落到 auto 再往下切。
func NextMode(cur Mode) Mode {
	cur = ParseMode(string(cur))
	modes := CycleModes()
	for i, m := range modes {
		if m == cur {
			return modes[(i+1)%len(modes)]
		}
	}
	return ModeAuto
}

// defaultTimeout 是没人处理审批时的兜底上限。
// 以前固定 5 分钟，比 Supervisor 一轮 10 分钟还短，长任务会在最后一步被
// 误判成“等待审批超时”。这里放宽到 30 分钟；真正的取消仍由 ctx 负责，
// 超时依旧按拒绝处理，绝不自动放行。
const defaultTimeout = 30 * time.Minute

// Center 管理所有等待中的审批。
type Center struct {
	mu      sync.Mutex
	emit    func(event string, data any)
	pending map[string]*waiter
	order   []string
	// allowed 记「本会话对这个工具 + 这个根目录以后都放行」。
	// 内层键见 memKey：新语义是「工具 + 命中的工作区根」，不再是裸工具名。
	allowed map[string]map[string]bool
	// modes 是每个会话的权限模式；未配置的会话按 ParseMode 回落 auto。
	modes map[string]Mode
	// roots 是每个会话能碰的目录集合（主目录 + 附加目录，绝对路径）。
	// 由 Manager 在选目录 / 恢复存档时同步过来；auto 档靠它判断文件是否在工作区内。
	roots     map[string]workdir.Roots
	projects  *ProjectStore
	timeout   time.Duration
	seq       atomic.Uint64
	lookup    IdentityLookup
	persister SessionPersister
}

type waiter struct {
	view   View
	autoOK bool
	ch     chan decision
}

type decision struct {
	allow    bool
	remember bool // 本会话记住
	project  bool // 本项目总是允许（落盘，按工作区根隔离）
	reason   string
}

// New 造一个审批中心。emit 为 nil 时不发事件（测试或无人值守）。
func New(emit func(event string, data any)) *Center {
	return &Center{
		emit:    emit,
		pending: map[string]*waiter{},
		allowed: map[string]map[string]bool{},
		modes:   map[string]Mode{},
		roots:   map[string]workdir.Roots{},
		timeout: defaultTimeout,
	}
}

// keySep 把「工具名」和「根目录标识」拼成一个内层记忆键。用单元分隔符，
// 不会出现在工具名或普通路径里，避免两段互相串味。
const keySep = "\x1f"

// toolLevelRoot 是拿不到根目录时的退化记忆标识：表示这条记忆只记到工具级，
// 不绑任何根。退化原因见 rootKeyFor 的注释。
const toolLevelRoot = "*"

// memKey 拼内层记忆键。rootKey 为空时退化为工具级记忆；sig 非空时（bash）
// 再追加一段命令族签名，把记忆收敛到「根 + 命令族」而不是整根放行。
func memKey(toolName, rootKey, sig string) string {
	if rootKey == "" {
		rootKey = toolLevelRoot
	}
	parts := []string{toolName, rootKey}
	if sig != "" {
		parts = append(parts, sig)
	}
	return strings.Join(parts, keySep)
}

// SetRoots 同步一个会话的工作区根目录集合。main 为主工作目录，extra 为附加目录。
// main 为空时清掉这个会话的根（此后 auto 档无法判定目标是否在工作区内，
// 保守回落到询问）。目录非法时保留旧值不动。
func (c *Center) SetRoots(agentID, main string, extra []string) {
	if c == nil || agentID == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if strings.TrimSpace(main) == "" {
		delete(c.roots, agentID)
		return
	}
	roots, err := workdir.NewRoots(main, extra...)
	if err != nil {
		return
	}
	c.roots[agentID] = roots
}

// rootsOf 读一个会话的根目录集合，返回副本。
func (c *Center) rootsOf(agentID string) workdir.Roots {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := append(workdir.Roots(nil), c.roots[agentID]...)
	return out
}

// SetIdentityLookup 挂上会话树查询。Approve 建卡时用来填写根会话和父会话。
func (c *Center) SetIdentityLookup(fn IdentityLookup) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.lookup = fn
	c.mu.Unlock()
}

// SetSessionPersister 挂上「本会话允许」的落盘函数。用户勾选记住时，
// 按段（bash）或按工具调用；与 project-allow.json 是两套清单，不要混用。
func (c *Center) SetSessionPersister(fn SessionPersister) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.persister = fn
	c.mu.Unlock()
}

func (c *Center) identityOf(agentID string) Identity {
	if c == nil {
		return Identity{}
	}
	c.mu.Lock()
	fn := c.lookup
	c.mu.Unlock()
	if fn == nil || agentID == "" {
		return Identity{}
	}
	return fn(agentID)
}

func (c *Center) persistSession(agentID, toolName, rootKey, sig string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	fn := c.persister
	c.mu.Unlock()
	if fn == nil {
		return
	}
	fn(agentID, toolName, rootKey, sig)
}

// SetMode 改一个会话的权限模式。
func (c *Center) SetMode(agentID string, m Mode) {
	if c == nil || agentID == "" {
		return
	}
	c.mu.Lock()
	c.modes[agentID] = ParseMode(string(m))
	c.mu.Unlock()
}

// ModeOf 读一个会话当前的权限模式。未配置 / 脏值回落默认档 auto。
func (c *Center) ModeOf(agentID string) Mode {
	if c == nil {
		return ModeAuto
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return ParseMode(string(c.modes[agentID]))
}

// SetTimeout 改等待上限，测试用；<=0 表示不改。
func (c *Center) SetTimeout(d time.Duration) {
	if d > 0 {
		c.timeout = d
	}
}

// Approver 返回绑定了某个会话的审批器，交给这个会话的工具注册表。
func (c *Center) Approver(agentID, agentName string) tool.Approver {
	return &sessionApprover{c: c, id: agentID, name: agentName}
}

type sessionApprover struct {
	c    *Center
	id   string
	name string
}

func (a *sessionApprover) Approve(ctx context.Context, call tool.Call) (bool, string) {
	return a.c.Approve(ctx, a.id, a.name, call)
}

// Approve 阻塞到用户决定、ctx 取消或超时。
func (c *Center) Approve(ctx context.Context, agentID, agentName string, call tool.Call) (bool, string) {
	if c == nil {
		return true, ""
	}
	// 权限模式先于逐次审批。readonly / plan 直接拒写，不要挂一张没人能批的卡；
	// auto 只放工作区内的文件编辑，放不出去的继续走下面的审批队列；
	// full 在过完 shellguard 之后直接放行，不再挂卡。
	mode := c.ModeOf(agentID)
	switch mode {
	case ModeReadOnly:
		return false, "这个会话是只读模式，不执行写操作。要改东西先把权限模式改成谨慎模式或自动。"
	case ModePlan:
		if planBlocked(call.Name, callCommand(call)) {
			return false, "这个会话是计划模式，只阅读和给出计划，不修改文件、也不执行会改动环境的命令。要把权限改成谨慎模式或自动后再动手。"
		}
		// 只读命令在计划模式直接放行，不必再问一次。
		return true, ""
	case ModeAuto:
		if c.autoAllow(agentID, call) {
			return true, ""
		}
	}
	// shellguard 前置且优先：哪怕这条命令以前勾过「以后都允许」，或当前是
	// full，高危命令照样拒。判定顺序固定为 shellguard →（full 直接放行）→
	// 记忆 → 询问，任何一步拒绝即终止。
	if call.Name == "bash" {
		if blocked, reason := shellguard.Check(callCommand(call)); blocked {
			return false, "operation blocked by policy: " + reason
		}
	}
	if mode == ModeFull {
		return true, ""
	}
	rootKey := c.rootKeyFor(agentID, call.Name, call)
	// bash 按段收敛命令族签名：带 && / ; / | 的命令必须每一段都记过才放行。
	// 解析不出、或任一段是 git push 这类永不记忆的命令时，不走记忆、仍询问。
	sig := ""
	var bashSigs []string
	bashSigsOK := false
	if call.Name == "bash" {
		bashSigs, bashSigsOK = commandSignatures(callCommand(call))
		if bashSigsOK {
			sig = strings.Join(bashSigs, " ; ")
		}
	}
	if call.Name == "bash" {
		if bashSigsOK && !containsNeverRemember(bashSigs) && c.rememberedAll(agentID, call.Name, rootKey, bashSigs) {
			return true, ""
		}
		if bashSigsOK && !containsNeverRemember(bashSigs) && c.projectAllowedAll(rootKey, call.Name, bashSigs) {
			return true, ""
		}
	} else if c.remembered(agentID, call.Name, rootKey, sig) {
		return true, ""
	} else if c.projectAllowed(rootKey, call.Name, sig) {
		return true, ""
	}
	id := fmt.Sprintf("ap-%d-%d", time.Now().UnixNano(), c.seq.Add(1))
	ident := c.identityOf(agentID)
	rootID, rootName := ident.RootID, ident.RootName
	if rootID == "" {
		rootID = agentID
	}
	if rootName == "" && rootID == agentID {
		rootName = agentName
	}
	view := View{
		ID:            id,
		AgentID:       agentID,
		AgentName:     agentName,
		Tool:          call.Name,
		Title:         call.Preview.Title,
		Detail:        call.Preview.Detail,
		Diff:          call.Preview.Diff,
		CreatedAt:     time.Now().Unix(),
		Root:          rootKey,
		Sig:           sig,
		Why:           approvalWhy(mode, call),
		RootAgentID:   rootID,
		RootAgentName: rootName,
		ParentID:      ident.ParentID,
	}
	if view.Title == "" {
		view.Title = call.Name
	}
	w := &waiter{view: view, autoOK: c.autoAllow(agentID, call), ch: make(chan decision, 1)}

	c.mu.Lock()
	c.pending[id] = w
	c.order = append(c.order, id)
	c.mu.Unlock()
	c.emitEvent("tool.approval", view)

	failReason := ""
	defer func() {
		if c.dropIfPending(id) {
			c.emitDone(Done{ID: id, Allow: false, Reason: failReason})
		}
	}()

	// 等待上限跟会话生命周期对齐：ctx 带 deadline（长会话/看门狗）时以
	// 剩余时间为准，没有 deadline 才用默认上限。注意这只是等待时长的边界，
	// 不会把没人批的写操作放过去——任何一路超时/取消都是拒绝。
	wait := c.timeout
	if dl, ok := ctx.Deadline(); ok {
		wait = time.Until(dl)
	}
	if wait <= 0 {
		wait = time.Millisecond
	}

	select {
	case d := <-w.ch:
		if d.allow && (d.remember || d.project) {
			// 签名解析不出的 bash 不入记忆；git push 等永不进清单。
			// 复合命令按段记，记住 ls 不会连带放行 ls && git push。
			if call.Name == "bash" {
				if bashSigsOK {
					for _, sigs := range rememberableSignatures(bashSigs) {
						if d.remember {
							c.remember(agentID, call.Name, rootKey, sigs)
							c.persistSession(agentID, call.Name, rootKey, sigs)
						}
						if d.project {
							_ = c.rememberProject(rootKey, call.Name, sigs)
						}
					}
				}
			} else {
				if d.remember {
					c.remember(agentID, call.Name, rootKey, sig)
					c.persistSession(agentID, call.Name, rootKey, sig)
				}
				if d.project {
					_ = c.rememberProject(rootKey, call.Name, sig)
				}
			}
		}
		return d.allow, d.reason
	case <-ctx.Done():
		failReason = "这一轮已停止，审批取消"
		return false, failReason
	case <-time.After(wait):
		failReason = "等待审批超时"
		return false, failReason
	}
}

// fileWriteTools 是 auto 档可以自动放行的「工作区内文件编辑类」工具白名单。
// bash 不在里面：命令执行仍按规则走审批，危险命令由 shellguard 在工具层拦截。
var fileWriteTools = map[string]bool{
	"write_file":  true,
	"edit_file":   true,
	"apply_patch": true,
}

// autoAllow 判定 auto 档能不能直接放行这一次调用。
//
// 放行条件必须同时成立：
//  1. 工具在文件编辑白名单里（bash、外部 ACP 请求、其他内部写工具都不在）；
//  2. 会话登记了工作区根，且调用涉及的每个路径都落在根内。
//
// 任何一条不成立都返回 false，落回审批队列——auto 不是 bypassPermissions。
// 拿不到根目录时无法证明目标在工作区内，保守询问，不放行。
func (c *Center) autoAllow(agentID string, call tool.Call) bool {
	if call.Name == "bash" || !fileWriteTools[call.Name] {
		return false
	}
	roots := c.rootsOf(agentID)
	if len(roots) == 0 {
		return false
	}
	paths := callPaths(call)
	if len(paths) == 0 {
		return false
	}
	for _, p := range paths {
		abs, err := roots.Resolve(p)
		if err != nil || !roots.Contains(abs) {
			return false
		}
	}
	return true
}

// rootKeyFor 算出这次调用要记到哪个根目录上。
//
// 命中具体根时返回该根的绝对路径；拿不到根（会话没登记目录、路径解析失败、
// 工具不在记忆范围内）时返回空串，记忆退化为工具级——不绑根，只记这个工具。
// 退化是不得已：没有根上下文就无法把记忆限定到某个目录，宁可记宽一点，
// 也不在审批时凭空造一个根。
//
// bash 的 cwd 就是主根（附加目录只给文件工具读写），所以 bash 的记忆绑主根：
// 同主根记住后不再问，换主根仍然要问。
func (c *Center) rootKeyFor(agentID, toolName string, call tool.Call) string {
	roots := c.rootsOf(agentID)
	if len(roots) == 0 {
		return ""
	}
	if toolName == "bash" {
		return roots.Main()
	}
	if !fileWriteTools[toolName] {
		return ""
	}
	for _, p := range callPaths(call) {
		abs, err := roots.Resolve(p)
		if err != nil {
			continue
		}
		if root := containingRoot(roots, abs); root != "" {
			return root
		}
	}
	return ""
}

// containingRoot 返回包含 abs 的最具体（最长）根；都不包含时返回空串。
func containingRoot(roots workdir.Roots, abs string) string {
	best := ""
	for _, root := range roots {
		rel, err := filepath.Rel(root, abs)
		if err != nil {
			continue
		}
		if rel == "." || (!strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel)) {
			if len(root) > len(best) {
				best = root
			}
		}
	}
	return best
}

// callCommand 抽出 bash 调用的 command 参数。解析失败返回空串——
// 空串过不了 shellguard（它对空串放行），后续仍有审批队列兜底，不会因此误放。
func callCommand(call tool.Call) string {
	if len(call.Input) == 0 {
		return ""
	}
	var in struct {
		Command string `json:"command"`
	}
	if err := json.Unmarshal(call.Input, &in); err != nil {
		return ""
	}
	return in.Command
}

// callPaths 从调用入参里抽出文件路径。只认文件编辑工具用的两种形状：
// 单文件 {"path": ...}，补丁批量 {"patches": [{"path": ...}, ...]}。
// 解析失败或没有路径时返回空切片，调用方按保守处理。
func callPaths(call tool.Call) []string {
	if len(call.Input) == 0 {
		return nil
	}
	var in struct {
		Path    string `json:"path"`
		Patches []struct {
			Path string `json:"path"`
		} `json:"patches"`
	}
	if err := json.Unmarshal(call.Input, &in); err != nil {
		return nil
	}
	var out []string
	if strings.TrimSpace(in.Path) != "" {
		out = append(out, in.Path)
	}
	for _, p := range in.Patches {
		if strings.TrimSpace(p.Path) != "" {
			out = append(out, p.Path)
		}
	}
	return out
}

// Decide 是界面按下的那一下。remember 表示本会话以后不再问这个工具。
func (c *Center) Decide(id string, allow, remember bool, reason string) error {
	return c.Apply(id, decision{allow: allow, remember: remember, reason: reason})
}

// ApplyProject 允许本次，并写入「本项目总是允许」。
func (c *Center) ApplyProject(id, reason string) error {
	return c.Apply(id, decision{allow: true, project: true, reason: reason})
}

// Apply 送出一条完整决定（本次 / 本会话 / 本项目）。
func (c *Center) Apply(id string, d decision) error {
	c.mu.Lock()
	w, ok := c.pending[id]
	if !ok {
		c.mu.Unlock()
		return fmt.Errorf("审批已失效或已完成")
	}
	delete(c.pending, id)
	for i, cur := range c.order {
		if cur == id {
			c.order = append(c.order[:i], c.order[i+1:]...)
			break
		}
	}
	c.mu.Unlock()

	select {
	case w.ch <- d:
	default:
	}
	c.emitDone(Done{ID: id, Allow: d.allow, Remember: d.remember, Project: d.project, Reason: d.reason})
	return nil
}

// ResolvePendingForMode 按刚切到的档位收口还挂着的卡。
// ask 原样保留；auto 只放行本来就符合自动档的文件编辑（工作区根内），
// bash 与越界写仍等人决定；full 全部放行；readonly / plan 一律拒绝。
func (c *Center) ResolvePendingForMode(agentID string, m Mode) {
	if c == nil || agentID == "" {
		return
	}
	type item struct {
		id     string
		autoOK bool
	}
	c.mu.Lock()
	var list []item
	for _, id := range c.order {
		w, ok := c.pending[id]
		if !ok || w.view.AgentID != agentID {
			continue
		}
		list = append(list, item{id: id, autoOK: w.autoOK})
	}
	c.mu.Unlock()
	for _, it := range list {
		switch m {
		case ModeAuto:
			if !it.autoOK {
				continue
			}
			_ = c.Decide(it.id, true, false, "已切到自动")
		case ModeFull:
			_ = c.Decide(it.id, true, false, "已切到全部放开")
		case ModeReadOnly:
			_ = c.Decide(it.id, false, false, "已切到只读")
		case ModePlan:
			_ = c.Decide(it.id, false, false, "已切到计划模式")
		}
	}
}

// Pending 返回还没决定的审批，界面打开时用来补状态。
func (c *Center) Pending() []View {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]View, 0, len(c.order))
	for _, id := range c.order {
		if w, ok := c.pending[id]; ok {
			out = append(out, w.view)
		}
	}
	return out
}

// Forget 清掉某个会话的「本会话允许」，删除会话时调用。
func (c *Center) Forget(agentID string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	delete(c.allowed, agentID)
	c.mu.Unlock()
}

// remembered 查「这个工具 + 这个根 (+ 命令族签名)」是否已经记过放行。
//
// 兼容说明：旧版存档的内层键是裸工具名（没有根标识）。新查找按 memKey 拼键，
// 裸工具名永远不会命中新键——也就是说旧记录不会造成跨根误放行。恢复存档时
// Manager 会把裸工具名的旧条目丢弃并记日志，不在这里静默当成工具级通配。
func (c *Center) remembered(agentID, toolName, rootKey, sig string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.allowed[agentID] != nil && c.allowed[agentID][memKey(toolName, rootKey, sig)]
}

// rememberedAll 要求每一段签名都已单独记过。空列表或任一段缺失都算没记住。
func (c *Center) rememberedAll(agentID, toolName, rootKey string, sigs []string) bool {
	if len(sigs) == 0 {
		return false
	}
	for _, sig := range sigs {
		if !c.remembered(agentID, toolName, rootKey, sig) {
			return false
		}
	}
	return true
}

// AllowTool 记下「本会话对这个工具 + 这个根 (+ 签名) 以后都放行」。
// 恢复落盘的放行清单时调它。rootKey 为空表示退化到工具级记忆（见 rootKeyFor）。
func (c *Center) AllowTool(agentID, toolName, rootKey, sig string) {
	if c == nil || agentID == "" || toolName == "" {
		return
	}
	c.remember(agentID, toolName, rootKey, sig)
}

func (c *Center) remember(agentID, toolName, rootKey, sig string) {
	c.mu.Lock()
	if c.allowed[agentID] == nil {
		c.allowed[agentID] = map[string]bool{}
	}
	c.allowed[agentID][memKey(toolName, rootKey, sig)] = true
	c.mu.Unlock()
}

// dropIfPending 在等待结束时清掉还挂着的卡片。正常 Decide / Apply 已经删过，
// 这时返回 false，避免超时路径再发一张重复的收尾事件。
func (c *Center) dropIfPending(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, still := c.pending[id]; !still {
		return false
	}
	delete(c.pending, id)
	for i, cur := range c.order {
		if cur == id {
			c.order = append(c.order[:i], c.order[i+1:]...)
			break
		}
	}
	return true
}

func (c *Center) projectAllowed(rootKey, toolName, sig string) bool {
	s := c.projectStore()
	if s == nil || rootKey == "" {
		return false
	}
	return s.Has(rootKey, toolName, sig)
}

func (c *Center) projectAllowedAll(rootKey, toolName string, sigs []string) bool {
	s := c.projectStore()
	if s == nil || rootKey == "" {
		return false
	}
	return s.HasAll(rootKey, toolName, sigs)
}

func (c *Center) rememberProject(rootKey, toolName, sig string) error {
	s := c.projectStore()
	if s == nil || rootKey == "" {
		return nil
	}
	return s.Allow(rootKey, toolName, sig)
}

func (c *Center) emitDone(d Done) {
	c.emitEvent("tool.approval.done", d)
}

func (c *Center) emitEvent(name string, data any) {
	if c == nil || c.emit == nil {
		return
	}
	c.emit(name, data)
}

// approvalWhy 用当前档位说明为什么这张卡会出现。不把内部签名、记忆键写进去。
func approvalWhy(mode Mode, call tool.Call) string {
	switch mode {
	case ModeAsk:
		if call.Name == "bash" {
			return "当前是谨慎模式：执行命令需要你确认。"
		}
		return "当前是谨慎模式：每次写操作都需要你确认。"
	case ModeAuto:
		if call.Name == "bash" {
			return "当前是自动模式：工作区内改文件不用问，但执行命令仍需要你确认。"
		}
		return "当前是自动模式：这次写操作不在工作区根内，或不是自动放行的文件编辑，需要你确认。"
	default:
		if call.Name == "bash" {
			return "这条命令还没有被本会话或本项目允许过，需要你确认。"
		}
		return "这次写操作还没有被本会话或本项目允许过，需要你确认。"
	}
}
