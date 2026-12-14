package interactive

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"denova/internal/agents/conversationjournal"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

const (
	defaultStoryHistoryPageTurns = 100
	maxStoryHistoryPageTurns     = 200
	storyHistoryScanTransactions = 128
	storyHistoryCursorVersion    = 1
	storyRecentCacheRecordLimit  = maxStoryHistoryPageTurns * 2
	storyDisplayPageTurns        = 10
)

type storyHistoryView uint8

const (
	storyHistoryModel storyHistoryView = iota
	storyHistoryDisplay
	storyHistoryExecution
)

type storyHistoryCursor struct {
	Version    int                        `json:"v"`
	Generation string                     `json:"generation"`
	BranchID   string                     `json:"branch_id"`
	Through    conversationjournal.Cursor `json:"through"`
	TargetID   string                     `json:"target_id"`
}

type locatedStoryRecord struct {
	record   StoryEventRecord
	cursor   conversationjournal.Cursor
	position int
}

type loadedStoryHistoryPage struct {
	page       StoryHistoryPage
	records    []StoryEventRecord
	meta       StoryMeta
	projection *storyBranchProjection
	pageHeadID string
	totalTurns int
	turnStart  int
	snapshot   Snapshot
}

type StoryExecutionDetails struct {
	TurnID        string         `json:"turn_id"`
	Thinking      string         `json:"thinking,omitempty"`
	DisplayEvents []DisplayEvent `json:"display_events,omitempty"`
}

type StoryModelHistoryQuery struct {
	BranchID  string
	StartTurn int
	EndTurn   int
}

type StoryModelTurn struct {
	ID                          string
	BranchID                    string
	PlayerInputID               string
	Ts                          string
	User                        string
	Attachments                 []agentschema.Attachment
	Narrative                   string
	NarrativeRevised            bool
	ResolvedPlayerInputContexts []ResolvedPlayerInputContext
	ModelContextMessages        []ModelContextMessage
}

type StoryModelHistory struct {
	StoryID    string
	BranchID   string
	StartTurn  int
	EndTurn    int
	TotalTurns int
	Turns      []StoryModelTurn
}

func (s *Store) ReadHistoryPage(storyID, branchID, beforeCursor string, limit int) (StoryHistoryPage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	loaded, err := s.readStoryHistoryPageLocked(storyID, branchID, beforeCursor, limit, true)
	return loaded.page, err
}

func (s *Store) DisplaySnapshot(storyID, branchID string) (Snapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, snapshot, err := s.storySnapshotForViewLocked(storyID, branchID, storyDisplayPageTurns, storyHistoryDisplay)
	if err != nil {
		return Snapshot{}, err
	}
	snapshot.TokenUsageEvents, err = s.readTokenUsageEventsLocked(storyID, snapshot.BranchID)
	return snapshot, err
}

func (s *Store) ReadDisplayHistoryPage(storyID, branchID, before string, limit int) (StoryHistoryPage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit <= 0 {
		limit = storyDisplayPageTurns
	}
	loaded, err := s.readStoryHistoryForViewLocked(storyID, branchID, before, limit, true, storyHistoryDisplay)
	return loaded.page, err
}

func (s *Store) ReadExecutionDetails(storyID, branchID, cursor string) (StoryExecutionDetails, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	locator, err := decodeStoryHistoryCursor(cursor)
	if err != nil {
		return StoryExecutionDetails{}, err
	}
	loaded, err := s.readStoryHistoryForViewLocked(storyID, branchID, cursor, 1, true, storyHistoryExecution)
	if err != nil {
		return StoryExecutionDetails{}, err
	}
	if len(loaded.page.Turns) != 1 || loaded.page.Turns[0].ID != locator.TargetID {
		return StoryExecutionDetails{}, fmt.Errorf("execution turn is missing from the story journal")
	}
	t := loaded.page.Turns[0]
	return StoryExecutionDetails{TurnID: t.ID, Thinking: t.Thinking, DisplayEvents: t.DisplayEvents}, nil
}

func (s *Store) ReadModelHistory(storyID string, query StoryModelHistoryQuery) (StoryModelHistory, error) {
	if s == nil {
		return StoryModelHistory{}, fmt.Errorf("interactive store is nil")
	}
	if storyID = strings.TrimSpace(storyID); storyID == "" {
		return StoryModelHistory{}, fmt.Errorf("story ID is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	handle, err := s.refreshStoryJournalLocked(storyID, true)
	if err != nil {
		return StoryModelHistory{}, err
	}
	branchID := strings.TrimSpace(query.BranchID)
	if branchID == "" {
		branchID = handle.projection.Meta.CurrentBranch
	}
	branch := handle.projection.Branches[branchID]
	if branch == nil {
		return StoryModelHistory{}, fmt.Errorf("branch does not exist: %s", branchID)
	}
	total := branch.Depth
	if query.StartTurn < 0 || query.EndTurn < query.StartTurn || query.EndTurn > total {
		return StoryModelHistory{}, fmt.Errorf("invalid model history range: start=%d end=%d total=%d", query.StartTurn, query.EndTurn, total)
	}
	res := StoryModelHistory{StoryID: storyID, BranchID: branchID, StartTurn: query.StartTurn, EndTurn: query.EndTurn, TotalTurns: total}
	if query.StartTurn == query.EndTurn {
		return res, nil
	}
	expectedHead, beforeCursor := branch.Head, ""
	pages := make([][]TurnEvent, 0, (total-query.StartTurn+maxStoryHistoryPageTurns-1)/maxStoryHistoryPageTurns)
	loadedCount, loadedStart := 0, total
	for loadedStart > query.StartTurn {
		page, err := s.readStoryHistoryPageLocked(storyID, branchID, beforeCursor, maxStoryHistoryPageTurns, true)
		if err != nil {
			return StoryModelHistory{}, err
		}
		if len(page.page.Turns) == 0 {
			return StoryModelHistory{}, fmt.Errorf("incomplete model history range: start=%d loaded_start=%d total=%d", query.StartTurn, loadedStart, total)
		}
		pages = append(pages, page.page.Turns)
		loadedCount += len(page.page.Turns)
		loadedStart = total - loadedCount
		if loadedStart <= query.StartTurn {
			break
		}
		if !page.page.HasMore || strings.TrimSpace(page.page.BeforeCursor) == "" {
			return StoryModelHistory{}, fmt.Errorf("incomplete model history ancestry: start=%d loaded_start=%d total=%d", query.StartTurn, loadedStart, total)
		}
		beforeCursor = page.page.BeforeCursor
	}
	loadedTurns := make([]TurnEvent, 0, loadedCount)
	for i := len(pages) - 1; i >= 0; i-- {
		loadedTurns = append(loadedTurns, pages[i]...)
	}
	curHandle, err := s.openStoryJournalLocked(storyID)
	if err != nil {
		return StoryModelHistory{}, err
	}
	if cur := curHandle.projection.Branches[branchID]; cur == nil || cur.Head != expectedHead || cur.Depth != total {
		return StoryModelHistory{}, fmt.Errorf("%w: model history changed while reading branch %s", ErrStoryContextRevisionConflict, branchID)
	}
	from, through := query.StartTurn-loadedStart, query.EndTurn-loadedStart
	if from < 0 || through < from || through > len(loadedTurns) {
		return StoryModelHistory{}, fmt.Errorf("invalid model history slice: loaded_start=%d from=%d through=%d loaded=%d", loadedStart, from, through, len(loadedTurns))
	}
	res.Turns = make([]StoryModelTurn, 0, through-from)
	for _, turn := range loadedTurns[from:through] {
		resolved, err := normalizeResolvedPlayerInputContexts(turn.ResolvedPlayerInputContexts, turn.BranchID, turn.PlayerInputID, turn.ConsumedPlayerInputIDs)
		if err != nil {
			return StoryModelHistory{}, err
		}
		mt := modelTurnFromEvent(turn)
		mt.Attachments = append([]agentschema.Attachment(nil), turn.Attachments...)
		mt.ResolvedPlayerInputContexts = resolved
		mt.ModelContextMessages = sanitizeModelContextMessages(turn.ModelContextMessages)
		res.Turns = append(res.Turns, mt)
	}
	return res, nil
}

func (s *Store) readStoryRecentLocked(storyID, branchID string) (StoryMeta, []StoryEventRecord, error) {
	handle, err := s.refreshStoryJournalLocked(storyID, true)
	if err != nil {
		return StoryMeta{}, nil, err
	}
	if branchID == "" {
		branchID = handle.projection.Meta.CurrentBranch
	}
	if cached, ok := handle.recent[branchID]; ok && cached.cursor == handle.journal.Head().Cursor {
		meta, err := cloneStoryMeta(cached.meta)
		if err != nil {
			return StoryMeta{}, nil, err
		}
		records, err := jsonClone(cached.records)
		if err != nil {
			return StoryMeta{}, nil, err
		}
		s.rememberStoryReplayStats(storyID, StoryJournalReplayStats{})
		return meta, records, nil
	}
	loaded, err := s.readStoryHistoryPageLocked(storyID, branchID, "", maxStoryHistoryPageTurns, true)
	if err != nil {
		return StoryMeta{}, nil, err
	}
	loaded.records = completeStoryRecentRecords(handle.projection, loaded.meta, branchID, loaded.records)
	handle, err = s.openStoryJournalLocked(storyID)
	if err != nil {
		return StoryMeta{}, nil, err
	}
	return loaded.meta, loaded.records, cacheStoryRecentLoaded(handle, branchID, loaded.meta, loaded.records)
}

func cacheStoryRecentLoaded(handle *storyJournalHandle, branchID string, meta StoryMeta, records []StoryEventRecord) error {
	if handle == nil || handle.journal == nil {
		return nil
	}
	records = completeStoryRecentRecords(handle.projection, meta, branchID, records)
	if branch := handle.projection.Branches[branchID]; branch != nil && len(branch.PendingPlayerInputIDs) > 0 && len(records) > storyRecentCacheRecordLimit {
		delete(handle.recent, branchID)
		return nil
	}
	records = boundStoryRecentCacheRecords(meta, branchID, records)
	cachedMeta, err := cloneStoryMeta(meta)
	if err != nil {
		return err
	}
	cachedRecords, err := jsonClone(records)
	if err != nil {
		return err
	}
	if handle.recent == nil {
		handle.recent = make(map[string]storyRecentCache)
	}
	handle.recent[branchID] = storyRecentCache{cursor: handle.journal.Head().Cursor, meta: cachedMeta, records: cachedRecords}
	return nil
}

func advanceStoryRecentCaches(handle *storyJournalHandle, cursor conversationjournal.Cursor, meta StoryMeta, events []StoryEventRecord) {
	if handle == nil || len(handle.recent) == 0 {
		return
	}
	for branchID, cached := range handle.recent {
		clonedMeta, err := cloneStoryMeta(meta)
		if err != nil {
			delete(handle.recent, branchID)
			continue
		}
		cached.meta, cached.cursor = clonedMeta, cursor
		for _, ev := range events {
			if ev.Envelope.BranchID == branchID || ev.Envelope.BranchID == "" {
				cached.records = append(cached.records, ev)
			}
		}
		cached.records = completeStoryRecentRecords(handle.projection, meta, branchID, cached.records)
		if branch := handle.projection.Branches[branchID]; branch != nil && len(branch.PendingPlayerInputIDs) > 0 && len(cached.records) > storyRecentCacheRecordLimit {
			delete(handle.recent, branchID)
			continue
		}
		cached.records = boundStoryRecentCacheRecords(meta, branchID, cached.records)
		handle.recent[branchID] = cached
	}
}

func completeStoryRecentRecords(proj *storyJournalProjection, meta StoryMeta, branchID string, records []StoryEventRecord) []StoryEventRecord {
	bounded := boundStoryRecentCacheRecords(meta, branchID, records)
	branch := proj.Branches[branchID]
	if len(bounded) == len(records) || branch == nil || len(branch.PendingPlayerInputIDs) == 0 {
		return bounded
	}
	pending, kept := make(map[string]bool, len(branch.PendingPlayerInputIDs)), make(map[string]bool, len(bounded))
	for _, id := range branch.PendingPlayerInputIDs {
		pending[id] = true
	}
	for _, rec := range bounded {
		kept[rec.Envelope.ID] = true
	}
	for _, rec := range records {
		if kept[rec.Envelope.ID] {
			continue
		}
		if rec.Envelope.Type == StoryEventTypePlayerInput && pending[rec.Envelope.ID] {
			return records
		}
		if rec.Envelope.Type == StoryEventTypeModelContextBatch {
			if input, _ := rec.Raw["player_input_id"].(string); pending[input] {
				return records
			}
		}
	}
	return bounded
}

func boundStoryRecentCacheRecords(meta StoryMeta, branchID string, records []StoryEventRecord) []StoryEventRecord {
	if len(records) <= storyRecentCacheRecordLimit {
		return records
	}
	if branchID = strings.TrimSpace(branchID); branchID == "" {
		branchID = meta.CurrentBranch
	}
	branch, ok := meta.Branches[branchID]
	if !ok {
		return append([]StoryEventRecord(nil), records[len(records)-storyRecentCacheRecordLimit:]...)
	}
	_, activePath := eventPath(branch.Head, eventsByID(records))
	keep, kept, commitCount := make([]bool, len(records)), 0, 0
	for i := len(records) - 1; i >= 0 && commitCount < storyRecentCommitLimit; i-- {
		switch records[i].Envelope.Type {
		case StoryEventTypePlayerInput, StoryEventTypeTurnInterrupted, StoryEventTypeTurnAbandoned, StoryEventTypeModelContextBatch:
			keep[i], kept, commitCount = true, kept+1, commitCount+1
		}
	}
	for i := len(records) - 1; i >= 0 && kept < storyRecentCacheRecordLimit; i-- {
		if !keep[i] && activePath[records[i].Envelope.ID] {
			keep[i], kept = true, kept+1
		}
	}
	for i := len(records) - 1; i >= 0 && kept < storyRecentCacheRecordLimit; i-- {
		if !keep[i] {
			keep[i], kept = true, kept+1
		}
	}
	bounded := make([]StoryEventRecord, 0, kept)
	for i, rec := range records {
		if keep[i] {
			bounded = append(bounded, rec)
		}
	}
	return bounded
}

func (s *Store) storyBranchProjectionLocked(storyID, branchID string) (*storyBranchProjection, error) {
	handle, err := s.openStoryJournalLocked(storyID)
	if err != nil {
		return nil, err
	}
	if branchID == "" {
		branchID = handle.projection.Meta.CurrentBranch
	}
	proj := handle.projection.Branches[branchID]
	if proj == nil {
		return nil, fmt.Errorf("branch does not exist: %s", branchID)
	}
	return proj, nil
}

func (s *Store) readStoryHistoryPageLocked(storyID, branchID, beforeCursor string, limit int, repairTornTail bool) (loadedStoryHistoryPage, error) {
	return s.readStoryHistoryForViewLocked(storyID, branchID, beforeCursor, limit, repairTornTail, storyHistoryModel)
}

func (s *Store) readStoryHistoryForViewLocked(storyID, branchID, beforeCursor string, limit int, repairTornTail bool, view storyHistoryView) (loadedStoryHistoryPage, error) {
	release, err := s.acquireStoryReadLeaseLocked(storyID)
	if err != nil {
		return loadedStoryHistoryPage{}, err
	}
	defer release()
	handle, err := s.refreshStoryJournalLocked(storyID, repairTornTail)
	if err != nil {
		return loadedStoryHistoryPage{}, err
	}
	meta, err := cloneStoryMeta(handle.projection.Meta)
	if err != nil {
		return loadedStoryHistoryPage{}, err
	}
	meta = normalizeStoryMeta(meta)
	branchID, branch, err := resolveBranch(meta, branchID)
	if err != nil {
		return loadedStoryHistoryPage{}, err
	}
	proj := handle.projection.Branches[branchID]
	if proj == nil {
		proj = &storyBranchProjection{Head: branch.Head, State: initialStoryState()}
	}
	limit = normalizeStoryHistoryPageLimit(limit)
	through, targetID := proj.TailCursor, strings.TrimSpace(branch.Head)
	if through == 0 {
		through = handle.journal.Head().Cursor
	}
	if strings.TrimSpace(beforeCursor) != "" {
		c, err := decodeStoryHistoryCursor(beforeCursor)
		if err != nil {
			return loadedStoryHistoryPage{}, err
		}
		if c.Generation != handle.projection.Generation || c.BranchID != branchID {
			return loadedStoryHistoryPage{}, fmt.Errorf("history cursor is stale; reload the story")
		}
		through, targetID = c.Through, c.TargetID
	}
	pageThrough, scanSize := through, storyHistoryScanTransactions
	if view != storyHistoryModel {
		scanSize = min(limit, storyHistoryScanTransactions)
	}
	pathNewestFirst, sideRecords := make([]locatedStoryRecord, 0, limit*2), make([]locatedStoryRecord, 0, limit*2)
	turnsFound, nextTargetID := 0, targetID
	var bytesRead int64
	physicalSeen, transactionSeen, pendingInputs := map[conversationjournal.Cursor]bool{}, map[conversationjournal.Cursor]bool{}, map[string]bool{}
	if beforeCursor == "" {
		for _, id := range proj.PendingPlayerInputIDs {
			pendingInputs[id] = true
		}
	}
	for firstScan, versionBoundaryFound := true, false; through > 0 && (firstScan || len(pendingInputs) > 0 || (nextTargetID != "" && turnsFound < limit) || (view == storyHistoryDisplay && !versionBoundaryFound && turnsFound > 0)); {
		firstScan = false
		after := conversationjournal.Cursor(0)
		if through > conversationjournal.Cursor(scanSize) {
			after = through - conversationjournal.Cursor(scanSize)
		}
		records, err := handle.journal.ReadRange(context.Background(), conversationjournal.Range{After: after, Through: through, Limit: scanSize})
		if err != nil {
			return loadedStoryHistoryPage{}, err
		}
		bytesRead += handle.journal.ReplayStats().LastRangeBytesRead
		for _, phys := range records {
			c := phys.Location.Cursor
			physicalSeen[c] = true
			if !phys.Legacy {
				transactionSeen[c] = true
			}
		}
		located, err := decodeLocatedStoryRecords(records)
		if err != nil {
			return loadedStoryHistoryPage{}, err
		}
		if view != storyHistoryModel {
			located = storyDisplayRecords(located)
		}
		byID := make(map[string]locatedStoryRecord, len(located))
		for _, item := range located {
			if item.record.Envelope.Type == StoryEventTypePlayerInput {
				delete(pendingInputs, item.record.Envelope.ID)
			}
			if item.record.Envelope.ID != "" {
				byID[item.record.Envelope.ID] = item
			}
			if item.record.Envelope.Type == StoryEventTypeTurn || (item.record.Envelope.BranchID == branchID && isStoryHistorySideCandidate(item.record.Envelope.Type)) {
				sideRecords = append(sideRecords, item)
			}
		}
		for nextTargetID != "" && turnsFound < limit {
			item, found := byID[nextTargetID]
			if !found {
				break
			}
			pathNewestFirst = append(pathNewestFirst, item)
			nextTargetID = parentIDFromRaw(item.record.Raw)
			if item.record.Envelope.Type == StoryEventTypeTurn {
				turnsFound++
			}
		}
		if view == storyHistoryDisplay && turnsFound >= limit {
			if _, found := byID[nextTargetID]; found {
				versionBoundaryFound = true
			}
			scanSize = 1
		}
		through = after
	}
	if len(pendingInputs) > 0 {
		return loadedStoryHistoryPage{}, fmt.Errorf("pending player inputs are missing from the canonical journal")
	}
	if nextTargetID != "" && through == 0 && turnsFound < limit {
		return loadedStoryHistoryPage{}, fmt.Errorf("incomplete story branch parent chain: missing=%s", nextTargetID)
	}
	records := storyHistoryProjectionRecords(pathNewestFirst, sideRecords, branchID)
	tempMeta := meta
	tempBranch := tempMeta.Branches[branchID]
	if len(pathNewestFirst) > 0 {
		tempBranch.Head = pathNewestFirst[0].record.Envelope.ID
	}
	tempMeta.Branches[branchID] = tempBranch
	snapshot, err := snapshotFromLines(storyID, branchID, tempMeta, records)
	if err != nil {
		return loadedStoryHistoryPage{}, err
	}
	snapshot.PendingPlayerInputs = pendingPlayerInputsFromProjection(snapshot.PendingPlayerInputs, proj.PendingPlayerInputIDs)
	pendingIDs := make(map[string]bool, len(snapshot.PendingPlayerInputs))
	for _, input := range snapshot.PendingPlayerInputs {
		pendingIDs[input.ID] = true
	}
	filtered := snapshot.PendingModelContextBatches[:0]
	for _, b := range snapshot.PendingModelContextBatches {
		if pendingIDs[b.PlayerInputID] {
			filtered = append(filtered, b)
		}
	}
	if len(filtered) == 0 {
		snapshot.PendingModelContextBatches = []ModelContextBatchEvent{}
	} else {
		snapshot.PendingModelContextBatches = filtered
	}
	if view == storyHistoryDisplay {
		for i := range snapshot.Turns {
			if summarizeStoryExecution(&snapshot.Turns[i]) {
				if snapshot.Turns[i].ExecutionCursor, err = encodeStoryHistoryCursor(storyHistoryCursor{
					Version: storyHistoryCursorVersion, Generation: handle.projection.Generation, BranchID: branchID, Through: pageThrough, TargetID: snapshot.Turns[i].ID,
				}); err != nil {
					return loadedStoryHistoryPage{}, err
				}
			}
		}
		if len(snapshot.Turns) > 0 {
			snapshot.CurrentTurn = &snapshot.Turns[len(snapshot.Turns)-1]
		}
	}
	hasMore, nextCursor := nextTargetID != "", ""
	if hasMore && len(pathNewestFirst) > 0 {
		if nextCursor, err = encodeStoryHistoryCursor(storyHistoryCursor{
			Version: storyHistoryCursorVersion, Generation: handle.projection.Generation, BranchID: branchID,
			Through: pathNewestFirst[len(pathNewestFirst)-1].cursor, TargetID: nextTargetID,
		}); err != nil {
			return loadedStoryHistoryPage{}, err
		}
	}
	totalTurns := max(proj.Depth, len(snapshot.Turns))
	turnStart := totalTurns - len(snapshot.Turns)
	if beforeCursor != "" {
		turnStart = 0
	}
	s.rememberStoryReplayStats(storyID, StoryJournalReplayStats{
		BytesRead: bytesRead, RecordsRead: int64(len(physicalSeen)), TransactionsRead: int64(len(transactionSeen)), EventsRead: int64(len(records)),
	})
	return loadedStoryHistoryPage{
		page: StoryHistoryPage{StoryID: storyID, BranchID: branchID, Turns: snapshot.Turns, BeforeCursor: nextCursor, HasMore: hasMore},
		records: records, meta: meta, projection: proj, pageHeadID: tempBranch.Head, totalTurns: totalTurns, turnStart: turnStart, snapshot: snapshot,
	}, nil
}

func decodeLocatedStoryRecords(records []conversationjournal.Record) ([]locatedStoryRecord, error) {
	result := make([]locatedStoryRecord, 0, len(records))
	for _, phys := range records {
		_, events, err := decodeStoryProjectionPayload(phys.Payload)
		if err != nil {
			return nil, fmt.Errorf("parse story history (cursor %d): %w", phys.Location.Cursor, err)
		}
		for i, ev := range events {
			result = append(result, locatedStoryRecord{record: ev, cursor: phys.Location.Cursor, position: phys.Location.RecordIndex + i})
		}
	}
	return result, nil
}

func storyHistoryProjectionRecords(pathNewestFirst, candidates []locatedStoryRecord, branchID string) []StoryEventRecord {
	pathIDs, contOwners, versionKeys := make(map[string]bool, len(pathNewestFirst)), make(map[string]bool, len(pathNewestFirst)), make(map[string]bool, len(pathNewestFirst))
	for _, item := range pathNewestFirst {
		pathIDs[item.record.Envelope.ID], contOwners[item.record.Envelope.ID] = true, true
		if item.record.Envelope.Type == StoryEventTypeTurn {
			versionKeys[turnVersionKey(item.record.Envelope.BranchID, parentIDFromRaw(item.record.Raw))] = true
		}
	}
	for _, item := range candidates {
		if item.record.Envelope.Type == StoryEventTypeModelContextBatch {
			if p := parentIDFromRaw(item.record.Raw); p == "" || pathIDs[p] {
				contOwners[item.record.Envelope.ID] = true
			}
		}
	}
	selected := make([]locatedStoryRecord, 0, len(pathNewestFirst)+len(candidates))
	for i := len(pathNewestFirst) - 1; i >= 0; i-- {
		selected = append(selected, pathNewestFirst[i])
	}
	for _, item := range candidates {
		rec := item.record
		if pathIDs[rec.Envelope.ID] {
			continue
		}
		include := false
		switch rec.Envelope.Type {
		case StoryEventTypeTurn:
			include = rec.Envelope.BranchID != branchID || versionKeys[turnVersionKey(branchID, parentIDFromRaw(rec.Raw))]
		case StoryEventTypeTurnPresentationRevised, StoryEventTypeTurnBackgroundRevised, StoryEventTypeTurnNarrativeRevised, StoryEventTypeTurnDisplayAppended, StoryEventTypeTurnStateRevised:
			include = pathIDs[storyRevisionTurnID(rec)]
		case StoryEventTypeHotChoices:
			include = pathIDs[parentIDFromRaw(rec.Raw)]
		case StoryEventTypePlayerInput, StoryEventTypeTurnInterrupted, StoryEventTypeTurnAbandoned, StoryEventTypeModelContextBatch:
			p := parentIDFromRaw(rec.Raw)
			include = p == "" || pathIDs[p]
		case StoryEventTypeModelContextProviderContinuation:
			var ev modelContextProviderContinuationEvent
			_ = mapToStruct(rec.Raw, &ev)
			include = contOwners[ev.OwnerID]
		}
		if include {
			selected = append(selected, item)
		}
	}
	sort.SliceStable(selected, func(i, j int) bool {
		if selected[i].cursor != selected[j].cursor {
			return selected[i].cursor < selected[j].cursor
		}
		return selected[i].position < selected[j].position
	})
	result, seen := make([]StoryEventRecord, 0, len(selected)), make(map[string]bool, len(selected))
	for _, item := range selected {
		key := fmt.Sprintf("%d:%d:%s", item.cursor, item.position, item.record.Envelope.ID)
		if !seen[key] {
			seen[key] = true
			result = append(result, item.record)
		}
	}
	return result
}

func storyRevisionTurnID(rec StoryEventRecord) string {
	switch rec.Envelope.Type {
	case StoryEventTypeTurnPresentationRevised, StoryEventTypeTurnBackgroundRevised, StoryEventTypeTurnNarrativeRevised, StoryEventTypeTurnDisplayAppended, StoryEventTypeTurnStateRevised:
		id, _ := rec.Raw["turn_id"].(string)
		return strings.TrimSpace(id)
	}
	return ""
}

func isStoryHistorySideCandidate(eventType string) bool {
	switch eventType {
	case StoryEventTypeTurn, StoryEventTypePlayerInput, StoryEventTypeTurnInterrupted, StoryEventTypeTurnAbandoned, StoryEventTypeModelContextBatch, StoryEventTypeModelContextProviderContinuation, StoryEventTypeHotChoices,
		StoryEventTypeTurnPresentationRevised, StoryEventTypeTurnBackgroundRevised, StoryEventTypeTurnNarrativeRevised, StoryEventTypeTurnDisplayAppended, StoryEventTypeTurnStateRevised:
		return true
	}
	return false
}

func normalizeStoryHistoryPageLimit(limit int) int {
	if limit <= 0 {
		return defaultStoryHistoryPageTurns
	}
	return min(limit, maxStoryHistoryPageTurns)
}

func encodeStoryHistoryCursor(cursor storyHistoryCursor) (string, error) {
	data, err := json.Marshal(cursor)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}

func decodeStoryHistoryCursor(value string) (storyHistoryCursor, error) {
	data, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(value))
	if err != nil {
		return storyHistoryCursor{}, fmt.Errorf("invalid history cursor")
	}
	var c storyHistoryCursor
	if err := json.Unmarshal(data, &c); err != nil || c.Version != storyHistoryCursorVersion || c.Generation == "" || c.BranchID == "" || c.TargetID == "" {
		return storyHistoryCursor{}, fmt.Errorf("invalid history cursor")
	}
	return c, nil
}

func cloneStoryMeta(meta StoryMeta) (StoryMeta, error) { return jsonClone(meta) }

func storyDisplayRecords(records []locatedStoryRecord) []locatedStoryRecord {
	res := records[:0]
	for _, item := range records {
		switch item.record.Envelope.Type {
		case StoryEventTypeModelContextBatch, StoryEventTypeModelContextProviderContinuation:
			continue
		case StoryEventTypeTurn:
			delete(item.record.Raw, "model_context_messages")
			delete(item.record.Raw, "resolved_player_input_contexts")
		}
		res = append(res, item)
	}
	return res
}

func summarizeStoryExecution(turn *TurnEvent) bool {
	deferred := turn.Thinking != ""
	turn.Thinking = storyExecutionPreview(turn.Thinking)
	visibleCalls := map[string]bool{}
	for _, ev := range turn.DisplayEvents {
		if ev.ToolPresentation == nil {
			continue
		}
		for _, kind := range []agenttool.ToolPresentationKind{ev.ToolPresentation.Call, ev.ToolPresentation.Result} {
			switch kind {
			case agenttool.ToolPresentationImage, agenttool.ToolPresentationInteractiveMedia, agenttool.ToolPresentationInteraction, agenttool.ToolPresentationTodo:
				visibleCalls[ev.ID] = true
			}
		}
	}
	for i := range turn.DisplayEvents {
		ev := &turn.DisplayEvents[i]
		switch ev.Role {
		case "thinking", "assistant":
			deferred, ev.Content = true, storyExecutionPreview(ev.Content)
		case "tool_call", "tool_result":
			if !visibleCalls[ev.ID] {
				deferred, ev.Args, ev.Result = true, "", ""
				if ev.Role == "tool_result" {
					ev.Content = ""
				}
			}
		}
	}
	return deferred
}

func storyExecutionPreview(value string) string {
	rem := 120
	for i := range value {
		if rem == 0 {
			return value[:i]
		}
		rem--
	}
	return value
}
