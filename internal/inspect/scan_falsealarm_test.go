package inspect

import (
	"strings"
	"testing"
)

// 这三条对应运行中看到的三处误报：
//   1. 带注释的 tsconfig 被当成 JSON 语法错误
//   2. gofmt 不一致时行号永远是 1
//   3. 测试夹具里的示例密钥被报成真凭据

func TestCheckJSONAllowsCommentsInTSConfig(t *testing.T) {
	commented := []byte("{\n  \"compilerOptions\": {\n    /* Bundler mode */\n    \"moduleResolution\": \"bundler\",\n    // 单行注释\n    \"noEmit\": true\n  }\n}\n")
	for _, rel := range []string{"tsconfig.app.json", "tsconfig.node.json", "tsconfig.json", "jsconfig.json"} {
		if nte := checkJSON(rel, commented); nte != nil {
			t.Errorf("%s 带注释不该报语法错误，得到 line=%d msg=%s", rel, nte.line, nte.msg)
		}
	}

	// 普通 json 不放宽：注释仍然是错误，而且行号要对得上原文件。
	n := &note{}
	plain := []byte("{\n  \"a\": 1,\n  /* nope */\n  \"b\": 2\n}\n")
	*n = *checkJSON("data.json", plain)
	if n == nil {
		t.Fatal("普通 json 里的注释仍然应该报错")
	}
	if n.line != 3 {
		t.Errorf("行号应指向注释那一行 3，得到 %d（%s）", n.line, n.msg)
	}

	// tsconfig 里真正的语法错还是要报，且注释不能把行号带偏。
	broken := []byte("{\n  // 注释\n  \"a\": 1,\n}\n")
	if n := checkJSON("tsconfig.app.json", broken); n == nil || n.line != 4 {
		t.Errorf("tsconfig 里多一个逗号应报在第 4 行，得到 %#v", n)
	}
}

func TestCheckGoFilePointsAtFirstGofmtDiffLine(t *testing.T) {
	src := []byte("package p\n\nfunc F( ) {\n}\n")
	notes := checkGoFile("p.go", src)
	if len(notes) != 1 {
		t.Fatalf("应只有一条 gofmt 提示，得到 %#v", notes)
	}
	if notes[0].line != 3 {
		t.Errorf("第一处不同在第 3 行，得到 %d", notes[0].line)
	}
	if !strings.Contains(notes[0].msg, "第 3 行") {
		t.Errorf("提示里要写出行号，得到 %q", notes[0].msg)
	}

	// 已经 gofmt 过的文件不出提示。
	clean := []byte("package p\n\nfunc F() {\n}\n")
	if notes := checkGoFile("p.go", clean); len(notes) != 0 {
		t.Errorf("gofmt 干净的文件不该有提示，得到 %#v", notes)
	}

	// 语法错仍然优先报语法，行号照旧。
	bad := checkGoFile("p.go", []byte("package p\nfunc F( {\n"))
	if len(bad) != 1 || bad[0].sev != "syntax" || bad[0].line != 2 {
		t.Errorf("语法错应报第 2 行，得到 %#v", bad)
	}
}

// TestCheckSecretIgnoresTestFixtures 用 scan_test.go 里真实存在的那段夹具，
// 它就是运行中被报出来的东西。
func TestCheckSecretIgnoresTestFixtures(t *testing.T) {
	const fixture = `write(t, dir, "key.env", "token=AKIAIOSFODNN7EXAMPLE\n")`
	const looksReal = "AKIA4QZ2N4XRPTVWK7BM"

	if n := checkSecret("internal/inspect/scan_test.go", []byte(fixture)); n != nil {
		t.Errorf("_test.go 里的夹具不该报，得到 line=%d msg=%s", n.line, n.msg)
	}
	if n := checkSecret("testdata/key.env", []byte("token="+looksReal)); n != nil {
		t.Errorf("testdata/ 里的夹具不该报，得到 %#v", n)
	}

	// 非夹具文件里真要报，且行号指向那一行。
	body := []byte("name: ci\nenv:\n  token: " + looksReal + "\n")
	n := checkSecret(".github/workflows/ci.yml", body)
	if n == nil {
		t.Fatal("工作流里出现形似密钥的内容仍然应该报")
	}
	if n.line != 3 {
		t.Errorf("行号应为 3，得到 %d", n.line)
	}

	// 私钥头也算。
	if n := checkSecret("deploy/id_rsa", []byte("-----BEGIN RSA PRIVATE KEY-----\n")); n == nil {
		t.Error("私钥头仍然应该报")
	}
}

// TestWalkFilesOnProjectShape 用接近本仓库的形状跑一遍文件级检查，确认三处误报整体消失。
func TestWalkFilesOnProjectShape(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "tsconfig.app.json", "{\n  \"compilerOptions\": {\n    /* Bundler mode */\n    \"module\": \"esnext\"\n  }\n}\n")
	write(t, dir, "tsconfig.node.json", "{\n  // 注释\n  \"compilerOptions\": {}\n}\n")
	write(t, dir, "internal/inspect/scan_test.go",
		"package inspect\n\n// 夹具\nvar k = \"AKIAIOSFODNN7EXAMPLE\"\n")
	write(t, dir, "p.go", "package p\n\nfunc F( ) {\n}\n")

	notes, _ := walkFiles(dir)
	for _, n := range notes {
		if n.cat == "JSON 和 JSON5" && n.sev == "syntax" {
			t.Errorf("带注释的 tsconfig 不该有 JSON 语法提示：%s line=%d %s", n.path, n.line, n.msg)
		}
		if n.insp == "密钥" {
			t.Errorf("测试夹具不该报密钥：%s line=%d", n.path, n.line)
		}
		if n.insp == "gofmt" && n.path == "p.go" {
			if n.line != 3 {
				t.Errorf("p.go 的 gofmt 提示应指向第 3 行，得到 %d", n.line)
			}
			if !strings.Contains(n.msg, "第 3 行") {
				t.Errorf("gofmt 提示要写出行号，得到 %q", n.msg)
			}
		}
	}
}
