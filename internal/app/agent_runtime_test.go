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
	"strings"
	"sync"
	"testing"
	"time"

	"denova/config"
	agentchat "denova/internal/agents/chat"
	"denova/internal/agents/conversationconfig"
	agentexecution "denova/internal/agents/execution"
	agentrun "denova/internal/agents/run"
	agentruntime "denova/internal/agents/runtime"
	"denova/internal/agents/session"
	agentchatapp "denova/internal/app/agentchat"
	appagentruntime "denova/internal/app/agentruntime"
	apptask "denova/internal/app/task"
	"denova/internal/interactive"
	projectdomain "denova/internal/project"

	agentschema "github.com/alfredxw/denova/agent/schema"
)

func executionProfileForTest(application *App, binding agentrun.RuntimeBinding) (agentexecution.Profile, error) {
	profileID, err := binding.ProfileID()
	if err != nil {
		return nil, err
	}
	for _, profile := range application.executionProfiles() {
		if profile.ID() == agentexecution.ProfileID(profileID) {
			return profile, nil
		}
	}
	return nil, fmt.Errorf("%w: %q", agentexecution.ErrProfileNotFound, profileID)
}

func prepareProfileCycleForTest(application *App, ctx context.Context, request agentexecution.CycleRestoreRequest) (agentexecution.Cycle, error) {
	profile, err := executionProfileForTest(application, request.Binding)
	if err != nil {
		return agentexecution.Cycle{}, err
	}
	queued, ok := profile.(agentexecution.QueuedCycleProfile)
	if !ok {
		return agentexecution.Cycle{}, fmt.Errorf("%w: profile %q", agentexecution.ErrCyclePreparationUnavailable, profile.ID())
	}
	return queued.PrepareCycle(ctx, request)
}

func TestAppNewRequiresDurableAgentDataDirectory(t *testing.T) {
	for name, cfg := range map[string]*config.Config{"empty": {}, "nil": nil} {
		t.Run(name, func(t *testing.T) {
			if application, err := New(t.Context(), cfg); application != nil || !errors.Is(err, ErrAgentDataDirRequired) {
				if application != nil {
					application.Close()
				}
				t.Fatalf("New(%s) = %v, %v; want ErrAgentDataDirRequired", name, application, err)
			}
		})
	}
}

func TestAppExecutionProfilesAndQueuedTurnRecovery(t *testing.T) {
	application := newTestApp(t)
	want := map[agentexecution.ProfileID]bool{
		agentexecution.ProfileWriting: true, agentexecution.ProfileAgentChat: true,
		agentexecution.ProfileGame: true, agentexecution.ProfileImage: true,
	}
	profiles := application.executionProfiles()
	if len(profiles) != len(want) {
		t.Fatalf("profile count = %d, want %d", len(profiles), len(want))
	}
	for _, profile := range profiles {
		if !want[profile.ID()] {
			t.Fatalf("unexpected profile %q", profile.ID())
		}
		if _, ok := profile.(agentexecution.QueuedCycleProfile); !ok {
			t.Fatalf("profile %q cannot restore a public Agent cycle", profile.ID())
		}
	}

	workspace, projectID, sessionID := application.workspace, application.ProjectID(), application.session.ID
	if writing, err := prepareProfileCycleForTest(application, t.Context(), agentexecution.CycleRestoreRequest{
		Binding: agentrun.RuntimeBinding{AgentKind: agentrun.AgentKindIDE, ProjectID: projectID, SessionID: sessionID},
		Kind:    agentexecution.CommandFollowUp, CommandID: "restore-writing-follow-up", OperationID: "writing-operation",
		Request: agentchat.ChatRequest{Message: "continue", Locale: "en-US"},
		Options: agentrun.Options{AgentKind: agentrun.AgentKindIDE, ProjectID: projectID, Workspace: workspace, SessionID: sessionID, Mode: "ide"}, Deferred: true,
	}); err != nil || writing.Definition.Model == nil || writing.Conversation == nil || writing.Options.Workspace != workspace || writing.Options.SessionID != sessionID {
		t.Fatalf("restored writing execution = %#v err=%v", writing, err)
	}

	story := mustCreateTestStory(t, application, interactive.CreateStoryRequest{Title: "Recovery", StoryTellerID: "classic"})
	if game, err := prepareProfileCycleForTest(application, t.Context(), agentexecution.CycleRestoreRequest{
		Binding: agentrun.RuntimeBinding{AgentKind: agentrun.AgentKindInteractiveStory, ProjectID: projectID, StoryID: story.ID, BranchID: "main"},
		Kind:    agentexecution.CommandSteer, CommandID: "restore-game-steer", OperationID: "game-operation",
		Request: agentchat.ChatRequest{Message: "open the door", Locale: "zh-CN"},
		Options: agentrun.Options{AgentKind: agentrun.AgentKindInteractiveStory, ProjectID: projectID, Workspace: workspace, StoryID: story.ID, BranchID: "main", Mode: "interactive"}, Deferred: true,
	}); err != nil || game.Definition.Model == nil || game.Conversation == nil || game.Options.Workspace != workspace || game.Options.StoryID != story.ID || game.Options.BranchID != "main" {
		t.Fatalf("restored game execution = %#v err=%v", game, err)
	}

	if _, err := prepareProfileCycleForTest(&App{}, t.Context(), agentexecution.CycleRestoreRequest{Binding: agentrun.RuntimeBinding{AgentKind: "unsupported"}}); !errors.Is(err, agentrun.ErrInvalidBinding) {
		t.Fatalf("unsupported profile restore error = %v", err)
	}
	if profile, err := executionProfileForTest(&App{}, agentrun.RuntimeBinding{AgentKind: agentrun.AgentKindGeneral, ProjectID: "project-1", Mode: "agent_chat", SessionID: "session-1"}); err != nil || profile.ID() != agentexecution.ProfileAgentChat {
		t.Fatalf("General queued turn profile = %#v err=%v", profile, err)
	}
}

func TestAgentRunTracesAndPersistentSessionStorage(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "project")
	mustOK(t, os.MkdirAll(workspace, 0o700))
	registry := projectdomain.NewRegistry(filepath.Join(root, "denova"))
	record := must(registry.Add(workspace, projectdomain.TypeGeneral, "Project"))(t)
	layout := must(registry.EnsureStore(record))(t)
	writeRun := func(runID, createdAt string, modTime time.Time) string {
		t.Helper()
		payload := fmt.Sprintf("{\"type\":\"run_created\",\"run_id\":%q,\"created_at\":%q,\"data\":{\"agent_kind\":\"ide\"}}\n{\"type\":\"run_finished\",\"run_id\":%q,\"created_at\":%q,\"data\":{\"status\":\"success\"}}\n", runID, createdAt, runID, createdAt)
		path := filepath.Join(layout.RunsDir(), runID+".jsonl")
		mustWriteFile(t, path, []byte(payload))
		mustOK(t, os.Chtimes(path, modTime, modTime))
		return payload
	}
	baseTime := time.Date(2026, 8, 27, 12, 0, 0, 0, time.UTC)
	payload := writeRun("target", "2026-08-26T12:00:00Z", baseTime)
	writeRun("newest", "2026-08-27T12:00:00Z", baseTime.Add(time.Hour))

	application := &App{
		workspace: workspace, cfg: &config.Config{ProjectStoreDir: layout.StoreRoot, Labs: config.ResolvedLabs{DeveloperMode: true}}, projectRegistry: registry,
	}
	if catalog, err := application.GlobalAgentRunTraces(t.Context(), 1, GlobalAgentRunTraceTarget{ProjectID: record.ID, RunID: "target"}); err != nil || len(catalog.Runs) != 1 || catalog.Runs[0].ID != "target" {
		t.Fatalf("targeted global Run catalog = %#v err=%v", catalog.Runs, err)
	}
	if summaries, err := application.ProjectAgentRunTraces(record.ID, 10); err != nil || len(summaries) != 2 {
		t.Fatalf("Project Store trace summaries = %#v err=%v", summaries, err)
	}
	if trace, err := application.ProjectAgentRunTrace(record.ID, "target"); err != nil || trace.Summary.ID != "target" || len(trace.Records) != 2 {
		t.Fatalf("Project Store trace detail = %#v err=%v", trace, err)
	}
	if export, err := application.ExportProjectAgentRunTrace(record.ID, "target"); err != nil || string(export.Data) != payload {
		t.Fatalf("Project Store trace export = %q err=%v", string(export.Data), err)
	}

	for _, def := range config.AgentKindDefinitions() {
		if def.SessionID != "" {
			if id, ok := session.AgentSessionID(def.Kind); !ok || id == "" {
				t.Fatalf("agent %s missing persistent session id", def.Kind)
			}
		}
	}
	store := must(session.NewStore(t.TempDir()))(t)
	defer store.Close()
	longIn, longOut := strings.Repeat("输入", 7000), strings.Repeat("输出", 5000)
	mustOK(t, session.PersistAgentCall(store, config.AgentKindVersionSummary, longIn, longOut))
	sess := must(session.AgentSession(store, config.AgentKindVersionSummary))(t)
	if h := sess.History(); len(h) != 2 || h[0].Role != "user" || h[1].Role != "assistant" || h[0].Content != longIn || h[1].Content != longOut || sess.MessageCount() != 2 {
		t.Fatalf("persisted history mismatch: len=%d count=%d", len(h), sess.MessageCount())
	}
}

type replayProductSpec struct {
	name string
	root bool
}

func assertReplayPoolCapacity(t *testing.T, application *App, specs []replayProductSpec, retainedByteLimit int, overflowName, replaceName string) {
	t.Helper()
	tasks := make([]*apptask.Task, 0, len(specs)+1)
	t.Cleanup(func() {
		for _, task := range tasks {
			task.RejectStart(errors.New("test cleanup"))
			application.unregisterWorkspaceTask(task)
		}
	})
	for _, s := range specs {
		tasks = append(tasks, must(registerReplayProductTask(application, s.name, s.root, retainedByteLimit))(t))
	}
	wantBytes := len(specs) * 2 * retainedByteLimit
	assertAppReplayRegistrationCount(t, application, len(specs), wantBytes)
	if task, err := registerReplayProductTask(application, overflowName, false, retainedByteLimit); task != nil || !errors.Is(err, ErrAgentReplayCapacity) {
		t.Fatalf("overflow registration = task:%p err:%v, want ErrAgentReplayCapacity", task, err)
	}
	assertAppReplayRegistrationCount(t, application, len(specs), wantBytes)
	application.unregisterWorkspaceTask(tasks[0])
	tasks = append(tasks, must(registerReplayProductTask(application, replaceName, false, retainedByteLimit))(t))
	assertAppReplayRegistrationCount(t, application, len(specs), wantBytes)
}

func TestAppTaskReplayAdmissionIsSharedAcrossProducts(t *testing.T) {
	const limit = 128
	products := []replayProductSpec{{name: "Writing"}, {name: "Game"}, {name: "Lore"}, {name: "Config"}, {name: "Automation", root: true}}
	charge := 2 * limit
	for _, tc := range []struct {
		name       string
		countLimit int
		byteLimit  int
	}{
		{"aggregate count", len(products), (len(products) + 1) * charge},
		{"aggregate bytes", len(products) + 1, len(products) * charge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			application := &App{workspace: "/workspace-a"}
			application.activeTaskReplay.Configure(apptask.ReplayAdmissionLimits{MaxActive: tc.countLimit, MaxBytes: tc.byteLimit})
			assertReplayPoolCapacity(t, application, products, limit, "Writing-overflow", "Game-replacement")
		})
	}
}

func TestDefaultAppTaskReplayAdmissionCapsMixedProductsAtEightAnd512MiB(t *testing.T) {
	registrations := []replayProductSpec{
		{name: "Writing-1"}, {name: "Game-1"}, {name: "Lore-1"}, {name: "Config-1"},
		{name: "Automation-1", root: true}, {name: "Writing-2"}, {name: "Game-2"}, {name: "Automation-2", root: true},
	}
	if len(registrations) != apptask.DefaultMaxActiveReplayTasks || len(registrations)*2*apptask.DefaultRetainedByteLimit != apptask.DefaultActiveReplayByteLimit {
		t.Fatal("mixed product fixture no longer represents the default 8 Task / 512 MiB budget")
	}
	assertReplayPoolCapacity(t, &App{workspace: "/workspace-a"}, registrations, apptask.DefaultRetainedByteLimit, "Lore-overflow", "Config-replacement")
}

func TestFailedReplayRegistrationRollsBackWorkspaceLease(t *testing.T) {
	application := &App{workspace: "/workspace-a"}
	application.activeTaskReplay.Configure(apptask.ReplayAdmissionLimits{MaxActive: 1})
	first := must(registerReplayProductTask(application, "Writing", false, 128))(t)
	if rejected, err := registerReplayProductTask(application, "Config", false, 128); rejected != nil || !errors.Is(err, ErrAgentReplayCapacity) {
		t.Fatalf("rejected registration = task:%p err:%v", rejected, err)
	}
	application.mu.RLock()
	scope := application.workspaceScopes[lifecycleWorkspaceKey(application.workspace)]
	application.mu.RUnlock()
	first.RejectStart(errors.New("test cleanup"))
	application.unregisterWorkspaceTask(first)
	assertAppReplayRegistrationCount(t, application, 0, 0)
	scope.BeginClose()
	waitCtx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
	defer cancel()
	mustOK(t, scope.Wait(waitCtx))
}

func TestFailedTaskSettlementReleasesReplayRegistration(t *testing.T) {
	application := &App{workspace: "/workspace-a"}
	task := must(apptask.NewRegistered(func(task *apptask.Task) error {
		task.ConfigureRetention(0, 128)
		return registerWorkspaceTaskForTest(application, task)
	}, func(_ context.Context, task *apptask.Task, emit func(agentrun.Event)) {
		defer application.unregisterWorkspaceTask(task)
		emit(agentrun.Event{Type: "error", Data: map[string]string{"message": "settlement failed"}})
	}))(t)
	<-task.Done()
	if task.Status() != apptask.Failed {
		t.Fatalf("settled Task status = %s, want %s", task.Status(), apptask.Failed)
	}
	assertAppReplayRegistrationCount(t, application, 0, 0)
}

func registerReplayProductTask(application *App, product string, root bool, retainedByteLimit int) (*apptask.Task, error) {
	return apptask.NewDeferred(func(task *apptask.Task) error {
		task.ConfigureRetention(0, retainedByteLimit)
		if !root {
			if product == "" {
				return fmt.Errorf("test product is required")
			}
			return registerWorkspaceTaskForTest(application, task)
		}
		application.mu.Lock()
		defer application.mu.Unlock()
		if err := application.initializeLifecycleLocked(); err != nil {
			return err
		}
		return application.registerOwnedTaskLocked(task, "", application.rootScope)
	})
}

func assertAppReplayRegistrationCount(t *testing.T, application *App, wantCount, wantBytes int) {
	t.Helper()
	application.mu.RLock()
	registered, complete := len(application.workspaceTasks), 0
	for _, entry := range application.workspaceTasks {
		if entry.lease != nil && entry.stop != nil && entry.replay != nil {
			complete++
		}
	}
	application.mu.RUnlock()
	stats := application.activeTaskReplay.Stats()
	if registered != wantCount || complete != wantCount || stats.ActiveTasks != wantCount || stats.ActiveBytes != wantBytes {
		t.Fatalf("Task registry mismatch registered=%d complete=%d active=%d bytes=%d, want count=%d bytes=%d", registered, complete, stats.ActiveTasks, stats.ActiveBytes, wantCount, wantBytes)
	}
}

func TestWorkspaceTransitionFencesStartsAndWaitsForAdmittedTaskExit(t *testing.T) {
	application := &App{workspace: "/workspace-a"}
	cancelSeen, release := make(chan struct{}), make(chan struct{})
	task := must(apptask.NewRegistered(func(task *apptask.Task) error {
		return registerWorkspaceTaskForTest(application, task)
	}, func(ctx context.Context, task *apptask.Task, _ func(agentrun.Event)) {
		defer application.unregisterWorkspaceTask(task)
		<-ctx.Done()
		close(cancelSeen)
		<-release
	}))(t)

	tasks, _, workspace, err := application.beginWorkspaceTransitionTo()
	mustOK(t, err)
	if workspace != "/workspace-a" || len(tasks) != 1 || tasks[0] != task {
		t.Fatalf("transition snapshot = workspace %q tasks %#v", workspace, tasks)
	}
	waited := make(chan error, 1)
	runAppErrorTestGoroutine(waited, "workspace transition task drain", func() error {
		return abortAndWaitTasks(t.Context(), tasks, workspace)
	})
	<-cancelSeen

	ran := make(chan struct{})
	_, err = apptask.NewRegistered(func(candidate *apptask.Task) error {
		return registerWorkspaceTaskForTest(application, candidate)
	}, func(context.Context, *apptask.Task, func(agentrun.Event)) { close(ran) })
	if !errors.Is(err, ErrWorkspaceTransition) {
		t.Fatalf("start during transition error = %v, want ErrWorkspaceTransition", err)
	}
	select {
	case <-ran:
		t.Fatal("rejected task goroutine ran")
	case err := <-waited:
		t.Fatalf("transition stopped waiting before task exit: %v", err)
	default:
	}

	close(release)
	mustOK(t, <-waited)
	application.endWorkspaceTransition()
	if !task.Finished() {
		t.Fatal("transition returned before task fully finished")
	}
}

func TestInactiveWorkspaceScopeDoesNotInvalidateCurrentStructuralFence(t *testing.T) {
	application := &App{workspace: "/workspace-a", workspaceGeneration: 7}
	must(application.acquireWorkspaceOperation(t.Context(), "/workspace-b", false))(t).Release()
	application.mu.RLock()
	generation := application.workspaceGeneration
	application.mu.RUnlock()
	if generation != 7 {
		t.Fatalf("inactive workspace admission changed current structural generation: got %d want 7", generation)
	}
}

// The model waits after real Native compaction reaches the provider boundary.
// Every admission, control and journal operation below uses the production App.
func TestAgentChatCompactionIsolatesConversationAdmission(t *testing.T) {
	for _, projectType := range []projectdomain.Type{projectdomain.TypeGeneral, projectdomain.TypeBook} {
		t.Run(string(projectType), func(t *testing.T) {
			for _, exit := range []string{"complete", "cancel", "shutdown"} {
				t.Run(exit, func(t *testing.T) { testAgentChatCompactionAdmission(t, projectType, exit) })
			}
		})
	}
}

func testAgentChatCompactionAdmission(t *testing.T, projectType projectdomain.Type, exit string) {
	t.Helper()
	started, release := make(chan struct{}), make(chan struct{})
	var startedOnce, releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Stream bool `json:"stream"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		wait := false
		startedOnce.Do(func() { wait = true; close(started) })
		if wait {
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		if !req.Stream {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"Earlier research is complete. Continue with the latest request."},"finish_reason":"stop"}]}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Completed the independent request.\"},\"finish_reason\":null}]}\n\ndata: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(server.Close)
	baseURL := server.URL + "/v1"
	t.Setenv("OPENAI_API_KEY", "fixture-only")
	t.Setenv("OPENAI_BASE_URL", baseURL)
	t.Setenv("OPENAI_MODEL", "test-model")
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	mustOK(t, config.WriteSettingsFile(config.UserConfigPath(dataDir), config.Settings{
		OpenAIModel: "test-model", OpenAIAPIKey: "fixture-only", OpenAIBaseURL: baseURL,
	}))
	application := must(New(t.Context(), &config.Config{
		NovaDir: dataDir, Workspace: root, OpenAIModel: "test-model", OpenAIAPIKey: "fixture-only", OpenAIBaseURL: baseURL,
	}))(t)
	t.Cleanup(application.Close)
	t.Cleanup(unblock)
	service := application.AgentChat()
	proj := must(application.projectRegistry.Add(t.TempDir(), projectType, ""))(t)
	layout := must(application.projectRegistry.EnsureStore(proj))(t)
	first := must(service.CreateSession(proj.ID, "Compacting", nil))(t)
	second := must(service.CreateSession(proj.ID, "Independent", nil))(t)
	a, b := agentchatapp.Binding{ProjectID: proj.ID, SessionID: first.ID}, agentchatapp.Binding{ProjectID: proj.ID, SessionID: second.ID}
	conversation := must(must(service.ProjectRuntime(t.Context(), proj.ID))(t).SessionStore.Get(first.ID))(t)
	for range 12 {
		mustOK(t, conversation.Append(agentschema.UserMessage(strings.Repeat("Keep the research findings and writing constraints. ", 200))))
		mustOK(t, conversation.Append(agentschema.AssistantMessage("Research findings retained.", nil)))
	}

	compactCtx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	compacted := make(chan error, 1)
	runAppErrorTestGoroutine(compacted, "compaction", func() error {
		result, err := service.CompactContext(compactCtx, a, "compact-first")
		if err == nil && !result.Triggered {
			return errors.New("compaction did not create a checkpoint")
		}
		return err
	})
	select {
	case <-started:
	case err := <-compacted:
		t.Fatalf("compaction stopped before the provider wait: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("compaction did not reach the provider")
	}

	independent := make(chan error, 1)
	runAppErrorTestGoroutine(independent, "independent requests", func() error {
		if _, err := service.ConversationConfig(t.Context(), b); err != nil {
			return err
		}
		if _, err := service.Recover(t.Context(), b, appagentruntime.RecoveryRequest{}); !errors.Is(err, agentexecution.ErrRecoveryActionChanged) {
			return fmt.Errorf("independent recovery: %w", err)
		}
		task, err := service.StartTask(t.Context(), b, agentchat.ChatRequest{CommandID: "independent-turn", Message: "Continue independently."})
		if err != nil {
			return err
		}
		select {
		case <-task.Done():
			if task.Status() != "done" {
				return fmt.Errorf("independent task failed: %+v", task.Snapshot())
			}
			return nil
		case <-time.After(5 * time.Second):
			return errors.New("independent turn did not finish")
		}
	})
	mustOK(t, awaitErr(t, independent, 5*time.Second, "another conversation waited for compaction"))

	if view := service.ActiveView(t.Context(), a); !service.SessionBusy(a) || view.Task != nil || view.RuntimeProjectionOK || view.Runtime.ActiveOperation != "" {
		t.Fatalf("maintenance projection = %+v", view)
	}
	for name, action := range map[string]func() error{
		"send": func() error {
			_, err := service.StartTask(t.Context(), a, agentchat.ChatRequest{CommandID: "conflicting-turn", Message: "Conflict."})
			return err
		},
		"delete":  func() error { return service.DeleteSession(proj.ID, first.ID) },
		"compact": func() error { _, err := service.CompactContext(t.Context(), a, "conflicting-compaction"); return err },
		"control": func() error { _, err := service.SubmitCommand(t.Context(), a, agentruntime.Command{}); return err },
		"config": func() error {
			_, err := service.PatchConversationConfig(t.Context(), a, conversationconfig.Patch{}, 1)
			return err
		},
	} {
		if err := action(); !errors.Is(err, agentruntime.ErrOperationActive) {
			t.Fatalf("%s did not preserve maintenance occupancy: %v", name, err)
		}
	}
	switch exit {
	case "cancel":
		cancel()
	case "shutdown":
		closed := make(chan error, 1)
		runAppErrorTestGoroutine(closed, "shutdown", func() error { application.Close(); return nil })
		mustOK(t, awaitErr(t, closed, 3*time.Second, "shutdown did not cancel the model request"))
	case "complete":
		unblock()
	default:
		t.Fatalf("unknown compaction exit: %s", exit)
	}
	err := awaitErr(t, compacted, 3*time.Second, "compaction did not finish")
	if (exit == "complete" && err != nil) || (exit != "complete" && !errors.Is(err, context.Canceled)) {
		t.Fatal(err)
	}
	if service.SessionBusy(a) {
		t.Fatal("completed compaction retained maintenance occupancy")
	}
	if exit == "shutdown" {
		reopenedStore := must(session.NewStore(layout.SessionsDir()))(t)
		defer reopenedStore.Close()
		conversation = must(reopenedStore.Get(first.ID))(t)
	}
	if count := conversation.MessageCountTotal(); count != 24 {
		t.Fatalf("compaction changed the original transcript: %d messages", count)
	}
	if exit != "shutdown" {
		_ = must(service.MessagesPage(t.Context(), a, -1, 100))(t)
	}
}
