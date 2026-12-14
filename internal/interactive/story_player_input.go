package interactive

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"denova/internal/agents/sessionjournal"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
)

var ErrPlayerInputIdentityConflict = errors.New("player input identity conflict")

type PlayerInputIntent struct {
	Identity    DomainCommitIdentity               `json:"identity"`
	BranchID    string                             `json:"branch_id"`
	Text        string                             `json:"text"`
	Attachments []agentschema.Attachment           `json:"attachments,omitempty"`
	ContextOnly bool                               `json:"context_only,omitempty"`
	Hash        string                             `json:"hash"`
	Checkpoint  agentcanonical.CanonicalCheckpoint `json:"-"`
}

type PlayerInputAcceptedEvent struct {
	V                 int                      `json:"v"`
	Type              string                   `json:"type"`
	ID                string                   `json:"id"`
	ParentID          string                   `json:"parent_id,omitempty"`
	BranchID          string                   `json:"branch_id"`
	Ts                string                   `json:"ts"`
	Text              string                   `json:"text"`
	Attachments       []agentschema.Attachment `json:"attachments,omitempty"`
	ContextOnly       bool                     `json:"context_only,omitempty"`
	AcceptedTurnCount int                      `json:"accepted_turn_count"`
	AgentCommandID    string                   `json:"agent_command_id"`
	AgentOperationID  string                   `json:"agent_operation_id"`
	AgentCycle        int                      `json:"agent_cycle"`
	AgentCommitHash   string                   `json:"agent_commit_hash"`
}

type PlayerInputReceipt struct {
	Identity DomainCommitIdentity     `json:"identity"`
	Hash     string                   `json:"hash"`
	Revision string                   `json:"revision"`
	Event    PlayerInputAcceptedEvent `json:"event"`
}

type ResolvedPlayerInputContext struct {
	Input               PlayerInputAcceptedEvent `json:"input"`
	ModelContextBatches []ModelContextBatchEvent `json:"model_context_batches,omitempty"`
}

func NewPlayerInputIntent(identity DomainCommitIdentity, branchID, text string) (PlayerInputIntent, error) {
	return newPlayerInputIntentWithAttachments(identity, branchID, text, nil, false)
}

func (i PlayerInputIntent) WithContextOnly() (PlayerInputIntent, error) {
	return newPlayerInputIntentWithAttachments(i.Identity, i.BranchID, i.Text, i.Attachments, true)
}

func (i PlayerInputIntent) WithAttachments(attachments []agentschema.Attachment) (PlayerInputIntent, error) {
	return newPlayerInputIntentWithAttachments(i.Identity, i.BranchID, i.Text, attachments, i.ContextOnly)
}

func newPlayerInputIntentWithAttachments(identity DomainCommitIdentity, branchID, text string, attachments []agentschema.Attachment, contextOnly bool) (PlayerInputIntent, error) {
	identity, branchID = normalizeDomainCommitIdentity(identity), strings.TrimSpace(branchID)
	if identity.CommandID == "" || identity.OperationID == "" || identity.Cycle <= 0 || branchID == "" {
		return PlayerInputIntent{}, fmt.Errorf("%w: command_id, operation_id, positive cycle, and branch_id are required", ErrPlayerInputIdentityConflict)
	}
	if strings.TrimSpace(text) == "" && len(attachments) == 0 {
		return PlayerInputIntent{}, fmt.Errorf("%w: player input is empty", ErrPlayerInputIdentityConflict)
	}
	payload, err := json.Marshal(struct {
		BranchID    string                   `json:"branch_id"`
		Text        string                   `json:"text"`
		Attachments []agentschema.Attachment `json:"attachments,omitempty"`
		ContextOnly bool                     `json:"context_only,omitempty"`
	}{branchID, text, attachments, contextOnly})
	if err != nil {
		return PlayerInputIntent{}, err
	}
	sum := sha256.Sum256(payload)
	return PlayerInputIntent{
		Identity: identity, BranchID: branchID, Text: text, Attachments: append([]agentschema.Attachment(nil), attachments...),
		ContextOnly: contextOnly, Hash: "sha256:" + hex.EncodeToString(sum[:]),
	}, nil
}

func (s *Store) CommitPlayerInput(storyID string, intent PlayerInputIntent) (PlayerInputReceipt, error) {
	canonical, err := newPlayerInputIntentWithAttachments(intent.Identity, intent.BranchID, intent.Text, intent.Attachments, intent.ContextOnly)
	if err != nil {
		return PlayerInputReceipt{}, err
	}
	if canonical.Hash != strings.TrimSpace(intent.Hash) {
		return PlayerInputReceipt{}, fmt.Errorf("%w: staged player input hash changed", ErrPlayerInputIdentityConflict)
	}
	var receipt PlayerInputReceipt
	err = s.withStoryMutation(storyID, func() error {
		meta, lines, err := s.readStoryRecentLocked(storyID, canonical.BranchID)
		if err != nil {
			return err
		}
		branch, ok := meta.Branches[canonical.BranchID]
		if !ok {
			return fmt.Errorf("branch does not exist: %s", canonical.BranchID)
		}
		if existing, found, err := findPlayerInputCommitInLines(lines, canonical.Identity, canonical.BranchID, canonical.Hash); err != nil || found {
			receipt = existing
			return err
		}
		proj, err := s.storyBranchProjectionLocked(storyID, canonical.BranchID)
		if err != nil {
			return err
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		ev := PlayerInputAcceptedEvent{
			V: schemaVersion, Type: StoryEventTypePlayerInput, ID: deterministicPlayerInputID(canonical.Identity),
			ParentID: branch.Head, BranchID: canonical.BranchID, Ts: now, Text: canonical.Text,
			Attachments: append([]agentschema.Attachment(nil), canonical.Attachments...), ContextOnly: canonical.ContextOnly,
			AcceptedTurnCount: proj.Depth, AgentCommandID: canonical.Identity.CommandID, AgentOperationID: canonical.Identity.OperationID,
			AgentCycle: canonical.Identity.Cycle, AgentCommitHash: canonical.Hash,
		}
		meta.UpdatedAt = now
		agentRecs, err := sessionjournal.CheckpointRecords(&s.storyJournals[storyID].projection.AgentSessions, intent.Checkpoint, ev.ID)
		if err != nil {
			return err
		}
		if err := s.appendStoryTransactionLocked(storyID, meta, append([]any{ev}, agentRecs...)...); err != nil {
			return err
		}
		s.syncStoryIndexProjectionLocked(storyID)
		receipt = PlayerInputReceipt{Identity: canonical.Identity, Hash: ev.AgentCommitHash, Revision: ev.ID, Event: ev}
		return nil
	})
	return receipt, err
}

func findPlayerInputCommitInLines(lines []StoryEventRecord, identity DomainCommitIdentity, branchID, hash string) (PlayerInputReceipt, bool, error) {
	identity = normalizeDomainCommitIdentity(identity)
	for _, rec := range lines {
		if rec.Envelope.Type != StoryEventTypePlayerInput {
			continue
		}
		var ev PlayerInputAcceptedEvent
		if err := mapToStruct(rec.Raw, &ev); err != nil {
			return PlayerInputReceipt{}, false, err
		}
		if strings.TrimSpace(ev.AgentCommandID) != identity.CommandID {
			continue
		}
		if strings.TrimSpace(ev.AgentOperationID) != identity.OperationID || ev.AgentCycle != identity.Cycle || ev.BranchID != branchID || (hash != "" && strings.TrimSpace(ev.AgentCommitHash) != hash) {
			return PlayerInputReceipt{}, false, fmt.Errorf("%w: command_id=%q operation_id=%q cycle=%d", ErrPlayerInputIdentityConflict, identity.CommandID, identity.OperationID, identity.Cycle)
		}
		canonical, err := newPlayerInputIntentWithAttachments(identity, branchID, ev.Text, ev.Attachments, ev.ContextOnly)
		if err != nil || (hash != "" && canonical.Hash != hash) || ev.ID != deterministicPlayerInputID(identity) {
			return PlayerInputReceipt{}, false, fmt.Errorf("%w: canonical player input payload changed", ErrPlayerInputIdentityConflict)
		}
		return PlayerInputReceipt{Identity: identity, Hash: ev.AgentCommitHash, Revision: ev.ID, Event: ev}, true, nil
	}
	return PlayerInputReceipt{}, false, nil
}

func deterministicPlayerInputID(id DomainCommitIdentity) string {
	sum := sha256.Sum256([]byte(id.CommandID + "\x00" + id.OperationID + "\x00" + fmt.Sprint(id.Cycle)))
	return "player-input-" + hex.EncodeToString(sum[:16])
}

func playerInputForTurnRequest(lines []StoryEventRecord, branchID string, req AppendTurnWithStateRequest) (PlayerInputAcceptedEvent, bool, error) {
	id := normalizeDomainCommitIdentity(DomainCommitIdentity{CommandID: req.AgentCommandID, OperationID: req.AgentOperationID, Cycle: req.AgentCycle})
	if id.CommandID == "" {
		return PlayerInputAcceptedEvent{}, false, nil
	}
	for _, rec := range lines {
		if rec.Envelope.Type != StoryEventTypePlayerInput {
			continue
		}
		var ev PlayerInputAcceptedEvent
		if err := mapToStruct(rec.Raw, &ev); err != nil {
			return PlayerInputAcceptedEvent{}, false, err
		}
		if ev.AgentCommandID != id.CommandID {
			continue
		}
		if ev.AgentOperationID != id.OperationID || ev.AgentCycle != id.Cycle || ev.BranchID != branchID || ev.Text != req.User {
			return PlayerInputAcceptedEvent{}, false, fmt.Errorf("%w: completed turn does not match accepted player input", ErrPlayerInputIdentityConflict)
		}
		canonical, err := newPlayerInputIntentWithAttachments(id, branchID, req.User, ev.Attachments, ev.ContextOnly)
		if err != nil || canonical.Hash != ev.AgentCommitHash {
			return PlayerInputAcceptedEvent{}, false, fmt.Errorf("%w: completed turn player input hash changed", ErrPlayerInputIdentityConflict)
		}
		return ev, true, nil
	}
	return PlayerInputAcceptedEvent{}, false, nil
}

func resolveHistoricalPlayerInputContexts(lines []StoryEventRecord, branchID string, pendingInputs []PlayerInputAcceptedEvent, currentID string) ([]ResolvedPlayerInputContext, error) {
	currentID = strings.TrimSpace(currentID)
	ctxs, consumed := make([]ResolvedPlayerInputContext, 0, len(pendingInputs)), make([]string, 0, len(pendingInputs))
	for _, in := range pendingInputs {
		consumed = append(consumed, in.ID)
		if strings.TrimSpace(in.ID) == currentID {
			continue
		}
		batches, err := modelContextBatchesForPlayerInput(lines, branchID, in.ID)
		if err != nil {
			return nil, err
		}
		ctxs = append(ctxs, ResolvedPlayerInputContext{Input: in, ModelContextBatches: batches})
	}
	return normalizeResolvedPlayerInputContexts(ctxs, branchID, currentID, consumed)
}

func normalizeResolvedPlayerInputContexts(contexts []ResolvedPlayerInputContext, branchID, currentID string, consumedIDs []string) ([]ResolvedPlayerInputContext, error) {
	if len(contexts) == 0 {
		return nil, nil
	}
	branchID, currentID = strings.TrimSpace(branchID), strings.TrimSpace(currentID)
	consumed := make(map[string]bool, len(consumedIDs))
	for _, id := range consumedIDs {
		if id = strings.TrimSpace(id); id != "" {
			consumed[id] = true
		}
	}
	seen, res := make(map[string]bool, len(contexts)), make([]ResolvedPlayerInputContext, 0, len(contexts))
	for _, c := range contexts {
		in, err := normalizePlayerInputAcceptedEvent(c.Input)
		if err != nil {
			return nil, fmt.Errorf("normalize resolved player input: %w", err)
		}
		if (branchID != "" && in.BranchID != branchID) || in.ID == currentID || !consumed[in.ID] || seen[in.ID] {
			return nil, fmt.Errorf("%w: invalid resolved player input %s", ErrPlayerInputIdentityConflict, in.ID)
		}
		seen[in.ID] = true
		batches := make([]ModelContextBatchEvent, 0, len(c.ModelContextBatches))
		for i, b := range c.ModelContextBatches {
			norm, err := normalizeModelContextBatchEvent(b)
			if err != nil {
				return nil, err
			}
			if norm.PlayerInputID != in.ID || norm.BranchID != in.BranchID || norm.AgentCommandID != in.AgentCommandID || norm.AgentOperationID != in.AgentOperationID || norm.AgentCycle != in.AgentCycle || norm.Sequence != i {
				return nil, fmt.Errorf("%w: resolved batch mismatch or sequence error for player input %s", ErrModelContextBatchIdentityConflict, in.ID)
			}
			batches = append(batches, norm)
		}
		res = append(res, ResolvedPlayerInputContext{Input: in, ModelContextBatches: batches})
	}
	return res, nil
}

func normalizePlayerInputAcceptedEvent(ev PlayerInputAcceptedEvent) (PlayerInputAcceptedEvent, error) {
	if ev.V <= 0 || ev.V > schemaVersion || strings.TrimSpace(ev.Type) != StoryEventTypePlayerInput || strings.TrimSpace(ev.Ts) == "" {
		return PlayerInputAcceptedEvent{}, fmt.Errorf("%w: persisted player input envelope is invalid", ErrPlayerInputIdentityConflict)
	}
	id := normalizeDomainCommitIdentity(DomainCommitIdentity{CommandID: ev.AgentCommandID, OperationID: ev.AgentOperationID, Cycle: ev.AgentCycle})
	canonical, err := newPlayerInputIntentWithAttachments(id, ev.BranchID, ev.Text, ev.Attachments, ev.ContextOnly)
	if err != nil {
		return PlayerInputAcceptedEvent{}, err
	}
	if strings.TrimSpace(ev.ID) != deterministicPlayerInputID(id) || strings.TrimSpace(ev.AgentCommitHash) != canonical.Hash || ev.AcceptedTurnCount < 0 {
		return PlayerInputAcceptedEvent{}, fmt.Errorf("%w: persisted player input identity, hash, or boundary invalid", ErrPlayerInputIdentityConflict)
	}
	return PlayerInputAcceptedEvent{
		V: ev.V, Type: StoryEventTypePlayerInput, ID: deterministicPlayerInputID(id), ParentID: strings.TrimSpace(ev.ParentID),
		BranchID: canonical.BranchID, Ts: strings.TrimSpace(ev.Ts), Text: canonical.Text,
		Attachments: append([]agentschema.Attachment(nil), canonical.Attachments...), ContextOnly: canonical.ContextOnly,
		AcceptedTurnCount: ev.AcceptedTurnCount, AgentCommandID: id.CommandID, AgentOperationID: id.OperationID, AgentCycle: id.Cycle, AgentCommitHash: canonical.Hash,
	}, nil
}

func cloneResolvedPlayerInputContexts(contexts []ResolvedPlayerInputContext) []ResolvedPlayerInputContext {
	if len(contexts) == 0 {
		return nil
	}
	res := make([]ResolvedPlayerInputContext, 0, len(contexts))
	for _, c := range contexts {
		batches := make([]ModelContextBatchEvent, 0, len(c.ModelContextBatches))
		for _, b := range c.ModelContextBatches {
			b.Messages = sanitizeModelContextMessages(b.Messages)
			batches = append(batches, b)
		}
		res = append(res, ResolvedPlayerInputContext{Input: c.Input, ModelContextBatches: batches})
	}
	return res
}
