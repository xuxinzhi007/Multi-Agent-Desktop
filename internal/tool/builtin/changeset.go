package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"multi-agent-desktop/internal/tool"
)

// Changeset 列出工作区改了什么，供模型收尾前自查。
//
// 数据与 CLI /diff、检查器「改动」同源：优先用 Snapshot（会话工作区的 git
// 未提交改动 + 本会话文件工具检查点）；未接线时回落到 CollectWorkDirChanges。
// 展示保持摘要（文件、+/-、未跟踪），不把完整 diff 塞进工具结果。
//
// 只读、零审批：不产生副作用。
type Changeset struct {
	WorkDir   string
	ExtraDirs []string
	// Snapshot 若非空，返回与 /diff、检查器相同的会话工作区快照。
	Snapshot func() (WorkDirChanges, []FileChange, error)
}

func (*Changeset) Name() string          { return "changeset" }
func (*Changeset) Writes() bool          { return false }
func (*Changeset) ConcurrencySafe() bool { return true }

func (*Changeset) Description() string {
	return "Summarize uncommitted changes in the working directory (files, +/- lines, untracked), " +
		"so you can self-review before claiming a task is done. This uses the same change snapshot " +
		"as /diff and the inspector."
}

func (*Changeset) Schema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"maxFiles": {"type": "integer", "minimum": 1, "maximum": 200, "description": "How many files to list, default 40."}
		},
		"additionalProperties": false
	}`)
}

func (c *Changeset) Execute(_ context.Context, raw json.RawMessage) tool.Result {
	var in struct {
		MaxFiles int `json:"maxFiles"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		res := tool.Fail("cannot parse arguments: %v", err)
		res.Meta.BadArgs = true
		return res
	}
	limit := in.MaxFiles
	if limit <= 0 {
		limit = 40
	}

	var git WorkDirChanges
	var session []FileChange
	if c != nil && c.Snapshot != nil {
		var err error
		git, session, err = c.Snapshot()
		if err != nil {
			return tool.Fail("%v", err)
		}
	} else if c != nil {
		git = CollectWorkDirChanges(c.WorkDir)
	}
	return formatChangeset(git, session, limit)
}

func formatChangeset(git WorkDirChanges, session []FileChange, limit int) tool.Result {
	files := append([]FileChange(nil), git.Files...)
	seen := make(map[string]bool, len(files))
	for _, f := range files {
		seen[strings.ReplaceAll(f.Path, "\\", "/")] = true
	}
	for _, f := range session {
		p := strings.ReplaceAll(f.Path, "\\", "/")
		if seen[p] {
			continue
		}
		files = append(files, f)
	}
	if len(files) == 0 {
		if git.IsGit {
			return tool.OK("changeset: 工作区没有未提交改动（工作区与 HEAD 一致）")
		}
		return tool.OK("changeset: 当前目录不是 git 仓库，也没有本会话文件工具改动")
	}

	sort.Slice(files, func(i, j int) bool {
		return files[i].Add+files[i].Del > files[j].Add+files[j].Del
	})

	totalAdd, totalDel, untracked := 0, 0, 0
	paths := make([]string, 0, len(files))
	for _, f := range files {
		paths = append(paths, f.Path)
		totalAdd += f.Add
		totalDel += f.Del
		if f.Untracked {
			untracked++
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "changeset: %d 个文件，+%d/-%d，其中未跟踪 %d 个", len(files), totalAdd, totalDel, untracked)
	if !git.IsGit && len(git.Files) == 0 {
		b.WriteString("（当前目录不是 git 仓库，以下来自本会话文件工具检查点）")
	}
	shown := 0
	for _, f := range files {
		if shown >= limit {
			fmt.Fprintf(&b, "\n… 还有 %d 个文件未列出", len(files)-shown)
			break
		}
		switch {
		case f.Untracked:
			fmt.Fprintf(&b, "\n?? %s（新文件，未纳入版本控制）", f.Path)
		case f.Binary:
			fmt.Fprintf(&b, "\n%s（二进制）", f.Path)
		case f.Source == "session":
			if f.Add > 0 || f.Del > 0 {
				fmt.Fprintf(&b, "\n%s  +%d/-%d（本会话检查点）", f.Path, f.Add, f.Del)
			} else {
				fmt.Fprintf(&b, "\n%s（本会话检查点）", f.Path)
			}
		default:
			fmt.Fprintf(&b, "\n%s  +%d/-%d", f.Path, f.Add, f.Del)
		}
		shown++
	}

	if tests := changedTestFiles(paths); len(tests) > 0 {
		fmt.Fprintf(&b, "\n\n注意：改动包含测试文件（%s）。如果你为了让测试变绿而放宽了断言，在收尾说明里讲清楚。",
			strings.Join(tests, ", "))
	}
	b.WriteString("\n\n这只是「改了什么」，不是「改对了」。完成前仍需 verify。")

	res := tool.OK(b.String())
	res.Meta.Path = strings.Join(paths[:min(len(paths), 6)], ", ")
	return res
}
