# multi-agent-desktop

跨平台的**多 Agent 开发工具**桌面程序：开 N 个 AI agent，各自独立会话，同时干活。

**单 Go 进程 + React 19 前端**，由 [MyGo](https://github.com/egoist/mygo) 提供原生窗口、typed IPC 与打包。

灵感来自 [Tempest](https://github.com/tempestai-dev/tempest)（多 agent + worktree 并行）与
[Berd](https://github.com/block/berd)（壳与后端分层）。

---

## 当前状态

> 这一节描述的是**代码里真实存在的行为**，不是路线图。没做的会明确标 ❌。

### 能用

- **舰队视图**：所有 agent 并排一列一个，同屏看到状态、当前任务、实时输出、耗时与产出量
- 多个 agent 会话并存，各自独立历史、状态、颜色。会话 id 是 `agent-<时间戳>`，同一秒撞车再加序号。**用户自建不设上限**；模型自建的子会话上限 6，且不占用户名额
- Queue + Worker 串行执行，队列长度 32，满了会返回错误。这一轮还在跑时，接着发来的本会话消息会在下一步模型调用前插进去；频道消息留到这一轮结束。停止会取消当前执行并清空队列
- token 级流式渲染，运行中可中断。进程内循环里，文字和推理按增量推到界面；工具调用等这一轮流结束、参数拼成完整 JSON 后再执行
- **进程内 agent loop** 是默认执行路径。空 backend，以及读进来的旧 `claude` / `codex`，都按 loop 跑。`mock` 仍是本地假回复。一轮有迭代、工具次数和墙钟上限，检查点在用户数据目录的 `loop/runs`，同一会话可以接着上次没跑完的预算
- **会话执行体可选 native / 外部 ACP**：每个会话可以选 `native`（默认，进程内 loop）或外部 ACP Agent（grok / codex-acp / dsh 等）。新建或编辑会话时可以选运行时，输入栏的运行时 chip 可随时切换；ACP 的命令、参数、环境变量与展示名可配置并落盘；未填命令时给中文可读错误，不会崩。两条路径共用 `internal/runtime` 的 `Session` 与事件协议：native 每一轮都经 `rt.Native` 的 Prompt → Events → `turn.finished` → Close，ACP 的正式文本、思考、工具开始/结束映射回现有流式 UI，审批走同一张卡片。ACP 每轮起一个子进程，停止或删除会话会取消并杀掉进程组，轮末状态回到 `idle`。会话行、舰队卡片与头部显示 `原生` / `ACP · 名称` 与连接状态（starting / running / idle / error、未配置），状态来自后端真实字段
- **浏览器里就是桌面这一套**：桌面进程内嵌的网关（`127.0.0.1:8780`）新增 `POST /api/rpc`，
  把前端 `globalThis.mygo.call` 按名字反射到 `*API` 同一份方法表，事件走同一条 SSE。
  于是用浏览器打开 `localhost:5173` 得到的是**同一个界面、同一份真实数据、同一张审批单**——
  不维护第二套网页（旧的 `/remote` 只读工作台已删除）。三级判定：宿主注入 → 连网关 → 都没有才落到预览替身，
  预览里的写操作会显式说明「未真正执行」，不再静默假装成功
- 模型 provider：Mock / 本地 llama.cpp / Ollama / OpenAI 兼容 / DeepSeek / Claude（走 OpenAI 兼容网关）/ Qoder / 豆包（方舟 API）/ 豆包 CLI。Qoder 不是兼容接口，走它自己的对话协议；可以浏览器授权，也可以填 `pt-` 开头的 Personal Access Token 或访问令牌。豆包 CLI 直接复用本机已登录的 `doubao` 命令，不填 Key
- **会话级配置**：每个 agent 可独立设置模型、推理强度与工作目录，未设置则回落全局。输入栏里的模型列表用已经保存的连接，不在这里重填 API Key
- **Agent 间协作**：`Route` 可以把一条消息派给另一个会话。loop 里模型还能调用 `list_agents`、`ask_agent`、`create_agent`、`delete_agent`。`create_agent` 记下 `ParentID`，侧栏把子会话嵌在父会话下面。模型或用户都能显式建这层关系；批量拆任务走下面的 Supervisor
- **派活（delegate 工具）**：模型自己判断任务能不能切开，能就调 `delegate`，把 1-3 块活派出去并行做，跑完汇总回当前会话。`read` / `write` 是临时任务，共用父会话检出、不建工作树；只有显式 `isolated` 才建常驻子会话和独立工作树。子会话看不到父会话的对话，只拿到一段写全的任务说明。名额不够时整个派活直接失败，不会悄悄少派
- **Supervisor 自动拆任务**：侧栏「自动拆任务」输入一句目标，模型先拆一次，之后走和 `delegate` 同一套执行内核。最多 3 个子任务，受 6 个子会话名额约束（用户自建的不占）；子会话 10 分钟、父等待 20 分钟，父超时只停止等待不取消子会话。群聊里不能派子任务
- **git worktree 隔离**：会话可以在独立工作树里工作（分支 `mad/<名字>`），改动只落在自己的检出里。默认不自动隔离：`create_agent` 和普通子会话共用父会话当前的检出。只有显式请求才开工作树（`delegate isolated`、Supervisor 自动拆任务、文件夹弹层手动开关、`EnableWorktree`）。工作树放在仓库旁边的 `.mad-worktrees/<仓库名>/`，不写脏仓库。隔离之后必须显式合回或丢弃：合回把已提交改动并入主仓当前分支（优先 fast-forward，冲突则 `merge --abort`，任一侧不干净就拒绝，不会静默覆盖），成功后删除工作树目录和 `mad/` 分支；丢弃则删除目录和分支，未合回的提交会丢失，主仓不受影响。CLI 用 `/worktree`、`/worktree merge`、`/worktree discard`；桌面在文件夹弹层里有「合回主干 / 丢弃 / 仅解绑」。仅解绑会删目录但保留分支，留给你稍后用 git 自己合。
- **群聊频道**：共享 transcript、@提及、三种回合策略（discuss / direct / roundrobin）。discuss 里没人被 @ 时，只由当前接话人回复；接话人可以改，从下一条生效
- **知识库**：手写笔记（约定、术语、偏好），标签筛选 + 全文检索。列表按「被谁引用」排序，能挂到会话或摘下来。只有已挂到当前会话的笔记才会进入下一轮提示；默认不会自动提炼、自动挂上或发布到领域频道。`list_notes` 默认也只看已挂笔记。CLI `/context` 和检查器会列出本轮实际注入的标题。新建会话不再把 leftover 系统提示写进历史。
- **学习摘要**：历史超过最近 8 条之后，用一次单独的模型调用把更早的对话收成摘要，不挡住用户正在看的回复。有空闲子会话时用它的名字和模型；还没有子会话、子会话数没到 6 时，先建一个「…的学习」（飞书协助和学习助手自身不再建）。已经有子会话但都不空闲，或人数满了，就用本会话自己的模型。摘要写在下一轮上下文开头，里面的路径必须能在原文里对上
- **文件与 shell**：`read_file` / `write_file` / `edit_file` / `apply_patch` 限制在该会话的**主目录 + 附加目录**内。`grep` 输出 `路径:行号: 文本`，支持 include/exclude 与正则开关；`glob` 支持 `**` 跨层匹配；两者只读、纯 Go、跨平台，不依赖 `rg`。`apply_patch` 一次新增/更新/删除多个文件，更新必须带上下文锚点且唯一匹配，锚点陈旧或歧义时整批拒绝、一个字节都不写。`bash` 和界面上手动执行的命令会在跑着时把 stdout/stderr 增量推到 CLI 和桌面，默认 120 秒超时，到点杀整个进程组，并带上已经打出来的输出返回。单次 `bash` 调用可用 `timeout_ms` 再改上限；全局默认写在 `config.json` 的 `commandTimeoutMs`，或用环境变量 `MAD_COMMAND_TIMEOUT_MS`。输出有上限。
- **写安全（防并行覆盖）**：读文件时记版本（大小 + mtime + 内容指纹），写回时校验。`read_file` 在输出末尾带 `[file version …]`，`write_file` / `edit_file` / `apply_patch` 可带 `ifVersion`；版本不一致（通常是另一个会话在你读过之后改了同一处）时返回 `STALE_WRITE`，整批零写入，而不是静默覆盖。锚点失配时会直接回一段"文件里最接近的 ±5 行真实内容"，省掉一轮重读。
- **工作树隔离**：`config.json` 的 `worktree.mode` 三态 —— `children`（默认，不自动隔离，子会话共用父会话检出）、`all`（选目录时每个新会话都自动隔离）、`off`（同样不自动隔离；显式隔离仍可用）。隔离后会话的 `WorkDir` 指向 `<仓库父目录>/.mad-worktrees/<仓库>/<会话>`，分支 `mad/<slug>`。`worktree_merge` / 界面「合回主干」/ `/worktree merge` 把已提交改动合回主仓当前分支，先试 ff，冲突则 `merge --abort` 干净退回并交冲突文件清单，主仓或工作树任一不干净就拒绝（工具不会替你 commit 或 stash）；成功后删除工作树和 `mad/` 分支。`worktree_discard` / 「丢弃」/ `/worktree discard` 删除目录和分支，未合回的改动会丢失。共用检出的子会话没有工作树，不需要合回。
- **导航与自查**：`repo_map` 列出目录里的声明（Go 用 AST，TS 用行级扫描），硬上限 200 行，省掉多次 grep+read；`changeset` 给出未提交改动（文件、+/- 行数、未跟踪、是否动了测试文件），供收尾前自检。
- **网上搜索**：`web_search` 查公开资料，返回标题、链接和摘要；已有具体网址或需要正文时用 `web_fetch`。两个工具在 CLI 和桌面是同一套内核。未额外配置时走 DuckDuckGo（无需 Key，结果可能较简，且依赖其公开页面）；也可在 `config.json` 的 `search` 里指定 `provider`（`brave` / `tavily` / `duckduckgo`）和 `apiKey`，或设置 `BRAVE_SEARCH_API_KEY` / `TAVILY_API_KEY` / `MAD_SEARCH_API_KEY`。指定了 Brave 或 Tavily 却没有 Key 时，会明确说明怎么配，而不是假装搜过。
- **改完必须检查通过才能收工**：模型在声称任务完成前必须调用 `verify`，且只有 `verify` 返回通过才算完成；用 bash 跑一次编译或类型检查不能代替。Go 的编译、vet、受影响包测试和前端类型检查可以并发，两侧的错误一次看全。
- **写操作审批与审计**：`write_file` / `edit_file` / `apply_patch` / `bash` 执行前弹卡片，带标题、命令或结构化 diff；可选择拒绝、允许一次、本会话允许（按会话 + 工具 + 工作区根记忆，bash 再按命令族签名；桌面、终端、飞书勾选都会落盘），有工作区根时还可以选本项目总是允许（写入 `project-allow.json`，按仓库隔离）。卡片会标明是哪个会话（含子会话）在申请，以及为什么现在要问。外部 ACP Agent 的 `session/request_permission` 也进同一张卡：允许回传 `allow_*` 选项，拒绝回传 `reject_*`，超时、停止或关闭一律按拒绝（cancelled）回传，不会自动放行。最多等 30 分钟；用户停止或会话 ctx 取消会立即按拒绝结束，不会等到超时。每次副作用调用追加到 `<数据目录>/audit.jsonl`，记会话、命令或文件、状态、退出码、耗时。危险命令（根目录递归删除、格式化、写块设备、关机重启、fork bomb）在执行前拦截
- **内置浏览器**：单独的 WebView，登录留在名为 workbench 的会话里，不进用户的 Chrome。模型用 `web` 工具按控件编号或页面上的文字操作，一次最多 12 步，只把最后一页交回。上次打开的地址记在 `browser-page.json`
- **飞书多机器人**：飞书入口只在桌面进程里。单独跑 `npm run cli` / `go run . -headless` 不会构造飞书 Hub，也收不到飞书消息；要用飞书必须让桌面进程开着。每个机器人一条长连接，会话记录共用 `feishu-rooms.json`。群可以设成只在被 @ 或被回复时回答。设置里能核对发消息、表情、历史、单聊、群消息和群列表这些权限，并打开开通页。主会话忙时，会认领它名下空闲的助手；没有空闲助手就新建，最多 3 个，沿用主会话的模型和工作目录。飞书房间视图只看记录，从下一条起可以改由另一个本机会话回答。设置页可查看 owner open_id（首次身份授权后自动写入，只读），并手动维护审批白名单（每行一个 open_id，空行自动去掉）
- **五档权限模式**：桌面输入栏和 CLI 的 `/mode`、Shift+Tab 使用同一循环：`ask`（谨慎，每次写操作都问）→ `auto`（默认：工作区内文件编辑自动放行，命令仍按规则审批）→ `full`（全部放开：写文件和命令都不再询问，此档危险，用完请切回 ask 或 auto）→ `readonly`（只读，写操作直接拒）→ `plan`（只阅读并给出计划，写文件和会改环境的命令直接拒绝）。工作目录仍是工具层的硬边界，任何一档都出不去；危险命令的拦截不受档位影响。切档位时还挂着的卡立刻有结果，不会继续等到超时
- **飞书审批卡**：写操作要批准时，卡片直接发在飞书那条对话里（拒绝 / 允许一次 / 本会话允许），点完就地改写成结果；应用内先处理过时飞书上的按钮会收起。飞书侧另有 `/help` `/stop` `/status` `/use 名字` 四条指令
- **多根工作区**：会话可以设主目录 + 附加目录，文件工具能读写全部根，**命令仍在主目录跑**。用来「改这个仓库、同时读隔壁那个」，不必换会话或搬目录。附加目录同样不能是主目录/桌面/文稿/下载，且不从那边加载技能或知识
- **技能（skill）**：默认只加载工作区技能（`.mad/skills`、`.cursor/skills`、`.claude/skills`、`.agents/skills`）和本应用目录（`<数据目录>/skills`、`~/.multi-agent-desktop/skills`）。`~/.cursor/skills`、`~/.claude/skills`、`~/.agents/skills` 等其他工具的全局目录默认不扫描，需在配置里打开 `importExternalSkills`，或设置 `MAD_ENABLE_EXTERNAL_SKILLS=1`。`/skills` 会标明每条来自工作区、本应用还是已选入的外部目录；`/skills <名>` 可查看正文。系统提示里只放名字和一句话描述，模型用 `read_skill` 按需取全文；会话走通一套流程后能用 `save_skill` 自己沉淀。和知识库的分工是「note 存这个项目的事实，skill 存跨项目复用的步骤」。MCP 同样默认只读工作区 `.mcp.json`（及 `.cursor/mcp.json`）和本应用配置（含 `~/.multi-agent-desktop/mcp.json`）；`~/.cursor/mcp.json`、`~/.claude.json`、`~/bin/*-mcp` 需打开 `importExternalMCP` 或设置 `MAD_ENABLE_EXTERNAL_MCP=1` 才会导入，`MAD_DISABLE_EXTERNAL_MCP=1` 仍可强制关闭
- **⌘K 快速跳转**：会话 / 频道 / 飞书群在同一个列表里，输入名字直达。侧栏按「工作区 / 助手」分组，可折叠、带条数，删除按钮悬停才出现。顶部状态条常驻显示 运行中 / 待审批 / 队列，待审批可点开队列；网关 / 记忆 / 计划三页都已接真实数据（进程/wired/绑定、记忆状态/搜索/笔记、计划 CRUD/暂停/立即运行），不会伪造在线、延迟或假计划
- **检查器**：工具、**改动**、知识、**能力**四页。工具行来自真实的 `agent.tool` 事件；改动页显示当前会话工作目录里的真实未提交改动（与 CLI `/diff` 同一份数据：git 看这份检出相对 HEAD 的变更，并可打开统一 diff；不是 git 仓库时回退到本会话文件工具检查点）。没有改动就如实说明，不会编一份假清单。隔离工作树只看自己的检出，不会混入另一份工作区。能力页列出这个会话此刻的工具与技能，不可用的直接写明原因（没文件夹 / 没模型 / 浏览器没开）。没有单独的「任务」页，计划任务在计划页
- 主窗口只在当前会话里放最近一页消息（默认 40 条，最多要 80 条）。切走的会话在界面上只留名单和最后一句，完整历史在数据目录的 `sessions.db`（由旧的 `agents.json` 迁入）
- 开发时如果 `.go` 源码比正在跑的进程新，诊断面板会标 `StaleBuild`。`mygo dev` 会热重载前端；改 Go 会触发重新构建并重启应用进程（实测 2026-11-26：改 `internal/gateway` 后进程 pid 换新、新端点直接可用），重启时正在跑的会话会被打断
- 会话 / 频道 / 知识库 / 飞书记录 / 图片 / loop 检查点持久化到用户数据目录
- 一条命令交叉编译 macOS / Windows / Linux

### 没做

- ✅ **检查器的「改动」** —— 显示当前会话工作目录的真实未提交改动（与 `/diff` 相同），可打开统一 diff；没有改动会直接说明。没有单独的「任务」页，也不另建一套任务模型；计划任务仍在计划页
- ❌ **API Key 迁到钥匙串** —— 全局配置在 `config.json`（权限 600），会话级模型配置和飞书 Secret 也是明文落盘
- ✅ **会话历史改 SQLite** —— 完整历史在 `sessions.db`；首次启动会从 `agents.json` 迁入并改名为 `agents.json.bak`
- ❌ **agent id 改 ULID** —— 仍是 `agent-<时间戳>`
- 🔴 **未签名** —— 分发给别人会被 Gatekeeper / SmartScreen 拦。开发版 ad-hoc 签名还会让 macOS 每次构建后重问钥匙串，`bash tools/dev-sign.sh` 可建一个固定身份，之后用 `npm run dev:signed`
- ❌ **composer 未抽成模块** —— 单聊/群聊各一个输入框，切换会话丢草稿
- ❌ **失败排查还没做进界面** —— 目前靠 `python3 tools/runs.py` 看运行记录与失败的工具调用

---

## 快速开始

需要本机已安装 Git、Go 和 Node.js（生成 IPC 绑定需要 Node ≥ 22.6，或使用 Bun）。在仓库根目录：

```bash
npm install
npm run dev          # mygo dev：热重载开发桌面
npm run cli          # 日常终端入口：同一个内核，不加桌面窗口
```

打包：

```bash
npm run build:app    # 跳过安装器，只出 .app（macOS）
npm run build        # 完整产物：macOS dmg / Windows exe / Linux deb+rpm+AppImage
```

MyGo 不需要 cgo，**任意平台都能从任意机器编译**；只有签名与磁盘镜像需要 macOS。当前**没有经过平台签名的安装包**：自己编译的 Windows exe / macOS 应用在别人机器上可能被 SmartScreen 或 Gatekeeper 拦截，这是已知限制，不是已经解决的分发能力。

本地 llama.cpp 不在应用进程里。需要时另起 `llama-server`（默认 `http://127.0.0.1:8080`），设置里选「本地 llama.cpp」。

验证：

```bash
npm run verify       # tsc + go vet + go test -race + playwright
```

### 在 Windows 上运行

没有单独的已签名安装程序。常见用法：

1. 安装 Git、Go、Node.js（≥ 22.6），把仓库克隆到一个项目目录（不要放在用户主目录或桌面本身）。
2. 在仓库根目录打开终端，执行 `npm install`。
3. 日常用终端：在目标项目目录里执行 `npm run cli`（等价于 `go run . -headless`）。第一次会提示配置模型。
4. 要开桌面窗口：`npm run dev` 做开发，或 `npm run build` 得到 Windows exe 后再运行。该 exe **未做平台签名**，SmartScreen 可能警告；这不是官方安装渠道。
5. 配置写在 `%APPDATA%\multi-agent-desktop\config.json`（权限按系统默认）。不要把 API Key 提交进仓库。

可选：把可执行文件命名为 `mad.exe` 时会默认进入 CLI 模式，这只是别名，不是主入口。日常请用 `npm run cli` 或 `go run . -headless`。

### 命令行用法

桌面和命令行共用同一个 Go 内核。日常入口是 **`npm run cli`**（或 `go run . -headless`）。**目录语义按终端惯例**：在哪个目录启动就以哪个目录为准。

```bash
cd ~/proj && npm run cli                      # 在 ~/proj 开会话，直接聊
npm run cli -- -p "解释这个函数"              # 只问一次，打完退出
npm run cli -- -p "解释这个函数" --output-format json
                                              # 只问一次，stdout 只打一条 JSON，方便脚本
npm run cli -- -C ~/proj -m 2                 # 换目录、换第 2 个已保存模型
npm run cli -- -resume                        # 接着当前目录最近的会话
npm run cli -- -h                             # 全部参数
```

等价写法：`go run . -headless …`。打包出来的 `multi-agent-desktop-app -headless …` 也可以，但日常请以前两式为准。

`-p` / 无 TTY 的一次性提问：默认把模型回答打到 stdout，过程信息走 stderr。需要脚本解析时加上 `--output-format json` 或 `--json`，stdout 只有一条对象，例如 `{"ok":true,"text":"…","code":"ok","agentId":"…"}`。失败时 `ok` 为 false，`code` 为 `error` / `approval_denied` / `canceled`，进程以非 0 退出（审批因没有交互终端被拒绝时为 2）。没有 TTY 时写操作审批仍会拒绝，不会在脚本里偷偷放行；需要自动执行请先把该会话设为 `auto` 或 `full`（`full` 危险，用完切回去）。

会话内常用指令：`/new`、`/add-dir <路径>`（加附加工作区根）、`/mode ask|auto|full|readonly|plan`（审批模式，与 Shift+Tab 相同）、`/model`、`/resume`、`/worktree`（查看隔离；`merge` 合回，`discard` 丢弃）、`/tools` 或 `Ctrl+O`、`/copy [序号]`、`/clear`、`/stop`（或 `Esc`）、`/quit`。`/cd` 已移除：换工作目录请在目标目录下重新启动 cli。

多行编辑支持 `Alt+Enter` / `Ctrl+J` 换行与 `↑/↓` 历史。图片可以 `Ctrl+V` / `Alt+V` 从剪贴板粘贴，或 `/paste <路径>`；终端里预览是「附图」chip，不是把像素画进画面。写操作审批弹按键卡片（`y` 允许本次 / `a` 本会话记住 / 有工作区根时 `p` 本项目总是允许 / `n` 拒绝）；卡片标明申请方和原因，决定后会在对话里留下一行结果。切换会话或重新打开终端时，还没决定的卡会重新出现。TUI 进程日志落在 `$TMPDIR/mad-cli.log`，不插进画面。

飞书消息只由桌面进程接收：只跑 `npm run cli` 时收不到飞书消息。

---

## 架构

### 进程模型

**单 Go 进程**。前端不通过 WebSocket 通信，而是 MyGo 的 typed IPC：
Go 侧 `mygo.Bind(api)` 暴露方法，`mygo.NewEvent[T](name)` 声明事件，
`mygo generate` 生成 `src/mygo.ts`——**编译期类型安全，零手写桥接**。

```
┌──────────────────────────────────────────────────────────┐
│ Go 主进程                                                │
│  main.go              mygo.Bind + 主窗口 + 事件声明       │
│  internal/agent       会话、Queue/Worker、父子、学习摘要   │
│  internal/loop        进程内循环：停止、预算、检查点       │
│  internal/runtime     统一运行时协议；native / ACP 适配器   │
│  internal/tool        工具注册；builtin 文件/bash，web 浏览器 │
│  internal/channel     频道、回合判定、领域板               │
│  internal/knowledge   知识库（JSONL）                     │
│  internal/llm         mock / llama.cpp / ollama / 兼容网关 / Qoder │
│  internal/feishu      多机器人长连接、权限、房间记录        │
│  internal/browser     内置浏览器窗口                      │
│  internal/pty         手动执行的 shell                    │
│  internal/gateway     网关端口抽象、HTTP/SSE（嵌入式，随桌面启动）  │
│  internal/memory      会话日志：SQLite FTS5 + 自动写入 + memory_search（默认当前会话） │
│  internal/scheduler   心跳调度、持久化、静默、限频、退避          │
├──────────────────────────────────────────────────────────┤
│ React 19 前端（Vite）                                     │
│  src/mygo.ts          生成的 typed client                 │
│  src/lib/useBackend   状态管理 + 事件订阅                  │
│  src/components/*     主窗口 UI                           │
└──────────────────────────────────────────────────────────┘
```

内置浏览器是单独的一块 WebView。浏览器页面不可信，不并进主窗口。

### 分层职责

| 层 | 位置 | 职责 |
|---|---|---|
| 绑定层 | `main.go` 的 `API` | 参数校验、错误转换、事件发射，不做业务判断 |
| 业务层 | `internal/agent`、`internal/loop`、`internal/channel`、`internal/knowledge`、`internal/feishu` | 会话、循环、回合、知识、飞书 |
| 运行时层 | `internal/runtime`、`internal/runtime/acp` | 统一事件协议；native loop 与外部 ACP Agent 共用同一个 `Session` |
| 边界层 | `internal/gateway` + `internal/gateway/host` | 嵌入式 HTTP/SSE；默认只接管 `web`，接 Manager / approval.Center / 桌面数据目录 Binder；飞书仍走 `feishu.Hub`，不重复回复 |
| 辅助包 | `internal/memory`、`internal/scheduler` | SQLite FTS5 会话日志（自动写 agent.message、去重/限流、`memory_search` 默认查当前会话）；30s 心跳调度、interval/cron、持久化、静默/限频/退避 |
| 基础设施 | `internal/llm`、`internal/tool`、`internal/browser`、`internal/pty` | 外部依赖 |

运行时协议单独成文：**[docs/runtime-protocol.md](docs/runtime-protocol.md)**。

**「谁该回」的判定**统一在 `channel.DecideReplies` 一个纯函数里，
绑定层只负责投递与回填，不重复实现规则。

### 并发模型

每个 agent 一个 goroutine 消费自己的队列：

```
Prompt → queue(chan, 32) → workerLoop → executeNativeRuntime(native) | executeACP | executeMock → idle/queued
```

- native 的每一轮都经 `rt.Native`：`Prompt` 提交即返回，事件走 `EventSink`，`turn.finished` 收尾，`Close` 结束；loop 只是它的执行体，不再直接向界面发事件
- 选了 ACP 的会话每轮起一个子进程，`session/cancel` + 杀进程组回收；`runtimeState`（starting / running / idle / error）只存在进程内，重启回到未启动

- 队列满时 `Prompt` 返回错误，不静默丢弃
- `StopAgent` 取消当前执行并清空队列
- 状态机：`idle → queued → running → idle | error`，另有 `blocked` 表示在等人。一轮正常结束回到 `idle`（队列里还有消息则为 `queued`），不会停在 `done`
- 正在跑的这一轮，用户新发的本会话消息会立刻接住：停下就停掉当前和子会话；补充或改方向会取消正在生成或在跑的工具并接管这一轮；旁边问一句会先回答、后台工作继续。群消息先进 `later`，这轮结束再入队

### 数据存储

都在用户数据目录（`~/Library/Application Support/multi-agent-desktop` /
`%APPDATA%\multi-agent-desktop` / `$XDG_DATA_HOME/multi-agent-desktop`）：

| 文件 | 内容 | 写入方式 |
|---|---|---|
| `config.json` | 全局模型配置、已保存的 provider、默认目录、可选的 `search`（网上搜索）、`commandTimeoutMs`（命令默认超时，毫秒）、飞书机器人（含 API Key 与 App Secret） | 全量，tmp + rename，权限 600 |
| `sessions.db` | 会话、完整历史、会话级配置（含会话级 API Key）、`ParentID`、工作树与权限档 | SQLite（WAL）；按会话行事务写入。与记忆库 `memory.db` 不是同一个文件 |
| `agents.json.bak` | 迁入 SQLite 前的整份 JSON 备份 | 首次成功迁移后由 `agents.json` 改名而来，之后不再写入 |
| `channels.json` | 频道、消息、回合策略、接话人 | 全量，tmp + rename |
| `knowledge.jsonl` | 知识笔记 | 追加写，删除时整体重写 |
| `feishu-rooms.json` | 飞书群和私聊记录、绑定的本机会话 | 飞书包自己落盘 |
| `browser-page.json` | 内置浏览器上次的地址和页面状态 | 关窗或重开时读回 |
| `images/` | 对话和飞书里的图片字节 | 按 id 存文件 |
| `loop/runs/` | 进程内循环的检查点 | 按运行 id 读写 |
| `acp/<agentId>.jsonl` | 外部 ACP Agent 的原始收发帧（会话开了 trace 才写） | 追加写，含仓库内容与命令，只留本地 |
| 窗口位置尺寸 | 主窗口 | MyGo 管理 |

---

## 模型配置

默认 provider 是 `mock`：回复由本地规则生成，**不是真实分析**，用来验证
多 agent 并行 / 流式渲染 / 会话隔离 / 中断这几件事。选了 loop 又配成 mock，
或模型名为空，这一轮会直接报「这个会话还没有模型」。

### 云端 API

设置里选 OpenAI / DeepSeek / Claude，填 Base URL + API Key。Claude 走兼容网关，不是 Anthropic 原生接口。Qoder 可以点「授权登录」，也可以填写 `pt-` 开头的 Personal Access Token 或访问令牌。

### 环境变量

环境变量会覆盖配置文件里的同名字段（未设置的不受影响）：

```bash
MAD_LLM_PROVIDER=qoder
MAD_LLM_BASE_URL=https://api3.qoder.sh
MAD_LLM_MODEL=DeepSeek-V4-Pro
MAD_LLM_API_KEY=sk-...
MAD_WORK_DIR=/path/to/project
MAD_COMMAND_TIMEOUT_MS=180000
```

### 配置存在哪

```
<用户数据目录>/config.json       ← 全局模型配置与默认目录，权限 600
<用户数据目录>/sessions.db       ← 会话与完整对话历史（SQLite，权限 600）；与 memory.db 分开
<用户数据目录>/memory.db         ← 会话日志：SQLite + FTS5（自动写入、去重、限流；检索默认当前会话）
<用户数据目录>/schedules.json    ← 计划任务：原子写，重启恢复运行态
<用户数据目录>/gateway-bindings.json ← 网关渠道绑定
```

| 平台 | 路径 |
|---|---|
| macOS | `~/Library/Application Support/multi-agent-desktop/config.json` |
| Windows | `%APPDATA%\multi-agent-desktop\config.json` |
| Linux | `$XDG_DATA_HOME/multi-agent-desktop/config.json` |

设置面板底部会显示实际路径。文件是人可读的 JSON，可手动编辑；
损坏时会被备份为 `.corrupt` 并以默认值启动，不会导致应用起不来。

---

## 设计系统

> 完整的界面规范见 **[docs/skills/ui-design.md](docs/skills/ui-design.md)** ——
> token 命名、亮色/暗色陷阱、动效、空状态、无障碍，以及本项目踩过的具体坑。
> 改 `.tsx` / `.css` 前建议先读它。


`src/index.css` 定义设计 token，`src/styles/components.css` 提供 `c-*` 组件类。
组件内**禁止硬编码色值**，一律走变量。

```
--bg-{base|chrome|surface|elevated|inset}     背景层级
--border-{subtle|default|strong|focus}        边框
--text-{primary|secondary|tertiary|disabled}  文字层级
--{success|warning|danger|info}-{,dim,border} 语义色三件套
--diff-{add,del}-{bg,text}                    diff 专用
--agent-1..6                                   agent 身份色
--space-1..8 (4px 基准)  --text-xs..xl  --radius-sm..full
```

改主题只需改 `:root` 一处。

---

## 目录

```
multi-agent-desktop/
├── main.go                 ← 入口：mygo.Bind、窗口、事件声明、飞书/浏览器接线
├── mygo.config.ts          ← 应用名 / 版本 / 打包配置
├── internal/
│   ├── agent/              ← 会话、Queue/Worker、父子、学习摘要、loop 接线
│   ├── loop/               ← 进程内循环、预算、检查点
│   ├── runtime/            ← 统一事件协议；native 适配器；acp/ 外部接入
│   ├── tool/               ← 工具协议；builtin/ 文件、bash、grep/glob/apply_patch，web/ 内置浏览器
│   ├── channel/            ← 频道、回合判定、transcript、领域板
│   ├── knowledge/          ← 知识库存储与注入
│   ├── llm/                ← mock / llama.cpp / ollama / 兼容网关 / Qoder
│   ├── feishu/             ← 多机器人、权限、房间记录
│   ├── gateway/            ← 端口抽象、HTTP/SSE、绑定与回执；host/ 嵌入桌面装配
│   ├── gateway/host/       ← Session/Approval/Sender/Binder 真实接线（嵌入式）
│   ├── memory/             ← SQLite FTS5：events / notes / facts
│   ├── scheduler/          ← 心跳调度、静默时段、限频、失败退避
│   ├── browser/            ← 内置浏览器窗口
│   ├── config/             ← config.json
│   ├── pty/                ← 手动执行的 shell
│   ├── proc/               ← 进程组与 shell 选择
│   ├── workdir/            ← 工作目录是否过宽
│   └── privacy/            ← macOS 隐私权限查询
├── cmd/
│   └── mad-gateway/        ← 独立常驻入口（后续形态；当前由桌面 main.go 内嵌启动）
├── src/
│   ├── mygo.ts             ← 生成的 typed client（勿手改）
│   ├── App.tsx             ← 主窗口入口
│   ├── lib/useBackend.ts   ← 状态管理 + 事件订阅
│   ├── components/         ← UI（含舰队、检查器、飞书房间、模型选择）
│   └── index.css           ← 设计 token
├── e2e/                    ← Playwright 冒烟测试
├── docs/
│   ├── design.md           ← 架构、并发模型、交互设计
│   ├── runtime-protocol.md ← 内部运行时协议与 ACP 接入
│   ├── runtime-api-contract.md ← native/ACP 的字段、API、事件与错误契约
│   └── reviews/            ← 架构评审历史存档（不是当前行为）
└── specs/                  ← 特性决策记录
```

---

## 已知限制

- **Mock 回复是占位的**，别当真实分析看
- **检查器「改动」页已接真实工作区数据**。看到的是当前会话检出里的未提交改动（及必要时本会话文件工具检查点），与 CLI `/diff` 同一来源；写操作的审批 diff 仍在审批卡里出现。没有单独的「任务」页
- **shell 会流式输出，并有真实超时**。模型的 `bash` 和界面上手动执行的命令，跑着时就会把 stdout/stderr 推到 CLI 和桌面。默认 120 秒后杀进程组，并带上已经打出来的输出返回「超时」；用户取消则标成「已停止」，两者不会混。单次 `bash` 可用 `timeout_ms` 改上限，全局默认见 `config.json` 的 `commandTimeoutMs` 或 `MAD_COMMAND_TIMEOUT_MS`
- **shell 不读登录脚本**。macOS / Linux 用 `zsh -dfc`（没有 zsh 时用 `sh -c`）；Windows 用 `powershell.exe -NoProfile -NonInteractive`，模型应写 PowerShell，不要写 bash。登录脚本会去碰桌面、文稿、下载，macOS 就按文件夹反复弹权限。工作目录不能是主目录、盘符根（如 `C:\`）、`/`，也不能是桌面、文稿、下载、图片、影片、音乐这些文件夹本身；放在其中的项目子目录可以
- **危险命令拦截是最小规则集**，不是沙箱。变量拼接、脚本内部绕过的写法覆盖不到；审批卡是最后一道人工闸门
- **网关已内嵌进桌面（仅接管 `web`）**。应用启动即起 HTTP/SSE（默认 `127.0.0.1:8780`，`MAD_GATEWAY_ADDR` / `MAD_GATEWAY_TOKEN` 可改），退出即关；Session/Approval/Sender/Binder 四项已接真实实现，端口占用只记日志不阻断桌面。飞书聊天与审批仍走现有 `feishu.Hub`，网关对 feishu 入站返回 409、对飞书绑定回复跳过，避免重复。
- **会话日志 / 调度已内嵌进桌面**。日志库是 `<数据目录>/memory.db`（SQLite + FTS5），只自动写入 `agent.message` 的 user/assistant 文本（跳过 delta/工具/思考，8000 字截断、按 agent 每分钟 60 条限流、哈希去重）；`memory_search` 默认检索当前会话的事件日志，不是知识库，也不是长期记忆或以前的结论；显式传入 `agentId` 或设置 `all=true` 并带上 query 才查更广范围。计划任务持久化在 `<数据目录>/schedules.json`，30s 心跳，支持 interval 与 5 字段 cron-lite；默认 23:00–08:00 静默，失败指数退避；任务只入队 `Manager.Prompt`，不自动批准工具，审批超时/只读模式 fail-closed。`cmd/mad-gateway` 独立常驻形态仍留到后续。
- **审计只落文件**，界面还没有只读的审计页。日志在用户数据目录的 `audit.jsonl`
- **worktree 只在 git 仓库里生效**。不是仓库的文件夹开不了隔离，Supervisor 会自动退回共用目录，并在汇总里写明。默认不会自动隔离；只有显式隔离才需要 `/worktree merge` 或 `/worktree discard` 收尾，否则会留下 `.mad-worktrees` 目录和 `mad/` 分支
- **豆包 CLI 一次只能跑一件任务**。同一个账号已经有任务在跑时（比如正在用豆包办公本身），新的 `doubao -p` 会排队或等不到结果；停止按钮会杀掉整组进程。装 CLI 用 `npm i -g @bytedance/doubao-cli`，找不到原生命令时可用 `MAD_DOUBAO_BIN` 指定路径
- **前缀缓存只做了静态前缀稳定，未打 `cache_control`**。系统提示已拆静态段（身份/规则/边界声明）+ 动态段（工作区根/渠道提示/会话级注入块），静态前缀同一运行内逐字节一致；但本仓没有原生 Anthropic 客户端，`claude` 也走 OpenAI 兼容网关，请求体里没有 `cache_control` 标记。OpenAI 兼容 / DeepSeek 靠服务端自动前缀缓存；待接 Anthropic 原生客户端后在静态段末尾补标记
- **ACP 只传文本**。本轮不会把图片/附件随 prompt 发给外部 Agent；ACP 的 plan / usage 事件不展示，上下文用量仍按消息粗估
- **ACP 每轮一个进程**。换轮要重新握手，首字延迟比 native 高；空闲时不保留后台进程，也因此不存在「进程还活着但界面不知道」的悬挂状态
- **ACP 运行状态不落盘**。`runtimeState` / `runtimeError` 只在进程内，重启后显示未启动；失败原因随 `agent.error` 留在对话里
- **API Key 与飞书 Secret 明文落盘**（`config.json` 权限 600，会话级 Key 在 `sessions.db` 的会话载荷里）—— 计划迁移到系统钥匙串
- **会话历史在 `sessions.db`**。旧的整份 `agents.json` 会在首次启动时迁入并改名为 `agents.json.bak`；界面仍只拿当前会话的最近一页

---

## 开发约定

- 改 Go 结构体后跑 `npx mygo generate` 重新生成 `src/mygo.ts`（需要 Bun 或 Node.js ≥ 22.6；Node 20 会直接报错）
- `src/mygo.ts` 是生成文件，**不要手改**
- 跨 goroutine 的返回值必须是副本（`channel` 包的 `clone()`），不要泄漏内部指针
- 新增事件必须同时有前端订阅，否则 `TestEveryBackendEventIsSubscribed` 会失败
- 提交前跑 `npm run verify`（含 `go test -race`）；改完先 `verify`，不要拿"编译过了"当完成

---

## License

Apache License 2.0（见根目录 `LICENSE`）。
终端界面组件 `internal/clitui` 部分改编自 `oschina/mothx`（MIT，见 `internal/clitui/THIRD_PARTY_NOTICES.md`）。
小鲸鱼素材来自 `dsh-deepseek-pet`，授权见其 `ASSET_LICENSE.md`。
