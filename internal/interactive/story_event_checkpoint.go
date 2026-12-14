package interactive

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"denova/internal/agents/conversationjournal"
)

const storyCheckpointScanTransactions = 1024

type storyEventCheckpoint struct {
	SourceBranchID string
	LatestTurnID   string
	Depth          int
	State          map[string]any
	Plan           *BranchPlan
}

func (s *Store) checkpointAtStoryEventLocked(handle *storyJournalHandle, eventID string) (storyEventCheckpoint, error) {
	if eventID == "" {
		return storyEventCheckpoint{State: initialStoryState()}, nil
	}
	cp, ancestorIDs := storyEventCheckpoint{}, map[string]bool{}
	for id := eventID; id != ""; {
		node, found := handle.projection.ModelNodes[id]
		if !found || ancestorIDs[id] {
			return storyEventCheckpoint{}, fmt.Errorf("story checkpoint ancestry is incomplete at %s", id)
		}
		ancestorIDs[id] = true
		if node.TurnAt != "" {
			cp.Depth++
			if cp.LatestTurnID == "" {
				cp.LatestTurnID = id
			}
		}
		id = node.Parent
	}
	var err error
	cp.State, cp.Plan, cp.SourceBranchID, err = reduceStoryAncestorsContextLocked(context.Background(), handle, ancestorIDs, eventID, true)
	return cp, err
}

func (s *Store) checkpointAtTurnLocked(storyID, turnID string) (storyEventCheckpoint, error) {
	if turnID = strings.TrimSpace(turnID); turnID == "" {
		return storyEventCheckpoint{}, fmt.Errorf("parent turn is required")
	}
	handle, err := s.refreshStoryJournalLocked(storyID, true)
	if err != nil {
		return storyEventCheckpoint{}, err
	}
	branchIDs := make([]string, 0, len(handle.projection.Meta.Branches))
	for id := range handle.projection.Meta.Branches {
		branchIDs = append(branchIDs, id)
	}
	sort.Strings(branchIDs)
	for _, bid := range branchIDs {
		seen, found := map[string]bool{}, false
		for id := strings.TrimSpace(handle.projection.Meta.Branches[bid].Head); id != "" && !seen[id]; {
			seen[id] = true
			node, ok := handle.projection.ModelNodes[id]
			if !ok {
				break
			}
			if id == turnID && node.TurnAt != "" {
				found = true
				break
			}
			id = node.Parent
		}
		if !found {
			continue
		}
		cp, err := s.checkpointAtStoryEventLocked(handle, turnID)
		if err != nil {
			return storyEventCheckpoint{}, err
		}
		if b := handle.projection.Branches[bid]; b != nil && b.LatestTurnID == turnID {
			cp.Plan = cloneBranchPlan(b.Plan)
		}
		return cp, nil
	}
	return storyEventCheckpoint{}, fmt.Errorf("parent turn not found: %s", turnID)
}

func (s *Store) stateForStoryAncestorsContextLocked(ctx context.Context, handle *storyJournalHandle, ancestorIDs map[string]bool) (map[string]any, error) {
	state, _, _, err := reduceStoryAncestorsContextLocked(ctx, handle, ancestorIDs, "", false)
	return state, err
}

func reduceStoryAncestorsContextLocked(ctx context.Context, handle *storyJournalHandle, ancestorIDs map[string]bool, targetID string, includePlan bool) (map[string]any, *BranchPlan, string, error) {
	type stateEntry struct {
		id     string
		isTurn bool
		delta  *StateDelta
	}
	var entries []stateEntry
	revisions, sourceBranchID := map[string]TurnStateRevisedEvent{}, ""
	var plan *BranchPlan
	err := scanStoryEventsContextLocked(ctx, handle, func(rec StoryEventRecord) error {
		if targetID != "" && rec.Envelope.ID == targetID {
			sourceBranchID = rec.Envelope.BranchID
		}
		switch rec.Envelope.Type {
		case StoryEventTypeTurnStateRevised:
			var rev TurnStateRevisedEvent
			if err := mapToStruct(rec.Raw, &rev); err != nil {
				return err
			}
			if ancestorIDs[rev.TurnID] {
				revisions[rev.TurnID] = rev
			}
		case StoryEventTypeStateDelta:
			if ancestorIDs[rec.Envelope.ID] {
				var d StateDeltaEvent
				if err := mapToStruct(rec.Raw, &d); err != nil {
					return err
				}
				delta := StateDelta{SchemaVersion: d.SchemaVersion, Ops: d.Ops, ActorOps: d.ActorOps}
				entries = append(entries, stateEntry{id: rec.Envelope.ID, delta: &delta})
			}
		case StoryEventTypeTurn:
			if ancestorIDs[rec.Envelope.ID] {
				var t TurnEvent
				if err := mapToStruct(map[string]any{"id": rec.Envelope.ID, "state_delta": rec.Raw["state_delta"]}, &t); err != nil {
					return err
				}
				entries = append(entries, stateEntry{id: rec.Envelope.ID, isTurn: true, delta: t.StateDelta})
			}
		case StoryEventTypeBranchPlanUpdated, StoryEventTypeBranchPlanRevised:
			if !includePlan {
				return nil
			}
			var ev BranchPlanUpdatedEvent
			if err := mapToStruct(rec.Raw, &ev); err != nil {
				return err
			}
			if (rec.Envelope.Type == StoryEventTypeBranchPlanRevised && ancestorIDs[ev.ID]) || (rec.Envelope.Type == StoryEventTypeBranchPlanUpdated && ancestorIDs[ev.TurnID]) {
				plan = &BranchPlan{Markdown: ev.Markdown, UpdatedTurnID: ev.TurnID, UpdatedAt: ev.Ts, Revision: ev.ID}
			}
		}
		return nil
	})
	if err != nil {
		return nil, nil, "", err
	}
	state := initialStoryState()
	for _, e := range entries {
		delta := e.delta
		if e.isTurn {
			if rev, ok := revisions[e.id]; ok {
				if rev.ClearStateDelta {
					delta = nil
				} else if rev.StateDelta != nil {
					v := *rev.StateDelta
					delta = &v
				}
			}
		}
		if delta != nil {
			applyStateDeltaToProjection(state, *delta)
		}
	}
	return state, plan, sourceBranchID, nil
}

func scanStoryEventsContextLocked(ctx context.Context, handle *storyJournalHandle, visit func(StoryEventRecord) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if handle == nil || handle.journal == nil {
		return fmt.Errorf("story journal is unavailable")
	}
	head := handle.journal.Head().Cursor
	for after := conversationjournal.Cursor(0); after < head; {
		recs, err := handle.journal.ReadRange(ctx, conversationjournal.Range{After: after, Through: head, Limit: storyCheckpointScanTransactions})
		if err != nil {
			return err
		}
		next := after
		for _, phys := range recs {
			if err := ctx.Err(); err != nil {
				return err
			}
			if phys.Location.Cursor > next {
				next = phys.Location.Cursor
			}
			_, events, err := decodeStoryProjectionPayload(phys.Payload)
			if err != nil {
				return err
			}
			for _, rec := range events {
				if err := visit(rec); err != nil {
					return err
				}
			}
		}
		if next <= after {
			return fmt.Errorf("story journal scan made no progress after cursor %d", after)
		}
		after = next
	}
	return nil
}
