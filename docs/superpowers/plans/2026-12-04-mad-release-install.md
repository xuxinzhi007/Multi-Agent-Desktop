# mad 发布与安装 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 别人用一条命令装上 `mad`，启动能看到版本，用 `mad update` 换成 GitHub Release 里的新版本。

**Architecture:** 版本号用 `-ldflags -X main.version` 写进命令行程序。`mad version` / `mad update` 在进入会话前结束。安装脚本只改用户 PATH，并把程序放到固定目录；`mad update` 只替换这个目录里的文件。tag `v*` 触发 Actions 编出四个二进制和两份脚本。

**Tech Stack:** Go、GitHub Actions、PowerShell、POSIX sh。

## Global Constraints

- 发布文件名是 `mad` / `mad.exe`。安装位置：Windows `%LOCALAPPDATA%\mad\mad.exe`，macOS/Linux `~/.local/bin/mad`。
- 只改用户 PATH，不改系统 PATH，不要求管理员。
- `mad version` 与 `mad update` 在进对话之前执行。对话里不加 `/update`。
- 开发构建（`version == dev`）不访问网络。`mad -p` 不访问网络。
- 启动提示两秒超时，失败只留版本行。
- `mad update` 只说这三句之一：`已经是最新的 <版本>`、`已更新到 <版本>，重新打开 mad`、`这是开发构建，不从 GitHub 更新`。
- 校验和不对就停，留下原来的程序。Windows 先改名为 `mad.exe.old`。
- 仓库模块名仍是 `multi-agent-desktop`。不做签名、winget、桌面安装包、启动时自动下载。

---

### Task 1: 版本命令与替换

**Files:**
- Create: `mad_release.go`
- Create: `mad_release_test.go`
- Modify: `main.go`（`version` / `update` 在装配会话之前退出）
- Modify: `cli_run.go`（发布构建的启动行）
- Modify: `headless.go`（`cliUsage`）
- Modify: `cli_setup.go`（提示里的命令）
- Test: `cli_entry_test.go`、`cli_startpath_test.go`

**Interfaces:**
- Produces: `var version = "dev"`；`func (c cliArgs) releaseCommand() string`；`func executeReleaseCommand(ctx, releaseOpts, cmd string) int`；`func formatStartup(version string, oneShot bool, latest string, ok bool) string`；`func madAssetName(goos, goarch string) (string, error)`

- [x] 写失败测试：semver、资源名、假 Release 的 version/update、校验和失败时原文件还在、dev 不访问网络
- [x] 实现并 `go test` 通过

### Task 2: 安装脚本与 Release workflow

**Files:**
- Create: `scripts/install.ps1`
- Create: `scripts/install.sh`
- Create: `.github/workflows/release.yml`
- Test: `mad_release_test.go` 里的脚本 PATH 只写一次、资源名与 workflow 一致

- [x] PATH 合并对同一目录只保留一条
- [x] workflow 在 tag `v*.*.*` 上用 `CGO_ENABLED=0` 编出四个文件，附上脚本和 `checksums.txt`

### Task 3: 文档

**Files:**
- Modify: `README.md`、`docs/onboarding.md`、`docs/flows/README.md`、`docs/flows/approval.md`、`docs/design.md`

- [x] 安装命令在 README 运行一节的前面
- [x] onboarding 不再写 8KB 头尾和 read_file 默认 2000 行
- [x] 审批图是 ask / auto / readonly
