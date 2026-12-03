package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mattn/go-isatty"

	"multi-agent-desktop/internal/agent"
	"multi-agent-desktop/internal/llm"
)

// cliRemote 非空时，本进程只是界面。会话、模型和飞书都在已经占住网关的那边。
var cliRemote *remoteRuntime

// desktopRemote 为真时，后开的桌面窗口只接已有执行端，自己先不占会话库和网关。
var desktopRemote bool

var executorSpawn struct {
	mu   sync.Mutex
	last time.Time
}

func gatewayAddr() string {
	if v := strings.TrimSpace(os.Getenv("MAD_GATEWAY_ADDR")); v != "" {
		return v
	}
	return "127.0.0.1:8780"
}

func gatewayBase() string {
	return "http://" + gatewayAddr()
}

func gatewayAlive(base string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+"/api/status", nil)
	if err != nil {
		return false
	}
	if token := strings.TrimSpace(os.Getenv("MAD_GATEWAY_TOKEN")); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	var body struct {
		Gateway bool `json:"gateway"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return false
	}
	return body.Gateway
}

// attachableUI 是桌面窗口或交互终端。一次性提问不走这里，它自己跑完就退出。
func attachableUI(c cliArgs) bool {
	if c.Executor || os.Getenv("MYGO_GENERATE") != "" {
		return false
	}
	if !c.Headless {
		return true
	}
	if c.oneShot() {
		return false
	}
	if c.taskText() != "" && !isatty.IsTerminal(os.Stdin.Fd()) {
		return false
	}
	return isatty.IsTerminal(os.Stdin.Fd())
}

// ensureDetachedExecutor 保证有一个不跟窗口、不跟终端一起退出的执行端。
// 已经在听就什么都不做。拉起来的进程用新会话，父进程退出不会把它带走。
func ensureDetachedExecutor() error {
	if gatewayAlive(gatewayBase()) {
		return nil
	}
	executorSpawn.mu.Lock()
	defer executorSpawn.mu.Unlock()
	if gatewayAlive(gatewayBase()) {
		return nil
	}
	if !executorSpawn.last.IsZero() && time.Since(executorSpawn.last) < 15*time.Second {
		return fmt.Errorf("执行端刚拉起过，先等一会儿")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	logPath := filepath.Join(mustDataDir(), "executor.log")
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	cmd := exec.Command(exe, "-executor")
	cmd.Stdout = f
	cmd.Stderr = f
	detachProcess(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	executorSpawn.last = time.Now()
	go func() { _ = cmd.Wait() }()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if gatewayAlive(gatewayBase()) {
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	return fmt.Errorf("执行端没有在 %s 听上", gatewayAddr())
}

type remoteRuntime struct {
	base  string
	token string
	http  *http.Client
	// down 标记事件流已经断了。只为了让 call 立刻失败，
	// 而不是让每条请求都去等 30 秒超时。重连成功会清掉。
	down atomic.Bool
}

func newRemoteRuntime(base string) *remoteRuntime {
	return &remoteRuntime{
		base:  strings.TrimRight(base, "/"),
		token: strings.TrimSpace(os.Getenv("MAD_GATEWAY_TOKEN")),
		http:  &http.Client{Timeout: 30 * time.Second},
	}
}

func (r *remoteRuntime) auth(req *http.Request) {
	if r != nil && r.token != "" {
		req.Header.Set("Authorization", "Bearer "+r.token)
	}
}

func (r *remoteRuntime) call(ctx context.Context, method string, args ...any) (json.RawMessage, error) {
	if r == nil {
		return nil, fmt.Errorf("没有执行端")
	}
	if r.down.Load() {
		// 事件流断着：直接说清楚，别让人对着「正在连接模型并思考」干等 30 秒。
		return nil, fmt.Errorf("执行端断开了，正在自动重连")
	}
	rawArgs := make([]json.RawMessage, 0, len(args))
	for _, arg := range args {
		buf, err := json.Marshal(arg)
		if err != nil {
			return nil, err
		}
		rawArgs = append(rawArgs, buf)
	}
	body, err := json.Marshal(map[string]any{"method": method, "args": rawArgs})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.base+"/api/rpc", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	r.auth(req)
	resp, err := r.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("执行端连不上：%w", err)
	}
	defer resp.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, err
	}
	var wrapped struct {
		Result json.RawMessage `json:"result"`
		Error  struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(payload, &wrapped); err != nil {
		return nil, fmt.Errorf("执行端返回读不懂：%w", err)
	}
	if resp.StatusCode != http.StatusOK || wrapped.Error.Message != "" {
		msg := wrapped.Error.Message
		if msg == "" {
			msg = resp.Status
		}
		return nil, fmt.Errorf("%s", msg)
	}
	return wrapped.Result, nil
}

func (r *remoteRuntime) Prompt(ctx context.Context, agentID, text string, images []llm.ImageIn) error {
	_, err := r.call(ctx, "API.PromptAgent", agent.PromptRequest{AgentID: agentID, Text: text, Images: images})
	return err
}

// imageInputs 把本地已落盘的图块译成能过 RPC 的 ImageIn。
//
// Blocks 标了 json:"-"，字节过不了这条 RPC；Images 才是跳进程的那条路。
// 执行端收到后会用自己的 llm.Accept 重新落盘到执行端的图片目录——所以
// 终端这边先存进临时目录没有用，那边读不到，只能把字节本身送过去。
//
// 以前这里直接把带图的一轮拒成「执行端在另一边，图片请在那一边发」：
// 那句错把「本进程没有贴图的地方」说成了操作建议，用户去不了所谓的那一边。
// 同一个命令的文字能过、图片不能过，原因只在这里少传了一个字段。
func imageInputs(blocks []llm.Block) []llm.ImageIn {
	var out []llm.ImageIn
	for _, b := range blocks {
		if len(b.Data) == 0 || b.MIME == "" {
			continue
		}
		out = append(out, llm.ImageIn{
			MIME: b.MIME,
			Data: base64.StdEncoding.EncodeToString(b.Data),
		})
	}
	return out
}

func (r *remoteRuntime) Stop(ctx context.Context, agentID string) error {
	_, err := r.call(ctx, "API.StopAgent", agentID)
	return err
}

func (r *remoteRuntime) RecentMessages(ctx context.Context, agentID string) ([]llm.Message, error) {
	raw, err := r.call(ctx, "API.AgentMessagesBefore", agentID, -1, 80)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var msgs []llm.Message
	if err := json.Unmarshal(raw, &msgs); err != nil {
		return nil, err
	}
	return msgs, nil
}

func (r *remoteRuntime) List(ctx context.Context) ([]AgentView, error) {
	raw, err := r.call(ctx, "API.ListAgents")
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var list []AgentView
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, err
	}
	return list, nil
}

// stream 订阅执行端的事件，断了自动重连。
//
// 以前断开一次就只发 runtime.down 然后彻底收摊——执行端哪怕一秒后
// 就回来了，这个界面也再也接不上，只能退出重开。改一版源码、执行端
// 重启一次，attach 着的终端就废一个，看着就像「一改就断」。
//
// 连上的那一刻说「回来了」。流结束才说「又断了」，不把这两句叠在同一次返回里。
func (r *remoteRuntime) stream(ctx context.Context, fn func(event string, data any)) {
	if r == nil || fn == nil {
		return
	}
	const (
		minDelay = 500 * time.Millisecond
		maxDelay = 5 * time.Second
	)
	delay := minDelay
	down := false          // 已经发过 down，等一次 up
	connectedOnce := false // 连上过没有：首次就连不上别立刻报
	fails := 0
	// lastSeq 是这条流上见过的最大的事件号。重连时带回去，执行端就只补发
	// 这之后的部分。不带的话每次重连都被当成新连接，断线期间的事件一条不补。
	var lastSeq uint64
	for ctx.Err() == nil {
		ok, seq, err := r.streamOnce(ctx, fn, func() {
			fails = 0
			delay = minDelay
			connectedOnce = true
			r.down.Store(false)
			if down {
				down = false
				fn("runtime.up", map[string]any{})
			}
		}, lastSeq)
		if seq > lastSeq {
			lastSeq = seq
		}
		if ctx.Err() != nil {
			return
		}
		msg := "执行端的事件流断了"
		if err != nil {
			msg = err.Error()
		}
		if ok {
			if !down {
				down = true
				r.down.Store(true)
				fn("runtime.down", map[string]any{"error": msg})
			}
		} else {
			fails++
			if !gatewayAlive(r.base) {
				_ = ensureDetachedExecutor()
			}
			if !down && (connectedOnce || fails >= 3) {
				down = true
				r.down.Store(true)
				fn("runtime.down", map[string]any{"error": msg})
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		if delay < maxDelay {
			delay *= 2
			if delay > maxDelay {
				delay = maxDelay
			}
		}
	}
}

// streamOnce 接一次事件流。第一个返回值表示这次有没有真的连上（收到 200），
// 第二个是这条流上见过的最大事件号，带给下一次重连。
//
// since 非 0 时会带 Last-Event-ID。浏览器 EventSource 自己会带这个头，
// 手写的客户端不会——以前这里就不带，于是每次断线重连都被执行端当成全新
// 连接处理，断线期间的事件一条都不补发，界面就一直缺那一段，看不出少了什么。
func (r *remoteRuntime) streamOnce(ctx context.Context, fn func(event string, data any), onConnect func(), since uint64) (bool, uint64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.base+"/api/events", nil)
	if err != nil {
		return false, 0, err
	}
	if since > 0 {
		req.Header.Set("Last-Event-ID", strconv.FormatUint(since, 10))
	}
	r.auth(req)
	// 事件流跟着 ctx 结束，不能用带 30 秒超时的短客户端。
	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		return false, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, 0, fmt.Errorf("%s", resp.Status)
	}
	if onConnect != nil {
		onConnect()
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64*1024), 4<<20)
	var event string
	var data strings.Builder
	var seen uint64
	// 同一次连接里只对一次账：补发不够就整体重建，没必要每条事件都说一遍。
	resynced := false
	flush := func() {
		if event == "" || data.Len() == 0 {
			event = ""
			data.Reset()
			return
		}
		var payload any
		if err := json.Unmarshal([]byte(data.String()), &payload); err != nil {
			payload = map[string]any{}
		}
		if event == "gateway.connected" {
			// 握手帧说的是对方现在到几号、真的补发了几条。两者一减就是缺口：
			// 缺口一出现，本地看到的东西就和执行端不一致了，而且这种缺是
			// 静默的——少一截对话，屏幕上看着完全正常。
			if since > 0 && !resynced {
				if mp, ok := payload.(map[string]any); ok {
					last := uint64(anyToInt(mp["last"]))
					replayed := uint64(anyToInt(mp["replayed"]))
					switch {
					case last < since:
						// 序号比我还小：执行端重启过（或换了库），补发天然对不上。
						resynced = true
						if last > seen {
							seen = last
						}
						fn("runtime.resync", map[string]any{"reason": "执行端重启过，事件号从头开始了"})
					case last-since > replayed:
						resynced = true
						fn("runtime.resync", map[string]any{"reason": fmt.Sprintf(
							"断线期间漏了 %d 条，只补回 %d 条", last-since, replayed)})
					}
				}
			}
			event = ""
			data.Reset()
			return
		}
		fn(event, payload)
		event = ""
		data.Reset()
	}
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			flush()
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		if strings.HasPrefix(line, "id:") {
			if n, err := strconv.ParseUint(strings.TrimSpace(strings.TrimPrefix(line, "id:")), 10, 64); err == nil && n > seen {
				seen = n
			}
			continue
		}
		if strings.HasPrefix(line, "event:") {
			event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			continue
		}
		if strings.HasPrefix(line, "data:") {
			data.WriteString(strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	flush()
	if err := sc.Err(); err != nil {
		return true, seen, err
	}
	return true, seen, fmt.Errorf("执行端的事件流断了")
}

func adoptRemoteSessions(ctx context.Context, mgr *agent.Manager, remote *remoteRuntime) error {
	if mgr == nil || remote == nil {
		return nil
	}
	list, err := remote.List(ctx)
	if err != nil {
		return err
	}
	for _, v := range list {
		mgr.AdoptRemote(agent.RemoteSession{
			ID:       v.ID,
			Name:     v.Name,
			Role:     v.Role,
			Status:   agent.Status(v.Status),
			WorkDir:  v.WorkDir,
			ParentID: v.ParentID,
			Messages: v.Messages,
			LLM:      v.LLM,
		})
	}
	return nil
}

func (m *cliModel) absorbRemote(event string, data any) {
	if m == nil || m.mgr == nil {
		return
	}
	mp, ok := data.(map[string]any)
	if !ok {
		return
	}
	id, _ := mp["id"].(string)
	switch event {
	case "agent.created":
		if id == "" {
			return
		}
		name, _ := mp["name"].(string)
		role, _ := mp["role"].(string)
		workDir, _ := mp["workDir"].(string)
		parentID, _ := mp["parentId"].(string)
		status, _ := mp["status"].(string)
		m.mgr.AdoptRemote(agent.RemoteSession{
			ID: id, Name: name, Role: role, Status: agent.Status(status),
			WorkDir: workDir, ParentID: parentID,
		})
	case "agent.status":
		st, _ := mp["status"].(string)
		m.mgr.NoteRemoteStatus(id, st)
	case "agent.config":
		raw, err := json.Marshal(mp)
		if err != nil || id == "" {
			return
		}
		var parsed struct {
			Name     string      `json:"name"`
			Role     string      `json:"role"`
			Status   string      `json:"status"`
			WorkDir  string      `json:"workDir"`
			ParentID string      `json:"parentId"`
			LLM      *llm.Config `json:"llm"`
			LLMCfg   *llm.Config `json:"llmCfg"`
		}
		if json.Unmarshal(raw, &parsed) != nil {
			return
		}
		cfg := parsed.LLM
		if cfg == nil {
			cfg = parsed.LLMCfg
		}
		m.mgr.AdoptRemote(agent.RemoteSession{
			ID: id, Name: parsed.Name, Role: parsed.Role, Status: agent.Status(parsed.Status),
			WorkDir: parsed.WorkDir, ParentID: parsed.ParentID, LLM: cfg,
		})
	case "agent.message":
		msg, ok := mp["message"].(map[string]any)
		if !ok || id == "" {
			return
		}
		raw, err := json.Marshal(msg)
		if err != nil {
			return
		}
		var parsed llm.Message
		if json.Unmarshal(raw, &parsed) != nil {
			return
		}
		m.mgr.AppendRemoteMessage(id, parsed)
	}
}

func (m *cliModel) syncRemoteCatalog() {
	if m == nil || m.remote == nil || m.mgr == nil {
		return
	}
	ctx := m.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	list, err := m.remote.List(ctx)
	if err != nil {
		return
	}
	for _, v := range list {
		m.mgr.AdoptRemote(agent.RemoteSession{
			ID:       v.ID,
			Name:     v.Name,
			Role:     v.Role,
			Status:   agent.Status(v.Status),
			WorkDir:  v.WorkDir,
			ParentID: v.ParentID,
			Messages: v.Messages,
			LLM:      v.LLM,
		})
	}
}

// pullRemoteTranscript 把执行端上的最近一页拉到本地快照。返回条数。
// 返回 0 意味着没换（没接执行端 / 执行端上没有 / 读失败），调用方据此
// 决定能不能拿它当“重建”的依据。
func (m *cliModel) pullRemoteTranscript(id string) (int, error) {
	if m == nil || m.remote == nil || m.mgr == nil || id == "" {
		return 0, nil
	}
	ctx := m.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	msgs, err := m.remote.RecentMessages(ctx, id)
	if err != nil {
		return 0, err
	}
	if len(msgs) == 0 {
		return 0, nil
	}
	m.mgr.ReplaceRemoteMessages(id, msgs)
	return len(msgs), nil
}

// resyncFromExecutor 拿执行端上的记录重建当前会话的显示。
//
// 事件流有补发缓冲，但缓冲会満（256 条），执行端重启还会把序号归零——
// 这两种情况下漏掉的那一段永远补不回来了。而丢掉的是对话本身，屏幕上
// 看着一点异常也没有，只是少了几轮。所以一旦发现缺口就整体对账：
// 本地快照、cells、工具列表全按执行端上的真相重建。
//
// 还没发出去的那几条（queued）执行端上没有，重建会抹掉，得先拎出来。
func (m *cliModel) resyncFromExecutor(reason string) {
	if m == nil || m.remote == nil || m.agentID == "" {
		return
	}
	var pending []transcriptCell
	for _, c := range m.cells {
		if c.kind == cellUser && c.queued {
			pending = append(pending, c)
		}
	}
	n, err := m.pullRemoteTranscript(m.agentID)
	if err != nil {
		m.pushSystem("执行端回来了，但没对上账：" + err.Error())
		return
	}
	if n == 0 {
		// 执行端说它没有这个会话的记录。宁可不改，也不能把眼前的东西抹成白。
		m.pushSystem("执行端回来了，但那边没有这个会话的记录，本地保持原样。")
		return
	}
	a, ok := m.mgr.Get(m.agentID)
	if !ok {
		return
	}
	m.cells = nil
	m.tools = nil
	m.liveIdx = -1
	m.thinkIdx = -1
	m.lastAssistantIdx = -1
	m.liveWorkAt = -1
	m.syncAgentState(a, true)
	m.cells = append(m.cells, pending...)
	m.pushSystem(reason)
}

func (m *cliModel) stopCurrent() bool {
	if m == nil || m.agentID == "" {
		return false
	}
	if m.remote != nil {
		if err := m.remote.Stop(m.ctx, m.agentID); err != nil {
			return false
		}
		if m.mgr != nil {
			m.mgr.NoteRemoteStatus(m.agentID, string(agent.StatusIdle))
		}
		return true
	}
	if m.mgr == nil {
		return false
	}
	return m.mgr.Stop(m.agentID)
}
