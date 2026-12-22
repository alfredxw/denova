package decision

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"denova/config"
)

func TestPingSendsMinimalChoiceQuestionAndReturnsModel(t *testing.T) {
	var called bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		if r.Method != http.MethodPost {
			t.Errorf("method = %s", r.Method)
		}
		if r.URL.Path != "/compatible-mode/v1/systemone" {
			t.Errorf("path = %q", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("authorization = %q", r.Header.Get("Authorization"))
		}
		var request struct {
			Model     string                     `json:"model"`
			State     map[string]any             `json:"state"`
			Questions map[string]json.RawMessage `json:"questions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		if request.Model != config.DefaultDecisionModel {
			t.Errorf("model = %q", request.Model)
		}
		if len(request.Questions) != 1 {
			t.Fatalf("questions = %#v", request.Questions)
		}
		var question Question
		if err := json.Unmarshal(request.Questions["connection"], &question); err != nil {
			t.Fatal(err)
		}
		if question.Type != questionTypeChoice || len(question.Criteria) != 2 {
			t.Errorf("question = %#v", question)
		}
		_, _ = w.Write([]byte(`{"model":"decision-model","answers":{"connection":{"type":"choice","choice":"ready","confidence":0.9,"probabilities":{"ready":0.9,"not_ready":0.1}}}}`))
	}))
	defer server.Close()

	result, err := Ping(context.Background(), config.DecisionEndpointSettings{
		ID: "bailian", Endpoint: server.URL + "/compatible-mode/v1/systemone", APIKey: "test-key",
	}, config.DecisionProfileSettings{
		ID: "profile", EndpointID: "bailian", Model: config.DefaultDecisionModel,
	})
	if err != nil {
		t.Fatalf("Ping() error = %v", err)
	}
	if !called {
		t.Fatal("expected provider request")
	}
	if !result.OK || result.Model != config.DefaultDecisionModel || result.LatencyMS < 0 {
		t.Fatalf("result = %#v", result)
	}
}

func TestPingValidatesInlineConfiguration(t *testing.T) {
	cases := []struct {
		name     string
		endpoint config.DecisionEndpointSettings
		profile  config.DecisionProfileSettings
	}{
		{
			name:     "missing model",
			endpoint: config.DecisionEndpointSettings{Endpoint: "https://example.com/compatible-mode/v1/systemone"},
			profile:  config.DecisionProfileSettings{Model: "  "},
		},
		{
			name:     "invalid URL",
			endpoint: config.DecisionEndpointSettings{Endpoint: "not-a-url"},
			profile:  config.DecisionProfileSettings{Model: "decision-model"},
		},
		{
			name:     "non-HTTP URL",
			endpoint: config.DecisionEndpointSettings{Endpoint: "ftp://example.com/systemone"},
			profile:  config.DecisionProfileSettings{Model: "decision-model"},
		},
		{
			name:     "embedded credentials",
			endpoint: config.DecisionEndpointSettings{Endpoint: "https://user:secret@example.com/systemone"},
			profile:  config.DecisionProfileSettings{Model: "decision-model"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Ping(context.Background(), tc.endpoint, tc.profile)
			if !errors.Is(err, ErrPingConfiguration) {
				t.Fatalf("error = %v, want ErrPingConfiguration", err)
			}
			if strings.Contains(err.Error(), "secret") {
				t.Fatalf("error leaked credentials: %v", err)
			}
		})
	}
}

func TestPingProviderFailureIsSafeAndDiagnostic(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`provider body with prompt and upstream secret sk-live-provider`))
	}))
	defer server.Close()

	_, err := Ping(context.Background(), config.DecisionEndpointSettings{
		Endpoint: server.URL + "/compatible-mode/v1/systemone", APIKey: "sk-sp-user-secret",
	}, config.DecisionProfileSettings{Model: config.DefaultDecisionModel})
	if err == nil {
		t.Fatal("expected provider failure")
	}
	if !strings.Contains(err.Error(), "decision HTTP status 500") {
		t.Fatalf("error = %v", err)
	}
	for _, secret := range []string{"sk-sp-user-secret", "sk-live-provider", "provider body"} {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("error leaked %q: %v", secret, err)
		}
	}
}
