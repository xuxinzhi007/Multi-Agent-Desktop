# Coding CLI Latency (TTFT), Context Compaction UX, and Native Feishu Integration

> 2026-11-30. Primary sources: official documentation, engineering postmortems, protocol specifications, and source files from **Claude Code** (`code.claude.com/docs`, `platform.claude.com/docs`), **OpenAI & Codex CLI** (`developers.openai.com`, `openai/codex`), **Google Gemini CLI** (`google-gemini/gemini-cli`), **OpenCode** (`anomalyco/opencode`), **Charm Bubble Tea** (`charmbracelet/bubbletea`), **MCP Authorization Spec** (`modelcontextprotocol.io`), and **Feishu/Lark OpenAPI MCP** (`larksuite/lark-openapi-mcp`), audited directly against `multi-agent-desktop` at `HEAD`.

## Executive Conclusion

1. **TTFT & Prompt Cache Stability**: Every major coding CLI treats **prefix byte-stability** (`tools → system → messages`) as its #1 latency invariant. In `multi-agent-desktop`, **four concrete cache/latency bugs** currently inflate TTFT on nearly every turn:
   - `tool.Registry.Specs()` (`internal/tool/tool.go:228-240`) iterates a Go `map[string]Tool` on every turn, **randomizing `tools` array order on every LLM request** and invalidating 100% of upstream KV caches (`tools`, `system`, and `messages`).
   - `loopSystemForTurn` (`internal/agent/loop_backend.go:606-635`) injects prompt-dependent `knowledge.View(..., text, 1600)` and fresh disk reads (`skillCatalogFor`, `LoadWorkspaceGuide`) into `Runner.System` per user turn, mutating the `system` prefix across turns.
   - `maskObservations` (`internal/loop/mask.go:50-78`) shifts its sliding `MaskWindowTurns = 5` cutoff by **one turn on every tool iteration**, mutating an older `role=tool` message mid-prefix on every step instead of batch-pruning at a watermark.
   - `ChatModel.postChat` (`internal/llm/chat.go:290-340`) neither sends `prompt_cache_key` (despite `cfg.SessionKey` already being populated at `loop_backend.go:291`) nor places `cache_control: {"type": "ephemeral"}` breakpoints for Claude/compatible gateways, and loads 100% of MCP + builtin tool schemas eagerly on every turn.
2. **Compaction Tail Retention & Bounded Single-Pass Summarization**:
   - **Why post-compact prompts stay at 330 KB / 100k+ tokens**: `llm.TailStart` (`internal/llm/compact.go:180-200`) unconditionally retains `groups[len(groups)-1]` (`if start != len(groups)`), so a single multi-tool turn or giant tool output batch of 330 KB (~100k tokens) is kept raw; `advanceSummary` (`internal/loop/loop.go:653,764`) sets `tailPercent = 40` (retaining up to **60k tokens** on 200k models and **300k tokens** on 1M Gemini models); and `CompactSession` (`internal/agent/session_ops.go:231-253`) copies `live[cut:]` without capping tool outputs inside the kept tail. Across Codex (`COMPACT_USER_MESSAGE_MAX_TOKENS = 20_000`), OpenCode (`keep = 15_000`, `MAX_PRESERVE_RECENT_TOKENS = 8_000–15_000`), and Claude Code (summary + top 5 recent files capped at 5k tokens each → ~15–20k post-compact total), **retained tails are hard-capped at 10k–20k tokens**, with oversized tool outputs inside the tail truncated/offloaded to disk.
   - **Why huge transcripts trigger 15 serial LLM calls**: `summaryJob.run` (`internal/agent/compaction.go:193-235`) packs `dropped` into `chunkTokens` slices (16k–60k tokens) and executes `for i, chunk := range chunks` **serially via non-streaming `model.Turn`**. Peer CLIs (Claude Code, Codex, Gemini CLI, OpenCode `dev`) use **1 single-pass LLM call** (or at most 2 bounded passes), either reusing the warm prompt-cache prefix `[tools][system][history][summarize_prompt]` or applying progressive oldest-first transcript level compression (`flattenAndDropOldest` in OpenCode; `truncateHistoryToBudget` in Gemini CLI) so the entire summary input always fits in **≤1–2 calls**.
   - **Visible TUI Progress UX**: Replace static `m.prepHint` + blocking `CompactSession` (`cli_commands.go:466-495`) with a channel-relayed Bubble Tea subscription (`CompactProgress` callback + `TurnStream`) showing phase transitions (`扫描历史 → 生成摘要 (1/1) → 流式字数 + 计时 → 压缩前后 token 对比`), `Esc`/`Ctrl+C` context cancellation without mutating `a.Messages`, and atomic backup + SQLite checkpoint persistence.
3. **Native First-Party Feishu Tools vs External Stdio MCP**:
   - The MCP Authorization Specification (`2026-07-28`) explicitly states stdio MCP servers **should not** run HTTP OAuth flows and mandates refresh-token rotation for public clients. External `feishu-mcp` / `lark-openapi-mcp` (`preset.default` = 19 tools; full = 31+ tools) incurs Python/`uv` cold-start latency, 3k–15k per-turn schema tokens, cross-process single-use `refresh_token` race conditions (`20037`/`20064`), and bypasses fine-grained preview cards.
   - Shipping **6 consolidated Go native tools** (`feishu_status`, `feishu_list_chats`, `feishu_read_messages`, `feishu_send_message`, `feishu_read_doc`, `feishu_edit_doc`) backed by `/feishu login` (RFC 8628 device flow with adaptive scope negotiation), **cross-process `flock` around `~/.feishu-mcp/credentials.json` + `config.json`** (`read-before-refresh + atomic write`), automatic `@姓名 → <at user_id="ou_...">` resolution, and `internal/approval` `Previewer` gating on the 2 write tools matches Anthropic, Codex, and MCP best practices while fitting `agent.Manager` cleanly.

---

## 1. Model Call Latency & TTFT Optimization in Coding CLIs

### 1.1 Prompt Cache Prefix Hierarchy & Byte-Stability Across Turns

Both Anthropic and OpenAI cache **exact cumulative KV-tensor prefixes** from byte 0 of the rendered prompt; any mutation at an early layer invalidates every token after it.

| Provider / CLI | Exact Prefix Evaluation Order | Minimum Cacheable Prefix & Routing | Primary Source |
| :--- | :--- | :--- | :--- |
| **Anthropic API & Claude Code** | `tools` → `system` → `messages` (cumulative hash at `cache_control` breakpoints; 20-block backward lookback) | 1,024–4,096 tokens depending on model; `5m` default TTL (`1h` on subscription main thread via `promptCacheTtl`) | [Anthropic Tool Use Caching](https://platform.claude.com/docs/en/agents-and-tools/tool-use/tool-use-with-prompt-caching), [Claude Code Prompt Caching](https://code.claude.com/docs/en/prompt-caching) |
| **OpenAI API & Codex CLI** | `model` + `tools` (names, descriptions, schemas, **ordering**, `parallel_tool_calls`) → `instructions`/`developer` → `input`/`messages` | ≥1,024 tokens; `prompt_cache_key` routes sticky prefix affinity across turns and subagents | [OpenAI Prompt Caching](https://developers.openai.com/api/docs/guides/prompt-caching), [`codex-rs/core/src/client.rs`](https://github.com/openai/codex/blob/178c3d30/codex-rs/core/src/client.rs), [Commit `4aa950d`](https://github.com/openai/codex/commit/4aa950d456c6c90174d3269d7eaab4a2823e5889) |

Key architectural patterns used by Claude Code and Codex CLI to keep cache hit rates at **96–99%** after turn 1:

- **Never mutate `system` or `tools` mid-session**:
  - In [How Claude Code uses prompt caching](https://code.claude.com/docs/en/prompt-caching), Claude Code freezes its system prompt and startup `CLAUDE.md` in memory for the session. Mid-session edits to `CLAUDE.md`, switching permission modes (`ask` ↔ `auto` ↔ `plan`), changing `/output-style`, or invoking `/skills` **do not rewrite the system prompt or remove tool definitions**; instead, mode transitions, skills, and file-change notices are **appended as conversation messages** at the tail so the entire prefix stays warm.
  - Scoped permission rules (e.g., `Bash(rm *)` or `readonly`/`plan` enforcement) are checked **at tool invocation time**, not by deleting/re-adding schemas in `tools` per turn ([Claude Code Prompt Caching — Denying an entire tool](https://code.claude.com/docs/en/prompt-caching)).
  - In Anthropic's [April 23, 2026 Claude Code Postmortem](https://www.anthropic.com/research/april-23-postmortem), continuously stripping prior `thinking` blocks on every turn after an idle threshold not only caused agent amnesia, it **destroyed prompt cache hits on every subsequent turn** because earlier assistant messages kept changing shape.
- **Session-scoped `prompt_cache_key` parity**:
  - Codex CLI sets `prompt_cache_key` from the session ID (`codex-rs/core/src/client.rs`, [Commit `4aa950d` #33035](https://github.com/openai/codex/commit/4aa950d456c6c90174d3269d7eaab4a2823e5889)) so root turns, retries, subagents, and remote `/responses/compact` ([PR #21249](https://github.com/openai/codex/pull/21249)) route to the same sticky KV cache shard. Conversely, [Codex Issue #37305](https://github.com/openai/codex/issues/37305) demonstrated that omitting `tools` on a local compaction call caused a 100% cache miss on a 235k-token window (+70% uncached token billing).

#### Findings in `multi-agent-desktop` (High-Impact Bugs)

1. **Randomized `tools` order on every turn (`internal/tool/tool.go:228-240`)**:
   `Registry.tools` is a `map[string]Tool` (`internal/tool/tool.go:127`). `Runner.turn` (`internal/loop/loop.go:785`) calls `r.specs()` → `Registry.Specs()` on **every iteration**, iterating `for _, t := range r.tools` without sorting by `Name()`. Go intentionally randomizes map iteration order, so `req["tools"]` in `ChatModel.postChat` (`internal/llm/chat.go:315`) changes byte order on virtually every call—**invalidating 100% of prompt caches from token 0** across OpenAI, Claude, DeepSeek, Qoder, and Volcengine Doubao.
   - *Fix*: Sort `out` by `Spec.Name` (or maintain an insertion-ordered slice with builtin tools first, followed by sorted plugin/MCP tools) in `Registry.Specs()`.
2. **Per-turn `Runner.System` mutation (`internal/agent/loop_backend.go:606-635`)**:
   While `loopSystemPromptStatic` (`loop_backend.go:639`) is cleanly frozen, `loopSystemForTurn` concatenates `m.knowledge.View(a.ID, role, knowledgeIDs, text, 1600)` (which re-ranks notes using `text`, the current user prompt!) and `permissionModePrompt(mode)` directly into `Runner.System` (`role: "system"` message 0). Changing `text` or toggling `/mode` (`plan` ↔ `ask` ↔ `auto`) rewrites message 0 and invalidates the entire cached history across user turns.
   - *Fix*: Keep `Runner.System` strictly session-static (identity + static rules + startup `AGENTS.md`/`CLAUDE.md` + workspace root); deliver per-turn `knowledge.View` hits and mid-session `/mode` switches as tail messages or post-history reminders.
3. **Sliding 1-by-1 observation masking (`internal/loop/mask.go:50-78`)**:
   `maskObservations(live, MaskWindowTurns=5, r.ObservDir)` moves `cutoff := turnIndex[len(turnIndex)-5]` forward by **1 tool batch on every tool iteration**. Iteration $k$ mutates tool batch $k-5$ in the middle of the message prefix, forcing the provider to recompute KV tensors for the last 5 tool batches on **every single iteration**.
   - *Fix*: Use **stepped/watermark batch masking** (matching Claude Code's batch image eviction and OpenCode's `PRUNE_PROTECT = 40_000` / `PRUNE_MINIMUM = 20_000` in `packages/opencode/src/session/compaction.ts`): advance the mask watermark in quantized steps (e.g., only when unmasked older tool outputs exceed 20k tokens, advancing up to `len(turnIndex)-5` at once and pinning that index in `loop.State` so the next 8–15 iterations are pure append-only cache hits).
4. **Unused `cfg.SessionKey` & missing `cache_control` (`internal/llm/chat.go:290-340`)**:
   `prepareNativeLoop` sets `cfg.SessionKey = runID` (`loop_backend.go:291`), which `qoder.go:354` uses, but `ChatModel.postChat` (`chat.go:290`) drops it. Adding `prompt_cache_key: c.cfg.SessionKey` for OpenAI-compatible endpoints that support it, and explicit `cache_control: {"type": "ephemeral"}` on the last tool + system block + last penultimate turn when speaking Anthropic/Claude compatible gateways, unlocks full prefix hits.

### 1.2 Lazy / On-Demand Tool Loading vs Eager Schema Stuffing

In [Introducing advanced tool use on the Claude Developer Platform](https://www.anthropic.com/research/advanced-tool-use) and [Scale to many tools with tool search](https://code.claude.com/docs/en/agent-sdk/tool-search), Anthropic published empirical measurements from production coding agents:

- **Token & TTFT cost of eager schemas**: A 5-server MCP setup (GitHub 35 tools ~26K tok, Slack 11 tools ~21K tok, Sentry 5 tools ~3K tok, Grafana 5 tools ~3K tok, Splunk 2 tools ~2K tok) consumes **~55,000 tokens before turn 1 begins** (and up to 134K tokens with Jira/enterprise MCPs). Tool selection accuracy also degrades above **30–50 concurrent tools**.
- **On-demand `ToolSearch` / `defer_loading: true`**:
  - Claude Code enables `ENABLE_TOOL_SEARCH` by default (with `auto:10` threshold mode activating deferral whenever deferrable schemas exceed 10% of context window).
  - Core coding primitives (`read_file`, `edit_file`, `bash`, `grep`, `glob`, etc.) stay always-loaded (`defer_loading: false`), while external MCP tools are withheld behind a ~500-token catalog + `tool_search` tool that expands 3–5 matching schemas on demand.
  - Result: **85% reduction in upfront tool tokens** (~77K → ~8.7K) and **higher tool-call accuracy** (Opus 4: 49% → 74%; Opus 4.5: 79.5% → 88.1%).
  - Crucially, deferred MCP servers connecting or disconnecting mid-session **do not mutate the initial `tools` array**, preserving the prompt cache ([Claude Code Prompt Caching — Connecting or removing an MCP server](https://code.claude.com/docs/en/prompt-caching)).
- **Non-blocking MCP startup & discovery cache**:
  - Claude Code waits at most **2 seconds** on turn 1 for non-pinned MCP servers ([Agent SDK MCP docs](https://code.claude.com/docs/en/agent-sdk/mcp)) and caches remote MCP tool manifests across sessions (`cached 2h ago · connects on first use`, [Claude Code MCP docs](https://code.claude.com/docs/en/mcp)).
  - `multi-agent-desktop` already avoids blocking turn 1 on `StartAll` (`internal/mcp/manager.go:159`), **but** if an MCP server finishes starting between turn 1 and turn 2, `m.MCP().Register(reg)` (`loop_backend.go:192`) injects all of its schemas into `tools` on turn 2, invalidating turn 1's cache, and stuffs every external MCP schema on every turn even when unused.

### 1.3 Lazy Workspace / Repo Map / Git Status Collection

Synchronous filesystem walks or subprocess spawns (`git status`, `git diff`, AST walks, HTTP probes) on the UI or pre-request hot path stall TTFT before the HTTP request even leaves the process:

- **Claude Code**: Takes a lightweight startup git branch/status snapshot once at session start (not before every turn—re-running `git status` every turn would also mutate the prefix and bust the prompt cache, per [Claude Code Prompt Caching — Cache scope](https://code.claude.com/docs/en/prompt-caching) & [Context Window](https://code.claude.com/docs/en/context-window)), and only refreshes it after `/compact`. Subdirectory `CLAUDE.md` and `paths:` rules load lazily only when `Read`/`Edit` touches matching paths.
- **Aider & `multi-agent-desktop` `RepoMap`**: `internal/tool/builtin/repo_map.go:106` correctly implements `repo_map` as an **on-demand tool** (`Execute` walks up to `repoMapMaxFiles = 400` in ~10–40ms only when the model calls `repo_map`, not before every turn), and `builtin.Changeset` (`loop_backend.go:174`) defers `SessionWorkspaceChanges` (`git status`/`diff`) inside a `Snapshot` closure.
- **Remaining synchronous hot-path I/O in `multi-agent-desktop` to eliminate**:
  1. `cliModel.currentBannerInfo()` (`cli_tui_status.go:187`) runs a synchronous TCP/HTTP `probeLocalEndpoint(cfg.BaseURL, 40*time.Millisecond)` inside `View()`/banner rendering when `llamacpp` or `ollama` is selected—move health probing to an async `tea.Cmd` on startup/model switch.
  2. `prepareNativeLoop` → `loopSystemForTurn` (`loop_backend.go:615-620`) and `EstimateContextUsage` (`session_ops.go:83-85`) re-read `AGENTS.md`/`CLAUDE.md` from disk (`LoadWorkspaceGuide`) and re-scan skill directories (`ListSkillsFor(workDir)`) synchronously on every prompt and every `refreshContextStats()`. Cache both per `workDir` in memory (invalidate on `/skills reload`, `/compact`, or `/new`, matching Claude Code).

### 1.4 Thinking Effort Defaults & Live Streaming of Thinking Deltas

Staring at a static spinner for 15–45 seconds while a reasoning model generates 4,000 hidden reasoning tokens makes a fast model *feel* hung:

- **Effort defaults & controls**:
  - **Claude Code** ([Model configuration](https://code.claude.com/docs/en/model-config), [Environment variables](https://code.claude.com/docs/en/env-vars)): Enables adaptive thinking by default, exposes `/effort [low|medium|high|xhigh|max|auto]` and `Option+T` / `Ctrl+O` (toggle collapsed vs verbose italic reasoning), and uses `effort: low` or `Thinking: off` on utility/subagent/compaction calls (`multi-agent-desktop` already sets `cfg.Thinking = "off"` in `compaction.go:133,384`—keep this!).
  - **Codex CLI** (`codex-rs/tui/src/chatwidget/streaming.rs:1-60`): Streams `ReasoningSummaryTextDelta` / `ReasoningTextDelta` live; even when raw reasoning is collapsed, `on_agent_reasoning_delta` extracts the latest Markdown `**bold**` step title from `reasoning_buffer` and updates the live shimmer status header (e.g., `Planning file edits…` → `Checking compaction tests…`) so the user sees continuous semantic progress within 300–800ms of request start.
  - **SSE idle & gateway buffering** ([Claude Code Gateway Guide](https://code.claude.com/docs/en/llm-gateway-protocol)): Always stream (`stream: true`) and process SSE chunks unbuffered line-by-line, honoring SSE keepalive comments (`: ping`) during long thinking pauses.
- **Gaps in `multi-agent-desktop` (`internal/llm/chat.go:400-460`, `cli_tui_status.go:42`)**:
  - `readToolStream` (`chat.go:422`) only reads OpenAI-style `delta.reasoning_content` (used by DeepSeek/Ark/vLLM). Providers emitting Anthropic/OpenRouter `delta.thinking` / `reasoning` or OpenAI `reasoning_text` fields, or `<think>...</think>` inline tags (common in local `ollama`/`llamacpp` Qwen3/DeepSeek-R1), produce **zero `Delta.Reasoning` events** until text starts, leaving `cli_tui_status.go:42` stuck on static `"正在思考与推理…"`.
  - In `cli_tui_status.go:42`, when `rt.KindThoughtDelta` arrives and thinking is collapsed (`!m.expandThink`), updating the activity line with a live rune/token counter + latest summary phrase (`正在思考 (1.2k 字 · 分析 TailStart 边界)…`) eliminates the "frozen spinner" perception immediately.

---

## 2. Context Compaction Architecture & Visible Progress UX in TUI

### 2.1 Cross-CLI Compaction Architecture Comparison

| Dimension | Claude Code (`/compact`) | OpenAI Codex CLI (`codex-rs`) | Google Gemini CLI (`/compress`) | OpenCode (`dev` `compaction.ts`) | `multi-agent-desktop` (Current) |
| :--- | :--- | :--- | :--- | :--- | :--- |
| **Auto Trigger** | Near auto-compact window (~90–95%; 200k on 200k models, ~967k on 1M; `CLAUDE_AUTOCOMPACT_PCT_OVERRIDE`) | Context threshold / `ContextWindowExceeded` (`compact.rs`) | `0.5 * tokenLimit(model)` (`DEFAULT_COMPRESSION_TOKEN_THRESHOLD = 0.5`) | `window - max(15%, 16k)` (`RESERVE_SHARE = 0.15`, `RESERVE_MIN = 16_000`) | `75%` of `ContextLimit` (`70%` if `<32k`, `loop.go:647`) |
| **Post-Compact Tail Kept** | Summary (~1.5–3k tok) + **≤5 recently modified files** (≤5k tok each; >5k becomes path ref) + invoked skills (≤25k cap) → **~15–20k tok total** | Pinned items + **≤20,000 tokens** of recent user messages (`COMPACT_USER_MESSAGE_MAX_TOKENS = 20_000`) + summary | `COMPRESSION_PRESERVE_THRESHOLD = 0.3` **after** Reverse Token Budget caps all tool outputs at `50_000` tok (`truncateHistoryToBudget`) | **`keep = 15_000` tokens** (`MIN=2k..MAX=8k–15k`); newest message > `keep` is **summarized, not kept raw** (`compaction.ts:1064`) | Manual: `clamp(window/10, 1k, 8k)` **but last group is uncapped** (`compact.go:189` → **330 KB / 100k+ tok leak!**); Auto: `40%` of budget (**60k–300k tok!**) |
| **LLM Calls per Compact** | **1 call** (`[system][tools][history][summarize]` reusing warm prompt cache) | **1 call** (remote `/responses/compact` with `prompt_cache_key` + `tools`, or 1 local stream call trimming oldest on overflow) | **1–2 calls** (`<state_snapshot>` generator + 1 probe verification turn; never chunk-looped) | **1 streaming call** (warm-cache full prefix first; fallback `flattenAndDropOldest` 5-level progressive clip + `SHRINK_STEPS` in 1 call) | **1 to 15+ serial blocking calls** (`summaryJob.run` chunks by `window/2` ≤ 40k–60k tok, `compaction.go:202`) |
| **Background Precompute** | Idle compaction (`idleCompaction` on 1h TTL) | Inline pre/post-turn & server-side `/responses/compact` | Pre-turn check + byte-threshold collapse (`256 KB`) | **Yes**: starts `60,000` tok before ceiling while cache is warm (`PRECOMPUTE_LEAD`), swaps in 0ms | None |
| **Inflation Guard** | Replaces entire message history | Hard `20,000`-token truncation on retained items | Rejects if `newTokenCount > originalTokenCount` (`COMPRESSION_FAILED_INFLATED_TOKEN_COUNT`) | `tailTokens <= tailLimit` & `keep = 15_000` strict bound | None (`After` only checks message count, not token count) |

*(Primary sources: [Claude Code Context Window](https://code.claude.com/docs/en/context-window), [Claude Code Prompt Caching](https://code.claude.com/docs/en/prompt-caching), [`codex-rs/core/src/compact.rs:76,366-376,734-858`](https://github.com/openai/codex/blob/main/codex-rs/core/src/compact.rs), [`gemini-cli/.../chatCompressionService.ts:52,374-378,469-625,718-880`](https://github.com/google-gemini/gemini-cli/blob/main/packages/core/src/context/chatCompressionService.ts), [`opencode/.../compaction.ts:131-175,273,495-866,1057-1128`](https://github.com/anomalyco/opencode/blob/dev/packages/core/src/session/compaction.ts).)*

### 2.2 Root Cause #1: Why `multi-agent-desktop` Retains 330 KB / 100k+ Tokens After Compaction

Tracing `internal/llm/compact.go`, `internal/agent/session_ops.go`, and `internal/loop/loop.go` reveals **three compounding causes**:

1. **Unconditional retention of `groups[len(groups)-1]` in `llm.TailStart` (`internal/llm/compact.go:180-200`)**:
   ```go
   for i := len(groups) - 1; i >= 0; i-- {
       cost := estMessages(groups[i])
       if start != len(groups) && used+cost > tailBudget {
           break
       }
       used += cost
       start = i
   }
   ```
   `groupTurns` (`compact.go:210-224`) groups an `assistant` message and its `role=tool` results. Wait: in a long coding turn where an assistant message has parallel/batched tool outputs, or when `live` has only 2 groups and the final group contains 330 KB (~100k tokens) of `read_file`/`grep`/`bash` output, `start == len(groups)` on the first iteration (`i = len(groups)-1`), so `start != len(groups)` is **false**! `TailStart` unconditionally keeps that entire 330 KB group verbatim (or returns `cut == 0` when `len(groups) <= 1`).
2. **Unmasked & untruncated tool payloads in `CompactSession` (`internal/agent/session_ops.go:231-253`)**:
   Manual `/compact` slices `compacted = [summaryMsg, live[cut:]...]` directly from raw `a.Messages` **without** applying a Reverse Token Budget (unlike Gemini CLI's `truncateHistoryToBudget`, which caps total tool response tokens across the retained tail and offloads oversized outputs to disk). Even across 3–4 kept tool groups, unmasked `a.Messages` can hold tens of kilobytes per tool call, and `EstimateContextUsage` (`session_ops.go:138`) sums raw `llm.EstMessages(live)`.
3. **`tailPercent = 40` scales linearly with huge windows in auto-compact (`internal/loop/loop.go:653,764`)**:
   On a 200k Claude/GPT-5 window (`budget = 150k`), `room * 40 / 100` retains **~60,000 tokens**; on a 1M Gemini window (`budget = 750k`), it retains **~300,000 tokens**!
   - **Industry consensus**: Both Codex (`COMPACT_USER_MESSAGE_MAX_TOKENS = 20_000`), OpenCode (`keep = 15_000`, `MAX_PRESERVE_RECENT_TOKENS = 8_000–15_000`), and Pi (`keepRecentTokens = 20_000`) enforce an **absolute token ceiling (12k–20k tokens)** on retained verbatim tail regardless of whether the model window is 128k or 1M, and **summarize or offload to `ObservDir` any single oversized exchange/tool output that exceeds `keep`** (`opencode/.../compaction.ts:1064`: *"A newest message larger than `keep` on its own is summarized with the rest"*).

### 2.3 Root Cause #2: Why Huge Transcripts Trigger 15 Serial LLM Calls (and How to Bound to 1 Pass)

In `internal/agent/compaction.go:168-235`:
- `newSummaryJob` sets `chunkTokens = clamp(window/2, 1500, 60000)` (`40000` for `DoubaoCLIProvider`, `16384` when `window` defaults to `32768`, `4096` on local `8192`).
- `renderTranscript` (`compaction.go:241-299`) keeps up to `6,000` runes per text message + `1,500` runes per tool input + `2,500` runes per tool output across hundreds of messages. On a 400-message debugging session (~600k raw chars), `packTranscript` emits **10–15 chunks**, and `summaryJob.run` runs `for i, chunk := range chunks` **serially**, blocking 15–30s per chunk (3–7 minutes total) while repeatedly rewriting and re-clipping the summary (`lossy telephone game`).

**How Claude Code, Codex, Gemini CLI, and OpenCode solve this in 1 Pass (≤2 Calls Hard Cap)**:

1. **Primary Fast Path — Warm-Cache Single-Pass Compaction** (Claude Code & OpenCode `summarize`):
   When the session's current prompt is still within the model's context window (the common case for `/compact` and pre-ceiling auto-compact at 75–85% of window), send **1 streaming request** that reuses the session's exact warm prefix (`[tools][system][live_messages_before_tail]`) plus a final `user` summarization prompt. Because `tools + system + messages` hit the upstream KV cache, prefill of 150k tokens takes **~1–2 seconds** instead of re-prefilling uncached text chunks!
2. **Overflow / Huge-Transcript Path — Multi-Level Progressive Clipping into a Single Budget (`flattenAndDropOldest`, OpenCode `compaction.ts:148-153,745-813`)**:
   When the transcript exceeds the single-call input budget (e.g., `min(window - 20_000, 120_000)` tokens, or `40_000` tokens for `DoubaoCLIProvider` stdin cap), **do not split into 15 chunks**. Instead, group `dropped` into chronological exchanges and progressively degrade **oldest exchanges first** across 4 deterministic levels until total tokens ≤ single-call `inputBudget`:
   - **Level 0**: Full exchange (`renderTranscript` default: user/assistant 6,000 runes, tool output 2,500 runes).
   - **Level 1 (`OUTPUTS_CLIPPED`)**: Clip tool outputs in older exchanges to 600 runes (head 400 + tail 200, preserving file header and error tail).
   - **Level 2 (`OUTPUTS_REMOVED`)**: Replace older tool outputs with `[tool result omitted: N lines]` and clip tool inputs to 300 runes (preserving file paths and commands!).
   - **Level 3 (`USER_AND_DECISIONS_ONLY`)**: Keep user messages + assistant final text (clipped to 800 runes) + list of touched file paths/tool names.
   - **Level 4 (`OMITTED` marker)**: Collapse oldest exchanges beyond budget into `[N older exchanges omitted; backed up to <path>]`, **never omitting user constraint messages or the newest exchange**.
   - If the upstream still returns `IsContextOverflow`, retry once at `0.7x` then `0.5x` (`SHRINK_STEPS`), bounding worst-case LLM calls to **1 call (99% of cases) or 2 calls max (hard cap)** instead of 15!

### 2.4 Visible TUI Progress UX, Non-Blocking Cancellation, and Checkpoint Persistence

In `cli_commands.go:466-536` and `internal/agent/compaction.go:66-76`:
- `chatCompleter` calls non-streaming `model.Turn(...)` (`compaction.go:68`), so zero tokens arrive until completion.
- `startCompact` sets static `m.prepHint = "正在让模型把较早的对话写成摘要（Esc 取消，历史不会丢）…"` and returns a single `tea.Cmd` blocking on `mgr.CompactSession(ctx, id, arg)`.
- `CompactResult` (`session_ops.go:187-193`) lacks `BeforeTokens` and `AfterTokens`, only showing message counts (`%d 条消息 → 摘要 1 份 + 最近 %d 条原文`).

**Recommended Bubble Tea v1 Progress & Cancellation Architecture** (grounded in Charm's channel-relay pattern, [`bubbletea` Issue #1135](https://github.com/charmbracelet/bubbletea/issues/1135) & [`examples/send-msg`](https://github.com/charmbracelet/bubbletea/blob/main/examples/send-msg/main.go), avoiding `Program.Send` quit deadlocks from [Discussion #294](https://github.com/charmbracelet/bubbletea/discussions/294)):

1. **Streaming `completer` + Structured `CompactProgress` Callback**:
   - Upgrade `chatCompleter` to check `if sm, ok := model.(loop.StreamModel)` and call `sm.TurnStream(ctx, msgs, specs, onDelta)`, forwarding `Delta.Text` and `Delta.Reasoning` rune counts to an optional `onProgress func(CompactProgress)` on `CompactOptions`.
   - Phases emitted by `CompactSession` (and `Runner.advanceSummary` via `loop.Event` `Kind: "compact.progress"`):
     1. `PhaseScan`: `"扫描历史 (184 条消息 · 约 142.5k tok → 保留尾部 14.2k tok)…"`
     2. `PhaseSummarize`: `"生成接续摘要 (第 1/1 段 · 已流式生成 680 字)…"` (or `(第 1/2 段)` if chunked/retried) + live 1-line preview of the latest `## 小标题` being written (mirroring Codex TUI's `extract_first_bold` header in `streaming.rs:23`)
     3. `PhasePersist`: `"正在备份原文并写入检查点…"`
     4. `Done`: `"✓ 已压缩上下文：184 条 → 摘要 + 12 条原文 · 142.5k → 16.8k tok (-88%，窗口 13%，用时 6.4s)"`
2. **Channel-Relay `tea.Cmd` + Tick Timer + `Esc` / `Ctrl+C` Safety**:
   - `startCompact` creates `progressCh := make(chan tea.Msg, 32)` and launches a goroutine running `CompactSessionWithProgress(ctx, ...)`, closing `progressCh` after sending `cliCompactDoneMsg`. A `waitCompactMsg(progressCh) tea.Cmd` reads one `tea.Msg` and re-subscribes until `cliCompactDoneMsg`—100% pure Elm Architecture with zero `tea.Program` pointer coupling and zero quit deadlocks.
   - `m.spin` tick (`cli_tui.go` existing 100ms/120ms tick when `m.busy`) updates the right-hand elapsed timer (`humanDuration(elapsed) · Esc 取消`) continuously even during prefill TTFT.
   - Pressing `Esc` (`cli_tui_keys.go:166`) calls `m.compactCancel()`, cancelling `ctx` inside `TurnStream` / `doubaoRun` immediately. Because `CompactSession` (`session_ops.go:258-268`) only acquires `a.mu.Lock()`, verifies `len(a.Messages) == len(msgs)`, writes `backupTranscript`, updates `a.Messages`, and calls `m.saveNow()` **after** `job.run` succeeds, cancellation guarantees zero partial mutation.
   - For **automatic in-loop compaction** (`internal/loop/loop.go:779-782`), immediately call `r.checkpoint(runCtx, st)` and `r.Sync(st.Messages)` right after `st.Summary` and `st.SummaryCovered` advance so a crash or `Esc` during the subsequent model turn never loses the freshly paid-for summary! (Currently `advanceSummary` updates `st.Summary` in memory at line 779 before `r.turn`, without checkpointing until *after* `r.turn` finishes!)

---

## 3. Native IM / External Workspace Tool Integration (Feishu) in Coding CLIs

### 3.1 Built-in First-Party Integration vs External Stdio MCP Subprocesses

| Architectural Concern | External Stdio MCP (`python -m feishu_mcp` / `npx lark-mcp`) | Native Go Built-in (`internal/feishu` + `feishutool`) | Primary Source / Evidence |
| :--- | :--- | :--- | :--- |
| **Cold Start & Packaging** | Spawns Node/Python/`uv` subprocess; first `uv` install can stall 10–30s; breaks single Go binary distribution | **0 ms** in-process registration; zero external runtime dependencies; works identically in Desktop GUI, interactive TUI, and `-p` headless | `internal/mcp/manager.go:25-27`, `cli-host-2026-11-27.md` |
| **OAuth Transport Fit** | **Anti-pattern per MCP Spec**: *"Implementations using an STDIO transport SHOULD NOT follow this specification, and instead retrieve credentials from the environment"* | Native `/feishu login` (CLI) and Settings button (GUI) share one OAuth Device Flow (`RFC 8628`) + unified credential store | [MCP Authorization Spec (2026-07-28)](https://modelcontextprotocol.io/specification/2026-07-28/basic/authorization) |
| **Schema Token Footprint** | `lark-openapi-mcp` `preset.default` = **19 tools** (~6k–10k tok); all presets = **31+ tools**; existing `user-feishu` MCP = **11 fragmented doc/chat tools** | **6 consolidated task-oriented tools** (~1.1k–1.4k tok total), saving **75–85% schema tokens** every turn | [`lark-openapi-mcp` `presets.md`](https://github.com/larksuite/lark-openapi-mcp/blob/main/docs/reference/tool-presets/presets.md), [Anthropic Writing Tools for Agents](https://www.anthropic.com/research/writing-tools-for-agents) |
| **Single-Use Refresh Token Safety** | Separate Python/Node MCP process + Go Desktop process race on `~/.feishu-mcp/credentials.json`, burning rotating `refresh_token` (`20037`/`20064`) | Cross-process `flock` (`credentials.json.lock`) + reload-before-refresh + atomic temp-file rename across `config.json` and `~/.feishu-mcp/credentials.json` | [MCP Security Considerations](https://modelcontextprotocol.io/specification/2026-07-28/basic/authorization/security-considerations), [`lark-openapi-mcp` #37](https://github.com/larksuite/lark-openapi-mcp/issues/37), `internal/feishu/cred.go:95-118` |
| **Approval Gating & Subagent Safety** | Generic opaque MCP JSON args; cannot implement Go `tool.Previewer` or `ConcurrencySaver` cleanly | Read tools (`Writes()=false`, `ConcurrencySafe()=true`) work in `readonly`/`plan`/`delegate(read)`; write tools (`Writes()=true`) render rich recipient/diff `Preview` cards | `internal/tool/tool.go:68-80,109-119`, `internal/approval/approval.go` |

### 3.2 OAuth Login UX (`/feishu login` vs Loopback) & Adaptive Scope Negotiation

Comparing Codex CLI (`codex-rs/cli/src/mcp_cmd.rs`, [PR #7751](https://github.com/openai/codex/pull/7751)), Claude Code (`/mcp` OAuth panel in [`code.claude.com/docs/en/mcp`](https://code.claude.com/docs/en/mcp)), and Feishu Open Platform OAuth v2 (`accounts.feishu.cn/oauth/v1/device_authorization` + `open.feishu.cn/open-apis/authen/v2/oauth/token`):

1. **Why RFC 8628 Device Authorization Flow is superior to localhost loopback for Feishu CLI**:
   - Loopback (`http://127.0.0.1:<port>/callback`) requires every enterprise admin who creates a self-built Feishu app to pre-register exact localhost redirect URIs in the Feishu Developer Console, and breaks over SSH/headless sessions.
   - Feishu's Device Flow (`internal/feishu/device.go:45-168`) requires **zero redirect URI configuration**, prints `verification_uri_complete` + `user_code` in TUI, opens the system browser when local, and works identically over SSH or inside the Bubble Tea TUI via an async background `tea.Cmd` (`/feishu login`).
2. **Always include `offline_access` + Adaptive Scope Fallback**:
   - As verified in [`larksuite/lark-openapi-mcp` Issue #37](https://github.com/larksuite/lark-openapi-mcp/issues/37), Feishu's v2 token endpoint (`/open-apis/authen/v2/oauth/token`) **only issues a `refresh_token` when `offline_access` is included in `scope`**.
   - Codex CLI (`mcp_cmd.rs:perform_oauth_login_retry_without_scopes`) discovers/requests full scopes first and automatically retries with reduced scopes when a server rejects an unenabled scope rather than failing login hard. Applying this exact pattern to `StartDeviceAuth` (`device.go:45`)—requesting full IM + Docx + Wiki + `offline_access` scopes first, intersecting with `AppScopes` or falling back on `invalid_scope`/`20029` while reporting missing scopes + console URL in `/feishu status`—prevents hard auth failures on partially configured enterprise apps.

### 3.3 Shared Token Store Locking for Single-Use Rotating Refresh Tokens

Per [MCP Authorization Security Considerations (OAuth 2.1 §4.3.1)](https://modelcontextprotocol.io/specification/2026-07-28/basic/authorization/security-considerations), authorization servers rotate refresh tokens on every refresh exchange; replaying a spent `refresh_token` revokes the grant (`20037` / `20064` on Feishu).

Currently in `multi-agent-desktop`:
- `internal/feishu/cred.go:95` uses `var userTokenMu sync.Mutex` (in-process only!) and does **not** re-read `~/.feishu-mcp/credentials.json` before calling `/open-apis/authen/v2/oauth/token`.
- `internal/feishu/mcpstore.go:90-159` does atomic `os.WriteFile(tmp) + os.Rename`, which prevents torn reads, **but does not prevent a TOCTOU refresh race** when Desktop GUI and `-headless` CLI (or two CLI sessions) refresh concurrently!
- Meanwhile, `internal/agent/filelock.go` + `filelock_unix.go` + `filelock_windows.go` **already implement cross-platform `Flock` / `LockFileEx` on `<path>.lock`**!

**Required Double-Checked File-Lock Refresh Protocol**:
1. Acquire exclusive cross-process file lock on `~/.feishu-mcp/credentials.json.lock` (plus process-local `sync.Mutex`).
2. **Re-read disk inside the lock** (`ReadMCPAccount` + `config.Store`): if another process just refreshed and `disk.ExpiresAt > now + 60`, adopt `disk.AccessToken` + `disk.RefreshToken` in memory and return **without** hitting the network!
3. Otherwise exchange `latestRefreshToken` once at `/open-apis/authen/v2/oauth/token`, atomically write the rotated `{access_token, refresh_token, expires_at}` to **both** `~/.feishu-mcp/credentials.json` and `config.Store` while still holding `.lock`, then release `.lock`.
4. **Never silently mask expired user auth behind Bot fallback**: If `user_access_token` refresh fails and a fallback `tenant_access_token` call hits Feishu `230013` (*Bot has NO availability to this user*), surface an explicit actionable error pointing to `/feishu login` rather than raw bot visibility failure.

### 3.4 Tool Consolidation (6 Action Tools vs 11–19+ Fragmented Tools) & Approval Gating

In [Writing effective tools for AI agents](https://www.anthropic.com/research/writing-tools-for-agents), Anthropic emphasizes consolidating chained/fragmented REST endpoints into high-cohesion, workflow-aligned tools:

- Compare the external `user-feishu` MCP (11 tools, including **8 separate document tools**: `feishu_resolve_doc`, `feishu_read_document`, `feishu_update_block`, `feishu_patch_block`, `feishu_insert_blocks`, `feishu_append_document`, `feishu_delete_block`, `feishu_replace_block`, `feishu_edit_document`) or `lark-openapi-mcp` (`preset.default`: 19 tools) against **6 consolidated native tools**:
  1. `feishu_status` (read, `ConcurrencySafe`): active app, effective identity (`user` vs `bot`), token expiry, granted/missing scopes.
  2. `feishu_list_chats` (read, `ConcurrencySafe`): list/filter visible chats with `query` instead of dumping unfiltered pages.
  3. `feishu_read_messages` (read, `ConcurrencySafe`): fetch recent history, resolve sender `open_id → name` internally via cached `im/v1/chats/:id/members` (eliminating a separate `chatMembers.get` tool round-trip!), and wrap output in `<untrusted_context source="feishu">` against prompt injection.
  4. `feishu_send_message` (**write, `Writes()=true` + `Previewer`**): auto-infer `receive_id_type` (`oc_` / `ou_` / `@` email), resolve `@姓名 → <at user_id="ou_...">姓名</at>` internally for group chats, and present full recipient + identity + message body in the approval card.
  5. `feishu_read_doc` (read, `ConcurrencySafe`): fold `wiki` node resolution (`wiki.v2.space.getNode`) + `docx` block tree assembly into **one tool** accepting any URL or token.
  6. `feishu_edit_doc` (**write, `Writes()=true` + `Previewer`**): single atomic/ordered `operations[]` tool (`update`, `patch`, `insert`, `append`, `delete`, `replace`) with `dry_run` and a summarized multi-step approval preview card—collapsing 7 separate MCP mutation schemas into 1!
- **De-duplicating external MCP**: When native Feishu tools are active, skip auto-importing duplicate external `feishu` / `feishu-mcp` / `lark-mcp` servers in `mcp.Manager` so the model never sees both `feishu_send_message` and `mcp__feishu__feishu_send_message` (avoiding both 3k+ wasted schema tokens and tool-selection confusion documented in [Anthropic Advanced Tool Use](https://www.anthropic.com/research/advanced-tool-use)).
- **Outbound Mutation Approval Policy**: Unlike local file edits (which `/undo files` can revert), **sending an IM message to a colleague or group chat is irreversible external communication**. Even when session approval mode is `auto` (auto-approve local workspace edits), outbound external mutations (`feishu_send_message`, `feishu_edit_doc`) must gate through `Approver` (unless the user explicitly selected `full` bypass or session-remembered `a` for that target), and must be hard-blocked in `plan` and `readonly` modes.

---

## 4. Prioritized Action Plan for `multi-agent-desktop`

| Priority | Subsystem & File Seam | Concrete Change | Expected Measured Impact |
| :--- | :--- | :--- | :--- |
| **P0-1** | `internal/tool/tool.go` (`Registry.Specs`) | Sort `Specs()` deterministically (builtin order + alphabetical by `Name`), eliminating Go `map` iteration randomization. | Restores **0% → 90%+** prompt cache hit rate on turns 2..N; cuts multi-turn TTFT by **2x–4x**. |
| **P0-2** | `internal/agent/loop_backend.go`, `internal/loop/mask.go`, `internal/llm/chat.go` | Freeze `Runner.System` per session (move per-turn `knowledge.View` & `/mode` deltas to message tail); cache `LoadWorkspaceGuide` & `skillCatalogFor`; quantize `maskObservations` watermark so it only advances in ≥20k-token batches; pass `prompt_cache_key: cfg.SessionKey` & Claude `cache_control`; move `probeLocalEndpoint` (`cli_tui_status.go:187`) off `View()`. | Eliminates mid-session cache invalidation and synchronous pre-turn / render-loop stalls. |
| **P0-3** | `internal/llm/compact.go`, `internal/loop/loop.go`, `internal/agent/session_ops.go` | Cap post-compact tail to **12k–20k tokens** (replace `tailPercent = 40` with `min(room*25/100, 16000)`; remove `TailStart`'s unconditional monster-group exemption by truncating/offloading tool outputs in kept tail via `ObservDir` Reverse Token Budget). | Post-compact context reliably drops to **~12k–20k tokens** (never 330 KB / 100k+ tokens). |
| **P0-4** | `internal/agent/compaction.go`, `cli_commands.go`, `cli_tui_status.go` | Replace 15-chunk serial `summaryJob` loop with **single-pass** progressive transcript clipping (`TRANSCRIPT_LEVELS`, hard max 2 calls); switch `chatCompleter` to `TurnStream`; wire channel-relayed `CompactProgress` (`扫描历史 → 生成摘要 → 流式字数/计时 → 前后 token 对比`), `Esc` cancel, and immediate `r.checkpoint` after auto-compact. | Cuts worst-case `/compact` latency from **3–7 min (15 calls) → 4–12s (1 streaming call)** with live TUI feedback. |
| **P1-1** | `internal/feishu/`, `internal/tool/`, `cli_tui_slash.go` | Implement cross-process `flock` (`credentials.json.lock`) double-checked `RefreshUserToken`, adaptive `UserScopes` + `/feishu login`, 6 consolidated native Feishu tools (`ConcurrencySafe` reads + `Previewer` gated writes), `@姓名 → <at>` resolution, and external `feishu-mcp` auto-dedup. | Zero Python/`uv` dependency, **~75–85% fewer Feishu tool schema tokens**, zero `20037`/`20064` refresh races, full CLI/GUI parity. |
| **P1-2** | `internal/mcp/manager.go`, `internal/tool/` | Add `defer_loading` / `tool_search` when external MCP tool schemas exceed 10% of context window (`auto:10` policy). | Up to **85% token reduction** when users connect large GitHub/Jira/Apifox MCP servers. |

---

## Primary Source References

1. Anthropic — *How Claude Code uses prompt caching*: https://code.claude.com/docs/en/prompt-caching
2. Anthropic — *Tool use with prompt caching* & *Prompt caching API guide*: https://platform.claude.com/docs/en/agents-and-tools/tool-use/tool-use-with-prompt-caching , https://platform.claude.com/docs/en/build-with-claude/prompt-caching
3. Anthropic — *Scale to many tools with tool search* & *Introducing advanced tool use*: https://code.claude.com/docs/en/agent-sdk/tool-search , https://www.anthropic.com/research/advanced-tool-use
4. Anthropic — *Explore the context window*, *Model configuration*, *Environment variables*, *MCP*, & *LLM gateway protocol*: https://code.claude.com/docs/en/context-window , https://code.claude.com/docs/en/model-config , https://code.claude.com/docs/en/env-vars , https://code.claude.com/docs/en/mcp , https://code.claude.com/docs/en/llm-gateway-protocol
5. Anthropic — *An update on recent Claude Code quality reports (April 23, 2026 Postmortem)*: https://www.anthropic.com/research/april-23-postmortem
6. Anthropic — *Writing effective tools for AI agents*: https://www.anthropic.com/research/writing-tools-for-agents
7. OpenAI — *Prompt caching guide*: https://developers.openai.com/api/docs/guides/prompt-caching
8. OpenAI Codex CLI (`openai/codex`, Apache-2.0) — [`codex-rs/core/src/compact.rs`](https://github.com/openai/codex/blob/main/codex-rs/core/src/compact.rs), [`codex-rs/core/src/client.rs`](https://github.com/openai/codex/blob/178c3d30/codex-rs/core/src/client.rs), [`codex-rs/tui/src/chatwidget/streaming.rs`](https://github.com/openai/codex/blob/5af85998/codex-rs/tui/src/chatwidget/streaming.rs), [`codex-rs/cli/src/mcp_cmd.rs`](https://github.com/openai/codex/blob/main/codex-rs/cli/src/mcp_cmd.rs), [PR #21249](https://github.com/openai/codex/pull/21249), [Commit `4aa950d` (#33035)](https://github.com/openai/codex/commit/4aa950d456c6c90174d3269d7eaab4a2823e5889), [Issue #37305](https://github.com/openai/codex/issues/37305), [PR #7751](https://github.com/openai/codex/pull/7751)
9. Google Gemini CLI (`google-gemini/gemini-cli`, Apache-2.0) — [`packages/core/src/context/chatCompressionService.ts`](https://github.com/google-gemini/gemini-cli/blob/main/packages/core/src/context/chatCompressionService.ts), [PR #3049](https://github.com/google-gemini/gemini-cli/pull/3049)
10. OpenCode (`anomalyco/opencode`, MIT) — [`packages/core/src/session/compaction.ts`](https://github.com/anomalyco/opencode/blob/dev/packages/core/src/session/compaction.ts), [`packages/opencode/src/session/compaction.ts`](https://github.com/anomalyco/opencode/blob/846d5481/packages/opencode/src/session/compaction.ts), [Issue #42437](https://github.com/anomalyco/opencode/issues/42437)
11. Charm Bubble Tea (`charmbracelet/bubbletea`, MIT) — [`examples/send-msg/main.go`](https://github.com/charmbracelet/bubbletea/blob/main/examples/send-msg/main.go), [`examples/spinner/main.go`](https://github.com/charmbracelet/bubbletea/blob/main/examples/spinner/main.go), [Issue #1135](https://github.com/charmbracelet/bubbletea/issues/1135), [Discussion #294](https://github.com/charmbracelet/bubbletea/discussions/294)
12. Model Context Protocol — *Authorization Specification (2026-07-28)* & *Security Considerations*: https://modelcontextprotocol.io/specification/2026-07-28/basic/authorization , https://modelcontextprotocol.io/specification/2026-07-28/basic/authorization/security-considerations
13. Feishu / Lark OpenAPI MCP (`larksuite/lark-openapi-mcp`, MIT) — [`docs/reference/tool-presets/presets.md`](https://github.com/larksuite/lark-openapi-mcp/blob/main/docs/reference/tool-presets/presets.md), [Issue #37 (`offline_access` & `authen/v2/oauth/token` refresh)](https://github.com/larksuite/lark-openapi-mcp/issues/37)
