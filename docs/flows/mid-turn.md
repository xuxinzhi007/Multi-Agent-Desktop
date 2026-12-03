# 中途回车与停止

先看这些：`internal/agent/manager.go`（`Prompt`、`enqueueQueued`、`Stop`、`StopRelated`）、`internal/agent/loop_backend.go`（`foldIntoTurn`）。

```mermaid
flowchart TD
  enter["忙时再回车"] --> kind{"这句是什么？"}
  kind -->|普通一句话| queue["排进同一轮"]
  queue --> wait["等当前工具跑完，再并进去"]
  kind -->|停止| stop["只停当前这一轮"]
  kind -->|全部停止| all["连子会话一起停"]
```

忙时回车仍进 `Manager.Prompt`。不是停止口令就只排队（`enqueueQueued`），不打断正在跑的工具，也不另开后台任务；当前工具跑完后由 `foldIntoTurn` 并进同一轮。Esc 或 `/stop` 调 `Manager.Stop`，只停当前这一轮；说「全部停止」才走 `StopRelated`。
