package feishu

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 正文落盘：进程重启后，closeStale 能拿到最后一次进度，而不是空。
func TestLiveCardPersistsBody(t *testing.T) {
	path := filepath.Join(t.TempDir(), "feishu-rooms.json")
	l := NewLog()
	l.SetPath(path)
	l.Remember("om_card", "第一步\n第二步")
	l.SetCardBody("om_card", "第一步\n第二步\n第三步")

	again := NewLog()
	again.SetPath(path)
	if got := again.CardBody("om_card"); got != "第一步\n第二步\n第三步" {
		t.Fatalf("body=%q", got)
	}
}

// 旧格式（每行一个 id 的纯文本）读进来正文为空，不报错。
func TestLiveCardReadsLegacyFormat(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "feishu-rooms.json")
	live := filepath.Join(dir, "feishu-live.json")
	if err := os.WriteFile(live, []byte("om_old1\nom_old2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l := NewLog()
	l.SetPath(path)
	ids := l.OpenCards()
	if len(ids) != 2 || ids[0] != "om_old1" || ids[1] != "om_old2" {
		t.Fatalf("ids=%v", ids)
	}
	if l.CardBody("om_old1") != "" {
		t.Fatalf("legacy body should be empty, got %q", l.CardBody("om_old1"))
	}
}

// Release 之后其它卡片还在，正文也跟着删掉。
func TestLiveCardReleaseKeepsOthers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "feishu-rooms.json")
	l := NewLog()
	l.SetPath(path)
	l.Remember("a", "正文A")
	l.Remember("b", "正文B")
	l.Release("a")
	again := NewLog()
	again.SetPath(path)
	if again.CardBody("a") != "" {
		t.Fatal("a should be released")
	}
	if again.CardBody("b") != "正文B" {
		t.Fatalf("b body=%q", again.CardBody("b"))
	}
}

// 进程重启后再连上，closeStale 必须把落盘正文保留，只在末尾追加断线状态，
// 而不是整块覆盖成一句话——这正是这次修复要治的根。
func TestCloseStaleKeepsPersistedBody(t *testing.T) {
	var id, text, stop string
	s := New(Hooks{
		Patch: func(_ context.Context, _, _, cardID, got, stopID string) error {
			id, text, stop = cardID, got, stopID
			return nil
		},
	})
	s.log.SetPath(filepath.Join(t.TempDir(), "feishu-rooms.json"))
	s.log.Remember("om_old", "已经跑出来的结论")
	s.stops = func(context.Context, string, string, string) ([]string, error) { return nil, nil }
	s.closeStale("cli", "sec")
	if id != "om_old" {
		t.Fatalf("id=%s", id)
	}
	if !strings.Contains(text, "已经跑出来的结论") || !strings.Contains(text, droppedLine) {
		t.Fatalf("正文没保留：%q", text)
	}
	if stop != "" {
		t.Fatalf("stop=%q", stop)
	}
	if s.log.Recall() != "" {
		t.Fatal("stale card still remembered")
	}
}
