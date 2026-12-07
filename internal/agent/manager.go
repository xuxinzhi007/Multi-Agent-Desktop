package agent

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"multi-agent-desktop/internal/approval"
	"multi-agent-desktop/internal/audit"
	"multi-agent-desktop/internal/llm"
	"multi-agent-desktop/internal/loop"
	"multi-agent-desktop/internal/mcp"
	"multi-agent-desktop/internal/memory"
	"multi-agent-desktop/internal/tool"
	"multi-agent-desktop/internal/wire"
)

type Status string

const (
	StatusIdle    Status = "idle"
	StatusRunning Status = "running"
	StatusQueued  Status = "queued"
	StatusDone    Status = "done"
	StatusError   Status = "error"
	// StatusBlocked 表示 agent 停下来了，在等用户操作（工具审批、需要输入等）。
	// 与 running 的区别：running 是它自己在动，blocked 是它在看你。
	StatusBlocked Status = "blocked"
)

// Agent 是一个独立的 agent 会话，持有自己的历史、模型和取消函数。
type Agent struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Role 是给人看的简介（侧栏里那一行）。Persona 单独存模型指令后，
	// 系统提示不再把 Role 当职责注入；Persona 空时回落 Role，旧存档语义不变。
	Role string `json:"role"`
	// Persona 是给模型的系统指令（"你是X，职责Y"）。空表示没单独设过。
	// 由 set_profile / create_agent 的 persona 参数写入，与 Role 解耦。
	Persona   string        `json:"persona,omitempty"`
	Color     string        `json:"color"`
	Status    Status        `json:"status"`
	CreatedAt int64         `json:"createdAt"`
	Messages  []llm.Message `json:"messages"`
	// HistoryRev 在历史被整段换掉时加一。翻页用的绝对下标只在同一代里有效。
	HistoryRev int    `json:"historyRev,omitempty"`
	QueueLen   int    `json:"queueLen"` // 排队中的消息数
	Backend    string `json:"backend"`  // loop / mock。旧的 claude / codex 读入后按 loop 跑
	// Runtime 是执行体：""/native/loop 走进程内 loop，acp 走外部 ACP 进程。
	// 不复用 Backend 表达：Backend 描述模型通道，Runtime 描述执行位置。
	Runtime string     `json:"runtime,omitempty"`
	ACP     *ACPConfig `json:"acp,omitempty"`
	WorkDir string     `json:"workDir,omitempty"` // 会话级工作目录，空则回落 Manager.workDir

	// 运行时连接状态（只读、不落盘）。重启回到 ""。
	// 取值："" | starting | running | idle | error；失败原因见 runtimeError。
	runtimeState string `json:"-"`
	runtimeError string `json:"-"`
	// ExtraDirs 是主目录之外声明的工作区根。JSON 键保留 extraDirs 兼容旧存档：
	// 旧数据只带这个字段也能直接读，语义统一为「主目录 + 已声明的附加根」。
	// 文件工具、跨根检索覆盖整组根；bash 默认在主目录跑，可用 cwd 切到某个已声明根内。
	ExtraDirs []string    `json:"extraDirs,omitempty"`
	LLMCfg    *llm.Config `json:"llmCfg,omitempty"`    // 会话级模型配置，nil 则回落 Manager.llmCfg
	Knowledge []string    `json:"knowledge,omitempty"` // 附加的知识笔记 ID 列表
	// BlockedReason 是「在等人」的原因，仅 Status == blocked 时有值
	BlockedReason string `json:"blockedReason,omitempty"`
	// ParentID 是创建它的会话。空表示用户自己建的，侧栏里和别人平级。
	ParentID string `json:"parentId,omitempty"`
	// Depth 是派活的嵌套层数。用户自己建的会话为 0，被派出去的子会话是父会话 +1。
	// 到 maxDelegateDepth 就不再提供 ask_agent / create_agent / delegate 工具。
	Depth int `json:"depth,omitempty"`
	// Worktree 是这个会话的独立工作树路径。空表示和主仓库共用目录。
	// 有值时 WorkDir 指向它，工具和 shell 都在里面跑。
	Worktree       string `json:"worktree,omitempty"`
	WorktreeBranch string `json:"worktreeBranch,omitempty"`
	// WorktreeRepo 是主仓库根目录，回收 worktree 时用。
	WorktreeRepo string `json:"worktreeRepo,omitempty"`
	// WorktreeFrom 是切到 worktree 之前的工作目录，关掉隔离时还原。
	WorktreeFrom string `json:"worktreeFrom,omitempty"`
	// BioPinned 为真时，简介是用户写的，一轮结束不再覆盖。
	BioPinned bool `json:"bioPinned,omitempty"`
	// PermissionMode 是这个会话的权限档（ask / auto / full / readonly / plan）。
	// 空等于 auto。必须落盘：之前只存在审批中心的内存 map 里，
	// 用户选了自动，重启后又变回每次问。
	PermissionMode string `json:"permissionMode,omitempty"`
	// AllowedTools 是本会话勾过「以后都放行」的工具名。同样要落盘。
	AllowedTools []string `json:"allowedTools,omitempty"`
	// Proposal 是一轮结束后建议改成的简介。采用前不替换现在这一行。
	Proposal string `json:"proposal,omitempty"`
	// CtxSummary 是窗口快满时自动压缩出来的摘要；CtxCovered 是它覆盖到第几条消息。
	// 发给模型的是「CtxSummary + Messages[CtxCovered:]」，Messages 本身保持完整，
	// 界面上的对话一条不少。手动 /compact 会直接改写 Messages，并把这两个字段清零。
	CtxSummary string `json:"ctxSummary,omitempty"`
	CtxCovered int    `json:"ctxCovered,omitempty"`

	// 以下是运行时指标，不落盘（Save 时归零）
	StartedAt  int64          `json:"-"` // 本轮开始的 Unix 秒
	QueuedAt   int64          `json:"-"` // 进入排队的 Unix 秒，0 表示当前没在排队
	LastTool   string         `json:"-"` // 最近一次工具调用名
	liveTools  []liveToolCall `json:"-"` // 本轮已开始、尚未结束的工具
	turnPhase  string         `json:"-"` // thinking | tool | streaming，仅本轮运行时
	Chars      int            `json:"-"` // 本轮已生成字符数
	LastError  string         `json:"-"` // 最近一次错误内容
	turnKind   string         `json:"-"` // ok / error / stopped，本轮结束原因，给等待方读
	turnReason string         `json:"-"`
	// turnEphemeral 为本轮来自群聊或飞书：输入不写入 Messages。
	turnEphemeral bool `json:"-"`
	// turnFromFeishu 为本轮来自飞书进线：系统提示里的飞书说明只在这时出现。
	turnFromFeishu bool `json:"-"`
	// turnReply 是群聊/飞书这类不写入 Messages 的回合给出的回复，供 settle 回给等待方。
	turnReply  string `json:"-"`
	workerGone bool   `json:"-"`
	// BusyPlace 非空表示这一轮是在答某个群，值是群名。不落盘。
	BusyPlace string `json:"-"`

	mu     sync.Mutex         `json:"-"`
	cancel context.CancelFunc `json:"-"`
	runCtx context.Context    `json:"-"` // 本轮执行上下文，停止后仍保留到 settle，避免把排队消息折进已打断的一轮
	queue  chan PromptRequest `json:"-"` // 待处理消息队列
	// steerCh 是本轮进程内 loop 的插话通知通道：入队新消息时非阻塞发一个信号，
	// 让正在跑的工具立刻被接管。仅私有 loop 回合持有，run 结束置 nil；
	// 群回合、ACP/CLI 运行时与临时子会话都不挂。不落盘、重启后不保留。
	steerCh chan struct{}   `json:"-"`
	aside   []llm.Message   `json:"-"` // 旁问问答，等检查点并进主循环历史
	folded  []PromptRequest `json:"-"` // 已插进当前这一轮、等它结束再回复的消息
	later   []PromptRequest `json:"-"` // 群消息，等当前这一轮结束再单独跑
	done    chan struct{}   `json:"-"` // worker 退出信号
	// testHookPanic 仅测试用：在 execute 入口注入 panic，
	// 验证 worker 的 recover 真的让 goroutine 活下来。
	testHookPanic func()
}

// KnowledgeProvider 是 agent 包对知识库的最小依赖（避免反向依赖具体存储实现）。
// View 返回该 agent 该看到的知识库 prompt 段。
type KnowledgeProvider interface {
	View(agentID, role string, knowledgeIDs []string, recentText string, budget int) (block string, ids []string)
}

// NoteBook 是可选的知识库写入面。实现它的存储会让 save_note 写进正在运行的进程，
// 界面才能收到更新。直接改 JSONL 文件只会落在磁盘上，页面仍是旧的。
type NoteEdit struct {
	ID       string
	Title    string
	Body     string
	Tags     []string
	SetTitle bool
	SetBody  bool
	SetTags  bool
}

type NoteBook interface {
	// 返回 wire.KnowledgeNoteEvent 而不是 map：这两个返回值直接就是
	// knowledge.changed 的负载，以前用 map 时发送端和前端各写一份 key，
	// 改字段漏一边不报错。
	// ListNotes 仍留 map：它只用于工具内部列表展示，不发事件，
	// 改它会连带拖进下游一大片筛选逻辑，不在本轮范围。
	SaveNote(title, body string, tags []string) (wire.KnowledgeNoteEvent, error)
	UpdateNote(edit NoteEdit) (wire.KnowledgeNoteEvent, error)
	DeleteNote(id string) error
	ListNotes() []map[string]any
}

// Emitter 把事件推给前端。由 server 层注入，避免 agent 直连 WS。
type Emitter func(event string, data any)

// Manager 管理所有 agent 会话，并发安全。
type Manager struct {
	mu     sync.RWMutex
	agents map[string]*Agent
	order  []string
	llmCfg llm.Config
	// preferredMode 是用户上次选中的审批档。新建会话沿用它。
	preferredMode string
	providers     []llm.Config
	emit          Emitter
	store         string     // 调用方传入的路径（通常是 agents.json），空则不持久化
	sqlStore      *sessionDB // 同目录 sessions.db；就绪后读写都走这里，不再写 JSON
	imageDir      string     // 图片字节目录，与会话存档分开
	observDir     string     // 工具输出原文目录，供 context 折叠后还原
	// mcps 是外部 MCP Server 的连接池。工具在本应用之外执行，
	// 每轮 prompt 只把已就绪的那部分包进工具表。
	mcps      *mcp.Manager
	workDir   string // CLI agent 默认工作目录
	knowledge KnowledgeProvider
	// memory 是会话事件日志库（memory.db）；nil 表示未启用（测试/无数据目录）。
	memory   *memory.Store
	skills   SkillStore
	channels ChannelRoster
	feishuOn bool
	// approvals 是写操作审批中心；nil 表示不审批（测试/无界面）。
	approvals *approval.Center
	// audit 记录有副作用的工具调用；nil 表示不记录。
	audit *audit.Log
	// waiting 记录 ask_agent 的等待边：fromID -> toID。用来拦住互相等待。
	waiting map[string]string
	// routed 记录转发出去、还没结束的目标。
	routed map[string][]string
	// worktreeMode 决定谁在选目录时自动开独立 git 工作树：children(默认) / all / off。
	// 默认（children）和 off 都不自动隔离，子会话共用父会话检出；
	// all 才会给每个新会话自动建工作树。显式隔离（delegate isolated 等）不受此限制。
	worktreeMode string
	// running 是全局并发执行的名额。同时跑多个 agent 会同时拉起多个模型流，
	// 每个还各开一棵工作树，不限量会把用户机器拖死。nil 表示不限（测试）。
	running chan struct{}

	// testModel / testTools 仅测试用：替换进程内 loop 的模型调用器并追加测试工具。
	// 生产路径恒为 nil，外部不得设置。
	testModel      loop.Model
	testAside      loop.Model
	testTools      []tool.Tool
	pluginTools    func(workDir, agentID string) []tool.Tool
	extraTools     func(workDir, agentID string) []tool.Tool
	externalSkills bool
	externalMCP    bool

	// cacheMu 保护下面两个「每轮系统提示」的只读缓存：避免每轮 loop 都去读盘。
	// 键都带 workDir，/new、/compact 切目录后自然换键；内容变化靠 mtime 指纹。
	cacheMu       sync.Mutex
	guideCache    map[string]guideCacheEntry
	skillCatCache map[string]skillCatalogCacheEntry

	// saveMu 串行化本进程的落盘：Create/SetAgent*/Delete 都会 goSave。
	// SQLite 路径靠事务保护；JSON 回退路径仍靠这把锁避免交错截断。
	saveMu      sync.Mutex
	saveStateMu sync.Mutex
	saveRunning bool
	saveDirty   bool
	// loadedCanon 是本进程上次从磁盘读到、或自己成功写入的会话规范快照哈希。
	// 落盘时只覆盖哈希变了的会话，其它进程新增或改过的会话保持磁盘原样。
	loadedCanon map[string]string
	// ctxCalib 按 agentID 保存「本地估算 vs 上游实测 prompt_tokens」的配对样本，
	// 用来校准状态栏 / /context 的上下文占用率。只影响展示，不影响任何真实用量。
	// 懒初始化；字段本身用指针，读路径上不需要额外加锁。
	ctxCalib *ctxCalibrator
	// cps 是文件工具写入前的检查点（在数据目录语义下由 Manager 持有，不进仓库）。
	cps      map[string]*agentCheckpoints
	cpsMu    sync.Mutex
	assistMu sync.Mutex
	// saveWG 跟踪异步 Save，测试可用 waitSaves 等待落盘结束。
	saveWG sync.WaitGroup
	// workerWG 跟踪每个 agent 的 workerLoop 协程；WaitWorkers 供退出/测试排干。
	workerWG sync.WaitGroup
}

func NewManager(cfg llm.Config, emit Emitter) *Manager {
	return &Manager{
		agents:        make(map[string]*Agent),
		llmCfg:        cfg,
		emit:          emit,
		worktreeMode:  "children",
		loadedCanon:   make(map[string]string),
		guideCache:    make(map[string]guideCacheEntry),
		skillCatCache: make(map[string]skillCatalogCacheEntry),
	}
}

// SetWorkDir 设置 CLI agent 默认工作目录。

// SetPluginTools 注入外部可执行插件提供的动态工具表。
func (m *Manager) SetPluginTools(fn func(workDir, agentID string) []tool.Tool) {
	m.mu.Lock()
	m.pluginTools = fn
	m.mu.Unlock()
}

// SetExtraTools 注入内置扩展工具（飞书等）。和插件工具分开，避免 CLI 重载插件时把它清掉。
func (m *Manager) SetExtraTools(fn func(workDir, agentID string) []tool.Tool) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.extraTools = fn
	m.mu.Unlock()
}

// SetKnowledge 注入知识库；传 nil 表示不注入（测试/无数据目录）。
func (m *Manager) SetKnowledge(k KnowledgeProvider) {
	m.mu.Lock()
	m.knowledge = k
	m.mu.Unlock()
}

// SetMemory 注入会话日志库；传 nil 表示不启用日志检索。
func (m *Manager) SetMemory(s *memory.Store) {
	m.mu.Lock()
	m.memory = s
	m.mu.Unlock()
}

// Memory 返回记忆库，没装时为 nil。
func (m *Manager) Memory() *memory.Store {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.memory
}

// SetApprovals 注入审批中心。nil 表示写操作不审批。
// 同时把会话树查询和「本会话允许」落盘接到审批中心，这样桌面、终端、飞书
// 走同一条记住路径，不会只在其中一个入口落盘。
func (m *Manager) SetApprovals(c *approval.Center) {
	m.mu.Lock()
	m.approvals = c
	m.mu.Unlock()
	if c == nil {
		return
	}
	c.SetIdentityLookup(func(agentID string) approval.Identity {
		rootID := m.RootID(agentID)
		ident := approval.Identity{RootID: rootID}
		if a, ok := m.Get(agentID); ok {
			ident.ParentID = a.Snapshot().ParentID
		}
		if rootID != "" {
			if a, ok := m.Get(rootID); ok {
				ident.RootName = a.Snapshot().Name
			}
		}
		return ident
	})
	c.SetSessionPersister(func(agentID, toolName, rootKey, sig string) {
		m.RememberTool(agentID, toolName, rootKey, sig)
	})
}

// Approvals 返回审批中心，没装时为 nil。
func (m *Manager) Approvals() *approval.Center {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.approvals
}

// SetAudit 注入审计日志。nil 表示不记录。
func (m *Manager) SetAudit(l *audit.Log) {
	m.mu.Lock()
	m.audit = l
	m.mu.Unlock()
}

// Audit 返回审计日志，没装时为 nil。
func (m *Manager) Audit() *audit.Log {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.audit
}

func (m *Manager) NoteBook() NoteBook {
	m.mu.RLock()
	defer m.mu.RUnlock()
	nb, _ := m.knowledge.(NoteBook)
	return nb
}

func (m *Manager) Emit(event string, data any) {
	if m.emit != nil {
		m.emit(event, data)
	}
}

// SetObservDir 指定工具输出原文放在哪。空则不做上下文折叠（宁可多花 token，
// 也不能折叠了却还原不了）。
func (m *Manager) SetObservDir(dir string) {
	m.mu.Lock()
	m.observDir = dir
	m.mu.Unlock()
}

// SetMCP 接入外部 MCP Server。nil 表示没有配置，工具表里就不会出现 mcp__*。
func (m *Manager) SetMCP(mcps *mcp.Manager) {
	m.mu.Lock()
	m.mcps = mcps
	m.mu.Unlock()
}

func (m *Manager) MCP() *mcp.Manager {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.mcps
}

func (m *Manager) ObservDir() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.observDir
}

// SetImageDir 指定图片字节放在哪。空则带图的消息存不下来。
func (m *Manager) SetImageDir(dir string) {
	m.mu.Lock()
	m.imageDir = dir
	m.mu.Unlock()
}

func (m *Manager) ImageDir() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.imageDir
}

func uniqueAgentID(now int64, existing map[string]*Agent) string {
	id := fmt.Sprintf("agent-%d", now)
	if _, ok := existing[id]; !ok {
		return id
	}
	for n := 2; ; n++ {
		next := fmt.Sprintf("agent-%d-%d", now, n)
		if _, ok := existing[next]; !ok {
			return next
		}
	}
}

// SetFeishuOn 只记下桌面是否接了飞书机器人，不再把飞书说明写进每一轮系统提示。
// 飞书那一行只在 FromFeishu 的回合里出现。
func (m *Manager) SetFeishuOn(on bool) {
	m.mu.Lock()
	m.feishuOn = on
	m.mu.Unlock()
}

func (m *Manager) FeishuOn() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.feishuOn
}

// Load 从磁盘恢复 agent。

// AttachNote 把知识笔记附加到 agent（幂等，重复 attach 不新增）。
func (m *Manager) AttachNote(agentId, noteId string) error {
	a, ok := m.Get(agentId)
	if !ok {
		return fmt.Errorf("agent %s not found", agentId)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, id := range a.Knowledge {
		if id == noteId {
			return nil // 已存在，幂等返回
		}
	}
	a.Knowledge = append(a.Knowledge, noteId)
	m.goSave()
	return nil
}

// DetachNote 从 agent 移除知识笔记。
func (m *Manager) DetachNote(agentId, noteId string) error {
	a, ok := m.Get(agentId)
	if !ok {
		return fmt.Errorf("agent %s not found", agentId)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for i, id := range a.Knowledge {
		if id == noteId {
			a.Knowledge = append(a.Knowledge[:i], a.Knowledge[i+1:]...)
			m.goSave()
			return nil
		}
	}
	return nil
}

// GetKnowledge 返回 agent 附加的知识笔记 ID 列表。
func (m *Manager) GetKnowledge(agentId string) []string {
	a, ok := m.Get(agentId)
	if !ok {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.Knowledge...)
}

// SetBlocked 把 agent 标记为「在等人」（工具审批、需要输入等）。
// reason 会随状态事件推给前端。
func (m *Manager) SetBlocked(id, reason string) error {
	a, ok := m.Get(id)
	if !ok {
		return fmt.Errorf("agent %s not found", id)
	}
	a.mu.Lock()
	// 只有运行中或排队中的 agent 才会被阻塞；idle/done/error 不该被覆盖
	if a.Status != StatusRunning && a.Status != StatusQueued && a.Status != StatusBlocked {
		a.mu.Unlock()
		return nil
	}
	a.Status = StatusBlocked
	a.BlockedReason = reason
	a.mu.Unlock()
	m.emit("agent.status", wire.StatusEvent{ID: id, Status: string(StatusBlocked)})
	return nil
}

// Unblock 解除阻塞，恢复为运行中。
func (m *Manager) Unblock(id string) error {
	a, ok := m.Get(id)
	if !ok {
		return fmt.Errorf("agent %s not found", id)
	}
	a.mu.Lock()
	if a.Status != StatusBlocked {
		a.mu.Unlock()
		return nil
	}
	a.Status = StatusRunning
	a.BlockedReason = ""
	a.mu.Unlock()
	m.emit("agent.status", wire.StatusEvent{ID: id, Status: string(StatusRunning)})
	return nil
}

var palette = []string{"#5b9dff", "#3ecf8e", "#e8a33d", "#c47aff", "#ff7a8a", "#4dd0e1"}

func (m *Manager) Create(id, name, role string) *Agent {
	return m.create(id, name, role, "")
}

// CreateInheriting 新建一个继承当前选中模型的会话。用户手动新建走这里。
func (m *Manager) CreateInheriting(id, name, role string) *Agent {
	a := m.createWith(id, name, role, "", true)
	if mode := m.PreferredPermission(); mode != "" {
		m.writePermission(a.ID, mode)
	}
	return a
}

// SetPreferredPermission 记下新建会话要沿用的审批档。空串清掉。
func (m *Manager) SetPreferredPermission(mode string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.preferredMode = strings.TrimSpace(mode)
	m.mu.Unlock()
}

// PreferredPermission 返回上次选中、要带给新建会话的审批档。
func (m *Manager) PreferredPermission() string {
	if m == nil {
		return ""
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.preferredMode
}

func (m *Manager) create(id, name, role, parentID string) *Agent {
	return m.createWith(id, name, role, parentID, false)
}

func (m *Manager) createWith(id, name, role, parentID string, inheritLLM bool) *Agent {
	m.mu.Lock()
	defer m.mu.Unlock()

	if id == "" {
		id = uniqueAgentID(time.Now().UnixNano(), m.agents)
	}
	if name == "" {
		name = fmt.Sprintf("Agent %d", len(m.order)+1)
	}
	if role == "" {
		role = "通用开发助手"
	}

	a := &Agent{
		ID:        id,
		Name:      name,
		Role:      role,
		Color:     palette[len(m.order)%len(palette)],
		Status:    StatusIdle,
		CreatedAt: time.Now().Unix(),
		Messages:  nil, // 系统提示每轮由 loop 现拼；不再把 leftover systemPromptFor 写进历史。
		Backend:   "loop",
		ParentID:  parentID,
		queue:     make(chan PromptRequest, 32),
		done:      make(chan struct{}),
	}
	// 新会话直接继承当前选中的模型，不留在「没选模型」的空档。
	// 空档下 EffectiveLLM 返回零值配置，会话跑不起来，用户还得手动再选一次。
	// 只在用户显式新建时继承；程序内部建的子会话由调用方自己定（见 delegate / create_agent）。
	if inheritLLM {
		if cfg := m.llmCfg; cfg.Provider != "" {
			cfg = llm.ApplyDefaults(cfg)
			a.LLMCfg = &cfg
			if cfg.Provider == llm.DoubaoCLIProvider {
				a.Backend = "doubao"
			}
		}
	}

	m.agents[id] = a
	m.order = append(m.order, id)

	// 启动 worker goroutine 消费队列
	m.workerWG.Add(1)
	go a.workerLoop(m)

	go m.emit("agent.created", a.viewMap())
	m.goSave() // 异步保存
	return a
}

// RemoteSession 是另一边执行端上的会话快照。这边只拿来显示和把输入送回去。
type RemoteSession struct {
	ID       string
	Name     string
	Role     string
	Status   Status
	WorkDir  string
	ParentID string
	Messages []llm.Message
	LLM      *llm.Config
}

// AdoptRemote 把执行端已有的会话放进本进程名单。
// 不写盘、不起 worker。真正的那一轮仍在执行端里跑。
func (m *Manager) AdoptRemote(s RemoteSession) {
	if m == nil || s.ID == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if a, ok := m.agents[s.ID]; ok {
		a.mu.Lock()
		if s.Name != "" {
			a.Name = s.Name
		}
		if s.Role != "" {
			a.Role = s.Role
		}
		if s.Status != "" {
			a.Status = s.Status
		}
		if s.WorkDir != "" {
			a.WorkDir = s.WorkDir
		}
		if s.ParentID != "" {
			a.ParentID = s.ParentID
		}
		if s.LLM != nil && s.LLM.Provider != "" {
			cfg := *s.LLM
			a.LLMCfg = &cfg
		}
		a.mu.Unlock()
		return
	}
	a := &Agent{
		ID:        s.ID,
		Name:      s.Name,
		Role:      s.Role,
		Color:     palette[len(m.order)%len(palette)],
		Status:    s.Status,
		CreatedAt: time.Now().Unix(),
		Messages:  append([]llm.Message(nil), s.Messages...),
		Backend:   "loop",
		WorkDir:   s.WorkDir,
		ParentID:  s.ParentID,
		LLMCfg:    s.LLM,
		queue:     make(chan PromptRequest, 1),
		done:      make(chan struct{}),
	}
	if a.Status == "" {
		a.Status = StatusIdle
	}
	m.agents[s.ID] = a
	m.order = append(m.order, s.ID)
}

// NoteRemoteStatus 记下执行端推过来的状态。不在这边另开一轮。
func (m *Manager) NoteRemoteStatus(id, status string) {
	if m == nil || id == "" || status == "" {
		return
	}
	a, ok := m.Get(id)
	if !ok {
		return
	}
	a.mu.Lock()
	a.Status = Status(status)
	a.mu.Unlock()
}

// AppendRemoteMessage 把执行端已经写入会话的一句补到本地快照，切过去才看得到。
func (m *Manager) AppendRemoteMessage(id string, msg llm.Message) {
	if m == nil || id == "" {
		return
	}
	a, ok := m.Get(id)
	if !ok {
		return
	}
	a.mu.Lock()
	a.Messages = append(a.Messages, msg)
	a.mu.Unlock()
}

// ReplaceRemoteMessages 用执行端上的最近一页盖住本地快照。
// 接在已有执行端上时，名单接口不带对话，不补这一页，切过去就是空的。
func (m *Manager) ReplaceRemoteMessages(id string, msgs []llm.Message) {
	if m == nil || id == "" {
		return
	}
	a, ok := m.Get(id)
	if !ok {
		return
	}
	a.mu.Lock()
	a.Messages = append([]llm.Message(nil), msgs...)
	a.mu.Unlock()
}

// newTransientAgent 造一个不进会话名单的临时 Agent（read 类子任务专用）。
//
// 与 createWith 的区别，逐条对应「不落常驻会话」的要求：
//   - 不写 m.agents / m.order，Save 序列化时自然不会带上它；
//   - 不起 workerLoop，没有常驻消费 goroutine；
//   - 不发 agent.created，前端侧栏看不到；
//   - 不触发 goSave，不往会话存档写任何记录。
//
// 对象只活在本次派活的 goroutine 里，runTransientRead 结束后即可被 GC 回收。
func (m *Manager) newTransientAgent(parent *Agent, name, role, workDir string, extra []string) *Agent {
	cfg := parent.EffectiveLLM(m)
	if cfg.Provider == "" {
		cfg = m.LLMConfig()
	}
	a := &Agent{
		ID:        uniqueAgentID(time.Now().UnixNano(), m.agents),
		Name:      name,
		Role:      role,
		Color:     palette[0],
		Status:    StatusRunning,
		CreatedAt: time.Now().Unix(),
		Backend:   supervisorChildBackend,
		Depth:     parent.Depth + 1,
		ParentID:  parent.ID,
		WorkDir:   workDir,
		ExtraDirs: append([]string(nil), extra...),
		queue:     make(chan PromptRequest, 32),
		done:      make(chan struct{}),
	}
	if cfg.Provider != "" {
		copy := cfg
		a.LLMCfg = &copy
	}
	return a
}

// ErrAssistBusy 表示主会话和它的飞书助手都在忙，调用方等一轮结束再要。
var ErrAssistBusy = errors.New("busy")

const assistCap = 3

// Assist 给一条飞书消息挑会话。主会话空闲就用它，否则用它名下空闲的助手。
// 没有空闲助手时新建一个，沿用主会话的模型和工作目录。超过 assistCap 个助手则返回 ErrAssistBusy。
// busy 是飞书已经派出去、还没还的会话。
func (m *Manager) Assist(parentID string, busy map[string]bool) (string, error) {
	return m.assistFor(parentID, "", busy)
}

// AssistPreferring 选一个会话答飞书，优先用上次答同一个聊天的那个。
//
// 为什么需要：飞书里连发两条时，第一条还在跑，第二条若落到另一个助手，
// 两者各存各的 Messages，用户看到的就是「接不上上一条」。
// 复用同一个执行体（让它排队）才能保住上下文。
// prefer 为空退化成普通 Assist。
func (m *Manager) AssistPreferring(parentID, prefer string, busy map[string]bool) (string, error) {
	return m.assistFor(parentID, prefer, busy)
}

func (m *Manager) assistFor(parentID, prefer string, busy map[string]bool) (string, error) {
	if m == nil {
		return "", fmt.Errorf("会话还没准备好")
	}
	m.assistMu.Lock()
	defer m.assistMu.Unlock()

	parent, ok := m.Get(parentID)
	if !ok {
		return "", fmt.Errorf("agent %s not found", parentID)
	}
	if agentFree(parent.Snapshot(), busy) {
		return parentID, nil
	}
	// 上次就是这个助手答的，且它还活着：接着用。
	// 即使它在忙也交回去，让它排队，不换人——换人就丢上下文。
	if prefer != "" && prefer != parentID {
		for _, a := range m.List() {
			sn := a.Snapshot()
			if sn.ID == prefer && (sn.ParentID == parentID || sn.ID == parentID) {
				return sn.ID, nil
			}
		}
	}
	var helpers int
	for _, a := range m.List() {
		sn := a.Snapshot()
		if !isFeishuHelper(sn, parentID) {
			continue
		}
		helpers++
		if agentFree(sn, busy) {
			return sn.ID, nil
		}
	}
	if helpers >= assistCap || len(m.childAgents()) >= maxChildAgents {
		return "", ErrAssistBusy
	}
	from := parent.Snapshot()
	name := helperName(m, from.Name)
	role := fmt.Sprintf("协助「%s」直接回答飞书里的一条消息。", from.Name)
	created := m.create("", name, role, parentID)
	// 模型要跟着父会话真正在用的那份，而不是只看它有没有显式选过。
	// 父会话用全局默认时 LLMCfg 是 nil，旧写法会让助手开出来就没模型，
	// 第一条消息必失败（截图里的「未选模型和文件夹」就是这么来的）。
	cfg := parent.EffectiveLLM(m)
	if cfg.Provider == "" {
		cfg = m.LLMConfig()
	}
	if cfg.Provider != "" {
		_ = m.SetAgentLLM(created.ID, cfg)
	}
	dir := parent.EffectiveWorkDir(m)
	if dir == "" {
		dir = m.defaultWorkDir()
	}
	if dir != "" {
		_ = m.SetAgentWorkDir(created.ID, dir)
	}
	// 权限模式也跟着父会话，否则助手会回到逐次审批，
	// 在飞书里又变成「等一张看不见的卡」。这一份同样落盘。
	m.inheritPermission(created.ID, parentID)
	return created.ID, nil
}

func agentFree(sn *Agent, busy map[string]bool) bool {
	if sn == nil || busy[sn.ID] {
		return false
	}
	switch sn.Status {
	case StatusRunning, StatusQueued, StatusBlocked:
		return false
	default:
		return sn.QueueLen == 0
	}
}

func isFeishuHelper(sn *Agent, parentID string) bool {
	return sn != nil && sn.ParentID == parentID && strings.Contains(sn.Name, "的协助")
}

func helperName(m *Manager, parentName string) string {
	for i := 1; i <= assistCap; i++ {
		name := fmt.Sprintf("%s的协助%d", parentName, i)
		if _, err := m.FindByName(name); err != nil {
			return name
		}
	}
	return fmt.Sprintf("%s的协助", parentName)
}

// CreateWithBackend 新建一个指定 backend 的 agent。
func (m *Manager) CreateWithBackend(id, name, role, backend string) *Agent {
	a := m.CreateInheriting(id, name, role)
	a.mu.Lock()
	// 继承了豆包 CLI 的会话，后端必须是 doubao：它的工具循环在 CLI 进程里，
	// 不能再按 loop 拼我们自己的工具注册表。调用方传的 backend 只在不是 doubao 时生效。
	if a.Backend != "doubao" {
		a.Backend = backend
	}
	a.mu.Unlock()
	return a
}

type PromptRequest struct {
	AgentID string `json:"agentId"`
	Text    string `json:"text"`
	// ChannelID 非空表示这条 prompt 来自群聊，回复要写回该频道。
	// 这一轮不写入本会话的 Messages。
	ChannelID string `json:"channelId,omitempty"`
	// ChannelName 是群名，会话上用它写「正在某个群里回答」。
	ChannelName string `json:"channelName,omitempty"`
	// Context 是这一轮给模型看的群上文或飞书房间记录。不写入会话记录。
	Context string `json:"-"`
	// FromFeishu 表示本轮来自飞书进线。飞书原文和房间记录只作为本轮的
	// 不信任输入，不写入本会话的 Messages。飞书系统提示也只在这类回合出现。
	FromFeishu bool `json:"-"`
	// FeishuChatID 用于把飞书回合的检查点与私聊检查点分开。
	FeishuChatID string `json:"-"`
	// FeishuJoin 为真表示这是主动接话的群：系统提示用「不用别人 @」那套措辞。
	FeishuJoin bool `json:"-"`
	// FeishuGroup 为真表示这条来自群聊。输出是公开的，
	// 系统提示要约束「不写本机细节、不拿工具输出当答案」。
	FeishuGroup bool `json:"-"`
	// Images 是这一轮附上的图。发出前会落成 Blocks。
	Images []llm.ImageIn `json:"images,omitempty"`
	// Blocks 是已经落盘的图和穿插的字。不进前端请求。
	Blocks []llm.Block `json:"-"`
	// Done 在这条消息执行结束后关闭。ask_agent 用它等待对方回复。
	Done chan struct{} `json:"-"`
	// outcome 非空时，结束原因写在这里再关闭 Done。只关闭 Done 时，等待方分不清正常回复和异常退出。
	outcome *promptOutcome `json:"-"`
	// Ctx 取消时这一轮也停。飞书回复和 ask 用它把停止传进模型请求。
	Ctx context.Context `json:"-"`
}

// promptOutcome 是主 agent 等子 agent 时拿到的那一次信号。
// finish 只会发生一次：正常回复、报错、停止、会话退出都走这里。
type promptOutcome struct {
	once sync.Once
	done chan struct{}
	base int
	text string
	err  string
}

func (o *promptOutcome) finish(text, err string) {
	if o == nil {
		return
	}
	o.once.Do(func() {
		o.text = text
		o.err = err
		close(o.done)
	})
}

func complete(req PromptRequest, text, err string) {
	if req.outcome != nil {
		req.outcome.finish(text, err)
		return
	}
	if req.Done != nil {
		close(req.Done)
	}
}

// RunPrompt 入队并等到这条消息结束。不写 ChannelID，回复留在该会话里。
func (m *Manager) RunPrompt(ctx context.Context, agentID, text string) (string, error) {
	return m.RunTurn(ctx, PromptRequest{AgentID: agentID, Text: text})
}

// RunBlocks 入队一条带图的消息并等到结束。图已经在 Blocks 里。
func (m *Manager) RunBlocks(ctx context.Context, agentID, text string, blocks []llm.Block) (string, error) {
	return m.RunTurn(ctx, PromptRequest{AgentID: agentID, Text: text, Blocks: blocks})
}

// RunTurn 入队一条 PromptRequest 并等到结束。飞书进线走这条，避免把房间记录写入 Messages。
func (m *Manager) RunTurn(ctx context.Context, req PromptRequest) (string, error) {
	out := &promptOutcome{done: make(chan struct{})}
	req.Done = out.done
	req.outcome = out
	if req.Ctx == nil {
		req.Ctx = ctx
	}
	if err := m.Prompt(ctx, req); err != nil {
		return "", err
	}
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-out.done:
	}
	if out.err != "" {
		return "", fmt.Errorf("%s", out.err)
	}
	return out.text, nil
}

// ShowTurn 把一条带图的用户消息和一句回复写进会话，不调用模型。
func (m *Manager) ShowTurn(agentID, text string, blocks []llm.Block, reply string) error {
	a, ok := m.Get(agentID)
	if !ok {
		return fmt.Errorf("agent %s not found", agentID)
	}
	now := time.Now().Unix()
	var user, ans llm.Message
	var hasUser, hasAns bool
	a.mu.Lock()
	if text != "" || len(blocks) > 0 {
		user = llm.Message{Role: "user", Content: text, Blocks: blocks, Timestamp: now}
		a.Messages = append(a.Messages, user)
		hasUser = true
	}
	if reply != "" {
		ans = llm.Message{Role: "assistant", Content: reply, Timestamp: now}
		a.Messages = append(a.Messages, ans)
		hasAns = true
	}
	a.mu.Unlock()
	if hasUser {
		m.emit("agent.message", wire.MessageEvent{ID: a.ID, Message: user})
	}
	if hasAns {
		m.emit("agent.message", wire.MessageEvent{ID: a.ID, Message: ans})
	}
	m.goSave()
	return nil
}

// Prompt 给某个 agent 发一条消息。如果 agent 空闲立即执行，否则排队。
func (m *Manager) Prompt(ctx context.Context, req PromptRequest) error {
	a, ok := m.Get(req.AgentID)
	if !ok {
		return fmt.Errorf("agent %s not found", req.AgentID)
	}
	if len(req.Images) > 0 {
		blocks, err := llm.Accept(m.ImageDir(), req.Images)
		if err != nil {
			return err
		}
		req.Blocks = append(req.Blocks, blocks...)
		req.Images = nil
	}
	if req.ChannelID == "" && !req.FromFeishu && a.acceptsSteer() {
		switch ClassifySteer(req.Text) {
		case SteerStop:
			return m.handleSteerStop(a, req)
		case SteerStopAll:
			return m.handleSteerStopAll(a, req)
		default:
			// 中途回车只排队：等当前工具跑完再并进同一轮，不另开模型、不自动拆后台任务，也不打断正在跑的调用。
			if err := a.enqueueQueued(req); err != nil {
				return fmt.Errorf("agent %s: %w", req.AgentID, err)
			}
			return nil
		}
	}
	if err := a.enqueue(req); err != nil {
		return fmt.Errorf("agent %s: %w", req.AgentID, err)
	}
	a.mu.Lock()
	queued := a.Status == StatusIdle
	if queued {
		a.Status = StatusQueued
		// 记下进入排队的时刻：界面靠它区分「刚排队」和「卡住了」。
		// 两者长得一样，但处置方式完全不同。
		a.QueuedAt = time.Now().Unix()
	}
	a.mu.Unlock()
	// emit 必须在解锁之后。
	//
	// 订阅者（main.go 的 emitToWindow、以及将来任何想知道
	// 「这个 agent 现在什么状态」的回调）会调 Get/Snapshot，
	// 那是要拿 a.mu 的。持锁调用就是自己锁自己：
	// 整个 agent 永久停在 queued，界面显示「排队中」但 worker 再也动不了。
	if queued {
		m.emit("agent.status", wire.StatusEvent{ID: a.ID, Status: string(StatusQueued)})
	}
	return nil
}

// Stop 只取消当前正在看的这个会话的执行并清空它的队列。
// 相关子会话和转发出去的会话默认继续跑；要一起停用 StopRelated。
func (m *Manager) Stop(id string) bool {
	// 只停当前这一轮，不清排队消息；打断后 worker 会按顺序继续取队列。
	return m.stopIDs([]string{id}, false)
}

// StopRelated 停止这个会话、它名下的子会话，以及它正在等待或转发出去的会话。
func (m *Manager) StopRelated(id string) bool {
	if _, ok := m.Get(id); !ok {
		return false
	}
	ids := []string{id}
	ids = append(ids, m.descendants(id)...)
	ids = append(ids, m.linked(id)...)
	for _, child := range m.descendants(id) {
		ids = append(ids, m.linked(child)...)
	}
	return m.stopIDs(ids, true)
}

func (m *Manager) stopIDs(ids []string, drainQueue bool) bool {
	seen := map[string]bool{}
	stopped := false
	for _, cur := range ids {
		if cur == "" || seen[cur] {
			continue
		}
		seen[cur] = true
		b, ok := m.Get(cur)
		if !ok {
			continue
		}
		if drainQueue {
			b.StopAll()
		} else {
			b.stop()
		}
		m.emit("agent.status", b.statusPayload(StatusIdle))
		stopped = true
	}
	return stopped
}

func (m *Manager) linked(id string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	if to := m.waiting[id]; to != "" {
		out = append(out, to)
	}
	out = append(out, m.routed[id]...)
	return append([]string(nil), out...)
}

func (m *Manager) noteRoute(from, to string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.routed == nil {
		m.routed = map[string][]string{}
	}
	for _, id := range m.routed[from] {
		if id == to {
			return
		}
	}
	m.routed[from] = append(m.routed[from], to)
}

func (m *Manager) dropForward(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for from, tos := range m.routed {
		kept := make([]string, 0, len(tos))
		for _, to := range tos {
			if to != id {
				kept = append(kept, to)
			}
		}
		if len(kept) == 0 {
			delete(m.routed, from)
		} else {
			m.routed[from] = kept
		}
	}
}

// Route 把一段原文转给另一个会话。
// 发给对方的是「来自谁的转发」，不在发送方历史里再塞一条假的用户消息。
func (m *Manager) Route(fromId, toId, text string) error {
	from, ok := m.Get(fromId)
	if !ok {
		return fmt.Errorf("agent %s not found", fromId)
	}
	to, ok := m.Get(toId)
	if !ok {
		return fmt.Errorf("agent %s not found", toId)
	}

	line := fmt.Sprintf("%s转给%s：%s", from.Name, to.Name, text)
	note := llm.Message{
		Role:      "assistant",
		Content:   line,
		Timestamp: time.Now().Unix(),
	}
	from.mu.Lock()
	from.Messages = append(from.Messages, note)
	from.mu.Unlock()
	m.emit("agent.message", wire.MessageEvent{ID: from.ID, Message: note})
	m.goSave()

	m.noteRoute(fromId, toId)
	if err := m.Prompt(context.Background(), PromptRequest{
		AgentID: toId,
		Text:    line,
	}); err != nil {
		m.clearRoute(fromId, toId)
		return err
	}
	return nil
}

func (m *Manager) clearRoute(from, to string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	kept := make([]string, 0, len(m.routed[from]))
	for _, id := range m.routed[from] {
		if id != to {
			kept = append(kept, id)
		}
	}
	if len(kept) == 0 {
		delete(m.routed, from)
	} else {
		m.routed[from] = kept
	}
}

// FindByName 按会话名字找 agent。重名时返回错误，避免问错人。

// beginAsk 记下 from 正在等 to。已经形成环就拒绝。
func (m *Manager) beginAsk(from, to string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.waiting == nil {
		m.waiting = map[string]string{}
	}
	for cur := to; cur != ""; cur = m.waiting[cur] {
		if cur == from {
			return fmt.Errorf("对方正在等你回复，不能再反过来问")
		}
	}
	m.waiting[from] = to
	return nil
}

func (m *Manager) endAsk(from string) {
	m.mu.Lock()
	delete(m.waiting, from)
	m.mu.Unlock()
}

// workerLoop 每个 agent 一个，循环消费队列。
//
// 每次 execute 都必须有 recover。
// 没有的话，任何一处 panic（比如 CLI 输出格式变化导致的无检查类型断言）
// 都会让这个 goroutine 直接死掉：queue 还在收消息，但再没人消费，
// 界面上表现为「发出去一直排队，永远不动」——
// 而且没有任何错误提示，因为 panic 发生在后台，用户看不到。
//
// 宁可让这一条消息失败并报错，也不能让 worker 消失。
func (a *Agent) workerLoop(m *Manager) {
	defer m.workerWG.Done()
	defer a.abandon()
	for {
		select {
		case <-a.done:
			return
		case req := <-a.queue:
			if !m.acquireSlot(a, req) {
				a.settle(m, req)
				continue
			}
			a.runSafely(m, req)
			m.releaseSlot()
			a.settle(m, req)
			m.dropForward(a.ID)
			for a.playLater(m) {
			}
		}
	}
}

// maxConcurrentRuns 是全局同时执行的会话数上限。
//
// 为什么需要它：每个会话跑起来就是一条模型流 + 一棵可能的 git 工作树。
// 6 个子会话被一次 delegate 拉起来时，机器上会同时有 6 条流在跑，
// 内存和 CPU 都被抽干，用户看到的是「整个应用卡死」。
// 定 3：留出用户主会话 + 一个子任务 + 余量的余步。
const maxConcurrentRuns = 3

// SetMaxConcurrent 改全局并发上限。n <= 0 表示不限（测试用）。
func (m *Manager) SetMaxConcurrent(n int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if n <= 0 {
		m.running = nil
		return
	}
	m.running = make(chan struct{}, n)
}

// acquireSlot 拿一个全局执行名额。名额满时在队列里等，不影响用户看已有回复。
// ctx 取消（用户点了停止）时不进入执行，返回 false，调用方不该再释放。
func (m *Manager) acquireSlot(a *Agent, req PromptRequest) bool {
	m.mu.RLock()
	slots := m.running
	m.mu.RUnlock()
	if slots == nil {
		return true
	}
	parent := req.Ctx
	if parent == nil {
		parent = context.Background()
	}
	select {
	case slots <- struct{}{}:
		// 名额在 runSafely 结束后由 releaseSlot 归还。
		return true
	case <-parent.Done():
		a.mu.Lock()
		a.Status = StatusIdle
		a.BusyPlace = ""
		a.mu.Unlock()
		complete(req, "", "已停止")
		return false
	case <-a.done:
		// 会话已停止（done 在 stop() 里关闭）。排队中的请求如果只等
		// parent.Done()，而 parent 是 Background（比如测试/内部入队），
		// 就永远醒不过来，worker 也就永远退不出——门禁与关停都会被拖死。
		a.mu.Lock()
		a.Status = StatusIdle
		a.BusyPlace = ""
		a.mu.Unlock()
		complete(req, "", "已停止")
		return false
	}
}

// releaseSlot 归还一个执行名额。没拿过（不限并发）时是空操作。
// 非阻塞发送：并发上限被中途调小时，多出来的名额直接丢掉，不会把 worker 卡死。
func (m *Manager) releaseSlot() {
	m.mu.RLock()
	slots := m.running
	m.mu.RUnlock()
	if slots == nil {
		return
	}
	select {
	case <-slots:
	default:
	}
}

// runSafely 执行一条消息，panic 转成可见的错误。
func (a *Agent) runSafely(m *Manager, req PromptRequest) {
	defer func() {
		if r := recover(); r != nil {
			m.finish(a, StatusError, fmt.Sprintf(
				"执行时发生内部错误（worker 已恢复）：%v", r))
			// 清空队列，避免后续消息重复触发同一个 panic
			a.drainQueue()
		}
	}()
	a.execute(m, req)
}

// drainQueue 丢弃排队中的消息并把队列长度同步给界面。
func (a *Agent) drainQueue() {
	a.failQueued("执行时发生内部错误")
}

func (a *Agent) failQueued(reason string) {
	for {
		select {
		case req := <-a.queue:
			complete(req, "", reason)
		default:
			a.mu.Lock()
			a.QueueLen = 0
			a.mu.Unlock()
			return
		}
	}
}

// execute 执行一条消息（阻塞，完成后取下一个）。
func (a *Agent) execute(m *Manager, req PromptRequest) {
	if a.testHookPanic != nil {
		a.testHookPanic()
	}
	m.beginFileCheckpoints(a.ID)
	defer m.endFileCheckpoints(a.ID)
	a.mu.Lock()
	if req.outcome != nil {
		req.outcome.base = len(a.Messages)
	}
	a.turnKind = ""
	a.turnReason = ""
	in := turnFromRequest(req)
	a.turnEphemeral = in.ephemeral()
	a.turnFromFeishu = in.FromFeishu
	a.turnReply = ""
	channelTurn := req.ChannelID != ""
	if channelTurn {
		a.BusyPlace = req.ChannelName
	}
	if in.recordsInSession() {
		a.Messages = append(a.Messages, llm.Message{Role: "user", Content: req.Text, Blocks: req.Blocks, Timestamp: time.Now().Unix()})
	}
	a.Status = StatusRunning
	a.QueueLen = len(a.queue)
	a.QueuedAt = 0
	a.StartedAt = time.Now().Unix()
	a.Chars = 0
	a.LastTool = ""
	a.liveTools = nil
	a.turnPhase = ""
	parent := req.Ctx
	if parent == nil {
		parent = context.Background()
	}
	if parent.Err() != nil {
		a.turnKind = "stopped"
		a.turnReason = "已停止"
		a.Status = StatusIdle
		a.BusyPlace = ""
		a.mu.Unlock()
		m.emit("agent.status", a.statusPayload(StatusIdle))
		return
	}
	runCtx, cancel := context.WithCancel(parent)
	a.cancel = cancel
	a.runCtx = runCtx
	a.mu.Unlock()

	m.emit("agent.status", a.statusPayload(StatusRunning))
	if in.recordsInSession() {
		m.emit("agent.message", wire.MessageEvent{ID: a.ID, Message: llm.Message{Role: "user", Content: req.Text, Blocks: req.Blocks, Timestamp: time.Now().Unix()}})
		m.goSave()
	}

	// 不认识的运行时不按 native 跑。空和旧的 loop 已在 CanonicalRuntime 里收成 native。
	if _, known := CanonicalRuntime(a.Runtime); !known {
		cancel()
		m.finish(a, StatusError, fmt.Sprintf("不认识的运行时 %q，只能是 native 或 acp", strings.TrimSpace(a.Runtime)))
		m.goSave()
		return
	}

	// 空 backend 和旧的 claude / codex 都进 loop。mock 仍走内置假回复。
	backend := canonicalBackend(a.Backend)
	if backend != a.Backend {
		a.mu.Lock()
		a.Backend = backend
		a.mu.Unlock()
	}

	switch {
	case a.EffectiveRuntime() == RuntimeACP:
		a.executeACP(m, runCtx, in)
	case backend == "loop":
		a.executeNativeRuntime(m, runCtx, in)
	case backend == "supervisor":
		a.executeSupervisor(m, runCtx, in)
	case backend == "doubao":
		a.executeDoubao(m, runCtx, in)
	default:
		a.executeMock(m, runCtx, in)
	}

	cancel()
	m.goSave()
}

// executeMock 用内置 mock LLM 执行。
func (a *Agent) executeMock(m *Manager, runCtx context.Context, in turnInput) {
	// 每轮开始时对配置取一次快照：中途改配置只影响下一轮。
	cfg := a.EffectiveLLM(m)
	client := llm.New(cfg)

	a.mu.Lock()
	history := turnHistory(a.Messages, in)
	a.mu.Unlock()
	llm.LoadImages(m.ImageDir(), history)
	history = llm.WithoutRuntimeErrors(history)

	stream, err := client.Stream(runCtx, history)
	if err != nil {
		m.finish(a, StatusError, "调用模型失败："+err.Error())
		return
	}

	var full string
	var tokensIn, tokensOut int
	for chunk := range stream {
		if chunk.Err != "" {
			m.finish(a, StatusError, chunk.Err)
			return
		}
		if chunk.Delta != "" {
			full += chunk.Delta
			a.mu.Lock()
			a.Chars += len(chunk.Delta)
			a.mu.Unlock()
			m.emit("agent.delta", wire.DeltaEvent{ID: a.ID, Delta: chunk.Delta, ChannelID: in.ChannelID})
		}
		if chunk.TokensIn > 0 {
			tokensIn = chunk.TokensIn
		}
		if chunk.TokensOut > 0 {
			tokensOut = chunk.TokensOut
		}
	}

	if runCtx.Err() != nil {
		a.noteStop("已停止")
		a.setIdleOrQueued(m)
		return
	}

	if in.ephemeral() {
		a.noteTurnReply(full)
	}
	if in.ChannelID != "" {
		m.emit("agent.channel.reply", wire.AgentChannelReply{
			ChannelID: in.ChannelID,
			AgentID:   a.ID,
			AgentName: a.Name,
			Text:      full,
		})
		a.setIdleOrQueued(m)
		return
	}
	if in.FromFeishu {
		a.recordSessionReply(m, full)
		a.setIdleOrQueued(m)
		return
	}

	a.mu.Lock()
	a.Messages = append(a.Messages, llm.Message{Role: "assistant", Content: full, Timestamp: time.Now().Unix()})
	a.mu.Unlock()

	m.emit("agent.message", wire.MessageEvent{
		ID:        a.ID,
		Message:   llm.Message{Role: "assistant", Content: full, Timestamp: time.Now().Unix()},
		TokensIn:  tokensIn,
		TokensOut: tokensOut,
	})

	a.setIdleOrQueued(m)
}

func canonicalBackend(b string) string {
	switch b {
	case "", "loop", "claude", "codex":
		return "loop"
	default:
		return b
	}
}

// EffectiveWorkDir 只返回这个会话自己的文件夹。没选就是空，不借用别的会话或一份默认目录。

// AppendSystemMessage 追加一条 system message（用于注入知识库内容）。
func (a *Agent) AppendSystemMessage(content string) {
	a.mu.Lock()
	a.Messages = append(a.Messages, llm.Message{Role: "system", Content: content})
	a.mu.Unlock()
}

func (a *Agent) noteTurnReply(text string) {
	a.mu.Lock()
	a.turnReply = text
	a.mu.Unlock()
}

// recordSessionReply 把飞书这一轮的回复补进会话记录。
// 模型上下文仍只看本房间，不把整段循环历史换进 Messages。
func (a *Agent) recordSessionReply(m *Manager, text string) {
	text = strings.TrimSpace(text)
	if a == nil || m == nil || text == "" {
		return
	}
	msg := llm.Message{Role: "assistant", Content: text, Timestamp: time.Now().Unix()}
	a.mu.Lock()
	a.Messages = append(a.Messages, msg)
	a.mu.Unlock()
	m.emit("agent.message", wire.MessageEvent{ID: a.ID, Message: msg})
	m.goSave()
}

// setIdleOrQueued 设置状态为 idle 或 queued（还有排队消息）。
func (a *Agent) setIdleOrQueued(m *Manager) {
	a.mu.Lock()
	a.BusyPlace = ""
	a.Status = StatusIdle
	a.QueueLen = len(a.queue)
	if len(a.queue) > 0 {
		a.Status = StatusQueued
	}
	st := a.Status
	a.cancel = nil
	a.runCtx = nil
	a.mu.Unlock()
	m.emit("agent.status", a.statusPayload(st))
}

func (m *Manager) finish(a *Agent, st Status, msg string) {
	var note llm.Message
	writeNote := false
	a.mu.Lock()
	a.BusyPlace = ""
	a.Status = st
	a.cancel = nil
	a.runCtx = nil
	if st == StatusError {
		a.LastError = msg
		a.turnKind = "error"
		a.turnReason = msg
		// 失败留在会话里给界面看，但不是助手说过的话，下一轮不会回灌给模型。
		// 群聊/飞书回合不往编程会话里写这条，避免把外部房间的失败记成会话历史。
		if !a.turnEphemeral && strings.TrimSpace(msg) != "" {
			content := llm.RuntimeErrorPrefix + msg
			n := len(a.Messages)
			if n == 0 || a.Messages[n-1].Content != content {
				note = llm.Message{Role: "system", Content: content, Timestamp: time.Now().Unix()}
				a.Messages = append(a.Messages, note)
				writeNote = true
			}
		}
	} else {
		a.LastError = ""
	}
	a.mu.Unlock()

	m.emit("agent.status", a.statusPayload(st))
	if writeNote {
		m.emit("agent.message", wire.MessageEvent{ID: a.ID, Message: note})
	}
	if msg != "" {
		m.emit("agent.error", wire.ErrorEvent{ID: a.ID, Error: msg})
	}
}

// stop 取消当前执行（不清队列，worker 会继续取下一个）。
func (a *Agent) stop() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cancel == nil {
		return false
	}
	a.cancel()
	a.cancel = nil
	return true
}

// StopAll 取消当前执行并清空队列。
func (a *Agent) StopAll() {
	a.stop()
	a.failQueued("已停止")
	a.mu.Lock()
	a.BusyPlace = ""
	if a.Status != StatusIdle {
		a.Status = StatusIdle
	}
	a.mu.Unlock()
}

func (a *Agent) statusPayload(st Status) map[string]any {
	a.mu.Lock()
	defer a.mu.Unlock()
	ev := map[string]any{"id": a.ID, "status": st}
	if a.BusyPlace != "" {
		ev["busy"] = a.BusyPlace
	}
	return ev
}

func (a *Agent) enqueue(req PromptRequest) error {
	return a.enqueueSignal(req, true)
}

// enqueueQueued 把消息排进当前会话，但不发 steer 信号，因此不会取消正在跑的工具。
func (a *Agent) enqueueQueued(req PromptRequest) error {
	return a.enqueueSignal(req, false)
}

func (a *Agent) enqueueSignal(req PromptRequest, signal bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.workerGone {
		complete(req, "", "会话已结束")
		return fmt.Errorf("会话已结束")
	}
	select {
	case a.queue <- req:
		a.QueueLen = len(a.queue)
		if signal && a.steerCh != nil {
			select {
			case a.steerCh <- struct{}{}:
			default:
			}
		}
		return nil
	default:
		return fmt.Errorf("queue full")
	}
}

func (a *Agent) abandon() {
	a.mu.Lock()
	a.workerGone = true
	a.mu.Unlock()
	a.failQueued("会话已结束")
}

func (a *Agent) noteStop(reason string) {
	if reason == "" {
		reason = "已停止"
	}
	a.mu.Lock()
	a.turnKind = "stopped"
	a.turnReason = reason
	a.mu.Unlock()
}

// foldIntoTurn 把排队的本会话消息插进正在跑的这一轮。群消息留到这一轮结束。
// 当前轮已被停止时不要把队列折进来：打断后由 worker 按顺序另开下一轮发出。
func (a *Agent) foldIntoTurn(m *Manager) []llm.Message {
	a.mu.Lock()
	ctx := a.runCtx
	a.mu.Unlock()
	if ctx != nil && ctx.Err() != nil {
		return nil
	}
	var out []llm.Message
	var later []PromptRequest
	for {
		select {
		case req := <-a.queue:
			if req.ChannelID != "" || req.FromFeishu {
				later = append(later, req)
				continue
			}
			msg := llm.Message{Role: "user", Content: req.Text, Blocks: req.Blocks, Timestamp: time.Now().Unix()}
			out = append(out, msg)
			a.mu.Lock()
			a.folded = append(a.folded, req)
			a.QueueLen = len(a.queue)
			a.mu.Unlock()
			m.emit("agent.message", map[string]any{"id": a.ID, "message": msg, "injected": true})
		default:
			a.mu.Lock()
			a.later = append(a.later, later...)
			a.QueueLen = len(a.queue) + len(a.later)
			a.mu.Unlock()
			if len(out) > 0 {
				m.goSave()
			}
			return out
		}
	}
}

func (a *Agent) finishFolded(text, errMsg string) {
	a.mu.Lock()
	folded := a.folded
	a.folded = nil
	a.mu.Unlock()
	for _, req := range folded {
		complete(req, text, errMsg)
	}
}

func (a *Agent) playLater(m *Manager) bool {
	a.mu.Lock()
	if len(a.later) == 0 {
		a.mu.Unlock()
		return false
	}
	req := a.later[0]
	a.later = a.later[1:]
	a.QueueLen = len(a.queue) + len(a.later)
	a.mu.Unlock()
	a.runSafely(m, req)
	a.settle(m, req)
	m.dropForward(a.ID)
	return true
}

func (a *Agent) settle(m *Manager, req PromptRequest) {
	// 用户刚说的那句话不是简介。人设只能由用户或明确的 set_profile / 界面修改。
	if req.outcome == nil {
		if req.Done != nil {
			close(req.Done)
		}
		a.finishFolded("", "")
		return
	}
	sn := a.Snapshot()
	text := lastAssistantTextSince(sn, req.outcome.base)
	if strings.TrimSpace(text) == "" {
		a.mu.Lock()
		text = a.turnReply
		a.mu.Unlock()
	}
	errMsg := ""
	switch sn.turnKind {
	case "error":
		errMsg = sn.turnReason
		if errMsg == "" {
			errMsg = "异常结束"
		}
	case "stopped":
		errMsg = sn.turnReason
		if errMsg == "" {
			errMsg = "已停止"
		}
	default:
		if strings.TrimSpace(text) == "" {
			errMsg = "没有给出文字回复"
		}
	}
	complete(req, text, errMsg)
	a.finishFolded(text, errMsg)
}

// Snapshot 在锁内返回 Agent 的一致性拷贝，供跨 goroutine 读取历史/状态。
// 前端视图与测试都走这里，避免与 worker 的 append 竞争。
func (a *Agent) Snapshot() *Agent {
	a.mu.Lock()
	defer a.mu.Unlock()
	return &Agent{
		ID:             a.ID,
		Name:           a.Name,
		Role:           a.Role,
		Persona:        a.Persona,
		Color:          a.Color,
		Status:         a.Status,
		CreatedAt:      a.CreatedAt,
		Messages:       append([]llm.Message(nil), a.Messages...),
		HistoryRev:     a.HistoryRev,
		QueueLen:       a.QueueLen,
		Backend:        a.Backend,
		Runtime:        DisplayRuntime(a.Runtime),
		ACP:            a.ACP.Copy(),
		WorkDir:        a.WorkDir,
		runtimeState:   a.runtimeState,
		runtimeError:   a.runtimeError,
		ExtraDirs:      append([]string(nil), a.ExtraDirs...),
		LLMCfg:         a.LLMCfg,
		ParentID:       a.ParentID,
		Depth:          a.Depth,
		Worktree:       a.Worktree,
		WorktreeBranch: a.WorktreeBranch,
		WorktreeRepo:   a.WorktreeRepo,
		WorktreeFrom:   a.WorktreeFrom,
		Knowledge:      append([]string(nil), a.Knowledge...),
		BlockedReason:  a.BlockedReason,
		BioPinned:      a.BioPinned,
		PermissionMode: a.PermissionMode,
		AllowedTools:   append([]string(nil), a.AllowedTools...),
		Proposal:       a.Proposal,
		CtxSummary:     a.CtxSummary,
		CtxCovered:     a.CtxCovered,
		StartedAt:      a.StartedAt,
		QueuedAt:       a.QueuedAt,
		LastTool:       a.LastTool,
		Chars:          a.Chars,
		LastError:      a.LastError,
		turnKind:       a.turnKind,
		turnReason:     a.turnReason,
		BusyPlace:      a.BusyPlace,
	}
}

// viewMap 返回前端视图的 JSON 安全表示，与其它事件负载形状一致。
// viewMap 返回会话快照，供 agent.config / agent.profile / agent.created 发出去。
//
// 返回 wire.AgentConfigEvent 而不是 map[string]any：以前接收端要手写
// 25 个 key 的断言，加一个字段漏改不报错、只是静默丢数据。换成结构体后
// 16 个发送点（agent.config/profile/created）一行不用改，但字段名不对
// 或漏了字段时编译器直接报。
func (a *Agent) viewMap() wire.AgentConfigEvent {
	a.mu.Lock()
	defer a.mu.Unlock()
	return wire.AgentConfigEvent{
		ID:             a.ID,
		Name:           a.Name,
		Role:           a.Role,
		Persona:        a.Persona,
		Color:          a.Color,
		Status:         string(a.Status),
		CreatedAt:      a.CreatedAt,
		Messages:       append([]llm.Message(nil), a.Messages...),
		QueueLen:       a.QueueLen,
		Backend:        a.Backend,
		Runtime:        DisplayRuntime(a.Runtime),
		ACP:            a.ACP.Copy(),
		RuntimeState:   a.runtimeState,
		RuntimeError:   a.runtimeError,
		WorkDir:        a.WorkDir,
		ExtraDirs:      append([]string(nil), a.ExtraDirs...),
		Worktree:       a.Worktree,
		WorktreeBranch: a.WorktreeBranch,
		ParentID:       a.ParentID,
		Depth:          a.Depth,
		LLMCfg:         llm.RedactedPtr(a.LLMCfg), // nil 表示这个会话还没选模型
		Knowledge:      append([]string(nil), a.Knowledge...),
		BlockedReason:  a.BlockedReason,
		Proposal:       a.Proposal,
		CtxCovered:     a.compactedLocked(),
	}
}

// Compacted 返回已经收进摘要、不再原样发给模型的消息条数。
func (a *Agent) Compacted() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.compactedLocked()
}

// compactedLocked 是 Compacted 的无锁版本。调用方持有 a.mu。
func (a *Agent) compactedLocked() int {
	if a.CtxCovered <= 0 || a.CtxCovered > len(a.Messages) || strings.TrimSpace(a.CtxSummary) == "" {
		return 0
	}
	return a.CtxCovered
}

// leftoverLearner 认出旧版本留下的「X的学习」子会话。
//
// 旧版本每个会话跑完都会挂一个常驻的学习助手，在后台另写一份摘要。它已经并进
// 上下文压缩，不再存在。留在磁盘上的那些只占子会话名额、从不干活，加载时丢掉。
// 只丢没有任何消息的：万一用户真的跟它聊过，那就是用户的会话，不动。
func leftoverLearner(saved *Agent) bool {
	return saved.ParentID != "" && len(saved.Messages) == 0 &&
		strings.HasSuffix(saved.Name, "的学习") && strings.Contains(saved.Role, "压成摘要")
}

// SetProfile 改给人看的名字和简介，并立刻落盘。
// 简介一旦由人改过，后面的轮次只提议，不再覆盖。
func (m *Manager) SetProfile(id, name, role string) error {
	a, ok := m.Get(id)
	if !ok {
		return fmt.Errorf("agent %s not found", id)
	}
	name = strings.TrimSpace(name)
	role = strings.TrimSpace(role)
	a.mu.Lock()
	if name != "" {
		a.Name = name
	}
	if role != "" && role != a.Role {
		a.Role = role
		a.BioPinned = true
		a.Proposal = ""
	}
	a.mu.Unlock()
	m.emit("agent.profile", a.viewMap())
	m.goSave()
	return nil
}

// SetPersona 单独写模型指令，不动给人看的简介。空串表示没单独设过，之后回落 Role。
func (m *Manager) SetPersona(id, persona string) error {
	a, ok := m.Get(id)
	if !ok {
		return fmt.Errorf("agent %s not found", id)
	}
	persona = strings.TrimSpace(persona)
	a.mu.Lock()
	a.Persona = persona
	a.mu.Unlock()
	m.emit("agent.profile", a.viewMap())
	m.goSave()
	return nil
}

// noteBio 只提出改简介的建议，等用户点头。不再自动覆盖 Name/Role，也不绕过 BioPinned。
func (a *Agent) noteBio(m *Manager, text string) {
	text = clipBio(text)
	if text == "" {
		return
	}
	a.mu.Lock()
	changed := false
	if a.Role != text && a.Proposal != text {
		a.Proposal = text
		changed = true
	}
	a.mu.Unlock()
	if !changed {
		return
	}
	m.emit("agent.profile", a.viewMap())
	m.goSave()
}

func clipBio(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) > 48 {
		return string(r[:48]) + "…"
	}
	return s
}

// SetPermissionMode 记下这个会话的权限档并落盘。
// 审批中心的状态是运行期的，会话上的这一份才是重启后能恢复的依据。
// 已经在的子会话跟着改。新建的协助若停在默认档，会继续弹主会话已经放开的审批。
func (m *Manager) SetPermissionMode(id, mode string) {
	parsed, ok := approval.Lookup(mode)
	if !ok {
		return
	}
	mode = string(parsed)
	if !m.writePermission(id, mode) {
		return
	}
	m.SetPreferredPermission(mode)
	var kids []string
	for _, a := range m.List() {
		if a.ID != id && descendantOf(m, a.ID, id) {
			kids = append(kids, a.ID)
		}
	}
	for _, kid := range kids {
		m.writePermission(kid, mode)
	}
}

// inheritPermission 让新建的子会话用父会话现在的档。
// 父会话之后再改档，走 SetPermissionMode，已有的子会话会跟着改。
func (m *Manager) inheritPermission(childID, parentID string) {
	if m == nil || childID == "" || parentID == "" {
		return
	}
	mode := ""
	if c := m.Approvals(); c != nil {
		mode = string(c.ModeOf(parentID))
	}
	if mode == "" {
		if p, ok := m.Get(parentID); ok {
			mode = p.Snapshot().PermissionMode
		}
	}
	if mode == "" {
		return
	}
	m.writePermission(childID, mode)
}

func (m *Manager) writePermission(id, mode string) bool {
	a, ok := m.Get(id)
	if !ok {
		return false
	}
	parsed, ok := approval.Lookup(mode)
	if !ok {
		return false
	}
	a.mu.Lock()
	a.PermissionMode = string(parsed)
	a.mu.Unlock()
	if c := m.Approvals(); c != nil {
		c.SetMode(id, parsed)
		c.ResolvePendingForMode(id, parsed)
	}
	m.goSave()
	return true
}

func descendantOf(m *Manager, id, ancestor string) bool {
	cur := id
	for i := 0; i < 32; i++ {
		a, ok := m.Get(cur)
		if !ok {
			return false
		}
		p := a.Snapshot().ParentID
		if p == "" {
			return false
		}
		if p == ancestor {
			return true
		}
		cur = p
	}
	return false
}

// RememberTool 记下「本会话对这个工具 + 这个根 (+ 命令族签名) 以后都放行」并落盘。
// rootKey 为空表示拿不到根，退化为工具级记忆；sig 非空仅 bash 有（命令族签名）。
// 落盘条目：`tool@root`、`tool@*`（工具级）、`bash@root#sig`。
// 旧版裸工具名与 `tool@*` 条目在 RestorePermissions 里丢弃。
func (m *Manager) RememberTool(id, toolName, rootKey, sig string) {
	if toolName == "" {
		return
	}
	a, ok := m.Get(id)
	if !ok {
		return
	}
	entry := toolName + "@*"
	if rootKey != "" {
		entry = toolName + "@" + rootKey
	}
	if sig != "" {
		entry += "#" + sig
	}
	a.mu.Lock()
	for _, cur := range a.AllowedTools {
		if cur == entry {
			a.mu.Unlock()
			return
		}
	}
	a.AllowedTools = append(a.AllowedTools, entry)
	a.mu.Unlock()
	m.goSave()
}

// syncApprovalRoots 把会话的工作区根同步给审批中心；没装审批中心时是空操作。
// auto 档判断「文件是否在工作区内」靠的就是这份根目录。根集合与工具层同源。
func (m *Manager) syncApprovalRoots(a *Agent) {
	c := m.Approvals()
	if c == nil {
		return
	}
	roots := a.WorkspaceRoots(m)
	if len(roots) == 0 {
		return
	}
	c.SetRoots(a.ID, roots.Main(), roots[1:])
}

// RestorePermissions 把落盘的权限档和放行清单装回审批中心。
// 在 Load 之后调一次。没装审批中心时是空操作。
func (m *Manager) RestorePermissions() {
	c := m.Approvals()
	if c == nil {
		return
	}
	var legacy int
	for _, a := range m.List() {
		sn := a.Snapshot()
		if sn.PermissionMode != "" {
			c.SetMode(sn.ID, approval.Mode(sn.PermissionMode))
		}
		// 工作区根也要装回去：auto 档判断文件是否在工作区内靠这份集合。
		c.SetRoots(sn.ID, sn.WorkDir, sn.ExtraDirs)
		for _, entry := range sn.AllowedTools {
			toolName, rootKey, sig, ok := parseAllowedEntry(entry)
			if !ok {
				// 旧版存档只有裸工具名、或旧的工具级 `tool@*`，没有根目录/签名
				// 标识。按新语义不能再当成跨根、跨命令族放行：一次性丢弃，并在
				// 启动日志说明；下次勾「以后都允许」会按 工具 + 根 (+ 签名) 重新记。
				// 不静默误放行。
				legacy++
				continue
			}
			c.AllowTool(sn.ID, toolName, rootKey, sig)
		}
	}
	if legacy > 0 {
		log.Printf("[approval] 丢弃 %d 条旧版工具级放行记录（无根目录标识）；如仍需放行，请在审批卡里重新勾选「以后都允许」", legacy)
	}
}

// parseAllowedEntry 解析落盘条目：`tool@root`、`tool@root#sig`。
// root 为 "*" 的旧版工具级条目与没有 "@" 的裸工具名条目解析失败，由调用方丢弃。
func parseAllowedEntry(entry string) (toolName, rootKey, sig string, ok bool) {
	toolName, rest, found := strings.Cut(entry, "@")
	if !found || strings.TrimSpace(toolName) == "" {
		return "", "", "", false
	}
	if rest == "*" {
		return "", "", "", false
	}
	rootKey, sig, _ = strings.Cut(rest, "#")
	return toolName, rootKey, sig, true
}
