package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"denova/config"
	"denova/internal/agentprofiles"
	agentchat "denova/internal/agents/chat"
	agentconversation "denova/internal/agents/conversation"
	"denova/internal/agents/conversationconfig"
	agentexecution "denova/internal/agents/execution"
	agentrun "denova/internal/agents/run"
	agentruntime "denova/internal/agents/runtime"
	"denova/internal/agents/runtime/external"
	"denova/internal/agents/session"
	agentchatapp "denova/internal/app/agentchat"
	interactiveapp "denova/internal/app/interactive"
	appsettings "denova/internal/app/settings"
	apptask "denova/internal/app/task"
	"denova/internal/interactive"
)

type testExternalCycleFunc func(context.Context) agentrun.Outcome

func (fn testExternalCycleFunc) Wait(ctx context.Context) agentrun.Outcome { return fn(ctx) }

func mustPatchUserSettings(t *testing.T, application *App, raw string) {
	t.Helper()
	if _, err := application.SettingsService().Patch(appsettings.Global(), config.SettingsLayerUser, []byte(raw), ""); err != nil {
		t.Fatal(err)
	}
}

func mustCreateTestStory(t *testing.T, application *App, req interactive.CreateStoryRequest) interactive.StorySummary {
	t.Helper()
	story, err := application.CreateInteractiveStory(req)
	if err != nil {
		t.Fatal(err)
	}
	return story
}

func TestGameDoesNotExposeGoalForAnyRuntime(t *testing.T) {
	application := newExecutionProfileTestApp(t)
	story := mustCreateTestStory(t, application, interactive.CreateStoryRequest{Title: "Game without Goal", StoryTellerID: "classic"})
	binding := ConversationConfigBinding{Mode: ConversationModeInteractive, ProjectID: application.ProjectID(), StoryID: story.ID, BranchID: "main"}
	for _, kind := range []config.RuntimeID{config.RuntimeNative, config.RuntimeCodex, config.RuntimeClaude} {
		t.Run(string(kind), func(t *testing.T) {
			current, err := application.ConversationConfig(t.Context(), binding)
			if err != nil {
				t.Fatal(err)
			}
			next := current.Config
			next.Runtime = &config.RuntimeSelection{Kind: kind}
			if kind == config.RuntimeCodex {
				next.Runtime.Codex = &config.CodexRuntimeSettings{Model: "fixture"}
			} else if kind == config.RuntimeClaude {
				next.Runtime.Claude = &config.ClaudeRuntimeSettings{Model: "fixture"}
			}
			if _, err := application.interactive.SetBranchRuntimeConfig(story.ID, "main", next, current.Revision); err != nil {
				t.Fatal(err)
			}
			if _, _, err := application.ConversationGoal(t.Context(), binding); !errors.Is(err, conversationconfig.ErrRuntimeCapabilityUnsupported) {
				t.Fatalf("Game Goal read was not rejected: %v", err)
			}
			if _, err := application.MutateConversationGoal(t.Context(), binding, ConversationGoalMutation{Action: "set", Objective: "Continue automatically"}); !errors.Is(err, conversationconfig.ErrRuntimeCapabilityUnsupported) {
				t.Fatalf("Game Goal mutation was not rejected: %v", err)
			}
		})
	}
}

func TestGameRuntimeSwitchAdmissionAndCrashProjection(t *testing.T) {
	application := newExecutionProfileTestApp(t)
	story := mustCreateTestStory(t, application, interactive.CreateStoryRequest{Title: "Game switch admission", StoryTellerID: "classic"})
	binding := ConversationConfigBinding{Mode: ConversationModeInteractive, ProjectID: application.ProjectID(), StoryID: story.ID, BranchID: "main"}
	initial, err := application.ConversationConfig(t.Context(), binding)
	if err != nil {
		t.Fatal(err)
	}
	externalConfig := initial.Config
	externalConfig.Runtime = &config.RuntimeSelection{Kind: config.RuntimeClaude, Claude: &config.ClaudeRuntimeSettings{Model: "test"}}
	saved, err := application.interactive.SetBranchRuntimeConfig(story.ID, "main", externalConfig, initial.Revision)
	if err != nil {
		t.Fatal(err)
	}
	selection := ConversationConfigPatch{Runtime: &config.RuntimeSelection{Kind: config.RuntimeNative}}
	task, err := apptask.NewDeferred(nil)
	if err != nil {
		t.Fatal(err)
	}
	application.mu.Lock()
	application.activeInteractiveRun = &interactiveTaskRun{task: task, info: InteractiveTaskInfo{ProjectID: binding.ProjectID, Workspace: application.workspace, StoryID: story.ID, BranchID: "main"}}
	application.mu.Unlock()
	if _, err := application.PatchConversationConfig(t.Context(), binding, selection, saved.Revision); !errors.Is(err, ErrAgentOperationActive) {
		t.Fatalf("active Game switch: %v", err)
	}
	task.RejectStart(errors.New("test finished"))
	if _, err := application.PatchConversationConfig(t.Context(), binding, selection, initial.Revision); !errors.Is(err, conversationconfig.ErrRevisionConflict) {
		t.Fatalf("stale Game switch: %v", err)
	}
	native, err := application.PatchConversationConfig(t.Context(), binding, selection, saved.Revision)
	if err != nil || native.Engine().Kind != config.RuntimeNative {
		t.Fatalf("idle Game switch: %+v %v", native, err)
	}
	if saved, err = application.interactive.SetBranchRuntimeConfig(story.ID, "main", externalConfig, native.Revision); err != nil {
		t.Fatal(err)
	}
	// Simulate process loss immediately after input acceptance, before an interruption can be written.
	intent, err := interactive.NewPlayerInputIntent(interactive.DomainCommitIdentity{CommandID: "crashed", OperationID: "external-game-crashed", Cycle: 1}, "main", "Continue")
	if err != nil {
		t.Fatal(err)
	}
	if intent, err = intent.WithContextOnly(); err != nil {
		t.Fatal(err)
	}
	if _, err := application.interactive.CommitPlayerInput(story.ID, intent); err != nil {
		t.Fatal(err)
	}
	if _, err := application.PatchConversationConfig(t.Context(), binding, selection, saved.Revision); !errors.Is(err, agentruntime.ErrOperationActive) {
		t.Fatalf("unfinished Game switch: %v", err)
	}
	view := application.InteractiveAgentActiveView(t.Context(), story.ID, "main")
	if !view.RuntimeProjectionOK || view.PendingInterruptionID == "" {
		t.Fatalf("crash is not recoverable: %+v", view)
	}
	if _, err := application.resolveInteractiveStart(InteractiveAgentStartRequest{CommandID: "resume", Message: "Continue", StoryID: story.ID, BranchID: "main", ResumeInterruptionID: view.PendingInterruptionID}); err != nil {
		t.Fatalf("resume admission: %v", err)
	}
	cycle, err := application.prepareInteractiveAgentCycle(t.Context(), interactiveAgentCycleRequest{CommandID: "resume", Message: "Continue", StoryID: story.ID, BranchID: "main", ResumeInterruptionID: view.PendingInterruptionID})
	if err != nil {
		t.Fatal(err)
	}
	if cycle.externalAssembly == nil || cycle.definition.Model != nil || cycle.request.InputVisibility != "model_only" {
		t.Fatal("opening resume lost its product context or constructed a Native model")
	}
}

func TestConversationConfigIsolationAndDraftPreview(t *testing.T) {
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	runtimeCfg := config.Config{
		OpenAIModel:       "test-model",
		AgentApprovalMode: config.AgentApprovalWrite,
		AgentModels: config.AgentModelSettings{
			IDE:     config.AgentModelOverride{ThinkingLevel: "medium"},
			General: config.AgentModelOverride{ThinkingLevel: "low"},
		},
	}

	// Updating conversation config must not mutate an already-prepared cycle.
	sess, initial, err := agentconversation.GetOrCreateSession(store, "writing-first", &runtimeCfg, config.AgentKindIDE)
	if err != nil {
		t.Fatal(err)
	}
	preparedCycle := runtimeCfg
	if _, err := agentconversation.ApplySession(sess, &preparedCycle, config.AgentKindIDE); err != nil {
		t.Fatal(err)
	}
	next := initial.Config
	next.ThinkingLevel, next.ApprovalMode = "high", config.AgentApprovalFullAccess
	configuredFirst, err := sess.SetRuntimeConfig(next, initial.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if got := config.ResolveAgentModel(&preparedCycle, config.AgentKindIDE); got.ThinkingLevel != "medium" || preparedCycle.AgentApprovalMode != config.AgentApprovalWrite {
		t.Fatalf("prepared cycle changed after conversation update: model=%#v approval=%q", got, preparedCycle.AgentApprovalMode)
	}
	followingCycle := runtimeCfg
	if _, err := agentconversation.ApplySession(sess, &followingCycle, config.AgentKindIDE); err != nil {
		t.Fatal(err)
	}
	if got := config.ResolveAgentModel(&followingCycle, config.AgentKindIDE); got.ThinkingLevel != "high" || followingCycle.AgentApprovalMode != config.AgentApprovalFullAccess {
		t.Fatalf("following cycle did not use updated config: model=%#v approval=%q", got, followingCycle.AgentApprovalMode)
	}

	// New conversation inherits model default rather than older session's thinking override, without mutating older session.
	_, inherited, err := agentconversation.GetOrCreateSession(store, "writing-second", &runtimeCfg, config.AgentKindIDE)
	if err != nil {
		t.Fatal(err)
	}
	expected := configuredFirst.Config
	expected.ThinkingLevel = "medium"
	if inherited.Revision != 1 || inherited.Config != expected {
		t.Fatalf("new writing conversation = %#v, want %#v", inherited, expected)
	}
	if firstAfter, ok := sess.RuntimeConfig(); !ok || firstAfter != configuredFirst {
		t.Fatalf("creating a new conversation changed the older one: %#v", firstAfter)
	}
	if _, general, err := agentconversation.GetOrCreateSession(store, "general-first", &runtimeCfg, config.AgentKindGeneral); err != nil || general.AgentKind != config.AgentKindGeneral || general.ThinkingLevel != "low" || general.ApprovalMode != config.AgentApprovalWrite {
		t.Fatalf("general conversation default = %#v err=%v", general, err)
	}

	// Legacy session initializes once and stays independent of later settings edits.
	legacy, err := store.GetOrCreate("legacy-writing")
	if err != nil {
		t.Fatal(err)
	}
	initialized, err := agentconversation.EnsureSession(legacy, &runtimeCfg, config.AgentKindIDE)
	if err != nil {
		t.Fatal(err)
	}
	mutatedCfg := runtimeCfg
	mutatedCfg.AgentApprovalMode = config.AgentApprovalAsk
	mutatedCfg.AgentModels.IDE.ThinkingLevel = "max"
	if again, err := agentconversation.EnsureSession(legacy, &mutatedCfg, config.AgentKindIDE); err != nil || again != initialized {
		t.Fatalf("initialized old conversation followed later Settings: before=%#v after=%#v err=%v", initialized, again, err)
	}

	// Draft preview must not persist a durable session until GetOrCreateSession.
	preview, err := agentconversation.PreviewSession(store, "local-draft", &runtimeCfg, config.AgentKindGeneral)
	if err != nil || preview.Revision != 0 || preview.AgentKind != config.AgentKindGeneral || preview.ThinkingLevel != "low" || store.Exists("local-draft") {
		t.Fatalf("draft preview = %#v exists=%v err=%v", preview, store.Exists("local-draft"), err)
	}
	if _, persisted, err := agentconversation.GetOrCreateSession(store, "local-draft", &runtimeCfg, config.AgentKindGeneral); err != nil || persisted.Revision != 1 || !store.Exists("local-draft") {
		t.Fatalf("persisted draft = %#v err=%v", persisted, err)
	}
}

func TestAppAllowsConversationConfigUpdatesDuringWritingAndGameRuns(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	modelServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-started:
		default:
			close(started)
		}
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"id\":\"chatcmpl-1\",\"created\":1700000001,\"model\":\"test-model\",\"choices\":[{\"delta\":{\"content\":\"done\"},\"finish_reason\":null}]}\n\n")
		fmt.Fprint(w, "data: {\"id\":\"chatcmpl-1\",\"created\":1700000001,\"model\":\"test-model\",\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer modelServer.Close()

	root := t.TempDir()
	t.Setenv("DENOVA_DIR", root)
	t.Setenv("NOVA_DIR", root)
	application, err := New(context.Background(), &config.Config{
		OpenAIModel: "test-model", OpenAIAPIKey: "test-key", NovaDir: root, Workspace: root, OpenAIBaseURL: modelServer.URL + "/v1",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(application.Close)
	projectID, workspace, sessID := application.ProjectID(), application.workspace, application.session.ID

	writingBinding := ConversationConfigBinding{Mode: ConversationModeWriting, ProjectID: projectID, SessionID: sessID}
	writingConfig, err := application.ConversationConfig(context.Background(), writingBinding)
	if err != nil {
		t.Fatal(err)
	}
	writingTask, err := application.AgentChat().StartTask(context.Background(), agentchatapp.Binding{ProjectID: projectID, SessionID: sessID}, agentchat.ChatRequest{CommandID: "active-config-turn", Message: "Hold open"})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	approvalMode := config.AgentApprovalFullAccess
	updatedWriting, err := application.PatchConversationConfig(context.Background(), writingBinding, ConversationConfigPatch{ApprovalMode: &approvalMode}, writingConfig.Revision)
	close(release)
	<-writingTask.Done()
	if err != nil || updatedWriting.Revision != writingConfig.Revision+1 || updatedWriting.ApprovalMode != approvalMode {
		t.Fatalf("update writing config during active run: %#v err=%v", updatedWriting, err)
	}

	story := mustCreateTestStory(t, application, interactive.CreateStoryRequest{Title: "Active config", StoryTellerID: "classic"})
	gameBinding := ConversationConfigBinding{Mode: ConversationModeInteractive, ProjectID: projectID, StoryID: story.ID, BranchID: "main"}
	gameConfig, err := application.ConversationConfig(context.Background(), gameBinding)
	if err != nil {
		t.Fatal(err)
	}
	gameTask, err := apptask.NewDeferred(nil)
	if err != nil {
		t.Fatal(err)
	}
	application.mu.Lock()
	application.activeInteractiveRun = &interactiveTaskRun{task: gameTask, info: InteractiveTaskInfo{ProjectID: projectID, Workspace: workspace, StoryID: story.ID, BranchID: "main"}}
	application.mu.Unlock()
	thinkingLevel := "high"
	updatedGame, err := application.PatchConversationConfig(context.Background(), gameBinding, ConversationConfigPatch{ThinkingLevel: &thinkingLevel}, gameConfig.Revision)
	gameTask.RejectStart(errors.New("test complete"))
	if err != nil || updatedGame.Revision != gameConfig.Revision+1 || updatedGame.ThinkingLevel != thinkingLevel {
		t.Fatalf("update game config during active run: %#v err=%v", updatedGame, err)
	}
}

func TestInteractiveConversationConfigPreviewAndCreationDefaults(t *testing.T) {
	application := newExecutionProfileTestApp(t)
	projectID := application.ProjectID()
	story := mustCreateTestStory(t, application, interactive.CreateStoryRequest{Title: "Explicit opening runtime", StoryTellerID: "classic", ProfileID: "default", ThinkingLevel: "max"})
	snapshot, err := application.ConversationConfig(context.Background(), ConversationConfigBinding{Mode: ConversationModeInteractive, ProjectID: projectID, StoryID: story.ID, BranchID: "main"})
	if err != nil || snapshot.Revision != 1 || snapshot.ProfileID != "default" || snapshot.ThinkingLevel != "max" {
		t.Fatalf("created story runtime config = %#v err=%v", snapshot, err)
	}

	draftBinding := ConversationConfigBinding{Mode: ConversationModeInteractive, ProjectID: projectID}
	thinking := "medium"
	if _, err := application.PatchConversationConfig(context.Background(), draftBinding, ConversationConfigPatch{ThinkingLevel: &thinking}, 0); err != nil {
		t.Fatal(err)
	}
	before, err := application.InteractiveStories()
	if err != nil {
		t.Fatal(err)
	}
	preview, err := application.ConversationConfig(context.Background(), draftBinding)
	if err != nil || preview.Revision != 0 || preview.ProfileID != "default" || preview.ThinkingLevel != thinking {
		t.Fatalf("new story runtime preview = %#v err=%v", preview, err)
	}
	after, err := application.InteractiveStories()
	if err != nil || len(after.Stories) != len(before.Stories) || after.CurrentStoryID != story.ID {
		t.Fatalf("preview changed story index: before=%#v after=%#v err=%v", before, after, err)
	}
}

type suspendedExternalGameFixture struct {
	app           *App
	story         interactive.StorySummary
	binding       ConversationConfigBinding
	initial       conversationconfig.Snapshot
	saved         conversationconfig.Snapshot
	interruptedID string
	operationID   agentrun.OperationID
	controller    *agentruntime.ExternalController
	beforeView    InteractiveAgentActiveView
	patch         ConversationConfigPatch
}

func setupSuspendedExternalGameSwitch(t *testing.T, title string) suspendedExternalGameFixture {
	t.Helper()
	application := newExecutionProfileTestApp(t)
	mustPatchUserSettings(t, application, `{
		"model_endpoints": [{"id":"ep-1","provider":"anthropic","base_url":"http://127.0.0.1:1","api_key":"test-key"}],
		"model_profiles": [
			{"id":"primary","endpoint_id":"ep-1","model":"claude-primary"},
			{"id":"alternate","endpoint_id":"ep-1","model":"claude-alternate"}
		]
	}`)
	story := mustCreateTestStory(t, application, interactive.CreateStoryRequest{Title: title, StoryTellerID: "classic"})
	binding := ConversationConfigBinding{Mode: ConversationModeInteractive, ProjectID: application.ProjectID(), StoryID: story.ID, BranchID: "main"}
	initial, err := application.ConversationConfig(t.Context(), binding)
	if err != nil {
		t.Fatal(err)
	}
	externalConfig := initial.Config
	externalConfig.Runtime = &config.RuntimeSelection{Kind: config.RuntimeClaude, Claude: &config.ClaudeRuntimeSettings{ProfileID: "primary"}}
	saved, err := application.interactive.SetBranchRuntimeConfig(story.ID, "main", externalConfig, initial.Revision)
	if err != nil {
		t.Fatal(err)
	}
	intent, err := interactive.NewPlayerInputIntent(interactive.DomainCommitIdentity{CommandID: "interrupted-cmd", OperationID: "external-game-interrupted-cmd", Cycle: 1}, "main", "Open the gate")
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
	_, options, err := application.interactiveSessionRuntime(binding)
	if err != nil {
		t.Fatal(err)
	}
	controller, selected, err := application.externalController(options)
	if err != nil || !selected {
		t.Fatalf("externalController failed: selected=%t err=%v", selected, err)
	}
	startedRun, err := controller.Start(t.Context(), agentruntime.ExternalCycleInput{
		Request: agentchat.ChatRequest{CommandID: "interrupted-cmd", Message: "Open the gate"},
	}, func(context.Context, agentruntime.ExternalCycleInput, func(agentrun.Event), func(context.Context, *external.RuntimeSession) error) (agentruntime.ExternalCycle, error) {
		return nil, context.Canceled
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := controller.Submit(t.Context(), agentruntime.Command{Kind: agentexecution.CommandSuspend, CommandID: "suspend-cmd", OperationID: startedRun.Receipt().OperationID}); err != nil {
		t.Fatal(err)
	}
	startedRun.Wait(t.Context())
	beforeView := application.InteractiveAgentActiveView(t.Context(), story.ID, "main")
	if !beforeView.RuntimeProjectionOK || beforeView.Runtime.Phase != agentrun.RunPhaseSuspended || beforeView.PendingInterruptionID != interrupted.ID {
		t.Fatalf("unexpected pre-switch active view: %+v", beforeView)
	}
	patch := ConversationConfigPatch{Claude: &config.ClaudeRuntimeSettings{ProfileID: "alternate"}}
	if _, err := application.PatchConversationConfig(t.Context(), binding, patch, initial.Revision); !errors.Is(err, conversationconfig.ErrRevisionConflict) {
		t.Fatalf("expected revision conflict for stale switch, got %v", err)
	}
	journalPath := filepath.Join(application.interactive.Root(), "interactive", "story", "story-"+story.ID+".jsonl")
	beforeInfo, err := os.Stat(journalPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(journalPath, 0o644) })
	if err := os.Chmod(journalPath, 0o444); err != nil {
		t.Fatal(err)
	}
	if probe, err := os.OpenFile(journalPath, os.O_RDWR|os.O_APPEND, 0); err == nil {
		_ = probe.Close()
		t.Skip("cannot inject append failure: journal still writable under chmod 0444 (running as root?)")
	}
	if _, err := application.PatchConversationConfig(t.Context(), binding, patch, saved.Revision); err == nil {
		t.Fatal("expected write failure when the story journal is not writable")
	}
	if err := os.Chmod(journalPath, 0o644); err != nil {
		t.Fatal(err)
	}
	if afterInfo, err := os.Stat(journalPath); err != nil || afterInfo.Size() != beforeInfo.Size() {
		t.Fatalf("failed switch touched the canonical journal: before=%d after=%v err=%v", beforeInfo.Size(), afterInfo, err)
	}
	return suspendedExternalGameFixture{
		app: application, story: story, binding: binding, initial: initial, saved: saved,
		interruptedID: interrupted.ID, operationID: startedRun.Receipt().OperationID,
		controller: controller, beforeView: beforeView, patch: patch,
	}
}

func reopenConversationTestApp(t *testing.T, application *App) *App {
	t.Helper()
	application.mu.RLock()
	workspace := application.workspace
	application.mu.RUnlock()
	t.Setenv("DENOVA_DIR", workspace)
	t.Setenv("NOVA_DIR", workspace)
	reopened, err := New(t.Context(), &config.Config{
		OpenAIModel: "test-model", NovaDir: workspace, Workspace: workspace, OpenAIBaseURL: "http://127.0.0.1:1/v1",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reopened.Close)
	return reopened
}

func TestGameStaleRuntimeSwitchPreservesSuspendedControllerAndResumePath(t *testing.T) {
	f := setupSuspendedExternalGameSwitch(t, "Suspended stale switch")
	if cur, err := f.app.ConversationConfig(t.Context(), f.binding); err != nil || cur.Revision != f.saved.Revision || cur.Engine().ModelProfileID() != "primary" {
		t.Fatalf("failed switches mutated branch config: %+v err=%v", cur, err)
	}
	afterFailView := f.app.InteractiveAgentActiveView(t.Context(), f.story.ID, "main")
	if !afterFailView.RuntimeProjectionOK || afterFailView.Runtime.Phase != agentrun.RunPhaseSuspended || afterFailView.Runtime.ActiveCommandID != "interrupted-cmd" || afterFailView.PendingInterruptionID != f.interruptedID {
		t.Fatalf("failed switches broke suspended runtime projection: %+v", afterFailView)
	}
	if actions := agentexecution.RuntimeRecoveryActions(afterFailView.Runtime); len(actions) == 0 || actions[0].Kind != agentexecution.RuntimeRecoveryResume || actions[0].OperationID != f.operationID {
		t.Fatalf("failed switches broke suspended recovery actions: %+v", actions)
	}
	if rec, err := f.controller.RecoveryInput(t.Context()); err != nil || rec.Request.CommandID != "interrupted-cmd" {
		t.Fatalf("failed switches cleared recovery input: %+v err=%v", rec, err)
	}
	if _, err := f.app.PatchConversationConfig(t.Context(), f.binding, f.patch, f.saved.Revision); err == nil || !strings.Contains(err.Error(), "reopen the journal") {
		t.Fatalf("same-process retry must require reopening journal: %v", err)
	}

	reopened := reopenConversationTestApp(t, f.app)
	switched, err := reopened.PatchConversationConfig(t.Context(), f.binding, f.patch, f.saved.Revision)
	if err != nil || switched.Revision != f.saved.Revision+1 || switched.Engine().ModelProfileID() != "alternate" {
		t.Fatalf("valid switch after reopen: %+v err=%v", switched, err)
	}
	afterSwitch := reopened.InteractiveAgentActiveView(t.Context(), f.story.ID, "main")
	if !afterSwitch.RuntimeProjectionOK || afterSwitch.Runtime.Phase != agentrun.RunPhaseIdle || afterSwitch.PendingInterruptionID != f.interruptedID || afterSwitch.Runtime.Cursor != f.beforeView.Runtime.Cursor+1 {
		t.Fatalf("valid switch did not cleanly detach controller: %+v", afterSwitch)
	}
}

func TestGameFailedSwitchAllowsOriginalSuspendedTurnToResumeToCompletion(t *testing.T) {
	f := setupSuspendedExternalGameSwitch(t, "Resume after failed switch")
	actions := agentexecution.RuntimeRecoveryActions(f.app.InteractiveAgentActiveView(t.Context(), f.story.ID, "main").Runtime)
	if len(actions) == 0 || actions[0].Kind != agentexecution.RuntimeRecoveryResume {
		t.Fatalf("missing resume action after failed switch: %+v", actions)
	}
	if _, err := f.controller.Resume(t.Context(), actions[0], func(context.Context, agentruntime.ExternalCycleInput, func(agentrun.Event), func(context.Context, *external.RuntimeSession) error) (agentruntime.ExternalCycle, error) {
		return nil, context.Canceled
	}, nil); err == nil || !strings.Contains(err.Error(), "reopen the journal") {
		t.Fatalf("same-process resume must require reopening journal: %v", err)
	}
	reopened := reopenConversationTestApp(t, f.app)
	_, options, err := reopened.interactiveSessionRuntime(f.binding)
	if err != nil {
		t.Fatal(err)
	}
	controller, selected, err := reopened.externalController(options)
	if err != nil || !selected {
		t.Fatalf("externalController after reopen: selected=%t err=%v", selected, err)
	}
	resumedCmd := ""
	resumedRun, err := controller.Resume(t.Context(), actions[0], func(_ context.Context, cycleInput agentruntime.ExternalCycleInput, _ func(agentrun.Event), _ func(context.Context, *external.RuntimeSession) error) (agentruntime.ExternalCycle, error) {
		resumedCmd = cycleInput.Request.CommandID
		return testExternalCycleFunc(func(context.Context) agentrun.Outcome { return agentrun.Outcome{Status: agentrun.OutcomeCompleted} }), nil
	}, nil)
	if err != nil {
		t.Fatalf("resume after reopen: %v", err)
	}
	if outcome := resumedRun.Wait(t.Context()); outcome.Status != agentrun.OutcomeCompleted || resumedCmd != "interrupted-cmd" {
		t.Fatalf("resumed turn = %+v cmd=%q", outcome, resumedCmd)
	}
}

func TestManualModelSelectionPersistsAcrossRestartAndProjects(t *testing.T) {
	application := newExecutionProfileTestApp(t)
	root, workspace, projectID, ctx := application.cfg.DataDir(), application.workspace, application.ProjectID(), context.Background()
	mustPatchUserSettings(t, application, `{
		"model_profiles": [{"id":"alternate","model":"alternate-model"}],
		"agent_models": {"ide":{"thinking_level":"medium"},"interactive_story":{"thinking_level":"low"}}
	}`)
	writing := ConversationConfigBinding{Mode: ConversationModeWriting, ProjectID: projectID, SessionID: application.session.ID}
	initial, err := application.ConversationConfig(ctx, writing)
	if err != nil {
		t.Fatal(err)
	}
	profile, thinking := "alternate", "high"
	saved, err := application.PatchConversationConfig(ctx, writing, ConversationConfigPatch{ProfileID: &profile, ThinkingLevel: &thinking}, initial.Revision)
	if err != nil {
		t.Fatal(err)
	}
	story := mustCreateTestStory(t, application, interactive.CreateStoryRequest{Title: "Old game", StoryTellerID: "classic"})
	game := ConversationConfigBinding{Mode: ConversationModeInteractive, ProjectID: projectID, StoryID: story.ID, BranchID: "main"}
	gameInitial, err := application.ConversationConfig(ctx, game)
	if err != nil {
		t.Fatal(err)
	}
	gameThinking := "max"
	if _, err := application.PatchConversationConfig(ctx, game, ConversationConfigPatch{ThinkingLevel: &gameThinking}, gameInitial.Revision); err != nil {
		t.Fatal(err)
	}
	approval := config.AgentApprovalFullAccess
	if _, err := application.PatchConversationConfig(ctx, writing, ConversationConfigPatch{ApprovalMode: &approval}, saved.Revision); err != nil {
		t.Fatal(err)
	}
	application.Close()
	restartConfig, _, err := config.LoadWithProject(root, workspace, "")
	if err != nil {
		t.Fatal(err)
	}
	restarted, err := New(ctx, restartConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restarted.Close)
	layered, err := restarted.SettingsService().Snapshot(appsettings.Global())
	if err != nil {
		t.Fatal(err)
	}
	if got := layered.User.AgentModels.IDE; got.ProfileID != profile || got.ThinkingLevel != thinking {
		t.Fatalf("remembered writing model after restart = %#v", got)
	}
	if got := layered.User.AgentModels.InteractiveStory; got.ProfileID != "" || got.ThinkingLevel != gameThinking {
		t.Fatalf("remembered game model after restart = %#v", got)
	}
	otherStore, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = otherStore.Close() })
	if _, fresh, err := agentconversation.GetOrCreateSession(otherStore, "new-project", restarted.cfg, config.AgentKindIDE); err != nil || fresh.ProfileID != profile || fresh.ThinkingLevel != thinking {
		t.Fatalf("new Project did not inherit remembered writing model: %#v err=%v", fresh, err)
	}
	if oldGame, err := restarted.ConversationConfig(ctx, game); err != nil || oldGame.ProfileID != gameInitial.ProfileID || oldGame.ThinkingLevel != gameThinking {
		t.Fatalf("existing game changed after restart: %#v err=%v", oldGame, err)
	}
}

func TestDraftModelSelectionPersistsAcrossProjectsWithoutCreatingStory(t *testing.T) {
	application := newExecutionProfileTestApp(t)
	ctx := context.Background()
	gameDraft := ConversationConfigBinding{Mode: ConversationModeInteractive, ProjectID: application.ProjectID()}
	thinking := "high"
	if _, err := application.PatchConversationConfig(ctx, gameDraft, ConversationConfigPatch{ThinkingLevel: &thinking}, 0); err != nil {
		t.Fatal(err)
	}
	if preview, err := application.ConversationConfig(ctx, gameDraft); err != nil || preview.Revision != 0 || preview.ThinkingLevel != thinking {
		t.Fatalf("game draft did not read saved default: %#v err=%v", preview, err)
	}
	if stories, err := application.InteractiveStories(); err != nil || len(stories.Stories) != 0 {
		t.Fatalf("selecting a draft model created a story: %#v err=%v", stories, err)
	}

	firstBook, err := application.CreateBook(ctx, t.TempDir(), "First", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	secondBook, err := application.CreateBook(ctx, t.TempDir(), "Second", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	first := ConversationConfigBinding{Mode: ConversationModeAgentChat, ProjectID: firstBook.ProjectID, SessionID: "first-draft"}
	second := ConversationConfigBinding{Mode: ConversationModeAgentChat, ProjectID: secondBook.ProjectID, SessionID: "second-draft"}
	if _, err := application.ConversationConfig(ctx, second); err != nil {
		t.Fatal(err)
	}
	saved, err := application.PatchConversationConfig(ctx, first, ConversationConfigPatch{ThinkingLevel: &thinking}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if preview, err := application.ConversationConfig(ctx, second); err != nil || preview.ThinkingLevel != thinking || preview.Revision != 0 {
		t.Fatalf("other Book draft did not use saved model preference: %#v err=%v", preview, err)
	}
	rejectedThinking := "max"
	if _, err := application.PatchConversationConfig(ctx, first, ConversationConfigPatch{ThinkingLevel: &rejectedThinking}, 0); !IsConversationConfigRevisionConflict(err) {
		t.Fatalf("stale update = %v", err)
	}
	invalidProfile := "missing-model"
	if _, err := application.PatchConversationConfig(ctx, first, ConversationConfigPatch{ProfileID: &invalidProfile}, saved.Revision); err == nil || errors.Is(err, ErrConversationDefaultsNotSaved) {
		t.Fatalf("invalid model must fail before persistence: %v", err)
	}
	if settings, err := application.SettingsService().Snapshot(appsettings.Global()); err != nil || settings.User.AgentModels.IDE.ThinkingLevel != thinking || settings.User.AgentModels.IDE.ProfileID == invalidProfile {
		t.Fatalf("rejected selection changed model defaults: %#v err=%v", settings.User.AgentModels.IDE, err)
	}
}

func assertRememberedExternalRuntime(t *testing.T, kind config.RuntimeID, prefs config.RuntimePreferences) {
	t.Helper()
	if prefs.Selected != kind {
		t.Fatalf("remembered selection = %q, want %q", prefs.Selected, kind)
	}
	switch kind {
	case config.RuntimeGrok:
		if prefs.Grok == nil || prefs.Grok.Model != "runtime-model" || prefs.Grok.Effort != "high" || prefs.Grok.ContextWindow != 48000 {
			t.Fatalf("remembered Grok settings = %#v", prefs.Grok)
		}
	case config.RuntimeAntigravity:
		if prefs.Antigravity == nil || prefs.Antigravity.Model != "runtime-model" || prefs.Antigravity.Effort != "high" {
			t.Fatalf("remembered Antigravity settings = %#v", prefs.Antigravity)
		}
	}
}

func TestExternalRuntimeSwitchesRememberCompleteSelectionsAcrossScopes(t *testing.T) {
	engines := map[config.RuntimeID]*config.RuntimeSelection{
		config.RuntimeGrok:        {Kind: config.RuntimeGrok, Grok: &config.GrokRuntimeSettings{Model: "runtime-model", Effort: "high", ContextWindow: 48000}},
		config.RuntimeAntigravity: {Kind: config.RuntimeAntigravity, Antigravity: &config.AntigravityRuntimeSettings{Model: "runtime-model", Effort: "high"}},
	}
	for kind, selection := range engines {
		t.Run("game_user/"+string(kind), func(t *testing.T) {
			application := newExecutionProfileTestApp(t)
			binding := ConversationConfigBinding{Mode: ConversationModeInteractive, ProjectID: application.ProjectID()}
			if saved, err := application.PatchConversationConfig(t.Context(), binding, ConversationConfigPatch{Runtime: selection}, 0); err != nil || saved.Engine().Kind != kind {
				t.Fatalf("switch to %s: %+v err=%v", kind, saved, err)
			}
			layered, err := application.SettingsService().Snapshot(appsettings.Global())
			if err != nil {
				t.Fatal(err)
			}
			assertRememberedExternalRuntime(t, kind, layered.User.AgentRuntimes.ForAgent(config.AgentKindInteractiveStory))
			if draft, err := application.ConversationConfig(t.Context(), binding); err != nil || draft.Engine().Kind != kind {
				t.Fatalf("new Game draft = %+v err=%v", draft, err)
			}
			second := mustCreateTestStory(t, application, interactive.CreateStoryRequest{Title: "Second story", StoryTellerID: "classic"})
			if nextStory, err := application.ConversationConfig(t.Context(), ConversationConfigBinding{Mode: ConversationModeInteractive, ProjectID: application.ProjectID(), StoryID: second.ID, BranchID: "main"}); err != nil || nextStory.Engine().Kind != kind {
				t.Fatalf("new story engine = %+v err=%v", nextStory, err)
			}
		})
		t.Run("custom_agent/"+string(kind), func(t *testing.T) {
			application := newExecutionProfileTestApp(t)
			mustPatchUserSettings(t, application, `{"custom_agents": [{"id":"agent-1","name":"Agent One","contract":"project.general.v1","runtime":{"selected":"claude","claude":{"model":"keep-claude"}}}]}`)
			snapshot := conversationconfig.Snapshot{Config: conversationconfig.Config{AgentKind: config.AgentKindGeneral, CustomAgentID: "agent-1", Runtime: selection}}
			if err := application.rememberConversationDefaults(ConversationConfigBinding{Mode: ConversationModeWriting, ProjectID: application.ProjectID()}, snapshot, conversationconfig.Patch{Runtime: selection}); err != nil {
				t.Fatal(err)
			}
			persisted, err := application.SettingsService().Snapshot(appsettings.Global())
			if err != nil {
				t.Fatal(err)
			}
			var saved *config.RuntimePreferences
			for i := range persisted.User.CustomAgents {
				if persisted.User.CustomAgents[i].ID == "agent-1" {
					saved = persisted.User.CustomAgents[i].Runtime
					break
				}
			}
			if saved == nil || saved.Claude == nil || saved.Claude.Model != "keep-claude" {
				t.Fatalf("inactive Claude settings dropped: %#v", saved)
			}
			assertRememberedExternalRuntime(t, kind, *saved)
		})
		t.Run("project_scope/"+string(kind), func(t *testing.T) {
			application := newExecutionProfileTestApp(t)
			projectID := application.ProjectID()
			if _, err := application.SettingsService().Patch(appsettings.Project(projectID), config.SettingsLayerWorkspace, []byte(`{"agent_runtimes": {"interactive_story": {"selected":"codex","codex":{"model":"project-base"}}}}`), ""); err != nil {
				t.Fatal(err)
			}
			if _, err := application.PatchConversationConfig(t.Context(), ConversationConfigBinding{Mode: ConversationModeInteractive, ProjectID: projectID}, ConversationConfigPatch{Runtime: selection}, 0); err != nil {
				t.Fatal(err)
			}
			project, err := application.SettingsService().Snapshot(appsettings.Project(projectID))
			if err != nil {
				t.Fatal(err)
			}
			prefs := project.Workspace.AgentRuntimes.ForAgent(config.AgentKindInteractiveStory)
			if prefs.Codex == nil || prefs.Codex.Model != "project-base" {
				t.Fatalf("project switch dropped inactive Codex branch: %#v", prefs.Codex)
			}
			assertRememberedExternalRuntime(t, kind, prefs)
			if user, err := application.SettingsService().Snapshot(appsettings.Global()); err != nil || user.User.AgentRuntimes.ForAgent(config.AgentKindInteractiveStory).Selected != "" {
				t.Fatalf("project switch leaked into user layer: %#v err=%v", user.User.AgentRuntimes, err)
			}
		})
	}
}

func TestConversationConfigRepairAndUnavailableDefaults(t *testing.T) {
	for _, kind := range []string{config.AgentKindIDE, config.AgentKindGeneral, config.AgentKindInteractiveStory} {
		t.Run("draft/"+kind, func(t *testing.T) {
			prefs := &config.RuntimePreferences{Selected: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{ProfileID: "removed-profile"}}
			runtimeCfg := config.Config{
				OpenAIModel: "native-model", AgentApprovalMode: config.AgentApprovalWrite,
				AgentRuntimes: config.AgentRuntimeSettings{IDE: prefs, General: prefs, InteractiveStory: prefs},
			}
			var draft conversationconfig.Config
			if kind == config.AgentKindInteractiveStory {
				var err error
				if draft, err = interactiveapp.RecentConversationSeed(nil, &runtimeCfg, ""); err != nil {
					t.Fatal(err)
				}
			} else {
				store, err := session.NewStore(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = store.Close() })
				preview, err := agentconversation.PreviewSession(store, "draft", &runtimeCfg, kind)
				if err != nil || preview.Revision != 0 || store.Exists("draft") {
					t.Fatalf("draft preview = %#v exists=%v err=%v", preview, store.Exists("draft"), err)
				}
				draft = preview.Config
			}
			if draft.Engine().ModelProfileID() != "removed-profile" {
				t.Fatalf("preview silently changed selection: %#v", draft)
			}
			if err := conversationconfig.Apply(&runtimeCfg, draft); err == nil {
				t.Fatal("unavailable default was accepted for execution")
			}
			repaired, err := conversationconfig.Merge(&runtimeCfg, draft, conversationconfig.Patch{Runtime: &config.RuntimeSelection{Kind: config.RuntimeNative}})
			if err != nil || conversationconfig.Apply(&runtimeCfg, repaired) != nil {
				t.Fatalf("repaired draft failed: %#v err=%v", repaired, err)
			}
		})
	}

	application := newExecutionProfileTestApp(t)
	story := mustCreateTestStory(t, application, interactive.CreateStoryRequest{Title: "Missing model", StoryTellerID: "classic"})
	binding := ConversationConfigBinding{Mode: ConversationModeInteractive, ProjectID: application.ProjectID(), StoryID: story.ID, BranchID: "main"}
	initial, err := application.ConversationConfig(t.Context(), binding)
	if err != nil {
		t.Fatal(err)
	}
	missing := initial.Config
	missing.ProfileID = "removed-model"
	saved, err := application.interactive.SetBranchRuntimeConfig(story.ID, "main", missing, initial.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if loaded, err := application.ConversationConfig(t.Context(), binding); err != nil || !reflect.DeepEqual(loaded, saved) {
		t.Fatalf("loading changed saved selection: got=%#v want=%#v err=%v", loaded, saved, err)
	}
	runtimeCfg := *application.cfg
	if _, err := interactiveapp.ApplyConversationConfig(application.interactive, &runtimeCfg, story.ID, "main"); err == nil || !strings.Contains(err.Error(), "removed-model") {
		t.Fatalf("execution did not reject unavailable model: %v", err)
	}
	profile := initial.ProfileID
	if _, err := application.PatchConversationConfig(t.Context(), binding, ConversationConfigPatch{ProfileID: &profile}, initial.Revision); !IsConversationConfigRevisionConflict(err) {
		t.Fatalf("stale repair was not rejected: %v", err)
	}
	repaired, err := application.PatchConversationConfig(t.Context(), binding, ConversationConfigPatch{ProfileID: &profile}, saved.Revision)
	want := conversationconfig.Snapshot{Config: initial.Config, Revision: saved.Revision + 1}
	if err != nil || !reflect.DeepEqual(repaired, want) {
		t.Fatalf("repair = %#v want=%#v err=%v", repaired, want, err)
	}
	if reloaded, err := application.ConversationConfig(t.Context(), binding); err != nil || !reflect.DeepEqual(reloaded, repaired) {
		t.Fatalf("repair not retained: %#v err=%v", reloaded, err)
	}
	if _, err := interactiveapp.ApplyConversationConfig(application.interactive, &runtimeCfg, story.ID, "main"); err != nil {
		t.Fatalf("repaired model could not be applied: %v", err)
	}
}

func TestModelSelectionAndSettingsPatchPreserveUnrelatedAgentProfiles(t *testing.T) {
	for _, mode := range []string{ConversationModeWriting, ConversationModeInteractive} {
		t.Run(mode, func(t *testing.T) {
			application := newExecutionProfileTestApp(t)
			binding := ConversationConfigBinding{Mode: mode, ProjectID: application.ProjectID()}
			other := "writing.toml"
			if mode == ConversationModeWriting {
				binding.SessionID, other = application.session.ID, "game.toml"
			}
			root := config.AgentProfilesRoot(application.cfg.DataDir())
			brokenPath := filepath.Join(root, "main", other)
			broken := []byte("# Keep this unfinished user edit.\nschema_version = [\n")
			if err := os.WriteFile(brokenPath, broken, 0o644); err != nil {
				t.Fatal(err)
			}
			generalPath := filepath.Join(root, "main", "general.toml")
			general, err := os.ReadFile(generalPath)
			if err != nil {
				t.Fatal(err)
			}
			general = append([]byte("# Preserve unrelated formatting.\n"), general...)
			if err := os.WriteFile(generalPath, general, 0o644); err != nil {
				t.Fatal(err)
			}
			current, err := application.ConversationConfig(context.Background(), binding)
			if err != nil {
				t.Fatal(err)
			}
			thinking := "high"
			if _, err := application.PatchConversationConfig(context.Background(), binding, ConversationConfigPatch{ThinkingLevel: &thinking}, current.Revision); err != nil {
				t.Fatal(err)
			}
			for path, want := range map[string][]byte{brokenPath: broken, generalPath: general} {
				if got, err := os.ReadFile(path); err != nil || string(got) != string(want) {
					t.Errorf("unrelated profile %s changed: got=%q want=%q err=%v", path, got, want, err)
				}
			}
		})
	}

	application := newExecutionProfileTestApp(t)
	path := filepath.Join(config.AgentProfilesRoot(application.cfg.DataDir()), "main", "game.toml")
	broken := "# Preserve the user's unfinished game settings.\nschema_version = ["
	if err := os.WriteFile(path, []byte(broken), 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := application.SettingsService().Patch(appsettings.Global(), config.SettingsLayerUser,
		[]byte(`{"agent_models":{"ide":{"thinking_level":"high"},"interactive_story":{"thinking_level":"max"}}}`), "")
	var partial *agentprofiles.MutationError
	if !errors.As(err, &partial) || !errors.Is(err, config.ErrInvalidAgentProfile) {
		t.Fatalf("patch error = %v", err)
	}
	if result.User.AgentModels.IDE.ThinkingLevel != "high" || application.cfg.AgentModels.IDE.ThinkingLevel != "high" {
		t.Fatalf("successful writing save not refreshed: response=%+v runtime=%+v", result.User.AgentModels.IDE, application.cfg.AgentModels.IDE)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != broken {
		t.Fatalf("invalid game profile changed: %q %v", got, err)
	}
}

func TestConversationProjectionWarningGuards(t *testing.T) {
	if got := (*App)(nil).ConversationProjectionWarning(context.Background(), ConversationConfigBinding{Mode: ConversationModeInteractive, StoryID: "story-1"}); got != "" {
		t.Fatalf("nil app warning = %q", got)
	}
	application := newExecutionProfileTestApp(t)
	for _, b := range []ConversationConfigBinding{
		{Mode: ConversationModeWriting, StoryID: "story-1"},
		{Mode: ConversationModeInteractive},
		{Mode: ConversationModeInteractive, StoryID: "story-without-failure"},
	} {
		if got := application.ConversationProjectionWarning(context.Background(), b); got != "" {
			t.Fatalf("unexpected warning for %+v: %q", b, got)
		}
	}
	if got := application.ConversationProjectionWarning(nil, ConversationConfigBinding{Mode: ConversationModeInteractive, StoryID: "story-without-failure"}); got != "" {
		t.Fatalf("nil ctx warning = %q", got)
	}
}

func TestExternalRuntimeAdmissionCodexEditsAndSharedGoal(t *testing.T) {
	t.Run("automation_keeps_native", func(t *testing.T) {
		application := newExecutionProfileTestApp(t)
		mustPatchUserSettings(t, application, `{
			"openai_api_key":"local-fixture-only", "openai_model":"test-model", "openai_base_url":"http://127.0.0.1:1/v1",
			"agent_runtimes":{"ide":{"selected":"codex","codex":{"model":"unavailable-external-model"}}}
		}`)
		binding := agentchatapp.Binding{ProjectID: application.ProjectID(), SessionID: "automation-runtime-check"}
		turn, err := application.AgentChat().AcceptTurn(t.Context(), agentchatapp.TurnRequest{
			Binding: binding, ChatRequest: agentchatapp.ChatRequest{CommandID: "automation-runtime-check", Message: "Draft a scene."},
			Policy: agentchatapp.TurnPolicy{Origin: agentchatapp.TurnOriginAutomation},
		})
		if err != nil {
			t.Fatal(err)
		}
		turn.Task().Abort()
		turn.Wait(turn.Task().Context())
		turn.Task().Finish()
		if snap, err := application.AgentChat().ConversationConfig(t.Context(), binding); err != nil || snap.Engine().Kind != config.RuntimeNative {
			t.Fatalf("automation inherited external default: %#v %v", snap, err)
		}
		if prev, err := application.AgentChat().ConversationConfig(t.Context(), agentchatapp.Binding{ProjectID: binding.ProjectID, SessionID: "new-foreground"}); err != nil || prev.Engine().Kind != config.RuntimeCodex {
			t.Fatalf("foreground default was changed: %#v %v", prev, err)
		}
	})

	t.Run("codex_edits_stay_local", func(t *testing.T) {
		application := newExecutionProfileTestApp(t)
		mustPatchUserSettings(t, application, `{"agent_runtimes":{"ide":{"selected":"codex","codex":{"model":"default-model","effort":"high"}}}}`)
		binding := ConversationConfigBinding{Mode: ConversationModeAgentChat, ProjectID: application.ProjectID(), SessionID: "codex-model-draft"}
		preview, err := application.ConversationConfig(t.Context(), binding)
		if err != nil || preview.Revision != 0 {
			t.Fatalf("preview = %#v %v", preview, err)
		}
		var patch ConversationConfigPatch
		if err := json.Unmarshal([]byte(`{"codex":{"model":"chosen-model"}}`), &patch); err != nil {
			t.Fatal(err)
		}
		if created, err := application.PatchConversationConfig(t.Context(), binding, patch, 0); err != nil || created.Revision != 1 || !reflect.DeepEqual(created.Engine().Codex, patch.Codex) {
			t.Fatalf("draft model edit = %#v %v", created, err)
		}
		for _, mode := range []string{ConversationModeWriting, ConversationModeAgentChat} {
			binding.Mode = mode
			current, err := application.ConversationConfig(t.Context(), binding)
			if err != nil {
				t.Fatal(err)
			}
			patch.Codex = &config.CodexRuntimeSettings{Model: "chosen-model", Effort: "low"}
			next, err := application.PatchConversationConfig(t.Context(), binding, patch, current.Revision)
			if err != nil || next.Revision != current.Revision+1 || !reflect.DeepEqual(next.Engine().Codex, patch.Codex) {
				t.Fatalf("%s model edit = %#v %v", mode, next, err)
			}
			if _, err := application.PatchConversationConfig(t.Context(), binding, patch, current.Revision); !errors.Is(err, conversationconfig.ErrRevisionConflict) {
				t.Fatalf("stale model patch accepted: %v", err)
			}
			if read, err := application.ConversationConfig(t.Context(), binding); err != nil || !reflect.DeepEqual(read, next) {
				t.Fatalf("model edit not persisted: %#v %v", read, err)
			}
		}
		binding.Mode, binding.SessionID = ConversationModeAgentChat, "different-codex-draft"
		if other, err := application.ConversationConfig(t.Context(), binding); err != nil || !reflect.DeepEqual(other.Engine().Codex, preview.Engine().Codex) {
			t.Fatalf("model edit changed another conversation's defaults: %#v %v", other, err)
		}
	})

	t.Run("shared_goal_and_draft_selection", func(t *testing.T) {
		application := newExecutionProfileTestApp(t)
		binding := ConversationConfigBinding{Mode: ConversationModeWriting, ProjectID: application.ProjectID(), SessionID: application.session.ID}
		initial, err := application.ConversationConfig(t.Context(), binding)
		if err != nil {
			t.Fatal(err)
		}
		next := initial.Config
		next.Runtime = &config.RuntimeSelection{Kind: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "test-external"}}
		if _, err := application.session.SetRuntimeConfig(next, initial.Revision); err != nil {
			t.Fatal(err)
		}
		createdGoal, err := application.MutateConversationGoal(context.Background(), binding, ConversationGoalMutation{Action: "set", Objective: "Complete the chapter"})
		if err != nil {
			t.Fatal(err)
		}
		binding.Mode = ConversationModeAgentChat
		sharedGoal, present, err := application.ConversationGoal(context.Background(), binding)
		if err != nil || !present || sharedGoal.Objective != "Complete the chapter" || sharedGoal.Revision != createdGoal.Revision {
			t.Fatalf("agent_chat did not observe shared Writing Goal: state=%+v present=%v err=%v", sharedGoal, present, err)
		}
		if _, err := application.MutateConversationGoal(context.Background(), binding, ConversationGoalMutation{Action: "set", Objective: "Complete and revise the chapter", ExpectedRevision: sharedGoal.Revision}); err != nil {
			t.Fatal(err)
		}
		if created, err := application.AgentChat().PatchConversationConfig(t.Context(), agentchatapp.Binding{ProjectID: binding.ProjectID, SessionID: "uncreated"}, conversationconfig.Patch{Runtime: &config.RuntimeSelection{Kind: config.RuntimeNative}}, 0); err != nil || created.Revision == 0 || created.Engine().Kind != config.RuntimeNative {
			t.Fatalf("draft runtime selection failed: %+v %v", created, err)
		}
	})
}
