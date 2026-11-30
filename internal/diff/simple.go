// Package diff 生成给人和审计看的统一 diff。
//
// 先锚公共前后缀，再对中间段做行级 LCS（带相似度剪枝），把「一段替换」
// 拆成真正变化的若干 hunk，而不是把中间整块标成删光再加回。
//
// 为什么不用完整 Myers：写文件审批关心的是「这一段被换成了什么」，
// 行级 LCS 已经足够；真正要避免的是旧实现那样把 200 行中间的 3 行改动
// 渲染成 200 删 + 200 加。
package diff

import (
	"fmt"
	"strings"
)

// maxLines 是 diff 正文上限。超过就截断中间，只留头尾。
// 审批卡不该因为一个 1 万行的生成文件变成一次内存攻击。
const maxLines = 220

// lcsCellBudget 是行级 LCS 的 DP 规模上限（行数乘积）。
// 超过就走前后缀 + 整块替换，避免大文件把内存吃掉。
const lcsCellBudget = 4_000_000

// Unified 生成 path 的统一 diff。没有变化返回空字符串。
func Unified(path, before, after string, context int) string {
	if before == after {
		return ""
	}
	if context < 0 {
		context = 3
	}
	old := splitLines(before)
	new := splitLines(after)

	ops := diffOps(old, new)

	var b strings.Builder
	fmt.Fprintf(&b, "--- a/%s\n+++ b/%s\n", path, path)

	for _, h := range buildHunks(ops, context) {
		b.WriteString(h.header)
		for _, ln := range h.lines {
			b.WriteString(ln)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

// opKind 是逐行的编辑动作。
type opKind uint8

const (
	opEqual opKind = iota
	opDelete
	opInsert
)

type op struct {
	kind opKind
	text string
}

// diffOps 把 old/new 对齐成逐行动作序列。
func diffOps(old, new []string) []op {
	pre := 0
	for pre < len(old) && pre < len(new) && old[pre] == new[pre] {
		pre++
	}
	suf := 0
	for suf < len(old)-pre && suf < len(new)-pre &&
		old[len(old)-1-suf] == new[len(new)-1-suf] {
		suf++
	}

	ops := make([]op, 0, len(old)+len(new))
	for i := 0; i < pre; i++ {
		ops = append(ops, op{opEqual, old[i]})
	}

	midOld := old[pre : len(old)-suf]
	midNew := new[pre : len(new)-suf]
	ops = append(ops, alignMid(midOld, midNew)...)

	for i := len(old) - suf; i < len(old); i++ {
		ops = append(ops, op{opEqual, old[i]})
	}
	return ops
}

// alignMid 对中间段做行级 LCS；规模过大时退化成「全删再全加」。
func alignMid(old, new []string) []op {
	if len(old) == 0 {
		ops := make([]op, 0, len(new))
		for _, s := range new {
			ops = append(ops, op{opInsert, s})
		}
		return ops
	}
	if len(new) == 0 {
		ops := make([]op, 0, len(old))
		for _, s := range old {
			ops = append(ops, op{opDelete, s})
		}
		return ops
	}
	if len(old)*len(new) > lcsCellBudget {
		ops := make([]op, 0, len(old)+len(new))
		for _, s := range old {
			ops = append(ops, op{opDelete, s})
		}
		for _, s := range new {
			ops = append(ops, op{opInsert, s})
		}
		return ops
	}

	n, m := len(old), len(new)
	// dp[i][j] = old[i:] 与 new[j:] 的 LCS 长度。
	dp := make([][]int32, n+1)
	flat := make([]int32, (n+1)*(m+1))
	for i := range dp {
		dp[i] = flat[i*(m+1) : (i+1)*(m+1)]
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if old[i] == new[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}

	ops := make([]op, 0, n+m)
	i, j := 0, 0
	for i < n && j < m {
		switch {
		case old[i] == new[j]:
			ops = append(ops, op{opEqual, old[i]})
			i++
			j++
		case dp[i+1][j] >= dp[i][j+1]:
			ops = append(ops, op{opDelete, old[i]})
			i++
		default:
			ops = append(ops, op{opInsert, new[j]})
			j++
		}
	}
	for ; i < n; i++ {
		ops = append(ops, op{opDelete, old[i]})
	}
	for ; j < m; j++ {
		ops = append(ops, op{opInsert, new[j]})
	}
	return ops
}

type hunk struct {
	header string
	lines  []string
}

// buildHunks 把逐行动作按 context 行合并成若干 hunk。
func buildHunks(ops []op, context int) []hunk {
	var changed []int
	for i, o := range ops {
		if o.kind != opEqual {
			changed = append(changed, i)
		}
	}
	if len(changed) == 0 {
		return nil
	}

	// 把相距不超过 2*context 的改动合并进同一个 hunk。
	type span struct{ from, to int }
	var spans []span
	cur := span{changed[0], changed[0]}
	for _, idx := range changed[1:] {
		if idx-cur.to <= 2*context {
			cur.to = idx
			continue
		}
		spans = append(spans, cur)
		cur = span{idx, idx}
	}
	spans = append(spans, cur)

	// 预先算好每个位置对应的旧/新行号（1 起）。
	oldAt := make([]int, len(ops)+1)
	newAt := make([]int, len(ops)+1)
	oi, ni := 1, 1
	for i, o := range ops {
		oldAt[i], newAt[i] = oi, ni
		switch o.kind {
		case opEqual:
			oi++
			ni++
		case opDelete:
			oi++
		case opInsert:
			ni++
		}
	}
	oldAt[len(ops)], newAt[len(ops)] = oi, ni

	var hunks []hunk
	for _, sp := range spans {
		from := max(0, sp.from-context)
		to := min(len(ops), sp.to+context+1)

		var lines []string
		var oldCount, newCount int
		for _, o := range ops[from:to] {
			switch o.kind {
			case opEqual:
				lines = append(lines, " "+o.text)
				oldCount++
				newCount++
			case opDelete:
				lines = append(lines, "-"+o.text)
				oldCount++
			case opInsert:
				lines = append(lines, "+"+o.text)
				newCount++
			}
		}

		oldStart := oldAt[from]
		newStart := newAt[from]
		if oldCount == 0 {
			oldStart--
		}
		if newCount == 0 {
			newStart--
		}
		header := fmt.Sprintf("@@ -%d,%d +%d,%d @@\n", oldStart, oldCount, newStart, newCount)
		hunks = append(hunks, hunk{header: header, lines: lines})
	}

	return truncateHunks(hunks)
}

// truncateHunks 在总行数超限时只留头尾，中间用一行说明。
func truncateHunks(hunks []hunk) []hunk {
	total := 0
	for _, h := range hunks {
		total += len(h.lines) + 1
	}
	if total <= maxLines {
		return hunks
	}

	var flat []string
	for _, h := range hunks {
		flat = append(flat, strings.TrimRight(h.header, "\n"))
		flat = append(flat, h.lines...)
	}
	headN := maxLines / 3
	tailN := maxLines - headN
	head := append([]string(nil), flat[:headN]...)
	tail := append([]string(nil), flat[len(flat)-tailN:]...)
	out := append(head, fmt.Sprintf("…（中间 %d 行略）", len(flat)-maxLines))
	out = append(out, tail...)
	return []hunk{{header: "", lines: out}}
}

// splitLines 按行切，去掉末尾换行造成的空元素。
func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	lines := strings.Split(s, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}
