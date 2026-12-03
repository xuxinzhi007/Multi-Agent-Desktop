package builtin

import "testing"

// skipSlow 把「真实 go/git 子进程集成用例」这类慢测试从默认 `go test` 里分层出去：
//   - 默认（无 -tags slow）：slowTestsEnabled=false，跳过，保证套件快速跑完；
//   - `go test -tags slow`：运行慢测试；
//   - 任何情况下 `-short` 都跳过（CI 门禁固定 -short）。
func skipSlow(t *testing.T) {
	t.Helper()
	if !slowTestsEnabled || testing.Short() {
		t.Skip("慢测试（真实 go/git 子进程集成用例）；用 `go test -tags slow`（且不带 -short）运行")
	}
}
