package models

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"denova/config"
)

type staticModelHost struct {
	snapshot config.Config
}

func (host staticModelHost) ModelConfigSnapshot() config.Config {
	return host.snapshot
}

func TestCatalogProjectsOfficialModelLimits(t *testing.T) {
	service := NewService(staticModelHost{})
	catalog, err := service.Catalog()
	if err != nil {
		t.Fatalf("catalog error = %v", err)
	}
	if len(catalog.Providers) == 0 || len(catalog.Protocols) == 0 {
		t.Fatalf("catalog omitted providers or protocols: %+v", catalog)
	}
	if len(catalog.Models) == 0 {
		t.Fatal("catalog omitted official model limits")
	}
	byID := make(map[string]int, len(catalog.Models))
	for index, model := range catalog.Models {
		if model.ID == "" || model.DisplayName == "" || model.ContextWindowTokens <= 0 || model.MaxOutputTokens <= 0 {
			t.Fatalf("catalog model entry %d is incomplete: %+v", index, model)
		}
		byID[model.ID] = index
	}
	for _, id := range []string{"deepseek-v4", "gpt-5.4-mini", "gemini-4", "claude-opus-5", "kimi-k3.1", "minimax-m4"} {
		if _, ok := byID[id]; !ok {
			t.Fatalf("catalog missing model prefix %q", id)
		}
	}
	if byID["gpt-5.4-mini"] > byID["gpt-5.4"] {
		t.Fatal("catalog must order gpt-5.4-mini before gpt-5.4")
	}
}

func TestListEnrichesDiscoveredModelsWithoutRejectingUnknown(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/models" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"object": "list",
			"data": []map[string]any{
				{"id": "gpt-5", "object": "model", "owned_by": "openai"},
				{"id": "deepseek-v4-pro", "object": "model", "owned_by": "deepseek"},
				{"id": "custom-future-model", "object": "model", "owned_by": "private"},
			},
		})
	}))
	defer server.Close()

	service := NewService(staticModelHost{})
	endpoint := config.ModelEndpointSettings{
		ID:       "discovery-endpoint",
		Provider: "openai",
		Protocol: "openai-chat-completions",
		BaseURL:  server.URL,
		APIKey:   "test-key",
	}
	profile := config.ModelProfileSettings{ID: "discovery-profile", EndpointID: endpoint.ID}
	result, err := service.List(t.Context(), endpoint, profile)
	if err != nil {
		t.Fatalf("list error = %v", err)
	}
	if len(result.Models) != 3 {
		t.Fatalf("listed %d models, want 3: %+v", len(result.Models), result.Models)
	}
	byID := make(map[string]ModelInfo, len(result.Models))
	for _, model := range result.Models {
		byID[model.ID] = model
	}
	if got := byID["gpt-5"]; got.ContextWindowTokens != 400_000 || got.MaxOutputTokens != 128_000 {
		t.Fatalf("gpt-5 limits = %+v, want 400000/128000", got)
	}
	if got := byID["deepseek-v4-pro"]; got.ContextWindowTokens != 1_048_576 || got.MaxOutputTokens != 393_216 {
		t.Fatalf("deepseek-v4-pro limits = %+v, want 1048576/393216", got)
	}
	if got, ok := byID["custom-future-model"]; !ok || got.ContextWindowTokens != 0 || got.MaxOutputTokens != 0 {
		t.Fatalf("custom model = %+v, %t; want unconfigured entry", got, ok)
	}
}
