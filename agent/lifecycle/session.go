package lifecycle

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	agenthistory "github.com/alfredxw/denova/agent/context/history"
	agentengine "github.com/alfredxw/denova/agent/engine"
	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentgoal "github.com/alfredxw/denova/agent/engine/goal"
	agentasync "github.com/alfredxw/denova/agent/internal/async"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
)

const (
	sessionTranscriptRecord             = "session.transcript"
	sessionMessageCheckpointRecord      = "session.message_checkpoint"
	sessionCapabilitySetRecord          = "session.capability_set"
	sessionCapabilityDeleteRecord       = "session.capability_delete"
	sessionTaskCompletionDeliveryRecord = "session.task_completion_delivery"
	turnStartedRecord                   = "turn.started"
	turnFinishedRecord                  = "turn.finished"
	turnInterruptedRecord               = "turn.interrupted"
	sessionRecordVersion                = 1
	retainedSessionEvents               = 4096
)

func decodeJSON[T any](data json.RawMessage) (T, error) {
	var v T
	return v, json.Unmarshal(data, &v)
}

func cloneBytes(b json.RawMessage) json.RawMessage { return append(json.RawMessage(nil), b...) }

func readDecoded[T any](ctx context.Context, s *Session, rev agentsession.Revision) (T, error) {
	rec, err := s.readRecord(ctx, rev)
	if err != nil {
		var zero T
		return zero, err
	}
	return decodeJSON[T](rec.Data)
}

type persistedSessionTranscript struct {
	EngineState json.RawMessage `json:"engine_state,omitempty"`
}
type persistedCapability struct {
	Capability string          `json:"capability"`
	State      json.RawMessage `json:"state,omitempty"`
}
type persistedTaskCompletionDelivery struct {
	IDs []string `json:"ids"`
}
type persistedTurn struct {
	RunID     string                   `json:"run_id"`
	CommandID string                   `json:"command_id"`
	Status    agentschema.ResultStatus `json:"status,omitempty"`
	Reason    string                   `json:"reason,omitempty"`
	Output    string                   `json:"output,omitempty"`
	At        time.Time                `json:"at"`
}
type eventDropState struct {
	count int
	after agentevent.Cursor
}
type sessionObserver struct {
	events chan agentevent.Event
	errors chan error
	drops  eventDropState
}

// Session serializes Runs for one conversation. Canonical messages, versioned
// capability updates, and settled turn records may cross process boundaries;
// all live coordination is kept here in memory.
type Session struct {
	agent    *Agent
	key      agentsession.Key
	engine   *agentengine.Engine
	log      agentsession.Log
	recovery *RecoveryIndex
	runHook  func(context.Context, agentengine.Request, agentengine.EventSink) (agentengine.Result, error)

	mu                                     sync.RWMutex
	closed, closing, canonicalMessages     bool
	maintenance                            bool
	closeDone                              chan struct{}
	closeErr, storageErr                   error
	revision                               agentsession.Revision
	engineState                            json.RawMessage
	capabilities, durableCapabilities      map[string]json.RawMessage
	canonicalSource                        agentcanonical.CanonicalHistorySource
	messageCheckpoint                      agentengine.PersistedMessageCheckpoint
	active                                 *Run
	pending                                []*Run
	runs                                   map[string]*Run
	inputs                                 map[string]*acceptedInput
	inputOrder                             []*acceptedInput
	controlReceipts                        map[string]persistedControlReceipt
	lastControl                            persistedSessionControl
	treeControl                            persistedTreeControl
	recent                                 []agentevent.RunSummary
	cursor                                 agentevent.Cursor
	history                                []agentevent.Event
	observers                              map[uint64]*sessionObserver
	nextObserver                           uint64
	taskCompletions                        taskCompletionMailbox
	childTasksMu                           sync.Mutex
}

func (s *Session) Key() agentsession.Key {
	if s == nil {
		return agentsession.Key{}
	}
	k := s.key
	k.Attributes = agentschema.CloneStringMap(k.Attributes)
	return k
}

func (s *Session) replay(ctx context.Context, access sessionAccess) error {
	if err := s.loadRecovery(ctx); err != nil {
		return err
	}
	if err := s.restoreRecent(ctx); err != nil {
		return err
	}
	var unfinished *persistedTurn
	apply := func(rec agentsession.Record) error {
		s.revision = rec.Revision
		switch rec.Kind {
		case sessionInputRecord, sessionInputUpdateRecord:
			return s.replayInput(rec)
		case turnCheckpointRecord:
			return s.replayCycle(rec.Data)
		case sessionControlRecord:
			return s.replayControl(rec.Data)
		case turnToolRecord:
			return s.replayTool(rec.Data)
		case turnInteractionRecord, turnInteractionResponseRecord:
			return s.replayInteraction(rec)
		case sessionTranscriptRecord:
			t, err := decodeJSON[persistedSessionTranscript](rec.Data)
			if err != nil {
				return fmt.Errorf("decode Agent Session transcript at revision %d: %w", rec.Revision, err)
			}
			s.engineState = cloneBytes(t.EngineState)
		case sessionMessageCheckpointRecord:
			cp, err := decodeJSON[agentengine.PersistedMessageCheckpoint](rec.Data)
			if err != nil {
				return fmt.Errorf("decode Agent Session message checkpoint at revision %d: %w", rec.Revision, err)
			}
			if cp.MessageCount < 0 {
				return fmt.Errorf("decode Agent Session message checkpoint at revision %d: invalid checkpoint", rec.Revision)
			}
			s.messageCheckpoint = cp
		case sessionCapabilitySetRecord, sessionCapabilityDeleteRecord:
			c, err := decodeJSON[persistedCapability](rec.Data)
			if err != nil {
				return fmt.Errorf("decode Agent Session capability at revision %d: %w", rec.Revision, err)
			}
			if strings.TrimSpace(c.Capability) == "" || (rec.Kind == sessionCapabilitySetRecord && !json.Valid(c.State)) {
				return fmt.Errorf("decode Agent Session capability at revision %d: invalid capability", rec.Revision)
			}
			if rec.Kind == sessionCapabilitySetRecord {
				s.capabilities[c.Capability], s.durableCapabilities[c.Capability] = cloneBytes(c.State), cloneBytes(c.State)
			} else {
				delete(s.capabilities, c.Capability)
				delete(s.durableCapabilities, c.Capability)
			}
		case sessionChildTasksRecord:
		case sessionTaskCompletionDeliveryRecord:
			d, err := decodeJSON[persistedTaskCompletionDelivery](rec.Data)
			if err != nil || len(d.IDs) == 0 {
				return fmt.Errorf("decode Agent task completion delivery at revision %d: %v", rec.Revision, err)
			}
			for _, id := range d.IDs {
				if id = strings.TrimSpace(id); id == "" || len(id) > maxTaskCompletionIDBytes {
					return fmt.Errorf("decode Agent task completion delivery at revision %d: invalid completion ID", rec.Revision)
				}
				s.taskCompletions.delivered[id] = struct{}{}
			}
		case turnStartedRecord:
			turn, err := decodeJSON[persistedTurn](rec.Data)
			if err != nil {
				return fmt.Errorf("decode Agent turn start at revision %d: %w", rec.Revision, err)
			}
			unfinished = &turn
			if run := s.runs[turn.RunID]; run != nil {
				s.active = run
				run.markStarted(turn.At)
				s.removePendingLocked(run)
			}
		case turnFinishedRecord, turnInterruptedRecord:
			turn, err := decodeJSON[persistedTurn](rec.Data)
			if err != nil {
				return fmt.Errorf("decode Agent turn settlement at revision %d: %w", rec.Revision, err)
			}
			s.addRecentLocked(agentevent.RunSummary{ID: turn.RunID, CommandID: turn.CommandID, Status: turn.Status, Reason: turn.Reason, Output: turn.Output})
			if run := s.runs[turn.RunID]; run != nil {
				run.settled, run.result, run.finishedAt = true, agentschema.Result{Status: turn.Status, Reason: turn.Reason}, turn.At
				if turn.Status != agentschema.ResultCompleted && turn.Status != agentschema.ResultAborted {
					run.err = &agentevent.RunError{Result: run.result}
				}
				run.content.WriteString(turn.Output)
				run.cancel()
				run.endHandle()
				close(run.executionDone)
				s.removePendingLocked(run)
				if s.active == run {
					s.active = nil
				}
			}
			if unfinished != nil && unfinished.RunID == turn.RunID {
				unfinished = nil
			}
		default:
			return fmt.Errorf("unsupported Agent Session record %q", rec.Kind)
		}
		return nil
	}
	for _, rec := range s.recovery.ReplayRecords() {
		if err := apply(rec); err != nil {
			return fmt.Errorf("replay Agent Session transcript: %w", err)
		}
	}
	s.revision = s.recovery.Revision
	if unfinished != nil {
		if run := s.runs[unfinished.RunID]; run != nil {
			run.result = agentschema.Result{Status: agentschema.ResultSuspended, Reason: "Agent Run requires explicit resume"}
			run.cancel()
			run.endHandle()
			close(run.executionDone)
			if access == sessionInspection {
				return nil
			}
			return run.restoreEffectInteractions()
		}
		s.addRecentLocked(agentevent.RunSummary{
			ID: unfinished.RunID, CommandID: unfinished.CommandID,
			Status: agentschema.ResultIncomplete, Reason: "Agent process stopped before the turn finished",
		})
	}
	return nil
}

func (s *Session) Run(ctx context.Context, input agentschema.Input) (*Run, error) {
	return s.start(ctx, input, runUsesSession)
}

func (s *Session) start(ctx context.Context, input agentschema.Input, ownership runSessionOwnership) (*Run, error) {
	_, run, err := s.receiveInput(ctx, input, inputRun, "", ownership)
	if err == nil && run == nil {
		return nil, agentschema.ErrRunSettled
	}
	return run, err
}

func (s *Session) Active(_ context.Context) (*Run, bool, error) {
	if err := s.usable(); err != nil {
		return nil, false, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.active, s.active != nil, nil
}

func (s *Session) AttachRun(ctx context.Context, runID string) (*Run, bool, error) {
	if err := s.usable(); err != nil {
		return nil, false, err
	}
	s.mu.RLock()
	run := s.runs[strings.TrimSpace(runID)]
	s.mu.RUnlock()
	if run != nil {
		return run, true, nil
	}
	snap, found, err := s.RunSnapshot(ctx, runID)
	if err != nil || !found {
		return nil, found, err
	}
	return s.settledHandle(snap), true, nil
}

func (s *Session) RunInput(ctx context.Context, runID string) (agentschema.Input, bool, error) {
	run, found, err := s.AttachRun(ctx, runID)
	if err != nil || !found {
		return agentschema.Input{}, false, err
	}
	run.mu.RLock()
	if run.snapshot.Cycle > 0 && !run.settled {
		saved, cmdID := run.snapshot.Input, run.snapshot.CommandID
		run.mu.RUnlock()
		input, err := agentengine.DecodeInput(saved)
		input.IdempotencyKey = cmdID
		return input, err == nil, err
	}
	if !run.settled {
		input := cloneInput(run.input)
		run.mu.RUnlock()
		return input, true, nil
	}
	run.mu.RUnlock()
	s.mu.RLock()
	entry, found := s.recovery.Inputs[run.commandID]
	s.mu.RUnlock()
	if !found {
		return agentschema.Input{}, false, nil
	}
	stored, err := readDecoded[persistedInput](ctx, s, entry.Revision)
	if err != nil {
		return agentschema.Input{}, false, err
	}
	input, err := agentengine.DecodeInput(stored.Input)
	input.IdempotencyKey = stored.Receipt.CommandID
	return input, err == nil, err
}

func (s *Session) Observe(ctx context.Context, after agentevent.Cursor) (agentevent.Observation, error) {
	if err := s.usable(); err != nil {
		return agentevent.Observation{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	s.mu.Lock()
	snap := s.snapshotLocked()
	events, errs := make(chan agentevent.Event, len(s.history)+256), make(chan error, 1)
	for _, ev := range s.history {
		if ev.Cursor > after {
			events <- ev
		}
	}
	s.nextObserver++
	id := s.nextObserver
	s.observers[id] = &sessionObserver{events: events, errors: errs}
	s.mu.Unlock()
	if done := ctx.Done(); done != nil {
		agentasync.SafeGo(func() {
			<-done
			s.mu.Lock()
			if obs := s.observers[id]; obs != nil {
				delete(s.observers, id)
				close(obs.events)
				close(obs.errors)
			}
			s.mu.Unlock()
		}, func(error) {})
	}
	return agentevent.Observation{Snapshot: snap, Events: events, Errors: errs}, nil
}

func (s *Session) Snapshot(_ context.Context) (agentevent.SessionSnapshot, error) {
	if err := s.usable(); err != nil {
		return agentevent.SessionSnapshot{}, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.snapshotLocked(), nil
}

func (s *Session) snapshotLocked() agentevent.SessionSnapshot {
	snap := agentevent.SessionSnapshot{Key: s.Key(), Cursor: s.cursor, RetentionStart: s.cursor + 1, ChildTasksInitialized: s.recovery.Children.Initialized}
	for _, child := range s.recovery.Children.values() {
		snap.ChildTasks = append(snap.ChildTasks, agentevent.ChildTaskSnapshot{Key: child.Key})
	}
	if len(s.history) > 0 {
		snap.RetentionStart = s.history[0].Cursor
	}
	if a := s.active; a != nil {
		snap.ActiveRunID, snap.ActiveCommandID, snap.ActiveAbortPending = a.id, a.commandID, a.abortRequested()
		if a.isSuspended() {
			snap.ActiveStatus = agentschema.ResultSuspended
		}
		snap.ActiveReceiptCursor, snap.ActiveCycle, snap.ActiveOutput = a.Receipt().Cursor, a.cycleValue(), a.outputSnapshot()
		snap.PendingInteractions, snap.OpenTools = a.pendingInteractionRequests(), a.openToolSnapshots()
	}
	snap.QueuedRuns = s.queuedSnapshotsLocked()
	for _, p := range s.pending {
		snap.QueuedRuns = append(snap.QueuedRuns, agentevent.QueuedRunSnapshot{
			ID: p.id, CommandID: p.commandID, ReceiptCursor: p.Receipt().Cursor, Delivery: agentevent.DeliveryNextTurn, Text: p.input.Text,
		})
	}
	snap.RecentRuns = append([]agentevent.RunSummary(nil), s.recent...)
	if raw, ok := s.capabilities[agentgoal.GoalCapability]; ok {
		if st, err := agentgoal.DecodeGoalState(raw); err == nil {
			snap.Goal = &st
		}
	}
	if raw, ok := s.capabilities[agentexecution.TodoCapability]; ok {
		if st, err := decodeJSON[agentevent.TodoState](raw); err == nil {
			snap.Todo = &st
		}
	}
	clr, clrPresent, _ := agenthistory.ClearStateFrom(s.capabilities)
	comp, compPresent, _ := agenthistory.CompactionStateFrom(s.capabilities)
	if comp, compPresent = agenthistory.ClearCompaction(comp, compPresent, clr, clrPresent); compPresent && !comp.Removed {
		snap.Compaction = agenthistory.CompactionStatePointer(comp, true)
	}
	if clrPresent {
		snap.ClearRevision = clr.Revision
	}
	return snap
}

func (s *Session) Goal(_ context.Context) (agentgoal.GoalState, bool, error) {
	if err := s.usable(); err != nil {
		return agentgoal.GoalState{}, false, err
	}
	s.mu.RLock()
	raw, present := s.capabilities[agentgoal.GoalCapability]
	s.mu.RUnlock()
	if !present {
		return agentgoal.GoalState{}, false, nil
	}
	st, err := agentgoal.DecodeGoalState(raw)
	return st, err == nil && st.Visible(), err
}

func (s *Session) UpdateGoal(ctx context.Context, mutation agentschema.GoalMutation) (agentgoal.GoalState, error) {
	if err := s.usable(); err != nil {
		return agentgoal.GoalState{}, err
	}
	mutation.MutationID = defaultString(mutation.MutationID, newPublicID("goal-mutation"))
	def, err := s.agent.source.Prepare(ctx, agentengine.PrepareRequest{
		Session: agentschema.SessionView{Key: s.key}, Input: agentschema.Input{Goal: agentschema.CloneGoalMutation(&mutation)},
		Reason: agentengine.TurnReasonGoalMutation,
	})
	if err != nil {
		return agentgoal.GoalState{}, fmt.Errorf("prepare Goal Manager: %w", err)
	}
	if def.Goal == nil {
		return agentgoal.GoalState{}, agentschema.ErrCapabilityUnsupported
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, present := s.capabilities[agentgoal.GoalCapability]
	var current agentgoal.GoalState
	if present {
		if current, err = agentgoal.DecodeGoalState(raw); err != nil {
			return agentgoal.GoalState{}, err
		}
	}
	next, err := agentgoal.ApplyGoalMutation(ctx, def.Goal, agentgoal.GoalApplyRequest{
		Session: agentschema.SessionView{Key: s.key}, Current: current, Present: present, Mutation: mutation,
	})
	if err != nil {
		return agentgoal.GoalState{}, err
	}
	encoded, err := json.Marshal(next)
	if err != nil {
		return agentgoal.GoalState{}, err
	}
	s.capabilities[agentgoal.GoalCapability] = encoded
	if err := s.persistCapabilitiesLocked(ctx); err != nil {
		return agentgoal.GoalState{}, err
	}
	s.publishLocked(agentevent.Event{Payload: agentevent.GoalUpdated{State: next, Present: next.Visible()}})
	return next, nil
}

func (s *Session) Close(_ context.Context) error { return s.closeForTree("") }

func (s *Session) closeForTree(releaseTreeID string) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	if s.closed {
		err := s.closeErr
		s.mu.Unlock()
		return err
	}
	if s.closing {
		done := s.closeDone
		s.mu.Unlock()
		<-done
		s.mu.RLock()
		err := s.closeErr
		s.mu.RUnlock()
		return err
	}
	s.closing, s.closeDone = true, make(chan struct{})
	active, pending := s.active, append([]*Run(nil), s.pending...)
	s.mu.Unlock()
	if active != nil {
		if !active.isSuspended() {
			active.abort("Agent Session closed")
			<-active.executionDone
		}
		active.finish(agentschema.Result{Status: agentschema.ResultAborted, Reason: "Agent Session closed"}, nil)
	}
	for _, run := range pending {
		run.finish(agentschema.Result{Status: agentschema.ResultAborted, Reason: "Agent Session closed"}, nil)
	}
	var err error
	if releaseTreeID != "" {
		_, err = s.acceptTreeControl(context.Background(), "release_tree", releaseTreeID, releaseTreeID+":release", "")
	}
	err = errors.Join(err, s.closeWriterWithReason(writerClosedBeforeActivation))
	s.mu.Lock()
	s.closeErr = errors.Join(s.storageErr, err)
	close(s.closeDone)
	err = s.closeErr
	s.mu.Unlock()
	return err
}

func (s *Session) usable() error {
	if s == nil || s.agent == nil || s.engine == nil || s.log == nil {
		return agentschema.ErrSessionClosed
	}
	s.mu.RLock()
	closed := s.closed
	s.mu.RUnlock()
	if closed {
		return agentschema.ErrSessionClosed
	}
	return nil
}

func (s *Session) appendRecordLocked(ctx context.Context, kind string, value any) error {
	rec, err := sessionRecord(kind, value)
	if err != nil {
		return fmt.Errorf("encode Agent Session %s: %w", kind, err)
	}
	return s.appendRecordsLocked(ctx, rec)
}

func (s *Session) appendRecordsLocked(ctx context.Context, records ...agentsession.Record) error {
	if s.storageErr != nil {
		return s.storageErr
	}
	if s.revision == 0 && s.recovery.Children.Initialized && len(records) > 0 && records[0].Kind != sessionChildTasksRecord {
		initRec, err := sessionRecord(sessionChildTasksRecord, s.recovery.Children)
		if err != nil {
			return err
		}
		records = append([]agentsession.Record{initRec}, records...)
	}
	next, err := s.log.Append(ctx, s.revision, records...)
	if err != nil {
		err = fmt.Errorf("append Agent Session records: %w", err)
		if errors.Is(err, agentsession.ErrCommitUnknown) || (!errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded)) {
			s.storageErr = err
		}
		return err
	}
	if err := s.recordCommittedLocked(records, s.revision+1); err != nil {
		return err
	}
	s.revision = next
	return nil
}

func (s *Session) persistTranscriptLocked(ctx context.Context) error {
	if s.canonicalMessages {
		state, cp, err := agentengine.ProjectCheckpoint(s.engineState, s.capabilities)
		if err != nil {
			return err
		}
		s.engineState = state
		prev, _ := json.Marshal(s.messageCheckpoint)
		cur, _ := json.Marshal(cp)
		if bytes.Equal(prev, cur) {
			return nil
		}
		if err := s.appendRecordLocked(ctx, sessionMessageCheckpointRecord, cp); err != nil {
			return err
		}
		s.messageCheckpoint = cp
		return nil
	}
	return s.appendRecordLocked(ctx, sessionTranscriptRecord, persistedSessionTranscript{EngineState: cloneBytes(s.engineState)})
}

func (s *Session) persistCapabilitiesLocked(ctx context.Context) error {
	keys := make(map[string]struct{}, len(s.capabilities)+len(s.durableCapabilities))
	for k := range s.capabilities {
		keys[k] = struct{}{}
	}
	for k := range s.durableCapabilities {
		keys[k] = struct{}{}
	}
	ordered := make([]string, 0, len(keys))
	for k := range keys {
		ordered = append(ordered, k)
	}
	sort.Strings(ordered)
	var records []agentsession.Record
	for _, capName := range ordered {
		cur, present := s.capabilities[capName]
		dur, persisted := s.durableCapabilities[capName]
		if present && persisted && bytes.Equal(cur, dur) {
			continue
		}
		kind, val := sessionCapabilityDeleteRecord, persistedCapability{Capability: capName}
		if present {
			kind, val.State = sessionCapabilitySetRecord, cloneBytes(cur)
		}
		rec, err := sessionRecord(kind, val)
		if err != nil {
			return fmt.Errorf("encode Agent Session capability %q: %w", capName, err)
		}
		records = append(records, rec)
	}
	if len(records) == 0 {
		return nil
	}
	if err := s.appendRecordsLocked(ctx, records...); err != nil {
		return err
	}
	s.durableCapabilities = agentschema.CloneRawStateMap(s.capabilities)
	return nil
}

func (s *Session) publishLocked(ev agentevent.Event) {
	s.cursor++
	ev.Cursor = s.cursor
	s.history = append(s.history, ev)
	if len(s.history) > retainedSessionEvents {
		s.history = append([]agentevent.Event(nil), s.history[len(s.history)-retainedSessionEvents:]...)
	}
	for _, obs := range s.observers {
		publishLatestEvent(obs.events, ev, &obs.drops)
	}
}

func (s *Session) addRecentLocked(summary agentevent.RunSummary) {
	s.recent = append(s.recent, summary)
	if len(s.recent) > 32 {
		s.recent = append([]agentevent.RunSummary(nil), s.recent[len(s.recent)-32:]...)
	}
}

func (s *Session) loadRecovery(ctx context.Context) error {
	var idx *RecoveryIndex
	var err error
	if log, ok := s.log.(RecoveryLog); ok {
		idx, err = log.Recovery(ctx)
	} else {
		idx = &RecoveryIndex{}
		if log, ok := s.log.(agentsession.IndexedLog); ok {
			err = log.Recover(ctx, idx)
		} else {
			_, err = s.log.Replay(ctx, idx.Apply)
		}
	}
	if err != nil {
		return err
	}
	s.recovery, s.cursor = idx, idx.Cursor
	for id, in := range idx.Inputs {
		s.inputs[id] = &acceptedInput{persistedInput: persistedInput{Receipt: in.Receipt, Kind: in.Kind, Hash: in.Hash}, targetRunID: in.RunID, status: in.Status}
		s.cursor = max(s.cursor, in.Receipt.Cursor)
	}
	return nil
}

func (s *Session) recordCommittedLocked(records []agentsession.Record, first agentsession.Revision) error {
	for i, rec := range records {
		rec.Revision = first + agentsession.Revision(i)
		if err := s.recovery.Apply(rec); err != nil {
			s.storageErr = fmt.Errorf("index committed Agent record: %w", err)
			return s.storageErr
		}
	}
	return nil
}

func (s *Session) readRecord(ctx context.Context, rev agentsession.Revision) (agentsession.Record, error) {
	if r, ok := s.log.(interface {
		ReadRecord(context.Context, agentsession.Revision) (agentsession.Record, error)
	}); ok {
		return r.ReadRecord(ctx, rev)
	}
	var found agentsession.Record
	_, err := s.log.Replay(ctx, func(rec agentsession.Record) error {
		if rec.Revision == rev {
			found, found.Data = rec, cloneBytes(rec.Data)
		}
		return nil
	})
	if err != nil {
		return found, err
	}
	if found.Revision == 0 {
		return found, fmt.Errorf("Agent record revision %d is missing", rev)
	}
	return found, nil
}

func (s *Session) retireRunLocked(run *Run) {
	if run.result.Status == agentschema.ResultSuspended {
		return
	}
	delete(s.runs, run.id)
	for _, in := range s.inputs {
		if in.targetRunID == run.id {
			if in.status = s.recovery.Inputs[in.Receipt.CommandID].Status; in.status != inputPending {
				in.input, in.Input, in.bytes = agentschema.Input{}, agentengine.UserInput{}, 0
			}
		}
	}
	order := s.inputOrder[:0]
	for _, in := range s.inputOrder {
		if in.status == inputPending {
			order = append(order, in)
		}
	}
	clear(s.inputOrder[len(order):])
	s.inputOrder = order
	run.mu.Lock()
	run.snapshot, run.input = agentengine.TurnSnapshot{}, agentschema.Input{}
	run.tools, run.responses, run.interactions, run.openTools, run.toolSources = nil, nil, nil, nil, nil
	run.thinking.Reset()
	run.mu.Unlock()
}

func (s *Session) restoreRecent(ctx context.Context) error {
	runs := make([]RecoveryRun, 0, len(s.recovery.Runs))
	for _, run := range s.recovery.Runs {
		if run.Settlement != 0 {
			runs = append(runs, run)
		}
	}
	sort.Slice(runs, func(i, j int) bool { return runs[i].Settlement < runs[j].Settlement })
	if len(runs) > 32 {
		runs = runs[len(runs)-32:]
	}
	if len(runs) == 0 {
		return nil
	}
	var batch map[agentsession.Revision]agentsession.Record
	if br, ok := s.log.(interface {
		ReadRecords(context.Context, []agentsession.Revision) (map[agentsession.Revision]agentsession.Record, error)
	}); ok {
		revs := make([]agentsession.Revision, len(runs))
		for i, run := range runs {
			revs[i] = run.Settlement
		}
		var err error
		if batch, err = br.ReadRecords(ctx, revs); err != nil {
			return err
		}
	}
	for _, run := range runs {
		var turn persistedTurn
		if batch != nil {
			rec, ok := batch[run.Settlement]
			if !ok {
				return fmt.Errorf("Agent record revision %d is missing", run.Settlement)
			}
			if err := json.Unmarshal(rec.Data, &turn); err != nil {
				return fmt.Errorf("decode Agent Session record %q: %w", rec.Kind, err)
			}
		} else {
			var err error
			if turn, err = readDecoded[persistedTurn](ctx, s, run.Settlement); err != nil {
				return err
			}
		}
		s.addRecentLocked(agentevent.RunSummary{ID: turn.RunID, CommandID: turn.CommandID, ReceiptCursor: run.Receipt.Cursor, Status: turn.Status, Reason: turn.Reason, Output: turn.Output})
	}
	return nil
}

func publishLatestEvent(out chan agentevent.Event, ev agentevent.Event, drops *eventDropState) {
	if out == nil || cap(out) == 0 {
		return
	}
	if drops == nil {
		drops = &eventDropState{}
	}
	needed := 1
	if drops.count > 0 && cap(out) >= 2 {
		needed = 2
	}
	if len(out)+needed > cap(out) {
		queued := make([]agentevent.Event, 0, len(out))
		for draining := true; draining; {
			select {
			case existing := <-out:
				queued = append(queued, existing)
			default:
				draining = false
			}
		}
		for len(queued)+needed > cap(out) && len(queued) > 0 {
			evict := 0
			for i, item := range queued {
				if isStreamingDeltaPayload(item.Payload) {
					evict = i
					break
				}
			}
			dropped := queued[evict]
			if gap, ok := dropped.Payload.(agentevent.EventStreamGap); ok {
				drops.count += gap.Dropped
				drops.after = max(drops.after, gap.ResumeAfter)
			} else {
				drops.count++
				drops.after = max(drops.after, dropped.Cursor)
			}
			queued = append(queued[:evict], queued[evict+1:]...)
			if drops.count > 0 && cap(out) >= 2 {
				needed = 2
			}
		}
		for _, item := range queued {
			out <- item
		}
	}
	if drops.count > 0 && cap(out) >= 2 {
		out <- agentevent.Event{Cursor: ev.Cursor, RunID: ev.RunID, Payload: agentevent.EventStreamGap{Dropped: drops.count, ResumeAfter: drops.after}}
		drops.count, drops.after = 0, 0
	}
	out <- ev
}

func isStreamingDeltaPayload(payload agentevent.EventPayload) bool {
	switch v := payload.(type) {
	case agentevent.AssistantDelta, agentevent.ThinkingDelta, agentevent.ToolInputDelta:
		return true
	case agentevent.NestedEvent:
		return isStreamingDeltaPayload(v.Child.Payload)
	default:
		return false
	}
}

func cloneInput(in agentschema.Input) agentschema.Input {
	in.Context = append([]agentschema.ContextFragment(nil), in.Context...)
	in.Attachments = agentschema.CloneAttachments(in.Attachments)
	in.Goal = agentschema.CloneGoalMutation(in.Goal)
	in.HostData = agentschema.CloneHostData(in.HostData)
	return in
}

// RunSnapshot is a read-only view of one exact accepted Run.
type RunSnapshot struct {
	Receipt            agentevent.CommandReceipt
	Started, Suspended bool
	Result             *agentschema.Result
	Output             string
	FinishedAt         time.Time
}

func (s *Session) AcceptedControl(commandID string) (agentevent.CommandReceipt, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	c, found := s.controlReceipts[strings.TrimSpace(commandID)]
	return c.Receipt, found
}

func (s *Session) commandRunID(commandID string) (string, bool, error) {
	if err := s.usable(); err != nil {
		return "", false, err
	}
	s.mu.RLock()
	in := s.inputs[strings.TrimSpace(commandID)]
	s.mu.RUnlock()
	if in == nil {
		return "", false, nil
	}
	return in.Receipt.RunID, true, nil
}

func (s *Session) CommandRun(ctx context.Context, commandID string) (*Run, bool, error) {
	runID, found, err := s.commandRunID(commandID)
	if err != nil || !found {
		return nil, found, err
	}
	return s.AttachRun(ctx, runID)
}

func (run *Run) Snapshot() RunSnapshot {
	run.mu.RLock()
	defer run.mu.RUnlock()
	snap := RunSnapshot{
		Receipt:   agentevent.CommandReceipt{CommandID: run.commandID, RunID: run.id, Cursor: run.receipt},
		Started:   !run.startedAt.IsZero(),
		Suspended: run.result.Status == agentschema.ResultSuspended,
		Output:    run.content.String(), FinishedAt: run.finishedAt,
	}
	if run.settled && !snap.Suspended {
		r := run.result
		snap.Result = &r
	}
	return snap
}

func (s *Session) CommandSnapshot(ctx context.Context, commandID string) (RunSnapshot, bool, error) {
	runID, found, err := s.commandRunID(commandID)
	if err != nil || !found {
		return RunSnapshot{}, found, err
	}
	return s.RunSnapshot(ctx, runID)
}

func (s *Session) RunSnapshot(ctx context.Context, runID string) (RunSnapshot, bool, error) {
	if err := s.usable(); err != nil {
		return RunSnapshot{}, false, err
	}
	runID = strings.TrimSpace(runID)
	s.mu.RLock()
	live := s.runs[runID]
	entry, found := s.recovery.Runs[runID]
	s.mu.RUnlock()
	if live != nil {
		return live.Snapshot(), true, nil
	}
	if !found || entry.Settlement == 0 {
		return RunSnapshot{}, false, nil
	}
	turn, err := readDecoded[persistedTurn](ctx, s, entry.Settlement)
	if err != nil {
		return RunSnapshot{}, false, err
	}
	return RunSnapshot{
		Receipt: entry.Receipt, Started: entry.Started,
		Result: &agentschema.Result{Status: turn.Status, Reason: turn.Reason},
		Output: turn.Output, FinishedAt: turn.At,
	}, true, nil
}

func (s *Session) settledHandle(snap RunSnapshot) *Run {
	run := &Run{
		session: s, id: snap.Receipt.RunID, commandID: snap.Receipt.CommandID, receipt: snap.Receipt.Cursor,
		settled: true, result: *snap.Result, finishedAt: snap.FinishedAt,
		events: make(chan agentevent.Event), done: make(chan struct{}), executionDone: make(chan struct{}),
	}
	if snap.Started {
		run.startedAt = snap.FinishedAt
	}
	run.content.WriteString(snap.Output)
	if run.result.Status != agentschema.ResultCompleted && run.result.Status != agentschema.ResultAborted {
		run.err = &agentevent.RunError{Result: run.result}
	}
	run.endHandle()
	close(run.executionDone)
	return run
}

// Inspect prepares the exact provider-neutral request for one prospective start turn
// without admitting a command, mutating transcript/capabilities, or invoking a model/tool.
func (s *Session) Inspect(ctx context.Context, input agentschema.Input) (agentengine.Inspection, error) {
	if err := s.usable(); err != nil {
		return agentengine.Inspection{}, err
	}
	if input.Goal != nil {
		return agentengine.Inspection{}, errors.New("Agent Session inspection cannot preview an uncommitted Goal mutation")
	}
	commandID := strings.TrimSpace(input.IdempotencyKey)
	if commandID == "" {
		fp, err := agentschema.HashCanonical(struct {
			Session agentsession.Key
			Input   agentschema.Input
		}{s.key, input})
		if err != nil {
			return agentengine.Inspection{}, fmt.Errorf("fingerprint Agent Session inspection: %w", err)
		}
		commandID = "inspection-" + fp[:32]
		input.IdempotencyKey = commandID
	}
	if _, _, err := agentengine.EncodeInput(input); err != nil {
		return agentengine.Inspection{}, err
	}
	ctx = agentexecution.ContextWithInspection(ctx)
	s.mu.RLock()
	if s.active != nil {
		s.mu.RUnlock()
		return agentengine.Inspection{}, agentschema.ErrSessionBusy
	}
	rev, cpState, caps := s.revision, cloneBytes(s.engineState), agentschema.CloneRawStateMap(s.capabilities)
	s.mu.RUnlock()
	insp, err := agentengine.Inspect(ctx, s.agent.source, s.agent.cacheKeys, agentengine.InspectionRequest{
		Session: agentschema.SessionView{Key: s.key, Revision: uint64(rev)},
		Run:     agentschema.RunView{ID: commandID, CommandID: commandID, Cycle: 1, StartedAt: time.Now().UTC(), Delivery: agentschema.TurnDeliveryStart},
		Input:   input, State: cpState, Capabilities: caps,
	})
	if err != nil {
		return agentengine.Inspection{}, err
	}
	s.mu.RLock()
	unchanged := s.active == nil && s.revision == rev && bytes.Equal(s.engineState, cpState)
	s.mu.RUnlock()
	if !unchanged {
		return agentengine.Inspection{}, fmt.Errorf("%w: Agent Session changed during inspection", agentschema.ErrSessionBusy)
	}
	return insp, nil
}
