package app

import (
	"context"
	agentchat "denova/internal/agents/chat"
	agentconversation "denova/internal/agents/conversation"
	agentexecution "denova/internal/agents/execution"
	conversationapp "denova/internal/app/conversation"
	apptask "denova/internal/app/task"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"denova/config"
	"denova/internal/agents/prompts"
	agentrun "denova/internal/agents/run"
	agenttool "denova/internal/agents/tool"
	"denova/internal/analytics"
	appagentruntime "denova/internal/app/agentruntime"
	"denova/internal/book"
)

func (a *App) StartTask(ctx context.Context, req agentchat.ChatRequest) *apptask.Task {
	return a.chat().StartTask(ctx, req)
}

func (s *ChatAppService) StartTask(ctx context.Context, req agentchat.ChatRequest) *apptask.Task {
	task, err := s.StartTaskWithError(ctx, req)
	if err != nil {
		slog.ErrorContext(ctx, fmt.Sprintf("[agent-task] Failed to prepare Agent runtime err=%v", err))
		return nil
	}
	return task
}

// StartTaskWithError preserves preparation failures so HTTP callers can
// distinguish invalid review references from a missing workspace.
func (a *App) StartTaskWithError(ctx context.Context, req agentchat.ChatRequest) (*apptask.Task, error) {
	return a.chat().StartTaskWithError(ctx, req)
}

func (s *ChatAppService) StartTaskWithError(ctx context.Context, req agentchat.ChatRequest) (*apptask.Task, error) {
	return s.startTaskWithError(ctx, "", req)
}

// StartTaskForSessionWithError binds a new Writing turn to the exact Session
// displayed by the caller. The admission lock makes this check atomic with
// create, switch, and delete operations.
func (a *App) StartTaskForSessionWithError(ctx context.Context, sessionID string, req agentchat.ChatRequest) (*apptask.Task, error) {
	return a.chat().StartTaskForSessionWithError(ctx, sessionID, req)
}

func (s *ChatAppService) StartTaskForSessionWithError(ctx context.Context, sessionID string, req agentchat.ChatRequest) (*apptask.Task, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, ErrInvalidAgentBinding
	}
	return s.startTaskWithError(ctx, sessionID, req)
}

func (s *ChatAppService) startTaskWithError(ctx context.Context, expectedSessionID string, req agentchat.ChatRequest) (*apptask.Task, error) {
	s.admission.Lock()
	defer s.admission.Unlock()
	req.CommandID = strings.TrimSpace(req.CommandID)
	if req.CommandID == "" {
		return nil, ErrAgentCommandIDRequired
	}
	if err := agentrun.ValidateCommandID(req.CommandID); err != nil {
		return nil, err
	}
	req = agentchat.CaptureChatRequestCallerInput(req)
	requestFingerprint := agentexecution.RequestSemanticFingerprint(req)
	a := s.app
	a.mu.RLock()
	workspace := a.workspace
	sessionID := ""
	if a.session != nil {
		sessionID = a.session.ID
	}
	a.mu.RUnlock()
	if expectedSessionID != "" && sessionID != expectedSessionID {
		return nil, ErrAgentContextChanged
	}
	if workspace == "" || sessionID == "" {
		return nil, ErrNoWorkspace
	}
	if replay, ok, err := s.starts.Replay(agentStartIdentity(req.CommandID, workspace, sessionID, requestFingerprint)); err != nil {
		return nil, err
	} else if ok {
		return replay, nil
	}
	a.mu.RLock()
	activeBeforeStart := activeWritingTaskLocked(a)
	a.mu.RUnlock()
	if activeBeforeStart != nil && !activeBeforeStart.Finished() {
		return nil, ErrAgentOperationActive
	}
	operation, err := a.acquireWorkspaceOperation(ctx, workspace, true)
	if err != nil {
		return nil, err
	}
	defer operation.Release()
	ctx = operation.Context()
	runtime, req, err := s.prepareIDEChatRuntime(ctx, req)
	if err != nil {
		return nil, err
	}
	if _, err := agentchat.ResolveRequestedInterruption(req, runtime.sess.PendingInterruption()); err != nil {
		return nil, err
	}
	a.mu.RLock()
	transitioning := a.workspaceTransition
	contextChanged := a.workspace != runtime.workspace || a.session != runtime.sess
	operationActive := a.activeTask != nil && !a.activeTask.Finished()
	a.mu.RUnlock()
	if transitioning {
		return nil, ErrWorkspaceTransition
	}
	if contextChanged {
		return nil, ErrAgentContextChanged
	}
	if operationActive {
		return nil, ErrAgentOperationActive
	}

	agentHost, err := a.AgentHostCapabilities(ctx, &runtime.cfg, agentrun.AgentKindIDE)
	if err != nil {
		return nil, err
	}
	executor, err := conversationapp.BuildExecution(ctx, sharedConversationRuntime(runtime), agentHost, a.AgentEngines(), "")
	if err != nil {
		slog.ErrorContext(ctx, fmt.Sprintf("[agent-task] failed to refresh Agent runtime workspace=%s err=%v", runtime.workspace, err))
		return nil, err
	}
	systemPrompt := executor.Composition
	runtimeContexts := prompts.IDEWorkspaceRuntimeContextsForContext(runtime.state, req.IDEContext)
	conversation := agentconversation.NewSessionConversationForAgentWithRuntimeContexts(
		runtime.sess,
		&runtime.cfg,
		config.AgentKindIDE,
		runtimeContexts.StableTitle,
		runtimeContexts.Stable,
		runtimeContexts.DynamicTitle,
		runtimeContexts.Dynamic,
	).WithInputVisibility(req.InputVisibility).WithInputDisplayContent(req.DisplayMessage)
	var verifiedMutations []agenttool.Mutation
	var postRunVerification agenttool.Verification
	mutationCallback := a.verifiedWorkspaceMutationCallback(
		"ide_agent_post_run",
		runtime.versionService,
		versionAutoSettingsForConfig(&runtime.cfg),
	)
	var accepted *conversationapp.Operation
	var cpHandle *book.TurnCheckpointHandle
	var deferredDoneMu sync.Mutex
	var deferredDone *agentrun.Event
	runAccepted := func(ctx context.Context, task *apptask.Task, emit func(agentrun.Event)) {
		defer a.unregisterWorkspaceTask(task)
		usageRun := a.Analytics().BeginRun(analytics.Writing, analyticsEngine(runtime.cfg), analytics.User)
		slog.InfoContext(ctx, fmt.Sprintf("[agent-task] run begin id=%s session_id=%s message_len=%d references=%d lore_references=%d style_scenes=%d style_rules=%d selections=%d plan_mode=%v teller_id=%s writing_skill=%s", task.ID(), runtime.sess.ID, len(req.Message), len(req.References), len(req.LoreReferences), len(req.StyleScenes), len(req.StyleRules), len(req.Selections), req.PlanMode, req.TellerID, req.WritingSkill))
		outcome := accepted.Wait(ctx)
		finishAnalyticsRun(usageRun, outcome)
		outputCommitted := accepted.OutputCommitted()
		postSettlementCtx := ctx
		if outputCommitted {
			// A durable domain receipt outlives a late caller cancellation. Keep
			// its required projections and mutation hooks consistent with the
			// committed cycle while the workspace task lease is still held.
			postSettlementCtx = context.WithoutCancel(ctx)
		}
		// The durable runtime owns the canonical precedence rule: once an output
		// receipt is acknowledged, late adapter/display errors cannot roll it back.
		// App projections therefore follow the receipt instead of compensating
		// with a second, potentially divergent outcome-status check.
		cycleCommitted := outputCommitted
		if (cycleCommitted || accepted.IsExternal()) && len(verifiedMutations) > 0 {
			mutationCallback(postSettlementCtx, verifiedMutations, postRunVerification)
		}
		if cpHandle != nil && runtime.versionService != nil {
			touched := make([]string, 0, len(verifiedMutations))
			for _, m := range verifiedMutations {
				if p := strings.TrimSpace(m.Target); p != "" {
					touched = append(touched, p)
				}
			}
			finishCtx := context.WithoutCancel(ctx)
			var entry *book.VersionEntry
			var cpErr error
			if fsSvc, fsErr := workspaceFSService(runtime.workspace, runtime.projectStore); fsErr == nil {
				cpErr = fsSvc.WithReadLock(finishCtx, func() error {
					var err error
					entry, err = runtime.versionService.FinishTurnCheckpoint(finishCtx, *cpHandle, touched)
					return err
				})
			} else {
				entry, cpErr = runtime.versionService.FinishTurnCheckpoint(finishCtx, *cpHandle, touched)
			}
			if cpErr != nil {
				slog.WarnContext(ctx, "[agent-task] finish turn checkpoint failed", "run_id", cpHandle.RunID, "error", cpErr)
			} else if entry != nil && emit != nil {
				projectID := strings.TrimSpace(runtime.projectID)
				if projectID == "" {
					projectID = strings.TrimSpace(runtime.cfg.ProjectID)
				}
				emit(agentrun.Event{Type: "snapshot_updated", Data: map[string]any{
					"project_id": projectID,
					"session_id": runtime.sess.ID,
					"run_id":     entry.RunID,
					"action":     "snapshot_updated",
					"paths":      entry.ChangedPaths,
					"snapshot":   entry,
				}})
			}
		}
		deferredDoneMu.Lock()
		doneEvent := deferredDone
		deferredDone = nil
		deferredDoneMu.Unlock()
		if doneEvent != nil && emit != nil {
			emit(*doneEvent)
		}
		slog.InfoContext(ctx, fmt.Sprintf("[agent-task] run end id=%s session_id=%s status=%s", task.ID(), runtime.sess.ID, task.Status()))
	}

	task, err := apptask.NewDeferredWithContext(ctx, func(task *apptask.Task) error {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.workspaceTransition {
			return ErrWorkspaceTransition
		}
		if a.workspace != runtime.workspace || a.session != runtime.sess {
			return ErrAgentContextChanged
		}
		if a.activeTask != nil && !a.activeTask.Finished() {
			return ErrAgentOperationActive
		}
		if err := a.registerWorkspaceTaskLocked(task, runtime.workspace, true); err != nil {
			return err
		}
		a.activeTask = task
		a.activeWritingRun = &writingTaskRun{task: task, runtime: runtime}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if runtime.versionService != nil && strings.TrimSpace(task.ID()) != "" {
		var h book.TurnCheckpointHandle
		var cpErr error
		if fsSvc, fsErr := workspaceFSService(runtime.workspace, runtime.projectStore); fsErr == nil {
			cpErr = fsSvc.WithReadLock(ctx, func() error {
				var err error
				h, err = runtime.versionService.BeginTurnCheckpoint(ctx, task.ID(), runtime.sess.ID)
				return err
			})
		} else {
			h, cpErr = runtime.versionService.BeginTurnCheckpoint(ctx, task.ID(), runtime.sess.ID)
		}
		if cpErr != nil {
			slog.WarnContext(ctx, "[agent-task] begin turn checkpoint failed", "run_id", task.ID(), "error", cpErr)
		} else {
			cpHandle = &h
		}
	}
	acceptCtx, releaseAcceptance := apptask.AcceptanceContext(ctx, task)
	startOptions := runtime.agentOptions(task.ID())
	startOptions.IdleTimeout = appagentruntime.IdleTimeout(runtime.cfg)
	startOptions.ToolResultMaxBytes = appagentruntime.ToolResultMaxBytes(runtime.cfg)
	startOptions.SystemPromptLog = systemPrompt
	startOptions.OnMutationsVerified = func(_ context.Context, mutations []agenttool.Mutation, verification agenttool.Verification) {
		verifiedMutations = append([]agenttool.Mutation(nil), mutations...)
		postRunVerification = verification
	}
	startOptions = s.bindReviewFeedbackInputCommit(startOptions, runtime, req)
	streamEmit := task.Emit
	if cpHandle != nil && runtime.versionService != nil {
		streamEmit = func(ev agentrun.Event) {
			if ev.Type == "done" {
				copied := ev
				deferredDoneMu.Lock()
				deferredDone = &copied
				deferredDoneMu.Unlock()
				return
			}
			task.Emit(ev)
		}
	}
	accepted, err = executor.Start(acceptCtx, req, conversation, startOptions, streamEmit)
	releaseAcceptance()
	if err != nil {
		task.RejectStart(err)
		a.unregisterWorkspaceTask(task)
		a.mu.Lock()
		if a.activeTask == task {
			a.activeTask = nil
		}
		if a.activeWritingRun != nil && a.activeWritingRun.task == task {
			a.activeWritingRun = nil
		}
		a.mu.Unlock()
		return nil, err
	}
	if cpHandle != nil {
		// Align the turn checkpoint identity with the durable operation/run ID
		// attached to timeline messages so change summary cards bind to the turn.
		if opID := strings.TrimSpace(string(accepted.Receipt().OperationID)); opID != "" {
			cpHandle.RunID = opID
		}
	}
	if err := task.Start(runAccepted); err != nil {
		task.Abort()
		_ = accepted.Wait(task.Context())
		task.Finish()
		a.unregisterWorkspaceTask(task)
		a.mu.Lock()
		if a.activeTask == task {
			a.activeTask = nil
		}
		if a.activeWritingRun != nil && a.activeWritingRun.task == task {
			a.activeWritingRun = nil
		}
		a.mu.Unlock()
		return nil, err
	}
	if err := s.starts.Remember(agentStartRecord(
		req.CommandID, runtime.workspace, runtime.sess.ID, requestFingerprint, task,
	)); err != nil {
		// The command is already durable at this point. Keep the original Task
		// alive and surface the registry invariant instead of starting another.
		return nil, err
	}

	return task, nil
}
