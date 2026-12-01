package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"multi-agent-desktop/internal/agent"
	"multi-agent-desktop/internal/llm"
)

// cliRemote 非空时，本进程只是界面。会话、模型和飞书都在已经占住网关的那边。
var cliRemote *remoteRuntime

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

type remoteRuntime struct {
	base  string
	token string
	http  *http.Client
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

func (r *remoteRuntime) Prompt(ctx context.Context, agentID, text string) error {
	_, err := r.call(ctx, "API.PromptAgent", agent.PromptRequest{AgentID: agentID, Text: text})
	return err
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

// stream 订阅执行端的事件。连接断开时回调 runtime.down，不在这边另起执行端。
func (r *remoteRuntime) stream(ctx context.Context, fn func(event string, data any)) {
	if r == nil || fn == nil {
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.base+"/api/events", nil)
	if err != nil {
		fn("runtime.down", map[string]any{"error": err.Error()})
		return
	}
	r.auth(req)
	// 事件流跟着 ctx 结束，不能用带 30 秒超时的短客户端。
	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		fn("runtime.down", map[string]any{"error": err.Error()})
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fn("runtime.down", map[string]any{"error": resp.Status})
		return
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64*1024), 4<<20)
	var event string
	var data strings.Builder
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
		if strings.HasPrefix(line, "event:") {
			event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			continue
		}
		if strings.HasPrefix(line, "data:") {
			data.WriteString(strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	flush()
	if ctx.Err() == nil {
		fn("runtime.down", map[string]any{"error": "执行端的事件流断了"})
	}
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

func (m *cliModel) pullRemoteTranscript(id string) {
	if m == nil || m.remote == nil || m.mgr == nil || id == "" {
		return
	}
	ctx := m.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	msgs, err := m.remote.RecentMessages(ctx, id)
	if err != nil || len(msgs) == 0 {
		return
	}
	m.mgr.ReplaceRemoteMessages(id, msgs)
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
