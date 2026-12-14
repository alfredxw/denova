package app

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	agentexecution "denova/internal/agents/execution"
	agentrun "denova/internal/agents/run"
	agentruntime "denova/internal/agents/runtime"
	appagentruntime "denova/internal/app/agentruntime"
	interactiveapp "denova/internal/app/interactive"
	apptask "denova/internal/app/task"
)

type AgentRuntimeRecoveryRequest = appagentruntime.RecoveryRequest
type AgentRuntimeRecoveryResult = appagentruntime.RecoveryResult

func (a *App) RecoverInteractiveAgent(ctx context.Context, request AgentRuntimeRecoveryRequest) (AgentRuntimeRecoveryResult, error) {
	if a == nil {
		return AgentRuntimeRecoveryResult{}, ErrNoWorkspace
	}
	request.StoryID, request.BranchID = strings.TrimSpace(request.StoryID), strings.TrimSpace(request.BranchID)
	if request.StoryID == "" {
		return AgentRuntimeRecoveryResult{}, fmt.Errorf("interactive story is required")
	}
	a.interactiveAdmission.Lock()
	defer a.interactiveAdmission.Unlock()
	a.mu.RLock()
	workspace, projectID, executionRuntime, store, existing := strings.TrimSpace(a.workspace), "", a.executionRuntime, a.interactive, a.activeInteractiveRun
	if a.cfg != nil {
		projectID = strings.TrimSpace(a.cfg.ProjectID)
	}
	a.mu.RUnlock()
	if workspace == "" || executionRuntime == nil || store == nil {
		return AgentRuntimeRecoveryResult{}, ErrNoWorkspace
	}
	operation, err := a.acquireWorkspaceOperation(ctx, workspace, true)
	if err != nil {
		return AgentRuntimeRecoveryResult{}, err
	}
	defer operation.Release()
	branchID, err := resolveInteractiveProjectionBranch(store, request.StoryID, request.BranchID)
	if err != nil {
		return AgentRuntimeRecoveryResult{}, err
	}
	if existing != nil && existing.task != nil && existing.info.Workspace == workspace && existing.info.StoryID == request.StoryID && existing.info.BranchID == branchID {
		if existing.recovery == nil {
			if receipt, ok := existing.recoveryActions[agentruntime.RecoveryActionKey(request.Action)]; ok {
				return AgentRuntimeRecoveryResult{Task: existing.task, Action: request.Action, Receipt: receipt}, nil
			}
		} else {
			current, currentErr := appagentruntime.FinishedRecoveryActionStillCurrent(operation.Context(), existing.task, existing.recovery, request.Action)
			if currentErr != nil {
				return AgentRuntimeRecoveryResult{}, currentErr
			}
			if !current {
				return resumeExistingInteractiveRecovery(operation.Context(), existing, request.Action)
			}
		}
	}
	if existing != nil && existing.task != nil && !existing.task.Finished() {
		return AgentRuntimeRecoveryResult{}, ErrAgentOperationActive
	}
	options := agentrun.Options{
		AgentKind: agentrun.AgentKindInteractiveStory, ProjectID: projectID, Workspace: workspace,
		StoryID: request.StoryID, BranchID: branchID, Mode: "interactive",
	}
	if control, selected, err := a.externalController(options); selected || err != nil {
		if err != nil {
			return AgentRuntimeRecoveryResult{}, err
		}
		return a.recoverExternal(operation.Context(), control, options, request.Action)
	}
	recovery, err := executionRuntime.OpenRecoveryObservation(operation.Context(), options)
	if err != nil {
		return AgentRuntimeRecoveryResult{}, err
	}
	if err := agentruntime.ValidateRecoveryAction(recovery.InitialStatus(), request.Action); err != nil {
		recovery.Close()
		return AgentRuntimeRecoveryResult{}, err
	}
	display, err := recovery.DisplayMetadata(operation.Context(), request.Action)
	if err != nil {
		recovery.Close()
		return AgentRuntimeRecoveryResult{}, err
	}
	info := InteractiveTaskInfo{
		CommandID: string(request.Action.CommandID), ProjectID: projectID, Workspace: workspace,
		StoryID: request.StoryID, BranchID: branchID, Message: display.Message,
		RegenerateFromTurnID: display.RegenerateFromTurnID, Attachments: display.Attachments,
	}
	var run *interactiveTaskRun
	task, err := apptask.NewDeferredWithContext(ctx, func(task *apptask.Task) error {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.workspaceTransition || a.workspace != workspace || a.interactive != store || a.executionRuntime != executionRuntime {
			return ErrAgentContextChanged
		}
		if a.activeInteractiveRun != existing && a.activeInteractiveRun != nil && a.activeInteractiveRun.task != nil && !a.activeInteractiveRun.task.Finished() {
			return ErrAgentOperationActive
		}
		if err := a.registerWorkspaceTaskLocked(task, workspace, true); err != nil {
			return err
		}
		info.TaskID = task.ID()
		run = &interactiveTaskRun{task: task, info: info, recovery: recovery, recoveryActions: make(map[string]agentrun.CommandReceipt)}
		a.activeInteractiveRun = run
		return nil
	})
	if err != nil {
		recovery.Close()
		return AgentRuntimeRecoveryResult{}, err
	}
	key := agentruntime.RecoveryActionKey(request.Action)
	receipt, err := recovery.Resume(operation.Context(), request.Action, task.ID(), task.Emit)
	if err != nil {
		recovery.Close()
		rollbackInteractiveAttachTask(a, task, err)
		return AgentRuntimeRecoveryResult{}, err
	}
	run.recoveryActions[key] = receipt
	if err := task.Start(func(taskCtx context.Context, task *apptask.Task, emit func(agentrun.Event)) {
		defer a.unregisterWorkspaceTask(task)
		defer recovery.Close()
		outcome := recovery.Wait(taskCtx, emit)
		slog.InfoContext(taskCtx, fmt.Sprintf("[agent-recovery] game task settled task_id=%s story_id=%s branch_id=%s action=%s command_id=%s operation_id=%s outcome=%s", task.ID(), request.StoryID, branchID, request.Action.Kind, request.Action.CommandID, request.Action.OperationID, outcome.Status))
	}); err != nil {
		recovery.Close()
		rollbackInteractiveAttachTask(a, task, err)
		return AgentRuntimeRecoveryResult{}, err
	}
	return AgentRuntimeRecoveryResult{Task: task, Action: request.Action, Receipt: receipt}, nil
}

func (a *App) recoverExternal(ctx context.Context, control *agentruntime.ExternalController, options agentrun.Options, action agentexecution.RuntimeRecoveryAction) (AgentRuntimeRecoveryResult, error) {
	input, err := control.RecoveryInput(ctx)
	if err != nil {
		return AgentRuntimeRecoveryResult{}, err
	}
	pending, err := interactiveapp.ExternalTurnInterruption(a.interactiveStore(), options.StoryID, options.BranchID)
	if err != nil {
		return AgentRuntimeRecoveryResult{}, err
	}
	resumeID := ""
	if pending != nil {
		resumeID = pending.ID
	}
	var cycle *interactiveAgentCycle
	if action.Kind == agentexecution.RuntimeRecoveryAbort {
		// Abort is bookkeeping; a disconnected model must not block settling.
		a.mu.RLock()
		cycle = &interactiveAgentCycle{store: a.interactive, workspace: a.workspace, storyID: options.StoryID, branchID: options.BranchID}
		a.mu.RUnlock()
	} else {
		cycle, err = a.prepareInteractiveAgentCycle(ctx, interactiveAgentCycleRequest{
			CommandID: input.Request.CommandID, ResumeInterruptionID: resumeID, StoryID: options.StoryID, BranchID: options.BranchID,
			Message: input.Request.Message, Locale: input.Request.Locale, StyleScenes: input.Request.StyleScenes,
			AttachedFiles: input.Request.AttachedFiles, InputVisibility: input.Request.InputVisibility, RegenerateFromTurnID: input.RegenerateFromTurnID,
		})
		if err != nil {
			return AgentRuntimeRecoveryResult{}, err
		}
	}
	task, err := apptask.NewDeferredWithContext(ctx, func(task *apptask.Task) error {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.workspaceTransition || a.workspace != cycle.workspace || a.interactive != cycle.store {
			return ErrAgentContextChanged
		}
		if err := a.registerWorkspaceTaskLocked(task, cycle.workspace, true); err != nil {
			return err
		}
		a.activeInteractiveRun = &interactiveTaskRun{
			task: task,
			info: InteractiveTaskInfo{
				TaskID: task.ID(), ProjectID: options.ProjectID, Workspace: options.Workspace,
				StoryID: options.StoryID, BranchID: options.BranchID, CommandID: input.Request.CommandID,
				Message: input.Request.Message, RegenerateFromTurnID: input.RegenerateFromTurnID, Attachments: input.Request.AttachedFiles,
			},
			recoveryActions: map[string]agentrun.CommandReceipt{},
		}
		return nil
	})
	if err != nil {
		return AgentRuntimeRecoveryResult{}, err
	}
	run, err := control.Resume(ctx, action, a.externalGameFactory(cycle, task.ID()), task.Emit)
	if err != nil {
		rollbackInteractiveAttachTask(a, task, err)
		return AgentRuntimeRecoveryResult{}, err
	}
	if action.Kind == agentexecution.RuntimeRecoveryAbort {
		if err := settleRecoveredAbortedGameInput(ctx, control, cycle.store, options.StoryID, options.BranchID, action); err != nil {
			run.Wait(context.WithoutCancel(ctx))
			rollbackInteractiveAttachTask(a, task, err)
			return AgentRuntimeRecoveryResult{}, err
		}
	}
	a.mu.Lock()
	a.activeInteractiveRun.recoveryActions[agentruntime.RecoveryActionKey(action)] = run.Receipt()
	a.mu.Unlock()
	if err := task.Start(func(ctx context.Context, task *apptask.Task, _ func(agentrun.Event)) {
		defer a.unregisterWorkspaceTask(task)
		run.Wait(ctx)
	}); err != nil {
		task.Abort()
		run.Wait(task.Context())
		rollbackInteractiveAttachTask(a, task, err)
		return AgentRuntimeRecoveryResult{}, err
	}
	return AgentRuntimeRecoveryResult{Task: task, Action: action, Receipt: run.Receipt()}, nil
}

func resumeExistingInteractiveRecovery(ctx context.Context, run *interactiveTaskRun, action agentexecution.RuntimeRecoveryAction) (AgentRuntimeRecoveryResult, error) {
	key := agentruntime.RecoveryActionKey(action)
	if receipt, ok := run.recoveryActions[key]; ok {
		return AgentRuntimeRecoveryResult{Task: run.task, Action: action, Receipt: receipt}, nil
	}
	if run.task.Finished() {
		return AgentRuntimeRecoveryResult{}, fmt.Errorf("%w: recovery display task is already settled", agentexecution.ErrRecoveryActionChanged)
	}
	receipt, err := run.recovery.Resume(ctx, action, run.task.ID(), run.task.Emit)
	if err != nil {
		return AgentRuntimeRecoveryResult{}, err
	}
	run.recoveryActions[key] = receipt
	return AgentRuntimeRecoveryResult{Task: run.task, Action: action, Receipt: receipt}, nil
}

func rollbackInteractiveAttachTask(a *App, task *apptask.Task, err error) {
	task.RejectStart(err)
	a.unregisterWorkspaceTask(task)
	a.mu.Lock()
	if a.activeInteractiveRun != nil && a.activeInteractiveRun.task == task {
		a.activeInteractiveRun = nil
	}
	a.mu.Unlock()
}
