package agent

// persist.go 是会话存档的加载、落盘和进程退出时的收尾。

import (
	"encoding/json"
	"os"
)

// SetStore 设置持久化路径，并尝试加载。
// path 仍是历史的 agents.json 位置，用来定位数据目录；真正的读写落在同目录的
// sessions.db。若库无法建立且只有 JSON 可用，会回退到 JSON，不会同时写两份。
func (m *Manager) SetStore(path string) error {
	// 换路径前排干在飞的旧路径写：pending 协程必须在换路径前落定，
	// 否则旧快照会按新路径再写一遍（或把旧目录的 .tmp 留到清理之后）。
	m.saveWG.Wait()
	m.saveMu.Lock()
	m.closeSQLStore()
	m.mu.Lock()
	m.store = path
	m.mu.Unlock()
	m.saveMu.Unlock()
	if path == "" {
		return nil
	}
	return m.attachStore(path)
}

// attachStore 打开 sessions.db，必要时从 agents.json 迁入，再 Load。
// 已有 sessions.db 却打不开时直接返回错误，避免误用一份过期 JSON 把库盖掉。
// 库还不存在、新建或迁移失败时，回退到读 JSON（JSON 损坏则 Load 仍会报错）。
func (m *Manager) attachStore(path string) error {
	existed := sessionDBExists(path)
	db, err := openSessionDB(path)
	if err != nil {
		if existed {
			return err
		}
		m.mu.Lock()
		m.sqlStore = nil
		m.mu.Unlock()
		return m.Load()
	}
	m.mu.Lock()
	m.sqlStore = db
	m.mu.Unlock()
	return m.Load()
}

func (m *Manager) closeSQLStore() {
	m.mu.Lock()
	db := m.sqlStore
	m.sqlStore = nil
	m.mu.Unlock()
	if db != nil {
		_ = db.close()
	}
}

// CloseStore 关掉当前的会话库句柄，不再写盘，也不改 store 路径。
//
// 用途是有人要拿掉 / 删掉数据库所在目录时先松手：Windows 上开着 WAL 的
// sqlite 文件不能被删，不放句柄就只会看到「The process cannot access the file」。
// 正常退出走 Shutdown，它会顺手把内容刷完。
func (m *Manager) CloseStore() {
	m.waitSaves()
	m.saveMu.Lock()
	m.closeSQLStore()
	m.saveMu.Unlock()
}

// Save 把所有 agent 序列化到磁盘。
//
// 同步语义：返回时，本次调用之前触发的所有异步落盘（goSave）都已落定，
// 磁盘上的文件是最终快照；Save 自身不计入 saveWG，不会自等待死锁。
// Save 返回之后新触发的 goSave 属于后续变更，不在本契约内。
// 有 sessions.db 时在一个事务里按行写入；否则仍是写临时文件再 rename 的 JSON。
func (m *Manager) Save() error {
	// 先排干在飞的异步快照：它们各自是一份当时的状态，必须在本次同步写之前落定，
	// 否则同步写完后又会被旧快照覆盖上来。
	m.saveWG.Wait()
	return m.saveNow()
}

// goSave 异步落盘，对高频连续触发做合并去抖，并登记到 saveWG 便于测试同步等待。
func (m *Manager) goSave() {
	m.saveStateMu.Lock()
	if m.saveRunning {
		m.saveDirty = true
		m.saveStateMu.Unlock()
		return
	}
	m.saveRunning = true
	m.saveDirty = false
	m.saveWG.Add(1)
	m.saveStateMu.Unlock()

	go func() {
		defer m.saveWG.Done()
		for {
			_ = m.saveNow()
			m.saveStateMu.Lock()
			if !m.saveDirty {
				m.saveRunning = false
				m.saveStateMu.Unlock()
				return
			}
			m.saveDirty = false
			m.saveStateMu.Unlock()
		}
	}()
}

// waitSaves 阻塞直到所有异步落盘结束（测试用）。
func (m *Manager) waitSaves() { m.saveWG.Wait() }

// WaitWorkers 阻塞直到所有 workerLoop 协程退出。
// 前提：先 Delete（关闭各 agent 的 done）或 Shutdown 收尾；Stop/StopAll 只取消当前执行、
// 不终止 worker，单独调用本方法不会返回。
func (m *Manager) WaitWorkers() { m.workerWG.Wait() }

// drainTest 停掉并删掉全部 agent，再排干 worker 协程与落盘协程。测试 cleanup 用：
// 返回后没有后台 goroutine 再读写本 Manager 的请求/会话内存。
func (m *Manager) drainTest() {
	for _, a := range m.List() {
		m.remove(a.ID, true)
	}
	m.WaitWorkers()
	m.waitSaves()
	m.closeSQLStore()
}

// WaitSaves 阻塞直到所有在飞的异步落盘结束。进程退出、测试清理时调用：
// 返回后不会再有后台协程往 store 路径写文件。
func (m *Manager) WaitSaves() { m.saveWG.Wait() }

// Shutdown 停掉进行中的请求并等落盘结束。进程收到退出信号后调用。
func (m *Manager) Shutdown() {
	m.mu.RLock()
	list := make([]*Agent, 0, len(m.order))
	for _, id := range m.order {
		if a, ok := m.agents[id]; ok {
			list = append(list, a)
		}
	}
	m.mu.RUnlock()
	for _, a := range list {
		a.StopAll()
	}
	_ = m.Save()
	m.waitSaves()
	m.closeSQLStore()
}

// writeFileAtomic 先写同目录临时文件再 rename，避免并发/崩溃留下半个文件。
func writeFileAtomic(path string, buf []byte) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(buf)
	serr := f.Sync()
	cerr := f.Close()
	if werr != nil || serr != nil || cerr != nil {
		_ = os.Remove(tmp)
		if werr != nil {
			return werr
		}
		if serr != nil {
			return serr
		}
		return cerr
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func (m *Manager) Load() error {
	m.mu.RLock()
	store := m.store
	m.mu.RUnlock()
	if store == "" {
		return nil
	}

	// 与 Save 互斥，避免读到正在被替换的文件。
	m.saveMu.Lock()
	defer m.saveMu.Unlock()

	data, err := m.readPersisted(store)
	if err != nil {
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	for _, saved := range data {
		// Load 是幂等的：同一个 ID 已经在内存里就不再造第二个 Agent。
		// 早先这里无条件 append + 起 worker，第二次 Load（SetStore 内部一次、
		// 调用方再显式一次）会把同一会话的旧 worker 变成孤儿：done 永远不会被
		// close，WaitWorkers 永远不返回，测试直接挂死，m.order 里还会出现重复 ID。
		if saved == nil || saved.ID == "" {
			continue
		}
		if _, exists := m.agents[saved.ID]; exists {
			continue
		}
		if leftoverLearner(saved) {
			continue
		}
		a := hydratePersisted(saved)
		m.agents[a.ID] = a
		m.order = append(m.order, a.ID)
		m.workerWG.Add(1)
		go a.workerLoop(m)
	}
	if m.loadedCanon == nil {
		m.loadedCanon = map[string]string{}
	}
	for _, id := range m.order {
		if a, ok := m.agents[id]; ok {
			if _, exists := m.loadedCanon[id]; !exists {
				// 在已持有 m.mu 时记下刚读入的哈希；已有条目不覆盖，避免把本进程未落盘的改动当成“磁盘原样”。
				m.loadedCanon[id] = canonHash(a.persistCopy())
			}
		}
	}
	return nil
}

// RefreshFromStore 把别的进程（如另一个终端的 CLI）新建并已落盘的会话
// 补进本进程的内存名单。Load 本身幂等：已在内存的 ID 不动，只补新的。
// 桌面与 CLI 共用 sessions.db，但各自内存名单独立——不刷新就看不见对方新建的会话。
func (m *Manager) RefreshFromStore() int {
	m.mu.RLock()
	store := m.store
	m.mu.RUnlock()
	if store == "" {
		return 0
	}
	before := len(m.List())
	_ = m.Load()
	after := len(m.List())
	if after > before {
		return after - before
	}
	return 0
}

// readPersisted 在已持有 saveMu 时读取当前生效的存档。
func (m *Manager) readPersisted(store string) ([]*Agent, error) {
	m.mu.RLock()
	db := m.sqlStore
	m.mu.RUnlock()
	if db != nil && db.ready {
		return db.loadAll()
	}
	buf, err := os.ReadFile(store)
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

// hydratePersisted 把落盘快照变成可运行的会话对象。重启后状态一律空闲。
func hydratePersisted(saved *Agent) *Agent {
	return &Agent{
		ID:             saved.ID,
		Name:           saved.Name,
		Role:           saved.Role,
		Color:          saved.Color,
		Status:         StatusIdle,
		CreatedAt:      saved.CreatedAt,
		Messages:       saved.Messages,
		Backend:        canonicalBackendStored(saved.Backend),
		Runtime:        DisplayRuntime(saved.Runtime),
		ACP:            saved.ACP.Copy(),
		WorkDir:        saved.WorkDir,
		ExtraDirs:      append([]string(nil), saved.ExtraDirs...),
		LLMCfg:         saved.LLMCfg,
		ParentID:       saved.ParentID,
		Depth:          saved.Depth,
		Worktree:       saved.Worktree,
		WorktreeBranch: saved.WorktreeBranch,
		WorktreeRepo:   saved.WorktreeRepo,
		WorktreeFrom:   saved.WorktreeFrom,
		Knowledge:      append([]string(nil), saved.Knowledge...),
		BlockedReason:  saved.BlockedReason,
		BioPinned:      saved.BioPinned,
		PermissionMode: saved.PermissionMode,
		AllowedTools:   append([]string(nil), saved.AllowedTools...),
		Proposal:       saved.Proposal,
		Persona:        saved.Persona,
		HistoryRev:     saved.HistoryRev,
		CtxSummary:     saved.CtxSummary,
		CtxCovered:     saved.CtxCovered,
		queue:          make(chan PromptRequest, 32),
		done:           make(chan struct{}),
	}
}
