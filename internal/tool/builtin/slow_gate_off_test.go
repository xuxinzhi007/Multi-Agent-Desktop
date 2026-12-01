//go:build !slow

package builtin

// slowTestsEnabled 默认 false：慢测试（真实 go/git 子进程集成用例）被 skipSlow 摘出默认 go test。
const slowTestsEnabled = false
