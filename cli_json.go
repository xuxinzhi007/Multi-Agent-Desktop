package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
)

// cliJSONResult 是 -p --output-format json 写到 stdout 的唯一对象。
// 字段名保持稳定，方便脚本解析；新增字段只能 omitempty 追加，不能改名或改类型。
type cliJSONResult struct {
	OK      bool   `json:"ok"`
	Text    string `json:"text,omitempty"`
	Error   string `json:"error,omitempty"`
	Code    string `json:"code,omitempty"`
	AgentID string `json:"agentId,omitempty"`
}

// cliExitError 表示脚本路径已经把结果写到 stdout，调用方应按 Code 对应的退出码退出，
// 不要再把同一条错误打到 stderr。
type cliExitError struct {
	err  error
	code int
}

func (e *cliExitError) Error() string {
	if e == nil || e.err == nil {
		return "cli exit"
	}
	return e.err.Error()
}

func (e *cliExitError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.err
}

func (e *cliExitError) ExitCode() int {
	if e == nil || e.code == 0 {
		return 1
	}
	return e.code
}

func finishCLIResult(h *headlessIO, args cliArgs, agentID, text string, err error) error {
	format, ferr := args.outputFormat()
	if ferr != nil && err == nil {
		err = ferr
	}
	if format != "json" {
		return err
	}
	res := buildCLIJSON(agentID, text, err, h != nil && h.deniedNoTTY)
	if werr := writeCLIJSON(h, res); werr != nil {
		return werr
	}
	if !res.OK {
		return &cliExitError{err: errors.New(res.Error), code: jsonExitCode(res.Code)}
	}
	return nil
}

func buildCLIJSON(agentID, text string, err error, deniedNoTTY bool) cliJSONResult {
	res := cliJSONResult{AgentID: agentID, Text: text}
	if err == nil && !deniedNoTTY {
		res.OK = true
		res.Code = "ok"
		return res
	}
	res.OK = false
	if deniedNoTTY || errors.Is(err, errApprovalNoTTY) {
		res.Code = "approval_denied"
		res.Error = errApprovalNoTTY.Error()
		if err != nil && !errors.Is(err, errApprovalNoTTY) {
			res.Error = err.Error()
		}
		return res
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		res.Code = "canceled"
		if errors.Is(err, context.DeadlineExceeded) {
			res.Error = "已超时"
		} else {
			res.Error = "已取消"
		}
		return res
	}
	res.Code = "error"
	if err != nil {
		res.Error = err.Error()
	} else {
		res.Error = "运行失败"
	}
	return res
}

func writeCLIJSON(h *headlessIO, res cliJSONResult) error {
	var out io.Writer = os.Stdout
	if h != nil && h.out != nil {
		out = h.out
	}
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(res); err != nil {
		return fmt.Errorf("写入 JSON 失败：%w", err)
	}
	return nil
}

func jsonExitCode(code string) int {
	switch code {
	case "ok":
		return 0
	case "approval_denied":
		return 2
	case "canceled":
		return 130
	default:
		return 1
	}
}
