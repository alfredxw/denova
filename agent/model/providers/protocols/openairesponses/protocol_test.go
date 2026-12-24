package openairesponses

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
	"github.com/openai/openai-go/v3/responses"
	"github.com/openai/openai-go/v3/shared"
)

func mustOpts(t *testing.T, c Compatibility) json.RawMessage {
	t.Helper()
	return testkit.Must(providers.EncodeProtocolOptions(c))(t)
}

func TestThinkingLevelsAndContinuationProjection(t *testing.T) {
	compat := testkit.Must(resolveCompatibility(providers.ModelConfig{ProtocolOptions: mustOpts(t, Compatibility{
		ReasoningContext: ReasoningContextAllTurns, ReasoningSummary: ReasoningSummaryAuto,
	})}))(t)
	for _, tc := range []struct {
		level   providers.ThinkingLevel
		effort  shared.ReasoningEffort
		summary shared.ReasoningSummary
	}{
		{providers.ThinkingLevelDefault, "", ""},
		{providers.ThinkingLevelOff, shared.ReasoningEffortNone, ""},
		{providers.ThinkingLevelLow, shared.ReasoningEffortLow, shared.ReasoningSummaryAuto},
		{providers.ThinkingLevelMedium, shared.ReasoningEffortMedium, shared.ReasoningSummaryAuto},
		{providers.ThinkingLevelHigh, shared.ReasoningEffortHigh, shared.ReasoningSummaryAuto},
		{providers.ThinkingLevelXHigh, shared.ReasoningEffortXhigh, shared.ReasoningSummaryAuto},
		{providers.ThinkingLevelMax, shared.ReasoningEffortMax, shared.ReasoningSummaryAuto},
	} {
		var p responses.ResponseNewParams
		applyThinkingLevel(&p, compat, tc.level)
		if p.Reasoning.Context != shared.ReasoningContextAllTurns || p.Reasoning.Effort != tc.effort || p.Reasoning.Summary != tc.summary {
			t.Fatalf("%s: reasoning = %#v", tc.level, p.Reasoning)
		}
	}

	// Thinking-off tool continuation preserves assistant output + identity.
	dsCfg := providers.ModelConfig{
		Provider: providers.ProviderDeepSeek, Protocol: providers.ProtocolOpenAIResponses,
		APIKey: "secret", Model: "deepseek-v4-flash", BaseURL: "https://api.deepseek.com",
		ThinkingLevel:   providers.ThinkingLevelOff,
		ProtocolOptions: mustOpts(t, Compatibility{ReasoningSummary: ReasoningSummaryAuto}),
	}
	contOff, _ := providers.NewContinuation(dsCfg, []json.RawMessage{
		json.RawMessage(`{"id":"message_off","type":"message","status":"completed","role":"assistant","phase":"commentary","content":[{"type":"output_text","text":"loading context","annotations":[],"logprobs":[]}]}`),
		json.RawMessage(`{"id":"function_off","type":"function_call","call_id":"call_off","name":"read","arguments":"{\"path\":\"progress.md\"}","status":"completed"}`),
	})
	assistantOff := agentschema.AssistantMessage("loading context", []agentschema.ToolCall{testkit.MakeToolCall("call_off", "read", `{"path":"progress.md"}`)})
	assistantOff.Extra = map[string]any{providers.ExtraKeyContinuation: contOff}
	created := testkit.Must(NewAdapter().New(context.Background(), dsCfg))(t)
	params, _, err := created.(*ChatModel).request([]*agentschema.Message{
		assistantOff,
		agentschema.ToolMessage(agentschema.TextToolResult("context loaded"), "call_off", agentschema.WithToolName("read")),
	})
	testkit.MustOK(t, err)
	var req map[string]any
	_ = json.Unmarshal([]byte(testkit.MustJSON(params)), &req)
	reasoning := req["reasoning"].(map[string]any)
	input := req["input"].([]any)
	if reasoning["effort"] != "none" || reasoning["summary"] != nil || len(input) != 3 ||
		input[0].(map[string]any)["id"] != "message_off" || input[0].(map[string]any)["phase"] != "commentary" ||
		input[1].(map[string]any)["type"] != "function_call" || input[2].(map[string]any)["type"] != "function_call_output" {
		t.Fatalf("unexpected thinking-off continuation: %#v", req)
	}

	// Removed tool call is not replayed; canonical arguments override malformed continuation; empty filtered continuation falls back to prose.
	contBad, _ := providers.NewContinuation(dsCfg, []json.RawMessage{
		json.RawMessage(`{"id":"message_invalid","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"working","annotations":[],"logprobs":[]}]}`),
		json.RawMessage(`{"id":"function_invalid","type":"function_call","call_id":"call_invalid","name":"write_lore_items","arguments":"{\"items\":" ,"status":"completed"}`),
	})
	removedMsg := agentschema.AssistantMessage("working", nil)
	removedMsg.Extra = map[string]any{providers.ExtraKeyContinuation: contBad}
	items := testkit.Must(requestInput([]*agentschema.Message{removedMsg}, dsCfg))(t)
	var dec []map[string]any
	_ = json.Unmarshal([]byte(testkit.MustJSON(items)), &dec)
	if len(dec) != 1 || dec[0]["type"] != "message" || dec[0]["id"] != "message_invalid" {
		t.Fatalf("removed tool call was replayed: %#v", dec)
	}

	canonCont, _ := providers.NewContinuation(dsCfg, []json.RawMessage{
		json.RawMessage(`{"id":"function_invalid","type":"function_call","call_id":"call_invalid","name":"write_lore_items","arguments":"{\"items\":" ,"status":"completed"}`),
	})
	canonMsg := agentschema.AssistantMessage("", []agentschema.ToolCall{testkit.MakeToolCall("call_invalid", "write_lore_items", `{}`)})
	canonMsg.Extra = map[string]any{providers.ExtraKeyContinuation: canonCont}
	items, _ = requestInput([]*agentschema.Message{canonMsg}, dsCfg)
	dec = nil
	_ = json.Unmarshal([]byte(testkit.MustJSON(items)), &dec)
	if len(dec) != 1 || dec[0]["arguments"] != `{}` || dec[0]["call_id"] != "call_invalid" {
		t.Fatalf("canonical tool arguments not projected: %#v", dec)
	}

	fallbackMsg := agentschema.AssistantMessage("Recovered prose.", nil)
	fallbackMsg.Extra = map[string]any{providers.ExtraKeyContinuation: canonCont}
	items, _ = requestInput([]*agentschema.Message{fallbackMsg}, dsCfg)
	if len(items) != 1 || !strings.Contains(testkit.MustJSON(items[0]), "Recovered prose.") {
		t.Fatalf("expected fallback prose item, got %#v", items)
	}
}

func TestGenerateSessionKeyRequestResponseAndReplay(t *testing.T) {
	srv := testkit.NewProtocolServer(t, func(call int, w http.ResponseWriter, _ *http.Request, req testkit.CapturedRequest) {
		if req.Path != "/v1/responses" {
			t.Errorf("path = %q", req.Path)
		}
		w.Header().Set("X-Request-ID", fmt.Sprintf("req-%d", call+1))
		switch call {
		case 0:
			testkit.WriteJSON(w, http.StatusOK, `{"id":"resp_1","object":"response","created_at":1700000000,"status":"completed","model":"provider-model","output":[{"id":"reason_1","type":"reasoning","summary":[{"type":"summary_text","text":"checked facts"}],"content":[],"encrypted_content":"encrypted-state","status":"completed"},{"id":"message_1","type":"message","status":"completed","role":"assistant","phase":"commentary","content":[{"type":"output_text","text":"answer","annotations":[],"logprobs":[]}]},{"id":"function_1","type":"function_call","call_id":"call_new","name":"lookup","arguments":"{\"q\":\"new\"}","status":"completed"}],"usage":{"input_tokens":11,"input_tokens_details":{"cached_tokens":5},"output_tokens":7,"output_tokens_details":{"reasoning_tokens":3},"total_tokens":18}}`)
		default:
			testkit.WriteJSON(w, http.StatusOK, `{"id":"resp_2","object":"response","created_at":1700000001,"status":"completed","model":"provider-model","output":[{"id":"message_2","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"done","annotations":[],"logprobs":[]}]}],"usage":{"input_tokens":20,"input_tokens_details":{"cached_tokens":10},"output_tokens":2,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":22}}`)
		}
	})
	temp, maxOut := float32(0.25), 321
	cfg := providers.ModelConfig{
		Provider: providers.ProviderOpenAI, Protocol: providers.ProtocolOpenAIResponses,
		APIKey: "secret", Model: "test-model", BaseURL: srv.URL() + "/v1", HTTPClient: srv.Server.Client(),
		Temperature: &temp, MaxOutputTokens: &maxOut, ThinkingLevel: providers.ThinkingLevelHigh,
		OutputFormat:      &providers.OutputFormat{Type: providers.OutputFormatJSONObject},
		SessionKeyMapping: &providers.SessionKeyMapping{Location: providers.SessionKeyLocationBody, Name: "prompt_cache_key"},
		ProtocolOptions: mustOpts(t, Compatibility{
			Store: StoreModeFalse, IncludeEncryptedReasoning: true,
			ReasoningContext: ReasoningContextAllTurns, ReasoningSummary: ReasoningSummaryAuto,
		}),
	}
	model := testkit.Must(NewAdapter().New(context.Background(), cfg))(t)
	bound := testkit.Must(model.WithTools([]*agentschema.ToolInfo{{
		Name: "lookup", Desc: "Lookup",
		ParamsOneOf: agentschema.NewParamsOneOfByParams(map[string]*agentschema.ParameterInfo{
			"z": {Type: agentschema.Integer, Required: true}, "a": {Type: agentschema.String, Required: true},
		}),
	}}))(t)
	first := testkit.Must(bound.Generate(context.Background(), []*agentschema.Message{agentschema.SystemMessage("sys"), agentschema.UserMessage("hello")},
		agentmodel.WithMaxTokens(99), agentmodel.WithToolChoice(agentmodel.ToolChoiceAllowed, "lookup"), agentmodel.WithSessionKey("conversation-123")))(t)
	wantUsage := &agentschema.TokenUsage{PromptTokens: 11, CompletionTokens: 7, TotalTokens: 18, PromptTokenDetails: agentschema.PromptTokenDetails{CachedTokens: 5}, CompletionTokensDetails: agentschema.CompletionTokensDetails{ReasoningTokens: 3}}
	if first.Content != "answer" || first.ReasoningContent != "checked facts" || len(first.ToolCalls) != 1 || first.ToolCalls[0].ID != "call_new" ||
		first.ResponseMeta.FinishReason != "tool_calls" || !reflect.DeepEqual(first.ResponseMeta.Usage, wantUsage) ||
		first.Extra[ExtraKeyRequestID] != "req-1" {
		t.Fatalf("unexpected first response: %#v", first)
	}
	var outItems []any
	if matched, err := providers.DecodeContinuation(first.Extra, cfg, &outItems); err != nil || !matched || len(outItems) != 3 {
		t.Fatalf("continuation mismatch: matched=%v err=%v items=%#v", matched, err, outItems)
	}

	second, err := bound.Generate(context.Background(), []*agentschema.Message{
		first,
		agentschema.ToolMessage(agentschema.TextToolResult(`{"ok":true}`), "call_new", agentschema.WithToolName("lookup")),
		agentschema.UserMessage("continue"),
	})
	if err != nil || second.Content != "done" {
		t.Fatalf("second = %#v err=%v", second, err)
	}

	req1 := srv.Requests()[0].DecodeJSON(t)
	if req1["model"] != "test-model" || req1["store"] != false || req1["max_output_tokens"] != float64(99) || req1["prompt_cache_key"] != "conversation-123" ||
		req1["include"].([]any)[0] != "reasoning.encrypted_content" ||
		req1["reasoning"].(map[string]any)["effort"] != "high" ||
		req1["text"].(map[string]any)["format"].(map[string]any)["type"] != "json_object" ||
		!reflect.DeepEqual(req1["tools"].([]any)[0].(map[string]any)["parameters"].(map[string]any)["required"], []any{"a", "z"}) {
		t.Fatalf("unexpected req1 = %#v", req1)
	}
	input2 := srv.Requests()[1].DecodeJSON(t)["input"].([]any)
	if len(input2) != 5 || input2[0].(map[string]any)["encrypted_content"] != "encrypted-state" ||
		input2[1].(map[string]any)["id"] != "message_1" || input2[1].(map[string]any)["phase"] != "commentary" ||
		input2[2].(map[string]any)["id"] != "function_1" || input2[3].(map[string]any)["output"] != `{"ok":true}` ||
		input2[4].(map[string]any)["role"] != "user" {
		t.Fatalf("unexpected replayed input2 = %#v", input2)
	}
}

func TestStreamEventsMetadataAndErrors(t *testing.T) {
	srv := testkit.NewProtocolServer(t, func(call int, w http.ResponseWriter, _ *http.Request, _ testkit.CapturedRequest) {
		switch call {
		case 0:
			w.Header().Set("X-Request-ID", "req-stream")
			testkit.WriteSSEData(w,
				`{"type":"response.created","sequence_number":0,"response":{"id":"resp_stream","object":"response","created_at":2,"status":"in_progress","model":"stream-model","output":[]}}`,
				`{"type":"response.reasoning_summary_text.delta","sequence_number":1,"item_id":"reason_1","output_index":0,"summary_index":0,"delta":"think "}`,
				`{"type":"response.output_item.added","sequence_number":2,"output_index":1,"item":{"id":"function_item","type":"function_call","call_id":"call_1","name":"lookup","arguments":"","status":"in_progress"}}`,
				`{"type":"response.function_call_arguments.delta","sequence_number":3,"item_id":"function_item","output_index":1,"delta":"{\"q\":\""}`,
				`{"type":"response.function_call_arguments.delta","sequence_number":4,"item_id":"function_item","output_index":1,"delta":"x\"}"}`,
				`{"type":"response.output_item.added","sequence_number":5,"output_index":2,"item":{"id":"message_item","type":"message","status":"in_progress","role":"assistant","content":[]}}`,
				`{"type":"response.output_text.delta","sequence_number":6,"item_id":"message_item","output_index":2,"content_index":0,"delta":"Hel","logprobs":[]}`,
				`{"type":"response.output_text.delta","sequence_number":7,"item_id":"message_item","output_index":2,"content_index":0,"delta":"lo","logprobs":[]}`,
				`{"type":"response.completed","sequence_number":8,"response":{"id":"resp_stream","object":"response","created_at":2,"status":"completed","model":"stream-model","output":[{"id":"reason_1","type":"reasoning","summary":[{"type":"summary_text","text":"think "}],"content":[],"encrypted_content":"enc","status":"completed"},{"id":"function_item","type":"function_call","call_id":"call_1","name":"lookup","arguments":"{\"q\":\"x\"}","status":"completed"},{"id":"message_item","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"Hello","annotations":[],"logprobs":[]}]}],"usage":{"input_tokens":8,"input_tokens_details":{"cached_tokens":4},"output_tokens":6,"output_tokens_details":{"reasoning_tokens":2},"total_tokens":14}}}`,
			)
		case 1:
			// Interleaved response.metadata event (ChatGPT moderation metadata) is ignored.
			testkit.WriteSSEData(w,
				`{"type":"response.created","sequence_number":0,"response":{"id":"resp_metadata","object":"response","created_at":2,"status":"in_progress","model":"m","output":[]}}`,
				`{"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"message_item","type":"message","status":"in_progress","role":"assistant","content":[]}}`,
				`{"type":"response.output_text.delta","sequence_number":2,"item_id":"message_item","output_index":0,"content_index":0,"delta":"Hi","logprobs":[]}`,
				`{"type":"response.metadata","sequence_number":3,"response_id":"resp_metadata","metadata":{"openai_chatgpt_moderation_metadata":{"prompt":{"is_blocked":false}}}}`,
				`{"type":"response.completed","sequence_number":4,"response":{"id":"resp_metadata","object":"response","created_at":2,"status":"completed","model":"m","output":[{"id":"message_item","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"Hi","annotations":[],"logprobs":[]}]}],"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}}`,
			)
		case 2:
			testkit.WriteSSEData(w,
				`{"type":"response.created","sequence_number":0,"response":{"id":"resp_stream","object":"response","created_at":2,"status":"in_progress","model":"m","output":[]}}`,
				`{"type":"response.output_text.delta","sequence_number":1,"item_id":"message_item","output_index":0,"content_index":0,"delta":"partial","logprobs":[]}`,
				`{"error":{"code":"internal_server_error","message":"local error: tls: bad record MAC","param":null,"type":"server_error"}}`,
			)
		case 3:
			testkit.WriteJSON(w, http.StatusTooManyRequests, `{"error":{"message":"slow down","type":"rate_limit_error","code":"rate_limit"}}`)
		}
	})
	cfg := providers.ModelConfig{Provider: providers.ProviderOpenAI, Protocol: providers.ProtocolOpenAIResponses, Model: "m", BaseURL: srv.URL(), HTTPClient: srv.Server.Client()}
	m := testkit.Must(NewAdapter().New(context.Background(), cfg))(t)
	_, merged := testkit.DrainStream(t, testkit.Must(m.Stream(context.Background(), []*agentschema.Message{agentschema.UserMessage("hello")}))(t))
	var items []any
	matched, err := providers.DecodeContinuation(merged.Extra, cfg, &items)
	if err != nil || !matched || len(items) != 3 || merged.Content != "Hello" || merged.ReasoningContent != "think " ||
		len(merged.ToolCalls) != 1 || merged.ToolCalls[0].Function.Arguments != `{"q":"x"}` ||
		merged.ResponseMeta.FinishReason != "tool_calls" || merged.ResponseMeta.Usage.TotalTokens != 14 ||
		merged.Extra[ExtraKeyRequestID] != "req-stream" {
		t.Fatalf("unexpected stream merge: %#v items=%#v", merged, items)
	}

	sr2, _ := m.Stream(context.Background(), []*agentschema.Message{agentschema.UserMessage("hello")})
	_, metaMerged := testkit.DrainStream(t, sr2)
	if metaMerged.Content != "Hi" || metaMerged.ResponseMeta.FinishReason != "stop" || metaMerged.ResponseMeta.Usage.TotalTokens != 5 {
		t.Fatalf("unexpected metadata stream merge: %#v", metaMerged)
	}

	sr3, _ := m.Stream(context.Background(), []*agentschema.Message{agentschema.UserMessage("hello")})
	_, streamErr := testkit.DrainStreamErr(sr3)
	var apiErr *providers.APIError
	if !errors.As(streamErr, &apiErr) || !apiErr.Retryable() || apiErr.Kind != "server_error" || !strings.Contains(apiErr.Message, "bad record MAC") {
		t.Fatalf("unexpected stream error: %v", streamErr)
	}

	_, err = m.Generate(context.Background(), []*agentschema.Message{agentschema.UserMessage("hello")})
	apiErr = nil
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusTooManyRequests || !strings.Contains(apiErr.Error(), "rate_limit") {
		t.Fatalf("unexpected 429 error: %v", err)
	}
}

func TestRequestMessagesNativeUserAndToolImages(t *testing.T) {
	_, _, att := testkit.WriteTestPNG(t)
	userItems := testkit.Must(requestMessage(agentschema.UserMessageWithAttachments("inspect", []agentschema.Attachment{att}), providers.ModelConfig{}, 1))(t)
	userJSON := testkit.MustJSON(userItems)
	if !strings.Contains(userJSON, "# Attached files") || !strings.Contains(userJSON, "data:image/png;base64,"+testkit.TestPNGBase64) {
		t.Fatalf("native image request missing attachment content: %s", userJSON)
	}

	toolMsg := agentschema.ToolMessage(agentschema.TextToolResult("Image read."), "read-image")
	toolMsg.Attachments = []agentschema.Attachment{att}
	toolItems := testkit.Must(requestMessage(toolMsg, providers.ModelConfig{}, 1))(t)
	var actual []struct {
		Type   string
		CallID string `json:"call_id"`
		Output []struct {
			Type     string
			Text     string
			ImageURL string `json:"image_url"`
		}
	}
	encoded := testkit.MustJSON(toolItems)
	testkit.MustOK(t, json.Unmarshal([]byte(encoded), &actual))
	if len(actual) != 1 || actual[0].Type != "function_call_output" || actual[0].CallID != "read-image" || len(actual[0].Output) != 2 ||
		actual[0].Output[0].Text != "Image read." || actual[0].Output[1].Type != "input_image" || actual[0].Output[1].ImageURL != "data:image/png;base64,"+testkit.TestPNGBase64 {
		t.Fatalf("tool image payload changed: %s", encoded)
	}
}
