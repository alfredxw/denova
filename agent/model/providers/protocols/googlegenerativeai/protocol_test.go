package googlegenerativeai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alfredxw/denova/agent/internal/testkit"
	agentmodel "github.com/alfredxw/denova/agent/model"
	"github.com/alfredxw/denova/agent/model/providers"
	agentschema "github.com/alfredxw/denova/agent/schema"
	"google.golang.org/genai"
)

func TestRequestMapsThinkingToolsAndSignedContinuation(t *testing.T) {
	opts := testkit.Must(providers.EncodeProtocolOptions(Compatibility{
		APIVersion: "v1beta", ThinkingMode: ThinkingModeLevel,
		ThinkingLevels: map[string]string{"xhigh": "HIGH"},
	}))(t)
	maxTokens := 123
	cfg := providers.ModelConfig{
		Provider: "google", Protocol: providers.ProtocolGoogleGenerativeAI,
		BaseURL: "https://generativelanguage.googleapis.com", Model: "gemini-test",
		ThinkingLevel: providers.ThinkingLevelXHigh, MaxOutputTokens: &maxTokens, ProtocolOptions: opts,
	}
	contents, genCfg, err := (&ChatModel{config: cfg, compatibility: testkit.Must(resolveCompatibility(cfg))(t), options: &agentmodel.Options{}}).request([]*agentschema.Message{
		agentschema.SystemMessage("system"),
		agentschema.UserMessage("question"),
		agentschema.AssistantMessage("", []agentschema.ToolCall{testkit.MakeToolCall("call_1", "lookup", `{"q":"x"}`)}),
		agentschema.ToolMessage(agentschema.TextToolResult("result"), "call_1", agentschema.WithToolName("lookup")),
	}, agentmodel.WithTools([]*agentschema.ToolInfo{{Name: "lookup"}}), agentmodel.WithToolChoice(agentmodel.ToolChoiceForced, "lookup"))
	testkit.MustOK(t, err)
	if len(contents) != 3 || genCfg.SystemInstruction == nil || genCfg.MaxOutputTokens != 123 ||
		genCfg.ThinkingConfig == nil || genCfg.ThinkingConfig.ThinkingLevel != genai.ThinkingLevelHigh || !genCfg.ThinkingConfig.IncludeThoughts ||
		genCfg.ToolConfig == nil || genCfg.ToolConfig.FunctionCallingConfig.Mode != genai.FunctionCallingConfigModeAny {
		t.Fatalf("unexpected request mapping: contents=%#v genCfg=%#v", contents, genCfg)
	}
	fr := contents[2].Parts[0].FunctionResponse
	if fr == nil || fr.ID != "call_1" || fr.Name != "lookup" || fr.Response["output"] != "result" {
		t.Fatalf("tool result = %#v", fr)
	}

	msg := testkit.Must(responseMessage(&genai.GenerateContentResponse{
		Candidates: []*genai.Candidate{{
			Index: 0, FinishReason: genai.FinishReasonStop,
			Content: &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{
				{Text: "thought", Thought: true, ThoughtSignature: []byte("signature")},
				{Text: "answer"},
				{FunctionCall: &genai.FunctionCall{ID: "call_2", Name: "lookup", Args: map[string]any{"q": "y"}}},
			}},
		}},
		UsageMetadata: &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 10, CandidatesTokenCount: 4, ThoughtsTokenCount: 2, TotalTokenCount: 16},
	}, cfg))(t)
	if msg.Content != "answer" || msg.ReasoningContent != "thought" || len(msg.ToolCalls) != 1 || msg.ResponseMeta.Usage.CompletionTokens != 6 {
		t.Fatalf("message = %#v", msg)
	}
	replayed, err := assistantParts(msg, cfg)
	if err != nil || len(replayed) != 3 || string(replayed[0].ThoughtSignature) != "signature" {
		t.Fatalf("signed continuation = %#v err=%v", replayed, err)
	}
}

func TestGenerateUsesNativeGeminiEndpointAndHeaders(t *testing.T) {
	srv := testkit.NewProtocolServer(t, func(_ int, w http.ResponseWriter, _ *http.Request, req testkit.CapturedRequest) {
		if req.Path != "/v1beta/models/gemini-test:generateContent" || req.Header.Get("X-Goog-Api-Key") != "secret" || req.Header.Get("X-Custom") != "custom" {
			t.Errorf("unexpected path=%q headers=%#v", req.Path, req.Header)
		}
		w.Header().Set("X-Goog-Request-Id", "req-google")
		testkit.WriteJSON(w, http.StatusOK, `{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"OK"}]}}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1,"totalTokenCount":2},"modelVersion":"gemini-test-001","responseId":"response-google"}`)
	})
	opts, _ := providers.EncodeProtocolOptions(Compatibility{APIVersion: "v1beta"})
	model := testkit.Must(NewAdapter().New(context.Background(), providers.ModelConfig{
		Provider: "google-test", Protocol: providers.ProtocolGoogleGenerativeAI,
		BaseURL: srv.URL(), Model: "gemini-test", APIKey: "secret",
		Headers: map[string]string{"X-Custom": "custom"}, HTTPClient: srv.Server.Client(), ProtocolOptions: opts,
	}))(t)
	msg := testkit.Must(model.Generate(context.Background(), []*agentschema.Message{agentschema.UserMessage("ping")}))(t)
	if msg.Content != "OK" || msg.ResponseMeta.FinishReason != "STOP" || msg.Extra[extraKeyResponseID] != "response-google" || msg.Extra[extraKeyRequestID] != "req-google" {
		t.Fatalf("message = %#v", msg)
	}
	if contents, _ := srv.Requests()[0].DecodeJSON(t)["contents"].([]any); len(contents) != 1 {
		t.Fatalf("unexpected request body = %s", srv.Requests()[0].Body)
	}
}

func TestStreamContinuationSignedPartsAndNonTerminalGuard(t *testing.T) {
	cfg := providers.ModelConfig{Provider: providers.ProviderGoogle, Protocol: providers.ProtocolGoogleGenerativeAI, Model: "gemini-test"}
	state := &streamState{}
	var chunks []*agentschema.Message
	for _, resp := range []*genai.GenerateContentResponse{
		{Candidates: []*genai.Candidate{{Content: &genai.Content{Parts: []*genai.Part{{Text: "think", Thought: true}}}}}},
		{Candidates: []*genai.Candidate{{Content: &genai.Content{Parts: []*genai.Part{{ThoughtSignature: []byte("thought-signature")}}}}}},
		{Candidates: []*genai.Candidate{{Content: &genai.Content{Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{Name: "lookup", Args: map[string]any{"q": "x"}}, ThoughtSignature: []byte("tool-signature")}}}, FinishReason: genai.FinishReasonStop}}},
		{UsageMetadata: &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 10, CandidatesTokenCount: 4, ThoughtsTokenCount: 2, TotalTokenCount: 16}},
	} {
		chunks = append(chunks, testkit.Must(state.convert(resp, cfg))(t)...)
	}
	msg := testkit.Must(agentschema.ConcatMessages(append(chunks, testkit.Must(state.finish(cfg))(t))))(t)
	if len(msg.ToolCalls) != 1 || msg.ToolCalls[0].ID == "" || msg.ResponseMeta.Usage.CompletionTokens != 6 {
		t.Fatalf("message = %#v", msg)
	}
	parts, err := assistantParts(msg, cfg)
	if err != nil || len(parts) != 2 || string(parts[0].ThoughtSignature) != "thought-signature" || string(parts[1].ThoughtSignature) != "tool-signature" || parts[1].FunctionCall.ID != msg.ToolCalls[0].ID {
		t.Fatalf("continuation = %#v err=%v", parts, err)
	}
	msg.ToolCalls = nil
	if parts, err = assistantParts(msg, cfg); err != nil || len(parts) != 1 {
		t.Fatalf("removed call was replayed: %#v err=%v", parts, err)
	}

	// Stream without terminal finish_reason must not commit continuation.
	partial := &streamState{parts: []*genai.Part{{Text: "partial"}}}
	_ = testkit.Must(partial.convert(&genai.GenerateContentResponse{Candidates: []*genai.Candidate{{FinishReason: genai.FinishReasonUnspecified}}}, providers.ModelConfig{}))(t)
	if got, err := partial.finish(providers.ModelConfig{}); err == nil || got != nil {
		t.Fatalf("partial stream committed: %#v err=%v", got, err)
	}

	// Signed non-text data parts (ExecutableCode) are preserved.
	codeState := &streamState{}
	for _, resp := range []*genai.GenerateContentResponse{
		{Candidates: []*genai.Candidate{{Content: &genai.Content{Parts: []*genai.Part{{Text: "running"}}}}}},
		{Candidates: []*genai.Candidate{{Content: &genai.Content{Parts: []*genai.Part{{ExecutableCode: &genai.ExecutableCode{Language: genai.LanguagePython, Code: "print(1)"}, ThoughtSignature: []byte("code-sig")}}}, FinishReason: genai.FinishReasonStop}}},
	} {
		_ = testkit.Must(codeState.convert(resp, cfg))(t)
	}
	if len(codeState.parts) != 2 || codeState.parts[1].ExecutableCode == nil || string(codeState.parts[1].ThoughtSignature) != "code-sig" {
		t.Fatalf("executableCode part dropped or altered: %#v", codeState.parts)
	}
}

func TestUserToolImagesParallelMergeAndEmptyContinuationGuard(t *testing.T) {
	_, data, att := testkit.WriteTestPNG(t)
	tool := agentschema.ToolMessage(agentschema.TextToolResult("pixels"), "one", agentschema.WithToolName("lookup"))
	tool.Attachments = []agentschema.Attachment{att}
	_, contents, err := requestContents([]*agentschema.Message{
		agentschema.UserMessageWithAttachments("inspect", []agentschema.Attachment{att}),
		agentschema.AssistantMessage("", []agentschema.ToolCall{testkit.MakeToolCall("one", "lookup", `{}`), testkit.MakeToolCall("two", "lookup", `{}`)}),
		tool,
		agentschema.ToolMessage(agentschema.TextToolResult("second"), "two", agentschema.WithToolName("lookup")),
	}, providers.ModelConfig{})
	testkit.MustOK(t, err)
	if len(contents) != 3 || len(contents[2].Parts) != 2 || !bytes.Equal(contents[0].Parts[1].InlineData.Data, data) || !bytes.Equal(contents[2].Parts[0].FunctionResponse.Parts[0].InlineData.Data, data) {
		t.Fatalf("parallel results or images invalid: %#v", contents)
	}

	cfg := providers.ModelConfig{Provider: providers.ProviderGoogle, Protocol: providers.ProtocolGoogleGenerativeAI, Model: "gemini-test"}
	toolOnlyCont, _ := providers.NewContinuation(cfg, []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: "call-1", Name: "submit_interactive_turn", Args: map[string]any{}}}})
	withText := agentschema.AssistantMessage("Recovered prose.", nil)
	withText.Extra = map[string]any{providers.ExtraKeyContinuation: toolOnlyCont}
	emptyMsg := agentschema.AssistantMessage("", nil)
	emptyMsg.Extra = map[string]any{providers.ExtraKeyContinuation: toolOnlyCont}

	_, merged, err := requestContents([]*agentschema.Message{
		agentschema.UserMessage("turn 1"),
		agentschema.AssistantMessage("Opening prose.", []agentschema.ToolCall{testkit.MakeToolCall("call-submit", "submit_interactive_turn", `{}`)}),
		agentschema.ToolMessage(agentschema.TextToolResult(`{"ready":true}`), "call-submit", agentschema.WithToolName("submit_interactive_turn")),
		agentschema.UserMessage("turn 2"),
		withText,
		emptyMsg,
	}, cfg)
	testkit.MustOK(t, err)
	if len(merged) != 4 || len(merged[2].Parts) != 2 || merged[2].Parts[0].FunctionResponse == nil || merged[2].Parts[1].Text != "turn 2" ||
		len(merged[3].Parts) != 1 || merged[3].Parts[0].Text != "Recovered prose." {
		t.Fatalf("unexpected merged contents = %#v", merged)
	}
}

func assertEveryWirePartHasData(t *testing.T, payload []byte) {
	t.Helper()
	var body struct {
		SystemInstruction *struct{ Parts []map[string]any }
		Contents          []struct{ Parts []map[string]any }
	}
	if err := json.Unmarshal(payload, &body); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	dataKeys := []string{"text", "inlineData", "fileData", "functionCall", "functionResponse", "executableCode", "codeExecutionResult", "toolCall", "toolResponse"}
	check := func(scope string, parts []map[string]any) {
		for i, p := range parts {
			ok := false
			for _, k := range dataKeys {
				if _, exists := p[k]; exists {
					ok = true
					break
				}
			}
			if !ok {
				t.Errorf("%s.parts[%d] has no initialized oneof data field: %v", scope, i, p)
			}
		}
	}
	if body.SystemInstruction != nil {
		check("systemInstruction", body.SystemInstruction.Parts)
	}
	for i, c := range body.Contents {
		check(fmt.Sprintf("contents[%d]", i), c.Parts)
	}
}

func TestStreamMultiTurnAndLegacyEmptyPartSanitization(t *testing.T) {
	srv := testkit.NewProtocolServer(t, func(call int, w http.ResponseWriter, _ *http.Request, req testkit.CapturedRequest) {
		assertEveryWirePartHasData(t, req.Body)
		switch call {
		case 0:
			testkit.WriteSSEData(w,
				`{"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"Hi"}]}}]}`,
				`{"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":""}]},"finishReason":"STOP"}]}`,
			)
		case 1:
			testkit.WriteSSEData(w,
				`{"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"","thought":true,"thoughtSignature":"c2lnLWxlYWQ="}]}}]}`,
				`{"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"","thought":true}]}}]}`,
				`{"candidates":[{"index":0,"content":{"role":"model","parts":[{"functionCall":{"id":"c1","name":"lookup","args":{"q":"1"}},"thoughtSignature":"c2lnLWNhbGw="},{"functionCall":{"id":"c2","name":"lookup","args":{"q":"2"}}}]}}]}`,
				`{"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"","thoughtSignature":"c2lnLXRyYWls"}]}}]}`,
				`{"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":""}]},"finishReason":"STOP"}]}`,
			)
		default:
			testkit.WriteSSEData(w, `{"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"Done"}]},"finishReason":"STOP"}]}`)
		}
	})
	model := testkit.Must(NewAdapter().New(context.Background(), providers.ModelConfig{
		Provider: providers.ProviderGoogle, Protocol: providers.ProtocolGoogleGenerativeAI,
		BaseURL: srv.URL(), Model: "gemini-4-neon", APIKey: "secret", HTTPClient: srv.Server.Client(),
	}))(t)
	callStream := func(in []*agentschema.Message) *agentschema.Message {
		_, msg := testkit.DrainStream(t, testkit.Must(model.Stream(context.Background(), in))(t))
		return msg
	}
	history := []*agentschema.Message{agentschema.UserMessage("hello")}
	history = append(history, callStream(history), agentschema.UserMessage("run write skill"))
	history = append(history, callStream(history),
		agentschema.ToolMessage(agentschema.TextToolResult("r1"), "c1", agentschema.WithToolName("lookup")),
		agentschema.ToolMessage(agentschema.TextToolResult("r2"), "c2", agentschema.WithToolName("lookup")),
	)
	if final := callStream(history); final.Content != "Done" {
		t.Fatalf("final.Content = %q", final.Content)
	}
	var req3 struct{ Contents []struct{ Parts []map[string]any } }
	_ = json.Unmarshal(srv.Requests()[2].Body, &req3)
	gotParts := req3.Contents[3].Parts
	if len(gotParts) != 4 || gotParts[0]["text"] != "" || gotParts[0]["thoughtSignature"] != "c2lnLWxlYWQ=" ||
		gotParts[1]["thoughtSignature"] != "c2lnLWNhbGw=" || gotParts[2]["thoughtSignature"] != nil ||
		gotParts[3]["text"] != "" || gotParts[3]["thoughtSignature"] != "c2lnLXRyYWls" {
		t.Fatalf("unexpected replayed parts: %#v", gotParts)
	}

	// Legacy empty parts & empty text messages are sanitized on Generate.
	srv2 := testkit.NewProtocolServer(t, func(_ int, w http.ResponseWriter, _ *http.Request, req testkit.CapturedRequest) {
		assertEveryWirePartHasData(t, req.Body)
		testkit.WriteJSON(w, http.StatusOK, `{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":""},{"thought":true},{"text":"ok"}]}}]}`)
	})
	cfg2 := providers.ModelConfig{Provider: providers.ProviderGoogle, Protocol: providers.ProtocolGoogleGenerativeAI, BaseURL: srv2.URL(), Model: "gemini-4-hydrogen", APIKey: "secret", HTTPClient: srv2.Server.Client()}
	legacyCont, _ := providers.NewContinuation(cfg2, []*genai.Part{
		{}, {Thought: true},
		{Text: "plan", Thought: true, ThoughtSignature: []byte("sig-plan")},
		{FunctionCall: &genai.FunctionCall{ID: "call-1", Name: "lookup", Args: map[string]any{}}, ThoughtSignature: []byte("sig-call")},
		{ThoughtSignature: []byte("sig-tail")}, {Text: ""},
	})
	replayed := agentschema.AssistantMessage("", []agentschema.ToolCall{testkit.MakeToolCall("call-1", "lookup", "")})
	replayed.Extra = map[string]any{providers.ExtraKeyContinuation: legacyCont}
	_, _, att := testkit.WriteTestPNG(t)
	model2 := testkit.Must(NewAdapter().New(context.Background(), cfg2))(t)
	resp := testkit.Must(model2.Generate(context.Background(), []*agentschema.Message{
		agentschema.SystemMessage(""), agentschema.SystemMessage("sys"),
		agentschema.UserMessage(""), agentschema.UserMessageWithAttachments("", []agentschema.Attachment{att}),
		replayed,
		agentschema.ToolMessage(agentschema.TextToolResult("ok"), "call-1", agentschema.WithToolName("lookup")),
		agentschema.AssistantMessage("", nil),
	}))(t)
	var body struct {
		SystemInstruction struct{ Parts []map[string]any }
		Contents          []struct{ Parts []map[string]any }
	}
	_ = json.Unmarshal(srv2.Requests()[0].Body, &body)
	if len(body.SystemInstruction.Parts) != 1 || body.SystemInstruction.Parts[0]["text"] != "sys" ||
		len(body.Contents) != 3 || len(body.Contents[1].Parts) != 3 ||
		body.Contents[1].Parts[2]["text"] != "" || body.Contents[1].Parts[2]["thoughtSignature"] == nil {
		t.Fatalf("unexpected sanitized payload: %s", srv2.Requests()[0].Body)
	}
	var saved []*genai.Part
	if matched, err := providers.DecodeContinuation(resp.Extra, cfg2, &saved); err != nil || !matched || len(saved) != 1 || saved[0].Text != "ok" {
		t.Fatalf("non-streaming continuation kept empty parts: matched=%v err=%v parts=%#v", matched, err, saved)
	}
}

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

			model := testkit.Must(NewAdapter().New(context.Background(), providers.ModelConfig{
				Provider: "google-test", Protocol: providers.ProtocolGoogleGenerativeAI,
				BaseURL: server.URL, Model: "gemini-test", APIKey: "secret", HTTPClient: server.Client(),
			}))(t)
			stream := testkit.Must(model.Stream(context.Background(), []*agentschema.Message{agentschema.UserMessage("ping")}))(t)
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

func TestRequestReplaysToolHistoryAfterGeminiModelChange(t *testing.T) {
	cfg := providers.ModelConfig{Provider: providers.ProviderGoogle, Protocol: providers.ProtocolGoogleGenerativeAI, Model: "gemini-4-argon"}
	calls := []agentschema.ToolCall{
		{ID: "first", Function: agentschema.FunctionCall{Name: "lookup", Arguments: `{"q":"first"}`}},
		{ID: "second", Function: agentschema.FunctionCall{Name: "lookup", Arguments: `{"q":"second"}`}},
	}
	history := agentschema.AssistantMessage("Checking both entries.", calls)
	continuation := testkit.Must(providers.NewContinuation(cfg, []*genai.Part{
		genai.NewPartFromText(history.Content),
		{FunctionCall: &genai.FunctionCall{ID: "first", Name: "lookup"}, ThoughtSignature: []byte("original-signature")},
		{FunctionCall: &genai.FunctionCall{ID: "second", Name: "lookup"}},
	}))(t)
	history.Extra = map[string]any{providers.ExtraKeyContinuation: continuation}
	input := []*agentschema.Message{
		agentschema.UserMessage("Look up both entries."),
		history,
		agentschema.ToolMessage(agentschema.TextToolResult("one"), "first"),
		agentschema.ToolMessage(agentschema.TextToolResult("two"), "second"),
	}

	for _, tc := range []struct{ model, signature string }{
		{"gemini-4-argon", "original-signature"},
		{"gemini-4-neon", "skip_thought_signature_validator"},
	} {
		t.Run(tc.model, func(t *testing.T) {
			target := cfg
			target.Model = tc.model
			_, contents, err := requestContents(input, target)
			testkit.MustOK(t, err)
			parts, results := contents[1].Parts, contents[2].Parts
			if len(parts) != 3 || len(results) != 2 || parts[0].Text != history.Content {
				t.Fatalf("unexpected tool history: %v", contents)
			}
			if string(parts[1].ThoughtSignature) != tc.signature || len(parts[2].ThoughtSignature) != 0 {
				t.Fatalf("unexpected signatures on first and second parallel calls: %q and %q", parts[1].ThoughtSignature, parts[2].ThoughtSignature)
			}
			for i, call := range calls {
				if parts[i+1].FunctionCall.ID != call.ID || results[i].FunctionResponse.ID != call.ID ||
					parts[i+1].FunctionCall.Args["q"] != call.ID || results[i].FunctionResponse.Name != "lookup" {
					t.Fatalf("tool call or result %d was changed: %v", i, contents)
				}
			}
		})
	}
}
