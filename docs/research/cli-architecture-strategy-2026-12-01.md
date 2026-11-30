# CLI 完整能力：方向校准与方案整理

日期：2026-12-01
方法：调研 pi 源码/文档 + 主流 CLI（Claude Code / Codex / aider / opencode）实现，对照本项目代码逐条找差距。
立场：不替项目辩护。下面"方向不对"的地方都是实锤，附证据。

---

## 0. 一句话结论

本项目的多 agent 编排是**为"批处理正确性"设计的，不是为"交互 + 韧性"**。
主流（尤其 pi）的核心取舍恰好相反：**最小内核 + 随时可交互 + 截断/溢出优雅恢复 + 子代理进程级隔离**。
当前最痛的"跑半天猝死、主 agent 失语"不是偶发 bug，是这套取舍的必然结果。

---

## 1. pi 是怎么做的（实证）

### 1.1 内核哲学
- README 原话："ships with powerful defaults but **skips features like sub-agents and plan mode**"。
  子代理、计划模式**不进内核**，用 extension / SDK / package 按需装配。
- 内核只管：模型请求、工具执行、上下文装配、会话存储。四件事，做精。

### 1.2 会话 = 树，不是被裁剪的线性历史
- 会话是 JSONL 的**消息/事件树**，每条有 id + parentId，active branch 供历史。
- **压缩只插入一条 summary entry，原始 entry 全部留在树里**（compaction.md）。
  对照本项目：`persistCopy` 按 CtxCovered **裁掉落盘历史** + trim-backup。pi 不丢原文，本项目丢。
- 分支切换（/tree）有 branch summarization，把离开的分支摘要注入新分支。

### 1.3 交互模型（关键差距）
- how-pi-works.md："**Steering messages enter after the current assistant turn. Follow-up messages enter after the agent has finished its pending work. Aborting stops the current run and returns queued messages to the editor.**"
- 即：用户**随时能打字**，消息进队列/steer；中止把队列还给编辑器。主会话从不被"绑架"。
- 对照本项目：前台 delegate **阻塞主 loop 等整批**，主 agent 失语。

### 1.4 截断/溢出优雅恢复（直接治"猝死"）
- compaction.md："A provider context-overflow error or an early final **stopReason: 'length'** can select one **compact-and-retry** recovery attempt. **Length responses with tool calls retain their synthetic failed tool results and follow the ordinary tool/queue scheduler rather than forcing the run to end.**"
- 即：输出被截断（length）→ 给截断的工具调用造一个"合成失败结果" → 按正常调度重试/续跑，**不硬失败**。
- 对照本项目：`callsFromAcc` 用 `json.Valid` 校验整段参数，不完整 → `arguments are incomplete` **硬报错整轮作废**（chat.go:400 / qoder.go:281）。10 分钟生成全损。

### 1.5 压缩参数化 + 结构化摘要
- reserveTokens（默认 16384）/ keepRecentTokens（默认 20000）**可配 + 按模型 override**。
- 摘要结构化：Goal / Constraints / Progress(Done/InProgress/Blocked) / Key Decisions / Next Steps / Critical Context + read/modified 文件清单。
- 序列化时**工具结果截到 2000 字符**；思考块省略；**绝不在 tool result 处切**（必须跟 tool call 在一起）。
- 对照本项目：摘要格式较自由，压缩参数硬编码居多。

### 1.6 子代理 = 独立进程（examples/extensions/subagent）
- **每个子代理 spawn 一个独立 `pi` 进程**，独立上下文窗口，崩溃隔离。
- 用 **JSON mode** 拿结构化输出。
- 模式：single / parallel / chain（`{previous}` 占位）。
- 硬约束：`MAX_PARALLEL_TASKS=8`、`MAX_CONCURRENCY=4`、`PER_TASK_OUTPUT_CAP=50KB`。
- **withFileMutationQueue**：文件改动排队协调（不是靠提示词"文件不重叠"）。
- 每个子代理统计 turns / input / output / cacheRead / cacheWrite / cost / ctx。
- 它是 **extension**（registerTool + exec），不是内核。

---

## 2. 主流 CLI 子代理实现对照

| 工具 | 子代理形态 | 隔离 | 输出 | 交互 | 截断处理 |
|---|---|---|---|---|---|
| **pi** | extension spawn 独立进程 | 进程级 + 独立 ctx | JSON mode + 50KB cap | 队列/steer，主不阻塞 | length→合成失败结果+重试 |
| **Claude Code** | Task 工具派子代理 | 独立 ctx，工具受限 | 只回最终消息 | 主可继续；后台任务 | 输出上限+重试 |
| **Codex CLI** | 无内置（最小内核） | — | — | 随时输入 | exec 沙箱 |
| **aider** | 无子代理；architect/editor 双模 | 同 ctx | git diff | 随时输入 | repo-map 控上下文 |
| **opencode** | SDK/client-server 派生 | 独立 session | 结构化 | 主不阻塞 | 服务端恢复 |
| **本项目** | 内核内置 in-process 临时 loop | **共用工作区**，无进程隔离 | **纯文字** | **前台阻塞主** | **硬失败** |

共同趋势：**最小内核 + 子代理隔离上下文 + 回传精简结论 + 主会话始终可交互 + 截断优雅恢复**。
本项目在每一栏都站在反面。

---

## 3. 本项目缺什么 / 方向不对在哪（实锤）

### A. 韧性（最痛）
1. **输出上限写死 8192 且与思考共享**（qoder.go:463）。大 write_file/apply_patch 参数极易超 → 流截断。
2. **截断 = 全损，无重试**（chat.go:400 json.Valid 硬校验）。pi 是合成失败结果+重试。
3. **无 overflow 恢复**：上下文溢出的处理不如 pi 的 compact-and-retry 完整。

### B. 交互
4. **前台 fan-out 阻塞主 agent**（delegate.go runSpawnReport 等整批）。pi/Claude 主会话始终可交互。
5. **steering 弱**：主 busy 时消息进不去（loop 卡在工具里）。pi 有明确 steer/follow-up/abort 语义。

### C. 子代理隔离
6. **共用主工作区并发写**，靠提示词"文件不重叠"。pi 有 fileMutationQueue，Claude 用 worktree。
7. **in-process 临时 loop**，无进程级崩溃隔离。pi spawn 独立进程。
8. **纯文字回传**，无结构化输出/输出 cap。pi JSON mode + 50KB cap。

### D. 会话/上下文
9. **落盘裁剪历史**（persistCopy trim）。pi 保留全树。回看/审计/分支受损。
10. **压缩参数硬编码**，摘要格式不结构化。pi 可配 + 结构化 + 文件清单。
11. **持久化双轨 + canonHash 合并**（~1000 行）过度设计。pi 单一 JSONL 树。

### E. 可观测
12. 子代理失败状态传播不一致（cell"2已完成" vs 列表"running"）。
13. 无每子代理 turns/token/cost 统计。pi 全有。

---

## 4. 应该怎么调整（分阶段，按收益）

### 阶段 1：止血——韧性 + 交互（直接消掉"猝死+失语"）
- **1.1 截断优雅恢复**（最高优先）：检测 stopReason=length / 工具参数不完整 → 造合成失败工具结果 + 提示模型"改小编辑/续写" + 重试，而非硬失败。对齐 pi。
  - 落点：internal/llm（识别 length/截断）+ internal/loop（重试调度）。
- **1.2 max_tokens 提高并可配**：qoder 8192 → 16k+，按模型可配；思考预算单列。
- **1.3 并行派活默认后台**：主会话派活后保持可交互；子任务结果异步发回。前台只留"马上要结论"的短活。
- **1.4 大文件引导增量编辑**：提示词 + 工具描述引导 edit_file/小补丁，少用整文件 write_file。

### 阶段 2：子代理隔离与协调
- **2.1 文件改动队列/锁**：写子任务对同文件的改动排队（对齐 pi withFileMutationQueue），或强制 worktree 隔离。结构性保证，不靠提示词。
- **2.2 结构化回传 + 输出 cap**：子代理回传带结构（改了哪些文件/结论/风险），设输出上限。
- **2.3 失败及时上报 + 状态一致**：子任务失败立即 surfaced 到主，不等整批；统一状态源。
- **2.4 每子代理遥测**：turns/token/cost/ctx，对齐 pi。

### 阶段 3：会话与上下文对齐主流
- **3.1 保留全量会话树**：落盘不再裁剪原文（或裁剪但保留可恢复全树），压缩只插 summary。对齐 pi。
- **3.2 压缩参数化 + 结构化摘要**：reserve/keepRecent 可配 + 按模型 override；摘要用 Goal/Progress/Next Steps + 文件清单。
- **3.3 持久化收单轨**：评估去掉 JSON 回退 + canonHash 合并，SQLite 单轨（或 JSONL 树）。

### 阶段 4：内核瘦身（方向校准）
- **4.1 子代理编排考虑外置**：参考 pi，把重型 fan-out 编排做成可选模块/extension，内核回归"模型+工具+上下文+会话"四件事。
- **4.2 steering/follow-up/abort 语义补全**：明确队列与中止行为，主会话永远可输入。

---

## 5. 优先级建议

如果只做一件事：**阶段 1.1 截断优雅恢复**。它直接解决用户最痛的"跑半天猝死"，且 pi 已验证可行（合成失败结果+重试）。
如果做三件：1.1 + 1.2（max_tokens）+ 1.3（后台派活）。这三件覆盖"猝死"和"失语"两大痛点。
方向性最大的校准：**子代理隔离（阶段 2）+ 内核瘦身（阶段 4）**——这是和主流的根本差距，但工程量大，宜在止血后做。

---

## 6. 落地约束

- delegate.go / delegate_tool.go / loop_backend.go / qoder.go 当前有子代理在改，阶段 1/2 需与其协调，避免撞车。
- 每项改动带可跑测试（截断重试、后台派活主会话 idle、文件锁并发、全树保留）。
- 不拆东墙补西墙：先止血（1），再隔离（2），再对齐（3/4），每阶段独立可验证。
---

## 7. 实施状态（2026-12-01 本轮正式落地）

### 已正式实现 + 测试 + 回归通过
| 项 | 落点 | 测试 |
|---|---|---|
| 1.1 截断优雅恢复 | llm/chat.go·qoder.go（Truncated 标记，不硬失败）+ loop.go（点名拆小重试，连续3次才停） | TestCallsFromAcc* / TestTurnStreamIncompleteArguments / TestTruncat* / TestRepeatedTruncation |
| 1.2 max_tokens 调高可配 | llm.Config.MaxOutputTokens；qoder 8192→16384 默认 | TestQoder* |
| 1.3 并行派活默认后台 | delegate_tool.go（len>1 默认 background，foreground 显式opt-out） | TestDelegateParallelDefaultsBackground / TestDelegateRunsTasksInParallel |
| 1.4 增量编辑引导 | builtin.go write_file 描述（大文件用 edit/apply_patch） | — |
| 2.4 子代理遥测 | delegate.go（telemetry 事件 turns/token/cache）+ cli_tui.go（每子任务显示 N轮↑Xk RY%） | TestSubAgentTelemetry |

### 排查后发现已做好（无需改）
- 2.2 输出 cap：clipWithSpill 已有（超限截断+全文落观察目录）。
- 3.2 结构化摘要：summarySystem 已是 Goal/Progress/文件/决定/下一步 结构，与 pi 等价。
- 2.1 部分：ifVersion 乐观锁已有（写前校验文件版本）。

### 剩余（较大重构，刻意不在本轮仓促做，避免 demo 式半成品）
- 3.1 会话全树保留：当前 persistCopy 裁剪落盘历史；pi 保留全树。需重构持久化语义。
- 3.3 持久化单轨：JSON 回退 + SQLite + canonHash 合并 ~1000 行，收单轨影响面大。
- 4 内核瘦身：子代理编排外置为可选模块，内核回归四件事。架构级改动。
- 2.3 状态一致性 / 2.1 文件协调强化：子任务失败状态传播、并发写文件队列。

### 回归
loop / clitui / builtin / llm（除存量网络用例）/ 主包 CLI 用例全绿。
存量失败（与本轮无关，干净基线复现）：TestListModelsNoAuthHeaderWithoutKey（真实网络）、TestCLIPluginInitAndSlashExecution（Windows .sh）。
