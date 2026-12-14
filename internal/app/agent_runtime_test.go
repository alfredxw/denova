package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"denova/config"
	agentchat "denova/internal/agents/chat"
	agentexecution "denova/internal/agents/execution"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/session"
	"denova/internal/book"
	"denova/internal/interactive"
	projectdomain "denova/internal/project"

	"github.com/alfredxw/denova/agent"
	agentmodel "github.com/alfredxw/denova/agent/model"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

func newExecutionProfileTestApp(t *testing.T) *App {
	t.Helper()
	root := t.TempDir()
	t.Setenv("DENOVA_DIR", root)
	t.Setenv("NOVA_DIR", root)
	application, err := New(context.Background(), &config.Config{
		OpenAIModel: "test-model", NovaDir: root, Workspace: root, OpenAIBaseURL: "http://127.0.0.1:1/v1",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(application.Close)
	return application
}

func startPublicExecutionCycle(runtime *agentexecution.Runtime, ctx context.Context, model agentmodel.BaseChatModel, conversation agentchat.Conversation, bookService *book.Service, request agentchat.ChatRequest, options agentrun.Options, emit func(agentrun.Event)) (*agentexecution.Operation, error) {
	options = options.Normalize(options.Workspace)
	return runtime.Start(ctx, agentexecution.StartRequest{
		Cycle: agentexecution.Cycle{
			Definition: agent.Definition{
				Key: "denova.test.public-replay", Name: options.RootAgentName, Model: model,
				ModelIdentity: agentschema.CapabilityIdentity{Kind: "model.denova.test.public-replay", Version: 1},
			},
			Conversation: conversation, BookService: bookService, Request: request, Options: options,
		},
		Emit: emit,
	})
}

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
			if application, err := New(context.Background(), cfg); application != nil || !errors.Is(err, ErrAgentDataDirRequired) {
				if application != nil {
					application.Close()
				}
				t.Fatalf("New(%s) = %v, %v; want ErrAgentDataDirRequired", name, application, err)
			}
		})
	}
}

func TestAppExecutionProfilesAndQueuedTurnRecovery(t *testing.T) {
	application := newExecutionProfileTestApp(t)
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
	writing, err := prepareProfileCycleForTest(application, context.Background(), agentexecution.CycleRestoreRequest{
		Binding: agentrun.RuntimeBinding{AgentKind: agentrun.AgentKindIDE, ProjectID: projectID, SessionID: sessionID},
		Kind: agentexecution.CommandFollowUp, CommandID: "restore-writing-follow-up", OperationID: "writing-operation",
		Request: agentchat.ChatRequest{Message: "continue", Locale: "en-US"},
		Options: agentrun.Options{AgentKind: agentrun.AgentKindIDE, ProjectID: projectID, Workspace: workspace, SessionID: sessionID, Mode: "ide"},
		Deferred: true,
	})
	if err != nil || writing.Definition.Model == nil || writing.Conversation == nil || writing.Options.Workspace != workspace || writing.Options.SessionID != sessionID {
		t.Fatalf("restored writing execution = %#v err=%v", writing, err)
	}

	story := mustCreateTestStory(t, application, interactive.CreateStoryRequest{Title: "Recovery", StoryTellerID: "classic"})
	game, err := prepareProfileCycleForTest(application, context.Background(), agentexecution.CycleRestoreRequest{
		Binding: agentrun.RuntimeBinding{AgentKind: agentrun.AgentKindInteractiveStory, ProjectID: projectID, StoryID: story.ID, BranchID: "main"},
		Kind: agentexecution.CommandSteer, CommandID: "restore-game-steer", OperationID: "game-operation",
		Request: agentchat.ChatRequest{Message: "open the door", Locale: "zh-CN"},
		Options: agentrun.Options{AgentKind: agentrun.AgentKindInteractiveStory, ProjectID: projectID, Workspace: workspace, StoryID: story.ID, BranchID: "main", Mode: "interactive"},
		Deferred: true,
	})
	if err != nil || game.Definition.Model == nil || game.Conversation == nil || game.Options.Workspace != workspace || game.Options.StoryID != story.ID || game.Options.BranchID != "main" {
		t.Fatalf("restored game execution = %#v err=%v", game, err)
	}

	if _, err := prepareProfileCycleForTest(&App{}, context.Background(), agentexecution.CycleRestoreRequest{Binding: agentrun.RuntimeBinding{AgentKind: "unsupported"}}); !errors.Is(err, agentrun.ErrInvalidBinding) {
		t.Fatalf("unsupported profile restore error = %v", err)
	}
	if profile, err := executionProfileForTest(&App{}, agentrun.RuntimeBinding{AgentKind: agentrun.AgentKindGeneral, ProjectID: "project-1", Mode: "agent_chat", SessionID: "session-1"}); err != nil || profile.ID() != agentexecution.ProfileAgentChat {
		t.Fatalf("General queued turn profile = %#v err=%v", profile, err)
	}
}

func TestAgentRunTracesAndPersistentSessionStorage(t *testing.T) {
	bounded := boundedGlobalRunCatalog([]GlobalAgentRunTraceSummary{
		{RunTraceSummary: agentrun.RunTraceSummary{ID: "newest"}, ProjectID: "project-new"},
		{RunTraceSummary: agentrun.RunTraceSummary{ID: "target"}, ProjectID: "project-old"},
	}, 1, GlobalAgentRunTraceTarget{ProjectID: "project-old", RunID: "target"})
	if len(bounded) != 1 || bounded[0].ProjectID != "project-old" || bounded[0].ID != "target" {
		t.Fatalf("bounded global Run catalog = %#v", bounded)
	}

	root := t.TempDir()
	workspace := filepath.Join(root, "project")
	if err := os.MkdirAll(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	registry := projectdomain.NewRegistry(filepath.Join(root, "denova"))
	record, err := registry.Add(workspace, projectdomain.TypeGeneral, "Project")
	if err != nil {
		t.Fatal(err)
	}
	layout, err := registry.EnsureStore(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(layout.RunsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	writeRun := func(dir, runID, createdAt string, modTime time.Time) string {
		t.Helper()
		payload := fmt.Sprintf("{\"type\":\"run_created\",\"run_id\":%q,\"created_at\":%q,\"data\":{\"agent_kind\":\"ide\"}}\n{\"type\":\"run_finished\",\"run_id\":%q,\"created_at\":%q,\"data\":{\"status\":\"success\"}}\n", runID, createdAt, runID, createdAt)
		path := filepath.Join(dir, runID+".jsonl")
		if err := os.WriteFile(path, []byte(payload), 0o600); err != nil {
			t.Fatal(err)
		}
		if !modTime.IsZero() {
			if err := os.Chtimes(path, modTime, modTime); err != nil {
				t.Fatal(err)
			}
		}
		return payload
	}
	baseTime := time.Date(2026, 8, 27, 12, 0, 0, 0, time.UTC)
	payload := writeRun(layout.RunsDir(), "target", "2026-08-26T12:00:00Z", baseTime)
	writeRun(layout.RunsDir(), "newest", "2026-08-27T12:00:00Z", baseTime.Add(time.Hour))

	application := &App{
		workspace: workspace,
		cfg:       &config.Config{ProjectStoreDir: layout.StoreRoot, Labs: config.ResolvedLabs{DeveloperMode: true}},
		projectRegistry: registry,
	}
	if catalog, err := application.GlobalAgentRunTraces(context.Background(), 1, GlobalAgentRunTraceTarget{ProjectID: record.ID, RunID: "target"}); err != nil || len(catalog.Runs) != 1 || catalog.Runs[0].ID != "target" {
		t.Fatalf("targeted global Run catalog = %#v err=%v", catalog.Runs, err)
	}
	if summaries, err := application.AgentRunTraces(10); err != nil || len(summaries) != 2 {
		t.Fatalf("Project Store trace summaries = %#v err=%v", summaries, err)
	}
	if trace, err := application.AgentRunTrace("target"); err != nil || trace.Summary.ID != "target" || len(trace.Records) != 2 {
		t.Fatalf("Project Store trace detail = %#v err=%v", trace, err)
	}
	if export, err := application.ExportAgentRunTrace("target"); err != nil || string(export.Data) != payload {
		t.Fatalf("Project Store trace export = %q err=%v", string(export.Data), err)
	}

	for _, def := range config.AgentKindDefinitions() {
		if def.SessionID == "" {
			continue
		}
		if id, ok := agentSessionID(def.Kind); !ok || id == "" {
			t.Fatalf("agent %s missing persistent session id", def.Kind)
		}
	}
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	longIn, longOut := strings.Repeat("输入", 7000), strings.Repeat("输出", 5000)
	if err := persistAgentCallInStore(store, config.AgentKindVersionSummary, longIn, longOut); err != nil {
		t.Fatal(err)
	}
	sess, err := agentSessionFromStore(store, config.AgentKindVersionSummary)
	if err != nil {
		t.Fatal(err)
	}
	if h := sess.History(); len(h) != 2 || h[0].Role != "user" || h[1].Role != "assistant" || h[0].Content != longIn || h[1].Content != longOut || sess.MessageCount() != 2 {
		t.Fatalf("persisted history mismatch: len=%d count=%d", len(h), sess.MessageCount())
	}
}
