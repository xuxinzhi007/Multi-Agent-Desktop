//go:build slow

package builtin

// slowTestsEnabled 在 -tags slow 下为 true，慢测试（真实 go/git 子进程集成用例）才会真正运行。
const slowTestsEnabled = true
