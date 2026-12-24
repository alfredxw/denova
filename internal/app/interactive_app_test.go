package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"denova/config"
	agentchat "denova/internal/agents/chat"
	agentexecution "denova/internal/agents/execution"
	agentrun "denova/internal/agents/run"
	agentruntime "denova/internal/agents/runtime"
	"denova/internal/agents/runtime/external"
	agentchatapp "denova/internal/app/agentchat"
	interactiveapp "denova/internal/app/interactive"
	appsettings "denova/internal/app/settings"
	apptask "denova/internal/app/task"
	booklore "denova/internal/book/lore"
	"denova/internal/interactive"
	interactivestate "denova/internal/interactive/state"
	"denova/internal/interactive/teller"

	agentcompaction "github.com/alfredxw/denova/agent/context/compaction"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

var interactiveAgentTestCycle atomic.Uint64

func commitExternalGameInput(t *testing.T, store *interactive.Store, storyID, command string) string {
	t.Helper()
	digest := sha256.Sum256([]byte(command))
	intent := must(interactive.NewPlayerInputIntent(interactive.DomainCommitIdentity{
		CommandID: command, OperationID: "external-game-" + hex.EncodeToString(digest[:16]), Cycle: 1,
	}, "main", "Input for "+command))(t)
	return must(store.CommitPlayerInput(storyID, intent))(t).Event.ID
}

func gameAbortWaitFactory(started chan struct{}) agentruntime.ExternalCycleFactory {
	return func(context.Context, agentruntime.ExternalCycleInput, func(agentrun.Event), func(context.Context, *external.RuntimeSession) error) (agentruntime.ExternalCycle, error) {
		close(started)
		return testExternalCycleFunc(func(ctx context.Context) agentrun.Outcome {
			<-ctx.Done()
			return agentrun.Outcome{Status: agentrun.OutcomeAborted, Error: ctx.Err()}
		}), nil
	}
}

func setupExternalGameControl(t *testing.T, title string, commands ...string) (*interactive.Store, string, *agentruntime.ExternalController, agentrun.Options, agentruntime.ProductState, []string) {
	t.Helper()
	_, store := newTestInteractiveStore(t)
	story := must(store.CreateStory(interactive.CreateStoryRequest{Title: title}))(t)
	inputIDs := make([]string, len(commands))
	for i, cmd := range commands {
		inputIDs[i] = commitExternalGameInput(t, store, story.ID, cmd)
	}
	options := agentrun.Options{ProjectID: "stable-project", AgentKind: agentrun.AgentKindInteractiveStory, StoryID: story.ID, BranchID: "main", Mode: "interactive"}
	state := must(agentruntime.GameState(options, store))(t)
	engines := agentruntime.NewEngines()
	t.Cleanup(func() { _ = engines.Close() })
	control := must(engines.ExternalControl(options, state))(t)
	return store, story.ID, control, options, state, inputIDs
}

func startAndSignalGameRound(t *testing.T, control *agentruntime.ExternalController, input agentruntime.ExternalCycleInput, cmdKind agentexecution.CommandKind, cmdID string, want agentrun.OutcomeStatus) agentrun.CommandReceipt {
	t.Helper()
	started := make(chan struct{})
	run := must(control.Start(t.Context(), input, gameAbortWaitFactory(started), nil))(t)
	outcomeCh := make(chan agentrun.Outcome, 1)
	go func() { outcomeCh <- run.Wait(t.Context()) }()
	awaitDone(t, started, 2*time.Second, "game round did not start")
	_ = must(control.Submit(t.Context(), agentruntime.Command{Kind: cmdKind, CommandID: cmdID, OperationID: run.Receipt().OperationID}))(t)
	if outcome := <-outcomeCh; outcome.Status != want {
		t.Fatalf("round %q outcome = %+v, want %q", input.Request.CommandID, outcome, want)
	}
	return run.Receipt()
}

func assertSinglePendingGameInput(t *testing.T, store *interactive.Store, storyID, wantID string) {
	t.Helper()
	if snapshot := must(store.Snapshot(storyID, "main"))(t); len(snapshot.PendingPlayerInputs) != 1 || snapshot.PendingPlayerInputs[0].ID != wantID {
		t.Fatalf("pending inputs = %+v, want only %q", snapshot.PendingPlayerInputs, wantID)
	}
}

func TestAbortSettlementIsLimitedToExactGameCommand(t *testing.T) {
	root, store := newTestInteractiveStore(t)
	story := must(store.CreateStory(interactive.CreateStoryRequest{Title: "Parallel accepted inputs"}))(t)
	before := must(store.Snapshot(story.ID, "main"))(t)
	_ = commitExternalGameInput(t, store, story.ID, "first")
	second := commitExternalGameInput(t, store, story.ID, "second")
	mustOK(t, settleAbortedExternalGameInput(store, story.ID, "main", "first"))
	mustOK(t, settleAbortedExternalGameInput(store, story.ID, "main", "first"))
	cold := interactive.NewStore(root)
	defer cold.Close()
	if after := must(cold.Snapshot(story.ID, "main"))(t); after.TurnCount != before.TurnCount || !reflect.DeepEqual(after.State, before.State) {
		t.Fatal("aborting a command changed committed story state")
	}
	assertSinglePendingGameInput(t, cold, story.ID, second)
}

func TestAbortReplayKeepsNextPausedGameRoundInput(t *testing.T) {
	store, storyID, control, _, _, ids := setupExternalGameControl(t, "Abort replay", "round-1", "round-2")
	receipt := startAndSignalGameRound(t, control, agentruntime.ExternalCycleInput{Request: agentchat.ChatRequest{CommandID: "round-1", Message: "Round one"}}, agentexecution.CommandAbort, "stop-1", agentrun.OutcomeAborted)
	mustOK(t, settleBoundAbortedGameInput(t.Context(), control, store, storyID, "main", "stop-1"))
	assertSinglePendingGameInput(t, store, storyID, ids[1])

	startAndSignalGameRound(t, control, agentruntime.ExternalCycleInput{Request: agentchat.ChatRequest{CommandID: "round-2", Message: "Round two"}}, agentexecution.CommandSuspend, "pause-2", agentrun.OutcomeSuspended)
	_ = must(control.Submit(t.Context(), agentruntime.Command{Kind: agentexecution.CommandAbort, CommandID: "stop-1", OperationID: receipt.OperationID}))(t)
	mustOK(t, settleBoundAbortedGameInput(t.Context(), control, store, storyID, "main", "stop-1"))
	assertSinglePendingGameInput(t, store, storyID, ids[1])
	if status, err := control.Status(t.Context()); err != nil || status.Phase != agentrun.RunPhaseSuspended || status.ActiveCommandID != "round-2" {
		t.Fatalf("replay changed paused round: %+v err=%v", status, err)
	}
}

func TestRecoveryAbortReplayKeepsNextPausedGameRoundInput(t *testing.T) {
	store, storyID, control, options, state, ids := setupExternalGameControl(t, "Recovery abort replay", "round-1", "round-2")
	_ = must(control.Start(t.Context(), agentruntime.ExternalCycleInput{Request: agentchat.ChatRequest{CommandID: "round-1", Message: "Round one"}}, nil, nil))(t)
	restarted := agentruntime.NewEngines()
	defer restarted.Close()
	control = must(restarted.ExternalControl(options, state))(t)
	status := must(control.Status(t.Context()))(t)
	actions := agentexecution.RuntimeRecoveryActions(status)
	idx := slices.IndexFunc(actions, func(a agentexecution.RuntimeRecoveryAction) bool {
		return a.Kind == agentexecution.RuntimeRecoveryAbort
	})
	if idx < 0 {
		t.Fatalf("no recovery abort action in %+v", status)
	}
	abortAction := actions[idx]
	if aborted, err := control.Resume(t.Context(), abortAction, gameAbortWaitFactory(make(chan struct{})), nil); err != nil || aborted.Wait(t.Context()).Status != agentrun.OutcomeAborted {
		t.Fatalf("recovery abort failed: err=%v", err)
	}
	mustOK(t, settleRecoveredAbortedGameInput(t.Context(), control, store, storyID, "main", abortAction))
	assertSinglePendingGameInput(t, store, storyID, ids[1])

	startAndSignalGameRound(t, control, agentruntime.ExternalCycleInput{Request: agentchat.ChatRequest{CommandID: "round-2", Message: "Round two"}}, agentexecution.CommandSuspend, "pause-2", agentrun.OutcomeSuspended)
	if replayed, err := control.Resume(t.Context(), abortAction, gameAbortWaitFactory(make(chan struct{})), nil); err != nil || replayed.Wait(t.Context()).Status != agentrun.OutcomeAborted {
		t.Fatalf("replayed recovery abort failed: err=%v", err)
	}
	mustOK(t, settleRecoveredAbortedGameInput(t.Context(), control, store, storyID, "main", abortAction))
	assertSinglePendingGameInput(t, store, storyID, ids[1])
	if status, err := control.Status(t.Context()); err != nil || status.Phase != agentrun.RunPhaseSuspended || status.ActiveCommandID != "round-2" {
		t.Fatalf("replayed recovery abort changed paused round: %+v err=%v", status, err)
	}
}

func TestAbortSettlementAfterEngineSwitchResumeClearsOriginalInput(t *testing.T) {
	store, storyID, control, _, _, _ := setupExternalGameControl(t, "Engine switch resume abort", "round-1")
	startAndSignalGameRound(t, control, agentruntime.ExternalCycleInput{Request: agentchat.ChatRequest{CommandID: "round-1", Message: "Round one"}}, agentexecution.CommandSuspend, "pause-1", agentrun.OutcomeSuspended)
	mustOK(t, control.DetachSuspendedGameForEngineSwitch(t.Context(), "round-1"))
	resumedReceipt := startAndSignalGameRound(t, control, agentruntime.ExternalCycleInput{Request: agentchat.ChatRequest{CommandID: "resume-round", Message: "Continue."}, BoundCommandID: "round-1"}, agentexecution.CommandSuspend, "pause-2", agentrun.OutcomeSuspended)
	_ = must(control.Submit(t.Context(), agentruntime.Command{Kind: agentexecution.CommandAbort, CommandID: "stop-2", OperationID: resumedReceipt.OperationID}))(t)
	if binding, err := control.AbortedInputCommandID(t.Context(), "stop-2"); err != nil || binding != "round-1" {
		t.Fatalf("aborted input binding = %q, %v; want round-1", binding, err)
	}
	mustOK(t, settleBoundAbortedGameInput(t.Context(), control, store, storyID, "main", "stop-2"))
	if snap, err := store.Snapshot(storyID, "main"); err != nil || len(snap.PendingPlayerInputs) != 0 {
		t.Fatalf("pending inputs left after stop: %+v err=%v", snap.PendingPlayerInputs, err)
	}
	_ = must(store.PendingTurnInterruption(storyID, "main"))(t)
	if status, err := control.Status(t.Context()); err != nil || status.Phase != agentrun.RunPhaseIdle {
		t.Fatalf("controller phase after stop = %+v err=%v", status, err)
	}
}

func TestResolveGameResumeBinding(t *testing.T) {
	for _, tc := range []struct {
		name, want, wantErr string
		resumeID            func(inputID string) string
		abandon             bool
	}{
		{name: "empty", resumeID: func(string) string { return "" }},
		{name: "mismatch", resumeID: func(string) string { return "dangling" }, wantErr: "interruption changed"},
		{name: "matching", resumeID: func(id string) string { return id + "-interrupted" }, want: "round-1"},
		{name: "settled", resumeID: func(id string) string { return id + "-interrupted" }, abandon: true, wantErr: "interruption changed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, store := newTestInteractiveStore(t)
			story := must(store.CreateStory(interactive.CreateStoryRequest{Title: "Binding"}))(t)
			inputID := commitExternalGameInput(t, store, story.ID, "round-1")
			if tc.abandon {
				mustOK(t, store.AbandonPendingTurn(story.ID, "main", inputID))
			}
			bound, err := resolveGameResumeBinding(store, story.ID, "main", tc.resumeID(inputID))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err=%v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil || bound != agentrun.CommandID(tc.want) {
				t.Fatalf("bound=%q err=%v, want %q", bound, err, tc.want)
			}
		})
	}
}

func TestDetachedGameDraftCanBeAbandonedOnlyByMatchingInterruption(t *testing.T) {
	application := newTestApp(t)
	story := mustCreateTestStory(t, application, interactive.CreateStoryRequest{Title: "Detached Game draft", StoryTellerID: "classic"})
	setBranchRuntime(t, application, story.ID, &config.RuntimeSelection{Kind: config.RuntimeClaude, Claude: &config.ClaudeRuntimeSettings{Model: "test"}})
	before := must(application.interactive.Snapshot(story.ID, "main"))(t)
	interrupted := commitInterruptedExternalGameTurn(t, application.interactive, story.ID, "detached-turn", "Open the gate", "The gate creaks.")
	if err := application.AbandonInteractiveInterruption(t.Context(), story.ID, "main", "wrong-interruption"); !errors.Is(err, ErrAgentContextChanged) {
		t.Fatalf("wrong interruption was accepted: %v", err)
	}
	mustOK(t, application.AbandonInteractiveInterruption(t.Context(), story.ID, "main", interrupted.ID))
	mustOK(t, application.AbandonInteractiveInterruption(t.Context(), story.ID, "main", interrupted.ID))
	if after, err := application.interactive.Snapshot(story.ID, "main"); err != nil || after.TurnCount != before.TurnCount || !reflect.DeepEqual(after.State, before.State) || len(after.PendingPlayerInputs) != 0 {
		t.Fatalf("abandonment affected committed Game state: %+v err=%v", after, err)
	}
}

func TestEmitInteractiveTurnPersisted(t *testing.T) {
	workspace, store := newTestInteractiveStore(t)
	story := must(store.CreateStory(interactive.CreateStoryRequest{Title: "收尾事件", StoryTellerID: "classic", PlanningMode: interactive.StoryPlanningModeEnabled}))(t)
	conversation := interactiveapp.NewConversation(store, t.TempDir(), workspace, story.ID, "main", "继续前进", 800, nil)
	var events []agentrun.Event
	_, _ = emitInteractiveTurnPersistedResult(store, story.ID, conversation, func(e agentrun.Event) { events = append(events, e) })
	if len(events) != 0 {
		t.Fatalf("expected no event before turn commit, got %d", len(events))
	}

	cycleID := fmt.Sprintf("test-cycle:%d", interactiveAgentTestCycle.Add(1))
	conversation.BindAgentCycleIdentity(agentrun.CycleIdentity{CommandID: agentrun.CommandID(cycleID), OperationID: agentrun.OperationID(cycleID), Cycle: 1})
	intent := must(interactive.NewPlayerInputIntent(interactive.DomainCommitIdentity{CommandID: cycleID, OperationID: cycleID, Cycle: 1}, "main", "继续前进"))(t)
	_ = must(store.CommitPlayerInput(story.ID, intent))(t)
	updates := []interactivestate.Update{
		{Op: "replace", Path: "/story/当前详细地点", Value: "测试场景"},
		{Op: "replace", Path: "/story/当前事件", Value: "确认雾中环境"},
	}
	choices := []string{"继续当前行动", "观察周围变化", "询问在场人物", "检查自身状态", "暂时等待"}
	if receipt, err := conversation.SubmitTurnResult(t.Context(), interactive.TurnSubmissionInput{
		StateUpdates: &updates, Choices: &choices,
		PlanUpdate: &interactive.TurnPlanUpdateInput{Mode: interactive.TurnPlanUpdateModeReplaceDocument, Markdown: "Keep branch coherent."},
	}); err != nil || !receipt.Ready {
		t.Fatalf("SubmitTurnResult = %#v err=%v", receipt, err)
	}
	mustOK(t, conversation.AppendAssistantWithThinking("雾气在门外散开。", "先确认场景。"))
	mustOK(t, conversation.CommitAgentCycleStage(t.Context(), agentrun.DomainCommitOutput, agentrun.Outcome{Status: agentrun.OutcomeCompleted}))
	turn, _, ok := conversation.LastTurnForState()
	if !ok {
		t.Fatal("expected last turn")
	}
	_ = must(store.AppendStateDelta(story.ID, interactive.AppendStateDeltaRequest{
		ParentID: turn.ID, BranchID: turn.BranchID,
		Ops: []interactivestate.Op{{Op: "merge", Path: "scene", Value: map[string]any{"location": "旧门外"}}},
	}))(t)
	mustOK(t, conversation.BindAgentCompaction(&agentcompaction.CompactionState{ID: "agent-checkpoint", Revision: 2, Summary: "bounded current story", SourceMessageCount: 2}))
	_ = must(emitInteractiveTurnPersistedResult(store, story.ID, conversation, func(e agentrun.Event) { events = append(events, e) }))(t)
	if len(events) != 1 || events[0].Type != "interactive_turn_persisted" {
		t.Fatalf("events = %#v", events)
	}
	payload, ok := events[0].Data.(InteractiveTurnPersistedEvent)
	if !ok || payload.StoryID != story.ID || payload.BranchID != "main" || payload.TurnCount != 1 ||
		payload.Turn.User != "继续前进" || payload.Turn.Narrative != "雾气在门外散开。" || payload.Turn.Thinking != "先确认场景。" ||
		payload.BranchPlan == nil || payload.BranchPlan.Markdown == "" ||
		payload.ContextCompaction == nil || payload.ContextCompaction.ID != "agent-checkpoint" ||
		payload.State["scene"].(map[string]any)["location"] != "旧门外" ||
		len(payload.Branches) != 1 || payload.Branches[0].ID != "main" || payload.Branches[0].Head != payload.Turn.ID {
		t.Fatalf("unexpected persisted payload: %#v", payload)
	}
	encoded := must(json.Marshal(payload))(t)
	var raw map[string]json.RawMessage
	mustOK(t, json.Unmarshal(encoded, &raw))
	for _, removed := range []string{"director_plan_status", "visible_docs"} {
		if _, found := raw[removed]; found {
			t.Fatalf("persisted turn exposed removed %s: %s", removed, encoded)
		}
	}
}

func TestBookGameCreationDefaultsAndNonRestriction(t *testing.T) {
	a := newTestApp(t)
	style := must(teller.NewLibrary(a.cfg.DataDir()).Get("classic"))(t)
	style.ID, style.Name = "cinematic", "Cinematic"
	_ = must(teller.NewLibrary(a.cfg.DataDir()).Create(style))(t)
	target := appsettings.Project(a.ProjectID())
	patch := func(raw string) {
		t.Helper()
		_ = must(a.SettingsService().Patch(target, config.SettingsLayerWorkspace, []byte(raw), ""))(t)
	}
	globalBefore := must(a.SettingsService().Snapshot(appsettings.Global()))(t)
	patch(`{"game_creation_defaults":{"narrative_style_id":"cinematic","image_preset_id":"","event_package_ids":[],"default_background":{"mode":"none"}}}`)
	first := mustCreateTestStory(t, a, interactive.CreateStoryRequest{Title: "Uses book defaults"})
	if first.StoryTellerID != "cinematic" || first.ModuleRefs.NarrativeStyleID != "cinematic" || !first.ModuleRefs.ImagePresetDisabled || !first.ModuleRefs.EventPackagesDisabled {
		t.Fatalf("defaults not captured: %+v", first)
	}
	patch(`{"game_creation_defaults":{"narrative_style_id":"classic"}}`)
	if explicit := mustCreateTestStory(t, a, interactive.CreateStoryRequest{Title: "Explicit choice", StoryTellerID: "cinematic"}); explicit.StoryTellerID != "cinematic" {
		t.Fatalf("explicit choice lost: %+v", explicit)
	}
	if second := mustCreateTestStory(t, a, interactive.CreateStoryRequest{Title: "New defaults"}); second.StoryTellerID != "classic" {
		t.Fatalf("new defaults not read: %+v", second)
	}
	for _, s := range must(a.InteractiveStories())(t).Stories {
		if s.ID == first.ID && !reflect.DeepEqual(s.ModuleRefs, first.ModuleRefs) {
			t.Fatal("existing story changed with book defaults")
		}
	}
	if globalAfter, err := a.SettingsService().Snapshot(appsettings.Global()); err != nil || !reflect.DeepEqual(globalBefore.User, globalAfter.User) {
		t.Fatalf("global preferences changed: %v", err)
	}

	patch(`{"game_creation_defaults":{"narrative_style_id":"missing","default_background":{"mode":"image","item_id":"missing","asset_id":"missing"}}}`)
	if inherited := mustCreateTestStory(t, a, interactive.CreateStoryRequest{PresentationSettings: &interactive.StoryPresentationSettings{Background: true, Characters: true}}); inherited.ModuleRefs.NarrativeStyleID != "missing" {
		t.Fatalf("recommended choice lost: %+v", inherited)
	}
	refs := interactive.DefaultStoryDirectorModuleRefs()
	refs.NarrativeStyleID, refs.NarrativeStyleDisabled = "", true
	if cleared := mustCreateTestStory(t, a, interactive.CreateStoryRequest{ModuleRefs: &refs, PresentationSettings: &interactive.StoryPresentationSettings{Background: true, Characters: true}}); !cleared.ModuleRefs.NarrativeStyleDisabled || cleared.PresentationSettings.DefaultBackground != nil {
		t.Fatalf("explicit clear was overridden: %+v", cleared)
	}
	mustCreateTestStory(t, a, interactive.CreateStoryRequest{Preview: true})
}

func TestInteractiveSnapshotOpeningProtagonistUpdateAndTaskInfo(t *testing.T) {
	t.Run("snapshot_survives_closed_runtime_and_planning_defaults", func(t *testing.T) {
		workspace, store := newTestInteractiveStore(t)
		story := must(store.CreateStory(interactive.CreateStoryRequest{Title: "canonical story", StoryTellerID: "classic"}))(t)
		_ = must(store.AppendTurn(story.ID, interactive.AppendTurnRequest{BranchID: "main", User: "continue", Narrative: "The committed turn remains visible."}))(t)
		rt := agentexecution.NewEphemeralRuntime()
		mustOK(t, rt.Close(t.Context()))
		svc := &App{workspace: workspace, interactive: store, executionRuntime: rt}
		if snap, err := svc.InteractiveSnapshot(story.ID, "main"); err != nil || snap.TurnCount != 1 || len(snap.Turns) != 1 || snap.Turns[0].Narrative != "The committed turn remains visible." || snap.ContextCompaction != nil {
			t.Fatalf("canonical snapshot = %#v err=%v", snap, err)
		}
		for _, mode := range []struct{ in, want string }{{"", interactive.StoryPlanningModeEnabled}, {interactive.StoryPlanningModeDisabled, interactive.StoryPlanningModeDisabled}} {
			if req, err := (&App{}).withStoryCreationDefaults(interactive.CreateStoryRequest{Title: "planning", PlanningMode: mode.in}); err != nil || req.PlanningMode != mode.want {
				t.Fatalf("planning mode(%q) = %q err=%v", mode.in, req.PlanningMode, err)
			}
		}
	})

	t.Run("opening_and_protagonist_selection", func(t *testing.T) {
		ws, store := newTestInteractiveStore(t)
		loreStore := booklore.NewStore(ws)
		for _, item := range []booklore.ItemInput{
			{ID: "companion", Type: "character", Name: "顾岚", Tags: []string{"同伴"}, BriefDescription: "机关师"},
			{ID: "rival", Type: "character", Name: "陆沉", Tags: []string{"对手"}, BriefDescription: "剑客"},
		} {
			_ = must(loreStore.Create(item))(t)
		}
		story := must(store.CreateStory(interactive.CreateStoryRequest{Title: "雾港"}))(t)
		instruction := must((&App{workspace: ws, interactive: store}).InteractiveStoryOpeningInstruction(story.ID, "main"))(t)
		for _, want := range []string{"select_story_protagonist", `lore_item_id="companion"`, `lore_item_id="rival"`, "Every listed character is eligible regardless of tags"} {
			if !strings.Contains(instruction, want) {
				t.Fatalf("opening catalog missing %q: %s", want, instruction)
			}
		}

		ws2, store2 := newTestInteractiveStore(t)
		_ = must(booklore.NewStore(ws2).Create(booklore.ItemInput{ID: "hero", Type: "character", Name: "林川", Tags: []string{"主角"}, Content: "失忆的领航员。"}))(t)
		story2 := must(store2.CreateStory(interactive.CreateStoryRequest{Title: "雾港"}))(t)
		if instr, err := (&App{workspace: ws2, interactive: store2}).InteractiveStoryOpeningInstruction(story2.ID, "main"); err != nil || strings.Contains(instr, "select_story_protagonist") {
			t.Fatalf("tagged default should resolve before run: %s err=%v", instr, err)
		}
		if sc, err := store2.StoryContext(story2.ID, "main"); err != nil || sc.Meta.Protagonist.Mode != interactive.StoryProtagonistModeLore || sc.Meta.Protagonist.SourceLoreItemID != "hero" {
			t.Fatalf("tagged default not frozen: %#v err=%v", sc.Meta.Protagonist, err)
		}

		snap, err := storyProtagonistSnapshotFromLoreItem(booklore.Item{ID: "hero", Enabled: true, Type: "character", Name: "林川", BriefDescription: "失忆的领航员", Content: "熟悉旧港的每一条水道。", UpdatedAt: "2026-08-31T00:00:00Z"})
		if err != nil || snap.Mode != interactive.StoryProtagonistModeLore || snap.Name != "林川" || snap.Profile != "熟悉旧港的每一条水道。" || snap.SourceLoreItemID != "hero" || snap.SourceLoreUpdatedAt == "" {
			t.Fatalf("unexpected protagonist snapshot: %#v err=%v", snap, err)
		}
		for _, invalid := range []booklore.Item{{ID: "disabled", Enabled: false, Type: "character", Name: "林川"}, {ID: "place", Enabled: true, Type: "location", Name: "雾港"}} {
			if _, err := storyProtagonistSnapshotFromLoreItem(invalid); err == nil {
				t.Fatalf("expected unavailable lore item rejected: %#v", invalid)
			}
		}
		items := []booklore.Item{
			{ID: "companion", Enabled: true, Type: "character", Name: "顾岚", Tags: []string{"同伴"}},
			{ID: "hero", Enabled: true, Type: "character", Name: "林川", Tags: []string{"Protagonist"}},
			{ID: "place", Enabled: true, Type: "location", Name: "雾港", Tags: []string{"主角"}},
		}
		if selected, ok := defaultTaggedLoreProtagonist(items); !ok || selected.ID != "hero" {
			t.Fatalf("tagged default = %v %#v", ok, selected)
		}
		if _, ok := defaultTaggedLoreProtagonist(items[:1]); ok {
			t.Fatal("untagged character should not become default")
		}
	})

	t.Run("story_update_during_active_turn_and_task_attachment_projection", func(t *testing.T) {
		application := newTestApp(t)
		story := mustCreateTestStory(t, application, interactive.CreateStoryRequest{Title: "Active story update", StoryTellerID: "classic"})
		task := apptask.New(func(ctx context.Context, _ *apptask.Task, emit func(agentrun.Event)) {
			<-ctx.Done()
			emit(agentrun.Event{Type: "aborted", Data: map[string]string{"reason": "test cleanup"}})
		})
		application.mu.Lock()
		application.activeInteractiveRun = &interactiveTaskRun{task: task, info: InteractiveTaskInfo{ProjectID: application.cfg.ProjectID, Workspace: application.workspace, StoryID: story.ID, BranchID: "main"}}
		application.mu.Unlock()
		t.Cleanup(func() { task.Abort(); <-task.Done() })

		settings := interactive.StoryCheckSettings{RollModifier: 10}
		if updated, err := application.UpdateInteractiveStory(story.ID, interactive.UpdateStoryRequest{CheckSettings: &settings}); err != nil || updated.CheckSettings.RollModifier != 10 {
			t.Fatalf("tuning update = %#v err=%v", updated, err)
		}
		policy := interactive.StoryStateSchemaPolicy{Mode: interactive.StoryStateSchemaModeFixedTemplate}
		if _, err := application.UpdateInteractiveStory(story.ID, interactive.UpdateStoryRequest{StateSchemaPolicy: &policy}); !errors.Is(err, ErrAgentOperationActive) {
			t.Fatalf("structural update err = %v, want ErrAgentOperationActive", err)
		}
		if s := task.Snapshot(); s.CancelRequested || s.Finished {
			t.Fatalf("story updates interrupted active turn: %#v", s)
		}

		orig := agentschema.Attachment{ID: "att-1", Name: "map.png", MediaType: "image/png", Size: 42, Path: "/private/input/map.png", SHA256: "digest"}
		identity := interactiveStartIdentity{request: InteractiveAgentStartRequest{CommandID: "command-1", StoryID: "story-1", BranchID: "main", Message: "Inspect the map", AttachedFiles: []agentschema.Attachment{orig}}}
		info := identity.taskInfo("task-1")
		if len(info.Attachments) != 1 || info.Attachments[0].ID != orig.ID || info.Attachments[0].Path != "" || info.Attachments[0].SHA256 != "" || identity.request.AttachedFiles[0].Path != orig.Path {
			t.Fatalf("task attachment projection = %#v orig=%#v", info.Attachments, identity.request.AttachedFiles[0])
		}
	})

	t.Run("manual_context_removal_prepares_fresh_sessions", func(t *testing.T) {
		application := newTestApp(t)
		if removed, err := application.AgentChat().RemoveContextCompaction(t.Context(), agentchatapp.Binding{ProjectID: application.ProjectID(), SessionID: application.session.ID}, "remove-empty-writing-checkpoint"); err != nil || removed {
			t.Fatalf("fresh writing maintenance: removed=%t err=%v", removed, err)
		}
		story := mustCreateTestStory(t, application, interactive.CreateStoryRequest{Title: "Fresh game maintenance", StoryTellerID: "classic"})
		if removed, err := application.RemoveInteractiveContextCompactionCommand(t.Context(), story.ID, "main", "remove-empty-game-checkpoint"); err != nil || removed {
			t.Fatalf("fresh game maintenance: removed=%t err=%v", removed, err)
		}
		if snap, err := application.interactive.Snapshot(story.ID, "main"); err != nil || len(snap.Turns) != 0 {
			t.Fatalf("maintenance created unexpected turn: %d err=%v", len(snap.Turns), err)
		}
	})
}
