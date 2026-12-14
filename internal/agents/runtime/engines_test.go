package agentruntime

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"denova/config"
	"denova/internal/agents/conversationconfig"
	"denova/internal/agents/execution"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/runtime/external"
	"denova/internal/agents/runtime/external/claude"
	"denova/internal/agents/runtime/external/codex"
	externaljournal "denova/internal/agents/runtime/external/journal"
	"denova/internal/agents/session"
	"denova/internal/statistics"

	agentschema "github.com/alfredxw/denova/agent/schema"
)

type fakeConn struct {
	state           external.ConnectionState
	models          external.Models
	modelsErr       error
	checks, lookups int
	closes          int
	probeCalls      int
	useCatalogProbe bool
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
	return c.state, c.models, c.modelsErr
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

	// Catalog & Models NEVER spawn processes before explicit Check/Acquire.
	cat := engines.Catalog()
	if starts != 0 || len(cat) != 5 || cat[1].Status != "unchecked" {
		t.Fatalf("Catalog probed lazily: starts=%d cat=%+v", starts, cat)
	}
	if _, err := engines.Models(t.Context(), config.RuntimeCodex); !errors.Is(err, ErrEngineNotReady) || starts != 0 {
		t.Fatalf("Models should read cache only: err=%v starts=%d", err, starts)
	}
	if _, err := engines.Check(t.Context(), config.RuntimeNative); err != nil || starts != 0 {
		t.Fatalf("Check(Native) should not spawn external process: %v", err)
	}

	// Acquire populates cache, protects leased connection from Check replacement, and reuses TTL cache.
	sel := config.RuntimeSelection{Kind: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "m1", Effort: "high"}}
	adapter, release, err := engines.Acquire(t.Context(), sel, config.Config{})
	if err != nil || adapter != conn || starts != 1 || conn.lookups != 1 {
		t.Fatalf("Acquire = err=%v starts=%d lookups=%d", err, starts, conn.lookups)
	}
	if err := engines.ValidateSelection(t.Context(), sel); err != nil || conn.lookups != 1 {
		t.Fatalf("ValidateSelection should reuse cache: err=%v lookups=%d", err, conn.lookups)
	}
	// Explicit Check while leased does not close or replace the active connection.
	if _, err := engines.Check(t.Context(), config.RuntimeCodex); err != nil || conn.closes != 0 || starts != 1 {
		t.Fatalf("Check replaced leased connection: closes=%d starts=%d err=%v", conn.closes, starts, err)
	}
	release()

	// Failed refresh after TTL expiry falls back to last known models + backoff.
	engines.entries[config.RuntimeCodex].modelsExpiry = time.Now().Add(-time.Minute)
	conn.modelsErr = errors.New("temporary outage")
	if err := engines.ValidateSelection(t.Context(), sel); err != nil {
		t.Fatalf("stale fallback should succeed: %v", err)
	}

	// CatalogProbe combines Check + Models into a single probe call.
	probeConn := &fakeProbeConn{&fakeConn{
		state:  external.ConnectionState{Status: "unchecked"},
		models: external.Models{Items: []external.Model{{ID: "grok-4"}}},
	}}
	engines.entries[config.RuntimeGrok].factory = func(context.Context) (external.Connection, error) {
		probeConn.state = external.ConnectionState{Status: "ready"}
		return probeConn, nil
	}
	// Simulate unchecked connection so probeReadiness runs Probe once.
	probeConn.state = external.ConnectionState{Status: "unchecked"}
	engines.entries[config.RuntimeGrok].factory = func(context.Context) (external.Connection, error) {
		return &readyOnProbeConn{fakeConn: &fakeConn{state: external.ConnectionState{Status: "unchecked"}, models: external.Models{Items: []external.Model{{ID: "grok-4"}}}}}, nil
	}
	if desc, err := engines.Check(t.Context(), config.RuntimeGrok); err != nil || desc.Status != "ready" {
		t.Fatalf("CatalogProbe Check = %+v, %v", desc, err)
	}

	// Signed-out backoff prevents repeated probing on every validation.
	signedOut := &fakeConn{state: external.ConnectionState{Status: "auth_required"}}
	engines.entries[config.RuntimeClaude].factory = func(context.Context) (external.Connection, error) { return signedOut, nil }
	claudeSel := config.RuntimeSelection{Kind: config.RuntimeClaude, Claude: &config.ClaudeRuntimeSettings{Model: "sonnet"}}
	_, _ = engines.Check(t.Context(), config.RuntimeClaude)
	before := signedOut.checks
	if err := engines.ValidateSelection(t.Context(), claudeSel); !errors.Is(err, ErrEngineNotReady) || signedOut.checks != before {
		t.Fatalf("signed-out backoff failed: err=%v checks=%d->%d", err, before, signedOut.checks)
	}

	// API profile leases use apiFactory without probing CLI account and close on release.
	apiCalls := 0
	var apiConn *fakeConn
	engines.apiFactory = func(context.Context, config.RuntimeID, config.ResolvedModelSettings) (external.Connection, error) {
		apiCalls++
		apiConn = &fakeConn{state: external.ConnectionState{Status: "ready"}}
		return apiConn, nil
	}
	cfg := config.Config{
		ModelProfiles:  []config.ModelProfileSettings{{ID: "p-api", EndpointID: "ep-api", Model: "claude-custom"}},
		ModelEndpoints: []config.ModelEndpointSettings{{ID: "ep-api", Provider: "anthropic", BaseURL: "https://api.example.com", APIKey: "k-test"}},
	}
	apiSel := config.RuntimeSelection{Kind: config.RuntimeClaude, Claude: &config.ClaudeRuntimeSettings{ProfileID: "p-api"}}
	_, releaseAPI, err := engines.Acquire(t.Context(), apiSel, cfg)
	if err != nil || apiCalls != 1 {
		t.Fatalf("API Acquire = err=%v calls=%d", err, apiCalls)
	}
	releaseAPI()
	if apiConn.closes != 1 {
		t.Fatalf("API release did not close connection: closes=%d", apiConn.closes)
	}
	if VersionUnsupportedReasonKey(codex.ErrVersionUnsupported) == "" || VersionUnsupportedReasonKey(claude.ErrVersionUnsupported) == "" {
		t.Fatal("missing version unsupported reason keys")
	}
}

type readyOnProbeConn struct{ *fakeConn }

func (c *readyOnProbeConn) Probe(context.Context) (external.ConnectionState, external.Models, error) {
	c.probeCalls++
	c.state = external.ConnectionState{Status: "ready"}
	return c.state, c.models, nil
}

func TestSessionGoalGuardsEngineSwitchAndStatistics(t *testing.T) {
	// Game NEVER supports Goal; Grok & Antigravity NEVER support Goal; Codex/Claude Writing do.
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
		sess := &Session{options: agentrun.Options{AgentKind: tc.kind}, selection: config.RuntimeSelection{Kind: tc.runtime}}
		if !tc.want {
			if _, _, err := sess.Goal(t.Context()); !errors.Is(err, conversationconfig.ErrRuntimeCapabilityUnsupported) {
				t.Fatalf("Session.Goal(%s,%s) err = %v; want ErrRuntimeCapabilityUnsupported", tc.kind, tc.runtime, err)
			}
			if _, err := sess.UpdateGoal(t.Context(), agentschema.GoalMutation{Kind: agentschema.GoalSet, Objective: "x"}); !errors.Is(err, conversationconfig.ErrRuntimeCapabilityUnsupported) {
				t.Fatalf("Session.UpdateGoal(%s,%s) err = %v; want ErrRuntimeCapabilityUnsupported", tc.kind, tc.runtime, err)
			}
		}
	}

	// ProjectAgentConfiguration keeps section owners stable and shared budget editable.
	proj := ProjectAgentConfiguration(config.Settings{
		AgentRuntimes: config.AgentRuntimeSettings{IDE: &config.RuntimePreferences{Selected: config.RuntimeCodex}},
	})
	if proj[config.AgentKindIDE].Selected != config.RuntimeCodex || len(proj[config.AgentKindIDE].ToolManifest) == 0 {
		t.Fatalf("unexpected IDE projection: %+v", proj[config.AgentKindIDE])
	}

	// ApplyEngineSelection reconciles interrupted external mutations and commits config switch; AdmitExecution guards stale selection.
	dir := t.TempDir()
	engines, sess, _, opts := writingCoordinator(t, dir)
	nativeRT := execution.NewEphemeralRuntime()
	defer nativeRT.Close(t.Context())
	recAcc, _ := externaljournal.NewRecord(externaljournal.OperationAccepted, "op-stale", 1, externaljournal.Accepted{
		CommandID: "c-stale", Fingerprint: "fp", Runtime: config.RuntimeSelection{Kind: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "m1"}}, InputMessageID: "m-stale",
	})
	recTool, _ := externaljournal.NewRecord(externaljournal.ToolStarted, "op-stale", 1, externaljournal.StartedTool{
		ExecutionID: "e-stale", Tool: "write", Arguments: json.RawMessage(`{}`), Recovery: externaljournal.NonReplayable,
	})
	_ = sess.UpdateExternal(t.Context(), 1, func(session.ExternalState) (session.ExternalTransaction, error) {
		return session.ExternalTransaction{Records: []externaljournal.Record{recAcc, recTool}, Message: agentschema.UserMessage("x"), Metadata: session.MessageMetadata{MessageID: "m-stale"}}, nil
	})
	nextCfg := conversationconfig.Config{AgentKind: config.AgentKindIDE, ProfileID: "default", ApprovalMode: config.AgentApprovalWrite}
	if _, err := engines.ApplyEngineSelection(t.Context(), nativeRT, sess, opts, nextCfg, 1, config.Config{Workspace: t.TempDir(), ProjectStoreDir: dir}); err != nil {
		t.Fatalf("ApplyEngineSelection = %v", err)
	}
	staleSel := config.RuntimeSelection{Kind: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "m1"}}
	if _, err := engines.AdmitExecution(t.Context(), sess, &staleSel); !errors.Is(err, conversationconfig.ErrRevisionConflict) {
		t.Fatalf("AdmitExecution with stale selection = %v; want ErrRevisionConflict", err)
	}

	// statisticsAdapter records normal turns and skips ErrSessionUnavailable cache misses without usage.
	prevStats := statistics.SetEnabled(true)
	defer statistics.SetEnabled(prevStats)
	statsRoot := t.TempDir()
	sel := config.RuntimeSelection{Kind: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "m1"}}
	obsMiss := observeAdapter(stubAdapter(func(context.Context, external.Input, external.Host) (external.Result, error) {
		return external.Result{}, external.ErrSessionUnavailable
	}), config.Config{ProjectStoreDir: statsRoot}, sel)
	_, _ = obsMiss.Run(t.Context(), external.Input{}, noopHost{})
	obsHit := observeAdapter(&fakeConn{}, config.Config{ProjectStoreDir: statsRoot}, sel)
	if _, err := obsHit.Run(t.Context(), external.Input{}, noopHost{}); err != nil {
		t.Fatal(err)
	}
	var calls []statistics.Call
	if err := statistics.ReadCalls(statsRoot, time.Now().Add(-time.Hour), time.Now().Add(time.Hour), func(c statistics.Call) { calls = append(calls, c) }); err != nil || len(calls) != 1 || calls[0].Usage == nil || calls[0].Usage.Total != 15 {
		t.Fatalf("statistics calls = %+v, %v; want 1 call / 15 tokens", calls, err)
	}
}
