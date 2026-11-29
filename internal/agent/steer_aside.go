package agent

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"multi-agent-desktop/internal/llm"
	"multi-agent-desktop/internal/loop"
)

func (a *Agent) isPrivateRunning() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.Status == StatusRunning && !a.turnEphemeral
}

func (a *Agent) takeAside() []llm.Message {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := a.aside
	a.aside = nil
	return out
}

func (a *Agent) queueAside(msgs ...llm.Message) {
	a.mu.Lock()
	a.aside = append(a.aside, msgs...)
	a.mu.Unlock()
}

func (m *Manager) emitSteer(id string, kind SteerKind) {
	m.emit("agent.steer", map[string]any{
		"id":     id,
		"intent": string(kind),
		"text":   SteerAck(kind),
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

func (m *Manager) handleSteerAside(a *Agent, req PromptRequest) error {
	user := llm.Message{Role: "user", Content: req.Text, Blocks: req.Blocks, Timestamp: time.Now().Unix()}
	m.emit("agent.message", map[string]any{"id": a.ID, "message": user})
	m.emitSteer(a.ID, SteerAside)
	go m.answerAside(a, req, user)
	return nil
}

func (m *Manager) answerAside(a *Agent, req PromptRequest, user llm.Message) {
	defer func() {
		if rec := recover(); rec != nil {
			log.Printf("answerAside panic: %v", rec)
			complete(req, "", fmt.Sprintf("旁问回答中断：%v", rec))
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	reply, err := m.completeAside(ctx, a, user)
	if strings.TrimSpace(reply) == "" {
		if err != nil {
			reply = "这一轮还在跑。我没能单独答完这句：" + err.Error()
		} else {
			reply = "这一轮还在跑。我记下了你这句，但没有给出单独的回答。"
		}
	}
	now := time.Now().Unix()
	ans := llm.Message{Role: "assistant", Content: reply, Timestamp: now}
	note := llm.Message{
		Role:      "system",
		Content:   "[旁问] 用户在主任务进行中问了一句，下面是单独回答。主任务请继续，不要把这段当成收尾。",
		Timestamp: now,
	}
	a.queueAside(note, user, ans)
	m.emit("agent.message", map[string]any{"id": a.ID, "message": ans, "aside": true})
	complete(req, reply, "")
}

func (m *Manager) completeAside(ctx context.Context, a *Agent, user llm.Message) (string, error) {
	sn := a.Snapshot()
	var history []llm.Message
	for _, msg := range sn.Messages {
		if msg.Role != "user" && msg.Role != "assistant" {
			continue
		}
		c := msg.Content
		if len(c) > 800 {
			c = c[:800] + "…"
		}
		history = append(history, llm.Message{Role: msg.Role, Content: c})
	}
	if len(history) > 8 {
		history = history[len(history)-8:]
	}
	sys := llm.Message{
		Role:    "system",
		Content: "主任务仍在后台进行。请只简短回答用户这句旁问，不要接管或结束主任务，不要假装主任务已经完成，也不要调用工具。",
	}
	msgs := append([]llm.Message{sys}, history...)
	msgs = append(msgs, user)

	var model loop.Model
	if m.testAside != nil {
		model = m.testAside
	} else {
		cfg := a.EffectiveLLM(m)
		if cfg.Provider == "" || cfg.Provider == "mock" || cfg.Model == "" {
			return "", fmt.Errorf("这个会话还没有可用的模型")
		}
		model = llm.NewChatModel(cfg)
	}
	turn, err := model.Turn(ctx, msgs, nil)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(turn.Text), nil
}
