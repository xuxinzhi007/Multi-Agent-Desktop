package llm

// truncation_test.go 验证工具参数截断不再硬失败：不完整的参数被记入 truncated，
// 完整的照常返回（对齐 pi 的 length 恢复，交给循环引导拆小重试）。

import "testing"

func TestCallsFromAccIncompleteArgsTruncatedNotError(t *testing.T) {
	acc := []toolAcc{
		{id: "1", name: "edit_file", args: `{"path":"a.go","oldText":"x","newText":"y"}`},
		{id: "2", name: "write_file", args: `{"path":"big.go","content":"半截`}, // 截断的 JSON
	}
	calls, truncated, err := callsFromAcc(acc)
	if err != nil {
		t.Fatalf("截断不该硬报错：%v", err)
	}
	if len(calls) != 1 || calls[0].Name != "edit_file" {
		t.Fatalf("完整调用应保留：%+v", calls)
	}
	if len(truncated) != 1 || truncated[0] != "write_file" {
		t.Fatalf("截断工具应被记录：%v", truncated)
	}
}

func TestCallsFromAccMissingNameStillErrors(t *testing.T) {
	acc := []toolAcc{{id: "1", name: "", args: `{}`}}
	if _, _, err := callsFromAcc(acc); err == nil {
		t.Fatal("缺工具名仍应报错")
	}
}