package interactive

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"denova/internal/agents/conversationjournal"
	"denova/internal/agents/sessionjournal"
	"denova/internal/agents/toolresult"

	agenthistory "github.com/alfredxw/denova/agent/context/history"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
)

const (
	storyProjectionVersion          = 23
	storyRecentTransactionLimit     = 200
	storyRecentCommitLimit          = 200
	storyTurnAnchorEvery            = 256
	storyCheckpointScanTransactions = 1024
)

// ErrHistoricalTurnRequiresBranch is returned when a mutation targets an older logical turn.
var ErrHistoricalTurnRequiresBranch = errors.New("only the latest turn can be edited; create a branch from history first")

type storyTurnAnchor struct {
	Before int                        `json:"before"`
	Cursor conversationjournal.Cursor `json:"cursor"`
}

type storyCommitLocator struct {
	CommandID   string                     `json:"command_id"`
	OperationID string                     `json:"operation_id"`
	Cycle       int                        `json:"cycle"`
	BranchID    string                     `json:"branch_id"`
	Hash        string                     `json:"hash"`
	EventID     string                     `json:"event_id"`
	EventType   string                     `json:"event_type"`
	Cursor      conversationjournal.Cursor `json:"cursor"`
}

type storyBranchProjection struct {
	Head                  string                     `json:"head"`
	ContextRevision       uint64                     `json:"context_revision"`
	HistoryRevision       string                     `json:"history_revision,omitempty"`
	HistoryEpoch          string                     `json:"history_epoch,omitempty"`
	LatestTurnID          string                     `json:"latest_turn_id,omitempty"`
	LatestTurnParentID    string                     `json:"latest_turn_parent_id,omitempty"`
	Depth                 int                        `json:"depth"`
	State                 map[string]any             `json:"state"`
	StateBeforeLatest     map[string]any             `json:"state_before_latest,omitempty"`
	Plan                  *BranchPlan                `json:"plan,omitempty"`
	PlanBeforeLatest      *BranchPlan                `json:"plan_before_latest,omitempty"`
	StateNeedsRebuild     bool                       `json:"state_needs_rebuild,omitempty"`
	PendingPlayerInputIDs []string                   `json:"pending_player_input_ids,omitempty"`
	PendingInterruption   *TurnInterruptedEvent      `json:"pending_interruption,omitempty"`
	TailCursor            conversationjournal.Cursor `json:"tail_cursor,omitempty"`
}

type storyJournalProjection struct {
	Version          int                                   `json:"version"`
	StoryID          string                                `json:"story_id"`
	Generation       string                                `json:"generation"`
	Meta             StoryMeta                             `json:"meta"`
	EventCount       int                                   `json:"event_count"`
	TurnCount        int                                   `json:"turn_count"`
	RecentCursors    []conversationjournal.Cursor          `json:"recent_cursors,omitempty"`
	TurnAnchors      []storyTurnAnchor                     `json:"turn_anchors,omitempty"`
	RecentCommits    []storyCommitLocator                  `json:"recent_commits,omitempty"`
	Branches         map[string]*storyBranchProjection     `json:"branches"`
	AgentSessions    sessionjournal.Projection             `json:"agent_sessions,omitempty"`
	TurnDrafts       map[string]storyDraftLocator          `json:"turn_drafts,omitempty"`
	ExtensionRecords map[string]conversationjournal.Cursor `json:"extension_records,omitempty"`
	ModelNodes       map[string]storyModelNode             `json:"model_nodes,omitempty"`

	expectedID, expectedGeneration string
	lastCursor                     conversationjournal.Cursor
}

type storyResolvedModelSpan struct {
	Boundary int `json:"boundary"`
	Count    int `json:"count"`
}

type storyModelNode struct {
	Parent        string
	Cursor        conversationjournal.Cursor
	Count         int
	TurnAt        string
	Resolved      []storyResolvedModelSpan
	Narratives    map[string]conversationjournal.Cursor
	Continuations []conversationjournal.Cursor
}

func (node storyModelNode) MarshalJSON() ([]byte, error) {
	fields := []any{node.Parent, node.Cursor, node.Count, node.TurnAt}
	if len(node.Resolved)+len(node.Narratives)+len(node.Continuations) > 0 {
		fields = append(fields, node.Resolved, node.Narratives, node.Continuations)
	}
	return json.Marshal(fields)
}

func (node *storyModelNode) UnmarshalJSON(data []byte) error {
	var fields []json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	if len(fields) != 4 && len(fields) != 7 {
		return fmt.Errorf("invalid Game model locator")
	}
	targets := []any{&node.Parent, &node.Cursor, &node.Count, &node.TurnAt, &node.Resolved, &node.Narratives, &node.Continuations}
	for i, field := range fields {
		if err := json.Unmarshal(field, targets[i]); err != nil {
			return err
		}
	}
	return nil
}

func newStoryJournalProjection(storyID, generation string) *storyJournalProjection {
	p := &storyJournalProjection{expectedID: strings.TrimSpace(storyID), expectedGeneration: strings.TrimSpace(generation)}
	_ = p.Reset()
	return p
}

func (p *storyJournalProjection) Reset() error {
	eid, eg := p.expectedID, p.expectedGeneration
	*p = storyJournalProjection{
		Version: storyProjectionVersion, StoryID: eid, Generation: eg,
		Branches: map[string]*storyBranchProjection{}, TurnDrafts: map[string]storyDraftLocator{},
		expectedID: eid, expectedGeneration: eg,
	}
	p.AgentSessions.Reset()
	return nil
}

func (p *storyJournalProjection) Restore(data json.RawMessage) error {
	eid, eg := p.expectedID, p.expectedGeneration
	var hdr struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(data, &hdr); err != nil {
		return err
	}
	if hdr.Version != storyProjectionVersion {
		return fmt.Errorf("%w: unsupported story projection version %d", conversationjournal.ErrProjectionCheckpointIncompatible, hdr.Version)
	}
	var restored storyJournalProjection
	if err := json.Unmarshal(data, &restored); err != nil {
		return err
	}
	if restored.StoryID != eid || restored.Generation != eg {
		return fmt.Errorf("story projection identity mismatch")
	}
	if restored.Branches == nil {
		restored.Branches = map[string]*storyBranchProjection{}
	}
	if restored.TurnDrafts == nil {
		restored.TurnDrafts = map[string]storyDraftLocator{}
	}
	restored.expectedID, restored.expectedGeneration = eid, eg
	if err := restored.AgentSessions.Normalize(); err != nil {
		return err
	}
	if len(restored.RecentCursors) > 0 {
		restored.lastCursor = restored.RecentCursors[len(restored.RecentCursors)-1]
	}
	*p = restored
	return nil
}

func (p *storyJournalProjection) Checkpoint() (json.RawMessage, error) { return json.Marshal(p) }
func (p *storyJournalProjection) CurrentCheckpoint() (json.RawMessage, error) {
	return p.AgentSessions.CurrentCheckpoint()
}
func (p *storyJournalProjection) CurrentReadCursors() []conversationjournal.Cursor {
	return p.AgentSessions.CurrentReadCursors()
}

func (p *storyJournalProjection) Apply(record conversationjournal.Record) error {
	p.rememberCursor(record.Location.Cursor)
	if handled, err := p.AgentSessions.Apply(record); handled || err != nil {
		return err
	}
	meta, events, err := decodeStoryProjectionPayload(record.Payload)
	if err != nil {
		return err
	}
	if meta.StoryID != "" {
		return p.applyMeta(record.Location.Cursor, meta)
	}
	if len(events) != 1 {
		return fmt.Errorf("story projection payload is empty")
	}
	return p.applyEvent(record.Location.Cursor, events[0])
}

func decodeStoryProjectionPayload(payload json.RawMessage) (StoryMeta, []StoryEventRecord, error) {
	var typed struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(payload, &typed); err != nil {
		return StoryMeta{}, nil, err
	}
	switch typed.Type {
	case StoryEventTypeMeta:
		var meta StoryMeta
		if err := json.Unmarshal(payload, &meta); err != nil {
			return StoryMeta{}, nil, err
		}
		meta = normalizeStoryMeta(meta)
		return meta, nil, validateStoryMeta(meta)
	case sessionjournal.RecordType:
		return StoryMeta{}, nil, nil
	}
	ev, err := decodeStoryEventRecord(payload, false)
	if err != nil {
		return StoryMeta{}, nil, err
	}
	return StoryMeta{}, []StoryEventRecord{ev}, nil
}

func (p *storyJournalProjection) applyMeta(cursor conversationjournal.Cursor, meta StoryMeta) error {
	meta = normalizeStoryMeta(meta)
	if err := validateStoryMeta(meta); err != nil {
		return err
	}
	if meta.StoryID != p.expectedID {
		return fmt.Errorf("story projection id mismatch: have=%q want=%q", meta.StoryID, p.expectedID)
	}
	p.Meta, p.StoryID, p.Generation = meta, meta.StoryID, p.expectedGeneration
	for branchID, bm := range meta.Branches {
		b := p.branch(branchID)
		if cursor != 1 || p.EventCount > 0 {
			b.Head = bm.Head
		}
	}
	for branchID := range p.Branches {
		if _, ok := meta.Branches[branchID]; !ok {
			delete(p.Branches, branchID)
		}
	}
	return nil
}

func (p *storyJournalProjection) applyEvent(cursor conversationjournal.Cursor, rec StoryEventRecord) error {
	if err := p.indexModelEvent(cursor, rec); err != nil {
		return err
	}
	changesModelContext, err := storyEventChangesModelContext(rec.Envelope.Type)
	if err != nil {
		return err
	}
	p.EventCount++
	b := p.branch(rec.Envelope.BranchID)
	b.TailCursor = cursor
	parentID := parentIDFromRaw(rec.Raw)
	if changesModelContext {
		switch rec.Envelope.Type {
		case StoryEventTypePlayerInput, StoryEventTypeModelContextBatch, StoryEventTypeTurnAbandoned:
			b.HistoryRevision = rec.Envelope.ID
		case StoryEventTypeTurn:
			b.HistoryRevision = rec.Envelope.ID
			if parentID != b.Head {
				b.HistoryEpoch = rec.Envelope.ID
			}
		case StoryEventTypeTurnPresentationRevised, StoryEventTypeTurnBackgroundRevised, StoryEventTypeStateDelta, StoryEventTypeTurnInterrupted, StoryEventTypeTurnStateRevised, StoryEventTypeStoryConfigUpdated, StoryEventTypeBranchPlanRevised:
		case StoryEventTypeBranch, StoryEventTypeBranchHeadMoved, StoryEventTypeTurnVersionSelected, StoryEventTypeTurnNarrativeRevised:
			b.HistoryEpoch, b.HistoryRevision = rec.Envelope.ID, rec.Envelope.ID
		default:
			return fmt.Errorf("canonical history does not handle model context event %q", rec.Envelope.Type)
		}
	}
	switch rec.Envelope.Type {
	case StoryEventTypeExtensionRecord:
		ev, err := decodeRaw[extensionRecordEvent](rec.Raw)
		if err != nil {
			return err
		}
		if err := validateExtensionRecord(ev.ExtensionRecord); err != nil {
			return err
		}
		if p.ExtensionRecords == nil {
			p.ExtensionRecords = map[string]conversationjournal.Cursor{}
		}
		p.ExtensionRecords[extensionRecordKey(ev.BranchID, ev.ExtensionRecord)] = cursor
	case StoryEventTypeTurn:
		turn, err := decodeRaw[TurnEvent](rec.Raw)
		if err != nil {
			return err
		}
		delete(p.TurnDrafts, turnDraftKey(turn.BranchID, DomainCommitIdentity{CommandID: turn.AgentCommandID, OperationID: turn.AgentOperationID, Cycle: turn.AgentCycle}))
		b.consumePlayerInputs(turn.PlayerInputID, turn.ConsumedPlayerInputIDs)
		if b.PendingInterruption != nil && !b.hasPendingPlayerInput(b.PendingInterruption.PlayerInputID) {
			b.PendingInterruption = nil
		}
		if p.TurnCount%storyTurnAnchorEvery == 0 {
			p.TurnAnchors = append(p.TurnAnchors, storyTurnAnchor{Before: p.TurnCount, Cursor: cursor})
		}
		p.TurnCount++
		if parentID == b.Head || (b.Head == "" && parentID == "") {
			if !b.StateNeedsRebuild {
				b.StateBeforeLatest, b.PlanBeforeLatest, b.State = cloneStoryState(b.State), cloneBranchPlan(b.Plan), cloneStoryState(b.State)
				applyTurnState(b.State, turn)
			} else {
				b.StateBeforeLatest, b.PlanBeforeLatest = nil, nil
			}
			b.Head, b.LatestTurnID, b.LatestTurnParentID = turn.ID, turn.ID, parentID
			b.Depth++
		} else if b.LatestTurnID != "" && parentID == p.turnParentID(b.LatestTurnID) {
			b.Head, b.LatestTurnID, b.LatestTurnParentID = turn.ID, turn.ID, parentID
			if b.StateBeforeLatest != nil && !b.StateNeedsRebuild {
				b.State, b.Plan = cloneStoryState(b.StateBeforeLatest), cloneBranchPlan(b.PlanBeforeLatest)
				applyTurnState(b.State, turn)
			} else {
				b.StateNeedsRebuild = true
			}
		}
		p.rememberCommit(cursor, StoryEventTypeTurn, turn.ID, turn.BranchID, turn.AgentCommandID, turn.AgentOperationID, turn.AgentCycle, turn.AgentCommitHash)
	case StoryEventTypeStateDelta:
		d, err := decodeRaw[StateDeltaEvent](rec.Raw)
		if err != nil {
			return err
		}
		if parentID == b.Head || rec.Envelope.ID == b.Head {
			applyStateDeltaToProjection(b.State, StateDelta{SchemaVersion: d.SchemaVersion, Ops: d.Ops, ActorOps: d.ActorOps})
			b.Head = rec.Envelope.ID
		}
	case StoryEventTypePlayerInput:
		ev, err := decodeRaw[PlayerInputAcceptedEvent](rec.Raw)
		if err != nil {
			return err
		}
		b.rememberPendingPlayerInput(ev.ID)
		p.rememberCommit(cursor, StoryEventTypePlayerInput, ev.ID, ev.BranchID, ev.AgentCommandID, ev.AgentOperationID, ev.AgentCycle, ev.AgentCommitHash)
	case StoryEventTypeTurnInterrupted:
		ev, err := decodeRaw[TurnInterruptedEvent](rec.Raw)
		if err != nil {
			return err
		}
		b.PendingInterruption = &ev
	case StoryEventTypeTurnAbandoned:
		ev, err := decodeRaw[TurnAbandonedEvent](rec.Raw)
		if err != nil {
			return err
		}
		b.consumePlayerInputs(ev.PlayerInputID, nil)
		delete(p.TurnDrafts, turnDraftKey(ev.BranchID, DomainCommitIdentity{CommandID: ev.AgentCommandID, OperationID: ev.AgentOperationID, Cycle: ev.AgentCycle}))
		if b.PendingInterruption != nil && b.PendingInterruption.PlayerInputID == ev.PlayerInputID {
			b.PendingInterruption = nil
		}
	case StoryEventTypeModelContextBatch:
		ev, err := decodeRaw[ModelContextBatchEvent](rec.Raw)
		if err != nil {
			return err
		}
		norm, err := normalizeModelContextBatchEvent(ev)
		if err != nil {
			return err
		}
		p.rememberCommit(cursor, StoryEventTypeModelContextBatch, norm.ID, norm.BranchID, norm.AgentCommandID, norm.AgentOperationID, norm.AgentCycle, "")
	case StoryEventTypeBranchPlanUpdated, StoryEventTypeBranchPlanRevised:
		ev, err := decodeRaw[BranchPlanUpdatedEvent](rec.Raw)
		if err != nil {
			return err
		}
		if rec.Envelope.Type == StoryEventTypeBranchPlanUpdated && ev.TurnID == b.LatestTurnID && ev.ParentID == ev.TurnID {
			b.Plan = &BranchPlan{Markdown: ev.Markdown, UpdatedTurnID: ev.TurnID, UpdatedAt: ev.Ts, Revision: ev.ID}
		} else if rec.Envelope.Type == StoryEventTypeBranchPlanRevised && ev.TurnID == b.LatestTurnID && ev.ParentID == b.Head {
			b.Plan, b.Head = &BranchPlan{Markdown: ev.Markdown, UpdatedTurnID: ev.TurnID, UpdatedAt: ev.Ts, Revision: ev.ID}, ev.ID
		}
	case StoryEventTypeTurnStateRevised:
		rev, err := decodeRaw[TurnStateRevisedEvent](rec.Raw)
		if err != nil {
			return err
		}
		if rev.TurnID == b.LatestTurnID && (rev.ClearStateDelta || rev.StateDelta != nil) {
			if b.StateBeforeLatest != nil && !b.StateNeedsRebuild {
				b.State = cloneStoryState(b.StateBeforeLatest)
				if !rev.ClearStateDelta && rev.StateDelta != nil {
					applyStateDeltaToProjection(b.State, *rev.StateDelta)
				}
			} else {
				b.StateNeedsRebuild = true
			}
		}
	case StoryEventTypeBranch:
		ev, err := decodeRaw[BranchEvent](rec.Raw)
		if err != nil {
			return err
		}
		b.Head, b.LatestTurnID, b.LatestTurnParentID, b.Depth, b.ContextRevision = ev.ParentID, ev.LatestTurnID, p.turnParentID(ev.LatestTurnID), ev.Depth, uint64(ev.Depth)
		if ev.StateCheckpoint != nil {
			b.State, b.StateNeedsRebuild = cloneStoryState(ev.StateCheckpoint), false
		} else {
			b.StateNeedsRebuild = true
		}
		if ev.ParentStateCheckpoint != nil {
			b.StateBeforeLatest = cloneStoryState(ev.ParentStateCheckpoint)
		} else {
			b.StateBeforeLatest = nil
		}
		b.Plan, b.PlanBeforeLatest = cloneBranchPlan(ev.PlanCheckpoint), cloneBranchPlan(ev.ParentPlanCheckpoint)
	case StoryEventTypeBranchHeadMoved:
		ev, err := decodeRaw[BranchHeadMovedEvent](rec.Raw)
		if err != nil {
			return err
		}
		b.Head, b.LatestTurnID, b.LatestTurnParentID, b.Depth = ev.NextHead, ev.NextLatestTurnID, p.turnParentID(ev.NextLatestTurnID), ev.NextDepth
		b.State, b.Plan, b.StateNeedsRebuild = cloneStoryState(ev.StateCheckpoint), cloneBranchPlan(ev.PlanCheckpoint), false
		if ev.ParentStateCheckpoint != nil {
			b.StateBeforeLatest = cloneStoryState(ev.ParentStateCheckpoint)
		} else {
			b.StateBeforeLatest = nil
		}
		b.PlanBeforeLatest = cloneBranchPlan(ev.ParentPlanCheckpoint)
	case StoryEventTypeTurnVersionSelected:
		ev, err := decodeRaw[TurnVersionSelectionEvent](rec.Raw)
		if err != nil {
			return err
		}
		pid := p.turnParentID(ev.CurrentTurnID)
		samePos := b.LatestTurnID == ev.ReplacedTurnID && b.LatestTurnParentID == pid
		if ev.ParentState != nil {
			b.StateBeforeLatest, b.PlanBeforeLatest, b.Depth = cloneStoryState(ev.ParentState), cloneBranchPlan(ev.ParentPlan), ev.CurrentDepth
		} else if !samePos {
			b.StateBeforeLatest, b.PlanBeforeLatest, b.Depth = nil, nil, ev.CurrentDepth
		}
		b.Head, b.LatestTurnID, b.LatestTurnParentID = ev.ProjectedHeadID, ev.CurrentTurnID, pid
		if ev.CurrentState != nil {
			b.State, b.StateNeedsRebuild = cloneStoryState(ev.CurrentState), false
		} else {
			b.StateNeedsRebuild = true
		}
		b.Plan = cloneBranchPlan(ev.CurrentPlan)
	case StoryEventTypeTurnDraft:
		ev, err := decodeRaw[TurnDraftEvent](rec.Raw)
		if err != nil {
			return err
		}
		p.TurnDrafts[turnDraftKey(ev.BranchID, ev.Draft.Identity)] = storyDraftLocator{ID: ev.ID, Cursor: cursor}
	case StoryEventTypeModelContextProviderContinuation, StoryEventTypeHotChoices,
		StoryEventTypeTurnPresentationRevised, StoryEventTypeTurnBackgroundRevised, StoryEventTypeTurnNarrativeRevised, StoryEventTypeTurnDisplayAppended,
		StoryEventTypeStoryConfigUpdated, StoryEventTypeBranchSwitched, StoryEventTypeBranchArchived:
	default:
		return fmt.Errorf("story projection does not handle persisted event type %q", rec.Envelope.Type)
	}
	if changesModelContext && rec.Envelope.Type != StoryEventTypeBranch {
		b.ContextRevision++
	}
	return nil
}

func (b *storyBranchProjection) rememberPendingPlayerInput(id string) {
	if id = strings.TrimSpace(id); id != "" && !b.hasPendingPlayerInput(id) {
		b.PendingPlayerInputIDs = append(b.PendingPlayerInputIDs, id)
	}
}

func (b *storyBranchProjection) hasPendingPlayerInput(id string) bool {
	return b != nil && slices.Contains(b.PendingPlayerInputIDs, strings.TrimSpace(id))
}

func (b *storyBranchProjection) consumePlayerInputs(currentID string, consumedIDs []string) {
	if b == nil || len(b.PendingPlayerInputIDs) == 0 {
		return
	}
	consumed := toStringSet(append([]string{currentID}, consumedIDs...))
	if len(consumed) == 0 {
		return
	}
	b.PendingPlayerInputIDs = slices.DeleteFunc(b.PendingPlayerInputIDs, func(id string) bool { return consumed[id] })
	if len(b.PendingPlayerInputIDs) == 0 {
		b.PendingPlayerInputIDs = nil
	}
}

func (p *storyJournalProjection) turnParentID(turnID string) string {
	turnID = strings.TrimSpace(turnID)
	if turnID == "" {
		return ""
	}
	return strings.TrimSpace(p.ModelNodes[turnID].Parent)
}

func (p *storyJournalProjection) nearestTurnAncestor(eventID string) string {
	seen := map[string]bool{}
	for id := strings.TrimSpace(eventID); id != "" && !seen[id]; {
		seen[id] = true
		node, ok := p.ModelNodes[id]
		if !ok {
			return ""
		}
		if node.TurnAt != "" {
			return id
		}
		id = node.Parent
	}
	return ""
}

func (p *storyJournalProjection) branch(branchID string) *storyBranchProjection {
	branchID = strings.TrimSpace(branchID)
	b := p.Branches[branchID]
	if b == nil {
		b = &storyBranchProjection{State: initialStoryState()}
		p.Branches[branchID] = b
	}
	if b.State == nil {
		b.State = initialStoryState()
	}
	return b
}

func (p *storyJournalProjection) rememberCursor(cursor conversationjournal.Cursor) {
	if cursor == 0 || cursor == p.lastCursor {
		return
	}
	p.lastCursor = cursor
	p.RecentCursors = append(p.RecentCursors, cursor)
	if ov := len(p.RecentCursors) - storyRecentTransactionLimit; ov > 0 {
		p.RecentCursors = append([]conversationjournal.Cursor(nil), p.RecentCursors[ov:]...)
	}
}

func (p *storyJournalProjection) rememberCommit(cursor conversationjournal.Cursor, eventType, eventID, branchID, commandID, operationID string, cycle int, hash string) {
	if strings.TrimSpace(commandID) == "" {
		return
	}
	p.RecentCommits = append(p.RecentCommits, storyCommitLocator{
		CommandID: strings.TrimSpace(commandID), OperationID: strings.TrimSpace(operationID), Cycle: cycle,
		BranchID: branchID, Hash: strings.TrimSpace(hash), EventID: eventID, EventType: eventType, Cursor: cursor,
	})
	if ov := len(p.RecentCommits) - storyRecentCommitLimit; ov > 0 {
		p.RecentCommits = append([]storyCommitLocator(nil), p.RecentCommits[ov:]...)
	}
}

func (p *storyJournalProjection) indexModelEvent(cursor conversationjournal.Cursor, rec StoryEventRecord) error {
	if p.ModelNodes == nil {
		p.ModelNodes = map[string]storyModelNode{}
	}
	node := p.ModelNodes[rec.Envelope.ID]
	node.Parent, node.Cursor = parentIDFromRaw(rec.Raw), cursor
	policy := toolresult.ContextPolicy{Enabled: true}
	switch rec.Envelope.Type {
	case StoryEventTypeTurn:
		turn, err := decodeRaw[TurnEvent](rec.Raw)
		if err != nil {
			return err
		}
		resolved, err := normalizeResolvedPlayerInputContexts(turn.ResolvedPlayerInputContexts, turn.BranchID, turn.PlayerInputID, turn.ConsumedPlayerInputIDs)
		if err != nil {
			return err
		}
		node.Count, node.TurnAt = len(ModelTurnMessages(modelTurnFromEvent(turn), policy)), turn.Ts
		for _, rc := range resolved {
			msgs := PlayerInputContextMessages(rc.ModelContextBatches, agentschema.UserMessageWithAttachments(rc.Input.Text, rc.Input.Attachments))
			node.Resolved = append(node.Resolved, storyResolvedModelSpan{Boundary: rc.Input.AcceptedTurnCount, Count: len(toolresult.ApplyContextPolicy(msgs, policy))})
		}
	case StoryEventTypeTurnNarrativeRevised:
		rev, err := decodeRaw[TurnNarrativeRevisedEvent](rec.Raw)
		if err != nil {
			return err
		}
		owner := p.ModelNodes[rev.TurnID]
		if owner.Narratives == nil {
			owner.Narratives = map[string]conversationjournal.Cursor{}
		}
		owner.Narratives[rec.Envelope.BranchID] = cursor
		p.ModelNodes[rev.TurnID] = owner
	case StoryEventTypeModelContextProviderContinuation:
		cont, err := decodeRaw[modelContextProviderContinuationEvent](rec.Raw)
		if err != nil {
			return err
		}
		owner := p.ModelNodes[cont.OwnerID]
		if len(owner.Continuations) == 0 || owner.Continuations[len(owner.Continuations)-1] != cursor {
			owner.Continuations = append(owner.Continuations, cursor)
		}
		p.ModelNodes[cont.OwnerID] = owner
	}
	p.ModelNodes[rec.Envelope.ID] = node
	return nil
}

func modelTurnFromEvent(turn TurnEvent) StoryModelTurn {
	return StoryModelTurn{
		ID: turn.ID, BranchID: turn.BranchID, PlayerInputID: turn.PlayerInputID, Ts: turn.Ts,
		User: turn.User, Attachments: turn.Attachments, Narrative: turn.Narrative,
		NarrativeRevised:            strings.TrimSpace(turn.NarrativeRevision) != "",
		ResolvedPlayerInputContexts: turn.ResolvedPlayerInputContexts, ModelContextMessages: turn.ModelContextMessages,
	}
}

type storyModelBlock struct {
	turnID          string
	resolved, count int
	messages        []*agentschema.Message
}

func (s *Store) ReadCanonicalWindow(ctx context.Context, storyID string, snapshot Snapshot, count int, archive *agenthistory.HistoryArchive) ([]*agentschema.Message, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if archive != nil {
		if archive.From < 0 || archive.To <= archive.From || archive.To > count {
			return nil, fmt.Errorf("%w: invalid Game archive", agentcanonical.ErrInvalidCanonicalMessages)
		}
		for prev, i := archive.From-1, 0; i < len(archive.Retained); i++ {
			if archive.Retained[i] <= prev || archive.Retained[i] >= archive.To {
				return nil, fmt.Errorf("%w: invalid retained Game coordinate", agentcanonical.ErrInvalidCanonicalMessages)
			}
			prev = archive.Retained[i]
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	release, err := s.acquireStoryReadLeaseLocked(storyID)
	if err != nil {
		return nil, err
	}
	defer release()
	handle, err := s.refreshStoryJournalLocked(storyID, false)
	if err != nil {
		return nil, err
	}
	branch := handle.projection.Branches[snapshot.BranchID]
	if branch == nil || snapshot.TurnCount > branch.Depth {
		return nil, fmt.Errorf("%w: Game branch changed", agentcanonical.ErrInvalidCanonicalMessages)
	}
	if snapshot.TurnCount == branch.Depth && snapshot.ContextRevision != branch.ContextRevision {
		return nil, fmt.Errorf("%w: Game context revision changed", ErrStoryContextRevisionConflict)
	}
	var path []string
	seen := map[string]bool{}
	for id := branch.Head; id != ""; {
		node, found := handle.projection.ModelNodes[id]
		if !found || seen[id] {
			return nil, fmt.Errorf("%w: Game ancestry is incomplete at %s", agentcanonical.ErrInvalidCanonicalMessages, id)
		}
		seen[id] = true
		if node.Count > 0 {
			path = append(path, id)
		}
		id = node.Parent
	}
	slices.Reverse(path)
	if len(path) != branch.Depth {
		return nil, fmt.Errorf("%w: Game ancestry depth changed", agentcanonical.ErrInvalidCanonicalMessages)
	}
	path = path[:snapshot.TurnCount]
	resolvedAt, pendingAt := map[int][]storyModelBlock{}, map[int][]storyModelBlock{}
	for owner, id := range path {
		for idx, r := range handle.projection.ModelNodes[id].Resolved {
			b := r.Boundary
			if b == owner+1 {
				b = owner
			}
			if b < 0 || b > owner {
				return nil, fmt.Errorf("%w: invalid resolved Game input boundary", agentcanonical.ErrInvalidCanonicalMessages)
			}
			resolvedAt[b] = append(resolvedAt[b], storyModelBlock{turnID: id, resolved: idx, count: r.Count})
		}
	}
	policy, batches := toolresult.ContextPolicy{Enabled: true}, map[string][]ModelContextBatchEvent{}
	for _, b := range snapshot.PendingModelContextBatches {
		batches[b.PlayerInputID] = append(batches[b.PlayerInputID], b)
	}
	for _, in := range snapshot.PendingPlayerInputs {
		if in.AcceptedTurnCount < 0 || in.AcceptedTurnCount > branch.Depth {
			return nil, fmt.Errorf("%w: invalid pending Game input boundary", agentcanonical.ErrInvalidCanonicalMessages)
		}
		msgs := toolresult.ApplyContextPolicy(PlayerInputContextMessages(batches[in.ID], agentschema.UserMessageWithAttachments(in.Text, in.Attachments)), policy)
		pendingAt[in.AcceptedTurnCount] = append(pendingAt[in.AcceptedTurnCount], storyModelBlock{count: len(msgs), messages: msgs})
	}
	var blocks []storyModelBlock
	actual := 0
	for b := 0; b <= len(path); b++ {
		blocks = append(blocks, resolvedAt[b]...)
		blocks = append(blocks, pendingAt[b]...)
		if b < len(path) {
			blocks = append(blocks, storyModelBlock{turnID: path[b], resolved: -1, count: handle.projection.ModelNodes[path[b]].Count})
		}
	}
	for _, blk := range blocks {
		actual += blk.count
	}
	if actual != count {
		return nil, fmt.Errorf("%w: aligned Game message count changed (%d != %d)", agentcanonical.ErrInvalidCanonicalMessages, actual, count)
	}
	loaded, stats := map[string]StoryModelTurn{}, StoryJournalReplayStats{}
	// Collect all needed turn IDs up front and batch their journal reads into
	// merged ReadRange spans so restoring an N-turn story avoids N separate
	// flocks, file opens, and sparse-anchor scans.
	neededTurnIDs := make([]string, 0, len(blocks))
	neededSeen := make(map[string]bool, len(blocks))
	{
		ord := 0
		for _, blk := range blocks {
			end := ord + blk.count
			sel := archive == nil || ord < archive.From || end > archive.To
			if !sel {
				idx := sort.SearchInts(archive.Retained, ord)
				sel = idx < len(archive.Retained) && archive.Retained[idx] < end
			}
			if sel && blk.turnID != "" && !neededSeen[blk.turnID] {
				neededSeen[blk.turnID] = true
				neededTurnIDs = append(neededTurnIDs, blk.turnID)
			}
			ord = end
		}
	}
	if len(neededTurnIDs) > 0 {
		loaded, err = readIndexedModelTurnsBatch(ctx, handle, neededTurnIDs, snapshot.BranchID, branch.TailCursor, &stats)
		if err != nil {
			return nil, err
		}
	}
	var result []*agentschema.Message
	ordinal := 0
	for _, blk := range blocks {
		end := ordinal + blk.count
		sel := archive == nil || ordinal < archive.From || end > archive.To
		if !sel {
			idx := sort.SearchInts(archive.Retained, ordinal)
			sel = idx < len(archive.Retained) && archive.Retained[idx] < end
		}
		if sel {
			msgs := blk.messages
			if blk.turnID != "" {
				turn, found := loaded[blk.turnID]
				if !found {
					if turn, err = readIndexedModelTurn(ctx, handle, blk.turnID, snapshot.BranchID, branch.TailCursor, &stats); err != nil {
						return nil, err
					}
					loaded[blk.turnID] = turn
				}
				if blk.resolved < 0 {
					msgs = ModelTurnMessages(turn, policy)
				} else {
					r := turn.ResolvedPlayerInputContexts[blk.resolved]
					msgs = toolresult.ApplyContextPolicy(PlayerInputContextMessages(r.ModelContextBatches, agentschema.UserMessageWithAttachments(r.Input.Text, r.Input.Attachments)), policy)
				}
			}
			if len(msgs) != blk.count {
				return nil, fmt.Errorf("%w: Game model block changed", agentcanonical.ErrInvalidCanonicalMessages)
			}
			for i, msg := range agentcanonical.CanonicalContextStateOrder(msgs) {
				if archive.Contains(ordinal + i) {
					result = append(result, msg)
				}
			}
		}
		ordinal = end
	}
	s.rememberStoryReplayStats(storyID, stats)
	return result, nil
}

func readIndexedModelTurnsBatch(ctx context.Context, handle *storyJournalHandle, ids []string, branchID string, through conversationjournal.Cursor, stats *StoryJournalReplayStats) (map[string]StoryModelTurn, error) {
	idSet := make(map[string]bool, len(ids))
	allCursors := make([]conversationjournal.Cursor, 0, len(ids)*2)
	for _, id := range ids {
		idSet[id] = true
		node := handle.projection.ModelNodes[id]
		if node.Cursor > 0 && node.Cursor <= through {
			allCursors = append(allCursors, node.Cursor)
		}
		for _, c := range node.Continuations {
			if c > 0 && c <= through {
				allCursors = append(allCursors, c)
			}
		}
		if c := node.Narratives[branchID]; c > 0 && c <= through {
			allCursors = append(allCursors, c)
		}
	}
	slices.Sort(allCursors)
	allCursors = slices.Compact(allCursors)

	// Merge nearby cursors (gap <= 32) into contiguous ReadRange spans.
	type cursorSpan struct{ first, last conversationjournal.Cursor }
	var spans []cursorSpan
	for _, c := range allCursors {
		if len(spans) > 0 && c-spans[len(spans)-1].last <= 32 {
			spans[len(spans)-1].last = c
		} else {
			spans = append(spans, cursorSpan{first: c, last: c})
		}
	}
	cursorSet := make(map[conversationjournal.Cursor]bool, len(allCursors))
	for _, c := range allCursors {
		cursorSet[c] = true
	}

	linesByID := make(map[string][]StoryEventRecord, len(ids))
	for _, span := range spans {
		recs, err := handle.journal.ReadRange(ctx, conversationjournal.Range{After: span.first - 1, Through: span.last})
		if err != nil {
			return nil, err
		}
		stats.BytesRead += handle.journal.ReplayStats().LastRangeBytesRead
		stats.RecordsRead += int64(len(recs))
		located, err := decodeLocatedStoryRecords(recs)
		if err != nil {
			return nil, err
		}
		for _, item := range located {
			if !cursorSet[item.cursor] {
				continue
			}
			rec := item.record
			if idSet[rec.Envelope.ID] {
				linesByID[rec.Envelope.ID] = append(linesByID[rec.Envelope.ID], rec)
			}
			if rec.Envelope.BranchID == branchID && rec.Envelope.Type == StoryEventTypeTurnNarrativeRevised {
				if targetID := storyRevisionTurnID(rec); idSet[targetID] && targetID != rec.Envelope.ID {
					linesByID[targetID] = append(linesByID[targetID], rec)
				}
			}
			if rec.Envelope.Type == StoryEventTypeModelContextProviderContinuation {
				ev, err := decodeRaw[modelContextProviderContinuationEvent](rec.Raw)
				if err != nil {
					return nil, err
				}
				if idSet[ev.OwnerID] && ev.OwnerID != rec.Envelope.ID {
					linesByID[ev.OwnerID] = append(linesByID[ev.OwnerID], rec)
				}
			}
		}
	}

	turns := make(map[string]StoryModelTurn, len(ids))
	for _, id := range ids {
		turn, err := decodeIndexedModelTurnLines(linesByID[id], id)
		if err != nil {
			return nil, err
		}
		turns[id] = turn
	}
	return turns, nil
}

func decodeIndexedModelTurnLines(lines []StoryEventRecord, id string) (StoryModelTurn, error) {
	lines, err := projectStoryEventOverlays(lines)
	if err != nil {
		return StoryModelTurn{}, err
	}
	conts, err := modelContextProviderContinuationsByOwner(lines)
	if err != nil {
		return StoryModelTurn{}, err
	}
	for _, rec := range lines {
		if rec.Envelope.ID != id || rec.Envelope.Type != StoryEventTypeTurn {
			continue
		}
		turn, err := decodeRaw[TurnEvent](rec.Raw)
		if err != nil {
			return StoryModelTurn{}, err
		}
		if turn.ModelContextMessages, err = hydrateModelContextProviderContinuations(turn.ModelContextMessages, id, conts); err != nil {
			return StoryModelTurn{}, err
		}
		if turn.ResolvedPlayerInputContexts, err = normalizeResolvedPlayerInputContexts(turn.ResolvedPlayerInputContexts, turn.BranchID, turn.PlayerInputID, turn.ConsumedPlayerInputIDs); err != nil {
			return StoryModelTurn{}, err
		}
		return modelTurnFromEvent(turn), nil
	}
	return StoryModelTurn{}, fmt.Errorf("%w: Game turn %s is missing", agentcanonical.ErrInvalidCanonicalMessages, id)
}

func readIndexedModelTurn(ctx context.Context, handle *storyJournalHandle, id, branchID string, through conversationjournal.Cursor, stats *StoryJournalReplayStats) (StoryModelTurn, error) {
	node := handle.projection.ModelNodes[id]
	cursors := append([]conversationjournal.Cursor{node.Cursor}, node.Continuations...)
	if c := node.Narratives[branchID]; c != 0 && c <= through {
		cursors = append(cursors, c)
	}
	slices.Sort(cursors)
	var lines []StoryEventRecord
	for i, c := range cursors {
		if c > through || (i > 0 && c == cursors[i-1]) {
			continue
		}
		recs, err := handle.journal.ReadRange(ctx, conversationjournal.Range{After: c - 1, Through: c})
		if err != nil {
			return StoryModelTurn{}, err
		}
		stats.BytesRead += handle.journal.ReplayStats().LastRangeBytesRead
		stats.RecordsRead += int64(len(recs))
		located, err := decodeLocatedStoryRecords(recs)
		if err != nil {
			return StoryModelTurn{}, err
		}
		for _, item := range located {
			rec := item.record
			if rec.Envelope.ID != id && rec.Envelope.BranchID != branchID {
				continue
			}
			inc := rec.Envelope.ID == id || (rec.Envelope.Type == StoryEventTypeTurnNarrativeRevised && storyRevisionTurnID(rec) == id)
			if rec.Envelope.Type == StoryEventTypeModelContextProviderContinuation {
				ev, err := decodeRaw[modelContextProviderContinuationEvent](rec.Raw)
				if err != nil {
					return StoryModelTurn{}, err
				}
				inc = ev.OwnerID == id
			}
			if inc {
				lines = append(lines, rec)
			}
		}
	}
	lines, err := projectStoryEventOverlays(lines)
	if err != nil {
		return StoryModelTurn{}, err
	}
	conts, err := modelContextProviderContinuationsByOwner(lines)
	if err != nil {
		return StoryModelTurn{}, err
	}
	for _, rec := range lines {
		if rec.Envelope.ID != id || rec.Envelope.Type != StoryEventTypeTurn {
			continue
		}
		turn, err := decodeRaw[TurnEvent](rec.Raw)
		if err != nil {
			return StoryModelTurn{}, err
		}
		if turn.ModelContextMessages, err = hydrateModelContextProviderContinuations(turn.ModelContextMessages, id, conts); err != nil {
			return StoryModelTurn{}, err
		}
		if turn.ResolvedPlayerInputContexts, err = normalizeResolvedPlayerInputContexts(turn.ResolvedPlayerInputContexts, turn.BranchID, turn.PlayerInputID, turn.ConsumedPlayerInputIDs); err != nil {
			return StoryModelTurn{}, err
		}
		return modelTurnFromEvent(turn), nil
	}
	return StoryModelTurn{}, fmt.Errorf("%w: Game turn %s is missing", agentcanonical.ErrInvalidCanonicalMessages, id)
}

// projectStoryEventOverlays applies append-only side revisions to immutable
// base turns in memory without mutating canonical raw maps.
func projectStoryEventOverlays(lines []StoryEventRecord) ([]StoryEventRecord, error) {
	projected, turnIndex := make([]StoryEventRecord, len(lines)), make(map[string]int)
	for i, record := range lines {
		projected[i] = StoryEventRecord{Envelope: record.Envelope, Raw: maps.Clone(record.Raw)}
		if record.Envelope.Type == StoryEventTypeTurn {
			turnIndex[record.Envelope.ID] = i
		}
	}
	decodedTurns := map[int]*TurnEvent{}
	mutateTurn := func(targetID, kind string, apply func(*TurnEvent)) error {
		idx, ok := turnIndex[strings.TrimSpace(targetID)]
		if !ok {
			return fmt.Errorf("%s revision target turn does not exist: %s", kind, strings.TrimSpace(targetID))
		}
		turn, loaded := decodedTurns[idx]
		if !loaded {
			t, err := decodeRaw[TurnEvent](projected[idx].Raw)
			if err != nil {
				return err
			}
			turn, decodedTurns[idx] = &t, &t
		}
		apply(turn)
		return nil
	}
	for _, record := range lines {
		var err error
		switch record.Envelope.Type {
		case StoryEventTypeTurnPresentationRevised:
			var rev TurnPresentationRevisedEvent
			if rev, err = decodeRaw[TurnPresentationRevisedEvent](record.Raw); err == nil {
				err = mutateTurn(rev.TurnID, "presentation", func(t *TurnEvent) {
					if t.TurnResult == nil {
						t.TurnResult = &TurnResult{}
					}
					t.TurnResult.Presentation = rev.Presentation.Clone()
				})
			}
		case StoryEventTypeTurnBackgroundRevised:
			var rev TurnBackgroundRevisedEvent
			if rev, err = decodeRaw[TurnBackgroundRevisedEvent](record.Raw); err == nil {
				err = mutateTurn(rev.TurnID, "background", func(t *TurnEvent) {
					if t.TurnResult == nil {
						t.TurnResult = &TurnResult{}
					}
					if t.TurnResult.Presentation == nil {
						t.TurnResult.Presentation = &TurnPresentation{}
					}
					t.TurnResult.Presentation.Background = rev.Background
				})
			}
		case StoryEventTypeTurnNarrativeRevised:
			var rev TurnNarrativeRevisedEvent
			if rev, err = decodeRaw[TurnNarrativeRevisedEvent](record.Raw); err == nil {
				err = mutateTurn(rev.TurnID, "narrative", func(t *TurnEvent) {
					t.Narrative, t.NarrativeRevision = rev.Narrative, rev.ID
					if t.TerminalOutcome != nil && t.TerminalOutcome.Terminal && t.TerminalOutcome.CausedByTurnID == t.ID {
						o := *t.TerminalOutcome
						o.FinalNarrativeSummary = trimBytes(rev.Narrative, maxInteractiveTextBytes)
						t.TerminalOutcome = &o
					}
				})
			}
		case StoryEventTypeTurnDisplayAppended:
			var rev TurnDisplayAppendedEvent
			if rev, err = decodeRaw[TurnDisplayAppendedEvent](record.Raw); err == nil {
				err = mutateTurn(rev.TurnID, "display", func(t *TurnEvent) {
					t.DisplayEvents = appendDisplayEvent(t.DisplayEvents, rev.Display)
				})
			}
		case StoryEventTypeTurnStateRevised:
			var rev TurnStateRevisedEvent
			if rev, err = decodeRaw[TurnStateRevisedEvent](record.Raw); err == nil {
				err = mutateTurn(rev.TurnID, "state", func(t *TurnEvent) {
					if rev.ClearStateDelta {
						t.StateDelta = nil
					} else if rev.StateDelta != nil {
						v := *rev.StateDelta
						t.StateDelta = &v
					}
					t.StateStatus, t.StateError = rev.StateStatus, rev.StateError
					if rev.ClearRuleResolution {
						t.RuleResolution = nil
					} else if rev.RuleResolution != nil {
						t.RuleResolution = normalizeRuleResolutionPointer(rev.RuleResolution)
					}
					if rev.ClearTerminalOutcome {
						t.TerminalOutcome = nil
					} else if rev.TerminalOutcome != nil {
						t.TerminalOutcome = normalizeTerminalOutcomePointer(rev.TerminalOutcome)
					}
				})
			}
		}
		if err != nil {
			return nil, err
		}
	}
	for idx, turn := range decodedTurns {
		projected[idx].Raw = storyTurnRaw(*turn)
	}
	return projected, nil
}

func storyTurnRaw(turn TurnEvent) map[string]any {
	var raw map[string]any
	if data, err := json.Marshal(turn); err == nil && json.Unmarshal(data, &raw) == nil && raw != nil {
		return raw
	}
	return map[string]any{}
}

func latestLogicalTurnID(meta StoryMeta, lines []StoryEventRecord, branchID string) string {
	branch, ok := meta.Branches[branchID]
	if !ok {
		return ""
	}
	if projected, err := projectStoryEventOverlays(lines); err == nil {
		lines = projected
	}
	return nearestTurnAncestor(branch.Head, eventsByID(lines))
}

func requireLatestLogicalTurn(meta StoryMeta, lines []StoryEventRecord, branchID, turnID string) error {
	if latest := latestLogicalTurnID(meta, lines, branchID); latest == "" || strings.TrimSpace(turnID) != latest {
		return ErrHistoricalTurnRequiresBranch
	}
	return nil
}

type storyEventCheckpoint struct {
	SourceBranchID, LatestTurnID string
	Depth                        int
	State                        map[string]any
	Plan                         *BranchPlan
}

// ensureBranchStatesRebuiltLocked repairs any branch whose incremental replay
// lacked a cached pre-latest state checkpoint (e.g., legacy Branch/Rewind logs).
func (s *Store) ensureBranchStatesRebuiltLocked(handle *storyJournalHandle) error {
	if handle == nil || handle.projection == nil {
		return nil
	}
	for _, b := range handle.projection.Branches {
		if b == nil || !b.StateNeedsRebuild {
			continue
		}
		headCP, err := s.checkpointAtStoryEventLocked(handle, b.Head)
		if err != nil {
			return err
		}
		b.State, b.Plan = cloneStoryState(headCP.State), cloneBranchPlan(headCP.Plan)
		if b.LatestTurnID != "" {
			parentID := handle.projection.turnParentID(b.LatestTurnID)
			b.LatestTurnParentID = parentID
			parentCP, err := s.checkpointAtStoryEventLocked(handle, parentID)
			if err != nil {
				return err
			}
			b.StateBeforeLatest, b.PlanBeforeLatest = cloneStoryState(parentCP.State), cloneBranchPlan(parentCP.Plan)
		} else {
			b.LatestTurnParentID, b.StateBeforeLatest, b.PlanBeforeLatest = "", nil, nil
		}
		b.StateNeedsRebuild = false
	}
	return nil
}

// resolveTurnParentCheckpointLocked returns the canonical state, plan, and turn
// depth immediately before turnID (at parentID), using cached StateBeforeLatest
// only when present and matching the exact topology.
func (s *Store) resolveTurnParentCheckpointLocked(handle *storyJournalHandle, branchID, turnID, parentID string) (map[string]any, *BranchPlan, int, error) {
	if err := s.ensureBranchStatesRebuiltLocked(handle); err != nil {
		return nil, nil, 0, err
	}
	branchID, turnID, parentID = strings.TrimSpace(branchID), strings.TrimSpace(turnID), strings.TrimSpace(parentID)
	if proj := handle.projection.Branches[branchID]; proj != nil && proj.LatestTurnID == turnID && proj.LatestTurnParentID == parentID && proj.StateBeforeLatest != nil {
		return cloneStoryState(proj.StateBeforeLatest), cloneBranchPlan(proj.PlanBeforeLatest), max(proj.Depth-1, 0), nil
	}
	cp, err := s.checkpointAtStoryEventLocked(handle, parentID)
	if err != nil {
		return nil, nil, 0, err
	}
	return cloneStoryState(cp.State), cloneBranchPlan(cp.Plan), cp.Depth, nil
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
		seen := map[string]bool{}
		for id := strings.TrimSpace(handle.projection.Meta.Branches[bid].Head); id != "" && !seen[id]; {
			seen[id] = true
			node, ok := handle.projection.ModelNodes[id]
			if !ok {
				break
			}
			if id == turnID && node.TurnAt != "" {
				cp, err := s.checkpointAtStoryEventLocked(handle, turnID)
				if err != nil {
					return storyEventCheckpoint{}, err
				}
				if b := handle.projection.Branches[bid]; b != nil && b.LatestTurnID == turnID {
					cp.Plan = cloneBranchPlan(b.Plan)
				}
				return cp, nil
			}
			id = node.Parent
		}
	}
	return storyEventCheckpoint{}, fmt.Errorf("parent turn not found: %s", turnID)
}

type storyAncestorStateEntry struct {
	id     string
	isTurn bool
	delta  *StateDelta
}

type storyAncestorReducer struct {
	ancestors map[string]bool
	entries   []storyAncestorStateEntry
	revisions map[string]TurnStateRevisedEvent
}

func (r *storyAncestorReducer) observe(rec StoryEventRecord) error {
	switch rec.Envelope.Type {
	case StoryEventTypeTurnStateRevised:
		rev, err := decodeRaw[TurnStateRevisedEvent](rec.Raw)
		if err != nil {
			return err
		}
		if r.ancestors[rev.TurnID] {
			r.revisions[rev.TurnID] = rev
		}
	case StoryEventTypeStateDelta:
		if r.ancestors[rec.Envelope.ID] {
			d, err := decodeRaw[StateDeltaEvent](rec.Raw)
			if err != nil {
				return err
			}
			delta := StateDelta{SchemaVersion: d.SchemaVersion, Ops: d.Ops, ActorOps: d.ActorOps}
			r.entries = append(r.entries, storyAncestorStateEntry{id: rec.Envelope.ID, delta: &delta})
		}
	case StoryEventTypeTurn:
		if r.ancestors[rec.Envelope.ID] {
			t, err := decodeRaw[TurnEvent](map[string]any{"id": rec.Envelope.ID, "state_delta": rec.Raw["state_delta"]})
			if err != nil {
				return err
			}
			r.entries = append(r.entries, storyAncestorStateEntry{id: rec.Envelope.ID, isTurn: true, delta: t.StateDelta})
		}
	}
	return nil
}

func (r *storyAncestorReducer) state() map[string]any {
	state := initialStoryState()
	for _, e := range r.entries {
		delta := e.delta
		if e.isTurn {
			if rev, ok := r.revisions[e.id]; ok {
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
	return state
}

func reduceStoryAncestorsContextLocked(ctx context.Context, handle *storyJournalHandle, ancestorIDs map[string]bool, targetID string, includePlan bool) (map[string]any, *BranchPlan, string, error) {
	reducer, sourceBranchID := storyAncestorReducer{ancestors: ancestorIDs, revisions: map[string]TurnStateRevisedEvent{}}, ""
	var plan *BranchPlan
	err := scanStoryEventsContextLocked(ctx, handle, func(rec StoryEventRecord) error {
		if targetID != "" && rec.Envelope.ID == targetID {
			sourceBranchID = rec.Envelope.BranchID
		}
		if err := reducer.observe(rec); err != nil {
			return err
		}
		if includePlan && (rec.Envelope.Type == StoryEventTypeBranchPlanUpdated || rec.Envelope.Type == StoryEventTypeBranchPlanRevised) {
			ev, err := decodeRaw[BranchPlanUpdatedEvent](rec.Raw)
			if err != nil {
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
	return reducer.state(), plan, sourceBranchID, nil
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

func applyTurnState(state map[string]any, turn TurnEvent) {
	if turn.StateDelta != nil {
		applyStateDeltaToProjection(state, *turn.StateDelta)
	}
}

func applyStateDeltaToProjection(state map[string]any, delta StateDelta) {
	for _, op := range delta.Ops {
		applyStateOp(state, op)
	}
	for _, op := range delta.ActorOps {
		applyActorStateOp(state, op)
	}
}

func cloneStoryState(state map[string]any) map[string]any {
	if state != nil {
		if cloned, err := jsonClone(state); err == nil && cloned != nil {
			return cloned
		}
	}
	return initialStoryState()
}

func storyJournalGeneration(meta StoryMeta) string {
	return "story:" + strings.TrimSpace(meta.StoryID) + ":" + strings.TrimSpace(meta.CreatedAt)
}
