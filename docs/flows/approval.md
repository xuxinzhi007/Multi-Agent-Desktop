# 写操作如何审批

先看这些：`internal/approval`（权限档与审批卡）。CLI 用 `/mode` 或 Shift+Tab 切换档位。

```mermaid
flowchart TD
  start["工具要写文件或跑命令"] --> mode{"这一档怎么处理？"}
  mode -->|readonly| deny["直接拒绝"]
  mode -->|auto| ok["项目内放行"]
  mode -->|ask| card["弹出审批"]
  card -->|允许| ok
  card -->|拒绝| deny
```

默认档是 `auto`：工作区内的文件修改直接执行，命令仍要问。`full` 写文件和命令都不再问。`ask` 每次都问。`readonly` 拒绝会改环境的操作。会毁掉机器的命令直接拒绝，不弹审批。审批可以选择允许本次、本会话记住，或拒绝；没有交互终端时（例如 `-p`），写操作审批会被拒绝，不会偷偷放行。
