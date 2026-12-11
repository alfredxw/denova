package app

import (
	"context"
	"denova/config"
	agentexecution "denova/internal/agents/execution"
	agentrun "denova/internal/agents/run"
	appagentruntime "denova/internal/app/agentruntime"
	interactiveapp "denova/internal/app/interactive"
	apptask "denova/internal/app/task"
	"denova/internal/interactive"
	"errors"
	"fmt"
	"log/slog"
	"strings"
)

type InteractiveAgentActiveView struct {
	Task                  *apptask.Snapshot
	Info                  InteractiveTaskInfo
	Runtime               agentrun.RuntimeStatus
	RuntimeProjectionOK   bool
	PendingInterruptionID string
}

// InteractiveAgentActiveView binds reconnect metadata and runtime projection
// to one exact workspace/story/branch generation.
func (a *App) InteractiveAgentActiveView(ctx context.Context, storyID, branchID string) InteractiveAgentActiveView {
	if a == nil {
		return InteractiveAgentActiveView{}
	}
	storyID = strings.TrimSpace(storyID)
	branchID = strings.TrimSpace(branchID)
	a.mu.RLock()
	workspace := strings.TrimSpace(a.workspace)
	projectID := ""
	if a.cfg != nil {
		projectID = strings.TrimSpace(a.cfg.ProjectID)
	}
	a.mu.RUnlock()
	if workspace == "" || storyID == "" {
		return InteractiveAgentActiveView{}
	}
	operation, err := a.acquireWorkspaceOperation(ctx, workspace, true)
	if err != nil {
		return InteractiveAgentActiveView{}
	}
	defer operation.Release()

	a.mu.RLock()
	executionRuntime := a.executionRuntime
	store := a.interactive
	task, info := activeInteractiveTaskLocked(a, storyID, branchID)
	a.mu.RUnlock()
	projectionBranch := branchID
	if task != nil && strings.TrimSpace(info.BranchID) != "" {
		projectionBranch = info.BranchID
	}
	resolved, err := resolveInteractiveProjectionBranch(store, storyID, projectionBranch)
	if err != nil {
		slog.ErrorContext(ctx, fmt.Sprintf("[agent-runtime-projection] resolve game binding failed workspace=%s story_id=%s branch_id=%s err=%v", workspace, storyID, projectionBranch, err))
		resolved = ""
	}
	var runtimeSnapshot agentrun.RuntimeStatus
	projected := false
	externalSelected := false
	if resolved != "" {
		if snapshot, found, err := store.BranchRuntimeConfig(storyID, resolved); err == nil && found {
			externalSelected = snapshot.Engine().Kind != config.RuntimeNative
		}
	}
	if resolved != "" && executionRuntime != nil {
		options := agentrun.Options{
			AgentKind: agentrun.AgentKindInteractiveStory,
			ProjectID: projectID,
			Workspace: workspace,
			StoryID:   storyID,
			BranchID:  resolved,
		}
		if bound, err := a.agentSession(options, executionRuntime); err == nil {
			runtimeSnapshot, err = bound.Status(operation.Context())
			projected = err == nil
		}
	}
	pendingInterruptionID := ""
	if resolved != "" && store != nil {
		pending, pendingErr := store.PendingTurnInterruption(storyID, resolved)
		if externalSelected && (task == nil || task.Finished()) {
			pending, pendingErr = interactiveapp.ExternalTurnInterruption(store, storyID, resolved)
		}
		if pendingErr != nil {
			slog.ErrorContext(ctx, fmt.Sprintf("[agent-runtime-projection] load paused game turn failed workspace=%s story_id=%s branch_id=%s err=%v", workspace, storyID, resolved, pendingErr))
		} else if pending != nil {
			pendingInterruptionID = strings.TrimSpace(pending.ID)
		}
	}

	a.mu.RLock()
	currentTask, currentInfo := activeInteractiveTaskLocked(a, storyID, branchID)
	if lifecycleWorkspaceKey(a.workspace) != lifecycleWorkspaceKey(workspace) || a.executionRuntime != executionRuntime || a.interactive != store || currentTask != task || !sameInteractiveTaskInfo(currentInfo, info) {
		a.mu.RUnlock()
		return InteractiveAgentActiveView{}
	}
	var taskSnapshot *apptask.Snapshot
	if task != nil {
		snapshot := task.Snapshot()
		taskSnapshot = &snapshot
	}
	a.mu.RUnlock()
	return InteractiveAgentActiveView{
		Task: taskSnapshot, Info: info, Runtime: runtimeSnapshot, RuntimeProjectionOK: projected,
		PendingInterruptionID: pendingInterruptionID,
	}
}

func sameInteractiveTaskInfo(left, right InteractiveTaskInfo) bool {
	if left.TaskID != right.TaskID || left.CommandID != right.CommandID || left.ProjectID != right.ProjectID || left.Workspace != right.Workspace ||
		left.StoryID != right.StoryID || left.BranchID != right.BranchID || left.Message != right.Message ||
		left.RegenerateFromTurnID != right.RegenerateFromTurnID || len(left.Attachments) != len(right.Attachments) {
		return false
	}
	for index := range left.Attachments {
		if left.Attachments[index] != right.Attachments[index] {
			return false
		}
	}
	return true
}

func (a *App) InteractiveAgentRuntimeProjection(ctx context.Context, storyID, branchID string) (agentrun.RuntimeStatus, bool) {
	view := a.InteractiveAgentActiveView(ctx, storyID, branchID)
	return view.Runtime, view.RuntimeProjectionOK
}

func activeInteractiveTaskLocked(a *App, storyID, branchID string) (*apptask.Task, InteractiveTaskInfo) {
	if a == nil || a.activeInteractiveRun == nil || a.activeInteractiveRun.task == nil {
		return nil, InteractiveTaskInfo{}
	}
	run := a.activeInteractiveRun
	if run.info.Workspace == "" || run.info.Workspace != a.workspace || (storyID != "" && run.info.StoryID != storyID) || (branchID != "" && run.info.BranchID != branchID) {
		return nil, InteractiveTaskInfo{}
	}
	return run.task, run.info
}

func resolveInteractiveProjectionBranch(store *interactive.Store, storyID, requestedBranch string) (string, error) {
	if store == nil {
		return "", ErrNoWorkspace
	}
	branches, err := store.Branches(storyID)
	if err != nil {
		return "", err
	}
	for _, branch := range branches {
		if requestedBranch != "" && branch.ID == requestedBranch {
			return strings.TrimSpace(branch.ID), nil
		}
		if requestedBranch == "" && branch.Current {
			return strings.TrimSpace(branch.ID), nil
		}
	}
	if requestedBranch != "" {
		return "", errors.New("interactive story branch does not exist")
	}
	return "", errors.New("interactive story has no current branch")
}

func projectAgentRuntime(ctx context.Context, executionRuntime *agentexecution.Runtime, options agentrun.Options) (agentrun.RuntimeStatus, bool) {
	return appagentruntime.RuntimeProjection(ctx, executionRuntime, options)
}
