package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"multi-agent-desktop/internal/agent"
	"multi-agent-desktop/internal/llm"
	"multi-agent-desktop/internal/loop"
)

func TestParseCLIOutputFormat(t *testing.T) {
	c := parseCLIArgs([]string{"-p", "hello", "--output-format", "json"})
	if !c.oneShot() || !c.jsonOut() || c.taskText() != "hello" {
		t.Fatalf("flags = %+v", c)
	}
	c = parseCLIArgs([]string{"-p", "hello", "--output-format=json"})
	if !c.jsonOut() {
		t.Fatalf("equals form not parsed: %+v", c)
	}
	c = parseCLIArgs([]string{"--json", "-p", "hello"})
	if !c.jsonOut() {
		t.Fatalf("--json not parsed: %+v", c)
	}
	c = parseCLIArgs([]string{"-p", "hello", "-o", "text"})
	if c.jsonOut() {
		t.Fatal("text should not be json")
	}
	if _, err := parseCLIArgs([]string{"-p", "x", "--output-format", "xml"}).outputFormat(); err == nil {
		t.Fatal("unknown format should error")
	}
}

func TestBuildCLIJSONCodes(t *testing.T) {
	ok := buildCLIJSON("a1", "答案", nil, false)
	if !ok.OK || ok.Text != "答案" || ok.Code != "ok" || ok.AgentID != "a1" {
		t.Fatalf("success = %+v", ok)
	}
	denied := buildCLIJSON("a1", "", errApprovalNoTTY, true)
	if denied.OK || denied.Code != "approval_denied" || !strings.Contains(denied.Error, "没有交互终端") {
		t.Fatalf("denied = %+v", denied)
	}
	canceled := buildCLIJSON("a1", "", context.Canceled, false)
	if canceled.OK || canceled.Code != "canceled" {
		t.Fatalf("canceled = %+v", canceled)
	}
	failed := buildCLIJSON("", "", errApprovalNoTTY, false)
	if failed.Code != "approval_denied" {
		t.Fatalf("approval error should map even without flag: %+v", failed)
	}
}

func TestHeadlessPromptJSONOnStdout(t *testing.T) {
	var stdout, stderr bytes.Buffer
	h := &headlessIO{out: &stdout, errOut: &stderr, in: bufio.NewReader(strings.NewReader(""))}
	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(event string, data any) {
		h.write(event, data)
	})
	t.Cleanup(mgr.Shutdown)
	a := mgr.Create("agent-json", "甲", "后端")
	mgr.SetTestModel(loop.FixedModel{})
	a.Backend = "mock"

	err := runHeadless(context.Background(), h, mgr, cliArgs{
		AgentID:      a.ID,
		Prompt:       "你好",
		OutputFormat: "json",
	})
	if err != nil {
		t.Fatalf("runHeadless: %v", err)
	}
	if stderr.Len() != 0 && strings.Contains(stderr.String(), "{") {
		t.Fatalf("JSON 不应出现在 stderr：%q", stderr.String())
	}
	var res cliJSONResult
	if err := json.Unmarshal(stdout.Bytes(), &res); err != nil {
		t.Fatalf("stdout 不是一条 JSON：%q (%v)", stdout.String(), err)
	}
	if !res.OK || res.Code != "ok" || !strings.Contains(res.Text, "你好") || res.AgentID != a.ID {
		t.Fatalf("result = %+v stdout=%q", res, stdout.String())
	}
	// stdout 只能是这一条对象，不能夹带流式残片。
	trim := strings.TrimSpace(stdout.String())
	if !strings.HasPrefix(trim, "{") || strings.Count(trim, "\n{") != 0 {
		t.Fatalf("stdout 应只有一条 JSON 对象：%q", stdout.String())
	}
}

func TestHeadlessPromptJSONError(t *testing.T) {
	var stdout bytes.Buffer
	h := &headlessIO{out: &stdout, errOut: &bytes.Buffer{}}
	mgr := agent.NewManager(llm.Config{Provider: "mock", Model: "mock"}, func(string, any) {})
	t.Cleanup(mgr.Shutdown)

	err := runHeadless(context.Background(), h, mgr, cliArgs{
		AgentID:      "does-not-exist",
		Prompt:       "你好",
		OutputFormat: "json",
	})
	var exitErr *cliExitError
	if err == nil {
		t.Fatal("不存在的会话应失败")
	}
	if !errorsIsExit(err, &exitErr) {
		t.Fatalf("JSON 错误应返回 cliExitError，得到 %T %v", err, err)
	}
	if exitErr.ExitCode() != 1 {
		t.Fatalf("exit code = %d", exitErr.ExitCode())
	}
	var res cliJSONResult
	if uerr := json.Unmarshal(stdout.Bytes(), &res); uerr != nil {
		t.Fatalf("stdout 不是 JSON：%q (%v)", stdout.String(), uerr)
	}
	if res.OK || res.Code != "error" || res.Error == "" {
		t.Fatalf("result = %+v", res)
	}
}

func TestHeadlessPromptJSONApprovalDenied(t *testing.T) {
	var stdout, stderr bytes.Buffer
	h := &headlessIO{out: &stdout, errOut: &stderr, forceNoTTY: true, deniedNoTTY: true}
	res := buildCLIJSON("a1", "", errApprovalNoTTY, h.deniedNoTTY)
	if err := writeCLIJSON(h, res); err != nil {
		t.Fatal(err)
	}
	var got cliJSONResult
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("stdout=%q err=%v", stdout.String(), err)
	}
	if got.OK || got.Code != "approval_denied" || got.AgentID != "a1" {
		t.Fatalf("got %+v", got)
	}
	if jsonExitCode(got.Code) != 2 {
		t.Fatalf("approval denied exit code = %d", jsonExitCode(got.Code))
	}
}

func TestCLIUsageMentionsJSONFormat(t *testing.T) {
	if !strings.Contains(cliUsage, "--output-format json") {
		t.Fatal("帮助应说明 --output-format json")
	}
}

func errorsIsExit(err error, dest **cliExitError) bool {
	type unwrap interface{ Unwrap() error }
	for err != nil {
		if e, ok := err.(*cliExitError); ok {
			*dest = e
			return true
		}
		u, ok := err.(unwrap)
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}
