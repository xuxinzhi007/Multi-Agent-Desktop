package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"multi-agent-desktop/internal/tool"
)

const (
	defaultWebSearchCount   = 5
	maxWebSearchCount       = 10
	defaultWebSearchTimeout = 15 * time.Second
	maxWebSearchBodyBytes   = 1 << 20
)

// SearchSettings 是 web_search 使用的服务配置。
type SearchSettings struct {
	Provider string
	APIKey   string
	// Endpoint 仅测试用：覆盖默认 API 地址。
	Endpoint string
}

var (
	searchMu       sync.RWMutex
	searchSettings SearchSettings
)

// SetSearch 安装进程级搜索配置（通常来自 config.json + 环境变量）。
func SetSearch(s SearchSettings) {
	searchMu.Lock()
	searchSettings = s
	searchMu.Unlock()
}

func configuredSearch() SearchSettings {
	searchMu.RLock()
	s := searchSettings
	searchMu.RUnlock()
	return s
}

// WebSearch 在公开网页里查资料，返回标题、链接和摘要。
// CLI 和桌面共用同一个工具。
type WebSearch struct {
	Client   *http.Client
	Settings SearchSettings
}

func (*WebSearch) Name() string { return "web_search" }

func (*WebSearch) Writes() bool { return false }

func (*WebSearch) ConcurrencySafe() bool { return true }

func (*WebSearch) Description() string {
	return "Search the public web and return titles, URLs and snippets. " +
		"Use this when you need current public information and do not already have a URL; " +
		"then use web_fetch on a specific result if you need the page body. " +
		"Works in CLI and desktop. Requires no approval. " +
		"If a Brave or Tavily key is configured it is used; otherwise DuckDuckGo is tried (no key, results may be limited)."
}

func (*WebSearch) Schema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"query": {"type": "string", "description": "Search query"},
			"count": {"type": "integer", "minimum": 1, "maximum": 10, "description": "Maximum number of results (default 5)"}
		},
		"required": ["query"],
		"additionalProperties": false
	}`)
}

func (w *WebSearch) Execute(ctx context.Context, raw json.RawMessage) tool.Result {
	var in struct {
		Query string `json:"query"`
		Count int    `json:"count"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return tool.Fail("cannot parse arguments: %v", err)
	}
	query := strings.TrimSpace(in.Query)
	if query == "" {
		return tool.Fail("query 不能为空")
	}
	count := in.Count
	if count <= 0 {
		count = defaultWebSearchCount
	}
	if count > maxWebSearchCount {
		count = maxWebSearchCount
	}

	cfg := resolveSearchSettings(w.Settings)
	if (cfg.Provider == "brave" || cfg.Provider == "tavily") && strings.TrimSpace(cfg.APIKey) == "" {
		return tool.Fail("%s", missingSearchKeyMessage(cfg.Provider))
	}

	reqCtx, cancel := context.WithTimeout(ctx, defaultWebSearchTimeout)
	defer cancel()
	client := w.Client
	if client == nil {
		client = &http.Client{Timeout: defaultWebSearchTimeout}
	}

	hits, provider, err := runWebSearch(reqCtx, client, cfg, query, count)
	if err != nil {
		return tool.Fail("%v", err)
	}
	if len(hits) == 0 {
		return tool.OK(fmt.Sprintf("网上搜索「%s」（%s）没有找到结果。", query, provider))
	}
	var b strings.Builder
	fmt.Fprintf(&b, "网上搜索「%s」（%s，%d 条）：\n", query, provider, len(hits))
	for i, h := range hits {
		fmt.Fprintf(&b, "\n%d. %s\n   %s\n", i+1, h.Title, h.URL)
		if s := strings.TrimSpace(h.Snippet); s != "" {
			fmt.Fprintf(&b, "   %s\n", clipSearchSnippet(s, 280))
		}
	}
	return tool.OK(strings.TrimRight(b.String(), "\n"))
}

func missingSearchKeyMessage(provider string) string {
	switch provider {
	case "brave":
		return "网上搜索已指定使用 Brave，但没有 API Key。请在 config.json 的 search.apiKey 填写，或设置环境变量 BRAVE_SEARCH_API_KEY / MAD_SEARCH_API_KEY。也可以把 search.provider 设为 duckduckgo（无需 Key，结果可能较简）。"
	case "tavily":
		return "网上搜索已指定使用 Tavily，但没有 API Key。请在 config.json 的 search.apiKey 填写，或设置环境变量 TAVILY_API_KEY / MAD_SEARCH_API_KEY。也可以把 search.provider 设为 duckduckgo（无需 Key，结果可能较简）。"
	default:
		return "网上搜索未配置 API Key。"
	}
}

func resolveSearchSettings(override SearchSettings) SearchSettings {
	s := configuredSearch()
	if override.Provider != "" {
		s.Provider = override.Provider
	}
	if override.APIKey != "" {
		s.APIKey = override.APIKey
	}
	if override.Endpoint != "" {
		s.Endpoint = override.Endpoint
	}
	s.Provider = strings.ToLower(strings.TrimSpace(s.Provider))
	s.APIKey = strings.TrimSpace(s.APIKey)
	if s.APIKey == "" {
		s.APIKey = firstEnv("MAD_SEARCH_API_KEY", "BRAVE_SEARCH_API_KEY", "BRAVE_API_KEY", "TAVILY_API_KEY")
	}
	if s.Provider == "" {
		switch {
		case os.Getenv("TAVILY_API_KEY") != "" && s.APIKey == os.Getenv("TAVILY_API_KEY"):
			s.Provider = "tavily"
		case os.Getenv("BRAVE_SEARCH_API_KEY") != "" || os.Getenv("BRAVE_API_KEY") != "":
			s.Provider = "brave"
		default:
			s.Provider = "duckduckgo"
		}
	}
	return s
}

func firstEnv(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

type searchHit struct {
	Title   string
	URL     string
	Snippet string
}

func runWebSearch(ctx context.Context, client *http.Client, cfg SearchSettings, query string, count int) ([]searchHit, string, error) {
	switch cfg.Provider {
	case "brave":
		hits, err := searchBrave(ctx, client, cfg, query, count)
		return hits, "brave", err
	case "tavily":
		hits, err := searchTavily(ctx, client, cfg, query, count)
		return hits, "tavily", err
	case "duckduckgo", "":
		hits, err := searchDuckDuckGo(ctx, client, cfg, query, count)
		return hits, "duckduckgo", err
	default:
		return nil, cfg.Provider, fmt.Errorf("不支持的搜索服务 %q（可用 brave、tavily、duckduckgo）", cfg.Provider)
	}
}

func searchBrave(ctx context.Context, client *http.Client, cfg SearchSettings, query string, count int) ([]searchHit, error) {
	endpoint := cfg.Endpoint
	if endpoint == "" {
		endpoint = "https://api.search.brave.com/res/v1/web/search"
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, fmt.Errorf("brave 地址无效：%w", err)
	}
	q := u.Query()
	q.Set("q", query)
	q.Set("count", fmt.Sprintf("%d", count))
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Subscription-Token", cfg.APIKey)
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; MAD-WebSearch/1.0)")
	body, err := doSearchRequest(client, req)
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Web struct {
			Results []struct {
				Title       string `json:"title"`
				URL         string `json:"url"`
				Description string `json:"description"`
			} `json:"results"`
		} `json:"web"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("brave 返回无法解析：%w", err)
	}
	var hits []searchHit
	for _, r := range parsed.Web.Results {
		if strings.TrimSpace(r.URL) == "" {
			continue
		}
		hits = append(hits, searchHit{Title: nonEmpty(r.Title, r.URL), URL: r.URL, Snippet: r.Description})
		if len(hits) >= count {
			break
		}
	}
	return hits, nil
}

func searchTavily(ctx context.Context, client *http.Client, cfg SearchSettings, query string, count int) ([]searchHit, error) {
	endpoint := cfg.Endpoint
	if endpoint == "" {
		endpoint = "https://api.tavily.com/search"
	}
	payload, _ := json.Marshal(map[string]any{
		"api_key":             cfg.APIKey,
		"query":               query,
		"max_results":         count,
		"include_answer":      false,
		"include_raw_content": false,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(string(payload)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; MAD-WebSearch/1.0)")
	body, err := doSearchRequest(client, req)
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Results []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Content string `json:"content"`
		} `json:"results"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("tavily 返回无法解析：%w", err)
	}
	var hits []searchHit
	for _, r := range parsed.Results {
		if strings.TrimSpace(r.URL) == "" {
			continue
		}
		hits = append(hits, searchHit{Title: nonEmpty(r.Title, r.URL), URL: r.URL, Snippet: r.Content})
		if len(hits) >= count {
			break
		}
	}
	return hits, nil
}

func searchDuckDuckGo(ctx context.Context, client *http.Client, cfg SearchSettings, query string, count int) ([]searchHit, error) {
	endpoint := cfg.Endpoint
	if endpoint == "" {
		endpoint = "https://html.duckduckgo.com/html/"
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, fmt.Errorf("duckduckgo 地址无效：%w", err)
	}
	form := url.Values{"q": {query}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "text/html")
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; MAD-WebSearch/1.0)")
	body, err := doSearchRequest(client, req)
	if err != nil {
		return nil, fmt.Errorf("DuckDuckGo 搜索失败：%w。若持续失败，可在 config.json 配置 search.provider=brave 或 tavily 并填写 apiKey（或设置 BRAVE_SEARCH_API_KEY / TAVILY_API_KEY）", err)
	}
	return parseDuckDuckGoHTML(string(body), count), nil
}

func doSearchRequest(client *http.Client, req *http.Request) ([]byte, error) {
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxWebSearchBodyBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxWebSearchBodyBytes {
		data = data[:maxWebSearchBodyBytes]
	}
	if resp.StatusCode >= 400 {
		msg := strings.TrimSpace(string(data))
		if len(msg) > 240 {
			msg = msg[:240] + "…"
		}
		if msg == "" {
			msg = resp.Status
		}
		return nil, fmt.Errorf("搜索服务返回 HTTP %d：%s", resp.StatusCode, msg)
	}
	return data, nil
}

func parseDuckDuckGoHTML(src string, count int) []searchHit {
	var hits []searchHit
	seen := map[string]bool{}
	rest := src
	for len(hits) < count {
		start := strings.Index(rest, "result__a")
		if start < 0 {
			break
		}
		// 往前找这个 <a ...>
		open := strings.LastIndex(rest[:start], "<a")
		if open < 0 {
			rest = rest[start+1:]
			continue
		}
		gt := strings.Index(rest[open:], ">")
		if gt < 0 {
			break
		}
		tag := rest[open : open+gt]
		href := extractHTMLAttr(tag, "href")
		closeAt := strings.Index(rest[open+gt+1:], "</a>")
		if closeAt < 0 {
			break
		}
		title := collapseInlineSpaces(html.UnescapeString(stripTags(rest[open+gt+1 : open+gt+1+closeAt])))
		link := unwrapDuckDuckGoURL(href)
		next := open + gt + 1 + closeAt + 4
		snippet := ""
		snStart := strings.Index(rest[next:], "result__snippet")
		// 摘要通常紧跟在标题后面，不要跨到下一条结果。
		nextResult := strings.Index(rest[next:], "result__a")
		if snStart >= 0 && (nextResult < 0 || snStart < nextResult) {
			frag := rest[next+snStart:]
			if gt2 := strings.Index(frag, ">"); gt2 >= 0 {
				if end := strings.Index(frag[gt2+1:], "</"); end >= 0 {
					snippet = collapseInlineSpaces(html.UnescapeString(stripTags(frag[gt2+1 : gt2+1+end])))
				}
			}
		}
		rest = rest[next:]
		if link == "" || seen[link] {
			continue
		}
		seen[link] = true
		hits = append(hits, searchHit{Title: nonEmpty(title, link), URL: link, Snippet: snippet})
	}
	return hits
}

func extractHTMLAttr(tag, want string) string {
	low := strings.ToLower(tag)
	key := strings.ToLower(want) + "="
	pos := strings.Index(low, key)
	if pos < 0 {
		return ""
	}
	rest := strings.TrimSpace(tag[pos+len(key):])
	if rest == "" {
		return ""
	}
	q := rest[0]
	if q == '"' || q == '\'' {
		if end := strings.IndexByte(rest[1:], q); end >= 0 {
			return html.UnescapeString(strings.TrimSpace(rest[1 : 1+end]))
		}
		return ""
	}
	for i := 0; i < len(rest); i++ {
		if rest[i] == ' ' || rest[i] == '>' {
			return html.UnescapeString(rest[:i])
		}
	}
	return html.UnescapeString(rest)
}

func unwrapDuckDuckGoURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.HasPrefix(raw, "#") || strings.HasPrefix(raw, "javascript:") {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	if strings.Contains(strings.ToLower(u.Host), "duckduckgo.com") {
		if dest := u.Query().Get("uddg"); dest != "" {
			if decoded, err := url.QueryUnescape(dest); err == nil {
				return decoded
			}
			return dest
		}
	}
	if u.Scheme == "" && strings.HasPrefix(raw, "//") {
		return "https:" + raw
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return ""
	}
	return raw
}

func stripTags(s string) string {
	var b strings.Builder
	in := false
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '<':
			in = true
		case '>':
			in = false
		default:
			if !in {
				b.WriteByte(s[i])
			}
		}
	}
	return b.String()
}

func clipSearchSnippet(s string, max int) string {
	s = strings.TrimSpace(s)
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max]) + "…"
}

func nonEmpty(v, fallback string) string {
	if strings.TrimSpace(v) == "" {
		return fallback
	}
	return strings.TrimSpace(v)
}
