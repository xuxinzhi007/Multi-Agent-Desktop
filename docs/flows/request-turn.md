# 一条请求怎么走完

先看这些：`main.go`、`internal/agent/manager.go`、`internal/agent/loop_backend.go`、`internal/loop/loop.go`。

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
  need -->|否| finish["收尾并显示回复"]
```

启动从 `main.go` 的 `main()` 走到 `runCLI` / `runHeadless`。默认不会接上昨天的会话：第一条消息或 `/new` 才建主会话。之后每条都走 `Manager.Prompt` → `workerLoop` → `executeNativeRuntime`。写操作要过审批；改了代码文件，收尾前要跑通 `verify`，结果写入 `sessions.db`。
