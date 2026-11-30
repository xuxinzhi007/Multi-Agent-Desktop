package builtin

// verify_baseline_test.go 验证失败归因：存量红不再逼模型修无关代码，
// 本次引入的红必须被点名。全部用真实 git 仓库 + 真实 go vet / go test。

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"multi-agent-desktop/internal/tool"
)

// baselineRepo 建一个带提交的最小 Go 模块仓库。
func baselineRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	runGit(t, dir, "init", "-q")
	runGit(t, dir, "config", "user.email", "t@example.com")
	runGit(t, dir, "config", "user.name", "t")
	if _, ok := files["go.mod"]; !ok {
		files["go.mod"] = "module m\n\ngo 1.21\n"
	}
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-qm", "init")
	return dir
}

func runVerify(t *testing.T, dir string) (tool.Result, verifyReport) {
	t.Helper()
	v := &Verify{WorkDir: dir}
	res := v.Execute(context.Background(), json.RawMessage(`{"scope":"go"}`))
	var rep verifyReport
	if err := json.Unmarshal([]byte(res.Meta.Diff), &rep); err != nil {
		t.Fatalf("报告不是合法 JSON：%v\n%s", err, res.Meta.Diff)
	}
	return res, rep
}

func cmdByCheck(rep verifyReport, check string) (verifyCommand, bool) {
	for _, c := range rep.Commands {
		if strings.HasPrefix(c.Command, "go "+check) {
			return c, true
		}
	}
	return verifyCommand{}, false
}

// 存量 vet 告警（未触碰的文件）不该让 verify 永远红。
func TestVerifyVetPreexistingDoesNotFail(t *testing.T) {
	dir := baselineRepo(t, map[string]string{
		"bad.go":  "package m\n\nimport \"fmt\"\n\nfunc Bad() string { return fmt.Sprintf(\"%d\", \"not-an-int\") }\n",
		"good.go": "package m\n\nvar Good = 1\n",
	})
	// 本次改动只碰 good.go，bad.go 的 vet 告警是存量。
	os.WriteFile(filepath.Join(dir, "good.go"), []byte("package m\n\nvar Good = 2\n"), 0o644)

	res, rep := runVerify(t, dir)
	if res.Status != tool.StatusOK || rep.Status != "ok" {
		t.Fatalf("存量 vet 告警不应让 verify 失败：%s\n%s", res.Status, res.Content)
	}
	vet, ok := cmdByCheck(rep, "vet")
	if !ok || len(vet.Preexisting) == 0 {
		t.Fatalf("vet 步骤应标注存量告警：%+v", vet)
	}
	if !strings.Contains(res.Content, "存量") || !strings.Contains(res.Content, "不要顺手去修") {
		t.Fatalf("报告应说明存量问题不计失败且不要去修：\n%s", res.Content)
	}
}

// 改动文件自己带 vet 告警：必须失败，不许降级。
func TestVerifyVetTouchedFileStillFails(t *testing.T) {
	dir := baselineRepo(t, map[string]string{
		"bad.go":  "package m\n\nimport \"fmt\"\n\nfunc Bad() string { return fmt.Sprintf(\"%d\", \"not-an-int\") }\n",
		"good.go": "package m\n\nvar Good = 1\n",
	})
	// 本次改动碰了 bad.go 本身：告警不再算存量。
	os.WriteFile(filepath.Join(dir, "bad.go"), []byte("package m\n\nimport \"fmt\"\n\nfunc Bad() string { return fmt.Sprintf(\"%d\", \"still-wrong\") }\n"), 0o644)

	_, rep := runVerify(t, dir)
	if rep.Status != "fail" {
		t.Fatalf("改动文件里的 vet 告警必须让 verify 失败：%+v", rep)
	}
	vet, _ := cmdByCheck(rep, "vet")
	if len(vet.Preexisting) != 0 {
		t.Fatalf("触碰过的文件不许标存量：%+v", vet)
	}
}

// 存量失败测试（HEAD 基线同样红）：有证据就不计失败。
func TestVerifyTestPreexistingOnHeadBaseline(t *testing.T) {
	skipSlow(t)
	dir := baselineRepo(t, map[string]string{
		"val.go":      "package m\n\nfunc Val() int { return 3 }\n",
		"val_test.go": "package m\n\nimport \"testing\"\n\nfunc TestVal(t *testing.T) { if Val() != 4 { t.Fatalf(\"got %d\", Val()) } }\n",
	})
	// 无关改动：测试红是 HEAD 上就有的。
	os.WriteFile(filepath.Join(dir, "val.go"), []byte("package m\n\n// touched\nfunc Val() int { return 3 }\n"), 0o644)

	res, rep := runVerify(t, dir)
	if res.Status != tool.StatusOK || rep.Status != "ok" {
		t.Fatalf("HEAD 基线同样红的测试不应让 verify 失败：%s\n%s", res.Status, res.Content)
	}
	test, ok := cmdByCheck(rep, "test")
	if !ok || len(test.Preexisting) != 1 || test.Preexisting[0] != "TestVal" {
		t.Fatalf("应点名存量测试 TestVal：%+v", test)
	}
}

// 基线绿、现在红：失败由本次改动引入，必须点名且保持失败。
func TestVerifyTestIntroducedByChangeIsFlagged(t *testing.T) {
	skipSlow(t)
	dir := baselineRepo(t, map[string]string{
		"val.go":      "package m\n\nfunc Val() int { return 3 }\n",
		"val_test.go": "package m\n\nimport \"testing\"\n\nfunc TestVal(t *testing.T) { if Val() != 3 { t.Fatalf(\"got %d\", Val()) } }\n",
	})
	// 本次改动弄坏了实现，测试文件没动。
	os.WriteFile(filepath.Join(dir, "val.go"), []byte("package m\n\nfunc Val() int { return 4 }\n"), 0o644)

	res, rep := runVerify(t, dir)
	if res.Status == tool.StatusOK || rep.Status != "fail" {
		t.Fatalf("本次引入的失败必须保持红：%s\n%s", res.Status, res.Content)
	}
	test, ok := cmdByCheck(rep, "test")
	if !ok || len(test.Introduced) != 1 || test.Introduced[0] != "TestVal" {
		t.Fatalf("应点名本次引入的 TestVal：%+v", test)
	}
	if !strings.Contains(res.Content, "本次改动引入") {
		t.Fatalf("报告应说明失败是本次引入：\n%s", res.Content)
	}
}

// 失败测试定义在改动文件里：不猜存量，保持失败。
func TestVerifyTestInChangedFileNoAttribution(t *testing.T) {
	skipSlow(t)
	dir := baselineRepo(t, map[string]string{
		"val.go":      "package m\n\nfunc Val() int { return 3 }\n",
		"val_test.go": "package m\n\nimport \"testing\"\n\nfunc TestVal(t *testing.T) { if Val() != 3 { t.Fatalf(\"got %d\", Val()) } }\n",
	})
	// 改了测试文件本身（放宽断言之类）：归因不介入。
	os.WriteFile(filepath.Join(dir, "val_test.go"), []byte("package m\n\nimport \"testing\"\n\nfunc TestVal(t *testing.T) { if Val() != 99 { t.Fatalf(\"got %d\", Val()) } }\n"), 0o644)

	_, rep := runVerify(t, dir)
	if rep.Status != "fail" {
		t.Fatalf("改动测试文件里的失败必须保持红：%+v", rep)
	}
	test, _ := cmdByCheck(rep, "test")
	if len(test.Preexisting) != 0 || len(test.Introduced) != 0 {
		t.Fatalf("改动文件里的测试不做归因：%+v", test)
	}
}