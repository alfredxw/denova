package lifecycle

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"

	agentcompaction "github.com/alfredxw/denova/agent/context/compaction"
	agenthistory "github.com/alfredxw/denova/agent/context/history"
	agentengine "github.com/alfredxw/denova/agent/engine"
	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
)

// LoadCanonicalHistory reuses an aligned active checkpoint or reconstructs it
// from the canonical source. Call before admission and structural operations.
func (s *Session) LoadCanonicalHistory(ctx context.Context, source agentcanonical.CanonicalHistorySource) error {
	if err := s.usable(); err != nil {
		return err
	}
	if source == nil {
		return errors.New("canonical history source is required")
	}
	head, err := source.CanonicalHistoryHead(ctx)
	if err != nil {
		return err
	}
	if head.Identity == "" || head.Revision == "" {
		return errors.New("canonical history head is incomplete")
	}
	s.mu.Lock()
	if s.active != nil && !s.active.isSuspended() || s.maintenance {
		s.mu.Unlock()
		return agentschema.ErrSessionBusy
	}
	s.canonicalSource = source
	cp, rev := s.messageCheckpoint, s.revision
	state, aligned, err := agentengine.AlignedCanonicalState(s.engineState, head)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	if aligned {
		s.engineState = state
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()
	if len(state) == 0 {
		restored, matched, err := agentengine.RestoreCanonicalCheckpoint(ctx, cp, head, source)
		if err != nil {
			return err
		}
		if matched {
			after, err := source.CanonicalHistoryHead(ctx)
			if err != nil {
				return err
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			if after != head || s.revision != rev || s.active != nil && !s.active.isSuspended() || s.maintenance {
				return agentschema.ErrSessionBusy
			}
			s.engineState = restored
			return nil
		}
	}
	messages, err := source.CanonicalMessages(ctx)
	if err != nil {
		return err
	}
	if after, err := source.CanonicalHistoryHead(ctx); err != nil {
		return err
	} else if after != head {
		return agentschema.ErrSessionBusy
	}
	return s.loadCanonicalMessages(ctx, messages, head)
}

// LoadCanonicalMessages refreshes an idle host-backed Session from the canonical lane.
func (s *Session) LoadCanonicalMessages(ctx context.Context, messages []*agentschema.Message) error {
	return s.loadCanonicalMessages(ctx, messages, agentcanonical.CanonicalHistoryHead{})
}

func (s *Session) loadCanonicalMessages(ctx context.Context, messages []*agentschema.Message, head agentcanonical.CanonicalHistoryHead) error {
	if err := s.usable(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active != nil && !s.active.isSuspended() || s.maintenance {
		return agentschema.ErrSessionBusy
	}
	outputCommitted := false
	if s.active != nil {
		s.active.mu.RLock()
		outputCommitted = s.active.snapshot.OutputCommit != nil
		s.active.mu.RUnlock()
	}
	change, err := agentengine.PrepareCanonicalImport(ctx, agentengine.CanonicalImportRequest{
		Session: s.key, Messages: messages, Head: head, State: s.engineState,
		Checkpoint: s.messageCheckpoint, Capabilities: s.capabilities,
		Active: s.active != nil, OutputCommitted: outputCommitted, Canonical: s.canonicalMessages,
	})
	if err != nil {
		return err
	}
	if change.Persist {
		var records []agentsession.Record
		for _, capName := range change.Invalidated {
			rec, err := sessionRecord(sessionCapabilityDeleteRecord, persistedCapability{Capability: capName})
			if err != nil {
				return err
			}
			records = append(records, rec)
		}
		rec, err := s.stateRecord(change.State, change.Checkpoint)
		if err != nil {
			return err
		}
		if err := s.appendRecordsLocked(ctx, append(records, rec)...); err != nil {
			return err
		}
	}
	s.engineState = change.State
	if s.canonicalMessages {
		s.messageCheckpoint = change.Checkpoint
	}
	for _, capName := range change.Invalidated {
		delete(s.capabilities, capName)
		delete(s.durableCapabilities, capName)
	}
	for _, id := range change.CompletionIDs {
		s.taskCompletions.delivered[id] = struct{}{}
		delete(s.taskCompletions.pending, id)
	}
	return nil
}

func (s *Session) stateRecord(state json.RawMessage, cp agentengine.PersistedMessageCheckpoint) (agentsession.Record, error) {
	if s.canonicalMessages {
		return sessionRecord(sessionMessageCheckpointRecord, cp)
	}
	return sessionRecord(sessionTranscriptRecord, persistedSessionTranscript{EngineState: state})
}

func (run *Run) commitCanonical(_ context.Context, update agentengine.CanonicalUpdate, commit func(agentcanonical.CanonicalCheckpoint) error) error {
	if !run.session.canonicalMessages {
		return commit(nil)
	}
	s := run.session
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.storageErr != nil {
		return s.storageErr
	}
	var records []agentsession.Record
	var nextState json.RawMessage
	var nextSnap agentengine.TurnSnapshot
	var cp agentengine.PersistedMessageCheckpoint
	var completionIDs []string
	prepared := false
	err := commit(func(receipt agentcanonical.CommitReceipt) (agentcanonical.JournalCheckpoint, error) {
		prepared, records, completionIDs = false, nil, nil
		if receipt.Revision == "" {
			return agentcanonical.JournalCheckpoint{}, errors.New("canonical checkpoint requires the product revision")
		}
		cand, err := agentengine.PrepareCanonicalCommit(s.engineState, s.capabilities, update, receipt)
		if err != nil {
			return agentcanonical.JournalCheckpoint{}, err
		}
		nextState, nextSnap, cp = cand.State, cand.Snapshot, cand.Checkpoint
		appendRec := func(kind string, v any) error {
			rec, err := sessionRecord(kind, v)
			if err != nil {
				return err
			}
			records = append(records, rec)
			return nil
		}
		if update.Stage == agentcanonical.CommitInput {
			if err := appendRec(sessionInputUpdateRecord, persistedInputUpdate{
				CommandID: nextSnap.CommandID, RunID: run.id, Status: inputConsumed, Delivery: nextSnap.Delivery,
			}); err != nil {
				return agentcanonical.JournalCheckpoint{}, err
			}
		}
		if err := appendRec(turnCheckpointRecord, cycleFact(nextSnap)); err != nil {
			return agentcanonical.JournalCheckpoint{}, err
		}
		if err := appendRec(sessionMessageCheckpointRecord, cp); err != nil {
			return agentcanonical.JournalCheckpoint{}, err
		}
		capRecs, err := contextCapabilityRecords(update.CapabilityStates)
		if err != nil {
			return agentcanonical.JournalCheckpoint{}, err
		}
		records = append(records, capRecs...)
		if update.Tool != nil {
			if err := appendRec(turnToolRecord, *update.Tool); err != nil {
				return agentcanonical.JournalCheckpoint{}, err
			}
		}
		for _, id := range cand.CompletionIDs {
			if _, delivered := s.taskCompletions.delivered[id]; !delivered {
				completionIDs = append(completionIDs, id)
			}
		}
		if len(completionIDs) > 0 {
			if err := appendRec(sessionTaskCompletionDeliveryRecord, persistedTaskCompletionDelivery{IDs: completionIDs}); err != nil {
				return agentcanonical.JournalCheckpoint{}, err
			}
		}
		prepared = true
		return agentcanonical.JournalCheckpoint{Session: s.Key(), ExpectedRevision: s.revision, Records: records}, nil
	})
	if err != nil {
		if errors.Is(err, agentsession.ErrCommitUnknown) {
			s.storageErr = err
		}
		return err
	}
	if !prepared {
		return errors.New("embedded canonical adapter omitted the Agent checkpoint")
	}
	if err := s.recordCommittedLocked(records, s.revision+1); err != nil {
		return err
	}
	s.revision += agentsession.Revision(len(records))
	s.engineState, s.messageCheckpoint = nextState, cp
	nextSnap.Capabilities = agentschema.CloneRawStateMap(s.capabilities)
	for capName, val := range update.CapabilityStates {
		s.capabilities[capName] = append(json.RawMessage(nil), val...)
		s.durableCapabilities[capName] = append(json.RawMessage(nil), val...)
		nextSnap.Capabilities[capName] = append(json.RawMessage(nil), val...)
	}
	if update.Tool != nil {
		run.tools[update.Tool.CallID] = *update.Tool
	}
	for _, id := range completionIDs {
		s.taskCompletions.delivered[id] = struct{}{}
		delete(s.taskCompletions.pending, id)
	}
	for _, rec := range records {
		if rec.Kind == sessionInputUpdateRecord {
			if err := s.replayInput(rec); err != nil {
				return err
			}
		}
	}
	nextSnap.State = append(json.RawMessage(nil), nextState...)
	run.mu.Lock()
	run.snapshot = nextSnap
	run.mu.Unlock()
	return nil
}

func (run *Run) commitProductAcceptance(ctx context.Context, result *agentschema.ToolResult, commit func(agentcanonical.CanonicalCheckpoint) error) error {
	if !run.session.canonicalMessages {
		return errors.New("product acceptance requires an embedded canonical journal")
	}
	run.session.mu.RLock()
	state := append(json.RawMessage(nil), run.session.engineState...)
	var fact *agentengine.PersistedTool
	if result != nil {
		stored, found := run.tools[agentexecution.CurrentToolExecutionID(ctx)]
		if !found || !stored.Started {
			run.session.mu.RUnlock()
			return errors.New("product tool acceptance requires its durable intent")
		}
		stored.Result, stored.Source = result, "product"
		fact = &stored
	}
	run.session.mu.RUnlock()
	snap, err := run.snapshotForCurrentCycle()
	if err != nil {
		return err
	}
	return run.commitCanonical(ctx, agentengine.CanonicalUpdate{Stage: agentcanonical.CommitContext, Snapshot: snap, State: state, Tool: fact}, commit)
}

type runJournalPort struct{ run *Run }

func (p runJournalPort) CommitCanonical(ctx context.Context, u agentengine.CanonicalUpdate, c func(agentcanonical.CanonicalCheckpoint) error) error {
	return p.run.commitCanonical(ctx, u, c)
}

func (p runJournalPort) CommitProductAcceptance(ctx context.Context, r *agentschema.ToolResult, c func(agentcanonical.CanonicalCheckpoint) error) error {
	return p.run.commitProductAcceptance(ctx, r, c)
}

func (p runJournalPort) ToolFacts() map[string]agentengine.PersistedTool { return p.run.toolFacts() }

func contextCapabilityRecords(states map[string]json.RawMessage) ([]agentsession.Record, error) {
	keys := make([]string, 0, len(states))
	for k := range states {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	recs := make([]agentsession.Record, 0, len(keys))
	for _, k := range keys {
		rec, err := sessionRecord(sessionCapabilitySetRecord, persistedCapability{Capability: k, State: states[k]})
		if err != nil {
			return nil, err
		}
		recs = append(recs, rec)
	}
	return recs, nil
}

func (run *Run) commitContextCheckpoint(update agentengine.TranscriptUpdated) error {
	run.session.mu.Lock()
	state, err := run.session.commitContextCheckpointLocked(context.Background(), update)
	run.session.mu.Unlock()
	if err != nil {
		return err
	}
	run.mu.Lock()
	run.snapshot.State = append(json.RawMessage(nil), state...)
	if run.snapshot.Capabilities == nil {
		run.snapshot.Capabilities = make(map[string]json.RawMessage)
	}
	for k, v := range update.CapabilityStates {
		run.snapshot.Capabilities[k] = append(json.RawMessage(nil), v...)
	}
	run.mu.Unlock()
	for k, v := range update.CapabilityStates {
		run.publishCapabilityUpdate(agentengine.CapabilityState{Capability: k, State: v})
	}
	return nil
}

func (s *Session) commitContextCheckpointLocked(ctx context.Context, update agentengine.TranscriptUpdated) (json.RawMessage, error) {
	if s.canonicalMessages {
		caps := agentschema.CloneRawStateMap(s.capabilities)
		for k, v := range update.CapabilityStates {
			caps[k] = v
		}
		state, err := agentengine.AlignCheckpoint(update.State, s.messageCheckpoint, nil)
		if err != nil {
			return nil, err
		}
		if update.State, _, err = agentengine.ProjectCheckpoint(state, caps); err != nil {
			return nil, err
		}
	}
	cp, err := agentengine.CanonicalMessageCheckpoint(update.State)
	if err != nil {
		return nil, err
	}
	same := bytes.Equal(s.engineState, update.State)
	for k, v := range update.CapabilityStates {
		same = same && bytes.Equal(s.durableCapabilities[k], v)
	}
	if !same {
		recs, err := contextCapabilityRecords(update.CapabilityStates)
		if err == nil {
			var stateRec agentsession.Record
			stateRec, err = s.stateRecord(update.State, cp)
			recs = append(recs, stateRec)
		}
		if err == nil {
			err = s.appendRecordsLocked(ctx, recs...)
		}
		if err != nil {
			return nil, err
		}
		s.engineState = append(json.RawMessage(nil), update.State...)
		if s.canonicalMessages {
			s.messageCheckpoint = cp
		}
		for k, v := range update.CapabilityStates {
			s.capabilities[k] = append(json.RawMessage(nil), v...)
			s.durableCapabilities[k] = append(json.RawMessage(nil), v...)
		}
	}
	return update.State, nil
}

func (s *Session) Compact(ctx context.Context, req agentcompaction.CompactionRequest) (agentcompaction.CompactionResult, error) {
	cmdID := strings.TrimSpace(req.IdempotencyKey)
	if cmdID == "" {
		cmdID = newPublicID("compact")
	}
	call, release, err := s.acquireMaintenance(cmdID)
	if err != nil {
		return agentcompaction.CompactionResult{}, err
	}
	defer release()
	out, err := s.engine.Compact(ctx, call, req, func(id string) { s.publishSessionEvent(agentevent.CompactionStarted{ID: id}) })
	if err != nil {
		return agentcompaction.CompactionResult{}, err
	}
	if out.Changed {
		if err := s.commitCompactionOutcome(out); err != nil {
			return agentcompaction.CompactionResult{}, err
		}
		s.publishSessionEvent(agentevent.CompactionCommitted{State: *agenthistory.CompactionStatePointer(out.Record, true), Metrics: out.Record.Metrics})
	}
	res := agentcompaction.CompactionResult{Changed: out.Changed}
	if view := agenthistory.CompactionStatePointer(out.Record, out.Changed || out.Record.Revision > 0); view != nil {
		res.State = *view
	}
	return res, nil
}

func (s *Session) RemoveCompaction(ctx context.Context, req agentcompaction.CompactionRemoveRequest) (bool, error) {
	cmdID := strings.TrimSpace(req.IdempotencyKey)
	if cmdID == "" {
		cmdID = newPublicID("remove-compaction")
	}
	call, release, err := s.acquireMaintenance(cmdID)
	if err != nil {
		return false, err
	}
	defer release()
	out, err := s.engine.RemoveCompaction(ctx, call, req, func(id string) { s.publishSessionEvent(agentevent.CompactionStarted{ID: id, Remove: true}) })
	if err != nil || !out.Changed {
		return false, err
	}
	if err := s.commitCompactionOutcome(out); err != nil {
		return false, err
	}
	s.publishSessionEvent(agentevent.CompactionRemoved{ID: out.Record.ID, Revision: out.Record.Revision})
	return true, nil
}

func (s *Session) acquireMaintenance(cmdID string) (agentengine.CompactionCall, func(), error) {
	if err := s.usable(); err != nil {
		return agentengine.CompactionCall{}, nil, err
	}
	s.mu.Lock()
	if s.active != nil || s.maintenance {
		s.mu.Unlock()
		return agentengine.CompactionCall{}, nil, agentschema.ErrSessionBusy
	}
	s.maintenance = true
	call := agentengine.CompactionCall{
		Session: agentschema.SessionView{Key: s.key, Revision: uint64(s.revision)}, CommandID: cmdID,
		OperationID: newPublicID("compaction"), State: append(json.RawMessage(nil), s.engineState...),
		Capabilities: agentschema.CloneRawStateMap(s.capabilities), History: s.canonicalSource,
	}
	s.mu.Unlock()
	return call, func() {
		s.mu.Lock()
		s.maintenance = false
		s.mu.Unlock()
	}, nil
}

func (s *Session) commitCompactionOutcome(out agentengine.CompactionOutcome) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.commitContextCheckpointLocked(context.Background(), agentengine.TranscriptUpdated{
		State: out.State, CapabilityStates: map[string]json.RawMessage{agenthistory.CompactionCapability: out.CompactionState},
	})
	return err
}

func (s *Session) publishSessionEvent(payload agentevent.EventPayload) {
	s.mu.Lock()
	s.publishLocked(agentevent.Event{Payload: payload})
	s.mu.Unlock()
}
