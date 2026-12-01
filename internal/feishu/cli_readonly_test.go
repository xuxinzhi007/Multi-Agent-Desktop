package feishu

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
)

// 没挂 Run 时只收不回。消息必须照常落库。
func TestReadOnlyHubReceivesButNeverReplies(t *testing.T) {
	var mu sync.Mutex
	var inbound []Inbound

	// Reply 为 nil 时 s.send 直接返回，这是「只看不回」的硬保证。
	h := NewHub(Hooks{})
	h.SetInbound(func(in Inbound) {
		mu.Lock()
		inbound = append(inbound, in)
		mu.Unlock()
	})
	h.SetLog(filepath.Join(t.TempDir(), "rooms.json"))

	s := New(h.hooks)
	s.SetInbound(h.inbound)
	s.cfg = Config{AppID: "cli", AppSecret: "sec", AgentID: "a1", Enabled: true}
	s.log = h.log

	s.dispatch(Turn{
		EventID: "e1", ChatType: "p2p", ChatID: "oc_cli", ChatName: "产品群",
		MsgType: "text", Text: "在吗", MessageID: "om_1", Sender: "张三",
	})

	mu.Lock()
	nIn := len(inbound)
	var first Inbound
	if nIn > 0 {
		first = inbound[0]
	}
	mu.Unlock()

	if nIn == 0 {
		t.Fatal("消息要推给 TUI，否则终端看不到")
	}
	if first.Text != "在吗" && first.From != "张三" {
		t.Fatalf("入站内容不对：%+v", first)
	}

	// 落库也要有：TUI 的 room 列表读的是这份。
	rooms := h.Rooms()
	if len(rooms) == 0 {
		t.Fatal("消息没落库，面板会是空的")
	}
	found := false
	for _, r := range rooms {
		for _, ln := range r.Messages {
			if ln.Text == "在吗" {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("room log 里找不到这条消息：%+v", rooms)
	}
}

// 终端实际挂了 Reply（用来收掉上次留下的「处理中」卡片），但没有 Run。
// 收到该接的消息时不能借这支 Reply 往群里发「本机会话没有接上」。
func TestCLIReplyHookWithoutRunDoesNotAnswer(t *testing.T) {
	var mu sync.Mutex
	var replied []string
	s := New(Hooks{
		Reply: func(_ context.Context, _, _, _, text string) (string, error) {
			mu.Lock()
			replied = append(replied, text)
			mu.Unlock()
			return "om_out", nil
		},
	})
	s.cfg = Config{AppID: "cli", AppSecret: "sec", AgentID: "a1", Enabled: true}
	s.dispatch(Turn{
		EventID: "e-reply", ChatType: "p2p", ChatID: "oc_cli",
		MsgType: "text", Text: "能看到我的子页面吗", MessageID: "om_reply", Sender: "徐新志",
	})
	mu.Lock()
	defer mu.Unlock()
	if len(replied) != 0 {
		t.Fatalf("没有 Run 时不该外发：%v", replied)
	}
}

// 群被设为 off 时也要落库：终端仍然要看得到群里的动静。
func TestReadOnlyHubRecordsMutedGroup(t *testing.T) {
	var mu sync.Mutex
	n := 0
	h := NewHub(Hooks{})
	h.SetInbound(func(Inbound) {
		mu.Lock()
		n++
		mu.Unlock()
	})
	h.SetLog(filepath.Join(t.TempDir(), "rooms.json"))

	s := New(h.hooks)
	s.SetInbound(h.inbound)
	s.cfg = Config{AppID: "cli", AppSecret: "sec", AgentID: "a1", Enabled: true}
	s.log = h.log
	s.log.SetMode("oc_off", "off")

	s.dispatch(Turn{
		EventID: "e2", ChatType: "group", ChatID: "oc_off", ChatName: "静默群",
		MsgType: "text", Text: "群里说话", MessageID: "om_2", Sender: "李四",
	})

	mu.Lock()
	got := n
	mu.Unlock()
	if got == 0 {
		t.Fatal("off 群的消息也要推给 TUI")
	}
}
