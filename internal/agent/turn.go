package agent

import (
	"strings"
	"time"
	"unicode"

	"multi-agent-desktop/internal/llm"
)

// turnInput 是一轮真正交给各个后端的输入。
// 群聊和飞书进线都是短暂输入：只用于这一轮，不写入会话 Messages。
type turnInput struct {
	Text         string
	ChannelID    string
	Context      string
	Blocks       []llm.Block
	FromFeishu   bool
	FeishuChatID string
	FeishuJoin   bool
	FeishuGroup  bool
}

func turnFromRequest(req PromptRequest) turnInput {
	return turnInput{
		Text:         req.Text,
		ChannelID:    req.ChannelID,
		Context:      req.Context,
		Blocks:       req.Blocks,
		FromFeishu:   req.FromFeishu,
		FeishuChatID: req.FeishuChatID,
		FeishuJoin:   req.FeishuJoin,
		FeishuGroup:  req.FeishuGroup,
	}
}

func (in turnInput) ephemeral() bool {
	return in.ChannelID != "" || in.FromFeishu
}

func (in turnInput) contextSource() string {
	if in.FromFeishu {
		return "feishu"
	}
	if in.ChannelID != "" {
		return "channel"
	}
	return ""
}

// turnHistory 构造这一轮发给模型的历史。
// 群回合只带该群的上文，不拼私聊历史。
// 飞书回合带上编程会话已有历史，再附上本轮飞书不信任输入。
// 本地回合沿用已写入会话的 Messages（调用方已追加本轮用户消息）。
func turnHistory(msgs []llm.Message, in turnInput) []llm.Message {
	source := in.contextSource()
	switch {
	case in.ChannelID != "":
		var history []llm.Message
		history = appendUntrusted(history, source, in.Context)
		return append(history, untrustedUser(source, in.Text, in.Blocks))
	case in.FromFeishu:
		// 飞书回合只用本房间的记录，不拼编程会话历史。
		//
		// 以前这里把整个 a.Messages 带上，于是群 A、群 B、私聊共用同一份历史：
		// 在群里说的话会「继承」私聊里聊过的东西，另一个群的上下文也跟着进来。
		// 房间记录已由 s.log.Transcript(chatID) 按会话现算，本身就带够了上下文；
		// 飞书回合本来也不写回 Messages（见 TestFeishuTurnDoesNotPersistIntoSessionMessages）。
		history := []llm.Message{}
		history = appendUntrusted(history, source, in.Context)
		return append(history, untrustedUser(source, in.Text, in.Blocks))
	default:
		return append([]llm.Message(nil), msgs...)
	}
}

func appendUntrusted(history []llm.Message, source, body string) []llm.Message {
	if fenced := llm.FenceUntrusted(source, body); fenced != "" {
		history = append(history, llm.Message{Role: "user", Content: fenced, Timestamp: time.Now().Unix()})
	}
	return history
}

func untrustedUser(source, text string, blocks []llm.Block) llm.Message {
	content := text
	if fenced := llm.FenceUntrusted(source, text); fenced != "" {
		content = fenced
	}
	return llm.Message{Role: "user", Content: content, Blocks: blocks, Timestamp: time.Now().Unix()}
}

// turnRunID 是这一轮检查点的键。群和飞书必须与私聊分开，
// 否则短暂的房间上下文会写进编程会话的检查点。
func turnRunID(agentID string, in turnInput) string {
	if in.ChannelID != "" {
		return agentID + "__" + sanitizeRunToken(in.ChannelID)
	}
	if in.FromFeishu {
		if id := sanitizeRunToken(in.FeishuChatID); id != "" {
			return agentID + "__feishu__" + id
		}
		return agentID + "__feishu"
	}
	return agentID
}

func sanitizeRunToken(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
			continue
		}
		b.WriteByte('_')
	}
	return b.String()
}
