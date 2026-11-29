package agent

import (
	"strings"

	"multi-agent-desktop/internal/llm"
)

type specialty struct {
	id    string
	label string
	role  string
	words []string
}

var specialties = []specialty{
	{"frontend", "前端", "前端开发，关注界面、组件和交互", []string{"前端", "react", "tsx", "css", "组件", "vite", "界面", "样式"}},
	{"backend", "后端", "后端开发，关注 API、数据和服务实现", []string{"后端", "api", "sql", "数据库", "grpc", "kratos", "接口", "服务端"}},
	{"review", "审查", "代码审查，关注正确性、副作用和兼容", []string{"审查", "review", "缺陷", "回归"}},
	{"test", "测试", "测试和验收，关注可复现的结果", []string{"测试", "验收", "复现"}},
}

// evolveProfile 曾经根据最近几句对话自动改名字和职责、绕过 BioPinned，
// 并写/挂/发布「擅长领域」笔记。人设只能由用户或明确的 set_profile / 界面修改。
func evolveProfile(m *Manager, a *Agent, messages []llm.Message) {
	return
}

func dominantSpecialty(messages []llm.Message) (id, label, role string, hits, total int) {
	var users []string
	for _, msg := range messages {
		if msg.Role != "user" {
			continue
		}
		text := strings.TrimSpace(msg.Content)
		if text == "" {
			continue
		}
		users = append(users, text)
	}
	if len(users) > 8 {
		users = users[len(users)-8:]
	}
	score := map[string]int{}
	for _, text := range users {
		best, n := classifySpecialty(text)
		if best == "" || n == 0 {
			continue
		}
		total++
		score[best]++
	}
	for _, sp := range specialties {
		if score[sp.id] > hits {
			hits = score[sp.id]
			id, label, role = sp.id, sp.label, sp.role
		}
	}
	return id, label, role, hits, total
}

func classifySpecialty(text string) (string, int) {
	low := strings.ToLower(text)
	best, n := "", 0
	tie := false
	for _, sp := range specialties {
		c := 0
		for _, w := range sp.words {
			if strings.Contains(low, strings.ToLower(w)) {
				c++
			}
		}
		if c > n {
			best, n, tie = sp.id, c, false
		} else if c == n && c > 0 {
			tie = true
		}
	}
	if tie {
		return "", 0
	}
	return best, n
}

func specialtyInName(name string) string {
	for _, sp := range specialties {
		if strings.Contains(strings.ToLower(name), strings.ToLower(sp.label)) {
			return sp.id
		}
	}
	return ""
}

func renameSpecialty(name, from, to string) string {
	var old, next string
	for _, sp := range specialties {
		if sp.id == from {
			old = sp.label
		}
		if sp.id == to {
			next = sp.label
		}
	}
	if old == "" || next == "" {
		return name
	}
	return strings.Replace(name, old, next, 1)
}

func rememberSpecialty(m *Manager, agentID, label, role string) {
	// 不再自动写、挂上或发布「擅长领域」笔记。
	return
}
