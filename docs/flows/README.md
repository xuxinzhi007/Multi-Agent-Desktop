# 流程图（分主题）

每个主题一份短文档：先看流程图，再对照几个源文件。总览仍在 [docs/onboarding.md](../onboarding.md)。

日常入口是 `mad`。在仓库里开发用 `npm run cli`（等价于 `go run . -headless`）。文档与代码不符时以代码为准。

- [系统怎么拼在一起](architecture.md)
- [一条请求怎么走完](request-turn.md)
- [中途回车与停止](mid-turn.md)
- [工具结果如何回到模型](tool-results.md)
- [写操作如何审批](approval.md)
