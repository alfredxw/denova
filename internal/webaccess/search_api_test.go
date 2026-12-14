package webaccess

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"denova/config"
)

type searchTestTransport func(*http.Request) (*http.Response, error)

func (fn searchTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

// Preserve the production endpoint selection while sending real HTTP to a
// local server. No service credentials or external network are needed.
func searchTestHTTPClient(server *httptest.Server) *http.Client {
	target, _ := url.Parse(server.URL)
	return &http.Client{Transport: searchTestTransport(func(r *http.Request) (*http.Response, error) {
		cp := r.Clone(r.Context())
		cp.URL.Scheme, cp.URL.Host = target.Scheme, target.Host
		return http.DefaultTransport.RoundTrip(cp)
	})}
}

func searchTestConfig(provider string) Config {
	cfg := ConfigFromSettings(config.DefaultWebAccessConfig())
	cfg.SearchProvider = provider
	cfg.DeepSeek = &config.SearchServiceSettings{APIKey: "test-secret"}
	cfg.Perplexity = &config.SearchServiceSettings{APIKey: "test-secret", Mode: "fast"}
	cfg.Tavily = &config.SearchServiceSettings{APIKey: "test-secret", Mode: "advanced"}
	return cfg
}

func countingFallback(calls *atomic.Int32) searchProvider {
	return searchProvider{name: providerDuckDuckGo, search: func(context.Context, SearchRequest) ([]SearchResult, error) {
		calls.Add(1)
		return []SearchResult{{Title: "Free result", URL: "https://example.org"}}, nil
	}}
}

func mustClient(t *testing.T, cfg Config, httpClient *http.Client, fallbacks []searchProvider) *Client {
	t.Helper()
	c, err := newClient(cfg, httpClient, fallbacks)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestHostedSearchHTTPContracts(t *testing.T) {
	hosts := map[string]string{providerDeepSeek: "api.deepseek.com", providerPerplexity: "api.perplexity.ai", providerTavily: "api.tavily.com"}
	for _, provider := range []string{providerDeepSeek, providerPerplexity, providerTavily} {
		t.Run(provider, func(t *testing.T) {
			requests := make(chan map[string]any, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				path := "/search"
				if provider == providerDeepSeek {
					path = "/v1/tools/search"
				}
				if r.Host != hosts[provider] || r.Method != "POST" || r.URL.Path != path || r.Header.Get("Authorization") != "Bearer test-secret" || r.Header.Get("Content-Type") != "application/json" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
				var payload map[string]any
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Error(err)
				}
				requests <- payload
				io.WriteString(w, `{"results":[{"title":" Source ","url":"https://example.com/source","summary":"Deep summary","snippet":"Short snippet","content":"Tavily passage","date":"2026-10-18","published_date":"2026-10-17"},{"title":"Duplicate","url":"https://example.com/source#section"},{"title":"Invalid link","url":"javascript:alert(1)"},{"title":"Other","url":"https://example.com/other","snippet":"Fallback snippet","date":null}]}`)
			}))
			defer server.Close()
			client := mustClient(t, searchTestConfig(provider), searchTestHTTPClient(server), nil)
			resp, err := client.Search(context.Background(), SearchRequest{Query: "创作工具", TimeRange: "week", MaxResults: 2})
			if err != nil {
				t.Fatal(err)
			}
			payload := <-requests
			expected := map[string]any{"query": "创作工具"}
			summary, date := "Short snippet", "2026-10-18"
			switch provider {
			case providerDeepSeek:
				expected["query"] = "创作工具 after:" + time.Now().UTC().AddDate(0, 0, -7).Format("2006-01-02")
				expected["count"], expected["need_content"] = float64(2), false
				summary = "Deep summary"
			case providerPerplexity:
				expected["max_results"], expected["search_type"], expected["search_recency_filter"] = float64(2), "fast", "week"
				expected["max_tokens"], expected["max_tokens_per_page"] = float64(2048), float64(1024)
			case providerTavily:
				expected["max_results"], expected["search_depth"], expected["time_range"] = float64(2), "advanced", "week"
				expected["auto_parameters"], expected["include_answer"], expected["include_raw_content"], expected["include_images"], expected["include_published_date"] = false, false, false, false, true
				summary, date = "Tavily passage", "2026-10-17"
			}
			if !reflect.DeepEqual(payload, expected) {
				t.Fatalf("payload = %#v, want %#v", payload, expected)
			}
			if resp.Provider != provider || resp.Status != searchStatusSuccess || len(resp.Results) != 2 || resp.Results[0] != (SearchResult{Title: "Source", URL: "https://example.com/source", Summary: summary, Provider: provider, PublishedAt: date}) {
				t.Fatalf("unexpected normalized response: %+v", resp)
			}
			if provider == providerDeepSeek && resp.Results[1].Summary != "Fallback snippet" {
				t.Fatal("missing snippet fallback")
			}
		})
	}
}

func TestHostedSearchFailuresAndOptInFallback(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		status               int
		body, fallback, code string
		useFallback          bool
	}{
		{"empty", 200, `{"results":[]}`, "builtin", "", false},
		{"malformed", 200, `{"error":"private test-secret"}`, "builtin", "invalid_response", false},
		{"invalid", 400, "private test-secret", "builtin", "invalid_request", false},
		{"key", 401, "private test-secret", "builtin", "authentication", false},
		{"balance", 402, "private test-secret", "builtin", "quota", false},
		{"quota", 432, "private test-secret", "builtin", "quota", false},
		{"rate default", 429, "private test-secret", "", "rate_limit", false},
		{"rate opt-in", 429, "private test-secret", "builtin", "", true},
		{"outage default", 503, "private test-secret", "", "unavailable", false},
		{"outage opt-in", 503, "private test-secret", "builtin", "", true},
		{"redirect", 302, "private test-secret", "builtin", "invalid_response", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls, fbCalls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Location", "/credential-leak")
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			}))
			defer server.Close()
			cfg := searchTestConfig(providerDeepSeek)
			cfg.SearchFallback = tc.fallback
			client := mustClient(t, cfg, searchTestHTTPClient(server), []searchProvider{countingFallback(&fbCalls)})
			resp, err := client.Search(context.Background(), SearchRequest{Query: "query"})
			if tc.code != "" {
				if err == nil || SearchErrorCode(err) != tc.code || strings.Contains(err.Error(), "test-secret") {
					t.Fatalf("unexpected error: %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if calls.Load() != 1 || (fbCalls.Load() > 0) != tc.useFallback {
				t.Fatalf("calls=%d fallback=%d wantFallback=%v", calls.Load(), fbCalls.Load(), tc.useFallback)
			}
			if tc.useFallback && (resp.Provider != providerDuckDuckGo || len(resp.Warnings) == 0) {
				t.Fatalf("fallback source/diagnostic lost: %+v", resp)
			}
			if tc.name == "empty" && (resp.Status != searchStatusNoResults || resp.Provider != providerDeepSeek) {
				t.Fatalf("empty response lost: %+v", resp)
			}
		})
	}
}

func TestSearchBoundsCancellationAndIncompleteSetup(t *testing.T) {
	var calls, fbCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		io.Copy(io.Discard, r.Body)
		if r.URL.Query().Get("format") != "" {
			io.WriteString(w, `{"results":[]}`)
			return
		}
		<-r.Context().Done()
	}))
	defer server.Close()
	cfg := searchTestConfig(providerDeepSeek)
	cfg.SearchFallback, cfg.SearchProviderTimeout = "builtin", 20*time.Millisecond
	client := mustClient(t, cfg, searchTestHTTPClient(server), []searchProvider{countingFallback(&fbCalls)})
	for _, req := range []SearchRequest{{Query: strings.Repeat("界", 129)}, {Query: strings.Repeat("界", 112), TimeRange: "month"}} {
		if _, err := client.Search(context.Background(), req); SearchErrorCode(err) != "query_too_long" {
			t.Fatalf("query was truncated or submitted: %v", err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := client.Search(ctx, SearchRequest{Query: "cancelled"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation lost: %v", err)
	}
	if calls.Load() != 0 || fbCalls.Load() != 0 {
		t.Fatal("validation/cancellation triggered requests")
	}
	if resp, err := client.Search(context.Background(), SearchRequest{Query: strings.Repeat("界", 128)}); err != nil || resp.Provider != providerDuckDuckGo {
		t.Fatalf("timeout did not fall back: %+v %v", resp, err)
	}
	parent, stop := context.WithTimeout(context.Background(), 5*time.Millisecond)
	defer stop()
	if _, err := client.Search(parent, SearchRequest{Query: "cancel in flight"}); !errors.Is(err, context.DeadlineExceeded) || fbCalls.Load() != 1 {
		t.Fatalf("parent cancellation triggered fallback: %v", err)
	}

	cfg.DeepSeek = nil
	client = mustClient(t, cfg, nil, nil)
	if client.fetchHTTPClient == nil || client.browserHost == nil {
		t.Fatal("incomplete search setup blocked Fetch construction")
	}
	if _, err := client.Search(context.Background(), SearchRequest{Query: "query"}); SearchErrorCode(err) != "configuration" {
		t.Fatalf("missing key: %v", err)
	}

	legacy := ConfigFromSettings(config.DefaultWebAccessConfig())
	legacy.SearXNGBaseURL = server.URL
	fbCalls.Store(0)
	client = mustClient(t, legacy, nil, []searchProvider{countingFallback(&fbCalls)})
	if resp, err := client.Search(context.Background(), SearchRequest{Query: "query"}); err != nil || resp.Provider != providerDuckDuckGo {
		t.Fatalf("legacy empty fallback changed: %+v %v", resp, err)
	}
	legacy.SearXNGBaseURL = ":invalid:"
	client = mustClient(t, legacy, nil, []searchProvider{countingFallback(&fbCalls)})
	if resp, err := client.Search(context.Background(), SearchRequest{Query: "query"}); err != nil || resp.Provider != providerDuckDuckGo || len(resp.Warnings) == 0 {
		t.Fatalf("legacy invalid endpoint fallback changed: %+v %v", resp, err)
	}
}
