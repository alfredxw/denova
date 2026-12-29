package interactive

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strings"

	"denova/config"
	"denova/internal/agents/conversationconfig"
	"denova/internal/agents/conversationjournal"
	"denova/internal/agents/toolartifact"
	interactivestate "denova/internal/interactive/state"
)

const maxEditableTurnNarrativeBytes = 512 * 1024

var ErrStoryContextRevisionConflict = errors.New("interactive story context revision conflict")

type UpdateTurnPresentationRequest struct {
	BranchID     string          `json:"branch_id"`
	TurnID       string          `json:"-"`
	Presentation json.RawMessage `json:"presentation"`
}

type TurnBackgroundRevisedEvent struct {
	storyEventHeader
	TurnID     string                `json:"turn_id"`
	Background *PresentationMaterial `json:"background"`
}

type TurnPresentationRevisedEvent struct {
	storyEventHeader
	TurnID       string            `json:"turn_id"`
	Presentation *TurnPresentation `json:"presentation"`
}

func (s *Store) AppendTurn(storyID string, req AppendTurnRequest) (TurnEvent, error) {
	var event TurnEvent
	err := s.withStoryMutation(storyID, func() error {
		meta, lines, branchID, branch, err := s.loadBranchLocked(storyID, req.BranchID)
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
		now := nowUTC()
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
		meta, lines, branchID, _, err := s.loadBranchLocked(storyID, branchID)
		if err != nil {
			return err
		}
		if turnID = strings.TrimSpace(turnID); turnID == "" {
			return fmt.Errorf("display event requires a turn ID")
		}
		if err := requireLatestLogicalTurn(meta, lines, branchID, turnID); err != nil {
			return err
		}
		now := nowUTC()
		meta.UpdatedAt = now
		return s.appendAndSyncLocked(storyID, meta, TurnDisplayAppendedEvent{
			storyEventHeader: newEventHeader(StoryEventTypeTurnDisplayAppended, newID("tda"), turnID, branchID, now),
			TurnID:           turnID, Display: events[0],
		})
	})
}

// AppendTurnMediaEvent attaches a settled non-causal media display event
// (such as an interactive illustration) to any turn on the target branch's
// active path without requiring turnID to remain the latest turn.
func (s *Store) AppendTurnMediaEvent(storyID, branchID, turnID string, event DisplayEvent) error {
	events := sanitizeDisplayEvents([]DisplayEvent{event})
	if len(events) == 0 {
		return nil
	}
	return s.withStoryMutation(storyID, func() error {
		meta, lines, branchID, branch, err := s.loadBranchLocked(storyID, branchID)
		if err != nil {
			return err
		}
		if turnID = strings.TrimSpace(turnID); turnID == "" {
			return fmt.Errorf("media display event requires a turn ID")
		}
		path, pathSet := eventPath(branch.Head, eventsByID(lines))
		if !pathSet[turnID] {
			return fmt.Errorf("turn is not on current branch path: %s", turnID)
		}
		if _, target := turnRecordOnPath(path, turnID); target == nil {
			return fmt.Errorf("turn not found: %s", turnID)
		}
		now := nowUTC()
		meta.UpdatedAt = now
		return s.appendAndSyncLocked(storyID, meta, TurnDisplayAppendedEvent{
			storyEventHeader: newEventHeader(StoryEventTypeTurnDisplayAppended, newID("tda"), turnID, branchID, now),
			TurnID:           turnID, Display: events[0],
		})
	})
}

func (s *Store) RewindToTurnParent(storyID string, req RewindTurnRequest) error {
	return s.withStoryMutation(storyID, func() error {
		turnID := strings.TrimSpace(req.TurnID)
		if turnID == "" {
			return fmt.Errorf("turn ID is required")
		}
		meta, lines, branchID, branch, err := s.loadBranchLocked(storyID, req.BranchID)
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
		wasLatest := turnID == latestLogicalTurnID(meta, lines, branchID)
		prevHead := branch.Head
		branch.Head = parentIDFromRaw(target.Raw)
		h, err := s.openStoryJournalLocked(storyID)
		if err != nil {
			return err
		}
		var (
			stateCP, parentStateCP map[string]any
			planCP, parentPlanCP   *BranchPlan
			nextLatest             string
			nextDepth              int
		)
		if wasLatest {
			if stateCP, planCP, nextDepth, err = s.resolveTurnParentCheckpointLocked(h, branchID, turnID, branch.Head); err != nil {
				return err
			}
			nextLatest = h.projection.nearestTurnAncestor(branch.Head)
		} else {
			cp, err := s.checkpointAtStoryEventLocked(h, branch.Head)
			if err != nil {
				return err
			}
			stateCP, planCP, nextLatest, nextDepth = cloneStoryState(cp.State), cloneBranchPlan(cp.Plan), cp.LatestTurnID, cp.Depth
		}
		if nextLatest != "" {
			parentCP, err := s.checkpointAtStoryEventLocked(h, h.projection.turnParentID(nextLatest))
			if err != nil {
				return err
			}
			parentStateCP, parentPlanCP = cloneStoryState(parentCP.State), cloneBranchPlan(parentCP.Plan)
		}
		now := nowUTC()
		meta.Branches[branchID], meta.UpdatedAt = branch, now
		return s.appendAndSyncLocked(storyID, meta, BranchHeadMovedEvent{
			storyEventHeaderOptParent: newOptParentHeader(StoryEventTypeBranchHeadMoved, newID("bhm"), branch.Head, branchID, now),
			PreviousHead:              prevHead, NextHead: branch.Head, NextLatestTurnID: nextLatest, NextDepth: nextDepth,
			StateCheckpoint: stateCP, ParentStateCheckpoint: parentStateCP, PlanCheckpoint: planCP, ParentPlanCheckpoint: parentPlanCP, Reason: "rewind_to_turn_parent",
		})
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
		meta, lines, branchID, _, err := s.loadBranchLocked(storyID, req.BranchID)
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
		now := nowUTC()
		meta.UpdatedAt = now
		if err := s.appendAndSyncLocked(storyID, meta, TurnNarrativeRevisedEvent{
			storyEventHeader: newEventHeader(StoryEventTypeTurnNarrativeRevised, newID("tnr"), turnID, branchID, now),
			TurnID:           turnID, Narrative: narrative,
		}); err != nil {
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
		meta, lines, branchID, _, err := s.loadBranchLocked(storyID, req.BranchID)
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
		now := nowUTC()
		meta.UpdatedAt = now
		return s.appendAndSyncLocked(storyID, meta, TurnPresentationRevisedEvent{
			storyEventHeader: newEventHeader(StoryEventTypeTurnPresentationRevised, newID("tpr"), req.TurnID, branchID, now),
			TurnID:           req.TurnID, Presentation: stage,
		})
	})
}

func (s *Store) AppendStateDelta(storyID string, req AppendStateDeltaRequest) (StateDeltaEvent, error) {
	var event StateDeltaEvent
	err := s.withStoryMutation(storyID, func() error {
		ops, actorOps := normalizeStateOps(req.Ops), normalizeActorStateOps(req.ActorOps)
		if len(ops) == 0 && len(actorOps) == 0 {
			return fmt.Errorf("state delta cannot be empty")
		}
		if err := validateStateDelta(StateDelta{Ops: ops, ActorOps: actorOps}, false); err != nil {
			return err
		}
		meta, lines, branchID, _, err := s.loadBranchLocked(storyID, req.BranchID)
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
		turn, err := decodeRaw[TurnEvent](rec.Raw)
		if err != nil {
			return err
		}
		nextOps, nextActorOps := ops, actorOps
		if turn.StateDelta != nil {
			nextOps = append(append([]interactivestate.Op(nil), turn.StateDelta.Ops...), ops...)
			nextActorOps = append(append([]ActorStateOp(nil), turn.StateDelta.ActorOps...), actorOps...)
		}
		h, err := s.openStoryJournalLocked(storyID)
		if err != nil {
			return err
		}
		beforeState, _, _, err := s.resolveTurnParentCheckpointLocked(h, branchID, parentID, h.projection.turnParentID(parentID))
		if err != nil {
			return err
		}
		actorState := actorStateSystemFromSnapshot(meta.ActorStateSchema, s.storyDirectorForMeta(meta).ActorState)
		if err := validateActorResourcesAfterOps(actorState, beforeState, nextOps, nextActorOps); err != nil {
			return err
		}
		delta, now := newStateDeltaWithActorOps(nextOps, nextActorOps), nowUTC()
		rev := TurnStateRevisedEvent{storyEventHeader: newEventHeader(StoryEventTypeTurnStateRevised, newID("tsr"), parentID, branchID, now), TurnID: parentID, StateDelta: &delta, StateStatus: "ready", Reason: "state_settled"}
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
		meta, lines, branchID, branch, err := s.loadBranchLocked(storyID, req.BranchID)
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
				if t, err := decodeRaw[TurnEvent](rec.Raw); err == nil && t.RuleResolution != nil && t.RuleResolution.ID == resolutionID {
					target = t
					break
				}
			}
		}
		if target.ID == "" {
			return fmt.Errorf("rule resolution not found on current path: %s", resolutionID)
		}
		h, err := s.openStoryJournalLocked(storyID)
		if err != nil {
			return err
		}
		state, _, _, err := s.resolveTurnParentCheckpointLocked(h, branchID, turnID, h.projection.turnParentID(turnID))
		if err != nil {
			return err
		}
		director := s.storyDirectorForMeta(meta)
		actorState := actorStateSystemFromSnapshot(meta.ActorStateSchema, director.ActorState)
		applyLegacyActorStateAliases(state, meta.ActorStateSchema)
		if next, err = ResolveTurnRulesWithStorySettings(storyID, branchID, state, director, meta.CheckSettings, NormalizeTurnCheckRequest(target.RuleResolution.Request)); err != nil {
			return err
		}
		now := nowUTC()
		next.CreatedAt, next.ID = now, newID("rr")
		var existingOps []interactivestate.Op
		var existingActorOps []ActorStateOp
		if target.StateDelta != nil {
			existingOps, existingActorOps = target.StateDelta.Ops, target.StateDelta.ActorOps
		}
		nextOps, nextActorOps := removeRuleResolutionStateOps(existingOps, target.RuleResolution.ID), removeRuleResolutionActorOps(existingActorOps, target.RuleResolution.ID)
		ruleState := cloneActorStateRoot(state)
		applyStateDeltaToProjection(ruleState, StateDelta{Ops: nextOps, ActorOps: nextActorOps})
		ruleOps, ruleActorOps := applyRuleStateConsumptionV2(ruleState, actorState, target.ID, &next, director.Strategy.RuleStateConsumptionMode)
		nextOps, nextActorOps = append(nextOps, ruleOps...), append(nextActorOps, ruleActorOps...)
		if err := validateStateDelta(StateDelta{Ops: nextOps, ActorOps: nextActorOps}, false); err != nil {
			return err
		}
		if err := validateActorResourcesAfterOps(actorState, state, nextOps, nextActorOps); err != nil {
			return err
		}
		rev := TurnStateRevisedEvent{storyEventHeader: newEventHeader(StoryEventTypeTurnStateRevised, newID("tsr"), target.ID, branchID, now), TurnID: target.ID, RuleResolution: &next, Reason: "rule_rerolled"}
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

func (s *Store) SwitchTurnVersion(storyID string, req SwitchTurnVersionRequest) error {
	return s.withStoryMutation(storyID, func() error {
		turnID, versionTurnID := strings.TrimSpace(req.TurnID), strings.TrimSpace(req.VersionTurnID)
		if turnID == "" || versionTurnID == "" {
			return fmt.Errorf("turn version parameters are required")
		}
		meta, lines, branchID, branch, err := s.loadBranchLocked(storyID, req.BranchID)
		if err != nil {
			return err
		}
		if err := requireLatestLogicalTurn(meta, lines, branchID, turnID); err != nil {
			return err
		}
		events := eventsByID(lines)
		path, pathSet := eventPath(branch.Head, events)
		currentIdx, current := turnRecordOnPath(path, turnID)
		if !pathSet[turnID] || current == nil {
			return fmt.Errorf("turn is not on current branch path: %s", turnID)
		}
		target, ok := events[versionTurnID]
		if !ok || target.Envelope.Type != StoryEventTypeTurn || target.Envelope.BranchID != branchID {
			return fmt.Errorf("target turn version does not exist on branch: %s", versionTurnID)
		}
		parentID := parentIDFromRaw(target.Raw)
		if parentID != parentIDFromRaw(current.Raw) {
			return fmt.Errorf("turn versions must share the same parent")
		}
		if turnID == versionTurnID {
			return nil
		}
		now, selID := nowUTC(), newID("vs")
		projHead, projEvents, projections, err := projectTurnVersionSuffix(path[currentIdx+1:], versionTurnID, selID)
		if err != nil {
			return err
		}
		h, err := s.openStoryJournalLocked(storyID)
		if err != nil {
			return err
		}
		if err := s.ensureBranchStatesRebuiltLocked(h); err != nil {
			return err
		}
		proj := h.projection.Branches[branchID]
		if proj == nil || proj.LatestTurnID != turnID {
			return fmt.Errorf("%w: turn version selection does not match branch projection", ErrStoryContextRevisionConflict)
		}
		sel := TurnVersionSelectionEvent{
			storyEventHeaderOptParent: newOptParentHeader(StoryEventTypeTurnVersionSelected, selID, projHead, branchID, now),
			ReplacedTurnID:            turnID, SelectedTurnID: versionTurnID, PreviousHeadID: branch.Head, ProjectedHeadID: projHead,
			ProjectedEvents: projections, CurrentTurnID: versionTurnID, CurrentDepth: proj.Depth,
		}
		parentState, parentPlan, parentDepth, err := s.resolveTurnParentCheckpointLocked(h, branchID, turnID, parentID)
		if err != nil {
			return err
		}
		if proj.StateBeforeLatest == nil || proj.LatestTurnParentID != parentID {
			sel.CurrentDepth, sel.ParentState, sel.ParentPlan = parentDepth+1, parentState, parentPlan
		}
		if sel.CurrentState, sel.CurrentPlan, err = projectSelectedTurnVersion(h, target, parentState, parentPlan, projEvents); err != nil {
			return err
		}
		branch.Head, meta.UpdatedAt = projHead, now
		meta.Branches[branchID] = branch
		return s.appendAndSyncLocked(storyID, meta, append(projEvents, sel)...)
	})
}

func projectSelectedTurnVersion(h *storyJournalHandle, selected StoryEventRecord, parentState map[string]any, parentPlan *BranchPlan, suffix []any) (map[string]any, *BranchPlan, error) {
	turn, err := decodeRaw[TurnEvent](selected.Raw)
	if err != nil {
		return nil, nil, err
	}
	node := h.projection.ModelNodes[turn.ID]
	if node.Cursor == 0 {
		return nil, nil, fmt.Errorf("missing journal locator for turn version %s", turn.ID)
	}
	plan := cloneBranchPlan(parentPlan)
	if err := h.journal.VisitRange(context.Background(), conversationjournal.Range{After: node.Cursor - 1}, func(rec conversationjournal.Record) error {
		var hdr struct {
			Type     string `json:"type"`
			BranchID string `json:"branch_id"`
			TurnID   string `json:"turn_id"`
		}
		if err := json.Unmarshal(rec.Payload, &hdr); err != nil || hdr.BranchID != turn.BranchID || hdr.TurnID != turn.ID {
			return err
		}
		switch hdr.Type {
		case StoryEventTypeTurnStateRevised:
			var rev TurnStateRevisedEvent
			if err := json.Unmarshal(rec.Payload, &rev); err != nil {
				return err
			}
			if rev.ClearStateDelta {
				turn.StateDelta = nil
			} else if rev.StateDelta != nil {
				turn.StateDelta = rev.StateDelta
			}
		case StoryEventTypeBranchPlanUpdated:
			var upd BranchPlanUpdatedEvent
			if err := json.Unmarshal(rec.Payload, &upd); err != nil {
				return err
			}
			plan = &BranchPlan{Markdown: upd.Markdown, UpdatedTurnID: upd.TurnID, UpdatedAt: upd.Ts, Revision: upd.ID}
		}
		return nil
	}); err != nil {
		return nil, nil, err
	}
	state := cloneStoryState(parentState)
	applyTurnState(state, turn)
	for _, raw := range suffix {
		rec, err := storyEventRecordForWrite(raw)
		if err != nil {
			return nil, nil, err
		}
		switch rec.Envelope.Type {
		case StoryEventTypeStateDelta:
			d, err := decodeRaw[StateDeltaEvent](rec.Raw)
			if err != nil {
				return nil, nil, err
			}
			applyStateDeltaToProjection(state, StateDelta{SchemaVersion: d.SchemaVersion, Ops: d.Ops, ActorOps: d.ActorOps})
		case StoryEventTypeBranchPlanRevised:
			u, err := decodeRaw[BranchPlanUpdatedEvent](rec.Raw)
			if err != nil {
				return nil, nil, err
			}
			plan = &BranchPlan{Markdown: u.Markdown, UpdatedTurnID: turn.ID, UpdatedAt: u.Ts, Revision: u.ID}
		}
	}
	return state, plan, nil
}

func turnRecordOnPath(path []StoryEventRecord, turnID string) (int, *StoryEventRecord) {
	for i := range path {
		if path[i].Envelope.ID == turnID && path[i].Envelope.Type == StoryEventTypeTurn {
			return i, &path[i]
		}
	}
	return -1, nil
}

func projectTurnVersionSuffix(suffix []StoryEventRecord, selectedTurnID, selID string) (string, []any, []TurnVersionProjection, error) {
	parentID, projected, projections := selectedTurnID, make([]any, 0, len(suffix)), make([]TurnVersionProjection, 0, len(suffix))
	for _, rec := range suffix {
		if rec.Envelope.ID == "" {
			return "", nil, nil, fmt.Errorf("suffix event is missing id")
		}
		raw, pid := maps.Clone(rec.Raw), newID("ev")
		raw["id"], raw["version_projection"] = pid, map[string]any{"selection_id": selID, "source_event_id": rec.Envelope.ID}
		if parentID == "" {
			raw["parent_id"] = nil
		} else {
			raw["parent_id"] = parentID
		}
		if rec.Envelope.Type == StoryEventTypeBranchPlanRevised {
			raw["turn_id"] = selectedTurnID
		}
		if _, err := mapToStoryEventRecord(raw, false); err != nil {
			return "", nil, nil, fmt.Errorf("project suffix event %s: %w", rec.Envelope.ID, err)
		}
		parentID, projected, projections = pid, append(projected, raw), append(projections, TurnVersionProjection{SourceID: rec.Envelope.ID, ProjectedID: pid, EventType: rec.Envelope.Type})
	}
	return parentID, projected, projections, nil
}

func (s *Store) CreateBranch(storyID string, req CreateBranchRequest) (BranchSummary, error) {
	if req.RuntimeConfig != nil {
		if err := conversationconfig.ValidateShape(*req.RuntimeConfig, config.AgentKindInteractiveStory); err != nil {
			return BranchSummary{}, fmt.Errorf("invalid branch runtime config: %w", err)
		}
	}
	var out BranchSummary
	err := s.withStoryMutation(storyID, func() error {
		meta, _, err := s.storySnapshotForViewLocked(storyID, "", 1, storyHistoryModel)
		if err != nil {
			return err
		}
		parentID := strings.TrimSpace(req.ParentEventID)
		if parentID == "" {
			return fmt.Errorf("parent event is required")
		}
		cp, err := s.checkpointAtTurnLocked(storyID, parentID)
		if err != nil {
			return err
		}
		h, err := s.openStoryJournalLocked(storyID)
		if err != nil {
			return err
		}
		var parentStateCP map[string]any
		var parentPlanCP *BranchPlan
		if cp.LatestTurnID != "" {
			if parentStateCP, parentPlanCP, _, err = s.resolveTurnParentCheckpointLocked(h, cp.SourceBranchID, cp.LatestTurnID, h.projection.turnParentID(cp.LatestTurnID)); err != nil {
				return err
			}
		}
		fromBranch, branchID, now := cp.SourceBranchID, "br_"+strings.TrimPrefix(newID(""), "_"), nowUTC()
		title, prevBranch := firstNonEmptyString(req.Title, "新分支"), meta.CurrentBranch
		bm := BranchMeta{Head: parentID, CreatedAt: now, From: fromBranch, FromEvent: parentID, Title: title}
		if cfg := req.RuntimeConfig; cfg != nil {
			v := *cfg
			bm.RuntimeConfig, bm.RuntimeConfigRevision = &v, 1
		} else if src := meta.Branches[fromBranch]; src.RuntimeConfig != nil {
			v := *src.RuntimeConfig
			bm.RuntimeConfig, bm.RuntimeConfigRevision = &v, 1
		}
		meta.CurrentBranch, meta.Branches[branchID], meta.UpdatedAt = branchID, bm, now
		ev := BranchEvent{
			storyEventHeader: newEventHeader(StoryEventTypeBranch, newID("ev"), parentID, branchID, now),
			From:             fromBranch, Title: title, StateCheckpoint: cloneStoryState(cp.State), ParentStateCheckpoint: parentStateCP,
			LatestTurnID: cp.LatestTurnID, Depth: cp.Depth, PlanCheckpoint: cloneBranchPlan(cp.Plan), ParentPlanCheckpoint: parentPlanCP,
		}
		sw := BranchSwitchedEvent{storyEventHeaderOptParent: newOptParentHeader(StoryEventTypeBranchSwitched, newID("bsw"), parentID, branchID, now), FromBranch: prevBranch, ToBranch: branchID}
		if err := s.appendAndSyncLocked(storyID, meta, ev, sw); err != nil {
			return err
		}
		out = BranchSummary{ID: branchID, Head: parentID, From: fromBranch, FromEvent: parentID, Title: title, CreatedAt: now, Current: true}
		return nil
	})
	return out, err
}

func (s *Store) SwitchBranch(storyID, branchID string) error {
	return s.withStoryMutation(storyID, func() error {
		meta, _, err := s.storySnapshotForViewLocked(storyID, branchID, 1, storyHistoryModel)
		if err != nil {
			return err
		}
		b, ok := meta.Branches[branchID]
		if !ok {
			return fmt.Errorf("branch does not exist: %s", branchID)
		}
		from, now := meta.CurrentBranch, nowUTC()
		meta.CurrentBranch, meta.UpdatedAt = branchID, now
		ev := BranchSwitchedEvent{storyEventHeaderOptParent: newOptParentHeader(StoryEventTypeBranchSwitched, newID("bsw"), b.Head, branchID, now), FromBranch: from, ToBranch: branchID}
		if err := s.appendAndSyncLocked(storyID, meta, ev); err != nil {
			return err
		}
		return nil
	})
}

func (s *Store) DeleteBranch(storyID, branchID string) error {
	return s.withStoryMutation(storyID, func() error {
		if branchID = strings.TrimSpace(branchID); branchID == "" || branchID == "main" {
			return fmt.Errorf("cannot delete empty or main branch")
		}
		meta, _, err := s.storySnapshotForViewLocked(storyID, branchID, 1, storyHistoryModel)
		if err != nil {
			return err
		}
		b, ok := meta.Branches[branchID]
		if !ok {
			return fmt.Errorf("branch does not exist: %s", branchID)
		}
		if b.Head != b.FromEvent {
			return fmt.Errorf("only empty branches with no turns can be deleted")
		}
		for id, cand := range meta.Branches {
			if id != branchID && cand.From == branchID {
				return fmt.Errorf("branch has child branches and cannot be deleted")
			}
		}
		prevCurrent, now := meta.CurrentBranch, nowUTC()
		delete(meta.Branches, branchID)
		if meta.CurrentBranch == branchID {
			meta.CurrentBranch = firstNonEmptyString(b.From, "main")
		}
		meta.UpdatedAt = now
		ev := BranchArchivedEvent{storyEventHeaderOptParent: newOptParentHeader(StoryEventTypeBranchArchived, newID("bar"), b.Head, branchID, now), PreviousCurrentBranch: prevCurrent, NextCurrentBranch: meta.CurrentBranch}
		if err := s.appendAndSyncLocked(storyID, meta, ev); err != nil {
			return err
		}
		if err := s.removeToolArtifacts(toolartifact.WorkspaceScopeOwner{Kind: "story", ID: storyID}, toolartifact.WorkspaceScopeOwner{Kind: "branch", ID: branchID}); err != nil {
			slog.ErrorContext(context.Background(), fmt.Sprintf("[interactive-story] remove archived branch tool artifacts failed story_id=%s branch_id=%s error=%v", storyID, branchID, err))
		}
		return nil
	})
}

func (s *Store) Branches(storyID string) ([]BranchSummary, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	meta, err := s.loadStoryMetaLocked(storyID)
	if err != nil {
		return nil, err
	}
	return branchSummaries(meta), nil
}

func (s *Store) UpdateBranchPlan(storyID string, req UpdateBranchPlanRequest) (UpdateBranchPlanResult, error) {
	var res UpdateBranchPlanResult
	err := s.withStoryMutation(storyID, func() error {
		md := normalizeBranchPlanMarkdown(req.Markdown)
		if err := validateEditableBranchPlanMarkdown(md); err != nil {
			return fmt.Errorf("branch plan must be non-empty, within limits, and keep at least one unique H2 section: %w", err)
		}
		meta, _, branchID, branch, err := s.loadBranchLocked(storyID, req.BranchID)
		if err != nil {
			return err
		}
		proj, err := s.storyBranchProjectionLocked(storyID, branchID)
		if err != nil {
			return err
		}
		if proj.LatestTurnID == "" || proj.Plan == nil {
			return fmt.Errorf("current branch does not have an editable plan yet")
		}
		cur := *proj.Plan
		if strings.TrimSpace(req.BaseRevision) != cur.Revision {
			return fmt.Errorf("branch plan changed elsewhere: %w", ErrBranchPlanRevisionConflict)
		}
		if cur.Markdown == md {
			res = UpdateBranchPlanResult{BranchPlan: cur, ContextRevision: proj.ContextRevision}
			return nil
		}
		prevRev, now, evID := proj.ContextRevision, nowUTC(), newID("bpr")
		ev := BranchPlanUpdatedEvent{storyEventHeader: newEventHeader(StoryEventTypeBranchPlanRevised, evID, branch.Head, branchID, now), TurnID: proj.LatestTurnID, Markdown: md}
		branch.Head, meta.UpdatedAt = evID, now
		meta.Branches[branchID] = branch
		if err := s.appendAndSyncLocked(storyID, meta, ev); err != nil {
			return err
		}
		res = UpdateBranchPlanResult{BranchPlan: BranchPlan{Markdown: md, UpdatedTurnID: proj.LatestTurnID, UpdatedAt: now, Revision: evID}, ContextRevision: prevRev + 1}
		return nil
	})
	return res, err
}

func (s *Store) StoryContextAtTurnParent(storyID, branchID, turnID string) (StoryContext, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	meta, lines, branchID, branch, err := s.loadBranchLocked(storyID, branchID)
	if err != nil {
		return StoryContext{}, err
	}
	turnID = strings.TrimSpace(turnID)
	if err := requireLatestLogicalTurn(meta, lines, branchID, turnID); err != nil {
		return StoryContext{}, err
	}
	parentID, err := regenerationParentOnCurrentPath(lines, branch.Head, turnID)
	if err != nil {
		return StoryContext{}, err
	}
	branch.Head = parentID
	meta.Branches[branchID] = branch
	snap, err := snapshotFromLines(storyID, branchID, meta, lines)
	if err != nil {
		return StoryContext{}, err
	}
	h, err := s.openStoryJournalLocked(storyID)
	if err != nil {
		return StoryContext{}, err
	}
	parentState, parentPlan, parentDepth, err := s.resolveTurnParentCheckpointLocked(h, branchID, turnID, parentID)
	if err != nil {
		return StoryContext{}, err
	}
	snap.State, snap.BranchPlan, snap.TurnCount = parentState, parentPlan, parentDepth
	snap.ContextRevision, snap.TokenUsageEvents = uint64(snap.TurnCount), nil
	return StoryContext{Meta: meta, Snapshot: snap}, nil
}

func regenerationParentOnCurrentPath(lines []StoryEventRecord, currentHead, turnID string) (string, error) {
	if turnID == "" {
		return "", fmt.Errorf("turn ID is required")
	}
	path, pathSet := eventPath(currentHead, eventsByID(lines))
	if !pathSet[turnID] {
		return "", fmt.Errorf("%w: regenerate target %s is no longer on the current branch path", ErrStoryContextRevisionConflict, turnID)
	}
	if _, rec := turnRecordOnPath(path, turnID); rec != nil {
		return parentIDFromRaw(rec.Raw), nil
	}
	return "", fmt.Errorf("turn not found: %s", turnID)
}
