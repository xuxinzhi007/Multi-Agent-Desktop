package shellguard

import "testing"

// 只读命令要能在无交互终端时放行。
// 没有这份判断时，一句 `find . -name '*.go'` 也会撞审批墙被拒，
// 模型只能降级成逐文件 read_file，用户白付 token 和时延。
func TestIsReadOnlyAcceptsCommonInspection(t *testing.T) {
	cases := []string{
		"ls",
		"ls -la",
		"find . -maxdepth 3 -type f -name '*.go'",
		"grep -rn foo .",
		"rg TODO src/",
		"git status",
		"git status --short",
		"git log --oneline -5",
		"git diff HEAD",
		"cat go.mod",
		"head -20 README.md",
		"wc -l main.go",
		"pwd",
		"go version",
		"go list ./...",
	}
	for _, c := range cases {
		if !IsReadOnly(c) {
			t.Errorf("应当判为只读：%q", c)
		}
	}
}

// 任何可能写文件或串联别的命令的写法都不能算只读。
func TestIsReadOnlyRejectsWritesAndChains(t *testing.T) {
	cases := []string{
		"ls > out.txt",
		"ls >> out.txt",
		"cat a | tee b",
		"ls && rm -rf x",
		"ls ; rm -rf x",
		"find . -delete",
		"find . -exec rm {} \\;",
		"grep foo . | xargs rm",
		"echo hi > file",
		"ls $(rm -rf x)",
		"cat `rm -rf x`",
		"rm -rf node_modules",
		"mv a b",
		"chmod 777 x",
		"sed -i 's/a/b/' f.go",
		"go build -o out .",
	}
	for _, c := range cases {
		if IsReadOnly(c) {
			t.Errorf("不该判为只读：%q", c)
		}
	}
}

// 前缀匹配必须在词边界上：lsblk 不能因为以 ls 开头就被放行。
func TestIsReadOnlyRequiresWordBoundary(t *testing.T) {
	if IsReadOnly("lsblk") {
		t.Error("lsblk 不该被 ls 放行")
	}
	if IsReadOnly("catalog --write") {
		t.Error("catalog 不该被 cat 放行")
	}
	if IsReadOnly("greater --force") {
		t.Error("greater 不该被 grep 放行")
	}
}

// 换行串联多条命令同样不能算只读。
func TestIsReadOnlyRejectsNewlineChains(t *testing.T) {
	if IsReadOnly("ls\nrm -rf x") {
		t.Error("换行串联不该判为只读")
	}
}

// 空命令不是只读。
func TestIsReadOnlyEmpty(t *testing.T) {
	if IsReadOnly("") {
		t.Error("空命令不该判为只读")
	}
	if IsReadOnly("   ") {
		t.Error("纯空白不该判为只读")
	}
}

// && 与 ; 串联时逐段判定：全段只读才放行。
// 长任务里模型常写 `ls && git status`，整条否定会白拒掉无害命令。
func TestIsReadOnlySplitsAndOrChains(t *testing.T) {
	ok := []string{
		"ls && git status",
		"git status; git log --oneline -3",
		"ls -la && grep -rn foo . && cat go.mod",
		"find . -name '*.go' ; wc -l main.go",
	}
	for _, c := range ok {
		if !IsReadOnly(c) {
			t.Errorf("全段只读应当放行：%q", c)
		}
	}

	bad := []string{
		"ls && rm -rf x",
		"git status; echo hi > out.txt",
		"ls && cat a | tee b",
		"cat go.mod && mv a b",
	}
	for _, c := range bad {
		if IsReadOnly(c) {
			t.Errorf("有一段会写就不该放行：%q", c)
		}
	}
}

// 管道不逐段拆：每段单看都不像写，合起来可能是写文件。
func TestReadOnlyQueryAllowsCurlGetAndRejectsPost(t *testing.T) {
	ok := []string{
		"curl -s https://example.test/job/info",
		"curl -fsSL https://example.test/job/info",
		"git status && curl -s https://example.test/flow",
	}
	for _, c := range ok {
		if !IsReadOnlyQuery(c) {
			t.Errorf("查询应当可以并发：%q", c)
		}
	}
	bad := []string{
		"curl -s -X POST https://example.test/job -d '{}'",
		"curl -s -o out.json https://example.test/job",
		"curl -s --upload-file a https://example.test/job",
		"curl -s https://example.test/job | tee out",
	}
	for _, c := range bad {
		if IsReadOnlyQuery(c) {
			t.Errorf("会写的请求不该并发：%q", c)
		}
	}
}

func TestIsReadOnlyDoesNotSplitPipes(t *testing.T) {
	if IsReadOnly("cat a | tee b") {
		t.Error("管道后接 tee 是写，不该放行")
	}
	if IsReadOnly("grep x . | xargs rm") {
		t.Error("管道后接 xargs rm 是写，不该放行")
	}
}
