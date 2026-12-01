package feishu

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// 上次进程被强杀留下的卡片，新进程连上时要收掉。
// 以前 CLI 没 Patch 钩子，paint 返回 nil「假装成功」，卡片状态被删
// 但飞书上那张卡永远转圈。
func TestCLIStyleHubClosesStaleCard(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "feishu-rooms.json")

	var painted []string
	h := NewHub(Hooks{
		Patch: func(_ context.Context, _, _, cardID, text, _ string) error {
			painted = append(painted, cardID+"|"+text)
			return nil
		},
	})
	h.SetLog(path)
	h.log.Remember("om_stale", "正在跑命令\n还没跑完")

	s := New(h.hooks)
	s.log = h.log
	s.closeStale("cli", "sec")

	if len(painted) != 1 {
		t.Fatalf("应当收尾 1 张卡片，实际 %d：%v", len(painted), painted)
	}
	if !strings.Contains(painted[0], "om_stale") {
		t.Fatalf("收错了卡片：%s", painted[0])
	}
	// 收尾后 live 文件里不该再留着它。
	if len(h.log.OpenCards()) != 0 {
		t.Fatalf("收尾后还挂着卡片：%v", h.log.OpenCards())
	}
}

// 没有写能力的连接（纯只读）不能假装写成功，否则卡片状态被误删。
func TestPaintReportsMissingWritePath(t *testing.T) {
	s := New(Hooks{})
	err := s.paint(Config{AppID: "a", AppSecret: "s"}, "om_x", "正文", "")
	if err == nil {
		t.Fatal("没有任何写路径时应当报错，而不是假装成功")
	}
}
