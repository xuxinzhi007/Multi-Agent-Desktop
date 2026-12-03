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

func TestUngroundedCitationFlagsNonSignatureBody(t *testing.T) {
	evidence := "   189\tif !isCodeFile(d.Name()) {\n"
	text := "根因在 scan：\n```go\nif !strings.HasSuffix(path, \".go\") {\n  return nil\n}\n```"
	if len(ungroundedCitations(text, evidence)) == 0 {
		t.Fatal("不是 func 的假代码也要对不上")
	}
}

func TestUngroundedCitationAllowsProposedDiff(t *testing.T) {
	text := "修复方案：\n```diff\n- \"List declarations of Go/TS files\"\n+ \"List declarations of Go files with their line numbers\"\n```"
	if got := ungroundedCitations(text, ""); len(got) != 0 {
		t.Fatalf("修改建议不该拦：%#v", got)
	}
}

func TestUngroundedCitationFlagsInventedMeasurement(t *testing.T) {
	evidence := "verify.go\n    35\ttype Verify struct\n"
	text := "repo_map 覆盖率 88.2%\nrepo_map(path=\"src/lib\")\n→ \"no Go/TS files found under src/lib\""
	miss := ungroundedCitations(text, evidence)
	if len(miss) < 2 {
		t.Fatalf("编出来的覆盖率和返回值应该被拦住：%#v", miss)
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
