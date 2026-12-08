package builtin

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/alfredxw/denova/agent/model/providers"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

// The AI/ML API preset must route chat to its fixed host and must not carry the
// key to another host when the upstream answers with a redirect.
func TestAIMLAPIPresetSendsKeyOnlyToItsHost(t *testing.T) {
	var hosts []string
	client := &http.Client{Transport: imageRoundTrip(func(request *http.Request) (*http.Response, error) {
		hosts = append(hosts, request.URL.Host)
		_, _ = io.Copy(io.Discard, request.Body)
		_ = request.Body.Close()
		switch request.URL.Host {
		case "api.aimlapi.com":
			if request.URL.Path != "/v1/chat/completions" || request.Header.Get("Authorization") != "Bearer test-key" {
				t.Fatalf("unexpected preset request: %s %s", request.URL.Path, request.Header.Get("Authorization"))
			}
			return &http.Response{StatusCode: http.StatusTemporaryRedirect, Header: http.Header{"Location": {"https://other.example/v1/chat/completions"}}, Body: io.NopCloser(strings.NewReader("")), Request: request}, nil
		default:
			if value := request.Header.Get("Authorization"); value != "" {
				t.Fatalf("credential followed redirect to %s", request.URL.Host)
			}
			return &http.Response{StatusCode: http.StatusUnauthorized, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"unauthorized"}}`)), Request: request}, nil
		}
	})}
	registry, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := registry.Resolve(providers.ModelConfig{Provider: "aimlapi", Model: "openai/gpt-4.1-mini"})
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Protocol != providers.ProtocolOpenAIChatCompletions || resolved.BaseURL != "https://api.aimlapi.com/v1" {
		t.Fatalf("AI/ML API preset resolved to %s %s", resolved.Protocol, resolved.BaseURL)
	}
	model, err := registry.NewChatModel(t.Context(), providers.ModelConfig{Provider: "aimlapi", Model: "openai/gpt-4.1-mini", APIKey: "test-key", HTTPClient: client})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := model.Generate(t.Context(), []*agentschema.Message{agentschema.UserMessage("ping")}); err == nil {
		t.Fatal("redirected request unexpectedly succeeded")
	}
	if len(hosts) == 0 || hosts[0] != "api.aimlapi.com" {
		t.Fatalf("request hosts = %v", hosts)
	}
}
