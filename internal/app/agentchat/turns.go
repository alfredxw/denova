package agentchat

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"denova/config"
	chatagent "denova/internal/agents/chat"
	agentconversation "denova/internal/agents/conversation"
	"denova/internal/agents/conversationconfig"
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

	agentschema "github.com/alfredxw/denova/agent/schema"
)

// StartTask starts one project-scoped turn without switching the foreground
// Writing Book or Session.
func (service *Service) StartTask(ctx context.Context, binding Binding, request chatagent.ChatRequest) (*apptask.Task, error) {
	turn, err := service.AcceptTurn(ctx, TurnRequest{Binding: binding, ChatRequest: request})
	if err != nil {
		return nil, err
	}
	if turn.Replayed() {
		return turn.Task(), nil
	}
	if err := turn.Start(); err != nil {
		return nil, err
	}
	return turn.Task(), nil
}

// AcceptedTurn is one project-Agent command that crossed durable admission.
// Start uses the common Project Agent worker for every caller, including triggers.
type AcceptedTurn struct {
	service      *Service
	active       *run
	accepted     *conversationapp.Operation
	task         *apptask.Task
	runtime      conversationapp.Runtime
	conversation *agentconversation.SessionConversation
	replayed     bool
	receipt      agentrun.CommandReceipt
	usageOnce        sync.Once
	usageRun         analytics.Run
	checkpointHandle *book.TurnCheckpointHandle
	emit             func(agentrun.Event)

	mutationMu        sync.Mutex
	verifiedMutations []agenttool.Mutation
	verification      agenttool.Verification
	deferredDone      *agentrun.Event
}

func (turn *AcceptedTurn) Task() *apptask.Task {
	if turn == nil {
		return nil
	}
	return turn.task
}

func (turn *AcceptedTurn) Receipt() agentrun.CommandReceipt {
	if turn == nil {
		return agentrun.CommandReceipt{}
	}
	if turn.accepted == nil {
		return turn.receipt
	}
	return turn.accepted.Receipt()
}

func (turn *AcceptedTurn) Replayed() bool {
	return turn != nil && turn.replayed
}

func (turn *AcceptedTurn) Start() error {
	if turn == nil || turn.task == nil {
		return fmt.Errorf("accepted AgentChat turn is unavailable")
	}
	if turn.replayed {
		return nil
	}
	if err := turn.task.Start(func(ctx context.Context, _ *apptask.Task, _ func(agentrun.Event)) {
		turn.Wait(ctx)
	}); err != nil {
		turn.task.Abort()
		turn.Wait(turn.task.Context())
		turn.task.Finish()
		return err
	}
	return nil
}

// Wait settles the accepted project-Agent command and publishes verified
// mutations through the same host callback used by interactive AgentChat.
func (turn *AcceptedTurn) Wait(ctx context.Context) agentrun.Outcome {
	if turn == nil || turn.accepted == nil || turn.active == nil {
		err := fmt.Errorf("accepted AgentChat turn is unavailable")
		return agentrun.NewOutcome(agentrun.OutcomeFailed, err, err.Error(), "", "")
	}
	defer turn.service.releaseActiveRun(turn.active)
	turn.usageOnce.Do(func() {
		if turn.service.host != nil {
			turn.usageRun = turn.service.host.BeginUsageRun(turn.runtime.Config, turn.active.policy.Origin)
		}
	})
	binding := turn.active.binding
	slog.InfoContext(ctx, fmt.Sprintf(
		"[app/agentchat] run begin task_id=%s project_id=%s workspace=%q session_id=%s message_len=%d origin=%s",
		turn.task.ID(), binding.ProjectID, binding.Workspace, binding.SessionID,
		len(turn.active.request.Message), turn.active.policy.Origin,
	))
	outcome := turn.accepted.Wait(ctx)
	switch outcome.Status {
	case agentrun.OutcomeCompleted:
		turn.usageRun.Finish(analytics.Success)
	case agentrun.OutcomeFailed:
		turn.usageRun.Fail(outcome.Error)
	case agentrun.OutcomeAborted:
		turn.usageRun.Finish(analytics.Cancelled)
	case agentrun.OutcomeSuspended:
		turn.usageRun.Finish(analytics.Suspended)
	case agentrun.OutcomePreempted:
		turn.usageRun.Finish(analytics.Preempted)
	default:
		slog.ErrorContext(ctx, "analytics_outcome_unknown", "status", outcome.Status)
	}
	outputCommitted := turn.accepted.OutputCommitted()
	postSettlementCtx := ctx
	if outputCommitted {
		postSettlementCtx = context.WithoutCancel(ctx)
	}
	turn.mutationMu.Lock()
	mutations := append([]agenttool.Mutation(nil), turn.verifiedMutations...)
	verification := turn.verification
	turn.mutationMu.Unlock()
	if (outputCommitted || turn.accepted.IsExternal()) && len(mutations) > 0 && turn.service.host != nil {
		turn.service.host.OnVerifiedMutations(postSettlementCtx, "agent_chat_post_run", turn.runtime.VersionService, turn.runtime.Config, mutations, verification)
	}
	if turn.checkpointHandle != nil && turn.runtime.VersionService != nil {
		touched := make([]string, 0, len(mutations))
		for _, m := range mutations {
			if p := strings.TrimSpace(m.Target); p != "" {
				touched = append(touched, p)
			}
		}
		finishCtx := context.WithoutCancel(ctx)
		var entry *book.VersionEntry
		var cpErr error
		if fsSvc, fsErr := workspacefs.ForWorkspaceAt(turn.runtime.Workspace, turn.runtime.ProjectStore); fsErr == nil {
			cpErr = fsSvc.WithReadLock(finishCtx, func() error {
				var err error
				entry, err = turn.runtime.VersionService.FinishTurnCheckpoint(finishCtx, *turn.checkpointHandle, touched)
				return err
			})
		} else {
			entry, cpErr = turn.runtime.VersionService.FinishTurnCheckpoint(finishCtx, *turn.checkpointHandle, touched)
		}
		if cpErr != nil {
			slog.WarnContext(ctx, "[app/agentchat] finish turn checkpoint failed", "project_id", binding.ProjectID, "run_id", turn.checkpointHandle.RunID, "error", cpErr)
		} else if entry != nil && turn.emit != nil {
			turn.emit(agentrun.Event{Type: "snapshot_updated", Data: map[string]any{
				"project_id": binding.ProjectID,
				"session_id": binding.SessionID,
				"run_id":     entry.RunID,
				"action":     "snapshot_updated",
				"paths":      entry.ChangedPaths,
				"snapshot":   entry,
			}})
		}
	}
	turn.mutationMu.Lock()
	doneEvent := turn.deferredDone
	turn.deferredDone = nil
	turn.mutationMu.Unlock()
	if doneEvent != nil && turn.emit != nil {
		turn.emit(*doneEvent)
	}
	slog.InfoContext(ctx, fmt.Sprintf(
		"[app/agentchat] run end task_id=%s project_id=%s workspace=%q session_id=%s status=%s origin=%s",
		turn.task.ID(), binding.ProjectID, binding.Workspace, binding.SessionID,
		turn.task.Status(), turn.active.policy.Origin,
	))
	return outcome
}

// AcceptTurn is the single project-conversation admission seam. It resolves
// identity, applies an optional invocation ceiling, creates the project Agent,
// and crosses durable StartTurn acceptance without starting a second worker.
func (service *Service) AcceptTurn(ctx context.Context, input TurnRequest) (*AcceptedTurn, error) {
	service.admission.Lock()
	defer service.admission.Unlock()

	var err error
	binding, err := service.ResolveBinding(input.Binding)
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
	fingerprint := agentexecution.RequestSemanticFingerprint(request)
	identity := apptask.StartIdentity{
		CommandID: request.CommandID, Scope: binding.ProjectID,
		SessionID: binding.SessionID, Fingerprint: fingerprint,
	}
	if replay, ok, err := service.starts.Replay(identity); err != nil {
		return nil, err
	} else if ok {
		if input.Task != nil && input.Task != replay {
			return nil, fmt.Errorf("%w: command_id=%q", apptask.ErrCommandConflict, request.CommandID)
		}
		if control, selected, err := service.externalController(ctx, binding); err != nil {
			return nil, err
		} else if selected {
			receipt, found, err := control.Receipt(ctx, request.CommandID)
			if err != nil {
				return nil, err
			}
			if found {
				return &AcceptedTurn{service: service, task: replay, replayed: true, receipt: receipt}, nil
			}
		}
		_, runtime := service.host.BaseRuntime()
		view, found, err := runtime.CommandProjection(ctx, runtimeOptions(binding, ""), request.CommandID)
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, fmt.Errorf("accepted AgentChat command is missing: %s", request.CommandID)
		}
		return &AcceptedTurn{service: service, task: replay, replayed: true, receipt: view.Receipt}, nil
	}
	if active := service.activeRun(binding); active != nil && active.task != nil && !active.task.Finished() {
		return nil, agentruntime.ErrOperationActive
	}

	project, err := service.projectRuntime(ctx, binding.ProjectID)
	if err != nil {
		return nil, fmt.Errorf("resolve AgentChat Project runtime: %w", err)
	}
	var sess *session.Session
	created := !project.store.Exists(binding.SessionID)
	if created && input.Policy.Origin != "" {
		// Automation owns a separate Native conversation. Foreground Agent
		// defaults must never change the executor of a scheduled invocation.
		var runtimeCfg config.Config
		runtimeCfg, err = refreshRuntimeConfig(project)
		if err == nil {
			seed := conversationconfig.LegacyDefault(&runtimeCfg, binding.agentKind)
			err = conversationconfig.Validate(&runtimeCfg, seed, binding.agentKind)
			if err == nil {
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
	agentHost, err := service.host.ProjectAgentHostCapabilities(ctx, runtime.ProjectType, &runtime.Config, runtime.AgentKind)
	if err != nil {
		return nil, fmt.Errorf("build AgentChat host capabilities: %w", err)
	}
	executor, err := conversationapp.BuildExecution(ctx, runtime, agentHost, service.host.AgentEngines(), input.Policy.Origin)
	if err != nil {
		return nil, fmt.Errorf("build AgentChat Project Agent: %w", err)
	}
	systemPrompt := executor.Composition
	conversation := conversationapp.ProjectConversation(runtime, request)

	task := input.Task
	createdTask := false
	if task == nil {
		task, err = apptask.NewDeferredWithContext(ctx, nil)
		if err != nil {
			return nil, err
		}
		createdTask = true
	}
	emit := input.Emit
	if emit == nil {
		emit = task.Emit
	}
	active := &run{binding: binding, commandID: request.CommandID, task: task, runtime: runtime, request: request, policy: input.Policy}
	if err := service.installActiveRun(active); err != nil {
		if createdTask {
			task.RejectStart(err)
		}
		return nil, err
	}
	reservation, err := service.starts.Reserve(apptask.StartRecord{Identity: identity, Task: task})
	if err != nil {
		if createdTask {
			task.RejectStart(err)
		}
		service.releaseActiveRun(active)
		return nil, err
	}
	var cpHandle *book.TurnCheckpointHandle
	if runtime.VersionService != nil && strings.TrimSpace(task.ID()) != "" {
		var h book.TurnCheckpointHandle
		var cpErr error
		if fsSvc, fsErr := workspacefs.ForWorkspaceAt(runtime.Workspace, runtime.ProjectStore); fsErr == nil {
			cpErr = fsSvc.WithReadLock(ctx, func() error {
				var err error
				h, err = runtime.VersionService.BeginTurnCheckpoint(ctx, task.ID(), binding.SessionID)
				return err
			})
		} else {
			h, cpErr = runtime.VersionService.BeginTurnCheckpoint(ctx, task.ID(), binding.SessionID)
		}
		if cpErr != nil {
			slog.WarnContext(ctx, "[app/agentchat] begin turn checkpoint failed", "project_id", binding.ProjectID, "run_id", task.ID(), "error", cpErr)
		} else {
			cpHandle = &h
		}
	}
	turn := &AcceptedTurn{
		service: service, active: active, task: task, runtime: runtime, conversation: conversation,
		checkpointHandle: cpHandle, emit: emit,
	}

	acceptCtx, releaseAcceptance := apptask.AcceptanceContext(ctx, task)
	options := startOptions(active, "", systemPrompt, func(mutations []agenttool.Mutation, verification agenttool.Verification) {
		turn.mutationMu.Lock()
		turn.verifiedMutations = append([]agenttool.Mutation(nil), mutations...)
		turn.verification = verification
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
			task.RejectStart(err)
		}
		service.releaseActiveRun(active)
		if errors.Is(err, agentrun.ErrInvalidCommand) {
			return nil, fmt.Errorf("%w: command_id=%q", apptask.ErrCommandConflict, request.CommandID)
		}
		if errors.Is(err, agentschema.ErrSessionBusy) {
			return nil, agentruntime.ErrOperationActive
		}
		return nil, err
	}
	reservation.Commit()
	turn.accepted = accepted
	if turn.checkpointHandle != nil {
		// Align the turn checkpoint identity with the durable operation/run ID
		// attached to timeline messages so change summary cards bind to the turn.
		if opID := strings.TrimSpace(string(accepted.Receipt().OperationID)); opID != "" {
			turn.checkpointHandle.RunID = opID
		}
	}
	return turn, nil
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
	for _, capability := range config.AgentToolCapabilities() {
		override[capability.Source] = resolved.Allows(capability.Source)
	}
	for _, capability := range policy.DisabledCapabilities {
		override[strings.TrimSpace(capability)] = false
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

func startOptions(
	active *run,
	reviewThreadID string,
	systemPrompt prompts.SystemPromptComposition,
	onVerified func([]agenttool.Mutation, agenttool.Verification),
) agentrun.Options {
	traceID := strings.TrimSpace(active.policy.TraceID)
	if traceID == "" && active.task != nil {
		traceID = active.task.ID()
	}
	options := runtimeOptions(active.binding, traceID)
	options.AutomationTaskID = strings.TrimSpace(active.policy.OriginID)
	options.ReviewThreadID = strings.TrimSpace(reviewThreadID)
	options.IdleTimeout = appagentruntime.IdleTimeout(active.runtime.Config)
	options.ToolResultMaxBytes = appagentruntime.ToolResultMaxBytes(active.runtime.Config)
	options.SystemPromptLog = systemPrompt
	options.OnMutationsVerified = func(_ context.Context, mutations []agenttool.Mutation, verification agenttool.Verification) {
		onVerified(mutations, verification)
	}
	return options
}

// SubmitCommand targets one exact Project conversation. A command from
// another tab cannot steer, queue into, or abort this binding.
func (service *Service) SubmitCommand(ctx context.Context, binding Binding, command agentruntime.Command) (agentrun.CommandReceipt, error) {
	var err error
	binding, err = service.ResolveBinding(binding)
	if err != nil {
		return agentrun.CommandReceipt{}, err
	}
	active := service.activeRun(binding)
	if active != nil && active.kind == compactionRun && !active.task.Finished() {
		return agentrun.CommandReceipt{}, agentruntime.ErrOperationActive
	}
	taskID := ""
	var emit func(agentrun.Event)
	if active != nil && active.task != nil && !active.task.Finished() {
		taskID, emit = active.task.ID(), active.task.Emit
	}
	bound, err := service.agentSession(ctx, binding, taskID)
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

func (service *Service) prepareCommandExecution(ctx context.Context, active *run, request chatagent.ChatRequest) (agentexecution.Cycle, error) {
	runtime, resolved, err := conversationapp.Prepare(ctx, active.runtime, request)
	if err != nil {
		return agentexecution.Cycle{}, err
	}
	if err := applyTurnPolicy(&runtime, active.policy); err != nil {
		return agentexecution.Cycle{}, err
	}
	agentHost, err := service.host.ProjectAgentHostCapabilities(ctx, runtime.ProjectType, &runtime.Config, runtime.AgentKind)
	if err != nil {
		return agentexecution.Cycle{}, err
	}
	builtAgent, err := appagentruntime.BuildConversationAgent(
		ctx, &runtime.Config, runtime.State, runtime.IDETeller, runtime.AgentKind,
		agentHost,
	)
	if err != nil {
		return agentexecution.Cycle{}, err
	}
	systemPrompt := builtAgent.Composition
	conversation := conversationapp.ProjectConversation(runtime, resolved)
	options := startOptions(active, "", systemPrompt, func(mutations []agenttool.Mutation, verification agenttool.Verification) {
		if service.host != nil {
			service.host.OnVerifiedMutations(context.WithoutCancel(ctx), "agent_chat_post_run", runtime.VersionService, runtime.Config, mutations, verification)
		}
	})
	options = conversationapp.BindReviewFeedback(options, runtime, resolved)
	return agentexecution.Cycle{
		Definition: builtAgent.Definition, Conversation: conversation, BookService: runtime.BookService,
		Request: resolved, Options: options,
	}, nil
}
