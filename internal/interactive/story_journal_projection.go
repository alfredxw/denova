package interactive

import (
	"encoding/json"
	"fmt"
	"strings"

	"denova/internal/agents/conversationjournal"
	"denova/internal/agents/sessionjournal"
)

const (
	storyProjectionVersion      = 22
	storyRecentTransactionLimit = 200
	storyRecentCommitLimit      = 200
	storyTurnAnchorEvery        = 256
)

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

func (p *storyJournalProjection) Checkpoint() (json.RawMessage, error)        { return json.Marshal(p) }
func (p *storyJournalProjection) CurrentCheckpoint() (json.RawMessage, error) { return p.AgentSessions.CurrentCheckpoint() }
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
		if err := validateStoryMeta(meta); err != nil {
			return StoryMeta{}, nil, err
		}
		return meta, nil, nil
	case sessionjournal.RecordType:
		return StoryMeta{}, nil, nil
	}
	ev, err := decodeStoryEventRecord(payload)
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
		var ev extensionRecordEvent
		if err := mapToStruct(rec.Raw, &ev); err != nil {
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
		var turn TurnEvent
		if err := mapToStruct(rec.Raw, &turn); err != nil {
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
			b.StateBeforeLatest, b.PlanBeforeLatest = cloneStoryState(b.State), cloneBranchPlan(b.Plan)
			b.State = cloneStoryState(b.State)
			applyTurnState(b.State, turn)
			b.Head, b.LatestTurnID, b.LatestTurnParentID = turn.ID, turn.ID, parentID
			b.Depth++
		} else if parentID == b.LatestTurnParentID && b.LatestTurnID != "" {
			b.State, b.Plan = cloneStoryState(b.StateBeforeLatest), cloneBranchPlan(b.PlanBeforeLatest)
			applyTurnState(b.State, turn)
			b.Head, b.LatestTurnID = turn.ID, turn.ID
		}
		p.rememberCommit(cursor, StoryEventTypeTurn, turn.ID, turn.BranchID, turn.AgentCommandID, turn.AgentOperationID, turn.AgentCycle, turn.AgentCommitHash)
	case StoryEventTypeStateDelta:
		var d StateDeltaEvent
		if err := mapToStruct(rec.Raw, &d); err != nil {
			return err
		}
		if parentID == b.Head || rec.Envelope.ID == b.Head {
			applyStateDeltaToProjection(b.State, StateDelta{SchemaVersion: d.SchemaVersion, Ops: d.Ops, ActorOps: d.ActorOps})
			b.Head = rec.Envelope.ID
		}
	case StoryEventTypePlayerInput:
		var ev PlayerInputAcceptedEvent
		if err := mapToStruct(rec.Raw, &ev); err != nil {
			return err
		}
		b.rememberPendingPlayerInput(ev.ID)
		p.rememberCommit(cursor, StoryEventTypePlayerInput, ev.ID, ev.BranchID, ev.AgentCommandID, ev.AgentOperationID, ev.AgentCycle, ev.AgentCommitHash)
	case StoryEventTypeTurnInterrupted:
		var ev TurnInterruptedEvent
		if err := mapToStruct(rec.Raw, &ev); err != nil {
			return err
		}
		b.PendingInterruption = &ev
	case StoryEventTypeTurnAbandoned:
		var ev TurnAbandonedEvent
		if err := mapToStruct(rec.Raw, &ev); err != nil {
			return err
		}
		b.consumePlayerInputs(ev.PlayerInputID, nil)
		delete(p.TurnDrafts, turnDraftKey(ev.BranchID, DomainCommitIdentity{CommandID: ev.AgentCommandID, OperationID: ev.AgentOperationID, Cycle: ev.AgentCycle}))
		if b.PendingInterruption != nil && b.PendingInterruption.PlayerInputID == ev.PlayerInputID {
			b.PendingInterruption = nil
		}
	case StoryEventTypeModelContextBatch:
		var ev ModelContextBatchEvent
		if err := mapToStruct(rec.Raw, &ev); err != nil {
			return err
		}
		norm, err := normalizeModelContextBatchEvent(ev)
		if err != nil {
			return err
		}
		p.rememberCommit(cursor, StoryEventTypeModelContextBatch, norm.ID, norm.BranchID, norm.AgentCommandID, norm.AgentOperationID, norm.AgentCycle, "")
	case StoryEventTypeBranchPlanUpdated, StoryEventTypeBranchPlanRevised:
		var ev BranchPlanUpdatedEvent
		if err := mapToStruct(rec.Raw, &ev); err != nil {
			return err
		}
		if rec.Envelope.Type == StoryEventTypeBranchPlanUpdated && ev.TurnID == b.LatestTurnID && ev.ParentID == ev.TurnID {
			b.Plan = &BranchPlan{Markdown: ev.Markdown, UpdatedTurnID: ev.TurnID, UpdatedAt: ev.Ts, Revision: ev.ID}
		} else if rec.Envelope.Type == StoryEventTypeBranchPlanRevised && ev.TurnID == b.LatestTurnID && ev.ParentID == b.Head {
			b.Plan, b.Head = &BranchPlan{Markdown: ev.Markdown, UpdatedTurnID: ev.TurnID, UpdatedAt: ev.Ts, Revision: ev.ID}, ev.ID
		}
	case StoryEventTypeTurnStateRevised:
		var rev TurnStateRevisedEvent
		if err := mapToStruct(rec.Raw, &rev); err != nil {
			return err
		}
		if rev.TurnID == b.LatestTurnID && (rev.ClearStateDelta || rev.StateDelta != nil) {
			b.State = cloneStoryState(b.StateBeforeLatest)
			if !rev.ClearStateDelta && rev.StateDelta != nil {
				applyStateDeltaToProjection(b.State, *rev.StateDelta)
			}
		}
	case StoryEventTypeBranch:
		var ev BranchEvent
		if err := mapToStruct(rec.Raw, &ev); err != nil {
			return err
		}
		b.Head, b.LatestTurnID, b.Depth, b.ContextRevision = ev.ParentID, ev.LatestTurnID, ev.Depth, uint64(ev.Depth)
		if ev.StateCheckpoint != nil {
			b.State = cloneStoryState(ev.StateCheckpoint)
		}
		b.Plan, b.PlanBeforeLatest = cloneBranchPlan(ev.PlanCheckpoint), nil
	case StoryEventTypeBranchHeadMoved:
		var ev BranchHeadMovedEvent
		if err := mapToStruct(rec.Raw, &ev); err != nil {
			return err
		}
		b.Head, b.LatestTurnID, b.Depth = ev.NextHead, ev.NextLatestTurnID, ev.NextDepth
		b.State, b.StateBeforeLatest, b.Plan, b.PlanBeforeLatest = cloneStoryState(ev.StateCheckpoint), nil, cloneBranchPlan(ev.PlanCheckpoint), nil
	case StoryEventTypeTurnVersionSelected:
		var ev TurnVersionSelectionEvent
		if err := mapToStruct(rec.Raw, &ev); err != nil {
			return err
		}
		pid := p.ModelNodes[ev.CurrentTurnID].Parent
		samePos := b.LatestTurnID == ev.ReplacedTurnID && b.LatestTurnParentID == pid
		if ev.ParentState != nil {
			b.StateBeforeLatest, b.PlanBeforeLatest, b.Depth = cloneStoryState(ev.ParentState), cloneBranchPlan(ev.ParentPlan), ev.CurrentDepth
		} else if !samePos {
			b.StateBeforeLatest, b.PlanBeforeLatest, b.Depth = nil, nil, ev.CurrentDepth
		}
		b.Head, b.LatestTurnID, b.LatestTurnParentID = ev.ProjectedHeadID, ev.CurrentTurnID, pid
		if ev.CurrentState != nil {
			b.State = cloneStoryState(ev.CurrentState)
		}
		b.Plan = cloneBranchPlan(ev.CurrentPlan)
	case StoryEventTypeTurnDraft:
		var ev TurnDraftEvent
		if err := mapToStruct(rec.Raw, &ev); err != nil {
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
	if id = strings.TrimSpace(id); id == "" || b.hasPendingPlayerInput(id) {
		return
	}
	b.PendingPlayerInputIDs = append(b.PendingPlayerInputIDs, id)
}

func (b *storyBranchProjection) hasPendingPlayerInput(id string) bool {
	if b == nil {
		return false
	}
	id = strings.TrimSpace(id)
	for _, pendingID := range b.PendingPlayerInputIDs {
		if pendingID == id {
			return true
		}
	}
	return false
}

func (b *storyBranchProjection) consumePlayerInputs(currentID string, consumedIDs []string) {
	if b == nil || len(b.PendingPlayerInputIDs) == 0 {
		return
	}
	consumed := make(map[string]bool, len(consumedIDs)+1)
	if id := strings.TrimSpace(currentID); id != "" {
		consumed[id] = true
	}
	for _, id := range consumedIDs {
		if id = strings.TrimSpace(id); id != "" {
			consumed[id] = true
		}
	}
	if len(consumed) == 0 {
		return
	}
	pending := b.PendingPlayerInputIDs[:0]
	for _, id := range b.PendingPlayerInputIDs {
		if !consumed[id] {
			pending = append(pending, id)
		}
	}
	if len(pending) == 0 {
		b.PendingPlayerInputIDs = nil
		return
	}
	b.PendingPlayerInputIDs = pending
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
	if state == nil {
		return initialStoryState()
	}
	cloned, err := jsonClone(state)
	if err != nil || cloned == nil {
		return initialStoryState()
	}
	return cloned
}

func storyJournalGeneration(meta StoryMeta) string {
	return "story:" + strings.TrimSpace(meta.StoryID) + ":" + strings.TrimSpace(meta.CreatedAt)
}
