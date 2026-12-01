# CLI 架构对比与体积分析（2026-12-01）

> 结论先行：**32MB 不是代码大，是桌面 GUI 栈（mygo）被静态链接进了 CLI 二进制。**
> 业务代码全部加起来符号量只有 ~1.3MB。这是边界没切干净，不是抽象过度。

---

## 一、体积拆解

构建方式不同，体积差异很大：

| 构建方式 | 体积 |
|---|---|
| `go build .`（默认，带符号表） | **30 MB** |
| `strip -x` | 28 MB |
| `go build -ldflags="-s -w"` | **21 MB** |
| 业务代码（MAD/internal 全部符号） | ~1.3 MB |

### 真正占体积的依赖

| 依赖 | 估算 | CLI 是否需要 |
|---|---|---|
| **`github.com/egoist/mygo`**（桌面 GUI：Cocoa/ObjC/purego/schemehost/tsgen/watchdriver，20+ 子包） | 大头 | ❌ **否** |
| `modernc.org/sqlite`（纯 Go SQLite） | 1.9 MB | ✅ 会话存储必需 |
| `charmbracelet`（bubbletea + lipgloss） | 0.17 MB | ✅ TUI 必需 |
| Go runtime + stdlib | 基础 ~10MB | ✅ 无法避免 |

### 根因：`import mygo` 让整个桌面栈进了 CLI

Go 是静态链接。只要 `main` 包（含 `headless.go`）引用了 mygo，整个 Cocoa/purego 栈就会被链进二进制——**哪怕 CLI 路径一行都不执行**。

实际引用点（`headless.go`、`api_*.go`，都是 CLI 也会编译的文件）：

| 位置 | 用途 | CLI 是否用到 |
|---|---|---|
| `headless.go:28 continueDesktop()` | 桌面窗口 | ❌ **死函数，CLI 永远不走** |
| `api_model.go:227 / api_workspace.go:130` `mygo.Shell.OpenExternal` | 打开浏览器 | 桌面用 |
| `api_workspace.go:173` `mygo.Dialog.Open` | 文件选择框 | ❌ 桌面用 |
| `api_model.go:454` `mygo.App.Version()` | 版本 | 桌面用 |
| `main.go:132-151` `mygo.NewEvent` × 27 | 事件总线 | CLI 走 `emit` 回调，不走这套 |

**这就是直接原因**：一个纯 CLI 背上了整个桌面 GUI 框架。

---

## 二、和主流 CLI 的架构对比

| 维度 | 本项目 | Claude Code | Codex CLI | Gemini CLI | Aider |
|---|---|---|---|---|---|
| 语言 / 运行时 | Go，单二进制 | Node | Rust | Node | Python |
| 二进制体积 | 21–30MB（**含桌面栈**） | N/A（npm 体积大） | **~10MB** | N/A | N/A |
| 分层 | 引擎/适配器（runtime 总线） | 单线 REPL | 简洁单线 | 中等 | 单线 |
| 工具协议 | **强**（6 状态 + Preview + 调用级只读） | 中 | 中 | 中 | 弱 |
| 多 Agent 编排 | **有**（delegate + worktree + 环检测） | 有（Task） | 少 | 少 | 无 |
| IM / 多通道 | **有**（飞书 + Gateway + 桌面） | 无 | 无 | 无 | 无 |
| 上下文压缩 | 弱（头尾裁剪 + 摘要） | **强** | 强 | 中 | 中 |
| `package main` 体量 | **14.5k 行**（偏大） | 分散 | 小 | 中 | 中 |

---

## 三、"是否过度设计"的判断

### 不算过度设计的部分（有真实价值）
- **工具层协议**：`Status` 六态、`Previewer`（写前给 diff）、调用级 `ReadOnly`。
  实测能防住"只读命令被误拒"这类真实事故，不是抽象玩具。
- **runtime 总线**：TUI / 飞书 / 桌面共用一套 agent，有真实使用者，不是 YAGNI。

### 确实该收敛的部分
1. **桌面栈混进 CLI 构建** —— 30MB 的直接原因，收益最大、改动最小（build tag 隔离）。
2. **`package main` 14.5k 行** —— `cliModel` 散落在 `cli_tui.go` / `cli_commands.go` /
   `cli_tui_session.go` / `cli_tui_slash.go` / `cli_tui_status.go` 五个文件里，长期维护成本高。
3. **事件总线 4 手转发** —— `loop.Event → runtimeEventFromLoop → rt.Event →
   consumeRuntimeEvents → agent.tool`。抽象本身合理，但缺"接线全覆盖"守护，
   已经出过事故（`agent.subtask` 漏接，飞书看不到子任务进度）。

> 结论：**不是"为架构而架构"的过度设计，是边界切得不干净。**
> 桌面能力（mygo）和 CLI 能力没有物理隔离，导致干净的 CLI 背了桌面栈的体积与依赖。

---

## 四、可执行建议（按性价比）

| 优先级 | 动作 | 收益 | 风险 |
|---|---|---|---|
| **P0** | build tag 隔离 mygo：`//go:build desktop` 包住 `continueDesktop` / Shell / Dialog / App，CLI target 只留 headless + TUI | 体积 30 → ~13MB | 低（编译期隔离） |
| P1 | 生产构建统一 `-ldflags="-s -w"` | 30 → 21MB | 无 |
| P2 | `cliModel` 从 package main 拆进 `internal/tui` | 可维护性 | 中（建议渐进） |
| P3 | 加"事件 kind 全覆盖"守护测试 | 防断线复发 | 低 |

### P0 怎么落地（不改运行行为）

```go
//go:build desktop
// desktop_wire.go —— 只有桌面 target 编译
func startDesktop(api *API) { ... mygo.App.Run() ... }
```

```go
//go:build !desktop
// desktop_stub.go
func startDesktop(api *API) {}
```

`main.go` 只调 `startDesktop(api)`，CLI 构建用 `-tags ""`（不启用 desktop），
桌面构建用 `-tags desktop`。mygo 的所有 import 收进 desktop 文件里，CLI 二进制不再链入。

---

## 五、附：当前 merge 冲突状态（仅记录，未改动）

- 分支：merge `c6c499c`（子任务兄弟分工）进 HEAD `0386483`（飞书长回答拆分）
- 冲突文件：`internal/agent/model.go`、`internal/llm/mock.go`
- 现状：冲突标记已清除，`go build ./internal/agent/ ./internal/llm/` 通过；
  git 仍标 `UU`，需 `git add` 标记已解决。
