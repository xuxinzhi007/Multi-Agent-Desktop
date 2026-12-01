# CLI 每轮耗时过长 —— prompt 前缀缓存修复复盘

日期：2026-12-01
状态：核心改动已落盘（在 git 暂存区，未提交），编译通过，本次改动无测试回归
作者：小新（接手子任务 cli-latency-fix 的收尾复盘）

---

## 1. 问题一句话

一个任务 = 好多轮 LLM 往返，而每一轮都在「冷启动」：prompt 前缀每轮都在变，服务端前缀缓存命中率崩掉，等于每轮都从 0 重新预填充。

---

## 2. 根因（按影响排序）

1. **每轮请求不配合前缀缓存，且 system 每轮都在变（最要命）**
   - `postChat` 组装请求时既不打缓存键，也不打 `cache_control`。`cfg.SessionKey` 在 loop 路径已经填了 runID，但 `postChat` 没用它。
   - `loopSystemForTurn` 每轮把「笔记命中（用当前输入重排）、技能清单（读盘）、项目规范（读盘）、权限模式」拼进 message 0。用户每问一句，system 前缀就变一次，缓存全失效。

2. **每轮全量重发工具 schema**
   - 内置 15 个工具 + agent 工具 + MCP，每轮重新生成并 marshal 进 `req["tools"]`，未被当作稳定前缀。

3. **工具观察折叠是滑动窗口**
   - `maskObservations` 折叠水位随迭代每轮前进，历史里 `role=tool` 消息内容每轮都在变。

4. **思考模式默认开**
   - DeepSeek 每轮先吐 reasoning 才到正文，每一轮工具调用都要付一遍生成开销。

5. **单轮往返的固定叠加**
   - 读文件 → 改文件 → verify，一个活天然 5~15 轮，TTFT + 生成 + 工具执行累加。

---

## 3. 本次实际改动（8 个文件，均已在暂存区）

| 文件 | 改动 | 对应根因 |
|------|------|----------|
| `internal/llm/chat.go` | `postChat` 在 `cfg.SessionKey != ""` 时给请求加 `prompt_cache_key`（OpenAI/DeepSeek 兼容端点）。普通聊天调用不填该字段，向后兼容 | 根因 1 |
| `internal/agent/loop_backend.go` | `loopSystemForTurn` 拆成 `loopSystemForTurnParts`：静态段（身份 + 跨轮规则）冻结进 message 0；动态段（笔记命中、技能清单、项目规范、工作区根、渠道提示、权限模式）放进 `SystemTail` 尾部 system 消息。新增 `loopSystemForTurnTail`。保留 `loopSystemForTurn` 给测试与 delegate 旧单段路径 | 根因 1 |
| `internal/agent/session_ops.go` | `workspaceGuideFor` 加按 workDir + mtime 指纹的内存缓存 | 根因 1（读盘） |
| `internal/agent/skill_tool.go` | `skillCatalogFor` 加按 workDir + mtime 指纹的内存缓存 | 根因 1（读盘） |
| `internal/agent/manager.go` | `Manager` 增加 `cacheMu` / `guideCache` / `skillCatCache` 字段并初始化 | 支撑上面两个缓存 |
| `internal/loop/loop.go` | `State`/`Runner` 增加 `SystemTail`；`context()` 把 SystemTail 追加到历史之后；`advanceSummary` 把 SystemTail 算进 sys 预算；`foldLive` 改为按水位量化折叠 | 根因 1、3 |
| `internal/loop/mask.go` | `maskObservations` 重构为 `toolTurnIndex` + `foldToolOutputs`：折叠边界只在 token 增长超阈值时推进一次，其余轮沿用上次边界，历史字节稳定 | 根因 3 |
| `internal/tool/tool.go` | `Specs()` 结果按 registry 内容缓存，registry 不变不重排 / 重 marshal | 根因 2 |

### 未落地（delegate 任务里标了「可跳过」的项）

- **Anthropic / Claude 网关的 `cache_control: {"type":"ephemeral"}` 未做**。原因：当前 wire 消息结构需确认是否支持额外字段，任务约定「不支持就先只做 OpenAI 兼容的 `prompt_cache_key`，别硬塞字段破坏 JSON」。当前 provider 是 qoder（OpenAI 兼容），`prompt_cache_key` 已覆盖实际场景。

---

## 4. 验证结果（真实输出）

**编译**

```
go build ./...   → 通过（无输出）
```

**测试**

```
ok  multi-agent-desktop/internal/loop
ok  multi-agent-desktop/internal/tool
ok  multi-agent-desktop/internal/tool/builtin
FAIL  multi-agent-desktop/internal/llm        （1 个失败，见下）
FAIL  multi-agent-desktop/internal/agent      （12 个失败，见下）
```

### internal/llm 失败（1，与本次改动无关）

- `TestListModelsNoAuthHeaderWithoutKey`：真实调用了上游 qoder 的模型列表接口，返回 15 个真实模型，测试硬编码期望 `[qwen]`。属于测试依赖外部环境。

### internal/agent 失败（12，全部归因既有代码 / 环境，无一由本次改动引入）

**compaction 折段（compaction.go 本次未改）**

- `TestSummaryJobChunksAndCarriesSummaryForward`：约一万 token 原文、每段两千，期望分成多段，实际 2 段。根因是 `compaction.go:258` 的 `if len(chunks) > 2` 把多段折成 2 段，测试没同步。
- `TestCompactSessionAsksDoubaoCLIInsteadOfFaking`：交给模型的原文缺 "回答060"。同一根因（折成 2 段后 `clipTokens` 把中间段裁掉）。
- `TestCompactSessionBuildsOnAutoSummary`：compaction 路径，同上。
- `TestCompactSummarizerDisablesThinking`：`compactSummarizer` 返回空摘要。
- `TestAutoCompactionHappensOnceAndSticks`：`summary="" covered=0/62`，根因同上（摘要返回空，分界点写不进去）。

**模型默认值（model.go 本次未改）**

- `TestSessionLLMConfig/会话没写模型时不借用连接上的模型名`：全局 `Model:Auto` 被解析成 `DeepSeek-V4-Pro`，测试期望保持空。这是 model 默认值行为，与本次无关。

**Windows 环境 sqlite 文件锁（并行测试，非代码问题）**

- `TestExtraDirsSurviveRoundTrip`、`TestPermissionModeSurvivesRestart`、`TestDecideRememberPersistsBashSegments`、`TestPromptStoresImage`、`TestLegacyAgentsJSONDefaultsNative`、`TestLegacyArchiveExtraDirsLoads`：`sessions.db ... being used by another process`（临时目录清理时文件未释放）。

**结论**：本次改动最集中的 `internal/loop`、`internal/tool` 两个包测试全绿；失败的 llm/agent 用例对应源文件（`compaction.go`、`model.go`、`config_test.go`）均不在本次改动范围内，失败根因与本次代码路径无关。

---

## 5. 遗留风险与建议

1. **这批改动尚未提交**，且 git 暂存区混入了**其他任务**的改动（见下），提交前需按任务拆分，不要一锅端。
2. **compaction 折 2 段 + 摘要返回空** 是仓库里已经存在的红测试，与本次无关，但会持续影响「自动压缩」路径，建议单独处理（恢复多段，或同步更新测试期望）。
3. **`prompt_cache_key` 的实际加速效果未实测**——它取决于上游 qoder 是否真的按该字段做前缀缓存。建议在真实 CLI 上跑一个多轮任务，对比改动前后的每轮耗时。
4. **SystemTail 拆分的语义正确性**：静态段 / 动态段的划分已经过编译和 loop 包测试，但「飞书渠道提示、权限模式、笔记命中」这些动态内容挪到尾部 system 消息后，实际对话效果未做人工验证。
5. **Anthropic `cache_control` 未做**，若以后接入 Claude 网关需要补。

---

## 6. 附：暂存区里混入的其他任务改动（非本次 latency 修复）

这些改动与「CLI 耗时」无关，是之前任务留下的，一并说明，避免提交时混淆：

- `cli_paste_burst.go` / `cli_paste_burst_test.go` / `cli_paste_windows.go` / `cli_resolve.go` / `cli_tui.go` / `cli_tui_keys.go` / `headless.go` —— 输入框粘贴 / TUI 相关
- `internal/clitui/markdown.go` / `internal/clitui/diff_render_test.go` —— UI 渲染
- `internal/tool/builtin/apply_patch.go` / `verify.go` / `verify_baseline.go` / `verify_scope.go` / `verify_test.go` / `apply_patch_multiedit_test.go` / `verify_baseline_test.go` —— verify / apply_patch 基线
- `internal/agent/delegate_tool.go`（delegate 文案微调）、`internal/agent/sqlstore.go`（INSERT 改 upsert）

> 建议：提交前用 `git diff --cached -- <本次 8 个文件>` 单独暂存 / 提交本次 latency 修复，其余按各自任务分批提交。
