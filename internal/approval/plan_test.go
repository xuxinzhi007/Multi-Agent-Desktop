package approval

import "testing"

func TestCommandMutatingReadOnly(t *testing.T) {
	reads := []string{
		"ls",
		"ls -la",
		"git status",
		"git log --oneline",
		"git diff",
		"cat README.md",
		"rg TODO",
		"go env GOPATH",
		"pwd && ls",
		"ls | rg go",
		"ls 2>&1",
	}
	for _, cmd := range reads {
		if CommandMutating(cmd) {
			t.Errorf("%q 应视为只读", cmd)
		}
	}
}

func TestCommandMutatingWrites(t *testing.T) {
	writes := []string{
		"rm -rf tmp",
		"git push",
		"git commit -am x",
		"go test ./...",
		"npm install",
		"echo hi > out.txt",
		"echo hi>out.txt",
		"ls && rm file",
		"cat a | tee out.txt",
		"",
		"| grep x",
		"sed -i s/a/b/ file",
	}
	for _, cmd := range writes {
		if !CommandMutating(cmd) {
			t.Errorf("%q 应视为会改环境", cmd)
		}
	}
}

func TestCommandMutatingUnparseable(t *testing.T) {
	if !CommandMutating(`echo "unterminated`) {
		t.Fatal("解析不出时应保守视为会改环境")
	}
}
