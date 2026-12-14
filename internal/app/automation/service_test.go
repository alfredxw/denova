package automationapp

import (
	"context"
	"errors"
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

type stubExecution struct {
	receipt agentrun.CommandReceipt
	started atomic.Int32
}

func (e *stubExecution) Receipt() agentrun.CommandReceipt { return e.receipt }
func (e *stubExecution) Start() error {
	e.started.Add(1)
	return nil
}
func (e *stubExecution) Task() *apptask.Task { return nil }

func newTestProjectRuntime(t *testing.T) (string, automation.ProjectLocation, Runtime) {
	t.Helper()
	root := t.TempDir()
	workspace := filepath.Join(root, "projects", "novel-1")
	stateRoot := filepath.Join(root, "stores", "proj-1")
	if err := os.MkdirAll(filepath.Join(workspace, "chapters"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stateRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	loc := automation.ProjectLocation{ProjectID: "proj-1", Workspace: workspace, StateRoot: stateRoot}
	rt := Runtime{
		ProjectID:   "proj-1",
		ProjectType: projectdomain.TypeBook,
		StateRoot:   stateRoot,
		Workspace:   workspace,
		DataDir:     root,
		BookService: book.NewService(workspace),
	}
	return root, loc, rt
}

func TestDeliveryFailureMarksRunFailedAndAllowsImmediateDelete(t *testing.T) {
	root, loc, rt := newTestProjectRuntime(t)
	host := &stubHost{
		catalog: Catalog{DataDir: root, Projects: []automation.ProjectLocation{loc}},
		runtimeFn: func(context.Context, automation.ExecutionTarget) (Runtime, error) {
			return rt, nil
		},
		acceptFn: func(context.Context, ProjectConversationTurn) (ProjectConversationExecution, error) {
			return nil, errors.New("API key is invalid")
		},
	}
	svc := NewService(host)

	task, err := svc.Create(automation.TaskDefinition{
		Scope:    automation.ScopeWorkspace,
		Target:   automation.ExecutionTarget{Kind: automation.TargetKindWorkspace, ProjectID: "proj-1"},
		Enabled:  true,
		Name:     "Broken model task",
		Template: automation.TemplateCustomPrompt,
		Prompt:   "Review",
	})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}

	run, err := svc.StartTask(t.Context(), task.CatalogID, "", nil)
	if err == nil {
		t.Fatal("expected delivery error")
	}
	if run.Status != automation.RunStatusFailed || run.Error == "" {
		t.Fatalf("expected terminal failed run, got %+v", run)
	}

	// Previously, failed deliveries remained DeliveryPending and blocked Delete forever.
	if err := svc.Delete(task.CatalogID); err != nil {
		t.Fatalf("Delete must succeed immediately after failed delivery: %v", err)
	}
}

func TestBusyConversationDefersInMemoryThenDeliversWhenIdleAndCancelsOnDelete(t *testing.T) {
	root, loc, rt := newTestProjectRuntime(t)
	var busy atomic.Bool
	busy.Store(true)
	var acceptedCalls atomic.Int32

	host := &stubHost{
		catalog: Catalog{DataDir: root, Projects: []automation.ProjectLocation{loc}},
		runtimeFn: func(context.Context, automation.ExecutionTarget) (Runtime, error) {
			return rt, nil
		},
		acceptFn: func(_ context.Context, turn ProjectConversationTurn) (ProjectConversationExecution, error) {
			if busy.Load() {
				return nil, ErrOperationActive
			}
			acceptedCalls.Add(1)
			return &stubExecution{receipt: agentrun.CommandReceipt{CommandID: agentrun.CommandID(turn.CommandID)}}, nil
		},
	}
	svc := NewService(host)

	task, err := svc.Create(automation.TaskDefinition{
		Scope:           automation.ScopeWorkspace,
		Target:          automation.ExecutionTarget{Kind: automation.TargetKindWorkspace, ProjectID: "proj-1"},
		Enabled:         true,
		Name:            "Per-task review",
		Template:        automation.TemplateCustomPrompt,
		Prompt:          "Check",
		SessionStrategy: automation.SessionStrategyPerTask,
	})
	if err != nil {
		t.Fatal(err)
	}

	run, err := svc.StartTask(t.Context(), task.CatalogID, "cmd-1", nil)
	if err != nil {
		t.Fatalf("busy delivery should defer without error, got %v", err)
	}
	if run.Status != automation.RunStatusQueued {
		t.Fatalf("expected queued status while busy, got %+v", run)
	}

	// Once conversation becomes idle, retrying the same command_id delivers immediately
	// and preserves the deferred run ID.
	busy.Store(false)
	retried, err := svc.StartTask(t.Context(), task.CatalogID, "cmd-1", nil)
	if err != nil {
		t.Fatalf("retry of deferred command failed: %v", err)
	}
	if retried.ID != run.ID || acceptedCalls.Load() != 1 {
		t.Fatalf("expected deferred run %q delivered once on retry, got %+v calls=%d", run.ID, retried, acceptedCalls.Load())
	}
	if automationCommandTurnID("proj-1:auto-1", "same-cmd") == automationCommandTurnID("proj-2:auto-1", "same-cmd") {
		t.Fatal("command TurnID must be scoped per task")
	}

	// Deleting a task with a queued deferred run succeeds and discards the pending entry.
	busy.Store(true)
	if _, err := svc.StartTask(t.Context(), task.CatalogID, "cmd-2", nil); err != nil {
		t.Fatalf("second busy delivery failed: %v", err)
	}
	if err := svc.Delete(task.CatalogID); err != nil {
		t.Fatalf("Delete while deferred failed: %v", err)
	}
	busy.Store(false)
	svc.flushDeferredDeliveries(t.Context())
	if acceptedCalls.Load() != 1 {
		t.Fatalf("deleted task's deferred run should not deliver, calls=%d", acceptedCalls.Load())
	}
}

func TestSemanticTriggerFailureIsolatesSiblingTriggersAndRecoversOnConditionChange(t *testing.T) {
	root, loc, rt := newTestProjectRuntime(t)
	if err := os.WriteFile(filepath.Join(loc.Workspace, "chapters", "ch00001-start.md"), []byte("# Ch1\nSome prose content here.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var acceptedTasks []string
	host := &stubHost{
		catalog: Catalog{DataDir: root, Projects: []automation.ProjectLocation{loc}},
		runtimeFn: func(context.Context, automation.ExecutionTarget) (Runtime, error) {
			return rt, nil
		},
		acceptFn: func(_ context.Context, turn ProjectConversationTurn) (ProjectConversationExecution, error) {
			acceptedTasks = append(acceptedTasks, turn.AutomationTaskID)
			return &stubExecution{}, nil
		},
	}
	svc := NewService(host)

	var evalFails atomic.Bool
	evalFails.Store(true)
	svc.semanticEvaluator = func(context.Context, *config.Config, string) (string, error) {
		if evalFails.Load() {
			return "not valid json", nil
		}
		return `{"matched":true,"confidence":0.95,"title":"Matched","reason":"Found","evidence_refs":["chapters/ch00001-start.md"]}`, nil
	}

	semanticTask, err := svc.Create(automation.TaskDefinition{
		Scope:    automation.ScopeWorkspace,
		Target:   automation.ExecutionTarget{Kind: automation.TargetKindWorkspace, ProjectID: "proj-1"},
		Enabled:  true,
		Name:     "Semantic check",
		Template: automation.TemplateCustomPrompt,
		Prompt:   "Check semantic",
		Triggers: []automation.TriggerDefinition{{
			ID:                "sem_1",
			Type:              automation.TriggerTypeSemantic,
			Enabled:           true,
			SemanticCondition: "Initial condition",
			ChapterBatchSize:  1,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	batchTask, err := svc.Create(automation.TaskDefinition{
		Scope:    automation.ScopeWorkspace,
		Target:   automation.ExecutionTarget{Kind: automation.TargetKindWorkspace, ProjectID: "proj-1"},
		Enabled:  true,
		Name:     "Chapter batch check",
		Template: automation.TemplateReview,
		Prompt:   "Review batch",
		Triggers: []automation.TriggerDefinition{{
			ID:               "batch_1",
			Type:             automation.TriggerTypeChapterBatch,
			Enabled:          true,
			ChapterBatchSize: 1,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}

	snap := snapshotFromRuntime(rt)
	svc.processTriggers(t.Context(), snap, "", time.Now().UTC(), "test")

	// Semantic failure must NOT block sibling chapter_batch task.
	if len(acceptedTasks) != 1 || acceptedTasks[0] != batchTask.ID {
		t.Fatalf("expected sibling batch task %q to run despite semantic error, got %v", batchTask.ID, acceptedTasks)
	}

	// Updating the semantic condition and recovering the evaluator fires cleanly.
	evalFails.Store(false)
	semanticTask.Triggers[0].SemanticCondition = "Updated condition"
	if _, err := svc.Update(semanticTask.CatalogID, semanticTask); err != nil {
		t.Fatal(err)
	}
	svc.processTriggers(t.Context(), snap, "", time.Now().UTC(), "test")
	if len(acceptedTasks) != 2 || acceptedTasks[1] != semanticTask.ID {
		t.Fatalf("expected updated semantic task %q to recover and fire, got %v", semanticTask.ID, acceptedTasks)
	}
}

func TestNotifyToolMutationWritesZeroDiskOutboxFiles(t *testing.T) {
	root, loc, _ := newTestProjectRuntime(t)
	host := &stubHost{catalog: Catalog{DataDir: root, Projects: []automation.ProjectLocation{loc}}}
	svc := NewService(host)

	if err := svc.NotifyToolMutation(t.Context(), agenttoolruntime.CommittedToolMutation{
		Binding:  agentrun.RuntimeBinding{ProjectID: "proj-1"},
		Mutation: agenttool.Mutation{Target: "chapters/ch00001.md"},
	}); err != nil {
		t.Fatalf("NotifyToolMutation failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "automations", "host-effects")); !os.IsNotExist(err) {
		t.Fatalf("NotifyToolMutation must not create host-effects files on disk")
	}
}
