package agentchat

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"

	"denova/config"
	chatagent "denova/internal/agents/chat"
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
	conversationapp "denova/internal/app/conversation"
	apptask "denova/internal/app/task"
	"denova/internal/book"
	workspacefs "denova/internal/workspace/fs"

	"github.com/alfredxw/denova/agent"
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
	if t.accepted == nil {
		return t.receipt
	}
	return t.accepted.Receipt()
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
	switch outcome.Status {
	case agentrun.OutcomeCompleted:
		t.usageRun.Finish(analytics.Success)
	case agentrun.OutcomeFailed:
		t.usageRun.Fail(outcome.Error)
	case agentrun.OutcomeAborted:
		t.usageRun.Finish(analytics.Cancelled)
	case agentrun.OutcomeSuspended:
		t.usageRun.Finish(analytics.Suspended)
	case agentrun.OutcomePreempted:
		t.usageRun.Finish(analytics.Preempted)
	default:
		slog.ErrorContext(ctx, "analytics_outcome_unknown", "status", outcome.Status)
	}
	outputCommitted := t.accepted.OutputCommitted()
	postCtx := ctx
	if outputCommitted {
		postCtx = context.WithoutCancel(ctx)
	}
	t.mutationMu.Lock()
	mutations, verification := slices.Clone(t.verifiedMutations), t.verification
	t.mutationMu.Unlock()
	if (outputCommitted || t.accepted.IsExternal()) && len(mutations) > 0 && t.service.host != nil {
		t.service.host.OnVerifiedMutations(postCtx, "agent_chat_post_run", t.runtime.VersionService, t.runtime.Config, mutations, verification)
	}
	if t.checkpointHandle != nil && t.runtime.VersionService != nil {
		touched := make([]string, 0, len(mutations))
		for _, m := range mutations {
			if p := strings.TrimSpace(m.Target); p != "" {
				touched = append(touched, p)
			}
		}
		finishCtx := context.WithoutCancel(ctx)
		entry, cpErr := withOptionalReadLock(finishCtx, t.runtime.Workspace, t.runtime.ProjectStore, func() (*book.VersionEntry, error) {
			return t.runtime.VersionService.FinishTurnCheckpoint(finishCtx, *t.checkpointHandle, touched)
		})
		if cpErr != nil {
			slog.WarnContext(ctx, "[app/agentchat] finish turn checkpoint failed", "project_id", binding.ProjectID, "run_id", t.checkpointHandle.RunID, "error", cpErr)
		} else if entry != nil && t.emit != nil {
			t.emit(agentrun.Event{Type: "snapshot_updated", Data: map[string]any{
				"project_id": binding.ProjectID, "session_id": binding.SessionID, "run_id": entry.RunID,
				"action": "snapshot_updated", "paths": entry.ChangedPaths, "snapshot": entry,
			}})
		}
	}
	t.mutationMu.Lock()
	doneEvent := t.deferredDone
	t.deferredDone = nil
	t.mutationMu.Unlock()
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
	request.CommandID = strings.TrimSpace(request.CommandID)
	if request.CommandID == "" {
		return nil, apptask.ErrCommandIDRequired
	}
	if err := agentrun.ValidateCommandID(request.CommandID); err != nil {
		return nil, err
	}
	request = chatagent.CaptureChatRequestCallerInput(request)
	identity := apptask.StartIdentity{
		CommandID: request.CommandID, Scope: binding.ProjectID,
		SessionID: binding.SessionID, Fingerprint: agentexecution.RequestSemanticFingerprint(request),
	}
	if replay, ok, err := s.starts.Replay(identity); err != nil {
		return nil, err
	} else if ok {
		return s.replayedTurn(ctx, binding, request.CommandID, input.Task, replay)
	}
	if active := s.activeRun(binding); active != nil && active.task != nil && !active.task.Finished() {
		return nil, agentruntime.ErrOperationActive
	}
	project, err := s.projectRuntime(ctx, binding.ProjectID)
	if err != nil {
		return nil, fmt.Errorf("resolve AgentChat Project runtime: %w", err)
	}
	var sess *session.Session
	created := !project.store.Exists(binding.SessionID)
	if created && input.Policy.Origin != "" {
		// Automation owns a separate Native conversation independent of foreground defaults.
		if runtimeCfg, cfgErr := refreshRuntimeConfig(project); cfgErr != nil {
			err = cfgErr
		} else {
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
	if created {
		if title := strings.TrimSpace(input.Policy.SessionTitle); title != "" {
			if err := sess.Rename(title); err != nil {
				return nil, fmt.Errorf("name AgentChat conversation: %w", err)
			}
		}
	}
	runtime, request, err := conversationapp.Prepare(ctx, project.conversation(sess), request)
	if err != nil {
		return nil, fmt.Errorf("prepare AgentChat turn: %w", err)
	}
	if err := applyTurnPolicy(&runtime, input.Policy); err != nil {
		return nil, err
	}
	agentHost, err := s.host.ProjectAgentHostCapabilities(ctx, runtime.ProjectType, &runtime.Config, runtime.AgentKind)
	if err != nil {
		return nil, fmt.Errorf("build AgentChat host capabilities: %w", err)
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
	if err := s.installActiveRun(active); err != nil {
		if createdTask {
			tsk.RejectStart(err)
		}
		return nil, err
	}
	reservation, err := s.starts.Reserve(apptask.StartRecord{Identity: identity, Task: tsk})
	if err != nil {
		if createdTask {
			tsk.RejectStart(err)
		}
		s.releaseActiveRun(active)
		return nil, err
	}
	var cpHandle *book.TurnCheckpointHandle
	if runtime.VersionService != nil && strings.TrimSpace(tsk.ID()) != "" {
		h, cpErr := withOptionalReadLock(ctx, runtime.Workspace, runtime.ProjectStore, func() (book.TurnCheckpointHandle, error) {
			return runtime.VersionService.BeginTurnCheckpoint(ctx, tsk.ID(), binding.SessionID)
		})
		if cpErr != nil {
			slog.WarnContext(ctx, "[app/agentchat] begin turn checkpoint failed", "project_id", binding.ProjectID, "run_id", tsk.ID(), "error", cpErr)
		} else {
			cpHandle = &h
		}
	}
	turn := &AcceptedTurn{service: s, active: active, task: tsk, runtime: runtime, conversation: conversation, checkpointHandle: cpHandle, emit: emit}
	acceptCtx, releaseAcceptance := apptask.AcceptanceContext(ctx, tsk)
	options := startOptions(active, "", executor.Composition, func(mutations []agenttool.Mutation, verification agenttool.Verification) {
		turn.mutationMu.Lock()
		turn.verifiedMutations, turn.verification = slices.Clone(mutations), verification
		turn.mutationMu.Unlock()
	})
	options = conversationapp.BindReviewFeedback(options, runtime, request)
	streamEmit := emit
	if emit != nil && cpHandle != nil && runtime.VersionService != nil {
		streamEmit = func(ev agentrun.Event) {
			if ev.Type == "done" {
				copied := ev
				turn.mutationMu.Lock()
				turn.deferredDone = &copied
				turn.mutationMu.Unlock()
				return
			}
			emit(ev)
		}
	}
	accepted, err := executor.Start(acceptCtx, request, conversation, options, streamEmit)
	releaseAcceptance()
	if err != nil {
		reservation.Rollback()
		if createdTask {
			tsk.RejectStart(err)
		}
		s.releaseActiveRun(active)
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
		receipt, found, err := control.Receipt(ctx, commandID)
		if err != nil {
			return nil, err
		}
		if found {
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
	if active != nil && active.task != nil && !active.task.Finished() {
		taskID, emit = active.task.ID(), active.task.Emit
	}
	bound, err := s.agentSession(ctx, binding, taskID)
	if err != nil {
		return agentrun.CommandReceipt{}, err
	}
	if command.Kind != agentexecution.CommandCancelQueued && (active == nil || active.task == nil || active.task.Finished()) {
		status, err := bound.Status(ctx)
		if err != nil {
			return agentrun.CommandReceipt{}, err
		}
		if status.Phase != agentrun.RunPhaseSuspended {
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
	runtime, _, err := conversationapp.Prepare(ctx, project.conversation(sess), request)
	if err != nil {
		return agent.Definition{}, err
	}
	if runtime.ProjectID != scope.ProjectID || runtime.Session == nil || runtime.Session.ID != scope.SessionID {
		return agent.Definition{}, fmt.Errorf("%w: delegated AgentChat parent changed", agentexecution.ErrCyclePreparationUnavailable)
	}
	agentHost, err := s.host.ProjectAgentHostCapabilities(ctx, runtime.ProjectType, &runtime.Config, runtime.AgentKind)
	if err != nil {
		return agent.Definition{}, err
	}
	built, err := appagentruntime.BuildConversationAgent(ctx, &runtime.Config, runtime.State, runtime.IDETeller, runtime.AgentKind, agentHost)
	if err != nil {
		return agent.Definition{}, err
	}
	return agentdelegation.ChildDefinition(built.Definition, child)
}

func (s *Service) prepareCommandExecution(ctx context.Context, active *run, request chatagent.ChatRequest) (agentexecution.Cycle, error) {
	runtime, resolved, err := conversationapp.Prepare(ctx, active.runtime, request)
	if err != nil {
		return agentexecution.Cycle{}, err
	}
	if err := applyTurnPolicy(&runtime, active.policy); err != nil {
		return agentexecution.Cycle{}, err
	}
	agentHost, err := s.host.ProjectAgentHostCapabilities(ctx, runtime.ProjectType, &runtime.Config, runtime.AgentKind)
	if err != nil {
		return agentexecution.Cycle{}, err
	}
	built, err := appagentruntime.BuildConversationAgent(ctx, &runtime.Config, runtime.State, runtime.IDETeller, runtime.AgentKind, agentHost)
	if err != nil {
		return agentexecution.Cycle{}, err
	}
	options := startOptions(active, "", built.Composition, func(mutations []agenttool.Mutation, verification agenttool.Verification) {
		if s.host != nil {
			s.host.OnVerifiedMutations(context.WithoutCancel(ctx), "agent_chat_post_run", runtime.VersionService, runtime.Config, mutations, verification)
		}
	})
	options = conversationapp.BindReviewFeedback(options, runtime, resolved)
	return agentexecution.Cycle{
		Definition: built.Definition, Conversation: conversationapp.ProjectConversation(runtime, resolved),
		BookService: runtime.BookService, Request: resolved, Options: options,
	}, nil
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

func startOptions(active *run, reviewThreadID string, systemPrompt prompts.SystemPromptComposition, onVerified func([]agenttool.Mutation, agenttool.Verification)) agentrun.Options {
	traceID := strings.TrimSpace(active.policy.TraceID)
	if traceID == "" && active.task != nil {
		traceID = active.task.ID()
	}
	opts := runtimeOptions(active.binding, traceID)
	opts.AutomationTaskID = strings.TrimSpace(active.policy.OriginID)
	opts.ReviewThreadID = strings.TrimSpace(reviewThreadID)
	opts.IdleTimeout = appagentruntime.IdleTimeout(active.runtime.Config)
	opts.ToolResultMaxBytes = appagentruntime.ToolResultMaxBytes(active.runtime.Config)
	opts.SystemPromptLog = systemPrompt
	opts.OnMutationsVerified = func(_ context.Context, mutations []agenttool.Mutation, verification agenttool.Verification) {
		onVerified(mutations, verification)
	}
	return opts
}

func withOptionalReadLock[T any](ctx context.Context, workspace, storeRoot string, fn func() (T, error)) (T, error) {
	if fsSvc, err := workspacefs.ForWorkspaceAt(workspace, storeRoot); err == nil {
		var out T
		lockErr := fsSvc.WithReadLock(ctx, func() error {
			var callErr error
			out, callErr = fn()
			return callErr
		})
		return out, lockErr
	}
	return fn()
}
