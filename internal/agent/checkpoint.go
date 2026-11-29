package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"multi-agent-desktop/internal/diff"
	"multi-agent-desktop/internal/workdir"
)

type fileOrigin struct {
	Abs     string
	Rel     string
	Existed bool
	Data    []byte
}

type checkpointTurn struct {
	files map[string]fileOrigin
	shell bool
}

type agentCheckpoints struct {
	session  map[string]fileOrigin
	thisTurn *checkpointTurn
	lastTurn *checkpointTurn
}

func (m *Manager) cpsOf(id string) *agentCheckpoints {
	if m.cps == nil {
		m.cps = map[string]*agentCheckpoints{}
	}
	cp, ok := m.cps[id]
	if !ok {
		cp = &agentCheckpoints{session: map[string]fileOrigin{}}
		m.cps[id] = cp
	}
	return cp
}

func (m *Manager) beginFileCheckpoints(id string) {
	if m == nil || id == "" {
		return
	}
	m.cpsMu.Lock()
	defer m.cpsMu.Unlock()
	cp := m.cpsOf(id)
	cp.thisTurn = &checkpointTurn{files: map[string]fileOrigin{}}
}

func (m *Manager) endFileCheckpoints(id string) {
	if m == nil || id == "" {
		return
	}
	m.cpsMu.Lock()
	defer m.cpsMu.Unlock()
	cp := m.cpsOf(id)
	if cp.thisTurn != nil {
		cp.lastTurn = cp.thisTurn
	}
	cp.thisTurn = nil
}

func (m *Manager) noteShellInTurn(id string) {
	if m == nil || id == "" {
		return
	}
	m.cpsMu.Lock()
	defer m.cpsMu.Unlock()
	cp := m.cpsOf(id)
	if cp.thisTurn == nil {
		cp.thisTurn = &checkpointTurn{files: map[string]fileOrigin{}}
	}
	cp.thisTurn.shell = true
}

func (m *Manager) LastTurnUsedShell(id string) bool {
	if m == nil || id == "" {
		return false
	}
	m.cpsMu.Lock()
	defer m.cpsMu.Unlock()
	cp := m.cps[id]
	return cp != nil && cp.lastTurn != nil && cp.lastTurn.shell
}

func (m *Manager) resolveCheckpointPath(a *Agent, p string) (abs, rel string, err error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", "", fmt.Errorf("empty path")
	}
	work := ""
	extra := []string(nil)
	if a != nil {
		work = a.EffectiveWorkDir(m)
		extra = a.EffectiveExtraDirs()
	}
	if work != "" {
		if roots, rerr := workdir.NewRoots(work, extra...); rerr == nil {
			abs, err = roots.Resolve(p)
			if err != nil {
				// 新建文件可能还没有路径可解析，回退到主目录拼接。
				if filepath.IsAbs(p) {
					abs = filepath.Clean(p)
					err = nil
				} else {
					abs = filepath.Join(work, p)
					err = nil
				}
			}
		} else if filepath.IsAbs(p) {
			abs = filepath.Clean(p)
		} else {
			abs = filepath.Join(work, p)
		}
	} else if filepath.IsAbs(p) {
		abs = filepath.Clean(p)
	} else {
		return "", "", fmt.Errorf("no workdir")
	}
	if work != "" {
		if r, rerr := filepath.Rel(work, abs); rerr == nil && !strings.HasPrefix(r, "..") {
			rel = r
		}
	}
	if rel == "" {
		rel = p
	}
	return abs, filepath.ToSlash(rel), nil
}

func (m *Manager) checkpointBeforeWrite(a *Agent, paths []string) {
	if m == nil || a == nil || len(paths) == 0 {
		return
	}
	type resolved struct {
		abs, rel string
	}
	var todo []resolved
	for _, p := range paths {
		abs, rel, err := m.resolveCheckpointPath(a, p)
		if err != nil || abs == "" {
			continue
		}
		todo = append(todo, resolved{abs: abs, rel: rel})
	}
	if len(todo) == 0 {
		return
	}
	m.cpsMu.Lock()
	defer m.cpsMu.Unlock()
	cp := m.cpsOf(a.ID)
	if cp.thisTurn == nil {
		cp.thisTurn = &checkpointTurn{files: map[string]fileOrigin{}}
	}
	for _, item := range todo {
		if _, exists := cp.thisTurn.files[item.abs]; exists {
			continue
		}
		orig := fileOrigin{Abs: item.abs, Rel: item.rel}
		data, err := os.ReadFile(item.abs)
		if err == nil {
			orig.Existed = true
			orig.Data = append([]byte(nil), data...)
		}
		cp.thisTurn.files[item.abs] = orig
		if _, ok := cp.session[item.abs]; !ok {
			cp.session[item.abs] = orig
		}
	}
}

func (m *Manager) noteWriteCheckpoint(a *Agent, toolName string, paths []string) {
	if toolName == "bash" {
		m.noteShellInTurn(a.ID)
	}
	if len(paths) > 0 {
		m.checkpointBeforeWrite(a, paths)
	}
}

// SessionFileChange 是本会话文件工具改过的一个文件（相对第一次改之前）。
type SessionFileChange struct {
	Path string
	Diff string
}

// SessionFileChanges 列出本会话文件工具改过、且现在仍与检查点不同的文件。
// 不依赖 git，没有仓库也能看。
func (m *Manager) SessionFileChanges(id string) ([]SessionFileChange, error) {
	if m == nil {
		return nil, fmt.Errorf("没有会话内核")
	}
	if _, ok := m.Get(id); !ok {
		return nil, fmt.Errorf("会话不存在")
	}
	m.cpsMu.Lock()
	cp := m.cps[id]
	var files []fileOrigin
	if cp != nil {
		for _, o := range cp.session {
			files = append(files, o)
		}
	}
	m.cpsMu.Unlock()
	if len(files) == 0 {
		return nil, nil
	}
	// 稳定顺序
	for i := 0; i < len(files); i++ {
		for j := i + 1; j < len(files); j++ {
			if files[j].Rel < files[i].Rel {
				files[i], files[j] = files[j], files[i]
			}
		}
	}
	var out []SessionFileChange
	for _, o := range files {
		var now []byte
		exist := false
		if data, err := os.ReadFile(o.Abs); err == nil {
			now = data
			exist = true
		}
		before := ""
		if o.Existed {
			before = string(o.Data)
		}
		after := ""
		if exist {
			after = string(now)
		}
		if before == after {
			continue
		}
		name := o.Rel
		if name == "" {
			name = o.Abs
		}
		body := diff.Unified(name, before, after, 3)
		if strings.TrimSpace(body) == "" {
			continue
		}
		out = append(out, SessionFileChange{Path: name, Diff: body})
	}
	return out, nil
}

// SessionFileDiff 是本会话文件工具改过的内容对比（相对第一次改之前的原文）。
// 不依赖 git，没有仓库也能看。供 CLI /diff 与检查器共用同一份检查点数据。
func (m *Manager) SessionFileDiff(id string) (string, error) {
	files, err := m.SessionFileChanges(id)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for i, f := range files {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(f.Diff)
		if !strings.HasSuffix(f.Diff, "\n") {
			b.WriteByte('\n')
		}
	}
	return b.String(), nil
}

// UndoLastTurnFiles 把上一轮文件工具改过的文件恢复成该轮第一次写之前的字节。
// 命令改过的文件不在检查点里，shellWarn 为真时调用方必须告诉用户用 Git 找回。
func (m *Manager) UndoLastTurnFiles(id string) (n int, shellWarn bool, err error) {
	if m == nil {
		return 0, false, fmt.Errorf("没有会话内核")
	}
	if _, ok := m.Get(id); !ok {
		return 0, false, fmt.Errorf("会话不存在")
	}
	m.cpsMu.Lock()
	cp := m.cps[id]
	var turn *checkpointTurn
	if cp != nil {
		turn = cp.lastTurn
		if turn != nil {
			shellWarn = turn.shell
		}
	}
	m.cpsMu.Unlock()
	if turn == nil || len(turn.files) == 0 {
		return 0, shellWarn, nil
	}
	for _, o := range turn.files {
		if !o.Existed {
			if err := os.Remove(o.Abs); err != nil && !os.IsNotExist(err) {
				return n, shellWarn, err
			}
			n++
			continue
		}
		if err := os.MkdirAll(filepath.Dir(o.Abs), 0o755); err != nil {
			return n, shellWarn, err
		}
		if err := os.WriteFile(o.Abs, o.Data, 0o644); err != nil {
			return n, shellWarn, err
		}
		n++
	}
	return n, shellWarn, nil
}
