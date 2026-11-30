package llm

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestThinkingEnabledSplitsQoderModels(t *testing.T) {
	on := Config{Provider: "qoder", Model: "Qwen3.8-Max"}
	if !ThinkingEnabled(on) || thinkingLabel(on) != "中" || chatBudget(on) != 180*time.Second || wireEffort(on) != "medium" {
		t.Fatalf("empty thinking: on=%v label=%s budget=%s effort=%s", ThinkingEnabled(on), thinkingLabel(on), chatBudget(on), wireEffort(on))
	}
	high := Config{Provider: "qoder", Model: "Qwen3.8-Max", Thinking: "high"}
	if wireEffort(high) != "high" || chatBudget(high) != 5*time.Minute {
		t.Fatalf("high effort budget=%s wire=%s", chatBudget(high), wireEffort(high))
	}
	off := Config{Provider: "qoder", Model: "Qwen3.8-Max", Thinking: "off"}
	if ThinkingEnabled(off) || thinkingLabel(off) != "思考关" || chatBudget(off) != 180*time.Second {
		t.Fatalf("explicit off: on=%v label=%s budget=%s", ThinkingEnabled(off), thinkingLabel(off), chatBudget(off))
	}
	plain := Config{Provider: "qoder", Model: "Efficient"}
	if ThinkingEnabled(plain) || chatBudget(plain) != 180*time.Second {
		t.Fatal("non-reasoning model should stay off")
	}
	if !ThinkingEnabled(Config{Provider: "deepseek", Model: "deepseek-chat"}) {
		t.Fatal("deepseek empty thinking should be on")
	}
}

func TestQoderEncodeMatchesProvider(t *testing.T) {
	got := string(qoderEncode([]byte("hi")))
	if got != "$HzP" {
		t.Fatalf("encode = %q", got)
	}
}

func TestQoderReadDelta(t *testing.T) {
	inner, _ := json.Marshal(map[string]any{
		"choices": []any{map[string]any{"delta": map[string]any{"content": "你好"}}},
	})
	env, _ := json.Marshal(map[string]any{"statusCodeValue": 200, "body": string(inner)})
	raw := "data: " + string(env) + "\n\ndata: {\"body\":\"[DONE]\"}\n"
	var text string
	var done bool
	err := qoderRead(context.Background(), strings.NewReader(raw), func(d qoderDelta) bool {
		text += d.content
		if d.done {
			done = true
		}
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	if text != "你好" || !done {
		t.Fatalf("text=%q done=%v", text, done)
	}
}

func TestAdoptQoderPAT(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "jobToken/exchange"):
			_, _ = w.Write([]byte(`{"token":"dt-from-pat","refresh_token":"drt","expires_in":3600}`))
		case strings.Contains(r.URL.Path, "userinfo"):
			_, _ = w.Write([]byte(`{"id":"user-pat","email":"a@b.c","name":"Pat"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	prevAPI := qoderOpenAPI
	qoderOpenAPI = srv.URL
	t.Cleanup(func() { qoderOpenAPI = prevAPI })
	dir := t.TempDir()
	prev := qoderAuthPath
	qoderAuthPath = filepath.Join(dir, "auth.json")
	t.Cleanup(func() { qoderAuthPath = prev })

	cfg, err := AdoptQoderAPIKey(context.Background(), "pt-secret")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.APIKey != "dt-from-pat" {
		t.Fatalf("cfg = %+v", cfg)
	}
	id, err := qoderIdentity(cfg.APIKey)
	if err != nil || id.UserID != "user-pat" {
		t.Fatalf("identity = %+v err=%v", id, err)
	}
}

func TestAuthorizeQoderUsesSavedLogin(t *testing.T) {
	dir := t.TempDir()
	prev := qoderAuthPath
	qoderAuthPath = filepath.Join(dir, "auth.json")
	t.Cleanup(func() { qoderAuthPath = prev })

	c := qoderCreds{
		Access:    "dt-saved",
		Refresh:   "drt|user-1|machine-1",
		Expires:   time.Now().Add(time.Hour),
		UserID:    "user-1",
		MachineID: "machine-1",
	}
	if err := writeQoderCreds(c); err != nil {
		t.Fatal(err)
	}
	opened := false
	cfg, err := AuthorizeQoder(context.Background(), func(string) { opened = true })
	if err != nil {
		t.Fatal(err)
	}
	if opened {
		t.Fatal("已有登录却打开了浏览器")
	}
	if cfg.Provider != "qoder" || cfg.APIKey != "dt-saved" {
		t.Fatalf("cfg = %+v", cfg)
	}
}

func TestAuthorizeQoderDeviceFlow(t *testing.T) {
	var polls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "userinfo") {
			_, _ = w.Write([]byte(`{"id":"user-2","email":"a@b.c","name":"Ada"}`))
			return
		}
		polls++
		if polls == 1 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		_, _ = w.Write([]byte(`{"token":"dt-new","refresh_token":"drt-new","user_id":"user-2","expires_in":3600}`))
	}))
	defer srv.Close()

	prevAPI := qoderOpenAPI
	qoderOpenAPI = srv.URL
	t.Cleanup(func() { qoderOpenAPI = prevAPI })

	dir := t.TempDir()
	prev := qoderAuthPath
	qoderAuthPath = filepath.Join(dir, "auth.json")
	t.Cleanup(func() { qoderAuthPath = prev })

	var opened string
	cfg, err := AuthorizeQoder(context.Background(), func(u string) { opened = u })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(opened, "challenge=") {
		t.Fatalf("login url = %q", opened)
	}
	if cfg.APIKey != "dt-new" {
		t.Fatalf("cfg = %+v", cfg)
	}
	b, err := os.ReadFile(qoderAuthPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "dt-new") || !strings.Contains(string(b), "Ada") {
		t.Fatalf("auth file = %s", b)
	}
}

func TestQoderIdentityUsesSavedLoginWhenKeyIsStale(t *testing.T) {
	dir := t.TempDir()
	prev := qoderAuthPath
	qoderAuthPath = filepath.Join(dir, "auth.json")
	t.Cleanup(func() { qoderAuthPath = prev })
	if err := writeQoderCreds(qoderCreds{
		Access:    "dt-new",
		Expires:   time.Now().Add(time.Hour),
		UserID:    "user-new",
		MachineID: "machine-1",
	}); err != nil {
		t.Fatal(err)
	}
	id, err := qoderIdentity("dt-old")
	if err != nil || id.Access != "dt-new" || id.UserID != "user-new" {
		t.Fatalf("identity = %+v err=%v", id, err)
	}
	if _, err := qoderIdentity("pt-other"); err == nil || !strings.Contains(err.Error(), "需要先在设置里保存") {
		t.Fatalf("pat err = %v", err)
	}
	quotaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("authorization") != "Bearer dt-new" {
			http.Error(w, "bad token", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"userQuota":{"total":100,"remaining":12,"unit":"Credits"}}`))
	}))
	defer quotaSrv.Close()
	prevAPI := qoderOpenAPI
	qoderOpenAPI = quotaSrv.URL
	t.Cleanup(func() { qoderOpenAPI = prevAPI })
	quota, err := QoderAccountStatus(context.Background(), "dt-new")
	if err != nil || quota != "剩余 12 / 100 Credits" {
		t.Fatalf("quota = %q err=%v", quota, err)
	}
	// 检查必须和执行同源：qoderIdentity 能用旧 key 配新登录跑通，
	// 连接检查就不能单独报红——否则就是「对话能用，设置页说未生效」。
	if _, err := qoderIdentity("dt-old"); err != nil {
		t.Fatalf("stale key should still run: %v", err)
	}
	if _, err := QoderAccountStatus(context.Background(), "dt-old"); err != nil {
		t.Fatalf("连接检查比执行更严，会把能用的账号报成未生效：%v", err)
	}
}

func TestQoderQuotaReadsWrappedData(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"userQuota":{"total":"100","remaining":"12","unit":"Credits"}}}`))
	}))
	defer srv.Close()
	prevAPI := qoderOpenAPI
	qoderOpenAPI = srv.URL
	t.Cleanup(func() { qoderOpenAPI = prevAPI })
	got := qoderQuotaText(context.Background(), qoderCreds{Access: "dt-wrap"})
	if got != "剩余 12 / 100 Credits" {
		t.Fatalf("quota = %q", got)
	}
}

func TestQoderQuotaIncludesResourcePackage(t *testing.T) {
	dir := t.TempDir()
	prev := qoderAuthPath
	qoderAuthPath = filepath.Join(dir, "auth.json")
	t.Cleanup(func() { qoderAuthPath = prev })
	if err := writeQoderCreds(qoderCreds{
		Access:    "dt-pack",
		Expires:   time.Now().Add(time.Hour),
		UserID:    "user-pack",
		MachineID: "machine-1",
	}); err != nil {
		t.Fatal(err)
	}
	quotaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"isQuotaExceeded":false,"userQuota":{"total":3000,"used":3000,"remaining":0,"unit":"credits"},"orgResourcePackage":{"used":10789,"remaining":211,"cap":11000,"unit":"credits"}}`))
	}))
	defer quotaSrv.Close()
	prevAPI := qoderOpenAPI
	qoderOpenAPI = quotaSrv.URL
	t.Cleanup(func() { qoderOpenAPI = prevAPI })
	quota, err := QoderAccountStatus(context.Background(), "dt-pack")
	if err != nil || quota != "订阅剩余 0 / 3000 credits；资源包剩余 211 / 11000 credits" {
		t.Fatalf("quota = %q err=%v", quota, err)
	}
}

func TestQoderRequestBodyPutsImageBytesInMessageContent(t *testing.T) {
	png := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 1, 2, 3, 4}
	msgs := []Message{{
		Role:    "user",
		Content: "请结合附图分析 [Image #2]",
		Blocks:  []Block{{ID: "shot", MIME: "image/png", Data: png}},
	}}
	raw, err := qoderRequestBody(qoderModel{id: "DeepSeek-V4-Pro", key: "dmodel"}, false, "", msgs, nil)
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatal(err)
	}
	wireMsgs, _ := parsed["messages"].([]any)
	if len(wireMsgs) == 0 {
		t.Fatal("missing messages")
	}
	msgBlob, err := json.Marshal(wireMsgs)
	if err != nil {
		t.Fatal(err)
	}
	s := string(msgBlob)
	b64 := base64.StdEncoding.EncodeToString(png)
	if !strings.Contains(s, `"image_url"`) {
		t.Fatalf("messages must carry image_url parts, not a text placeholder only: %s", s)
	}
	if !strings.Contains(s, b64) {
		t.Fatalf("image bytes missing from messages content: %s", s)
	}
	if !strings.Contains(s, "data:image/png;base64,") {
		t.Fatalf("expected data URL in message parts: %s", s)
	}
	// 顶层字段可以保留作兼容，但不能代替 messages 里的像素。
	top, _ := parsed["image_urls"].([]any)
	if len(top) == 0 {
		t.Fatal("expected compatibility image_urls at request root")
	}
}
