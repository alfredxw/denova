package interactive

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"denova/config"
	"denova/internal/agents/conversationconfig"
)

var ErrStoryContextRevisionConflict = errors.New("interactive story context revision conflict")

func (s *Store) CreateBranch(storyID string, req CreateBranchRequest) (BranchSummary, error) {
	if req.RuntimeConfig != nil {
		if err := conversationconfig.ValidateShape(*req.RuntimeConfig, config.AgentKindInteractiveStory); err != nil {
			return BranchSummary{}, fmt.Errorf("invalid branch runtime config: %w", err)
		}
	}
	var out BranchSummary
	err := s.withStoryMutation(storyID, func() error {
		meta, _, err := s.boundedStorySnapshotWithLimitLocked(storyID, "", 1)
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
		fromBranch, branchID, now := cp.SourceBranchID, "br_"+strings.TrimPrefix(newID(""), "_"), time.Now().UTC().Format(time.RFC3339Nano)
		title, prevBranch := firstNonEmptyString(req.Title, "新分支"), meta.CurrentBranch
		bm := BranchMeta{Head: parentID, CreatedAt: now, From: fromBranch, FromEvent: parentID, Title: title}
		if req.RuntimeConfig != nil {
			v := *req.RuntimeConfig
			bm.RuntimeConfig, bm.RuntimeConfigRevision = &v, 1
		} else if src := meta.Branches[fromBranch]; src.RuntimeConfig != nil {
			v := *src.RuntimeConfig
			bm.RuntimeConfig, bm.RuntimeConfigRevision = &v, 1
		}
		meta.CurrentBranch, meta.Branches[branchID], meta.UpdatedAt = branchID, bm, now
		ev := BranchEvent{V: schemaVersion, Type: StoryEventTypeBranch, ID: newID("ev"), ParentID: parentID, BranchID: branchID, From: fromBranch, Ts: now, Title: title, StateCheckpoint: cloneStoryState(cp.State), LatestTurnID: cp.LatestTurnID, Depth: cp.Depth, PlanCheckpoint: cloneBranchPlan(cp.Plan)}
		sw := BranchSwitchedEvent{V: schemaVersion, Type: StoryEventTypeBranchSwitched, ID: newID("bsw"), ParentID: parentID, BranchID: branchID, Ts: now, FromBranch: prevBranch, ToBranch: branchID}
		if err := s.appendAndSyncLocked(storyID, meta, ev, sw); err != nil {
			return err
		}
		if err := s.evictStoryJournalLocked(storyID); err != nil {
			slog.ErrorContext(context.Background(), fmt.Sprintf("[interactive-story] flush index on branch creation failed story_id=%s branch_id=%s error=%v", storyID, branchID, err))
		}
		out = BranchSummary{ID: branchID, Head: parentID, From: fromBranch, FromEvent: parentID, Title: title, CreatedAt: now, Current: true}
		return nil
	})
	return out, err
}

func (s *Store) SwitchBranch(storyID, branchID string) error {
	return s.withStoryMutation(storyID, func() error {
		meta, _, err := s.boundedStorySnapshotWithLimitLocked(storyID, branchID, 1)
		if err != nil {
			return err
		}
		b, ok := meta.Branches[branchID]
		if !ok {
			return fmt.Errorf("branch does not exist: %s", branchID)
		}
		from, now := meta.CurrentBranch, time.Now().UTC().Format(time.RFC3339Nano)
		meta.CurrentBranch, meta.UpdatedAt = branchID, now
		ev := BranchSwitchedEvent{V: schemaVersion, Type: StoryEventTypeBranchSwitched, ID: newID("bsw"), ParentID: b.Head, BranchID: branchID, Ts: now, FromBranch: from, ToBranch: branchID}
		if err := s.appendAndSyncLocked(storyID, meta, ev); err != nil {
			return err
		}
		if err := s.evictStoryJournalLocked(storyID); err != nil {
			slog.ErrorContext(context.Background(), fmt.Sprintf("[interactive-story] flush index on branch switch failed story_id=%s branch_id=%s error=%v", storyID, branchID, err))
		}
		return nil
	})
}

func (s *Store) DeleteBranch(storyID, branchID string) error {
	return s.withStoryMutation(storyID, func() error {
		branchID = strings.TrimSpace(branchID)
		if branchID == "" || branchID == "main" {
			return fmt.Errorf("cannot delete empty or main branch")
		}
		meta, _, err := s.boundedStorySnapshotWithLimitLocked(storyID, branchID, 1)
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
		prevCurrent, now := meta.CurrentBranch, time.Now().UTC().Format(time.RFC3339Nano)
		delete(meta.Branches, branchID)
		if meta.CurrentBranch == branchID {
			meta.CurrentBranch = firstNonEmptyString(b.From, "main")
		}
		meta.UpdatedAt = now
		ev := BranchArchivedEvent{V: schemaVersion, Type: StoryEventTypeBranchArchived, ID: newID("bar"), ParentID: b.Head, BranchID: branchID, Ts: now, PreviousCurrentBranch: prevCurrent, NextCurrentBranch: meta.CurrentBranch}
		if err := s.appendAndSyncLocked(storyID, meta, ev); err != nil {
			return err
		}
		if err := s.removeBranchToolArtifacts(storyID, branchID); err != nil {
			slog.ErrorContext(context.Background(), fmt.Sprintf("[interactive-story] remove archived branch tool artifacts failed story_id=%s branch_id=%s error=%v", storyID, branchID, err))
		}
		return nil
	})
}

func (s *Store) Branches(storyID string) ([]BranchSummary, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	meta, _, err := s.boundedStorySnapshotWithLimitLocked(storyID, "", 1)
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
		meta, _, err := s.readStoryRecentLocked(storyID, req.BranchID)
		if err != nil {
			return err
		}
		branchID, branch, err := resolveBranch(meta, strings.TrimSpace(req.BranchID))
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
		prevRev, now, evID := proj.ContextRevision, time.Now().UTC().Format(time.RFC3339Nano), newID("bpr")
		ev := BranchPlanUpdatedEvent{V: schemaVersion, Type: StoryEventTypeBranchPlanRevised, ID: evID, ParentID: branch.Head, BranchID: branchID, Ts: now, TurnID: proj.LatestTurnID, Markdown: md}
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
	meta, lines, err := s.readStoryRecentLocked(storyID, branchID)
	if err != nil {
		return StoryContext{}, err
	}
	branchID, branch, err := resolveBranch(meta, branchID)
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
	if proj, err := s.storyBranchProjectionLocked(storyID, branchID); err == nil {
		snap.State = cloneStoryState(proj.StateBeforeLatest)
		if proj.Depth > 0 {
			snap.TurnCount = proj.Depth - 1
		}
		snap.BranchPlan = cloneBranchPlan(proj.PlanBeforeLatest)
	}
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
	for i := range path {
		if path[i].Envelope.ID == turnID && path[i].Envelope.Type == StoryEventTypeTurn {
			return parentIDFromRaw(path[i].Raw), nil
		}
	}
	return "", fmt.Errorf("turn not found: %s", turnID)
}
