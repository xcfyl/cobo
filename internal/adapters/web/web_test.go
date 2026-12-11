package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/config"
)

func TestValidatePublicURLBlocksPrivateAndLoopback(t *testing.T) {
	ctx := context.Background()
	blocked := []string{
		"http://127.0.0.1:8080/secret",
		"http://localhost/admin",
		"http://foo.localhost/x",
		"http://10.0.0.1/",
		"http://172.16.0.5/",
		"http://192.168.1.1/",
		"http://169.254.169.254/latest/meta-data/",
		"http://100.64.0.1/",
		"http://[::1]/",
		"file:///etc/passwd",
		"ftp://example.com/a",
	}
	for _, u := range blocked {
		if _, err := ValidatePublicURL(ctx, u); err == nil {
			t.Errorf("expected SSRF block for %s", u)
		}
	}
}

func TestFetchToolHTMLStrippingAndSSRF(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<html><head><style>body{color:red}</style><script>alert(1)</script></head><body><h1>Hello</h1><p>World &amp; Cobo</p></body></html>`))
	}))
	defer srv.Close()

	// Default fetch tool MUST reject loopback server.
	strict := NewFetchTool(nil)
	res, err := strict.Run(context.Background(), agent.Invocation{Args: json.RawMessage(`{"url":"` + srv.URL + `"}`)})
	if err == nil || res.Status != agent.Denied {
		t.Fatalf("expected SSRF denial, got status=%s err=%v", res.Status, err)
	}

	// Test hook allows hitting httptest server to verify HTML stripping.
	ft := fetchTool{timeout: defaultFetchTimeout, maxBytes: defaultFetchMaxByte, allowPrivate: true}
	res, err = ft.Run(context.Background(), agent.Invocation{Args: json.RawMessage(`{"url":"` + srv.URL + `"}`)})
	if err != nil || res.Status != agent.Completed {
		t.Fatalf("fetch failed: %s %v", res.Status, err)
	}
	if strings.Contains(res.Text, "alert(1)") || strings.Contains(res.Text, "color:red") {
		t.Fatalf("script/style leaked: %s", res.Text)
	}
	if !strings.Contains(res.Text, "Hello") || !strings.Contains(res.Text, "World & Cobo") {
		t.Fatalf("missing converted text: %s", res.Text)
	}
}

func TestSearchToolHiddenWhenUnconfiguredAndTavilyWorks(t *testing.T) {
	if NewSearchTool(nil) != nil {
		t.Fatal("expected nil search tool when unconfigured")
	}
	if NewSearchTool(&config.WebSearchConfig{Provider: "tavily"}) != nil {
		t.Fatal("expected nil tavily tool without apiKey")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[{"title":"Go Docs","url":"https://go.dev/doc","content":"Official Go documentation"}]}`))
	}))
	defer srv.Close()

	t.Setenv("TEST_TAVILY_KEY", "tvly-secret")
	tool := NewSearchTool(&config.WebSearchConfig{
		Provider: "tavily",
		Endpoint: srv.URL,
		APIKey:   "${TEST_TAVILY_KEY}",
	})
	if tool == nil {
		t.Fatal("expected configured search tool")
	}
	res, err := tool.Run(context.Background(), agent.Invocation{Args: json.RawMessage(`{"query":"golang fts5","maxResults":3}`)})
	if err != nil || res.Status != agent.Completed {
		t.Fatalf("search failed: %s %v", res.Status, err)
	}
	if !strings.Contains(res.Text, "Go Docs") || !strings.Contains(res.Text, "https://go.dev/doc") {
		t.Fatalf("unexpected search output: %s", res.Text)
	}
}
