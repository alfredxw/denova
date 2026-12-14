package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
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
	intent, err := interactive.NewPlayerInputIntent(interactive.DomainCommitIdentity{
		CommandID: command, OperationID: "external-game-" + hex.EncodeToString(digest[:16]), Cycle: 1,
	}, "main", "Input for "+command)
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := store.CommitPlayerInput(storyID, intent)
	if err != nil {
		t.Fatal(err)
	}
	return accepted.Event.ID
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
	store := interactive.NewStore(t.TempDir())
	t.Cleanup(func() { _ = store.Close() })
	story, err := store.CreateStory(interactive.CreateStoryRequest{Title: title})
	if err != nil {
		t.Fatal(err)
	}
	inputIDs := make([]string, len(commands))
	for i, cmd := range commands {
		inputIDs[i] = commitExternalGameInput(t, store, story.ID, cmd)
	}
	options := agentrun.Options{ProjectID: "stable-project", AgentKind: agentrun.AgentKindInteractiveStory, StoryID: story.ID, BranchID: "main", Mode: "interactive"}
	state, err := agentruntime.GameState(options, store)
	if err != nil {
		t.Fatal(err)
	}
	engines := agentruntime.NewEngines()
	t.Cleanup(func() { _ = engines.Close() })
	control, err := engines.ExternalControl(options, state)
	if err != nil {
		t.Fatal(err)
	}
	return store, story.ID, control, options, state, inputIDs
}

func startAndSignalGameRound(t *testing.T, control *agentruntime.ExternalController, input agentruntime.ExternalCycleInput, cmdKind agentexecution.CommandKind, cmdID string, want agentrun.OutcomeStatus) agentrun.CommandReceipt {
	t.Helper()
	started := make(chan struct{})
	run, err := control.Start(t.Context(), input, gameAbortWaitFactory(started), nil)
	if err != nil {
		t.Fatal(err)
	}
	outcomeCh := make(chan agentrun.Outcome, 1)
	go func() { outcomeCh <- run.Wait(t.Context()) }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("game round did not start")
	}
	if _, err := control.Submit(t.Context(), agentruntime.Command{Kind: cmdKind, CommandID: cmdID, OperationID: run.Receipt().OperationID}); err != nil {
		t.Fatal(err)
	}
	if outcome := <-outcomeCh; outcome.Status != want {
		t.Fatalf("round %q outcome = %+v, want %q", input.Request.CommandID, outcome, want)
	}
	return run.Receipt()
}

func assertSinglePendingGameInput(t *testing.T, store *interactive.Store, storyID, wantID string) {
	t.Helper()
	snapshot, err := store.Snapshot(storyID, "main")
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.PendingPlayerInputs) != 1 || snapshot.PendingPlayerInputs[0].ID != wantID {
		t.Fatalf("pending inputs = %+v, want only %q", snapshot.PendingPlayerInputs, wantID)
	}
}

func TestAbortSettlementIsLimitedToExactGameCommand(t *testing.T) {
	root := t.TempDir()
	store := interactive.NewStore(root)
	defer store.Close()
	story, err := store.CreateStory(interactive.CreateStoryRequest{Title: "Parallel accepted inputs"})
	if err != nil {
		t.Fatal(err)
	}
	before, err := store.Snapshot(story.ID, "main")
	if err != nil {
		t.Fatal(err)
	}
	_ = commitExternalGameInput(t, store, story.ID, "first")
	second := commitExternalGameInput(t, store, story.ID, "second")
	if err := settleAbortedExternalGameInput(store, story.ID, "main", "first"); err != nil {
		t.Fatal(err)
	}
	if err := settleAbortedExternalGameInput(store, story.ID, "main", "first"); err != nil {
		t.Fatalf("retry: %v", err)
	}
	cold := interactive.NewStore(root)
	defer cold.Close()
	after, err := cold.Snapshot(story.ID, "main")
	if err != nil {
		t.Fatal(err)
	}
	if after.TurnCount != before.TurnCount || !reflect.DeepEqual(after.State, before.State) {
		t.Fatal("aborting a command changed committed story state")
	}
	assertSinglePendingGameInput(t, cold, story.ID, second)
}

func TestAbortReplayKeepsNextPausedGameRoundInput(t *testing.T) {
	store, storyID, control, _, _, ids := setupExternalGameControl(t, "Abort replay", "round-1", "round-2")
	receipt := startAndSignalGameRound(t, control, agentruntime.ExternalCycleInput{Request: agentchat.ChatRequest{CommandID: "round-1", Message: "Round one"}}, agentexecution.CommandAbort, "stop-1", agentrun.OutcomeAborted)
	if err := settleBoundAbortedGameInput(t.Context(), control, store, storyID, "main", "stop-1"); err != nil {
		t.Fatal(err)
	}
	assertSinglePendingGameInput(t, store, storyID, ids[1])

	startAndSignalGameRound(t, control, agentruntime.ExternalCycleInput{Request: agentchat.ChatRequest{CommandID: "round-2", Message: "Round two"}}, agentexecution.CommandSuspend, "pause-2", agentrun.OutcomeSuspended)
	if _, err := control.Submit(t.Context(), agentruntime.Command{Kind: agentexecution.CommandAbort, CommandID: "stop-1", OperationID: receipt.OperationID}); err != nil {
		t.Fatalf("replay after pause: %v", err)
	}
	if err := settleBoundAbortedGameInput(t.Context(), control, store, storyID, "main", "stop-1"); err != nil {
		t.Fatal(err)
	}
	assertSinglePendingGameInput(t, store, storyID, ids[1])
	if status, err := control.Status(t.Context()); err != nil || status.Phase != agentrun.RunPhaseSuspended || status.ActiveCommandID != "round-2" {
		t.Fatalf("replay changed paused round: %+v err=%v", status, err)
	}
}

func TestRecoveryAbortReplayKeepsNextPausedGameRoundInput(t *testing.T) {
	store, storyID, control, options, state, ids := setupExternalGameControl(t, "Recovery abort replay", "round-1", "round-2")
	if _, err := control.Start(t.Context(), agentruntime.ExternalCycleInput{Request: agentchat.ChatRequest{CommandID: "round-1", Message: "Round one"}}, nil, nil); err != nil {
		t.Fatal(err)
	}
	restarted := agentruntime.NewEngines()
	defer restarted.Close()
	control, err := restarted.ExternalControl(options, state)
	if err != nil {
		t.Fatal(err)
	}
	status, err := control.Status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var abortAction agentexecution.RuntimeRecoveryAction
	for _, action := range agentexecution.RuntimeRecoveryActions(status) {
		if action.Kind == agentexecution.RuntimeRecoveryAbort {
			abortAction = action
			break
		}
	}
	if abortAction.Kind == "" {
		t.Fatalf("no recovery abort action in %+v", status)
	}
	aborted, err := control.Resume(t.Context(), abortAction, gameAbortWaitFactory(make(chan struct{})), nil)
	if err != nil || aborted.Wait(t.Context()).Status != agentrun.OutcomeAborted {
		t.Fatalf("recovery abort failed: err=%v", err)
	}
	if err := settleRecoveredAbortedGameInput(t.Context(), control, store, storyID, "main", abortAction); err != nil {
		t.Fatal(err)
	}
	assertSinglePendingGameInput(t, store, storyID, ids[1])

	startAndSignalGameRound(t, control, agentruntime.ExternalCycleInput{Request: agentchat.ChatRequest{CommandID: "round-2", Message: "Round two"}}, agentexecution.CommandSuspend, "pause-2", agentrun.OutcomeSuspended)
	replayed, err := control.Resume(t.Context(), abortAction, gameAbortWaitFactory(make(chan struct{})), nil)
	if err != nil || replayed.Wait(t.Context()).Status != agentrun.OutcomeAborted {
		t.Fatalf("replayed recovery abort failed: err=%v", err)
	}
	if err := settleRecoveredAbortedGameInput(t.Context(), control, store, storyID, "main", abortAction); err != nil {
		t.Fatal(err)
	}
	assertSinglePendingGameInput(t, store, storyID, ids[1])
	if status, err = control.Status(t.Context()); err != nil || status.Phase != agentrun.RunPhaseSuspended || status.ActiveCommandID != "round-2" {
		t.Fatalf("replayed recovery abort changed paused round: %+v err=%v", status, err)
	}
}

func TestAbortSettlementAfterEngineSwitchResumeClearsOriginalInput(t *testing.T) {
	store, storyID, control, _, _, _ := setupExternalGameControl(t, "Engine switch resume abort", "round-1")
	startAndSignalGameRound(t, control, agentruntime.ExternalCycleInput{Request: agentchat.ChatRequest{CommandID: "round-1", Message: "Round one"}}, agentexecution.CommandSuspend, "pause-1", agentrun.OutcomeSuspended)
	if err := control.DetachSuspendedGameForEngineSwitch(t.Context(), "round-1"); err != nil {
		t.Fatal(err)
	}
	resumedReceipt := startAndSignalGameRound(t, control, agentruntime.ExternalCycleInput{Request: agentchat.ChatRequest{CommandID: "resume-round", Message: "Continue."}, BoundCommandID: "round-1"}, agentexecution.CommandSuspend, "pause-2", agentrun.OutcomeSuspended)
	if _, err := control.Submit(t.Context(), agentruntime.Command{Kind: agentexecution.CommandAbort, CommandID: "stop-2", OperationID: resumedReceipt.OperationID}); err != nil {
		t.Fatal(err)
	}
	if binding, err := control.AbortedInputCommandID(t.Context(), "stop-2"); err != nil || binding != "round-1" {
		t.Fatalf("aborted input binding = %q, %v; want round-1", binding, err)
	}
	if err := settleBoundAbortedGameInput(t.Context(), control, store, storyID, "main", "stop-2"); err != nil {
		t.Fatal(err)
	}
	if snap, err := store.Snapshot(storyID, "main"); err != nil || len(snap.PendingPlayerInputs) != 0 {
		t.Fatalf("pending inputs left after stop: %+v err=%v", snap.PendingPlayerInputs, err)
	}
	if _, err := store.PendingTurnInterruption(storyID, "main"); err != nil {
		t.Fatal(err)
	}
	if status, err := control.Status(t.Context()); err != nil || status.Phase != agentrun.RunPhaseIdle {
		t.Fatalf("controller phase after stop = %+v err=%v", status, err)
	}
}

func TestResolveGameResumeBinding(t *testing.T) {
	newStory := func(t *testing.T) (*interactive.Store, string, string) {
		t.Helper()
		store := interactive.NewStore(t.TempDir())
		t.Cleanup(func() { _ = store.Close() })
		story, err := store.CreateStory(interactive.CreateStoryRequest{Title: "Binding"})
		if err != nil {
			t.Fatal(err)
		}
		return store, story.ID, commitExternalGameInput(t, store, story.ID, "round-1")
	}
	t.Run("empty", func(t *testing.T) {
		store, storyID, _ := newStory(t)
		if bound, err := resolveGameResumeBinding(store, storyID, "main", ""); err != nil || bound != "" {
			t.Fatalf("bound=%q err=%v", bound, err)
		}
	})
	t.Run("mismatch", func(t *testing.T) {
		store, storyID, _ := newStory(t)
		if _, err := resolveGameResumeBinding(store, storyID, "main", "dangling"); err == nil || !strings.Contains(err.Error(), "interruption changed") {
			t.Fatalf("err=%v", err)
		}
	})
	t.Run("matching", func(t *testing.T) {
		store, storyID, inputID := newStory(t)
		if bound, err := resolveGameResumeBinding(store, storyID, "main", inputID+"-interrupted"); err != nil || bound != "round-1" {
			t.Fatalf("bound=%q err=%v", bound, err)
		}
	})
	t.Run("settled", func(t *testing.T) {
		store, storyID, inputID := newStory(t)
		if err := store.AbandonPendingTurn(storyID, "main", inputID); err != nil {
			t.Fatal(err)
		}
		if _, err := resolveGameResumeBinding(store, storyID, "main", inputID+"-interrupted"); err == nil || !strings.Contains(err.Error(), "interruption changed") {
			t.Fatalf("err=%v", err)
		}
	})
}

func TestDetachedGameDraftCanBeAbandonedOnlyByMatchingInterruption(t *testing.T) {
	application := newExecutionProfileTestApp(t)
	story := mustCreateTestStory(t, application, interactive.CreateStoryRequest{Title: "Detached Game draft", StoryTellerID: "classic"})
	binding := ConversationConfigBinding{Mode: ConversationModeInteractive, ProjectID: application.ProjectID(), StoryID: story.ID, BranchID: "main"}
	initial, err := application.ConversationConfig(t.Context(), binding)
	if err != nil {
		t.Fatal(err)
	}
	cli := initial.Config
	cli.Runtime = &config.RuntimeSelection{Kind: config.RuntimeClaude, Claude: &config.ClaudeRuntimeSettings{Model: "test"}}
	if _, err := application.interactive.SetBranchRuntimeConfig(story.ID, "main", cli, initial.Revision); err != nil {
		t.Fatal(err)
	}
	before, err := application.interactive.Snapshot(story.ID, "main")
	if err != nil {
		t.Fatal(err)
	}
	intent, err := interactive.NewPlayerInputIntent(interactive.DomainCommitIdentity{CommandID: "detached-turn", OperationID: "external-game-detached-turn", Cycle: 1}, "main", "Open the gate")
	if err != nil {
		t.Fatal(err)
	}
	input, err := application.interactive.CommitPlayerInput(story.ID, intent)
	if err != nil {
		t.Fatal(err)
	}
	interrupted, err := application.interactive.MarkTurnInterrupted(story.ID, "main", input.Event.ID, intent.Text, "The gate creaks.", "connection_lost")
	if err != nil {
		t.Fatal(err)
	}
	if err := application.AbandonInteractiveInterruption(t.Context(), story.ID, "main", "wrong-interruption"); !errors.Is(err, ErrAgentContextChanged) {
		t.Fatalf("wrong interruption was accepted: %v", err)
	}
	if err := application.AbandonInteractiveInterruption(t.Context(), story.ID, "main", interrupted.ID); err != nil {
		t.Fatal(err)
	}
	if err := application.AbandonInteractiveInterruption(t.Context(), story.ID, "main", interrupted.ID); err != nil {
		t.Fatalf("repeated abandonment should be idempotent: %v", err)
	}
	if after, err := application.interactive.Snapshot(story.ID, "main"); err != nil || after.TurnCount != before.TurnCount || !reflect.DeepEqual(after.State, before.State) || len(after.PendingPlayerInputs) != 0 {
		t.Fatalf("abandonment affected committed Game state: %+v err=%v", after, err)
	}
}

func TestEmitInteractiveTurnPersisted(t *testing.T) {
	workspace := t.TempDir()
	store := interactive.NewStore(workspace)
	defer store.Close()
	story, err := store.CreateStory(interactive.CreateStoryRequest{Title: "收尾事件", StoryTellerID: "classic", PlanningMode: interactive.StoryPlanningModeEnabled})
	if err != nil {
		t.Fatal(err)
	}
	conversation := interactiveapp.NewConversation(store, t.TempDir(), workspace, story.ID, "main", "继续前进", 800, nil)
	var events []agentrun.Event
	emitInteractiveTurnPersisted(store, story.ID, conversation, func(e agentrun.Event) { events = append(events, e) })
	if len(events) != 0 {
		t.Fatalf("expected no event before turn commit, got %d", len(events))
	}

	cycleID := fmt.Sprintf("test-cycle:%d", interactiveAgentTestCycle.Add(1))
	conversation.BindAgentCycleIdentity(agentrun.CycleIdentity{CommandID: agentrun.CommandID(cycleID), OperationID: agentrun.OperationID(cycleID), Cycle: 1})
	intent, err := interactive.NewPlayerInputIntent(interactive.DomainCommitIdentity{CommandID: cycleID, OperationID: cycleID, Cycle: 1}, "main", "继续前进")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CommitPlayerInput(story.ID, intent); err != nil {
		t.Fatal(err)
	}
	updates := []interactivestate.Update{
		{Op: "replace", Path: "/story/当前详细地点", Value: "测试场景"},
		{Op: "replace", Path: "/story/当前事件", Value: "确认雾中环境"},
	}
	choices := []string{"继续当前行动", "观察周围变化", "询问在场人物", "检查自身状态", "暂时等待"}
	receipt, err := conversation.SubmitTurnResult(context.Background(), interactive.TurnSubmissionInput{
		StateUpdates: &updates, Choices: &choices,
		PlanUpdate: &interactive.TurnPlanUpdateInput{Mode: interactive.TurnPlanUpdateModeReplaceDocument, Markdown: "Keep branch coherent."},
	})
	if err != nil || !receipt.Ready {
		t.Fatalf("SubmitTurnResult = %#v err=%v", receipt, err)
	}
	if err := conversation.AppendAssistantWithThinking("雾气在门外散开。", "先确认场景。"); err != nil {
		t.Fatal(err)
	}
	if err := conversation.CommitAgentCycleStage(context.Background(), agentrun.DomainCommitOutput, agentrun.Outcome{Status: agentrun.OutcomeCompleted}); err != nil {
		t.Fatal(err)
	}
	turn, _, ok := conversation.LastTurnForState()
	if !ok {
		t.Fatal("expected last turn")
	}
	if _, err := store.AppendStateDelta(story.ID, interactive.AppendStateDeltaRequest{
		ParentID: turn.ID, BranchID: turn.BranchID,
		Ops: []interactivestate.Op{{Op: "merge", Path: "scene", Value: map[string]any{"location": "旧门外"}}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := conversation.BindAgentCompaction(&agentcompaction.CompactionState{ID: "agent-checkpoint", Revision: 2, Summary: "bounded current story", SourceMessageCount: 2}); err != nil {
		t.Fatal(err)
	}

	emitInteractiveTurnPersisted(store, story.ID, conversation, func(e agentrun.Event) { events = append(events, e) })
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
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &raw); err != nil {
		t.Fatal(err)
	}
	if _, hasPlanStatus := raw["director_plan_status"]; hasPlanStatus {
		t.Fatalf("persisted turn exposed removed director_plan_status: %s", encoded)
	}
	if _, hasVisibleDocs := raw["visible_docs"]; hasVisibleDocs {
		t.Fatalf("persisted turn exposed removed visible_docs: %s", encoded)
	}
}

func TestBookGameCreationDefaultsAndNonRestriction(t *testing.T) {
	a := newExecutionProfileTestApp(t)
	style, err := teller.NewLibrary(a.cfg.DataDir()).Get("classic")
	if err != nil {
		t.Fatal(err)
	}
	style.ID, style.Name = "cinematic", "Cinematic"
	if _, err := teller.NewLibrary(a.cfg.DataDir()).Create(style); err != nil {
		t.Fatal(err)
	}
	target := appsettings.Project(a.ProjectID())
	patch := func(raw string) {
		t.Helper()
		if _, err := a.SettingsService().Patch(target, config.SettingsLayerWorkspace, []byte(raw), ""); err != nil {
			t.Fatal(err)
		}
	}
	globalBefore, err := a.SettingsService().Snapshot(appsettings.Global())
	if err != nil {
		t.Fatal(err)
	}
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
	index, err := a.InteractiveStories()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range index.Stories {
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
		workspace := t.TempDir()
		store := interactive.NewStore(workspace)
		defer store.Close()
		story, err := store.CreateStory(interactive.CreateStoryRequest{Title: "canonical story", StoryTellerID: "classic"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.AppendTurn(story.ID, interactive.AppendTurnRequest{BranchID: "main", User: "continue", Narrative: "The committed turn remains visible."}); err != nil {
			t.Fatal(err)
		}
		rt := agentexecution.NewEphemeralRuntime()
		if err := rt.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
		svc := &App{workspace: workspace, interactive: store, executionRuntime: rt}
		snap, err := svc.InteractiveSnapshot(story.ID, "main")
		if err != nil || snap.TurnCount != 1 || len(snap.Turns) != 1 || snap.Turns[0].Narrative != "The committed turn remains visible." || snap.ContextCompaction != nil {
			t.Fatalf("canonical snapshot = %#v err=%v", snap, err)
		}
		if req, err := (&App{}).withStoryCreationDefaults(interactive.CreateStoryRequest{Title: "planning default"}); err != nil || req.PlanningMode != interactive.StoryPlanningModeEnabled {
			t.Fatalf("planning default = %q err=%v", req.PlanningMode, err)
		}
		if req, err := (&App{}).withStoryCreationDefaults(interactive.CreateStoryRequest{Title: "free play", PlanningMode: interactive.StoryPlanningModeDisabled}); err != nil || req.PlanningMode != interactive.StoryPlanningModeDisabled {
			t.Fatalf("explicit disabled planning mode = %q err=%v", req.PlanningMode, err)
		}
	})

	t.Run("opening_and_protagonist_selection", func(t *testing.T) {
		ws := t.TempDir()
		loreStore := booklore.NewStore(ws)
		for _, item := range []booklore.ItemInput{
			{ID: "companion", Type: "character", Name: "顾岚", Tags: []string{"同伴"}, BriefDescription: "机关师"},
			{ID: "rival", Type: "character", Name: "陆沉", Tags: []string{"对手"}, BriefDescription: "剑客"},
		} {
			if _, err := loreStore.Create(item); err != nil {
				t.Fatal(err)
			}
		}
		store := interactive.NewStore(ws)
		defer store.Close()
		story, err := store.CreateStory(interactive.CreateStoryRequest{Title: "雾港"})
		if err != nil {
			t.Fatal(err)
		}
		instruction, err := (&App{workspace: ws, interactive: store}).InteractiveStoryOpeningInstruction(story.ID, "main")
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"select_story_protagonist", `lore_item_id="companion"`, `lore_item_id="rival"`, "Every listed character is eligible regardless of tags"} {
			if !strings.Contains(instruction, want) {
				t.Fatalf("opening catalog missing %q: %s", want, instruction)
			}
		}

		ws2 := t.TempDir()
		if _, err := booklore.NewStore(ws2).Create(booklore.ItemInput{ID: "hero", Type: "character", Name: "林川", Tags: []string{"主角"}, Content: "失忆的领航员。"}); err != nil {
			t.Fatal(err)
		}
		store2 := interactive.NewStore(ws2)
		defer store2.Close()
		story2, err := store2.CreateStory(interactive.CreateStoryRequest{Title: "雾港"})
		if err != nil {
			t.Fatal(err)
		}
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
		application := newExecutionProfileTestApp(t)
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
		application := newExecutionProfileTestApp(t)
		ctx := context.Background()
		if removed, err := application.AgentChat().RemoveContextCompaction(ctx, agentchatapp.Binding{ProjectID: application.ProjectID(), SessionID: application.session.ID}, "remove-empty-writing-checkpoint"); err != nil || removed {
			t.Fatalf("fresh writing maintenance: removed=%t err=%v", removed, err)
		}
		story := mustCreateTestStory(t, application, interactive.CreateStoryRequest{Title: "Fresh game maintenance", StoryTellerID: "classic"})
		if removed, err := application.RemoveInteractiveContextCompactionCommand(ctx, story.ID, "main", "remove-empty-game-checkpoint"); err != nil || removed {
			t.Fatalf("fresh game maintenance: removed=%t err=%v", removed, err)
		}
		if snap, err := application.interactive.Snapshot(story.ID, "main"); err != nil || len(snap.Turns) != 0 {
			t.Fatalf("maintenance created unexpected turn: %d err=%v", len(snap.Turns), err)
		}
	})
}
