package main

import (
	"bufio"
	"context"
	"os"

	"multi-agent-desktop/internal/agent"
	"multi-agent-desktop/internal/config"
)

// runCLI 是 headless 入口：用已经装好的设置和会话内核跑 CLI。
// 调用方在 headless 时不应再构造飞书 Hub、网关等桌面侧装配。
func runCLI(ctx context.Context, settings *config.Store, mgr *agent.Manager, args cliArgs) error {
	writeStartupBanner(os.Stderr, args)
	cliSettings = settings
	hio := &headlessIO{out: os.Stdout, errOut: os.Stderr, in: bufio.NewReader(os.Stdin), inFile: os.Stdin}
	if mgr != nil {
		hio.center = mgr.Approvals()
	}
	cliIO.Store(hio)
	defer cliIO.Store(nil)
	return runHeadless(ctx, hio, mgr, args)
}
