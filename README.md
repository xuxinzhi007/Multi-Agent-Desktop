# multi-agent-desktop

多 Agent 编码助手：在终端里用自然语言改代码、查仓库、跑命令。也可以开一个桌面窗口，和命令行共用同一个 Go 内核。

日常入口是命令行。桌面是可选界面，不是另一套程序。

## 运行

装好之后，在项目目录里执行 `mad`。当前目录就是工作区。第一次会提示配置模型。看版本用 `mad version`，有新版本时按它写的 `mad update`。

Windows（PowerShell）：

```powershell
irm https://github.com/xuxinzhi007/Multi-Agent-Desktop/releases/latest/download/install.ps1 | iex
```

macOS / Linux：

```bash
curl -fsSL https://github.com/xuxinzhi007/Multi-Agent-Desktop/releases/latest/download/install.sh | sh
```

装完要新开一个终端，再输入 `mad`。程序放在用户目录（Windows 是 `%LOCALAPPDATA%\mad\`，macOS / Linux 是 `~/.local/bin/`），并把这个目录写进用户 PATH。不需要管理员。当前没有代码签名，Windows 第一次打开可能被系统拦截。

常用参数：

```bash
mad -p "解释这个函数"     # 只问一次，打完退出
mad -resume               # 接着当前目录最近的会话
mad -C ~/proj -m 2        # 换目录、换第 2 个已保存模型
mad -h                    # 全部参数
```

在这个仓库里开发，需要本机已安装 Git、Go 和 Node.js（生成 IPC 绑定需要 Node ≥ 22.6，或使用 Bun）：

```bash
npm install
npm run cli                 # 等价于 go run . -headless
npm run cli -- -C ~/你的项目
```

可选桌面窗口：开发用 `npm run dev`，打包用 `npm run build`（含 NSIS 安装包）或 `npm run build:app`（仅可执行文件，跳过安装包）。当前没有经过平台签名的安装包，自己编译的应用在别人机器上可能被系统拦截。

> 关于 `mygo_windows_amd64.syso`：它是 `mygo build` / `mygo dev` 在 Windows 编译前临时写进主包目录、编译后立即删除的 COFF 资源文件（图标 / manifest / 版本信息），因此被 `.gitignore` 的 `*.syso` 忽略。它不是 `go build ./...` 的输入——干净 checkout 里没有它也能直接通过 `go build`；只有要给桌面可执行文件嵌入图标与版本信息时，才由 mygo 现场生成。想从干净 checkout 一条命令产出 Windows 可执行文件（并顺带验证 Go 编译），跑 `npm run build:windows` 即可。

## 怎么用

直接用自然语言说要做什么。读写文件、搜索代码、查看改动、检索网页、调用技能，模型会自己选用工具，不必先记一套斜杠命令。

斜杠命令留给控制台本身，例如：

| 命令 | 作用 |
|---|---|
| `/mode` / Shift+Tab | 切换权限档 |
| `/model` / Ctrl+K | 切换模型 |
| `/new`、`/resume` | 新建或恢复主会话 |
| `/agents` / Ctrl+PgUp、Ctrl+PgDn | 查看或切换到子会话（命令行顶部的会话标签） |
| `/stop` / Esc | 停止当前正在看的这一轮 |
| `/quit` | 退出 |
| `/status`、`/context`、`/diff` | 查看状态、上下文占用、工作区改动 |
| `/undo` | 撤回上一轮对话或文件改动 |

`/review`、`/init` 只是预写好的快捷方式。你也可以直接说「审查这些改动」或「为这个仓库生成 AGENTS.md」，效果相同。

进行中再说话：问进度或旁问会先短答，当前工作继续；改方向会接管当前这一轮；新的正经任务会开到后台会话里跑，可用顶部标签或 `/agents <名字>` 切进去。说「全部停止」才会连子会话一起停。需要贴图时用 Ctrl+V / Alt+V（快捷键到不了再用 `/paste`）。

## 权限与审批

每个会话有一档权限，可用 `/mode` 或 Shift+Tab 切换，并随会话保存：

| 档位 | 含义 |
|---|---|
| `ask` | 每次写操作都询问 |
| `auto` | 默认档。工作区内的文件修改直接执行；命令仍要确认 |
| `full` | 写文件和命令都不再询问。工作目录边界和危险命令拦截仍然有效 |
| `readonly` | 只读。写操作直接拒绝 |

工作目录仍是硬边界，权限档不能把它放开。危险命令始终拦截，不受档位影响。

出现审批时，可以选择：拒绝、允许一次、本会话允许；有工作区根时还可以选「本项目总是允许」。没有交互终端（例如脚本里的 `-p`）时，写操作审批会被拒绝，不会偷偷放行。需要命令也不再询问时，把该会话设为 `full`。旧的 `plan` 按 `readonly` 处理。

## 数据放在哪

配置和会话数据在本机用户数据目录，不在你的项目仓库里：

- macOS：`~/Library/Application Support/multi-agent-desktop/`
- Windows：`%APPDATA%\multi-agent-desktop\`
- Linux：`$XDG_DATA_HOME/multi-agent-desktop/`（未设置时为 `~/.local/share/multi-agent-desktop/`）

其中 `sessions.db` 保存会话和完整对话历史，`config.json` 保存全局配置（权限 600），`memory.db` 是自动记下的会话日志（可供检索，不会当作长期结论）。

如果你以前用过会写 `agents.json` 的旧版本：第一次用现在这个版本时，会把旧数据迁进 `sessions.db`，并把原文件改名为 `agents.json.bak`。请先留着这份备份。不要在同一数据目录里混用旧版本和新版本。

## 技能与 MCP

默认只加载当前工作区和本应用自己的技能、MCP 配置。其他工具（例如 Cursor、Claude）的全局目录不会自动引进来；若要使用，需在配置里明确打开外部来源，或设置相应的环境变量。

系统提示里只放技能的名字和一句说明。需要全文时，直接在对话里点名即可，也可以用 `/技能名` 激活。

## 接下来

新人上手的流程图见 [docs/onboarding.md](docs/onboarding.md)。分主题流程图见 [docs/flows/README.md](docs/flows/README.md)。贡献者、架构和已经落地的行为说明见 [docs/design.md](docs/design.md)。

许可证为 Apache License 2.0（见 `LICENSE`）。
