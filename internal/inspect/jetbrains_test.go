package inspect

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const sample = `<html><body>
<h4>项目 'demo' 上的检查</h4>
<ol class="tree">
<li><label><b>检查结果</b>&nbsp;<span class="grayout">&nbsp;1&nbsp;个错误&nbsp;1&nbsp;个警告&nbsp;</span></label>
<ol class="tree">
<li><label><b>Go</b>&nbsp;group&nbsp;<span class="grayout"></span></label>
<ol class="tree">
<li><label><b>未处理错误</b>&nbsp;inspection</label>
<ol class="tree">
<li><label>file <b>main.go</b></label>
<div>
<p class="problem-description-group">问题摘要</p>
<div class="problem-description">
<ul>
<li>未处理错误 行 <a href="file:///work/demo/main.go#10">12</a>
<li>未使用的形参 行 <a href="file:///work/demo/main.go#20">18</a>
</ul>
</div></div>
<li><label><span style="margin:1px;background:#ffabab">错误</span>&nbsp;未处理错误</label>
<div>
<div class="problem-description">
<ul>
<li>未处理错误 行 <a href="file:///work/demo/main.go#10">12</a>
</ul>
</div></div>
<li><label><span style="margin:1px;background:#f2f794">警告</span>&nbsp;未使用的形参</label>
<div>
<div class="problem-description">
<ul>
<li>未使用的形参 行 <a href="file:///work/demo/main.go#20">18</a>
</ul>
</div></div>
</ol>
</ol>
<li><label><b>校对</b>&nbsp;group</label>
<ol>
<li><label><b>拼写</b>&nbsp;inspection</label>
<div class="problem-description">
<ul>
<li>拼写错误 行 <a href="file:///work/demo/README.md#1">3</a>
</ul>
</div>
</ol>
</ol>
</body></html>
`

func TestParseJetBrainsDedupsAndKeepsSeverity(t *testing.T) {
	rep, err := ParseJetBrains(strings.NewReader(sample))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Title != "项目 'demo' 上的检查" {
		t.Fatalf("title %q", rep.Title)
	}
	if rep.Errors != 1 || rep.Warnings != 1 || rep.Typos != 1 {
		t.Fatalf("counts err=%d warn=%d typo=%d cats=%+v", rep.Errors, rep.Warnings, rep.Typos, rep.Categories)
	}
	var got Finding
	for _, c := range rep.Categories {
		if c.Name != "Go" {
			continue
		}
		for _, f := range c.Files {
			if f.Path != "main.go" && !strings.HasSuffix(f.Path, "main.go") {
				t.Fatalf("path %q", f.Path)
			}
			for _, d := range f.Findings {
				if d.Line == 12 {
					got = d
				}
			}
		}
	}
	if got.Severity != "error" || got.Message != "未处理错误" || got.Inspection != "未处理错误" {
		t.Fatalf("finding %+v", got)
	}
}

func TestRealExportIfPresent(t *testing.T) {
	p := filepath.Join("..", "..", ".inspect", "goland.html")
	if _, err := os.Stat(p); err != nil {
		p = filepath.Join("..", "..", "index.html")
	}
	f, err := os.Open(p)
	if err != nil {
		t.Skip(err)
	}
	defer f.Close()
	rep, err := ParseJetBrains(f)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Errors+rep.Warnings+rep.Typos == 0 {
		t.Fatal("empty report")
	}
	t.Logf("%s errors=%d warnings=%d weak=%d typos=%d cats=%d", rep.Title, rep.Errors, rep.Warnings, rep.Weak, rep.Typos, len(rep.Categories))
	for _, c := range rep.Categories {
		t.Logf("  %s files=%d e=%d w=%d t=%d", c.Name, len(c.Files), c.Errors, c.Warnings, c.Typos)
	}
}

func TestSourceWindow(t *testing.T) {
	body := "a\nb\nc\nd\n"
	start, lines := SourceWindow(body, 3, 1)
	if start != 2 || strings.Join(lines, ",") != "b,c,d" {
		t.Fatalf("start %d lines %q", start, lines)
	}
}
