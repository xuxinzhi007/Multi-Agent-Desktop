package feishu

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// 长回答不能被砍掉：卡片放得下的部分进卡片，其余拆成续篇。
// 飞书卡片有 4000 字硬上限，但消息条数没有——多消息比「展开全文」按钮可靠。
func TestSplitForCardKeepsEverything(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 300; i++ {
		b.WriteString("这是第几段内容，用来把回答撑长。\n\n")
	}
	text := b.String()

	head, rest := splitForCard(text)
	if len(rest) == 0 {
		t.Fatal("超长回答应当拆出续篇")
	}
	joined := head + strings.Join(rest, "")
	if stripSpace(joined) != stripSpace(text) {
		t.Fatalf("拆分会丢内容：原文 %d 字，拼回 %d 字",
			len([]rune(stripSpace(text))), len([]rune(stripSpace(joined))))
	}
}

// 短回答原样返回，不拆。
func TestSplitForCardShortUnchanged(t *testing.T) {
	text := "一句话就能说完的结论。"
	head, rest := splitForCard(text)
	if head != text || len(rest) != 0 {
		t.Fatalf("短回答不该被拆：head=%q rest=%v", head, rest)
	}
}

// 每段都不超过卡片上限。
func TestSplitForCardRespectsLimit(t *testing.T) {
	text := strings.Repeat("很长的一段内容，没有空行分隔。", 500)
	head, rest := splitForCard(text)
	if n := len([]rune(head)); n > cardMaxRunes {
		t.Fatalf("卡片段超限：%d > %d", n, cardMaxRunes)
	}
	for i, p := range rest {
		if n := len([]rune(p)); n > cardMaxRunes {
			t.Fatalf("续篇 %d 超限：%d > %d", i, n, cardMaxRunes)
		}
	}
}

// 优先在段落边界切，续篇读起来是完整段落。
func TestSplitForCardCutsAtParagraphBoundary(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 200; i++ {
		b.WriteString("段落内容。\n\n")
	}
	head, _ := splitForCard(b.String())
	trimmed := strings.TrimRight(head, "\n")
	if !strings.HasSuffix(trimmed, "。") {
		t.Fatalf("应当在句子或段落边界收尾，实际结尾 %q", tail(trimmed, 20))
	}
}

// 没有任何断点时也要硬切，不能丢内容、不能死循环。
func TestSplitForCardHardCutWhenNoBreak(t *testing.T) {
	text := strings.Repeat("无断点长文本", 1000)
	head, rest := splitForCard(text)
	if head == "" || len(rest) == 0 {
		t.Fatal("没有断点时也要拆出来")
	}
	joined := head + strings.Join(rest, "")
	if joined != text {
		t.Fatal("硬切不能丢内容")
	}
}

func stripSpace(s string) string {
	return strings.ReplaceAll(s, " ", "")
}

func tail(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[len(r)-n:])
}

// 切点不能落在代码块内部：飞书 markdown 遇到未闭合 ``` 会把后面全当代码，
// 表现就是标题显示成字面量 ##、列表只剩空圆点。
func TestSplitForCardNeverCutsInsideFence(t *testing.T) {
	text := strings.Repeat("说明文字。\n", 500) +
		"```\n" + strings.Repeat("code line\n", 400) + "```\n\n## 三、结论\n"
	head, rest := splitForCard(text)
	if n := strings.Count(head, "```") % 2; n != 0 {
		t.Fatalf("卡片段留下未闭合代码块，飞书会吞掉后面的正文：\n%s", tail(head, 120))
	}
	for i, p := range rest {
		if strings.Count(p, "```")%2 != 0 {
			t.Fatalf("续篇 %d 留下未闭合代码块", i)
		}
	}
}

// 整段被一个超长代码块包住时无法避开，必须自己补上闭合围栏。
func TestSplitForCardClosesFenceWhenTrapped(t *testing.T) {
	text := "```\n" + strings.Repeat("x\n", 5000) + "```\n"
	head, rest := splitForCard(text)
	all := append([]string{head}, rest...)
	for i, p := range all {
		if strings.Count(p, "```")%2 != 0 {
			t.Fatalf("第 %d 片围栏不配平，长度 %d", i, len([]rune(p)))
		}
	}
}

// 流式切块必须按 rune 切，不能产生非法 UTF-8。
func TestSayCutPointNeverBreaksRunes(t *testing.T) {
	cases := []string{
		"- 拿不到群成员列表。服务端会降级\n- 私聊里也不生效\n",
		"结论是中文句号结尾。下一句。\n",
		"```\ncode\n```\n后续段落。\n",
	}
	for _, in := range cases {
		rest := in
		for {
			cut := sayCutPoint(rest)
			if cut < 0 {
				break
			}
			piece := rest[:cut]
			if !utf8.ValidString(piece) {
				t.Fatalf("切出非法 UTF-8：%q", piece)
			}
			if strings.Count(piece, "```")%2 != 0 {
				t.Fatalf("块内围栏不配平：%q", piece)
			}
			rest = rest[cut:]
		}
		if !utf8.ValidString(rest) {
			t.Fatalf("遗留片段非法 UTF-8：%q", rest)
		}
	}
}

// 模型原文不能被压平成一行：列表会退化成一个圆点。
func TestAddBlockKeepsListStructure(t *testing.T) {
	run := &liveRun{}
	run.lines = append(run.lines, "- 第一条\n- 第二条\n- 第三条")
	got := run.renderCardText()
	if strings.Count(got, "\n") != 2 {
		t.Fatalf("多行列表被压平：%q", got)
	}
}

// 卡片正文里的字面 <at> 必须转义：飞书会当真实 at 标签解析，
// ou_id 不合法就解析失败，把后面的标题和列表一起渲染成空白。
// 截图里 "## 三、" 之后正文断在反引号、列表全空就是这个原因。
func TestCardEscapesLiteralAtTag(t *testing.T) {
	text := "正文里必须包含 `<at user_id=\"ou_xxx\">名字</at>`，而不是纯文本。\n\n- 第一条\n- 第二条\n"
	got := escapeCardAt(text)
	if strings.Contains(got, "<at") || strings.Contains(got, "</at>") {
		t.Fatalf("还留着可被解析的 at 标签：%s", got)
	}
	if !strings.Contains(got, "&lt;at user_id=\"ou_xxx\">") && !strings.Contains(got, "&lt;at user_id=\"ou_xxx\"&gt;") {
		t.Fatalf("标签没有转义成可见文字：%s", got)
	}
	if !strings.Contains(got, "- 第一条") || !strings.Contains(got, "- 第二条") {
		t.Fatalf("列表被破坏：%s", got)
	}
}

// 没有闭合的 <at ...> 也要收掉，否则会吞掉后面的内容。
func TestCardEscapesLoneAtTag(t *testing.T) {
	got := escapeCardAt("用 `<at user_id=\"ou_x\">` 触发提醒")
	if strings.Contains(got, "<at") {
		t.Fatalf("残缺标签没转义：%s", got)
	}
}

// 普通文本不受影响。
func TestCardEscapeLeavesNormalText(t *testing.T) {
	text := "普通正文，包含 <div> 和 @张三，不该被改动。"
	if got := escapeCardAt(text); got != text {
		t.Fatalf("误改了普通文本：%s", got)
	}
}

// 卡片 markdown 里列表项之间不能有空行，否则飞书渲染成空圆点。
func TestRenderCardTextNoBlankBetweenListItems(t *testing.T) {
	run := &liveRun{}
	run.lines = []string{"- 第一条\n", "- 第二条\n", "- 第三条\n"}
	got := run.renderCardText()
	if strings.Contains(got, "\n\n") {
		t.Fatalf("列表项之间插了空行，飞书会渲染成空圆点：%q", got)
	}
	if got != "- 第一条\n- 第二条\n- 第三条" {
		t.Fatalf("拼接结果不对：%q", got)
	}
}
