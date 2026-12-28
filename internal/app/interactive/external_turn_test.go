package interactiveapp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"denova/config"
	"denova/internal/agents/attachment"
	agentchat "denova/internal/agents/chat"
	"denova/internal/agents/conversationconfig"
	agentexecution "denova/internal/agents/execution"
	agentrun "denova/internal/agents/run"
	agentruntime "denova/internal/agents/runtime"
	"denova/internal/agents/runtime/external"
	"denova/internal/agents/toolresult"
	apptask "denova/internal/app/task"
	"denova/internal/i18n"
	"denova/internal/interactive"

	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

func TestExternalGameSwitchRuntimesAndTurnBindingsWithoutRewritingHistory(t *testing.T) {
	store, story, cfg := externalGameFixture(t)
	const note, action = "Describe what the lantern illuminates.", "Light the lantern."
	cfg.ActiveCustomAgentID = "narrator"
	cfg.CustomAgents = []config.CustomAgentConfig{{
		ID: "narrator", Name: "Narrator", Contract: config.AgentContractGameNarrator,
		ContextBindings: []config.AgentContextBinding{{ID: "lighting", Slot: config.AgentContextSlotTurn, Purpose: "Set the scene", Content: note, HardLimitBytes: 1024}},
	}}
	rt := agentexecution.NewEphemeralRuntime()
	t.Cleanup(func() { _ = rt.Close(context.Background()) })

	runNativeGameTurn(t, rt, store, &cfg, story, "native-first", "native-first", "The gate is closed.", nil)
	path := filepath.Join(store.Root(), "interactive", "story", "story-"+story+".jsonl")
	prev := ok(os.ReadFile(path))(t)
	sel := conversationconfig.Default(&cfg, config.AgentKindInteractiveStory)
	saved := ok(store.EnsureBranchRuntimeConfig(story, "main", sel))(t)

	for _, rs := range []config.RuntimeSelection{
		{Kind: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "test-model", Sandbox: config.CodexWorkspaceWrite}},
		{Kind: config.RuntimeClaude, Claude: &config.ClaudeRuntimeSettings{Model: "test-model"}},
	} {
		cfg.ActiveAgentRuntime, sel.Runtime = &rs, &rs
		saved = ok(store.SetBranchRuntimeConfig(story, "main", sel, saved.Revision))(t)
		calls := 0
		turn := externalGameForTest(t, store, story, cfg, agentchat.ChatRequest{CommandID: string(rs.Kind), Message: action}, gameAdapterFunc(func(ctx context.Context, input external.Input, host external.Host) (external.Result, error) {
			calls++
			if calls == 1 {
				if strings.Contains(input.Instructions, note) || strings.Index(input.Text, note) > strings.Index(input.Text, action) {
					t.Fatalf("unexpected custom turn binding placement: %s", input.Text)
				}
				for _, td := range input.Tools {
					if strings.Contains(strings.ToLower(td.Name), "goal") {
						t.Fatalf("game must never expose goal tool %q", td.Name)
					}
				}
				return external.Result{Text: "The gate opens with " + string(rs.Kind) + "."}, nil
			}
			gameHostCall(t, ctx, host, "submit", "submit_interactive_turn", gameCompleteArgs)
			return external.Result{}, ctx.Err()
		}))
		if out := turn.Wait(t.Context()); out.Status != agentrun.OutcomeCompleted || calls != 2 {
			t.Fatalf("external(%s) outcome=%+v calls=%d", rs.Kind, out, calls)
		}
		if next, err := os.ReadFile(path); err != nil || !bytes.HasPrefix(next, prev) {
			t.Fatalf("external(%s) rewrote canonical Story JSONL: %v", rs.Kind, err)
		} else {
			prev = next
		}
	}

	cfg.ActiveAgentRuntime, sel.Runtime = nil, nil
	ok(store.SetBranchRuntimeConfig(story, "main", sel, saved.Revision))(t)
	var all strings.Builder
	for _, m := range runNativeGameTurn(t, rt, store, &cfg, story, "native-last", "native-last", "The journey continues.", nil) {
		all.WriteString(m.Content)
	}
	if !strings.Contains(all.String(), "The gate opens with codex.") || !strings.Contains(all.String(), "The gate opens with claude.") {
		t.Fatal("native runtime missed external turns")
	}
	if snap, err := store.Snapshot(story, "main"); err != nil || snap.TurnCount != 4 {
		t.Fatalf("expected 4 turns across runtime switches, got %d err=%v", snap.TurnCount, err)
	}
}

func TestExternalGameResumeRegenerationAndEarlySubmissionGuard(t *testing.T) {
	store, story, cfg := externalGameFixture(t)
	cfg.ActiveAgentRuntime = &config.RuntimeSelection{Kind: config.RuntimeClaude, Claude: &config.ClaudeRuntimeSettings{Model: "test"}}
	var events []agentrun.Event
	turn := externalGameForTest(t, store, story, cfg, agentchat.ChatRequest{CommandID: "early-sub", Message: "Continue"}, gameAdapterFunc(func(ctx context.Context, _ external.Input, host external.Host) (external.Result, error) {
		if res, err := host.CallTool(ctx, external.ToolCall{ID: "early", Name: "submit_interactive_turn", Arguments: []byte(gameCompleteArgs)}); err != nil || res.Success || !strings.Contains(res.Text, "before") {
			t.Fatalf("early submission must be rejected before narrative: %+v %v", res, err)
		}
		for _, ev := range events {
			if ev.Type == "tool_call" || ev.Type == "tool_result" {
				t.Fatal("rejected precondition must not emit tool display events")
			}
		}
		_ = host.Emit(agentrun.Event{Type: "chunk", Data: map[string]any{"content": "The gate opens."}})
		gameHostCall(t, ctx, host, "state", "submit_interactive_turn", gameStateArgs)
		gameHostCall(t, ctx, host, "choices", "submit_interactive_turn", `{"choices":["Enter","Observe","Listen","Inspect","Wait"]}`)
		return external.Result{}, ctx.Err()
	}))
	turn.config.Emit = func(ev agentrun.Event) { events = append(events, ev) }
	turn.config.Guidance = []agentchat.ChatRequest{{CommandID: "g1", Message: "Keep intact"}}
	if out := turn.Wait(t.Context()); out.Status != agentrun.OutcomeCompleted || out.Content != "The gate opens." {
		t.Fatalf("turn outcome = %+v", out)
	}
	replayed := externalGameForTest(t, store, story, cfg, agentchat.ChatRequest{CommandID: "early-sub", Message: "Continue"}, gameAdapterFunc(func(context.Context, external.Input, external.Host) (external.Result, error) {
		t.Fatal("replay reran committed turn")
		return external.Result{}, nil
	}))
	replayed.config.Guidance = append(turn.config.Guidance, agentchat.ChatRequest{CommandID: "g2", Message: "Late"})
	if out := replayed.Wait(t.Context()); out.Status != agentrun.OutcomeCompleted || replayed.ConsumedGuidance() != 1 {
		t.Fatalf("replayed outcome = %+v consumed=%d", out, replayed.ConsumedGuidance())
	}

	// Cross-engine interruption & resume preserves dice & locked narrative.
	store2, story2, cfg2 := externalGameFixture(t)
	cfg2.ActiveAgentRuntime = &config.RuntimeSelection{Kind: config.RuntimeClaude, Claude: &config.ClaudeRuntimeSettings{Model: "test"}}
	first := externalGameForTest(t, store2, story2, cfg2, agentchat.ChatRequest{CommandID: "cross", Message: "Open"}, gameAdapterFunc(func(ctx context.Context, _ external.Input, host external.Host) (external.Result, error) {
		r1 := gameHostCall(t, ctx, host, "r1", "prepare_interactive_turn", gameRuleArgs)
		if r2 := gameHostCall(t, ctx, host, "r2", "prepare_interactive_turn", gameRuleArgs); r2.Text != r1.Text {
			t.Fatal("duplicate prepare_interactive_turn rerolled dice")
		}
		_ = host.Emit(agentrun.Event{Type: "chunk", Data: map[string]any{"content": "Locked prose."}})
		gameHostCall(t, ctx, host, "partial", "submit_interactive_turn", gameStateArgs)
		return external.Result{}, errors.New("disconnect")
	}))
	if out := first.Wait(t.Context()); out.Status != agentrun.OutcomeFailed {
		t.Fatalf("expected interruption: %+v", out)
	}
	draft, found, err := store2.LoadTurnDraft(story2, "main", interactive.DomainCommitIdentity{CommandID: "cross", OperationID: string(first.OperationID()), Cycle: 1})
	if err != nil || !found || draft.RuleResolution == nil || draft.Narrative != "Locked prose." {
		t.Fatalf("draft = %+v found=%v err=%v", draft, found, err)
	}
	inter := ok(ExternalTurnInterruption(store2, story2, "main"))(t)
	cfg2.ActiveAgentRuntime = &config.RuntimeSelection{Kind: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "codex", Sandbox: config.CodexWorkspaceWrite}}
	resumed := externalGameForTest(t, store2, story2, cfg2, agentchat.ChatRequest{CommandID: "resume-codex", ResumeInterruptionID: inter.ID}, gameAdapterFunc(func(ctx context.Context, in external.Input, host external.Host) (external.Result, error) {
		if !strings.Contains(in.Text, "Locked prose.") {
			t.Fatal("cross-engine resume lost locked prose")
		}
		gameHostCall(t, ctx, host, "finish", "submit_interactive_turn", `{"choices":["Enter","Observe","Listen","Inspect","Wait"]}`)
		return external.Result{}, ctx.Err()
	}))
	if out := resumed.Wait(t.Context()); out.Status != agentrun.OutcomeCompleted || out.Content != "Locked prose." {
		t.Fatalf("cross-engine resume = %+v", out)
	}
	if snap, err := store2.Snapshot(story2, "main"); err != nil || snap.TurnCount != 1 || snap.CurrentTurn.RuleResolution.ID != draft.RuleResolution.ID {
		t.Fatalf("cross-engine resume altered dice: %+v %v", snap.CurrentTurn, err)
	}

	// Regeneration resume keeps replacement target without appending a second turn.
	beforeRegen, _ := store2.Snapshot(story2, "main")
	targetID := beforeRegen.CurrentTurn.ID
	reg1 := externalGameForTest(t, store2, story2, cfg2, agentchat.ChatRequest{CommandID: "regen", Message: "Open"}, gameAdapterFunc(func(ctx context.Context, _ external.Input, host external.Host) (external.Result, error) {
		_ = host.Emit(agentrun.Event{Type: "chunk", Data: map[string]any{"content": "Replaced prose."}})
		gameHostCall(t, ctx, host, "state", "submit_interactive_turn", gameStateArgs)
		return external.Result{}, errors.New("disconnect")
	}), func(c *Conversation) { c.WithRegenerateTarget(targetID) })
	_ = reg1.Wait(t.Context())
	regInter, _ := ExternalTurnInterruption(store2, story2, "main")
	if restoredTarget, err := ExternalTurnReplacement(store2, story2, "main", regInter.ID); err != nil || restoredTarget != targetID {
		t.Fatalf("replacement target = %q err=%v", restoredTarget, err)
	}
	reg2 := externalGameForTest(t, store2, story2, cfg2, agentchat.ChatRequest{CommandID: "regen-res", ResumeInterruptionID: regInter.ID}, gameAdapterFunc(func(ctx context.Context, _ external.Input, host external.Host) (external.Result, error) {
		gameHostCall(t, ctx, host, "choices", "submit_interactive_turn", `{"choices":["Enter","Observe","Listen","Inspect","Wait"]}`)
		return external.Result{}, ctx.Err()
	}), func(c *Conversation) { c.WithRegenerateTarget(targetID) })
	if out := reg2.Wait(t.Context()); out.Status != agentrun.OutcomeCompleted {
		t.Fatalf("regen resume failed: %+v", out)
	}
	if afterRegen, _ := store2.Snapshot(story2, "main"); afterRegen.TurnCount != 1 || afterRegen.CurrentTurn.Narrative != "Replaced prose." {
		t.Fatalf("regeneration appended or lost narrative: %+v", afterRegen.CurrentTurn)
	}
}

func TestExternalGameStreamingSteeringCancellationConvergenceAndCheckpoints(t *testing.T) {
	store, story, cfg := externalGameFixture(t)
	cfg.ActiveAgentRuntime = &config.RuntimeSelection{Kind: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "fixture"}}
	task := ok(apptask.NewDeferred(nil))(t)
	defer task.Finish()
	var turn *ExternalTurn
	turn = externalGameForTest(t, store, story, cfg, agentchat.ChatRequest{CommandID: "ev", Message: "Inspect"}, gameAdapterFunc(func(ctx context.Context, input external.Input, host external.Host) (external.Result, error) {
		replay, sub, err := task.SubscribeDisplayAfter(0)
		must(t, err)
		defer task.Unsubscribe(sub)
		if len(replay.Events) != 1 || replay.Events[0].Event.Type != "agent_cycle_started" {
			t.Fatalf("missing agent_cycle_started: %+v", replay)
		}
		start := replay.Events[0].Event
		ok(time.Parse(time.RFC3339Nano, start.DataString("run_started_at")))(t)
		id := string(turn.OperationID())
		want := map[string]any{"id": id + "-output", "command_id": "ev", "delivery": "start_turn", "message": "Inspect", "run_id": id, "operation_id": id, "cycle": 1, "run_started_at": start.DataString("run_started_at")}
		if !reflect.DeepEqual(start.Data, want) {
			t.Fatalf("cycle start payload = %#v want %#v", start.Data, want)
		}
		obs := external.NativeObserver{Input: input, Host: host}
		_ = obs.Start("s1", "webSearch", json.RawMessage(`{"q":"tower"}`))
		_ = obs.Finish("s1", "Clock tower found.", true)
		_ = host.Emit(external.PlanEvent([]agentevent.TodoItem{{ID: "1", Text: "Inspect gate", Status: agentevent.TodoInProgress}}))
		return external.Result{}, errors.New("disconnect")
	}))
	turn.config.Emit = task.Emit
	if out := turn.Wait(t.Context()); out.Status != agentrun.OutcomeFailed {
		t.Fatalf("expected failure: %+v", out)
	}
	snap, _ := store.Snapshot(story, "main")
	if rawBatches, _ := json.Marshal(snap.PendingModelContextBatches); !strings.Contains(string(rawBatches), "Clock tower found.") || len(snap.PendingDisplayEvents) != 2 {
		t.Fatalf("draft evidence/plan lost: events=%d batches=%s", len(snap.PendingDisplayEvents), rawBatches)
	}

	// Native steering survives interruption and commits without duplication.
	stSteer, idSteer, cfgSteer := externalGameFixture(t)
	cfgSteer.ActiveAgentRuntime = &config.RuntimeSelection{Kind: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "test"}}
	guidance := agentchat.ChatRequest{CommandID: "live-g", Message: "Keep gate intact"}
	s1 := externalGameForTest(t, stSteer, idSteer, cfgSteer, agentchat.ChatRequest{CommandID: "open", Message: "Open"}, gameAdapterFunc(func(ctx context.Context, _ external.Input, host external.Host) (external.Result, error) {
		pending := true
		ctrl := external.Steering{
			Next: func(context.Context) (external.Guidance, bool, error) {
				return external.Guidance{Request: guidance, Count: 1}, pending, nil
			},
			Delivered: func(external.Guidance) { pending = false },
		}
		_ = ctrl.Deliver(ctx, host, func(context.Context, external.Input) error { return nil })
		return external.Result{}, errors.New("drop")
	}))
	if out := s1.Wait(t.Context()); out.Status != agentrun.OutcomeFailed || s1.ConsumedGuidance() != 1 {
		t.Fatalf("steering failure = %+v consumed=%d", out, s1.ConsumedGuidance())
	}
	interSteer, _ := ExternalTurnInterruption(stSteer, idSteer, "main")
	s2 := externalGameForTest(t, stSteer, idSteer, cfgSteer, agentchat.ChatRequest{CommandID: "res", ResumeInterruptionID: interSteer.ID}, gameAdapterFunc(func(ctx context.Context, _ external.Input, host external.Host) (external.Result, error) {
		_ = host.Emit(agentrun.Event{Type: "chunk", Data: map[string]any{"content": "Gate opens intact."}})
		gameHostCall(t, ctx, host, "st", "submit_interactive_turn", gameStateArgs)
		gameHostCall(t, ctx, host, "ch", "submit_interactive_turn", `{"choices":["Enter","Observe","Listen","Inspect","Wait"]}`)
		return external.Result{}, ctx.Err()
	}))
	s2.config.Guidance = []agentchat.ChatRequest{guidance}
	if out := s2.Wait(t.Context()); out.Status != agentrun.OutcomeCompleted {
		t.Fatalf("steering resume = %+v", out)
	}

	// Canceled tool persists localized "did not start" observation & stalled rounds fail cleanly.
	stCan, idCan, cfgCan := externalGameFixture(t)
	cfgCan.ActiveAgentRuntime = &config.RuntimeSelection{Kind: config.RuntimeClaude, Claude: &config.ClaudeRuntimeSettings{Model: "test"}}
	var toolResults []agentrun.Event
	canTurn := externalGameForTest(t, stCan, idCan, cfgCan, agentchat.ChatRequest{CommandID: "can", Message: "Open"}, gameAdapterFunc(func(ctx context.Context, _ external.Input, host external.Host) (external.Result, error) {
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		res, err := host.CallTool(cctx, external.ToolCall{ID: "r1", Name: "prepare_interactive_turn", Arguments: []byte(gameRuleArgs)})
		if !errors.Is(err, context.Canceled) || !strings.Contains(res.Text, "did not start") {
			t.Fatalf("canceled tool result = %+v %v", res, err)
		}
		return external.Result{}, err
	}))
	canTurn.config.Emit = func(ev agentrun.Event) {
		if ev.Type == "tool_result" {
			toolResults = append(toolResults, ev)
		}
	}
	if out := canTurn.Wait(t.Context()); !errors.Is(out.Error, context.Canceled) || len(toolResults) != 1 || toolResults[0].DataString("content") != i18n.New("en-US").T("agentRuntime.toolNotExecuted") {
		t.Fatalf("canceled tool settlement failed: %+v results=%+v", out, toolResults)
	}

	stStall, idStall, cfgStall := externalGameFixture(t)
	cfgStall.ActiveAgentRuntime = &config.RuntimeSelection{Kind: config.RuntimeClaude, Claude: &config.ClaudeRuntimeSettings{Model: "test"}}
	attempts := 0
	stalled := externalGameForTest(t, stStall, idStall, cfgStall, agentchat.ChatRequest{CommandID: "stall", Message: "Open"}, gameAdapterFunc(func(context.Context, external.Input, external.Host) (external.Result, error) {
		attempts++
		return external.Result{Text: "Still shut."}, nil
	}))
	if out := stalled.Wait(t.Context()); !errors.Is(out.Error, external.ErrTurnNotConverged) || attempts != maxStalledRounds+1 || external.FailureKey(out.Error) != "agentRuntime.turnIncomplete" {
		t.Fatalf("stalled convergence = %+v attempts=%d", out, attempts)
	}

	// Image checkpoint & Antigravity compaction checkpoint invalidates provider binding.
	stCk, idCk, cfgCk := externalGameFixture(t)
	const pngURL = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+aKX0AAAAASUVORK5CYII="
	files := ok(attachment.Materialize(cfgCk.ProjectStoreDir, attachment.StoryScope(idCk), "refs", []attachment.Upload{{Name: "map.png", DataURL: pngURL}}))(t)
	ident := interactive.DomainCommitIdentity{CommandID: "img-in", OperationID: "op-in", Cycle: 1}
	large := strings.Repeat("Preserve map markings. ", 4000)
	intent, _ := interactive.NewPlayerInputIntent(ident, "main", large)
	intent, _ = intent.WithAttachments(files)
	_, _ = stCk.CommitPlayerInput(idCk, intent)
	conv := NewConversation(stCk, t.TempDir(), cfgCk.Workspace, idCk, "main", "Continue", 800, &cfgCk)
	w, _ := conv.ToolArtifactStore().BeginToolArtifact(t.Context(), agenttool.ToolArtifactRequest{ToolName: "read", ToolCallID: "m1", MIMEType: "image/png", Extension: ".png"})
	body, _ := base64.StdEncoding.DecodeString(strings.SplitN(pngURL, ",", 2)[1])
	_, _ = w.Write(body)
	art, _ := w.Commit()
	batches, _ := interactive.NewModelContextBatchIntents(ident, "main", 0, []interactive.ModelContextMessage{
		{Role: "assistant", ToolCalls: []interactive.ModelContextToolCall{{ID: "m1", Type: "function", Function: interactive.ModelContextFunctionCall{Name: "read", Arguments: `{}`}}}},
		{Role: "tool", ToolCallID: "m1", ToolName: "read", Content: large, Attachments: []agentschema.Attachment{{ID: art.ID, Name: "t.png", Path: art.ReadablePath, MediaType: "image/png", Size: art.EstimatedBytes, SHA256: art.SHA256}}},
	})
	_, _ = stCk.AppendModelContextBatch(idCk, batches[0])
	state, _ := agentruntime.GameState(agentrun.Options{ProjectID: cfgCk.ProjectID, AgentKind: config.AgentKindInteractiveStory, StoryID: idCk, BranchID: "main", Mode: "interactive"}, stCk)
	sCtx, _ := stCk.StoryContext(idCk, "main")
	hist, _, _ := conv.modelHistoryForCycle(sCtx)
	proj, _ := BuildModelContextProjection(hist, nil, sCtx.Snapshot, canonicalToolContextPolicy(toolresult.ContextPolicy{}), agentrun.CycleIdentity{})
	sumImages := 0
	sumAdapter := gameAdapterFunc(func(_ context.Context, in external.Input, _ external.Host) (external.Result, error) {
		for _, m := range in.History {
			sumImages += len(m.Attachments)
		}
		return external.Result{Text: "One-pixel reference map preserved."}, nil
	})
	prepTurn := &ExternalTurn{config: ExternalTurnConfig{Conversation: conv, Config: cfgCk, PrepareHistory: state.PrepareExternalHistory}}
	if prepared, err := prepTurn.prepareRuntimeInput(t.Context(), external.Input{Selection: config.RuntimeSelection{Kind: config.RuntimeClaude}, Text: "Continue", History: externalGameMessages(proj.Messages), HistoryBoundary: gameRuntimeBoundary(sCtx.Snapshot)}, sumAdapter); err != nil || len(prepared.History) != 1 || sumImages != 2 {
		t.Fatalf("image checkpoint failed: err=%v hist=%+v images=%d", err, prepared.History, sumImages)
	}

	stAg, idAg, cfgAg := externalGameFixture(t)
	_, _ = stAg.AppendTurn(idAg, interactive.AppendTurnRequest{BranchID: "main", User: "A1", Narrative: "N1"})
	agSel := config.RuntimeSelection{Kind: config.RuntimeAntigravity, Antigravity: &config.AntigravityRuntimeSettings{Model: "ag"}}
	cfgAg.ActiveAgentRuntime = &agSel
	cacheRoot := t.TempDir()
	agRT := &external.Runtime{
		Selection: agSel, CacheRoot: cacheRoot,
		Acquire: func(context.Context) (external.Adapter, func(), error) {
			return gameAdapterFunc(func(_ context.Context, in external.Input, _ external.Host) (external.Result, error) {
				if in.Mode == external.OperationSummarize {
					return external.Result{Text: "Summarized turn."}, nil
				}
				return external.Result{SessionID: "th-1", Settled: true}, nil
			}), func() {}, nil
		},
	}
	seeded, _ := agRT.Run(t.Context(), external.SessionRequest{Key: cfgAg.ProjectID + "/" + idAg + "/main", Boundary: "b1", Input: external.Input{Text: "seed"}}, noopGameHost{})
	_ = seeded.Session.Accept(t.Context(), "b1")
	_ = seeded.Session.Close()
	agState, _ := agentruntime.GameState(agentrun.Options{ProjectID: cfgAg.ProjectID, AgentKind: config.AgentKindInteractiveStory, StoryID: idAg, BranchID: "main", Mode: "interactive"}, stAg)
	if res, err := CompactExternal(t.Context(), ExternalTurnConfig{
		Conversation: NewConversation(stAg, t.TempDir(), cfgAg.Workspace, idAg, "main", "Continue", 800, &cfgAg),
		Config:       cfgAg, Runtime: agRT, PrepareHistory: agState.PrepareExternalHistory,
	}); err != nil || !res.Triggered || res.RuntimeManaged {
		t.Fatalf("CompactExternal = %+v %v", res, err)
	}
	if matches, _ := filepath.Glob(filepath.Join(cacheRoot, "*", "binding.json")); len(matches) != 0 {
		t.Fatalf("binding.json not invalidated: %v", matches)
	}
}

func TestExternalGameHostReadBoundary(t *testing.T) {
	const pngURL = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+aKX0AAAAASUVORK5CYII="
	extDir := t.TempDir()
	secret := filepath.Join(extDir, "secret.md")
	if err := os.WriteFile(secret, []byte("GAME_SECRET_MUST_NOT_LEAK\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		sel  config.RuntimeSelection
	}{
		{"claude", config.RuntimeSelection{Kind: config.RuntimeClaude, Claude: &config.ClaudeRuntimeSettings{Model: "sonnet"}}},
		{"antigravity", config.RuntimeSelection{Kind: config.RuntimeAntigravity, Antigravity: &config.AntigravityRuntimeSettings{Model: "gemini"}}},
		{"grok", config.RuntimeSelection{Kind: config.RuntimeGrok, Grok: &config.GrokRuntimeSettings{Model: "grok-4"}}},
		{"codex_workspace_write", config.RuntimeSelection{Kind: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "codex", Sandbox: config.CodexWorkspaceWrite}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, story, cfg := externalGameFixture(t)
			if err := os.WriteFile(filepath.Join(cfg.Workspace, "note.md"), []byte("workspace-game-ok\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			files := ok(attachment.Materialize(cfg.ProjectStoreDir, attachment.StoryScope(story), "game-read-"+tc.name, []attachment.Upload{{Name: "clue.png", DataURL: pngURL}}))(t)
			attached := files[0].RuntimePath
			sel := tc.sel
			cfg.ActiveAgentRuntime = &sel
			turn := externalGameForTest(t, store, story, cfg, agentchat.ChatRequest{
				CommandID:     "game-read-" + tc.name,
				Message:       "Inspect clues.",
				AttachedFiles: files,
			}, gameAdapterFunc(func(ctx context.Context, _ external.Input, host external.Host) (external.Result, error) {
				if res, err := host.CallTool(ctx, external.ToolCall{ID: "g-in", Name: "read", Arguments: json.RawMessage(`{"path":"note.md"}`)}); err != nil || !res.Success || !strings.Contains(res.Text, "workspace-game-ok") {
					t.Fatalf("project read failed: %+v err=%v", res, err)
				}
				if res, err := host.CallTool(ctx, external.ToolCall{ID: "g-att", Name: "read", Arguments: json.RawMessage(fmt.Sprintf(`{"path":%q}`, attached))}); err != nil || !res.Success {
					t.Fatalf("attached read failed: %+v err=%v", res, err)
				}
				for idx, raw := range []string{
					fmt.Sprintf(`{"path":%q}`, secret),
					fmt.Sprintf(`{"path":%q,"Path":"."}`, secret),
					fmt.Sprintf(`{"path":%q,}`, secret),
				} {
					res, err := host.CallTool(ctx, external.ToolCall{ID: fmt.Sprintf("g-block-%d", idx), Name: "read", Arguments: json.RawMessage(raw)})
					if err != nil {
						t.Fatalf("blocked game read returned transport err: %v", err)
					}
					if res.Success || strings.Contains(res.Text, "GAME_SECRET_MUST_NOT_LEAK") {
						t.Fatalf("game external read bypass succeeded for %s raw=%s res=%+v", tc.name, raw, res)
					}
				}
				_ = host.Emit(agentrun.Event{Type: "chunk", Data: map[string]any{"content": "You inspect the room."}})
				gameHostCall(t, ctx, host, "state", "submit_interactive_turn", gameStateArgs)
				gameHostCall(t, ctx, host, "choices", "submit_interactive_turn", `{"choices":["Enter","Observe","Listen","Inspect","Wait"]}`)
				return external.Result{}, ctx.Err()
			}))
			if out := turn.Wait(t.Context()); out.Status != agentrun.OutcomeCompleted {
				t.Fatalf("turn(%s) outcome = %+v", tc.name, out)
			}
		})
	}
}
