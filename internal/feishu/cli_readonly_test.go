package feishu

import (
	"path/filepath"
	"sync"
	"testing"
)

// 终端那条路是只读的：不挂 Reply/Run/Patch，收到消息也一个字都不外发。
// 同时消息必须照常落库，否则 TUI 里什么都看不到。
func TestReadOnlyHubReceivesButNeverReplies(t *testing.T) {
	var mu sync.Mutex
	var inbound []Inbound

	// 复刻 cliFeishuHooks：只给 Dial，写钩子全不给。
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
