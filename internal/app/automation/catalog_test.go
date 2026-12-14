package automationapp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"denova/internal/automation"
)

type stubOperation struct {
	ctx context.Context
}

func (o stubOperation) Context() context.Context {
	if o.ctx != nil {
		return o.ctx
	}
	return context.Background()
}

func (stubOperation) Release() {}

type stubHost struct {
	catalog       Catalog
	runtimeFn     func(context.Context, automation.ExecutionTarget) (Runtime, error)
	acceptFn      func(context.Context, ProjectConversationTurn) (ProjectConversationExecution, error)
	runtimeCalls  int
}

func (h *stubHost) CurrentWorkspace() string                { return h.catalog.CurrentWorkspace }
func (h *stubHost) CurrentRuntime() (Runtime, error)        { return Runtime{}, ErrNoWorkspace }
func (h *stubHost) BaseRuntime() Runtime                    { return Runtime{DataDir: h.catalog.DataDir} }
func (h *stubHost) Catalog() (Catalog, error)               { return h.catalog, nil }
func (h *stubHost) AcquireRootOperation(ctx context.Context) (Operation, error) {
	return stubOperation{ctx: ctx}, nil
}
func (h *stubHost) AcquireProjectOperation(ctx context.Context, _ string) (Operation, error) {
	return stubOperation{ctx: ctx}, nil
}
func (h *stubHost) AcquireWorkspaceOperation(ctx context.Context, _ string) (Operation, error) {
	return stubOperation{ctx: ctx}, nil
}
func (h *stubHost) ResolveTarget(target automation.ExecutionTarget) (automation.ExecutionTarget, error) {
	for _, p := range h.catalog.Projects {
		if target.ProjectID != "" && p.ProjectID == target.ProjectID {
			return automation.ExecutionTarget{Kind: automation.TargetKindWorkspace, ProjectID: p.ProjectID, Workspace: p.Workspace}, nil
		}
		if target.Workspace != "" && canonicalAutomationWorkspace(p.Workspace) == canonicalAutomationWorkspace(target.Workspace) {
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
func (h *stubHost) ProjectConversationRun(context.Context, Runtime, automation.Task, automation.RunRecord) (ConversationRunProjection, bool, error) {
	return ConversationRunProjection{}, false, nil
}

func TestProjectTasksOnlyLoadsRuntimesWithRuns(t *testing.T) {
	host := &stubHost{}
	service := NewService(host)
	target := automation.ExecutionTarget{Kind: automation.TargetKindWorkspace, ProjectID: "one"}
	tasks := []automation.Task{{ID: "a", Target: target}, {ID: "b", Target: target}}
	if _, err := service.projectTasks(tasks, nil); err != nil || host.runtimeCalls != 0 {
		t.Fatalf("idle tasks loaded execution runtimes: calls=%d err=%v", host.runtimeCalls, err)
	}
	for i := range tasks {
		tasks[i].RecentRuns = []automation.RunRecord{{ID: fmt.Sprintf("r%d", i), Status: automation.RunStatusSuccess}}
		latest := tasks[i].RecentRuns[0]
		tasks[i].LastRun = &latest
	}
	projected, err := service.projectTasks(tasks, nil)
	if err != nil || host.runtimeCalls != 1 {
		t.Fatalf("tasks did not share their Project lookup: calls=%d err=%v", host.runtimeCalls, err)
	}
	for _, task := range projected {
		if task.LastRun == nil || task.LastRun.Status != automation.RunStatusSuccess {
			t.Fatalf("run status lost: %#v", task.LastRun)
		}
	}
}

func TestCatalogSnapshotPreservesProjectOwnershipAndPartialFailures(t *testing.T) {
	root := t.TempDir()
	catalog := Catalog{DataDir: root}
	for _, id := range []string{"one", "two", "broken", "empty"} {
		location := automation.ProjectLocation{
			ProjectID: id,
			Workspace: filepath.Join(root, "projects", id),
			StateRoot: filepath.Join(root, "stores", id),
		}
		catalog.Projects = append(catalog.Projects, location)
		if id == "empty" {
			continue
		}
		store := automation.NewProjectStore(root, id, location.Workspace, location.StateRoot)
		task, err := store.Create(automation.TaskDefinition{
			Scope:    automation.ScopeWorkspace,
			Name:     id,
			Template: automation.TemplateCustomPrompt,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.CreateInboxItem(automation.TriggerInboxItem{
			ID:        "inbox-" + id,
			TaskID:    task.ID,
			TriggerID: "manual",
			ProjectID: id,
			Workspace: location.Workspace,
			Status:    automation.InboxStatusPending,
		}); err != nil {
			t.Fatal(err)
		}
		if id == "broken" {
			if err := os.WriteFile(filepath.Join(location.StateRoot, "automations", "tasks.json"), []byte("invalid JSON"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	groups, err := NewService(&stubHost{catalog: catalog}).CatalogSnapshot()
	if err != nil || len(groups) != 4 {
		t.Fatalf("catalog lost Project results: groups=%#v err=%v", groups, err)
	}
	for index, group := range groups {
		id := catalog.Projects[index].ProjectID
		if group.ProjectID != id {
			t.Fatalf("catalog owner changed: %#v", group)
		}
		switch id {
		case "one", "two":
			if group.Error != "" || len(group.Tasks) != 1 || len(group.Inbox) != 1 || group.Tasks[0].Target.ProjectID != id || group.Inbox[0].ProjectID != id || group.Tasks[0].CatalogID == "" {
				t.Fatalf("Project data crossed catalog boundaries: %#v", group)
			}
		case "broken":
			if group.Error == "" || len(group.Tasks) != 0 || len(group.Inbox) != 0 {
				t.Fatalf("corrupt Project did not report its local failure: %#v", group)
			}
		case "empty":
			if group.Error != "" || group.Tasks == nil || group.Inbox == nil || len(group.Tasks) != 0 || len(group.Inbox) != 0 {
				t.Fatalf("empty Project must retain a successful empty result: %#v", group)
			}
		}
	}
}
