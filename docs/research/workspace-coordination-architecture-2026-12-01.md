# 多 agent 工作区协调：能进生产的架构方案

日期：2026-12-01
目标：子任务并行改代码不互相踩、不靠猜、可审计，经得住生产考验。
方法：对比主流 CLI 一手实现，落在本项目已有原语上，分层防御。

---

## 一、主流 CLI 怎么做（一手对照）

| CLI | 隔离单位 | 协调机制 | 合并 | 失败处理 |
|---|---|---|---|---|
| **Claude Code** | 并行 agent 各开 git worktree | 文件边界写进 prompt | 父 merge worktree | 子任务独立失败不拖垮父 |
| **pi** | 每子代理独立**进程** | `withFileMutationQueue` 文件改动排队 | 父核对 | 进程崩溃隔离 |
| **Codex** | exec 沙箱 | 单 agent，无并行写 | — | 沙箱回滚 |
| **aider** | 单 agent | git 原子提交 | architect/editor 分离 | git 回退 |
| **本项目（现状）** | isolated=worktree；write=共享主目录 | ifVersion 乐观锁(可选) + write_board + 兄弟 brief | 父核对 verify | 子任务 partial 保留 |

**共识**：并行写要么**物理隔离**（worktree/进程），要么**串行化协调**（文件队列）。靠 prompt"别踩"是辅助，不是保证。本项目缺的是把协调变成**结构性保证**。

---

## 二、分层防御架构（落在已有原语上）

四层，从便宜到贵，逐层兜底：

### L1 计划期：范围切分（已实现）
- spawn 时把每个任务的 boundaries 注入兄弟 brief（`spawnTask.siblings`）。
- 子任务拿到**准确分工**，不靠 git status 猜（问题4 已修）。
- 模型层面先避免重叠。这个项目的"文件不重叠"纪律由此有据可依。

### L2 运行期：写意图板（已实现，需接入子任务）
- `write_board`（跨进程，共享数据目录）记录"谁正在改哪些文件"。
- 子任务写前 `NoteWriteBoard`，写毕 `ClearWriteBoard`。
- 写工具执行前查 `OtherWriteIntents`：同文件有别的活跃子任务 → 提示/排队。
- **待接入**：临时 write 子任务的 reg.OnWrite 目前没注册到板（父会话有）。补上。

### L3 落盘期：乐观锁（已有，需默认强制）
- `writeGuardScoped` + ifVersion：写前校验文件版本，被改过则拒绝。
- **待加强**：write_file/apply_patch 默认要求 ifVersion（read_file 已回传 versionHint）。
  盲覆盖（不带版本）→ 拒绝并提示先 read。把"可选"变"默认"。

### L4 物理隔离：worktree（已有 isolated 模式）
- 重叠写无法协调时，开独立 worktree（Claude style），父 merge。
- **待决策**：并行 write 任务检测到范围重叠 → 自动升级 isolated。
  不重叠 → 就地 + L2/L3 协调（快）。

---

## 三、为什么经得住考验（失败模式逐一覆盖）

| 失败模式 | 哪层兜住 |
|---|---|
| 两子任务改同文件 | L1 避免 → L2 排队 → L3 拒盲覆盖 → L4 隔离 |
| 子任务靠 git status 误判 | L1 准确 brief（已修） |
| 子任务崩溃留半截改动 | partial 保留 + worktree 可弃 + 检查点 |
| 跨终端撞车 | write_board 跨进程 + 状态栏警告（已实现） |
| 父拿不全回传 | spawnSummary 总预算 + 落盘给路径（问题1 已修） |
| 截断猝死 | length 恢复 + 拆小重试（已修） |

---

## 四、实施状态与路线

### 本轮已落地
- L1 兄弟 brief 准确分工（问题4）。
- write_board 跨进程 + CLI 警告。
- ifVersion 乐观锁原语。
- isolated worktree 原语。

### 下一步（按性价比，各自带测试）
1. **L2 接入子任务**：runTransientLoop 的 reg.OnWrite 注册 write_board；写工具查冲突。小改，先做。
2. **L3 默认强制 ifVersion**：write_file/apply_patch 无版本拒写。中改，防盲覆盖。
3. **L4 重叠自动隔离**：spawn 检测范围重叠 → 升级 isolated。需范围解析，较大。
4. **进程级隔离**（pi style）：子代理独立进程，崩溃隔离。架构级，最后。

### 不做（过度设计）
- 不引入分布式锁/数据库事务协调（单机单仓库，文件锁+乐观锁足够）。
- 不做实时 OT/CRDT 合并（代码合并走 git worktree merge，成熟）。

---

## 五、结论

生产级协调 = **物理隔离或串行化**，prompt 纪律只是辅助。
本项目原语齐全（worktree/ifVersion/write_board），缺的是**把它们接成默认强制的分层防御**。
本轮已补 L1（准确分工）；L2/L3 是小改即可显著提升的下一步；L4 是结构性兜底。
这套方案不引入新依赖、不分布式、落在已有代码上，可行且经得住上述失败模式考验。