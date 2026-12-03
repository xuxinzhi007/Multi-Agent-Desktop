package main

// cli_attach_resync_test.go 锁住「一个窗口两个进程」这条链上最容易静默出错的一环：
// 终端只是界面，会话在执行端；本地只靠事件把一部分消息补过来。
//
// 三个坑，一个比一个安静：
//   ① 重连不带 Last-Event-ID —— 执行端把每次都当新连接，断线期间的事件一条不补；
//   ② 补发缓冲只有 256 条、执行端重启还把事件号归零 —— 缺口补不回来了；
//   ③ 补不回来的缺口没人发现 —— 屏幕上少了几轮对话，看着完全正常。
//
// ①②在协议层修（带 since、回 last/replayed），③在界面层修（整体对账）。

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"multi-agent-desktop/internal/agent"
)

// 重连必须把上次看到的事件号带回去，否则执行端当新连接处理。
func TestRemoteStreamReconnectSendsLastEventID(t *testing.T) {
	var mu sync.Mutex
	var sawSince []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		sawSince = append(sawSince, r.Header.Get("Last-Event-ID"))
		n := len(sawSince)
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			// 第一次：只发两条带 id 的事件就断。
			_, _ = io.WriteString(w, "id: 7\nevent: agent.delta\ndata: {\"delta\":\"一\"}\n\n")
			_, _ = io.WriteString(w, "id: 9\nevent: agent.delta\ndata: {\"delta\":\"二\"}\n\n")
			return
		}
		// 第二次：挂着不退，等测试取消。
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
	}))
	defer srv.Close()

	remote := newRemoteRuntime(srv.URL)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go remote.stream(ctx, func(string, any) {})

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(sawSince)
		got := append([]string(nil), sawSince...)
		mu.Unlock()
		if n >= 2 {
			cancel()
			if got[0] != "" {
				t.Fatalf("第一次连接不该带 Last-Event-ID：%q", got[0])
			}
			// 见过 7、9，重连就该从 9 起。
			if got[1] != "9" {
				t.Fatalf("重连应从 9 续，实际带的是 %q", got[1])
			}
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("没等到重连：%v", sawSince)
}

// 握手帧里 last 与 since 的差大于 replayed，说明中间漏了，必须报缺口。
func TestRemoteStreamReportsGap(t *testing.T) {
	var mu sync.Mutex
	urls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		urls++
		first := urls == 1
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		if first {
			// 先建立一次流，让客户端记住 lastSeq=5。
			_, _ = io.WriteString(w, "id: 5\nevent: agent.delta\ndata: {\"delta\":\"x\"}\n\n")
			return
		}
		// 重连：从 5 续，总线已经到 40，可缓冲里只剩 1 条能补。
		// 也就是说 6..39 这一段永久丢了。
		_, _ = io.WriteString(w, "event: gateway.connected\ndata: {\"since\":5,\"last\":40,\"replayed\":1}\n\n")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
	}))
	defer srv.Close()

	remote := newRemoteRuntime(srv.URL)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var mu2 sync.Mutex
	var reasons []string
	go remote.stream(ctx, func(event string, data any) {
		if event != "runtime.resync" {
			return
		}
		mp, _ := data.(map[string]any)
		why, _ := mp["reason"].(string)
		mu2.Lock()
		reasons = append(reasons, why)
		mu2.Unlock()
		cancel()
	})

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		mu2.Lock()
		got := append([]string(nil), reasons...)
		mu2.Unlock()
		if len(got) > 0 {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatal("漏了 34 条却没报缺口")
}

// 补发够了就不该误报：last - since == replayed 说明接得上。
func TestRemoteStreamQuietWhenBacklogCovers(t *testing.T) {
	var mu sync.Mutex
	urls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		urls++
		first := urls == 1
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		if first {
			_, _ = io.WriteString(w, "id: 5\nevent: agent.delta\ndata: {\"delta\":\"x\"}\n\n")
			return
		}
		_, _ = io.WriteString(w, "event: gateway.connected\ndata: {\"since\":5,\"last\":9,\"replayed\":4}\n\n")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
	}))
	defer srv.Close()

	remote := newRemoteRuntime(srv.URL)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var reported bool
	var mu2 sync.Mutex
	go remote.stream(ctx, func(event string, data any) {
		if event == "runtime.resync" {
			mu2.Lock()
			reported = true
			mu2.Unlock()
			cancel()
		}
	})
	time.Sleep(600 * time.Millisecond)
	cancel()
	mu2.Lock()
	defer mu2.Unlock()
	if reported {
		t.Fatal("补发齐了不算缺口，不该报")
	}
}

// 执行端重启会让事件号归零。那不等于漏事件，按新纪元处理。
func TestRemoteStreamHandlesRestartedExecutor(t *testing.T) {
	var mu sync.Mutex
	urls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		urls++
		first := urls == 1
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		if first {
			_, _ = io.WriteString(w, "id: 900\nevent: agent.delta\ndata: {\"delta\":\"x\"}\n\n")
			return
		}
		_, _ = io.WriteString(w, "event: gateway.connected\ndata: {\"since\":900,\"last\":3,\"replayed\":0}\n\n")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
	}))
	defer srv.Close()

	remote := newRemoteRuntime(srv.URL)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var mu2 sync.Mutex
	var reasons []string
	go remote.stream(ctx, func(event string, data any) {
		if event != "runtime.resync" {
			return
		}
		mp, _ := data.(map[string]any)
		why, _ := mp["reason"].(string)
		mu2.Lock()
		reasons = append(reasons, why)
		mu2.Unlock()
		cancel()
	})

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		mu2.Lock()
		got := append([]string(nil), reasons...)
		mu2.Unlock()
		if len(got) > 0 {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatal("执行端重启后事件号倒退，也必须对账一次")
}

// 对账：拿执行端上的记录重建显示，并且不能把还没发出去的那几条抹掉。
func TestResyncRebuildsFromExecutorAndKeepsQueued(t *testing.T) {
	m := burstTestModel(t)

	var gotMethod string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf, _ := io.ReadAll(r.Body)
		var req struct {
			Method string `json:"method"`
		}
		_ = json.Unmarshal(buf, &req)
		gotMethod = req.Method
		w.Header().Set("Content-Type", "application/json")
		// 执行端上的真相：一轮问答。
		_, _ = io.WriteString(w, `{"result":[`+
			`{"role":"user","content":"执行端那边的这句"},`+
			`{"role":"assistant","content":"执行端那边的回答"}`+
			`]}`)
	}))
	defer srv.Close()
	m.remote = newRemoteRuntime(srv.URL)
	m.agentID = "agent-remote"
	// 执行端上的会话得先进本地名单，否则重建时找不到落点。
	m.mgr.AdoptRemote(agent.RemoteSession{ID: "agent-remote", Name: "远程"})

	// 本地只有事件补过来的一小截 + 一条还没发出去的。
	m.cells = []transcriptCell{
		{kind: cellUser, role: "你", raw: "本地残缺的一句", done: true},
		{kind: cellUser, role: "你", raw: "还没发出去的", queued: true},
	}

	m.resyncFromExecutor("断线期间漏了 34 条")

	if gotMethod != "API.AgentMessagesBefore" {
		t.Fatalf("应当去执行端要最近一页，实际调了 %q", gotMethod)
	}
	var raws []string
	for _, c := range m.cells {
		if c.kind == cellUser || c.kind == cellAssistant {
			raws = append(raws, c.raw)
		}
	}
	joined := ""
	for _, r := range raws {
		joined += r + "\n"
	}
	if strings.Contains(joined, "本地残缺的一句") {
		t.Fatalf("重建后不该还留着本地那截残缺：\n%s", joined)
	}
	if !strings.Contains(joined, "执行端那边的这句") || !strings.Contains(joined, "执行端那边的回答") {
		t.Fatalf("应当按执行端的内容重建：\n%s", joined)
	}
	if !strings.Contains(joined, "还没发出去的") {
		t.Fatalf("排队中、执行端还没有的那条不能被抹掉：\n%s", joined)
	}
}

// 执行端说它没有这个会话的记录时，宁可不改，也不能把眼前的东西抹成白。
func TestResyncKeepsLocalWhenExecutorHasNothing(t *testing.T) {
	m := burstTestModel(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"result":[]}`)
	}))
	defer srv.Close()
	m.remote = newRemoteRuntime(srv.URL)
	m.agentID = "agent-remote"
	m.mgr.AdoptRemote(agent.RemoteSession{ID: "agent-remote", Name: "远程"})
	m.cells = []transcriptCell{{kind: cellUser, role: "你", raw: "眼前这句", done: true}}

	m.resyncFromExecutor("对不上")

	if len(m.cells) == 0 {
		t.Fatal("执行端没记录时不该清屏")
	}
	if m.cells[0].raw != "眼前这句" {
		t.Fatalf("本地内容应原样保留：%q", m.cells[0].raw)
	}
}

// 没有执行端时对账是空操作，不能崩也不能改。
func TestResyncNoopWithoutRemote(t *testing.T) {
	m := burstTestModel(t)
	m.remote = nil
	m.cells = []transcriptCell{{kind: cellUser, role: "你", raw: "x", done: true}}
	m.resyncFromExecutor("对不上")
	if len(m.cells) != 1 || m.cells[0].raw != "x" {
		t.Fatalf("没有执行端时不该动本地：%+v", m.cells)
	}
}

// 事件流带序号，解析时不能把它当成数据行漏掉、也不能把 id 混进上一个事件。
func TestStreamOnceParsesEventIDs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "id: 41\nevent: agent.delta\ndata: {\"delta\":\"好\"}\n\n")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
	}))
	defer srv.Close()

	remote := newRemoteRuntime(srv.URL)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ok, seq, err := remote.streamOnce(ctx, func(event string, data any) {
		if event != "agent.delta" {
			return
		}
		mp, _ := data.(map[string]any)
		if d, _ := mp["delta"].(string); d == "好" {
			cancel()
		}
	}, nil, 0)
	if !ok {
		t.Fatalf("应当连上过：%v", err)
	}
	if seq != 41 {
		t.Fatalf("事件号应解析成 41，实际 %d", seq)
	}
}
