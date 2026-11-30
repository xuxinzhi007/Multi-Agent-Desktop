# 源码调研：当前项目存在的问题

调研时间：2026-11-30
范围：`/Users/xuxinzhi/Documents/gowork/multi-agent-desktop`（Go 357 文件 / 123933 行，前端 62 个 ts/tsx）
方法：只读实测（`wc` / `grep` / `sqlite3` / `ps` / `lsof`），未修改任何代码，未重启任何服务。

---

## 严重度 P0：会话落盘历史无裁剪，单会话 2.7MB

**实测**

```
sessions.db  sessions 表：30 行，payload 合计 4.88MB
我的会话   2769 KB / 1899 条 messages / ctxSummary=True
第二名      761 KB /  262 条 messages / ctxSummary=False
其余 28 个  均 < 330 KB
```

**机制**

- 压缩是有的：`internal/llm/compact.go:15` `ContextLimit`，qoder 默认 131072 tokens；`compact.go:114` `CompactWith` 用真摘要替代本地截断。
- 触发点也接上了：`internal/agent/loop_backend.go:335` `Summarize: compactSummarizer(...)`。
- 压缩确实生效过：本会话 `ctxSummary` 非空。
- **但落盘没回退**：`loop_backend.go:350-359` 的 `Sync` 把 runner 传回的 `msgs` 全量写进 `a.Messages` 再 `goSave()`；payload 里 `messages` 仍是 1899 条、`ctxSummary` 与 `messages` 并存。
- 全仓没有 `TrimHistory` / `MaxMessages` / `len(msgs) >` 这类落盘裁剪（grep 无命中）。

**影响**

- 每轮 save/load 都要序列化、解析 2.7MB JSON，且随对话线性增长。
- 会话越老越慢，且这是**唯一**一个超大会话——说明正常使用几十轮就会到这个量级。
- 恢复会话时的首屏延迟、以及工具调用之间的间隔，都吃在这上面。

**建议**：压缩后按 `ctxCovered` 边界裁掉已被摘要覆盖的 messages，只保留摘要 + 边界之后的原文。

---

## 严重度 P0：前端类型系统实际失效

**实测**

- `tsconfig.app.json` 里 **没有 `strict`**，也 **没有 `extends`**（`grep strict` / `grep extends` 对 `tsconfig*.json` 均无命中）。
  → `strictNullChecks`、`noImplicitAny`、`strictFunctionTypes` 全部关闭。
- 项目规模：62 个 ts/tsx，含 `AgentView.tsx` 2365 行、`useBackend.ts` 1245 行、`mygo.ts` 1452 行、`SettingsModal.tsx` 1331 行。
- `verify` 只跑 `tsc -p tsconfig.app.json --noEmit`，配置宽松 → 类型检查通过不代表类型安全。

**影响**：`null` / `undefined` 全靠人肉保证；巨型组件里任何一次可选链遗漏都要到运行时才炸。这也是「改了才发现在别处已经错」的常见来源。

**建议**：`strict: true` 分批开（先 `strictNullChecks`），或者至少在新文件上开。

---

## 严重度 P1：图片条样式完全缺失（真实 UI 缺陷）

**实测**

- `src/components/ImageDraft.tsx` 用到 `c-image__` 前缀的类。
- `src/styles/` 下 `c-image` 相关定义 **0 条**（`grep -rn 'c-image' src/ --include='*.css' | wc -l` = 0）。

**影响**：图片缩略图没有 flex 容器、没有换行约束、没有尺寸限制，渲染成裸 `<img>` 流 → 撑高容器、盖住输入区。这不是「调一下 z-index」能解决的，是样式根本没写。

**建议**：给 `ImageStrip` / `ImageThumb` 补一套明确的 CSS（flex-wrap、固定 thumb 尺寸、`overflow: hidden`），并给容器 `min-height: 0`。

---

## 严重度 P1：前端零 lint 门禁

**实测**

- `package.json` 的 `devDependencies` 里 **没有** eslint 相关包。
- 仓库根目录 **没有** `.eslintrc*` / `eslint.config.*`。
- `scripts` 里 **没有** `lint` 条目。

**影响**：除 tsc 之外的静态检查全部没有（hooks 依赖数组、未处理 promise、`any` 蔓延）。37 个 e2e spec 之外，单元测试只有 2 个文件。

**建议**：接 ESLint + `react-hooks` 插件，先只报 `exhaustive-deps` 与 `no-floating-promises`。

---

## 严重度 P1：重复进程占端口与 CPU

**实测**

```
ps: 三个 vite 实例同时存活（PID 46089 / 99237 / 99281）
lsof: :5173 :5174 :5175 都在 LISTEN
```

**影响**：三个热更新服务同时 watch 同一份源码，白占文件描述符与 CPU；`load averages` 长期偏高。也容易让人在错误的端口上验证。

**建议**：留一个，其余杀掉；`dev` 脚本加端口占用检测。

---

## 严重度 P2：前端单 chunk 1.16MB，无分包

**实测**

- `dist/assets/*.js` 单个文件 **1,213,724 字节**，`dist` 共 1.3MB。
- `vite.config.ts` 里 **没有** `build.rollupOptions.manualChunks`。

**影响**：首屏一次性拉全量；改动任何一行都让整包缓存失效。

**建议**：按路由/重组件拆 chunk（`SettingsModal`、`AgentView` 这类巨型组件天然适合懒加载）。

---

## 严重度 P2：后端错误处理大面积静默

**实测**

- `_ = ` 形式丢弃返回值 **556 处**（`internal/` + 根目录 `*.go`）。
- 其中丢弃 `Write` / `Close` / `Encode` / `Decode` / `Unmarshal` / `Marshal` / `Scan` 的 **152 处**。

**影响**：落盘失败、连接关闭失败、序列化失败都不会冒泡。结合「状态卡住」类问题，这类静默错误会让人查不到根因。

**建议**：至少对 `Close` / `Write` / `Encode` 三类引入 `errcheck` 白名单外的强制检查。

---

## 严重度 P2：核心文件体量失控

**实测（wc -l）**

| 文件 | 行数 |
|---|---|
| `internal/cli/cli_tui.go` | 2750 |
| `internal/feishu/service.go` | 2558 |
| `main.go` | 2373 |
| `src/components/AgentView.tsx` | 2365 |
| `internal/agent/manager.go` | 1880 |
| `internal/agent/link.go` | 1761 |
| `src/lib/mygo.ts` | 1452 |

**影响**：`main.go` 单文件承载全部 Wails 绑定；`service.go` 把飞书所有能力塞一个文件。改动半径大、冲突多、无法单测。

**建议**：按能力域拆分（飞书：消息/文档/鉴权；main.go：按 API 分组到多个文件，绑定仍走 `mygo.Bind`）。

---

## 严重度 P2：verify 过重，反馈周期长

**实测** `package.json`：

```
"verify": "npm run typecheck && go vet ./... && go test -race ./... && npm run test:e2e"
```

`go test -race ./...` 全量 + playwright 全跑。日常改动一次要等全量。

**建议**：拆成 `verify:fast`（typecheck + `go vet` + 变更包测试）与 `verify:full`，提交前跑快的、CI 跑全的。

---

## 未成立 / 需修正的旧说法

- **「模型调用无超时」不准确**：`internal/llm/llm.go:182` 的 `&http.Client{}` 确实没设 `Timeout`，但 `openai.go:228-235` 用 `context.WithTimeout(ctx, StreamTimeout)` 兜了。前端 `src/lib/mygo-http.ts` 的 `call` 才是真的没有超时（`probe` 有 3000ms）。
- **「Go 测试覆盖差」不成立**：35 个含代码的包，31 个有 `_test.go`，覆盖率广度是好的。
- **「SQL 拼接有注入风险」未发现**：`fmt.Sprintf` 拼 `SELECT/INSERT/UPDATE/DELETE/WHERE` 命中 **0 处**。
- **TODO 仅 3 处**（`internal/agent/model.go`、`internal/approval/plan_test.go`）—— 说明本文列的问题不是"已知待办"，而是没人记录过的存量问题。

---

## 建议的处理顺序

1. P0 会话落盘裁剪（直接改善每轮响应速度，收益最大）
2. P0 `strict: true`
3. P1 图片条 CSS（唯一确定的 UI 缺陷）
4. P1 杀重复 vite
5. P1 ESLint 接入
6. P2 分包 / 错误处理 / 拆文件 / verify 分层
