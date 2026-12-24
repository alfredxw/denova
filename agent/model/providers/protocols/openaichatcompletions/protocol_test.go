package openaichatcompletions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/alfredxw/denova/agent/internal/testkit"
	agentmodel "github.com/alfredxw/denova/agent/model"
	"github.com/alfredxw/denova/agent/model/providers"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

func newTestModel(ctx context.Context, cfg *providers.ModelConfig) (agentmodel.ToolCallingChatModel, error) {
	if cfg.Provider == "" {
		cfg.Provider = providers.ProviderOpenAICompatible
	}
	cfg.Protocol = providers.ProtocolOpenAIChatCompletions
	return NewAdapter().New(ctx, *cfg)
}

func TestSessionKeyThinkingLevelsAndDeepSeekV4Format(t *testing.T) {
	// Session key mapping: header & body.
	for _, tc := range []struct {
		name, wantHead, wantBody string
		mapping                  *providers.SessionKeyMapping
	}{
		{"header", "conversation-123", "", &providers.SessionKeyMapping{Location: providers.SessionKeyLocationHeader, Name: "X-Session-Id"}},
		{"body", "", "conversation-123", &providers.SessionKeyMapping{Location: providers.SessionKeyLocationBody, Name: "session_id"}},
	} {
		t.Run("session_"+tc.name, func(t *testing.T) {
			srv := testkit.NewProtocolServer(t, func(_ int, w http.ResponseWriter, _ *http.Request, req testkit.CapturedRequest) {
				if got := req.Header.Get("X-Session-Id"); got != tc.wantHead {
					t.Errorf("session header = %q, want %q", got, tc.wantHead)
				}
				testkit.WriteJSON(w, http.StatusOK, `{"id":"session-test","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}]}`)
			})
			var headers map[string]string
			if tc.mapping.Location == providers.SessionKeyLocationHeader {
				headers = map[string]string{"X-Session-Id": "stale"}
			}
			m := testkit.Must(newTestModel(context.Background(), &providers.ModelConfig{
				BaseURL: srv.URL() + "/v1", Model: "test-model", HTTPClient: srv.Server.Client(), Headers: headers, SessionKeyMapping: tc.mapping,
			}))(t)
			_ = testkit.Must(m.Generate(agentmodel.ContextWithSessionKey(context.Background(), "conversation-123"), []*agentschema.Message{agentschema.UserMessage("ping")}))(t)
			if got, _ := srv.Requests()[0].DecodeJSON(t)["session_id"].(string); got != tc.wantBody {
				t.Fatalf("session_id = %q, want %q", got, tc.wantBody)
			}
		})
	}

	// Reasoning effort mapping (default + DeepSeek override) and adaptive toggle.
	defCompat, _ := resolveCompatibility(providers.ModelConfig{})
	for level, want := range map[providers.ThinkingLevel]string{
		providers.ThinkingLevelDefault: "", providers.ThinkingLevelOff: "none", providers.ThinkingLevelLow: "low",
		providers.ThinkingLevelMedium: "medium", providers.ThinkingLevelHigh: "high", providers.ThinkingLevelXHigh: "xhigh", providers.ThinkingLevelMax: "max",
	} {
		got, ok := defCompat.mappedEffort(level)
		if got != want || ok != (want != "") {
			t.Fatalf("default mappedEffort(%q) = %q,%v want %q", level, got, ok, want)
		}
	}
	dsOpts, _ := providers.EncodeProtocolOptions(Compatibility{EffortMap: map[string]string{"off": "", "medium": "high"}})
	dsCompat, _ := resolveCompatibility(providers.ModelConfig{ProtocolOptions: dsOpts})
	for level, want := range map[providers.ThinkingLevel]string{
		providers.ThinkingLevelDefault: "", providers.ThinkingLevelOff: "", providers.ThinkingLevelLow: "low",
		providers.ThinkingLevelMedium: "high", providers.ThinkingLevelHigh: "high", providers.ThinkingLevelXHigh: "xhigh", providers.ThinkingLevelMax: "max",
	} {
		if got, ok := dsCompat.mappedEffort(level); got != want || ok != (want != "") {
			t.Fatalf("deepseek mappedEffort(%q) = %q,%v want %q", level, got, ok, want)
		}
	}
	adaptive := Compatibility{ThinkingToggle: ThinkingToggleAdaptive}
	if adaptive.thinkingFields(providers.ThinkingLevelHigh)["thinking"].(map[string]any)["type"] != "adaptive" ||
		adaptive.thinkingFields(providers.ThinkingLevelOff)["thinking"].(map[string]any)["type"] != "disabled" ||
		adaptive.thinkingFields(providers.ThinkingLevelDefault) != nil {
		t.Fatalf("unexpected adaptive thinking fields")
	}

	// DeepSeek v4 wire format: thinking toggle + reasoning_effort + reasoning_content replay.
	dsFullOpts, _ := providers.EncodeProtocolOptions(Compatibility{
		ThinkingToggle: ThinkingToggleNested, ReasoningReplay: ReasoningReplayAlways,
		ReasoningContentField: "reasoning_content", EffortMap: map[string]string{"off": "", "medium": "high"},
	})
	for _, tc := range []struct {
		level                providers.ThinkingLevel
		wantThinking, effort string
		wantReasoning        bool
	}{
		{providers.ThinkingLevelDefault, "", "", true},
		{providers.ThinkingLevelOff, "disabled", "", false},
		{providers.ThinkingLevelLow, "enabled", "low", true},
		{providers.ThinkingLevelHigh, "enabled", "high", true},
		{providers.ThinkingLevelXHigh, "enabled", "xhigh", true},
	} {
		t.Run("deepseek_"+string(tc.level), func(t *testing.T) {
			srv := testkit.NewProtocolServer(t, func(_ int, w http.ResponseWriter, _ *http.Request, _ testkit.CapturedRequest) {
				testkit.WriteJSON(w, http.StatusOK, `{"id":"ds","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}]}`)
			})
			m := testkit.Must(newTestModel(context.Background(), &providers.ModelConfig{
				Provider: providers.ProviderDeepSeek, APIKey: "secret", Model: "deepseek-v4-flash",
				BaseURL: srv.URL() + "/v1", HTTPClient: srv.Server.Client(), ThinkingLevel: tc.level, ProtocolOptions: dsFullOpts,
			}))(t)
			_ = testkit.Must(m.Generate(context.Background(), []*agentschema.Message{
				{Role: agentschema.User, Content: "start"},
				{Role: agentschema.Assistant, ReasoningContent: "previous reasoning", ToolCalls: []agentschema.ToolCall{testkit.MakeToolCall("call-1", "lookup", `{}`)}},
				{Role: agentschema.ToolRole, ToolCallID: "call-1", ToolName: "lookup", Content: "result"},
				{Role: agentschema.Assistant, Content: "task started", ReasoningContent: "follow-up reasoning"},
			}))(t)
			got := srv.Requests()[0].DecodeJSON(t)
			if _, legacy := got["enable_thinking"]; legacy {
				t.Fatalf("legacy enable_thinking leaked")
			}
			thinking, _ := got["thinking"].(map[string]any)
			gotThinking, _ := thinking["type"].(string)
			gotEffort, _ := got["reasoning_effort"].(string)
			if gotThinking != tc.wantThinking || gotEffort != tc.effort {
				t.Fatalf("thinking=%q effort=%q, want %q/%q", gotThinking, gotEffort, tc.wantThinking, tc.effort)
			}
			msgs := got["messages"].([]any)
			for _, idx := range []int{1, 3} {
				_, has := msgs[idx].(map[string]any)["reasoning_content"]
				if has != tc.wantReasoning {
					t.Fatalf("messages[%d] reasoning_content present=%v want %v", idx, has, tc.wantReasoning)
				}
			}
		})
	}
}

func TestGenerateCompleteMappingImmutabilityAndToolChoice(t *testing.T) {
	srv := testkit.NewProtocolServer(t, func(_ int, w http.ResponseWriter, _ *http.Request, req testkit.CapturedRequest) {
		if req.Path != "/v1/chat/completions" || req.Header.Get("Authorization") != "Bearer secret" {
			t.Errorf("unexpected path=%q auth=%q", req.Path, req.Header.Get("Authorization"))
		}
		w.Header().Set("X-Request-ID", "req-generate-1")
		testkit.WriteJSON(w, http.StatusOK, `{"id":"chatcmpl-zero","object":"chat.completion","created":1700000000,"model":"provider-model","service_tier":"priority","system_fingerprint":"fp_test","choices":[{"index":1,"finish_reason":"stop","message":{"role":"assistant","content":"wrong"}},{"index":0,"finish_reason":"provider_custom_stop","message":{"content":"answer","reasoning_content":"private thought","tool_calls":[{"id":"call_new","type":"function","function":{"name":"lookup","arguments":"{\"q\":\"new\"}"}}]}}],"usage":{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18,"prompt_tokens_details":{"cached_tokens":5},"completion_tokens_details":{"reasoning_tokens":3}}}`)
	})
	temp, maxOut := float32(0.25), 321
	model := testkit.Must(newTestModel(context.Background(), &providers.ModelConfig{
		Provider: providers.ProviderOpenAI, APIKey: "secret", Model: "test-model",
		BaseURL: srv.URL() + "/v1", HTTPClient: srv.Server.Client(), Temperature: &temp,
		MaxOutputTokens: &maxOut, ThinkingLevel: providers.ThinkingLevelHigh,
		OutputFormat: &providers.OutputFormat{Type: providers.OutputFormatJSONObject},
	}))(t)
	tool := &agentschema.ToolInfo{
		Name: "lookup", Desc: "Lookup",
		ParamsOneOf: agentschema.NewParamsOneOfByParams(map[string]*agentschema.ParameterInfo{
			"z": {Type: agentschema.Integer, Required: true}, "a": {Type: agentschema.String, Required: true},
		}),
	}
	bound := testkit.Must(model.WithTools([]*agentschema.ToolInfo{tool, {Name: "not_allowed", ParamsOneOf: agentschema.NewParamsOneOfByParams(nil)}}))(t)
	// Mutating original tool must not affect bound model; base model stays unbound.
	tool.Name, tool.Desc = "mutated", "after"

	msg := testkit.Must(bound.Generate(context.Background(), []*agentschema.Message{
		{Role: agentschema.System, Content: "sys", Name: "director"},
		agentschema.SystemMessage("additional instructions"),
		{Role: agentschema.User, Content: "hello", Name: "writer"},
		{Role: agentschema.Assistant, ToolCalls: []agentschema.ToolCall{testkit.MakeToolCall("call_prev", "lookup", `{"q":"old"}`)}},
		{Role: agentschema.ToolRole, ToolCallID: "call_prev", ToolName: "lookup", Content: `{"ok":true}`},
	}, agentmodel.WithMaxTokens(99), agentmodel.WithToolChoice(agentmodel.ToolChoiceAllowed, "lookup")))(t)
	_ = testkit.Must(model.Generate(context.Background(), []*agentschema.Message{agentschema.UserMessage("base")}))(t)

	wantReq := map[string]any{
		"messages": []any{
			map[string]any{"role": "system", "content": "sys\n\nadditional instructions", "name": "director"},
			map[string]any{"role": "user", "content": "hello", "name": "writer"},
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "call_prev", "type": "function", "function": map[string]any{"name": "lookup", "arguments": `{"q":"old"}`}}}},
			map[string]any{"role": "tool", "content": `{"ok":true}`, "tool_call_id": "call_prev"},
		},
		"model": "test-model", "temperature": 0.25, "max_tokens": float64(99), "reasoning_effort": "high",
		"response_format": map[string]any{"type": "json_object"}, "tool_choice": "auto",
		"tools": []any{map[string]any{"type": "function", "function": map[string]any{
			"name": "lookup", "description": "Lookup",
			"parameters": map[string]any{"type": "object", "properties": map[string]any{"a": map[string]any{"type": "string"}, "z": map[string]any{"type": "integer"}}, "required": []any{"a", "z"}},
		}}},
	}
	if gotReq := srv.Requests()[0].DecodeJSON(t); !reflect.DeepEqual(gotReq, wantReq) {
		t.Fatalf("request mismatch\ngot:  %s\nwant: %s", testkit.MustJSON(gotReq), testkit.MustJSON(wantReq))
	}
	if _, hasTools := srv.Requests()[1].DecodeJSON(t)["tools"]; hasTools {
		t.Fatalf("base model was mutated with tools")
	}
	wantUsage := &agentschema.TokenUsage{PromptTokens: 11, CompletionTokens: 7, TotalTokens: 18, PromptTokenDetails: agentschema.PromptTokenDetails{CachedTokens: 5}, CompletionTokensDetails: agentschema.CompletionTokensDetails{ReasoningTokens: 3}}
	wantExtra := map[string]any{
		ExtraKeyProvider: string(providers.ProviderOpenAI), ExtraKeyProtocol: string(providers.ProtocolOpenAIChatCompletions),
		ExtraKeyRequestID: "req-generate-1", ExtraKeyResponseID: "chatcmpl-zero", ExtraKeyModel: "provider-model",
		ExtraKeyCreated: int64(1700000000), ExtraKeyServiceTier: "priority", ExtraKeySystemFingerprint: "fp_test",
	}
	if msg.Role != agentschema.Assistant || msg.Content != "answer" || msg.ReasoningContent != "private thought" ||
		len(msg.ToolCalls) != 1 || msg.ToolCalls[0].ID != "call_new" || msg.ResponseMeta.FinishReason != "provider_custom_stop" ||
		!reflect.DeepEqual(msg.ResponseMeta.Usage, wantUsage) || !reflect.DeepEqual(msg.Extra, wantExtra) {
		t.Fatalf("unexpected response message = %#v", msg)
	}
	for _, v := range msg.Extra {
		if rt := reflect.TypeOf(v); rt != nil && rt.PkgPath() == "github.com/openai/openai-go/v3" {
			t.Fatalf("SDK type leaked into Extra: %T", v)
		}
	}

	// ToolChoice mapping.
	for _, tc := range []struct {
		choice  agentmodel.ToolChoice
		n       int
		want    string
		wantErr bool
	}{
		{agentmodel.ToolChoiceForbidden, 1, "none", false},
		{agentmodel.ToolChoiceAllowed, 1, "auto", false},
		{agentmodel.ToolChoiceForced, 1, "required", false},
		{agentmodel.ToolChoiceForced, 0, "", true},
		{agentmodel.ToolChoice("future"), 1, "", true},
	} {
		c := tc.choice
		got, err := requestToolChoice(&c, tc.n, true)
		if (err != nil) != tc.wantErr || (err == nil && got.OfAuto.Value != tc.want) {
			t.Fatalf("toolChoice(%q,%d) = %v,%v want %q err=%v", tc.choice, tc.n, got, err, tc.want, tc.wantErr)
		}
	}
}

func TestStreamAndErrors(t *testing.T) {
	srv := testkit.NewProtocolServer(t, func(call int, w http.ResponseWriter, _ *http.Request, _ testkit.CapturedRequest) {
		switch call {
		case 0:
			w.Header().Set("X-Request-ID", "req-stream-1")
			testkit.WriteSSEData(w,
				`{"id":"stream-id","object":"chat.completion.chunk","created":2,"model":"stream-model","choices":[{"index":1,"delta":{"content":"BAD"},"finish_reason":""}]}`,
				`{"id":"stream-id","object":"chat.completion.chunk","created":2,"model":"stream-model","choices":[{"index":0,"delta":{"content":"Hel","reasoning_content":"think "},"finish_reason":""}]}`,
				`{"id":"stream-id","object":"chat.completion.chunk","created":2,"model":"stream-model","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{\"q\":\""}}]},"finish_reason":""}]}`,
				`{"id":"stream-id","object":"chat.completion.chunk","created":2,"model":"stream-model","choices":[{"index":0,"delta":{"content":"lo","reasoning_content":"hard","tool_calls":[{"index":0,"function":{"arguments":"x\"}"}}]},"finish_reason":"provider_pause"}]}`,
				`{"id":"stream-id","object":"chat.completion.chunk","created":2,"model":"stream-model","choices":[],"usage":{"prompt_tokens":8,"completion_tokens":6,"total_tokens":14,"prompt_tokens_details":{"cached_tokens":4},"completion_tokens_details":{"reasoning_tokens":2}}}`,
				`[DONE]`,
			)
		case 1:
			testkit.WriteJSON(w, http.StatusBadRequest, `{"error":{"message":"bad input","type":"invalid_request_error","param":"messages","code":"bad_request"}}`)
		case 2:
			testkit.WriteSSEData(w,
				`{"id":"stream-id","object":"chat.completion.chunk","created":2,"model":"m","choices":[{"index":0,"delta":{"content":"partial"},"finish_reason":""}]}`,
				`{"error":{"code":"internal_server_error","message":"local error: tls: bad record MAC","param":null,"type":"server_error"}}`,
			)
		}
	})
	m := testkit.Must(newTestModel(context.Background(), &providers.ModelConfig{Model: "m", BaseURL: srv.URL(), HTTPClient: srv.Server.Client()}))(t)
	chunks, merged := testkit.DrainStream(t, testkit.Must(m.Stream(context.Background(), []*agentschema.Message{agentschema.UserMessage("hello")}))(t))
	if len(chunks) != 4 || chunks[0].Extra[ExtraKeyRequestID] != "req-stream-1" || chunks[1].Extra != nil || chunks[3].ResponseMeta.Usage.TotalTokens != 14 {
		t.Fatalf("unexpected chunks = %#v", chunks)
	}
	if merged.Content != "Hello" || merged.ReasoningContent != "think hard" || len(merged.ToolCalls) != 1 || merged.ToolCalls[0].Function.Arguments != `{"q":"x"}` ||
		merged.ResponseMeta.FinishReason != "provider_pause" || merged.ResponseMeta.Usage.PromptTokenDetails.CachedTokens != 4 {
		t.Fatalf("unexpected merged stream = %#v", merged)
	}
	reqBody := srv.Requests()[0].DecodeJSON(t)
	if reqBody["stream"] != true || reqBody["stream_options"].(map[string]any)["include_usage"] != true {
		t.Fatalf("missing stream options: %#v", reqBody)
	}

	// HTTP 400 -> *providers.APIError.
	_, err := m.Generate(context.Background(), []*agentschema.Message{agentschema.UserMessage("hello")})
	var apiErr *providers.APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusBadRequest || apiErr.Unwrap() == nil || !strings.Contains(apiErr.Error(), "bad_request") {
		t.Fatalf("unexpected API error: %v", err)
	}

	// SSE error frame -> retryable *providers.APIError.
	_, streamErr := testkit.DrainStreamErr(testkit.Must(m.Stream(context.Background(), []*agentschema.Message{agentschema.UserMessage("hello")}))(t))
	apiErr = nil
	if !errors.As(streamErr, &apiErr) || !apiErr.Retryable() || apiErr.Kind != "server_error" || !strings.Contains(apiErr.Message, "bad record MAC") {
		t.Fatalf("unexpected stream error: %v", streamErr)
	}

	// Context cancellation is returned unwrapped.
	canceledClient := &http.Client{Transport: testkit.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	})}
	cm, _ := newTestModel(context.Background(), &providers.ModelConfig{Model: "m", BaseURL: "https://example.invalid/v1", HTTPClient: canceledClient})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := cm.Generate(ctx, []*agentschema.Message{agentschema.UserMessage("hello")}); err != context.Canceled {
		t.Fatalf("expected raw context.Canceled, got %T %v", err, err)
	}
}

func TestSignedToolCallsContinuationAndRoutingGuards(t *testing.T) {
	for _, mode := range []string{"generate", "stream", "stream_late_signature"} {
		t.Run(mode, func(t *testing.T) {
			srv := testkit.NewProtocolServer(t, func(callIdx int, w http.ResponseWriter, _ *http.Request, req testkit.CapturedRequest) {
				var body struct {
					Stream   bool
					Messages []map[string]any
				}
				_ = json.Unmarshal(req.Body, &body)
				step := callIdx + 1
				var calls []map[string]any
				for _, m := range body.Messages {
					if list, ok := m["tool_calls"].([]any); ok {
						for _, raw := range list {
							calls = append(calls, raw.(map[string]any))
						}
					}
				}
				if step > 1 {
					wantCalls := 2
					if step == 3 {
						wantCalls = 3
					}
					if len(calls) != wantCalls {
						t.Errorf("step %d: calls = %#v", step, calls)
					}
					for i, c := range calls {
						var want any
						if i != 1 {
							want = map[string]any{"google": map[string]any{"thought_signature": fmt.Sprintf("signature-%d", i)}}
						}
						if !reflect.DeepEqual(c["extra_content"], want) {
							t.Errorf("step %d call %d extra_content=%#v want %#v", step, i, c["extra_content"], want)
						}
					}
				}
				var respCalls []map[string]any
				if step < 3 {
					indices := []int{0, 1}
					if step == 2 {
						indices = []int{2}
					}
					for _, i := range indices {
						c := map[string]any{"id": fmt.Sprintf("call-%d", i), "type": "function", "function": map[string]any{"name": "lookup", "arguments": fmt.Sprintf(`{"value":%d}`, i)}}
						if i != 1 {
							c["extra_content"] = map[string]any{"google": map[string]any{"thought_signature": fmt.Sprintf("signature-%d", i)}}
						}
						respCalls = append(respCalls, c)
					}
				}
				finish, content := "tool_calls", ""
				if step == 3 {
					finish, content = "stop", "All lookups completed."
				}
				if !body.Stream {
					testkit.WriteJSON(w, http.StatusOK, testkit.MustJSON(map[string]any{"choices": []any{map[string]any{"index": 0, "finish_reason": finish, "message": map[string]any{"role": "assistant", "content": content, "tool_calls": respCalls}}}}))
					return
				}
				var late []map[string]any
				for i, c := range respCalls {
					c["index"] = i
					if mode == "stream_late_signature" && c["extra_content"] != nil {
						late = append(late, map[string]any{"index": i, "extra_content": c["extra_content"]})
						delete(c, "extra_content")
					}
				}
				testkit.WriteSSEData(w,
					testkit.MustJSON(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"role": "assistant", "content": content, "tool_calls": respCalls}, "finish_reason": ""}}}),
					testkit.MustJSON(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"tool_calls": late}, "finish_reason": ""}}}),
					fmt.Sprintf(`{"choices":[{"index":0,"delta":{},"finish_reason":%q}]}`, finish),
					`[DONE]`,
				)
			})
			m := testkit.Must(newTestModel(t.Context(), &providers.ModelConfig{Provider: providers.ProviderGoogle, Model: "gemini-3.1-pro-preview", BaseURL: srv.URL(), HTTPClient: srv.Server.Client()}))(t)
			history := []*agentschema.Message{agentschema.UserMessage("Look up both values, then verify them.")}
			for step := 0; step < 3; step++ {
				var msg *agentschema.Message
				if mode == "generate" {
					msg = testkit.Must(m.Generate(t.Context(), history))(t)
				} else {
					_, msg = testkit.DrainStream(t, testkit.Must(m.Stream(t.Context(), history))(t))
				}
				msg.Extra = providers.ContinuationExtra(msg.Extra)
				var restored agentschema.Message
				_ = json.Unmarshal([]byte(testkit.MustJSON(msg)), &restored)
				history = append(history, &restored)
				for _, c := range restored.ToolCalls {
					if c.Extra != nil {
						t.Fatal("opaque signature leaked into ToolCall.Extra")
					}
					history = append(history, agentschema.ToolMessage(agentschema.TextToolResult("lookup completed"), c.ID))
				}
				if step == 2 && restored.Content != "All lookups completed." {
					t.Fatalf("final = %#v", restored)
				}
			}
		})
	}

	// Routing scope and projected/removed tool calls.
	srv := testkit.NewProtocolServer(t, func(call int, w http.ResponseWriter, _ *http.Request, _ testkit.CapturedRequest) {
		if call == 0 {
			testkit.WriteJSON(w, http.StatusOK, `{"choices":[{"index":0,"message":{"role":"assistant","content":"Looking up a value","extra_content":{"google":{"thought_signature":"message-state"}},"tool_calls":[{"id":"signed","type":"function","function":{"name":"lookup","arguments":"{\"value\":1}"},"extra_content":{"google":{"thought_signature":"call-state"}}},{"id":"removed","type":"function","function":{"name":"lookup","arguments":"{}"}}]}}]}`)
			return
		}
		testkit.WriteJSON(w, http.StatusOK, `{"choices":[{"index":0,"message":{"role":"assistant","content":"done"},"finish_reason":"stop"}]}`)
	})
	baseCfg := providers.ModelConfig{Provider: providers.ProviderGoogle, Model: "gemini-3.1-pro-preview", BaseURL: srv.URL(), HTTPClient: srv.Server.Client()}
	m, _ := newTestModel(t.Context(), &baseCfg)
	orig := testkit.Must(m.Generate(t.Context(), []*agentschema.Message{agentschema.UserMessage("Look up a value")}))(t)
	for i, mode := range []string{"projected", "removed", "other_model", "other_provider", "other_endpoint"} {
		projected := orig.Clone()
		projected.ToolCalls = projected.ToolCalls[:1]
		projected.ToolCalls[0].Function.Arguments = `{"value":2}`
		sel := baseCfg
		switch mode {
		case "removed":
			projected.ToolCalls = nil
		case "other_model":
			sel.Model = "gemini-2.5-pro"
		case "other_provider":
			sel.Provider = providers.ProviderOpenAICompatible
		case "other_endpoint":
			sel.BaseURL += "/other"
		}
		cur, _ := newTestModel(context.Background(), &sel)
		_ = testkit.Must(cur.Generate(t.Context(), []*agentschema.Message{projected}))(t)
		assistant := srv.Requests()[i+1].DecodeJSON(t)["messages"].([]any)[0].(map[string]any)
		want := map[string]any{"role": "assistant", "content": "Looking up a value"}
		if mode == "projected" || mode == "removed" {
			want["extra_content"] = map[string]any{"google": map[string]any{"thought_signature": "message-state"}}
		}
		if mode != "removed" {
			c := map[string]any{"id": "signed", "type": "function", "function": map[string]any{"name": "lookup", "arguments": `{"value":2}`}}
			if mode == "projected" {
				c["extra_content"] = map[string]any{"google": map[string]any{"thought_signature": "call-state"}}
			}
			want["tool_calls"] = []any{c}
		}
		if !reflect.DeepEqual(assistant, want) {
			t.Fatalf("%s: got %#v want %#v", mode, assistant, want)
		}
	}
}

func TestRequestMessagesNativeUserAndToolImagesAfterWholeBatch(t *testing.T) {
	path, _, att := testkit.WriteTestPNG(t)
	userMsg := testkit.Must(requestMessage(agentschema.UserMessageWithAttachments("inspect", []agentschema.Attachment{att}), Compatibility{}, providers.ModelConfig{ThinkingLevel: providers.ThinkingLevelOff}, 1))(t)
	userJSON := testkit.MustJSON(userMsg)
	if !strings.Contains(userJSON, "# Attached files") || !strings.Contains(userJSON, "data:image/png;base64,"+testkit.TestPNGBase64) {
		t.Fatalf("native image request missing attachment content: %s", userJSON)
	}

	toolMsg := agentschema.ToolMessage(agentschema.TextToolResult("Image read."), "read-image")
	toolMsg.Attachments = []agentschema.Attachment{att}
	input := []*agentschema.Message{
		agentschema.AssistantMessage("", []agentschema.ToolCall{
			testkit.MakeToolCall("read-image", "read", `{"path":"image.png"}`),
			testkit.MakeToolCall("read-text", "read", `{"path":"notes.txt"}`),
		}),
		toolMsg,
		agentschema.ToolMessage(agentschema.TextToolResult("Notes."), "read-text"),
		agentschema.AssistantMessage("Image understood.", nil),
	}
	items := testkit.Must(requestMessages(input, Compatibility{}, providers.ModelConfig{}))(t)
	var actual []struct {
		Role       string
		ToolCallID string          `json:"tool_call_id"`
		Content    json.RawMessage `json:"content"`
	}
	encoded := testkit.MustJSON(items)
	_ = json.Unmarshal([]byte(encoded), &actual)
	roles := make([]string, len(actual))
	for i, it := range actual {
		roles[i] = it.Role
	}
	if !reflect.DeepEqual(roles, []string{"assistant", "tool", "tool", "user", "assistant"}) ||
		actual[1].ToolCallID != "read-image" || string(actual[1].Content) != `"Image read."` || actual[2].ToolCallID != "read-text" ||
		!strings.Contains(string(actual[3].Content), `"type":"image_url"`) || !strings.Contains(string(actual[3].Content), "data:image/png;base64,"+testkit.TestPNGBase64) || !strings.Contains(string(actual[3].Content), "read-image") {
		t.Fatalf("tool image batch projection invalid: %s", encoded)
	}
	if len(input) != 4 || input[1].Attachments[0].Path != path {
		t.Fatal("wire projection mutated canonical history")
	}
}
