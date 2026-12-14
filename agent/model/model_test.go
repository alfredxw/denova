package model

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	agentasync "github.com/alfredxw/denova/agent/internal/async"
	agentretry "github.com/alfredxw/denova/agent/internal/retry"
	agentstream "github.com/alfredxw/denova/agent/model/stream"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

func TestFinishReasonCapacityAndSessionKey(t *testing.T) {
	for _, tc := range []struct {
		reason       string
		wantClass    ModelFinishReasonClass
		wantTerminal string
		incomplete   bool
	}{
		{"stop", ModelFinishReasonOther, "", false},
		{" length ", ModelFinishReasonOutputLimit, agentschema.ModelOutputTruncatedReason, true},
		{"max-output-tokens", ModelFinishReasonOutputLimit, agentschema.ModelOutputTruncatedReason, true},
		{"model_context_window_exceeded", ModelFinishReasonContextLimit, agentschema.ModelContextWindowExceededReason, true},
		{"content_filter", ModelFinishReasonContentFilter, agentschema.ModelOutputFilteredReason, true},
		{"MAX_TOKENS", ModelFinishReasonOutputLimit, agentschema.ModelOutputTruncatedReason, true},
		{"SAFETY", ModelFinishReasonContentFilter, agentschema.ModelOutputFilteredReason, true},
		{"MALFORMED_FUNCTION_CALL", ModelFinishReasonIncomplete, agentschema.ModelOutputIncompleteReason, true},
		{"incomplete", ModelFinishReasonIncomplete, agentschema.ModelOutputIncompleteReason, true},
	} {
		class := ClassifyModelFinishReason(tc.reason)
		if class != tc.wantClass || class.Incomplete() != tc.incomplete || class.TerminalReason() != tc.wantTerminal {
			t.Fatalf("%q: got (%q,%v,%q) want (%q,%v,%q)", tc.reason, class, class.Incomplete(), class.TerminalReason(), tc.wantClass, tc.incomplete, tc.wantTerminal)
		}
	}
	for _, r := range []string{agentschema.ModelOutputTruncatedReason, agentschema.ModelContextWindowExceededReason, agentschema.ModelOutputFilteredReason, agentschema.ModelOutputIncompleteReason} {
		if !IsModelIncompleteTerminalReason(r) {
			t.Fatalf("missing incomplete reason %q", r)
		}
	}
	if IsModelIncompleteTerminalReason("provider failed") {
		t.Fatal("ordinary error misclassified")
	}

	for _, tc := range []struct {
		base, output, window, want int
		threshold                  float64
	}{
		{1000, 1200, 10_000, 1000, .85},
		{1000, 4000, 10_000, 2500, .85},
		{3000, 4000, 10_000, 3000, .85},
		{1000, 4000, 0, 1000, .85},
	} {
		if got := CapacityAwareTokenReserve(tc.base, tc.output, tc.window, tc.threshold); got != tc.want {
			t.Fatalf("reserve(%+v) = %d, want %d", tc, got, tc.want)
		}
	}

	ctx := ContextWithSessionKey(context.Background(), " context-session ")
	if got := GetCommonOptions(nil, BindContextSessionKey(ctx, nil, WithSessionKey("explicit-session"))...).SessionKey; got != "explicit-session" {
		t.Fatalf("explicit session key = %q", got)
	}
	if got := GetCommonOptions(nil, BindContextSessionKey(ctx, nil)...).SessionKey; got != "context-session" {
		t.Fatalf("fallback session key = %q", got)
	}
}

func TestConcatMessagesInterleavedToolCallsAndUsageTail(t *testing.T) {
	zero, one := 0, 1
	est := agentschema.ModelInputEstimate{Version: InputEstimateVersion, Tokens: 16, Model: agentschema.CapabilityIdentity{Kind: "test.model", Version: 1}}
	msg, err := agentschema.ConcatMessages([]*agentschema.Message{
		{Role: agentschema.Assistant, Content: "hel", ReasoningContent: "rea", ToolCalls: []agentschema.ToolCall{
			{Index: &one, ID: "call-b", Type: "function", Function: agentschema.FunctionCall{Name: "beta", Arguments: `{"b":`}, Extra: map[string]any{"trace": "x"}},
			{Index: &zero, ID: "call-a", Type: "function", Function: agentschema.FunctionCall{Name: "alpha", Arguments: `{"a":`}, Extra: map[string]any{"nested": map[string]any{"n": 1}}},
		}},
		{Content: "lo", ReasoningContent: "son", ToolCalls: []agentschema.ToolCall{
			{Index: &zero, Function: agentschema.FunctionCall{Arguments: `1}`}, Extra: map[string]any{"nested": map[string]any{"m": true}}},
			{Index: &one, Function: agentschema.FunctionCall{Arguments: `2}`}, Extra: map[string]any{"trace": "y"}},
		}},
		{ResponseMeta: &agentschema.ResponseMeta{FinishReason: "tool_calls"}},
		{ResponseMeta: &agentschema.ResponseMeta{InputEstimate: &est, Usage: &agentschema.TokenUsage{PromptTokens: 20, PromptTokenDetails: agentschema.PromptTokenDetails{CachedTokens: 5}, CompletionTokens: 7, TotalTokens: 27, CompletionTokensDetails: agentschema.CompletionTokensDetails{ReasoningTokens: 3}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if msg.Content != "hello" || msg.ReasoningContent != "reason" || len(msg.ToolCalls) != 2 ||
		*msg.ToolCalls[0].Index != 0 || msg.ToolCalls[0].Function.Arguments != `{"a":1}` ||
		*msg.ToolCalls[1].Index != 1 || msg.ToolCalls[1].Function.Arguments != `{"b":2}` || msg.ToolCalls[1].Extra["trace"] != "xy" ||
		msg.ResponseMeta.FinishReason != "tool_calls" || msg.ResponseMeta.Usage.TotalTokens != 27 || *msg.ResponseMeta.InputEstimate != est {
		t.Fatalf("unexpected concat result: %#v", msg)
	}
}

type imageEstimateModel struct{ BaseChatModel }

func (imageEstimateModel) InputEstimator() InputEstimator {
	return InputEstimator{ImageTokens: func(w, h int) int { return w * h }}
}

func TestInputEstimatorFormatsErrorsForksAndTextAccounting(t *testing.T) {
	pic := image.NewNRGBA(image.Rect(0, 0, 31, 47))
	pic.Set(0, 0, color.NRGBA{R: 20, G: 80, B: 180, A: 255})
	for _, format := range []string{"png", "jpeg", "gif", "webp"} {
		var buf bytes.Buffer
		w, h := 31, 47
		switch format {
		case "png":
			_ = png.Encode(&buf, pic)
		case "jpeg":
			_ = jpeg.Encode(&buf, pic, nil)
		case "gif":
			_ = gif.Encode(&buf, pic, nil)
		case "webp":
			data, _ := base64.StdEncoding.DecodeString("UklGRiIAAABXRUJQVlA4TBEAAAAvAAAAAAfQ//73v/+BiOh/AAA=")
			buf.Write(data)
			w, h = 1, 1
		}
		path := filepath.Join(t.TempDir(), "input."+format)
		_ = os.WriteFile(path, buf.Bytes(), 0o600)
		msg := agentschema.UserMessageWithAttachments("Inspect", []agentschema.Attachment{{Name: "input." + format, MediaType: "image/" + format, Path: "attachments/original." + format, RuntimePath: path, Size: 1}})
		est := InputEstimator{ImageTokens: func(gw, gh int) int {
			if gw != w || gh != h {
				t.Errorf("%s dims=%dx%d want %dx%d", format, gw, gh, w, h)
			}
			return gw * gh
		}}
		size, err := est.Estimate([]*agentschema.Message{msg}, nil)
		if err != nil {
			t.Fatal(err)
		}
		envelope, _ := json.Marshal(struct{ Messages []*agentschema.Message `json:"messages"` }{[]*agentschema.Message{msg}})
		if size.Tokens != EstimateRequestTextTokens([]*agentschema.Message{msg}, nil)+w*h || size.Bytes != len(envelope) || msg.Attachments[0].Size != 1 {
			t.Fatalf("%s accounting mismatch: %+v", format, size)
		}
	}

	// Missing / invalid / directory image reports locatable error.
	for _, scenario := range []string{"missing", "invalid", "directory"} {
		path := filepath.Join(t.TempDir(), "reference.png")
		if scenario == "invalid" {
			_ = os.WriteFile(path, []byte("not an image"), 0o600)
		} else if scenario == "directory" {
			_ = os.Mkdir(path, 0o700)
		}
		if _, err := (InputEstimator{}).Estimate([]*agentschema.Message{agentschema.UserMessageWithAttachments("Inspect", []agentschema.Attachment{{Name: "reference.png", MediaType: "image/png", RuntimePath: path}})}, nil); err == nil || !strings.Contains(err.Error(), "reference.png") {
			t.Fatalf("%s: expected locatable error, got %v", scenario, err)
		}
	}

	// Snapshot forks preserve visual policy and match InspectModelRequest.
	p := filepath.Join(t.TempDir(), "input.png")
	var pngBuf bytes.Buffer
	_ = png.Encode(&pngBuf, image.NewGray(image.Rect(0, 0, 31, 47)))
	_ = os.WriteFile(p, pngBuf.Bytes(), 0o600)
	imgMsg := agentschema.UserMessageWithAttachments("Inspect", []agentschema.Attachment{{Name: "input.png", MediaType: "image/png", Path: p}})
	snap := (&ModelCall{Model: imageEstimateModel{}, Messages: []*agentschema.Message{imgMsg}}).Snapshot()
	for _, fork := range []*ModelRequestSnapshot{snap, snap.Append(agentschema.UserMessage("Evaluate")), snap.WithOptions(WithoutTools()), snap.WithMessages([]*agentschema.Message{imgMsg})} {
		size, err := fork.EstimateInput()
		inspSize, err2 := InspectModelRequest(fork).EstimateInput()
		if err != nil || err2 != nil || inspSize != size || size.Tokens-EstimateRequestTextTokens(fork.Messages(), fork.ResolvedOptions().Tools) != 31*47 {
			t.Fatalf("fork estimator mismatch: size=%+v insp=%+v err=%v/%v", size, inspSize, err, err2)
		}
	}

	// Lossless PNG compression does not inflate visual budget.
	big := image.NewNRGBA(image.Rect(0, 0, 768, 768))
	for i := range big.Pix {
		big.Pix[i] = byte(i % 251)
	}
	var estimates []int
	for _, lvl := range []png.CompressionLevel{png.NoCompression, png.BestCompression} {
		var b bytes.Buffer
		_ = (&png.Encoder{CompressionLevel: lvl}).Encode(&b, big)
		fp := filepath.Join(t.TempDir(), "ref.png")
		_ = os.WriteFile(fp, b.Bytes(), 0o600)
		d := sha256.Sum256(b.Bytes())
		sz, err := (InputEstimator{}).Estimate([]*agentschema.Message{agentschema.UserMessageWithAttachments("Describe.", []agentschema.Attachment{{ID: "ref", Name: "ref.png", MediaType: "image/png", Path: fp, Size: int64(b.Len()), SHA256: hex.EncodeToString(d[:])}})}, nil)
		if err != nil || sz.Bytes >= b.Len() {
			t.Fatalf("compression estimate error: %+v %v", sz, err)
		}
		estimates = append(estimates, sz.Tokens)
	}
	if estimates[0] > 400000 || estimates[0] > estimates[1]+100 {
		t.Fatalf("compression affected estimate: %v", estimates)
	}

	// Document attachments and opaque continuations accounted without double counting.
	plain := EstimateMessageTextTokens(agentschema.UserMessage("inspect"))
	if got := EstimateMessageTextTokens(agentschema.UserMessageWithAttachments("inspect", []agentschema.Attachment{{ID: "d", Name: "notes.md", MediaType: "text/markdown", Size: 128, Path: "/inputs/notes.md", SHA256: "digest"}})); got <= plain {
		t.Fatalf("doc attachment estimate=%d <= plain=%d", got, plain)
	}
	narrative := "The ancient gate grinds open slowly under the lantern light."
	plainNarr := EstimateMessageTextTokens(agentschema.AssistantMessage(narrative, nil))
	matching := agentschema.AssistantMessage(narrative, nil)
	matching.Extra = map[string]any{agentschema.ExtraKeyProviderContinuation: map[string]any{"version": 1, "payload": []map[string]any{{"type": "text", "text": narrative}}}}
	if got := EstimateMessageTextTokens(matching); got != plainNarr {
		t.Fatalf("matching continuation double-counted: got=%d want=%d", got, plainNarr)
	}
	opaque := agentschema.AssistantMessage("", nil)
	opaque.Extra = map[string]any{agentschema.ExtraKeyProviderContinuation: map[string]any{"version": 1, "payload": []map[string]any{
		{"type": "reasoning", "id": "rs_1", "encrypted_content": "abcdefghijklmnopqrstuvwxyz0123456789abcdefghijklmnopqrstuvwxyz0123456789"},
		{"type": "text", "text": narrative},
	}}}
	if got := EstimateMessageTextTokens(opaque); got <= plainNarr {
		t.Fatalf("opaque continuation not counted: got=%d plain=%d", got, plainNarr)
	}
}

type blockingStubModel struct {
	started, release chan struct{}
	once             sync.Once
	stream           bool
}

func (m *blockingStubModel) Generate(context.Context, []*agentschema.Message, ...ModelOption) (*agentschema.Message, error) {
	if m.stream {
		return nil, errors.New("unexpected Generate")
	}
	m.once.Do(func() { close(m.started) })
	<-m.release
	return agentschema.AssistantMessage("", []agentschema.ToolCall{{ID: "1", Type: "function", Function: agentschema.FunctionCall{Name: "never", Arguments: `{}`}}}), nil
}

func (m *blockingStubModel) Stream(context.Context, []*agentschema.Message, ...ModelOption) (*agentstream.StreamReader[*agentschema.Message], error) {
	if !m.stream {
		return nil, errors.New("unexpected Stream")
	}
	m.once.Do(func() { close(m.started) })
	<-m.release
	return agentstream.StreamReaderFromArray([]*agentschema.Message{agentschema.AssistantMessage("late", nil)}), nil
}

type partialRetryStub struct{ calls atomic.Int32 }

func (*partialRetryStub) Generate(context.Context, []*agentschema.Message, ...ModelOption) (*agentschema.Message, error) {
	return nil, errors.New("unexpected Generate")
}

func (m *partialRetryStub) Stream(context.Context, []*agentschema.Message, ...ModelOption) (*agentstream.StreamReader[*agentschema.Message], error) {
	if m.calls.Add(1) > 1 {
		return agentstream.StreamReaderFromArray([]*agentschema.Message{agentschema.AssistantMessage("complete", nil)}), nil
	}
	r, w := agentstream.Pipe[*agentschema.Message](-1)
	w.Send(agentschema.AssistantMessage("partial", []agentschema.ToolCall{{ID: "unaccepted", Type: "function", Function: agentschema.FunctionCall{Name: "echo", Arguments: `{}`}}}), nil)
	w.Send(nil, errors.New("connection lost"))
	w.Close()
	return r, nil
}

func TestSideCallRetryAndCancellation(t *testing.T) {
	stub := &partialRetryStub{}
	resp, err := (&ModelCall{Model: stub, Messages: []*agentschema.Message{agentschema.UserMessage("summary")}, Streaming: true}).Snapshot().Complete(
		context.Background(), 2, &agentretry.RetryConfig{Decide: func(context.Context, agentretry.RetryContext) agentretry.RetryDecision {
			return agentretry.RetryDecision{Action: agentretry.RetryAgain, Reason: "test_transient"}
		}},
	)
	if err != nil || resp.Content != "complete" || stub.calls.Load() != 2 {
		t.Fatalf("side call retry = %#v err=%v calls=%d", resp, err, stub.calls.Load())
	}

	for _, streaming := range []bool{false, true} {
		started, release := make(chan struct{}), make(chan struct{})
		defer close(release)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		call := &ModelCall{Model: &blockingStubModel{started: started, release: release, stream: streaming}, Messages: []*agentschema.Message{agentschema.UserMessage("summary")}, Streaming: streaming}
		agentasync.SafeGo(func() { _, err := call.Snapshot().Complete(ctx, 0, nil); done <- err }, func(err error) { done <- err })
		<-started
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("streaming=%v cancel err=%v", streaming, err)
			}
		case <-time.After(100 * time.Millisecond):
			t.Fatalf("streaming=%v side call ignored cancellation", streaming)
		}
	}
}
