package approval

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
)

// ProjectStore 把「本项目总是允许」记到磁盘。按工作区主根隔离，不跨仓库共享。
//
// 条目用命令族签名（多段命令按段记），不是首 token。git push 等永不写入。
// 文件权限 0600，避免把放行清单暴露给同机其他用户。
type ProjectStore struct {
	path string
	mu   sync.Mutex
}

type projectFile struct {
	Version  int                            `json:"version"`
	Projects map[string][]projectAllowEntry `json:"projects"`
}

type projectAllowEntry struct {
	Tool string `json:"tool"`
	Root string `json:"root,omitempty"`
	Sig  string `json:"sig,omitempty"`
}

const projectStoreVersion = 1

// NewProjectStore 打开（或稍后创建）一份项目放行清单。path 为空时所有操作都是空操作。
func NewProjectStore(path string) *ProjectStore {
	return &ProjectStore{path: path}
}

func (s *ProjectStore) Has(workdir, toolName, sig string) bool {
	if s == nil || s.path == "" || workdir == "" || toolName == "" {
		return false
	}
	key := projectKey(workdir)
	s.mu.Lock()
	defer s.mu.Unlock()
	doc, err := s.loadLocked()
	if err != nil {
		return false
	}
	for _, e := range doc.Projects[key] {
		if e.Tool == toolName && e.Sig == sig && (e.Root == "" || e.Root == key) {
			return true
		}
	}
	return false
}

func (s *ProjectStore) HasAll(workdir, toolName string, sigs []string) bool {
	if len(sigs) == 0 {
		return false
	}
	for _, sig := range sigs {
		if !s.Has(workdir, toolName, sig) {
			return false
		}
	}
	return true
}

// Allow 记下一条项目级放行。sig 为空表示该工具在这个根下整项放行（文件编辑类）。
// git push 等永不写入；工作区路径必须能规范化成绝对路径。
func (s *ProjectStore) Allow(workdir, toolName, sig string) error {
	if s == nil || s.path == "" || workdir == "" || toolName == "" {
		return nil
	}
	if neverRemember(sig) {
		return nil
	}
	key := projectKey(workdir)
	if key == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	doc, err := s.loadLocked()
	if err != nil {
		doc = projectFile{Version: projectStoreVersion, Projects: map[string][]projectAllowEntry{}}
	}
	if doc.Projects == nil {
		doc.Projects = map[string][]projectAllowEntry{}
	}
	entry := projectAllowEntry{Tool: toolName, Root: key, Sig: sig}
	for _, cur := range doc.Projects[key] {
		if cur.Tool == entry.Tool && cur.Root == entry.Root && cur.Sig == entry.Sig {
			return nil
		}
	}
	doc.Projects[key] = append(doc.Projects[key], entry)
	doc.Version = projectStoreVersion
	return s.saveLocked(doc)
}

func (s *ProjectStore) loadLocked() (projectFile, error) {
	var doc projectFile
	b, err := os.ReadFile(s.path)
	if err != nil {
		return projectFile{Version: projectStoreVersion, Projects: map[string][]projectAllowEntry{}}, err
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return projectFile{}, err
	}
	if doc.Projects == nil {
		doc.Projects = map[string][]projectAllowEntry{}
	}
	// 读入时丢掉永不记忆的签名，防止旧文件或手改文件把 git push 放进来。
	for key, list := range doc.Projects {
		out := list[:0]
		for _, e := range list {
			if neverRemember(e.Sig) || e.Tool == "" {
				continue
			}
			out = append(out, e)
		}
		doc.Projects[key] = out
	}
	return doc, nil
}

func (s *ProjectStore) saveLocked(doc projectFile) error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func projectKey(workdir string) string {
	abs, err := filepath.Abs(workdir)
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	return filepath.Clean(abs)
}

// SetProjectStore 挂上项目级放行清单。测试可换成临时文件。
func (c *Center) SetProjectStore(s *ProjectStore) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.projects = s
	c.mu.Unlock()
}

func (c *Center) projectStore() *ProjectStore {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.projects
}
