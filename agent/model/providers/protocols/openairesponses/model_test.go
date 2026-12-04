package openairesponses

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	agentmodel "github.com/alfredxw/denova/agent/model"
	"github.com/alfredxw/denova/agent/model/providers"
	agentschema "github.com/alfredxw/denova/agent/schema"
	"github.com/openai/openai-go/v3/responses"
	"github.com/openai/openai-go/v3/shared"
)

func TestApplyThinkingLevelCoversOpenAIResponsesEfforts(t *testing.T) {
	compatibility, err := resolveCompatibility(providers.ModelConfig{ProtocolOptions: mustProtocolOptions(t, Compatibility{
		ReasoningContext: ReasoningContextAllTurns,
		ReasoningSummary: ReasoningSummaryAuto,
	})})
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		level       providers.ThinkingLevel
		wantEffort  shared.ReasoningEffort
		wantSummary shared.ReasoningSummary
	}{
		{level: providers.ThinkingLevelDefault},
		{level: providers.ThinkingLevelOff, wantEffort: shared.ReasoningEffortNone},
		{level: providers.ThinkingLevelLow, wantEffort: shared.ReasoningEffortLow, wantSummary: shared.ReasoningSummaryAuto},
		{level: providers.ThinkingLevelMedium, wantEffort: shared.ReasoningEffortMedium, wantSummary: shared.ReasoningSummaryAuto},
		{level: providers.ThinkingLevelHigh, wantEffort: shared.ReasoningEffortHigh, wantSummary: shared.ReasoningSummaryAuto},
		{level: providers.ThinkingLevelXHigh, wantEffort: shared.ReasoningEffortXhigh, wantSummary: shared.ReasoningSummaryAuto},
		{level: providers.ThinkingLevelMax, wantEffort: shared.ReasoningEffortMax, wantSummary: shared.ReasoningSummaryAuto},
	}
	for _, test := range tests {
		t.Run(string(test.level), func(t *testing.T) {
			params := responses.ResponseNewParams{}
			applyThinkingLevel(&params, compatibility, test.level)
			if params.Reasoning.Context != shared.ReasoningContextAllTurns ||
				params.Reasoning.Effort != test.wantEffort || params.Reasoning.Summary != test.wantSummary {
				t.Fatalf("reasoning = %#v, want context %q effort %q summary %q", params.Reasoning, shared.ReasoningContextAllTurns, test.wantEffort, test.wantSummary)
			}
		})
	}
}

func TestThinkingOffToolContinuationPreservesAssistantOutput(t *testing.T) {
	modelConfig := providers.ModelConfig{
		Provider:      providers.ProviderDeepSeek,
		Protocol:      providers.ProtocolOpenAIResponses,
		APIKey:        "secret",
		Model:         "deepseek-v4-flash",
		BaseURL:       "https://api.deepseek.com",
		ThinkingLevel: providers.ThinkingLevelOff,
		ProtocolOptions: mustProtocolOptions(t, Compatibility{
			ReasoningSummary: ReasoningSummaryAuto,
		}),
	}
	continuation, err := providers.NewContinuation(modelConfig, []json.RawMessage{
		json.RawMessage(`{"id":"message_off","type":"message","status":"completed","role":"assistant","phase":"commentary","content":[{"type":"output_text","text":"loading context","annotations":[],"logprobs":[]}]}`),
		json.RawMessage(`{"id":"function_off","type":"function_call","call_id":"call_off","name":"read","arguments":"{\"path\":\"progress.md\"}","status":"completed"}`),
	})
	if err != nil {
		t.Fatalf("new continuation: %v", err)
	}
	assistant := agentschema.AssistantMessage("loading context", []agentschema.ToolCall{{
		ID: "call_off", Type: "function",
		Function: agentschema.FunctionCall{Name: "read", Arguments: `{"path":"progress.md"}`},
	}})
	assistant.Extra = map[string]any{providers.ExtraKeyContinuation: continuation}

	created, err := NewAdapter().New(context.Background(), modelConfig)
	if err != nil {
		t.Fatalf("new model: %v", err)
	}
	model := created.(*ChatModel)
	params, _, err := model.request([]*agentschema.Message{
		assistant,
		agentschema.ToolMessage(agentschema.TextToolResult("context loaded"), "call_off", agentschema.WithToolName("read")),
	})
	if err != nil {
		t.Fatalf("build continuation request: %v", err)
	}
	data, err := json.Marshal(params)
	if err != nil {
		t.Fatalf("marshal continuation request: %v", err)
	}
	var request map[string]any
	if err := json.Unmarshal(data, &request); err != nil {
		t.Fatalf("decode continuation request: %v", err)
	}

	reasoning, _ := request["reasoning"].(map[string]any)
	if reasoning["effort"] != "none" || reasoning["summary"] != nil {
		t.Fatalf("thinking-off reasoning = %#v", reasoning)
	}
	input, _ := request["input"].([]any)
	if len(input) != 3 {
		t.Fatalf("continuation input = %#v", request["input"])
	}
	replayedMessage := input[0].(map[string]any)
	replayedContent, _ := replayedMessage["content"].([]any)
	if len(replayedContent) != 1 || replayedContent[0].(map[string]any)["text"] != "loading context" {
		t.Fatalf("assistant output content was not replayed: %#v", replayedMessage)
	}
	if replayedMessage["id"] != "message_off" || replayedMessage["phase"] != "commentary" {
		t.Fatalf("assistant output identity was not replayed: %#v", replayedMessage)
	}
	if input[1].(map[string]any)["type"] != "function_call" || input[2].(map[string]any)["type"] != "function_call_output" {
		t.Fatalf("tool continuation order changed: %#v", input)
	}
}

func TestContinuationDoesNotReplayToolCallRemovedByContextNormalization(t *testing.T) {
	modelConfig := providers.ModelConfig{
		Provider: providers.ProviderDeepSeek,
		Protocol: providers.ProtocolOpenAIResponses,
		Model:    "deepseek-v4-flash",
	}
	continuation, err := providers.NewContinuation(modelConfig, []json.RawMessage{
		json.RawMessage(`{"id":"message_invalid","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"working","annotations":[],"logprobs":[]}]}`),
		json.RawMessage(`{"id":"function_invalid","type":"function_call","call_id":"call_invalid","name":"write_lore_items","arguments":"{\"items\":" ,"status":"completed"}`),
	})
	if err != nil {
		t.Fatalf("new continuation: %v", err)
	}
	// The provider-neutral normalizer atomically removes a malformed call and
	// its synthetic error result. The raw continuation must not reintroduce the
	// removed call without its result on the next Responses request.
	assistant := agentschema.AssistantMessage("working", nil)
	assistant.Extra = map[string]any{providers.ExtraKeyContinuation: continuation}

	items, err := requestInput([]*agentschema.Message{assistant}, modelConfig)
	if err != nil {
		t.Fatalf("build normalized continuation input: %v", err)
	}
	data, err := json.Marshal(items)
	if err != nil {
		t.Fatalf("marshal normalized continuation input: %v", err)
	}
	var input []map[string]any
	if err := json.Unmarshal(data, &input); err != nil {
		t.Fatalf("decode normalized continuation input: %v", err)
	}
	if len(input) != 1 || input[0]["type"] != "message" || input[0]["id"] != "message_invalid" {
		t.Fatalf("removed tool call was replayed from raw continuation: %#v", input)
	}
}

func TestContinuationUsesCanonicalToolCallArguments(t *testing.T) {
	modelConfig := providers.ModelConfig{
		Provider: providers.ProviderDeepSeek,
		Protocol: providers.ProtocolOpenAIResponses,
		Model:    "deepseek-v4-flash",
	}
	continuation, err := providers.NewContinuation(modelConfig, []json.RawMessage{
		json.RawMessage(`{"id":"function_invalid","type":"function_call","call_id":"call_invalid","name":"write_lore_items","arguments":"{\"items\":" ,"status":"completed"}`),
	})
	if err != nil {
		t.Fatalf("new continuation: %v", err)
	}
	assistant := agentschema.AssistantMessage("", []agentschema.ToolCall{{
		ID: "call_invalid", Type: "function",
		Function: agentschema.FunctionCall{Name: "write_lore_items", Arguments: `{}`},
	}})
	assistant.Extra = map[string]any{providers.ExtraKeyContinuation: continuation}

	items, err := requestInput([]*agentschema.Message{assistant}, modelConfig)
	if err != nil {
		t.Fatalf("build canonical continuation input: %v", err)
	}
	data, err := json.Marshal(items)
	if err != nil {
		t.Fatal(err)
	}
	var input []map[string]any
	if err := json.Unmarshal(data, &input); err != nil {
		t.Fatal(err)
	}
	if len(input) != 1 || input[0]["arguments"] != `{}` || input[0]["call_id"] != "call_invalid" {
		t.Fatalf("canonical tool call was not projected into continuation: %#v", input)
	}
}

func mustProtocolOptions(t *testing.T, compatibility Compatibility) json.RawMessage {
	t.Helper()
	options, err := providers.EncodeProtocolOptions(compatibility)
	if err != nil {
		t.Fatal(err)
	}
	return options
}

func TestGenerateMapsSessionKeyToResponsesBody(t *testing.T) {
	requestBody := make(chan []byte, 1)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		body, _ := io.ReadAll(request.Body)
		requestBody <- body
		writer.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(writer, `{
  "id":"resp_session","object":"response","created_at":1700000000,"status":"completed","model":"test-model",
  "output":[{"id":"message_session","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"ok","annotations":[],"logprobs":[]}]}],
  "usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}
}`)
	}))
	defer server.Close()

	model, err := NewAdapter().New(context.Background(), providers.ModelConfig{
		Provider: providers.ProviderOpenAI, Protocol: providers.ProtocolOpenAIResponses,
		BaseURL: server.URL + "/v1", Model: "test-model", HTTPClient: server.Client(),
		SessionKeyMapping: &providers.SessionKeyMapping{
			Location: providers.SessionKeyLocationBody, Name: "prompt_cache_key",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := model.Generate(
		context.Background(), []*agentschema.Message{agentschema.UserMessage("ping")}, agentmodel.WithSessionKey("conversation-123"),
	); err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(<-requestBody, &body); err != nil {
		t.Fatal(err)
	}
	if body["prompt_cache_key"] != "conversation-123" {
		t.Fatalf("prompt_cache_key = %#v; body=%#v", body["prompt_cache_key"], body)
	}
}

func TestGenerateMapsRequestResponseAndReplaysOutputItems(t *testing.T) {
	requests := make(chan []byte, 2)
	var callCount atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/v1/responses" {
			t.Errorf("request path = %q", request.URL.Path)
		}
		if got := request.Header.Get("Authorization"); got != "Bearer secret" {
			t.Errorf("authorization = %q", got)
		}
		body, err := io.ReadAll(request.Body)
		if err != nil {
			t.Errorf("read request: %v", err)
		}
		requests <- body
		writer.Header().Set("Content-Type", "application/json")
		writer.Header().Set("X-Request-ID", fmt.Sprintf("req-%d", callCount.Load()+1))
		if callCount.Add(1) == 1 {
			_, _ = io.WriteString(writer, `{
  "id":"resp_1","object":"response","created_at":1700000000,"status":"completed","model":"provider-model",
  "output":[
    {"id":"reason_1","type":"reasoning","summary":[{"type":"summary_text","text":"checked facts"}],"content":[],"encrypted_content":"encrypted-state","status":"completed"},
    {"id":"message_1","type":"message","status":"completed","role":"assistant","phase":"commentary","content":[{"type":"output_text","text":"answer","annotations":[],"logprobs":[]}]},
    {"id":"function_1","type":"function_call","call_id":"call_new","name":"lookup","arguments":"{\"q\":\"new\"}","status":"completed"}
  ],
  "usage":{"input_tokens":11,"input_tokens_details":{"cached_tokens":5},"output_tokens":7,"output_tokens_details":{"reasoning_tokens":3},"total_tokens":18}
}`)
			return
		}
		_, _ = io.WriteString(writer, `{
  "id":"resp_2","object":"response","created_at":1700000001,"status":"completed","model":"provider-model",
  "output":[{"id":"message_2","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"done","annotations":[],"logprobs":[]}]}],
  "usage":{"input_tokens":20,"input_tokens_details":{"cached_tokens":10},"output_tokens":2,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":22}
}`)
	}))
	defer server.Close()

	temperature := float32(0.25)
	configuredMaxTokens := 321
	modelConfig := providers.ModelConfig{
		Provider:        providers.ProviderOpenAI,
		Protocol:        providers.ProtocolOpenAIResponses,
		APIKey:          "secret",
		Model:           "test-model",
		BaseURL:         server.URL + "/v1",
		HTTPClient:      server.Client(),
		Temperature:     &temperature,
		MaxOutputTokens: &configuredMaxTokens,
		ThinkingLevel:   providers.ThinkingLevelHigh,
		OutputFormat:    &providers.OutputFormat{Type: providers.OutputFormatJSONObject},
		ProtocolOptions: mustProtocolOptions(t, Compatibility{
			Store:                     StoreModeFalse,
			IncludeEncryptedReasoning: true,
			ReasoningContext:          ReasoningContextAllTurns,
			ReasoningSummary:          ReasoningSummaryAuto,
		}),
	}
	model, err := NewAdapter().New(context.Background(), modelConfig)
	if err != nil {
		t.Fatalf("new model: %v", err)
	}
	bound, err := model.WithTools([]*agentschema.ToolInfo{{
		Name: "lookup",
		Desc: "Lookup",
		ParamsOneOf: agentschema.NewParamsOneOfByParams(map[string]*agentschema.ParameterInfo{
			"z": {Type: agentschema.Integer, Required: true},
			"a": {Type: agentschema.String, Required: true},
		}),
	}})
	if err != nil {
		t.Fatalf("bind tools: %v", err)
	}

	first, err := bound.Generate(context.Background(), []*agentschema.Message{
		agentschema.SystemMessage("sys"),
		agentschema.UserMessage("hello"),
	}, agentmodel.WithMaxTokens(99), agentmodel.WithToolChoice(agentmodel.ToolChoiceAllowed, "lookup"))
	if err != nil {
		t.Fatalf("first generate: %v", err)
	}
	if first.Content != "answer" || first.ReasoningContent != "checked facts" || len(first.ToolCalls) != 1 {
		t.Fatalf("first response = %#v", first)
	}
	if first.ToolCalls[0].ID != "call_new" || first.ToolCalls[0].Function.Arguments != `{"q":"new"}` {
		t.Fatalf("tool call = %#v", first.ToolCalls)
	}
	if first.ResponseMeta == nil || first.ResponseMeta.FinishReason != "tool_calls" || first.ResponseMeta.Usage == nil {
		t.Fatalf("response metadata = %#v", first.ResponseMeta)
	}
	wantUsage := &agentschema.TokenUsage{
		PromptTokens:       11,
		CompletionTokens:   7,
		TotalTokens:        18,
		PromptTokenDetails: agentschema.PromptTokenDetails{CachedTokens: 5},
		CompletionTokensDetails: agentschema.CompletionTokensDetails{
			ReasoningTokens: 3,
		},
	}
	if !reflect.DeepEqual(first.ResponseMeta.Usage, wantUsage) {
		t.Fatalf("usage = %#v, want %#v", first.ResponseMeta.Usage, wantUsage)
	}
	if first.Extra[ExtraKeyProvider] != string(providers.ProviderOpenAI) ||
		first.Extra[ExtraKeyProtocol] != string(providers.ProtocolOpenAIResponses) ||
		first.Extra[ExtraKeyRequestID] != "req-1" {
		t.Fatalf("response identity = %#v", first.Extra)
	}
	var outputItems []any
	matched, err := providers.DecodeContinuation(first.Extra, modelConfig, &outputItems)
	if err != nil || !matched || len(outputItems) != 3 {
		t.Fatalf("stored output items = %#v matched=%t err=%v", outputItems, matched, err)
	}

	second, err := bound.Generate(context.Background(), []*agentschema.Message{
		first,
		agentschema.ToolMessage(agentschema.TextToolResult(`{"ok":true}`), "call_new", agentschema.WithToolName("lookup")),
		agentschema.UserMessage("continue"),
	})
	if err != nil {
		t.Fatalf("second generate: %v", err)
	}
	if second.Content != "done" {
		t.Fatalf("second response = %#v", second)
	}

	var firstRequest map[string]any
	if err := json.Unmarshal(<-requests, &firstRequest); err != nil {
		t.Fatalf("decode first request: %v", err)
	}
	if firstRequest["model"] != "test-model" || firstRequest["store"] != false || firstRequest["max_output_tokens"] != float64(99) {
		t.Fatalf("first request config = %#v", firstRequest)
	}
	include, _ := firstRequest["include"].([]any)
	if len(include) != 1 || include[0] != "reasoning.encrypted_content" {
		t.Fatalf("include = %#v", firstRequest["include"])
	}
	reasoning, _ := firstRequest["reasoning"].(map[string]any)
	if reasoning["context"] != "all_turns" || reasoning["effort"] != "high" || reasoning["summary"] != "auto" {
		t.Fatalf("reasoning = %#v", reasoning)
	}
	textConfig, _ := firstRequest["text"].(map[string]any)
	format, _ := textConfig["format"].(map[string]any)
	if format["type"] != "json_object" {
		t.Fatalf("text format = %#v", textConfig)
	}
	tools, _ := firstRequest["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("tools = %#v", firstRequest["tools"])
	}
	tool := tools[0].(map[string]any)
	if tool["type"] != "function" || tool["name"] != "lookup" || tool["description"] != "Lookup" {
		t.Fatalf("tool = %#v", tool)
	}
	parameters := tool["parameters"].(map[string]any)
	if !reflect.DeepEqual(parameters["required"], []any{"a", "z"}) {
		t.Fatalf("required parameters = %#v", parameters["required"])
	}

	var secondRequest map[string]any
	if err := json.Unmarshal(<-requests, &secondRequest); err != nil {
		t.Fatalf("decode second request: %v", err)
	}
	input := secondRequest["input"].([]any)
	if len(input) != 5 {
		t.Fatalf("replayed input length = %d: %#v", len(input), input)
	}
	wantTypes := []string{"reasoning", "message", "function_call", "function_call_output"}
	for index, want := range wantTypes {
		item := input[index].(map[string]any)
		if item["type"] != want {
			t.Fatalf("input[%d] type = %#v, want %q", index, item["type"], want)
		}
	}
	if input[4].(map[string]any)["role"] != "user" {
		t.Fatalf("last input is not the next user message: %#v", input[4])
	}
	if input[0].(map[string]any)["encrypted_content"] != "encrypted-state" {
		t.Fatalf("encrypted reasoning was not replayed: %#v", input[0])
	}
	replayedMessage := input[1].(map[string]any)
	replayedContent, _ := replayedMessage["content"].([]any)
	if len(replayedContent) != 1 || replayedContent[0].(map[string]any)["text"] != "answer" {
		t.Fatalf("assistant output content was not replayed: %#v", replayedMessage)
	}
	if replayedMessage["id"] != "message_1" || replayedMessage["status"] != "completed" || replayedMessage["phase"] != "commentary" {
		t.Fatalf("assistant output identity was not replayed: %#v", replayedMessage)
	}
	replayedCall := input[2].(map[string]any)
	if replayedCall["id"] != "function_1" || replayedCall["status"] != "completed" {
		t.Fatalf("function call identity was not replayed: %#v", replayedCall)
	}
	if input[3].(map[string]any)["output"] != `{"ok":true}` {
		t.Fatalf("tool output changed type or content: %#v", input[3])
	}
}

func TestStreamMapsReasoningTextToolCallsAndUsage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "text/event-stream")
		writer.Header().Set("X-Request-ID", "req-stream")
		flusher := writer.(http.Flusher)
		frames := []string{
			`{"type":"response.created","sequence_number":0,"response":{"id":"resp_stream","object":"response","created_at":2,"status":"in_progress","model":"stream-model","output":[]}}`,
			`{"type":"response.reasoning_summary_text.delta","sequence_number":1,"item_id":"reason_1","output_index":0,"summary_index":0,"delta":"think "}`,
			`{"type":"response.output_item.added","sequence_number":2,"output_index":1,"item":{"id":"function_item","type":"function_call","call_id":"call_1","name":"lookup","arguments":"","status":"in_progress"}}`,
			`{"type":"response.function_call_arguments.delta","sequence_number":3,"item_id":"function_item","output_index":1,"delta":"{\"q\":\""}`,
			`{"type":"response.function_call_arguments.delta","sequence_number":4,"item_id":"function_item","output_index":1,"delta":"x\"}"}`,
			`{"type":"response.output_item.added","sequence_number":5,"output_index":2,"item":{"id":"message_item","type":"message","status":"in_progress","role":"assistant","content":[]}}`,
			`{"type":"response.output_text.delta","sequence_number":6,"item_id":"message_item","output_index":2,"content_index":0,"delta":"Hel","logprobs":[]}`,
			`{"type":"response.output_text.delta","sequence_number":7,"item_id":"message_item","output_index":2,"content_index":0,"delta":"lo","logprobs":[]}`,
			`{"type":"response.completed","sequence_number":8,"response":{"id":"resp_stream","object":"response","created_at":2,"status":"completed","model":"stream-model","output":[{"id":"reason_1","type":"reasoning","summary":[{"type":"summary_text","text":"think "}],"content":[],"encrypted_content":"enc","status":"completed"},{"id":"function_item","type":"function_call","call_id":"call_1","name":"lookup","arguments":"{\"q\":\"x\"}","status":"completed"},{"id":"message_item","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"Hello","annotations":[],"logprobs":[]}]}],"usage":{"input_tokens":8,"input_tokens_details":{"cached_tokens":4},"output_tokens":6,"output_tokens_details":{"reasoning_tokens":2},"total_tokens":14}}}`,
		}
		for _, frame := range frames {
			_, _ = fmt.Fprintf(writer, "data: %s\n\n", frame)
			flusher.Flush()
		}
	}))
	defer server.Close()

	modelConfig := providers.ModelConfig{
		Provider:   providers.ProviderOpenAI,
		Protocol:   providers.ProtocolOpenAIResponses,
		Model:      "m",
		BaseURL:    server.URL,
		HTTPClient: server.Client(),
	}
	model, err := NewAdapter().New(context.Background(), modelConfig)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := model.Stream(context.Background(), []*agentschema.Message{agentschema.UserMessage("hello")})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	var chunks []*agentschema.Message
	for {
		chunk, receiveErr := stream.Recv()
		if errors.Is(receiveErr, io.EOF) {
			break
		}
		if receiveErr != nil {
			t.Fatalf("receive stream: %v", receiveErr)
		}
		chunks = append(chunks, chunk)
	}
	merged, err := agentschema.ConcatMessages(chunks)
	if err != nil {
		t.Fatalf("concat chunks: %v", err)
	}
	if merged.Content != "Hello" || merged.ReasoningContent != "think " {
		t.Fatalf("merged content = %q reasoning = %q", merged.Content, merged.ReasoningContent)
	}
	if len(merged.ToolCalls) != 1 || merged.ToolCalls[0].ID != "call_1" ||
		merged.ToolCalls[0].Function.Name != "lookup" || merged.ToolCalls[0].Function.Arguments != `{"q":"x"}` {
		t.Fatalf("merged tool calls = %#v", merged.ToolCalls)
	}
	if merged.ResponseMeta == nil || merged.ResponseMeta.FinishReason != "tool_calls" ||
		merged.ResponseMeta.Usage == nil || merged.ResponseMeta.Usage.TotalTokens != 14 ||
		merged.ResponseMeta.Usage.PromptTokenDetails.CachedTokens != 4 {
		t.Fatalf("merged response metadata = %#v", merged.ResponseMeta)
	}
	if merged.Extra[ExtraKeyRequestID] != "req-stream" || merged.Extra[ExtraKeyResponseID] != "resp_stream" {
		t.Fatalf("stream identity = %#v", merged.Extra)
	}
	var items []any
	matched, err := providers.DecodeContinuation(merged.Extra, modelConfig, &items)
	if err != nil || !matched || len(items) != 3 {
		t.Fatalf("stream output replay items = %#v matched=%t err=%v", items, matched, err)
	}
}

func TestStreamIgnoresProviderMetadataEvent(t *testing.T) {
	// The ChatGPT backend interleaves response.metadata (moderation results)
	// between content events; it carries no assistant content.
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "text/event-stream")
		flusher := writer.(http.Flusher)
		frames := []string{
			`{"type":"response.created","sequence_number":0,"response":{"id":"resp_metadata","object":"response","created_at":2,"status":"in_progress","model":"m","output":[]}}`,
			`{"type":"response.in_progress","sequence_number":1,"response":{"id":"resp_metadata","object":"response","created_at":2,"status":"in_progress","model":"m","output":[]}}`,
			`{"type":"response.output_item.added","sequence_number":2,"output_index":0,"item":{"id":"message_item","type":"message","status":"in_progress","role":"assistant","content":[]}}`,
			`{"type":"response.content_part.added","sequence_number":3,"content_index":0,"item_id":"message_item","output_index":0,"part":{"type":"output_text","annotations":[],"logprobs":[],"text":""}}`,
			`{"type":"response.output_text.delta","sequence_number":4,"item_id":"message_item","output_index":0,"content_index":0,"delta":"Hi","logprobs":[]}`,
			`{"type":"response.metadata","sequence_number":5,"response_id":"resp_metadata","metadata":{"openai_chatgpt_moderation_metadata":{"prompt":{"is_blocked":false}}}}`,
			`{"type":"response.output_text.done","sequence_number":6,"item_id":"message_item","output_index":0,"content_index":0,"text":"Hi","logprobs":[]}`,
			`{"type":"response.completed","sequence_number":7,"response":{"id":"resp_metadata","object":"response","created_at":2,"status":"completed","model":"m","output":[{"id":"message_item","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"Hi","annotations":[],"logprobs":[]}]}],"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}}`,
		}
		for _, frame := range frames {
			_, _ = fmt.Fprintf(writer, "data: %s\n\n", frame)
			flusher.Flush()
		}
	}))
	defer server.Close()

	model, err := NewAdapter().New(context.Background(), providers.ModelConfig{
		Provider: providers.ProviderOpenAI, Protocol: providers.ProtocolOpenAIResponses,
		Model: "m", BaseURL: server.URL, HTTPClient: server.Client(),
	})
	if err != nil {
		t.Fatalf("new model: %v", err)
	}
	stream, err := model.Stream(context.Background(), []*agentschema.Message{agentschema.UserMessage("hello")})
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	defer stream.Close()
	var chunks []*agentschema.Message
	for {
		chunk, receiveErr := stream.Recv()
		if errors.Is(receiveErr, io.EOF) {
			break
		}
		if receiveErr != nil {
			t.Fatalf("receive stream: %v", receiveErr)
		}
		chunks = append(chunks, chunk)
	}
	merged, err := agentschema.ConcatMessages(chunks)
	if err != nil {
		t.Fatalf("concat chunks: %v", err)
	}
	if merged.Content != "Hi" {
		t.Fatalf("merged content = %q", merged.Content)
	}
	if merged.ResponseMeta == nil || merged.ResponseMeta.FinishReason != "stop" ||
		merged.ResponseMeta.Usage == nil || merged.ResponseMeta.Usage.TotalTokens != 5 {
		t.Fatalf("merged response metadata = %#v", merged.ResponseMeta)
	}
}

func TestStreamEventErrorBecomesRetryableProviderError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "text/event-stream")
		flusher := writer.(http.Flusher)
		for _, frame := range []string{
			`{"type":"response.created","sequence_number":0,"response":{"id":"resp_stream","object":"response","created_at":2,"status":"in_progress","model":"m","output":[]}}`,
			`{"type":"response.output_text.delta","sequence_number":1,"item_id":"message_item","output_index":0,"content_index":0,"delta":"partial","logprobs":[]}`,
			`{"error":{"code":"internal_server_error","message":"local error: tls: bad record MAC","param":null,"type":"server_error"}}`,
		} {
			_, _ = fmt.Fprintf(writer, "data: %s\n\n", frame)
			flusher.Flush()
		}
	}))
	defer server.Close()

	model, err := NewAdapter().New(context.Background(), providers.ModelConfig{
		Provider: providers.ProviderOpenAI, Protocol: providers.ProtocolOpenAIResponses,
		Model: "m", BaseURL: server.URL, HTTPClient: server.Client(),
	})
	if err != nil {
		t.Fatalf("new model: %v", err)
	}
	stream, err := model.Stream(context.Background(), []*agentschema.Message{agentschema.UserMessage("hello")})
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	defer stream.Close()
	var streamErr error
	for {
		if _, receiveErr := stream.Recv(); receiveErr != nil {
			if !errors.Is(receiveErr, io.EOF) {
				streamErr = receiveErr
			}
			break
		}
	}
	var apiError *providers.APIError
	if !errors.As(streamErr, &apiError) {
		t.Fatalf("stream error = %T %v", streamErr, streamErr)
	}
	if !apiError.Retryable() || apiError.Kind != "server_error" || !strings.Contains(apiError.Message, "bad record MAC") {
		t.Fatalf("api error = %#v retryable=%t", apiError, apiError.Retryable())
	}
}

func TestGenerateReturnsProviderAPIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		writer.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(writer, `{"error":{"message":"slow down","type":"rate_limit_error","code":"rate_limit"}}`)
	}))
	defer server.Close()

	model, err := NewAdapter().New(context.Background(), providers.ModelConfig{
		Provider: providers.ProviderOpenAI, Protocol: providers.ProtocolOpenAIResponses,
		Model: "m", BaseURL: server.URL, HTTPClient: server.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = model.Generate(context.Background(), []*agentschema.Message{agentschema.UserMessage("hello")})
	var apiError *providers.APIError
	if !errors.As(err, &apiError) || apiError.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("error = %T %v", err, err)
	}
	if !strings.Contains(apiError.Error(), "rate_limit") {
		t.Fatalf("provider detail lost: %v", apiError)
	}
}

func TestReplayResponseOutputFallsBackToContentWhenFilteredEmpty(t *testing.T) {
	config := providers.ModelConfig{
		Provider: providers.ProviderOpenAI, Protocol: providers.ProtocolOpenAIResponses,
		Model: "gpt-5.6", BaseURL: "https://api.openai.com/v1",
	}
	toolOnlyCont, err := providers.NewContinuation(config, []json.RawMessage{
		json.RawMessage(`{"id":"fc_1","type":"function_call","call_id":"call-1","name":"submit_interactive_turn","arguments":"{}"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	message := agentschema.AssistantMessage("Recovered prose.", nil)
	message.Extra = map[string]any{providers.ExtraKeyContinuation: toolOnlyCont}
	items, err := requestInput([]*agentschema.Message{message}, config)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 {
		t.Fatalf("expected fallback assistant message item, got %d: %#v", len(items), items)
	}
	encoded, err := json.Marshal(items[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), "Recovered prose.") {
		t.Fatalf("fallback item missing text: %s", encoded)
	}
}
