package feishu

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestRewriteAtUsesMemberOpenID(t *testing.T) {
	const chat = "oc_test_at"
	memberMu.Lock()
	memberCache[chat] = memberEntry{at: time.Now(), names: map[string]string{"ou_zhang": "张三", "ou_li": "李四"}}
	memberMu.Unlock()
	t.Cleanup(func() {
		memberMu.Lock()
		delete(memberCache, chat)
		memberMu.Unlock()
	})
	got := rewriteAt(context.Background(), Cred{UserToken: "u"}, chat, "你好 @张三，抄送 @李四")
	if !strings.Contains(got, `<at user_id="ou_zhang">张三</at>`) || !strings.Contains(got, `<at user_id="ou_li">李四</at>`) {
		t.Fatalf("got %s", got)
	}
}

func TestExplain230013PointsAtLogin(t *testing.T) {
	got := explainFeishu(errString("feishu send: Bot has NO availability to this user (code 230013)"))
	if !strings.Contains(got, "/feishu login") {
		t.Fatalf("got %s", got)
	}
}

type errString string

func (e errString) Error() string { return string(e) }

// 带后缀的 @ 也要算到人：截图里那句 "@彭聪的Agent(gp/pi)" 就是这种写法。
func TestMarkAtMatchesNameWithSuffix(t *testing.T) {
	const chat = "oc_test_suffix"
	memberMu.Lock()
	memberCache[chat] = memberEntry{at: time.Now(), names: map[string]string{"ou_pc": "彭聪"}}
	memberMu.Unlock()
	t.Cleanup(func() {
		memberMu.Lock()
		delete(memberCache, chat)
		memberMu.Unlock()
	})
	got, left := markAt(context.Background(), Cred{UserToken: "u"}, chat, "帮我看下 @彭聪的Agent(gp/pi) 为什么没收到")
	if left != 0 {
		t.Fatalf("应当全部解析，剩 %d", left)
	}
	if !strings.Contains(got, `<at user_id="ou_pc">彭聪</at>`) {
		t.Fatalf("带后缀的名字没被替换：%s", got)
	}
}

// 拿不到成员列表时必须如实报告，不能假装 @ 成功了。
func TestMarkAtReportsUnresolved(t *testing.T) {
	const chat = "oc_test_missing_members"
	memberMu.Lock()
	delete(memberCache, chat)
	memberMu.Unlock()
	got, left := markAt(context.Background(), Cred{UserToken: "u"}, chat, "你好 @张三")
	if left != 1 {
		t.Fatalf("解析不了应当返回 1，实际 %d", left)
	}
	if got != "你好 @张三" {
		t.Fatalf("解析不了时正文不该改动：%s", got)
	}
}

// 长名字优先：@张三丰 不能被张三先吃掉。
func TestMarkAtPrefersLongerName(t *testing.T) {
	const chat = "oc_test_long_name"
	memberMu.Lock()
	memberCache[chat] = memberEntry{at: time.Now(), names: map[string]string{"ou_s": "张三", "ou_sf": "张三丰"}}
	memberMu.Unlock()
	t.Cleanup(func() {
		memberMu.Lock()
		delete(memberCache, chat)
		memberMu.Unlock()
	})
	got, _ := markAt(context.Background(), Cred{UserToken: "u"}, chat, "@张三丰 看下")
	if !strings.Contains(got, `<at user_id="ou_sf">张三丰</at>`) {
		t.Fatalf("应当匹配最长名字：%s", got)
	}
}
