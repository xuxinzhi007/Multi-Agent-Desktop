package loop

import "testing"

func TestUngroundedCitationFlagsMissingLine(t *testing.T) {
	evidence := "internal/feishu/agenttool.go\n    38\tfunc AgentTools(book AccountBook) []tool.Tool {\n"
	text := "注册在 internal/feishu/agenttool.go 第 203 行。"
	miss := ungroundedCitations(text, evidence)
	if len(miss) != 1 || miss[0] != "agenttool.go 第 203 行" {
		t.Fatalf("miss = %#v", miss)
	}
	if got := ungroundedCitations("注册在 internal/feishu/agenttool.go 第 38 行。", evidence); len(got) != 0 {
		t.Fatalf("对得上的行不该拦：%#v", got)
	}
}

func TestUngroundedCitationFlagsInventedBody(t *testing.T) {
	evidence := "agenttool.go\n    38\tfunc AgentTools(book AccountBook) []tool.Tool {\n"
	text := "证据在 agenttool.go 第 38 行：\n```go\nfunc AgentTools() []tool.Tool {\n    return []tool.Tool{Name: \"feishu_list_chats\"}\n}\n```"
	miss := ungroundedCitations(text, evidence)
	if len(miss) == 0 {
		t.Fatal("编出来的函数体应该对不上")
	}
}

func TestUngroundedCitationIgnoresPlainJudgement(t *testing.T) {
	text := "飞书工具有实现，测试没覆盖列群。"
	if got := ungroundedCitations(text, ""); len(got) != 0 {
		t.Fatalf("没有引用不该拦：%#v", got)
	}
}

func TestUngroundedCitationFlagsFakeToolQuote(t *testing.T) {
	evidence := "mcp x2-logs:x2_list_log_targets 超过 1m0s 未返回，已结束该进程"
	text := "工具返回「x2-logs 服务未启动」"
	miss := ungroundedCitations(text, evidence)
	if len(miss) != 1 {
		t.Fatalf("miss = %#v", miss)
	}
	if got := ungroundedCitations("工具返回「已结束该进程」", evidence); len(got) != 0 {
		t.Fatalf("原文里有的句子不该拦：%#v", got)
	}
}
