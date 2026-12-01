# multi-agent-desktop Dev 内存占用排查（2026-12-01）

> 现象：macOS「强制退出」显示 `multi-agent-desktop Dev` 占 **11.96 GB**，触发"系统内存不足"。
> 前提：物理内存 16 GB。

---

## 一、结论先说

**没有抓到 12GB 的现场**（Dev.app 已退出，无崩溃报告、无 core dump）。
代码层面**未找到能单点吃掉 12GB 的必然泄漏**。已确认的结论如下，按可信度排序：

| 结论 | 可信度 | 依据 |
|---|---|---|
| **不是数据量问题** | 高 | sessions.db 只有 4.7MB / 34 会话；feishu-rooms.json 242KB，房间有 200 条上限 |
| **不是 headless 泄漏** | 高 | race 版 headless 跑真实长任务，RSS 稳定 70–240MB，GC 正常回落 |
| **是 Dev 桌面模式特有** | 高 | 11.96GB 出现在 `mygo dev` 拉起的 WebView 应用；headless 无此现象 |
| **缺诊断入口** | 高 | 全仓无 `pprof`，出问题无法定位 |
| **HTTP 读取有边界** | 高 | `/tmp` 检查：所有 `io.ReadAll` 都套了 `LimitReader` |
| **前端有节流** | 高 | delta 走 rAF 批量合并，不是逐 token setState |

---

## 二、已排除的嫌疑

### 1. 数据层（排除）

```
sessions：34 条，payload 总计 4.7MB，最大单条 2.7MB
feishu-rooms.json：242KB，每个房间 messages 上限 200（log.go:12 roomCap）
```

### 2. headless 长任务（排除）

拿 `go build -race` 版跑真实调研任务，采样 RSS：

```
t=08s 224MB → t=16s 239MB → t=24s 177MB → t=32s 172MB → t=40s 71MB → t=48s 74MB
```

**正常回落，无单调增长**，无 goroutine 泄漏迹象。

### 3. 事件总线（排除）

`internal/gateway/broker.go`：
- ring 缓冲上限 256 条（`replayLimit`）
- 订阅者消费不过来时**丢弃事件**而非阻塞（`default:` 分支）

### 4. SSE（排除）

`handleEvents`：`ticker` + `ctx.Done()` + `defer Unsubscribe()`，连接断开即注销。

### 5. 前端流式（基本排除）

`useBackend.ts`：delta 进 `deltaBuf`，`requestAnimationFrame` 批量 flush，
不是每 token 一次 setState。设计正确。

---

## 三、仍可疑的点（需要在有现场时验证）

### ⚠️ 嫌疑 1：`mygo dev` 的 WebView + vite HMR 双份内存

Dev 模式 = `mygo dev` 拉起 WKWebView 加载 `localhost:5173`（vite dev server）。
- vite dev server 独立进程（当前仍在跑，PID 46089）
- WKWebView 渲染进程 + Go 后端，三者叠加
- **HMR 热更新会在 WebView 里保留旧模块引用**，长时间开发不刷新页面会累积
- macOS「强制退出」显示的数字是**进程组 compressed memory 累计**，不等于单进程 RSS

**这条最符合现象**：开发时长跑 + 不重启 WebView + 大量 HMR。

### ⚠️ 嫌疑 2：前端 `agent.messages` 无上限

```ts
// useBackend.ts:475
messages: sortAgentMessages([...list, message])
```

每次新消息都 `[...list, message]` 全量复制 + 排序。单条消息不大时没问题，
但如果单会话累积到几千条消息（长任务 + 大工具输出），**每次复制都是一次完整数组拷贝**，
WebView JS heap 会持续涨。

**注意**：这是前端，不进 Go 的 RSS，但**计入应用总内存**（正是「强制退出」看到的数）。

### ⚠️ 嫌疑 3：`sqlstore.loadAll` 启动全量加载

```go
// internal/agent/sqlstore.go:270
rows, err := s.db.QueryContext(ctx, `SELECT payload FROM sessions ORDER BY position, id`)
```

无 LIMIT，启动即把所有会话完整 payload（含全部历史）反序列化进内存。
当前只有 4.7MB 所以没事，但**会话只增不减**，历史上限没有——长期会变成隐患。

---

## 四、根因之外的结构性问题（这才是真问题）

### 1. 没有任何内存诊断入口

全仓 `grep pprof` = 0 结果。一个可能吃到 12GB 的服务，
**出问题时无法抓 heap profile、无法看 goroutine 数**。这是最大的工程缺口。

建议（最小改动）：
```go
// main.go 里，仅当环境变量开启时挂载
if os.Getenv("MAD_PPROF") != "" {
    go http.ListenAndServe("127.0.0.1:6060", nil)  // 自带 /debug/pprof
}
```

### 2. 桌面栈混入 CLI（已在另一篇文档详述）

`_import mygo` 让 30MB 二进制、也让桌面内存问题难以和 CLI 隔离定位。

---

## 五、下次复现时的抓取步骤

```bash
# 1. 先看是 Go 后端还是 WebView
ps aux | grep "multi-agent-desktop Dev" | awk '{print $2, $6/1024"MB", $11}'
# 找到主进程 PID，看其 RSS 是否也接近 12GB

# 2. Go 侧 goroutine 数 / 堆（若已挂 pprof）
curl -s 127.0.0.1:6060/debug/pprof/heap > heap.prof
go tool pprof -top heap.prof

# 3. 若主进程 RSS 不高但"强制退出"显示很大 → 是 WebView/compressed，属前端
#    此时在 DevTools 里看 Performance > Memory，确认 JS heap 大小

# 4. 快速验证是否 HMR 累积：页面硬刷新（Cmd+Shift+R），看内存是否立刻回落
```

---

## 六、待办

| 优先级 | 动作 |
|---|---|
| **P0** | 加 `MAD_PPROF` 开关，挂 net/http/pprof（10 行） |
| P0 | 前端给 `agent.messages` 加渲染上限（如只保留最近 N 条进 state，更早的走分页拉取） |
| P1 | `loadAll` 改为懒加载：启动只读会话摘要，打开某会话才读它的完整消息 |
| P1 | 复现时按第五节抓 heap，确认是 Go 还是 WebView |

> 本文档如实标注：**根因尚未确认**。已排除数据量、headless、事件总线、SSE。
> 最可能是 Dev 模式 WebView+HMR 累积或前端消息数组无上限，需按第五节实抓才能定论。
