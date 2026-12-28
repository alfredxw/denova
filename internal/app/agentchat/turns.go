package agentchat

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"

	"denova/config"
	agents "denova/internal/agents"
	chatagent "denova/internal/agents/chat"
	agentcompaction "denova/internal/agents/context/compaction"
	agentstructural "denova/internal/agents/context/structural"
	agentconversation "denova/internal/agents/conversation"
	"denova/internal/agents/conversationconfig"
	agentdelegation "denova/internal/agents/delegation"
	agentexecution "denova/internal/agents/execution"
	"denova/internal/agents/prompts"
	agentrun "denova/internal/agents/run"
	agentruntime "denova/internal/agents/runtime"
	"denova/internal/agents/session"
	agenttool "denova/internal/agents/tool"
	"denova/internal/analytics"
	appagentruntime "denova/internal/app/agentruntime"
	compactionapp "denova/internal/app/compaction"
	conversationapp "denova/internal/app/conversation"
	apptask "denova/internal/app/task"
	"denova/internal/book"
	workspacefs "denova/internal/workspace/fs"

	"github.com/alfredxw/denova/agent"
	publicgoal "github.com/alfredxw/denova/agent/engine/goal"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

func (s *Service) StartTask(ctx context.Context, binding Binding, request chatagent.ChatRequest) (*apptask.Task, error) {
	turn, err := s.AcceptTurn(ctx, TurnRequest{Binding: binding, ChatRequest: request})
	if err != nil {
		return nil, err
	}
	if !turn.Replayed() {
		if err := turn.Start(); err != nil {
			return nil, err
		}
	}
	return turn.Task(), nil
}

// AcceptedTurn is one project-Agent command that crossed durable admission.
type AcceptedTurn struct {
	service           *Service
	active            *run
	accepted          *conversationapp.Operation
	task              *apptask.Task
	runtime           conversationapp.Runtime
	conversation      *agentconversation.SessionConversation
	replayed          bool
	receipt           agentrun.CommandReceipt
	usageOnce         sync.Once
	usageRun          analytics.Run
	checkpointHandle  *book.TurnCheckpointHandle
	emit              func(agentrun.Event)
	mutationMu        sync.Mutex
	verifiedMutations []agenttool.Mutation
	verification      agenttool.Verification
	deferredDone      *agentrun.Event
}

func (t *AcceptedTurn) Task() *apptask.Task {
	if t == nil {
		return nil
	}
	return t.task
}

func (t *AcceptedTurn) Receipt() agentrun.CommandReceipt {
	if t == nil {
		return agentrun.CommandReceipt{}
	}
	if t.accepted != nil {
		return t.accepted.Receipt()
	}
	return t.receipt
}

func (t *AcceptedTurn) Replayed() bool { return t != nil && t.replayed }

func (t *AcceptedTurn) Start() error {
	if t == nil || t.task == nil {
		return fmt.Errorf("accepted AgentChat turn is unavailable")
	}
	if t.replayed {
		return nil
	}
	if err := t.task.Start(func(ctx context.Context, _ *apptask.Task, _ func(agentrun.Event)) { t.Wait(ctx) }); err != nil {
		t.task.Abort()
		t.Wait(t.task.Context())
		t.task.Finish()
		return err
	}
	return nil
}

var outcomeAnalyticsResult = map[agentrun.OutcomeStatus]analytics.Result{
	agentrun.OutcomeCompleted: analytics.Success, agentrun.OutcomeAborted: analytics.Cancelled,
	agentrun.OutcomeSuspended: analytics.Suspended, agentrun.OutcomePreempted: analytics.Preempted,
}

func (t *AcceptedTurn) Wait(ctx context.Context) agentrun.Outcome {
	if t == nil || t.accepted == nil || t.active == nil {
		err := fmt.Errorf("accepted AgentChat turn is unavailable")
		return agentrun.NewOutcome(agentrun.OutcomeFailed, err, err.Error(), "", "")
	}
	defer t.service.releaseActiveRun(t.active)
	t.usageOnce.Do(func() {
		if t.service.host != nil {
			t.usageRun = t.service.host.BeginUsageRun(t.runtime.Config, t.active.policy.Origin)
		}
	})
	binding := t.active.binding
	slog.InfoContext(ctx, fmt.Sprintf("[app/agentchat] run begin task_id=%s project_id=%s workspace=%q session_id=%s message_len=%d origin=%s",
		t.task.ID(), binding.ProjectID, binding.Workspace, binding.SessionID, len(t.active.request.Message), t.active.policy.Origin))
	outcome := t.accepted.Wait(ctx)
	if outcome.Status == agentrun.OutcomeFailed {
		t.usageRun.Fail(outcome.Error)
	} else if res, ok := outcomeAnalyticsResult[outcome.Status]; ok {
		t.usageRun.Finish(res)
	} else {
		slog.ErrorContext(ctx, "analytics_outcome_unknown", "status", outcome.Status)
	}
	outputCommitted := t.accepted.OutputCommitted()
	postCtx := ctx
	if outputCommitted {
		postCtx = context.WithoutCancel(ctx)
	}
	t.mutationMu.Lock()
	mutations, verification, doneEvent := slices.Clone(t.verifiedMutations), t.verification, t.deferredDone
	t.deferredDone = nil
	t.mutationMu.Unlock()
	if (outputCommitted || t.accepted.IsExternal()) && len(mutations) > 0 && t.service.host != nil {
		t.service.host.OnVerifiedMutations(postCtx, "agent_chat_post_run", t.runtime.Config, mutations, verification)
	}
	if t.checkpointHandle != nil {
		verSvc := t.runtime.VersionService
		if t.service != nil && t.service.host != nil {
			if resolved, err := t.service.host.ProjectVersionService(binding.ProjectID); err == nil {
				verSvc = resolved
			} else {
				slog.WarnContext(ctx, "[app/agentchat] resolve shared Project version service for finish checkpoint failed", "project_id", binding.ProjectID, "run_id", t.checkpointHandle.RunID, "error", err)
				verSvc = nil
			}
		}
		if verSvc != nil {
			touched := make([]string, 0, len(mutations))
			for _, m := range mutations {
				if p := strings.TrimSpace(m.Target); p != "" {
					touched = append(touched, p)
				}
			}
			finishCtx := context.WithoutCancel(ctx)
			if entry, cpErr := withOptionalReadLock(finishCtx, t.runtime.Workspace, t.runtime.ProjectStore, func() (*book.VersionEntry, error) {
				return verSvc.FinishTurnCheckpoint(finishCtx, *t.checkpointHandle, touched)
			}); cpErr != nil {
				slog.WarnContext(ctx, "[app/agentchat] finish turn checkpoint failed", "project_id", binding.ProjectID, "run_id", t.checkpointHandle.RunID, "error", cpErr)
			} else if entry != nil && t.emit != nil {
				t.emit(agentrun.Event{Type: "snapshot_updated", Data: map[string]any{
					"project_id": binding.ProjectID, "session_id": binding.SessionID, "run_id": entry.RunID,
					"action": "snapshot_updated", "paths": entry.ChangedPaths, "snapshot": entry,
				}})
			}
		}
	}
	if doneEvent != nil && t.emit != nil {
		t.emit(*doneEvent)
	}
	slog.InfoContext(ctx, fmt.Sprintf("[app/agentchat] run end task_id=%s project_id=%s workspace=%q session_id=%s status=%s origin=%s",
		t.task.ID(), binding.ProjectID, binding.Workspace, binding.SessionID, t.task.Status(), t.active.policy.Origin))
	return outcome
}

func (s *Service) AcceptTurn(ctx context.Context, input TurnRequest) (*AcceptedTurn, error) {
	s.admission.Lock()
	defer s.admission.Unlock()

	binding, err := s.ResolveBinding(input.Binding)
	if err != nil {
		return nil, err
	}
	request := input.ChatRequest
	if request.CommandID = strings.TrimSpace(request.CommandID); request.CommandID == "" {
		return nil, apptask.ErrCommandIDRequired
	}
	if err := agentrun.ValidateCommandID(request.CommandID); err != nil {
		return nil, err
	}
	request = chatagent.CaptureChatRequestCallerInput(request)
	identity := apptask.StartIdentity{CommandID: request.CommandID, Scope: binding.ProjectID, SessionID: binding.SessionID, Fingerprint: agentexecution.RequestSemanticFingerprint(request)}
	if replay, ok, err := s.starts.Replay(identity); err != nil {
		return nil, err
	} else if ok {
		return s.replayedTurn(ctx, binding, request.CommandID, input.Task, replay)
	}
	if s.activeRun(binding).running() {
		return nil, agentruntime.ErrOperationActive
	}
	project, err := s.projectRuntime(ctx, binding.ProjectID)
	if err != nil {
		return nil, fmt.Errorf("resolve AgentChat Project runtime: %w", err)
	}
	var sess *session.Session
	created := !project.store.Exists(binding.SessionID)
	if created && input.Policy.Origin != "" {
		var runtimeCfg config.Config
		if runtimeCfg, err = refreshRuntimeConfig(project); err == nil {
			seed := conversationconfig.LegacyDefault(&runtimeCfg, binding.agentKind)
			if err = conversationconfig.Validate(&runtimeCfg, seed, binding.agentKind); err == nil {
				sess, err = project.store.GetOrCreateWithRuntimeConfig(binding.SessionID, seed)
			}
		}
	} else {
		sess, created, err = getOrCreateConversation(project, binding)
	}
	if err != nil {
		return nil, fmt.Errorf("open AgentChat conversation: %w", err)
	}
	if title := strings.TrimSpace(input.Policy.SessionTitle); created && title != "" {
		if err := sess.Rename(title); err != nil {
			return nil, fmt.Errorf("name AgentChat conversation: %w", err)
		}
	}
	runtime, request, agentHost, err := s.prepareHost(ctx, project.conversation(sess), request, input.Policy)
	if err != nil {
		return nil, fmt.Errorf("prepare AgentChat turn: %w", err)
	}
	executor, err := conversationapp.BuildExecution(ctx, runtime, agentHost, s.host.AgentEngines(), input.Policy.Origin)
	if err != nil {
		return nil, fmt.Errorf("build AgentChat Project Agent: %w", err)
	}
	conversation := conversationapp.ProjectConversation(runtime, request)

	tsk, createdTask := input.Task, false
	if tsk == nil {
		if tsk, err = apptask.NewDeferredWithContext(ctx, nil); err != nil {
			return nil, err
		}
		createdTask = true
	}
	emit := input.Emit
	if emit == nil {
		emit = tsk.Emit
	}
	active := &run{binding: binding, commandID: request.CommandID, task: tsk, runtime: runtime, request: request, policy: input.Policy}
	cleanup := func(res *apptask.StartReservation, releaseRun bool, cause error) {
		if res != nil {
			res.Rollback()
		}
		if createdTask {
			tsk.RejectStart(cause)
		}
		if releaseRun {
			s.releaseActiveRun(active)
		}
	}
	if err := s.installActiveRun(active); err != nil {
		cleanup(nil, false, err)
		return nil, err
	}
	reservation, err := s.starts.Reserve(apptask.StartRecord{Identity: identity, Task: tsk})
	if err != nil {
		cleanup(nil, true, err)
		return nil, err
	}
	var cpHandle *book.TurnCheckpointHandle
	if runtime.VersionService != nil && strings.TrimSpace(tsk.ID()) != "" {
		if h, cpErr := withOptionalReadLock(ctx, runtime.Workspace, runtime.ProjectStore, func() (book.TurnCheckpointHandle, error) {
			return runtime.VersionService.BeginTurnCheckpoint(ctx, tsk.ID(), binding.SessionID)
		}); cpErr != nil {
			slog.WarnContext(ctx, "[app/agentchat] begin turn checkpoint failed", "project_id", binding.ProjectID, "run_id", tsk.ID(), "error", cpErr)
		} else {
			cpHandle = &h
		}
	}
	turn := &AcceptedTurn{service: s, active: active, task: tsk, runtime: runtime, conversation: conversation, checkpointHandle: cpHandle, emit: emit}
	acceptCtx, releaseAcceptance := apptask.AcceptanceContext(ctx, tsk)
	options := conversationapp.BindReviewFeedback(startOptions(active, executor.Composition, func(mutations []agenttool.Mutation, verification agenttool.Verification) {
		turn.mutationMu.Lock()
		turn.verifiedMutations, turn.verification = slices.Clone(mutations), verification
		turn.mutationMu.Unlock()
	}), runtime, request)
	streamEmit := emit
	if emit != nil && cpHandle != nil && runtime.VersionService != nil {
		streamEmit = func(ev agentrun.Event) {
			if ev.Type == "done" {
				turn.mutationMu.Lock()
				turn.deferredDone = new(ev)
				turn.mutationMu.Unlock()
				return
			}
			emit(ev)
		}
	}
	accepted, err := executor.Start(acceptCtx, request, conversation, options, streamEmit)
	releaseAcceptance()
	if err != nil {
		if cpHandle != nil && runtime.VersionService != nil {
			if cancelErr := runtime.VersionService.CancelTurnCheckpoint(*cpHandle); cancelErr != nil {
				slog.WarnContext(ctx, "[app/agentchat] cancel turn checkpoint failed", "project_id", binding.ProjectID, "run_id", cpHandle.RunID, "error", cancelErr)
			}
		}
		cleanup(reservation, true, err)
		switch {
		case errors.Is(err, agentrun.ErrInvalidCommand):
			return nil, fmt.Errorf("%w: command_id=%q", apptask.ErrCommandConflict, request.CommandID)
		case errors.Is(err, agentschema.ErrSessionBusy):
			return nil, agentruntime.ErrOperationActive
		default:
			return nil, err
		}
	}
	reservation.Commit()
	turn.accepted = accepted
	if turn.checkpointHandle != nil {
		if opID := strings.TrimSpace(string(accepted.Receipt().OperationID)); opID != "" {
			turn.checkpointHandle.RunID = opID
		}
	}
	return turn, nil
}

func (s *Service) replayedTurn(ctx context.Context, binding Binding, commandID string, requestedTask, replay *apptask.Task) (*AcceptedTurn, error) {
	if requestedTask != nil && requestedTask != replay {
		return nil, fmt.Errorf("%w: command_id=%q", apptask.ErrCommandConflict, commandID)
	}
	if control, selected, err := s.externalController(ctx, binding); err != nil {
		return nil, err
	} else if selected {
		if receipt, found, err := control.Receipt(ctx, commandID); err != nil {
			return nil, err
		} else if found {
			return &AcceptedTurn{service: s, task: replay, replayed: true, receipt: receipt}, nil
		}
	}
	_, runtime := s.host.BaseRuntime()
	view, found, err := runtime.CommandProjection(ctx, runtimeOptions(binding, ""), commandID)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("accepted AgentChat command is missing: %s", commandID)
	}
	return &AcceptedTurn{service: s, task: replay, replayed: true, receipt: view.Receipt}, nil
}

func (s *Service) SubmitCommand(ctx context.Context, binding Binding, command agentruntime.Command) (agentrun.CommandReceipt, error) {
	binding, err := s.ResolveBinding(binding)
	if err != nil {
		return agentrun.CommandReceipt{}, err
	}
	active := s.activeRun(binding)
	if active != nil && active.kind == compactionRun && !active.task.Finished() {
		return agentrun.CommandReceipt{}, agentruntime.ErrOperationActive
	}
	taskID := ""
	var emit func(agentrun.Event)
	if active.running() {
		taskID, emit = active.task.ID(), active.task.Emit
	}
	bound, err := s.agentSession(ctx, binding, taskID)
	if err != nil {
		return agentrun.CommandReceipt{}, err
	}
	if command.Kind != agentexecution.CommandCancelQueued && !active.running() {
		if status, err := bound.Status(ctx); err != nil {
			return agentrun.CommandReceipt{}, err
		} else if status.Phase != agentrun.RunPhaseSuspended {
			return agentrun.CommandReceipt{}, appagentruntime.ErrNoActiveOperation
		}
	}
	return bound.Submit(ctx, command, emit)
}

func (s *Service) PrepareChildDefinition(ctx context.Context, binding agentrun.RuntimeBinding, child string, parentRequest ...chatagent.ChatRequest) (agent.Definition, error) {
	scope, err := s.ResolveBinding(Binding{ProjectID: binding.ProjectID, Workspace: binding.Workspace, SessionID: binding.SessionID})
	if err != nil {
		return agent.Definition{}, err
	}
	project, err := s.projectRuntime(ctx, scope.ProjectID)
	if err != nil {
		return agent.Definition{}, err
	}
	sess, _, err := getOrCreateConversation(project, scope)
	if err != nil {
		return agent.Definition{}, err
	}
	var request chatagent.ChatRequest
	if len(parentRequest) > 0 {
		request = parentRequest[0]
	}
	runtime, _, agentHost, err := s.prepareHost(ctx, project.conversation(sess), request, TurnPolicy{})
	if err != nil {
		return agent.Definition{}, err
	}
	if runtime.ProjectID != scope.ProjectID || runtime.Session == nil || runtime.Session.ID != scope.SessionID {
		return agent.Definition{}, fmt.Errorf("%w: delegated AgentChat parent changed", agentexecution.ErrCyclePreparationUnavailable)
	}
	built, err := appagentruntime.BuildConversationAgent(ctx, &runtime.Config, runtime.State, runtime.IDETeller, runtime.AgentKind, agentHost)
	if err != nil {
		return agent.Definition{}, err
	}
	return agentdelegation.ChildDefinition(built.Definition, child)
}

func (s *Service) prepareCommandExecution(ctx context.Context, active *run, request chatagent.ChatRequest) (agentexecution.Cycle, error) {
	runtime, resolved, agentHost, err := s.prepareHost(ctx, active.runtime, request, active.policy)
	if err != nil {
		return agentexecution.Cycle{}, err
	}
	built, err := appagentruntime.BuildConversationAgent(ctx, &runtime.Config, runtime.State, runtime.IDETeller, runtime.AgentKind, agentHost)
	if err != nil {
		return agentexecution.Cycle{}, err
	}
	options := conversationapp.BindReviewFeedback(startOptions(active, built.Composition, func(mutations []agenttool.Mutation, verification agenttool.Verification) {
		if s.host != nil {
			s.host.OnVerifiedMutations(context.WithoutCancel(ctx), "agent_chat_post_run", runtime.Config, mutations, verification)
		}
	}), runtime, resolved)
	return agentexecution.Cycle{Definition: built.Definition, Conversation: conversationapp.ProjectConversation(runtime, resolved), BookService: runtime.BookService, Request: resolved, Options: options}, nil
}

func applyTurnPolicy(runtime *conversationapp.Runtime, policy TurnPolicy) error {
	if runtime == nil {
		return fmt.Errorf("project conversation runtime is nil")
	}
	if profileID := strings.TrimSpace(policy.ModelProfileID); profileID != "" {
		current := config.ResolveAgentModel(&runtime.Config, runtime.AgentKind)
		if err := config.ApplyAgentModelSelection(&runtime.Config, runtime.AgentKind, profileID, current.ThinkingLevel); err != nil {
			return fmt.Errorf("apply project Agent model override: %w", err)
		}
	}
	if len(policy.DisabledCapabilities) == 0 {
		return nil
	}
	resolved := config.ResolveAgentTools(&runtime.Config, runtime.AgentKind)
	override := make(config.AgentToolOverride, len(config.AgentToolCapabilities()))
	for _, cap := range config.AgentToolCapabilities() {
		override[cap.Source] = resolved.Allows(cap.Source)
	}
	for _, cap := range policy.DisabledCapabilities {
		override[strings.TrimSpace(cap)] = false
	}
	switch runtime.AgentKind {
	case agentrun.AgentKindIDE:
		runtime.Config.AgentTools.IDE = override
	case agentrun.AgentKindGeneral:
		runtime.Config.AgentTools.General = override
	default:
		return fmt.Errorf("unsupported project Agent kind %q", runtime.AgentKind)
	}
	return nil
}

func startOptions(active *run, systemPrompt prompts.SystemPromptComposition, onVerified func([]agenttool.Mutation, agenttool.Verification)) agentrun.Options {
	traceID := strings.TrimSpace(active.policy.TraceID)
	if traceID == "" && active.task != nil {
		traceID = active.task.ID()
	}
	opts := runtimeOptions(active.binding, traceID)
	opts.AutomationTaskID = strings.TrimSpace(active.policy.OriginID)
	opts.IdleTimeout, opts.ToolResultMaxBytes, opts.SystemPromptLog = appagentruntime.IdleTimeout(active.runtime.Config), appagentruntime.ToolResultMaxBytes(active.runtime.Config), systemPrompt
	opts.OnMutationsVerified = func(_ context.Context, mutations []agenttool.Mutation, verification agenttool.Verification) {
		onVerified(mutations, verification)
	}
	return opts
}

func withOptionalReadLock[T any](ctx context.Context, workspace, storeRoot string, fn func() (T, error)) (T, error) {
	if fsSvc, err := workspacefs.ForWorkspaceAt(workspace, storeRoot); err == nil {
		var out T
		return out, fsSvc.WithReadLock(ctx, func() error { var callErr error; out, callErr = fn(); return callErr })
	}
	return fn()
}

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
	bound, exists, err := s.boundConversationSession(ctx, binding, false)
	if err != nil || !exists {
		return publicgoal.GoalState{}, false, err
	}
	return bound.Goal(ctx)
}

func (s *Service) MutateConversationGoal(ctx context.Context, binding Binding, action, objective string, expectedRevision uint64) (publicgoal.GoalState, error) {
	s.admission.Lock()
	defer s.admission.Unlock()
	mutation, err := agentruntime.GoalMutation(action, objective, expectedRevision)
	if err != nil {
		return publicgoal.GoalState{}, err
	}
	bound, _, err := s.boundConversationSession(ctx, binding, true)
	if err != nil {
		return publicgoal.GoalState{}, err
	}
	return bound.UpdateGoal(ctx, mutation)
}

func (s *Service) boundConversationSession(ctx context.Context, binding Binding, create bool) (*agentruntime.Session, bool, error) {
	resolved, project, runtimeCfg, err := s.conversationRuntime(ctx, binding)
	if err != nil {
		return nil, false, err
	}
	if !create && !project.store.Exists(resolved.SessionID) {
		return nil, false, nil
	}
	sel, err := agentconversation.PreviewSession(project.store, resolved.SessionID, &runtimeCfg, resolved.agentKind)
	if err != nil {
		return nil, false, err
	}
	var sess *session.Session
	if create {
		sess, _, err = getOrCreateConversation(project, resolved)
	} else {
		sess, err = project.store.Get(resolved.SessionID)
	}
	if err != nil {
		return nil, false, err
	}
	bound, err := s.host.AgentEngines().ConversationSession(project.executionRuntime, runtimeOptions(resolved, ""), sess, sel.Engine())
	return bound, err == nil, err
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
	return resolved, project, runtimeCfg, err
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
	s.admission.Lock()
	resolved, project, sess, err := s.openProjectSession(ctx, binding)
	if err == nil {
		err = s.requireIdle(resolved)
	}
	if err == nil {
		commandID, err = compactionapp.ResolveCommandID(commandID, agentstructural.CommandID(prefix, resolved.ProjectID, resolved.SessionID, fmt.Sprint(sess.ContextCursor().Revision)))
	}
	var active *run
	if err == nil {
		active = &run{kind: compactionRun, binding: resolved, commandID: commandID, runtime: project.conversation(sess)}
		_, err = s.admitDeferredRun(ctx, active)
	}
	s.admission.Unlock()
	if err != nil {
		return zero, nil, err
	}
	ctx, release := apptask.AcceptanceContext(ctx, active.task)
	defer release()
	var out T
	var opErr error
	if err := active.task.Start(func(_ context.Context, _ *apptask.Task, emit func(agentrun.Event)) {
		defer s.releaseActiveRun(active)
		if rt, _, host, prepErr := s.prepareHost(ctx, active.runtime, chatagent.ChatRequest{}, TurnPolicy{}); prepErr != nil {
			opErr = prepErr
		} else if exec, buildErr := conversationapp.BuildExecution(ctx, rt, host, s.host.AgentEngines(), ""); buildErr != nil {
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
		s.rejectDeferredRun(active, err)
		return zero, nil, err
	}
	<-active.task.Done()
	if opErr == nil && active.task.Status() == apptask.Failed {
		opErr = errors.New(panicMsg)
	}
	return out, active, opErr
}

func (s *Service) admitDeferredRun(ctx context.Context, active *run) (*apptask.Task, error) {
	return apptask.NewDeferredWithContext(ctx, func(t *apptask.Task) error {
		active.task = t
		return s.installActiveRun(active)
	})
}

func (s *Service) rejectDeferredRun(active *run, err error) {
	if active != nil && active.task != nil {
		active.task.RejectStart(err)
	}
	s.releaseActiveRun(active)
}

func (s *Service) prepareHost(ctx context.Context, rt conversationapp.Runtime, req chatagent.ChatRequest, policy TurnPolicy) (conversationapp.Runtime, chatagent.ChatRequest, agents.AgentHostCapabilities, error) {
	if s.host != nil {
		verSvc, err := s.host.ProjectVersionService(rt.ProjectID)
		if err != nil {
			return conversationapp.Runtime{}, req, agents.AgentHostCapabilities{}, fmt.Errorf("resolve shared Project version service: %w", err)
		}
		rt.VersionService = verSvc
	}
	runtime, resolved, err := conversationapp.Prepare(ctx, rt, req)
	if err != nil {
		return conversationapp.Runtime{}, resolved, agents.AgentHostCapabilities{}, err
	}
	if err := applyTurnPolicy(&runtime, policy); err != nil {
		return conversationapp.Runtime{}, resolved, agents.AgentHostCapabilities{}, err
	}
	host, err := s.host.ProjectAgentHostCapabilities(ctx, runtime.ProjectType, &runtime.Config, runtime.AgentKind)
	return runtime, resolved, host, err
}

func (s *Service) Recover(ctx context.Context, binding Binding, request appagentruntime.RecoveryRequest) (appagentruntime.RecoveryResult, error) {
	s.admission.Lock()
	defer s.admission.Unlock()
	binding, err := s.ResolveBinding(binding)
	if err != nil {
		return appagentruntime.RecoveryResult{}, err
	}
	if existing := s.activeRun(binding); existing != nil && existing.task != nil {
		key := agentruntime.RecoveryActionKey(request.Action)
		if receipt, ok := existing.recoveryActions[key]; ok {
			return appagentruntime.RecoveryResult{Task: existing.task, Action: request.Action, Receipt: receipt}, nil
		}
		if existing.recovery != nil {
			if existing.task.Finished() {
				return appagentruntime.RecoveryResult{}, fmt.Errorf("%w: AgentChat recovery display task is settled", agentexecution.ErrRecoveryActionChanged)
			}
			receipt, err := existing.recovery.Resume(ctx, request.Action, existing.task.ID(), existing.task.Emit)
			if err != nil {
				return appagentruntime.RecoveryResult{}, err
			}
			existing.recoveryActions[key] = receipt
			return appagentruntime.RecoveryResult{Task: existing.task, Action: request.Action, Receipt: receipt}, nil
		}
		if !existing.task.Finished() {
			return appagentruntime.RecoveryResult{}, agentruntime.ErrOperationActive
		}
	}
	project, sess, err := s.loadSession(ctx, binding)
	if err != nil {
		return appagentruntime.RecoveryResult{}, err
	}
	if control, selected, err := s.externalController(ctx, binding); selected || err != nil {
		if err != nil {
			return appagentruntime.RecoveryResult{}, err
		}
		return s.recoverExternal(ctx, binding, project, sess, control, request.Action)
	}
	recovery, err := project.executionRuntime.OpenRecoveryObservation(ctx, runtimeOptions(binding, ""))
	if err != nil {
		return appagentruntime.RecoveryResult{}, err
	}
	committed := false
	defer func() {
		if !committed {
			recovery.Close()
		}
	}()
	if err := agentruntime.ValidateRecoveryAction(recovery.InitialStatus(), request.Action); err != nil {
		return appagentruntime.RecoveryResult{}, err
	}
	active := &run{binding: binding, runtime: project.conversation(sess), recovery: recovery, recoveryActions: map[string]agentrun.CommandReceipt{}}
	tsk, err := s.admitDeferredRun(ctx, active)
	if err != nil {
		return appagentruntime.RecoveryResult{}, err
	}
	receipt, err := recovery.Resume(ctx, request.Action, tsk.ID(), tsk.Emit)
	if err != nil {
		s.rejectDeferredRun(active, err)
		return appagentruntime.RecoveryResult{}, err
	}
	active.recoveryActions[agentruntime.RecoveryActionKey(request.Action)] = receipt
	if init := recovery.InitialStatus(); init.ActiveCommandID != "" {
		active.commandID = string(init.ActiveCommandID)
	} else if init.LastOperation != nil {
		active.commandID = string(init.LastOperation.CommandID)
	}
	if err := tsk.Start(func(taskCtx context.Context, task *apptask.Task, emit func(agentrun.Event)) {
		defer s.releaseActiveRun(active)
		defer recovery.Close()
		outcome := recovery.Wait(taskCtx, emit)
		slog.InfoContext(taskCtx, fmt.Sprintf("[app/agentchat] recovery settled task_id=%s project_id=%s workspace=%q session_id=%s action=%s outcome=%s",
			task.ID(), binding.ProjectID, binding.Workspace, binding.SessionID, request.Action.Kind, outcome.Status))
	}); err != nil {
		s.rejectDeferredRun(active, err)
		return appagentruntime.RecoveryResult{}, err
	}
	committed = true
	return appagentruntime.RecoveryResult{Task: tsk, Action: request.Action, Receipt: receipt}, nil
}

func (s *Service) recoverExternal(ctx context.Context, binding Binding, project *projectRuntime, sess *session.Session, control *agentruntime.ExternalController, action agentexecution.RuntimeRecoveryAction) (appagentruntime.RecoveryResult, error) {
	input, err := control.RecoveryInput(ctx)
	if err != nil {
		return appagentruntime.RecoveryResult{}, err
	}
	runtime, request, host, err := s.prepareHost(ctx, project.conversation(sess), input.Request, TurnPolicy{})
	if err != nil {
		return appagentruntime.RecoveryResult{}, err
	}
	executor, err := conversationapp.BuildExecution(ctx, runtime, host, s.host.AgentEngines(), "")
	if err != nil {
		return appagentruntime.RecoveryResult{}, err
	}
	active := &run{binding: binding, runtime: runtime, commandID: request.CommandID, recoveryActions: map[string]agentrun.CommandReceipt{}}
	tsk, err := s.admitDeferredRun(ctx, active)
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
		s.rejectDeferredRun(active, err)
		return appagentruntime.RecoveryResult{}, err
	}
	active.recoveryActions[agentruntime.RecoveryActionKey(action)] = resumed.Receipt()
	if err := tsk.Start(func(ctx context.Context, _ *apptask.Task, _ func(agentrun.Event)) {
		defer s.releaseActiveRun(active)
		resumed.Wait(ctx)
	}); err != nil {
		tsk.Abort()
		resumed.Wait(tsk.Context())
		s.rejectDeferredRun(active, err)
		return appagentruntime.RecoveryResult{}, err
	}
	return appagentruntime.RecoveryResult{Task: tsk, Action: action, Receipt: resumed.Receipt()}, nil
}

func (s *Service) PrepareCycle(ctx context.Context, request agentexecution.CycleRestoreRequest, binding agentrun.RuntimeBinding) (agentexecution.Cycle, error) {
	scope, err := s.ResolveBinding(Binding{ProjectID: strings.TrimSpace(binding.ProjectID), Workspace: strings.TrimSpace(binding.Workspace), SessionID: strings.TrimSpace(binding.SessionID)})
	if err != nil {
		return agentexecution.Cycle{}, err
	}
	active, requestedTaskID := s.activeRun(scope), strings.TrimSpace(request.Options.TaskID)
	if requestedTaskID != "" {
		if !active.running() {
			return agentexecution.Cycle{}, agentexecution.ErrCyclePreparationUnavailable
		}
		if active.task.ID() != requestedTaskID {
			return agentexecution.Cycle{}, appagentruntime.ErrContextChanged
		}
	}
	target := active
	if !target.running() {
		project, sess, err := s.loadSession(ctx, scope)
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
