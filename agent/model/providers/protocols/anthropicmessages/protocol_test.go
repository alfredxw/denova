package anthropicmessages

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/alfredxw/denova/agent/internal/testkit"
	agentmodel "github.com/alfredxw/denova/agent/model"
	"github.com/alfredxw/denova/agent/model/providers"
	agentschema "github.com/alfredxw/denova/agent/schema"
	"github.com/anthropics/anthropic-sdk-go"
)

func mustAnthropicModel(t *testing.T, cfg providers.ModelConfig) *ChatModel {
	t.Helper()
	return &ChatModel{config: cfg, compatibility: testkit.Must(resolveCompatibility(cfg))(t), options: &agentmodel.Options{}}
}

func TestDeepSeekThinkingRequestAndSignedContinuationReplay(t *testing.T) {
	opts := testkit.Must(providers.EncodeProtocolOptions(Compatibility{
		ThinkingMode: ThinkingModeBudget, DefaultThinkingBudget: 8192,
		DefaultMaxOutputTokens: 65536, EffortMap: map[string]string{"medium": "high"},
	}))(t)
	cfg := providers.ModelConfig{
		Provider: "deepseek", Protocol: providers.ProtocolAnthropicMessages,
		BaseURL: "https://api.deepseek.com/anthropic", Model: "deepseek-v4-flash",
		ThinkingLevel: providers.ThinkingLevelXHigh, ProtocolOptions: opts,
	}
	params, _, err := mustAnthropicModel(t, cfg).request(
		[]*agentschema.Message{agentschema.SystemMessage("system"), agentschema.UserMessage("question")},
		agentmodel.WithTools([]*agentschema.ToolInfo{{Name: "lookup", Desc: "Lookup"}}),
		agentmodel.WithToolChoice(agentmodel.ToolChoiceForced, "lookup"),
	)
	testkit.MustOK(t, err)
	var req map[string]any
	testkit.MustOK(t, json.Unmarshal([]byte(testkit.MustJSON(params)), &req))
	if req["max_tokens"] != float64(65536) ||
		req["thinking"].(map[string]any)["type"] != "enabled" ||
		req["thinking"].(map[string]any)["budget_tokens"] != float64(8192) ||
		req["output_config"].(map[string]any)["effort"] != "xhigh" ||
		req["tool_choice"].(map[string]any)["type"] != "any" {
		t.Fatalf("unexpected request = %#v", req)
	}

	var resp anthropic.Message
	testkit.MustOK(t, json.Unmarshal([]byte(`{"id":"msg_1","type":"message","role":"assistant","model":"deepseek-v4-flash","content":[{"type":"thinking","thinking":"checked","signature":"signed-state"},{"type":"text","text":"answer"},{"type":"tool_use","id":"tool_1","name":"lookup","input":{"q":"x"}}],"stop_reason":"tool_use","usage":{"input_tokens":10,"output_tokens":5,"cache_read_input_tokens":3}}`), &resp))
	msg := testkit.Must(responseMessage(&resp, nil, cfg))(t)
	if msg.Content != "answer" || msg.ReasoningContent != "checked" || len(msg.ToolCalls) != 1 || msg.ResponseMeta.Usage.PromptTokens != 13 {
		t.Fatalf("message = %#v", msg)
	}
	if replayed := testkit.Must(assistantBlocks(msg, cfg))(t); !strings.Contains(testkit.MustJSON(replayed), `"signature":"signed-state"`) {
		t.Fatalf("signed thinking was not replayed: %s", testkit.MustJSON(replayed))
	}
	msg.ToolCalls[0].Function.Arguments = `{}`
	if got := testkit.MustJSON(testkit.Must(assistantBlocks(msg, cfg))(t)); !strings.Contains(got, `"signature":"signed-state"`) || strings.Contains(got, `"q":"x"`) {
		t.Fatalf("canonical tool input did not replace continuation input: %s", got)
	}
}

func TestGenerateUsesMessagesStreamingEndpointWithoutSDKTimeout(t *testing.T) {
	srv := testkit.NewProtocolServer(t, func(_ int, w http.ResponseWriter, _ *http.Request, req testkit.CapturedRequest) {
		if req.Path != "/v1/messages" || req.Header.Get("X-Api-Key") != "secret" || req.Header.Get("X-Custom") != "custom" || req.Header.Get("X-Session-Id") != "conversation-123" {
			t.Errorf("unexpected request path=%q headers=%#v", req.Path, req.Header)
		}
		w.Header().Set("Request-Id", "req-anthropic")
		testkit.WriteSSE(w,
			testkit.SSEEvent{Event: "message_start", Data: `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"test-model","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":1,"output_tokens":0}}}`},
			testkit.SSEEvent{Event: "content_block_start", Data: `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`},
			testkit.SSEEvent{Event: "content_block_delta", Data: `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"OK"}}`},
			testkit.SSEEvent{Event: "content_block_stop", Data: `{"type":"content_block_stop","index":0}`},
			testkit.SSEEvent{Event: "message_delta", Data: `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":1}}`},
			testkit.SSEEvent{Event: "message_stop", Data: `{"type":"message_stop"}`},
		)
	})
	model := testkit.Must(NewAdapter().New(context.Background(), providers.ModelConfig{
		Provider: "anthropic-test", Protocol: providers.ProtocolAnthropicMessages,
		BaseURL: srv.URL(), Model: "test-model", APIKey: "secret",
		Headers: map[string]string{"X-Custom": "custom"}, HTTPClient: srv.Server.Client(),
		SessionKeyMapping: &providers.SessionKeyMapping{Location: providers.SessionKeyLocationHeader, Name: "X-Session-Id"},
	}))(t)
	msg := testkit.Must(model.Generate(context.Background(), []*agentschema.Message{agentschema.UserMessage("ping")}, agentmodel.WithSessionKey("conversation-123")))(t)
	if msg.Content != "OK" || msg.ResponseMeta == nil || msg.ResponseMeta.FinishReason != "end_turn" {
		t.Fatalf("message = %#v", msg)
	}
	body := srv.Requests()[0].DecodeJSON(t)
	if body["model"] != "test-model" || body["stream"] != true {
		t.Fatalf("request = %#v", body)
	}
}

func TestPromptCacheBreakpointsToolMergeAndCacheWriteUsage(t *testing.T) {
	cfg := providers.ModelConfig{Provider: "anthropic", Protocol: providers.ProtocolAnthropicMessages, BaseURL: "https://api.anthropic.com", Model: "claude-sonnet-4-6"}
	input := []*agentschema.Message{
		agentschema.SystemMessage("system prompt"),
		agentschema.UserMessage("lore index"),
		agentschema.UserMessage("turn 1 user"),
		agentschema.AssistantMessage("turn 1 reply", nil),
		agentschema.UserMessage("turn 2 active user"),
		agentschema.AssistantMessage("checking", []agentschema.ToolCall{
			testkit.MakeToolCall("call-1", "read", `{"path":"a.md"}`),
			testkit.MakeToolCall("call-2", "read", `{"path":"b.md"}`),
		}),
		agentschema.ToolMessage(agentschema.TextToolResult("content a"), "call-1"),
		agentschema.ToolMessage(agentschema.TextToolResult("content b"), "call-2"),
	}
	params, _, err := mustAnthropicModel(t, cfg).request(
		input,
		agentmodel.WithTools([]*agentschema.ToolInfo{{Name: "read", Desc: "Read file"}, {Name: "edit", Desc: "Edit file"}}),
		agentmodel.WithCachePrefixMessages(4),
	)
	testkit.MustOK(t, err)
	encoded := testkit.MustJSON(params)
	var payload struct {
		Tools    []struct{ Name string; CacheControl json.RawMessage `json:"cache_control"` }
		System   []struct{ Text string; CacheControl json.RawMessage `json:"cache_control"` }
		Messages []struct {
			Role    string
			Content []struct {
				Type         string
				ToolUseID    string          `json:"tool_use_id"`
				CacheControl json.RawMessage `json:"cache_control"`
			}
		}
	}
	testkit.MustOK(t, json.Unmarshal([]byte(encoded), &payload))
	// Parallel tool results merge into 1 user message (6 messages total); exactly 4 ephemeral breakpoints.
	if len(payload.Messages) != 6 || payload.Messages[5].Role != "user" || len(payload.Messages[5].Content) != 2 ||
		payload.Messages[5].Content[0].ToolUseID != "call-1" || payload.Messages[5].Content[1].ToolUseID != "call-2" {
		t.Fatalf("parallel tool results were not merged: %s", encoded)
	}
	if len(payload.Tools[0].CacheControl) != 0 || !strings.Contains(string(payload.Tools[1].CacheControl), `"ephemeral"`) ||
		!strings.Contains(string(payload.System[0].CacheControl), `"ephemeral"`) ||
		!strings.Contains(string(payload.Messages[2].Content[0].CacheControl), `"ephemeral"`) ||
		len(payload.Messages[5].Content[0].CacheControl) != 0 || !strings.Contains(string(payload.Messages[5].Content[1].CacheControl), `"ephemeral"`) {
		t.Fatalf("unexpected 4-breakpoint layout: %s", encoded)
	}
	for _, idx := range []int{0, 1, 3, 4} {
		for _, block := range payload.Messages[idx].Content {
			if len(block.CacheControl) != 0 {
				t.Fatalf("unexpected breakpoint at messages[%d]: %s", idx, encoded)
			}
		}
	}

	// Disabled prompt cache mode emits zero cache_control markers.
	disabledOpts, _ := providers.EncodeProtocolOptions(Compatibility{PromptCacheMode: PromptCacheModeDisabled})
	disabledParams, _, err := mustAnthropicModel(t, providers.ModelConfig{ProtocolOptions: disabledOpts}).request(input, agentmodel.WithTools([]*agentschema.ToolInfo{{Name: "read"}}), agentmodel.WithCachePrefixMessages(4))
	testkit.MustOK(t, err)
	if strings.Contains(testkit.MustJSON(disabledParams), "cache_control") {
		t.Fatalf("disabled prompt cache mode emitted cache_control")
	}

	// responseUsage preserves cache_creation_input_tokens as CacheWriteTokens.
	var resp anthropic.Message
	_ = json.Unmarshal([]byte(`{"id":"msg_cache","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":100,"cache_creation_input_tokens":2000,"cache_read_input_tokens":8000,"output_tokens":50}}`), &resp)
	u := testkit.Must(responseMessage(&resp, nil, cfg))(t).ResponseMeta.Usage
	if u.PromptTokens != 10100 || u.PromptTokenDetails.CachedTokens != 8000 || u.PromptTokenDetails.CacheWriteTokens != 2000 || u.CompletionTokens != 50 || u.TotalTokens != 10150 {
		t.Fatalf("unexpected parsed usage = %#v", u)
	}
}

func TestAnthropicMergesUserAfterToolResultAndGuardsEmptyContinuation(t *testing.T) {
	cfg := providers.ModelConfig{Provider: providers.ProviderAnthropic, Protocol: providers.ProtocolAnthropicMessages, Model: "claude-sonnet-4-6"}
	params, _, err := mustAnthropicModel(t, cfg).request([]*agentschema.Message{
		agentschema.UserMessage("turn 1"),
		agentschema.AssistantMessage("The gate opens.", []agentschema.ToolCall{testkit.MakeToolCall("call-submit", "submit_interactive_turn", `{}`)}),
		agentschema.ToolMessage(agentschema.TextToolResult(`{"ready":true}`), "call-submit"),
		agentschema.UserMessage("turn 2"),
	}, agentmodel.WithCachePrefixMessages(3))
	testkit.MustOK(t, err)
	encoded := testkit.MustJSON(params)
	var payload struct {
		Messages []struct {
			Role    string
			Content []struct {
				Type         string
				Text         string
				CacheControl json.RawMessage `json:"cache_control"`
			}
		}
	}
	_ = json.Unmarshal([]byte(encoded), &payload)
	if len(payload.Messages) != 3 || len(payload.Messages[2].Content) != 2 ||
		payload.Messages[2].Content[0].Type != "tool_result" || payload.Messages[2].Content[1].Text != "turn 2" ||
		!strings.Contains(string(payload.Messages[2].Content[0].CacheControl), `"ephemeral"`) ||
		!strings.Contains(string(payload.Messages[2].Content[1].CacheControl), `"ephemeral"`) {
		t.Fatalf("unexpected merged user turn with block-level breakpoints: %s", encoded)
	}

	toolOnlyCont := testkit.Must(providers.NewContinuation(cfg, []json.RawMessage{
		json.RawMessage(`{"type":"tool_use","id":"call-1","name":"submit_interactive_turn","input":{}}`),
	}))(t)
	withText := agentschema.AssistantMessage("Recovered prose.", nil)
	withText.Extra = map[string]any{providers.ExtraKeyContinuation: toolOnlyCont}
	emptyMsg := agentschema.AssistantMessage("", nil)
	emptyMsg.Extra = map[string]any{providers.ExtraKeyContinuation: toolOnlyCont}
	_, msgs, _, err := requestMessages([]*agentschema.Message{agentschema.UserMessage("u1"), withText, agentschema.UserMessage("u2"), emptyMsg}, cfg, 0)
	testkit.MustOK(t, err)
	if len(msgs) != 3 || len(msgs[1].Content) != 1 || msgs[1].Content[0].OfText == nil || msgs[1].Content[0].OfText.Text != "Recovered prose." {
		t.Fatalf("expected fallback text & skipped empty message, got %#v", msgs)
	}
}

func TestRequestMessagesNativeUserAndToolImages(t *testing.T) {
	_, _, att := testkit.WriteTestPNG(t)
	_, userMsgs, _, err := requestMessages([]*agentschema.Message{agentschema.UserMessageWithAttachments("inspect", []agentschema.Attachment{att})}, providers.ModelConfig{}, 0)
	testkit.MustOK(t, err)
	userJSON := testkit.MustJSON(userMsgs)
	if !strings.Contains(userJSON, "# Attached files") || !strings.Contains(userJSON, `"media_type":"image/png"`) || !strings.Contains(userJSON, `"data":"`+testkit.TestPNGBase64+`"`) {
		t.Fatalf("native image request missing attachment content: %s", userJSON)
	}

	toolMsg := agentschema.ToolMessage(agentschema.TextToolResult("Image read."), "read-image")
	toolMsg.Attachments = []agentschema.Attachment{att}
	_, toolItems, _, err := requestMessages([]*agentschema.Message{toolMsg}, providers.ModelConfig{}, 0)
	testkit.MustOK(t, err)
	var actual []struct {
		Role    string
		Content []struct {
			Type      string
			ToolUseID string `json:"tool_use_id"`
			Content   []struct {
				Type   string
				Text   string
				Source struct {
					Type      string
					MediaType string `json:"media_type"`
					Data      string
				}
			}
		}
	}
	encoded := testkit.MustJSON(toolItems)
	testkit.MustOK(t, json.Unmarshal([]byte(encoded), &actual))
	if len(actual) != 1 || actual[0].Role != "user" || len(actual[0].Content) != 1 || actual[0].Content[0].Type != "tool_result" || actual[0].Content[0].ToolUseID != "read-image" || len(actual[0].Content[0].Content) != 2 {
		t.Fatalf("tool image was lost or detached: %s", encoded)
	}
	parts := actual[0].Content[0].Content
	if parts[0].Text != "Image read." || parts[1].Type != "image" || parts[1].Source.Type != "base64" || parts[1].Source.MediaType != "image/png" || parts[1].Source.Data != testkit.TestPNGBase64 {
		t.Fatalf("tool image payload changed: %s", encoded)
	}
}
