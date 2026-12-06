package llm

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const qoderProviderID = "qoder"

var (
	qoderOpenAPI   = "https://openapi.qoder.sh"
	qoderLoginPage = "https://qoder.com/device/selectAccounts"
)

// qoderAuthPath 非空时读写都走它，测试用来隔离。
// qoderStorePath 是应用自己的登录文件。qoderImportPath 只读，默认是 pi 的登录文件。
var (
	qoderAuthPath   string
	qoderStorePath  string
	qoderImportPath string
)

// UseQoderStore 指定应用自己的登录文件。已有的 pi 登录只会读进来抄一份，不再写回去。
func UseQoderStore(path string) { qoderStorePath = path }

// qoderRefreshHook 在 access token 刷新后回调，把新 Key 交回上层写进配置。
// 不接这个钩子时，config 里会一直躺着刷新前的旧 Key。
var qoderRefreshHook func(access string)

// SetQoderRefreshHook 注册刷新回调。只在启动时接一次。
func SetQoderRefreshHook(fn func(access string)) { qoderRefreshHook = fn }

type qoderCreds struct {
	Access    string
	Refresh   string
	Expires   time.Time
	UserID    string
	Email     string
	Name      string
	MachineID string
}

type qoderAuthFile struct {
	Type      string `json:"type"`
	Refresh   string `json:"refresh"`
	Access    string `json:"access"`
	Expires   int64  `json:"expires"`
	UserID    string `json:"userID"`
	Email     string `json:"email"`
	Name      string `json:"name"`
	MachineID string `json:"machineID"`
}

func qoderOwnPath() string {
	if qoderAuthPath != "" {
		return qoderAuthPath
	}
	return qoderStorePath
}

func qoderImportFilePath() string {
	if qoderAuthPath != "" {
		return ""
	}
	if qoderImportPath != "" {
		return qoderImportPath
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".pi", "agent", "auth.json")
}

func qoderMachineID() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	for _, p := range []string{
		filepath.Join(home, ".qoder", ".auth", "machine_id"),
		filepath.Join(home, ".pi", "agent", "qoder-machine-id"),
	} {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if s := strings.TrimSpace(string(b)); s != "" {
			return s
		}
	}
	return ""
}

func readQoderCreds() (qoderCreds, bool) {
	if c, ok := readQoderCredsAt(qoderOwnPath()); ok {
		return c, true
	}
	imported, ok := readQoderCredsAt(qoderImportFilePath())
	if !ok {
		return qoderCreds{}, false
	}
	if own := qoderOwnPath(); own != "" {
		_ = writeQoderCreds(imported)
	}
	return imported, true
}

func readQoderCredsAt(path string) (qoderCreds, bool) {
	if path == "" {
		return qoderCreds{}, false
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return qoderCreds{}, false
	}
	var all map[string]qoderAuthFile
	if err := json.Unmarshal(b, &all); err != nil {
		return qoderCreds{}, false
	}
	raw, ok := all[qoderProviderID]
	if !ok || raw.Access == "" {
		return qoderCreds{}, false
	}
	c := qoderCreds{
		Access:    raw.Access,
		Refresh:   raw.Refresh,
		UserID:    raw.UserID,
		Email:     raw.Email,
		Name:      raw.Name,
		MachineID: raw.MachineID,
	}
	if raw.Expires > 0 {
		c.Expires = time.UnixMilli(raw.Expires)
	}
	if c.MachineID == "" {
		c.MachineID = qoderMachineID()
	}
	return c, true
}

func writeQoderCreds(c qoderCreds) error {
	path := qoderOwnPath()
	if path == "" {
		return fmt.Errorf("qoder: 没有登录文件路径")
	}
	if imp := qoderImportFilePath(); imp != "" && path == imp {
		return fmt.Errorf("qoder: 不写外部登录文件")
	}
	all := map[string]json.RawMessage{}
	if b, err := os.ReadFile(path); err == nil && len(b) > 0 {
		_ = json.Unmarshal(b, &all)
	}
	raw := qoderAuthFile{
		Type:      "oauth",
		Refresh:   c.Refresh,
		Access:    c.Access,
		Expires:   c.Expires.UnixMilli(),
		UserID:    c.UserID,
		Email:     c.Email,
		Name:      c.Name,
		MachineID: c.MachineID,
	}
	buf, err := json.Marshal(raw)
	if err != nil {
		return err
	}
	all[qoderProviderID] = buf
	out, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, out, 0o600)
}

func (c qoderCreds) valid() bool {
	return c.Access != "" && c.UserID != "" && (c.Expires.IsZero() || time.Now().Add(5*time.Minute).Before(c.Expires))
}

// LocalQoder 返回本机已经完成的 Qoder 登录。没有登录或已经过期时 ok 为 false。
func LocalQoder() (Config, bool) {
	c, ok := readQoderCreds()
	if !ok || !c.valid() {
		return Config{}, false
	}
	return Config{
		Provider: "qoder",
		BaseURL:  DefaultQoderBaseURL,
		APIKey:   c.Access,
		Model:    DefaultQoderModel,
	}, true
}

// AuthorizeQoder 复用本机登录。没有可用会话时打开浏览器，等用户在 Qoder 页面点授权。
func AuthorizeQoder(ctx context.Context, open func(string)) (Config, error) {
	if cfg, ok := LocalQoder(); ok {
		return cfg, nil
	}
	if c, ok := readQoderCreds(); ok && c.Access != "" {
		if next, err := refreshQoder(ctx, c); err == nil && next.valid() {
			_ = writeQoderCreds(next)
			return Config{Provider: "qoder", BaseURL: DefaultQoderBaseURL, APIKey: next.Access, Model: DefaultQoderModel}, nil
		}
	}
	c, err := qoderDeviceLogin(ctx, open)
	if err != nil {
		return Config{}, err
	}
	if err := writeQoderCreds(c); err != nil {
		return Config{}, err
	}
	return Config{Provider: "qoder", BaseURL: DefaultQoderBaseURL, APIKey: c.Access, Model: DefaultQoderModel}, nil
}

func qoderIdentity(apiKey string) (qoderCreds, error) {
	apiKey = strings.TrimSpace(apiKey)
	c, ok := readQoderCreds()
	var refreshErr error
	if ok && c.Access != "" {
		if !c.valid() {
			if next, err := refreshQoder(context.Background(), c); err == nil {
				c = next
				_ = writeQoderCreds(c)
				if qoderRefreshHook != nil && c.Access != "" {
					qoderRefreshHook(c.Access)
				}
			} else {
				refreshErr = err
			}
		}
		if c.valid() {
			if c.MachineID == "" {
				c.MachineID = qoderMachineID()
			}
			return c, nil
		}
	}
	if strings.HasPrefix(apiKey, "pt-") {
		next, err := exchangeQoderPAT(context.Background(), apiKey)
		if err != nil {
			return qoderCreds{}, err
		}
		if err := writeQoderCreds(next); err != nil {
			return qoderCreds{}, err
		}
		return next, nil
	}
	if !ok || c.Access == "" {
		return qoderIdentityMiss(apiKey)
	}
	if c.UserID == "" {
		return qoderCreds{}, fmt.Errorf("qoder: 登录信息不完整，请重新授权")
	}
	if refreshErr != nil {
		return qoderCreds{}, fmt.Errorf("qoder: 登录已过期，刷新没有成功。输入 /login 重新授权")
	}
	return qoderCreds{}, fmt.Errorf("qoder: 登录已过期。输入 /login 重新授权")
}

func qoderIdentityMiss(apiKey string) (qoderCreds, error) {
	if apiKey == "" {
		return qoderCreds{}, fmt.Errorf("qoder: 尚未登录")
	}
	if strings.HasPrefix(apiKey, "pt-") {
		return qoderCreds{}, fmt.Errorf("qoder: Personal Access Token 需要先在设置里保存")
	}
	return qoderCreds{}, fmt.Errorf("qoder: 没有可用的登录。输入 /login 重新授权，或保存 pt- 开头的 Key")
}

// QoderAccountStatus 确认这把 Key 能用，并尽量读出剩余额度。
// 额度接口失败时 quota 为空，登录本身仍然算成功。
//
// 判定必须和真正发请求时走同一套（qoderIdentity）。
// 这里曾经额外加了一道 apiKey == c.Access 的严格相等，
// 而 access token 会自动刷新：刷新后 config 里存的旧 key 永远对不上，
// 于是「对话能用，连接检查却报红」。检查不能比执行更严。
func QoderAccountStatus(ctx context.Context, apiKey string) (string, error) {
	c, err := qoderIdentity(apiKey)
	if err != nil {
		return "", err
	}
	return qoderQuotaText(ctx, c), nil
}

// QoderCurrentAccess 返回登录文件里当前的 access token。
// 刷新后谁拿着旧 key，谁就该把它换掉，否则配置里会长期躺着一把废 token。
func QoderCurrentAccess() string {
	c, ok := readQoderCreds()
	if !ok {
		return ""
	}
	return c.Access
}

type qoderNum float64

func (n *qoderNum) UnmarshalJSON(b []byte) error {
	b = bytesTrim(b)
	if len(b) == 0 || string(b) == "null" {
		return nil
	}
	if b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		if s == "" {
			return nil
		}
		v, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return err
		}
		*n = qoderNum(v)
		return nil
	}
	v, err := strconv.ParseFloat(string(b), 64)
	if err != nil {
		return err
	}
	*n = qoderNum(v)
	return nil
}

func bytesTrim(b []byte) []byte {
	for len(b) > 0 && (b[0] == ' ' || b[0] == '\n' || b[0] == '\t' || b[0] == '\r') {
		b = b[1:]
	}
	for len(b) > 0 && (b[len(b)-1] == ' ' || b[len(b)-1] == '\n' || b[len(b)-1] == '\t' || b[len(b)-1] == '\r') {
		b = b[:len(b)-1]
	}
	return b
}

type qoderQuotaBucket struct {
	Total     qoderNum `json:"total"`
	Used      qoderNum `json:"used"`
	Remaining qoderNum `json:"remaining"`
	Unit      string   `json:"unit"`
	Cap       qoderNum `json:"cap"`
}

func (b qoderQuotaBucket) limit() float64 {
	if b.Total > 0 {
		return float64(b.Total)
	}
	return float64(b.Cap)
}

func (b qoderQuotaBucket) present() bool {
	return b.limit() > 0 || b.Used > 0 || b.Remaining > 0
}

func qoderQuotaText(ctx context.Context, c qoderCreds) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, qoderOpenAPI+"/api/v2/quota/usage", nil)
	if err != nil {
		return ""
	}
	req.Header.Set("authorization", "Bearer "+c.Access)
	req.Header.Set("accept", "application/json")
	resp, err := httpClient.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	payload, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	payload = unwrapQoderData(payload)
	var data struct {
		UserQuota          qoderQuotaBucket `json:"userQuota"`
		AddOnQuota         qoderQuotaBucket `json:"addOnQuota"`
		OrgResourcePackage qoderQuotaBucket `json:"orgResourcePackage"`
		SharedQuota        qoderQuotaBucket `json:"sharedQuota"`
		IsQuotaExceeded    bool             `json:"isQuotaExceeded"`
	}
	if json.Unmarshal(payload, &data) != nil {
		return ""
	}
	org := data.OrgResourcePackage
	if !org.present() {
		org = data.SharedQuota
	}
	type labeledQuota struct {
		label  string
		bucket qoderQuotaBucket
	}
	var parts []labeledQuota
	if data.UserQuota.present() {
		parts = append(parts, labeledQuota{"订阅", data.UserQuota})
	}
	if data.AddOnQuota.present() {
		parts = append(parts, labeledQuota{"加量包", data.AddOnQuota})
	}
	if org.present() {
		parts = append(parts, labeledQuota{"资源包", org})
	}
	if len(parts) == 0 {
		return ""
	}
	anyLeft := false
	for _, p := range parts {
		if p.bucket.Remaining > 0 {
			anyLeft = true
			break
		}
	}
	if data.IsQuotaExceeded && !anyLeft {
		if len(parts) == 1 && parts[0].label == "订阅" {
			b := parts[0].bucket
			return fmt.Sprintf("额度已用完（%g / %g %s）", b.Remaining, b.limit(), qoderQuotaUnit(b))
		}
		bits := make([]string, len(parts))
		for i, p := range parts {
			bits[i] = fmt.Sprintf("%s %g / %g %s", p.label, p.bucket.Remaining, p.bucket.limit(), qoderQuotaUnit(p.bucket))
		}
		return "额度已用完（" + strings.Join(bits, "；") + "）"
	}
	if len(parts) == 1 && parts[0].label == "订阅" {
		b := parts[0].bucket
		return fmt.Sprintf("剩余 %g / %g %s", b.Remaining, b.limit(), qoderQuotaUnit(b))
	}
	bits := make([]string, len(parts))
	for i, p := range parts {
		bits[i] = fmt.Sprintf("%s剩余 %g / %g %s", p.label, p.bucket.Remaining, p.bucket.limit(), qoderQuotaUnit(p.bucket))
	}
	return strings.Join(bits, "；")
}

func unwrapQoderData(payload []byte) []byte {
	var envelope map[string]json.RawMessage
	if json.Unmarshal(payload, &envelope) != nil {
		return payload
	}
	raw, ok := envelope["data"]
	if !ok || len(raw) == 0 || raw[0] != '{' {
		return payload
	}
	var inner map[string]json.RawMessage
	if json.Unmarshal(raw, &inner) != nil {
		return payload
	}
	for _, key := range []string{"userQuota", "addOnQuota", "orgResourcePackage", "sharedQuota", "isQuotaExceeded"} {
		if _, ok := inner[key]; ok {
			return raw
		}
	}
	return payload
}

func qoderQuotaUnit(b qoderQuotaBucket) string {
	if b.Unit != "" {
		return b.Unit
	}
	return "Credits"
}

// AdoptQoderAPIKey 把用户填写的 Key 换成可发请求的登录。
// pt- 开头的是 Personal Access Token，要先换成 job token；其它按访问令牌校验。
func AdoptQoderAPIKey(ctx context.Context, key string) (Config, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return Config{}, fmt.Errorf("qoder: 请先填写 API Key")
	}
	var c qoderCreds
	var err error
	if strings.HasPrefix(key, "pt-") {
		c, err = exchangeQoderPAT(ctx, key)
	} else {
		c = qoderCreds{Access: key, MachineID: qoderMachineID()}
		fillQoderProfile(ctx, &c)
		if c.UserID == "" {
			err = fmt.Errorf("qoder: 这个 Key 无法通过校验，请用浏览器授权，或填写 pt- 开头的 Personal Access Token")
		}
	}
	if err != nil {
		return Config{}, err
	}
	if c.MachineID == "" {
		c.MachineID = qoderMachineID()
	}
	if err := writeQoderCreds(c); err != nil {
		return Config{}, err
	}
	return Config{Provider: "qoder", BaseURL: DefaultQoderBaseURL, APIKey: c.Access, Model: DefaultQoderModel}, nil
}

func exchangeQoderPAT(ctx context.Context, pat string) (qoderCreds, error) {
	body, _ := json.Marshal(map[string]string{"personal_token": pat})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, qoderOpenAPI+"/api/v1/jobToken/exchange", bytesReader(body))
	if err != nil {
		return qoderCreds{}, err
	}
	req.Header.Set("content-type", "application/json")
	req.Header.Set("accept", "application/json")
	req.Header.Set("cosy-version", "1.0.1")
	req.Header.Set("cosy-clienttype", "5")
	resp, err := httpClient.Do(req)
	if err != nil {
		return qoderCreds{}, fmt.Errorf("qoder: 换取登录失败: %w", err)
	}
	defer resp.Body.Close()
	payload, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return qoderCreds{}, fmt.Errorf("qoder: 换取登录失败 %d", resp.StatusCode)
	}
	var data struct {
		Token        string `json:"token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresAt    string `json:"expires_at"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(payload, &data); err != nil || data.Token == "" {
		return qoderCreds{}, fmt.Errorf("qoder: 换取登录没有返回 token")
	}
	c := qoderCreds{
		Access:    data.Token,
		Expires:   parseQoderExpiry(data.ExpiresAt, data.ExpiresIn).Add(-5 * time.Minute),
		MachineID: qoderMachineID(),
	}
	fillQoderProfile(ctx, &c)
	if c.UserID == "" {
		return qoderCreds{}, fmt.Errorf("qoder: 登录成功但没有用户信息")
	}
	c.Refresh = "pat|" + pat + "|" + data.RefreshToken + "|" + c.UserID + "|" + c.MachineID
	return c, nil
}

func refreshQoder(ctx context.Context, c qoderCreds) (qoderCreds, error) {
	parts := strings.Split(c.Refresh, "|")
	token := parts[0]
	if token == "pat" {
		if len(parts) < 2 || parts[1] == "" {
			return c, fmt.Errorf("qoder: 没有可刷新的登录")
		}
		return exchangeQoderPAT(ctx, parts[1])
	}
	if token == "" {
		return c, fmt.Errorf("qoder: 没有可刷新的登录")
	}
	body, _ := json.Marshal(map[string]string{"refreshToken": token})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, qoderRefreshURL, bytesReader(body))
	if err != nil {
		return c, err
	}
	req.Header.Set("content-type", "application/json")
	req.Header.Set("authorization", "Bearer "+c.Access)
	req.Header.Set("accept", "application/json")
	resp, err := httpClient.Do(req)
	if err != nil {
		return c, err
	}
	defer resp.Body.Close()
	payload, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return c, fmt.Errorf("qoder: refresh %d", resp.StatusCode)
	}
	var data struct {
		Token        string `json:"token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresAt    string `json:"expires_at"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(payload, &data); err != nil || data.Token == "" {
		return c, fmt.Errorf("qoder: refresh 没有返回 token")
	}
	userID := c.UserID
	machine := c.MachineID
	if len(parts) > 1 && parts[1] != "" {
		userID = parts[1]
	}
	if len(parts) > 2 && parts[2] != "" {
		machine = parts[2]
	}
	next := c
	next.Access = data.Token
	if data.RefreshToken != "" {
		token = data.RefreshToken
	}
	next.Refresh = token + "|" + userID + "|" + machine
	next.UserID = userID
	next.MachineID = machine
	next.Expires = parseQoderExpiry(data.ExpiresAt, data.ExpiresIn).Add(-5 * time.Minute)
	return next, nil
}

func qoderDeviceLogin(ctx context.Context, open func(string)) (qoderCreds, error) {
	verifier, challenge, err := qoderPKCE()
	if err != nil {
		return qoderCreds{}, err
	}
	nonce := qoderUUID()
	machine := qoderMachineID()
	if machine == "" {
		machine = qoderUUID()
	}
	loginURL := fmt.Sprintf("%s?challenge=%s&challenge_method=S256&machine_id=%s&nonce=%s",
		qoderLoginPage, challenge, machine, nonce)
	if open != nil {
		open(loginURL)
	}
	poll := fmt.Sprintf("%s/api/v1/deviceToken/poll?nonce=%s&verifier=%s&challenge_method=S256",
		qoderOpenAPI, nonce, verifier)
	deadline := time.Now().Add(3 * time.Minute)
	wait := false
	for {
		if err := ctx.Err(); err != nil {
			return qoderCreds{}, err
		}
		if time.Now().After(deadline) {
			return qoderCreds{}, fmt.Errorf("qoder: 授权超时")
		}
		if wait {
			select {
			case <-ctx.Done():
				return qoderCreds{}, ctx.Err()
			case <-time.After(2 * time.Second):
			}
		}
		wait = true
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, poll, nil)
		if err != nil {
			return qoderCreds{}, err
		}
		req.Header.Set("accept", "application/json")
		resp, err := httpClient.Do(req)
		if err != nil {
			return qoderCreds{}, err
		}
		payload, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusNotFound {
			continue
		}
		if resp.StatusCode != http.StatusOK {
			return qoderCreds{}, fmt.Errorf("qoder: 授权失败 %d", resp.StatusCode)
		}
		var data struct {
			Token        string `json:"token"`
			RefreshToken string `json:"refresh_token"`
			UserID       string `json:"user_id"`
			ExpiresAt    string `json:"expires_at"`
			ExpiresIn    int64  `json:"expires_in"`
		}
		if err := json.Unmarshal(payload, &data); err != nil || data.Token == "" {
			return qoderCreds{}, fmt.Errorf("qoder: 授权没有返回 token")
		}
		c := qoderCreds{
			Access:    data.Token,
			Refresh:   data.RefreshToken + "|" + data.UserID + "|" + machine,
			Expires:   parseQoderExpiry(data.ExpiresAt, data.ExpiresIn).Add(-5 * time.Minute),
			UserID:    data.UserID,
			MachineID: machine,
		}
		fillQoderProfile(ctx, &c)
		return c, nil
	}
}

func fillQoderProfile(ctx context.Context, c *qoderCreds) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, qoderOpenAPI+"/api/v1/userinfo", nil)
	if err != nil {
		return
	}
	req.Header.Set("authorization", "Bearer "+c.Access)
	req.Header.Set("accept", "application/json")
	resp, err := httpClient.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return
	}
	var info struct {
		ID       string `json:"id"`
		Email    string `json:"email"`
		Name     string `json:"name"`
		Username string `json:"username"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		return
	}
	if c.UserID == "" {
		c.UserID = info.ID
	}
	c.Email = info.Email
	if info.Name != "" {
		c.Name = info.Name
	} else {
		c.Name = info.Username
	}
}

func parseQoderExpiry(at string, in int64) time.Time {
	if at != "" {
		if t, err := time.Parse(time.RFC3339, at); err == nil {
			return t
		}
		if ms, err := parseInt64(at); err == nil && ms > 0 {
			return time.UnixMilli(ms)
		}
	}
	if in > 0 {
		return time.Now().Add(time.Duration(in) * time.Second)
	}
	return time.Now().Add(30 * 24 * time.Hour)
}

func parseInt64(s string) (int64, error) {
	var n int64
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, fmt.Errorf("nan")
		}
		n = n*10 + int64(r-'0')
	}
	return n, nil
}

func qoderPKCE() (verifier, challenge string, err error) {
	buf := make([]byte, 32)
	if _, err = rand.Read(buf); err != nil {
		return "", "", err
	}
	verifier = base64.RawURLEncoding.EncodeToString(buf)
	sum := sha256.Sum256([]byte(verifier))
	challenge = base64.RawURLEncoding.EncodeToString(sum[:])
	return verifier, challenge, nil
}

func qoderUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
