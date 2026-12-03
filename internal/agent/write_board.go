package agent

// write_board.go 是跨进程的写意图板。
//
// 终端1 和终端2 是独立进程、独立 Manager，进程内的 emit 互相看不见——
// 于是「你改完他再改」的盲撞。项目的卖点是可见与协调，这块板落在共享
// 数据目录（与 sessions.db 同目录），用 withStoreLock 做跨进程互斥，
// 让每个会话都能看到「别的会话正在改哪些文件」。
//
// 它只做可见与提示，不做硬拦截：硬拦截会卡死并行协作，可见性让人/模型
// 自己决定避让。条目带 PID 与时间戳，过期自动失效，回合结束主动清除。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// writeBoardTTL：超过这个时长没刷新的条目视为陈旧（进程可能已崩溃），不再提示。
const writeBoardTTL = 10 * time.Minute

// WriteIntent 是一个会话当前正在改的文件清单。
type WriteIntent struct {
	AgentID   string   `json:"agentId"`
	AgentName string   `json:"agentName"`
	PID       int      `json:"pid"`
	Paths     []string `json:"paths"`
	At        int64    `json:"at"`
}

type writeBoardFile struct {
	Intents map[string]WriteIntent `json:"intents"`
}

func (m *Manager) writeBoardPath() string {
	if m == nil || m.store == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(m.store), "write-board.json")
}

// NoteWriteBoard 记录本会话本轮要改的文件，跨进程可见。
func (m *Manager) NoteWriteBoard(a *Agent, paths []string) {
	p := m.writeBoardPath()
	if p == "" || a == nil || len(paths) == 0 {
		return
	}
	sn := a.Snapshot()
	_ = withStoreLock(m.store, func() error {
		b := readWriteBoard(p)
		b.Intents[sn.ID] = WriteIntent{
			AgentID:   sn.ID,
			AgentName: sn.Name,
			PID:       os.Getpid(),
			Paths:     paths,
			At:        time.Now().Unix(),
		}
		return writeWriteBoard(p, b)
	})
}

// ClearWriteBoard 回合结束后清掉本会话的写意图。
func (m *Manager) ClearWriteBoard(agentID string) {
	p := m.writeBoardPath()
	if p == "" || agentID == "" {
		return
	}
	_ = withStoreLock(m.store, func() error {
		b := readWriteBoard(p)
		delete(b.Intents, agentID)
		return writeWriteBoard(p, b)
	})
}

// OtherWriteIntents 返回别的会话（不同 agent，或同 agent 不同进程）正在改的文件，
// 过滤陈旧条目，按时间倒序。供 CLI / 桌面提示「另一会话正在改 X」。
func (m *Manager) OtherWriteIntents(selfAgentID string) []WriteIntent {
	p := m.writeBoardPath()
	if p == "" {
		return nil
	}
	var out []WriteIntent
	_ = withStoreLock(m.store, func() error {
		b := readWriteBoard(p)
		now := time.Now().Unix()
		for _, it := range b.Intents {
			if it.AgentID == selfAgentID && it.PID == os.Getpid() {
				continue
			}
			if now-it.At > int64(writeBoardTTL.Seconds()) {
				continue
			}
			out = append(out, it)
		}
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].At > out[j].At })
	return out
}

func readWriteBoard(p string) writeBoardFile {
	b := writeBoardFile{Intents: map[string]WriteIntent{}}
	data, err := os.ReadFile(p)
	if err != nil {
		return b
	}
	var parsed writeBoardFile
	if json.Unmarshal(data, &parsed) == nil && parsed.Intents != nil {
		return parsed
	}
	return b
}

func writeWriteBoard(p string, b writeBoardFile) error {
	data, err := json.Marshal(b)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".write-board-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	return os.Rename(tmpName, p)
}