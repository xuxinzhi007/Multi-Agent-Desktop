package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"multi-agent-desktop/internal/mcp"
)

func TestDiscoverEcosystemMCPServersDefaultsSkipForeign(t *testing.T) {
	home := t.TempDir()
	cwd := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	writeMCP := func(path string, servers map[string]any) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(map[string]any{"mcpServers": servers})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	entry := func(cmd string) map[string]any {
		return map[string]any{"command": cmd}
	}

	writeMCP(filepath.Join(cwd, ".mcp.json"), map[string]any{"ws-mcp": entry("/bin/ws-mcp")})
	writeMCP(filepath.Join(cwd, ".cursor", "mcp.json"), map[string]any{"ws-cursor-mcp": entry("/bin/ws-cursor-mcp")})
	writeMCP(filepath.Join(home, ".multi-agent-desktop", "mcp.json"), map[string]any{"mad-mcp": entry("/bin/mad-mcp")})
	writeMCP(filepath.Join(home, ".cursor", "mcp.json"), map[string]any{"cursor-mcp": entry("/bin/cursor-mcp")})
	writeMCP(filepath.Join(home, ".claude.json"), map[string]any{"claude-mcp": entry("/bin/claude-mcp")})

	madBin := filepath.Join(home, ".multi-agent-desktop", "bin")
	if err := os.MkdirAll(madBin, 0o755); err != nil {
		t.Fatal(err)
	}
	madBinPath := filepath.Join(madBin, "owned-mcp")
	if err := os.WriteFile(madBinPath, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	userBin := filepath.Join(home, "bin")
	if err := os.MkdirAll(userBin, 0o755); err != nil {
		t.Fatal(err)
	}
	userBinPath := filepath.Join(userBin, "foreign-mcp")
	if err := os.WriteFile(userBinPath, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	base := []mcp.ServerConfig{{Name: "app-mcp", Command: "/bin/app-mcp"}}
	got := discoverEcosystemMCPServers(cwd, base, false)
	names := map[string]bool{}
	for _, s := range got {
		names[s.Name] = true
	}
	for _, want := range []string{"app-mcp", "ws-mcp", "ws-cursor-mcp", "mad-mcp", "owned"} {
		if !names[want] {
			t.Fatalf("default sources missing %s: %+v", want, got)
		}
	}
	for _, skip := range []string{"cursor-mcp", "claude-mcp", "foreign"} {
		if names[skip] {
			t.Fatalf("foreign source %s should be off by default: %+v", skip, got)
		}
	}

	opted := discoverEcosystemMCPServers(cwd, base, true)
	names = map[string]bool{}
	for _, s := range opted {
		names[s.Name] = true
	}
	for _, want := range []string{"cursor-mcp", "claude-mcp", "foreign"} {
		if !names[want] {
			t.Fatalf("opt-in should import %s: %+v", want, opted)
		}
	}
}
