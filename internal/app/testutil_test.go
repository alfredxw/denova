package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"denova/config"
	agentchat "denova/internal/agents/chat"
	"denova/internal/agents/conversationconfig"
	agentexecution "denova/internal/agents/execution"
	agentrun "denova/internal/agents/run"
	appsettings "denova/internal/app/settings"
	apptask "denova/internal/app/task"
	"denova/internal/book"
	"denova/internal/interactive"

	"github.com/alfredxw/denova/agent"
	agentmodel "github.com/alfredxw/denova/agent/model"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

func must[T any](v T, err error) func(testing.TB) T {
	return func(t testing.TB) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func mustOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func mustWriteFile(t *testing.T, path string, data []byte) {
	t.Helper()
	mustOK(t, os.MkdirAll(filepath.Dir(path), 0o755))
	mustOK(t, os.WriteFile(path, data, 0o644))
}

func awaitDone(t *testing.T, ch <-chan struct{}, timeout time.Duration, msg string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(timeout):
		t.Fatal(msg)
	}
}

func awaitErr(t *testing.T, ch <-chan error, timeout time.Duration, msg string) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(timeout):
		t.Fatal(msg)
		return nil
	}
}

func newTestApp(t *testing.T) *App {
	t.Helper()
	return newTestAppAt(t, t.TempDir(), "http://127.0.0.1:1/v1")
}

func newTestAppAt(t *testing.T, root, baseURL string) *App {
	t.Helper()
	t.Setenv("DENOVA_DIR", root)
	t.Setenv("NOVA_DIR", root)
	application := must(New(t.Context(), &config.Config{
		OpenAIModel: "test-model", OpenAIAPIKey: "test-key", NovaDir: root, Workspace: root, OpenAIBaseURL: baseURL,
	}))(t)
	t.Cleanup(application.Close)
	return application
}

func newTestInteractiveStore(t *testing.T) (string, *interactive.Store) {
	t.Helper()
	ws := t.TempDir()
	store := interactive.NewStore(ws)
	t.Cleanup(func() { _ = store.Close() })
	return ws, store
}

func mustPatchUserSettings(t *testing.T, application *App, raw string) {
	t.Helper()
	_ = must(application.SettingsService().Patch(appsettings.Global(), config.SettingsLayerUser, []byte(raw), ""))(t)
}

func mustCreateTestStory(t *testing.T, application *App, req interactive.CreateStoryRequest) interactive.StorySummary {
	t.Helper()
	return must(application.CreateInteractiveStoryContext(t.Context(), req))(t)
}

func gameBinding(a *App, storyID string) ConversationConfigBinding {
	return ConversationConfigBinding{Mode: ConversationModeInteractive, ProjectID: a.ProjectID(), StoryID: storyID, BranchID: "main"}
}

func setBranchRuntime(t *testing.T, a *App, storyID string, runtime *config.RuntimeSelection) (conversationconfig.Snapshot, conversationconfig.Snapshot) {
	t.Helper()
	initial := must(a.ConversationConfig(t.Context(), gameBinding(a, storyID)))(t)
	next := initial.Config
	next.Runtime = runtime
	saved := must(a.interactive.SetBranchRuntimeConfig(storyID, "main", next, initial.Revision))(t)
	return initial, saved
}

func commitInterruptedExternalGameTurn(t *testing.T, store *interactive.Store, storyID, cmdID, msg, partial string) interactive.TurnInterruptedEvent {
	t.Helper()
	intent := must(interactive.NewPlayerInputIntent(interactive.DomainCommitIdentity{
		CommandID: cmdID, OperationID: "external-game-" + cmdID, Cycle: 1,
	}, "main", msg))(t)
	input := must(store.CommitPlayerInput(storyID, intent))(t)
	return must(store.MarkTurnInterrupted(storyID, "main", input.Event.ID, intent.Text, partial, "connection_lost"))(t)
}

func registerWorkspaceTaskForTest(a *App, task *apptask.Task) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.registerWorkspaceTaskLocked(task, a.workspace, true)
}

// runAppErrorTestGoroutine mirrors the App's production panic boundary and
// always reports exactly one result so the coordinating test cannot hang.
func runAppErrorTestGoroutine(destination chan<- error, scope string, run func() error) {
	go func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				destination <- fmt.Errorf("%s panic: %v", scope, recovered)
			}
		}()
		destination <- run()
	}()
}

type testExternalCycleFunc func(context.Context) agentrun.Outcome

func (fn testExternalCycleFunc) Wait(ctx context.Context) agentrun.Outcome { return fn(ctx) }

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
