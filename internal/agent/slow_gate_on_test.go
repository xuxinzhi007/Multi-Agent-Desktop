//go:build slow

package agent

// slowTestsEnabled 在 -tags slow 下为 true，慢测试（完整 mock 流式回合）才会真正运行。
const slowTestsEnabled = true
