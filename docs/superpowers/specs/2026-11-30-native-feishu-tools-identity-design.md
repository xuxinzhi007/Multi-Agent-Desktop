# 原生飞书工具集与统一双身份引擎设计方案

日期：2026-11-30
状态：待实施

## 1. 背景与根因

当前 `multi-agent-desktop`（桌面端与 `-headless` CLI）在飞书主动协同场景存在四处断裂：

1. **外部 Python MCP 已默认不加载**：`ImportExternalMCP` 默认关闭，CLI 与桌面端在开箱状态下没有飞书主动工具（发消息、列群、读群历史、读写云文档/Wiki），强依赖外部 Python + `uv` 也破坏单二进制分发与五档审批治理。
2. **`refresh_token` 一次性轮换冲突与静默降级**：
   - 飞书 OAuth v2 的 `refresh_token` 是一次性轮换令牌；`Cred.refreshUser` 在刷新前未先读取共享存储 `~/.feishu-mcp/credentials.json` 中是否已有更新令牌，且 CLI 模式下 `botRefresher` 未注入，导致刷新结果未落盘或用旧 `refresh_token` 触发 `20037/20064` 永久失效。
   - 用户令牌过期或刷新失败后，`Cred.token()` 静默回退为应用身份（`tenant_access_token`），在给未对应用开放可见范围的同事发消息时直接报 `230013: Bot has NO availability to this user`，模型与用户均看不出“其实是个人登录态过期”。
3. **OAuth 申请的 `UserScopes` 不完整且缺乏弹性**：`internal/feishu/device.go` 仅申请 `im:message:readonly im:chat:read im:chat.members:read offline_access`，未包含以个人身份发消息（`im:message:send_as_user` / `im:message`）与云文档/知识库（`docx:document`、`wiki:wiki:readonly`、`drive:drive:readonly`）权限；同时若某可选权限尚未在飞书后台开关打开，硬编码全量 scope 会导致授权请求直接失败。
4. **群聊 `@同事` 纯文本不生效**：飞书 `POST /im/v1/messages` 中直接写 `@姓名` 仅显示普通字符，不会触发蓝色 `@` 提醒，必须先通过群成员列表将 `@姓名` 解析为 `<at user_id="ou_xxx">姓名</at>`。

---

## 2. 设计目标与非目标

### 目标
1. **Go 原生内置飞书工具集**：零 Python/`uv` 依赖，桌面端与 CLI（交互 TUI 与 `-p` 单轮）同权可用，写操作完整接入 `internal/approval` 五档审批（`ask`/`auto`/`full`/`readonly`/`plan`），读操作可在 `readonly`/`plan`/`delegate(mode=read)` 中并发安全执行。
2. **统一双身份与无损续期引擎**：统一读取环境变量、`config.json`（`FeishuBots`）与 `~/.feishu-mcp/credentials.json`；刷新前先合并最新落盘令牌，刷新后在桌面与 CLI 均双向原子写回，彻底消除一次性 `refresh_token` 互踩失效。
3. **透明身份路由与可行动报错**：默认 `identity=auto`（优先 `user_access_token`，该接口缺用户 scope 时按需回退 `tenant_access_token`）；遇到 `230013`（可见范围不足）、`99991672/99991679`（缺 scope）或登录过期时，明确指出当前所用身份、缺失权限名、一键开通链接或 `/feishu login` 重登指引。
4. **群聊真 `@` 自动解析**：向 `chat_id` 发送消息时自动拉取并缓存群成员，把文本中的 `@姓名` 转为真实 `<at user_id="ou_...">姓名</at>`（找不到匹配成员时保留原文本不报错）。
5. **CLI `/feishu` 快捷指令**：在 CLI 内直接查看状态（`/feishu` 或 `/feishu status`）与一键设备码登录（`/feishu login`，自动拉起浏览器并在后台/前台完成轮询落盘）。

### 非目标
- 不改变现有桌面端飞书长连接 Hub（被动接消息与卡片回复）的会话隔离模型，也不向普通本地轮次的静态系统提示词注入飞书文案（保持 Prompt Cache 前缀稳定）。
- 不在本轮重做桌面端设置页 React 组件（桌面端已有设备码授权按钮将自动复用升级后的弹性 `UserScopes` 与双向存储）。

---

## 3. 模块边界与架构设计

所有飞书协议与工具实现内聚在 `internal/feishu` 与 `internal/tool/feishutool`（或 `internal/feishu` 子模块）中，不污染 `agent` 核心循环：

```
config.Store (FeishuBots)  <──双向同步──>  ~/.feishu-mcp/credentials.json
          \                                     /
           +──────────> feishu.Provider <──────+   (+ FEISHU_APP_ID / FEISHU_APP_SECRET 环境变量兜底)
                              │
        ┌─────────────────────┼─────────────────────┐
        ▼                     ▼                     ▼
  Identity & OAuth      IM & Mention API      Docx & Wiki Block API
 (device + adaptive     (chats / history /    (resolve / read tree /
  scopes + lock refresh) send + @name->ou_id)  update/patch/insert/append/delete)
                              │
                              ▼
                  feishutool.Register(reg)
      (桌面端与 CLI 在 Manager 工具装配点统一挂载；外部同名 feishu MCP 自动避让)
```

### 3.1 统一身份与弹性授权（`internal/feishu/provider.go` & `device.go`）

- **`Provider` 凭证解析优先级**：
  1. 环境变量 `FEISHU_APP_ID` + `FEISHU_APP_SECRET`（方便无界面/CI 注入）；
  2. `config.Store` 中已启用的 `FeishuBots`（优先选带有效用户态或第一个配置好 AppID/Secret 的机器人；多机器人时支持按 `bot_id`/`app_id` 指定）；
  3. 合并 `~/.feishu-mcp/credentials.json`：若共享文件中的 `ExpiresAt > config.UserExpire`，以更新的一方为准。
- **防踩踏刷新（Single-Use Refresh Guard）**：
  - 进程内 `sync.Mutex` + 刷新前重读 `ReadMCPAccount` 与 `config.Store`：如果磁盘上已经有未过期的新 `AccessToken`，直接采用而不发起网络刷新；
  - 支持 `/open-apis/authen/v2/oauth/token`（JSON）并在需要时兼容 `accounts.feishu.cn/oauth/v3/token`，刷新成功后同时写回 `config.Store`（无论 Desktop 还是 CLI）与 `~/.feishu-mcp/credentials.json`。
- **弹性 `UserScopes` 协商**：
  - 目标权限集：`offline_access`、`im:message`、`im:message:send_as_user`、`im:message:readonly`、`im:chat:read`、`im:chat.members:read`、`docx:document`、`docx:document:readonly`、`wiki:wiki:readonly`、`drive:drive:readonly`。
  - `StartDeviceAuth` 先尝试目标权限集（若 `AppScopes` 可查出应用已开通集合则先求交集并保留 `offline_access`；若接口报 `invalid_scope` / `20029` 则自动剔除未开通项回退到基础可读集合重试），确保登录永远不会因为单个可选权限未开而卡死，同时在状态里列出未开通项与一键开通 URL。
- **身份策略 `IdentityMode`（`auto` | `user` | `bot`）**：
  - 默认 `auto`：有可用用户令牌时优先用 `user`；若用户令牌已过期且刷新失败（`20037`/`20064`），标记 `userExpiredReason`：
    - 对“读群历史、搜个人群、发个人私聊、改个人文档”等强依赖用户权限的操作，若回退 `bot` 遇到 `230013` / `230027` / `1770032` / `99991672`，直接拼出根因：「用户登录态已过期，回退机器人身份后无该用户/群/文档可见权限；请运行 `/feishu login` 重新授权个人身份」。
    - 若当前是有效 `user` 身份但调用某接口返回缺用户 scope（如应用只开了 `im:message:send_as_bot` 没开 `im:message:send_as_user`），`auto` 模式自动用 `bot` 身份重试一次，兼顾两种后台配置！

### 3.2 内置原生飞书工具集（6 个高内聚工具）

全部实现 `tool.Tool`；只读工具额外实现 `ConcurrencySafe() bool { return true }`，写工具 `Writes() == true` 并实现 `tool.Previewer` 生成清晰中文审批预览卡：

| 工具名 | 读写属性 | 核心能力与参数设计 |
| :--- | :--- | :--- |
| `feishu_status` | 只读（并发安全） | 返回当前匹配的飞书应用、生效身份（`user` 姓名/`open_id`/到期时间，或 `bot` 名称）、已授权/缺失权限清单及一键修复指令。未配置飞书时也可调用以查看配置指引。 |
| `feishu_list_chats` | 只读（并发安全） | 参数：`query`（可选关键词过滤群名）、`identity`（`auto`/`user`/`bot`）、`limit`（默认 50）。列出可见群聊并返回 `chat_id`、`name`、`chat_mode` 与当前使用的身份。 |
| `feishu_read_messages` | 只读（并发安全） | 参数：`chat_id`（必填）、`limit`（默认 30，上限 100）、`since`（可选 Unix 秒）。拉取群/会话历史并把发送人 `open_id` 转为真实姓名；返回文本外层带 `<untrusted_context source="feishu">` 提示防止提示词注入。 |
| `feishu_send_message` | **写操作（走审批）** | 参数：`receive_id`（邮箱 / `open_id` / `user_id` / `chat_id`）、`receive_id_type`（可选，未传时自动推断：`oc_`→`chat_id`、`ou_`→`open_id`、含 `@`→`email`）、`text` 或 `content`、`msg_type`（`text`/`interactive`/`post`，默认 `text`）、`identity`（默认 `auto`）。<br>**真 `@` 增强**：当目标为 `chat_id` 且 `msg_type=text` 时，自动扫描文本中的 `@姓名`，匹配群成员表替换为 `<at user_id="ou_xxx">姓名</at>`。<br>**审批预览**：展示目标类型、接收方、身份与完整消息正文。 |
| `feishu_read_doc` | 只读（并发安全） | 参数：`doc`（支持飞书 `wiki` URL、`docx` URL、wiki token 或 document_id）、`include_style`（可选布尔，精确编辑前拉取块样式与内联 `spans`）。自动完成 Wiki 节点解析 + 完整块树构建（含 `block_id`、`type`、`path`、`text`、`children`）。 |
| `feishu_edit_doc` | **写操作（走审批）** | 参数：`doc`、`operations`（有序操作数组）、`dry_run`（可选预览）。完整支持 6 类原地块树操作：<br>- `update`：按 `block_id` 原地改写块文本/样式（位置与 `block_id` 不变）<br>- `patch`：按 `block_id` + `find` + `replace` 段内查找替换，跨 `text_run` 保留原有加粗/链接等内联样式<br>- `insert`：在 `parent_id` 指定 `index` 插入块或嵌套块树（支持 `text`/`heading1~9`/`bullet`/`ordered`/`code`/`quote`/`todo`/`callout`/`divider`/`table`）<br>- `append`：在文档末尾追加块列表<br>- `delete`：按 `block_id` 或 `parent_id + start_index/end_index` 删除块<br>- `replace`：原位替换需要变更 `block_type` 的块（如 `text` 转 `heading2`）<br>**审批预览**：汇总目标文档标题/ID、操作步数与每一步摘要。 |

### 3.3 注册装配、子代理权限与外部 MCP 自动避让

1. **按需激活与零噪音**：
   - 当本机已配置飞书机器人（`FeishuBots` 非空，或设置了 `FEISHU_APP_ID` + `FEISHU_APP_SECRET`）时，在 `main.go` 的插件/内置扩展工具装配点为 `mgr` 统一注入这 6 个工具，桌面端、CLI TUI、`cli -p` 完全共享同一套注册逻辑。
   - `delegate` 只读子代理（`mode=read`）自动继承 4 个只读飞书工具（可并行查飞书云文档和群历史！），写工具在 `mode=read` 下自动被过滤。
2. **外部同名 MCP 去重**：
   - 若用户同时开启了 `ImportExternalMCP` 且 `~/.cursor/mcp.json` 中存在名为 `feishu` 或 `feishu-mcp` 的外部服务，且原生飞书工具已启用，则自动跳过该外部重复 MCP，避免 `feishu_send_message` 与 `mcp__feishu__feishu_send_message` 双份工具浪费上下文窗口并误导模型。

### 3.4 CLI `/feishu` 交互指令

在 `cli_tui_slash.go` 与 `cli_commands.go` 新增 `/feishu` 斜杠指令（加入 `/help` 与斜杠补全清单）：
- `/feishu` 或 `/feishu status`：展示当前配置的飞书应用、Bot 连通性、个人 OAuth 身份状态（姓名、到期剩余时间、已授权 scopes）以及缺失权限的一键开通地址。
- `/feishu login`：直接调用 `StartDeviceAuth` 拿到设备授权链接与 `user_code`，自动调用系统浏览器打开确认页，同时在 TUI 后台异步 `WaitDeviceAuth` 轮询；用户点确认后自动双向写入 `config.json` 与 `~/.feishu-mcp/credentials.json`，在聊天流推送“飞书个人身份已生效：xxx”。
- `/feishu logout`：清除本机缓存的个人 `user_access_token` / `refresh_token`，切回纯应用身份。

---

## 4. 错误处理与限频保护

1. **限频与瞬态重试**：对飞书 API `429` / `5xx` 及限频码 `99991400`、`1254290`、`1061045`，读请求自动指数退避重试（最多 3 次，受 `ctx` 控制）；云文档连续写操作遵守单文档写间隔节流；写请求遇到网络断连不盲目重发（避免重复插块或重复发消息），而是提示先调用 `feishu_read_doc` / `feishu_read_messages` 核对。
2. **令牌失效即刻自愈**：遇到 `99991663` / `99991668` / `99991677` 时清掉内存旧令牌触发一次刷新重试，仍失败再按身份策略处理。
3. **可行动中文诊断**：对 `230013`（可见范围/非好友/不在群）、`230001`/`230002`（`receive_id` 与类型不匹配）、`230027`（`need scope: ...`）、`1770002`/`1770032`（无文档权限或块已变更）统一包装为可直接指导下一步动作的中文错误文本。

---

## 5. 测试验证策略

1. **`internal/feishu` 单元测试（`httptest.Server` 替身）**：
   - 一次性 `refresh_token` 防踩踏：磁盘已有更新令牌时不重复发起网络刷新；刷新成功后 `config.Store` 与 `MCPStore` 同步更新；
   - 弹性 `UserScopes`：模拟未开通部分 scope 时自动收敛并成功发起设备流；
   - `auto` 身份路由：用户态优先、缺用户 scope 自动回退 Bot、过期回退遇 `230013` 输出明确 `/feishu login` 指引；
   - 群聊 `@姓名` → `<at user_id="ou_xxx">姓名</at>` 自动替换与未命中安全保留；
   - 云文档 Wiki 解析、块树读取、`update`/`patch`（跨 `text_run` 保留样式）/`insert`/`append`/`delete`/`replace` 全路径单测。
2. **工具治理与 Agent 集成测试**：
   - 验证 `feishu_send_message` 与 `feishu_edit_doc` 在 `ModeAuto` 下触发审批预览卡、在 `ModeReadOnly` 下被拦截，而 `feishu_read_doc` / `feishu_read_messages` 在只读模式与子代理中正常放行；
   - 验证桌面与 CLI 本地普通对话的静态系统提示词前缀不被污染（`TestLocalTurnOmitsFeishuPromptWhenHubOn` 保持绿灯）。
3. **CLI `/feishu` 斜杠指令测试**：
   - 验证 `/feishu status`、`/feishu login` 异步授权完成回包、外部重复 `feishu` MCP 去重逻辑。
