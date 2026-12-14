package external

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"denova/config"
	agentrun "denova/internal/agents/run"
	externaljournal "denova/internal/agents/runtime/external/journal"
	"denova/internal/agents/session"

	agentschema "github.com/alfredxw/denova/agent/schema"
)

type stubBudgetAdapter struct {
	payload, reserve int
	run              func(context.Context, Input, Host) (Result, error)
}

func (stubBudgetAdapter) Version() string { return "stub-v1" }
func (a stubBudgetAdapter) PayloadBudget() (int, int, bool) {
	return a.payload, a.reserve, a.payload > 0
}
func (a stubBudgetAdapter) Run(ctx context.Context, in Input, host Host) (Result, error) {
	return a.run(ctx, in, host)
}

func TestHistoryPreparationCompactionAndImages(t *testing.T) {
	sel := config.RuntimeSelection{Kind: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "gpt-5.4"}}
	dir := t.TempDir()
	img := writeTestPNG(t, dir, "scene.png")

	t.Run("RollingColdBatchesPreserveImagesWithoutPathLeak", func(t *testing.T) {
		var calls int
		var sawImage, leakedPath bool
		var saved externaljournal.Checkpoint
		adapter := stubBudgetAdapter{run: func(_ context.Context, in Input, _ Host) (Result, error) {
			if in.Mode != OperationSummarize {
				t.Fatalf("unexpected mode %q", in.Mode)
			}
			calls++
			for _, m := range in.History {
				if strings.Contains(m.Text, dir) {
					leakedPath = true
				}
				if len(NativeImages(m.Attachments)) > 0 {
					sawImage = true
				}
			}
			return Result{Text: "summary-" + strings.Repeat("x", 10), Usage: &agentschema.TokenUsage{TotalTokens: 15}}, nil
		}}
		history := []Message{
			{Role: "user", Text: strings.Repeat("你", 20000), Cursor: 1, Attachments: []agentschema.Attachment{img}},
			{Role: "assistant", Text: strings.Repeat("好", 20000), Cursor: 2, ToolImages: []agentschema.Attachment{img}},
			{Role: "user", Text: "recent", Cursor: 3},
		}
		var usage *agentschema.TokenUsage
		out, err := (HistoryPreparation{
			Adapter: adapter, Input: Input{Selection: sel, Text: "Next", History: history, HistoryBoundary: "b1"},
			AddUsage:       func(u *agentschema.TokenUsage) { usage = AddUsage(usage, u) },
			SaveCheckpoint: func(cp externaljournal.Checkpoint) error { saved = cp; return nil },
		}).Prepare(t.Context())
		if err != nil {
			t.Fatalf("Prepare = %v", err)
		}
		if calls == 0 || !sawImage || leakedPath || saved.Summary == "" || saved.SourceStart != 1 || usage == nil || usage.TotalTokens == 0 {
			t.Fatalf("calls=%d sawImage=%v leaked=%v saved=%+v usage=%+v", calls, sawImage, leakedPath, saved, usage)
		}
		if len(out.History) == 0 || !strings.Contains(out.History[0].Text, "Canonical conversation checkpoint:") {
			t.Fatalf("expected checkpoint message at head of history: %+v", out.History)
		}

		// Reusing valid checkpoint skips summarization even if boundary label changes.
		calls = 0
		out2, err := (HistoryPreparation{
			Adapter: adapter, Checkpoint: &saved,
			Input: Input{Selection: sel, Text: "Next", History: history, HistoryBoundary: "b2"},
		}).Prepare(t.Context())
		if err != nil || calls != 0 || !strings.Contains(out2.History[0].Text, saved.Summary) {
			t.Fatalf("checkpoint reuse failed: calls=%d err=%v", calls, err)
		}
	})

	t.Run("MissingImageFailsFatallyAndSummaryRefusalDegrades", func(t *testing.T) {
		badImg := img
		badImg.RuntimePath = dir + "/missing.png"
		_, err := (HistoryPreparation{
			Adapter: adapterFunc(func(context.Context, Input, Host) (Result, error) { return Result{Text: "sum"}, nil }),
			Force:   true,
			Input:   Input{Selection: sel, Text: "now", History: []Message{{Role: "user", Text: "a", Cursor: 1, Attachments: []agentschema.Attachment{badImg}}, {Role: "user", Text: "b", Cursor: 2}}},
		}).Prepare(t.Context())
		if err == nil || errors.Is(err, ErrSummaryUnavailable) {
			t.Fatalf("missing image must fail fatally, got %v", err)
		}
		// Non-retryable provider refusal degrades to sending unreduced history without saving checkpoint.
		saved := false
		out, err := (HistoryPreparation{
			Adapter:        adapterFunc(func(context.Context, Input, Host) (Result, error) { return Result{}, errors.New("policy refused") }),
			Force:          true,
			SaveCheckpoint: func(externaljournal.Checkpoint) error { saved = true; return nil },
			Input:          Input{Selection: sel, Text: "now", History: []Message{{Role: "user", Text: "a", Cursor: 1}, {Role: "user", Text: "b", Cursor: 2}}},
		}).Prepare(t.Context())
		if err != nil || saved || len(out.History) != 2 {
			t.Fatalf("degrade failed: err=%v saved=%v len=%d", err, saved, len(out.History))
		}
		// Retryable error propagates instead of degrading.
		if _, err := (HistoryPreparation{
			Adapter: adapterFunc(func(context.Context, Input, Host) (Result, error) { return Result{}, RetryableError(errors.New("eof")) }),
			Force:   true,
			Input:   Input{Selection: sel, Text: "now", History: []Message{{Role: "user", Text: "a", Cursor: 1}, {Role: "user", Text: "b", Cursor: 2}}},
		}).Prepare(t.Context()); !IsRetryable(err) {
			t.Fatalf("retryable error should propagate, got %v", err)
		}
	})

	t.Run("CompactSessionAndStandaloneCheckpoint", func(t *testing.T) {
		_, req, _ := operationFixture(t)
		cacheRoot := t.TempDir()
		rt := &Runtime{
			Selection: config.RuntimeSelection{Kind: config.RuntimeGrok, Grok: &config.GrokRuntimeSettings{Model: "grok-4"}},
			CacheRoot: cacheRoot,
			Acquire: func(context.Context) (Adapter, func(), error) {
				return adapterFunc(func(_ context.Context, in Input, _ Host) (Result, error) {
					return Result{Text: "checkpointed", Settled: true}, nil
				}), func() {}, nil
			},
		}
		req.Runtime = rt
		req.Input.Selection = rt.Selection
		req.LoadHistory = func(context.Context) ([]Message, error) {
			return []Message{{Role: "user", Text: "m1", Cursor: 1}, {Role: "assistant", Text: "m2", Cursor: 2}}, nil
		}
		res, err := CompactSession(t.Context(), req, func(ctx context.Context, p HistoryPreparation) (Input, error) {
			p.SaveCheckpoint = func(cp externaljournal.Checkpoint) error {
				return SaveStandaloneCheckpoint(ctx, req.Session, cp)
			}
			return p.Prepare(ctx)
		})
		if err != nil || !res.Triggered || res.RuntimeManaged {
			t.Fatalf("CompactSession(checkpoint) = %+v, %v", res, err)
		}
		// Provider-managed compaction requires completion event.
		if !ProviderCompactionSupported(config.RuntimeCodex) || ProviderCompactionSupported(config.RuntimeAntigravity) || ProviderCompactionSupported(config.RuntimeGrok) {
			t.Fatal("unexpected ProviderCompactionSupported matrix")
		}
		obs := &MaintenanceObserver{Append: func(session.DisplayEvent) error { return nil }}
		_ = obs.Emit(agentrun.Event{Type: "context_compaction", Data: map[string]any{"id": "c1", "status": "completed", "phase": "agent"}})
		if !obs.Completed {
			t.Fatal("MaintenanceObserver did not record completion")
		}
		if _, err := obs.CallTool(t.Context(), ToolCall{ID: "1", Name: "x", Arguments: json.RawMessage(`{}`)}); err == nil {
			t.Fatal("MaintenanceObserver must block tool calls")
		}
	})
}

func writeTestPNG(t *testing.T, dir, name string) agentschema.Attachment {
	t.Helper()
	// Minimal 1x1 valid PNG.
	pngBytes := []byte{
		0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01, 0x08, 0x02, 0x00, 0x00, 0x00, 0x90, 0x77, 0x53,
		0xde, 0x00, 0x00, 0x00, 0x0c, 0x49, 0x44, 0x41, 0x54, 0x08, 0xd7, 0x63, 0xf8, 0xcf, 0xc0, 0x00,
		0x00, 0x03, 0x01, 0x01, 0x00, 0x18, 0xdd, 0x8d, 0xb0, 0x00, 0x00, 0x00, 0x00, 0x49, 0x45, 0x4e,
		0x44, 0xae, 0x42, 0x60, 0x82,
	}
	path := dir + "/" + name
	if err := os.WriteFile(path, pngBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(pngBytes)
	return agentschema.Attachment{ID: "id-" + name, Name: name, Path: "attachments/" + name, RuntimePath: path, MediaType: "image/png", Size: int64(len(pngBytes)), SHA256: hex.EncodeToString(sum[:])}
}
