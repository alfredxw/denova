package interactive

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"denova/internal/agents/sessionjournal"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
)

var ErrModelContextBatchIdentityConflict = errors.New("model context batch identity conflict")

type ModelContextBatchIntent struct {
	Identity      DomainCommitIdentity               `json:"identity"`
	BranchID      string                             `json:"branch_id"`
	PlayerInputID string                             `json:"player_input_id"`
	Sequence      int                                `json:"sequence"`
	Messages      []ModelContextMessage              `json:"messages"`
	Checkpoint    agentcanonical.CanonicalCheckpoint `json:"-"`
	Draft         *TurnDraft                         `json:"-"`
}

type ModelContextBatchEvent struct {
	V                int                   `json:"v"`
	Type             string                `json:"type"`
	ID               string                `json:"id"`
	ParentID         string                `json:"parent_id,omitempty"`
	BranchID         string                `json:"branch_id"`
	Ts               string                `json:"ts"`
	PlayerInputID    string                `json:"player_input_id"`
	AgentCommandID   string                `json:"agent_command_id"`
	AgentOperationID string                `json:"agent_operation_id"`
	AgentCycle       int                   `json:"agent_cycle"`
	Sequence         int                   `json:"sequence"`
	Messages         []ModelContextMessage `json:"messages"`
}

type ModelContextBatchReceipt struct {
	Identity DomainCommitIdentity   `json:"identity"`
	Revision string                 `json:"revision"`
	Event    ModelContextBatchEvent `json:"event"`
}

func NewModelContextBatchIntents(identity DomainCommitIdentity, branchID string, startSeq int, messages []ModelContextMessage) ([]ModelContextBatchIntent, error) {
	identity, branchID = normalizeDomainCommitIdentity(identity), strings.TrimSpace(branchID)
	if identity.CommandID == "" || identity.OperationID == "" || identity.Cycle <= 0 || branchID == "" || startSeq < 0 {
		return nil, fmt.Errorf("%w: command_id, operation_id, positive cycle, branch_id, and non-negative sequence are required", ErrModelContextBatchIdentityConflict)
	}
	batches, err := splitCanonicalModelContextBatches(messages)
	if err != nil {
		return nil, err
	}
	intents := make([]ModelContextBatchIntent, 0, len(batches))
	for i, batch := range batches {
		intent, err := NewAgentContextBatchIntent(identity, branchID, startSeq+i, batch)
		if err != nil {
			return nil, err
		}
		intents = append(intents, intent)
	}
	return intents, nil
}

func NewAgentContextBatchIntent(identity DomainCommitIdentity, branchID string, seq int, messages []ModelContextMessage) (ModelContextBatchIntent, error) {
	identity, branchID, messages = normalizeDomainCommitIdentity(identity), strings.TrimSpace(branchID), sanitizeModelContextMessages(messages)
	if identity.CommandID == "" || identity.OperationID == "" || identity.Cycle <= 0 || branchID == "" || seq < 0 || len(messages) == 0 {
		return ModelContextBatchIntent{}, fmt.Errorf("%w: invalid Agent context batch identity", ErrModelContextBatchIdentityConflict)
	}
	values := make([]*agentschema.Message, 0, len(messages))
	for _, m := range messages {
		if v := AgentMessageFromModelContext(m); UserGuidanceCommand(v) == "" {
			values = append(values, v)
		}
	}
	if len(values) > 0 {
		if err := agentcanonical.ValidateContextCommitMessages(values); err != nil {
			return ModelContextBatchIntent{}, fmt.Errorf("%w: %v", ErrModelContextBatchIdentityConflict, err)
		}
	}
	return ModelContextBatchIntent{Identity: identity, BranchID: branchID, PlayerInputID: deterministicPlayerInputID(identity), Sequence: seq, Messages: messages}, nil
}

func splitCanonicalModelContextBatches(messages []ModelContextMessage) ([][]ModelContextMessage, error) {
	san := sanitizeModelContextMessages(messages)
	if len(san) != len(messages) || len(san) == 0 {
		return nil, fmt.Errorf("%w: context must contain one or more complete tool batches", ErrModelContextBatchIdentityConflict)
	}
	var batches [][]ModelContextMessage
	for off := 0; off < len(san); {
		asst := san[off]
		if asst.Role != "assistant" || len(asst.ToolCalls) == 0 {
			return nil, fmt.Errorf("%w: batch %d must start with an assistant tool call", ErrModelContextBatchIdentityConflict, len(batches))
		}
		seen := make(map[string]bool, len(asst.ToolCalls))
		for _, c := range asst.ToolCalls {
			cid, args := strings.TrimSpace(c.ID), strings.TrimSpace(c.Function.Arguments)
			if cid == "" || seen[cid] {
				return nil, fmt.Errorf("%w: batch %d has an empty or duplicate tool call id", ErrModelContextBatchIdentityConflict, len(batches))
			}
			if args != "" && !json.Valid([]byte(args)) {
				return nil, fmt.Errorf("%w: tool call %q arguments are not valid JSON", ErrModelContextBatchIdentityConflict, cid)
			}
			seen[cid] = true
		}
		end := off + 1 + len(asst.ToolCalls)
		if end > len(san) {
			return nil, fmt.Errorf("%w: batch %d is missing tool results", ErrModelContextBatchIdentityConflict, len(batches))
		}
		for i, c := range asst.ToolCalls {
			if r := san[off+1+i]; r.Role != "tool" || strings.TrimSpace(r.ToolCallID) != strings.TrimSpace(c.ID) {
				return nil, fmt.Errorf("%w: batch %d result %d does not match tool call %q", ErrModelContextBatchIdentityConflict, len(batches), i, c.ID)
			}
		}
		batches = append(batches, append([]ModelContextMessage(nil), san[off:end]...))
		off = end
	}
	return batches, nil
}

func (s *Store) AppendModelContextBatch(storyID string, intent ModelContextBatchIntent) (ModelContextBatchReceipt, error) {
	canonical, err := NewAgentContextBatchIntent(intent.Identity, intent.BranchID, intent.Sequence, intent.Messages)
	if err != nil {
		return ModelContextBatchReceipt{}, err
	}
	equal, err := modelContextMessagesEqual(canonical.Messages, intent.Messages)
	if err != nil {
		return ModelContextBatchReceipt{}, err
	}
	if canonical.PlayerInputID != strings.TrimSpace(intent.PlayerInputID) || !equal {
		return ModelContextBatchReceipt{}, fmt.Errorf("%w: staged model context batch changed", ErrModelContextBatchIdentityConflict)
	}
	var receipt ModelContextBatchReceipt
	err = s.withStoryMutation(storyID, func() error {
		meta, lines, err := s.readStoryRecentLocked(storyID, canonical.BranchID)
		if err != nil {
			return err
		}
		branch, ok := meta.Branches[canonical.BranchID]
		if !ok {
			return fmt.Errorf("branch does not exist: %s", canonical.BranchID)
		}
		if existing, found, err := findModelContextBatchInLines(lines, canonical); err != nil || found {
			receipt = existing
			return err
		}
		existingBatches, err := modelContextBatchesForPlayerInput(lines, canonical.BranchID, canonical.PlayerInputID)
		if err != nil {
			return err
		}
		if canonical.Sequence != len(existingBatches) {
			return fmt.Errorf("%w: batch sequence %d is not the next sequence %d", ErrModelContextBatchIdentityConflict, canonical.Sequence, len(existingBatches))
		}
		playerInput, found, err := modelContextBatchPlayerInput(lines, canonical)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: canonical player input is missing", ErrPlayerInputIdentityConflict)
		}
		if modelContextPlayerInputConsumed(lines, canonical.PlayerInputID) {
			return fmt.Errorf("%w: player input %s already belongs to a completed turn", ErrModelContextBatchIdentityConflict, canonical.PlayerInputID)
		}
		_, activeAncestry := eventPath(branch.Head, eventsByID(lines))
		if p := strings.TrimSpace(playerInput.ParentID); p != "" && !activeAncestry[p] {
			return fmt.Errorf("%w: player input is no longer on the active branch ancestry", ErrStoryContextRevisionConflict)
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		ev := ModelContextBatchEvent{
			V: schemaVersion, Type: StoryEventTypeModelContextBatch, ID: deterministicModelContextBatchID(canonical.Identity, canonical.Sequence),
			ParentID: playerInput.ParentID, BranchID: canonical.BranchID, Ts: now, PlayerInputID: canonical.PlayerInputID,
			AgentCommandID: canonical.Identity.CommandID, AgentOperationID: canonical.Identity.OperationID, AgentCycle: canonical.Identity.Cycle,
			Sequence: canonical.Sequence, Messages: canonical.Messages,
		}
		contEvents, err := newModelContextProviderContinuationEvents(ev.ID, ev.BranchID, ev.Ts, ev.Messages)
		if err != nil {
			return err
		}
		meta.UpdatedAt = now
		newEvents := []any{ev}
		if intent.Draft != nil {
			draft := *intent.Draft
			if draft.Identity != canonical.Identity {
				return errors.New("context batch draft belongs to a different Agent cycle")
			}
			if err := validateTurnDraft(draft); err != nil {
				return err
			}
			newEvents = append(newEvents, TurnDraftEvent{V: schemaVersion, Type: StoryEventTypeTurnDraft, ID: newID("draft"), ParentID: branch.Head, BranchID: canonical.BranchID, Ts: now, Draft: draft})
		}
		newEvents = append(newEvents, contEvents...)
		agentRecs, err := sessionjournal.CheckpointRecords(&s.storyJournals[storyID].projection.AgentSessions, intent.Checkpoint, ev.ID)
		if err != nil {
			return err
		}
		if err := s.appendStoryTransactionLocked(storyID, meta, append(newEvents, agentRecs...)...); err != nil {
			return err
		}
		s.syncStoryIndexProjectionLocked(storyID)
		receipt = ModelContextBatchReceipt{Identity: canonical.Identity, Revision: ev.ID, Event: ev}
		return nil
	})
	return receipt, err
}

func findModelContextBatchInLines(lines []StoryEventRecord, intent ModelContextBatchIntent) (ModelContextBatchReceipt, bool, error) {
	expectedID := deterministicModelContextBatchID(intent.Identity, intent.Sequence)
	for _, rec := range lines {
		if rec.Envelope.Type != StoryEventTypeModelContextBatch || rec.Envelope.ID != expectedID {
			continue
		}
		var ev ModelContextBatchEvent
		if err := mapToStruct(rec.Raw, &ev); err != nil {
			return ModelContextBatchReceipt{}, false, err
		}
		norm, err := normalizeModelContextBatchEvent(ev)
		if err != nil {
			return ModelContextBatchReceipt{}, false, err
		}
		conts, err := modelContextProviderContinuationsByOwner(lines)
		if err != nil {
			return ModelContextBatchReceipt{}, false, err
		}
		if norm.Messages, err = hydrateModelContextProviderContinuations(norm.Messages, norm.ID, conts); err != nil {
			return ModelContextBatchReceipt{}, false, err
		}
		eq, err := modelContextMessagesEqual(norm.Messages, intent.Messages)
		if err != nil {
			return ModelContextBatchReceipt{}, false, err
		}
		if norm.BranchID != intent.BranchID || norm.PlayerInputID != intent.PlayerInputID || !eq {
			return ModelContextBatchReceipt{}, false, fmt.Errorf("%w: batch sequence %d has different content", ErrModelContextBatchIdentityConflict, intent.Sequence)
		}
		return ModelContextBatchReceipt{Identity: intent.Identity, Revision: norm.ID, Event: norm}, true, nil
	}
	return ModelContextBatchReceipt{}, false, nil
}

func modelContextBatchPlayerInput(lines []StoryEventRecord, intent ModelContextBatchIntent) (PlayerInputAcceptedEvent, bool, error) {
	for _, rec := range lines {
		if rec.Envelope.Type != StoryEventTypePlayerInput || rec.Envelope.ID != intent.PlayerInputID {
			continue
		}
		var ev PlayerInputAcceptedEvent
		if err := mapToStruct(rec.Raw, &ev); err != nil {
			return PlayerInputAcceptedEvent{}, false, err
		}
		if ev.AgentCommandID != intent.Identity.CommandID || ev.AgentOperationID != intent.Identity.OperationID || ev.AgentCycle != intent.Identity.Cycle || ev.BranchID != intent.BranchID {
			return PlayerInputAcceptedEvent{}, false, fmt.Errorf("%w: model context batch does not match accepted player input", ErrModelContextBatchIdentityConflict)
		}
		return ev, true, nil
	}
	return PlayerInputAcceptedEvent{}, false, nil
}

func modelContextPlayerInputConsumed(lines []StoryEventRecord, playerInputID string) bool {
	for _, rec := range lines {
		if rec.Envelope.Type != StoryEventTypeTurn {
			continue
		}
		var turn TurnEvent
		if mapToStruct(rec.Raw, &turn) == nil {
			if strings.TrimSpace(turn.PlayerInputID) == playerInputID {
				return true
			}
			for _, id := range turn.ConsumedPlayerInputIDs {
				if strings.TrimSpace(id) == playerInputID {
					return true
				}
			}
		}
	}
	return false
}

func normalizeModelContextBatchEvent(ev ModelContextBatchEvent) (ModelContextBatchEvent, error) {
	if ev.V <= 0 || ev.V > schemaVersion || strings.TrimSpace(ev.Type) != StoryEventTypeModelContextBatch || strings.TrimSpace(ev.Ts) == "" {
		return ModelContextBatchEvent{}, fmt.Errorf("%w: persisted batch envelope is invalid", ErrModelContextBatchIdentityConflict)
	}
	id := normalizeDomainCommitIdentity(DomainCommitIdentity{CommandID: ev.AgentCommandID, OperationID: ev.AgentOperationID, Cycle: ev.AgentCycle})
	intent, err := NewAgentContextBatchIntent(id, ev.BranchID, ev.Sequence, ev.Messages)
	if err != nil {
		return ModelContextBatchEvent{}, err
	}
	if strings.TrimSpace(ev.ID) != deterministicModelContextBatchID(id, ev.Sequence) || strings.TrimSpace(ev.PlayerInputID) != intent.PlayerInputID {
		return ModelContextBatchEvent{}, fmt.Errorf("%w: persisted batch identity changed", ErrModelContextBatchIdentityConflict)
	}
	ev.Type, ev.ID, ev.ParentID = StoryEventTypeModelContextBatch, strings.TrimSpace(ev.ID), strings.TrimSpace(ev.ParentID)
	ev.BranchID, ev.PlayerInputID, ev.AgentCommandID, ev.AgentOperationID, ev.Sequence, ev.Messages = intent.BranchID, intent.PlayerInputID, id.CommandID, id.OperationID, intent.Sequence, intent.Messages
	return ev, nil
}

func normalizeDomainCommitIdentity(id DomainCommitIdentity) DomainCommitIdentity {
	id.CommandID, id.OperationID = strings.TrimSpace(id.CommandID), strings.TrimSpace(id.OperationID)
	return id
}

func deterministicModelContextBatchID(id DomainCommitIdentity, seq int) string {
	id = normalizeDomainCommitIdentity(id)
	sum := sha256.Sum256([]byte(id.CommandID + "\x00" + id.OperationID + "\x00" + fmt.Sprint(id.Cycle) + "\x00" + fmt.Sprint(seq)))
	return "model-context-batch-" + hex.EncodeToString(sum[:16])
}

func modelContextBatchesForPlayerInput(lines []StoryEventRecord, branchID, playerInputID string) ([]ModelContextBatchEvent, error) {
	conts, err := modelContextProviderContinuationsByOwner(lines)
	if err != nil {
		return nil, err
	}
	batches := []ModelContextBatchEvent{}
	for _, rec := range lines {
		if rec.Envelope.Type != StoryEventTypeModelContextBatch || rec.Envelope.BranchID != branchID {
			continue
		}
		var ev ModelContextBatchEvent
		if err := mapToStruct(rec.Raw, &ev); err != nil {
			return nil, err
		}
		norm, err := normalizeModelContextBatchEvent(ev)
		if err != nil {
			return nil, err
		}
		if norm.Messages, err = hydrateModelContextProviderContinuations(norm.Messages, norm.ID, conts); err != nil {
			return nil, err
		}
		if norm.PlayerInputID == playerInputID {
			batches = append(batches, norm)
		}
	}
	sort.SliceStable(batches, func(i, j int) bool { return batches[i].Sequence < batches[j].Sequence })
	for i, b := range batches {
		if b.Sequence != i {
			return nil, fmt.Errorf("%w: player input %s has a missing or duplicate batch sequence", ErrModelContextBatchIdentityConflict, playerInputID)
		}
	}
	return batches, nil
}

func mergeModelContextBatchesForPlayerInput(lines []StoryEventRecord, branchID, playerInputID string, requested []ModelContextMessage) ([]ModelContextMessage, error) {
	durable, err := modelContextBatchesForPlayerInput(lines, branchID, playerInputID)
	if err != nil {
		return nil, err
	}
	if len(durable) == 0 {
		return sanitizeModelContextMessages(requested), nil
	}
	res := make([]ModelContextMessage, 0, len(requested))
	for _, b := range durable {
		res = append(res, b.Messages...)
	}
	if len(requested) == 0 {
		return res, nil
	}
	san := sanitizeModelContextMessages(requested)
	eq, err := modelContextMessagesEqual(san, res)
	if err != nil {
		return nil, err
	}
	if len(san) != len(requested) || !eq {
		return nil, fmt.Errorf("%w: completed Turn context differs from its durable batches", ErrModelContextBatchIdentityConflict)
	}
	return res, nil
}

func modelContextMessagesEqual(left, right []ModelContextMessage) (bool, error) {
	encode := func(msgs []ModelContextMessage) ([]byte, error) {
		v := struct {
			Messages      []ModelContextMessage `json:"messages"`
			Continuations []map[string]any      `json:"provider_continuations"`
		}{append([]ModelContextMessage(nil), msgs...), make([]map[string]any, len(msgs))}
		for i, m := range msgs {
			cont, err := normalizeProviderContinuation(m.ProviderContinuation)
			if err != nil {
				return nil, err
			}
			v.Continuations[i] = cont
		}
		return json.Marshal(v)
	}
	lj, err := encode(left)
	if err != nil {
		return false, err
	}
	rj, err := encode(right)
	if err != nil {
		return false, err
	}
	return bytes.Equal(lj, rj), nil
}
