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
	"slices"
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

func TestGameDoesNotExposeGoalForAnyRuntime(t *testing.T) {
	application := newTestApp(t)
	story := mustCreateTestStory(t, application, interactive.CreateStoryRequest{Title: "Game without Goal", StoryTellerID: "classic"})
	binding := gameBinding(application, story.ID)
	for _, rt := range []*config.RuntimeSelection{
		{Kind: config.RuntimeNative},
		{Kind: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "fixture"}},
		{Kind: config.RuntimeClaude, Claude: &config.ClaudeRuntimeSettings{Model: "fixture"}},
	} {
		t.Run(string(rt.Kind), func(t *testing.T) {
			setBranchRuntime(t, application, story.ID, rt)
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
	application := newTestApp(t)
	story := mustCreateTestStory(t, application, interactive.CreateStoryRequest{Title: "Game switch admission", StoryTellerID: "classic"})
	binding := gameBinding(application, story.ID)
	externalRuntime := &config.RuntimeSelection{Kind: config.RuntimeClaude, Claude: &config.ClaudeRuntimeSettings{Model: "test"}}
	initial, saved := setBranchRuntime(t, application, story.ID, externalRuntime)
	selection := ConversationConfigPatch{Runtime: &config.RuntimeSelection{Kind: config.RuntimeNative}}

	task := must(apptask.NewDeferred(nil))(t)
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
	_, saved = setBranchRuntime(t, application, story.ID, externalRuntime)

	// Simulate process loss immediately after input acceptance, before an interruption can be written.
	intent := must(interactive.NewPlayerInputIntent(interactive.DomainCommitIdentity{CommandID: "crashed", OperationID: "external-game-crashed", Cycle: 1}, "main", "Continue"))(t)
	intent = must(intent.WithContextOnly())(t)
	_ = must(application.interactive.CommitPlayerInput(story.ID, intent))(t)
	if _, err := application.PatchConversationConfig(t.Context(), binding, selection, saved.Revision); !errors.Is(err, agentruntime.ErrOperationActive) {
		t.Fatalf("unfinished Game switch: %v", err)
	}
	view := application.InteractiveAgentActiveView(t.Context(), story.ID, "main")
	if !view.RuntimeProjectionOK || view.PendingInterruptionID == "" {
		t.Fatalf("crash is not recoverable: %+v", view)
	}
	req := InteractiveAgentStartRequest{CommandID: "resume", Message: "Continue", StoryID: story.ID, BranchID: "main", ResumeInterruptionID: view.PendingInterruptionID}
	_ = must(application.resolveInteractiveStart(req))(t)
	cycle := must(application.prepareInteractiveAgentCycle(t.Context(), req))(t)
	if cycle.externalAssembly == nil || cycle.definition.Model != nil || cycle.request.InputVisibility != "model_only" {
		t.Fatal("opening resume lost its product context or constructed a Native model")
	}
}

func TestConversationConfigIsolationAndDraftPreview(t *testing.T) {
	store := must(session.NewStore(t.TempDir()))(t)
	t.Cleanup(func() { _ = store.Close() })
	runtimeCfg := config.Config{
		OpenAIModel: "test-model", AgentApprovalMode: config.AgentApprovalWrite,
		AgentModels: config.AgentModelSettings{
			IDE:     config.AgentModelOverride{ThinkingLevel: "medium"},
			General: config.AgentModelOverride{ThinkingLevel: "low"},
		},
	}

	// Updating conversation config must not mutate an already-prepared cycle.
	sess, initial, err := agentconversation.GetOrCreateSession(store, "writing-first", &runtimeCfg, config.AgentKindIDE)
	mustOK(t, err)
	preparedCycle := runtimeCfg
	_ = must(agentconversation.ApplySession(sess, &preparedCycle, config.AgentKindIDE))(t)
	next := initial.Config
	next.ThinkingLevel, next.ApprovalMode = "high", config.AgentApprovalFullAccess
	configuredFirst := must(sess.SetRuntimeConfig(next, initial.Revision))(t)
	if got := config.ResolveAgentModel(&preparedCycle, config.AgentKindIDE); got.ThinkingLevel != "medium" || preparedCycle.AgentApprovalMode != config.AgentApprovalWrite {
		t.Fatalf("prepared cycle changed after conversation update: model=%#v approval=%q", got, preparedCycle.AgentApprovalMode)
	}
	followingCycle := runtimeCfg
	_ = must(agentconversation.ApplySession(sess, &followingCycle, config.AgentKindIDE))(t)
	if got := config.ResolveAgentModel(&followingCycle, config.AgentKindIDE); got.ThinkingLevel != "high" || followingCycle.AgentApprovalMode != config.AgentApprovalFullAccess {
		t.Fatalf("following cycle did not use updated config: model=%#v approval=%q", got, followingCycle.AgentApprovalMode)
	}

	// New conversation inherits model default rather than older session's thinking override, without mutating older session.
	_, inherited, err := agentconversation.GetOrCreateSession(store, "writing-second", &runtimeCfg, config.AgentKindIDE)
	mustOK(t, err)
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
	legacy := must(store.GetOrCreate("legacy-writing"))(t)
	initialized := must(agentconversation.EnsureSession(legacy, &runtimeCfg, config.AgentKindIDE))(t)
	mutatedCfg := runtimeCfg
	mutatedCfg.AgentApprovalMode, mutatedCfg.AgentModels.IDE.ThinkingLevel = config.AgentApprovalAsk, "max"
	if again, err := agentconversation.EnsureSession(legacy, &mutatedCfg, config.AgentKindIDE); err != nil || again != initialized {
		t.Fatalf("initialized old conversation followed later Settings: before=%#v after=%#v err=%v", initialized, again, err)
	}

	// Draft preview must not persist a durable session until GetOrCreateSession.
	if preview, err := agentconversation.PreviewSession(store, "local-draft", &runtimeCfg, config.AgentKindGeneral); err != nil || preview.Revision != 0 || preview.AgentKind != config.AgentKindGeneral || preview.ThinkingLevel != "low" || store.Exists("local-draft") {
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

	application := newTestAppAt(t, t.TempDir(), modelServer.URL+"/v1")
	projectID, workspace, sessID := application.ProjectID(), application.workspace, application.session.ID

	writingBinding := ConversationConfigBinding{Mode: ConversationModeWriting, ProjectID: projectID, SessionID: sessID}
	writingConfig := must(application.ConversationConfig(t.Context(), writingBinding))(t)
	writingTask := must(application.AgentChat().StartTask(t.Context(), agentchatapp.Binding{ProjectID: projectID, SessionID: sessID}, agentchat.ChatRequest{CommandID: "active-config-turn", Message: "Hold open"}))(t)
	<-started
	updatedWriting, err := application.PatchConversationConfig(t.Context(), writingBinding, ConversationConfigPatch{ApprovalMode: new(config.AgentApprovalFullAccess)}, writingConfig.Revision)
	close(release)
	<-writingTask.Done()
	if err != nil || updatedWriting.Revision != writingConfig.Revision+1 || updatedWriting.ApprovalMode != config.AgentApprovalFullAccess {
		t.Fatalf("update writing config during active run: %#v err=%v", updatedWriting, err)
	}

	story := mustCreateTestStory(t, application, interactive.CreateStoryRequest{Title: "Active config", StoryTellerID: "classic"})
	gBinding := gameBinding(application, story.ID)
	gameConfig := must(application.ConversationConfig(t.Context(), gBinding))(t)
	gameTask := must(apptask.NewDeferred(nil))(t)
	application.mu.Lock()
	application.activeInteractiveRun = &interactiveTaskRun{task: gameTask, info: InteractiveTaskInfo{ProjectID: projectID, Workspace: workspace, StoryID: story.ID, BranchID: "main"}}
	application.mu.Unlock()
	updatedGame, err := application.PatchConversationConfig(t.Context(), gBinding, ConversationConfigPatch{ThinkingLevel: new("high")}, gameConfig.Revision)
	gameTask.RejectStart(errors.New("test complete"))
	if err != nil || updatedGame.Revision != gameConfig.Revision+1 || updatedGame.ThinkingLevel != "high" {
		t.Fatalf("update game config during active run: %#v err=%v", updatedGame, err)
	}
}

func TestInteractiveConversationConfigPreviewAndCreationDefaults(t *testing.T) {
	application := newTestApp(t)
	story := mustCreateTestStory(t, application, interactive.CreateStoryRequest{Title: "Explicit opening runtime", StoryTellerID: "classic", ProfileID: "default", ThinkingLevel: "max"})
	if snapshot, err := application.ConversationConfig(t.Context(), gameBinding(application, story.ID)); err != nil || snapshot.Revision != 1 || snapshot.ProfileID != "default" || snapshot.ThinkingLevel != "max" {
		t.Fatalf("created story runtime config = %#v err=%v", snapshot, err)
	}
	draftBinding := ConversationConfigBinding{Mode: ConversationModeInteractive, ProjectID: application.ProjectID()}
	_ = must(application.PatchConversationConfig(t.Context(), draftBinding, ConversationConfigPatch{ThinkingLevel: new("medium")}, 0))(t)
	before := must(application.InteractiveStories())(t)
	if preview, err := application.ConversationConfig(t.Context(), draftBinding); err != nil || preview.Revision != 0 || preview.ProfileID != "default" || preview.ThinkingLevel != "medium" {
		t.Fatalf("new story runtime preview = %#v err=%v", preview, err)
	}
	if after, err := application.InteractiveStories(); err != nil || len(after.Stories) != len(before.Stories) || after.CurrentStoryID != story.ID {
		t.Fatalf("preview changed story index: before=%#v after=%#v err=%v", before, after, err)
	}
}

var cancelExternalCycleFactory agentruntime.ExternalCycleFactory = func(context.Context, agentruntime.ExternalCycleInput, func(agentrun.Event), func(context.Context, *external.RuntimeSession) error) (agentruntime.ExternalCycle, error) {
	return nil, context.Canceled
}

func TestGameSuspendedSwitchRejectionAndRecovery(t *testing.T) {
	setup := func(t *testing.T, title string) (*App, string, ConversationConfigBinding, conversationconfig.Snapshot, string, agentrun.OperationID, *agentruntime.ExternalController, InteractiveAgentActiveView, ConversationConfigPatch) {
		t.Helper()
		application := newTestApp(t)
		mustPatchUserSettings(t, application, `{
			"model_endpoints": [{"id":"ep-1","provider":"anthropic","base_url":"http://127.0.0.1:1","api_key":"test-key"}],
			"model_profiles": [{"id":"primary","endpoint_id":"ep-1","model":"claude-primary"},{"id":"alternate","endpoint_id":"ep-1","model":"claude-alternate"}]
		}`)
		story := mustCreateTestStory(t, application, interactive.CreateStoryRequest{Title: title, StoryTellerID: "classic"})
		binding := gameBinding(application, story.ID)
		initial, saved := setBranchRuntime(t, application, story.ID, &config.RuntimeSelection{Kind: config.RuntimeClaude, Claude: &config.ClaudeRuntimeSettings{ProfileID: "primary"}})
		interrupted := commitInterruptedExternalGameTurn(t, application.interactive, story.ID, "interrupted-cmd", "Open the gate", "The gate creaks.")
		_, options, err := application.interactiveSessionRuntime(binding)
		mustOK(t, err)
		controller, selected, err := application.externalController(options)
		if err != nil || !selected {
			t.Fatalf("externalController failed: selected=%t err=%v", selected, err)
		}
		startedRun := must(controller.Start(t.Context(), agentruntime.ExternalCycleInput{
			Request: agentchat.ChatRequest{CommandID: "interrupted-cmd", Message: "Open the gate"},
		}, cancelExternalCycleFactory, nil))(t)
		_ = must(controller.Submit(t.Context(), agentruntime.Command{Kind: agentexecution.CommandSuspend, CommandID: "suspend-cmd", OperationID: startedRun.Receipt().OperationID}))(t)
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
		beforeInfo := must(os.Stat(journalPath))(t)
		t.Cleanup(func() { _ = os.Chmod(journalPath, 0o644) })
		mustOK(t, os.Chmod(journalPath, 0o444))
		if probe, err := os.OpenFile(journalPath, os.O_RDWR|os.O_APPEND, 0); err == nil {
			_ = probe.Close()
			t.Skip("cannot inject append failure: journal still writable under chmod 0444 (running as root?)")
		}
		if _, err := application.PatchConversationConfig(t.Context(), binding, patch, saved.Revision); err == nil {
			t.Fatal("expected write failure when the story journal is not writable")
		}
		mustOK(t, os.Chmod(journalPath, 0o644))
		if afterInfo, err := os.Stat(journalPath); err != nil || afterInfo.Size() != beforeInfo.Size() {
			t.Fatalf("failed switch touched the canonical journal: before=%d after=%v err=%v", beforeInfo.Size(), afterInfo, err)
		}
		return application, story.ID, binding, saved, interrupted.ID, startedRun.Receipt().OperationID, controller, beforeView, patch
	}

	t.Run("preserves_suspended_controller_and_switches_after_reopen", func(t *testing.T) {
		app, storyID, binding, saved, intID, opID, ctrl, beforeView, patch := setup(t, "Suspended stale switch")
		if cur, err := app.ConversationConfig(t.Context(), binding); err != nil || cur.Revision != saved.Revision || cur.Engine().ModelProfileID() != "primary" {
			t.Fatalf("failed switches mutated branch config: %+v err=%v", cur, err)
		}
		afterView := app.InteractiveAgentActiveView(t.Context(), storyID, "main")
		if !afterView.RuntimeProjectionOK || afterView.Runtime.Phase != agentrun.RunPhaseSuspended || afterView.Runtime.ActiveCommandID != "interrupted-cmd" || afterView.PendingInterruptionID != intID {
			t.Fatalf("failed switches broke suspended runtime projection: %+v", afterView)
		}
		if actions := agentexecution.RuntimeRecoveryActions(afterView.Runtime); len(actions) == 0 || actions[0].Kind != agentexecution.RuntimeRecoveryResume || actions[0].OperationID != opID {
			t.Fatalf("failed switches broke suspended recovery actions: %+v", actions)
		}
		if rec, err := ctrl.RecoveryInput(t.Context()); err != nil || rec.Request.CommandID != "interrupted-cmd" {
			t.Fatalf("failed switches cleared recovery input: %+v err=%v", rec, err)
		}
		if _, err := app.PatchConversationConfig(t.Context(), binding, patch, saved.Revision); err == nil || !strings.Contains(err.Error(), "reopen the journal") {
			t.Fatalf("same-process retry must require reopening journal: %v", err)
		}
		reopened := newTestAppAt(t, app.Workspace(), "http://127.0.0.1:1/v1")
		if switched, err := reopened.PatchConversationConfig(t.Context(), binding, patch, saved.Revision); err != nil || switched.Revision != saved.Revision+1 || switched.Engine().ModelProfileID() != "alternate" {
			t.Fatalf("valid switch after reopen: %+v err=%v", switched, err)
		}
		if afterSwitch := reopened.InteractiveAgentActiveView(t.Context(), storyID, "main"); !afterSwitch.RuntimeProjectionOK || afterSwitch.Runtime.Phase != agentrun.RunPhaseIdle || afterSwitch.PendingInterruptionID != intID || afterSwitch.Runtime.Cursor != beforeView.Runtime.Cursor+1 {
			t.Fatalf("valid switch did not cleanly detach controller: %+v", afterSwitch)
		}
	})

	t.Run("resumes_original_turn_after_reopen", func(t *testing.T) {
		app, storyID, binding, _, _, _, ctrl, _, _ := setup(t, "Resume after failed switch")
		actions := agentexecution.RuntimeRecoveryActions(app.InteractiveAgentActiveView(t.Context(), storyID, "main").Runtime)
		if len(actions) == 0 || actions[0].Kind != agentexecution.RuntimeRecoveryResume {
			t.Fatalf("missing resume action after failed switch: %+v", actions)
		}
		if _, err := ctrl.Resume(t.Context(), actions[0], cancelExternalCycleFactory, nil); err == nil || !strings.Contains(err.Error(), "reopen the journal") {
			t.Fatalf("same-process resume must require reopening journal: %v", err)
		}
		reopened := newTestAppAt(t, app.Workspace(), "http://127.0.0.1:1/v1")
		_, options, err := reopened.interactiveSessionRuntime(binding)
		mustOK(t, err)
		reopenedCtrl, selected, err := reopened.externalController(options)
		if err != nil || !selected {
			t.Fatalf("externalController after reopen: selected=%t err=%v", selected, err)
		}
		resumedCmd := ""
		resumedRun := must(reopenedCtrl.Resume(t.Context(), actions[0], func(_ context.Context, in agentruntime.ExternalCycleInput, _ func(agentrun.Event), _ func(context.Context, *external.RuntimeSession) error) (agentruntime.ExternalCycle, error) {
			resumedCmd = in.Request.CommandID
			return testExternalCycleFunc(func(context.Context) agentrun.Outcome { return agentrun.Outcome{Status: agentrun.OutcomeCompleted} }), nil
		}, nil))(t)
		if outcome := resumedRun.Wait(t.Context()); outcome.Status != agentrun.OutcomeCompleted || resumedCmd != "interrupted-cmd" {
			t.Fatalf("resumed turn = %+v cmd=%q", outcome, resumedCmd)
		}
	})
}

func TestManualModelSelectionPersistsAcrossRestartAndProjects(t *testing.T) {
	application := newTestApp(t)
	root, workspace, projectID, ctx := application.cfg.DataDir(), application.workspace, application.ProjectID(), t.Context()
	mustPatchUserSettings(t, application, `{
		"model_profiles": [{"id":"alternate","model":"alternate-model"}],
		"agent_models": {"ide":{"thinking_level":"medium"},"interactive_story":{"thinking_level":"low"}}
	}`)
	writing := ConversationConfigBinding{Mode: ConversationModeWriting, ProjectID: projectID, SessionID: application.session.ID}
	initial := must(application.ConversationConfig(ctx, writing))(t)
	saved := must(application.PatchConversationConfig(ctx, writing, ConversationConfigPatch{ProfileID: new("alternate"), ThinkingLevel: new("high")}, initial.Revision))(t)
	story := mustCreateTestStory(t, application, interactive.CreateStoryRequest{Title: "Old game", StoryTellerID: "classic"})
	game := gameBinding(application, story.ID)
	gameInitial := must(application.ConversationConfig(ctx, game))(t)
	_ = must(application.PatchConversationConfig(ctx, game, ConversationConfigPatch{ThinkingLevel: new("max")}, gameInitial.Revision))(t)
	_ = must(application.PatchConversationConfig(ctx, writing, ConversationConfigPatch{ApprovalMode: new(config.AgentApprovalFullAccess)}, saved.Revision))(t)
	application.Close()

	restartConfig, _, err := config.LoadWithProject(root, workspace, "")
	mustOK(t, err)
	restarted := must(New(ctx, restartConfig))(t)
	t.Cleanup(restarted.Close)
	layered := must(restarted.SettingsService().Snapshot(appsettings.Global()))(t)
	if got := layered.User.AgentModels.IDE; got.ProfileID != "alternate" || got.ThinkingLevel != "high" {
		t.Fatalf("remembered writing model after restart = %#v", got)
	}
	if got := layered.User.AgentModels.InteractiveStory; got.ProfileID != "" || got.ThinkingLevel != "max" {
		t.Fatalf("remembered game model after restart = %#v", got)
	}
	otherStore := must(session.NewStore(t.TempDir()))(t)
	t.Cleanup(func() { _ = otherStore.Close() })
	if _, fresh, err := agentconversation.GetOrCreateSession(otherStore, "new-project", restarted.cfg, config.AgentKindIDE); err != nil || fresh.ProfileID != "alternate" || fresh.ThinkingLevel != "high" {
		t.Fatalf("new Project did not inherit remembered writing model: %#v err=%v", fresh, err)
	}
	if oldGame, err := restarted.ConversationConfig(ctx, game); err != nil || oldGame.ProfileID != gameInitial.ProfileID || oldGame.ThinkingLevel != "max" {
		t.Fatalf("existing game changed after restart: %#v err=%v", oldGame, err)
	}
}

func TestDraftModelSelectionPersistsAcrossProjectsWithoutCreatingStory(t *testing.T) {
	application, ctx := newTestApp(t), t.Context()
	gameDraft := ConversationConfigBinding{Mode: ConversationModeInteractive, ProjectID: application.ProjectID()}
	_ = must(application.PatchConversationConfig(ctx, gameDraft, ConversationConfigPatch{ThinkingLevel: new("high")}, 0))(t)
	if preview, err := application.ConversationConfig(ctx, gameDraft); err != nil || preview.Revision != 0 || preview.ThinkingLevel != "high" {
		t.Fatalf("game draft did not read saved default: %#v err=%v", preview, err)
	}
	if stories, err := application.InteractiveStories(); err != nil || len(stories.Stories) != 0 {
		t.Fatalf("selecting a draft model created a story: %#v err=%v", stories, err)
	}

	firstBook := must(application.CreateBook(ctx, t.TempDir(), "First", "", "", ""))(t)
	secondBook := must(application.CreateBook(ctx, t.TempDir(), "Second", "", "", ""))(t)
	first := ConversationConfigBinding{Mode: ConversationModeAgentChat, ProjectID: firstBook.ProjectID, SessionID: "first-draft"}
	second := ConversationConfigBinding{Mode: ConversationModeAgentChat, ProjectID: secondBook.ProjectID, SessionID: "second-draft"}
	_ = must(application.ConversationConfig(ctx, second))(t)
	saved := must(application.PatchConversationConfig(ctx, first, ConversationConfigPatch{ThinkingLevel: new("high")}, 0))(t)
	if preview, err := application.ConversationConfig(ctx, second); err != nil || preview.ThinkingLevel != "high" || preview.Revision != 0 {
		t.Fatalf("other Book draft did not use saved model preference: %#v err=%v", preview, err)
	}
	if _, err := application.PatchConversationConfig(ctx, first, ConversationConfigPatch{ThinkingLevel: new("max")}, 0); !IsConversationConfigRevisionConflict(err) {
		t.Fatalf("stale update = %v", err)
	}
	if _, err := application.PatchConversationConfig(ctx, first, ConversationConfigPatch{ProfileID: new("missing-model")}, saved.Revision); err == nil || errors.Is(err, ErrConversationDefaultsNotSaved) {
		t.Fatalf("invalid model must fail before persistence: %v", err)
	}
	if settings, err := application.SettingsService().Snapshot(appsettings.Global()); err != nil || settings.User.AgentModels.IDE.ThinkingLevel != "high" || settings.User.AgentModels.IDE.ProfileID == "missing-model" {
		t.Fatalf("rejected selection changed model defaults: %#v err=%v", settings.User.AgentModels.IDE, err)
	}
}

func assertRememberedExternalRuntime(t *testing.T, kind config.RuntimeID, prefs config.RuntimePreferences) {
	t.Helper()
	if prefs.Selected != kind {
		t.Fatalf("remembered selection = %q, want %q", prefs.Selected, kind)
	}
	if kind == config.RuntimeGrok && (prefs.Grok == nil || prefs.Grok.Model != "runtime-model" || prefs.Grok.Effort != "high" || prefs.Grok.ContextWindow != 48000) {
		t.Fatalf("remembered Grok settings = %#v", prefs.Grok)
	}
	if kind == config.RuntimeAntigravity && (prefs.Antigravity == nil || prefs.Antigravity.Model != "runtime-model" || prefs.Antigravity.Effort != "high") {
		t.Fatalf("remembered Antigravity settings = %#v", prefs.Antigravity)
	}
}

func TestExternalRuntimeSwitchesRememberCompleteSelectionsAcrossScopes(t *testing.T) {
	engines := map[config.RuntimeID]*config.RuntimeSelection{
		config.RuntimeGrok:        {Kind: config.RuntimeGrok, Grok: &config.GrokRuntimeSettings{Model: "runtime-model", Effort: "high", ContextWindow: 48000}},
		config.RuntimeAntigravity: {Kind: config.RuntimeAntigravity, Antigravity: &config.AntigravityRuntimeSettings{Model: "runtime-model", Effort: "high"}},
	}
	for kind, selection := range engines {
		t.Run("game_user/"+string(kind), func(t *testing.T) {
			application := newTestApp(t)
			binding := ConversationConfigBinding{Mode: ConversationModeInteractive, ProjectID: application.ProjectID()}
			if saved, err := application.PatchConversationConfig(t.Context(), binding, ConversationConfigPatch{Runtime: selection}, 0); err != nil || saved.Engine().Kind != kind {
				t.Fatalf("switch to %s: %+v err=%v", kind, saved, err)
			}
			layered := must(application.SettingsService().Snapshot(appsettings.Global()))(t)
			assertRememberedExternalRuntime(t, kind, layered.User.AgentRuntimes.ForAgent(config.AgentKindInteractiveStory))
			if draft, err := application.ConversationConfig(t.Context(), binding); err != nil || draft.Engine().Kind != kind {
				t.Fatalf("new Game draft = %+v err=%v", draft, err)
			}
			second := mustCreateTestStory(t, application, interactive.CreateStoryRequest{Title: "Second story", StoryTellerID: "classic"})
			if nextStory, err := application.ConversationConfig(t.Context(), gameBinding(application, second.ID)); err != nil || nextStory.Engine().Kind != kind {
				t.Fatalf("new story engine = %+v err=%v", nextStory, err)
			}
		})
		t.Run("custom_agent/"+string(kind), func(t *testing.T) {
			application := newTestApp(t)
			mustPatchUserSettings(t, application, `{"custom_agents": [{"id":"agent-1","name":"Agent One","contract":"project.general.v1","runtime":{"selected":"claude","claude":{"model":"keep-claude"}}}]}`)
			snapshot := conversationconfig.Snapshot{Config: conversationconfig.Config{AgentKind: config.AgentKindGeneral, CustomAgentID: "agent-1", Runtime: selection}}
			mustOK(t, application.rememberConversationDefaults(ConversationConfigBinding{Mode: ConversationModeWriting, ProjectID: application.ProjectID()}, snapshot, conversationconfig.Patch{Runtime: selection}))
			persisted := must(application.SettingsService().Snapshot(appsettings.Global()))(t)
			idx := slices.IndexFunc(persisted.User.CustomAgents, func(a config.CustomAgentConfig) bool { return a.ID == "agent-1" })
			if idx < 0 || persisted.User.CustomAgents[idx].Runtime == nil || persisted.User.CustomAgents[idx].Runtime.Claude == nil || persisted.User.CustomAgents[idx].Runtime.Claude.Model != "keep-claude" {
				t.Fatalf("inactive Claude settings dropped: %#v", persisted.User.CustomAgents)
			}
			assertRememberedExternalRuntime(t, kind, *persisted.User.CustomAgents[idx].Runtime)
		})
		t.Run("project_scope/"+string(kind), func(t *testing.T) {
			application := newTestApp(t)
			projectID := application.ProjectID()
			_ = must(application.SettingsService().Patch(appsettings.Project(projectID), config.SettingsLayerWorkspace, []byte(`{"agent_runtimes": {"interactive_story": {"selected":"codex","codex":{"model":"project-base"}}}}`), ""))(t)
			_ = must(application.PatchConversationConfig(t.Context(), ConversationConfigBinding{Mode: ConversationModeInteractive, ProjectID: projectID}, ConversationConfigPatch{Runtime: selection}, 0))(t)
			project := must(application.SettingsService().Snapshot(appsettings.Project(projectID)))(t)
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
				draft = must(interactiveapp.RecentConversationSeed(nil, &runtimeCfg, ""))(t)
			} else {
				store := must(session.NewStore(t.TempDir()))(t)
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
			if repaired, err := conversationconfig.Merge(&runtimeCfg, draft, conversationconfig.Patch{Runtime: &config.RuntimeSelection{Kind: config.RuntimeNative}}); err != nil || conversationconfig.Apply(&runtimeCfg, repaired) != nil {
				t.Fatalf("repaired draft failed: %#v err=%v", repaired, err)
			}
		})
	}

	application := newTestApp(t)
	story := mustCreateTestStory(t, application, interactive.CreateStoryRequest{Title: "Missing model", StoryTellerID: "classic"})
	binding := gameBinding(application, story.ID)
	initial := must(application.ConversationConfig(t.Context(), binding))(t)
	missing := initial.Config
	missing.ProfileID = "removed-model"
	saved := must(application.interactive.SetBranchRuntimeConfig(story.ID, "main", missing, initial.Revision))(t)
	if loaded, err := application.ConversationConfig(t.Context(), binding); err != nil || !reflect.DeepEqual(loaded, saved) {
		t.Fatalf("loading changed saved selection: got=%#v want=%#v err=%v", loaded, saved, err)
	}
	runtimeCfg := *application.cfg
	if _, err := interactiveapp.ApplyConversationConfig(application.interactive, &runtimeCfg, story.ID, "main"); err == nil || !strings.Contains(err.Error(), "removed-model") {
		t.Fatalf("execution did not reject unavailable model: %v", err)
	}
	if _, err := application.PatchConversationConfig(t.Context(), binding, ConversationConfigPatch{ProfileID: new(initial.ProfileID)}, initial.Revision); !IsConversationConfigRevisionConflict(err) {
		t.Fatalf("stale repair was not rejected: %v", err)
	}
	repaired, err := application.PatchConversationConfig(t.Context(), binding, ConversationConfigPatch{ProfileID: new(initial.ProfileID)}, saved.Revision)
	want := conversationconfig.Snapshot{Config: initial.Config, Revision: saved.Revision + 1}
	if err != nil || !reflect.DeepEqual(repaired, want) {
		t.Fatalf("repair = %#v want=%#v err=%v", repaired, want, err)
	}
	if reloaded, err := application.ConversationConfig(t.Context(), binding); err != nil || !reflect.DeepEqual(reloaded, repaired) {
		t.Fatalf("repair not retained: %#v err=%v", reloaded, err)
	}
	_ = must(interactiveapp.ApplyConversationConfig(application.interactive, &runtimeCfg, story.ID, "main"))(t)
}

func TestModelSelectionAndSettingsPatchPreserveUnrelatedAgentProfiles(t *testing.T) {
	for _, mode := range []string{ConversationModeWriting, ConversationModeInteractive} {
		t.Run(mode, func(t *testing.T) {
			application := newTestApp(t)
			binding := ConversationConfigBinding{Mode: mode, ProjectID: application.ProjectID()}
			other := "writing.toml"
			if mode == ConversationModeWriting {
				binding.SessionID, other = application.session.ID, "game.toml"
			}
			root := config.AgentProfilesRoot(application.cfg.DataDir())
			brokenPath := filepath.Join(root, "main", other)
			broken := []byte("# Keep this unfinished user edit.\nschema_version = [\n")
			mustWriteFile(t, brokenPath, broken)
			generalPath := filepath.Join(root, "main", "general.toml")
			general := append([]byte("# Preserve unrelated formatting.\n"), must(os.ReadFile(generalPath))(t)...)
			mustWriteFile(t, generalPath, general)
			current := must(application.ConversationConfig(t.Context(), binding))(t)
			_ = must(application.PatchConversationConfig(t.Context(), binding, ConversationConfigPatch{ThinkingLevel: new("high")}, current.Revision))(t)
			for path, want := range map[string][]byte{brokenPath: broken, generalPath: general} {
				if got, err := os.ReadFile(path); err != nil || string(got) != string(want) {
					t.Errorf("unrelated profile %s changed: got=%q want=%q err=%v", path, got, want, err)
				}
			}
		})
	}

	application := newTestApp(t)
	path := filepath.Join(config.AgentProfilesRoot(application.cfg.DataDir()), "main", "game.toml")
	broken := "# Preserve the user's unfinished game settings.\nschema_version = ["
	mustWriteFile(t, path, []byte(broken))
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
	application := newTestApp(t)
	for _, tc := range []struct {
		app *App
		ctx context.Context
		b   ConversationConfigBinding
	}{
		{nil, t.Context(), ConversationConfigBinding{Mode: ConversationModeInteractive, StoryID: "story-1"}},
		{application, t.Context(), ConversationConfigBinding{Mode: ConversationModeWriting, StoryID: "story-1"}},
		{application, t.Context(), ConversationConfigBinding{Mode: ConversationModeInteractive}},
		{application, t.Context(), ConversationConfigBinding{Mode: ConversationModeInteractive, StoryID: "story-without-failure"}},
		{application, nil, ConversationConfigBinding{Mode: ConversationModeInteractive, StoryID: "story-without-failure"}},
	} {
		if got := tc.app.ConversationProjectionWarning(tc.ctx, tc.b); got != "" {
			t.Fatalf("unexpected warning for %+v: %q", tc.b, got)
		}
	}
}

func TestExternalRuntimeAdmissionCodexEditsAndSharedGoal(t *testing.T) {
	t.Run("automation_keeps_native", func(t *testing.T) {
		application := newTestApp(t)
		mustPatchUserSettings(t, application, `{
			"openai_api_key":"local-fixture-only", "openai_model":"test-model", "openai_base_url":"http://127.0.0.1:1/v1",
			"agent_runtimes":{"ide":{"selected":"codex","codex":{"model":"unavailable-external-model"}}}
		}`)
		binding := agentchatapp.Binding{ProjectID: application.ProjectID(), SessionID: "automation-runtime-check"}
		turn := must(application.AgentChat().AcceptTurn(t.Context(), agentchatapp.TurnRequest{
			Binding: binding, ChatRequest: agentchatapp.ChatRequest{CommandID: "automation-runtime-check", Message: "Draft a scene."},
			Policy: agentchatapp.TurnPolicy{Origin: agentchatapp.TurnOriginAutomation},
		}))(t)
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
		application := newTestApp(t)
		mustPatchUserSettings(t, application, `{"agent_runtimes":{"ide":{"selected":"codex","codex":{"model":"default-model","effort":"high"}}}}`)
		binding := ConversationConfigBinding{Mode: ConversationModeAgentChat, ProjectID: application.ProjectID(), SessionID: "codex-model-draft"}
		preview := must(application.ConversationConfig(t.Context(), binding))(t)
		if preview.Revision != 0 {
			t.Fatalf("preview = %#v", preview)
		}
		var patch ConversationConfigPatch
		mustOK(t, json.Unmarshal([]byte(`{"codex":{"model":"chosen-model"}}`), &patch))
		if created, err := application.PatchConversationConfig(t.Context(), binding, patch, 0); err != nil || created.Revision != 1 || !reflect.DeepEqual(created.Engine().Codex, patch.Codex) {
			t.Fatalf("draft model edit = %#v %v", created, err)
		}
		for _, mode := range []string{ConversationModeWriting, ConversationModeAgentChat} {
			binding.Mode = mode
			current := must(application.ConversationConfig(t.Context(), binding))(t)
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
		application := newTestApp(t)
		binding := ConversationConfigBinding{Mode: ConversationModeWriting, ProjectID: application.ProjectID(), SessionID: application.session.ID}
		initial := must(application.ConversationConfig(t.Context(), binding))(t)
		next := initial.Config
		next.Runtime = &config.RuntimeSelection{Kind: config.RuntimeCodex, Codex: &config.CodexRuntimeSettings{Model: "test-external"}}
		_ = must(application.session.SetRuntimeConfig(next, initial.Revision))(t)
		createdGoal := must(application.MutateConversationGoal(t.Context(), binding, ConversationGoalMutation{Action: "set", Objective: "Complete the chapter"}))(t)
		binding.Mode = ConversationModeAgentChat
		sharedGoal, present, err := application.ConversationGoal(t.Context(), binding)
		if err != nil || !present || sharedGoal.Objective != "Complete the chapter" || sharedGoal.Revision != createdGoal.Revision {
			t.Fatalf("agent_chat did not observe shared Writing Goal: state=%+v present=%v err=%v", sharedGoal, present, err)
		}
		_ = must(application.MutateConversationGoal(t.Context(), binding, ConversationGoalMutation{Action: "set", Objective: "Complete and revise the chapter", ExpectedRevision: sharedGoal.Revision}))(t)
		if created, err := application.AgentChat().PatchConversationConfig(t.Context(), agentchatapp.Binding{ProjectID: binding.ProjectID, SessionID: "uncreated"}, conversationconfig.Patch{Runtime: &config.RuntimeSelection{Kind: config.RuntimeNative}}, 0); err != nil || created.Revision == 0 || created.Engine().Kind != config.RuntimeNative {
			t.Fatalf("draft runtime selection failed: %+v %v", created, err)
		}
	})
}
