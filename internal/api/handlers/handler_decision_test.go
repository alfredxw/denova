package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cloudwego/hertz/pkg/app"
)

func decisionPingRequest(t *testing.T, body map[string]any) *app.RequestContext {
	t.Helper()
	request := app.NewContext(0)
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	request.Request.SetBody(encoded)
	return request
}

func TestDecisionPingReturnsSafeResult(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/compatible-mode/v1/systemone" {
			t.Errorf("path = %q", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"model":"decision-model","answers":{"connection":{"type":"choice","choice":"ready","confidence":0.9,"probabilities":{"ready":0.9,"not_ready":0.1}}}}`))
	}))
	defer server.Close()

	request := decisionPingRequest(t, map[string]any{
		"endpoint": map[string]any{"id": "bailian", "endpoint": server.URL + "/compatible-mode/v1/systemone", "api_key": "sk-sp-test"},
		"profile":  map[string]any{"id": "profile", "endpoint_id": "bailian", "model": "decision-model"},
	})
	(&Handlers{}).HandleDecisionPing(context.Background(), request)
	if request.Response.StatusCode() != http.StatusOK {
		t.Fatalf("status = %d body = %s", request.Response.StatusCode(), request.Response.Body())
	}
	var result struct {
		OK        bool   `json:"ok"`
		LatencyMS *int64 `json:"latency_ms"`
		Model     string `json:"model"`
	}
	if err := json.Unmarshal(request.Response.Body(), &result); err != nil {
		t.Fatal(err)
	}
	if !result.OK || result.LatencyMS == nil || result.Model != "decision-model" {
		t.Fatalf("result = %#v", result)
	}
}

func TestDecisionPingRejectsInvalidConfiguration(t *testing.T) {
	for _, body := range []map[string]any{
		{
			"endpoint": map[string]any{"endpoint": "https://token-plan.cn-beijing.maas.aliyuncs.com/compatible-mode/v1/systemone"},
			"profile":  map[string]any{"model": " "},
		},
		{
			"endpoint": map[string]any{"endpoint": "not a url"},
			"profile":  map[string]any{"model": "decision-model"},
		},
	} {
		request := decisionPingRequest(t, body)
		(&Handlers{}).HandleDecisionPing(context.Background(), request)
		if request.Response.StatusCode() != http.StatusBadRequest {
			t.Fatalf("status = %d body = %s", request.Response.StatusCode(), request.Response.Body())
		}
	}
}

func TestDecisionPingProviderFailureHidesCredentialsAndBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`raw provider body sk-sp-user-secret sk-sp-provider`))
	}))
	defer server.Close()

	request := decisionPingRequest(t, map[string]any{
		"endpoint": map[string]any{"endpoint": server.URL + "/compatible-mode/v1/systemone", "api_key": "sk-sp-user-secret"},
		"profile":  map[string]any{"model": "decision-model"},
	})
	(&Handlers{}).HandleDecisionPing(context.Background(), request)
	if request.Response.StatusCode() != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d body = %s", request.Response.StatusCode(), request.Response.Body())
	}
	body := string(request.Response.Body())
	if !strings.Contains(body, "decision HTTP status 401") {
		t.Fatalf("missing diagnostic: %s", body)
	}
	for _, secret := range []string{"sk-sp-user-secret", "sk-sp-provider", "raw provider body"} {
		if strings.Contains(body, secret) {
			t.Fatalf("response leaked %q: %s", secret, body)
		}
	}
}
