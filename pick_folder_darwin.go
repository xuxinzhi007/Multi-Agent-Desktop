//go:build darwin

package main

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

func pickFolderDialog() string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, "osascript", "-e", `POSIX path of (choose folder with prompt "选择工作目录")`).Output()
	if err != nil {
		return ""
	}
	dir := strings.TrimSpace(string(out))
	if dir == "" {
		return ""
	}
	return filepath.Clean(dir)
}
