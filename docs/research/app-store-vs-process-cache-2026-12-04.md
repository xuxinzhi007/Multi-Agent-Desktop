# 应用目录和进程缓存（2026-12-04）

问题：会话是不是已经存在应用自己的目录里；现在关进程就丢的那份缓存，要不要也写进这个目录。

结论：会话、飞书配置、房间记录已经在应用目录。关进程就丢的应用令牌缓存不该再落一份盘。它两小时就过期，应用密钥已经在 `config.json` 里，下次用时重新取即可。值得考虑落盘的只有「失败重试」和「展开全文」这两份还挂在卡片上的载荷，现在只在内存里。

## 应用自己的目录

`mustDataDir`（`main.go`）在 macOS 上是 `~/Library/Application Support/multi-agent-desktop`。没指定项目时的草稿目录是这里的 `workspace/`（`defaultWorkDir`），不在仓库里。

| 内容 | 文件 | 来源 |
|---|---|---|
| 会话名单和消息 | 同目录 `sessions.db`（打不开库时才退回 `agents.json`） | `internal/agent/persist.go` |
| 飞书应用配置、用户令牌 | `config.json` | `main.go` 打开 `config.FileName`；`api_feishu.go` 的 `persistUserToken` |
| 群和私聊记录 | `feishu-rooms.json` | `holdFeishuHub` 里 `SetLog` |
| 还没收掉的卡片正文 | `feishu-live.json` | `internal/feishu/log.go` 的 `livePath` |
| 图片、工具原文、技能、审计 | `images/`、`observ/`、`skills/`、`audit.jsonl` | `main.go` |

会话工作区如果绑了一个仓库，写进仓库的只有这个会话改的项目文件。飞书配置和房间记录不跟着工作区走。

## 只活在进程里的

应用令牌缓存在 `internal/feishu/link.go` 的 `tokenValue` / `tokenExpire`。键是应用 ID 加密钥，飞书返回的 `expire` 大约 7200 秒，缓存再提前一分钟作废。进程退出这块内存就没了。下次启动用 `config.json` 里的密钥重新调 `tenant_access_token/internal` 即可，不依赖上次留下的令牌。

同一进程里被飞书拒绝时，`callTenant` 会丢掉这块缓存再取一次。这解决的是「进程还活着，缓存里的令牌已经不能用」，不是「进程关了要靠磁盘把旧令牌捡回来」。

用户令牌不是这只缓存。access、refresh、到期时间写在 `config.json`，刷新时 `Service.cred` 还会改正在跑的那份配置。关进程再开，读的是文件里的令牌。

另外几块也只在 `Service` 的内存里（`internal/feishu/service.go`）：

- `retries`：失败卡片的原始消息，重试按钮靠它重新入队
- `fullTexts`：超长答案的全文，展开按钮靠它
- `groupBusy` / `groupRounds`：这个群正在跑、这一分钟发了几轮
- `throttles`：同一张卡两次刷新的间隔

进行中的卡片正文已经在 `feishu-live.json`。进程重启后 `closeStale` 用这份正文收尾，不把已经写出来的内容抹掉（`Remember` / `SetCardBody` 的注释）。重试和展开的载荷没有这份文件，进程一关，这两颗按钮就对不上原消息。

## 写回从什么时候开始失败

执行端进程从 2026-12-02 15:53 起一直没退出（`executor.log` 同一份，进程启动时间与之相符）。

| 时间 | 飞书怎么回 |
|---|---|
| 12-02 16:00 到 12-03 19:40 | 令牌有效。历史接口能返回业务错误：缺 `im:message.group_msg`，或机器人不在群里 |
| 12-03 20:17 起 | 同一批接口变成 `99991663 Invalid access token`。读历史、权限、回复、表情都是这句 |
| 12-04 11:30 | 私聊「检查一下你现在的最新权限吧」：终端已在跑，`feishu reaction` 和 `feishu reply` 仍是这句。群聊走同一条写回 |

长连接和写回不是一把令牌。事件还在进，所以终端看得到、会话也在执行。卡片和表情用的是内存里的应用令牌，被拒之后这个进程不会改用磁盘上更新过的配置。`config.json` 和 `~/.feishu-mcp/credentials.json` 在 12-04 11:31 又写过一次，正在跑的进程用不上。

换飞书 CLI 不能解决这件事。CLI 适合主动发一条消息，收群消息、更新那张进度卡片仍然是这只机器人的长连接。令牌被拒时，CLI 用的是同一份应用密钥。

## 建议

应用令牌不要写进应用目录。它是短命的调用凭证，密钥已经在 `config.json`。再存一份令牌，关进程后多半已经过期，还多一个要保护的密钥文件。进程内缓存加上被拒后丢弃重取，就是它该有的寿命。

会话不用搬。已经在 `sessions.db`。

如果要补一块落盘，补 `retries` 和 `fullTexts`，跟 `feishu-live.json` 放在一起。这样重启之后，失败卡片上的重试、超长答案上的展开还能用。群的限速计数和节流状态是这一轮的节奏，丢掉就重新算，不必存。
