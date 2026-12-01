package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"multi-agent-desktop/internal/llm"
	"multi-agent-desktop/internal/skill"
)

type ContextStats struct {
	Messages       int
	EstimatedTok   int
	WindowLimitTok int
	Percent        int
	GuideFile      string
	SkillCount     int
	MCPToolCount   int
	PluginToolCnt  int
	// Compacted 是已经收进摘要、不再原样发给模型的消息条数。
	Compacted int
	// SentMessages 是这一轮真正会带给模型的历史消息条数。
	SentMessages int
	// InjectedNotes 是这一轮系统提示里实际注入的已挂笔记标题。
	InjectedNotes []string
	// InjectedNoteCount 与 InjectedNotes 条数相同，便于展示。
	InjectedNoteCount int
	// InjectedSkills 是这一轮系统提示技能清单里实际列出的技能名（最多与 Catalog 上限相同）。
	InjectedSkills []string
}

// guideCacheEntry 是按单个文件缓存的规范文档结果；命中条件 = 路径 + mtime + 大小。
type guideCacheEntry struct {
	fileName string
	content  string
	modTime  time.Time
	size     int64
}

// workspaceGuideFor 是 LoadWorkspaceGuide 的每轮热路径缓存版。
//
// 每次 loop 提问都要把 AGENTS.md / CLAUDE.md 塞进系统提示；文件没变时反复
// os.Open + io.ReadAll 是纯浪费，也让 system 前缀的装配路径每轮都在做磁盘 IO。
// 命中条件用 mtime + size：文件一改（保存 / 覆盖）mtime 就变，缓存自然失效。
// 未找到时不做负缓存（仍每轮 stat 一次，但 stat 比读文件便宜得多）。
func (m *Manager) workspaceGuideFor(workDir string) (fileName, content string) {
	w := strings.TrimSpace(workDir)
	if w == "" {
		return "", ""
	}
	for _, name := range []string{"AGENTS.md", "CLAUDE.md", ".cursorrules"} {
		fp := filepath.Join(w, name)
		fi, err := os.Stat(fp)
		if err != nil {
			continue
		}
		key := fp
		m.cacheMu.Lock()
		e, ok := m.guideCache[key]
		m.cacheMu.Unlock()
		if ok && e.modTime.Equal(fi.ModTime()) && e.size == fi.Size() {
			return e.fileName, e.content
		}
		fn, txt := readGuideFile(name, fp)
		if txt == "" {
			continue
		}
		m.cacheMu.Lock()
		m.guideCache[key] = guideCacheEntry{fileName: fn, content: txt, modTime: fi.ModTime(), size: fi.Size()}
		m.cacheMu.Unlock()
		return fn, txt
	}
	return "", ""
}

// LoadWorkspaceGuide 按主流约定查找工作区根目录下的项目规范文档（AGENTS.md / CLAUDE.md / .cursorrules），
// 并在不破坏上下文预算的前提下安全裁剪（上限 4000 字符）。
func LoadWorkspaceGuide(workDir string) (fileName, content string) {
	w := strings.TrimSpace(workDir)
	if w == "" {
		return "", ""
	}
	for _, name := range []string{"AGENTS.md", "CLAUDE.md", ".cursorrules"} {
		if fn, txt := readGuideFile(name, filepath.Join(w, name)); txt != "" {
			return fn, txt
		}
	}
	return "", ""
}

// readGuideFile 读一个候选规范文件并做 4000 字符裁剪；读不到或为空返回空串。
func readGuideFile(name, fp string) (fileName, content string) {
	f, err := os.Open(fp)
	if err != nil {
		return "", ""
	}
	defer f.Close()
	buf, rerr := io.ReadAll(io.LimitReader(f, 16384))
	if rerr != nil || len(buf) == 0 {
		return "", ""
	}
	txt := strings.TrimSpace(string(buf))
	if txt == "" {
		return "", ""
	}
	if utf8.RuneCountInString(txt) > 4000 {
		txt = clipRunes(txt, 4000) + "\n...[项目规范过长已截断，完整内容可用 read_file 查看]"
	}
	return name, txt
}

// EstimateContextUsage 估算下一轮会发给模型多少 token，供 CLI 状态栏与 /context 展示。
//
// 口径必须和真正发出去的一致，否则这个数字就是摆设：
//   - 窗口大小用 llm.ContextLimit，和循环决定何时压缩用的是同一张表；
//   - 消息用 llm.EstMessages，和循环的预算是同一种算法；
//   - 已经收进摘要的消息不再计入，只算摘要本身；
//   - 豆包 CLI 的会话不走我们的循环，发出去的是一段拼好的提示词，就按那段算。
func (m *Manager) EstimateContextUsage(agentID, workDir string) ContextStats {
	if m == nil {
		return ContextStats{WindowLimitTok: 128000}
	}
	cfg := llm.ApplyDefaults(m.LLMConfigFor(agentID))
	limit := llm.ContextLimit(cfg)
	guideFile, guideBody := m.workspaceGuideFor(workDir)
	skills := m.ListSkillsFor(workDir)
	catalog := skill.Catalog(skills, 40)
	injectedSkills := make([]string, 0, min(len(skills), 40))
	for i, sk := range skills {
		if i >= 40 {
			break
		}
		injectedSkills = append(injectedSkills, sk.Name)
	}
	stats := ContextStats{WindowLimitTok: limit, GuideFile: guideFile, SkillCount: len(skills), InjectedSkills: injectedSkills}

	var msgs []llm.Message
	summary, covered, role := "", 0, ""
	var knowledgeIDs []string
	if a, ok := m.Get(agentID); ok {
		a.mu.Lock()
		msgs = append([]llm.Message(nil), a.Messages...)
		summary, covered, role = a.CtxSummary, a.CtxCovered, a.Role
		knowledgeIDs = append([]string(nil), a.Knowledge...)
		a.mu.Unlock()
	}
	stats.Messages = len(msgs)
	summary, live := contextView(msgs, summary, covered)
	stats.Compacted = len(msgs) - len(live)

	total := 0
	if cfg.Provider == llm.DoubaoCLIProvider {
		prompt, sent := buildDoubaoPrompt(role, workDir, summary, live)
		total = llm.EstTokens(prompt)
		stats.SentMessages = sent
	} else {
		total = 2600 // 系统静态提示词 + 内置工具 Schema 基准开销
		total += llm.EstTokens(guideBody)
		if catalog != "" {
			total += llm.EstTokens(catalog)
		}
		if mcps := m.MCP(); mcps != nil {
			stats.MCPToolCount = mcps.Tools()
			if n := mcps.SchemaTokens(llm.EstTokens); n > 0 {
				total += n
			} else {
				total += stats.MCPToolCount * 95
			}
		}
		m.mu.RLock()
		plugFn := m.pluginTools
		extraFn := m.extraTools
		m.mu.RUnlock()
		if plugFn != nil {
			stats.PluginToolCnt = len(plugFn(workDir, agentID))
		}
		if extraFn != nil {
			stats.PluginToolCnt += len(extraFn(workDir, agentID))
		}
		total += stats.PluginToolCnt * 80
		if summary != "" {
			total += llm.EstMessages([]llm.Message{{Role: "system", Content: summary}})
		}
		total += llm.EstMessages(live)
		stats.SentMessages = len(live)
		if m.knowledge != nil && len(knowledgeIDs) > 0 {
			block, ids := m.knowledge.View(agentID, role, knowledgeIDs, "", 1600)
			if block != "" {
				total += llm.EstTokens(block)
			}
			stats.InjectedNotes = injectedNoteTitles(m, ids)
			stats.InjectedNoteCount = len(stats.InjectedNotes)
		}
	}
	stats.EstimatedTok = total
	stats.Percent = (total * 100) / max(1, limit)
	if stats.Percent > 100 {
		stats.Percent = 100
	}
	return stats
}

func injectedNoteTitles(m *Manager, ids []string) []string {
	if len(ids) == 0 {
		return nil
	}
	titles := make([]string, 0, len(ids))
	index := map[string]string{}
	if kb := m.NoteBook(); kb != nil {
		for _, n := range kb.ListNotes() {
			id, _ := n["id"].(string)
			if id == "" {
				continue
			}
			title, _ := n["title"].(string)
			if title == "" {
				title = id
			}
			index[id] = title
		}
	}
	for _, id := range ids {
		if title := index[id]; title != "" {
			titles = append(titles, title)
		} else {
			titles = append(titles, id)
		}
	}
	return titles
}

// CompactResult 是一次手动压缩的结果。
type CompactResult struct {
	Before  int    // 压缩前的消息条数
	After   int    // 压缩后的消息条数
	Dropped int    // 这次收进摘要的消息条数
	Summary string // 摘要全文
	Backup  string // 压缩前完整历史的备份文件。空表示没有可写的数据目录。
}

// CompactSession 是手动压缩：把较早的对话交给模型写成一份接续摘要，
// 用「摘要 + 最近一小段原文」替换掉历史。
//
// 这是一次真实的模型调用，长对话要几十秒。摘要没写出来就报错，历史一个字不动——
// 压缩是不可逆的，绝不能拿凑出来的几行字顶替原文。替换之前还会把完整历史
// 另存一份，摘要写坏了也找得回来。
func (m *Manager) CompactSession(ctx context.Context, agentID, focus string) (CompactResult, error) {
	var res CompactResult
	if m == nil {
		return res, errors.New("没有会话内核")
	}
	a, ok := m.Get(agentID)
	if !ok {
		return res, errors.New("会话不存在")
	}
	a.mu.Lock()
	if a.Status == StatusRunning {
		a.mu.Unlock()
		return res, errors.New("当前会话正在运行中，请先停止再压缩")
	}
	msgs := append([]llm.Message(nil), a.Messages...)
	oldSummary, oldCovered := a.CtxSummary, a.CtxCovered
	a.mu.Unlock()
	res.Before, res.After = len(msgs), len(msgs)

	// 已经压过的部分不重读：自动压缩留下的摘要、上一次 /compact 留在最前面的
	// 摘要消息，都直接当作「已有摘要」，只把后面新增的对话并进去。
	previous, live := contextView(msgs, oldSummary, oldCovered)
	if previous == "" && len(live) > 0 && isCompactSummary(live[0]) {
		previous = compactSummaryText(live[0])
		live = live[1:]
	}

	cfg := llm.ApplyDefaults(m.LLMConfigFor(agentID))
	window := llm.ContextLimit(cfg)
	// 最近的一小段原样留下，模型接着干活时不用全靠摘要回忆刚才那几步。
	cut := llm.TailStart(live, clampInt(window/10, 1000, 8000))
	if cut <= 0 {
		return res, fmt.Errorf("没有可压缩的更早对话（最近这段只有约 %d token，会原样保留）", llm.EstMessages(live))
	}

	ask, err := m.summaryCompleter(cfg)
	if err != nil {
		return res, err
	}
	job := newSummaryJob(ask, cfg, clampInt(window/16, 600, 3000))
	job.focus = focus
	summary, err := job.run(ctx, previous, live[:cut])
	if err != nil {
		return res, fmt.Errorf("摘要没有写出来，历史原样保留：%w", err)
	}

	compacted := make([]llm.Message, 0, 1+len(live)-cut)
	compacted = append(compacted, llm.Message{
		Role:      "user",
		Content:   compactMark + "\n" + summary,
		Timestamp: time.Now().Unix(),
	})
	compacted = append(compacted, live[cut:]...)

	res.Backup = m.backupTranscript(agentID, msgs, oldSummary, oldCovered)

	// 写摘要的这段时间锁是放开的。会话要是又收到了消息，就不能拿旧快照盖回去。
	a.mu.Lock()
	if a.Status == StatusRunning || len(a.Messages) != len(msgs) {
		a.mu.Unlock()
		return res, errors.New("压缩期间会话有了新消息，这次没有替换历史，请再试一次")
	}
	a.Messages = compacted
	a.CtxSummary, a.CtxCovered = "", 0
	a.mu.Unlock()
	if err := m.saveNow(); err != nil {
		return res, fmt.Errorf("已压缩，但没能写盘：%w", err)
	}

	res.After = len(compacted)
	res.Dropped = len(msgs) - len(live) + cut
	res.Summary = summary
	return res, nil
}

// backupTranscript 把压缩前的完整历史另存一份，返回文件路径。写不了就返回空串。
func (m *Manager) backupTranscript(agentID string, msgs []llm.Message, summary string, covered int) string {
	m.mu.RLock()
	store := m.store
	m.mu.RUnlock()
	if store == "" {
		return ""
	}
	dir := filepath.Join(filepath.Dir(store), "compact-backup")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return ""
	}
	buf, err := json.MarshalIndent(map[string]any{
		"agentId":    agentID,
		"savedAt":    time.Now().Format(time.RFC3339),
		"ctxSummary": summary,
		"ctxCovered": covered,
		"messages":   msgs,
	}, "", " ")
	if err != nil {
		return ""
	}
	name := strings.Map(func(r rune) rune {
		if r == '-' || r == '_' || (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			return r
		}
		return '_'
	}, agentID)
	path := filepath.Join(dir, name+"-"+time.Now().Format("20060102-150405")+".json")
	if err := os.WriteFile(path, buf, 0o600); err != nil {
		return ""
	}
	return path
}

func clampInt(n, lo, hi int) int {
	if n < lo {
		return lo
	}
	if n > hi {
		return hi
	}
	return n
}

// UndoLastTurn 撤回当前会话的最后一轮用户提问及其后续工具/回复消息。
func (m *Manager) UndoLastTurn(agentID string) (int, error) {
	if m == nil {
		return 0, errors.New("没有会话内核")
	}
	a, ok := m.Get(agentID)
	if !ok {
		return 0, errors.New("会话不存在")
	}
	a.mu.Lock()
	if a.Status == StatusRunning {
		a.mu.Unlock()
		return 0, errors.New("当前会话正在运行中，请先停止再撤回")
	}
	n := len(a.Messages)
	if n == 0 {
		a.mu.Unlock()
		return 0, errors.New("当前会话还没有可撤回的消息")
	}
	cut := n - 1
	for cut > 0 && a.Messages[cut].Role != "user" {
		cut--
	}
	removed := n - cut
	a.Messages = append([]llm.Message(nil), a.Messages[:cut]...)
	// 撤回撤到了摘要覆盖的范围里：摘要讲的事有一部分已经不在历史里了，不能再用。
	if a.CtxCovered > cut {
		a.CtxSummary, a.CtxCovered = "", 0
	}
	a.mu.Unlock()
	_ = m.saveNow()
	return removed, nil
}

func clipRunes(s string, n int) string {
	rs := []rune(s)
	if len(rs) <= n {
		return s
	}
	return string(rs[:n]) + "…"
}
