package interactive

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"denova/internal/agents/conversationjournal"
	"denova/internal/localfs"
)

var (
	ErrStorySceneNotFound         = errors.New("recorded scene version is unavailable")
	ErrStorySceneRevisionConflict = errors.New("recorded scene narrative revision changed")
)

type TurnStateProjection struct {
	BranchID       string
	SourceRevision string
	State          map[string]any
	Schema         *ActorStateSchemaSnapshot
}

type TurnSceneProjection struct {
	Turn         TurnEvent
	PreviousTurn *TurnEvent
	State        TurnStateProjection
}

func (s *Store) ReadStateAtTurn(storyID, branchID, turnID string) (TurnStateProjection, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for cursor := ""; ; {
		loaded, err := s.readStoryHistoryPageLocked(storyID, branchID, cursor, maxStoryHistoryPageTurns, true)
		if err != nil {
			return TurnStateProjection{}, err
		}
		branchID = loaded.page.BranchID
		for _, turn := range loaded.page.Turns {
			if turn.ID != turnID {
				continue
			}
			cp, err := s.checkpointAtTurnLocked(storyID, turnID)
			if err != nil {
				return TurnStateProjection{}, err
			}
			if err := applyFrozenMissingInitialActors(cp.State, loaded.meta.ActorStateSchema); err != nil {
				return TurnStateProjection{}, err
			}
			applyLegacyActorStateAliases(cp.State, loaded.meta.ActorStateSchema)
			return TurnStateProjection{BranchID: branchID, SourceRevision: TurnNarrativeRevision(turn), State: cp.State, Schema: loaded.meta.ActorStateSchema}, nil
		}
		if !loaded.page.HasMore || loaded.page.BeforeCursor == "" {
			return TurnStateProjection{}, fmt.Errorf("Turn %q is not on branch %q", turnID, branchID)
		}
		cursor = loaded.page.BeforeCursor
	}
}

func (s *Store) ReadSceneAtTurn(ctx context.Context, storyID, branchID, turnID, sourceRevision string) (TurnSceneProjection, error) {
	if err := ctx.Err(); err != nil {
		return TurnSceneProjection{}, err
	}
	for _, v := range []string{branchID, turnID, sourceRevision} {
		if v == "" || strings.TrimSpace(v) != v {
			return TurnSceneProjection{}, fmt.Errorf("%w: exact branch, turn and revision are required", ErrStorySceneNotFound)
		}
	}
	storyPath := s.storyPath(storyID)
	release, err := localfs.AcquireLease(ctx, storyPath+".mutation.lock")
	if err != nil {
		return TurnSceneProjection{}, err
	}
	defer func() {
		if err := release(); err != nil {
			slog.ErrorContext(ctx, "[interactive-story] release scene read lease failed", "story_id", storyID, "error", err)
		}
	}()
	meta, err := readStoryJournalHeader(storyPath)
	if err != nil {
		return TurnSceneProjection{}, err
	}
	gen := storyJournalGeneration(meta)
	proj := newStoryJournalProjection(storyID, gen)
	journal, err := conversationjournal.Open(ctx, storyPath, conversationjournal.Identity{ID: storyID, Generation: gen}, proj, conversationjournal.Options{})
	if err != nil {
		return TurnSceneProjection{}, err
	}
	defer journal.Close()
	if info, err := os.Stat(storyPath); err != nil {
		return TurnSceneProjection{}, err
	} else if info.Size() > journal.Head().VerifiedBytes {
		return TurnSceneProjection{}, fmt.Errorf("scene inspection requires a complete canonical journal tail")
	}
	if meta, err = cloneStoryMeta(proj.Meta); err != nil {
		return TurnSceneProjection{}, err
	}
	branch, ok := meta.Branches[branchID]
	if !ok {
		return TurnSceneProjection{}, fmt.Errorf("%w: branch %q", ErrStorySceneNotFound, branchID)
	}
	handle := &storyJournalHandle{journal: journal}
	var links []StoryEventRecord
	if err := scanStoryEventsContextLocked(ctx, handle, func(rec StoryEventRecord) error {
		if rec.Envelope.ID != "" {
			links = append(links, StoryEventRecord{Envelope: rec.Envelope, Raw: map[string]any{"parent_id": parentIDFromRaw(rec.Raw)}})
		}
		return nil
	}); err != nil {
		return TurnSceneProjection{}, err
	}
	events := eventsByID(links)
	target, ok := events[turnID]
	if !ok || target.Envelope.Type != StoryEventTypeTurn {
		return TurnSceneProjection{}, fmt.Errorf("%w: turn %q", ErrStorySceneNotFound, turnID)
	}
	if target.Envelope.BranchID != branchID {
		if _, inherited := eventPath(branch.FromEvent, events); !inherited[turnID] {
			return TurnSceneProjection{}, fmt.Errorf("%w: turn is not owned or inherited by branch %q", ErrStorySceneNotFound, branchID)
		}
	}
	ancestry, ancestorIDs := eventPath(turnID, events)
	if len(ancestry) == 0 || parentIDFromRaw(ancestry[0].Raw) != "" {
		return TurnSceneProjection{}, fmt.Errorf("scene inspection found an incomplete native parent chain")
	}
	prevID := ""
	for i := len(ancestry) - 2; i >= 0; i-- {
		if ancestry[i].Envelope.Type == StoryEventTypeTurn {
			prevID = ancestry[i].Envelope.ID
			break
		}
	}
	turns, err := sceneTurnsFromJournal(ctx, handle, branchID, turnID, prevID)
	if err != nil {
		return TurnSceneProjection{}, err
	}
	turn, ok := turns[turnID]
	if !ok {
		return TurnSceneProjection{}, fmt.Errorf("%w: turn projection is unavailable", ErrStorySceneNotFound)
	}
	if TurnNarrativeRevision(turn) != sourceRevision {
		return TurnSceneProjection{}, ErrStorySceneRevisionConflict
	}
	state, err := s.stateForStoryAncestorsContextLocked(ctx, handle, ancestorIDs)
	if err != nil {
		return TurnSceneProjection{}, err
	}
	if err := applyFrozenMissingInitialActors(state, meta.ActorStateSchema); err != nil {
		return TurnSceneProjection{}, err
	}
	applyLegacyActorStateAliases(state, meta.ActorStateSchema)
	versions := buildTurnVersionIndex(links)
	for id, v := range turns {
		if alts := versions[turnVersionKey(v.BranchID, parentIDFromRaw(events[id].Raw))]; len(alts) > 1 {
			v.Versions = append([]TurnVersion(nil), alts...)
			for i := range v.Versions {
				if v.Versions[i].TurnID == id {
					v.VersionIdx, v.Versions[i].Current = i, true
				}
			}
			turns[id] = v
		}
	}
	if err := ctx.Err(); err != nil {
		return TurnSceneProjection{}, err
	}
	res := TurnSceneProjection{Turn: turns[turnID], State: TurnStateProjection{BranchID: branchID, SourceRevision: sourceRevision, State: state, Schema: meta.ActorStateSchema}}
	if prev, ok := turns[prevID]; ok {
		res.PreviousTurn = &prev
	}
	return res, nil
}

func sceneTurnsFromJournal(ctx context.Context, handle *storyJournalHandle, branchID, turnID, previousID string) (map[string]TurnEvent, error) {
	selected := make(map[string]StoryEventRecord, 2)
	var legacyChoices HotChoicesEvent
	if err := scanStoryEventsContextLocked(ctx, handle, func(rec StoryEventRecord) error {
		switch rec.Envelope.Type {
		case StoryEventTypeTurn:
			if rec.Envelope.ID != turnID && rec.Envelope.ID != previousID {
				return nil
			}
			raw := map[string]any{}
			for _, k := range []string{"v", "type", "id", "parent_id", "branch_id", "ts", "user", "user_context_only", "narrative", "narrative_revision", "state_delta", "state_status", "hot_state", "turn_result"} {
				if v, ok := rec.Raw[k]; ok {
					raw[k] = v
				}
			}
			selected[rec.Envelope.ID] = StoryEventRecord{Envelope: rec.Envelope, Raw: raw}
		case StoryEventTypeTurnPresentationRevised, StoryEventTypeTurnBackgroundRevised, StoryEventTypeTurnNarrativeRevised, StoryEventTypeTurnStateRevised:
			if rec.Envelope.BranchID != branchID {
				return nil
			}
			tid, _ := rec.Raw["turn_id"].(string)
			base, ok := selected[tid]
			if !ok {
				return nil
			}
			proj, err := projectStoryEventOverlays([]StoryEventRecord{base, rec})
			if err != nil {
				return err
			}
			selected[tid] = proj[0]
		case StoryEventTypeHotChoices:
			if c, ok := latestHotChoicesForHead([]StoryEventRecord{rec}, branchID, turnID); ok && (legacyChoices.ID == "" || c.Ts >= legacyChoices.Ts) {
				legacyChoices = c
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	turns := make(map[string]TurnEvent, len(selected))
	for id, rec := range selected {
		var turn TurnEvent
		if err := mapToStruct(rec.Raw, &turn); err != nil {
			return nil, err
		}
		if id == turnID && (turn.TurnResult == nil || len(turn.TurnResult.Choices) == 0) && turn.HotState == nil {
			turn.HotState = normalizeHotState(&HotState{Choices: legacyChoices.Choices})
		}
		turns[id] = turn
	}
	return turns, nil
}
