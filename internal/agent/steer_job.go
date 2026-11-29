package agent

import (
	"context"
	"fmt"
	"strings"
	"time"

	"multi-agent-desktop/internal/llm"
)

func (m *Manager) emitSteer(id string, kind SteerKind) {
	m.emitSteerDetail(id, kind, "")
}

func (m *Manager) emitSteerDetail(id string, kind SteerKind, detail string) {
	m.emit("agent.steer", map[string]any{
		"id":     id,
		"intent": string(kind),
		"text":   SteerAckDetail(kind, detail),
	})
}

func (m *Manager) handleSteerStop(a *Agent, req PromptRequest) error {
	user := llm.Message{Role: "user", Content: req.Text, Blocks: req.Blocks, Timestamp: time.Now().Unix()}
	m.emit("agent.message", map[string]any{"id": a.ID, "message": user})
	m.emitSteer(a.ID, SteerStop)
	m.Stop(a.ID)
	complete(req, "", "已停止")
	return nil
}

func (m *Manager) handleSteerStopAll(a *Agent, req PromptRequest) error {
	user := llm.Message{Role: "user", Content: req.Text, Blocks: req.Blocks, Timestamp: time.Now().Unix()}
	m.emit("agent.message", map[string]any{"id": a.ID, "message": user})
	m.emitSteer(a.ID, SteerStopAll)
	m.StopRelated(a.ID)
	complete(req, "", "已停止")
	return nil
}

func (m *Manager) handleSteerJob(a *Agent, req PromptRequest) error {
	user := llm.Message{Role: "user", Content: req.Text, Blocks: req.Blocks, Timestamp: time.Now().Unix()}
	child, err := m.spawnBackgroundJob(a, req)
	if err != nil {
		// 开不了后台任务时不要把这句话吞掉，也不要误接管当前这一轮。
		m.emit("agent.message", map[string]any{"id": a.ID, "message": user})
		note := "插话：这件新任务没法开到后台（" + err.Error() + "）。当前工作继续，没有被接管。"
		m.emit("agent.steer", map[string]any{"id": a.ID, "intent": string(SteerJob), "text": note})
		complete(req, "", err.Error())
		return nil
	}
	m.emit("agent.message", map[string]any{"id": a.ID, "message": user})
	m.emitSteerDetail(a.ID, SteerJob, child.Snapshot().Name)
	note := llm.Message{
		Role:      "system",
		Content:   fmt.Sprintf("[后台任务] 用户另开了一件工作，已交给会话「%s」处理。本轮请继续，不要接管那件事。", child.Snapshot().Name),
		Timestamp: time.Now().Unix(),
	}
	a.queueAside(note)
	complete(req, SteerAckDetail(SteerJob, child.Snapshot().Name), "")
	return nil
}

func (m *Manager) spawnBackgroundJob(parent *Agent, req PromptRequest) (*Agent, error) {
	if m == nil || parent == nil {
		return nil, fmt.Errorf("会话还没准备好")
	}
	from := parent.Snapshot()
	name := m.nextBackgroundJobName()
	role := fmt.Sprintf("「%s」对话里的后台任务", from.Name)
	var child *Agent
	if len(m.childAgents()) >= maxChildAgents {
		reuse := m.idleChild(map[string]bool{parent.ID: true})
		if reuse == nil {
			return nil, fmt.Errorf("子会话已经有 %d 个且都在忙，等其中一个空下来再发", maxChildAgents)
		}
		if err := m.SetProfile(reuse.ID, name, role); err != nil {
			return nil, err
		}
		child = reuse
	} else {
		child = m.create("", name, role, parent.ID)
	}
	child.mu.Lock()
	child.Depth = from.Depth + 1
	if from.Backend != "" {
		child.Backend = from.Backend
	}
	child.mu.Unlock()

	cfg := parent.EffectiveLLM(m)
	if cfg.Provider == "" {
		cfg = m.LLMConfig()
	}
	if cfg.Provider != "" {
		_ = m.SetAgentLLM(child.ID, cfg)
	}
	dir := parent.EffectiveWorkDir(m)
	if dir != "" {
		_ = m.SetAgentWorkDir(child.ID, dir)
	}
	if extra := parent.EffectiveExtraDirs(); len(extra) > 0 {
		child.mu.Lock()
		child.ExtraDirs = append([]string(nil), extra...)
		child.mu.Unlock()
	}
	if c := m.Approvals(); c != nil {
		mode := c.ModeOf(parent.ID)
		c.SetMode(child.ID, mode)
		m.SetPermissionMode(child.ID, string(mode))
	} else if from.PermissionMode != "" {
		m.SetPermissionMode(child.ID, from.PermissionMode)
	}

	batchID := m.emitAskSubtaskStart(parent.ID, child, req.Text)
	started := time.Now()
	if err := m.Prompt(context.Background(), PromptRequest{
		AgentID: child.ID,
		Text:    req.Text,
		Blocks:  req.Blocks,
		Images:  req.Images,
		Ctx:     context.Background(),
	}); err != nil {
		m.emitAskSubtaskFinish(parent.ID, batchID, child.ID, "error", err.Error(), time.Since(started))
		return nil, err
	}
	go m.watchBackgroundJob(parent.ID, batchID, child.ID, started)
	return child, nil
}

func (m *Manager) nextBackgroundJobName() string {
	for i := 1; i < 100; i++ {
		name := "后台任务"
		if i > 1 {
			name = fmt.Sprintf("后台任务%d", i)
		}
		if _, err := m.FindByName(name); err != nil {
			return name
		}
	}
	return fmt.Sprintf("后台任务-%d", time.Now().UnixNano())
}

func (m *Manager) watchBackgroundJob(parentID, batchID, childID string, started time.Time) {
	defer func() {
		if rec := recover(); rec != nil {
			m.emitAskSubtaskFinish(parentID, batchID, childID, "error", fmt.Sprintf("后台任务中断：%v", rec), time.Since(started))
		}
	}()
	deadline := time.Now().Add(6 * time.Hour)
	for time.Now().Before(deadline) {
		a, ok := m.Get(childID)
		if !ok {
			m.emitAskSubtaskFinish(parentID, batchID, childID, "error", "会话已不在", time.Since(started))
			return
		}
		sn := a.Snapshot()
		switch sn.Status {
		case StatusError:
			sum := strings.TrimSpace(sn.LastError)
			if sum == "" {
				sum = lastAssistantText(sn)
			}
			m.emitAskSubtaskFinish(parentID, batchID, childID, "error", sum, time.Since(started))
			return
		case StatusIdle, StatusDone:
			if sn.QueueLen == 0 {
				m.emitAskSubtaskFinish(parentID, batchID, childID, "ok", lastAssistantText(sn), time.Since(started))
				return
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	m.emitAskSubtaskFinish(parentID, batchID, childID, "error", "后台任务等待超时", time.Since(started))
}

func lastAssistantText(sn *Agent) string {
	if sn == nil {
		return ""
	}
	for i := len(sn.Messages) - 1; i >= 0; i-- {
		if sn.Messages[i].Role == "assistant" {
			s := strings.TrimSpace(sn.Messages[i].Content)
			if i := strings.Index(s, "\n"); i >= 0 {
				s = strings.TrimSpace(s[:i])
			}
			return s
		}
	}
	return ""
}

func (m *Manager) descendants(id string) []string {
	if m == nil || id == "" {
		return nil
	}
	var out []string
	for _, a := range m.List() {
		sn := a.Snapshot()
		if sn.ID == id {
			continue
		}
		if hasParent(m, sn.ID, id) {
			out = append(out, sn.ID)
		}
	}
	return out
}

func hasParent(m *Manager, id, ancestor string) bool {
	cur := id
	for i := 0; i < 32 && cur != ""; i++ {
		a, ok := m.Get(cur)
		if !ok {
			return false
		}
		p := a.Snapshot().ParentID
		if p == "" || p == cur {
			return false
		}
		if p == ancestor {
			return true
		}
		cur = p
	}
	return false
}
