# Multi-Agent-Desktop 新人上手：先看流程图

先跑起来，再对照流程图看一条消息怎么走完，以及写操作如何审批。

日常入口是 `npm run cli`（等价于 `go run . -headless`）。对照代码为分支 `fix/p0-correctness-stopgap`、已提交 HEAD `2af6e49`（2026-12-03 02:49，Asia/Shanghai）。文档与代码不符时以代码为准。

## 先看这些

1. **先跑起来。** 在仓库根目录执行 `npm install`，再 `npm run cli`。第一次会提示配置模型。指定项目目录用 `npm run cli -- -C ~/你的项目`。
2. **先打开这 5 个文件。** `main.go`（启动）→ `internal/agent/manager.go`（入队和执行）→ `internal/agent/loop_backend.go`（把一轮接进循环）→ `internal/loop/loop.go`（调模型、调工具）→ `internal/tool/tool.go`（工具结果怎么裁切）。
3. **用户数据不在仓库里。** Windows 在 `%APPDATA%\\multi-agent-desktop\\`，macOS 在 `~/Library/Application Support/multi-agent-desktop/`，Linux 在 `$XDG_DATA_HOME/multi-agent-desktop/`（未设时为 `~/.local/share/multi-agent-desktop/`）。常用的是 `sessions.db`（对话历史）和 `config.json`（设置与模型配置）。
4. **认为做完之前先验证。** 跑 `npm run verify`。如果改了供桌面调用的 Go API 结构体，先跑 `npx mygo generate`，不要手改 `src/mygo.ts`。

```bash
npm install
npm run cli
npm run cli -- -C ~/你的项目
npm run verify
```

## 系统怎么拼起来

```mermaid
flowchart TD
  ui["CLI / 可选桌面 / 飞书"] --> proc["同一 Go 进程"]
  proc --> mgr["agent.Manager"]
  mgr --> loop["loop.Runner"]
  mgr --> db["sessions.db"]
```

这是一个 Go 进程里的编码助手，不是三套程序。命令行、可选的 React 19 + MyGo 桌面、飞书进线，都进入同一个 `agent.Manager`。一轮对话在 `internal/loop/loop.go` 里跑，日常协议是 `mad.runtime/1`；ACP 只用来接外部 Agent，不是默认路径。

## 一条请求怎么走完

```mermaid
flowchart TD
  boot["启动 npm run cli"] --> tui["打开终端界面"]
  tui --> first["第一条消息或 /new"]
  first --> queue["Prompt 入队"]
  queue --> work["workerLoop 取出执行"]
  work --> model["调用模型"]
  model --> need{"要调工具？"}
  need -->|是| tool["执行工具"]
  tool --> back["结果回给模型"]
  back --> model
  need -->|否| end["收尾并显示回复"]
```

启动从 `main.go` 的 `main()` 走到 `runCLI` / `runHeadless`。默认不会接上昨天的会话：第一条消息或 `/new` 才建主会话。之后每条都走 `Manager.Prompt` → `workerLoop` → `executeNativeRuntime`。写操作要过审批；改了代码文件，收尾前要跑通 `verify`，结果写入 `sessions.db`。

## 中途回车和停止

```mermaid
flowchart TD
  enter["忙时再回车"] --> kind{"这句是什么？"}
  kind -->|普通一句话| queue["排进同一轮"]
  queue --> wait["等当前工具跑完，再并进去"]
  kind -->|停止| stop["只停当前这一轮"]
  kind -->|全部停止| all["连子会话一起停"]
```

忙时回车仍进 `Manager.Prompt`。不是停止口令就只排队（`enqueueQueued`），不打断正在跑的工具，也不另开后台任务；当前工具跑完后由 `foldIntoTurn` 并进同一轮。Esc 或 `/stop` 调 `Manager.Stop`，只停当前这一轮；说「全部停止」才走 `StopRelated`。

## 工具结果怎么回到模型

```mermaid
flowchart TD
  run["工具跑完，得到完整输出"] --> big{"超过 8KB？"}
  big -->|否| full["全文交给模型"]
  big -->|是| cut["只交头和尾"]
  full --> cont["模型继续这一轮"]
  cut --> cont
```

裁切发生在 `internal/tool/tool.go` 的 `Registry.truncate`：超过 8KB 时，模型只看到开头和结尾，中间是省略标记；原文会先存到数据目录的 `observ/`。`read_file` 自己还有默认 2000 行 / 50KB 的翻页上限，可用 `offset` / `limit` 接着读。

## 写操作如何审批

先看这些：`internal/approval`（权限档与审批卡），以及 CLI 的 `/mode` 或 Shift+Tab。

```mermaid
flowchart TD
  start["工具要写文件或跑命令"] --> mode{"这一档怎么处理？"}
  mode -->|"只读 / 计划且会改环境"| deny["直接拒绝"]
  mode -->|"自动放行"| ok["放行并执行"]
  mode -->|"需要询问"| ask["弹出审批"]
  ask -->|允许| ok
  ask -->|拒绝| deny
```

默认档是 `auto`：工作区内的文件编辑会自动放行，命令和其他写操作仍要问。`ask` 每次都问；`full` 不再问，但工作目录仍是硬边界；`readonly` / `plan` 会拒绝会改环境的操作。审批可以选择允许本次、本会话记住，或拒绝；没有交互终端时（例如 `-p`），写操作审批会被拒绝，不会偷偷放行。

## 附录

上面的流程图够日常上手。下面这些不是第一天必须记住的细节。

- 日常仍常常像单 Agent：默认一条主会话。`delegate` 的 read / research / write 是临时子任务，不出现在标签里；只有 isolated 才建常驻子会话。Supervisor 只能从桌面创建。
- 上限：全局同时执行 3 路（`SetMaxConcurrent(3)`），模型自建子会话最多 6 个，一次派活最多 3 个子任务。
- 飞书身份工具始终可用。进线 Hub 谁拿到锁谁拨号；若只是附加到已有执行端，这边不重复接。
- 未要求时不要做：把自动拆任务做成默认路径、钥匙串、ULID、打包签名，或改写整栈。
