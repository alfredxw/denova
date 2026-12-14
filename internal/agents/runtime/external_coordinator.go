package agentruntime

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	agentchat "denova/internal/agents/chat"
	agentcompaction "denova/internal/agents/context/compaction"
	agentexecution "denova/internal/agents/execution"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/runtime/external"
	"denova/internal/agents/sessionjournal"

	agentschema "github.com/alfredxw/denova/agent/schema"
)

const (
	externalControlCapability = "denova.external.control.v1"
	controlReceiptPrefix      = "denova.external.receipt.v1/"
	controlReceiptUpgrade     = "external-control-receipts-v2"
	maintenanceCapability     = "denova.external.maintenance.v1"
)

// ExternalController is an alias for the unified ExternalCoordinator.
type ExternalController = ExternalCoordinator

// ExternalCycleInput is an accepted product input, including admitted guidance.
type ExternalCycleInput struct {
	OperationID          agentrun.OperationID    `json:"-"`
	Request              agentchat.ChatRequest   `json:"request"`
	Delivery             agentrun.DeliveryKind   `json:"delivery"`
	Resume               bool                    `json:"resume,omitempty"`
	Guidance             []agentchat.ChatRequest `json:"guidance,omitempty"`
	GoalID               string                  `json:"goal_id,omitempty"`
	GoalRevision         uint64                  `json:"goal_revision,omitempty"`
	RegenerateFromTurnID string                  `json:"regenerate_from_turn_id,omitempty"`
	BoundCommandID       agentrun.CommandID      `json:"bound_command_id,omitempty"`
}

type ExternalCycle interface {
	Wait(context.Context) agentrun.Outcome
}

type ExternalCycleFactory func(context.Context, ExternalCycleInput, func(agentrun.Event), func(context.Context, *external.RuntimeSession) error) (ExternalCycle, error)

// ExternalCoordinator orders commands, receipts, queuing, suspend/resume/abort,
// and retries for one external runtime conversation against a single canonical store.
type ExternalCoordinator struct {
	mu      sync.Mutex
	store   ProductState
	binding agentrun.RuntimeBinding
	active  *ExternalRun
}

type controlReceipt struct {
	Fingerprint           string                  `json:"fingerprint"`
	Receipt               agentrun.CommandReceipt `json:"receipt"`
	Outcome               agentrun.OutcomeStatus  `json:"outcome,omitempty"`
	AbortedInputCommandID string                  `json:"aborted_input_command_id,omitempty"`
}

type externalControlState struct {
	Version     int                        `json:"version"`
	Revision    uint64                     `json:"revision"`
	OperationID agentrun.OperationID       `json:"operation_id"`
	CommandID   agentrun.CommandID         `json:"command_id"`
	Phase       agentrun.RunPhase          `json:"phase"`
	Current     *ExternalCycleInput        `json:"current,omitempty"`
	Queue       []ExternalCycleInput       `json:"queue,omitempty"`
	Last        *agentrun.OperationSummary `json:"last,omitempty"`
	receipts    map[string]controlReceipt
	readReceipt sessionjournal.CapabilityReader
}

func (engines *Engines) ExternalControl(options agentrun.Options, state ProductState) (*ExternalController, error) {
	binding, err := agentrun.RuntimeBindingForOptions(options)
	if err != nil {
		return nil, err
	}
	key, err := binding.AgentSessionKey()
	if err != nil {
		return nil, err
	}
	encoded, _ := json.Marshal(key)
	engines.controlsMu.Lock()
	if engines.controls == nil {
		engines.controls = map[string]*ExternalCoordinator{}
	}
	control := engines.controls[string(encoded)]
	if control == nil {
		control = &ExternalCoordinator{store: state, binding: binding}
		engines.controls[string(encoded)] = control
	}
	engines.controlsMu.Unlock()
	control.mu.Lock()
	if control.active == nil {
		control.store, control.binding = state, binding
	}
	control.mu.Unlock()
	return control, nil
}

func (c *ExternalCoordinator) Status(ctx context.Context) (agentrun.RuntimeStatus, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	state, err := c.read(ctx)
	if err != nil {
		return agentrun.RuntimeStatus{}, err
	}
	if state.Phase == agentrun.RunPhaseRunning && c.active == nil {
		if err = c.update(ctx, func(cur *externalControlState) error {
			cur.Phase = agentrun.RunPhaseSuspended
			if cur.Current != nil {
				cur.Current.Resume = true
			}
			return nil
		}); err != nil {
			return agentrun.RuntimeStatus{}, err
		}
		state, err = c.read(ctx)
	}
	view := agentrun.RuntimeStatus{Binding: c.binding, Cursor: agentrun.Cursor(state.Revision), Phase: state.Phase, LastOperation: state.Last}
	if state.Phase != agentrun.RunPhaseIdle {
		view.ActiveOperation, view.ActiveCommandID, view.ActiveCycle = state.OperationID, state.CommandID, 1
	}
	for _, input := range state.Queue {
		view.Queue = append(view.Queue, agentrun.QueuedCommand{
			CommandID: agentrun.CommandID(input.Request.CommandID), OperationID: state.OperationID,
			Delivery: input.Delivery, Message: input.Request.Message, SteerRequested: input.Delivery == agentrun.DeliverySteer,
		})
	}
	return view, err
}

func (c *ExternalCoordinator) Submit(ctx context.Context, command Command) (agentrun.CommandReceipt, error) {
	if err := agentrun.ValidateCommandID(command.CommandID); err != nil {
		return agentrun.CommandReceipt{}, err
	}
	encoded, err := json.Marshal(command)
	if err != nil {
		return agentrun.CommandReceipt{}, err
	}
	d := sha256.Sum256(encoded)
	fingerprint := "sha256:" + hex.EncodeToString(d[:])
	c.mu.Lock()
	defer c.mu.Unlock()
	var receipt agentrun.CommandReceipt
	var interrupt error
	err = c.update(ctx, func(state *externalControlState) error {
		if saved, found, err := state.receipt(command.CommandID); err != nil {
			return err
		} else if found {
			if saved.Fingerprint != fingerprint {
				return agentrun.ErrInvalidCommand
			}
			receipt = saved.Receipt
			return nil
		}
		if state.Phase == agentrun.RunPhaseIdle || command.OperationID != state.OperationID {
			return agentrun.ErrStaleOperation
		}
		aborted := ""
		switch command.Kind {
		case agentexecution.CommandSuspend:
			state.Phase, interrupt = agentrun.RunPhaseSuspended, external.ErrSuspended
			if state.Current != nil {
				state.Current.Resume = true
			}
		case agentexecution.CommandAbort:
			aborted, interrupt = abortedInputBinding(state), context.Canceled
			state.Phase, state.Current, state.Queue = agentrun.RunPhaseIdle, nil, nil
			if err := state.setOutcome(string(state.CommandID), agentrun.OutcomeAborted); err != nil {
				return err
			}
		case agentexecution.CommandFollowUp, agentexecution.CommandNextTurn, agentexecution.CommandSteer:
			req := command.Input
			req.CommandID = command.CommandID
			req = agentchat.CaptureChatRequestCallerInput(req)
			if command.Kind == agentexecution.CommandSteer && state.Current != nil {
				state.Current.Guidance = append(state.Current.Guidance, req)
				state.Current.Resume = true
			} else {
				state.Queue = append(state.Queue, ExternalCycleInput{Request: req, Delivery: agentrun.DeliveryKind(command.Kind)})
			}
		case agentexecution.CommandCancelQueued, agentexecution.CommandSteerQueued:
			idx := slices.IndexFunc(state.Queue, func(in ExternalCycleInput) bool { return in.Request.CommandID == string(command.TargetCommandID) })
			if idx < 0 {
				return agentrun.ErrQueueConflict
			}
			input := state.Queue[idx]
			state.Queue = slices.Delete(state.Queue, idx, idx+1)
			if command.Kind == agentexecution.CommandSteerQueued {
				if state.Current != nil {
					state.Current.Guidance = append(state.Current.Guidance, input.Request)
					state.Current.Resume = true
				} else {
					input.Delivery = agentrun.DeliverySteer
					state.Queue = append([]ExternalCycleInput{input}, state.Queue...)
				}
			}
		default:
			return fmt.Errorf("%w: external command %q", agentrun.ErrInvalidCommand, command.Kind)
		}
		receipt = agentrun.CommandReceipt{CommandID: agentrun.CommandID(command.CommandID), OperationID: state.OperationID, Cursor: agentrun.Cursor(state.Revision + 1)}
		state.receipts[command.CommandID] = controlReceipt{Fingerprint: fingerprint, Receipt: receipt, AbortedInputCommandID: aborted}
		return nil
	})
	if err == nil && c.active != nil {
		if interrupt != nil && c.active.cancel != nil {
			c.active.cancel(interrupt)
		}
		c.active.notifySteering()
	}
	return receipt, err
}

func (c *ExternalCoordinator) Start(ctx context.Context, input ExternalCycleInput, factory ExternalCycleFactory, emit func(agentrun.Event)) (*ExternalRun, error) {
	req := input.Request
	if err := agentrun.ValidateCommandID(req.CommandID); err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	state, err := c.read(ctx)
	if err != nil {
		return nil, err
	}
	if saved, found, err := state.receipt(req.CommandID); err != nil {
		return nil, err
	} else if found {
		if saved.Fingerprint != externalInputFingerprint(input) {
			return nil, agentrun.ErrInvalidCommand
		}
		if c.active != nil && c.active.receipt == saved.Receipt {
			return c.active, nil
		}
		if saved.Outcome != "" {
			return &ExternalRun{control: c, emit: emit, receipt: saved.Receipt, replayed: true, outcome: agentrun.Outcome{Status: saved.Outcome}}, nil
		}
		return nil, ErrOperationPaused
	}
	if c.active != nil {
		return nil, ErrOperationActive
	}
	run := &ExternalRun{control: c, factory: factory, emit: emit}
	err = c.update(ctx, func(st *externalControlState) error {
		if st.Phase != agentrun.RunPhaseIdle {
			return ErrOperationPaused
		}
		if _, found, err := st.receipt(req.CommandID); err != nil {
			return err
		} else if found {
			return agentrun.ErrInvalidCommand
		}
		st.OperationID, st.CommandID = agentrun.OperationID("external-run-"+rand.Text()), agentrun.CommandID(req.CommandID)
		input.Request = agentchat.CaptureChatRequestCallerInput(req)
		st.Current, st.Phase = &input, agentrun.RunPhaseRunning
		run.receipt = agentrun.CommandReceipt{CommandID: st.CommandID, OperationID: st.OperationID, Cursor: agentrun.Cursor(st.Revision + 1)}
		st.receipts[req.CommandID] = controlReceipt{Fingerprint: externalInputFingerprint(input), Receipt: run.receipt}
		return nil
	})
	if err != nil {
		return nil, err
	}
	c.active = run
	return run, nil
}

func (c *ExternalCoordinator) Resume(ctx context.Context, action agentexecution.RuntimeRecoveryAction, factory ExternalCycleFactory, emit func(agentrun.Event)) (*ExternalRun, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	state, err := c.read(ctx)
	if err != nil {
		return nil, err
	}
	key := "recovery:" + RecoveryActionKey(action)
	if saved, found, err := state.receipt(key); err != nil {
		return nil, err
	} else if found {
		if c.active != nil && c.active.recoveryKey == key {
			return c.active, nil
		}
		if saved.Outcome != "" {
			return &ExternalRun{receipt: saved.Receipt, replayed: true, outcome: agentrun.Outcome{Status: saved.Outcome}}, nil
		}
	}
	if c.active != nil {
		return nil, ErrOperationActive
	}
	view := agentrun.RuntimeStatus{Phase: state.Phase, Cursor: agentrun.Cursor(state.Revision), ActiveCommandID: state.CommandID, ActiveOperation: state.OperationID}
	if err := ValidateRecoveryAction(view, action); err != nil {
		return nil, err
	}
	if action.Kind != agentexecution.RuntimeRecoveryResume && action.Kind != agentexecution.RuntimeRecoveryAbort {
		return nil, agentrun.ErrInvalidCommand
	}
	run := &ExternalRun{
		control: c, factory: factory, emit: emit, recoveryKey: key,
		receipt: agentrun.CommandReceipt{CommandID: state.CommandID, OperationID: state.OperationID, Cursor: agentrun.Cursor(state.Revision)},
	}
	err = c.update(ctx, func(cur *externalControlState) error {
		if action.Kind == agentexecution.RuntimeRecoveryAbort {
			cur.receipts[key] = controlReceipt{Receipt: run.receipt, AbortedInputCommandID: abortedInputBinding(cur)}
			cur.Phase, cur.Current, cur.Queue = agentrun.RunPhaseIdle, nil, nil
			return cur.setOutcome(string(cur.CommandID), agentrun.OutcomeAborted)
		}
		cur.receipts[key] = controlReceipt{Receipt: run.receipt}
		cur.Phase = agentrun.RunPhaseRunning
		if cur.Current != nil {
			cur.Current.Resume = true
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	c.active = run
	return run, nil
}

func (c *ExternalCoordinator) DetachSuspendedGameForEngineSwitch(ctx context.Context, commandID string) error {
	return c.DetachSuspendedGameInTransaction(ctx, commandID, func(update func(sessionjournal.CapabilityReader) (map[string]json.RawMessage, error)) error {
		return c.store.Transact(ctx, controlReceiptUpgrade, update)
	})
}

func (c *ExternalCoordinator) DetachSuspendedGameInTransaction(ctx context.Context, commandID string, commit func(func(sessionjournal.CapabilityReader) (map[string]json.RawMessage, error)) error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	check := func(state externalControlState) error {
		if c.active != nil {
			return ErrOperationActive
		}
		if state.Phase == agentrun.RunPhaseIdle {
			return nil
		}
		if state.Phase != agentrun.RunPhaseSuspended || state.Current == nil || state.Current.Request.CommandID != commandID || len(state.Queue) != 0 || len(state.Current.Guidance) != 0 {
			return ErrOperationActive
		}
		return nil
	}
	if commit == nil {
		return errors.New("external control transaction commit callback is required")
	}
	return commit(func(read sessionjournal.CapabilityReader) (map[string]json.RawMessage, error) {
		return externalControlChanges(read, func(cur *externalControlState) error {
			if err := check(*cur); err != nil || cur.Phase == agentrun.RunPhaseIdle {
				return err
			}
			cur.Phase, cur.Current, cur.Queue = agentrun.RunPhaseIdle, nil, nil
			return cur.setOutcome(string(cur.CommandID), agentrun.OutcomeAborted)
		})
	})
}

func (c *ExternalCoordinator) readReceipt(ctx context.Context, commandID string) (controlReceipt, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	state, err := c.read(ctx)
	if err != nil {
		return controlReceipt{}, false, err
	}
	return state.receipt(commandID)
}

func (c *ExternalCoordinator) Receipt(ctx context.Context, commandID string) (agentrun.CommandReceipt, bool, error) {
	saved, found, err := c.readReceipt(ctx, commandID)
	return saved.Receipt, found, err
}

func (c *ExternalCoordinator) AbortedInputCommandID(ctx context.Context, commandID string) (string, error) {
	saved, _, err := c.readReceipt(ctx, commandID)
	return saved.AbortedInputCommandID, err
}

func (c *ExternalCoordinator) AbortedRecoveryInputCommandID(ctx context.Context, action agentexecution.RuntimeRecoveryAction) (string, error) {
	return c.AbortedInputCommandID(ctx, "recovery:"+RecoveryActionKey(action))
}

func (c *ExternalCoordinator) RecoveryInput(ctx context.Context) (ExternalCycleInput, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	state, err := c.read(ctx)
	if err != nil {
		return ExternalCycleInput{}, err
	}
	if state.Current != nil {
		return *state.Current, nil
	}
	if len(state.Queue) > 0 {
		return state.Queue[0], nil
	}
	return ExternalCycleInput{Request: agentchat.ChatRequest{CommandID: string(state.CommandID), Message: "Continue the active objective.", InputVisibility: agentrun.InputModelOnly}}, nil
}

func (c *ExternalCoordinator) Maintain(ctx context.Context, commandID string, maintain func() (agentcompaction.Result, error)) (agentcompaction.Result, error) {
	if err := agentrun.ValidateCommandID(commandID); err != nil {
		return agentcompaction.Result{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	raw, found, err := c.store.Read(ctx, maintenanceCapability)
	if err != nil {
		return agentcompaction.Result{}, err
	}
	receipts := map[string]agentcompaction.Result{}
	if found {
		if err := json.Unmarshal(raw, &receipts); err != nil {
			return agentcompaction.Result{}, err
		}
	}
	if receipt, ok := receipts[commandID]; ok {
		return receipt, nil
	}
	if state, err := c.read(ctx); err != nil {
		return agentcompaction.Result{}, err
	} else if c.active != nil || state.Phase != agentrun.RunPhaseIdle {
		return agentcompaction.Result{}, ErrOperationActive
	}
	result, err := maintain()
	if err != nil {
		return result, err
	}
	err = c.store.Update(context.WithoutCancel(ctx), maintenanceCapability, func(raw json.RawMessage, present bool) (json.RawMessage, error) {
		if present {
			if err := json.Unmarshal(raw, &receipts); err != nil {
				return nil, err
			}
		}
		receipts[commandID] = result
		return json.Marshal(receipts)
	})
	return result, err
}

func (c *ExternalCoordinator) read(ctx context.Context) (externalControlState, error) {
	raw, present, err := c.store.Read(ctx, externalControlCapability)
	if err != nil {
		return externalControlState{}, err
	}
	state, err := decodeControl(raw, present)
	if err == nil {
		state.readReceipt = func(cap string) (json.RawMessage, bool, error) { return c.store.Read(ctx, cap) }
	}
	return state, err
}

func (c *ExternalCoordinator) update(ctx context.Context, mutate func(*externalControlState) error) error {
	return c.store.Transact(ctx, controlReceiptUpgrade, func(read sessionjournal.CapabilityReader) (map[string]json.RawMessage, error) {
		return externalControlChanges(read, mutate)
	})
}

func decodeControl(raw json.RawMessage, present bool) (externalControlState, error) {
	state := externalControlState{Version: 2, Phase: agentrun.RunPhaseIdle, receipts: map[string]controlReceipt{}}
	if present {
		if err := json.Unmarshal(raw, &state); err != nil {
			return state, err
		}
		if state.Version != 2 {
			return state, errors.New("unsupported external control state version")
		}
	}
	return state, nil
}

func externalControlChanges(read sessionjournal.CapabilityReader, mutate func(*externalControlState) error) (map[string]json.RawMessage, error) {
	raw, present, err := read(externalControlCapability)
	if err != nil {
		return nil, err
	}
	state, err := decodeControl(raw, present)
	if err != nil {
		return nil, err
	}
	changes := map[string]json.RawMessage{}
	state.readReceipt = func(cap string) (json.RawMessage, bool, error) {
		if v, found := changes[cap]; found {
			return v, true, nil
		}
		return read(cap)
	}
	before, err := json.Marshal(state)
	if err != nil {
		return nil, err
	}
	if err := mutate(&state); err != nil {
		return nil, err
	}
	after, err := json.Marshal(state)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(before, after) || len(state.receipts) != 0 {
		state.Revision++
		if changes[externalControlCapability], err = json.Marshal(state); err != nil {
			return nil, err
		}
	}
	for id, saved := range state.receipts {
		if changes[controlReceiptPrefix+id], err = json.Marshal(saved); err != nil {
			return nil, err
		}
	}
	return changes, nil
}

func (s *externalControlState) receipt(commandID string) (controlReceipt, bool, error) {
	if saved, found := s.receipts[commandID]; found {
		return saved, true, nil
	}
	raw, found, err := s.readReceipt(controlReceiptPrefix + commandID)
	var saved controlReceipt
	if err == nil && found {
		err = json.Unmarshal(raw, &saved)
	}
	return saved, found, err
}

func (s *externalControlState) setOutcome(commandID string, outcome agentrun.OutcomeStatus) error {
	saved, found, err := s.receipt(commandID)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("external control receipt %q is missing", commandID)
	}
	if saved.Outcome != outcome {
		saved.Outcome = outcome
		s.receipts[commandID] = saved
	}
	return nil
}

func abortedInputBinding(state *externalControlState) string {
	if state == nil {
		return ""
	}
	if state.Current != nil {
		if b := strings.TrimSpace(string(state.Current.BoundCommandID)); b != "" {
			return b
		}
		if cur := strings.TrimSpace(state.Current.Request.CommandID); cur != "" {
			return cur
		}
	}
	return string(state.CommandID)
}

func externalInputFingerprint(input ExternalCycleInput) string {
	return agentexecution.RequestSemanticFingerprint(input.Request) + ":" + input.RegenerateFromTurnID
}

type durableExternalRequest struct {
	Caller      agentchat.CallerInput    `json:"caller"`
	Visibility  agentrun.InputVisibility `json:"visibility,omitempty"`
	Attachments []agentschema.Attachment `json:"attachments,omitempty"`
}

type durableExternalInput struct {
	Request              durableExternalRequest   `json:"request"`
	Delivery             agentrun.DeliveryKind    `json:"delivery"`
	Resume               bool                     `json:"resume,omitempty"`
	Guidance             []durableExternalRequest `json:"guidance,omitempty"`
	GoalID               string                   `json:"goal_id,omitempty"`
	GoalRevision         uint64                   `json:"goal_revision,omitempty"`
	RegenerateFromTurnID string                   `json:"regenerate_from_turn_id,omitempty"`
	BoundCommandID       agentrun.CommandID       `json:"bound_command_id,omitempty"`
}

func (input ExternalCycleInput) MarshalJSON() ([]byte, error) {
	store := func(r agentchat.ChatRequest) durableExternalRequest {
		return durableExternalRequest{Caller: agentchat.CallerView(r), Visibility: r.InputVisibility, Attachments: r.AttachedFiles}
	}
	stored := durableExternalInput{
		Request: store(input.Request), Delivery: input.Delivery, Resume: input.Resume,
		GoalID: input.GoalID, GoalRevision: input.GoalRevision, RegenerateFromTurnID: input.RegenerateFromTurnID, BoundCommandID: input.BoundCommandID,
	}
	for _, g := range input.Guidance {
		stored.Guidance = append(stored.Guidance, store(g))
	}
	return json.Marshal(stored)
}

func (input *ExternalCycleInput) UnmarshalJSON(data []byte) error {
	var stored durableExternalInput
	if err := json.Unmarshal(data, &stored); err != nil {
		return err
	}
	restore := func(d durableExternalRequest) agentchat.ChatRequest {
		r := d.Caller.Request()
		r.Locale, r.InputVisibility, r.AttachedFiles = d.Caller.Locale, d.Visibility, d.Attachments
		return agentchat.CaptureChatRequestCallerInput(r)
	}
	*input = ExternalCycleInput{
		Request: restore(stored.Request), Delivery: stored.Delivery, Resume: stored.Resume,
		GoalID: stored.GoalID, GoalRevision: stored.GoalRevision, RegenerateFromTurnID: stored.RegenerateFromTurnID, BoundCommandID: stored.BoundCommandID,
	}
	for _, g := range stored.Guidance {
		input.Guidance = append(input.Guidance, restore(g))
	}
	return nil
}
