package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"multi-agent-desktop/internal/inspect"
)

// InspectSource 是检查页中间那栏要画的一段源码。
type InspectSource struct {
	Path  string   `json:"path"`
	Start int      `json:"start"`
	Lines []string `json:"lines"`
}

// ProjectInspect 检查一个项目目录。path 为空时检查当前目录。
// 传一个 .html 时仍读取 GoLand 导出。
func (s *API) ProjectInspect(path string) (inspect.Report, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		wd, err := os.Getwd()
		if err != nil {
			return inspect.Report{}, err
		}
		return inspect.Scan(wd)
	}
	st, err := os.Stat(path)
	if err != nil {
		return inspect.Report{}, fmt.Errorf("没有找到 %s", path)
	}
	if st.IsDir() {
		return inspect.Scan(path)
	}
	f, err := openInspectHTML(path)
	if err != nil {
		return inspect.Report{}, err
	}
	defer f.Close()
	return inspect.ParseJetBrains(f)
}

// ProjectInspectSource 读取报告里某一个文件、围绕某一行的源码。
// 只能读检查导出所在目录里面的文件。
func (s *API) ProjectInspectSource(root, file string, line int) (InspectSource, error) {
	root = filepath.Clean(strings.TrimSpace(root))
	file = strings.TrimSpace(file)
	if root == "" || root == "." || file == "" {
		return InspectSource{}, fmt.Errorf("没有文件")
	}
	abs := file
	if !filepath.IsAbs(file) {
		abs = filepath.Join(root, file)
	}
	abs = filepath.Clean(abs)
	rel, err := filepath.Rel(root, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return InspectSource{}, fmt.Errorf("文件不在这个项目里")
	}
	b, err := os.ReadFile(abs)
	if err != nil {
		return InspectSource{}, err
	}
	if len(b) > 1<<20 {
		b = b[:1<<20]
	}
	start, lines := inspect.SourceWindow(string(b), line, 40)
	return InspectSource{Path: rel, Start: start, Lines: lines}, nil
}

func openInspectHTML(path string) (*os.File, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		wd, err := os.Getwd()
		if err != nil {
			return nil, err
		}
		for _, c := range []string{
			filepath.Join(wd, ".inspect", "goland.html"),
			filepath.Join(wd, "index.html"),
		} {
			if jetbrainsHTML(c) {
				path = c
				break
			}
		}
		if path == "" {
			return nil, fmt.Errorf("没有找到检查导出。把 GoLand 导出的 HTML 放到 .inspect/goland.html")
		}
	}
	path = filepath.Clean(path)
	if !strings.HasSuffix(strings.ToLower(path), ".html") {
		return nil, fmt.Errorf("只读取 .html 检查导出")
	}
	st, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("没有找到检查导出 %s", path)
	}
	if st.Size() > 80<<20 {
		return nil, fmt.Errorf("检查导出超过 80MB")
	}
	return os.Open(path)
}

func jetbrainsHTML(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	buf := make([]byte, 4096)
	n, _ := f.Read(buf)
	s := string(buf[:n])
	return strings.Contains(s, "inspection-tree") || strings.Contains(s, "JetBrains")
}
