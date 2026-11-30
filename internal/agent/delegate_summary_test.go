package agent

// delegate_summary_test.go 验证回传总预算与工具结果上限对齐（问题1）：
// 多子任务文字 + 内联 diff 撑爆总回传时，整份落盘、回传只给头段 + 路径，
// 绝不让注册表从中间截断丢掉某个子任务的正文。

import (
	"strings"
	"testing"
)

func TestSpawnSummarySpillsWhenOverBudget(t *testing.T) {
	m := newTestManager(t)
	m.SetObservDir(t.TempDir())
	results := []spawnResult{
		{agent: &Agent{ID: "c1", Name: "甲"}, text: strings.Repeat("结论甲的内容 ", 2000), transient: true},
		{agent: &Agent{ID: "c2", Name: "乙"}, text: strings.Repeat("结论乙的内容 ", 2000), transient: true},
		{agent: &Agent{ID: "c3", Name: "丙"}, text: strings.Repeat("结论丙的内容 ", 2000), transient: true},
	}
	sum := m.spawnSummary(results)
	// 回传本体必须落在预算内（加工具结果上限余量），不被注册表中间截断。
	if len([]rune(sum)) > spawnSummaryBudget+200 {
		t.Fatalf("超预算回传应截到预算内，got %d runes", len([]rune(sum)))
	}
	// 必须给落盘路径，父会话能取回全文（而不是无声丢正文）。
	if !strings.Contains(sum, "全文见") {
		t.Fatalf("超预算应整份落盘并给路径：\n%s", sum)
	}
}

func TestSpawnSummarySmallKeepsFullText(t *testing.T) {
	m := newTestManager(t)
	m.SetObservDir(t.TempDir())
	results := []spawnResult{
		{agent: &Agent{ID: "c1", Name: "甲"}, text: "短结论甲", transient: true},
		{agent: &Agent{ID: "c2", Name: "乙"}, text: "短结论乙", transient: true},
	}
	sum := m.spawnSummary(results)
	if strings.Contains(sum, "全文见") {
		t.Fatal("小回传不该落盘截断")
	}
	if !strings.Contains(sum, "短结论甲") || !strings.Contains(sum, "短结论乙") {
		t.Fatalf("小回传应保留全部子任务正文：\n%s", sum)
	}
}