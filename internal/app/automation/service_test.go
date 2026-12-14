package automationapp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"denova/config"
	agentrun "denova/internal/agents/run"
	agenttool "denova/internal/agents/tool"
	agenttoolruntime "denova/internal/agents/toolruntime"
	apptask "denova/internal/app/task"
	"denova/internal/automation"
	"denova/internal/book"
	projectdomain "denova/internal/project"
)

type stubOperation struct{ ctx context.Context }

func (o stubOperation) Context() context.Context {
	if o.ctx != nil {
		return o.ctx
	}
	return context.Background()
}
func (stubOperation) Release() {}

type stubExecution struct {
	receipt agentrun.CommandReceipt
	started atomic.Int32
}

func (e *stubExecution) Receipt() agentrun.CommandReceipt { return e.receipt }
func (e *stubExecution) Start() error                     { e.started.Add(1); return nil }
func (e *stubExecution) Task() *apptask.Task              { return nil }

type stubHost struct {
	catalog      Catalog
	runtimeFn    func(context.Context, automation.ExecutionTarget) (Runtime, error)
	acceptFn     func(context.Context, ProjectConversationTurn) (ProjectConversationExecution, error)
	runtimeCalls int
}

func (h *stubHost) CurrentWorkspace() string                                      { return h.catalog.CurrentWorkspace }
func (h *stubHost) CurrentRuntime() (Runtime, error)                              { return Runtime{}, ErrNoWorkspace }
func (h *stubHost) BaseRuntime() Runtime                                          { return Runtime{DataDir: h.catalog.DataDir} }
func (h *stubHost) Catalog() (Catalog, error)                                     { return h.catalog, nil }
func (h *stubHost) AcquireRootOperation(ctx context.Context) (Operation, error)   { return stubOperation{ctx: ctx}, nil }
func (h *stubHost) AcquireProjectOperation(ctx context.Context, _ string) (Operation, error) {
	return stubOperation{ctx: ctx}, nil
}
func (h *stubHost) AcquireWorkspaceOperation(ctx context.Context, _ string) (Operation, error) {
	return stubOperation{ctx: ctx}, nil
}
func (h *stubHost) ProjectConversationRun(context.Context, Runtime, automation.Task, automation.RunRecord) (ConversationRunProjection, bool, error) {
	return ConversationRunProjection{}, false, nil
}
func (h *stubHost) ResolveTarget(target automation.ExecutionTarget) (automation.ExecutionTarget, error) {
	for _, p := range h.catalog.Projects {
		if (target.ProjectID != "" && p.ProjectID == target.ProjectID) ||
			(target.Workspace != "" && canonicalAutomationWorkspace(p.Workspace) == canonicalAutomationWorkspace(target.Workspace)) {
			return automation.ExecutionTarget{Kind: automation.TargetKindWorkspace, ProjectID: p.ProjectID, Workspace: p.Workspace}, nil
		}
	}
	return automation.ExecutionTarget{}, fmt.Errorf("project not found: %q", target.ProjectID)
}
func (h *stubHost) RuntimeForTarget(ctx context.Context, target automation.ExecutionTarget) (Runtime, error) {
	h.runtimeCalls++
	if h.runtimeFn != nil {
		return h.runtimeFn(ctx, target)
	}
	return Runtime{}, errors.New("Project runtime is unavailable")
}
func (h *stubHost) AcceptProjectConversationTurn(ctx context.Context, turn ProjectConversationTurn) (ProjectConversationExecution, error) {
	if h.acceptFn != nil {
		return h.acceptFn(ctx, turn)
	}
	return nil, errors.New("accept not configured")
}

func newTestProjectRuntime(t *testing.T) (string, automation.ProjectLocation, Runtime) {
	t.Helper()
	root := t.TempDir()
	ws, stateRoot := filepath.Join(root, "projects", "novel-1"), filepath.Join(root, "stores", "proj-1")
	if err := os.MkdirAll(filepath.Join(ws, "chapters"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stateRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	loc := automation.ProjectLocation{ProjectID: "proj-1", Workspace: ws, StateRoot: stateRoot}
	return root, loc, Runtime{
		ProjectID: "proj-1", ProjectType: projectdomain.TypeBook, StateRoot: stateRoot,
		Workspace: ws, DataDir: root, BookService: book.NewService(ws),
	}
}

func TestDeliveryFailureAndBusyDeferralLifecycle(t *testing.T) {
	root, loc, rt := newTestProjectRuntime(t)
	var mode atomic.Int32 // 0=error, 1=busy, 2=ok
	var acceptedCalls atomic.Int32
	svc := NewService(&stubHost{
		catalog:   Catalog{DataDir: root, Projects: []automation.ProjectLocation{loc}},
		runtimeFn: func(context.Context, automation.ExecutionTarget) (Runtime, error) { return rt, nil },
		acceptFn: func(_ context.Context, turn ProjectConversationTurn) (ProjectConversationExecution, error) {
			switch mode.Load() {
			case 0:
				return nil, errors.New("API key is invalid")
			case 1:
				return nil, ErrOperationActive
			default:
				acceptedCalls.Add(1)
				return &stubExecution{receipt: agentrun.CommandReceipt{CommandID: agentrun.CommandID(turn.CommandID)}}, nil
			}
		},
	})

	// Failed delivery marks terminal failed and allows immediate Delete.
	task, err := svc.Create(automation.TaskDefinition{
		Scope: automation.ScopeWorkspace, Target: automation.ExecutionTarget{Kind: automation.TargetKindWorkspace, ProjectID: "proj-1"},
		Enabled: true, Name: "Broken", Template: automation.TemplateCustomPrompt, Prompt: "Review",
	})
	if err != nil {
		t.Fatal(err)
	}
	if run, err := svc.StartTask(t.Context(), task.CatalogID, "", nil); err == nil || run.Status != automation.RunStatusFailed || run.Error == "" {
		t.Fatalf("expected terminal failed run, got %+v err=%v", run, err)
	}
	if err := svc.Delete(task.CatalogID); err != nil {
		t.Fatalf("Delete after failed delivery: %v", err)
	}

	// Busy conversation defers in memory, retries with idempotent command ID, and cancels on Delete.
	mode.Store(1)
	task2, err := svc.Create(automation.TaskDefinition{
		Scope: automation.ScopeWorkspace, Target: automation.ExecutionTarget{Kind: automation.TargetKindWorkspace, ProjectID: "proj-1"},
		Enabled: true, Name: "Per-task", Template: automation.TemplateCustomPrompt, Prompt: "Check", SessionStrategy: automation.SessionStrategyPerTask,
	})
	if err != nil {
		t.Fatal(err)
	}
	queued, err := svc.StartTask(t.Context(), task2.CatalogID, "cmd-1", nil)
	if err != nil || queued.Status != automation.RunStatusQueued {
		t.Fatalf("expected queued run, got %+v err=%v", queued, err)
	}
	mode.Store(2)
	retried, err := svc.StartTask(t.Context(), task2.CatalogID, "cmd-1", nil)
	if err != nil || retried.ID != queued.ID || acceptedCalls.Load() != 1 {
		t.Fatalf("expected deferred run delivered once, got %+v calls=%d err=%v", retried, acceptedCalls.Load(), err)
	}
	if automationCommandTurnID("proj-1:auto-1", "same-cmd") == automationCommandTurnID("proj-2:auto-1", "same-cmd") {
		t.Fatal("command TurnID must be scoped per task")
	}
	mode.Store(1)
	if _, err := svc.StartTask(t.Context(), task2.CatalogID, "cmd-2", nil); err != nil {
		t.Fatal(err)
	}
	if err := svc.Delete(task2.CatalogID); err != nil {
		t.Fatal(err)
	}
	mode.Store(2)
	svc.flushDeferredDeliveries(t.Context())
	if acceptedCalls.Load() != 1 {
		t.Fatalf("deleted task deferred run should not deliver, calls=%d", acceptedCalls.Load())
	}
}

func TestSemanticTriggerIsolationAndZeroDiskOutbox(t *testing.T) {
	root, loc, rt := newTestProjectRuntime(t)
	if err := os.WriteFile(filepath.Join(loc.Workspace, "chapters", "ch00001-start.md"), []byte("# Ch1\nSome prose content here.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var accepted []string
	svc := NewService(&stubHost{
		catalog:   Catalog{DataDir: root, Projects: []automation.ProjectLocation{loc}},
		runtimeFn: func(context.Context, automation.ExecutionTarget) (Runtime, error) { return rt, nil },
		acceptFn: func(_ context.Context, turn ProjectConversationTurn) (ProjectConversationExecution, error) {
			accepted = append(accepted, turn.AutomationTaskID)
			return &stubExecution{}, nil
		},
	})
	var evalFails atomic.Bool
	evalFails.Store(true)
	svc.semanticEvaluator = func(context.Context, *config.Config, string) (string, error) {
		if evalFails.Load() {
			return "not valid json", nil
		}
		return `{"matched":true,"confidence":0.95,"title":"Matched","reason":"Found","evidence_refs":["chapters/ch00001-start.md"]}`, nil
	}
	semTask, err := svc.Create(automation.TaskDefinition{
		Scope: automation.ScopeWorkspace, Target: automation.ExecutionTarget{Kind: automation.TargetKindWorkspace, ProjectID: "proj-1"},
		Enabled: true, Name: "Semantic", Template: automation.TemplateCustomPrompt, Prompt: "Check",
		Triggers: []automation.TriggerDefinition{{ID: "sem_1", Type: automation.TriggerTypeSemantic, Enabled: true, SemanticCondition: "Initial", ChapterBatchSize: 1}},
	})
	if err != nil {
		t.Fatal(err)
	}
	batchTask, err := svc.Create(automation.TaskDefinition{
		Scope: automation.ScopeWorkspace, Target: automation.ExecutionTarget{Kind: automation.TargetKindWorkspace, ProjectID: "proj-1"},
		Enabled: true, Name: "Batch", Template: automation.TemplateReview, Prompt: "Review",
		Triggers: []automation.TriggerDefinition{{ID: "batch_1", Type: automation.TriggerTypeChapterBatch, Enabled: true, ChapterBatchSize: 1}},
	})
	if err != nil {
		t.Fatal(err)
	}
	svc.processTriggersMatching(t.Context(), &rt, "", time.Now().UTC(), "test", nil)
	if len(accepted) != 1 || accepted[0] != batchTask.ID {
		t.Fatalf("expected sibling batch task to run despite semantic error, got %v", accepted)
	}
	evalFails.Store(false)
	semTask.Triggers[0].SemanticCondition = "Updated"
	if _, err := svc.Update(semTask.CatalogID, semTask); err != nil {
		t.Fatal(err)
	}
	svc.processTriggersMatching(t.Context(), &rt, "", time.Now().UTC(), "test", nil)
	if len(accepted) != 2 || accepted[1] != semTask.ID {
		t.Fatalf("expected updated semantic task to recover and fire, got %v", accepted)
	}
	if err := svc.NotifyToolMutation(t.Context(), agenttoolruntime.CommittedToolMutation{
		Binding: agentrun.RuntimeBinding{ProjectID: "proj-1"}, Mutation: agenttool.Mutation{Target: "chapters/ch00001.md"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "automations", "host-effects")); !os.IsNotExist(err) {
		t.Fatal("NotifyToolMutation must not create host-effects files on disk")
	}
}

func TestProjectTasksAndCatalogSnapshot(t *testing.T) {
	host := &stubHost{}
	svc := NewService(host)
	target := automation.ExecutionTarget{Kind: automation.TargetKindWorkspace, ProjectID: "one"}
	tasks := []automation.Task{{ID: "a", Target: target}, {ID: "b", Target: target}}
	if _, err := svc.projectTasks(tasks, nil); err != nil || host.runtimeCalls != 0 {
		t.Fatalf("idle tasks loaded runtimes: calls=%d err=%v", host.runtimeCalls, err)
	}
	for i := range tasks {
		tasks[i].RecentRuns = []automation.RunRecord{{ID: fmt.Sprintf("r%d", i), Status: automation.RunStatusSuccess}}
		latest := tasks[i].RecentRuns[0]
		tasks[i].LastRun = &latest
	}
	if projected, err := svc.projectTasks(tasks, nil); err != nil || host.runtimeCalls != 1 || projected[0].LastRun.Status != automation.RunStatusSuccess {
		t.Fatalf("shared runtime lookup failed: calls=%d err=%v", host.runtimeCalls, err)
	}

	root := t.TempDir()
	catalog := Catalog{DataDir: root}
	for _, id := range []string{"one", "two", "broken", "empty"} {
		loc := automation.ProjectLocation{ProjectID: id, Workspace: filepath.Join(root, "projects", id), StateRoot: filepath.Join(root, "stores", id)}
		catalog.Projects = append(catalog.Projects, loc)
		if id == "empty" {
			continue
		}
		store := automation.NewProjectStore(root, id, loc.Workspace, loc.StateRoot)
		task, err := store.Create(automation.TaskDefinition{Scope: automation.ScopeWorkspace, Name: id, Template: automation.TemplateCustomPrompt})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.CreateInboxItem(automation.TriggerInboxItem{
			ID: "inbox-" + id, TaskID: task.ID, TriggerID: "manual", ProjectID: id, Workspace: loc.Workspace, Status: automation.InboxStatusPending,
		}); err != nil {
			t.Fatal(err)
		}
		if id == "broken" {
			if err := os.WriteFile(filepath.Join(loc.StateRoot, "automations", "tasks.json"), []byte("invalid JSON"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	groups, err := NewService(&stubHost{catalog: catalog}).CatalogSnapshot()
	if err != nil || len(groups) != 4 {
		t.Fatalf("catalog snapshot failed: groups=%#v err=%v", groups, err)
	}
	for i, g := range groups {
		switch id := catalog.Projects[i].ProjectID; id {
		case "one", "two":
			if g.Error != "" || len(g.Tasks) != 1 || len(g.Inbox) != 1 || g.Tasks[0].Target.ProjectID != id || g.Tasks[0].CatalogID == "" {
				t.Fatalf("invalid group %s: %#v", id, g)
			}
		case "broken":
			if g.Error == "" || len(g.Tasks) != 0 || len(g.Inbox) != 0 {
				t.Fatalf("corrupt project did not isolate error: %#v", g)
			}
		case "empty":
			if g.Error != "" || g.Tasks == nil || g.Inbox == nil || len(g.Tasks) != 0 || len(g.Inbox) != 0 {
				t.Fatalf("empty project must retain empty slices: %#v", g)
			}
		}
	}
}
