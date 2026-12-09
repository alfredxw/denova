package googlegenerativeai

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/alfredxw/denova/agent/model/providers"
	agentschema "github.com/alfredxw/denova/agent/schema"
	"google.golang.org/genai"
)

func TestStreamRetainsSignedPartsAndUsageOnlyTail(t *testing.T) {
	config := providers.ModelConfig{Provider: providers.ProviderGoogle, Protocol: providers.ProtocolGoogleGenerativeAI, Model: "gemini-test"}
	state := &streamState{}
	var messages []*agentschema.Message
	for _, response := range []*genai.GenerateContentResponse{
		{Candidates: []*genai.Candidate{{Content: &genai.Content{Parts: []*genai.Part{{Text: "think", Thought: true}}}}}},
		{Candidates: []*genai.Candidate{{Content: &genai.Content{Parts: []*genai.Part{{ThoughtSignature: []byte("thought-signature")}}}}}},
		{Candidates: []*genai.Candidate{{Content: &genai.Content{Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{Name: "lookup", Args: map[string]any{"q": "x"}}, ThoughtSignature: []byte("tool-signature")}}}, FinishReason: genai.FinishReasonStop}}},
		{UsageMetadata: &genai.GenerateContentResponseUsageMetadata{PromptTokenCount: 10, CandidatesTokenCount: 4, ThoughtsTokenCount: 2, TotalTokenCount: 16}},
	} {
		chunks, err := state.convert(response, config)
		if err != nil {
			t.Fatal(err)
		}
		messages = append(messages, chunks...)
	}
	final, err := state.finish(config)
	if err != nil {
		t.Fatal(err)
	}
	messages = append(messages, final)
	message, err := agentschema.ConcatMessages(messages)
	if err != nil {
		t.Fatal(err)
	}
	if len(message.ToolCalls) != 1 || message.ToolCalls[0].ID == "" || message.ResponseMeta.Usage.CompletionTokens != 6 {
		t.Fatalf("message = %#v", message)
	}
	parts, err := assistantParts(message, config)
	if err != nil {
		t.Fatal(err)
	}
	if len(parts) != 2 || string(parts[0].ThoughtSignature) != "thought-signature" || string(parts[1].ThoughtSignature) != "tool-signature" || parts[1].FunctionCall.ID != message.ToolCalls[0].ID {
		t.Fatalf("continuation = %#v", parts)
	}
	message.ToolCalls = nil
	parts, err = assistantParts(message, config)
	if err != nil || len(parts) != 1 {
		t.Fatalf("removed call was replayed: %#v, %v", parts, err)
	}
}

func TestStreamWithoutTerminalDoesNotCommitContinuation(t *testing.T) {
	state := &streamState{parts: []*genai.Part{{Text: "partial"}}}
	if _, err := state.convert(&genai.GenerateContentResponse{Candidates: []*genai.Candidate{{FinishReason: genai.FinishReasonUnspecified}}}, providers.ModelConfig{}); err != nil {
		t.Fatal(err)
	}
	if message, err := state.finish(providers.ModelConfig{}); err == nil || message != nil {
		t.Fatalf("partial stream committed: %#v, %v", message, err)
	}
}

func TestRequestReplaysToolHistoryAfterGeminiModelChange(t *testing.T) {
	config := providers.ModelConfig{Provider: providers.ProviderGoogle, Protocol: providers.ProtocolGoogleGenerativeAI, Model: "gemini-4-argon"}
	calls := []agentschema.ToolCall{
		{ID: "first", Function: agentschema.FunctionCall{Name: "lookup", Arguments: `{"q":"first"}`}},
		{ID: "second", Function: agentschema.FunctionCall{Name: "lookup", Arguments: `{"q":"second"}`}},
	}
	history := agentschema.AssistantMessage("Checking both entries.", calls)
	continuation, err := providers.NewContinuation(config, []*genai.Part{
		genai.NewPartFromText(history.Content),
		{FunctionCall: &genai.FunctionCall{ID: "first", Name: "lookup"}, ThoughtSignature: []byte("original-signature")},
		{FunctionCall: &genai.FunctionCall{ID: "second", Name: "lookup"}},
	})
	if err != nil {
		t.Fatal(err)
	}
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
			target := config
			target.Model = tc.model
			_, contents, err := requestContents(input, target)
			if err != nil {
				t.Fatal(err)
			}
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

func TestUserAndToolImagesStayNativeAndParallelResultsStayTogether(t *testing.T) {
	data, _ := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+aY9sAAAAASUVORK5CYII=")
	path := filepath.Join(t.TempDir(), "image.png")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	attachments := []agentschema.Attachment{{Name: "image.png", MediaType: "image/png", Path: path, Size: int64(len(data)), SHA256: fmt.Sprintf("%x", sha256.Sum256(data))}}
	tool := agentschema.ToolMessage(agentschema.TextToolResult("pixels"), "one", agentschema.WithToolName("lookup"))
	tool.Attachments = attachments
	_, contents, err := requestContents([]*agentschema.Message{
		agentschema.UserMessageWithAttachments("inspect", attachments),
		{Role: agentschema.Assistant, ToolCalls: []agentschema.ToolCall{{ID: "one", Function: agentschema.FunctionCall{Name: "lookup", Arguments: `{}`}}, {ID: "two", Function: agentschema.FunctionCall{Name: "lookup", Arguments: `{}`}}}},
		tool, agentschema.ToolMessage(agentschema.TextToolResult("second"), "two", agentschema.WithToolName("lookup")),
	}, providers.ModelConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if len(contents) != 3 || len(contents[2].Parts) != 2 {
		t.Fatalf("parallel results = %#v", contents)
	}
	if !bytes.Equal(contents[0].Parts[1].InlineData.Data, data) || !bytes.Equal(contents[2].Parts[0].FunctionResponse.Parts[0].InlineData.Data, data) {
		t.Fatal("native image pixels changed")
	}
}

func TestGoogleMergesUserAfterToolResultAndGuardsEmptyContinuation(t *testing.T) {
	config := providers.ModelConfig{Provider: providers.ProviderGoogle, Protocol: providers.ProtocolGoogleGenerativeAI, Model: "gemini-test"}
	toolOnlyCont, err := providers.NewContinuation(config, []*genai.Part{
		{FunctionCall: &genai.FunctionCall{ID: "call-1", Name: "submit_interactive_turn", Args: map[string]any{}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	withText := agentschema.AssistantMessage("Recovered prose.", nil)
	withText.Extra = map[string]any{providers.ExtraKeyContinuation: toolOnlyCont}
	emptyMsg := agentschema.AssistantMessage("", nil)
	emptyMsg.Extra = map[string]any{providers.ExtraKeyContinuation: toolOnlyCont}

	_, contents, err := requestContents([]*agentschema.Message{
		agentschema.UserMessage("turn 1"),
		agentschema.AssistantMessage("Opening prose.", []agentschema.ToolCall{{
			ID: "call-submit", Type: "function", Function: agentschema.FunctionCall{Name: "submit_interactive_turn", Arguments: `{}`},
		}}),
		agentschema.ToolMessage(agentschema.TextToolResult(`{"ready":true}`), "call-submit", agentschema.WithToolName("submit_interactive_turn")),
		agentschema.UserMessage("turn 2"),
		withText,
		emptyMsg,
	}, config)
	if err != nil {
		t.Fatal(err)
	}
	if len(contents) != 4 {
		t.Fatalf("contents count = %d, want 4 (merged tool+user, skipped empty assistant): %#v", len(contents), contents)
	}
	if len(contents[2].Parts) != 2 || contents[2].Parts[0].FunctionResponse == nil || contents[2].Parts[1].Text != "turn 2" {
		t.Fatalf("unexpected merged user content: %#v", contents[2].Parts)
	}
	if len(contents[3].Parts) != 1 || contents[3].Parts[0].Text != "Recovered prose." {
		t.Fatalf("expected fallback to message.Content, got %#v", contents[3].Parts)
	}
}

func assertEveryWirePartHasData(t *testing.T, payload []byte) {
	t.Helper()
	var body struct {
		SystemInstruction *struct {
			Parts []map[string]any `json:"parts"`
		} `json:"systemInstruction"`
		Contents []struct {
			Role  string           `json:"role"`
			Parts []map[string]any `json:"parts"`
		} `json:"contents"`
	}
	if err := json.Unmarshal(payload, &body); err != nil {
		t.Fatalf("unmarshal request payload: %v\npayload=%s", err, payload)
	}
	dataKeys := []string{
		"text", "inlineData", "fileData", "functionCall", "functionResponse",
		"executableCode", "codeExecutionResult", "toolCall", "toolResponse",
	}
	checkParts := func(scope string, parts []map[string]any) {
		for index, part := range parts {
			initialized := false
			for _, key := range dataKeys {
				if _, ok := part[key]; ok {
					initialized = true
					break
				}
			}
			if !initialized {
				raw, _ := json.Marshal(part)
				t.Errorf("%s.parts[%d].data: required oneof field 'data' must have one initialized field (got %s)", scope, index, raw)
			}
		}
	}
	if body.SystemInstruction != nil {
		checkParts("systemInstruction", body.SystemInstruction.Parts)
	}
	for i, content := range body.Contents {
		checkParts(fmt.Sprintf("contents[%d]", i), content.Parts)
	}
}

func TestStreamMultiTurnToolReplayInitializesEveryWirePartData(t *testing.T) {
	var captured [][]byte
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		body, _ := io.ReadAll(request.Body)
		captured = append(captured, body)
		assertEveryWirePartHasData(t, body)
		writer.Header().Set("Content-Type", "text/event-stream")
		switch len(captured) {
		case 1:
			// Turn 1: simple text reply followed by an empty trailing text chunk.
			_, _ = io.WriteString(writer, "data: {\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"Hi\"}]}}]}\n\n")
			_, _ = io.WriteString(writer, "data: {\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"\"}]},\"finishReason\":\"STOP\"}]}\n\n")
		case 2:
			// Turn 2: leading signature-only encrypted thought, empty thought chunk,
			// signed & parallel function calls, trailing signature-only part, and
			// an empty unsigned trailing text chunk.
			_, _ = io.WriteString(writer, "data: {\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"\",\"thought\":true,\"thoughtSignature\":\"c2lnLWxlYWQ=\"}]}}]}\n\n")
			_, _ = io.WriteString(writer, "data: {\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"\",\"thought\":true}]}}]}\n\n")
			_, _ = io.WriteString(writer, "data: {\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"functionCall\":{\"id\":\"c1\",\"name\":\"lookup\",\"args\":{\"q\":\"1\"}},\"thoughtSignature\":\"c2lnLWNhbGw=\"},{\"functionCall\":{\"id\":\"c2\",\"name\":\"lookup\",\"args\":{\"q\":\"2\"}}}]}}]}\n\n")
			_, _ = io.WriteString(writer, "data: {\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"\",\"thoughtSignature\":\"c2lnLXRyYWls\"}]}}]}\n\n")
			_, _ = io.WriteString(writer, "data: {\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"\"}]},\"finishReason\":\"STOP\"}]}\n\n")
		default:
			_, _ = io.WriteString(writer, "data: {\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"Done\"}]},\"finishReason\":\"STOP\"}]}\n\n")
		}
	}))
	defer server.Close()

	model, err := NewAdapter().New(context.Background(), providers.ModelConfig{
		Provider: providers.ProviderGoogle, Protocol: providers.ProtocolGoogleGenerativeAI,
		BaseURL: server.URL, Model: "gemini-4-neon", APIKey: "secret", HTTPClient: server.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	readAll := func(input []*agentschema.Message) *agentschema.Message {
		t.Helper()
		stream, err := model.Stream(context.Background(), input)
		if err != nil {
			t.Fatal(err)
		}
		defer stream.Close()
		var chunks []*agentschema.Message
		for {
			chunk, err := stream.Recv()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			chunks = append(chunks, chunk)
		}
		msg, err := agentschema.ConcatMessages(chunks)
		if err != nil {
			t.Fatal(err)
		}
		return msg
	}

	history := []*agentschema.Message{agentschema.UserMessage("hello")}
	history = append(history, readAll(history))
	history = append(history, agentschema.UserMessage("run write skill"))
	toolTurn := readAll(history)
	history = append(history, toolTurn,
		agentschema.ToolMessage(agentschema.TextToolResult("r1"), "c1", agentschema.WithToolName("lookup")),
		agentschema.ToolMessage(agentschema.TextToolResult("r2"), "c2", agentschema.WithToolName("lookup")),
	)
	final := readAll(history)
	if final.Content != "Done" {
		t.Fatalf("final.Content = %q, want Done", final.Content)
	}

	var req3 struct {
		Contents []struct {
			Parts []map[string]any `json:"parts"`
		} `json:"contents"`
	}
	if err := json.Unmarshal(captured[2], &req3); err != nil {
		t.Fatal(err)
	}
	// contents[3] is the replayed toolTurn: leading signed thought, 2 functionCalls, trailing signature.
	gotParts := req3.Contents[3].Parts
	if len(gotParts) != 4 {
		t.Fatalf("contents[3].parts count = %d, want 4: %s", len(gotParts), captured[2])
	}
	if text, ok := gotParts[0]["text"].(string); !ok || text != "" || gotParts[0]["thoughtSignature"] != "c2lnLWxlYWQ=" {
		t.Fatalf("parts[0] = %#v, want empty text + leading thoughtSignature", gotParts[0])
	}
	if gotParts[1]["thoughtSignature"] != "c2lnLWNhbGw=" {
		t.Fatalf("parts[1] signature overwritten: %#v", gotParts[1])
	}
	if _, hasSig := gotParts[2]["thoughtSignature"]; hasSig {
		t.Fatalf("parallel unsigned call received stray signature: %#v", gotParts[2])
	}
	if text, ok := gotParts[3]["text"].(string); !ok || text != "" || gotParts[3]["thoughtSignature"] != "c2lnLXRyYWls" {
		t.Fatalf("parts[3] = %#v, want empty text + trailing thoughtSignature", gotParts[3])
	}
}

func TestReplaySanitizesLegacyEmptyPartsAndEmptyTextMessages(t *testing.T) {
	var wirePayload []byte
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		wirePayload, _ = io.ReadAll(request.Body)
		writer.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(writer, `{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":""},{"thought":true},{"text":"ok"}]}}]}`)
	}))
	defer server.Close()

	config := providers.ModelConfig{
		Provider: providers.ProviderGoogle, Protocol: providers.ProtocolGoogleGenerativeAI,
		BaseURL: server.URL, Model: "gemini-4-hydrogen", APIKey: "secret", HTTPClient: server.Client(),
	}
	legacyCont, err := providers.NewContinuation(config, []*genai.Part{
		{},
		{Thought: true},
		{Text: "plan", Thought: true, ThoughtSignature: []byte("sig-plan")},
		{FunctionCall: &genai.FunctionCall{ID: "call-1", Name: "lookup", Args: map[string]any{}}, ThoughtSignature: []byte("sig-call")},
		{ThoughtSignature: []byte("sig-tail")},
		{Text: ""},
	})
	if err != nil {
		t.Fatal(err)
	}
	replayedAssistant := &agentschema.Message{
		Role: agentschema.Assistant,
		ToolCalls: []agentschema.ToolCall{{
			ID: "call-1", Type: "function", Function: agentschema.FunctionCall{Name: "lookup", Arguments: ""},
		}},
		Extra: map[string]any{providers.ExtraKeyContinuation: legacyCont},
	}

	imgBytes, _ := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+aY9sAAAAASUVORK5CYII=")
	imgPath := filepath.Join(t.TempDir(), "img.png")
	if err := os.WriteFile(imgPath, imgBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	attachments := []agentschema.Attachment{{Name: "img.png", MediaType: "image/png", Path: imgPath, Size: int64(len(imgBytes)), SHA256: fmt.Sprintf("%x", sha256.Sum256(imgBytes))}}

	model, err := NewAdapter().New(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := model.Generate(context.Background(), []*agentschema.Message{
		agentschema.SystemMessage(""),
		agentschema.SystemMessage("sys"),
		agentschema.UserMessage(""),
		agentschema.UserMessageWithAttachments("", attachments),
		replayedAssistant,
		agentschema.ToolMessage(agentschema.TextToolResult("ok"), "call-1", agentschema.WithToolName("lookup")),
		agentschema.AssistantMessage("", nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	assertEveryWirePartHasData(t, wirePayload)

	var body struct {
		SystemInstruction struct {
			Parts []map[string]any `json:"parts"`
		} `json:"systemInstruction"`
		Contents []struct {
			Parts []map[string]any `json:"parts"`
		} `json:"contents"`
	}
	if err := json.Unmarshal(wirePayload, &body); err != nil {
		t.Fatal(err)
	}
	if len(body.SystemInstruction.Parts) != 1 || body.SystemInstruction.Parts[0]["text"] != "sys" {
		t.Fatalf("systemInstruction.parts = %#v, want single non-empty system part", body.SystemInstruction.Parts)
	}
	if len(body.Contents) != 3 {
		t.Fatalf("contents count = %d, want 3 (empty user and assistant skipped): %s", len(body.Contents), wirePayload)
	}
	if len(body.Contents[1].Parts) != 3 {
		t.Fatalf("replayed assistant parts = %d, want 3 sanitized parts: %s", len(body.Contents[1].Parts), wirePayload)
	}
	if text, ok := body.Contents[1].Parts[2]["text"].(string); !ok || text != "" || body.Contents[1].Parts[2]["thoughtSignature"] == nil {
		t.Fatalf("signature-only part = %#v, want explicit empty text + thoughtSignature", body.Contents[1].Parts[2])
	}

	var saved []*genai.Part
	matched, err := providers.DecodeContinuation(resp.Extra, config, &saved)
	if err != nil || !matched || len(saved) != 1 || saved[0].Text != "ok" {
		t.Fatalf("non-streaming continuation kept empty parts: matched=%v err=%v parts=%#v", matched, err, saved)
	}
}

func TestStreamPreservesSignedNonTextDataParts(t *testing.T) {
	state := &streamState{}
	config := providers.ModelConfig{Provider: providers.ProviderGoogle, Protocol: providers.ProtocolGoogleGenerativeAI, Model: "gemini-4-neon"}
	for _, resp := range []*genai.GenerateContentResponse{
		{Candidates: []*genai.Candidate{{Content: &genai.Content{Parts: []*genai.Part{{Text: "running"}}}}}},
		{Candidates: []*genai.Candidate{{Content: &genai.Content{Parts: []*genai.Part{{
			ExecutableCode:   &genai.ExecutableCode{Language: genai.LanguagePython, Code: "print(1)"},
			ThoughtSignature: []byte("code-sig"),
		}}}, FinishReason: genai.FinishReasonStop}}},
	} {
		if _, err := state.convert(resp, config); err != nil {
			t.Fatal(err)
		}
	}
	if len(state.parts) != 2 || state.parts[1].ExecutableCode == nil || string(state.parts[1].ThoughtSignature) != "code-sig" {
		t.Fatalf("executableCode part dropped or altered: %#v", state.parts)
	}
}
