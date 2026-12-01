package feishu

import "testing"

// 版本没变时不该返回任何房间：这是增量的意义。
func TestRoomsSinceSkipsUnchanged(t *testing.T) {
	l := NewLog()
	l.Add(Line{ID: "a1", ChatID: "oc_a", From: "张三", Text: "一", At: 1})
	rooms, rev := l.RoomsSince(0)
	if len(rooms) != 1 || rev == 0 {
		t.Fatalf("首次全量应返回 1 个房间和版本号：%d %d", len(rooms), rev)
	}
	// 再拉一次，什么都没变。
	rooms2, rev2 := l.RoomsSince(rev)
	if len(rooms2) != 0 {
		t.Fatalf("无变更时不该返回房间，实际 %d", len(rooms2))
	}
	if rev2 != rev {
		t.Fatalf("版本号不该变：%d -> %d", rev, rev2)
	}
}

// 只有变过的房间才回来，没变的不重复传。
func TestRoomsSinceReturnsOnlyChanged(t *testing.T) {
	l := NewLog()
	l.Add(Line{ID: "a1", ChatID: "oc_a", From: "张三", Text: "一", At: 1})
	l.Add(Line{ID: "b1", ChatID: "oc_b", From: "李四", Text: "二", At: 2})
	_, rev := l.RoomsSince(0)

	// 只动 oc_b。
	l.Add(Line{ID: "b2", ChatID: "oc_b", From: "李四", Text: "三", At: 3})
	rooms, _ := l.RoomsSince(rev)
	if len(rooms) != 1 {
		t.Fatalf("应只返回变过的 1 个房间，实际 %d", len(rooms))
	}
	if rooms[0].ID != "oc_b" {
		t.Fatalf("返回了错的房间：%s", rooms[0].ID)
	}
	if len(rooms[0].Messages) != 2 {
		t.Fatalf("改过的房间要带完整消息（便于整体替换），实际 %d", len(rooms[0].Messages))
	}
}

// 改名、改 mode 也算变更。
func TestRoomsSinceTracksMetaChange(t *testing.T) {
	l := NewLog()
	l.Add(Line{ID: "a1", ChatID: "oc_a", From: "张三", Text: "一", At: 1})
	_, rev := l.RoomsSince(0)

	l.Name("oc_a", "产品群")
	rooms, _ := l.RoomsSince(rev)
	if len(rooms) != 1 || rooms[0].Name != "产品群" {
		t.Fatalf("改名应算变更：%+v", rooms)
	}
}

// 全量接口行为不能变。
func TestRoomsStillFullCopy(t *testing.T) {
	l := NewLog()
	l.Add(Line{ID: "a1", ChatID: "oc_a", From: "张三", Text: "一", At: 1})
	if n := len(l.Rooms()); n != 1 {
		t.Fatalf("Rooms 应返回 1 个房间，实际 %d", n)
	}
	// 拿到的切片改了不能影响内部。
	r := l.Rooms()[0]
	r.Messages[0].Text = "被改过"
	if l.Rooms()[0].Messages[0].Text != "一" {
		t.Fatal("Rooms 必须返回副本")
	}
}
