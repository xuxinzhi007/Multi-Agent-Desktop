# CLI 模式可信度审计

审计时间：2026-11-30 18:31–18:38
代码基线：`e4ec120`（工作区 1 个未提交改动：`M src/styles/components.css`）
被测二进制：`go build -o /tmp/mad-cli .`（本地构建，与被测代码同版本）
审计方式：真实运行命令 + 读源码行号，不接受任何"应该如此"的推断。

## 一、结论先说

| 使用方式 | 可信度 | 依据 |
|---|---|---|
| 交互式 TUI（人盯着） | 可信 | 工具循环、审批卡、心跳都在，出错有原因 |
| `-p` 无人值守 + 纯 LLM 推理（不调 bash） | 可信 | 实测 exit 0 / `ok:true` / 答案正确 |
| `-p` 无人值守 + 需要 bash 组合/管道/常用工具 | **不可信** | 只读白名单缺口大，一次被拒即整轮 `ok:false` |
| 脚本按退出码判断成败 | **不可信** | 退出码与 `-h` 文档不一致，无法区分"被拒"与"没终端" |
| 参数打错 | **危险** | 未知参数不报错，静默进 GUI，无 TTY 时挂死 |

一句话：**能跑、答案对，但"无人值守的正确性"目前不成立**。失败不是因为模型不行，而是因为工具准入层把大量只读操作判成需要审批，而脚本模式又没有终端可以批准。

## 二、实测通过项（7 项，有证据）

1. `-p` 缺 `-headless` → 明确报错并 `exit 2`
   `main.go:1635-1641`：`LooksLikeCLIInvocation` 命中后打印「参数 %s 只在命令行模式有效」并 `os.Exit(2)`。实测 `-p "hi"` → EXIT=2。
2. 只读白名单确实生效
   实测 `-headless -p "用 bash 执行 whoami"` → EXIT=0，`ok:true`，答案 `xuxinzhi`。
3. 静默卡死有兜底
   `headless.go:801` `startHeadlessHeartbeat`：每 15 秒打一行进度，仅在静默时打；`jsonMode` 下不打，避免污染 stdout。
4. `verify` 的 scope 修复有测试
   `cedc5b8` 引入 `tsc_exit2_test.go` 等；`go test ./internal/tool/builtin/` 实测 `ok 7.903s`。
5. `/tasks` 命令与 `agent.subtask` 转发已落地
   `cli_tui_slash.go:40-80` 注册 `/tasks`；`internal/feishu/service.go` 有 `agent.subtask` 转发点。
6. 存储迁移已完成
   `agents.json` 已迁入 `sessions.db`（33 个会话），旧文件保留为 `agents.json.bak`（6,057,466 B）。这是设计变更，不是数据丢失。
7. 构建与相关包单测全绿
   `go build ./...` exit 0；`shellguard` / `tool/builtin` / `feishu` 三个包 `ok`。

## 三、实测到的问题（按严重度）

### P1 只读白名单缺口大（直接造成 -p 失败）
`internal/shellguard/shellguard.go:183` `readOnlyCommands` 共 40 条。
实测缺失的常用只读命令：`jq` `ps` `lsof` `env` `printenv` `hostname` `awk` `sort` `uniq` `cut` `diff` `sqlite3` `psql` `mysql` `md5` `sw_vers` `uptime` `sysctl`。

复现：
```
/tmp/mad-cli -headless -p "用 bash 执行 hostname" --output-format json
→ EXIT=2  {"ok":false,"code":"approval_denied","error":"没有交互终端，审批已拒绝"}
/tmp/mad-cli -headless -p "用 bash 执行 whoami" ...
→ EXIT=0  {"ok":true,"code":"ok"}
```
对照组说明机制本身是好的，只是覆盖面太窄。查 `sessions.db` 要用 `sqlite3`/`jq`，查进程要用 `ps`/`lsof`，分析日志要用 `awk`/`sort`/`uniq` —— 这些正是无人值守最需要的，全部要审批。

### P1 管道一律不算只读
同文件 `:170-181`：命令行含 `|` 直接判为非只读（注释说明是有意保守）。
后果：`grep -c ERROR app.log | sort -rn` 这种纯读操作被拒。日志分析几乎必然用到管道。

### P1 退出码与文档不一致
`-h` 承诺：3 = 被审批拒绝，4 = 没有交互终端。
实现 `cli_json.go` 的 `jsonExitCode`：`approval_denied` → **2**；无终端的拒绝也归入同一 code。
`cli_json_test.go` 断言的也是 2。
后果：脚本无法区分「人拒绝了」和「环境没终端」，也没法和「参数错误」区分（都是 2）。

### P2 答案完整却整轮判失败
`hostname` 那一轮，模型已经把「执行被拒绝、需要审批」解释得完整准确，`text` 非空，但 `ok:false` + `exit 2`。
后果：调用方 `if exit_code != 0` 会把有效结果丢掉并重试，放大失败率与成本。

### P2 未知参数静默挂死
`headless.go:70` `LooksLikeCLIInvocation` 只认 `cliOnlyFlags` 里的参数；`parseCLIArgs`（`:200` 起）对未识别参数既不报错也不当位置参数。
实测 `mad-cli --bogus`：6 秒后进程仍存活，stderr 显示已进入桌面模式（`gateway listen 127.0.0.1:8780 failed`、`mcp 就绪`）。首次实测 120 秒被超时杀掉仍未退出。
应为：未知 `-`/`--` 参数立刻 `exit 2` 并列出相近的合法参数。

### P2 JSON 缺少可观测字段
`cli_json.go` 的 `cliJSONResult` 只有 `agentId` / `text` / `ok` / `code` / `error`。
没有 `turns`、`toolCalls`、`durationMs`、`usage`。上一版我引用的「374 次调用中位数 26 ms」来自 `audit.jsonl`，不是 CLI 输出 —— 也就是说**脚本侧无法自证性能与工具调用次数**。

### P3 飞书群历史仍缺权限
运行日志实测：`feishu history: Lack of necessary permissions, ext=need scope: im:message.group_msg`。
私聊可读，群历史读不到。这是应用权限配置问题，不是代码 bug，但会持续出现在每轮启动日志里。

### P3 三个 vite 同时监听（旧账）
实测 `:5173`、`:5174`、`:5175` 同时 LISTEN。不影响 CLI，但会干扰前端实测端口判断。

### P3 本会话上下文仍全量落盘（旧账，非前端边界）
`sessions.db` 实测：本会话 payload **2,835,029 B**，全库 33 会话共 **4,435,414 B**，本会话占 **63.9%**；第二名 335,427 B，是它的 8.4 倍。
`internal/agent/loop_backend.go` 的 `Sync` 仍是全量写回，`ctxCovered` 只用于运行时视图，不参与落盘裁剪。这是响应慢的主因，属于后端边界。

## 四、建议的修复顺序（都在前端/工具层之外，但改动很小）

1. **补白名单**（`shellguard.go:183`）：加 `jq ps lsof env printenv hostname awk sort uniq cut diff sqlite3 sw_vers uptime`；`psql`/`mysql` 只放行 `-c`/`-e` 且语句以 `select`/`show`/`explain` 开头的情形。
2. **管道逐段判定**：按 `|` 拆段，每段都命中白名单才算只读；保留现有的 `;` `&&` `>` `$(` 全禁。
3. **退出码对齐文档**：`approval_denied`(人拒绝) → 3，`no_tty` → 4，参数错误保持 2，并补测试断言。
4. **未知参数立即报错**：`parseCLIArgs` 对 `-`/`--` 开头且未识别的参数 `os.Exit(2)`。
5. **JSON 补 `durationMs` / `toolCalls` / `turns`**：这三个字段现成有计数，只是没写进结果。
6. **部分成功不该整轮失败**：`ok` 改为「有最终答案即为 true」，审批拒绝记为 `degraded` 字段。

## 五、本次审计未做的事

- 未重启任何服务，未改生产配置。
- 未修改任何代码，只新增本文件。
- 未触发真实写操作的审批流程（只跑只读任务）。
