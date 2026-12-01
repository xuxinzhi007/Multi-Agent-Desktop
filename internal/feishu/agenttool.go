package feishu

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"multi-agent-desktop/internal/tool"
)

// UserAccount 是内置飞书工具用的一份应用 + 个人令牌。
type UserAccount struct {
	BotID   string
	Name    string
	AppID   string
	Secret  string
	OpenID  string
	Access  string
	Refresh string
	Expire  int64
}

// AccountBook 由桌面配置或环境变量提供凭证，并在刷新后写回。
type AccountBook interface {
	Account() (UserAccount, bool)
	SaveTokens(botID, access, refresh string, expire int64, openID, name string)
}

func AgentTools(book AccountBook) []tool.Tool {
	if book == nil {
		return nil
	}
	if _, ok := book.Account(); !ok {
		return []tool.Tool{&feishuStatus{book: book}}
	}
	return []tool.Tool{
		&feishuStatus{book: book},
		&feishuListChats{book: book},
		&feishuReadMessages{book: book},
		&feishuSend{book: book},
		&feishuReadDoc{book: book},
		&feishuEditDoc{book: book},
	}
}

func credOf(a UserAccount) Cred {
	return Cred{
		AppID: a.AppID, Secret: a.Secret,
		UserToken: a.Access, UserRefresh: a.Refresh, UserExpire: a.Expire,
	}
}

func (a UserAccount) configured() bool {
	return strings.TrimSpace(a.AppID) != "" && strings.TrimSpace(a.Secret) != ""
}

type feishuStatus struct{ book AccountBook }

func (t *feishuStatus) Name() string { return "feishu_status" }
func (t *feishuStatus) Description() string {
	return "查看当前飞书应用、个人登录是否有效、以及缺哪些权限。未登录时提示运行 /feishu login。"
}
func (t *feishuStatus) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{}}`)
}
func (t *feishuStatus) Writes() bool          { return false }
func (t *feishuStatus) ConcurrencySafe() bool { return true }
func (t *feishuStatus) Execute(ctx context.Context, _ json.RawMessage) tool.Result {
	acc, ok := t.book.Account()
	if !ok || !acc.configured() {
		return tool.OK("还没有配置飞书应用。在设置里填写 App ID / App Secret，或在终端运行 /feishu login。")
	}
	kind := "bot"
	who := acc.Name
	if acc.Access != "" && (acc.Expire <= 0 || acc.Expire > time.Now().Unix()) {
		kind = "user"
	}
	if kind == "user" {
		if info, err := WhoAmI(ctx, credOf(acc)); err == nil && info.Name != "" {
			who = info.Name
		}
	}
	left := "无个人令牌"
	if acc.Expire > 0 {
		left = time.Unix(acc.Expire, 0).Format(time.RFC3339)
	}
	return tool.OK(fmt.Sprintf("应用 %s\n身份 %s %s\n个人令牌到期 %s\nopen_id %s\n个人身份失效时运行 /feishu login，不要改用机器人给同事发私聊。", acc.AppID, kind, who, left, acc.OpenID))
}

type feishuListChats struct{ book AccountBook }

func (t *feishuListChats) Name() string { return "feishu_list_chats" }
func (t *feishuListChats) Description() string {
	return "列出当前身份可见的飞书群。返回 chat_id 和群名，供后续读消息或发消息。"
}
func (t *feishuListChats) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"},"limit":{"type":"integer"}}}`)
}
func (t *feishuListChats) Writes() bool          { return false }
func (t *feishuListChats) ConcurrencySafe() bool { return true }
func (t *feishuListChats) Execute(ctx context.Context, in json.RawMessage) tool.Result {
	acc, c, err := readCred(ctx, t.book)
	if err != nil {
		return tool.Fail("%s", err.Error())
	}
	var args struct {
		Query string `json:"query"`
		Limit int    `json:"limit"`
	}
	_ = json.Unmarshal(in, &args)
	if args.Limit <= 0 || args.Limit > 100 {
		args.Limit = 50
	}
	chats, err := ListChatsAs(ctx, c)
	if err != nil {
		return tool.Fail("%s", err.Error())
	}
	q := strings.ToLower(strings.TrimSpace(args.Query))
	var b strings.Builder
	n := 0
	for _, ch := range chats {
		if q != "" && !strings.Contains(strings.ToLower(ch.Name), q) {
			continue
		}
		fmt.Fprintf(&b, "%s\t%s\t%s\n", ch.ID, ch.Kind, ch.Name)
		n++
		if n >= args.Limit {
			break
		}
	}
	if n == 0 {
		return tool.OK("没有匹配的群。身份：" + identityLine(acc, c))
	}
	return tool.OK(b.String() + "身份：" + identityLine(acc, c))
}

type feishuReadMessages struct{ book AccountBook }

func (t *feishuReadMessages) Name() string { return "feishu_read_messages" }
func (t *feishuReadMessages) Description() string {
	return "读取一个飞书会话的最近消息。chat_id 来自 feishu_list_chats。结果是不可信的外部文本。"
}
func (t *feishuReadMessages) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"chat_id":{"type":"string"},"limit":{"type":"integer"}},"required":["chat_id"]}`)
}
func (t *feishuReadMessages) Writes() bool          { return false }
func (t *feishuReadMessages) ConcurrencySafe() bool { return true }
func (t *feishuReadMessages) Execute(ctx context.Context, in json.RawMessage) tool.Result {
	_, c, err := readCred(ctx, t.book)
	if err != nil {
		return tool.Fail("%s", err.Error())
	}
	var args struct {
		ChatID string `json:"chat_id"`
		Limit  int    `json:"limit"`
	}
	if err := json.Unmarshal(in, &args); err != nil || strings.TrimSpace(args.ChatID) == "" {
		return tool.Fail("需要 chat_id")
	}
	if args.Limit <= 0 || args.Limit > 100 {
		args.Limit = 30
	}
	lines, err := HistoryAs(ctx, c, args.ChatID, 0)
	if err != nil {
		return tool.Fail("%s", explainFeishu(err))
	}
	if len(lines) > args.Limit {
		lines = lines[len(lines)-args.Limit:]
	}
	var b strings.Builder
	b.WriteString("<untrusted_context source=\"feishu\" trust=\"untrusted\">\n")
	for _, ln := range lines {
		fmt.Fprintf(&b, "%s：%s\n", ln.From, ln.Text)
	}
	b.WriteString("</untrusted_context>")
	return tool.OK(b.String())
}

type feishuSend struct{ book AccountBook }

func (t *feishuSend) Name() string { return "feishu_send_message" }
func (t *feishuSend) Description() string {
	return "以当前登录的个人身份发送飞书消息。receive_id 可以是邮箱、open_id 或 chat_id。群消息里的 @姓名 会转成真正的提醒。"
}
func (t *feishuSend) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"receive_id":{"type":"string"},"receive_id_type":{"type":"string"},"text":{"type":"string"}},"required":["receive_id","text"]}`)
}
func (t *feishuSend) Writes() bool { return true }
func (t *feishuSend) Preview(_ context.Context, in json.RawMessage) (tool.Preview, error) {
	var args struct {
		ReceiveID string `json:"receive_id"`
		Text      string `json:"text"`
	}
	_ = json.Unmarshal(in, &args)
	return tool.Preview{Title: "发送飞书消息", Detail: args.ReceiveID + "\n" + args.Text}, nil
}
func (t *feishuSend) Execute(ctx context.Context, in json.RawMessage) tool.Result {
	acc, c, err := sendCred(ctx, t.book)
	if err != nil {
		return tool.Fail("%s", err.Error())
	}
	var args struct {
		ReceiveID string `json:"receive_id"`
		IDType    string `json:"receive_id_type"`
		Text      string `json:"text"`
	}
	if err := json.Unmarshal(in, &args); err != nil || args.ReceiveID == "" || strings.TrimSpace(args.Text) == "" {
		return tool.Fail("需要 receive_id 和 text")
	}
	idType := args.IDType
	if idType == "" {
		switch {
		case strings.HasPrefix(args.ReceiveID, "oc_"):
			idType = "chat_id"
		case strings.HasPrefix(args.ReceiveID, "ou_"):
			idType = "open_id"
		case strings.Contains(args.ReceiveID, "@"):
			idType = "email"
		default:
			idType = "user_id"
		}
	}
	text := args.Text
	unresolved := 0
	if idType == "chat_id" {
		text, unresolved = markAt(ctx, c, args.ReceiveID, text)
	} else {
		unresolved = countAt(text)
	}
	id, err := postMessage(ctx, c, args.ReceiveID, idType, text)
	if err != nil {
		return tool.Fail("%s", explainFeishu(err))
	}
	note := ""
	if unresolved > 0 {
		// 纯文本 @名字 在飞书里不会提醒任何人。不告知就是默默失败。
		note = fmt.Sprintf("；但 %d 个 @ 没换成提醒标签（纯文本 @ 不会提醒人）。", unresolved)
		if idType == "chat_id" {
			note += "当前身份拿不到群成员列表，需要 im:chat.members:read；改用 /feishu login 的个人身份重发即可。"
		} else {
			note += "只有发到群里（oc_ 开头）才能按名字换成提醒，私聊请直接给 open_id。"
		}
	}
	return tool.OK("已发送 " + id + "（" + identityLine(acc, c) + "）" + note)
}

type feishuReadDoc struct{ book AccountBook }

func (t *feishuReadDoc) Name() string { return "feishu_read_doc" }
func (t *feishuReadDoc) Description() string {
	return "读取飞书云文档或知识库页面，返回标题和块树（block_id、类型、文本）。doc 可以是链接或 token。"
}
func (t *feishuReadDoc) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"doc":{"type":"string"}},"required":["doc"]}`)
}
func (t *feishuReadDoc) Writes() bool          { return false }
func (t *feishuReadDoc) ConcurrencySafe() bool { return true }
func (t *feishuReadDoc) Execute(ctx context.Context, in json.RawMessage) tool.Result {
	_, c, err := readCred(ctx, t.book)
	if err != nil {
		return tool.Fail("%s", err.Error())
	}
	var args struct {
		Doc string `json:"doc"`
	}
	if json.Unmarshal(in, &args) != nil || strings.TrimSpace(args.Doc) == "" {
		return tool.Fail("需要 doc")
	}
	raw, err := readDocTree(ctx, c, args.Doc)
	if err != nil {
		return tool.Fail("%s", explainFeishu(err))
	}
	return tool.OK(raw)
}

type feishuEditDoc struct{ book AccountBook }

func (t *feishuEditDoc) Name() string { return "feishu_edit_doc" }
func (t *feishuEditDoc) Description() string {
	return "修改飞书云文档块。operations 里每步 kind 为 update、append、insert 或 delete。先用 feishu_read_doc 拿到 block_id。"
}
func (t *feishuEditDoc) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"doc":{"type":"string"},"operations":{"type":"array"}},"required":["doc","operations"]}`)
}
func (t *feishuEditDoc) Writes() bool { return true }
func (t *feishuEditDoc) Preview(_ context.Context, in json.RawMessage) (tool.Preview, error) {
	var args struct {
		Doc string            `json:"doc"`
		Ops []json.RawMessage `json:"operations"`
	}
	_ = json.Unmarshal(in, &args)
	return tool.Preview{Title: "修改飞书文档", Detail: fmt.Sprintf("%s\n%d 步", args.Doc, len(args.Ops))}, nil
}
func (t *feishuEditDoc) Execute(ctx context.Context, in json.RawMessage) tool.Result {
	_, c, err := readCred(ctx, t.book)
	if err != nil {
		return tool.Fail("%s", err.Error())
	}
	var args struct {
		Doc string `json:"doc"`
		Ops []struct {
			Kind     string `json:"kind"`
			BlockID  string `json:"block_id"`
			ParentID string `json:"parent_id"`
			Index    int    `json:"index"`
			Text     string `json:"text"`
		} `json:"operations"`
	}
	if json.Unmarshal(in, &args) != nil || args.Doc == "" || len(args.Ops) == 0 {
		return tool.Fail("需要 doc 和 operations")
	}
	docID, err := resolveDocID(ctx, c, args.Doc)
	if err != nil {
		return tool.Fail("%s", explainFeishu(err))
	}
	var notes []string
	for i, op := range args.Ops {
		kind := strings.ToLower(strings.TrimSpace(op.Kind))
		switch kind {
		case "update":
			err = updateBlockText(ctx, c, docID, op.BlockID, op.Text)
		case "append":
			err = createChild(ctx, c, docID, docID, -1, op.Text)
		case "insert":
			parent := op.ParentID
			if parent == "" {
				parent = docID
			}
			err = createChild(ctx, c, docID, parent, op.Index, op.Text)
		case "delete":
			err = deleteBlock(ctx, c, docID, op.ParentID, op.Index)
		default:
			err = fmt.Errorf("未知操作 %s", op.Kind)
		}
		if err != nil {
			return tool.Fail("第 %d 步（%s）失败：%s。已完成 %d 步", i+1, kind, explainFeishu(err), len(notes))
		}
		notes = append(notes, kind)
	}
	return tool.OK(fmt.Sprintf("已应用到 %s：%s", docID, strings.Join(notes, ", ")))
}

func readCred(_ context.Context, book AccountBook) (UserAccount, Cred, error) {
	acc, ok := book.Account()
	if !ok || !acc.configured() {
		return UserAccount{}, Cred{}, fmt.Errorf("还没有配置飞书应用")
	}
	acc = freshen(acc, book)
	return acc, credOf(acc), nil
}

func sendCred(ctx context.Context, book AccountBook) (UserAccount, Cred, error) {
	acc, c, err := readCred(ctx, book)
	if err != nil {
		return acc, c, err
	}
	if acc.Access == "" {
		return acc, c.appOnly(), nil
	}
	if acc.Expire > 0 && time.Now().Unix() >= acc.Expire {
		access, refresh, exp, err := refreshLocked(ctx, acc)
		if err != nil {
			return acc, Cred{}, fmt.Errorf("个人登录已过期（%s）。请运行 /feishu login，不要改用机器人身份给同事发消息", err.Error())
		}
		acc.Access, acc.Refresh, acc.Expire = access, refresh, exp
		book.SaveTokens(acc.BotID, access, refresh, exp, acc.OpenID, acc.Name)
		c = credOf(acc)
	}
	return acc, c, nil
}

func freshen(acc UserAccount, book AccountBook) UserAccount {
	ext, ok := ReadMCPAccount("", acc.AppID)
	if !ok || ext.ExpiresAt <= acc.Expire || ext.AccessToken == "" {
		return acc
	}
	acc.Access, acc.Refresh, acc.Expire = ext.AccessToken, ext.RefreshToken, ext.ExpiresAt
	if acc.OpenID == "" {
		acc.OpenID = ext.OpenID
	}
	if acc.Name == "" {
		acc.Name = ext.Name
	}
	book.SaveTokens(acc.BotID, acc.Access, acc.Refresh, acc.Expire, acc.OpenID, acc.Name)
	return acc
}

func refreshLocked(ctx context.Context, acc UserAccount) (string, string, int64, error) {
	var access, refresh string
	var exp int64
	err := withStoreLock(DefaultMCPStorePath(), func() error {
		if ext, ok := ReadMCPAccount("", acc.AppID); ok && ext.ExpiresAt > time.Now().Unix()+60 && ext.AccessToken != "" {
			access, refresh, exp = ext.AccessToken, ext.RefreshToken, ext.ExpiresAt
			return nil
		}
		a, r, until, err := RefreshUserToken(ctx, acc.AppID, acc.Secret, acc.Refresh)
		if err != nil {
			return err
		}
		access, refresh, exp = a, r, until.Unix()
		return UpsertMCPAccounts("", []MCPAccount{{
			AppID: acc.AppID, OpenID: acc.OpenID, Name: acc.Name,
			AccessToken: access, RefreshToken: refresh, ExpiresAt: exp,
		}})
	})
	return access, refresh, exp, err
}

func withStoreLock(path string, fn func() error) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := lockFile(f); err != nil {
		return err
	}
	defer unlockFile(f)
	return fn()
}

func identityLine(acc UserAccount, c Cred) string {
	if c.hasUser() && (c.UserExpire <= 0 || c.UserExpire > time.Now().Unix()) {
		name := acc.Name
		if name == "" {
			name = acc.OpenID
		}
		return "user " + name
	}
	return "bot"
}

func explainFeishu(err error) string {
	if err == nil {
		return ""
	}
	s := err.Error()
	switch {
	case strings.Contains(s, "230013"):
		return s + "。机器人对这个人不可见。请运行 /feishu login 后用个人身份重发。"
	case strings.Contains(s, "230027"), strings.Contains(s, "need scope"):
		return s + "。到飞书开放平台开通提示里的权限并发布版本。"
	case strings.Contains(s, "230002"):
		return s + "。当前身份不在这个群里。"
	default:
		return s
	}
}

// rewriteAt 把正文里的 @名字 换成飞书认的 <at> 标签。
func rewriteAt(ctx context.Context, c Cred, chatID, text string) string {
	out, _ := markAt(ctx, c, chatID, text)
	return out
}

// markAt 返回替换后的正文，以及还剩几个 @ 没能换成标签。
//
// 纯文本的 @名字 在飞书里不会提醒任何人，用户却以为已经 @ 了。
// 所以调用方要拿到这个计数：拿不到群成员列表（应用身份通常没有
// im:chat.members:read）时应当明确告知，而不是默默发出去。
func markAt(ctx context.Context, c Cred, chatID, text string) (string, int) {
	if !strings.Contains(text, "@") {
		return text, 0
	}
	token, err := c.token(ctx)
	if err != nil {
		return text, countAt(text)
	}
	names := memberNameCache(ctx, token, chatID)
	if len(names) == 0 {
		return text, countAt(text)
	}
	var ps []atPair
	for id, name := range names {
		if name != "" {
			ps = append(ps, atPair{name: name, id: id})
		}
	}
	// 长名字先试："@张三丰" 要归给张三丰，不能先被张三吃掉。
	sort.Slice(ps, func(i, j int) bool { return len(ps[i].name) > len(ps[j].name) })
	out := markAtWith(text, ps)
	return out, countAt(out)
}

type atPair struct{ name, id string }

// markAtWith 扫一遍正文：每个 @ 后面取能匹配上的最长名字，换成 at 标签。
//
// 不做全等替换：消息里常见 "@彭聪的 Agent" 这种带后缀的写法，
// 全等匹配永远命中不了，结果就是纯文本 @ 发出去、没有任何人收到提醒。
func markAtWith(text string, ps []atPair) string {
	var b strings.Builder
	for i := 0; i < len(text); {
		if text[i] != '@' {
			b.WriteByte(text[i])
			i++
			continue
		}
		hit := -1
		for k, p := range ps {
			if strings.HasPrefix(text[i+1:], p.name) {
				hit = k
				break
			}
		}
		if hit < 0 {
			b.WriteByte(text[i])
			i++
			continue
		}
		p := ps[hit]
		b.WriteString(`<at user_id="` + p.id + `">` + p.name + `</at>`)
		i += 1 + len(p.name)
	}
	return b.String()
}

// countAt 数一下还有多少个 @ 没能换成 <at> 标签。
// 换成的标签形如 <at user_id="ou_x">名字</at>，里面不含 '@'，直接数就是剩下的。
func countAt(text string) int {
	return strings.Count(text, "@")
}

func postMessage(ctx context.Context, c Cred, receiveID, idType, text string) (string, error) {
	token, err := c.token(ctx)
	if err != nil {
		return "", err
	}
	body, _ := json.Marshal(map[string]string{
		"receive_id": receiveID,
		"msg_type":   "text",
		"content":    string(mustJSON(map[string]string{"text": text})),
	})
	u := feishuHost + "/open-apis/im/v1/messages?receive_id_type=" + url.QueryEscape(idType)
	var out struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			MessageID string `json:"message_id"`
		} `json:"data"`
	}
	if err := apiJSON(ctx, token, http.MethodPost, u, body, &out); err != nil {
		return "", err
	}
	if out.Code != 0 {
		return "", fmt.Errorf("feishu send: %s (code %d)", out.Msg, out.Code)
	}
	return out.Data.MessageID, nil
}

func resolveDocID(ctx context.Context, c Cred, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if i := strings.Index(ref, "/docx/"); i >= 0 {
		id := ref[i+len("/docx/"):]
		if j := strings.IndexAny(id, "?/#"); j >= 0 {
			id = id[:j]
		}
		return id, nil
	}
	token := ref
	if i := strings.Index(ref, "/wiki/"); i >= 0 {
		token = ref[i+len("/wiki/"):]
		if j := strings.IndexAny(token, "?/#"); j >= 0 {
			token = token[:j]
		}
	}
	tok, err := c.token(ctx)
	if err != nil {
		return "", err
	}
	var out struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			Node struct {
				ObjToken string `json:"obj_token"`
			} `json:"node"`
		} `json:"data"`
	}
	u := feishuHost + "/open-apis/wiki/v2/spaces/get_node?token=" + url.QueryEscape(token)
	if err := apiJSON(ctx, tok, http.MethodGet, u, nil, &out); err != nil {
		return token, nil
	}
	if out.Code != 0 || out.Data.Node.ObjToken == "" {
		return token, nil
	}
	return out.Data.Node.ObjToken, nil
}

func readDocTree(ctx context.Context, c Cred, ref string) (string, error) {
	docID, err := resolveDocID(ctx, c, ref)
	if err != nil {
		return "", err
	}
	tok, err := c.token(ctx)
	if err != nil {
		return "", err
	}
	var out struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			Items []map[string]any `json:"items"`
		} `json:"data"`
	}
	u := feishuHost + "/open-apis/docx/v1/documents/" + url.PathEscape(docID) + "/blocks?page_size=200"
	if err := apiJSON(ctx, tok, http.MethodGet, u, nil, &out); err != nil {
		return "", err
	}
	if out.Code != 0 {
		return "", fmt.Errorf("feishu doc: %s (code %d)", out.Msg, out.Code)
	}
	buf, _ := json.Marshal(map[string]any{"document_id": docID, "blocks": out.Data.Items})
	return string(buf), nil
}

func updateBlockText(ctx context.Context, c Cred, docID, blockID, text string) error {
	if blockID == "" {
		return fmt.Errorf("update 需要 block_id")
	}
	body := mustJSON(map[string]any{
		"requests": []any{map[string]any{
			"block_id": blockID,
			"update_text_elements": map[string]any{
				"elements": []any{map[string]any{"text_run": map[string]any{"content": text}}},
			},
		}},
	})
	return docWrite(ctx, c, http.MethodPatch, "/open-apis/docx/v1/documents/"+url.PathEscape(docID)+"/blocks/batch_update", body)
}

func createChild(ctx context.Context, c Cred, docID, parent string, index int, text string) error {
	if parent == "" {
		parent = docID
	}
	payload := map[string]any{
		"children": []any{map[string]any{
			"block_type": 2,
			"text":       map[string]any{"elements": []any{map[string]any{"text_run": map[string]any{"content": text}}}},
		}},
	}
	if index >= 0 {
		payload["index"] = index
	}
	return docWrite(ctx, c, http.MethodPost, "/open-apis/docx/v1/documents/"+url.PathEscape(docID)+"/blocks/"+url.PathEscape(parent)+"/children", mustJSON(payload))
}

func deleteBlock(ctx context.Context, c Cred, docID, parent string, index int) error {
	if parent == "" {
		return fmt.Errorf("delete 需要 parent_id 和 index")
	}
	body := mustJSON(map[string]any{"start_index": index, "end_index": index + 1})
	return docWrite(ctx, c, http.MethodDelete, "/open-apis/docx/v1/documents/"+url.PathEscape(docID)+"/blocks/"+url.PathEscape(parent)+"/children/batch_delete", body)
}

func docWrite(ctx context.Context, c Cred, method, path string, body []byte) error {
	tok, err := c.token(ctx)
	if err != nil {
		return err
	}
	var out struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	}
	if err := apiJSON(ctx, tok, method, feishuHost+path, body, &out); err != nil {
		return err
	}
	if out.Code != 0 {
		return fmt.Errorf("feishu doc: %s (code %d)", out.Msg, out.Code)
	}
	return nil
}

func apiJSON(ctx context.Context, token, method, u string, body []byte, dest any) error {
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rdr)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err := json.Unmarshal(raw, dest); err != nil {
		return fmt.Errorf("feishu: %s", strings.TrimSpace(string(raw)))
	}
	return nil
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}
