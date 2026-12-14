package execution

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"

	agentchat "denova/internal/agents/chat"
	agentlifecycle "denova/internal/agents/lifecycle"
	agentrun "denova/internal/agents/run"

	"github.com/alfredxw/denova/agent"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

const (
	RuntimeRecoveryRequiredEventType = "runtime_recovery_required"
	RuntimeRecoveryRequiredEventCode = "agent_runtime.recovery_required"
)

// ErrRecoveryActionChanged means the selected server-derived action is no longer current.
var ErrRecoveryActionChanged = errors.New("Agent runtime recovery action changed")

type RuntimeRecoveryActionKind string

const (
	RuntimeRecoveryAttach RuntimeRecoveryActionKind = "start_turn"
	RuntimeRecoveryResume RuntimeRecoveryActionKind = "resume"
	RuntimeRecoveryAbort  RuntimeRecoveryActionKind = "abort"
)

// RuntimeRecoveryAction names accepted work without exposing the private restore payload.
type RuntimeRecoveryAction struct {
	Kind        RuntimeRecoveryActionKind
	ActionID    string
	CommandID   agentrun.CommandID
	OperationID agentrun.OperationID
}

type RuntimeRecoveryDisplayMetadata struct {
	Message              string
	RegenerateFromTurnID string
	Attachments          []agentschema.Attachment
}

func RuntimeRecoveryActions(snapshot agentrun.RuntimeStatus) []RuntimeRecoveryAction {
	if snapshot.Phase == agentrun.RunPhaseSuspended && snapshot.ActiveOperation != "" {
		id := strconv.FormatUint(uint64(snapshot.Cursor), 10)
		return []RuntimeRecoveryAction{
			{Kind: RuntimeRecoveryResume, ActionID: id, CommandID: snapshot.ActiveCommandID, OperationID: snapshot.ActiveOperation},
			{Kind: RuntimeRecoveryAbort, ActionID: id, CommandID: snapshot.ActiveCommandID, OperationID: snapshot.ActiveOperation},
		}
	}
	if snapshot.Phase == agentrun.RunPhaseRunning && snapshot.ActiveOperation != "" {
		return []RuntimeRecoveryAction{{
			Kind: RuntimeRecoveryAttach, CommandID: snapshot.ActiveCommandID, OperationID: snapshot.ActiveOperation,
		}}
	}
	return nil
}

// RecoveryObservation observes accepted work without executing it. Resume
// performs the selected attach, continue, or cancel action explicitly.
type RecoveryObservation struct {
	runtime     *Runtime
	session     *agent.Session
	observation agentevent.Observation
	initial     agentevent.SessionSnapshot
	binding     agentrun.RuntimeBinding
	options     agentrun.Options
	handle      *runHandle
	cancel      context.CancelFunc

	mu                sync.Mutex
	terminalDelivered bool
	aborted           bool
}

func (rt *Runtime) OpenRecoveryObservation(ctx context.Context, options agentrun.Options) (*RecoveryObservation, error) {
	sess, binding, err := rt.openSession(ctx, options)
	if err != nil {
		return nil, err
	}
	observeCtx, cancel := context.WithCancel(rt.lifecycle)
	observation, err := sess.Observe(observeCtx, 0)
	if err != nil {
		cancel()
		return nil, err
	}
	return &RecoveryObservation{
		runtime: rt, session: sess, observation: observation, initial: observation.Snapshot,
		binding: binding, options: options.Normalize(options.Workspace), cancel: cancel,
	}, nil
}

func (r *RecoveryObservation) Close() {
	if r == nil {
		return
	}
	r.mu.Lock()
	cancel := r.cancel
	r.cancel = nil
	r.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (r *RecoveryObservation) InitialStatus() agentrun.RuntimeStatus {
	if r == nil {
		return agentrun.RuntimeStatus{}
	}
	return buildRuntimeStatus(r.binding, r.initial)
}

func (r *RecoveryObservation) CurrentStatus(ctx context.Context) (agentrun.RuntimeStatus, error) {
	if r == nil || r.session == nil {
		return agentrun.RuntimeStatus{}, ErrRuntimeProjectionUnavailable
	}
	snapshot, err := r.session.Snapshot(ctx)
	if err != nil {
		return agentrun.RuntimeStatus{}, err
	}
	return buildRuntimeStatus(r.binding, snapshot), nil
}

// DisplayMetadata resolves the product display identity from the active Run.
func (r *RecoveryObservation) DisplayMetadata(ctx context.Context, action RuntimeRecoveryAction) (RuntimeRecoveryDisplayMetadata, error) {
	if r == nil || r.session == nil {
		return RuntimeRecoveryDisplayMetadata{}, ErrRuntimeProjectionUnavailable
	}
	input, found, err := r.session.RunInput(ctx, string(action.OperationID))
	if err != nil || !found {
		return RuntimeRecoveryDisplayMetadata{}, err
	}
	attachments := append([]agentschema.Attachment(nil), input.Attachments...)
	for i := range attachments {
		attachments[i].Path, attachments[i].SHA256 = "", ""
	}
	data, err := agentlifecycle.DecodeTurnHostData(input)
	if err != nil {
		return RuntimeRecoveryDisplayMetadata{Message: input.Text, Attachments: attachments}, nil
	}
	displayMessage := strings.TrimSpace(data.Caller.DisplayMessage)
	if displayMessage == "" && data.InputVisibility != agentrun.InputModelOnly {
		displayMessage = strings.TrimSpace(data.Caller.Message)
	}
	return RuntimeRecoveryDisplayMetadata{
		Message: displayMessage, RegenerateFromTurnID: data.TurnID, Attachments: attachments,
	}, nil
}

func (r *RecoveryObservation) Resume(ctx context.Context, action RuntimeRecoveryAction, taskID string, emit func(agentrun.Event)) (agentrun.CommandReceipt, error) {
	if r == nil || r.runtime == nil || r.session == nil {
		return agentrun.CommandReceipt{}, ErrRuntimeProjectionUnavailable
	}
	status, err := r.CurrentStatus(ctx)
	if err != nil {
		return agentrun.CommandReceipt{}, err
	}
	if !slices.Contains(RuntimeRecoveryActions(status), action) {
		return agentrun.CommandReceipt{}, fmt.Errorf("%w: kind=%q action_id=%q operation_id=%q",
			ErrRecoveryActionChanged, action.Kind, action.ActionID, action.OperationID)
	}
	options := r.options
	options.TaskID = strings.TrimSpace(taskID)
	r.mu.Lock()
	r.terminalDelivered = false
	r.mu.Unlock()
	routedEmit := func(event agentrun.Event) {
		if event.Type == "done" || event.Type == "aborted" || event.Type == "error" || event.Type == "suspended" {
			r.mu.Lock()
			r.terminalDelivered = true
			r.mu.Unlock()
		}
		if emit != nil {
			emit(event)
		}
	}
	switch action.Kind {
	case RuntimeRecoveryResume:
		handle, err := r.runtime.resumeRun(ctx, r.session, r.binding, action, options, routedEmit)
		if err != nil {
			return agentrun.CommandReceipt{}, err
		}
		r.mu.Lock()
		r.handle = handle
		r.mu.Unlock()
		return mapRunReceipt(handle.run), nil
	case RuntimeRecoveryAbort:
		receipt, err := r.runtime.agent.AbortTree(ctx, r.session.Key(), agentevent.AbortRequest{
			Reason: agentrun.AbortReasonUserRequested, IdempotencyKey: "abort:" + string(action.OperationID) + ":" + action.ActionID,
		})
		if err != nil {
			return agentrun.CommandReceipt{}, err
		}
		r.mu.Lock()
		r.aborted = true
		r.mu.Unlock()
		return mapCommandReceipt(receipt), nil
	default:
		reg := r.runtime.bindRecoveryRoute(r.session.Key(), string(action.CommandID), options, routedEmit)
		attached, found, err := r.session.AttachRun(ctx, string(action.OperationID))
		if err != nil {
			return agentrun.CommandReceipt{}, err
		}
		if !found {
			return agentrun.CommandReceipt{}, agentschema.ErrNoActiveRun
		}
		r.mu.Lock()
		r.handle = r.runtime.trackRun(r.session, attached, reg, "")
		r.mu.Unlock()
		return mapRunReceipt(attached), nil
	}
}

// Wait follows the in-process Agent Session and supplies exactly one terminal display event.
func (r *RecoveryObservation) Wait(ctx context.Context, emit func(agentrun.Event)) agentrun.Outcome {
	if r == nil || r.runtime == nil || r.session == nil {
		return agentrun.NewOutcome(agentrun.OutcomeFailed, ErrRuntimeProjectionUnavailable, ErrRuntimeProjectionUnavailable.Error(), "", "")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	r.mu.Lock()
	handle, aborted, initial := r.handle, r.aborted, r.initial
	r.mu.Unlock()
	if aborted {
		outcome := agentrun.NewOutcome(agentrun.OutcomeAborted, nil, agentrun.AbortReasonUserRequested, "", "")
		emitRecoveryTerminal(emit, outcome)
		return outcome
	}
	if handle != nil {
		outcome := r.runtime.wait(ctx, handle)
		r.mu.Lock()
		terminalDelivered := r.terminalDelivered
		r.mu.Unlock()
		if !terminalDelivered && !r.runtime.runTerminalProjected(handle) {
			emitRecoveryTerminal(emit, outcome)
		}
		return outcome
	}
	if initial.ActiveRunID == "" && len(initial.QueuedRuns) == 0 && len(initial.RecentRuns) > 0 {
		settled := initial.RecentRuns[len(initial.RecentRuns)-1]
		outcome := publicResultOutcome(agent.Result{Status: settled.Status, Reason: settled.Reason}, nil, "", "")
		emitRecoveryTerminal(emit, outcome)
		return outcome
	}
	for {
		select {
		case event, ok := <-r.observation.Events:
			if !ok {
				err := errors.New("Agent recovery observation closed before settlement")
				emitExecutionError(emit, err)
				return agentrun.NewOutcome(agentrun.OutcomeFailed, err, err.Error(), "", "")
			}
			if event.Cursor <= initial.Cursor {
				continue
			}
			settled, ok := event.Payload.(agentevent.RunSettled)
			if !ok {
				continue
			}
			outcome := publicResultOutcome(agent.Result{Status: settled.Status, Reason: settled.Reason}, nil, "", "")
			emitRecoveryTerminal(emit, outcome)
			return outcome
		case obsErr, ok := <-r.observation.Errors:
			if ok && obsErr != nil {
				emitExecutionError(emit, obsErr)
				return agentrun.NewOutcome(agentrun.OutcomeFailed, obsErr, obsErr.Error(), "", "")
			}
		case <-ctx.Done():
			return agentrun.NewOutcome(agentrun.OutcomeAborted, ctx.Err(), ctx.Err().Error(), "", "")
		}
	}
}

func (rt *Runtime) resumeRun(ctx context.Context, sess *agent.Session, binding agentrun.RuntimeBinding, action RuntimeRecoveryAction, options agentrun.Options, emit func(agentrun.Event)) (*runHandle, error) {
	input, found, err := sess.RunInput(ctx, string(action.OperationID))
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, agentschema.ErrNoActiveRun
	}
	data, err := agentlifecycle.DecodeTurnHostData(input)
	if err != nil {
		return nil, err
	}
	commandID := input.IdempotencyKey
	var cycle Cycle
	if prev := rt.registration(sess.Key(), commandID); prev != nil {
		prev.mu.RLock()
		if prev.cycle != nil {
			cycle = *prev.cycle
		}
		prev.mu.RUnlock()
	}
	if cycle.Conversation == nil {
		cycle, err = rt.restoreCycle(ctx, binding, agent.PrepareRequest{
			Run: agentschema.RunView{ID: string(action.OperationID)}, Reason: agent.TurnReasonFollowUp,
		}, data, commandID, options, emit)
		if err != nil {
			return nil, err
		}
	}
	cycle.Options = mergeCycleRoute(cycle.Options, options)
	if err := loadCanonicalMessages(ctx, sess, cycle.Conversation); err != nil {
		return nil, fmt.Errorf("restore canonical conversation before continuing Agent Run: %w", err)
	}
	reg := &cycleRegistration{
		cycle: &cycle, request: cycle.Request, options: cycle.Options, emit: emit,
		commandKind: commandKindFromTurn(data.Kind), projectorBound: true,
		projector: agentchat.NewPublicEventProjector(cycle.Conversation, cycle.Request, cycle.Options, emit),
	}
	rt.inputMu.Lock()
	defer rt.inputMu.Unlock()
	rt.rememberRegistration(sess.Key(), commandID, reg)
	run, err := rt.agent.ResumeTree(ctx, sess.Key(), agent.ResumeRequest{
		RunID: string(action.OperationID), IdempotencyKey: "resume:" + string(action.OperationID) + ":" + action.ActionID,
	})
	if err != nil {
		rt.forgetRegistration(sess.Key(), commandID, reg)
		return nil, err
	}
	return rt.trackRun(sess, run, reg, ""), nil
}

func (rt *Runtime) runTerminalProjected(handle *runHandle) bool {
	if rt == nil || handle == nil || handle.run == nil {
		return false
	}
	registrations := rt.runCycleRegistrations(handle.run.ID(), handle.registration)
	select {
	case <-handle.done:
		registrations = handle.completedRegistrations
	default:
	}
	for _, item := range registrations {
		if projector := projectorForRegistration(item.registration); projector != nil && projector.TerminalProjected() {
			return true
		}
	}
	return false
}

func emitRecoveryTerminal(emit func(agentrun.Event), outcome agentrun.Outcome) {
	if emit == nil {
		return
	}
	switch outcome.Status {
	case agentrun.OutcomeCompleted:
		emit(agentrun.Event{Type: "done", Data: map[string]string{}})
	case agentrun.OutcomeAborted:
		emit(agentrun.NewAbortedEvent(outcome.Reason))
	case agentrun.OutcomeSuspended:
		emit(agentrun.Event{Type: "suspended", Data: map[string]string{"reason": outcome.Reason}})
	default:
		message := outcome.Reason
		if message == "" && outcome.Error != nil {
			message = outcome.Error.Error()
		}
		emit(agentrun.Event{Type: "error", Data: map[string]string{"message": message}})
	}
}
