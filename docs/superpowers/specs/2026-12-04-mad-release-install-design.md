# mad：打 tag 发布、一条命令安装、命令更新

**日期**: 2026-12-04

给别人用的入口是下载下来的 `mad`。仓库里开发仍用 `npm run cli` / `npm run mad`（都是 `go run . -headless`）。桌面窗口、代码签名、winget / scoop 不在这次里。

`headless.go` 的 `isMadCommand` 已经规定：可执行文件名是 `mad` 或 `mad.exe` 时默认就是命令行，不必再写 `-headless`。发布文件就用这个名字。

## 1. 别人怎么装

仓库保持公开，否则下载要令牌。版本是 git tag，形如 `v0.1.0`。推 tag 之后 GitHub Actions 编出三个系统的命令行程序，连同校验和、安装脚本一起挂到这个 tag 的 Release。

安装目录不进系统目录，不要求管理员：

| 系统 | 程序放在 | PATH |
|---|---|---|
| Windows | `%LOCALAPPDATA%\mad\mad.exe` | 用户级 `Path`，不改系统级 |
| macOS / Linux | `~/.local/bin/mad` | 这个目录还不在 PATH 里时，往当前用户的登录配置加一行 |

Windows 在 PowerShell 里执行：

```powershell
irm https://github.com/xuxinzhi007/Multi-Agent-Desktop/releases/latest/download/install.ps1 | iex
```

macOS / Linux：

```bash
curl -fsSL https://github.com/xuxinzhi007/Multi-Agent-Desktop/releases/latest/download/install.sh | sh
```

脚本做四件事：取 `releases/latest`，下载本机对应的 `mad`，按校验和核对，把目录写进用户 PATH。目录已经在 PATH 里就不再加一遍。装完打印两句：当前版本，以及「新开一个终端，输入 mad」。正在用的这个窗口还看不到刚写上的 PATH。

再跑一次同一条命令就是重装当前最新版，PATH 不重复。

## 2. 第一次打开

新开终端后：

```text
mad
```

当前目录就是工作区，和现在的 `-C` 规则一样。还没有模型时，沿用现在的配置提示。

启动时打一行，不写进对话：

```text
mad v0.1.0
```

能在两秒内问到 GitHub 且有更新时，再加一行：

```text
有新版本 v0.2.0，更新：mad update
```

问不到（离线、超时、接口失败）就只有版本那一行，不挡启动。一次性提问 `mad -p "..."` 不访问网络。版本字符串是 `dev` 的本地构建不检查更新。

版本号用编译参数写进 `main.version`，发布构建是 tag，本地 `go run` 是 `dev`。桌面界面仍用 `mygo.App.Version()`，两套互不替换。

## 3. 命令

就这两条，在进对话之前执行：

| 命令 | 作用 |
|---|---|
| `mad version` | 打印本机版本。发布构建顺带问一次有没有更新，有则印出 `mad update` |
| `mad update` | 下载同一仓库最新 Release 里本机的 `mad`，校验通过后换上 |

`mad update` 的结果只有三种句子：

- `已经是最新的 v0.1.0`
- `已更新到 v0.2.0，重新打开 mad`
- `这是开发构建，不从 GitHub 更新`（`go run`、或文件不在安装目录里）

更新不在对话进行中替换正在跑的程序。看到启动提示后退出，再执行 `mad update`。Windows 上正在运行的 exe 不能直接覆盖：先把现文件改名为 `mad.exe.old`，新文件就位，下次启动删掉旧文件。校验和不对就停，留下原来的程序。

对话里不加 `/update`。更新只认外面的 `mad update`。

## 4. Release 里有什么

tag `v*` 触发的 workflow 产出：

- `mad_windows_amd64.exe`
- `mad_darwin_amd64`、`mad_darwin_arm64`
- `mad_linux_amd64`
- `checksums.txt`（sha256）
- `install.ps1`、`install.sh`（从仓库 `scripts/` 原样放上，这样 `releases/latest` 的脚本和这次的二进制是一套）

脚本按 `GOOS` / `GOARCH` 选上面的文件名。没有的组合直接说明不支持，不下载别的架构充数。

## 5. 文档

使用说明改成「别人用 `mad`，在仓库里开发用 `npm run cli`」。

- `README.md`：运行一节把安装命令放在前面，开发命令留在后面。
- `docs/onboarding.md`：入口改成 `mad`；工具结果一节改成现在的行为（一页展示预算、`完整：是/否`、用 `cursor` 续读），删掉 8KB 头尾和 `read_file` 默认 2000 行；审批图的档位写成 `ask` / `auto` / `readonly`；飞书改成配置了机器人再连接。细节仍指向 `docs/flows/tool-results.md`。
- `docs/flows/README.md`：日常入口改成 `mad`。
- `docs/flows/approval.md`：图上的「只读 / 计划」改成这三档，正文已经是三档，图跟上。

`docs/research/` 和已落地的设计文不动。`docs/design.md` 只改还在写旧入口或旧权限档的句子，不重写架构。

## 6. 这次不做

- 代码签名。Windows 第一次打开仍可能被系统拦截，README 保留这句话。
- winget、scoop、`go install`。模块名仍是 `multi-agent-desktop`，不改成 GitHub 路径。
- 桌面安装包。`npm run build` 保持开发者自己打包。
- 启动时自动下载。只提示，由人执行 `mad update`。
- 进对话之后热替换当前进程。

## 7. 怎么验收

- 文件名 `mad.exe` 不带 `-headless` 进入命令行；别的文件名行为与现在相同。
- `mad version` 在版本为 `dev` 时不访问网络，并说明这是开发构建。
- 用本地假的 Release 接口：有更新时 `mad version` 印出 `mad update`；`mad update` 在校验和一致时换上新文件，不一致时原文件还在。
- 安装脚本对同一 PATH 条目只写一次。
- README 和 onboarding 不再出现「超过 8KB 只留头尾」和「`read_file` 默认 2000 行」。
