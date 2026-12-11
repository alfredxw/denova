package webaccess

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"denova/config"
)

func aimlapiSearchTestConfig() Config {
	value := ConfigFromSettings(config.DefaultWebAccessConfig())
	value.SearchProvider = ProviderAIMLAPI
	value.AIMLAPI = &config.SearchServiceSettings{APIKey: "test-secret"}
	return value
}

func TestAIMLAPISearchRunContract(t *testing.T) {
	requests := make(chan map[string]any, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "tools.aimlapi.com" || r.Method != "POST" || r.URL.Path != "/v1/tools/run" || r.Header.Get("Authorization") != "Bearer test-secret" || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("unexpected request: %s %s %s", r.Method, r.Host, r.URL.Path)
		}
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		requests <- payload
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, `{"tool":"web/search","status":"completed","is_error":false,"output":{"results":[{"title":" Source ","url":"https://example.com/source","snippet":"Short snippet","published_at":"2026-10-17T00:00:00.000Z"},{"title":"Other","url":"https://example.com/other","snippet":"Other snippet"}]},"cost":{"actual_usd":0.01}}`)
	}))
	defer server.Close()
	client, err := newClient(aimlapiSearchTestConfig(), dependencies{searchHTTPClient: searchTestHTTPClient(server)})
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Search(context.Background(), SearchRequest{Query: "创作工具", TimeRange: "week", MaxResults: 2})
	if err != nil {
		t.Fatal(err)
	}
	expected := map[string]any{"tool": "web/search", "input": map[string]any{"query": "创作工具", "max_results": float64(2)}}
	if payload := <-requests; !reflect.DeepEqual(payload, expected) {
		t.Fatalf("payload = %#v, want %#v", payload, expected)
	}
	want := SearchResult{Title: "Source", URL: "https://example.com/source", Summary: "Short snippet", PublishedAt: "2026-10-17T00:00:00.000Z", Provider: ProviderAIMLAPI}
	if response.Provider != ProviderAIMLAPI || response.Status != SearchStatusSuccess || len(response.Results) != 2 || response.Results[0] != want {
		t.Fatalf("unexpected normalized response: %+v", response)
	}
}

func TestAIMLAPISearchFailuresKeepCredentialOnHost(t *testing.T) {
	for _, test := range []struct {
		name   string
		status int
		body   string
		code   string
	}{
		{"tool error", http.StatusCreated, `{"is_error":true,"output":{"message":"private test-secret"}}`, "invalid_response"},
		{"key", http.StatusUnauthorized, `{"error":{"message":"private test-secret"}}`, "authentication"},
		{"balance", http.StatusPaymentRequired, `{"error":{"message":"private test-secret"}}`, "quota"},
		{"redirect", http.StatusTemporaryRedirect, "", "invalid_response"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var calls, leaked atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Host != "tools.aimlapi.com" && r.Header.Get("Authorization") != "" {
					leaked.Add(1)
				}
				w.Header().Set("Location", "https://other.example/v1/tools/run")
				w.WriteHeader(test.status)
				io.WriteString(w, test.body)
			}))
			defer server.Close()
			client, err := newClient(aimlapiSearchTestConfig(), dependencies{searchHTTPClient: searchTestHTTPClient(server)})
			if err != nil {
				t.Fatal(err)
			}
			_, err = client.Search(context.Background(), SearchRequest{Query: "query"})
			if err == nil || SearchErrorCode(err) != test.code || strings.Contains(err.Error(), "test-secret") {
				t.Fatalf("unexpected error: %v", err)
			}
			if calls.Load() != 1 || leaked.Load() != 0 {
				t.Fatalf("request was retried or followed a redirect: calls=%d leaked=%d", calls.Load(), leaked.Load())
			}
		})
	}
}
