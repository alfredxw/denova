package interactive

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"

	"denova/internal/agents/conversationjournal"
	"denova/internal/agents/toolresult"
	interactivestate "denova/internal/interactive/state"
	"github.com/alfredxw/denova/agent/model/providers"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
)

const maxTurnDraftBytes = 16 << 20

var (
	ErrPlayerInputIdentityConflict       = errors.New("player input identity conflict")
	ErrModelContextBatchIdentityConflict = errors.New("model context batch identity conflict")
	ErrAgentTurnIdentityConflict         = errors.New("agent turn identity conflict")
)

type DomainCommitIdentity struct {
	CommandID   string `json:"command_id"`
	OperationID string `json:"operation_id"`
	Cycle       int    `json:"cycle"`
}

type DomainCommitIntent struct {
	Identity DomainCommitIdentity
	Hash     string
	Request  AppendTurnWithStateRequest
}

type DomainCommitReceipt struct {
	Identity DomainCommitIdentity `json:"identity"`
	Hash     string               `json:"hash"`
	Revision string               `json:"revision"`
	Turn     TurnEvent            `json:"turn"`
	Delta    *StateDeltaEvent     `json:"delta,omitempty"`
}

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
	storyEventHeaderOptParent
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
	storyEventHeaderOptParent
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

type modelContextProviderContinuationEvent struct {
	storyEventHeader
	OwnerID              string         `json:"owner_id"`
	MessageIndex         int            `json:"message_index"`
	ProviderContinuation map[string]any `json:"provider_continuation"`
}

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
	storyEventHeaderOptParent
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
	storyEventHeaderOptParent
	Draft TurnDraft `json:"draft"`
}

type storyDraftLocator struct {
	ID     string                     `json:"id"`
	Cursor conversationjournal.Cursor `json:"cursor"`
}

func normalizeDomainCommitIdentity(id DomainCommitIdentity) DomainCommitIdentity {
	id.CommandID, id.OperationID = strings.TrimSpace(id.CommandID), strings.TrimSpace(id.OperationID)
	return id
}
func validCommitIdentity(id DomainCommitIdentity) bool {
	return id.CommandID != "" && id.OperationID != "" && id.Cycle > 0
}
func deterministicPlayerInputID(id DomainCommitIdentity) string {
	return deterministicHashID("player-input-", id.CommandID, id.OperationID, fmt.Sprint(id.Cycle))
}
func deterministicModelContextBatchID(id DomainCommitIdentity, seq int) string {
	id = normalizeDomainCommitIdentity(id)
	return deterministicHashID("model-context-batch-", id.CommandID, id.OperationID, fmt.Sprint(id.Cycle), fmt.Sprint(seq))
}
func deterministicLifecycleID(prefix, playerInputID string) string {
	return deterministicHashID(prefix, strings.TrimSpace(playerInputID))
}
func deterministicModelContextProviderContinuationID(ownerID string, idx int) string {
	return deterministicHashID("model-provider-continuation-", strings.TrimSpace(ownerID), fmt.Sprint(idx))
}

func AgentMessagesFromModelContext(messages []ModelContextMessage) []*agentschema.Message {
	res := make([]*agentschema.Message, 0, len(messages))
	for _, stored := range messages {
		msg := AgentMessageFromModelContext(stored)
		if cont := providers.ContinuationExtra(stored.ProviderContinuation); len(cont) > 0 {
			if msg.Extra == nil {
				msg.Extra = map[string]any{}
			}
			for k, v := range cont {
				msg.Extra[k] = v
			}
		}
		res = append(res, msg)
	}
	return res
}

func ModelTurnMessages(turn StoryModelTurn, policy toolresult.ContextPolicy) []*agentschema.Message {
	msgs := []*agentschema.Message{agentschema.UserMessageWithAttachments(turn.User, turn.Attachments)}
	projected := AgentMessagesFromModelContext(turn.ModelContextMessages)
	if !HasInteractiveNarrativeCandidate(turn.ModelContextMessages) {
		projected = append(projected, agentschema.AssistantMessage(turn.Narrative, nil))
	} else if turn.NarrativeRevised {
		applyRevisedNarrative(projected, turn.Narrative)
	}
	return toolresult.ApplyContextPolicy(append(msgs, projected...), policy)
}

func PlayerInputContextMessages(batches []ModelContextBatchEvent, user *agentschema.Message) []*agentschema.Message {
	msgs := []*agentschema.Message{user}
	for _, b := range batches {
		msgs = append(msgs, AgentMessagesFromModelContext(b.Messages)...)
	}
	return msgs
}

func HasInteractiveNarrativeCandidate(messages []ModelContextMessage) bool {
	return slices.ContainsFunc(messages, func(m ModelContextMessage) bool {
		return strings.TrimSpace(m.Role) == string(agentschema.Assistant) && strings.TrimSpace(m.Content) != "" && allCallsSubmission(m.ToolCalls)
	})
}

func allCallsSubmission(calls []agentschema.ToolCall) bool {
	return !slices.ContainsFunc(calls, func(c agentschema.ToolCall) bool {
		return !slices.Contains([]string{"submit_interactive_turn", "submit_actor_state_patches", "submit_choices"}, strings.TrimSpace(c.Function.Name))
	})
}

func applyRevisedNarrative(messages []*agentschema.Message, revised string) {
	target, lastPlain, lastAsst := -1, -1, -1
	for i, m := range messages {
		if m == nil || m.Role != agentschema.Assistant {
			continue
		}
		lastAsst = i
		if len(m.ToolCalls) == 0 {
			lastPlain = i
		}
		if target < 0 && strings.TrimSpace(m.Content) != "" && allCallsSubmission(m.ToolCalls) {
			target = i
		}
	}
	if target < 0 {
		target = lastPlain
	}
	if target < 0 {
		target = lastAsst
	}
	if target >= 0 {
		messages[target].Content = revised
		messages[target].Extra = agentschema.ClearProviderContinuation(messages[target].Extra)
	}
}

func newModelContextProviderContinuationEvents(ownerID, branchID, ts string, messages []ModelContextMessage) ([]any, error) {
	res := make([]any, 0)
	for i, m := range messages {
		cont, err := normalizeProviderContinuation(m.ProviderContinuation)
		if err != nil {
			return nil, err
		}
		if len(cont) > 0 {
			res = append(res, modelContextProviderContinuationEvent{
				storyEventHeader: newEventHeader(StoryEventTypeModelContextProviderContinuation, deterministicModelContextProviderContinuationID(ownerID, i), ownerID, strings.TrimSpace(branchID), strings.TrimSpace(ts)),
				OwnerID:          ownerID, MessageIndex: i, ProviderContinuation: cont,
			})
		}
	}
	return res, nil
}

func normalizeProviderContinuation(extra map[string]any) (map[string]any, error) {
	sel := providers.ContinuationExtra(extra)
	if len(sel) == 0 {
		return nil, nil
	}
	cloned, err := jsonClone(sel)
	if err != nil {
		return nil, fmt.Errorf("normalize Game provider continuation: %w", err)
	}
	return cloned, nil
}

func cloneProviderContinuation(extra map[string]any) map[string]any {
	return agentschema.CloneMessage(&agentschema.Message{Extra: providers.ContinuationExtra(extra)}).Extra
}

func normalizeModelContextProviderContinuationEvent(ev modelContextProviderContinuationEvent) (modelContextProviderContinuationEvent, error) {
	ev.OwnerID, ev.ParentID, ev.BranchID, ev.Ts = strings.TrimSpace(ev.OwnerID), strings.TrimSpace(ev.ParentID), strings.TrimSpace(ev.BranchID), strings.TrimSpace(ev.Ts)
	if ev.V <= 0 || ev.V > schemaVersion || ev.Type != StoryEventTypeModelContextProviderContinuation ||
		ev.OwnerID == "" || ev.ParentID != ev.OwnerID || ev.BranchID == "" || ev.Ts == "" || ev.MessageIndex < 0 ||
		strings.TrimSpace(ev.ID) != deterministicModelContextProviderContinuationID(ev.OwnerID, ev.MessageIndex) {
		return modelContextProviderContinuationEvent{}, fmt.Errorf("Game model-context provider continuation event is invalid")
	}
	cont, err := normalizeProviderContinuation(ev.ProviderContinuation)
	if err != nil {
		return modelContextProviderContinuationEvent{}, err
	}
	if len(cont) == 0 {
		return modelContextProviderContinuationEvent{}, fmt.Errorf("Game model-context provider continuation event is empty")
	}
	ev.ProviderContinuation = cont
	return ev, nil
}

func modelContextProviderContinuationsByOwner(lines []StoryEventRecord) (map[string]map[int]map[string]any, error) {
	res := map[string]map[int]map[string]any{}
	for _, rec := range lines {
		if rec.Envelope.Type != StoryEventTypeModelContextProviderContinuation {
			continue
		}
		ev, err := decodeRaw[modelContextProviderContinuationEvent](rec.Raw)
		if err != nil {
			return nil, fmt.Errorf("decode Game model-context provider continuation event: %w", err)
		}
		if ev, err = normalizeModelContextProviderContinuationEvent(ev); err != nil {
			return nil, err
		}
		if res[ev.OwnerID] == nil {
			res[ev.OwnerID] = map[int]map[string]any{}
		}
		if _, dup := res[ev.OwnerID][ev.MessageIndex]; dup {
			return nil, fmt.Errorf("Game model-context owner %s has duplicate provider continuation for message %d", ev.OwnerID, ev.MessageIndex)
		}
		res[ev.OwnerID][ev.MessageIndex] = ev.ProviderContinuation
	}
	return res, nil
}

func hydrateModelContextProviderContinuations(messages []ModelContextMessage, ownerID string, continuations map[string]map[int]map[string]any) ([]ModelContextMessage, error) {
	res := sanitizeModelContextMessages(messages)
	for i, cont := range continuations[strings.TrimSpace(ownerID)] {
		if i < 0 || i >= len(res) || res[i].Role != "assistant" {
			return nil, fmt.Errorf("Game model-context owner %s has provider continuation for invalid message %d", ownerID, i)
		}
		res[i].ProviderContinuation = cloneProviderContinuation(cont)
	}
	return res, nil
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
	if !validCommitIdentity(identity) || branchID == "" {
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
		meta, lines, _, branch, err := s.loadBranchLocked(storyID, canonical.BranchID)
		if err != nil {
			return err
		}
		if existing, found, err := findPlayerInput(lines, func(ev PlayerInputAcceptedEvent) bool {
			return strings.TrimSpace(ev.AgentCommandID) == canonical.Identity.CommandID
		}); err != nil {
			return err
		} else if found {
			if strings.TrimSpace(existing.AgentOperationID) != canonical.Identity.OperationID || existing.AgentCycle != canonical.Identity.Cycle || existing.BranchID != canonical.BranchID || strings.TrimSpace(existing.AgentCommitHash) != canonical.Hash {
				return fmt.Errorf("%w: command_id=%q operation_id=%q cycle=%d", ErrPlayerInputIdentityConflict, canonical.Identity.CommandID, canonical.Identity.OperationID, canonical.Identity.Cycle)
			}
			check, err := newPlayerInputIntentWithAttachments(canonical.Identity, canonical.BranchID, existing.Text, existing.Attachments, existing.ContextOnly)
			if err != nil || check.Hash != canonical.Hash || existing.ID != deterministicPlayerInputID(canonical.Identity) {
				return fmt.Errorf("%w: canonical player input payload changed", ErrPlayerInputIdentityConflict)
			}
			receipt = PlayerInputReceipt{Identity: canonical.Identity, Hash: existing.AgentCommitHash, Revision: existing.ID, Event: existing}
			return nil
		}
		proj, err := s.storyBranchProjectionLocked(storyID, canonical.BranchID)
		if err != nil {
			return err
		}
		now := nowUTC()
		ev := PlayerInputAcceptedEvent{
			storyEventHeaderOptParent: newOptParentHeader(StoryEventTypePlayerInput, deterministicPlayerInputID(canonical.Identity), branch.Head, canonical.BranchID, now),
			Text:                      canonical.Text, Attachments: append([]agentschema.Attachment(nil), canonical.Attachments...), ContextOnly: canonical.ContextOnly,
			AcceptedTurnCount: proj.Depth, AgentCommandID: canonical.Identity.CommandID, AgentOperationID: canonical.Identity.OperationID,
			AgentCycle: canonical.Identity.Cycle, AgentCommitHash: canonical.Hash,
		}
		meta.UpdatedAt = now
		if err := s.commitWithCheckpointLocked(storyID, meta, intent.Checkpoint, ev.ID, true, ev); err != nil {
			return err
		}
		receipt = PlayerInputReceipt{Identity: canonical.Identity, Hash: ev.AgentCommitHash, Revision: ev.ID, Event: ev}
		return nil
	})
	return receipt, err
}

func findPlayerInput(lines []StoryEventRecord, match func(PlayerInputAcceptedEvent) bool) (PlayerInputAcceptedEvent, bool, error) {
	for _, rec := range lines {
		if rec.Envelope.Type != StoryEventTypePlayerInput {
			continue
		}
		ev, err := decodeRaw[PlayerInputAcceptedEvent](rec.Raw)
		if err != nil {
			return PlayerInputAcceptedEvent{}, false, err
		}
		if match(ev) {
			return ev, true, nil
		}
	}
	return PlayerInputAcceptedEvent{}, false, nil
}

func playerInputForTurnRequest(lines []StoryEventRecord, branchID string, req AppendTurnWithStateRequest) (PlayerInputAcceptedEvent, bool, error) {
	id := normalizeDomainCommitIdentity(DomainCommitIdentity{CommandID: req.AgentCommandID, OperationID: req.AgentOperationID, Cycle: req.AgentCycle})
	if id.CommandID == "" {
		return PlayerInputAcceptedEvent{}, false, nil
	}
	ev, found, err := findPlayerInput(lines, func(e PlayerInputAcceptedEvent) bool { return e.AgentCommandID == id.CommandID })
	if err != nil || !found {
		return ev, found, err
	}
	if ev.AgentOperationID != id.OperationID || ev.AgentCycle != id.Cycle || ev.BranchID != branchID || ev.Text != req.User {
		return PlayerInputAcceptedEvent{}, false, fmt.Errorf("%w: completed turn does not match accepted player input", ErrPlayerInputIdentityConflict)
	}
	if canonical, err := newPlayerInputIntentWithAttachments(id, branchID, req.User, ev.Attachments, ev.ContextOnly); err != nil || canonical.Hash != ev.AgentCommitHash {
		return PlayerInputAcceptedEvent{}, false, fmt.Errorf("%w: completed turn player input hash changed", ErrPlayerInputIdentityConflict)
	}
	return ev, true, nil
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
	branchID, currentID, consumed := strings.TrimSpace(branchID), strings.TrimSpace(currentID), toStringSet(consumedIDs)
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
		storyEventHeaderOptParent: storyEventHeaderOptParent{V: ev.V, Type: StoryEventTypePlayerInput, ID: deterministicPlayerInputID(id), ParentID: strings.TrimSpace(ev.ParentID), BranchID: canonical.BranchID, Ts: strings.TrimSpace(ev.Ts)},
		Text:                      canonical.Text, Attachments: append([]agentschema.Attachment(nil), canonical.Attachments...), ContextOnly: canonical.ContextOnly,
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

func NewModelContextBatchIntents(identity DomainCommitIdentity, branchID string, startSeq int, messages []ModelContextMessage) ([]ModelContextBatchIntent, error) {
	identity, branchID = normalizeDomainCommitIdentity(identity), strings.TrimSpace(branchID)
	if !validCommitIdentity(identity) || branchID == "" || startSeq < 0 {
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
	if !validCommitIdentity(identity) || branchID == "" || seq < 0 || len(messages) == 0 {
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
	if equal, err := modelContextMessagesEqual(canonical.Messages, intent.Messages); err != nil {
		return ModelContextBatchReceipt{}, err
	} else if canonical.PlayerInputID != strings.TrimSpace(intent.PlayerInputID) || !equal {
		return ModelContextBatchReceipt{}, fmt.Errorf("%w: staged model context batch changed", ErrModelContextBatchIdentityConflict)
	}
	var receipt ModelContextBatchReceipt
	err = s.withStoryMutation(storyID, func() error {
		meta, lines, _, branch, err := s.loadBranchLocked(storyID, canonical.BranchID)
		if err != nil {
			return err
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
		playerInput, found, err := findPlayerInput(lines, func(e PlayerInputAcceptedEvent) bool { return e.ID == canonical.PlayerInputID })
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: canonical player input is missing", ErrPlayerInputIdentityConflict)
		}
		if playerInput.AgentCommandID != canonical.Identity.CommandID || playerInput.AgentOperationID != canonical.Identity.OperationID || playerInput.AgentCycle != canonical.Identity.Cycle || playerInput.BranchID != canonical.BranchID {
			return fmt.Errorf("%w: model context batch does not match accepted player input", ErrModelContextBatchIdentityConflict)
		}
		if modelContextPlayerInputConsumed(lines, canonical.PlayerInputID) {
			return fmt.Errorf("%w: player input %s already belongs to a completed turn", ErrModelContextBatchIdentityConflict, canonical.PlayerInputID)
		}
		_, activeAncestry := eventPath(branch.Head, eventsByID(lines))
		if p := strings.TrimSpace(playerInput.ParentID); p != "" && !activeAncestry[p] {
			return fmt.Errorf("%w: player input is no longer on the active branch ancestry", ErrStoryContextRevisionConflict)
		}
		now := nowUTC()
		ev := ModelContextBatchEvent{
			storyEventHeaderOptParent: newOptParentHeader(StoryEventTypeModelContextBatch, deterministicModelContextBatchID(canonical.Identity, canonical.Sequence), playerInput.ParentID, canonical.BranchID, now),
			PlayerInputID:             canonical.PlayerInputID, AgentCommandID: canonical.Identity.CommandID, AgentOperationID: canonical.Identity.OperationID,
			AgentCycle: canonical.Identity.Cycle, Sequence: canonical.Sequence, Messages: canonical.Messages,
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
			newEvents = append(newEvents, TurnDraftEvent{storyEventHeaderOptParent: newOptParentHeader(StoryEventTypeTurnDraft, newID("draft"), branch.Head, canonical.BranchID, now), Draft: draft})
		}
		if err := s.commitWithCheckpointLocked(storyID, meta, intent.Checkpoint, ev.ID, true, append(newEvents, contEvents...)...); err != nil {
			return err
		}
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
		conts, err := modelContextProviderContinuationsByOwner(lines)
		if err != nil {
			return ModelContextBatchReceipt{}, false, err
		}
		norm, err := decodeHydratedBatch(rec, conts)
		if err != nil {
			return ModelContextBatchReceipt{}, false, err
		}
		if eq, err := modelContextMessagesEqual(norm.Messages, intent.Messages); err != nil {
			return ModelContextBatchReceipt{}, false, err
		} else if norm.BranchID != intent.BranchID || norm.PlayerInputID != intent.PlayerInputID || !eq {
			return ModelContextBatchReceipt{}, false, fmt.Errorf("%w: batch sequence %d has different content", ErrModelContextBatchIdentityConflict, intent.Sequence)
		}
		return ModelContextBatchReceipt{Identity: intent.Identity, Revision: norm.ID, Event: norm}, true, nil
	}
	return ModelContextBatchReceipt{}, false, nil
}

func modelContextPlayerInputConsumed(lines []StoryEventRecord, playerInputID string) bool {
	for _, rec := range lines {
		if rec.Envelope.Type != StoryEventTypeTurn {
			continue
		}
		if turn, err := decodeRaw[TurnEvent](rec.Raw); err == nil {
			if strings.TrimSpace(turn.PlayerInputID) == playerInputID || slices.ContainsFunc(turn.ConsumedPlayerInputIDs, func(id string) bool { return strings.TrimSpace(id) == playerInputID }) {
				return true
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
		norm, err := decodeHydratedBatch(rec, conts)
		if err != nil {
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
	if eq, err := modelContextMessagesEqual(san, res); err != nil {
		return nil, err
	} else if len(san) != len(requested) || !eq {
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
			var err error
			if v.Continuations[i], err = normalizeProviderContinuation(m.ProviderContinuation); err != nil {
				return nil, err
			}
		}
		return json.Marshal(v)
	}
	lj, err := encode(left)
	if err != nil {
		return false, err
	}
	rj, err := encode(right)
	return err == nil && bytes.Equal(lj, rj), err
}

func normalizeFinalAssistantMessage(msg *ModelContextMessage) (*ModelContextMessage, error) {
	if msg == nil {
		return nil, nil
	}
	cont, err := normalizeProviderContinuation(msg.ProviderContinuation)
	if err != nil {
		return nil, err
	}
	cp := CloneModelContextMessages([]ModelContextMessage{*msg})[0]
	cp.ProviderContinuation = cont
	san := sanitizeModelContextMessages([]ModelContextMessage{cp})
	if len(san) != 1 || san[0].Role != string(agentschema.Assistant) || len(san[0].ToolCalls) != 0 {
		return nil, fmt.Errorf("final assistant message must be a non-tool assistant response")
	}
	return &san[0], nil
}

func NewDomainCommitIntent(req AppendTurnWithStateRequest) (DomainCommitIntent, error) {
	var err error
	if req.FinalAssistant, err = normalizeFinalAssistantMessage(req.FinalAssistant); err != nil {
		return DomainCommitIntent{}, err
	}
	id := normalizeDomainCommitIdentity(DomainCommitIdentity{CommandID: req.AgentCommandID, OperationID: req.AgentOperationID, Cycle: req.AgentCycle})
	if !validCommitIdentity(id) {
		return DomainCommitIntent{}, fmt.Errorf("%w: command_id, operation_id, and positive cycle are required together", ErrAgentTurnIdentityConflict)
	}
	hash, err := agentTurnRequestHash(req)
	return DomainCommitIntent{Identity: id, Hash: hash, Request: req}, err
}

func (s *Store) CommitDomainTurn(storyID string, intent DomainCommitIntent) (DomainCommitReceipt, error) {
	canonical, err := NewDomainCommitIntent(intent.Request)
	if err != nil {
		return DomainCommitReceipt{}, err
	}
	if canonical.Identity != intent.Identity || canonical.Hash != strings.TrimSpace(intent.Hash) {
		return DomainCommitReceipt{}, fmt.Errorf("%w: staged intent identity or hash changed", ErrAgentTurnIdentityConflict)
	}
	turn, delta, err := s.AppendTurnWithState(storyID, intent.Request)
	if err != nil {
		return DomainCommitReceipt{}, err
	}
	return DomainCommitReceipt{Identity: canonical.Identity, Hash: canonical.Hash, Revision: turn.ID, Turn: turn, Delta: delta}, nil
}

func (s *Store) AppendTurnWithState(storyID string, req AppendTurnWithStateRequest) (TurnEvent, *StateDeltaEvent, error) {
	var err error
	if req.FinalAssistant, err = normalizeFinalAssistantMessage(req.FinalAssistant); err != nil {
		return TurnEvent{}, nil, err
	}
	var outTurn TurnEvent
	var outDelta *StateDeltaEvent
	err = s.withStoryMutation(storyID, func() error {
		meta, lines, branchID, branch, err := s.loadBranchLocked(storyID, req.BranchID)
		if err != nil {
			return err
		}
		if lines, err = projectStoryEventOverlays(lines); err != nil {
			return err
		}
		proj, err := s.storyBranchProjectionLocked(storyID, branchID)
		if err != nil {
			return err
		}
		if existing, delta, found, err := committedAgentTurnForRequest(lines, branchID, req); err != nil || found {
			if err == nil {
				s.syncStoryIndexProjectionLocked(storyID)
				outTurn, outDelta = existing, delta
			}
			return err
		}
		playerInput, hasInput, err := playerInputForTurnRequest(lines, branchID, req)
		if err != nil {
			return err
		}
		if strings.TrimSpace(req.AgentCommandID) != "" && !hasInput {
			return fmt.Errorf("%w: canonical player input is missing for completed turn", ErrPlayerInputIdentityConflict)
		}
		if hasInput && !proj.hasPendingPlayerInput(playerInput.ID) {
			return fmt.Errorf("%w: player input is already settled: %s", ErrPlayerInputIdentityConflict, playerInput.ID)
		}
		var consumedIDs []string
		var resolvedCtxs []ResolvedPlayerInputContext
		if hasInput {
			_, activeAncestry := eventPath(branch.Head, eventsByID(lines))
			pending, err := pendingPlayerInputsForBranch(lines, branchID, activeAncestry)
			if err != nil {
				return err
			}
			pending = pendingPlayerInputsFromProjection(pending, proj.PendingPlayerInputIDs)
			for _, p := range pending {
				consumedIDs = append(consumedIDs, p.ID)
			}
			if !slices.Contains(consumedIDs, playerInput.ID) {
				consumedIDs = append(consumedIDs, playerInput.ID)
			}
			if resolvedCtxs, err = resolveHistoricalPlayerInputContexts(lines, branchID, pending, playerInput.ID); err != nil {
				return err
			}
			if req.ModelContextMessages, err = mergeModelContextBatchesForPlayerInput(lines, branchID, playerInput.ID, req.ModelContextMessages); err != nil {
				return err
			}
		}
		if req.ExpectedParentID != nil && branch.Head != strings.TrimSpace(*req.ExpectedParentID) {
			return fmt.Errorf("%w: branch head advanced: expected_parent=%s current_head=%s", ErrStoryContextRevisionConflict, strings.TrimSpace(*req.ExpectedParentID), branch.Head)
		}
		commitParentID := branch.Head
		if replaceID := strings.TrimSpace(req.ReplaceTurnID); replaceID != "" {
			if err := requireLatestLogicalTurn(meta, lines, branchID, replaceID); err != nil {
				return err
			}
			if commitParentID, err = regenerationParentOnCurrentPath(lines, branch.Head, replaceID); err != nil {
				return err
			}
		}
		if branchIsTerminal(lines, commitParentID) {
			return fmt.Errorf("branch is terminal; create a new branch from a historical turn to continue")
		}
		var parentID any
		if commitParentID != "" {
			parentID = commitParentID
		}
		state := cloneStoryState(proj.State)
		if replaceID := strings.TrimSpace(req.ReplaceTurnID); replaceID != "" {
			h, err := s.openStoryJournalLocked(storyID)
			if err != nil {
				return err
			}
			if state, _, _, err = s.resolveTurnParentCheckpointLocked(h, branchID, replaceID, commitParentID); err != nil {
				return err
			}
		}
		director := s.storyDirectorForMeta(meta)
		actorState := actorStateSystemFromSnapshot(meta.ActorStateSchema, director.ActorState)
		applyLegacyActorStateAliases(state, meta.ActorStateSchema)
		now := nowUTC()
		terminal := (req.TerminalOutcome != nil && req.TerminalOutcome.Terminal) || (req.RuleResolution != nil && req.RuleResolution.TerminalCandidate != nil)
		turnResult := normalizeTurnResultPointer(req.TurnResult, meta.ChoiceCount, terminal)
		if req.TurnResult != nil && turnResult == nil {
			return fmt.Errorf("turn_result failed validation")
		}
		commitHash := ""
		if strings.TrimSpace(req.AgentCommandID) != "" {
			if commitHash, err = agentTurnRequestHash(req); err != nil {
				return err
			}
		}
		modelMsgs := sanitizeModelContextMessages(req.ModelContextMessages)
		if req.FinalAssistant != nil {
			modelMsgs = append(modelMsgs, CloneModelContextMessages([]ModelContextMessage{*req.FinalAssistant})[0])
		}
		turn := TurnEvent{
			V: schemaVersion, Type: StoryEventTypeTurn, ID: newID("ev"), ParentID: parentID, BranchID: branchID, Ts: now,
			User: req.User, Attachments: append([]agentschema.Attachment(nil), playerInput.Attachments...), UserContextOnly: playerInput.ContextOnly,
			Narrative: req.Narrative, Thinking: strings.TrimSpace(req.Thinking), RunID: strings.TrimSpace(req.RunID),
			AgentKind: strings.TrimSpace(req.AgentKind), AgentCommandID: strings.TrimSpace(req.AgentCommandID),
			AgentOperationID: strings.TrimSpace(req.AgentOperationID), AgentCycle: req.AgentCycle, AgentCommitHash: commitHash,
			PlayerInputID: playerInput.ID, PlayerInputHash: playerInput.AgentCommitHash,
			ConsumedPlayerInputIDs: append([]string(nil), consumedIDs...), ResolvedPlayerInputContexts: cloneResolvedPlayerInputContexts(resolvedCtxs),
			DisplayEvents: sanitizeDisplayEvents(req.DisplayEvents), ModelContextMessages: modelMsgs,
			RuleResolution: normalizeRuleResolutionPointer(req.RuleResolution), TurnResult: turnResult,
			TerminalOutcome: normalizeTerminalOutcomePointer(req.TerminalOutcome), Flags: map[string]bool{"pinned": false, "locked": false},
		}
		actorState, openingOps, openingActorOps, err := prepareOpeningGameStateSchemaCommit(&meta, lines, state, actorState, branchID, turn.ID, now, req.StateSchemaProposal)
		if err != nil {
			return err
		}
		ops, actorOps := normalizeStateOps(append(openingOps, req.Ops...)), normalizeActorStateOps(append(openingActorOps, req.ActorOps...))
		if turn.TurnResult != nil && len(turn.TurnResult.StateUpdates) > 0 {
			compiled, err := CompileTurnStateUpdates(actorState, state, turn.TurnResult.StateUpdates, TurnStateUpdateCompileOptions{
				SourceTurnID: turn.ID, RuleResolution: turn.RuleResolution, RuleStateConsumptionMode: director.Strategy.RuleStateConsumptionMode,
			})
			if err != nil {
				return fmt.Errorf("validate turn_result state_updates: %w", err)
			}
			turn.TurnResult.StateUpdates = compiled.Updates
			for i := range compiled.Ops {
				compiled.Ops[i].SourceKind, compiled.Ops[i].SourceID, compiled.Ops[i].SourceTurnID = interactivestate.SourceTurnResult, turn.ID, turn.ID
			}
			for i := range compiled.ActorOps {
				compiled.ActorOps[i].SourceKind, compiled.ActorOps[i].SourceID, compiled.ActorOps[i].SourceTurnID = interactivestate.SourceTurnResult, turn.ID, turn.ID
			}
			ops, actorOps = append(ops, compiled.Ops...), append(actorOps, compiled.ActorOps...)
		}
		if turn.RuleResolution != nil {
			ruleState := cloneActorStateRoot(state)
			applyStateDeltaToProjection(ruleState, StateDelta{Ops: ops, ActorOps: actorOps})
			rOps, rAOps := applyRuleStateConsumptionV2(ruleState, actorState, turn.ID, turn.RuleResolution, director.Strategy.RuleStateConsumptionMode)
			ops, actorOps = append(ops, rOps...), append(actorOps, rAOps...)
		}
		branch.Head = turn.ID
		titleGen := generatePendingStoryTitle(&meta, turn.Narrative)
		var delta *StateDeltaEvent
		actorOps = normalizeActorStateOps(actorOps)
		if len(ops) > 0 || len(actorOps) > 0 {
			if err := validateStateDelta(StateDelta{Ops: ops, ActorOps: actorOps}, false); err != nil {
				return err
			}
			if err := validateActorResourcesAfterOps(actorState, state, ops, actorOps); err != nil {
				return err
			}
			sd := newStateDeltaWithActorOps(ops, actorOps)
			turn.StateDelta, turn.StateStatus = &sd, "ready"
			sde := newStateDeltaEventWithActorOps(turn.ID, parentIDString(parentID), branchID, now, ops, actorOps)
			delta = &sde
		} else if turn.TurnResult != nil {
			turn.StateStatus = "ready"
		} else {
			turn.StateStatus = "pending"
		}
		meta.Branches[branchID], meta.UpdatedAt = branch, now
		newEvents := []any{turn}
		if meta.PlanningMode == StoryPlanningModeEnabled && turn.TurnResult != nil {
			planUpd := cloneStringPointer(turn.TurnResult.PlanUpdate)
			if planUpd == nil && strings.TrimSpace(req.ReplaceTurnID) != "" && proj.Plan != nil {
				planUpd = cloneStringPointer(&proj.Plan.Markdown)
			}
			if planUpd != nil {
				newEvents = append(newEvents, BranchPlanUpdatedEvent{
					storyEventHeader: newEventHeader(StoryEventTypeBranchPlanUpdated, newID("bpu"), turn.ID, turn.BranchID, turn.Ts),
					TurnID:           turn.ID, Markdown: normalizeBranchPlanMarkdown(*planUpd),
				})
			}
		}
		contEvents, err := newModelContextProviderContinuationEvents(turn.ID, turn.BranchID, turn.Ts, turn.ModelContextMessages)
		if err != nil {
			return err
		}
		if err := s.commitWithCheckpointLocked(storyID, meta, req.Checkpoint, turn.ID, true, append(newEvents, contEvents...)...); err != nil {
			return err
		}
		if titleGen {
			slog.InfoContext(context.Background(), fmt.Sprintf("[interactive-story] generated story title from first committed narrative story_id=%s", storyID))
		}
		outTurn, outDelta = turn, delta
		return nil
	})
	return outTurn, outDelta, err
}

func committedAgentTurnForRequest(lines []StoryEventRecord, branchID string, req AppendTurnWithStateRequest) (TurnEvent, *StateDeltaEvent, bool, error) {
	id := normalizeDomainCommitIdentity(DomainCommitIdentity{CommandID: req.AgentCommandID, OperationID: req.AgentOperationID, Cycle: req.AgentCycle})
	if (id.CommandID != "" || id.OperationID != "" || id.Cycle != 0) && !validCommitIdentity(id) {
		return TurnEvent{}, nil, false, fmt.Errorf("%w: command_id, operation_id, and positive cycle are required together", ErrAgentTurnIdentityConflict)
	}
	if id.CommandID == "" {
		return TurnEvent{}, nil, false, nil
	}
	hash, err := agentTurnRequestHash(req)
	if err != nil {
		return TurnEvent{}, nil, false, err
	}
	for _, rec := range lines {
		if rec.Envelope.Type != StoryEventTypeTurn {
			continue
		}
		turn, err := decodeRaw[TurnEvent](rec.Raw)
		if err != nil {
			return TurnEvent{}, nil, false, fmt.Errorf("decode committed agent turn: %w", err)
		}
		if strings.TrimSpace(turn.AgentCommandID) != id.CommandID {
			continue
		}
		if turn.BranchID != branchID || strings.TrimSpace(turn.AgentOperationID) != id.OperationID || turn.AgentCycle != id.Cycle || strings.TrimSpace(turn.AgentCommitHash) == "" || turn.AgentCommitHash != hash {
			return TurnEvent{}, nil, false, fmt.Errorf("%w: command_id=%q existing_operation=%q requested_operation=%q existing_cycle=%d requested_cycle=%d", ErrAgentTurnIdentityConflict, id.CommandID, turn.AgentOperationID, id.OperationID, turn.AgentCycle, id.Cycle)
		}
		conts, err := modelContextProviderContinuationsByOwner(lines)
		if err != nil {
			return TurnEvent{}, nil, false, err
		}
		if turn.ModelContextMessages, err = hydrateModelContextProviderContinuations(turn.ModelContextMessages, turn.ID, conts); err != nil {
			return TurnEvent{}, nil, false, err
		}
		return turn, stateDeltaEventForCommittedTurn(turn), true, nil
	}
	return TurnEvent{}, nil, false, nil
}

func agentTurnRequestHash(req AppendTurnWithStateRequest) (string, error) {
	var finalCont map[string]any
	if req.FinalAssistant != nil {
		var err error
		if finalCont, err = normalizeProviderContinuation(req.FinalAssistant.ProviderContinuation); err != nil {
			return "", err
		}
	}
	var planUpd *string
	if req.TurnResult != nil {
		planUpd = cloneStringPointer(req.TurnResult.PlanUpdate)
	}
	data, err := json.Marshal(struct {
		BranchID                   string
		ExpectedParentID           *string
		ReplaceTurnID              string
		User                       string
		Narrative                  string
		Thinking                   string
		RunID                      string
		AgentKind                  string
		FinalAssistant             *ModelContextMessage
		FinalAssistantContinuation map[string]any
		DisplayEvents              []DisplayEvent
		Ops                        []interactivestate.Op
		ActorOps                   []ActorStateOp
		RuleResolution             *RuleResolution
		TurnResult                 *TurnResult
		PlanUpdate                 *string
		TerminalOutcome            *TerminalOutcome
		StateSchemaProposal        *ActorStateSchemaProposal
	}{
		strings.TrimSpace(req.BranchID), req.ExpectedParentID, strings.TrimSpace(req.ReplaceTurnID),
		req.User, req.Narrative, req.Thinking, req.RunID, req.AgentKind, req.FinalAssistant, finalCont,
		req.DisplayEvents, req.Ops, req.ActorOps, req.RuleResolution, req.TurnResult, planUpd, req.TerminalOutcome, req.StateSchemaProposal,
	})
	if err != nil {
		return "", fmt.Errorf("hash agent turn commit payload: %w", err)
	}
	sum := sha256.Sum256(data)
	return fmt.Sprintf("sha256:%x", sum[:]), nil
}

func stateDeltaEventForCommittedTurn(turn TurnEvent) *StateDeltaEvent {
	if turn.StateDelta == nil {
		return nil
	}
	ev := newStateDeltaEventWithActorOps(turn.ID, parentIDString(turn.ParentID), turn.BranchID, turn.Ts,
		append([]interactivestate.Op(nil), turn.StateDelta.Ops...), append([]ActorStateOp(nil), turn.StateDelta.ActorOps...))
	ev.SchemaVersion = turn.StateDelta.SchemaVersion
	return &ev
}

func (s *Store) syncStoryIndexProjectionLocked(storyID string) {
	if _, err := s.publishStorySummaryLocked(storyID); err != nil {
		if s.storyProjectionFailures == nil {
			s.storyProjectionFailures = map[string]error{}
		}
		s.storyProjectionFailures[strings.TrimSpace(storyID)] = err
		slog.ErrorContext(context.Background(), fmt.Sprintf("[interactive-story] story index projection update failed after canonical commit story_id=%s err=%v", storyID, err))
		return
	}
	delete(s.storyProjectionFailures, strings.TrimSpace(storyID))
}

func (s *Store) ConsumeStoryProjectionFailure(storyID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := strings.TrimSpace(storyID)
	err := s.storyProjectionFailures[key]
	delete(s.storyProjectionFailures, key)
	return err
}

func validateTurnLifecycleEvent(v int, typ, wantType, id, prefix, branchID, playerInputID, reason, ts, label string) error {
	if v != schemaVersion || typ != wantType || strings.TrimSpace(branchID) == "" ||
		strings.TrimSpace(playerInputID) == "" || strings.TrimSpace(reason) == "" || strings.TrimSpace(ts) == "" ||
		id != deterministicLifecycleID(prefix, playerInputID) {
		return fmt.Errorf("%s event is invalid", label)
	}
	return nil
}

func validateTurnInterruptedEvent(ev TurnInterruptedEvent) error {
	return validateTurnLifecycleEvent(ev.V, ev.Type, StoryEventTypeTurnInterrupted, ev.ID, "turn-interruption-", ev.BranchID, ev.PlayerInputID, ev.Reason, ev.Ts, "turn interruption")
}

func validateTurnAbandonedEvent(ev TurnAbandonedEvent) error {
	return validateTurnLifecycleEvent(ev.V, ev.Type, StoryEventTypeTurnAbandoned, ev.ID, "turn-abandoned-", ev.BranchID, ev.PlayerInputID, ev.Reason, ev.Ts, "turn abandonment")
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
		meta, _, _, branch, err := s.loadBranchLocked(storyID, branchID)
		if err != nil {
			return err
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
			ParentID: branch.Head, BranchID: branchID, Ts: nowUTC(),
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
	_, snap, err := s.storySnapshotForViewLocked(storyID, branchID, defaultStoryHistoryPageTurns, storyHistoryModel)
	if err != nil {
		return nil, err
	}
	h := s.storyJournals[storyID]
	if h == nil {
		return nil, nil
	}
	b := h.projection.Branches[snap.BranchID]
	if b == nil || b.PendingInterruption == nil {
		return nil, nil
	}
	if slices.ContainsFunc(snap.PendingPlayerInputs, func(in PlayerInputAcceptedEvent) bool { return in.ID == b.PendingInterruption.PlayerInputID }) {
		res := *b.PendingInterruption
		return &res, nil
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
		meta, snap, err := s.storySnapshotForViewLocked(storyID, branchID, defaultStoryHistoryPageTurns, storyHistoryModel)
		if err != nil {
			return err
		}
		proj, err := s.storyBranchProjectionLocked(storyID, branchID)
		if err != nil {
			return err
		}
		if !proj.hasPendingPlayerInput(playerInputID) {
			return nil
		}
		idx := slices.IndexFunc(snap.PendingPlayerInputs, func(in PlayerInputAcceptedEvent) bool { return in.ID == playerInputID })
		if idx < 0 {
			return fmt.Errorf("player input is not pending on the active branch: %s", playerInputID)
		}
		accepted, now := snap.PendingPlayerInputs[idx], nowUTC()
		ev := TurnAbandonedEvent{
			storyEventHeaderOptParent: newOptParentHeader(StoryEventTypeTurnAbandoned, deterministicLifecycleID("turn-abandoned-", playerInputID), meta.Branches[branchID].Head, branchID, now),
			PlayerInputID:             playerInputID, AgentCommandID: accepted.AgentCommandID, AgentOperationID: accepted.AgentOperationID, AgentCycle: accepted.AgentCycle, Reason: "user_requested",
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
	if !validCommitIdentity(draft.Identity) {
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
		if !s.storyJournals[storyID].projection.branch(branchID).hasPendingPlayerInput(deterministicPlayerInputID(draft.Identity)) {
			return errors.New("turn draft has no pending canonical player input")
		}
		now := nowUTC()
		ev := TurnDraftEvent{storyEventHeaderOptParent: newOptParentHeader(StoryEventTypeTurnDraft, newID("draft"), branch.Head, branchID, now), Draft: draft}
		meta.UpdatedAt = now
		return s.commitWithCheckpointLocked(storyID, meta, checkpoint, ev.ID, false, ev)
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
