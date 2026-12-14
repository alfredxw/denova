package interactive

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"denova/internal/agents/conversationjournal"
)

func (s *Store) SwitchTurnVersion(storyID string, req SwitchTurnVersionRequest) error {
	return s.withStoryMutation(storyID, func() error {
		turnID, versionTurnID := strings.TrimSpace(req.TurnID), strings.TrimSpace(req.VersionTurnID)
		if turnID == "" || versionTurnID == "" {
			return fmt.Errorf("turn version parameters are required")
		}
		meta, lines, err := s.readStoryRecentLocked(storyID, req.BranchID)
		if err != nil {
			return err
		}
		branchID, branch, err := resolveBranch(meta, strings.TrimSpace(req.BranchID))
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
		now, selID := time.Now().UTC().Format(time.RFC3339Nano), newID("vs")
		projHead, projEvents, projections, err := projectTurnVersionSuffix(path[currentIdx+1:], versionTurnID, selID)
		if err != nil {
			return err
		}
		h, err := s.openStoryJournalLocked(storyID)
		if err != nil {
			return err
		}
		proj := h.projection.Branches[branchID]
		if proj == nil || proj.LatestTurnID != turnID {
			return fmt.Errorf("%w: turn version selection does not match branch projection", ErrStoryContextRevisionConflict)
		}
		sel := TurnVersionSelectionEvent{
			V: schemaVersion, Type: StoryEventTypeTurnVersionSelected, ID: selID, ParentID: projHead, BranchID: branchID, Ts: now,
			ReplacedTurnID: turnID, SelectedTurnID: versionTurnID, PreviousHeadID: branch.Head, ProjectedHeadID: projHead,
			ProjectedEvents: projections, CurrentTurnID: versionTurnID, CurrentDepth: proj.Depth,
		}
		parentState, parentPlan := proj.StateBeforeLatest, proj.PlanBeforeLatest
		if parentState == nil || proj.LatestTurnParentID != parentID {
			cp, err := s.checkpointAtStoryEventLocked(h, parentID)
			if err != nil {
				return err
			}
			parentState, parentPlan, sel.CurrentDepth, sel.ParentState, sel.ParentPlan = cp.State, cp.Plan, cp.Depth+1, cp.State, cp.Plan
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
	var turn TurnEvent
	if err := mapToStruct(selected.Raw, &turn); err != nil {
		return nil, nil, err
	}
	node := h.projection.ModelNodes[turn.ID]
	if node.Cursor == 0 {
		return nil, nil, fmt.Errorf("missing journal locator for turn version %s", turn.ID)
	}
	plan := cloneBranchPlan(parentPlan)
	err := h.journal.VisitRange(context.Background(), conversationjournal.Range{After: node.Cursor - 1}, func(rec conversationjournal.Record) error {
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
	})
	if err != nil {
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
			var d StateDeltaEvent
			if err := mapToStruct(rec.Raw, &d); err != nil {
				return nil, nil, err
			}
			applyStateDeltaToProjection(state, StateDelta{SchemaVersion: d.SchemaVersion, Ops: d.Ops, ActorOps: d.ActorOps})
		case StoryEventTypeBranchPlanRevised:
			var u BranchPlanUpdatedEvent
			if err := mapToStruct(rec.Raw, &u); err != nil {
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
	parentID := selectedTurnID
	projected, projections := make([]any, 0, len(suffix)), make([]TurnVersionProjection, 0, len(suffix))
	for _, rec := range suffix {
		if rec.Envelope.ID == "" {
			return "", nil, nil, fmt.Errorf("suffix event is missing id")
		}
		raw := make(map[string]any, len(rec.Raw)+1)
		for k, v := range rec.Raw {
			raw[k] = v
		}
		pid := newID("ev")
		raw["id"], raw["version_projection"] = pid, map[string]any{"selection_id": selID, "source_event_id": rec.Envelope.ID}
		if parentID == "" {
			raw["parent_id"] = nil
		} else {
			raw["parent_id"] = parentID
		}
		if rec.Envelope.Type == StoryEventTypeBranchPlanRevised {
			raw["turn_id"] = selectedTurnID
		}
		if _, err := mapToStoryEventRecord(raw); err != nil {
			return "", nil, nil, fmt.Errorf("project suffix event %s: %w", rec.Envelope.ID, err)
		}
		parentID = pid
		projected = append(projected, raw)
		projections = append(projections, TurnVersionProjection{SourceID: rec.Envelope.ID, ProjectedID: pid, EventType: rec.Envelope.Type})
	}
	return parentID, projected, projections, nil
}
