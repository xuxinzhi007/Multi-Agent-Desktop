package feishu

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 防抖窗口里压着的消息，Flush 之后必须真的在磁盘上。
// 退出前不刷就是丢消息——这是引防抖必须配的兜底。
func TestFlushWritesPendingChanges(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rooms.json")
	l := NewLog()
	l.SetPath(path)
	l.Add(Line{ID: "m1", ChatID: "oc_a", From: "张三", Text: "压着没落盘", At: 1})
	l.Flush()

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("Flush 后文件不存在：%v", err)
	}
	if !strings.Contains(string(raw), "压着没落盘") {
		t.Fatalf("Flush 没写进去：%s", raw)
	}
}

// 防抖不能改变「读回来的内容」。
func TestDebouncedSaveStillReadable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rooms.json")
	l := NewLog()
	l.SetPath(path)
	for i := 0; i < 5; i++ {
		l.Add(Line{ID: string(rune('a' + i)), ChatID: "oc_a", From: "张三", Text: "消息", At: int64(i)})
	}
	l.Flush()

	again := NewLog()
	again.SetPath(path)
	if n := len(again.Rooms()); n != 1 {
		t.Fatalf("读回房间数应 1，实际 %d", n)
	}
	if got := len(again.Rooms()[0].Messages); got != 5 {
		t.Fatalf("读回消息数应 5，实际 %d", got)
	}
}
