package clitui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func newScrollWithLines(n, height int) VScroll {
	vs := NewVScroll(40, height)
	items := make([]string, n)
	for i := range items {
		items[i] = "line" + strings.Repeat("x", i%3) + string(rune('A'+i%26))
	}
	return vs.SetItems(items)
}

// 用户上翻之后，流式追加不能把他拽回底部。
// 这是「停不下来、像缓动」的直接原因：每个 delta 都重新 followBottom。
func TestScrollWheelUpHoldsPositionWhileStreaming(t *testing.T) {
	vs := newScrollWithLines(100, 10)

	vs, _ = vs.Update(tea.MouseMsg{Action: tea.MouseActionPress, Button: tea.MouseButtonWheelUp})
	vs, _ = vs.Update(tea.MouseMsg{Action: tea.MouseActionPress, Button: tea.MouseButtonWheelUp})

	held := vs.effectiveOffset()
	if held == 0 {
		t.Fatal("滚轮上翻后 offset 应当离开底部")
	}

	// 模拟流式：不断往最后一个 item 追加内容。
	for i := 0; i < 20; i++ {
		vs = vs.ReplaceItem(vs.ItemCount()-1, strings.Repeat("streaming output\n", 5))
	}

	if got := vs.effectiveOffset(); got != held {
		t.Fatalf("流式输出把用户从第 %d 行拽到了第 %d 行", held, got)
	}
}

// 追加新单元格也不能拽走正在看历史的用户。
func TestScrollAppendItemHoldsPosition(t *testing.T) {
	vs := newScrollWithLines(100, 10)
	vs, _ = vs.Update(tea.MouseMsg{Action: tea.MouseActionPress, Button: tea.MouseButtonWheelUp})

	held := vs.effectiveOffset()
	for i := 0; i < 10; i++ {
		vs = vs.AppendItem("new cell")
	}
	if got := vs.effectiveOffset(); got != held {
		t.Fatalf("追加单元格把用户从第 %d 行拽到了第 %d 行", held, got)
	}
}

// 用户自己滚回底部之后，跟随要恢复。
func TestScrollReturnsToFollowingWhenBackAtBottom(t *testing.T) {
	vs := newScrollWithLines(100, 10)
	vs, _ = vs.Update(tea.MouseMsg{Action: tea.MouseActionPress, Button: tea.MouseButtonWheelUp})
	vs, _ = vs.Update(tea.KeyMsg{Type: tea.KeyEnd})

	if !vs.followBottom {
		t.Fatal("End 之后应当恢复跟随")
	}
	before := vs.effectiveOffset()
	vs = vs.AppendItem("more")
	if vs.effectiveOffset() < before {
		t.Fatal("跟随状态下追加内容应当继续贴底")
	}
}

// 滚到底部后继续往下滚，要重新进入跟随。
func TestScrollWheelDownToBottomResumesFollowing(t *testing.T) {
	vs := newScrollWithLines(100, 10)
	vs, _ = vs.Update(tea.MouseMsg{Action: tea.MouseActionPress, Button: tea.MouseButtonWheelUp})
	for i := 0; i < 200; i++ {
		vs, _ = vs.Update(tea.MouseMsg{Action: tea.MouseActionPress, Button: tea.MouseButtonWheelDown})
		if vs.followBottom {
			return
		}
	}
	t.Fatal("一路滚到底部应当重新进入跟随")
}

// 从未手动翻过页时，流式更新必须贴底。
func TestScrollFollowsByDefault(t *testing.T) {
	vs := newScrollWithLines(50, 10)
	for i := 0; i < 5; i++ {
		vs = vs.AppendItem("stream")
	}
	if !vs.followBottom {
		t.Fatal("默认应当跟随到底")
	}
	if got, mx := vs.effectiveOffset(), vs.maxOffset(); got != mx {
		t.Fatalf("默认应当贴底：offset=%d max=%d", got, mx)
	}
}

// PgUp 之后同样要定住。
func TestScrollPageUpHoldsPosition(t *testing.T) {
	vs := newScrollWithLines(100, 10)
	vs, _ = vs.Update(tea.KeyMsg{Type: tea.KeyPgUp})
	held := vs.effectiveOffset()
	vs = vs.ReplaceItem(vs.ItemCount()-1, strings.Repeat("x\n", 40))
	if got := vs.effectiveOffset(); got != held {
		t.Fatalf("PgUp 后流式输出不该移动用户：held=%d got=%d", held, got)
	}
}
