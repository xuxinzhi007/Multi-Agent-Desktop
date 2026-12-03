package feishu

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
)

// 设备授权：先拿验证码，用户确认之前一直是 authorization_pending，确认后才给令牌。
func TestDeviceAuthFlow(t *testing.T) {
	auth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth/v1/device_authorization" {
			t.Errorf("path=%s", r.URL.Path)
		}
		var in struct {
			ClientID     string `json:"client_id"`
			ClientSecret string `json:"client_secret"`
			Scope        string `json:"scope"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		if in.ClientID != "cli" || in.ClientSecret != "sec" {
			t.Errorf("凭据不对：%+v", in)
		}
		if !strings.Contains(in.Scope, "im:message:readonly") || !strings.Contains(in.Scope, "im:chat:read") {
			t.Errorf("scope 没要全：%s", in.Scope)
		}
		_, _ = w.Write([]byte(`{"device_code":"dev-1","user_code":"ABCD-EFGH","verification_uri_complete":"https://example.test/confirm","expires_in":600,"interval":1}`))
	}))
	defer auth.Close()
	prevAuth := authHost
	authHost = auth.URL
	t.Cleanup(func() { authHost = prevAuth })

	var polls int
	token := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		polls++
		if polls == 1 {
			_, _ = w.Write([]byte(`{"error":"authorization_pending","error_description":"pending"}`))
			return
		}
		_, _ = w.Write([]byte(`{"access_token":"u-1","refresh_token":"ur-1","expires_in":7200}`))
	}))
	defer token.Close()
	prevToken := feishuHost
	feishuHost = token.URL
	t.Cleanup(func() { feishuHost = prevToken })

	d, err := StartDeviceAuth(context.Background(), "cli", "sec")
	if err != nil {
		t.Fatalf("StartDeviceAuth: %v", err)
	}
	if d.DeviceCode != "dev-1" || d.UserCode != "ABCD-EFGH" || d.VerifyURL != "https://example.test/confirm" {
		t.Fatalf("device=%+v", d)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	access, refresh, exp, err := WaitDeviceAuth(ctx, "cli", "sec", d)
	if err != nil {
		t.Fatalf("WaitDeviceAuth: %v", err)
	}
	if access != "u-1" || refresh != "ur-1" {
		t.Fatalf("令牌=%s/%s", access, refresh)
	}
	if exp.Before(time.Now().Add(time.Hour)) {
		t.Fatalf("到期时间不对：%v", exp)
	}
	if polls != 2 {
		t.Fatalf("应当轮询两次，实际 %d", polls)
	}
}

// scope 本身被拒（invalid_scope）才退回最小权限集，且降级请求真的少要了权限。
func TestDeviceAuthFallsBackOnlyOnInvalidScope(t *testing.T) {
	var scopes []string
	auth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Scope string `json:"scope"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		scopes = append(scopes, in.Scope)
		if strings.Contains(in.Scope, "wiki:wiki:readonly") {
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"error":"invalid_scope","error_description":"The provided scope list contains invalid or malformed scopes.","code":20043}`))
			return
		}
		_, _ = w.Write([]byte(`{"device_code":"dev-2","user_code":"WXYZ-2345","verification_uri":"https://example.test/v","expires_in":600,"interval":5}`))
	}))
	defer auth.Close()
	prevAuth := authHost
	authHost = auth.URL
	t.Cleanup(func() { authHost = prevAuth })

	d, err := StartDeviceAuth(context.Background(), "cli", "sec")
	if err != nil {
		t.Fatalf("StartDeviceAuth: %v", err)
	}
	if d.UserCode != "WXYZ-2345" {
		t.Fatalf("应当拿到降级后的授权码：%+v", d)
	}
	if len(scopes) != 2 {
		t.Fatalf("应当请求两次，实际 %d：%v", len(scopes), scopes)
	}
	if !strings.Contains(scopes[0], "wiki:wiki:readonly") {
		t.Fatalf("第一次应当用完整 UserScopes：%s", scopes[0])
	}
	if strings.Contains(scopes[1], "wiki:wiki:readonly") || strings.Contains(scopes[1], "docx:") || strings.Contains(scopes[1], "drive:") {
		t.Fatalf("降级后不该再带那些项：%s", scopes[1])
	}
	if !strings.Contains(scopes[1], "im:message:readonly") {
		t.Fatalf("降级集至少要保住读历史：%s", scopes[1])
	}
}

// 凭据错不是 scope 的问题，降级也修不好，必须原样报出来而不是再问一次。
func TestDeviceAuthDoesNotFallBackOnInvalidClient(t *testing.T) {
	var calls int
	auth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(400)
		_, _ = w.Write([]byte(`{"error":"invalid_client","error_description":"The client secret is invalid.","code":20002}`))
	}))
	defer auth.Close()
	prevAuth := authHost
	authHost = auth.URL
	t.Cleanup(func() { authHost = prevAuth })

	_, err := StartDeviceAuth(context.Background(), "cli", "bad")
	if err == nil {
		t.Fatal("凭据错应当报错")
	}
	if !strings.Contains(err.Error(), "invalid_client") {
		t.Fatalf("应当保留原始错误：%v", err)
	}
	if strings.Contains(err.Error(), "退回最小权限集") {
		t.Fatalf("不该降级：%v", err)
	}
	if calls != 1 {
		t.Fatalf("不该重试，实际请求 %d 次", calls)
	}
}

// UserScopes 每一项都得是「冒号分段、点号只能在段内」的合法名字。
//
// 下列结论来自真实请求 accounts.feishu.cn/oauth/v1/device_authorization：
// im:chat.members:read、im:message.p2p_msg:get_as_user 这类带点号的形式合法，
// 而把点号当段分隔符的 im.message:readonly、im.chat.members:read 会被
// invalid_scope（code 20043）拒掉。
func TestUserScopesFormat(t *testing.T) {
	chars := regexp.MustCompile(`^[a-z0-9_:.]+$`)
	for _, s := range append(append([]string{}, UserScopes...), userScopesFallback...) {
		if strings.TrimSpace(s) != s || s == "" {
			t.Errorf("scope %q 有多余空白或为空", s)
			continue
		}
		if !chars.MatchString(s) {
			t.Errorf("scope %q 含非法字符", s)
			continue
		}
		if strings.HasPrefix(s, ":") || strings.HasSuffix(s, ":") ||
			strings.HasPrefix(s, ".") || strings.HasSuffix(s, ".") {
			t.Errorf("scope %q 以分隔符开头或结尾", s)
		}
		if strings.Contains(s, "::") || strings.Contains(s, "..") {
			t.Errorf("scope %q 有连续分隔符", s)
		}
		// 点号只能出现在第一个冒号之后，也就是只能做段内的子项分隔。
		if dot := strings.Index(s, "."); dot >= 0 {
			if colon := strings.Index(s, ":"); colon < 0 || dot < colon {
				t.Errorf("scope %q 把点号当成了段分隔符", s)
			}
		}
	}
	if strings.HasPrefix(strings.Join(UserScopes, " "), " ") {
		t.Fatal("拼接后不该有前导空格")
	}
	// 这两条是实测被拒的写法，校验规则必须能把它们揪出来。
	for _, bad := range []string{"im.message:readonly", "im.chat.members:read"} {
		dot, colon := strings.Index(bad, "."), strings.Index(bad, ":")
		if !(dot >= 0 && (colon < 0 || dot < colon)) {
			t.Errorf("已知被拒的 %q 没被判为非法", bad)
		}
	}
}

// 历史要按 page_token 翻页，翻完按时间正序；@ 要换成名字，发送人也要换成名字。
func TestHistoryPagesPaginatesAndResolvesNames(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/open-apis/im/v1/chats/oc_g/members":
			_, _ = w.Write([]byte(`{"code":0,"data":{"items":[{"member_id":"ou_a","name":"张三"},{"member_id":"ou_b","name":"李四"}]}}`))
		case r.URL.Path == "/open-apis/im/v1/messages":
			if r.URL.Query().Get("page_token") == "" {
				_, _ = w.Write([]byte(`{"code":0,"data":{"has_more":true,"page_token":"p2","items":[
					{"message_id":"om_2","msg_type":"text","create_time":"1700000200","sender":{"id":"ou_b","sender_type":"user"},"mentions":[],"body":{"content":"{\"text\":\"第二句\"}"}}
				]}}`))
				return
			}
			_, _ = w.Write([]byte(`{"code":0,"data":{"has_more":false,"items":[
				{"message_id":"om_1","msg_type":"text","create_time":"1700000100","sender":{"id":"ou_a","sender_type":"user"},"mentions":[{"key":"@_user_1","name":"李四"}],"body":{"content":"{\"text\":\"@_user_1 先说一句\"}"}}
			]}}`))
		default:
			_, _ = w.Write([]byte(`{"code":0}`))
		}
	}))
	defer srv.Close()
	prev := feishuHost
	feishuHost = srv.URL
	t.Cleanup(func() { feishuHost = prev })

	lines, err := HistoryPages(context.Background(), Cred{AppID: "cli", Secret: "sec", UserToken: "u"}, "oc_g", 0, 2)
	if err != nil {
		t.Fatalf("HistoryPages: %v", err)
	}
	if len(lines) != 2 {
		t.Fatalf("lines=%+v", lines)
	}
	if lines[0].ID != "om_1" || lines[1].ID != "om_2" {
		t.Fatalf("顺序应当正序：%+v", lines)
	}
	if lines[0].Text != "@李四 先说一句" {
		t.Fatalf("mention 没换掉：%q", lines[0].Text)
	}
	if lines[0].From != "张三" || lines[1].From != "李四" {
		t.Fatalf("发送人名字没解析：%q / %q", lines[0].From, lines[1].From)
	}
}
