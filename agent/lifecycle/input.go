package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	agentengine "github.com/alfredxw/denova/agent/engine"
	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
)

const (
	sessionInputRecord          = "session.input"
	sessionInputUpdateRecord    = "session.input_update"
	maxPendingSessionInputs     = 1024
	maxPendingSessionInputBytes = 64 << 20
	maxSessionInputBytes        = 16 << 20
)

var (
	ErrIdempotencyConflict = errors.New("agent command ID was already used for different content")
	ErrInputConsumed       = errors.New("agent input was already consumed")
	ErrInputCancelled      = errors.New("agent input was cancelled")
	ErrInputQueueFull      = errors.New("agent input queue is full")
)

type sessionInputKind string

const (
	inputRun      sessionInputKind = "run"
	inputFollowUp sessionInputKind = "follow_up"
	inputQueue    sessionInputKind = "queue"
	inputSteer    sessionInputKind = "steer"
)

type inputStatus string

const (
	inputPending   inputStatus = "pending"
	inputConsumed  inputStatus = "consumed"
	inputCancelled inputStatus = "cancelled"
)

type persistedInput struct {
	Receipt agentevent.CommandReceipt `json:"receipt"`
	Kind    sessionInputKind          `json:"kind"`
	Hash    string                    `json:"hash"`
	Input   agentengine.UserInput     `json:"input"`
}

type persistedInputUpdate struct {
	CommandID string                   `json:"command_id"`
	RunID     string                   `json:"run_id,omitempty"`
	Status    inputStatus              `json:"status"`
	Delivery  agentschema.TurnDelivery `json:"delivery,omitempty"`
	Control   *persistedControlReceipt `json:"control,omitempty"`
	HostData  *agentschema.HostData    `json:"host_data,omitempty"`
}

type persistedControlReceipt struct {
	Receipt agentevent.CommandReceipt `json:"receipt"`
	Hash    string                    `json:"hash"`
}

type acceptedInput struct {
	persistedInput
	input       agentschema.Input
	targetRunID string
	status      inputStatus
	delivery    agentschema.TurnDelivery
	bytes       int
}

func (s *Session) FollowUp(ctx context.Context, input agentschema.Input) (agentevent.CommandReceipt, error) {
	receipt, _, err := s.receiveInput(ctx, input, inputFollowUp, "", runUsesSession)
	return receipt, err
}

func (s *Session) Queue(ctx context.Context, input agentschema.Input) (*QueuedInput, error) {
	receipt, _, err := s.receiveInput(ctx, input, inputQueue, "", runUsesSession)
	if err != nil {
		return nil, err
	}
	return &QueuedInput{session: s, id: receipt.CommandID}, nil
}

func (s *Session) Queued(ctx context.Context, id string) (*QueuedInput, bool, error) {
	if _, err := commandContext(ctx); err != nil {
		return nil, false, err
	}
	if err := s.usable(); err != nil {
		return nil, false, err
	}
	s.mu.RLock()
	in := s.inputs[strings.TrimSpace(id)]
	s.mu.RUnlock()
	if in == nil || (in.Kind != inputQueue && in.Kind != inputSteer) {
		return nil, false, nil
	}
	return &QueuedInput{session: s, id: in.Receipt.CommandID}, true, nil
}

func (s *Session) receiveInput(ctx context.Context, input agentschema.Input, kind sessionInputKind, target string, ownership runSessionOwnership) (agentevent.CommandReceipt, *Run, error) {
	ctx, err := commandContext(ctx)
	if err != nil {
		return agentevent.CommandReceipt{}, nil, err
	}
	if err := s.usable(); err != nil {
		return agentevent.CommandReceipt{}, nil, err
	}
	s.agent.admissionMu.Lock()
	defer s.agent.admissionMu.Unlock()
	if err := s.usable(); err != nil {
		return agentevent.CommandReceipt{}, nil, err
	}
	sealed, err := s.agent.treeSealed(ctx, s.key, resumeTreePermit(ctx))
	if err != nil {
		return agentevent.CommandReceipt{}, nil, err
	}
	if _, child := s.key.Attributes[ParentSessionAttribute]; child && ((kind == inputRun && !sealed) || kind == inputFollowUp || kind == inputQueue) {
		parentKey, err := ParentSessionKey(s.key)
		if err != nil {
			return agentevent.CommandReceipt{}, nil, err
		}
		if exists, err := s.agent.SessionExists(ctx, parentKey); err != nil {
			return agentevent.CommandReceipt{}, nil, err
		} else if exists {
			parent, err := s.agent.Session(ctx, parentKey)
			if err != nil {
				return agentevent.CommandReceipt{}, nil, err
			}
			if err := parent.RegisterChildTask(ctx, ChildTask{Key: s.key}); err != nil {
				return agentevent.CommandReceipt{}, nil, err
			}
		}
	}
	input = cloneInput(input)
	input.IdempotencyKey = normalizeCommandID(input.IdempotencyKey, "command")
	if err := agentexecution.ValidateIdempotencyKey(input.IdempotencyKey); err != nil {
		return agentevent.CommandReceipt{}, nil, err
	}
	if input.Goal != nil && input.Goal.MutationID == "" {
		k, err := agentschema.HashCanonical(input.IdempotencyKey)
		if err != nil {
			return agentevent.CommandReceipt{}, nil, err
		}
		input.Goal.MutationID = "goal-" + k[:32]
	}
	_, payload, err := agentengine.EncodeInput(input)
	if err != nil {
		return agentevent.CommandReceipt{}, nil, err
	}
	hash, err := agentschema.HashCanonical(struct {
		Kind   sessionInputKind
		Target string
		Input  agentschema.Input
	}{kind, target, input})
	if err != nil {
		return agentevent.CommandReceipt{}, nil, err
	}

	s.mu.Lock()
	if s.closed || s.closing {
		s.mu.Unlock()
		return agentevent.CommandReceipt{}, nil, agentschema.ErrSessionClosed
	}
	if prev := s.inputs[input.IdempotencyKey]; prev != nil {
		s.mu.Unlock()
		if prev.Hash != hash {
			return agentevent.CommandReceipt{}, nil, ErrIdempotencyConflict
		}
		run, _, err := s.AttachRun(ctx, prev.Receipt.RunID)
		return prev.Receipt, run, err
	}
	if _, found := s.controlReceipts[input.IdempotencyKey]; found {
		s.mu.Unlock()
		return agentevent.CommandReceipt{}, nil, ErrIdempotencyConflict
	}
	active := s.active
	if kind == inputRun && (sealed || active != nil || s.maintenance || len(s.pending) > 0) {
		s.mu.Unlock()
		return agentevent.CommandReceipt{}, nil, agentschema.ErrSessionBusy
	}
	if kind == inputSteer && (active == nil || active.id != target || active.isSettled()) {
		s.mu.Unlock()
		return agentevent.CommandReceipt{}, nil, agentschema.ErrRunSettled
	}

	receipt := agentevent.CommandReceipt{CommandID: input.IdempotencyKey, Cursor: s.cursor + 1}
	var run, activate *Run
	delivery := agentschema.TurnDeliveryFollowUp
	switch kind {
	case inputRun, inputFollowUp:
		id, err := s.agent.nextRunID(s.key)
		if err != nil {
			s.mu.Unlock()
			return agentevent.CommandReceipt{}, nil, err
		}
		receipt.RunID = id
		delivery = agentschema.TurnDeliveryStart
		if kind == inputFollowUp {
			delivery = agentschema.TurnDeliveryNextTurn
		}
		run = newPublicRun(s, id, input.IdempotencyKey, input, delivery, ownership)
		if active == nil && !s.maintenance && !sealed {
			activate = run
			if len(s.pending) > 0 {
				activate = s.pending[0]
			}
		}
	case inputQueue, inputSteer:
		if active != nil && !active.isSettled() {
			receipt.RunID, run = active.id, active
		}
		if kind == inputSteer {
			delivery = agentschema.TurnDeliverySteer
		}
	default:
		s.mu.Unlock()
		return agentevent.CommandReceipt{}, nil, fmt.Errorf("unsupported input action %q", kind)
	}
	if (kind == inputQueue || kind == inputSteer) && active != nil && input.HostData == nil {
		input.HostData = agentschema.CloneHostData(active.input.HostData)
		if _, payload, err = agentengine.EncodeInput(input); err != nil {
			s.mu.Unlock()
			return agentevent.CommandReceipt{}, nil, err
		}
	}
	stored := persistedInput{Receipt: receipt, Kind: kind, Hash: hash, Input: payload}
	encoded, err := json.Marshal(stored)
	if err != nil {
		s.mu.Unlock()
		return agentevent.CommandReceipt{}, nil, err
	}
	count, totalBytes := 0, len(encoded)
	for _, it := range s.inputs {
		if it.status == inputPending {
			count++
			totalBytes += it.bytes
		}
	}
	if count >= maxPendingSessionInputs || totalBytes > maxPendingSessionInputBytes || len(encoded) > maxSessionInputBytes {
		if run != nil && (kind == inputRun || kind == inputFollowUp) {
			run.cancel()
		}
		s.mu.Unlock()
		return agentevent.CommandReceipt{}, nil, ErrInputQueueFull
	}

	records := []agentsession.Record{{Kind: sessionInputRecord, Version: sessionRecordVersion, Data: encoded}}
	startedAt := time.Now().UTC()
	if activate != nil {
		started, err := sessionRecord(turnStartedRecord, persistedTurn{RunID: activate.id, CommandID: activate.commandID, At: startedAt})
		if err != nil {
			s.mu.Unlock()
			return agentevent.CommandReceipt{}, nil, err
		}
		records = append(records, started)
		for _, it := range s.inputOrder {
			if it.status == inputPending && it.Kind == inputQueue && it.targetRunID == "" {
				bound := persistedInputUpdate{CommandID: it.Receipt.CommandID, RunID: activate.id, Status: inputPending, Delivery: it.delivery}
				if it.input.HostData == nil {
					bound.HostData = agentschema.CloneHostData(activate.input.HostData)
				}
				upd, err := sessionRecord(sessionInputUpdateRecord, bound)
				if err != nil {
					s.mu.Unlock()
					return agentevent.CommandReceipt{}, nil, err
				}
				records = append(records, upd)
			}
		}
	}
	if err := s.appendRecordsLocked(ctx, records...); err != nil {
		if run != nil && (kind == inputRun || kind == inputFollowUp) {
			run.cancel()
		}
		s.mu.Unlock()
		return agentevent.CommandReceipt{}, nil, err
	}
	item := &acceptedInput{persistedInput: stored, input: input, targetRunID: receipt.RunID, status: inputPending, delivery: delivery, bytes: len(encoded)}
	s.inputs[receipt.CommandID] = item
	if kind == inputSteer {
		s.inputOrder = append([]*acceptedInput{item}, s.inputOrder...)
	} else {
		s.inputOrder = append(s.inputOrder, item)
	}
	s.cursor = receipt.Cursor
	if kind == inputRun || kind == inputFollowUp {
		run.receipt = receipt.Cursor
		s.runs[run.id] = run
		if activate != run {
			s.pending = append(s.pending, run)
		}
	}
	if activate != nil {
		if len(s.pending) > 0 && s.pending[0] == activate {
			s.pending = s.pending[1:]
		}
		activate.markStarted(startedAt)
		s.active = activate
		for _, rec := range records {
			if rec.Kind == sessionInputUpdateRecord {
				if err := s.replayInput(rec); err != nil {
					s.mu.Unlock()
					return agentevent.CommandReceipt{}, nil, err
				}
			}
		}
	}
	s.mu.Unlock()

	if kind == inputRun || kind == inputFollowUp {
		run.publish(agentevent.RunAccepted{CommandID: receipt.CommandID})
	}
	if activate != nil {
		activate.startAsync()
	}
	if kind == inputSteer && active != nil && !active.isSuspended() {
		active.requestPreemption()
	}
	return receipt, run, nil
}

func sessionRecord(kind string, value any) (agentsession.Record, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return agentsession.Record{}, err
	}
	return agentsession.Record{Kind: kind, Version: sessionRecordVersion, Data: encoded}, nil
}

func (run *Run) requestPreemption() {
	select {
	case run.controls <- agentengine.Control{Kind: agentengine.ControlPreempt}:
	case <-run.done:
	}
}

func (s *Session) replayInput(rec agentsession.Record) error {
	switch rec.Kind {
	case sessionInputRecord:
		var stored persistedInput
		if err := json.Unmarshal(rec.Data, &stored); err != nil {
			return err
		}
		if stored.Receipt.CommandID == "" || stored.Hash == "" {
			return errors.New("invalid persisted Agent input")
		}
		input, err := agentengine.DecodeInput(stored.Input)
		if err != nil {
			return err
		}
		input.IdempotencyKey = stored.Receipt.CommandID
		var delivery agentschema.TurnDelivery
		switch stored.Kind {
		case inputRun:
			delivery = agentschema.TurnDeliveryStart
		case inputFollowUp:
			delivery = agentschema.TurnDeliveryNextTurn
		case inputQueue:
			delivery = agentschema.TurnDeliveryFollowUp
		case inputSteer:
			delivery = agentschema.TurnDeliverySteer
		default:
			return fmt.Errorf("unsupported persisted input kind %q", stored.Kind)
		}
		item := &acceptedInput{persistedInput: stored, input: input, targetRunID: stored.Receipt.RunID, status: inputPending, delivery: delivery, bytes: len(rec.Data)}
		s.inputs[stored.Receipt.CommandID] = item
		if stored.Kind == inputSteer {
			s.inputOrder = append([]*acceptedInput{item}, s.inputOrder...)
		} else {
			s.inputOrder = append(s.inputOrder, item)
		}
		s.cursor = max(s.cursor, stored.Receipt.Cursor)
		if stored.Kind == inputRun || stored.Kind == inputFollowUp {
			run := newPublicRun(s, stored.Receipt.RunID, stored.Receipt.CommandID, input, delivery, runUsesSession)
			run.receipt = stored.Receipt.Cursor
			s.runs[run.id] = run
			s.pending = append(s.pending, run)
		}
	case sessionInputUpdateRecord:
		var upd persistedInputUpdate
		if err := json.Unmarshal(rec.Data, &upd); err != nil {
			return err
		}
		item := s.inputs[upd.CommandID]
		if item == nil {
			return errors.New("persisted input update has no accepted input")
		}
		switch upd.Status {
		case inputPending, inputConsumed, inputCancelled:
		default:
			return errors.New("invalid persisted input status")
		}
		if item.input.Text == "" && len(item.input.Attachments) == 0 {
			if upd.Control != nil {
				s.controlReceipts[upd.Control.Receipt.CommandID] = *upd.Control
				s.cursor = max(s.cursor, upd.Control.Receipt.Cursor)
			}
			return nil
		}
		item.status, item.targetRunID = upd.Status, upd.RunID
		if upd.HostData != nil {
			if item.input.HostData != nil {
				return errors.New("queued input host ownership is already bound")
			}
			item.input.HostData = agentschema.CloneHostData(upd.HostData)
			_, payload, err := agentengine.EncodeInput(item.input)
			if err != nil {
				return err
			}
			item.Input = payload
		}
		if upd.Delivery != "" {
			item.delivery = upd.Delivery
		}
		if item.status == inputPending && item.delivery == agentschema.TurnDeliverySteer {
			s.promoteInputLocked(item)
		}
		if upd.Control != nil {
			s.controlReceipts[upd.Control.Receipt.CommandID] = *upd.Control
			s.cursor = max(s.cursor, upd.Control.Receipt.Cursor)
		}
	}
	return nil
}

// QueuedInput locates a durable supplemental input by Session and command ID.
type QueuedInput struct {
	session *Session
	id      string
}

func (q *QueuedInput) ID() string {
	if q == nil {
		return ""
	}
	return q.id
}

func (q *QueuedInput) Receipt() agentevent.CommandReceipt {
	if q == nil || q.session == nil {
		return agentevent.CommandReceipt{}
	}
	q.session.mu.RLock()
	defer q.session.mu.RUnlock()
	if item := q.session.inputs[q.id]; item != nil {
		return item.Receipt
	}
	return agentevent.CommandReceipt{}
}

func (q *QueuedInput) Cancel(ctx context.Context, req agentevent.QueueControlRequest) (agentevent.CommandReceipt, error) {
	return q.control(ctx, req, inputCancelled)
}

func (q *QueuedInput) Interrupt(ctx context.Context, req agentevent.QueueControlRequest) (agentevent.CommandReceipt, error) {
	return q.control(ctx, req, inputPending)
}

func (q *QueuedInput) control(ctx context.Context, req agentevent.QueueControlRequest, status inputStatus) (agentevent.CommandReceipt, error) {
	ctx, err := commandContext(ctx)
	if err != nil {
		return agentevent.CommandReceipt{}, err
	}
	if q == nil || q.session == nil {
		return agentevent.CommandReceipt{}, agentschema.ErrRunSettled
	}
	s := q.session
	if err := s.usable(); err != nil {
		return agentevent.CommandReceipt{}, err
	}
	id := normalizeCommandID(req.IdempotencyKey, "command")
	if err := agentexecution.ValidateIdempotencyKey(id); err != nil {
		return agentevent.CommandReceipt{}, err
	}
	reason := strings.TrimSpace(req.Reason)
	if status == inputPending {
		reason = ""
	}
	hash, err := agentschema.HashCanonical(struct {
		InputID string
		Status  inputStatus
		Reason  string
	}{q.id, status, reason})
	if err != nil {
		return agentevent.CommandReceipt{}, err
	}
	s.mu.Lock()
	if s.closed || s.closing {
		s.mu.Unlock()
		return agentevent.CommandReceipt{}, agentschema.ErrSessionClosed
	}
	if prev, found, err := s.checkControlIdempotencyLocked(id, hash); found || err != nil {
		s.mu.Unlock()
		return prev, err
	}
	item := s.inputs[q.id]
	if item == nil {
		s.mu.Unlock()
		return agentevent.CommandReceipt{}, agentschema.ErrRunSettled
	}
	if item.status == inputConsumed {
		s.mu.Unlock()
		return agentevent.CommandReceipt{}, ErrInputConsumed
	}
	if item.status == inputCancelled {
		s.mu.Unlock()
		return agentevent.CommandReceipt{}, ErrInputCancelled
	}
	if status == inputPending && item.targetRunID != "" && (s.active == nil || s.active.id != item.targetRunID) {
		s.mu.Unlock()
		return agentevent.CommandReceipt{}, agentschema.ErrRunSettled
	}
	ctrl := persistedControlReceipt{Receipt: agentevent.CommandReceipt{CommandID: id, RunID: item.targetRunID, Cursor: s.cursor + 1}, Hash: hash}
	delivery := item.delivery
	if status == inputPending {
		delivery = agentschema.TurnDeliverySteer
	}
	if err := s.appendRecordLocked(ctx, sessionInputUpdateRecord, persistedInputUpdate{
		CommandID: q.id, RunID: item.targetRunID, Status: status, Delivery: delivery, Control: &ctrl,
	}); err != nil {
		s.mu.Unlock()
		return agentevent.CommandReceipt{}, err
	}
	item.status, item.delivery = status, delivery
	if status == inputCancelled {
		item.input, item.Input, item.bytes = agentschema.Input{}, agentengine.UserInput{}, 0
	}
	s.controlReceipts[id], s.cursor = ctrl, ctrl.Receipt.Cursor
	if status == inputPending {
		s.promoteInputLocked(item)
	}
	active := s.active
	s.mu.Unlock()
	if status == inputPending && active != nil && active.id == item.targetRunID && !active.isSuspended() {
		active.requestPreemption()
	}
	return ctrl.Receipt, nil
}

func (s *Session) promoteInputLocked(item *acceptedInput) {
	for i, cand := range s.inputOrder {
		if cand == item {
			copy(s.inputOrder[1:i+1], s.inputOrder[:i])
			s.inputOrder[0] = item
			return
		}
	}
}
