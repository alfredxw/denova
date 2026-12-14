package interactive

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"denova/internal/agents/conversationjournal"
	"denova/internal/agents/sessionjournal"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
)

const maxTurnDraftBytes = 16 << 20

type TurnInterruptedEvent struct {
	V                int    `json:"v"`
	Type             string `json:"type"`
	ID               string `json:"id"`
	ParentID         string `json:"parent_id,omitempty"`
	BranchID         string `json:"branch_id"`
	Ts               string `json:"ts"`
	PlayerInputID    string `json:"player_input_id"`
	UserMessage      string `json:"user_message,omitempty"`
	AssistantContent string `json:"assistant_content,omitempty"`
	Reason           string `json:"reason"`
}

type TurnAbandonedEvent struct {
	V                int    `json:"v"`
	Type             string `json:"type"`
	ID               string `json:"id"`
	ParentID         string `json:"parent_id,omitempty"`
	BranchID         string `json:"branch_id"`
	Ts               string `json:"ts"`
	PlayerInputID    string `json:"player_input_id"`
	AgentCommandID   string `json:"agent_command_id,omitempty"`
	AgentOperationID string `json:"agent_operation_id,omitempty"`
	AgentCycle       int    `json:"agent_cycle,omitempty"`
	Reason           string `json:"reason"`
}

type TurnSubmissionProgress struct {
	Result               TurnResult `json:"result"`
	PlanUpdate           *string    `json:"plan_update,omitempty"`
	StateChangesAccepted bool       `json:"state_changes_accepted"`
	ChoicesAccepted      bool       `json:"choices_accepted"`
	PlanUpdateAccepted   bool       `json:"plan_update_accepted"`
	PlanUpdateStarted    bool       `json:"plan_update_started"`
}

type TurnDraft struct {
	Identity        DomainCommitIdentity    `json:"identity"`
	Narrative       string                  `json:"narrative,omitempty"`
	NarrativeSource string                  `json:"narrative_source,omitempty"`
	Submission      *TurnSubmissionProgress `json:"submission,omitempty"`
	RuleResolution  *RuleResolution         `json:"rule_resolution,omitempty"`
	DisplayEvents   []DisplayEvent          `json:"display_events,omitempty"`
}

type TurnDraftEvent struct {
	V        int       `json:"v"`
	Type     string    `json:"type"`
	ID       string    `json:"id"`
	ParentID string    `json:"parent_id,omitempty"`
	BranchID string    `json:"branch_id"`
	Ts       string    `json:"ts"`
	Draft    TurnDraft `json:"draft"`
}

type storyDraftLocator struct {
	ID     string                     `json:"id"`
	Cursor conversationjournal.Cursor `json:"cursor"`
}

func deterministicLifecycleID(prefix, playerInputID string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(playerInputID)))
	return prefix + hex.EncodeToString(sum[:16])
}

func validateTurnInterruptedEvent(ev TurnInterruptedEvent) error {
	if ev.V != schemaVersion || ev.Type != StoryEventTypeTurnInterrupted || strings.TrimSpace(ev.BranchID) == "" ||
		strings.TrimSpace(ev.PlayerInputID) == "" || strings.TrimSpace(ev.Reason) == "" || strings.TrimSpace(ev.Ts) == "" ||
		ev.ID != deterministicLifecycleID("turn-interruption-", ev.PlayerInputID) {
		return fmt.Errorf("turn interruption event is invalid")
	}
	return nil
}

func validateTurnAbandonedEvent(ev TurnAbandonedEvent) error {
	if ev.V != schemaVersion || ev.Type != StoryEventTypeTurnAbandoned || strings.TrimSpace(ev.BranchID) == "" ||
		strings.TrimSpace(ev.PlayerInputID) == "" || strings.TrimSpace(ev.Ts) == "" || strings.TrimSpace(ev.Reason) == "" ||
		ev.ID != deterministicLifecycleID("turn-abandoned-", ev.PlayerInputID) {
		return fmt.Errorf("turn abandonment event is invalid")
	}
	return nil
}

func (s *Store) MarkTurnInterrupted(storyID, branchID, playerInputID, userMessage, assistantContent, reason string) (TurnInterruptedEvent, error) {
	if s == nil {
		return TurnInterruptedEvent{}, fmt.Errorf("interactive store is nil")
	}
	storyID, branchID, playerInputID, reason = strings.TrimSpace(storyID), strings.TrimSpace(branchID), strings.TrimSpace(playerInputID), strings.TrimSpace(reason)
	if storyID == "" || branchID == "" || playerInputID == "" || reason == "" {
		return TurnInterruptedEvent{}, fmt.Errorf("story, branch, player input, and interruption reason are required")
	}
	var out TurnInterruptedEvent
	err := s.withStoryMutation(storyID, func() error {
		meta, _, err := s.readStoryRecentLocked(storyID, branchID)
		if err != nil {
			return err
		}
		branch, ok := meta.Branches[branchID]
		if !ok {
			return fmt.Errorf("interactive branch does not exist: %s", branchID)
		}
		proj, err := s.storyBranchProjectionLocked(storyID, branchID)
		if err != nil {
			return err
		}
		if !proj.hasPendingPlayerInput(playerInputID) {
			return fmt.Errorf("player input is no longer pending: %s", playerInputID)
		}
		ev := TurnInterruptedEvent{
			V: schemaVersion, Type: StoryEventTypeTurnInterrupted, ID: deterministicLifecycleID("turn-interruption-", playerInputID),
			ParentID: branch.Head, BranchID: branchID, Ts: time.Now().UTC().Format(time.RFC3339Nano),
			PlayerInputID: playerInputID, UserMessage: strings.TrimSpace(userMessage), AssistantContent: assistantContent, Reason: reason,
		}
		if ex := proj.PendingInterruption; ex != nil && ex.ID == ev.ID {
			if ex.PlayerInputID == ev.PlayerInputID && ex.UserMessage == ev.UserMessage && ex.AssistantContent == ev.AssistantContent && ex.Reason == ev.Reason {
				out = *ex
				return nil
			}
			return fmt.Errorf("turn interruption identity conflict: %s", ev.ID)
		}
		if err := validateTurnInterruptedEvent(ev); err != nil {
			return err
		}
		meta.UpdatedAt = ev.Ts
		if err := s.appendStoryTransactionLocked(storyID, meta, ev); err != nil {
			return err
		}
		s.syncStoryIndexProjectionLocked(storyID)
		out = ev
		return nil
	})
	return out, err
}

func (s *Store) PendingTurnInterruption(storyID, branchID string) (*TurnInterruptedEvent, error) {
	if s == nil {
		return nil, fmt.Errorf("interactive store is nil")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	storyID, branchID = strings.TrimSpace(storyID), strings.TrimSpace(branchID)
	_, snap, err := s.boundedStorySnapshotLocked(storyID, branchID)
	if err != nil {
		return nil, err
	}
	release, err := s.acquireStoryReadLeaseLocked(storyID)
	if err != nil {
		return nil, err
	}
	defer release()
	handle, err := s.refreshStoryJournalLocked(storyID, true)
	if err != nil {
		return nil, err
	}
	b := handle.projection.Branches[snap.BranchID]
	if b == nil || b.PendingInterruption == nil {
		return nil, nil
	}
	for _, in := range snap.PendingPlayerInputs {
		if in.ID == b.PendingInterruption.PlayerInputID {
			res := *b.PendingInterruption
			return &res, nil
		}
	}
	return nil, nil
}

func (s *Store) AbandonPendingTurn(storyID, branchID, playerInputID string) error {
	if s == nil {
		return fmt.Errorf("interactive store is nil")
	}
	storyID, branchID, playerInputID = strings.TrimSpace(storyID), strings.TrimSpace(branchID), strings.TrimSpace(playerInputID)
	if storyID == "" || branchID == "" || playerInputID == "" {
		return fmt.Errorf("story, branch, and player input are required")
	}
	return s.withStoryMutation(storyID, func() error {
		meta, _, err := s.readStoryRecentLocked(storyID, branchID)
		if err != nil {
			return err
		}
		branch, ok := meta.Branches[branchID]
		if !ok {
			return fmt.Errorf("interactive branch does not exist: %s", branchID)
		}
		proj, err := s.storyBranchProjectionLocked(storyID, branchID)
		if err != nil {
			return err
		}
		if !proj.hasPendingPlayerInput(playerInputID) {
			return nil
		}
		_, snap, err := s.boundedStorySnapshotLocked(storyID, branchID)
		if err != nil {
			return err
		}
		var accepted *PlayerInputAcceptedEvent
		for i := range snap.PendingPlayerInputs {
			if snap.PendingPlayerInputs[i].ID == playerInputID {
				accepted = &snap.PendingPlayerInputs[i]
				break
			}
		}
		if accepted == nil {
			return fmt.Errorf("player input is not pending on the active branch: %s", playerInputID)
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		ev := TurnAbandonedEvent{
			V: schemaVersion, Type: StoryEventTypeTurnAbandoned, ID: deterministicLifecycleID("turn-abandoned-", playerInputID),
			ParentID: branch.Head, BranchID: branchID, Ts: now, PlayerInputID: playerInputID,
			AgentCommandID: accepted.AgentCommandID, AgentOperationID: accepted.AgentOperationID, AgentCycle: accepted.AgentCycle, Reason: "user_requested",
		}
		if err := validateTurnAbandonedEvent(ev); err != nil {
			return err
		}
		meta.UpdatedAt = now
		if err := s.appendStoryTransactionLocked(storyID, meta, ev); err != nil {
			return err
		}
		s.syncStoryIndexProjectionLocked(storyID)
		return nil
	})
}

func (p *PreparedTurnSubmission) Progress() *TurnSubmissionProgress {
	if p == nil {
		return nil
	}
	return &TurnSubmissionProgress{
		Result: p.TurnResult(), PlanUpdate: cloneStringPointer(p.result.PlanUpdate),
		StateChangesAccepted: p.stateUpdatesAccepted, ChoicesAccepted: p.choicesAccepted,
		PlanUpdateAccepted: p.planUpdateAccepted, PlanUpdateStarted: p.planUpdateStarted,
	}
}

func (p *TurnSubmissionProgress) Prepared() *PreparedTurnSubmission {
	if p == nil {
		return nil
	}
	res := p.Result
	res.PlanUpdate = cloneStringPointer(p.PlanUpdate)
	return clonePreparedTurnSubmission(&PreparedTurnSubmission{
		result: res, stateUpdatesAccepted: p.StateChangesAccepted, choicesAccepted: p.ChoicesAccepted,
		planUpdateAccepted: p.PlanUpdateAccepted, planUpdateStarted: p.PlanUpdateStarted,
	})
}

func turnDraftKey(branchID string, id DomainCommitIdentity) string {
	return branchID + ":" + deterministicPlayerInputID(id)
}

func validateTurnDraft(draft TurnDraft) error {
	if draft.Identity.CommandID == "" || draft.Identity.OperationID == "" || draft.Identity.Cycle <= 0 {
		return errors.New("turn draft requires an exact Agent cycle identity")
	}
	if draft.Narrative != "" && draft.NarrativeSource == "" {
		return errors.New("turn draft narrative requires a source")
	}
	if enc, err := json.Marshal(draft); err != nil {
		return err
	} else if len(enc) > maxTurnDraftBytes {
		return fmt.Errorf("turn draft exceeds the %d-byte product limit", maxTurnDraftBytes)
	}
	return nil
}

func (s *Store) SaveTurnDraft(storyID, branchID string, draft TurnDraft, checkpoint agentcanonical.CanonicalCheckpoint) error {
	if err := validateTurnDraft(draft); err != nil {
		return err
	}
	return s.withStoryMutation(storyID, func() error {
		meta, _, err := s.readStoryRecentLocked(storyID, branchID)
		if err != nil {
			return err
		}
		branch, ok := meta.Branches[branchID]
		if !ok {
			return errors.New("turn draft branch is unavailable")
		}
		h := s.storyJournals[storyID]
		if !h.projection.branch(branchID).hasPendingPlayerInput(deterministicPlayerInputID(draft.Identity)) {
			return errors.New("turn draft has no pending canonical player input")
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		ev := TurnDraftEvent{V: schemaVersion, Type: StoryEventTypeTurnDraft, ID: newID("draft"), ParentID: branch.Head, BranchID: branchID, Ts: now, Draft: draft}
		meta.UpdatedAt = now
		agentRecs, err := sessionjournal.CheckpointRecords(&h.projection.AgentSessions, checkpoint, ev.ID)
		if err != nil {
			return err
		}
		return s.appendStoryTransactionLocked(storyID, meta, append([]any{ev}, agentRecs...)...)
	})
}

func (s *Store) LoadTurnDraft(storyID, branchID string, id DomainCommitIdentity) (TurnDraft, bool, error) {
	if strings.TrimSpace(id.CommandID) == "" {
		return TurnDraft{}, false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadTurnDraftLocked(storyID, branchID, id)
}

func (s *Store) loadTurnDraftLocked(storyID, branchID string, id DomainCommitIdentity) (TurnDraft, bool, error) {
	h, err := s.openStoryJournalLocked(storyID)
	if err != nil {
		return TurnDraft{}, false, err
	}
	if _, err := h.journal.ReadRange(context.Background(), conversationjournal.Range{After: h.journal.Head().Cursor}); err != nil {
		return TurnDraft{}, false, err
	}
	loc, found := h.projection.TurnDrafts[turnDraftKey(branchID, id)]
	if !found {
		return TurnDraft{}, false, nil
	}
	recs, err := h.journal.ReadRange(context.Background(), conversationjournal.Range{After: loc.Cursor - 1, Through: loc.Cursor})
	if err != nil {
		return TurnDraft{}, false, err
	}
	for _, rec := range recs {
		var ev TurnDraftEvent
		if err := json.Unmarshal(rec.Payload, &ev); err != nil {
			return TurnDraft{}, false, err
		}
		if ev.Type == StoryEventTypeTurnDraft && ev.ID == loc.ID {
			if ev.Draft.Identity != id || ev.BranchID != branchID {
				return TurnDraft{}, false, errors.New("turn draft identity mismatch")
			}
			return ev.Draft, true, validateTurnDraft(ev.Draft)
		}
	}
	return TurnDraft{}, false, errors.New("turn draft locator has no canonical record")
}
