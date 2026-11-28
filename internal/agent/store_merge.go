package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"

	"multi-agent-desktop/internal/llm"
)

// persistCopy 抽出一份可落盘的会话快照。与旧 saveNow 字段保持一致，
// 重启后状态一律记成空闲。
func (a *Agent) persistCopy() *Agent {
	a.mu.Lock()
	defer a.mu.Unlock()
	return &Agent{
		ID:             a.ID,
		Name:           a.Name,
		Role:           a.Role,
		Color:          a.Color,
		Status:         StatusIdle,
		CreatedAt:      a.CreatedAt,
		Messages:       append([]llm.Message(nil), a.Messages...),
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
		CtxSummary:     a.CtxSummary,
		CtxCovered:     a.CtxCovered,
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

// saveNow 持锁写盘，供同步 Save 与异步 goSave 复用。
// 异步协程走这里、不走 Save，避免在 saveWG 里等待自己造成死锁。
//
// 跨进程合并：加文件锁后读磁盘，只写入本进程改过（或新建）的会话，
// 本进程删掉的会话从文件里去掉，其它进程写进去的会话原样保留。
func (m *Manager) saveNow() error {
	m.mu.RLock()
	store := m.store
	m.mu.RUnlock()
	if store == "" {
		return nil
	}

	m.saveMu.Lock()
	defer m.saveMu.Unlock()

	return withStoreLock(store, func() error {
		disk, err := readStoreAgents(store)
		if err != nil {
			return err
		}

		m.mu.RLock()
		order := append([]string(nil), m.order...)
		live := make(map[string]*Agent, len(m.agents))
		for id, a := range m.agents {
			live[id] = a
		}
		canon := make(map[string]string, len(m.loadedCanon))
		for id, h := range m.loadedCanon {
			canon[id] = h
		}
		m.mu.RUnlock()

		ours := make(map[string]*Agent, len(live))
		ourHash := make(map[string]string, len(live))
		for id, a := range live {
			cp := a.persistCopy()
			ours[id] = cp
			ourHash[id] = canonHash(cp)
		}

		used := map[string]bool{}
		var out []*Agent
		for _, d := range disk {
			if d.ID == "" {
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

		buf, err := json.Marshal(out)
		if err != nil {
			return err
		}
		if err := writeFileAtomic(store, buf); err != nil {
			return err
		}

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
		return nil
	})
}
