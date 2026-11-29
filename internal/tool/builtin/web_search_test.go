package builtin

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"multi-agent-desktop/internal/tool"
)

func TestWebSearchBrave(t *testing.T) {
	var seenToken string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenToken = r.Header.Get("X-Subscription-Token")
		if r.URL.Query().Get("q") != "golang worktree" {
			t.Errorf("query = %q", r.URL.Query().Get("q"))
		}
		io.WriteString(w, `{"web":{"results":[
			{"title":"Git worktree","url":"https://git-scm.com/docs/git-worktree","description":"Manage multiple working trees"},
			{"title":"Second","url":"https://example.com/two","description":"Two"}
		]}}`)
	}))
	t.Cleanup(srv.Close)

	ws := &WebSearch{Settings: SearchSettings{Provider: "brave", APIKey: "secret-token", Endpoint: srv.URL}}
	res := ws.Execute(context.Background(), json.RawMessage(`{"query":"golang worktree","count":2}`))
	if res.Status != tool.StatusOK {
		t.Fatalf("search failed: %s", res.Content)
	}
	if seenToken != "secret-token" {
		t.Fatalf("token = %q", seenToken)
	}
	if !strings.Contains(res.Content, "brave") || !strings.Contains(res.Content, "https://git-scm.com/docs/git-worktree") {
		t.Fatalf("content = %s", res.Content)
	}
}

func TestWebSearchTavily(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), `"query":"tavily q"`) || !strings.Contains(string(body), "tvly-key") {
			t.Errorf("body = %s", body)
		}
		io.WriteString(w, `{"results":[{"title":"One","url":"https://example.com/one","content":"Alpha"}]}`)
	}))
	t.Cleanup(srv.Close)
	ws := &WebSearch{Settings: SearchSettings{Provider: "tavily", APIKey: "tvly-key", Endpoint: srv.URL}}
	res := ws.Execute(context.Background(), json.RawMessage(`{"query":"tavily q"}`))
	if res.Status != tool.StatusOK || !strings.Contains(res.Content, "tavily") || !strings.Contains(res.Content, "https://example.com/one") {
		t.Fatalf("content=%s status=%q", res.Content, res.Status)
	}
}

func TestWebSearchDuckDuckGoHTML(t *testing.T) {
	html := `<html><body>
	<a class="result__a" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fexample.com%2Fdocs">Example Docs</a>
	<a class="result__snippet">A short snippet about docs.</a>
	<a class="result__a" href="https://example.org/two">Second Result</a>
	</body></html>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s", r.Method)
		}
		io.WriteString(w, html)
	}))
	t.Cleanup(srv.Close)
	ws := &WebSearch{Settings: SearchSettings{Provider: "duckduckgo", Endpoint: srv.URL}}
	res := ws.Execute(context.Background(), json.RawMessage(`{"query":"example docs"}`))
	if res.Status != tool.StatusOK {
		t.Fatalf("search failed: %s", res.Content)
	}
	if !strings.Contains(res.Content, "https://example.com/docs") || !strings.Contains(res.Content, "Example Docs") {
		t.Fatalf("should unwrap ddg redirect: %s", res.Content)
	}
	if !strings.Contains(res.Content, "A short snippet") || !strings.Contains(res.Content, "https://example.org/two") {
		t.Fatalf("content = %s", res.Content)
	}
}

func TestWebSearchMissingBraveKey(t *testing.T) {
	t.Setenv("MAD_SEARCH_API_KEY", "")
	t.Setenv("BRAVE_SEARCH_API_KEY", "")
	t.Setenv("BRAVE_API_KEY", "")
	t.Setenv("TAVILY_API_KEY", "")
	SetSearch(SearchSettings{})
	ws := &WebSearch{Settings: SearchSettings{Provider: "brave"}}
	res := ws.Execute(context.Background(), json.RawMessage(`{"query":"x"}`))
	if res.Status != tool.StatusError || !strings.Contains(res.Content, "BRAVE_SEARCH_API_KEY") || !strings.Contains(res.Content, "duckduckgo") {
		t.Fatalf("should explain missing key honestly: %s", res.Content)
	}
}

func TestWebSearchRejectsEmptyQuery(t *testing.T) {
	res := (&WebSearch{Settings: SearchSettings{Provider: "duckduckgo"}}).Execute(context.Background(), json.RawMessage(`{"query":"  "}`))
	if res.Status != tool.StatusError {
		t.Fatal("empty query should fail")
	}
}

func TestWebSearchHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(w, "quota exceeded")
	}))
	t.Cleanup(srv.Close)
	ws := &WebSearch{Settings: SearchSettings{Provider: "brave", APIKey: "k", Endpoint: srv.URL}}
	res := ws.Execute(context.Background(), json.RawMessage(`{"query":"x"}`))
	if res.Status != tool.StatusError || !strings.Contains(res.Content, "403") {
		t.Fatalf("should surface HTTP error: %s", res.Content)
	}
}

func TestParseDuckDuckGoHTMLSkipsJunk(t *testing.T) {
	hits := parseDuckDuckGoHTML(`<a class="result__a" href="javascript:void(0)">nope</a><a class="result__a" href="https://ok.example/a">OK</a>`, 5)
	if len(hits) != 1 || hits[0].URL != "https://ok.example/a" {
		t.Fatalf("hits = %+v", hits)
	}
}
