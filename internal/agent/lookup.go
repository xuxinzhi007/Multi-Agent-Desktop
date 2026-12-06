package agent

// lookup.go 是会话名单上的查找、枚举和删除。

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"multi-agent-desktop/internal/wire"
	"multi-agent-desktop/internal/worktree"
)

func (m *Manager) Get(id string) (*Agent, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	a, ok := m.agents[id]
	return a, ok
}

// RootID 沿 ParentID 往上找到根会话。子会话的审批卡要挂在根会话的
// 飞书 run 上；找不到或成环时返回当前 id，调用方按原样处理。
func (m *Manager) RootID(id string) string {
	if m == nil || id == "" {
		return id
	}
	cur := id
	for i := 0; i < 32; i++ {
		a, ok := m.Get(cur)
		if !ok {
			return cur
		}
		p := a.Snapshot().ParentID
		if p == "" || p == cur {
			return cur
		}
		cur = p
	}
	return cur
}

func (m *Manager) List() []*Agent {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*Agent, 0, len(m.order))
	for _, id := range m.order {
		if a, ok := m.agents[id]; ok {
			out = append(out, a)
		}
	}
	return out
}

func (m *Manager) Delete(id string) bool {
	return m.remove(id, true)
}

// remove 从名单里拿掉一个会话。cancel 为假时不打断正在跑的这一轮，
// 这样会话可以在删掉自己之后把这句话说完。
func (m *Manager) remove(id string, cancel bool) bool {
	m.mu.Lock()
	a, ok := m.agents[id]
	if ok {
		delete(m.agents, id)
		for i, x := range m.order {
			if x == id {
				m.order = append(m.order[:i], m.order[i+1:]...)
				break
			}
		}
	}
	m.mu.Unlock()

	if !ok {
		return false
	}

	// 会话没了，它的独立工作树也该收掉。失败只记日志：
	// 删会话是用户意图，不能被一个 git 锁挡住。
	if sn := a.Snapshot(); sn.Worktree != "" {
		info := worktree.Info{Repo: sn.WorktreeRepo, Path: sn.Worktree, Branch: sn.WorktreeBranch}
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			if err := worktree.Remove(ctx, info); err != nil {
				log.Printf("清理 worktree 失败：%v", err)
			}
		}()
	}

	close(a.done)
	if cancel {
		a.stop()
	}
	// 会话删了，「本会话允许」的授权没有意义，避免同名新会话继承旧授权。
	if appr := m.Approvals(); appr != nil {
		appr.Forget(id)
	}
	go m.emit("agent.deleted", wire.AgentDeletedEvent{ID: id})
	m.goSave()
	return true
}

func (m *Manager) FindByName(name string) (*Agent, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fmt.Errorf("agent name is empty")
	}
	var hit *Agent
	for _, a := range m.List() {
		if a.Name != name && a.ID != name {
			continue
		}
		if hit != nil {
			return nil, fmt.Errorf("多个会话都叫 %s", name)
		}
		hit = a
	}
	if hit == nil {
		return nil, fmt.Errorf("没有叫 %s 的会话", name)
	}
	return hit, nil
}
