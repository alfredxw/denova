package interactive

import (
	interactivestate "denova/internal/interactive/state"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

const maxEditableTurnNarrativeBytes = 512 * 1024

type UpdateTurnPresentationRequest struct {
	BranchID     string          `json:"branch_id"`
	TurnID       string          `json:"-"`
	Presentation json.RawMessage `json:"presentation"`
}

type TurnBackgroundRevisedEvent struct {
	V          int                   `json:"v"`
	Type       string                `json:"type"`
	ID         string                `json:"id"`
	ParentID   string                `json:"parent_id"`
	BranchID   string                `json:"branch_id"`
	Ts         string                `json:"ts"`
	TurnID     string                `json:"turn_id"`
	Background *PresentationMaterial `json:"background"`
}

type TurnPresentationRevisedEvent struct {
	V            int               `json:"v"`
	Type         string            `json:"type"`
	ID           string            `json:"id"`
	ParentID     string            `json:"parent_id"`
	BranchID     string            `json:"branch_id"`
	Ts           string            `json:"ts"`
	TurnID       string            `json:"turn_id"`
	Presentation *TurnPresentation `json:"presentation"`
}

func (s *Store) AppendTurn(storyID string, req AppendTurnRequest) (TurnEvent, error) {
	var event TurnEvent
	err := s.withStoryMutation(storyID, func() error {
		meta, lines, err := s.readStoryRecentLocked(storyID, req.BranchID)
		if err != nil {
			return err
		}
		branchID, branch, err := resolveBranch(meta, req.BranchID)
		if err != nil {
			return err
		}
		if branchIsTerminal(lines, branch.Head) {
			return fmt.Errorf("current branch is terminal; create a new branch from a historical turn")
		}
		var parentID any
		if branch.Head != "" {
			parentID = branch.Head
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		event = TurnEvent{
			V: schemaVersion, Type: StoryEventTypeTurn, ID: newID("ev"), ParentID: parentID, BranchID: branchID, Ts: now,
			User: req.User, Narrative: req.Narrative, Thinking: strings.TrimSpace(req.Thinking),
			DisplayEvents: sanitizeDisplayEvents(req.DisplayEvents), ModelContextMessages: sanitizeModelContextMessages(req.ModelContextMessages),
			Flags: map[string]bool{"pinned": false, "locked": false},
		}
		branch.Head = event.ID
		generatePendingStoryTitle(&meta, event.Narrative)
		meta.Branches[branchID], meta.UpdatedAt = branch, now
		conts, err := newModelContextProviderContinuationEvents(event.ID, event.BranchID, event.Ts, event.ModelContextMessages)
		if err != nil {
			return err
		}
		return s.appendAndSyncLocked(storyID, meta, append([]any{event}, conts...)...)
	})
	return event, err
}

func (s *Store) AppendTurnDisplayEvent(storyID, branchID, turnID string, event DisplayEvent) error {
	events := sanitizeDisplayEvents([]DisplayEvent{event})
	if len(events) == 0 {
		return nil
	}
	return s.withStoryMutation(storyID, func() error {
		meta, lines, err := s.readStoryRecentLocked(storyID, branchID)
		if err != nil {
			return err
		}
		branchID, _, err = resolveBranch(meta, branchID)
		if err != nil {
			return err
		}
		turnID = strings.TrimSpace(turnID)
		if turnID == "" {
			return fmt.Errorf("display event requires a turn ID")
		}
		if err := requireLatestLogicalTurn(meta, lines, branchID, turnID); err != nil {
			return err
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		meta.UpdatedAt = now
		rev := TurnDisplayAppendedEvent{V: schemaVersion, Type: StoryEventTypeTurnDisplayAppended, ID: newID("tda"), ParentID: turnID, BranchID: branchID, Ts: now, TurnID: turnID, Display: events[0]}
		return s.appendAndSyncLocked(storyID, meta, rev)
	})
}

func (s *Store) RewindToTurnParent(storyID string, req RewindTurnRequest) error {
	return s.withStoryMutation(storyID, func() error {
		turnID := strings.TrimSpace(req.TurnID)
		if turnID == "" {
			return fmt.Errorf("turn ID is required")
		}
		meta, lines, err := s.readStoryRecentLocked(storyID, req.BranchID)
		if err != nil {
			return err
		}
		branchID, branch, err := resolveBranch(meta, req.BranchID)
		if err != nil {
			return err
		}
		path, pathSet := eventPath(branch.Head, eventsByID(lines))
		if !pathSet[turnID] {
			return fmt.Errorf("turn is not on current branch path: %s", turnID)
		}
		_, target := turnRecordOnPath(path, turnID)
		if target == nil {
			return fmt.Errorf("turn not found: %s", turnID)
		}
		prevHead := branch.Head
		branch.Head = parentIDFromRaw(target.Raw)
		projected, err := projectStoryEventOverlays(lines)
		if err != nil {
			return err
		}
		byID := eventsByID(projected)
		pathToParent, _ := eventPath(branch.Head, byID)
		nextLatest, nextDepth := nearestTurnAncestor(branch.Head, byID), 0
		for _, r := range pathToParent {
			if r.Envelope.Type == StoryEventTypeTurn {
				nextDepth++
			}
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		meta.Branches[branchID], meta.UpdatedAt = branch, now
		stateCP := stateFromPath(pathToParent)
		var planCP *BranchPlan
		if turnID == latestLogicalTurnID(meta, lines, branchID) {
			if proj, err := s.storyBranchProjectionLocked(storyID, branchID); err == nil {
				stateCP, planCP = cloneStoryState(proj.StateBeforeLatest), cloneBranchPlan(proj.PlanBeforeLatest)
			}
		} else if nextLatest != "" {
			if cp, err := s.checkpointAtTurnLocked(storyID, nextLatest); err == nil {
				planCP = cloneBranchPlan(cp.Plan)
			}
		}
		ev := BranchHeadMovedEvent{V: schemaVersion, Type: StoryEventTypeBranchHeadMoved, ID: newID("bhm"), ParentID: branch.Head, BranchID: branchID, Ts: now, PreviousHead: prevHead, NextHead: branch.Head, NextLatestTurnID: nextLatest, NextDepth: nextDepth, StateCheckpoint: stateCP, PlanCheckpoint: planCP, Reason: "rewind_to_turn_parent"}
		return s.appendAndSyncLocked(storyID, meta, ev)
	})
}

func (s *Store) UpdateTurnNarrative(storyID string, req UpdateTurnNarrativeRequest) (UpdateTurnNarrativeResult, error) {
	var res UpdateTurnNarrativeResult
	err := s.withStoryMutation(storyID, func() error {
		turnID := strings.TrimSpace(req.TurnID)
		narrative := strings.TrimSpace(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(req.Narrative))
		if turnID == "" || narrative == "" || len([]byte(narrative)) > maxEditableTurnNarrativeBytes {
			return fmt.Errorf("valid turn_id and bounded non-empty narrative are required")
		}
		meta, lines, err := s.readStoryRecentLocked(storyID, req.BranchID)
		if err != nil {
			return err
		}
		branchID, _, err := resolveBranch(meta, strings.TrimSpace(req.BranchID))
		if err != nil {
			return err
		}
		if err := requireLatestLogicalTurn(meta, lines, branchID, turnID); err != nil {
			return err
		}
		snap, err := snapshotFromLines(storyID, branchID, meta, lines)
		if err != nil {
			return err
		}
		if snap.CurrentTurn == nil || snap.CurrentTurn.ID != turnID {
			return fmt.Errorf("turn not found: %s", turnID)
		}
		turn := *snap.CurrentTurn
		if req.ExpectedNarrative != nil && turn.Narrative != *req.ExpectedNarrative {
			return fmt.Errorf("AI reply changed; reload before editing")
		}
		if turn.Narrative == narrative {
			res = UpdateTurnNarrativeResult{Turn: turn}
			return nil
		}
		turn.Narrative = narrative
		if turn.TerminalOutcome != nil && turn.TerminalOutcome.Terminal && turn.TerminalOutcome.CausedByTurnID == turn.ID {
			o := *turn.TerminalOutcome
			o.FinalNarrativeSummary = trimBytes(narrative, maxInteractiveTextBytes)
			turn.TerminalOutcome = &o
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		meta.UpdatedAt = now
		ev := TurnNarrativeRevisedEvent{V: schemaVersion, Type: StoryEventTypeTurnNarrativeRevised, ID: newID("tnr"), ParentID: turnID, BranchID: branchID, Ts: now, TurnID: turnID, Narrative: narrative}
		if err := s.appendAndSyncLocked(storyID, meta, ev); err != nil {
			return err
		}
		res = UpdateTurnNarrativeResult{Turn: turn}
		return nil
	})
	return res, err
}

func (s *Store) UpdateTurnPresentation(storyID string, req UpdateTurnPresentationRequest) error {
	var requested struct {
		Background *PresentationMaterial `json:"background"`
	}
	if err := json.Unmarshal(req.Presentation, &requested); err != nil {
		return fmt.Errorf("invalid presentation patch: %w", err)
	}
	if requested.Background != nil && !requested.Background.Focus.valid() {
		return fmt.Errorf("invalid image focus")
	}
	return s.withStoryMutation(storyID, func() error {
		meta, lines, err := s.readStoryRecentLocked(storyID, req.BranchID)
		if err != nil {
			return err
		}
		branchID, _, err := resolveBranch(meta, req.BranchID)
		if err != nil {
			return err
		}
		if err := requireLatestLogicalTurn(meta, lines, branchID, req.TurnID); err != nil {
			return err
		}
		snap, err := snapshotFromLines(storyID, branchID, meta, lines)
		if err != nil {
			return err
		}
		settings := NormalizeStoryPresentationSettings(meta.PresentationSettings)
		base := &TurnPresentation{Background: settings.DefaultBackground, Ambient: settings.DefaultAmbient}
		if snap.CurrentTurn.TurnResult != nil && snap.CurrentTurn.TurnResult.Presentation != nil {
			base = snap.CurrentTurn.TurnResult.Presentation
		}
		stage, receipt := ResolvePresentationPatch(s.root, base, req.Presentation, &StoryPresentationSettings{Background: true, Characters: true, Ambient: true})
		if receipt == nil || receipt.Applied == 0 || receipt.Ignored > 0 {
			return fmt.Errorf("presentation patch was not applied: %+v", receipt)
		}
		if stage.Background != nil && requested.Background != nil {
			stage.Background.Focus = requested.Background.Focus
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		meta.UpdatedAt = now
		ev := TurnPresentationRevisedEvent{V: schemaVersion, Type: StoryEventTypeTurnPresentationRevised, ID: newID("tpr"), ParentID: req.TurnID, BranchID: branchID, Ts: now, TurnID: req.TurnID, Presentation: stage}
		return s.appendAndSyncLocked(storyID, meta, ev)
	})
}

func (s *Store) AppendStateDelta(storyID string, req AppendStateDeltaRequest) (StateDeltaEvent, error) {
	var event StateDeltaEvent
	err := s.withStoryMutation(storyID, func() error {
		ops, actorOps := normalizeStateOps(req.Ops), normalizeActorStateOps(req.ActorOps)
		if len(ops) == 0 && len(actorOps) == 0 {
			return fmt.Errorf("state delta cannot be empty")
		}
		for _, op := range ops {
			if err := validateStateOp(op); err != nil {
				return err
			}
		}
		for _, op := range actorOps {
			if err := validateActorStateOp(op); err != nil {
				return err
			}
		}
		meta, lines, err := s.readStoryRecentLocked(storyID, req.BranchID)
		if err != nil {
			return err
		}
		branchID, _, err := resolveBranch(meta, req.BranchID)
		if err != nil {
			return err
		}
		parentID := firstNonEmptyString(req.ParentID, latestLogicalTurnID(meta, lines, branchID))
		if parentID == "" {
			return fmt.Errorf("state delta requires a turn ID")
		}
		if err := requireLatestLogicalTurn(meta, lines, branchID, parentID); err != nil {
			return err
		}
		projected, err := projectStoryEventOverlays(lines)
		if err != nil {
			return err
		}
		rec, ok := eventsByID(projected)[parentID]
		if !ok || rec.Envelope.Type != StoryEventTypeTurn {
			return fmt.Errorf("turn not found: %s", parentID)
		}
		var turn TurnEvent
		if err := mapToStruct(rec.Raw, &turn); err != nil {
			return err
		}
		nextOps, nextActorOps := ops, actorOps
		if turn.StateDelta != nil {
			nextOps = append(append([]interactivestate.Op(nil), turn.StateDelta.Ops...), ops...)
			nextActorOps = append(append([]ActorStateOp(nil), turn.StateDelta.ActorOps...), actorOps...)
		}
		proj, err := s.storyBranchProjectionLocked(storyID, branchID)
		if err != nil {
			return err
		}
		actorState := actorStateSystemFromSnapshot(meta.ActorStateSchema, s.storyDirectorForMeta(meta).ActorState)
		if err := validateActorResourcesAfterOps(actorState, proj.StateBeforeLatest, nextOps, nextActorOps); err != nil {
			return err
		}
		delta, now := newStateDeltaWithActorOps(nextOps, nextActorOps), time.Now().UTC().Format(time.RFC3339Nano)
		rev := TurnStateRevisedEvent{V: schemaVersion, Type: StoryEventTypeTurnStateRevised, ID: newID("tsr"), ParentID: parentID, BranchID: branchID, Ts: now, TurnID: parentID, StateDelta: &delta, StateStatus: "ready", Reason: "state_settled"}
		event, meta.UpdatedAt = newStateDeltaEventWithActorOps(rev.ID, parentID, branchID, now, ops, actorOps), now
		return s.appendAndSyncLocked(storyID, meta, rev)
	})
	return event, err
}

func (s *Store) RerollRuleResolution(storyID, resolutionID string, req RuleResolutionRerollRequest) (RuleResolution, error) {
	var next RuleResolution
	err := s.withStoryMutation(storyID, func() error {
		if resolutionID = strings.TrimSpace(resolutionID); resolutionID == "" {
			return fmt.Errorf("rule resolution ID is required")
		}
		meta, lines, err := s.readStoryRecentLocked(storyID, req.BranchID)
		if err != nil {
			return err
		}
		branchID, branch, err := resolveBranch(meta, req.BranchID)
		if err != nil {
			return err
		}
		turnID := firstNonEmptyString(req.TurnID, latestLogicalTurnID(meta, lines, branchID))
		if err := requireLatestLogicalTurn(meta, lines, branchID, turnID); err != nil {
			return err
		}
		projected, err := projectStoryEventOverlays(lines)
		if err != nil {
			return err
		}
		path, _ := eventPath(branch.Head, eventsByID(projected))
		var target TurnEvent
		for _, rec := range path {
			if rec.Envelope.ID == turnID && rec.Envelope.Type == StoryEventTypeTurn {
				var t TurnEvent
				if mapToStruct(rec.Raw, &t) == nil && t.RuleResolution != nil && t.RuleResolution.ID == resolutionID {
					target = t
					break
				}
			}
		}
		if target.ID == "" {
			return fmt.Errorf("rule resolution not found on current path: %s", resolutionID)
		}
		proj, err := s.storyBranchProjectionLocked(storyID, branchID)
		if err != nil {
			return err
		}
		state, director := cloneStoryState(proj.StateBeforeLatest), s.storyDirectorForMeta(meta)
		actorState := actorStateSystemFromSnapshot(meta.ActorStateSchema, director.ActorState)
		applyLegacyActorStateAliases(state, meta.ActorStateSchema)
		if next, err = ResolveTurnRulesWithStorySettings(storyID, branchID, state, director, meta.CheckSettings, NormalizeTurnCheckRequest(target.RuleResolution.Request)); err != nil {
			return err
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		next.CreatedAt, next.ID = now, newID("rr")
		var existingOps []interactivestate.Op
		var existingActorOps []ActorStateOp
		if target.StateDelta != nil {
			existingOps, existingActorOps = target.StateDelta.Ops, target.StateDelta.ActorOps
		}
		nextOps := removeRuleResolutionStateOps(existingOps, target.RuleResolution.ID)
		nextActorOps := removeRuleResolutionActorOps(existingActorOps, target.RuleResolution.ID)
		ruleState := cloneActorStateRoot(state)
		applyStateDeltaToProjection(ruleState, StateDelta{Ops: nextOps, ActorOps: nextActorOps})
		ruleOps, ruleActorOps := applyRuleStateConsumptionV2(ruleState, actorState, target.ID, &next, director.Strategy.RuleStateConsumptionMode)
		nextOps, nextActorOps = append(nextOps, ruleOps...), append(nextActorOps, ruleActorOps...)
		for _, op := range nextOps {
			if err := validateStateOp(op); err != nil {
				return err
			}
		}
		for _, op := range nextActorOps {
			if err := validateActorStateOp(op); err != nil {
				return err
			}
		}
		if err := validateActorResourcesAfterOps(actorState, state, nextOps, nextActorOps); err != nil {
			return err
		}
		rev := TurnStateRevisedEvent{V: schemaVersion, Type: StoryEventTypeTurnStateRevised, ID: newID("tsr"), ParentID: target.ID, BranchID: branchID, Ts: now, TurnID: target.ID, RuleResolution: &next, Reason: "rule_rerolled"}
		if len(nextOps) > 0 || len(nextActorOps) > 0 {
			d := newStateDeltaWithActorOps(nextOps, nextActorOps)
			rev.StateDelta, rev.StateStatus = &d, "ready"
		} else {
			rev.ClearStateDelta, rev.StateStatus = true, "pending"
		}
		if term := terminalOutcomeFromRuleResolution(next, target.ID, target.Narrative); term != nil {
			rev.TerminalOutcome = term
		} else {
			rev.ClearTerminalOutcome = true
		}
		meta.UpdatedAt = now
		return s.appendAndSyncLocked(storyID, meta, rev)
	})
	return next, err
}
