package builtin

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"multi-agent-desktop/internal/diff"
)

const (
	changeDiffTimeout  = 8 * time.Second
	changeMaxDiffBytes = 32 * 1024
	changeMaxFileBytes = 256 * 1024
)

// FileChange 是某个检出里一个文件的真实改动。
type FileChange struct {
	Path      string
	Status    string
	Staged    bool
	Untracked bool
	Binary    bool
	Add       int
	Del       int
	Diff      string
	Truncated bool
	Source    string
}

// WorkDirChanges 是传入目录相对 HEAD 的未提交改动。
// 只看这个 workDir，不会去读旁边另一份检出。
type WorkDirChanges struct {
	WorkDir string
	Branch  string
	IsGit   bool
	Files   []FileChange
}

// CollectWorkDirChanges 列出 workDir 里的未提交改动（暂存、未暂存、未跟踪）。
// 不是 git 仓库、git 不可用或没有改动时，Files 为空，并如实设置 IsGit。
func CollectWorkDirChanges(workDir string) WorkDirChanges {
	out := WorkDirChanges{WorkDir: workDir}
	workDir = strings.TrimSpace(workDir)
	if workDir == "" {
		return out
	}
	if _, err := gitTimed(workDir, "rev-parse", "--is-inside-work-tree"); err != nil {
		return out
	}
	out.IsGit = true
	if br, err := gitTimed(workDir, "rev-parse", "--abbrev-ref", "HEAD"); err == nil {
		out.Branch = strings.TrimSpace(br)
	}

	changed := gitChangedFiles(workDir)
	if len(changed) == 0 {
		return out
	}
	prefix := gitWorkPrefix(workDir)
	status := gitStatusMap(workDir, prefix)
	stats := gitNumstatMap(workDir, prefix)
	diffs := gitDiffMap(workDir, prefix)

	files := make([]FileChange, 0, len(changed))
	for _, p := range changed {
		fc := FileChange{Path: p, Source: "git"}
		if st, ok := status[p]; ok {
			fc.Status = st.status
			fc.Staged = st.staged
			fc.Untracked = st.untracked
		}
		if ns, ok := stats[p]; ok {
			fc.Add, fc.Del, fc.Binary = ns.add, ns.del, ns.binary
		}
		switch {
		case fc.Untracked:
			body, bin, trunc := untrackedDiff(workDir, p)
			if bin {
				fc.Binary = true
			}
			fc.Diff = body
			fc.Truncated = trunc
			if !fc.Binary && fc.Add == 0 {
				fc.Add = countDiffAdds(body)
			}
		case fc.Binary:
			// 不编造文本 diff
		default:
			if d, ok := diffs[p]; ok {
				fc.Diff, fc.Truncated = clipDiff(d)
			}
		}
		if fc.Status == "" {
			fc.Status = "modified"
		}
		files = append(files, fc)
	}
	out.Files = files
	return out
}

func gitWorkPrefix(dir string) string {
	prefix, err := gitTimed(dir, "rev-parse", "--show-prefix")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(prefix)
}

func gitTimed(dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), changeDiffTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = io.Discard
	err := cmd.Run()
	return stdout.String(), err
}

type gitStatusBits struct {
	status    string
	staged    bool
	untracked bool
}

type gitNumBits struct {
	add, del int
	binary   bool
}

func gitStatusMap(dir, prefix string) map[string]gitStatusBits {
	out, err := gitTimed(dir, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return nil
	}
	m := map[string]gitStatusBits{}
	for _, line := range strings.Split(out, "\n") {
		if len(line) < 4 {
			continue
		}
		xy := line[:2]
		p := strings.TrimSpace(line[3:])
		if p == "" {
			continue
		}
		if i := strings.Index(p, " -> "); i >= 0 {
			p = strings.TrimSpace(p[i+4:])
		}
		p = strings.Trim(p, `"`)
		p = relGitPath(filepath.ToSlash(p), prefix)
		if p == "" {
			continue
		}
		m[p] = classifyPorcelain(xy)
	}
	return m
}

func classifyPorcelain(xy string) gitStatusBits {
	if xy == "??" {
		return gitStatusBits{status: "untracked", untracked: true}
	}
	if len(xy) < 2 {
		return gitStatusBits{status: "modified"}
	}
	if xy[0] == 'U' || xy[1] == 'U' || xy == "AA" || xy == "DD" {
		return gitStatusBits{status: "conflict", staged: xy[0] != ' ' && xy[0] != '?'}
	}
	letter := xy[1]
	if letter == ' ' {
		letter = xy[0]
	}
	staged := xy[0] != ' ' && xy[0] != '?'
	switch letter {
	case 'A':
		return gitStatusBits{status: "added", staged: staged}
	case 'D':
		return gitStatusBits{status: "deleted", staged: staged}
	case 'R':
		return gitStatusBits{status: "renamed", staged: staged}
	case 'C':
		return gitStatusBits{status: "copied", staged: staged}
	default:
		return gitStatusBits{status: "modified", staged: staged}
	}
}

func gitNumstatMap(dir, prefix string) map[string]gitNumBits {
	var raw string
	if gitHasHead(dir) {
		raw, _ = gitTimed(dir, "diff", "--numstat", "HEAD")
	} else {
		a, _ := gitTimed(dir, "diff", "--numstat")
		b, _ := gitTimed(dir, "diff", "--numstat", "--cached")
		raw = a + "\n" + b
	}
	m := map[string]gitNumBits{}
	for _, line := range strings.Split(raw, "\n") {
		fields := strings.SplitN(strings.TrimSpace(line), "\t", 3)
		if len(fields) != 3 {
			continue
		}
		p := relGitPath(filepath.ToSlash(fields[2]), prefix)
		if p == "" {
			continue
		}
		st := m[p]
		if fields[0] == "-" || fields[1] == "-" {
			st.binary = true
			m[p] = st
			continue
		}
		if n, err := strconv.Atoi(fields[0]); err == nil {
			st.add = n
		}
		if n, err := strconv.Atoi(fields[1]); err == nil {
			st.del = n
		}
		m[p] = st
	}
	return m
}

func gitHasHead(dir string) bool {
	_, err := gitTimed(dir, "rev-parse", "--verify", "--quiet", "HEAD")
	return err == nil
}

func gitDiffMap(dir, prefix string) map[string]string {
	var raw string
	if gitHasHead(dir) {
		raw, _ = gitTimed(dir, "diff", "--no-color", "HEAD")
	} else {
		unstaged, _ := gitTimed(dir, "diff", "--no-color")
		staged, _ := gitTimed(dir, "diff", "--no-color", "--cached")
		raw = unstaged
		if strings.TrimSpace(staged) != "" {
			raw = strings.TrimRight(raw, "\n") + "\n" + staged
		}
	}
	return splitUnifiedDiffs(raw, prefix)
}

func splitUnifiedDiffs(raw, prefix string) map[string]string {
	m := map[string]string{}
	if strings.TrimSpace(raw) == "" {
		return m
	}
	var cur strings.Builder
	curPath := ""
	flush := func() {
		if curPath != "" && cur.Len() > 0 {
			m[curPath] = cur.String()
		}
		cur.Reset()
		curPath = ""
	}
	for _, line := range strings.Split(raw, "\n") {
		if strings.HasPrefix(line, "diff --git ") {
			flush()
			curPath = pathFromDiffGit(line, prefix)
			cur.WriteString(line)
			cur.WriteByte('\n')
			continue
		}
		if curPath == "" {
			continue
		}
		cur.WriteString(line)
		cur.WriteByte('\n')
	}
	flush()
	return m
}

func pathFromDiffGit(line, prefix string) string {
	const mark = " b/"
	p := ""
	if i := strings.LastIndex(line, mark); i >= 0 {
		p = strings.Trim(line[i+len(mark):], `"`)
	} else {
		fields := strings.Fields(line)
		if len(fields) >= 4 {
			p = strings.TrimPrefix(strings.Trim(fields[3], `"`), "b/")
		}
	}
	return relGitPath(filepath.ToSlash(p), prefix)
}

func relGitPath(p, prefix string) string {
	p = filepath.ToSlash(strings.TrimSpace(p))
	if p == "" {
		return ""
	}
	if prefix != "" {
		if !strings.HasPrefix(p, prefix) {
			return ""
		}
		p = strings.TrimPrefix(p, prefix)
	}
	return p
}

func untrackedDiff(workDir, rel string) (body string, binary, truncated bool) {
	abs := filepath.Join(workDir, filepath.FromSlash(rel))
	info, err := os.Lstat(abs)
	if err != nil {
		return "", false, false
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "符号链接（未跟踪）", false, false
	}
	if !info.Mode().IsRegular() {
		return "", false, false
	}
	if info.Size() > changeMaxFileBytes {
		return fmt.Sprintf("未跟踪文件过大（%d 字节），未展开完整 diff。", info.Size()), false, true
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return "", false, false
	}
	if isBinaryContent(data) {
		return "", true, false
	}
	body, truncated = clipDiff(diff.Unified(rel, "", string(data), 3))
	return body, false, truncated
}

func isBinaryContent(data []byte) bool {
	if bytes.IndexByte(data, 0) >= 0 {
		return true
	}
	return !utf8.Valid(data)
}

func clipDiff(d string) (string, bool) {
	if len(d) <= changeMaxDiffBytes {
		return d, false
	}
	cut := d[:changeMaxDiffBytes]
	if i := strings.LastIndex(cut, "\n"); i > 0 {
		cut = cut[:i]
	}
	return cut + "\n…（diff 已截断）\n", true
}

func countDiffAdds(d string) int {
	return countDiffPrefixed(d, '+')
}

func countDiffDels(d string) int {
	return countDiffPrefixed(d, '-')
}

func countDiffPrefixed(d string, prefix byte) int {
	n := 0
	for _, line := range strings.Split(d, "\n") {
		if len(line) == 0 || line[0] != prefix {
			continue
		}
		if strings.HasPrefix(line, "+++") || strings.HasPrefix(line, "---") {
			continue
		}
		n++
	}
	return n
}
