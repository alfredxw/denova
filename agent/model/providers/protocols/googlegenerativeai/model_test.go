package googlegenerativeai

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	agentmodel "github.com/alfredxw/denova/agent/model"
	"github.com/alfredxw/denova/agent/model/providers"
	agentschema "github.com/alfredxw/denova/agent/schema"
	"google.golang.org/genai"
)

func TestStreamIgnoresSSEComments(t *testing.T) {
	for _, tc := range []struct {
		name     string
		last     string
		wantCode int
	}{
		{name: "finish", last: `{"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"K"}]},"finishReason":"STOP"}]}`},
		{name: "upstream error", last: `{"error":{"code":503,"message":"unavailable","status":"UNAVAILABLE"}}`, wantCode: 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1beta/models/gemini-test:streamGenerateContent" {
					t.Errorf("path = %q", r.URL.Path)
				}
				w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
				_, _ = io.WriteString(w, ": initial\n\ndata: {\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"O\"}]}}]}\n: comment inside the event\n\n")
				w.(http.Flusher).Flush()
				_, _ = io.WriteString(w, ": keepalive\r\n\r\n:"+strings.Repeat("x", 8192)+"\ndata: "+tc.last+"\n\n")
			}))
			defer server.Close()

			model, err := NewAdapter().New(context.Background(), providers.ModelConfig{
				Provider: "google-test", Protocol: providers.ProtocolGoogleGenerativeAI,
				BaseURL: server.URL, Model: "gemini-test", APIKey: "secret", HTTPClient: server.Client(),
			})
			if err != nil {
				t.Fatal(err)
			}
			stream, err := model.Stream(context.Background(), []*agentschema.Message{agentschema.UserMessage("ping")})
			if err != nil {
				t.Fatal(err)
			}
			defer stream.Close()

			var text strings.Builder
			var finish string
			for {
				message, err := stream.Recv()
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					var apiErr *providers.APIError
					if tc.wantCode != 0 && errors.As(err, &apiErr) && apiErr.StatusCode == tc.wantCode && apiErr.Message == "unavailable" {
						if text.String() != "O" {
							t.Fatalf("text before error = %q", text.String())
						}
						return
					}
					t.Fatal(err)
				}
				text.WriteString(message.Content)
				if message.ResponseMeta != nil && message.ResponseMeta.FinishReason != "" {
					finish = message.ResponseMeta.FinishReason
				}
			}
			if tc.wantCode != 0 || text.String() != "OK" || finish != "STOP" {
				t.Fatalf("text = %q, finish reason = %q, expected error code = %d", text.String(), finish, tc.wantCode)
			}
		})
	}
}

func TestRequestMapsThinkingToolsAndSignedContinuation(t *testing.T) {
	protocolOptions, err := providers.EncodeProtocolOptions(Compatibility{
		APIVersion:   "v1beta",
		ThinkingMode: ThinkingModeLevel,
		ThinkingLevels: map[string]string{
			"xhigh": "HIGH",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	maxTokens := 123
	config := providers.ModelConfig{
		Provider: "google", Protocol: providers.ProtocolGoogleGenerativeAI,
		BaseURL: "https://generativelanguage.googleapis.com", Model: "gemini-test",
		ThinkingLevel: providers.ThinkingLevelXHigh, MaxOutputTokens: &maxTokens,
		ProtocolOptions: protocolOptions,
	}
	compatibility, err := resolveCompatibility(config)
	if err != nil {
		t.Fatal(err)
	}
	model := &ChatModel{config: config, compatibility: compatibility, options: &agentmodel.Options{}}
	contents, generationConfig, err := model.request([]*agentschema.Message{
		agentschema.SystemMessage("system"),
		agentschema.UserMessage("question"),
		{
			Role: agentschema.Assistant,
			ToolCalls: []agentschema.ToolCall{{
				ID: "call_1", Type: "function",
				Function: agentschema.FunctionCall{Name: "lookup", Arguments: `{"q":"x"}`},
			}},
		},
		agentschema.ToolMessage(agentschema.TextToolResult("result"), "call_1", agentschema.WithToolName("lookup")),
	}, agentmodel.WithTools([]*agentschema.ToolInfo{{Name: "lookup"}}), agentmodel.WithToolChoice(agentmodel.ToolChoiceForced, "lookup"))
	if err != nil {
		t.Fatal(err)
	}
	if len(contents) != 3 || generationConfig.SystemInstruction == nil {
		t.Fatalf("contents = %#v system = %#v", contents, generationConfig.SystemInstruction)
	}
	if generationConfig.MaxOutputTokens != 123 || generationConfig.ThinkingConfig == nil ||
		generationConfig.ThinkingConfig.ThinkingLevel != genai.ThinkingLevelHigh || !generationConfig.ThinkingConfig.IncludeThoughts {
		t.Fatalf("generation config = %#v", generationConfig)
	}
	if generationConfig.ToolConfig == nil || generationConfig.ToolConfig.FunctionCallingConfig.Mode != genai.FunctionCallingConfigModeAny {
		t.Fatalf("tool config = %#v", generationConfig.ToolConfig)
	}
	toolResult := contents[2].Parts[0].FunctionResponse
	if toolResult == nil || toolResult.ID != "call_1" || toolResult.Name != "lookup" || toolResult.Response["output"] != "result" {
		t.Fatalf("tool result = %#v", toolResult)
	}

	response := &genai.GenerateContentResponse{
		Candidates: []*genai.Candidate{{
			Index: 0, FinishReason: genai.FinishReasonStop,
			Content: &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{
				{Text: "thought", Thought: true, ThoughtSignature: []byte("signature")},
				{Text: "answer"},
				{FunctionCall: &genai.FunctionCall{ID: "call_2", Name: "lookup", Args: map[string]any{"q": "y"}}},
			}},
		}},
		UsageMetadata: &genai.GenerateContentResponseUsageMetadata{
			PromptTokenCount: 10, CandidatesTokenCount: 4, ThoughtsTokenCount: 2, TotalTokenCount: 16,
		},
	}
	message, err := responseMessage(response, config)
	if err != nil {
		t.Fatal(err)
	}
	if message.Content != "answer" || message.ReasoningContent != "thought" || len(message.ToolCalls) != 1 {
		t.Fatalf("message = %#v", message)
	}
	if message.ResponseMeta == nil || message.ResponseMeta.Usage == nil || message.ResponseMeta.Usage.CompletionTokens != 6 {
		t.Fatalf("metadata = %#v", message.ResponseMeta)
	}
	replayed, err := assistantParts(message, config)
	if err != nil {
		t.Fatal(err)
	}
	if len(replayed) != 3 || string(replayed[0].ThoughtSignature) != "signature" {
		t.Fatalf("signed continuation = %#v", replayed)
	}
}

func TestGenerateUsesNativeGeminiEndpointAndHeaders(t *testing.T) {
	requestBody := make(chan []byte, 1)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/v1beta/models/gemini-test:generateContent" {
			t.Errorf("path = %q", request.URL.Path)
		}
		if request.Header.Get("X-Goog-Api-Key") != "secret" || request.Header.Get("X-Custom") != "custom" {
			t.Errorf("headers = %#v", request.Header)
		}
		body, _ := io.ReadAll(request.Body)
		requestBody <- body
		writer.Header().Set("Content-Type", "application/json")
		writer.Header().Set("X-Goog-Request-Id", "req-google")
		_, _ = io.WriteString(writer, `{
  "candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"OK"}]}}],
  "usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1,"totalTokenCount":2},
  "modelVersion":"gemini-test-001","responseId":"response-google"
}`)
	}))
	defer server.Close()

	protocolOptions, err := providers.EncodeProtocolOptions(Compatibility{APIVersion: "v1beta"})
	if err != nil {
		t.Fatal(err)
	}
	model, err := NewAdapter().New(context.Background(), providers.ModelConfig{
		Provider: "google-test", Protocol: providers.ProtocolGoogleGenerativeAI,
		BaseURL: server.URL, Model: "gemini-test", APIKey: "secret",
		Headers: map[string]string{"X-Custom": "custom"}, HTTPClient: server.Client(),
		ProtocolOptions: protocolOptions,
	})
	if err != nil {
		t.Fatal(err)
	}
	message, err := model.Generate(context.Background(), []*agentschema.Message{agentschema.UserMessage("ping")})
	if err != nil {
		t.Fatal(err)
	}
	if message.Content != "OK" || message.ResponseMeta == nil || message.ResponseMeta.FinishReason != "STOP" {
		t.Fatalf("message = %#v", message)
	}
	if message.Extra[extraKeyResponseID] != "response-google" || message.Extra[extraKeyRequestID] != "req-google" {
		t.Fatalf("response identity = %#v", message.Extra)
	}
	var request map[string]any
	if err := json.Unmarshal(<-requestBody, &request); err != nil {
		t.Fatal(err)
	}
	contents, ok := request["contents"].([]any)
	if !ok || len(contents) != 1 {
		t.Fatalf("request = %#v", request)
	}
}
