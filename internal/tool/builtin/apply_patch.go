package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"multi-agent-desktop/internal/diff"
	"multi-agent-desktop/internal/tool"
)

// ApplyPatch 一次调用里对多个文件做新增 / 更新 / 删除。
//
// 安全模型（对应真实事故）：
//   - 先把所有条目读出来、算完新内容并逐条校验，任何一条锚点找不到或有歧义，
//     整批拒绝、一个字节都不写；不存在「先改成功的那几个」。
//   - Preview 和 Execute 共用同一份 plan，审批时看到的 diff 就是真要落盘的内容。
//   - 更新必须带上下文锚点 oldText，且在文件里唯一出现；不唯一时报出出现次数，
//     让模型补更多上下文，而不是静默替换第一处。
type ApplyPatch struct {
	WorkDir   string
	ExtraDirs []string
	Scope     string
}

const (
	patchOpAdd    = "add"
	patchOpUpdate = "update"
	patchOpDelete = "delete"
)

func (*ApplyPatch) Name() string { return "apply_patch" }

func (*ApplyPatch) Writes() bool { return true }

func (*ApplyPatch) WritePaths(in json.RawMessage) []string {
	var args struct {
		Patches []struct {
			Path string `json:"path"`
		} `json:"patches"`
	}
	if json.Unmarshal(in, &args) != nil || len(args.Patches) == 0 {
		return nil
	}
	out := make([]string, 0, len(args.Patches))
	for _, p := range args.Patches {
		if strings.TrimSpace(p.Path) == "" {
			return nil
		}
		out = append(out, p.Path)
	}
	return out
}

func (*ApplyPatch) Description() string {
	return "Apply a batch of file changes in one call: add new files, update existing files via a unique " +
		"context anchor (oldText -> newText), or delete files. The whole batch is validated before anything " +
		"is written; a missing or ambiguous anchor rejects the batch without modifying files. " +
		"Several separate edits to the SAME file go in ONE entry via edits[] (applied in order, each anchor " +
		"unique at its step) — do not split them across calls and do not wrap distant regions in one giant anchor. " +
		"Entries for DIFFERENT files may be issued as parallel tool calls. " +
		"An anchor that differs from the file only in line endings, trailing whitespace or one uniform " +
		"indentation shift still applies when that match is unique; the result names the files where this happened."
}

func (*ApplyPatch) Schema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"patches": {
				"type": "array",
				"items": {
					"type": "object",
					"properties": {
						"path": {"type": "string"},
						"op": {"type": "string", "enum": ["add", "update", "delete"]},
						"content": {"type": "string", "description": "Full file content for op=add."},
						"oldText": {"type": "string", "description": "Unique context anchor for op=update (single edit)."},
						"newText": {"type": "string", "description": "Replacement for op=update (single edit)."},
						"edits": {"type": "array", "description": "Multiple separate edits to this file, applied in order. Use instead of oldText/newText when the file needs several non-contiguous changes.", "items": {"type": "object", "properties": {"oldText": {"type": "string"}, "newText": {"type": "string"}}, "required": ["oldText", "newText"], "additionalProperties": false}},
						"ifVersion": {"type": "string", "description": "read_file 返回的该文件 file version；给出时会被校验，防止覆盖别人在你读过之后的改动"}
					},
					"required": ["path", "op"],
					"additionalProperties": false
				}
			}
		},
		"required": ["patches"],
		"additionalProperties": false
	}`)
}

type patchEntry struct {
	Path      string      `json:"path"`
	Op        string      `json:"op"`
	Content   string      `json:"content"`
	OldText   string      `json:"oldText"`
	NewText   string      `json:"newText"`
	Edits     []patchEdit `json:"edits"`
	IfVersion string      `json:"ifVersion"`
}

// patchEdit 是同一文件里的一处独立改动。多处不连续改动合进一个条目，
// 按顺序应用：后一条锚点在前一条改完的内容里找。整批仍然先验后写。
type patchEdit struct {
	OldText string `json:"oldText"`
	NewText string `json:"newText"`
}

// editList 统一单锚点（oldText/newText）与多锚点（edits）两种写法。
func (e patchEntry) editList() []patchEdit {
	if len(e.Edits) > 0 {
		return e.Edits
	}
	return []patchEdit{{OldText: e.OldText, NewText: e.NewText}}
}

// patchItem 是一条已经校验通过、算好前后全文的计划条目。
type patchItem struct {
	Entry  patchEntry
	Abs    string
	Rel    string
	Before string
	After  string
	Diff   string
	// Hit 只在 op=update 时有意义：锚点是逐字节命中还是放宽命中。
	Hit anchorHit
}

// applyPatchInput 是入参外壳。
type applyPatchInput struct {
	Patches []patchEntry `json:"patches"`
}

// plan 做全部只读校验，算出每个文件改前 / 改后的全文与 diff。
// Preview 与 Execute 共用，保证「审批看到的」就是「真正落盘的」。
func (a *ApplyPatch) plan(raw json.RawMessage) ([]patchItem, error) {
	var in applyPatchInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, fmt.Errorf("cannot parse arguments: %v", err)
	}
	if len(in.Patches) == 0 {
		return nil, fmt.Errorf("patches must not be empty")
	}

	items := make([]patchItem, 0, len(in.Patches))
	seen := map[string]bool{}

	for i, e := range in.Patches {
		e.Path = strings.TrimSpace(e.Path)
		if e.Path == "" {
			return nil, fmt.Errorf("patches[%d]: path must not be empty", i)
		}
		switch e.Op {
		case patchOpAdd, patchOpUpdate, patchOpDelete:
		default:
			return nil, fmt.Errorf("%s: op must be add, update or delete, got %q", e.Path, e.Op)
		}

		abs, err := rootsPath(a.WorkDir, a.ExtraDirs, e.Path)
		if err != nil {
			return nil, err
		}
		rel := displayPath(e.Path)
		if seen[rel] {
			return nil, fmt.Errorf("%s: appears more than once in one patch; combine the changes into a single entry", rel)
		}
		seen[rel] = true

		item := patchItem{Entry: e, Abs: abs, Rel: rel}

		switch e.Op {
		case patchOpAdd:
			if _, err := os.Stat(abs); err == nil {
				return nil, fmt.Errorf("%s: file already exists; use update to change it", rel)
			} else if !os.IsNotExist(err) {
				return nil, fmt.Errorf("%s: cannot stat: %v", rel, err)
			}
			item.Before = ""
			item.After = e.Content

		case patchOpUpdate:
			if len(e.Edits) > 0 && (e.OldText != "" || e.NewText != "") {
				return nil, fmt.Errorf("%s: use either edits or oldText/newText, not both", rel)
			}
			edits := e.editList()
			for j, ed := range edits {
				if strings.TrimSpace(ed.OldText) == "" {
					if len(edits) == 1 {
						return nil, fmt.Errorf("%s: update requires a non-empty oldText anchor", rel)
					}
					return nil, fmt.Errorf("%s: edits[%d] requires a non-empty oldText anchor", rel, j)
				}
				if ed.OldText == ed.NewText {
					return nil, fmt.Errorf("%s: oldText and newText are identical; nothing to do (edits[%d])", rel, j)
				}
			}
			if _, err := writeGuardScoped(a.Scope, abs, e.IfVersion); err != nil {
				return nil, relGuardError(rel, abs, err)
			}
			src, err := os.ReadFile(abs)
			if err != nil {
				if os.IsNotExist(err) {
					return nil, fmt.Errorf("%s: file not found; use add to create it", rel)
				}
				return nil, fmt.Errorf("%s: cannot read: %v", rel, err)
			}
			before := string(src)
			cur := before
			var worst anchorHit
			for j, ed := range edits {
				label := "anchor (oldText)"
				if len(edits) > 1 {
					label = fmt.Sprintf("edits[%d].oldText", j)
				}
				hit, miss := locateAnchor(cur, ed.OldText, ed.NewText)
				switch {
				case miss == nil:
				case miss.Count == 0:
					return nil, fmt.Errorf(
						"%s: %s not found. Read the file again and copy the exact text, "+
							"including whitespace and indentation.%s", rel, label, nearbyExcerpt(cur, ed.OldText, 5))
				case miss.Tier == tierExact:
					return nil, fmt.Errorf(
						"%s: %s appears %d times; it must be unique. Include more surrounding context to disambiguate.",
						rel, label, miss.Count)
				default:
					return nil, fmt.Errorf("%s: %s", rel, miss.ambiguity(label))
				}
				cur = hit.apply(cur)
				if hit.Tier > worst.Tier {
					worst = hit
				}
			}
			item.Before = before
			item.After = cur
			item.Hit = worst

		case patchOpDelete:
			// 先确认文件在，再校验版本：否则"文件不存在"会被报成一个 stat 错误，
			// 模型会以为是自己参数写错了。
			if _, statErr := os.Stat(abs); statErr != nil {
				if os.IsNotExist(statErr) {
					return nil, fmt.Errorf("%s: file not found; nothing to delete", rel)
				}
				return nil, fmt.Errorf("%s: cannot stat: %v", rel, statErr)
			}
			if _, err := writeGuardScoped(a.Scope, abs, e.IfVersion); err != nil {
				return nil, relGuardError(rel, abs, err)
			}
			src, err := os.ReadFile(abs)
			if err != nil {
				if os.IsNotExist(err) {
					return nil, fmt.Errorf("%s: file not found; nothing to delete", rel)
				}
				return nil, fmt.Errorf("%s: cannot read: %v", rel, err)
			}
			item.Before = string(src)
			item.After = ""
		}

		item.Diff = diff.Unified(item.Rel, item.Before, item.After, 3)
		items = append(items, item)
	}
	return items, nil
}

// mergedDiff 把多条目 diff 拼成一段给审批卡 / 检查器看。
func mergedDiff(items []patchItem) string {
	var b strings.Builder
	for _, it := range items {
		if it.Diff == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString(it.Diff)
	}
	return b.String()
}

// Preview 先交底：改哪些文件、各是什么操作、合并 diff。
func (a *ApplyPatch) Preview(ctx context.Context, raw json.RawMessage) (tool.Preview, error) {
	items, err := a.plan(raw)
	if err != nil {
		return tool.Preview{}, err
	}
	var b strings.Builder
	for _, it := range items {
		fmt.Fprintf(&b, "- %s %s\n", opLabel(it.Entry.Op), it.Rel)
		if note := it.Hit.previewNote(); note != "" {
			fmt.Fprintf(&b, "  %s\n", note)
		}
	}
	return tool.Preview{
		Title:  fmt.Sprintf("应用补丁（%d 个文件）", len(items)),
		Detail: strings.TrimRight(b.String(), "\n"),
		Diff:   mergedDiff(items),
	}, nil
}

func opLabel(op string) string {
	switch op {
	case patchOpAdd:
		return "新增"
	case patchOpUpdate:
		return "更新"
	case patchOpDelete:
		return "删除"
	}
	return op
}

func (a *ApplyPatch) Execute(ctx context.Context, raw json.RawMessage) tool.Result {
	// 重新跑一遍 plan：Preview 之后到落盘之间磁盘可能变过，锚点要按当前内容再验一次。
	items, err := a.plan(raw)
	if err != nil {
		return tool.Fail("%v", err)
	}

	// 全部校验通过后才进入落盘阶段。任何一条写入失败，记录错误并中止后续条目。
	for _, it := range items {
		switch it.Entry.Op {
		case patchOpAdd:
			if err := os.MkdirAll(filepath.Dir(it.Abs), 0o755); err != nil {
				return tool.Fail("cannot create parent directory for %s: %v", it.Rel, err)
			}
			if err := os.WriteFile(it.Abs, []byte(it.After), 0o644); err != nil {
				return tool.Fail("cannot write %s: %v", it.Rel, err)
			}
			rememberWriteScoped(a.Scope, it.Abs)
		case patchOpUpdate:
			if err := os.WriteFile(it.Abs, []byte(it.After), 0o644); err != nil {
				return tool.Fail("cannot write %s: %v", it.Rel, err)
			}
			rememberWriteScoped(a.Scope, it.Abs)
		case patchOpDelete:
			if err := os.Remove(it.Abs); err != nil {
				return tool.Fail("cannot delete %s: %v", it.Rel, err)
			}
			forgetRead(a.Scope, it.Abs)
		}
	}

	rels := make([]string, 0, len(items))
	var summary strings.Builder
	for _, it := range items {
		rels = append(rels, it.Rel)
		fmt.Fprintf(&summary, "%s %s (%d → %d bytes)\n",
			opLabel(it.Entry.Op), it.Rel, len(it.Before), len(it.After))
		if note := it.Hit.note(); note != "" {
			fmt.Fprintf(&summary, "  %s\n", note)
		}
		if it.Entry.Op != patchOpDelete {
			if note := goDiagnoseNote(ctx, it.Rel, it.After, it.Abs); note != "" {
				summary.WriteString(note + "\n")
			}
		}
	}

	res := tool.OK(strings.TrimRight(summary.String(), "\n"))
	res.Meta.Path = strings.Join(rels, ", ")
	res.Meta.Diff = mergedDiff(items)
	return res
}

// relGuardError 把版本冲突错误里的绝对路径换回模型看到的相对路径。
// 错误信息是给模型读的：它不认识绝对路径，也看不到工作树与主仓的区别。
func relGuardError(rel, abs string, err error) error {
	return fmt.Errorf("%s", strings.ReplaceAll(err.Error(), abs, rel))
}
