# 工具结果如何回到模型

先看这些：`internal/tool/present.go`（`Registry.present`）、`internal/tool/builtin` 里的 `read_file` 和 `grep`。

```mermaid
flowchart TD
  run["工具扫完声明的范围"] --> fit{"放得进 48KB 展示预算？"}
  fit -->|是，范围也扫完| done["完整：是，没有继续行"]
  fit -->|否| cut["注册表按完整行切开，留存全文"]
  cut --> foot["完整：否，继续：同一工具 cursor=下一项"]
  done --> model["模型继续这一轮"]
  foot --> model
```

展示裁切只发生在注册表。扫描类（`read_file`、`grep`、`glob`、`repo_map`）没扫完时，页脚里的 `cursor` 就是还没返回的第一项，传回同一个工具。日志类（`bash`、`verify`、`delegate`）放不下时只留末尾，更早的部分用 `restore_observation`。`restore_observation` 不用来续一次新的读文件或搜索。

`verify` 只有在 `HEAD` 和工作区代码指纹都没变时才复用上一次结果。`bash` 每次都重新执行。同一次扫描没走完时，不带 `cursor` 再调会被拒绝，避免从第一项重扫。
