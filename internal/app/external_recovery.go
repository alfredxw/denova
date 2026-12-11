package app

import (
	"context"

	agentexecution "denova/internal/agents/execution"
	agentrun "denova/internal/agents/run"
	agentruntime "denova/internal/agents/runtime"
	interactiveapp "denova/internal/app/interactive"
	apptask "denova/internal/app/task"
)

func (s *InteractiveAppService) recoverExternal(ctx context.Context, control *agentruntime.ExternalController, options agentrun.Options, action agentexecution.RuntimeRecoveryAction) (AgentRuntimeRecoveryResult, error) {
	input, err := control.RecoveryInput(ctx)
	if err != nil {
		return AgentRuntimeRecoveryResult{}, err
	}
	pending, err := interactiveapp.ExternalTurnInterruption(s.store(), options.StoryID, options.BranchID)
	if err != nil {
		return AgentRuntimeRecoveryResult{}, err
	}
	resumeID := ""
	if pending != nil {
		resumeID = pending.ID
	}
	var cycle *interactiveAgentCycle
	if action.Kind == agentexecution.RuntimeRecoveryAbort {
		// Abort is a bookkeeping operation. A missing or disconnected model
		// must not prevent users from settling the interrupted Game turn.
		a := s.app
		a.mu.RLock()
		cycle = &interactiveAgentCycle{store: a.interactive, workspace: a.workspace, storyID: options.StoryID, branchID: options.BranchID}
		a.mu.RUnlock()
	} else {
		cycle, err = s.prepareInteractiveAgentCycle(ctx, interactiveAgentCycleRequest{CommandID: input.Request.CommandID, ResumeInterruptionID: resumeID, StoryID: options.StoryID, BranchID: options.BranchID, Message: input.Request.Message, Locale: input.Request.Locale, StyleScenes: input.Request.StyleScenes, AttachedFiles: input.Request.AttachedFiles, InputVisibility: input.Request.InputVisibility, RegenerateFromTurnID: input.RegenerateFromTurnID})
		if err != nil {
			return AgentRuntimeRecoveryResult{}, err
		}
	}
	a := s.app
	task, err := apptask.NewDeferredWithContext(ctx, func(task *apptask.Task) error {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.workspaceTransition || a.workspace != cycle.workspace || a.interactive != cycle.store {
			return ErrAgentContextChanged
		}
		if err := a.registerWorkspaceTaskLocked(task, cycle.workspace, true); err != nil {
			return err
		}
		a.activeInteractiveRun = &interactiveTaskRun{task: task, info: InteractiveTaskInfo{TaskID: task.ID(), ProjectID: options.ProjectID, Workspace: options.Workspace, StoryID: options.StoryID, BranchID: options.BranchID, CommandID: input.Request.CommandID, Message: input.Request.Message, RegenerateFromTurnID: input.RegenerateFromTurnID, Attachments: input.Request.AttachedFiles}, recoveryActions: map[string]agentrun.CommandReceipt{}}
		return nil
	})
	if err != nil {
		return AgentRuntimeRecoveryResult{}, err
	}
	// Validate and settle the runtime first. If its recovery revision changed,
	// the canonical story must remain resumable rather than being discarded.
	run, err := control.Resume(ctx, action, s.externalGameFactory(cycle, task.ID()), task.Emit)
	if err != nil {
		rollbackInteractiveAttachTask(a, task, err)
		return AgentRuntimeRecoveryResult{}, err
	}
	if action.Kind == agentexecution.RuntimeRecoveryAbort {
		if err := settleRecoveredAbortedGameInput(ctx, control, cycle.store, options.StoryID, options.BranchID, action); err != nil {
			// Resume installed a controller run; retire it even on filesystem
			// failure so the next recovery request can reconcile the journal.
			run.Wait(context.WithoutCancel(ctx))
			rollbackInteractiveAttachTask(a, task, err)
			return AgentRuntimeRecoveryResult{}, err
		}
	}
	a.mu.Lock()
	a.activeInteractiveRun.recoveryActions[recoveryActionKey(action)] = run.Receipt()
	a.mu.Unlock()
	err = task.Start(func(ctx context.Context, task *apptask.Task, _ func(agentrun.Event)) {
		defer a.unregisterWorkspaceTask(task)
		run.Wait(ctx)
	})
	if err != nil {
		task.Abort()
		run.Wait(task.Context())
		rollbackInteractiveAttachTask(a, task, err)
		return AgentRuntimeRecoveryResult{}, err
	}
	return AgentRuntimeRecoveryResult{Task: task, Action: action, Receipt: run.Receipt()}, nil
}
