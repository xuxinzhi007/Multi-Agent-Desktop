package approval

import (
	"reflect"
	"testing"
)

func TestCommandSignaturesSplitsConnectors(t *testing.T) {
	sigs, ok := commandSignatures("ls && git push")
	if !ok {
		t.Fatal("应当能解析 ls && git push")
	}
	want := []string{"ls", "git push"}
	if !reflect.DeepEqual(sigs, want) {
		t.Fatalf("sigs=%v want %v", sigs, want)
	}
	if !containsNeverRemember(sigs) {
		t.Fatal("git push 应当被标为永不记忆")
	}
	safe := rememberableSignatures(sigs)
	if !reflect.DeepEqual(safe, []string{"ls"}) {
		t.Fatalf("可记忆段=%v", safe)
	}
}

func TestCommandSignaturesSemicolonAndPipe(t *testing.T) {
	sigs, ok := commandSignatures("ls; git push origin main")
	if !ok || !reflect.DeepEqual(sigs, []string{"ls", "git push"}) {
		t.Fatalf("ls; git push → %v ok=%v", sigs, ok)
	}
	sigs, ok = commandSignatures("ls | cat")
	if !ok || !reflect.DeepEqual(sigs, []string{"ls", "cat"}) {
		t.Fatalf("ls | cat → %v ok=%v", sigs, ok)
	}
}

func TestCommandSignaturesQuotedConnectorStaysOneSegment(t *testing.T) {
	sigs, ok := commandSignatures(`echo "a && b"`)
	if !ok || !reflect.DeepEqual(sigs, []string{"echo"}) {
		t.Fatalf("quoted connector → %v ok=%v", sigs, ok)
	}
}

func TestGitPushNeverRemembered(t *testing.T) {
	if !neverRemember("git push") {
		t.Fatal("git push 必须永不进记忆")
	}
	if neverRemember("git status") || neverRemember("ls") {
		t.Fatal("git status / ls 应当可以记住")
	}
}
