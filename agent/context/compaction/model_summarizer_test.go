package compaction

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	agentmodel "github.com/alfredxw/denova/agent/model"
	agentstream "github.com/alfredxw/denova/agent/model/stream"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

type summaryCaptureModel struct {
	inputs   [][]*agentschema.Message
	options  []*agentmodel.Options
	response *agentschema.Message
	err      error
}

func (m *summaryCaptureModel) Generate(_ context.Context, messages []*agentschema.Message, options ...agentmodel.ModelOption) (*agentschema.Message, error) {
	m.inputs = append(m.inputs, cloneMessages(messages))
	m.options = append(m.options, agentmodel.GetCommonOptions(nil, options...))
	return m.response, m.err
}
func (m *summaryCaptureModel) Stream(ctx context.Context, messages []*agentschema.Message, options ...agentmodel.ModelOption) (*agentstream.StreamReader[*agentschema.Message], error) {
	result, err := m.Generate(ctx, messages, options...)
	return agentstream.StreamReaderFromArray([]*agentschema.Message{result}), err
}
func TestBuiltinSummaryUsesSnapshotAndNeverFallsBackAfterProviderFailure(t *testing.T) {
	for _, failure := range []string{"none", "provider", "tool", "oversized", "mismatch"} {
		t.Run(failure, func(t *testing.T) {
			model := &summaryCaptureModel{response: agentschema.AssistantMessage("Checkpoint.", nil)}
			source := []*agentschema.Message{agentschema.UserMessage("original task"), agentschema.AssistantMessage("completed work", nil)}
			primary := append([]*agentschema.Message{agentschema.SystemMessage("stable system")}, source...)
			primary = append(primary, agentschema.UserMessage("latest"))
			options := []agentmodel.ModelOption{agentmodel.WithTools([]*agentschema.ToolInfo{{Name: "read"}}), agentmodel.WithSessionKey("stable-cache"), agentmodel.WithToolChoice(agentmodel.ToolChoiceAllowed), agentmodel.WithMaxTokens(12000)}
			snapshot := (&agentmodel.ModelCall{Model: model, Messages: primary, Options: options}).Snapshot()
			switch failure {
			case "provider":
				model.err = errors.New("provider failed")
			case "tool":
				model.response = agentschema.AssistantMessage("", []agentschema.ToolCall{{ID: "unexpected", Function: agentschema.FunctionCall{Name: "read"}}})
			case "oversized":
				model.response = agentschema.AssistantMessage(strings.Repeat("too large ", 1000), nil)
			case "mismatch":
				source = []*agentschema.Message{agentschema.UserMessage("hidden source")}
			}
			summarizer, err := ModelSummarizer(ModelSummarizerConfig{})
			if err != nil {
				t.Fatal(err)
			}
			result, err := summarizer.Summarize(t.Context(), SummaryRequest{Messages: source, ModelSnapshot: snapshot, ContextWindowTokens: 16000, SummaryLimitBytes: 4096, HardLimitBytes: 1 << 20})
			if failure == "none" {
				if err != nil || result.Summary != "Checkpoint." {
					t.Fatalf("result=%#v err=%v", result, err)
				}
			} else if err == nil {
				t.Fatal("invalid checkpoint accepted")
			}
			switch failure {
			case "provider":
				if !strings.Contains(err.Error(), "provider failed") {
					t.Fatalf("provider failure was wrapped or replaced: %v", err)
				}
			case "tool":
				if !strings.Contains(err.Error(), "unexpected tool calls") {
					t.Fatalf("tool-call checkpoint error lacks reason: %v", err)
				}
			case "oversized":
				if !strings.Contains(err.Error(), "checkpoint exceeds output budget") || !strings.Contains(err.Error(), "token_limit=") {
					t.Fatalf("oversized checkpoint error lacks budget details: %v", err)
				}
			case "mismatch":
				if !strings.Contains(err.Error(), "source does not match") {
					t.Fatalf("mismatch error lacks reason: %v", err)
				}
			}
			if failure == "mismatch" {
				if len(model.inputs) != 0 {
					t.Fatal("hidden source sent to model")
				}
				return
			}
			if len(model.inputs) != 1 || !reflect.DeepEqual(model.inputs[0][:len(primary)], primary) {
				t.Fatal("fork changed prefix or retried as cold call")
			}
			captured := model.options[0]
			if len(captured.Tools) != 0 || captured.ToolChoice == nil || *captured.ToolChoice != agentmodel.ToolChoiceForbidden ||
				len(captured.AllowedToolNames) != 0 || captured.SessionKey != snapshot.ResolvedOptions().SessionKey {
				t.Fatalf("fork must disable tools and preserve the session key: %#v", captured)
			}
			if captured.MaxTokens == nil || *captured.MaxTokens != 640 {
				t.Fatalf("fork max tokens = %#v, want bounded window reserve 640", captured.MaxTokens)
			}
			if !reflect.DeepEqual(snapshot.Messages(), primary) {
				t.Fatal("primary snapshot mutated")
			}
		})
	}
}

func TestSummaryReservesDerivesOutputAllowanceFromModelAndWindow(t *testing.T) {
	tests := []struct {
		name            string
		window          int
		summaryBytes    int
		maxOutputTokens int
		wantOutput      int
		wantSafety      int
	}{
		{"large window reserves far beyond old fixed cap", 1_000_000, 256 << 10, 0, 40_000, 10_000},
		{"large window and model limit keep window bound", 1_000_000, 256 << 10, 131_072, 40_000, 10_000},
		{"small window stays bounded", 16_000, 256 << 10, 0, 640, 160},
		{"explicit smaller model max output caps reserve", 1_000_000, 256 << 10, 4_000, 4_000, 10_000},
		{"summary limit bytes caps reserve", 1_000_000, 64 << 10, 0, 16_384, 10_000},
		{"windowless summary uses bytes and model limit", 0, 256 << 10, 30_000, 30_000, 512},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			output, safety := summaryReserves(test.window, test.summaryBytes, test.maxOutputTokens)
			if output != test.wantOutput || safety != test.wantSafety {
				t.Fatalf("summaryReserves(%d, %d, %d) = (%d, %d), want (%d, %d)",
					test.window, test.summaryBytes, test.maxOutputTokens, output, safety, test.wantOutput, test.wantSafety)
			}
		})
	}
}

func TestSummarizeAllowsLargeCheckpointsAndReportsOutputBudgetDetails(t *testing.T) {
	source := []*agentschema.Message{agentschema.UserMessage("original task"), agentschema.AssistantMessage("completed work", nil)}
	primary := append([]*agentschema.Message{agentschema.SystemMessage("stable system")}, source...)
	primary = append(primary, agentschema.UserMessage("latest"))
	content := strings.Repeat("checkpoint ", 4_000) // 44 KB, ~11000 tokens: above the old 8192 cap.
	if tokens := agentmodel.EstimateTextTokens(content); tokens <= 8192 || tokens >= 40_000 {
		t.Fatalf("test fixture token estimate = %d, want between old 8192 cap and 40000 window reserve", tokens)
	}
	for _, test := range []struct {
		name            string
		maxOutputTokens int
		wantErr         bool
		wantLimit       string
	}{
		{"model without configured limit accepts large checkpoint", 0, false, ""},
		{"explicit smaller model limit caps the reserve", 9_000, true, "token_limit=9000"},
	} {
		t.Run(test.name, func(t *testing.T) {
			model := &summaryCaptureModel{response: agentschema.AssistantMessage(content, nil)}
			snapshot := (&agentmodel.ModelCall{Model: model, Messages: primary}).Snapshot()
			summarizer, err := ModelSummarizer(ModelSummarizerConfig{})
			if err != nil {
				t.Fatal(err)
			}
			result, err := summarizer.Summarize(t.Context(), SummaryRequest{
				Messages: source, ModelSnapshot: snapshot,
				ContextWindowTokens: 1_000_000, SummaryLimitBytes: 256 << 10, HardLimitBytes: 1 << 20,
				MaxOutputTokens: test.maxOutputTokens,
			})
			if test.wantErr {
				if err == nil || !strings.Contains(err.Error(), "checkpoint exceeds output budget") || !strings.Contains(err.Error(), test.wantLimit) {
					t.Fatalf("result=%#v err=%v, want budget error with %s", result, err, test.wantLimit)
				}
				return
			}
			if err != nil || result.Summary != strings.TrimSpace(content) {
				t.Fatalf("large checkpoint rejected: err=%v bytes=%d", err, len(result.Summary))
			}
			if model.options[0].MaxTokens == nil || *model.options[0].MaxTokens != 40_000 {
				t.Fatalf("fork max tokens = %#v, want 40000", model.options[0].MaxTokens)
			}
		})
	}
}

func TestCompleteReportsInvalidCheckpointReasons(t *testing.T) {
	request := SummaryRequest{SummaryLimitBytes: 4096}
	for _, test := range []struct {
		name    string
		message *agentschema.Message
		want    string
	}{
		{"wrong role", agentschema.UserMessage("not a checkpoint"), "unexpected role"},
		{"tool calls", agentschema.AssistantMessage("", []agentschema.ToolCall{{ID: "call", Function: agentschema.FunctionCall{Name: "read"}}}), "unexpected tool calls"},
		{"empty content", agentschema.AssistantMessage("   ", nil), "empty content"},
	} {
		t.Run(test.name, func(t *testing.T) {
			model := &summaryCaptureModel{response: test.message}
			snapshot := (&agentmodel.ModelCall{Model: model, Messages: []*agentschema.Message{agentschema.UserMessage("source")}}).Snapshot()
			summarizer := &modelSummarizer{}
			_, err := summarizer.complete(t.Context(), snapshot, request, 1000)
			if err == nil || !strings.Contains(err.Error(), "invalid checkpoint") || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("err=%v, want invalid checkpoint reason %q", err, test.want)
			}
		})
	}
}
