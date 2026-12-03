# 系统怎么拼在一起

先看这些：`main.go`、`internal/agent/manager.go`、`internal/loop/loop.go`。

```mermaid
flowchart TD
  ui["CLI / 可选桌面 / 飞书"] --> proc["同一 Go 进程"]
  proc --> mgr["agent.Manager"]
  mgr --> loop["loop.Runner"]
  mgr --> db["sessions.db"]
```

这是一个 Go 进程里的编码助手，不是三套程序。命令行、可选的 React 19 + MyGo 桌面、飞书进线，都进入同一个 `agent.Manager`。一轮对话在 `internal/loop/loop.go` 里跑，日常协议是 `mad.runtime/1`；ACP 只用来接外部 Agent，不是默认路径。日常入口是 `npm run cli`。
