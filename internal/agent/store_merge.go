package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"multi-agent-desktop/internal/llm"
)

// persistedKeepMessages 是落盘时至少保留的原文条数。
//
// 不按 token 算：这里只是控落盘体积，不是控上下文——发模型时的裁剪由
// loop 的 Summary/SummaryCovered 负责，两件事不混。留够最近一段
// （一次长任务 + 几轮对话）让会话回看与 /undo 仍然有意义。
const persistedKeepMessages = 200

// persistCopy 抽出一份可落盘的会话快照。与旧 saveNow 字段保持一致，
// 重启后状态一律记成空闲。
//
// 落盘时按 CtxCovered 裁掉已被摘要覆盖的消息。
//
// 内存里的 Messages 保持完整（/undo、/diff、回看要用），但那份完整历史
// 每轮都会整份序列化重写：实测单会话 1899 条 / 2.8MB，写盘与解析都吃在这上面，
// 而且随对话线性增长。发模型时本来就已经是「摘要 + Messages[CtxCovered:]」，
// 被覆盖那段落盘只用于展示，不参与推理。
//
// 裁掉的部分进 <dataDir>/trim-backup/<agentId>-<时间>.json，不做不可逆删除。
func (a *Agent) persistCopy() *Agent {
	a.mu.Lock()
	defer a.mu.Unlock()
	msgs := a.Messages
	covered := a.CtxCovered
	summary := a.CtxSummary
	// covered 是「摘要覆盖到第几条」。只有当它真正落在范围内、
	// 且保留的部分够长时才裁：留得太少会让会话回看一片空白。
	//
	// 裁掉之后不能只把 CtxCovered 归零——摘要会跟着丢（contextView 在
	// covered<=0 时直接返回空串）。把摘要改写成首条消息，和 /compact 一致：
	// 重启后这个会话看到的仍是一份「摘要 + 尾巴」。
	if covered > 0 && covered < len(msgs) && len(msgs)-covered >= persistedKeepMessages {
		if strings.TrimSpace(summary) != "" {
			head := llm.Message{
				Role:      "user",
				Content:   compactMark + "\n" + summary,
				Timestamp: time.Now().Unix(),
			}
			trimmed := make([]llm.Message, 0, 1+len(msgs)-covered)
			trimmed = append(trimmed, head)
			trimmed = append(trimmed, msgs[covered:]...)
			msgs = trimmed
		} else {
			msgs = msgs[covered:]
		}
		summary = ""
		covered = 0
	}
	return &Agent{
		ID:             a.ID,
		Name:           a.Name,
		Role:           a.Role,
		Persona:        a.Persona,
		Color:          a.Color,
		Status:         StatusIdle,
		CreatedAt:      a.CreatedAt,
		Messages:       append([]llm.Message(nil), msgs...),
		Backend:        a.Backend,
		Runtime:        a.Runtime,
		ACP:            a.ACP.Copy(),
		WorkDir:        a.WorkDir,
		ExtraDirs:      append([]string(nil), a.ExtraDirs...),
		LLMCfg:         a.LLMCfg,
		ParentID:       a.ParentID,
		Depth:          a.Depth,
		Worktree:       a.Worktree,
		WorktreeBranch: a.WorktreeBranch,
		WorktreeRepo:   a.WorktreeRepo,
		WorktreeFrom:   a.WorktreeFrom,
		BioPinned:      a.BioPinned,
		PermissionMode: a.PermissionMode,
		AllowedTools:   append([]string(nil), a.AllowedTools...),
		Proposal:       a.Proposal,
		HistoryRev:     a.HistoryRev,
		CtxSummary:     summary,
		CtxCovered:     covered,
		Knowledge:      append([]string(nil), a.Knowledge...),
	}
}

func canonHash(a *Agent) string {
	if a == nil {
		return ""
	}
	buf, err := json.Marshal(a)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(buf)
	return hex.EncodeToString(sum[:])
}

func readStoreAgents(path string) ([]*Agent, error) {
	buf, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	if len(buf) == 0 {
		return nil, nil
	}
	var data []*Agent
	if err := json.Unmarshal(buf, &data); err != nil {
		return nil, err
	}
	return data, nil
}

func (m *Manager) recordCanonLocked(copies []*Agent) {
	if m.loadedCanon == nil {
		m.loadedCanon = map[string]string{}
	}
	seen := map[string]bool{}
	for _, a := range copies {
		if a.ID == "" {
			continue
		}
		m.loadedCanon[a.ID] = canonHash(a)
		seen[a.ID] = true
	}
	// 本进程已经删掉、磁盘合并后也不再存在的会话，从 canon 里拿掉。
	// 磁盘上别人的会话不在 copies 里，也不该出现在 canon 中。
}

// recordLoadedCanon 在 Load 结束后记下刚读入的会话哈希，之后没改过的会话不会覆盖别人的更新。
func (m *Manager) recordLoadedCanon() {
	m.mu.RLock()
	ids := append([]string(nil), m.order...)
	agents := make([]*Agent, 0, len(ids))
	for _, id := range ids {
		if a, ok := m.agents[id]; ok {
			agents = append(agents, a)
		}
	}
	m.mu.RUnlock()
	copies := make([]*Agent, 0, len(agents))
	for _, a := range agents {
		copies = append(copies, a.persistCopy())
	}
	m.mu.Lock()
	if m.loadedCanon == nil {
		m.loadedCanon = map[string]string{}
	}
	for _, c := range copies {
		if c.ID == "" {
			continue
		}
		if _, ok := m.loadedCanon[c.ID]; !ok {
			m.loadedCanon[c.ID] = canonHash(c)
		}
	}
	m.mu.Unlock()
}

// mergeStoreAgents 把本进程的会话与磁盘上的会话合成一份应落盘的列表。
// 只覆盖本进程改过（或新建）的会话，本进程删掉的会话去掉，
// 其它进程写进去的会话原样保留。JSON 与 SQLite 两条写路径共用，避免两边漂移。
func mergeStoreAgents(disk []*Agent, ours map[string]*Agent, order []string, canon, ourHash map[string]string) []*Agent {
	used := map[string]bool{}
	var out []*Agent
	for _, d := range disk {
		if d == nil || d.ID == "" {
			continue
		}
		used[d.ID] = true
		_, inMem := ours[d.ID]
		_, wasOurs := canon[d.ID]
		if !inMem && wasOurs {
			// 本进程删掉了这个会话。
			continue
		}
		if inMem {
			if canon[d.ID] != ourHash[d.ID] || canon[d.ID] == "" {
				out = append(out, ours[d.ID])
				continue
			}
		}
		out = append(out, d)
	}
	for _, id := range order {
		if used[id] {
			continue
		}
		if cp, ok := ours[id]; ok {
			out = append(out, cp)
		}
	}
	return out
}

func (m *Manager) snapshotForSave() (store string, db *sessionDB, ours map[string]*Agent, ourHash map[string]string, order []string, canon map[string]string) {
	m.mu.RLock()
	store = m.store
	db = m.sqlStore
	order = append([]string(nil), m.order...)
	live := make(map[string]*Agent, len(m.agents))
	for id, a := range m.agents {
		live[id] = a
	}
	canon = make(map[string]string, len(m.loadedCanon))
	for id, h := range m.loadedCanon {
		canon[id] = h
	}
	m.mu.RUnlock()

	ours = make(map[string]*Agent, len(live))
	ourHash = make(map[string]string, len(live))
	for id, a := range live {
		cp := a.persistCopy()
		m.spillTrimmed(a, cp)
		ours[id] = cp
		ourHash[id] = canonHash(cp)
	}
	return store, db, ours, ourHash, order, canon
}

// spillTrimmed 把落盘时被裁掉的那段历史另存一份，不做不可逆删除。
//
// 裁剪只影响落盘体积，不影响推理（发模型本来就是摘要 + 尾巴）；
// 但人想看完整对话时得找得到。写不了就跳过——少一个备份，
// 不能让整个落盘失败。
func (m *Manager) spillTrimmed(live *Agent, cp *Agent) {
	if live == nil || cp == nil {
		return
	}
	live.mu.Lock()
	total, covered := len(live.Messages), live.CtxCovered
	live.mu.Unlock()
	if covered <= 0 || covered >= total || total-covered < persistedKeepMessages {
		return
	}
	if len(cp.Messages) == total {
		return
	}

	m.mu.RLock()
	store := m.store
	m.mu.RUnlock()
	if store == "" {
		return
	}
	dir := filepath.Join(filepath.Dir(store), "trim-backup")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}

	live.mu.Lock()
	dropped := append([]llm.Message(nil), live.Messages[:covered]...)
	summary := live.CtxSummary
	live.mu.Unlock()

	buf, err := json.Marshal(map[string]any{
		"agentId":  cp.ID,
		"savedAt":  time.Now().Format(time.RFC3339),
		"dropped":  covered,
		"kept":     len(cp.Messages),
		"summary":  summary,
		"messages": dropped,
	})
	if err != nil {
		return
	}
	name := fmt.Sprintf("%s-%s.json", cp.ID, time.Now().Format("20060102-150405"))
	_ = writeFileAtomic(filepath.Join(dir, name), buf)
}

func (m *Manager) recordSavedCanon(out []*Agent, ours map[string]*Agent, canon map[string]string) {
	m.mu.Lock()
	if m.loadedCanon == nil {
		m.loadedCanon = map[string]string{}
	}
	for _, a := range out {
		if _, ok := ours[a.ID]; ok {
			m.loadedCanon[a.ID] = canonHash(ours[a.ID])
		}
	}
	for id := range canon {
		if _, ok := ours[id]; !ok {
			delete(m.loadedCanon, id)
		}
	}
	m.mu.Unlock()
}

// saveNow 持锁写盘，供同步 Save 与异步 goSave 复用。
// 异步协程走这里、不走 Save，避免在 saveWG 里等待自己造成死锁。
//
// 优先写入同目录的 sessions.db（按行事务、WAL）。只有 SQLite 不可用时
// 才回退到整份 agents.json：加文件锁后读-合并-写，避免双写两份真相。
func (m *Manager) saveNow() error {
	m.saveMu.Lock()
	defer m.saveMu.Unlock()

	store, db, ours, ourHash, order, canon := m.snapshotForSave()
	if store == "" {
		return nil
	}

	if db != nil && db.ready {
		out, err := db.saveMerged(ours, order, canon, ourHash)
		if err != nil {
			return err
		}
		m.recordSavedCanon(out, ours, canon)
		return nil
	}

	return withStoreLock(store, func() error {
		disk, err := readStoreAgents(store)
		if err != nil {
			return err
		}
		out := mergeStoreAgents(disk, ours, order, canon, ourHash)
		buf, err := json.Marshal(out)
		if err != nil {
			return err
		}
		if err := writeFileAtomic(store, buf); err != nil {
			return err
		}
		m.recordSavedCanon(out, ours, canon)
		return nil
	})
}
