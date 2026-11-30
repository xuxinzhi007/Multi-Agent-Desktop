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
