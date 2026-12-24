package schema

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMessageWireRoundTripCloneAndConcat(t *testing.T) {
	for _, legacy := range []string{
		`{"role":"user","content":"legacy"}`,
		`{"role":"assistant","content":"legacy","response_meta":{"usage":{"prompt_tokens":20,"prompt_token_details":{"cached_tokens":0},"completion_tokens":7,"total_tokens":27,"completion_token_details":{}}}}`,
	} {
		var m Message
		if err := json.Unmarshal([]byte(legacy), &m); err != nil {
			t.Fatal(err)
		}
		if enc, err := json.Marshal(&m); err != nil || string(enc) != legacy {
			t.Fatalf("legacy wire changed: got=%s err=%v", enc, err)
		}
	}
	idx := 1
	msg := &Message{
		Role: Assistant, Content: "answer", Name: "writer", ToolCallID: "parent-call", ToolName: "lookup", ReasoningContent: "reason",
		MultiContent:             []json.RawMessage{json.RawMessage(`{"type":"text","text":"old"}`)},
		UserInputMultiContent:    []json.RawMessage{json.RawMessage(`{"type":"image_url","vendor":{"x":1}}`)},
		AssistantGenMultiContent: []json.RawMessage{json.RawMessage(`{"type":"audio_url","unknown":[1,2]}`)},
		ToolCalls:                []ToolCall{{Index: &idx, ID: "call-1", Type: "function", Function: FunctionCall{Name: "lookup", Arguments: `{"q":"x"}`}, Extra: map[string]any{"provider": "p"}}},
		ToolResult: &ToolResultSummary{
			Status: ToolResultSuccess, ResultRetention: ToolResultEagerCandidate,
			ContextHints:        &ToolResultContextHints{Recovery: ToolResultRecoveryHint{Kind: ToolResultRecoveryRead, Reference: map[string]any{"path": "chapter.md"}}, ContextValue: ToolResultContextDiscardable, SupersessionKey: "read:chapter.md"},
			ArtifactPersistence: &ToolArtifactPersistence{Attempted: true, Complete: true},
			Artifacts:           []ToolArtifactRef{{ID: "a1", ReadablePath: "/ws/artifact.log", ContentType: "text/plain", EstimatedBytes: 12, SHA256: strings.Repeat("a", 64)}},
		},
		ResponseMeta: &ResponseMeta{
			FinishReason:  "tool_calls",
			InputEstimate: &ModelInputEstimate{Tokens: 8, Model: CapabilityIdentity{Kind: "test.model", Version: 1}},
			Usage:         &TokenUsage{PromptTokens: 10, PromptTokenDetails: PromptTokenDetails{CachedTokens: 2}, CompletionTokens: 3, TotalTokens: 13, CompletionTokensDetails: CompletionTokensDetails{ReasoningTokens: 1}},
			LogProbs:      &LogProbs{Content: []LogProb{{Token: "a", LogProb: -0.1, Bytes: []int64{97}, TopLogProbs: []TopLogProb{{Token: "a", LogProb: -0.1}}}}},
		},
		Extra: map[string]any{"nested": map[string]any{"items": []any{"a", "b"}}},
	}
	enc, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	var dec Message
	if err := json.Unmarshal(enc, &dec); err != nil {
		t.Fatal(err)
	}
	if reenc, err := json.Marshal(&dec); err != nil || string(reenc) != string(enc) {
		t.Fatalf("round trip changed wire: %v", err)
	}
	cp := msg.Clone()
	cp.MultiContent[0][0] = '['
	cp.ToolCalls[0].Function.Name = "changed"
	cp.ToolCalls[0].Extra["provider"] = "changed"
	cp.ToolResult.Artifacts[0].ReadablePath = "changed"
	cp.ToolResult.ContextHints.Recovery.Reference["path"] = "changed"
	cp.ToolResult.ArtifactPersistence.Complete = false
	cp.Extra["nested"].(map[string]any)["items"].([]any)[0] = "changed"
	cp.ResponseMeta.Usage.TotalTokens, cp.ResponseMeta.InputEstimate.Tokens = 99, 99
	if msg.MultiContent[0][0] == '[' || msg.ToolCalls[0].Function.Name != "lookup" || msg.ToolCalls[0].Extra["provider"] != "p" ||
		msg.ToolResult.Artifacts[0].ReadablePath != "/ws/artifact.log" || msg.ToolResult.ContextHints.Recovery.Reference["path"] != "chapter.md" ||
		!msg.ToolResult.ArtifactPersistence.Complete || msg.Extra["nested"].(map[string]any)["items"].([]any)[0] != "a" ||
		msg.ResponseMeta.Usage.TotalTokens != 13 || msg.ResponseMeta.InputEstimate.Tokens != 8 {
		t.Fatal("Clone shared mutable storage")
	}

	z := 0
	for _, tc := range [][2]ToolCall{
		{{Index: &z, ID: "a"}, {Index: &z, ID: "b"}},
		{{Index: &z, Type: "function"}, {Index: &z, Type: "other"}},
		{{Index: &z, Function: FunctionCall{Name: "a"}}, {Index: &z, Function: FunctionCall{Name: "b"}}},
	} {
		a := NewMessageAssembler()
		if err := a.Append(&Message{Role: Assistant, Content: "ok", ToolCalls: []ToolCall{tc[0]}}); err != nil {
			t.Fatal(err)
		}
		if err := a.Append(&Message{ToolCalls: []ToolCall{tc[1]}}); err == nil {
			t.Fatal("expected conflict")
		}
		if m, err := a.Message(); err != nil || m.Content != "ok" || len(m.ToolCalls) != 1 {
			t.Fatalf("failed append mutated assembler: %#v err=%v", m, err)
		}
	}
	if _, err := ConcatMessages([]*Message{{Role: User}, {Role: Assistant}}); err == nil {
		t.Fatal("expected role conflict")
	}
}

func TestCanonicalMessageAttachmentsAndToolResult(t *testing.T) {
	base := []*Message{
		{Role: User, Content: "turn input"},
		{Role: Assistant, Content: "narrative", Extra: map[string]any{ExtraKeyProviderContinuation: map[string]any{"payload": []any{map[string]any{"encrypted_content": "token"}}}}},
	}
	withTel := []*Message{base[0].Clone(), base[1].Clone()}
	for _, k := range []string{"provider", "protocol", "response_id", "model", "response_status", "openai-request-id"} {
		withTel[1].Extra[k] = "val"
	}
	canon := CanonicalMessage(withTel[1])
	if canon == withTel[1] || canon.Extra[ExtraKeyProviderContinuation] == nil || canon.Extra["provider"] != nil {
		t.Fatalf("CanonicalMessage failed: %#v", canon.Extra)
	}
	h1, _ := HashCanonicalMessages(base)
	h2, _ := HashCanonicalMessages(withTel)
	if h1 != h2 {
		t.Fatalf("hash not invariant to telemetry: %s != %s", h1, h2)
	}

	attMsg := UserMessageWithAttachments("Inspect.", []Attachment{{ID: "att-1", Name: "notes.md", MediaType: "text/markdown", Size: 42, Path: "/data/notes.md"}})
	for _, want := range []string{"Inspect.", "# Attached files", `name: "notes.md"`, `path: "/data/notes.md"`, "immutable input copies"} {
		if !strings.Contains(ModelUserContent(attMsg), want) {
			t.Fatalf("missing %q", want)
		}
	}
	imgPath := filepath.Join(t.TempDir(), "image.png")
	_ = os.WriteFile(imgPath, []byte("png"), 0o600)
	sum := sha256.Sum256([]byte("png"))
	att := Attachment{Name: "image.png", MediaType: "image/png", Path: imgPath, SHA256: hex.EncodeToString(sum[:])}
	if url, err := AttachmentDataURL(att); err != nil || url != "data:image/png;base64,cG5n" {
		t.Fatalf("data URL=%q err=%v", url, err)
	}
	_ = os.WriteFile(imgPath, []byte("changed"), 0o600)
	if _, err := AttachmentDataURL(att); err == nil || !strings.Contains(err.Error(), "immutable copy changed") {
		t.Fatalf("expected immutable copy error, got %v", err)
	}
	for _, okType := range []string{"image/jpeg", "image/png", "image/gif", "image/webp"} {
		if !IsNativeImageMediaType(okType) {
			t.Fatalf("%q should be native", okType)
		}
	}
	for _, badType := range []string{"image/svg+xml", "image/heic", "text/plain", ""} {
		if IsNativeImageMediaType(badType) {
			t.Fatalf("%q should not be native", badType)
		}
	}

	legacy := (&Message{Role: ToolRole, Content: "legacy", ToolCallID: "old"}).EffectiveToolResult()
	if legacy.Status != ToolResultSuccess || legacy.ModelContent != "legacy" {
		t.Fatalf("legacy=%#v", legacy)
	}
	res := TextToolResult("bounded")
	res.ResultRetention = ToolResultEagerCandidate
	res.ContextHints = &ToolResultContextHints{Recovery: ToolResultRecoveryHint{Kind: ToolResultRecoveryArtifact, ArtifactPath: ".denova/a.log", EstimatedBytes: 8192, EstimatedTokens: 2048}, ContextValue: ToolResultContextDiscardable, SupersessionKey: "read:ch.md"}
	res.Metadata.ArtifactPersistence = &ToolArtifactPersistence{Attempted: true, Complete: true}
	res.Artifacts = []ToolArtifactRef{{ID: "a", ReadablePath: ".denova/a.log", ContentType: "text/plain", EstimatedBytes: 8192, EstimatedTokens: 2048, Complete: true}}
	tm := ToolMessage(res, "call-1", WithToolName("read"))
	res.ContextHints.Recovery.ArtifactPath = "mut"
	restored := tm.EffectiveToolResult()
	if restored.ContextHints.Recovery.ArtifactPath != ".denova/a.log" || !restored.Metadata.ArtifactPersistence.Complete {
		t.Fatalf("restored=%#v", restored)
	}
	restored.ContextHints.Recovery.ArtifactPath = "mut2"
	if tm.ToolResult.ContextHints.Recovery.ArtifactPath != ".denova/a.log" {
		t.Fatal("EffectiveToolResult shared context hints")
	}
}
