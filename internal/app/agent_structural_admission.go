package app

import (
	"context"
	agentexecution "denova/internal/agents/execution"
	appagentruntime "denova/internal/app/agentruntime"
	apptask "denova/internal/app/task"
	"denova/internal/interactive"
	"fmt"
	"strings"
)

// interactiveStructuralFence applies the structural barrier to a whole story or
// one branch. A blank branchID intentionally means the exact story scope.
type interactiveStructuralFence struct {
	projectID           string
	workspace           string
	workspaceGeneration uint64
	store               *interactive.Store
	chat                *agentexecution.Runtime
	storyID             string
	branchID            string
	task                *apptask.Task
}

func (s *InteractiveAppService) drainInteractiveBinding(ctx context.Context, storyID, branchID string) (interactiveStructuralFence, error) {
	if s == nil || s.app == nil {
		return interactiveStructuralFence{}, ErrNoWorkspace
	}
	if ctx == nil {
		ctx = context.Background()
	}
	storyID = strings.TrimSpace(storyID)
	branchID = strings.TrimSpace(branchID)
	if storyID == "" {
		return interactiveStructuralFence{}, fmt.Errorf("story id is required")
	}
	a := s.app
	a.mu.RLock()
	if a.interactive == nil {
		a.mu.RUnlock()
		return interactiveStructuralFence{}, ErrNoWorkspace
	}
	fence := interactiveStructuralFence{
		workspace:           a.workspace,
		workspaceGeneration: a.workspaceGeneration,
		store:               a.interactive,
		chat:                a.executionRuntime,
		storyID:             storyID,
		branchID:            branchID,
	}
	if a.cfg != nil {
		fence.projectID = strings.TrimSpace(a.cfg.ProjectID)
	}
	fence.task = interactiveTaskForScopeLocked(a, fence.workspace, storyID, branchID)
	a.mu.RUnlock()

	if err := abortAndWaitTask(ctx, fence.task); err != nil {
		return interactiveStructuralFence{}, err
	}
	closeStoryBindings := func(chat *agentexecution.Runtime) error {
		return chat.CloseStoryBindings(ctx, fence.projectID, storyID, branchID)
	}
	if err := closeAgentBindings(fence.chat, closeStoryBindings); err != nil {
		return interactiveStructuralFence{}, err
	}
	return fence, nil
}

func interactiveTaskForScopeLocked(a *App, workspace, storyID, branchID string) *apptask.Task {
	if a == nil || a.activeInteractiveRun == nil || a.activeInteractiveRun.task == nil || a.activeInteractiveRun.task.Finished() {
		return nil
	}
	run := a.activeInteractiveRun
	if run.info.Workspace != workspace || run.info.StoryID != storyID {
		return nil
	}
	if branchID != "" && run.info.BranchID != branchID {
		return nil
	}
	return run.task
}

func (f interactiveStructuralFence) validateLocked(a *App) error {
	if a == nil || a.workspace != f.workspace || a.workspaceGeneration != f.workspaceGeneration || a.interactive != f.store || a.executionRuntime != f.chat {
		return ErrAgentContextChanged
	}
	if task := interactiveTaskForScopeLocked(a, f.workspace, f.storyID, f.branchID); task != nil {
		return ErrAgentOperationActive
	}
	return nil
}

func abortAndWaitTask(ctx context.Context, task *apptask.Task) error {
	return appagentruntime.AbortAndWait(ctx, task)
}

func closeAgentBindings(chat *agentexecution.Runtime, close func(*agentexecution.Runtime) error) error {
	return appagentruntime.CloseBindings(chat, close)
}
