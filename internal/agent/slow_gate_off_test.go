//go:build !slow

package agent

// slowTestsEnabled 默认 false：慢测试（完整 mock 流式回合）被 skipSlow 摘出默认 go test。
const slowTestsEnabled = false
