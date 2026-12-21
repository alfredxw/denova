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
	"denova/internal/agents/runtime/external/claude"
	"denova/internal/agents/runtime/external/codex"
	externaljournal "denova/internal/agents/runtime/external/journal"
	"denova/internal/agents/session"
	"denova/internal/agents/sessionjournal"
	"denova/internal/interactive"
	"denova/internal/statistics"

	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func mustV[T any](v T, err error) func(*testing.T) T {
	return func(t *testing.T) T {
		t.Helper()
		must(t, err)
		return v
	}
}

type fakeConn struct {
	state                   external.ConnectionState
	models                  external.Models
	modelsErr               error
	checks, lookups, closes int
	probeCalls              int
	readyOnProbe            bool
}

func (*fakeConn) Version() string { return "fake-v1" }
func (*fakeConn) Run(context.Context, external.Input, external.Host) (external.Result, error) {
	return external.Result{Text: "ok", Usage: &agentschema.TokenUsage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15}}, nil
}
func (c *fakeConn) Status() external.ConnectionState { return c.state }
func (c *fakeConn) Check(context.Context) (external.ConnectionState, error) {
	c.checks++
	return c.state, nil
}
func (c *fakeConn) Models(context.Context) (external.Models, error) {
	c.lookups++
	return c.models, c.modelsErr
}
func (c *fakeConn) Close() error {
	c.closes++
	c.state = external.ConnectionState{Status: "unavailable", ReasonKey: "agentRuntime.connectionLost"}
	return nil
}

type fakeProbeConn struct{ *fakeConn }

func (c *fakeProbeConn) Probe(context.Context) (external.ConnectionState, external.Models, error) {
	c.probeCalls++
	if c.readyOnProbe {
		c.state = external.ConnectionState{Status: "ready"}
	}
	return c.state, c.models, c.modelsErr
}

type cycleFunc func(context.Context) agentrun.Outcome

func (fn cycleFunc) Wait(ctx context.Context) agentrun.Outcome { return fn(ctx) }

type stubAdapter func(context.Context, external.Input, external.Host) (external.Result, error)

func (stubAdapter) Version() string { return "stub-v1" }
func (fn stubAdapter) Run(ctx context.Context, in external.Input, host external.Host) (external.Result, error) {
	return fn(ctx, in, host)
}

func writingCoordinator(t *testing.T, dir string) (*Engines, *session.Session, *ExternalCoordinator, agentrun.Options) {
	t.Helper()
	store := mustV(session.NewStore(dir))(t)
	t.Cleanup(func() { _ = store.Close() })
	cfg := conversationconfig.Config{AgentKind: config.AgentKindIDE, Runtime: &config.RuntimeSelection{Kind: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "m1"}}}
	sess := mustV(store.GetOrCreateWithRuntimeConfig("s1", cfg))(t)
	opts := agentrun.Options{ProjectID: "p1", AgentKind: config.AgentKindIDE, SessionID: sess.ID, Mode: "ide"}
	st := mustV(SessionState(opts, sess))(t)
	engines := NewEngines()
	t.Cleanup(func() { _ = engines.Close() })
	return engines, sess, mustV(engines.ExternalControl(opts, st))(t), opts
}

func findRecovery(status agentrun.RuntimeStatus, kind agentexecution.RuntimeRecoveryActionKind) (act agentexecution.RuntimeRecoveryAction) {
	for _, a := range agentexecution.RuntimeRecoveryActions(status) {
		if a.Kind == kind {
			return a
		}
	}
	return act
}

func TestEnginesCatalogCachingBackoffAndAPIProfiles(t *testing.T) {
	engines := NewEngines()
	defer engines.Close()
	starts := 0
	conn := &fakeConn{
		state:  external.ConnectionState{Status: "ready"},
		models: external.Models{Items: []external.Model{{ID: "m1", Efforts: []string{"medium", "high"}}}},
	}
	engines.entries[config.RuntimeCodex].factory = func(context.Context) (external.Connection, error) { starts++; return conn, nil }

	if cat := engines.Catalog(); starts != 0 || len(cat) != 5 || cat[1].Status != "unchecked" {
		t.Fatalf("Catalog probed lazily: starts=%d cat=%+v", starts, cat)
	}
	if _, err := engines.Models(t.Context(), config.RuntimeCodex); !errors.Is(err, ErrEngineNotReady) || starts != 0 {
		t.Fatalf("Models should read cache only: err=%v starts=%d", err, starts)
	}
	if _, err := engines.Check(t.Context(), config.RuntimeNative); err != nil || starts != 0 {
		t.Fatalf("Check(Native) should not spawn external process: %v", err)
	}

	sel := config.RuntimeSelection{Kind: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "m1", Effort: "high"}}
	adapter, release, err := engines.Acquire(t.Context(), sel, config.Config{})
	if err != nil || adapter != conn || starts != 1 || conn.lookups != 1 {
		t.Fatalf("Acquire = err=%v starts=%d lookups=%d", err, starts, conn.lookups)
	}
	if err := engines.ValidateSelection(t.Context(), sel); err != nil || conn.lookups != 1 {
		t.Fatalf("ValidateSelection should reuse cache: err=%v lookups=%d", err, conn.lookups)
	}
	if _, err := engines.Check(t.Context(), config.RuntimeCodex); err != nil || conn.closes != 0 || starts != 1 {
		t.Fatalf("Check replaced leased connection: closes=%d starts=%d err=%v", conn.closes, starts, err)
	}
	release()

	engines.entries[config.RuntimeCodex].modelsExpiry = time.Now().Add(-time.Minute)
	conn.modelsErr = errors.New("temporary outage")
	must(t, engines.ValidateSelection(t.Context(), sel))

	engines.entries[config.RuntimeGrok].factory = func(context.Context) (external.Connection, error) {
		return &fakeProbeConn{&fakeConn{state: external.ConnectionState{Status: "unchecked"}, models: external.Models{Items: []external.Model{{ID: "grok-4"}}}, readyOnProbe: true}}, nil
	}
	if desc, err := engines.Check(t.Context(), config.RuntimeGrok); err != nil || desc.Status != "ready" {
		t.Fatalf("CatalogProbe Check = %+v, %v", desc, err)
	}

	signedOut := &fakeConn{state: external.ConnectionState{Status: "auth_required"}}
	engines.entries[config.RuntimeClaude].factory = func(context.Context) (external.Connection, error) { return signedOut, nil }
	_, _ = engines.Check(t.Context(), config.RuntimeClaude)
	before := signedOut.checks
	if err := engines.ValidateSelection(t.Context(), config.RuntimeSelection{Kind: config.RuntimeClaude, Claude: &config.ClaudeRuntimeSettings{Model: "sonnet"}}); !errors.Is(err, ErrEngineNotReady) || signedOut.checks != before {
		t.Fatalf("signed-out backoff failed: err=%v checks=%d->%d", err, before, signedOut.checks)
	}

	apiCalls, apiConn := 0, (*fakeConn)(nil)
	engines.apiFactory = func(context.Context, config.RuntimeID, config.ResolvedModelSettings) (external.Connection, error) {
		apiCalls++
		apiConn = &fakeConn{state: external.ConnectionState{Status: "ready"}}
		return apiConn, nil
	}
	cfg := config.Config{
		ModelProfiles:  []config.ModelProfileSettings{{ID: "p-api", EndpointID: "ep-api", Model: "claude-custom"}},
		ModelEndpoints: []config.ModelEndpointSettings{{ID: "ep-api", Provider: "anthropic", BaseURL: "https://api.example.com", APIKey: "k-test"}},
	}
	_, releaseAPI, err := engines.Acquire(t.Context(), config.RuntimeSelection{Kind: config.RuntimeClaude, Claude: &config.ClaudeRuntimeSettings{ProfileID: "p-api"}}, cfg)
	if err != nil || apiCalls != 1 {
		t.Fatalf("API Acquire = err=%v calls=%d", err, apiCalls)
	}
	releaseAPI()
	if apiConn.closes != 1 || VersionUnsupportedReasonKey(codex.ErrVersionUnsupported) == "" || VersionUnsupportedReasonKey(claude.ErrVersionUnsupported) == "" {
		t.Fatalf("API release closes=%d or missing version keys", apiConn.closes)
	}
}

func TestSessionGoalGuardsEngineSwitchAndStatistics(t *testing.T) {
	for _, tc := range []struct {
		kind    string
		runtime config.RuntimeID
		want    bool
	}{
		{config.AgentKindInteractiveStory, config.RuntimeNative, false},
		{config.AgentKindInteractiveStory, config.RuntimeCodex, false},
		{config.AgentKindIDE, config.RuntimeGrok, false},
		{config.AgentKindIDE, config.RuntimeAntigravity, false},
		{config.AgentKindIDE, config.RuntimeCodex, true},
		{config.AgentKindGeneral, config.RuntimeClaude, true},
	} {
		if got := engineDescriptor(tc.runtime).ForAgent(tc.kind).Goal; got != tc.want {
			t.Fatalf("ForAgent(%s, %s).Goal = %v; want %v", tc.runtime, tc.kind, got, tc.want)
		}
		if !tc.want {
			sess := &Session{options: agentrun.Options{AgentKind: tc.kind}, selection: config.RuntimeSelection{Kind: tc.runtime}}
			if _, _, err := sess.Goal(t.Context()); !errors.Is(err, conversationconfig.ErrRuntimeCapabilityUnsupported) {
				t.Fatalf("Session.Goal(%s,%s) err = %v", tc.kind, tc.runtime, err)
			}
			if _, err := sess.UpdateGoal(t.Context(), agentschema.GoalMutation{Kind: agentschema.GoalSet, Objective: "x"}); !errors.Is(err, conversationconfig.ErrRuntimeCapabilityUnsupported) {
				t.Fatalf("Session.UpdateGoal(%s,%s) err = %v", tc.kind, tc.runtime, err)
			}
		}
	}

	proj := ProjectAgentConfiguration(config.Settings{AgentRuntimes: config.AgentRuntimeSettings{IDE: &config.RuntimePreferences{Selected: config.RuntimeCodex}}})
	if proj[config.AgentKindIDE].Selected != config.RuntimeCodex || len(proj[config.AgentKindIDE].ToolManifest) == 0 {
		t.Fatalf("unexpected IDE projection: %+v", proj[config.AgentKindIDE])
	}

	dir := t.TempDir()
	engines, sess, _, opts := writingCoordinator(t, dir)
	nativeRT := agentexecution.NewEphemeralRuntime()
	defer nativeRT.Close(t.Context())
	sel := config.RuntimeSelection{Kind: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "m1"}}
	recAcc, _ := externaljournal.NewRecord(externaljournal.OperationAccepted, "op-stale", 1, externaljournal.Accepted{CommandID: "c-stale", Fingerprint: "fp", Runtime: sel, InputMessageID: "m-stale"})
	recTool, _ := externaljournal.NewRecord(externaljournal.ToolStarted, "op-stale", 1, externaljournal.StartedTool{ExecutionID: "e-stale", Tool: "write", Arguments: json.RawMessage(`{}`), Recovery: externaljournal.NonReplayable})
	_ = sess.UpdateExternal(t.Context(), 1, func(session.ExternalState) (session.ExternalTransaction, error) {
		return session.ExternalTransaction{Records: []externaljournal.Record{recAcc, recTool}, Message: agentschema.UserMessage("x"), Metadata: session.MessageMetadata{MessageID: "m-stale"}}, nil
	})
	nextCfg := conversationconfig.Config{AgentKind: config.AgentKindIDE, ProfileID: "default", ApprovalMode: config.AgentApprovalWrite}
	mustV(engines.ApplyEngineSelection(t.Context(), nativeRT, sess, opts, nextCfg, 1, config.Config{Workspace: t.TempDir(), ProjectStoreDir: dir}))(t)
	if _, err := engines.AdmitExecution(t.Context(), sess, &sel); !errors.Is(err, conversationconfig.ErrRevisionConflict) {
		t.Fatalf("AdmitExecution stale = %v", err)
	}

	defer statistics.SetEnabled(statistics.SetEnabled(true))
	statsRoot := t.TempDir()
	_, _ = observeAdapter(stubAdapter(func(context.Context, external.Input, external.Host) (external.Result, error) {
		return external.Result{}, external.ErrSessionUnavailable
	}), config.Config{ProjectStoreDir: statsRoot}, sel).Run(t.Context(), external.Input{}, external.MaintenanceHost{})
	mustV(observeAdapter(&fakeConn{}, config.Config{ProjectStoreDir: statsRoot}, sel).Run(t.Context(), external.Input{}, external.MaintenanceHost{}))(t)
	var calls []statistics.Call
	if err := statistics.ReadCalls(statsRoot, time.Now().Add(-time.Hour), time.Now().Add(time.Hour), func(c statistics.Call) { calls = append(calls, c) }); err != nil || len(calls) != 1 || calls[0].Usage == nil || calls[0].Usage.Total != 15 {
		t.Fatalf("statistics calls = %+v, %v", calls, err)
	}
}

func TestExternalCoordinatorPauseQueueReopenAndResume(t *testing.T) {
	dir := t.TempDir()
	_, _, ctrl, _ := writingCoordinator(t, dir)
	started := make(chan struct{})
	run := mustV(ctrl.Start(t.Context(), ExternalCycleInput{Request: agentchat.ChatRequest{CommandID: "c1", Message: "first"}, Delivery: agentrun.DeliveryNextTurn}, func(ctx context.Context, _ ExternalCycleInput, _ func(agentrun.Event), _ func(context.Context, *external.RuntimeSession) error) (ExternalCycle, error) {
		close(started)
		return cycleFunc(func(ctx context.Context) agentrun.Outcome {
			<-ctx.Done()
			return agentrun.Outcome{Status: agentrun.OutcomeSuspended, Error: context.Cause(ctx)}
		}), nil
	}, nil))(t)
	done := make(chan agentrun.Outcome, 1)
	go func() { done <- run.Wait(t.Context()) }()
	<-started

	opID := run.Receipt().OperationID
	mustV(ctrl.Submit(t.Context(), Command{Kind: agentexecution.CommandFollowUp, CommandID: "q1", OperationID: opID, Input: agentchat.ChatRequest{Message: "follow"}}))(t)
	mustV(ctrl.Submit(t.Context(), Command{Kind: agentexecution.CommandNextTurn, CommandID: "q2", OperationID: opID, Input: agentchat.ChatRequest{Message: "drop"}}))(t)
	mustV(ctrl.Submit(t.Context(), Command{Kind: agentexecution.CommandCancelQueued, CommandID: "cq2", OperationID: opID, TargetCommandID: "q2"}))(t)
	mustV(ctrl.Submit(t.Context(), Command{Kind: agentexecution.CommandSuspend, CommandID: "pause1", OperationID: opID}))(t)
	if out := <-done; out.Status != agentrun.OutcomeSuspended {
		t.Fatalf("pause outcome = %+v", out)
	}
	if _, err := ctrl.Start(t.Context(), ExternalCycleInput{Request: agentchat.ChatRequest{CommandID: "c2", Message: "new"}}, nil, nil); !errors.Is(err, ErrOperationPaused) {
		t.Fatalf("Start while paused = %v", err)
	}

	_, _, ctrl2, _ := writingCoordinator(t, dir)
	status := mustV(ctrl2.Status(t.Context()))(t)
	if status.Phase != agentrun.RunPhaseSuspended || len(status.Queue) != 1 || status.Queue[0].CommandID != "q1" {
		t.Fatalf("reopened status = %+v", status)
	}
	var seen []string
	resumed := mustV(ctrl2.Resume(t.Context(), findRecovery(status, agentexecution.RuntimeRecoveryResume), func(_ context.Context, in ExternalCycleInput, _ func(agentrun.Event), _ func(context.Context, *external.RuntimeSession) error) (ExternalCycle, error) {
		seen = append(seen, in.Request.CommandID)
		return cycleFunc(func(context.Context) agentrun.Outcome { return agentrun.Outcome{Status: agentrun.OutcomeCompleted} }), nil
	}, nil))(t)
	if out := resumed.Wait(t.Context()); out.Status != agentrun.OutcomeCompleted || len(seen) != 2 || seen[0] != "c1" || seen[1] != "q1" {
		t.Fatalf("resumed = %+v seen=%v", out, seen)
	}
	if st := mustV(ctrl2.Status(t.Context()))(t); st.Phase != agentrun.RunPhaseIdle {
		t.Fatalf("final status = %+v", st)
	}
	if raw, ok, err := ctrl2.store.Read(t.Context(), externalControlCapability); err != nil || !ok || len(raw) > 2048 {
		t.Fatalf("active control snapshot bloated: len=%d err=%v", len(raw), err)
	}
}

func TestExternalCoordinatorAbortBindingsAndGameDetach(t *testing.T) {
	store := interactive.NewStore(t.TempDir())
	defer store.Close()
	story := mustV(store.CreateStory(interactive.CreateStoryRequest{Title: "Game Detach", StoryTellerID: "classic"}))(t)
	opts := agentrun.Options{ProjectID: "p-game", AgentKind: config.AgentKindInteractiveStory, StoryID: story.ID, BranchID: "main", Mode: "interactive"}
	st := mustV(GameState(opts, store))(t)
	must(t, st.ObservePlan(t.Context(), external.PlanEvent([]agentevent.TodoItem{{ID: "1", Text: "Explore", Status: agentevent.TodoPending}})))
	engines := NewEngines()
	defer engines.Close()
	ctrl := mustV(engines.ExternalControl(opts, st))(t)

	run := mustV(ctrl.Start(t.Context(), ExternalCycleInput{Request: agentchat.ChatRequest{CommandID: "turn-2", Message: "open"}, BoundCommandID: "turn-original"}, func(context.Context, ExternalCycleInput, func(agentrun.Event), func(context.Context, *external.RuntimeSession) error) (ExternalCycle, error) {
		return cycleFunc(func(context.Context) agentrun.Outcome {
			return agentrun.Outcome{Status: agentrun.OutcomeFailed, Error: errors.New("hard")}
		}), nil
	}, nil))(t)
	if out := run.Wait(t.Context()); out.Status != agentrun.OutcomeSuspended {
		t.Fatalf("expected suspended after failure, got %+v", out)
	}
	if err := ctrl.DetachSuspendedGameForEngineSwitch(t.Context(), "wrong-id"); !errors.Is(err, ErrOperationActive) {
		t.Fatalf("mismatch detach err = %v", err)
	}
	if err := ctrl.DetachSuspendedGameInTransaction(t.Context(), "turn-2", func(func(sessionjournal.CapabilityReader) (map[string]json.RawMessage, error)) error {
		return errors.New("tx failed")
	}); err == nil {
		t.Fatal("expected tx failure")
	}
	_ = store.Close()
	rel := filepath.Join("interactive", "story", "story-"+story.ID+".jsonl")
	rawJSONL := mustV(os.ReadFile(filepath.Join(store.Root(), rel)))(t)
	dest := t.TempDir()
	_ = os.MkdirAll(filepath.Dir(filepath.Join(dest, rel)), 0o700)
	_ = os.WriteFile(filepath.Join(dest, rel), rawJSONL, 0o600)
	reopened := interactive.NewStore(dest)
	defer reopened.Close()
	st2 := mustV(GameState(opts, reopened))(t)
	if items := mustV(st2.Plan(t.Context()))(t); len(items) != 1 {
		t.Fatalf("reopened plan = %+v", items)
	}
	ctrl2 := mustV(NewEngines().ExternalControl(opts, st2))(t)
	status := mustV(ctrl2.Status(t.Context()))(t)
	if status.Phase != agentrun.RunPhaseSuspended {
		t.Fatalf("reopened game status = %+v", status)
	}
	abortAct := findRecovery(status, agentexecution.RuntimeRecoveryAbort)
	if mustV(ctrl2.Resume(t.Context(), abortAct, nil, nil))(t).Wait(t.Context()).Status != agentrun.OutcomeAborted {
		t.Fatal("recovery abort failed")
	}
	if boundID := mustV(ctrl2.AbortedRecoveryInputCommandID(t.Context(), abortAct))(t); boundID != "turn-original" {
		t.Fatalf("AbortedRecoveryInputCommandID = %q; want turn-original", boundID)
	}
}

func TestExternalCoordinatorRetryGoalAndMaintain(t *testing.T) {
	origBackoff := retryBackoff
	retryBackoff = 5 * time.Millisecond
	defer func() { retryBackoff = origBackoff }()

	_, _, ctrl, _ := writingCoordinator(t, t.TempDir())
	mustV(ctrl.store.UpdateGoal(t.Context(), agentschema.GoalMutation{Kind: agentschema.GoalSet, Objective: "Finish chapter"}))(t)
	var attempts, evalCount atomic.Int32
	run := mustV(ctrl.Start(t.Context(), ExternalCycleInput{Request: agentchat.ChatRequest{CommandID: "goal-run", Message: "write"}}, func(_ context.Context, _ ExternalCycleInput, _ func(agentrun.Event), after func(context.Context, *external.RuntimeSession) error) (ExternalCycle, error) {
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
			res, err := rt.Run(ctx, external.SessionRequest{Key: "k", Boundary: "b", Input: external.Input{Text: "seed"}}, external.MaintenanceHost{})
			if err != nil {
				return agentrun.Outcome{Status: agentrun.OutcomeFailed, Error: err}
			}
			defer res.Session.Close()
			if err := after(ctx, res.Session); err != nil {
				return agentrun.Outcome{Status: agentrun.OutcomeFailed, Error: err}
			}
			return agentrun.Outcome{Status: agentrun.OutcomeCompleted}
		}), nil
	}, nil))(t)
	if out := run.Wait(t.Context()); out.Status != agentrun.OutcomeCompleted || attempts.Load() != 3 || evalCount.Load() != 2 {
		t.Fatalf("retry+goal = %+v attempts=%d eval=%d", out, attempts.Load(), evalCount.Load())
	}
	if goal, ok, err := ctrl.store.Goal(t.Context()); err != nil || !ok || goal.Active() {
		t.Fatalf("goal should be completed, got %+v ok=%v err=%v", goal, ok, err)
	}
	runs := 0
	r1 := mustV(ctrl.Maintain(t.Context(), "maint-1", func() (agentcompaction.Result, error) { runs++; return agentcompaction.Result{Triggered: true}, nil }))(t)
	r2 := mustV(ctrl.Maintain(t.Context(), "maint-1", func() (agentcompaction.Result, error) { runs++; return agentcompaction.Result{Triggered: false}, nil }))(t)
	if runs != 1 || !r1.Triggered || r1 != r2 {
		t.Fatalf("Maintain idempotency failed: runs=%d r1=%+v r2=%+v", runs, r1, r2)
	}
}

type blockingCloseConn struct {
	*fakeConn
	closeBlock chan struct{}
	closed     atomic.Int32
}

func (c *blockingCloseConn) Close() error {
	c.closed.Add(1)
	if c.closeBlock != nil {
		<-c.closeBlock
	}
	return nil
}

func TestEnginesCloseContextDoesNotBlockOnActiveProbeAndRespectsDeadline(t *testing.T) {
	probeEntered := make(chan struct{})
	probeRelease := make(chan struct{})
	lateConn := &blockingCloseConn{fakeConn: &fakeConn{state: external.ConnectionState{Status: "ready"}}}
	stuckConn := &blockingCloseConn{
		fakeConn:   &fakeConn{state: external.ConnectionState{Status: "ready"}},
		closeBlock: make(chan struct{}),
	}

	engines := NewEngines()
	engines.entries[config.RuntimeCodex].factory = func(context.Context) (external.Connection, error) {
		close(probeEntered)
		<-probeRelease
		return lateConn, nil
	}
	// Pre-populate Claude with a connection whose Close blocks.
	engines.entries[config.RuntimeClaude].connection = stuckConn

	// Start a slow Codex probe that holds entry.probeMu.
	probeDone := make(chan struct{})
	go func() {
		defer close(probeDone)
		_, _ = engines.Check(context.Background(), config.RuntimeCodex)
	}()
	<-probeEntered

	closeCtx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	started := time.Now()
	err := engines.CloseContext(closeCtx)
	if err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline error from wedged connection close, got %v", err)
	}
	if time.Since(started) > time.Second {
		t.Fatalf("CloseContext blocked past deadline: %v", time.Since(started))
	}

	// Releasing the late probe must close its freshly created connection instead of leaking it.
	close(probeRelease)
	<-probeDone
	if lateConn.closed.Load() != 1 {
		t.Fatalf("expected late probe connection to be closed immediately, closes=%d", lateConn.closed.Load())
	}
	close(stuckConn.closeBlock)
}
