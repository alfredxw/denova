package agentruntime

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"denova/config"
	agentchat "denova/internal/agents/chat"
	agentcompaction "denova/internal/agents/context/compaction"
	"denova/internal/agents/conversationconfig"
	agentexecution "denova/internal/agents/execution"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/runtime/external"
	"denova/internal/agents/session"
	"denova/internal/agents/sessionjournal"
	"denova/internal/interactive"

	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

type cycleFunc func(context.Context) agentrun.Outcome

func (fn cycleFunc) Wait(ctx context.Context) agentrun.Outcome { return fn(ctx) }

func writingCoordinator(t *testing.T, dir string) (*Engines, *session.Session, *ExternalCoordinator, agentrun.Options) {
	t.Helper()
	store, err := session.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	cfg := conversationconfig.Config{AgentKind: config.AgentKindIDE, Runtime: &config.RuntimeSelection{Kind: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "m1"}}}
	sess, err := store.GetOrCreateWithRuntimeConfig("s1", cfg)
	if err != nil {
		t.Fatal(err)
	}
	opts := agentrun.Options{ProjectID: "p1", AgentKind: config.AgentKindIDE, SessionID: sess.ID, Mode: "ide"}
	st, err := SessionState(opts, sess)
	if err != nil {
		t.Fatal(err)
	}
	engines := NewEngines()
	t.Cleanup(func() { _ = engines.Close() })
	ctrl, err := engines.ExternalControl(opts, st)
	if err != nil {
		t.Fatal(err)
	}
	return engines, sess, ctrl, opts
}

func TestExternalCoordinatorPauseQueueReopenAndResume(t *testing.T) {
	dir := t.TempDir()
	_, _, ctrl, opts := writingCoordinator(t, dir)
	started := make(chan struct{})
	run, err := ctrl.Start(t.Context(), ExternalCycleInput{
		Request:  agentchat.ChatRequest{CommandID: "c1", Message: "first"},
		Delivery: agentrun.DeliveryNextTurn,
	}, func(ctx context.Context, in ExternalCycleInput, emit func(agentrun.Event), _ func(context.Context, *external.RuntimeSession) error) (ExternalCycle, error) {
		close(started)
		return cycleFunc(func(ctx context.Context) agentrun.Outcome {
			<-ctx.Done()
			return agentrun.Outcome{Status: agentrun.OutcomeSuspended, Error: context.Cause(ctx)}
		}), nil
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan agentrun.Outcome, 1)
	go func() { done <- run.Wait(t.Context()) }()
	<-started

	// Queue follow-up, cancel a second queued item, then suspend.
	if _, err := ctrl.Submit(t.Context(), Command{Kind: agentexecution.CommandFollowUp, CommandID: "q1", OperationID: run.Receipt().OperationID, Input: agentchat.ChatRequest{Message: "follow"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := ctrl.Submit(t.Context(), Command{Kind: agentexecution.CommandNextTurn, CommandID: "q2", OperationID: run.Receipt().OperationID, Input: agentchat.ChatRequest{Message: "drop"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := ctrl.Submit(t.Context(), Command{Kind: agentexecution.CommandCancelQueued, CommandID: "cq2", OperationID: run.Receipt().OperationID, TargetCommandID: "q2"}); err != nil {
		t.Fatal(err)
	}
	if _, err := ctrl.Submit(t.Context(), Command{Kind: agentexecution.CommandSuspend, CommandID: "pause1", OperationID: run.Receipt().OperationID}); err != nil {
		t.Fatal(err)
	}
	if out := <-done; out.Status != agentrun.OutcomeSuspended {
		t.Fatalf("pause outcome = %+v", out)
	}
	// Starting a new command while paused reports ErrOperationPaused.
	if _, err := ctrl.Start(t.Context(), ExternalCycleInput{Request: agentchat.ChatRequest{CommandID: "c2", Message: "new"}}, nil, nil); !errors.Is(err, ErrOperationPaused) {
		t.Fatalf("Start while paused err = %v; want ErrOperationPaused", err)
	}

	// Cold reopen with a brand-new Engines instance recovers suspended phase + queued follow-up.
	_, _, ctrl2, _ := writingCoordinator(t, dir)
	status, err := ctrl2.Status(t.Context())
	if err != nil || status.Phase != agentrun.RunPhaseSuspended || len(status.Queue) != 1 || status.Queue[0].CommandID != "q1" {
		t.Fatalf("reopened status = %+v, %v", status, err)
	}
	actions := agentexecution.RuntimeRecoveryActions(status)
	var resumeAct agentexecution.RuntimeRecoveryAction
	for _, a := range actions {
		if a.Kind == agentexecution.RuntimeRecoveryResume {
			resumeAct = a
		}
	}
	var seen []string
	resumed, err := ctrl2.Resume(t.Context(), resumeAct, func(_ context.Context, in ExternalCycleInput, emit func(agentrun.Event), _ func(context.Context, *external.RuntimeSession) error) (ExternalCycle, error) {
		seen = append(seen, in.Request.CommandID)
		return cycleFunc(func(context.Context) agentrun.Outcome {
			return agentrun.Outcome{Status: agentrun.OutcomeCompleted}
		}), nil
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if out := resumed.Wait(t.Context()); out.Status != agentrun.OutcomeCompleted {
		t.Fatalf("resumed outcome = %+v", out)
	}
	if len(seen) != 2 || seen[0] != "c1" || seen[1] != "q1" {
		t.Fatalf("resumed cycles = %v; want [c1 q1]", seen)
	}
	if status, err := ctrl2.Status(t.Context()); err != nil || status.Phase != agentrun.RunPhaseIdle {
		t.Fatalf("final status = %+v, %v; want idle", status, err)
	}
	// Verify receipts are stored separately so active control snapshot stays compact.
	_ = opts
	raw, ok, err := ctrl2.store.Read(t.Context(), externalControlCapability)
	if err != nil || !ok || len(raw) > 2048 {
		t.Fatalf("active control snapshot bloated: len=%d err=%v", len(raw), err)
	}
}

func TestExternalCoordinatorAbortBindingsAndGameDetach(t *testing.T) {
	store := interactive.NewStore(t.TempDir())
	defer store.Close()
	story, err := store.CreateStory(interactive.CreateStoryRequest{Title: "Game Detach", StoryTellerID: "classic"})
	if err != nil {
		t.Fatal(err)
	}
	opts := agentrun.Options{ProjectID: "p-game", AgentKind: config.AgentKindInteractiveStory, StoryID: story.ID, BranchID: "main", Mode: "interactive"}
	st, err := GameState(opts, store)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ObservePlan(t.Context(), external.PlanEvent([]agentevent.TodoItem{{ID: "1", Text: "Explore", Status: agentevent.TodoPending}})); err != nil {
		t.Fatal(err)
	}
	engines := NewEngines()
	defer engines.Close()
	ctrl, err := engines.ExternalControl(opts, st)
	if err != nil {
		t.Fatal(err)
	}

	// Pause a cycle with BoundCommandID, verify cold reopen from ONLY story JSONL, then recovery-abort & check AbortedRecoveryInputCommandID.
	run, err := ctrl.Start(t.Context(), ExternalCycleInput{
		Request:        agentchat.ChatRequest{CommandID: "turn-2", Message: "open"},
		BoundCommandID: "turn-original",
	}, func(ctx context.Context, _ ExternalCycleInput, _ func(agentrun.Event), _ func(context.Context, *external.RuntimeSession) error) (ExternalCycle, error) {
		return cycleFunc(func(context.Context) agentrun.Outcome {
			return agentrun.Outcome{Status: agentrun.OutcomeFailed, Error: errors.New("hard")}
		}), nil
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if out := run.Wait(t.Context()); out.Status != agentrun.OutcomeSuspended {
		t.Fatalf("expected suspended after failure, got %+v", out)
	}
	// Detach rejects mismatched commandID and preserves paused state when commit callback fails.
	if err := ctrl.DetachSuspendedGameForEngineSwitch(t.Context(), "wrong-id"); !errors.Is(err, ErrOperationActive) {
		t.Fatalf("mismatch detach err = %v; want ErrOperationActive", err)
	}
	if err := ctrl.DetachSuspendedGameInTransaction(t.Context(), "turn-2", func(func(sessionjournal.CapabilityReader) (map[string]json.RawMessage, error)) error {
		return errors.New("tx failed")
	}); err == nil {
		t.Fatal("expected tx failure")
	}
	// Copy ONLY story JSONL into a fresh root to prove zero sidecar dependency.
	_ = store.Close()
	rel := filepath.Join("interactive", "story", "story-"+story.ID+".jsonl")
	rawJSONL, err := os.ReadFile(filepath.Join(store.Root(), rel))
	if err != nil {
		t.Fatal(err)
	}
	dest := t.TempDir()
	_ = os.MkdirAll(filepath.Dir(filepath.Join(dest, rel)), 0o700)
	_ = os.WriteFile(filepath.Join(dest, rel), rawJSONL, 0o600)
	reopened := interactive.NewStore(dest)
	defer reopened.Close()
	st2, _ := GameState(opts, reopened)
	if items, err := st2.Plan(t.Context()); err != nil || len(items) != 1 {
		t.Fatalf("reopened plan = %+v, %v", items, err)
	}
	ctrl2, _ := NewEngines().ExternalControl(opts, st2)
	status, err := ctrl2.Status(t.Context())
	if err != nil || status.Phase != agentrun.RunPhaseSuspended {
		t.Fatalf("reopened game status = %+v, %v", status, err)
	}
	var abortAct agentexecution.RuntimeRecoveryAction
	for _, a := range agentexecution.RuntimeRecoveryActions(status) {
		if a.Kind == agentexecution.RuntimeRecoveryAbort {
			abortAct = a
		}
	}
	abortedRun, err := ctrl2.Resume(t.Context(), abortAct, nil, nil)
	if err != nil || abortedRun.Wait(t.Context()).Status != agentrun.OutcomeAborted {
		t.Fatalf("recovery abort = %v", err)
	}
	if boundID, err := ctrl2.AbortedRecoveryInputCommandID(t.Context(), abortAct); err != nil || boundID != "turn-original" {
		t.Fatalf("AbortedRecoveryInputCommandID = %q, %v; want turn-original", boundID, err)
	}
}

func TestExternalCoordinatorRetryGoalAndMaintain(t *testing.T) {
	origBackoff := retryBackoff
	retryBackoff = 5 * time.Millisecond
	defer func() { retryBackoff = origBackoff }()

	_, _, ctrl, _ := writingCoordinator(t, t.TempDir())
	// Set active goal on Writing session.
	if _, err := ctrl.store.UpdateGoal(t.Context(), agentschema.GoalMutation{Kind: agentschema.GoalSet, Objective: "Finish chapter"}); err != nil {
		t.Fatal(err)
	}
	var attempts atomic.Int32
	var evalCount atomic.Int32
	run, err := ctrl.Start(t.Context(), ExternalCycleInput{
		Request: agentchat.ChatRequest{CommandID: "goal-run", Message: "write"},
	}, func(_ context.Context, in ExternalCycleInput, _ func(agentrun.Event), after func(context.Context, *external.RuntimeSession) error) (ExternalCycle, error) {
		n := attempts.Add(1)
		return cycleFunc(func(ctx context.Context) agentrun.Outcome {
			if n == 1 {
				return agentrun.Outcome{Status: agentrun.OutcomeFailed, Error: external.RetryableError(errors.New("transient eof"))}
			}
			rt := &external.Runtime{
				Selection: config.RuntimeSelection{Kind: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "m1"}},
				CacheRoot: t.TempDir(),
				Acquire: func(context.Context) (external.Adapter, func(), error) {
					return stubAdapter(func(_ context.Context, ev external.Input, _ external.Host) (external.Result, error) {
						if ev.Mode == external.OperationEvaluate {
							if evalCount.Add(1) == 1 {
								return external.Result{Text: `{"verdict":"continue","reason":"needs polish","next_instruction":"polish"}`, Settled: true}, nil
							}
							return external.Result{Text: `{"verdict":"complete","reason":"verified","next_instruction":""}`, Settled: true}, nil
						}
						return external.Result{SessionID: "s-eval", Text: "ok", Settled: true}, nil
					}), func() {}, nil
				},
			}
			res, err := rt.Run(ctx, external.SessionRequest{Key: "k", Boundary: "b", Input: external.Input{Text: "seed"}}, noopHost{})
			if err != nil {
				return agentrun.Outcome{Status: agentrun.OutcomeFailed, Error: err}
			}
			defer res.Session.Close()
			if err := after(ctx, res.Session); err != nil {
				return agentrun.Outcome{Status: agentrun.OutcomeFailed, Error: err}
			}
			return agentrun.Outcome{Status: agentrun.OutcomeCompleted}
		}), nil
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if out := run.Wait(t.Context()); out.Status != agentrun.OutcomeCompleted {
		t.Fatalf("retry+goal outcome = %+v", out)
	}
	if attempts.Load() != 3 || evalCount.Load() != 2 {
		t.Fatalf("attempts=%d evalCount=%d; want 3, 2", attempts.Load(), evalCount.Load())
	}
	goal, ok, err := ctrl.store.Goal(t.Context())
	if err != nil || !ok || goal.Active() {
		t.Fatalf("goal should be completed, got %+v ok=%v err=%v", goal, ok, err)
	}

	// Maintain is idempotent by commandID.
	runs := 0
	r1, err := ctrl.Maintain(t.Context(), "maint-1", func() (agentcompaction.Result, error) {
		runs++
		return agentcompaction.Result{Triggered: true}, nil
	})
	r2, err2 := ctrl.Maintain(t.Context(), "maint-1", func() (agentcompaction.Result, error) {
		runs++
		return agentcompaction.Result{Triggered: false}, nil
	})
	if err != nil || err2 != nil || runs != 1 || !r1.Triggered || r1 != r2 {
		t.Fatalf("Maintain idempotency failed: runs=%d r1=%+v r2=%+v", runs, r1, r2)
	}
}

type stubAdapter func(context.Context, external.Input, external.Host) (external.Result, error)

func (stubAdapter) Version() string { return "stub-v1" }
func (fn stubAdapter) Run(ctx context.Context, in external.Input, host external.Host) (external.Result, error) {
	return fn(ctx, in, host)
}

type noopHost struct{}

func (noopHost) Emit(agentrun.Event) error { return nil }
func (noopHost) CallTool(context.Context, external.ToolCall) (external.ToolResult, error) {
	return external.ToolResult{}, nil
}
