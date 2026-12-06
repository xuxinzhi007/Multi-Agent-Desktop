package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"time"

	"multi-agent-desktop/internal/llm"
	"multi-agent-desktop/internal/loop"
	"multi-agent-desktop/internal/tool/builtin"
	"multi-agent-desktop/internal/wire"
)

// asideSystemPrompt 给确实需要模型的旁问。必须带上当前会话的真实状态，
// 不能再用裁掉工具结果的短历史去凭空编造。
const asideSystemPrompt = "主任务仍在后台进行。请只针对用户这句旁问，用一两句短话直接回答，不要展开。不要接管、结束或收尾主任务，也不要调用工具。下面给出的是当前会话的真实工作目录、正在进行的工作和近期对话与工具记录；回答必须依据这些真实状态，不要编造，也不要声称看不到仓库、看不到本地代码或改动，更不要让用户把文件贴过来。"

// asideInjectNote 在旁问已经展示给用户之后注入主循环。必须放在问答后面，避免模型去纠正那句短答。
const asideInjectNote = "[旁问] 用户在主任务进行中问了一句，已经单独回答并展示给用户。请只继续原来的主任务；不要在任何对用户可见的回复里再回答、引用、纠正或评论这句旁问，即使刚才的回答不完整或不对。不要把这段当成收尾。"

// asideModelFailReply 是旁问模型失败时给用户看的句子。不要附带上游错误原文。
const asideModelFailReply = "这一轮还在跑。这句没答上，工作继续。"

type liveToolCall struct {
	ID     string
	Name   string
	Title  string
	Detail string
}

func (a *Agent) isPrivateRunning() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.Status == StatusRunning && !a.turnEphemeral
}

// acceptsSteer 表示终端此刻输入要并进正在跑的这一轮，而不是另开一轮。
// 普通回合和飞书回合都算。群频道回合不算，输入留到这一轮结束。
func (a *Agent) acceptsSteer() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.Status != StatusRunning {
		return false
	}
	if !a.turnEphemeral {
		return true
	}
	return a.turnFromFeishu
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

func (a *Agent) upsertLiveToolLocked(id, name, title, input string) {
	detail := shortToolDetail(name, title, input)
	item := liveToolCall{ID: id, Name: name, Title: title, Detail: detail}
	for i, t := range a.liveTools {
		if (id != "" && t.ID == id) || (id == "" && t.Name == name) {
			if title != "" {
				a.liveTools[i].Title = title
			}
			if name != "" {
				a.liveTools[i].Name = name
			}
			if detail != "" {
				a.liveTools[i].Detail = detail
			}
			if id != "" {
				a.liveTools[i].ID = id
			}
			return
		}
	}
	a.liveTools = append(a.liveTools, item)
}

func (a *Agent) removeLiveToolLocked(id, name string) {
	out := a.liveTools[:0]
	for _, t := range a.liveTools {
		if (id != "" && t.ID == id) || (id == "" && name != "" && t.Name == name) {
			continue
		}
		out = append(out, t)
	}
	a.liveTools = out
}

func (a *Agent) snapshotLiveTools() []liveToolCall {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]liveToolCall(nil), a.liveTools...)
}

func shortToolDetail(name, title, input string) string {
	if s := toolInputSnippet(input); s != "" {
		return s
	}
	title = strings.TrimSpace(title)
	if title != "" && !strings.EqualFold(title, name) {
		return clipRunes(title, 80)
	}
	return ""
}

func toolInputSnippet(input string) string {
	input = strings.TrimSpace(input)
	if input == "" {
		return ""
	}
	var obj map[string]any
	if json.Unmarshal([]byte(input), &obj) == nil {
		for _, k := range []string{"command", "path", "file_path", "query", "pattern", "url", "scope"} {
			if v, ok := obj[k].(string); ok {
				v = strings.TrimSpace(strings.Join(strings.Fields(v), " "))
				if v != "" {
					return clipRunes(v, 80)
				}
			}
		}
	}
	return clipRunes(strings.Join(strings.Fields(input), " "), 80)
}

func (m *Manager) handleSteerAside(a *Agent, req PromptRequest) error {
	user := llm.Message{Role: "user", Content: req.Text, Blocks: req.Blocks, Timestamp: time.Now().Unix()}
	m.emit("agent.message", wire.MessageEvent{ID: a.ID, Message: user})
	m.emitSteer(a.ID, SteerAside)
	if IsSteerStateQuestion(req.Text) {
		m.finishAside(a, req, user, m.steerStateReply(a, req.Text))
		return nil
	}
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
	if IsSteerStateQuestion(user.Content) {
		m.finishAside(a, req, user, m.steerStateReply(a, user.Content))
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	reply, err := m.completeAside(ctx, a, user)
	if strings.TrimSpace(reply) == "" {
		if err != nil {
			log.Printf("completeAside failed: %v", err)
		}
		reply = asideModelFailReply
	}
	m.finishAside(a, req, user, reply)
}

func (m *Manager) finishAside(a *Agent, req PromptRequest, user llm.Message, reply string) {
	now := time.Now().Unix()
	ans := llm.Message{Role: "assistant", Content: reply, Timestamp: now}
	note := llm.Message{
		Role:      "system",
		Content:   asideInjectNote,
		Timestamp: now,
	}
	// 说明放在问答后面：模型下一轮最后看到的是「不要纠正」，而不是那句可能不完整的短答。
	a.queueAside(user, ans, note)
	m.emit("agent.message", wire.MessageEvent{ID: a.ID, Message: ans, Aside: true})
	complete(req, reply, "")
}

func (m *Manager) steerStateReply(a *Agent, text string) string {
	s := normalizeSteer(text)
	if isSteerGitChangeQuestion(s) {
		return m.steerGitChangeReply(a)
	}
	return m.steerStatusReply(a)
}

func (m *Manager) steerGitChangeReply(a *Agent) string {
	var b strings.Builder
	b.WriteString("能看到。")
	ch, err := m.SessionWorkspaceChanges(a.ID)
	switch {
	case err != nil && (ch.NoWorkDir || strings.TrimSpace(ch.WorkDir) == ""):
		b.WriteString("这个会话还没有工作目录。")
	case err != nil:
		b.WriteString("当前工作区的改动清单这次没读成，但消息已收到。")
	case ch.NoWorkDir:
		b.WriteString("这个会话还没有工作目录。")
	case !ch.IsGit:
		if n := len(ch.SessionFiles); n > 0 {
			fmt.Fprintf(&b, "当前目录不是 git 仓库，本会话文件工具改了 %d 个文件（%s）。", n, formatChangeNames(ch.SessionFiles, 3))
		} else {
			b.WriteString("当前目录不是 git 仓库，也还没有记录到文件工具改动。")
		}
	default:
		n := len(ch.GitFiles)
		if n == 0 {
			b.WriteString("当前工作区没有未提交的 git 改动。")
		} else {
			fmt.Fprintf(&b, "当前工作区有 %d 个未提交改动（%s）。", n, formatChangeNames(ch.GitFiles, 3))
		}
	}
	if trailer := runningToolTrailer(a); trailer != "" {
		b.WriteString(trailer)
	}
	return b.String()
}

func formatChangeNames(files []builtin.FileChange, limit int) string {
	if limit <= 0 {
		limit = 3
	}
	n := len(files)
	if n < limit {
		limit = n
	}
	parts := make([]string, 0, limit)
	for i := 0; i < limit; i++ {
		name := filepath.Base(files[i].Path)
		if name == "" || name == "." {
			name = files[i].Path
		}
		parts = append(parts, name)
	}
	out := strings.Join(parts, "、")
	if n > limit {
		out += " 等"
	}
	return out
}

func runningToolTrailer(a *Agent) string {
	a.mu.Lock()
	tools := append([]liveToolCall(nil), a.liveTools...)
	msgs := append([]llm.Message(nil), a.Messages...)
	a.mu.Unlock()
	if len(tools) == 0 {
		tools = pendingToolsFromMessages(msgs)
	}
	if len(tools) == 0 {
		return ""
	}
	return "当前还在跑 " + formatLiveTools(tools) + "。"
}

func (m *Manager) steerStatusReply(a *Agent) string {
	a.mu.Lock()
	status := a.Status
	reason := strings.TrimSpace(a.BlockedReason)
	phase := a.turnPhase
	tools := append([]liveToolCall(nil), a.liveTools...)
	last := strings.TrimSpace(a.LastTool)
	msgs := append([]llm.Message(nil), a.Messages...)
	a.mu.Unlock()
	if len(tools) == 0 {
		tools = pendingToolsFromMessages(msgs)
	}

	var b strings.Builder
	b.WriteString("能看到，消息已收到。")
	if len(tools) > 0 {
		b.WriteString("当前正在跑 ")
		b.WriteString(formatLiveTools(tools))
		b.WriteString("。")
		return b.String()
	}
	if status == StatusBlocked {
		b.WriteString("当前在等待工具审批")
		if reason != "" {
			b.WriteString("（")
			b.WriteString(reason)
			b.WriteString("）")
		} else if last != "" {
			b.WriteString("（")
			b.WriteString(last)
			b.WriteString("）")
		}
		b.WriteString("。")
		return b.String()
	}
	switch phase {
	case "streaming":
		b.WriteString("当前正在生成回复。")
	case "thinking":
		b.WriteString("当前正在思考。")
	case "tool":
		if last != "" {
			b.WriteString("当前正在跑 ")
			b.WriteString(last)
			b.WriteString("。")
		} else {
			b.WriteString("当前正在调用工具。")
		}
	default:
		if last != "" {
			b.WriteString("当前还在继续，最近一次工具是 ")
			b.WriteString(last)
			b.WriteString("。")
		} else if status == StatusRunning {
			b.WriteString("当前这一轮还在进行。")
		} else {
			b.WriteString("当前这一轮还在进行。")
		}
	}
	return b.String()
}

func pendingToolsFromMessages(msgs []llm.Message) []liveToolCall {
	done := map[string]bool{}
	for _, msg := range msgs {
		if msg.Role == "tool" && msg.ToolID != "" {
			done[msg.ToolID] = true
		}
	}
	var out []liveToolCall
	for _, msg := range msgs {
		if msg.Role != "assistant" {
			continue
		}
		for _, c := range msg.ToolCalls {
			if c.ID != "" && done[c.ID] {
				continue
			}
			out = append(out, liveToolCall{
				ID:     c.ID,
				Name:   c.Name,
				Detail: shortToolDetail(c.Name, "", string(c.Input)),
			})
		}
	}
	return out
}

func formatLiveTools(tools []liveToolCall) string {
	parts := make([]string, 0, len(tools))
	for _, t := range tools {
		name := strings.TrimSpace(t.Name)
		if name == "" {
			name = strings.TrimSpace(t.Title)
		}
		if name == "" {
			name = "工具"
		}
		if t.Detail != "" {
			parts = append(parts, name+"（"+t.Detail+"）")
		} else {
			parts = append(parts, name)
		}
	}
	return strings.Join(parts, "、")
}

func (m *Manager) completeAside(ctx context.Context, a *Agent, user llm.Message) (string, error) {
	sn := a.Snapshot()
	sys := llm.Message{
		Role:    "system",
		Content: m.asideSystemPromptFor(a, sn),
	}
	history := asideHistory(sn)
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

func (m *Manager) asideSystemPromptFor(a *Agent, sn *Agent) string {
	var b strings.Builder
	b.WriteString(asideSystemPrompt)
	dir := ""
	if sn != nil {
		dir = strings.TrimSpace(sn.EffectiveWorkDir(m))
	}
	if dir == "" && a != nil {
		dir = strings.TrimSpace(a.EffectiveWorkDir(m))
	}
	if dir != "" {
		fmt.Fprintf(&b, "\n当前会话已经在用户的本地工作区里运行，工作目录是 %s。这就是本地仓库。", dir)
	}
	tools := a.snapshotLiveTools()
	if len(tools) > 0 {
		fmt.Fprintf(&b, "\n当前正在跑：%s。", formatLiveTools(tools))
	} else if sn != nil && strings.TrimSpace(sn.LastTool) != "" {
		fmt.Fprintf(&b, "\n最近一次工具是 %s。", sn.LastTool)
	}
	return b.String()
}

func asideHistory(sn *Agent) []llm.Message {
	if sn == nil {
		return nil
	}
	var history []llm.Message
	for _, msg := range sn.Messages {
		if msg.Role != "user" && msg.Role != "assistant" && msg.Role != "tool" {
			continue
		}
		c := msg.Content
		limit := 4000
		if msg.Role == "tool" {
			limit = 2000
		}
		if len(c) > limit {
			c = c[:limit] + "…"
		}
		out := llm.Message{Role: msg.Role, Content: c, ToolID: msg.ToolID, ToolCalls: msg.ToolCalls}
		history = append(history, out)
	}
	if len(history) > 24 {
		history = history[len(history)-24:]
	}
	return history
}
