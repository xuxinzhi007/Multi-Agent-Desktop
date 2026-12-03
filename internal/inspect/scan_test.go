package inspect

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestScanReadsTheProjectItself(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "p.go", "package p\nfunc F( ) {\n}\n")
	write(t, dir, "bad.json", "{")
	write(t, dir, "a.css", "a { color: var(--missing); }\n")
	write(t, dir, "doc.md", "这里有的的重复。\n\n```\n还没关上\n\n[没有](./nope.md)\n")
	write(t, dir, ".github/workflows/ci.yml", "name: ci\n")
	write(t, dir, "key.env", "token=AKIAIOSFODNN7EXAMPLE\n")

	rep, err := Scan(dir)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Root != dir {
		t.Fatalf("root=%s", rep.Root)
	}
	got := map[string]bool{}
	for _, c := range rep.Categories {
		got[c.Name] = true
		for _, f := range c.Files {
			if strings.HasPrefix(f.Path, "/") {
				t.Fatalf("path should be relative: %s", f.Path)
			}
		}
	}
	for _, name := range []string{"Go", "JSON 和 JSON5", "CSS", "Markdown", "校对", "GitHub 操作", "安全性"} {
		if !got[name] {
			t.Errorf("missing category %s in %#v", name, got)
		}
	}
}

func TestParseDiags(t *testing.T) {
	goNotes := parseGoDiag("/proj", []byte("./internal/a.go:10:2: undefined: Foo\n"))
	if len(goNotes) != 1 || goNotes[0].path != "internal/a.go" || goNotes[0].line != 10 {
		t.Fatalf("go %#v", goNotes)
	}
	tsNotes := parseTSDiag([]byte("src/App.tsx(4,1): error TS2304: Cannot find name 'x'.\n"))
	if len(tsNotes) != 1 || tsNotes[0].path != "src/App.tsx" || tsNotes[0].line != 4 || tsNotes[0].sev != "error" {
		t.Fatalf("ts %#v", tsNotes)
	}
}

func write(t *testing.T, dir, name, body string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}
