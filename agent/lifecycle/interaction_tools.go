package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	agentengine "github.com/alfredxw/denova/agent/engine"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

const (
	turnInteractionRecord         = "turn.interaction"
	turnInteractionResponseRecord = "turn.interaction_response"
	turnToolRecord                = "turn.tool"
)

type persistedInteraction struct {
	RunID         string          `json:"run_id"`
	Cycle         int             `json:"cycle"`
	InteractionID string          `json:"interaction_id"`
	ToolCallID    string          `json:"tool_call_id"`
	Request       json.RawMessage `json:"request"`
}

type persistedInteractionResponse struct {
	RunID         string          `json:"run_id"`
	InteractionID string          `json:"interaction_id"`
	Hash          string          `json:"hash"`
	Response      json.RawMessage `json:"response"`
	Resolution    json.RawMessage `json:"resolution"`
	State         string          `json:"state"`
	request       agentinteraction.InteractionRequest
}

func (stored persistedInteraction) pending(req agentinteraction.InteractionRequest) pendingInteraction {
	return pendingInteraction{
		request: req,
		snapshot: agentengine.InteractionSnapshot{
			ID: stored.InteractionID, OperationID: stored.RunID,
			Cycle: stored.Cycle, ToolCallID: stored.ToolCallID, Request: append(json.RawMessage(nil), stored.Request...),
		},
	}
}

func (run *Run) recordInteraction(ev agentengine.InteractionRequested) (agentinteraction.InteractionRequest, error) {
	encoded, err := json.Marshal(ev.Request)
	if err != nil {
		return agentinteraction.InteractionRequest{}, err
	}
	stored := persistedInteraction{RunID: run.id, Cycle: run.cycleValue(), InteractionID: ev.ID, ToolCallID: ev.ToolCallID, Request: encoded}
	run.session.mu.Lock()
	defer run.session.mu.Unlock()
	if err := run.session.appendRecordLocked(context.Background(), turnInteractionRecord, stored); err != nil {
		return agentinteraction.InteractionRequest{}, err
	}
	run.mu.Lock()
	run.interactions[ev.ID] = stored.pending(ev.Request)
	run.mu.Unlock()
	return ev.Request, nil
}

func (s *Session) replayInteraction(rec agentsession.Record) error {
	if rec.Kind == turnInteractionRecord {
		var stored persistedInteraction
		if err := json.Unmarshal(rec.Data, &stored); err != nil {
			return err
		}
		var req agentinteraction.InteractionRequest
		if err := json.Unmarshal(stored.Request, &req); err != nil {
			return err
		}
		run := s.runs[stored.RunID]
		if run == nil || stored.InteractionID == "" || req.ID != stored.InteractionID {
			return errors.New("invalid persisted interaction")
		}
		run.interactions[stored.InteractionID] = stored.pending(req)
		return nil
	}
	var stored persistedInteractionResponse
	if err := json.Unmarshal(rec.Data, &stored); err != nil {
		return err
	}
	run := s.runs[stored.RunID]
	if run == nil || stored.InteractionID == "" || stored.Hash == "" || !json.Valid(stored.Resolution) {
		return errors.New("invalid persisted interaction response")
	}
	if pending, ok := run.interactions[stored.InteractionID]; ok {
		stored.request = pending.request
	} else {
		stored.request = run.responses[stored.InteractionID].request
	}
	switch stored.State {
	case "answered":
		delete(run.interactions, stored.InteractionID)
	case "pending":
	default:
		return errors.New("invalid persisted interaction response state")
	}
	run.responses[stored.InteractionID] = stored
	return nil
}

func (run *Run) Respond(ctx context.Context, interactionID string, response agentinteraction.InteractionResponse) error {
	ctx, err := commandContext(ctx)
	if err != nil {
		return err
	}
	if run == nil || run.session == nil {
		return agentschema.ErrRunSettled
	}
	if err := run.session.usable(); err != nil {
		return err
	}
	interactionID = strings.TrimSpace(interactionID)
	encoded, err := json.Marshal(response)
	if err != nil {
		return err
	}
	hash, err := agentschema.HashCanonical(response)
	if err != nil {
		return err
	}
	run.session.mu.RLock()
	prev, answered := run.responses[interactionID]
	settled, owner := run.isSettled(), run.session.recovery.Interactions[interactionID].RunID
	run.session.mu.RUnlock()
	if settled {
		if owner != run.id {
			return agentschema.ErrInteractionStale
		}
		_, _, err := run.session.historicalResponse(ctx, interactionID, response)
		return err
	}
	if answered {
		if prev.Hash == hash {
			return nil
		}
		if prev.State == "answered" {
			return ErrIdempotencyConflict
		}
	}
	if err := run.usable(); err != nil {
		return err
	}
	run.mu.RLock()
	pending, found := run.interactions[interactionID]
	run.mu.RUnlock()
	if !found {
		return agentschema.ErrInteractionStale
	}
	var pubRes agentinteraction.InteractionResolution
	if pending.request.Verification != nil {
		pubRes, err = agentinteraction.ResolvePersistedStandardAsk(pending.snapshot.Request, response)
	} else {
		var snap agentengine.TurnSnapshot
		if snap, err = run.snapshotForCurrentCycle(); err == nil {
			pubRes, err = run.session.engine.ResolveInteraction(ctx, snap, pending.snapshot, response)
		}
	}
	if err != nil {
		return err
	}
	resBytes, err := json.Marshal(pubRes)
	if err != nil {
		return err
	}
	state, verifyChoice := "answered", ""
	if pending.request.Verification != nil {
		state = "pending"
		if !pubRes.Cancelled && len(pubRes.Answers) == 1 && len(pubRes.Answers[0].Values) == 1 {
			verifyChoice = pubRes.Answers[0].Values[0]
			if verifyChoice == "executed" || verifyChoice == "not_executed" {
				state = "answered"
			}
		}
	}
	stored := persistedInteractionResponse{RunID: run.id, InteractionID: interactionID, Hash: hash, Response: encoded, Resolution: resBytes, State: state, request: pending.request}
	respRec, err := sessionRecord(turnInteractionResponseRecord, stored)
	if err != nil {
		return err
	}
	records := []agentsession.Record{respRec}

	run.session.mu.Lock()
	if run.session.closing || run.session.closed || run.session.runs[run.id] != run {
		run.session.mu.Unlock()
		return agentschema.ErrSessionClosed
	}
	if prev, found := run.responses[interactionID]; found && prev.State == "answered" {
		run.session.mu.Unlock()
		if prev.Hash == hash {
			return nil
		}
		return ErrIdempotencyConflict
	}
	var confirmed *agentengine.PersistedTool
	if fact, ok := run.tools[pending.snapshot.ToolCallID]; ok && state == "answered" {
		if pending.request.Verification != nil {
			r := agenttool.SyntheticToolResult(agentschema.ToolResultSkipped, agentschema.ToolSyntheticSteeringBeforeStart, "The user verified that this operation did not take effect. No effect was applied by this call.")
			if verifyChoice == "executed" {
				r = agenttool.SyntheticToolResult(agentschema.ToolResultBlocked, agentschema.ToolSyntheticEffectUnknown, "The user verified that this operation took effect. Original result details are unavailable. Do not repeat the operation; inspect its current state if details are needed.")
			}
			fact.Result, fact.Source = &r, "user_verified_"+verifyChoice
			confirmed = &fact
		} else if fact.Descriptor != nil && fact.Descriptor.Capability == "ask" {
			r := agentschema.ToolResult{Status: agentschema.ToolResultSuccess, ModelContent: string(resBytes), DisplayContent: string(resBytes), Details: append(json.RawMessage(nil), resBytes...)}
			fact.Result, fact.Source = &r, "user_response"
			confirmed = &fact
		}
	}
	if confirmed != nil {
		rec, err := sessionRecord(turnToolRecord, confirmed)
		if err != nil {
			run.session.mu.Unlock()
			return err
		}
		records = append(records, rec)
	}
	if err := run.session.appendRecordsLocked(ctx, records...); err != nil {
		run.session.mu.Unlock()
		return err
	}
	run.responses[interactionID] = stored
	if confirmed != nil {
		run.tools[confirmed.CallID] = *confirmed
	}
	run.mu.Lock()
	if state == "answered" {
		delete(run.interactions, interactionID)
		if confirmed != nil {
			delete(run.openTools, confirmed.CallID)
		}
	}
	suspended := run.result.Status == agentschema.ResultSuspended
	run.mu.Unlock()
	run.session.mu.Unlock()
	if state == "pending" {
		return nil
	}
	run.publish(agentevent.InteractionResolved{ID: interactionID, Resolution: pubRes})
	if suspended {
		return nil
	}
	select {
	case run.controls <- agentengine.Control{Kind: agentengine.ControlInteractionResolved, InteractionID: interactionID, Resolution: pubRes}:
	case <-run.done:
	case <-ctx.Done():
	}
	return nil
}

func (s *Session) Respond(ctx context.Context, interactionID string, response agentinteraction.InteractionResponse) (agentinteraction.InteractionRequest, agentinteraction.InteractionResolution, error) {
	if err := s.usable(); err != nil {
		return agentinteraction.InteractionRequest{}, agentinteraction.InteractionResolution{}, err
	}
	interactionID = strings.TrimSpace(interactionID)
	var target *Run
	s.mu.RLock()
	for _, r := range s.runs {
		r.mu.RLock()
		_, pending := r.interactions[interactionID]
		r.mu.RUnlock()
		if _, answered := r.responses[interactionID]; pending || answered {
			target = r
			break
		}
	}
	s.mu.RUnlock()
	if target != nil {
		if err := target.Respond(ctx, interactionID, response); err != nil {
			return agentinteraction.InteractionRequest{}, agentinteraction.InteractionResolution{}, err
		}
	}
	return s.historicalResponse(ctx, interactionID, response)
}

func (s *Session) historicalResponse(ctx context.Context, id string, response agentinteraction.InteractionResponse) (agentinteraction.InteractionRequest, agentinteraction.InteractionResolution, error) {
	s.mu.RLock()
	entry, found := s.recovery.Interactions[strings.TrimSpace(id)]
	s.mu.RUnlock()
	if !found || entry.Response == 0 {
		return agentinteraction.InteractionRequest{}, agentinteraction.InteractionResolution{}, agentschema.ErrInteractionStale
	}
	rec, err := s.readRecord(ctx, entry.Response)
	if err != nil {
		return agentinteraction.InteractionRequest{}, agentinteraction.InteractionResolution{}, err
	}
	var stored persistedInteractionResponse
	if err := json.Unmarshal(rec.Data, &stored); err != nil {
		return agentinteraction.InteractionRequest{}, agentinteraction.InteractionResolution{}, err
	}
	hash, err := agentschema.HashCanonical(response)
	if err != nil {
		return agentinteraction.InteractionRequest{}, agentinteraction.InteractionResolution{}, err
	}
	if stored.Hash != hash {
		return agentinteraction.InteractionRequest{}, agentinteraction.InteractionResolution{}, ErrIdempotencyConflict
	}
	reqRec, err := s.readRecord(ctx, entry.Request)
	if err != nil {
		return agentinteraction.InteractionRequest{}, agentinteraction.InteractionResolution{}, err
	}
	var orig persistedInteraction
	var req agentinteraction.InteractionRequest
	var res agentinteraction.InteractionResolution
	if err := json.Unmarshal(reqRec.Data, &orig); err != nil {
		return req, res, err
	}
	if err := json.Unmarshal(orig.Request, &req); err != nil {
		return req, res, err
	}
	return req, res, json.Unmarshal(stored.Resolution, &res)
}

func (run *Run) recordToolStart(ev agentengine.ToolStarted) error {
	if ev.ExecutionAuthorized {
		if err := run.admitWork(context.Background()); err != nil {
			return err
		}
	}
	if ev.Event.CallID == "" {
		return errors.New("tool intent requires an execution ID")
	}
	args := append(json.RawMessage(nil), ev.Event.Arguments...)
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	fact := agentengine.PersistedTool{
		RunID: run.id, Cycle: run.cycleValue(), CallID: ev.Event.CallID, ProviderCallID: ev.Event.ProviderCallID,
		Name: ev.Event.Name, Index: ev.Event.Index, Arguments: args, Descriptor: ev.Event.Descriptor, Started: ev.ExecutionAuthorized,
	}
	run.session.mu.Lock()
	defer run.session.mu.Unlock()
	if prev, found := run.tools[fact.CallID]; found && prev.Started {
		return errors.New("tool execution ID was already started")
	}
	if err := run.session.appendRecordLocked(context.Background(), turnToolRecord, fact); err != nil {
		return err
	}
	run.tools[fact.CallID] = fact
	return nil
}

func (run *Run) recordToolResult(ev agentevent.ToolFinished) error {
	run.session.mu.Lock()
	defer run.session.mu.Unlock()
	fact, found := run.tools[ev.CallID]
	if !found {
		return errors.New("tool result has no durable intent")
	}
	res := ev.Projection
	if res == nil {
		v := agentschema.ToolResult{Status: agentschema.ToolResultSuccess, ModelContent: ev.Result, DisplayContent: ev.Result}
		if ev.IsError {
			v.Status = agentschema.ToolResultError
		}
		res = &v
	}
	run.mu.RLock()
	for _, inter := range run.interactions {
		if inter.snapshot.ToolCallID == ev.CallID && run.suspendReason != "" && res.Status != agentschema.ToolResultSuccess {
			run.mu.RUnlock()
			return nil
		}
	}
	run.mu.RUnlock()
	fact.Result, fact.Source = res, "tool"
	if err := run.session.appendRecordLocked(context.Background(), turnToolRecord, fact); err != nil {
		return err
	}
	run.tools[ev.CallID] = fact
	return nil
}

func (s *Session) replayTool(data json.RawMessage) error {
	var fact agentengine.PersistedTool
	if err := json.Unmarshal(data, &fact); err != nil {
		return err
	}
	run := s.runs[fact.RunID]
	if run == nil || fact.CallID == "" || fact.Name == "" || !json.Valid(fact.Arguments) {
		return errors.New("invalid persisted tool fact")
	}
	run.tools[fact.CallID] = fact
	if fact.Started && fact.Result == nil {
		run.openTools[fact.CallID] = agentevent.OpenToolSnapshot{CallID: fact.CallID, Name: fact.Name, RunID: run.id, Cycle: fact.Cycle}
	} else if fact.Result != nil {
		delete(run.openTools, fact.CallID)
	}
	return nil
}

func (run *Run) restoreEffectInteractions() error {
	run.session.mu.Lock()
	defer run.session.mu.Unlock()
	ids := make([]string, 0, len(run.tools))
	for id := range run.tools {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		fact := run.tools[id]
		if !fact.Started || fact.Result != nil || (fact.Descriptor != nil && fact.Descriptor.MutationScope == agenttool.ToolMutationNone) {
			continue
		}
		interID := "verify-" + id
		run.mu.RLock()
		_, pending := run.interactions[interID]
		run.mu.RUnlock()
		if pending {
			continue
		}
		req := agentinteraction.InteractionRequest{
			ID: interID, Kind: agentinteraction.InteractionAsk,
			Questions: []agentinteraction.InteractionQuestion{{
				ID: "effect", Prompt: "Did this tool operation take effect before execution stopped?",
				Options: []agentinteraction.InteractionOption{
					{Value: "executed", Label: "It took effect"},
					{Value: "not_executed", Label: "It did not take effect"},
					{Value: "unknown", Label: "I cannot determine yet", Recommended: true},
				},
			}},
			Verification: &agentinteraction.ToolEffectVerification{ExecutionID: id, Tool: fact.Name, Arguments: append(json.RawMessage(nil), fact.Arguments...)},
		}
		encoded, err := json.Marshal(req)
		if err != nil {
			return err
		}
		stored := persistedInteraction{RunID: run.id, Cycle: fact.Cycle, InteractionID: interID, ToolCallID: id, Request: encoded}
		if err := run.session.appendRecordLocked(context.Background(), turnInteractionRecord, stored); err != nil {
			return err
		}
		run.mu.Lock()
		run.interactions[interID] = stored.pending(req)
		run.mu.Unlock()
	}
	return nil
}

func (run *Run) awaitRecoveryInput() (agentengine.Status, error) {
	if err := run.restoreEffectInteractions(); err != nil {
		return "", err
	}
	for _, req := range run.pendingInteractionRequests() {
		run.publish(agentevent.InteractionRequested{Request: req})
	}
	for len(run.pendingInteractionRequests()) > 0 {
		select {
		case ctrl := <-run.controls:
			switch ctrl.Kind {
			case agentengine.ControlAbort:
				return agentengine.Aborted, nil
			case agentengine.ControlSuspend:
				return agentengine.Suspended, nil
			case agentengine.ControlPreempt, agentengine.ControlInteractionResolved:
			default:
				return "", fmt.Errorf("unsupported recovery control %q", ctrl.Kind)
			}
		case <-run.ctx.Done():
			return "", run.ctx.Err()
		}
	}
	return "", nil
}

func (run *Run) toolFacts() map[string]agentengine.PersistedTool {
	run.session.mu.RLock()
	defer run.session.mu.RUnlock()
	return agentschema.CloneAny(run.tools).(map[string]agentengine.PersistedTool)
}
