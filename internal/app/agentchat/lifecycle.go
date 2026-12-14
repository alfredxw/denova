package agentchat

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"

	"denova/config"
	chatagent "denova/internal/agents/chat"
	agentcompaction "denova/internal/agents/context/compaction"
	agentstructural "denova/internal/agents/context/structural"
	agentconversation "denova/internal/agents/conversation"
	"denova/internal/agents/conversationconfig"
	agentexecution "denova/internal/agents/execution"
	agentrun "denova/internal/agents/run"
	agentruntime "denova/internal/agents/runtime"
	appagentruntime "denova/internal/app/agentruntime"
	compactionapp "denova/internal/app/compaction"
	conversationapp "denova/internal/app/conversation"
	apptask "denova/internal/app/task"

	publicgoal "github.com/alfredxw/denova/agent/engine/goal"
)

func (s *Service) ConversationConfig(ctx context.Context, binding Binding) (conversationconfig.Snapshot, error) {
	s.admission.Lock()
	defer s.admission.Unlock()
	resolved, project, runtimeCfg, err := s.conversationRuntime(ctx, binding)
	if err != nil {
		return conversationconfig.Snapshot{}, err
	}
	return agentconversation.PreviewSession(project.store, resolved.SessionID, &runtimeCfg, resolved.agentKind)
}

func (s *Service) PatchConversationConfig(ctx context.Context, binding Binding, patch conversationconfig.Patch, baseRevision uint64) (conversationconfig.Snapshot, error) {
	s.admission.Lock()
	defer s.admission.Unlock()
	resolved, project, runtimeCfg, err := s.conversationRuntime(ctx, binding)
	if err != nil {
		return conversationconfig.Snapshot{}, err
	}
	if active := s.activeRun(resolved); active != nil && active.kind == compactionRun && !active.task.Finished() {
		return conversationconfig.Snapshot{}, agentruntime.ErrOperationActive
	}
	if !project.store.Exists(resolved.SessionID) {
		current, err := agentconversation.PreviewSession(project.store, resolved.SessionID, &runtimeCfg, resolved.agentKind)
		if err != nil {
			return conversationconfig.Snapshot{}, err
		}
		if baseRevision != 0 {
			return conversationconfig.Snapshot{}, fmt.Errorf("%w: conversation is not initialized", conversationconfig.ErrRevisionConflict)
		}
		next, err := conversationconfig.Merge(&runtimeCfg, current.Config, patch)
		if err != nil {
			return conversationconfig.Snapshot{}, err
		}
		if patch.Runtime != nil && next.Engine().Kind != config.RuntimeNative {
			_, release, err := s.host.AgentEngines().Acquire(ctx, next.Engine(), runtimeCfg)
			if err != nil {
				return conversationconfig.Snapshot{}, err
			}
			release()
		}
		sess, err := project.store.GetOrCreateWithRuntimeConfig(resolved.SessionID, next)
		if err != nil {
			return conversationconfig.Snapshot{}, err
		}
		created, ok := sess.RuntimeConfig()
		if !ok || !reflect.DeepEqual(created.Config, next) || created.Revision != 1 {
			return conversationconfig.Snapshot{}, fmt.Errorf("%w: conversation was initialized concurrently", conversationconfig.ErrRevisionConflict)
		}
		return created, nil
	}
	sess, current, err := agentconversation.GetOrCreateSession(project.store, resolved.SessionID, &runtimeCfg, resolved.agentKind)
	if err != nil {
		return conversationconfig.Snapshot{}, err
	}
	next, err := conversationconfig.Merge(&runtimeCfg, current.Config, patch)
	if err != nil {
		return conversationconfig.Snapshot{}, err
	}
	if patch.Runtime != nil {
		if err := s.requireIdle(resolved); err != nil {
			return conversationconfig.Snapshot{}, err
		}
		return s.host.AgentEngines().ApplyEngineSelection(ctx, project.executionRuntime, sess, runtimeOptions(resolved, ""), next, baseRevision, runtimeCfg)
	}
	if err := s.host.AgentEngines().RecoverAndReconcile(ctx, runtimeCfg.ProjectID, sess, runtimeCfg.Workspace, runtimeCfg.ProjectStoreDir); err != nil {
		return conversationconfig.Snapshot{}, err
	}
	return sess.SetRuntimeConfig(next, baseRevision)
}

func (s *Service) ConversationGoal(ctx context.Context, binding Binding) (publicgoal.GoalState, bool, error) {
	s.admission.Lock()
	defer s.admission.Unlock()
	resolved, project, runtimeCfg, err := s.conversationRuntime(ctx, binding)
	if err != nil {
		return publicgoal.GoalState{}, false, err
	}
	if !project.store.Exists(resolved.SessionID) {
		return publicgoal.GoalState{}, false, nil
	}
	sel, err := agentconversation.PreviewSession(project.store, resolved.SessionID, &runtimeCfg, resolved.agentKind)
	if err != nil {
		return publicgoal.GoalState{}, false, err
	}
	sess, err := project.store.Get(resolved.SessionID)
	if err != nil {
		return publicgoal.GoalState{}, false, err
	}
	bound, err := s.host.AgentEngines().ConversationSession(project.executionRuntime, runtimeOptions(resolved, ""), sess, sel.Engine())
	if err != nil {
		return publicgoal.GoalState{}, false, err
	}
	return bound.Goal(ctx)
}

func (s *Service) MutateConversationGoal(ctx context.Context, binding Binding, action, objective string, expectedRevision uint64) (publicgoal.GoalState, error) {
	s.admission.Lock()
	defer s.admission.Unlock()
	resolved, project, runtimeCfg, err := s.conversationRuntime(ctx, binding)
	if err != nil {
		return publicgoal.GoalState{}, err
	}
	sel, err := agentconversation.PreviewSession(project.store, resolved.SessionID, &runtimeCfg, resolved.agentKind)
	if err != nil {
		return publicgoal.GoalState{}, err
	}
	sess, _, err := getOrCreateConversation(project, resolved)
	if err != nil {
		return publicgoal.GoalState{}, err
	}
	mutation, err := agentruntime.GoalMutation(action, objective, expectedRevision)
	if err != nil {
		return publicgoal.GoalState{}, err
	}
	bound, err := s.host.AgentEngines().ConversationSession(project.executionRuntime, runtimeOptions(resolved, ""), sess, sel.Engine())
	if err != nil {
		return publicgoal.GoalState{}, err
	}
	return bound.UpdateGoal(ctx, mutation)
}

func IsGoalRevisionConflict(err error) bool { return errors.Is(err, publicgoal.ErrRevisionConflict) }

func (s *Service) conversationRuntime(ctx context.Context, binding Binding) (Binding, *projectRuntime, config.Config, error) {
	resolved, err := s.ResolveBinding(binding)
	if err != nil {
		return Binding{}, nil, config.Config{}, err
	}
	project, err := s.projectRuntime(ctx, resolved.ProjectID)
	if err != nil {
		return Binding{}, nil, config.Config{}, err
	}
	runtimeCfg, err := refreshRuntimeConfig(project)
	if err != nil {
		return Binding{}, nil, config.Config{}, err
	}
	return resolved, project, runtimeCfg, nil
}

func (s *Service) CompactContext(ctx context.Context, binding Binding, commandID string) (agentcompaction.Result, error) {
	res, active, err := runCompactionOp(s, ctx, binding, "agent-chat-compact", commandID, "AgentChat context compaction panicked", func(opCtx context.Context, exec conversationapp.Execution, active *run) (agentcompaction.Result, error) {
		return exec.Compact(opCtx, active.commandID, runtimeOptions(active.binding, active.task.ID()))
	})
	if active != nil {
		level := slog.LevelInfo
		if err != nil && !errors.Is(err, context.Canceled) {
			level = slog.LevelError
		}
		slog.Log(ctx, level, "AgentChat context compaction finished",
			"project_id", active.binding.ProjectID, "session_id", active.binding.SessionID,
			"command_id", active.commandID, "task_id", active.task.ID(), "triggered", res.Triggered, "error", err)
	}
	return res, err
}

func (s *Service) RemoveContextCompaction(ctx context.Context, binding Binding, commandID string) (bool, error) {
	removed, _, err := runCompactionOp(s, ctx, binding, "agent-chat-remove-compaction", commandID, "AgentChat context compaction removal panicked", func(opCtx context.Context, exec conversationapp.Execution, active *run) (bool, error) {
		return exec.RemoveCompaction(opCtx, active.commandID, runtimeOptions(active.binding, active.task.ID()))
	})
	return removed, err
}

func runCompactionOp[T any](s *Service, ctx context.Context, binding Binding, prefix, commandID, panicMsg string, fn func(context.Context, conversationapp.Execution, *run) (T, error)) (T, *run, error) {
	var zero T
	active, err := s.admitCompaction(ctx, binding, prefix, commandID)
	if err != nil {
		return zero, nil, err
	}
	ctx, release := apptask.AcceptanceContext(ctx, active.task)
	defer release()
	var out T
	var opErr error
	if err := active.task.Start(func(_ context.Context, _ *apptask.Task, emit func(agentrun.Event)) {
		defer s.releaseActiveRun(active)
		exec, buildErr := s.buildExecutionForRun(ctx, active)
		if buildErr != nil {
			opErr = buildErr
		} else {
			out, opErr = fn(ctx, exec, active)
		}
		switch {
		case opErr == nil:
			emit(agentrun.Event{Type: "done"})
		case errors.Is(opErr, context.Canceled):
			emit(agentrun.Event{Type: "aborted"})
		default:
			emit(agentrun.Event{Type: "error", Data: map[string]any{"message": opErr.Error(), "error_key": "agentRuntime.operationFailed"}})
		}
	}); err != nil {
		active.task.RejectStart(err)
		s.releaseActiveRun(active)
		return zero, nil, err
	}
	<-active.task.Done()
	if opErr == nil && active.task.Status() == apptask.Failed {
		opErr = errors.New(panicMsg)
	}
	return out, active, opErr
}

func (s *Service) admitCompaction(ctx context.Context, binding Binding, actionPrefix, commandID string) (*run, error) {
	s.admission.Lock()
	defer s.admission.Unlock()
	binding, err := s.ResolveBinding(binding)
	if err != nil {
		return nil, err
	}
	if err := s.requireIdle(binding); err != nil {
		return nil, err
	}
	project, err := s.projectRuntime(ctx, binding.ProjectID)
	if err != nil {
		return nil, err
	}
	sess, err := project.store.Get(binding.SessionID)
	if err != nil {
		return nil, err
	}
	commandID, err = compactionapp.ResolveCommandID(commandID, agentstructural.CommandID(actionPrefix, binding.ProjectID, binding.SessionID, fmt.Sprint(sess.ContextCursor().Revision)))
	if err != nil {
		return nil, err
	}
	active := &run{kind: compactionRun, binding: binding, commandID: commandID, runtime: project.conversation(sess)}
	_, err = apptask.NewDeferredWithContext(ctx, func(tsk *apptask.Task) error {
		active.task = tsk
		return s.installActiveRun(active)
	})
	return active, err
}

func (s *Service) buildExecutionForRun(ctx context.Context, active *run) (conversationapp.Execution, error) {
	runtime, _, err := conversationapp.Prepare(ctx, active.runtime, chatagent.ChatRequest{})
	if err != nil {
		return conversationapp.Execution{}, err
	}
	host, err := s.host.ProjectAgentHostCapabilities(ctx, runtime.ProjectType, &runtime.Config, runtime.AgentKind)
	if err != nil {
		return conversationapp.Execution{}, err
	}
	return conversationapp.BuildExecution(ctx, runtime, host, s.host.AgentEngines(), "")
}

func (s *Service) Recover(ctx context.Context, binding Binding, request appagentruntime.RecoveryRequest) (appagentruntime.RecoveryResult, error) {
	s.admission.Lock()
	defer s.admission.Unlock()
	binding, err := s.ResolveBinding(binding)
	if err != nil {
		return appagentruntime.RecoveryResult{}, err
	}
	if existing := s.activeRun(binding); existing != nil && existing.task != nil {
		if receipt, ok := existing.recoveryActions[agentruntime.RecoveryActionKey(request.Action)]; ok {
			return appagentruntime.RecoveryResult{Task: existing.task, Action: request.Action, Receipt: receipt}, nil
		}
		if existing.recovery == nil {
			if !existing.task.Finished() {
				return appagentruntime.RecoveryResult{}, agentruntime.ErrOperationActive
			}
		} else {
			return s.resumeExistingRecovery(ctx, existing, request.Action)
		}
	}
	project, err := s.projectRuntime(ctx, binding.ProjectID)
	if err != nil {
		return appagentruntime.RecoveryResult{}, err
	}
	sess, err := project.store.Get(binding.SessionID)
	if err != nil {
		return appagentruntime.RecoveryResult{}, err
	}
	if control, selected, err := s.externalController(ctx, binding); selected || err != nil {
		if err != nil {
			return appagentruntime.RecoveryResult{}, err
		}
		return s.recoverExternal(ctx, binding, control, request.Action)
	}
	recovery, err := project.executionRuntime.OpenRecoveryObservation(ctx, runtimeOptions(binding, ""))
	if err != nil {
		return appagentruntime.RecoveryResult{}, err
	}
	if err := agentruntime.ValidateRecoveryAction(recovery.InitialStatus(), request.Action); err != nil {
		recovery.Close()
		return appagentruntime.RecoveryResult{}, err
	}
	active := &run{binding: binding, runtime: project.conversation(sess), recovery: recovery, recoveryActions: make(map[string]agentrun.CommandReceipt)}
	tsk, err := apptask.NewDeferredWithContext(ctx, func(t *apptask.Task) error { active.task = t; return s.installActiveRun(active) })
	if err != nil {
		recovery.Close()
		return appagentruntime.RecoveryResult{}, err
	}
	receipt, err := recovery.Resume(ctx, request.Action, tsk.ID(), tsk.Emit)
	if err != nil {
		recovery.Close()
		tsk.RejectStart(err)
		s.releaseActiveRun(active)
		return appagentruntime.RecoveryResult{}, err
	}
	active.recoveryActions[agentruntime.RecoveryActionKey(request.Action)] = receipt
	active.commandID = runtimeCommandID(recovery.InitialStatus())
	if err := tsk.Start(func(taskCtx context.Context, task *apptask.Task, emit func(agentrun.Event)) {
		defer s.releaseActiveRun(active)
		defer recovery.Close()
		outcome := recovery.Wait(taskCtx, emit)
		slog.InfoContext(taskCtx, fmt.Sprintf("[app/agentchat] recovery settled task_id=%s project_id=%s workspace=%q session_id=%s action=%s outcome=%s",
			task.ID(), binding.ProjectID, binding.Workspace, binding.SessionID, request.Action.Kind, outcome.Status))
	}); err != nil {
		recovery.Close()
		tsk.RejectStart(err)
		s.releaseActiveRun(active)
		return appagentruntime.RecoveryResult{}, err
	}
	return appagentruntime.RecoveryResult{Task: tsk, Action: request.Action, Receipt: receipt}, nil
}

func (s *Service) recoverExternal(ctx context.Context, binding Binding, control *agentruntime.ExternalController, action agentexecution.RuntimeRecoveryAction) (appagentruntime.RecoveryResult, error) {
	input, err := control.RecoveryInput(ctx)
	if err != nil {
		return appagentruntime.RecoveryResult{}, err
	}
	project, err := s.projectRuntime(ctx, binding.ProjectID)
	if err != nil {
		return appagentruntime.RecoveryResult{}, err
	}
	sess, err := project.store.Get(binding.SessionID)
	if err != nil {
		return appagentruntime.RecoveryResult{}, err
	}
	runtime, request, err := conversationapp.Prepare(ctx, project.conversation(sess), input.Request)
	if err != nil {
		return appagentruntime.RecoveryResult{}, err
	}
	host, err := s.host.ProjectAgentHostCapabilities(ctx, runtime.ProjectType, &runtime.Config, runtime.AgentKind)
	if err != nil {
		return appagentruntime.RecoveryResult{}, err
	}
	executor, err := conversationapp.BuildExecution(ctx, runtime, host, s.host.AgentEngines(), "")
	if err != nil {
		return appagentruntime.RecoveryResult{}, err
	}
	active := &run{binding: binding, runtime: runtime, commandID: request.CommandID, recoveryActions: map[string]agentrun.CommandReceipt{}}
	tsk, err := apptask.NewDeferredWithContext(ctx, func(t *apptask.Task) error { active.task = t; return s.installActiveRun(active) })
	if err != nil {
		return appagentruntime.RecoveryResult{}, err
	}
	if action.Kind == agentexecution.RuntimeRecoveryAbort {
		err = s.host.AgentEngines().Operations.SettleAborted(ctx, binding.ProjectID, sess, runtime.Workspace, runtime.ProjectStore)
	}
	var resumed *agentruntime.ExternalRun
	if err == nil {
		resumed, err = control.Resume(ctx, action, executor.ExternalFactory(request, conversationapp.ProjectConversation(runtime, request), runtimeOptions(binding, tsk.ID())), tsk.Emit)
	}
	if err != nil {
		tsk.RejectStart(err)
		s.releaseActiveRun(active)
		return appagentruntime.RecoveryResult{}, err
	}
	active.recoveryActions[agentruntime.RecoveryActionKey(action)] = resumed.Receipt()
	if err := tsk.Start(func(ctx context.Context, _ *apptask.Task, _ func(agentrun.Event)) {
		defer s.releaseActiveRun(active)
		resumed.Wait(ctx)
	}); err != nil {
		tsk.Abort()
		resumed.Wait(tsk.Context())
		tsk.RejectStart(err)
		s.releaseActiveRun(active)
		return appagentruntime.RecoveryResult{}, err
	}
	return appagentruntime.RecoveryResult{Task: tsk, Action: action, Receipt: resumed.Receipt()}, nil
}

func (s *Service) resumeExistingRecovery(ctx context.Context, active *run, action agentexecution.RuntimeRecoveryAction) (appagentruntime.RecoveryResult, error) {
	if active == nil || active.task == nil || active.recovery == nil {
		return appagentruntime.RecoveryResult{}, appagentruntime.ErrNoActiveOperation
	}
	key := agentruntime.RecoveryActionKey(action)
	if receipt, ok := active.recoveryActions[key]; ok {
		return appagentruntime.RecoveryResult{Task: active.task, Action: action, Receipt: receipt}, nil
	}
	if active.task.Finished() {
		return appagentruntime.RecoveryResult{}, fmt.Errorf("%w: AgentChat recovery display task is settled", agentexecution.ErrRecoveryActionChanged)
	}
	receipt, err := active.recovery.Resume(ctx, action, active.task.ID(), active.task.Emit)
	if err != nil {
		return appagentruntime.RecoveryResult{}, err
	}
	active.recoveryActions[key] = receipt
	return appagentruntime.RecoveryResult{Task: active.task, Action: action, Receipt: receipt}, nil
}

func runtimeCommandID(runtime agentrun.RuntimeStatus) string {
	if runtime.ActiveCommandID != "" {
		return string(runtime.ActiveCommandID)
	}
	if runtime.LastOperation != nil {
		return string(runtime.LastOperation.CommandID)
	}
	return ""
}

func (s *Service) PrepareCycle(ctx context.Context, request agentexecution.CycleRestoreRequest, binding agentrun.RuntimeBinding) (agentexecution.Cycle, error) {
	scope, err := s.ResolveBinding(Binding{
		ProjectID: strings.TrimSpace(binding.ProjectID), Workspace: strings.TrimSpace(binding.Workspace), SessionID: strings.TrimSpace(binding.SessionID),
	})
	if err != nil {
		return agentexecution.Cycle{}, err
	}
	active := s.activeRun(scope)
	requestedTaskID := strings.TrimSpace(request.Options.TaskID)
	if requestedTaskID != "" {
		if active == nil || active.task == nil || active.task.Finished() {
			return agentexecution.Cycle{}, agentexecution.ErrCyclePreparationUnavailable
		}
		if active.task.ID() != requestedTaskID {
			return agentexecution.Cycle{}, appagentruntime.ErrContextChanged
		}
	}
	target := active
	if target == nil || target.task == nil || target.task.Finished() {
		project, err := s.projectRuntime(ctx, scope.ProjectID)
		if err != nil {
			return agentexecution.Cycle{}, err
		}
		sess, err := project.store.Get(scope.SessionID)
		if err != nil {
			return agentexecution.Cycle{}, err
		}
		target = &run{binding: scope, runtime: project.conversation(sess)}
	}
	cycle, err := s.prepareCommandExecution(ctx, target, request.Request)
	if err != nil {
		return agentexecution.Cycle{}, err
	}
	if requestedTaskID != "" && (s.activeRun(scope) != active || active.task.Finished()) {
		return agentexecution.Cycle{}, appagentruntime.ErrContextChanged
	}
	if cycle.Options.Mode != RuntimeMode || cycle.Options.ProjectID != scope.ProjectID || cycle.Options.Workspace != scope.Workspace || cycle.Options.SessionID != scope.SessionID {
		return agentexecution.Cycle{}, fmt.Errorf("%w: prepared AgentChat runtime does not match durable binding", agentexecution.ErrCyclePreparationUnavailable)
	}
	return cycle, nil
}
