package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"multi-agent-desktop/internal/llm"
)

func TestGatewayAliveReadsStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/status" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"gateway":true}`)
	}))
	defer srv.Close()
	if !gatewayAlive(srv.URL) {
		t.Fatal("status 里 gateway=true 时应视为执行端已在")
	}
}

func TestRemoteStreamSaysUpWhileTheStreamIsOpen(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if n.Add(1) == 1 {
			_, _ = io.WriteString(w, ": bye\n\n")
			return
		}
		_, _ = io.WriteString(w, ": stay\n\n")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
	}))
	defer srv.Close()
	remote := newRemoteRuntime(srv.URL)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var mu sync.Mutex
	var events []string
	go remote.stream(ctx, func(event string, _ any) {
		if event != "runtime.up" && event != "runtime.down" {
			return
		}
		mu.Lock()
		events = append(events, event)
		up := 0
		for _, e := range events {
			if e == "runtime.up" {
				up++
			}
		}
		mu.Unlock()
		if up > 0 {
			cancel()
		}
	})
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		got := append([]string(nil), events...)
		mu.Unlock()
		if len(got) >= 2 && got[0] == "runtime.down" && got[1] == "runtime.up" {
			return
		}
		if len(got) > 0 && got[0] == "runtime.up" {
			t.Fatalf("还没断过就说回来了：%v", got)
		}
		time.Sleep(30 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	t.Fatalf("重连提示顺序不对：%v", events)
}

func TestRemotePromptUsesSameRPC(t *testing.T) {
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf, _ := io.ReadAll(r.Body)
		body = string(buf)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"result":null}`)
	}))
	defer srv.Close()
	remote := newRemoteRuntime(srv.URL)
	if err := remote.Prompt(context.Background(), "agent-1", "接着说", nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, "API.PromptAgent") || !strings.Contains(body, "agent-1") || !strings.Contains(body, "接着说") {
		t.Fatalf("应走现成的 PromptAgent：%s", body)
	}
}

// 带图的一轮必须能过 RPC。以前终端直接把带图的提交拒成
// 「执行端在另一边，图片请在那一边发」：同一命令文字能过、图片不能过，
// 而执行端的 PromptRequest.Images 早就准备好了。
func TestRemotePromptCarriesImages(t *testing.T) {
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf, _ := io.ReadAll(r.Body)
		body = string(buf)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"result":null}`)
	}))
	defer srv.Close()
	remote := newRemoteRuntime(srv.URL)
	// 两个字节的假 png 头就够：这一层只验字节有没有进请求，
	// 尺寸和格式由执行端的 llm.Accept 把关。
	imgs := imageInputs([]llm.Block{{ID: "a", MIME: "image/png", Data: []byte{0x89, 'P', 'N', 'G'}}})
	if len(imgs) != 1 {
		t.Fatalf("图块没译成 ImageIn：%d", len(imgs))
	}
	if err := remote.Prompt(context.Background(), "agent-1", "看看这张", imgs); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, `"images"`) {
		t.Fatalf("带图提交丢了 images 字段：%s", body)
	}
	if !strings.Contains(body, `"mime":"image/png"`) {
		t.Fatalf("mime 没跟着过去：%s", body)
	}
	if strings.Contains(body, "执行端在另一边") {
		t.Fatalf("不该再出现「执行端在另一边」：%s", body)
	}
}

// 没有像素的图块不能凭空变成一张空图。
func TestImageInputsSkipsEmptyBlocks(t *testing.T) {
	if got := imageInputs([]llm.Block{{ID: "x", MIME: "image/png"}}); len(got) != 0 {
		t.Fatalf("没字节的图块不该译进来：%+v", got)
	}
	if got := imageInputs(nil); len(got) != 0 {
		t.Fatalf("nil 应该返回空：%+v", got)
	}
}

func TestRemoteStreamDeliversEvents(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: agent.delta\ndata: {\"id\":\"a1\",\"delta\":\"你好\"}\n\n")
	}))
	defer srv.Close()
	remote := newRemoteRuntime(srv.URL)
	// 事件流现在是「断了自动重连」，不会自己返回；
	// 测试得给一个能取消的 ctx，收到东西就取消。
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := make(chan string, 1)
	go remote.stream(ctx, func(event string, data any) {
		if event != "agent.delta" {
			return
		}
		mp, _ := data.(map[string]any)
		if delta, _ := mp["delta"].(string); delta != "" {
			select {
			case got <- delta:
			default:
			}
			cancel()
		}
	})
	select {
	case delta := <-got:
		if delta != "你好" {
			t.Fatalf("事件没送到界面：%q", delta)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("事件没送到界面：等了 5 秒没收到 agent.delta")
	}
}

func TestAgentMessageFromJSONMap(t *testing.T) {
	ev, ok := toAgentMessage(map[string]any{
		"id": "a1",
		"message": map[string]any{
			"role":    "user",
			"content": "飞书里的这句",
		},
	})
	if !ok || ev.Message.Role != "user" || ev.Message.Content != "飞书里的这句" {
		t.Fatalf("网关转发的消息应能进终端：%+v ok=%v", ev, ok)
	}
	_ = llm.Message{}
}
