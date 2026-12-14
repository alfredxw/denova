package execution

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"

	agentchat "denova/internal/agents/chat"
	agentlifecycle "denova/internal/agents/lifecycle"
	agentrun "denova/internal/agents/run"
	agenttool "denova/internal/agents/tool"
	agenttoolruntime "denova/internal/agents/toolruntime"

	"github.com/alfredxw/denova/agent"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
)

// Run admits and waits for one prepared durable cycle.
func (rt *Runtime) Run(ctx context.Context, request StartRequest) agentrun.Outcome {
	accepted, err := rt.Start(ctx, request)
	if err != nil {
		emitExecutionError(request.Emit, err)
		return agentrun.NewOutcome(agentrun.OutcomeFailed, err, err.Error(), "", "")
	}
	return accepted.Wait(ctx)
}

// Start durably accepts a prepared initial cycle and returns before model settlement.
func (rt *Runtime) Start(ctx context.Context, request StartRequest) (_ *Operation, err error) {
	if !rt.ready() {
		return nil, ErrUnavailable
	}
	cycle, commandID, key, sessionHandle, err := rt.prepareStartSession(ctx, request.Cycle, true)
	if err != nil {
		return nil, err
	}
	reg := &cycleRegistration{
		cycle: &cycle, request: cycle.Request, options: cycle.Options, emit: request.Emit,
		commandKind:    CommandStartTurn,
		projector:      agentchat.NewPublicEventProjector(cycle.Conversation, cycle.Request, cycle.Options, request.Emit),
		projectorBound: cycle.Conversation != nil,
	}
	input, err := agentlifecycle.TurnInput(agentlifecycle.TurnStart, cycle.Request, cycle.Options)
	if err != nil {
		return nil, err
	}
	rt.inputMu.Lock()
	defer rt.inputMu.Unlock()
	registered := rt.registerInput(key, commandID, reg)
	defer func() {
		if err != nil {
			rt.forgetRegistration(key, commandID, reg)
		}
	}()
	publicRun, err := sessionHandle.Run(ctx, input)
	if err != nil {
		return nil, err
	}
	handle := rt.trackRun(sessionHandle, publicRun, registered, "")
	return &Operation{runtime: rt, handle: handle, receipt: mapRunReceipt(publicRun)}, nil
}

type inspectionRegContextKey struct{}

type inspectionReg struct {
	session      string
	registration *cycleRegistration
}

// Inspect assembles the exact provider-neutral request for a prospective start
// cycle without admitting a command, invoking a provider/tool, or publishing events.
func (rt *Runtime) Inspect(ctx context.Context, cycle Cycle) (agent.Inspection, error) {
	if !rt.ready() {
		return agent.Inspection{}, ErrUnavailable
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cycle, _, key, sessionHandle, err := rt.prepareStartSession(ctx, cycle, false)
	if err != nil {
		return agent.Inspection{}, err
	}
	reg := &cycleRegistration{cycle: &cycle, request: cycle.Request, options: cycle.Options, commandKind: CommandStartTurn}
	canonical, err := agentsession.CanonicalKey(key)
	if err != nil {
		return agent.Inspection{}, err
	}
	ctx = context.WithValue(ctx, inspectionRegContextKey{}, inspectionReg{session: canonical, registration: reg})
	input, err := agentlifecycle.TurnInput(agentlifecycle.TurnStart, cycle.Request, cycle.Options)
	if err != nil {
		return agent.Inspection{}, err
	}
	return sessionHandle.Inspect(ctx, input)
}

func inspectionRegistrationFromContext(ctx context.Context, key agentsession.Key, data agentlifecycle.TurnHostData) (*cycleRegistration, error) {
	value, ok := ctx.Value(inspectionRegContextKey{}).(inspectionReg)
	if !ok || value.registration == nil || value.registration.cycle == nil {
		return nil, errors.New("Denova public Agent inspection has no ephemeral cycle registration")
	}
	canonical, err := agentsession.CanonicalKey(key)
	if err != nil {
		return nil, err
	}
	if canonical != value.session {
		return nil, errors.New("Denova public Agent inspection Session changed during preparation")
	}
	cycle := *value.registration.cycle
	want := agentchat.CallerView(cycle.Request)
	if strings.TrimSpace(want.CommandID) != strings.TrimSpace(data.Caller.CommandID) ||
		RequestSemanticFingerprint(cycle.Request) != RequestSemanticFingerprint(data.ChatRequest()) ||
		cycle.Request.InputVisibility != data.InputVisibility {
		return nil, fmt.Errorf("Denova public Agent inspection input does not match its ephemeral cycle")
	}
	return value.registration, nil
}

func (rt *Runtime) prepareStartSession(ctx context.Context, cycle Cycle, requireCommandID bool) (Cycle, string, agentsession.Key, *agent.Session, error) {
	workspace := cycle.Options.Workspace
	if cycle.BookService != nil {
		workspace = cycle.BookService.Workspace()
	}
	cycle.Options = cycle.Options.Normalize(workspace)
	cycle.Request = agentchat.CaptureChatRequestCallerInput(cycle.Request)
	commandID := strings.TrimSpace(cycle.Request.CommandID)
	if requireCommandID && commandID == "" {
		return Cycle{}, "", agentsession.Key{}, nil, errors.New("Denova public Agent Start requires command_id")
	}
	if commandID != "" {
		if err := agentrun.ValidateCommandID(commandID); err != nil {
			return Cycle{}, "", agentsession.Key{}, nil, err
		}
	}
	key, err := agentrun.AgentSessionKeyForOptions(cycle.Options)
	if err != nil {
		return Cycle{}, "", agentsession.Key{}, nil, err
	}
	sessionHandle, err := rt.agent.Session(ctx, key)
	if err != nil {
		return Cycle{}, "", agentsession.Key{}, nil, err
	}
	if err := loadCanonicalMessages(ctx, sessionHandle, cycle.Conversation); err != nil {
		return Cycle{}, "", agentsession.Key{}, nil, err
	}
	return cycle, commandID, key, sessionHandle, nil
}

func loadCanonicalMessages(ctx context.Context, session *agent.Session, conversation agentchat.Conversation) error {
	source, ok := conversation.(CanonicalMessageSource)
	if !ok {
		return nil
	}
	var err error
	if history, ok := source.(agentcanonical.CanonicalHistorySource); ok {
		err = session.LoadCanonicalHistory(ctx, history)
	} else {
		var messages []*agentschema.Message
		if messages, err = source.CanonicalMessages(ctx); err == nil {
			err = session.LoadCanonicalMessages(ctx, messages)
		}
	}
	if err != nil {
		if errors.Is(err, agentcanonical.ErrInvalidCanonicalMessages) {
			key := session.Key()
			slog.ErrorContext(ctx, "[agent] rejected invalid canonical history for Session",
				"session_namespace", key.Namespace, "session_id", key.ID, "error", err)
		}
		return err
	}
	return nil
}

// SubmitCommand accepts one command without waiting for its selected run to settle.
func (rt *Runtime) SubmitCommand(ctx context.Context, spec CommandRequest) (_ agentrun.CommandReceipt, err error) {
	if !rt.ready() {
		return agentrun.CommandReceipt{}, ErrUnavailable
	}
	spec.Options = spec.Options.Normalize(spec.Options.Workspace)
	key, err := agentrun.AgentSessionKeyForOptions(spec.Options)
	if err != nil {
		return agentrun.CommandReceipt{}, err
	}
	commandID := strings.TrimSpace(spec.CommandID)
	if commandID == "" {
		return agentrun.CommandReceipt{}, errors.New("Denova public Agent command requires command_id")
	}
	if err := agentrun.ValidateCommandID(commandID); err != nil {
		return agentrun.CommandReceipt{}, err
	}
	spec.Request.CommandID = commandID
	spec.Request = agentchat.CaptureChatRequestCallerInput(spec.Request)
	sessionHandle, err := rt.agent.Session(ctx, key)
	if err != nil {
		return agentrun.CommandReceipt{}, err
	}
	runID := firstNonEmpty(string(spec.OperationID), string(spec.AfterOperationID))
	attached, found, err := sessionHandle.AttachRun(ctx, runID)
	if err != nil {
		return agentrun.CommandReceipt{}, err
	}
	if !found {
		return agentrun.CommandReceipt{}, agentschema.ErrNoActiveRun
	}
	switch spec.Kind {
	case CommandSuspend:
		suspension, err := rt.agent.SuspendTree(ctx, key, agent.SuspendRequest{
			RunID: attached.ID(), Reason: spec.Reason, IdempotencyKey: commandID,
		})
		if err != nil {
			return agentrun.CommandReceipt{}, err
		}
		return mapCommandReceipt(suspension.Receipt), nil
	case CommandAbort:
		receipt, err := rt.agent.AbortTree(ctx, key, agentevent.AbortRequest{Reason: spec.Reason, IdempotencyKey: commandID})
		if err != nil {
			return agentrun.CommandReceipt{}, err
		}
		return mapCommandReceipt(receipt), nil
	case CommandSteerQueued, CommandCancelQueued:
		return rt.submitQueueControl(ctx, sessionHandle, key, spec, commandID)
	}
	turnKind, err := turnKindForCommand(spec.Kind)
	if err != nil {
		return agentrun.CommandReceipt{}, err
	}
	input, err := agentlifecycle.TurnInput(turnKind, spec.Request, spec.Options)
	if err != nil {
		return agentrun.CommandReceipt{}, err
	}
	reg := &cycleRegistration{request: spec.Request, options: spec.Options, emit: spec.Emit, commandKind: spec.Kind}
	rt.inputMu.Lock()
	defer rt.inputMu.Unlock()
	registered := reg
	_, known, err := sessionHandle.Queued(ctx, commandID)
	if err != nil {
		return agentrun.CommandReceipt{}, err
	}
	if !known {
		registered = rt.registerInput(key, commandID, reg)
	}
	defer func() {
		if err != nil {
			rt.forgetRegistration(key, commandID, reg)
		}
	}()
	switch spec.Kind {
	case CommandSteer:
		receipt, err := attached.Steer(ctx, input)
		if err != nil {
			return agentrun.CommandReceipt{}, err
		}
		return mapCommandReceipt(receipt), nil
	case CommandFollowUp:
		queued, err := sessionHandle.Queue(ctx, input)
		if err != nil {
			return agentrun.CommandReceipt{}, err
		}
		return mapCommandReceipt(queued.Receipt()), nil
	case CommandNextTurn:
		receipt, err := sessionHandle.FollowUp(ctx, input)
		if err != nil {
			return agentrun.CommandReceipt{}, err
		}
		next, found, err := sessionHandle.AttachRun(ctx, receipt.RunID)
		if err != nil || !found {
			return agentrun.CommandReceipt{}, errors.Join(err, agentschema.ErrNoActiveRun)
		}
		rt.trackRun(sessionHandle, next, registered, attached.ID())
		return mapCommandReceipt(receipt), nil
	default:
		return agentrun.CommandReceipt{}, fmt.Errorf("unsupported Denova public Agent command %q", spec.Kind)
	}
}

func (rt *Runtime) submitQueueControl(ctx context.Context, sessionHandle *agent.Session, key agentsession.Key, spec CommandRequest, commandID string) (agentrun.CommandReceipt, error) {
	wrapQueueErr := func(err error) error {
		if errors.Is(err, agent.ErrInputConsumed) || errors.Is(err, agent.ErrInputCancelled) {
			return fmt.Errorf("%w: %w", agentrun.ErrQueueConflict, err)
		}
		return err
	}
	queued, found, err := sessionHandle.Queued(ctx, string(spec.TargetCommandID))
	if err != nil {
		return agentrun.CommandReceipt{}, wrapQueueErr(err)
	}
	if !found {
		return agentrun.CommandReceipt{}, agentrun.ErrQueueConflict
	}
	control := agentevent.QueueControlRequest{IdempotencyKey: commandID, Reason: spec.Reason}
	var receipt agentevent.CommandReceipt
	if spec.Kind == CommandSteerQueued {
		receipt, err = queued.Interrupt(ctx, control)
	} else {
		rt.inputMu.Lock()
		reg := rt.registration(key, string(spec.TargetCommandID))
		receipt, err = queued.Cancel(ctx, control)
		if err == nil {
			rt.forgetRegistration(key, string(spec.TargetCommandID), reg)
		}
		rt.inputMu.Unlock()
	}
	if err != nil {
		return agentrun.CommandReceipt{}, wrapQueueErr(err)
	}
	return mapCommandReceipt(receipt), nil
}

func (rt *Runtime) trackRun(sessionHandle *agent.Session, publicRun *agent.Run, reg *cycleRegistration, parentRunID string) *runHandle {
	rt.mu.RLock()
	existing := rt.runs[publicRun.ID()]
	rt.mu.RUnlock()
	if existing != nil && existing.run == publicRun {
		return existing
	}
	trace := traceForRun(reg, publicRun.ID())
	handle := &runHandle{session: sessionHandle, run: publicRun, registration: reg, trace: trace, done: make(chan struct{})}
	rt.mu.Lock()
	rt.runs[publicRun.ID()] = handle
	if parentRunID != "" {
		rt.successors[parentRunID] = handle
	}
	rt.mu.Unlock()
	go func() {
		defer close(handle.done)
		defer rt.releaseRun(handle)
		defer func() {
			if err := trace.close(); err != nil {
				slog.Warn("[agent-public-runtime] close run trace failed", "run_id", publicRun.ID(), "error", err)
			}
		}()
		defer func() {
			if recovered := recover(); recovered != nil {
				slog.Error("[agent-public-runtime] event projection panicked", "run_id", publicRun.ID(), "panic", recovered)
			}
		}()
		currentCycle := 0
		for event := range publicRun.Events() {
			if started, ok := event.Payload.(agentevent.RunStarted); ok {
				currentCycle = started.Cycle
				if startedReg := rt.bindStartedCycleRegistration(publicRun.ID(), sessionHandle.Key(), started, reg); startedReg != nil {
					startedReg.projectOrDeferRunStarted(event.RunID, started)
				}
			}
			cycleReg := rt.cycleRegistration(publicRun.ID(), currentCycle, reg)
			if err := trace.record(cycleReg, event); err != nil {
				slog.Warn("[agent-public-runtime] record run trace failed", "run_id", publicRun.ID(), "error", err)
			}
			if projector := projectorForRegistration(cycleReg); projector != nil {
				projector.Project(event)
			}
			handle.markProcessed(event.Cursor)
		}
	}()
	return handle
}

func (handle *runHandle) markProcessed(cursor agentevent.Cursor) {
	if handle == nil || cursor == 0 {
		return
	}
	handle.progressMu.Lock()
	if cursor > handle.processedCursor {
		handle.processedCursor = cursor
		if handle.progressChanged != nil {
			close(handle.progressChanged)
			handle.progressChanged = nil
		}
	}
	handle.progressMu.Unlock()
}

func (handle *runHandle) waitProcessed(ctx context.Context, target agentevent.Cursor) error {
	if handle == nil || target == 0 {
		return nil
	}
	for {
		handle.progressMu.Lock()
		if handle.processedCursor >= target {
			handle.progressMu.Unlock()
			return nil
		}
		if handle.progressChanged == nil {
			handle.progressChanged = make(chan struct{})
		}
		waitCh := handle.progressChanged
		handle.progressMu.Unlock()
		select {
		case <-waitCh:
		case <-handle.done:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (rt *Runtime) waitRunProjection(ctx context.Context, runID string) error {
	if rt == nil || runID == "" {
		return nil
	}
	rt.mu.RLock()
	handle := rt.runs[runID]
	rt.mu.RUnlock()
	if handle == nil || handle.run == nil {
		return nil
	}
	return handle.waitProcessed(ctx, handle.run.EventCursor())
}

func (rt *Runtime) bindStartedCycleRegistration(runID string, key agentsession.Key, started agentevent.RunStarted, fallback *cycleRegistration) *cycleRegistration {
	reg := rt.registration(key, started.CommandID)
	if reg == nil {
		reg = fallback
	}
	if reg == nil || started.Cycle <= 0 {
		return reg
	}
	rt.mu.Lock()
	if rt.cycles[runID] == nil {
		rt.cycles[runID] = make(map[int]*cycleRegistration)
	}
	rt.cycles[runID][started.Cycle] = reg
	rt.mu.Unlock()
	return reg
}

func (reg *cycleRegistration) projectOrDeferRunStarted(runID string, started agentevent.RunStarted) {
	reg.mu.Lock()
	projector := reg.projector
	if projector == nil {
		reg.pendingRunStart = &pendingRunStart{runID: runID, started: started}
		reg.mu.Unlock()
		return
	}
	commandID := firstNonEmpty(started.CommandID, reg.request.CommandID)
	delivery := firstNonEmpty(started.Delivery, string(reg.commandKind))
	reg.mu.Unlock()
	projector.ProjectRunStarted(runID, started.Cycle, commandID, delivery, started.StartedAt)
}

func (rt *Runtime) cycleRegistration(runID string, cycle int, fallback *cycleRegistration) *cycleRegistration {
	rt.mu.RLock()
	reg := rt.cycles[runID][cycle]
	rt.mu.RUnlock()
	if reg == nil {
		return fallback
	}
	return reg
}

func projectorForRegistration(reg *cycleRegistration) *agentchat.PublicEventProjector {
	if reg == nil {
		return nil
	}
	reg.mu.RLock()
	defer reg.mu.RUnlock()
	return reg.projector
}

func (rt *Runtime) wait(ctx context.Context, handle *runHandle) agentrun.Outcome {
	if ctx == nil {
		ctx = context.Background()
	}
	for current := handle; current != nil; {
		result, err := current.run.Wait(ctx)
		if ctx.Err() != nil {
			_, abortErr := rt.agent.AbortTree(context.Background(), current.session.Key(), agentevent.AbortRequest{Reason: "Denova display task was cancelled"})
			if abortErr != nil && !errors.Is(abortErr, agentschema.ErrRunSettled) && !errors.Is(abortErr, agentschema.ErrAgentClosed) {
				return agentrun.NewOutcome(agentrun.OutcomeFailed, abortErr, abortErr.Error(), "", "")
			}
			result, err = current.run.Wait(context.Background())
		}
		select {
		case <-current.done:
		case <-ctx.Done():
			return agentrun.NewOutcome(agentrun.OutcomeAborted, ctx.Err(), ctx.Err().Error(), "", "")
		}
		registrations := current.completedRegistrations
		content, thinking := latestProjectedOutput(registrations)
		outcome := publicResultOutcome(result, err, content, thinking)
		if outcome.Status != agentrun.OutcomeCompleted {
			flushCycleProjectors(registrations, result.Status, result.Reason, true)
			return outcome
		}
		for _, item := range registrations {
			item.registration.verifyMutations(ctx)
		}
		if reg := current.registration; reg != nil {
			reg.mu.RLock()
			cycle := reg.cycle
			reg.mu.RUnlock()
			if cycle != nil && cycle.Successor != nil {
				if successorErr := cycle.Successor(ctx, agentrun.OperationID(current.run.ID()), outcome); successorErr != nil {
					return agentrun.NewOutcome(agentrun.OutcomeFailed, successorErr, successorErr.Error(), content, thinking)
				}
			}
		}
		rt.mu.Lock()
		next := rt.successors[current.run.ID()]
		delete(rt.successors, current.run.ID())
		rt.mu.Unlock()
		if next == nil {
			flushCycleProjectors(registrations, result.Status, result.Reason, true)
			return outcome
		}
		flushCycleProjectors(registrations, result.Status, result.Reason, false)
		current = next
	}
	return agentrun.NewOutcome(agentrun.OutcomeFailed, errors.New("Denova public Agent run disappeared"), "run disappeared", "", "")
}

type cycleRegistrationAt struct {
	cycle        int
	registration *cycleRegistration
}

func (rt *Runtime) runCycleRegistrations(runID string, fallback *cycleRegistration) []cycleRegistrationAt {
	rt.mu.RLock()
	byCycle := rt.cycles[runID]
	result := make([]cycleRegistrationAt, 0, len(byCycle)+1)
	for cycle, reg := range byCycle {
		if reg != nil {
			result = append(result, cycleRegistrationAt{cycle: cycle, registration: reg})
		}
	}
	rt.mu.RUnlock()
	if len(result) == 0 && fallback != nil {
		result = append(result, cycleRegistrationAt{cycle: 0, registration: fallback})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].cycle < result[j].cycle })
	return result
}

func latestProjectedOutput(registrations []cycleRegistrationAt) (string, string) {
	for index := len(registrations) - 1; index >= 0; index-- {
		if projector := projectorForRegistration(registrations[index].registration); projector != nil {
			if content, thinking := projector.Output(); content != "" || thinking != "" {
				return content, thinking
			}
		}
	}
	return "", ""
}

func flushCycleProjectors(registrations []cycleRegistrationAt, status agent.ResultStatus, reason string, terminal bool) {
	for index, item := range registrations {
		projector := projectorForRegistration(item.registration)
		if projector == nil {
			continue
		}
		if index != len(registrations)-1 {
			projector.Flush()
		} else if terminal {
			projector.Finalize(status, reason)
		} else {
			projector.SummarizeRun(status)
		}
	}
}

func (reg *cycleRegistration) recordMutation(request agentcanonical.EffectRequest, mutation agenttool.Mutation) {
	if reg == nil {
		return
	}
	id := strings.TrimSpace(request.ID)
	if id == "" {
		return
	}
	reg.mu.Lock()
	defer reg.mu.Unlock()
	if reg.mutations == nil {
		reg.mutations = make(map[string]agenttool.Mutation)
	}
	if _, exists := reg.mutations[id]; exists {
		return
	}
	mutation.LoreItemIDs = append([]string(nil), mutation.LoreItemIDs...)
	mutation.DeletedLoreItemIDs = append([]string(nil), mutation.DeletedLoreItemIDs...)
	reg.mutations[id] = mutation
	reg.mutationOrder = append(reg.mutationOrder, id)
}

func (reg *cycleRegistration) verifyMutations(ctx context.Context) {
	if reg == nil {
		return
	}
	reg.mu.Lock()
	if reg.verificationDone {
		reg.mu.Unlock()
		return
	}
	reg.verificationDone = true
	mutations := make([]agenttool.Mutation, 0, len(reg.mutationOrder))
	for _, id := range reg.mutationOrder {
		mutations = append(mutations, reg.mutations[id])
	}
	cycle, options, projector := reg.cycle, reg.options, reg.projector
	reg.mu.Unlock()
	if len(mutations) == 0 || cycle == nil {
		return
	}
	verification := agenttoolruntime.ApplyMutationWarnings(options, agenttool.VerifyPostRunMutations(cycle.BookService, mutations), nil)
	if projector != nil && (verification.Mutations > 0 || len(verification.Warnings) > 0) {
		projector.EmitProduct(agentrun.Event{Type: "post_run_verification", Data: verification})
		projector.EmitProduct(agentrun.Event{Type: "verification", Data: verification})
	}
	if options.OnMutationsVerified != nil {
		func() {
			defer func() {
				if recovered := recover(); recovered != nil {
					slog.ErrorContext(ctx, "[agent-public-runtime] mutation verification callback panicked", "panic", recovered)
				}
			}()
			options.OnMutationsVerified(context.WithoutCancel(ctx), mutations, verification)
		}()
	}
}

func (rt *Runtime) releaseRun(handle *runHandle) {
	registrations := rt.runCycleRegistrations(handle.run.ID(), handle.registration)
	handle.completedRegistrations = registrations
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.runs[handle.run.ID()] != handle {
		return
	}
	delete(rt.runs, handle.run.ID())
	delete(rt.cycles, handle.run.ID())
	for key, reg := range rt.registrations {
		for _, item := range registrations {
			if reg == item.registration {
				delete(rt.registrations, key)
				break
			}
		}
	}
}

func commandKindFromTurn(kind agentlifecycle.TurnKind) CommandKind {
	switch kind {
	case agentlifecycle.TurnStart:
		return CommandStartTurn
	case agentlifecycle.TurnSteer:
		return CommandSteer
	case agentlifecycle.TurnFollowUp:
		return CommandFollowUp
	case agentlifecycle.TurnNext:
		return CommandNextTurn
	default:
		return ""
	}
}

func turnKindForCommand(kind CommandKind) (agentlifecycle.TurnKind, error) {
	switch kind {
	case CommandStartTurn:
		return agentlifecycle.TurnStart, nil
	case CommandSteer:
		return agentlifecycle.TurnSteer, nil
	case CommandFollowUp:
		return agentlifecycle.TurnFollowUp, nil
	case CommandNextTurn:
		return agentlifecycle.TurnNext, nil
	default:
		return "", fmt.Errorf("command %q does not carry a Denova Agent turn", kind)
	}
}

func optionsForBinding(binding agentrun.RuntimeBinding, data agentlifecycle.TurnHostData) agentrun.Options {
	return agentrun.Options{
		AgentKind: binding.AgentKind, ProjectID: binding.ProjectID,
		AutomationTaskID: data.AutomationID, SessionID: binding.SessionID,
		ReviewThreadID: data.ReviewThreadID, StoryID: binding.StoryID,
		BranchID: binding.BranchID, TurnID: data.TurnID,
		MaintenanceTask: data.MaintenanceTask, Workspace: binding.Workspace,
		Mode: data.Mode, WriteMode: data.WriteMode, WriteScope: data.WriteScope,
		RestoreData: data.RestoreData,
	}.Normalize(binding.Workspace)
}

func capabilityIdentity(kind string, value any) agentschema.CapabilityIdentity {
	encoded, _ := json.Marshal(value)
	digest := sha256.Sum256(encoded)
	return agentschema.CapabilityIdentity{Kind: kind, Version: 1, ConfigHash: hex.EncodeToString(digest[:])}
}

func denovaCanonicalIdentity(key agentsession.Key) agentschema.CapabilityIdentity {
	return capabilityIdentity("denova.canonical", key)
}

func publicResultOutcome(result agent.Result, err error, content, thinking string) agentrun.Outcome {
	status := agentrun.OutcomeFailed
	switch result.Status {
	case agentschema.ResultCompleted:
		status = agentrun.OutcomeCompleted
	case agentschema.ResultAborted:
		status = agentrun.OutcomeAborted
	case agentschema.ResultSuspended:
		status = agentrun.OutcomeSuspended
	}
	return agentrun.NewOutcome(status, err, result.Reason, content, thinking)
}

func mapRunReceipt(run *agent.Run) agentrun.CommandReceipt {
	if run == nil {
		return agentrun.CommandReceipt{}
	}
	return mapCommandReceipt(run.Receipt())
}

func mapCommandReceipt(receipt agentevent.CommandReceipt) agentrun.CommandReceipt {
	return agentrun.CommandReceipt{
		CommandID: agentrun.CommandID(receipt.CommandID), OperationID: agentrun.OperationID(receipt.RunID),
		Cursor: agentrun.Cursor(receipt.Cursor),
	}
}
