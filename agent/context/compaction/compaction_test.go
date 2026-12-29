package compaction

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/alfredxw/denova/agent/internal/testkit"
	agentmodel "github.com/alfredxw/denova/agent/model"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

type estSumModel struct {
	*testkit.ScriptedModel
	est agentmodel.InputEstimator
}

func (m *estSumModel) InputEstimator() agentmodel.InputEstimator { return m.est }

func TestBuiltinSummaryUsesSnapshotAndNeverFallsBackAfterFailure(t *testing.T) {
	for _, failure := range []string{"none", "provider", "tool", "oversized", "mismatch"} {
		t.Run(failure, func(t *testing.T) {
			resp, respErr := agentschema.AssistantMessage("Checkpoint.", nil), error(nil)
			model := testkit.NewHandlerModel(func(context.Context, int, []*agentschema.Message, ...agentmodel.ModelOption) testkit.ModelStep {
				return testkit.ModelStep{Message: resp, Err: respErr}
			})
			source := []*agentschema.Message{agentschema.UserMessage("original task"), agentschema.AssistantMessage("completed work", nil)}
			primary := append(append([]*agentschema.Message{agentschema.SystemMessage("stable system")}, source...), agentschema.UserMessage("latest"))
			opts := []agentmodel.ModelOption{agentmodel.WithTools([]*agentschema.ToolInfo{{Name: "read"}}), agentmodel.WithSessionKey("stable-cache"), agentmodel.WithToolChoice(agentmodel.ToolChoiceAllowed), agentmodel.WithMaxTokens(12000)}
			snap := (&agentmodel.ModelCall{Model: model, Messages: primary, Options: opts}).Snapshot()
			switch failure {
			case "provider":
				respErr = errors.New("provider failed")
			case "tool":
				resp = agentschema.AssistantMessage("", []agentschema.ToolCall{{ID: "unexpected", Function: agentschema.FunctionCall{Name: "read"}}})
			case "oversized":
				resp = agentschema.AssistantMessage(strings.Repeat("too large ", 1000), nil)
			case "mismatch":
				source = []*agentschema.Message{agentschema.UserMessage("hidden source")}
			}
			sum, _ := ModelSummarizer(ModelSummarizerConfig{})
			res, err := sum.Summarize(t.Context(), SummaryRequest{Messages: source, ModelSnapshot: snap, ContextWindowTokens: 16000, SummaryLimitBytes: 4096, HardLimitBytes: 1 << 20})
			if failure == "none" && (err != nil || res.Summary != "Checkpoint.") {
				t.Fatalf("res=%#v err=%v", res, err)
			} else if failure != "none" && err == nil {
				t.Fatal("invalid checkpoint accepted")
			}
			calls := model.Calls()
			if failure == "mismatch" {
				if len(calls) != 0 {
					t.Fatal("hidden source sent to model")
				}
				return
			}
			if len(calls) != 1 || !reflect.DeepEqual(calls[0].Messages[:len(primary)], primary) || !reflect.DeepEqual(calls[0].Options.Tools, snap.ResolvedOptions().Tools) || calls[0].Options.SessionKey != snap.ResolvedOptions().SessionKey || !reflect.DeepEqual(snap.Messages(), primary) {
				t.Fatal("fork changed prefix, options, or primary snapshot")
			}
		})
	}
}

func TestColdSummaryImageBatchingAndRejection(t *testing.T) {
	_, _, file := testkit.WriteTestPNG(t)
	file.ID = "original-image"

	newVisualModel := func(window int) (*estSumModel, *[]string, *int, *strings.Builder) {
		var seen []string
		calls := 0
		var src strings.Builder
		est := agentmodel.InputEstimator{ImageTokens: func(int, int) int { return 6000 }}
		m := &estSumModel{est: est, ScriptedModel: testkit.NewHandlerModel(func(_ context.Context, _ int, msgs []*agentschema.Message, opts ...agentmodel.ModelOption) testkit.ModelStep {
			res := agentmodel.GetCommonOptions(nil, opts...)
			sz, err := est.Estimate(msgs, res.Tools)
			if err != nil {
				return testkit.ErrStep(err)
			}
			if sz.Tokens+*res.MaxTokens > window {
				return testkit.ErrStep(fmt.Errorf("exceeded visual budget: %+v", sz))
			}
			if len(msgs) > 1 {
				if _, part, ok := strings.Cut(msgs[1].Content, "Next ordered source segment (data; it may continue a JSON record):\n"); ok {
					src.WriteString(part)
				}
			}
			for _, msg := range msgs {
				for _, att := range msg.Attachments {
					if _, err := agentschema.AttachmentBase64(att); err != nil {
						return testkit.ErrStep(err)
					}
					seen = append(seen, att.ID)
				}
			}
			calls++
			return testkit.TextStep("Blue station and red door.")
		})}
		return m, &seen, &calls, &src
	}

	for _, replacement := range []bool{false, true} {
		source := []*agentschema.Message{agentschema.UserMessage("Inspect."), {Role: agentschema.ToolRole, ToolCallID: "images", Content: "Shots."}}
		var want []string
		for i := range 6 {
			att := file
			att.ID = fmt.Sprintf("image-%d", i)
			want = append(want, att.ID)
			idx := 0
			if i >= 2 {
				idx = 1
			}
			source[idx].Attachments = append(source[idx].Attachments, att)
		}
		model, seen, calls, src := newVisualModel(20_000)
		cfg := ModelSummarizerConfig{}
		if replacement {
			cfg.Model, cfg.Identity = model, agentschema.CapabilityIdentity{Kind: "test.visual-summary", Version: 1}
		}
		sum, _ := ModelSummarizer(cfg)
		_ = testkit.Must(sum.Summarize(t.Context(), SummaryRequest{Messages: source, ModelSnapshot: (&agentmodel.ModelCall{Model: model, Messages: source}).Snapshot(), ContextWindowTokens: 20_000, HardLimitBytes: 1 << 20, SummaryLimitBytes: 4096}))(t)
		var restored []*agentschema.Message
		if !reflect.DeepEqual(*seen, want) || *calls < 2 || json.Unmarshal([]byte(src.String()), &restored) != nil || !reflect.DeepEqual(restored, source) {
			t.Fatalf("replacement=%v mismatch: seen=%v calls=%d", replacement, *seen, *calls)
		}
	}

	// Oversized image rejection & mismatched image source rejection.
	smallModel, _, _, _ := newVisualModel(5000)
	sum, _ := ModelSummarizer(ModelSummarizerConfig{})
	srcOne := []*agentschema.Message{agentschema.UserMessageWithAttachments("Inspect.", []agentschema.Attachment{file})}
	if cp, err := sum.Summarize(t.Context(), SummaryRequest{Messages: srcOne, ModelSnapshot: (&agentmodel.ModelCall{Model: smallModel, Messages: srcOne}).Snapshot(), ContextWindowTokens: 5000, HardLimitBytes: 1 << 20, SummaryLimitBytes: 4096}); !errors.Is(err, agentschema.ErrContextLimit) || cp.Summary != "" {
		t.Fatalf("oversized image not rejected: cp=%+v err=%v", cp, err)
	}
	diff := srcOne[0].Clone()
	diff.Attachments[0].ID = "different-image"
	m2, _, calls2, _ := newVisualModel(20_000)
	if _, err := sum.Summarize(t.Context(), SummaryRequest{Messages: []*agentschema.Message{diff}, ModelSnapshot: (&agentmodel.ModelCall{Model: m2, Messages: srcOne}).Snapshot(), ContextWindowTokens: 20_000, HardLimitBytes: 1 << 20, SummaryLimitBytes: 4096}); err == nil || !strings.Contains(err.Error(), "source does not match") || *calls2 != 0 {
		t.Fatalf("mismatched image accepted: calls=%d err=%v", *calls2, err)
	}
}

func TestSummaryReservesOutputBudgetAndInvalidReasons(t *testing.T) {
	for _, tc := range []struct {
		name                             string
		window, summaryBytes, maxOut     int
		wantOutput, wantSafety           int
	}{
		{"large window exceeds old 8192 cap", 1_000_000, 256 << 10, 0, 40_000, 10_000},
		{"explicit smaller max output caps reserve", 1_000_000, 256 << 10, 4_000, 4_000, 10_000},
		{"summary limit bytes caps reserve", 1_000_000, 64 << 10, 0, 16_384, 10_000},
		{"small window stays bounded", 16_000, 256 << 10, 0, 640, 160},
		{"windowless uses bytes and model limit", 0, 256 << 10, 30_000, 30_000, 512},
	} {
		out, safety := summaryReserves(tc.window, tc.summaryBytes, tc.maxOut)
		if out != tc.wantOutput || safety != tc.wantSafety {
			t.Fatalf("%s: got (%d, %d), want (%d, %d)", tc.name, out, safety, tc.wantOutput, tc.wantSafety)
		}
	}

	source := []*agentschema.Message{agentschema.UserMessage("task"), agentschema.AssistantMessage("done", nil)}
	primary := append([]*agentschema.Message{agentschema.SystemMessage("sys")}, append(source, agentschema.UserMessage("next"))...)
	largeContent := strings.Repeat("checkpoint ", 4_000)
	for _, tc := range []struct {
		name      string
		maxOut    int
		wantLimit string
	}{
		{"large checkpoint accepted without cap", 0, ""},
		{"explicit cap reports budget details", 9_000, "token_limit=9000"},
	} {
		model := testkit.NewScriptedModel(testkit.TextStep(largeContent))
		snap := (&agentmodel.ModelCall{Model: model, Messages: primary}).Snapshot()
		sum, _ := ModelSummarizer(ModelSummarizerConfig{})
		res, err := sum.Summarize(t.Context(), SummaryRequest{
			Messages: source, ModelSnapshot: snap, ContextWindowTokens: 1_000_000,
			SummaryLimitBytes: 256 << 10, HardLimitBytes: 1 << 20, MaxOutputTokens: tc.maxOut,
		})
		if tc.wantLimit != "" {
			if err == nil || !strings.Contains(err.Error(), "checkpoint exceeds output budget") || !strings.Contains(err.Error(), tc.wantLimit) {
				t.Fatalf("%s: res=%#v err=%v", tc.name, res, err)
			}
			continue
		}
		if err != nil || res.Summary != strings.TrimSpace(largeContent) {
			t.Fatalf("%s: err=%v len=%d", tc.name, err, len(res.Summary))
		}
		if got := model.Calls()[0].Options.MaxTokens; got == nil || *got != 40_000 {
			t.Fatalf("%s: max tokens=%v want 40000", tc.name, got)
		}
	}

	sum := &modelSummarizer{}
	for _, tc := range []struct {
		name string
		msg  *agentschema.Message
		want string
	}{
		{"wrong role", agentschema.UserMessage("bad"), "unexpected role"},
		{"tool calls", agentschema.AssistantMessage("", []agentschema.ToolCall{{ID: "c1", Function: agentschema.FunctionCall{Name: "read"}}}), "unexpected tool calls"},
		{"empty content", agentschema.AssistantMessage("   ", nil), "empty content"},
	} {
		m := testkit.NewScriptedModel(testkit.ModelStep{Message: tc.msg})
		snap := (&agentmodel.ModelCall{Model: m, Messages: []*agentschema.Message{agentschema.UserMessage("src")}}).Snapshot()
		if _, err := sum.complete(t.Context(), snap, SummaryRequest{SummaryLimitBytes: 4096}, 1000); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: err=%v want %q", tc.name, err, tc.want)
		}
	}
}
