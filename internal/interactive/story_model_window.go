package interactive

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"denova/internal/agents/conversationjournal"
	"denova/internal/agents/toolresult"

	agenthistory "github.com/alfredxw/denova/agent/context/history"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
)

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

func (p *storyJournalProjection) indexModelEvent(cursor conversationjournal.Cursor, rec StoryEventRecord) error {
	if p.ModelNodes == nil {
		p.ModelNodes = map[string]storyModelNode{}
	}
	node := p.ModelNodes[rec.Envelope.ID]
	node.Parent, node.Cursor = parentIDFromRaw(rec.Raw), cursor
	policy := toolresult.ContextPolicy{Enabled: true}
	switch rec.Envelope.Type {
	case StoryEventTypeTurn:
		var turn TurnEvent
		if err := mapToStruct(rec.Raw, &turn); err != nil {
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
		var rev TurnNarrativeRevisedEvent
		if err := mapToStruct(rec.Raw, &rev); err != nil {
			return err
		}
		owner := p.ModelNodes[rev.TurnID]
		if owner.Narratives == nil {
			owner.Narratives = map[string]conversationjournal.Cursor{}
		}
		owner.Narratives[rec.Envelope.BranchID] = cursor
		p.ModelNodes[rev.TurnID] = owner
	case StoryEventTypeModelContextProviderContinuation:
		var cont modelContextProviderContinuationEvent
		if err := mapToStruct(rec.Raw, &cont); err != nil {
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
		NarrativeRevised: strings.TrimSpace(turn.NarrativeRevision) != "",
		ResolvedPlayerInputContexts: turn.ResolvedPlayerInputContexts, ModelContextMessages: turn.ModelContextMessages,
	}
}

type storyModelBlock struct {
	turnID   string
	resolved int
	count    int
	messages []*agentschema.Message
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
	for i, j := 0, len(path)-1; i < j; i, j = i+1, j-1 {
		path[i], path[j] = path[j], path[i]
	}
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
	policy := toolresult.ContextPolicy{Enabled: true}
	batches := map[string][]ModelContextBatchEvent{}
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

func readIndexedModelTurn(ctx context.Context, handle *storyJournalHandle, id, branchID string, through conversationjournal.Cursor, stats *StoryJournalReplayStats) (StoryModelTurn, error) {
	node := handle.projection.ModelNodes[id]
	cursors := append([]conversationjournal.Cursor{node.Cursor}, node.Continuations...)
	if c := node.Narratives[branchID]; c != 0 && c <= through {
		cursors = append(cursors, c)
	}
	sort.Slice(cursors, func(i, j int) bool { return cursors[i] < cursors[j] })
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
				var ev modelContextProviderContinuationEvent
				if err := mapToStruct(rec.Raw, &ev); err != nil {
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
		var turn TurnEvent
		if err := mapToStruct(rec.Raw, &turn); err != nil {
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
