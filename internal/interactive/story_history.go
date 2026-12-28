package interactive

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"sort"
	"strings"

	"denova/internal/agents/conversationjournal"
	"denova/internal/localfs"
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

var (
	ErrStorySceneNotFound         = errors.New("recorded scene version is unavailable")
	ErrStorySceneRevisionConflict = errors.New("recorded scene narrative revision changed")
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

func (s *Store) StoryContext(storyID, branchID string) (StoryContext, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	meta, snap, err := s.storySnapshotForViewLocked(storyID, branchID, defaultStoryHistoryPageTurns, storyHistoryModel)
	if err != nil {
		return StoryContext{}, err
	}
	snap.TokenUsageEvents, err = s.readTokenUsageEventsLocked(storyID, snap.BranchID)
	return StoryContext{Meta: meta, Snapshot: snap}, err
}

func (s *Store) Snapshot(storyID, branchID string) (Snapshot, error) {
	ctx, err := s.StoryContext(storyID, branchID)
	return ctx.Snapshot, err
}

func (s *Store) DisplaySnapshot(storyID, branchID string) (Snapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, snap, err := s.storySnapshotForViewLocked(storyID, branchID, storyDisplayPageTurns, storyHistoryDisplay)
	if err != nil {
		return Snapshot{}, err
	}
	snap.TokenUsageEvents, err = s.readTokenUsageEventsLocked(storyID, snap.BranchID)
	return snap, err
}

func (s *Store) ReadHistoryPage(storyID, branchID, beforeCursor string, limit int) (StoryHistoryPage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	loaded, err := s.readStoryHistoryForViewLocked(storyID, branchID, beforeCursor, limit, true, storyHistoryModel)
	return loaded.page, err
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
	branchID := firstNonEmptyString(query.BranchID, handle.projection.Meta.CurrentBranch)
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
	expectedHead, pages, loadedCount, loadedStart := branch.Head, make([][]TurnEvent, 0, (total-query.StartTurn+maxStoryHistoryPageTurns-1)/maxStoryHistoryPageTurns), 0, total
	if err := s.walkBranchPagesLocked(storyID, branchID, func(page loadedStoryHistoryPage) (bool, error) {
		if len(page.page.Turns) == 0 {
			return false, fmt.Errorf("incomplete model history range: start=%d loaded_start=%d total=%d", query.StartTurn, loadedStart, total)
		}
		pages, loadedCount = append(pages, page.page.Turns), loadedCount+len(page.page.Turns)
		loadedStart = total - loadedCount
		if loadedStart <= query.StartTurn {
			return true, nil
		}
		if !page.page.HasMore || strings.TrimSpace(page.page.BeforeCursor) == "" {
			return false, fmt.Errorf("incomplete model history ancestry: start=%d loaded_start=%d total=%d", query.StartTurn, loadedStart, total)
		}
		return false, nil
	}); err != nil {
		return StoryModelHistory{}, err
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
		mt.Attachments, mt.ResolvedPlayerInputContexts, mt.ModelContextMessages = append([]agentschema.Attachment(nil), turn.Attachments...), resolved, sanitizeModelContextMessages(turn.ModelContextMessages)
		res.Turns = append(res.Turns, mt)
	}
	return res, nil
}

func (s *Store) walkBranchPagesLocked(storyID, branchID string, fn func(loadedStoryHistoryPage) (bool, error)) error {
	for cursor := ""; ; {
		loaded, err := s.readStoryHistoryForViewLocked(storyID, branchID, cursor, maxStoryHistoryPageTurns, true, storyHistoryModel)
		if err != nil {
			return err
		}
		branchID = loaded.page.BranchID
		if stop, err := fn(loaded); err != nil || stop {
			return err
		}
		if !loaded.page.HasMore || strings.TrimSpace(loaded.page.BeforeCursor) == "" {
			return nil
		}
		cursor = loaded.page.BeforeCursor
	}
}

func (s *Store) ReadStateAtTurn(storyID, branchID, turnID string) (TurnStateProjection, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out TurnStateProjection
	var found bool
	resolvedBranch := branchID
	err := s.walkBranchPagesLocked(storyID, branchID, func(loaded loadedStoryHistoryPage) (bool, error) {
		resolvedBranch = loaded.page.BranchID
		for _, turn := range loaded.page.Turns {
			if turn.ID != turnID {
				continue
			}
			cp, err := s.checkpointAtTurnLocked(storyID, turnID)
			if err != nil {
				return false, err
			}
			if err := applySchemaStateProjections(cp.State, loaded.meta.ActorStateSchema); err != nil {
				return false, err
			}
			out, found = TurnStateProjection{BranchID: resolvedBranch, SourceRevision: TurnNarrativeRevision(turn), State: cp.State, Schema: loaded.meta.ActorStateSchema}, true
			return true, nil
		}
		return false, nil
	})
	if err != nil {
		return TurnStateProjection{}, err
	}
	if !found {
		return TurnStateProjection{}, fmt.Errorf("Turn %q is not on branch %q", turnID, resolvedBranch)
	}
	return out, nil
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
	targetNode, ok := proj.ModelNodes[turnID]
	if !ok || targetNode.TurnAt == "" {
		return TurnSceneProjection{}, fmt.Errorf("%w: turn %q", ErrStorySceneNotFound, turnID)
	}
	ancestorIDs, prevID := map[string]bool{}, ""
	for id := turnID; id != ""; {
		node, found := proj.ModelNodes[id]
		if !found || ancestorIDs[id] {
			return TurnSceneProjection{}, fmt.Errorf("scene inspection found an incomplete native parent chain")
		}
		ancestorIDs[id] = true
		if id != turnID && prevID == "" && node.TurnAt != "" {
			prevID = id
		}
		id = node.Parent
	}
	inherited, seenFrom := false, map[string]bool{}
	for id := branch.FromEvent; id != "" && !seenFrom[id]; {
		seenFrom[id] = true
		if id == turnID {
			inherited = true
			break
		}
		node, found := proj.ModelNodes[id]
		if !found {
			break
		}
		id = node.Parent
	}
	prevParent := ""
	if prevID != "" {
		prevParent = proj.ModelNodes[prevID].Parent
	}
	reducer := storyAncestorReducer{ancestors: ancestorIDs, revisions: map[string]TurnStateRevisedEvent{}}
	selected, versions, legacyChoices := make(map[string]StoryEventRecord, 2), map[string][]TurnVersion{}, HotChoicesEvent{}
	sceneKeys := []string{"v", "type", "id", "parent_id", "branch_id", "ts", "user", "user_context_only", "narrative", "narrative_revision", "state_delta", "state_status", "hot_state", "turn_result"}
	if err := scanStoryEventsContextLocked(ctx, &storyJournalHandle{journal: journal}, func(rec StoryEventRecord) error {
		if err := reducer.observe(rec); err != nil {
			return err
		}
		switch rec.Envelope.Type {
		case StoryEventTypeTurn:
			if rec.Envelope.ID == turnID && rec.Envelope.BranchID != branchID && !inherited {
				return fmt.Errorf("%w: turn is not owned or inherited by branch %q", ErrStorySceneNotFound, branchID)
			}
			p := parentIDFromRaw(rec.Raw)
			if rec.Envelope.ID != "" && rec.Envelope.BranchID != "" && (p == targetNode.Parent || (prevID != "" && p == prevParent)) {
				k := turnVersionKey(rec.Envelope.BranchID, p)
				versions[k] = append(versions[k], TurnVersion{TurnID: rec.Envelope.ID, Ts: rec.Envelope.Ts})
			}
			if rec.Envelope.ID == turnID || rec.Envelope.ID == prevID {
				raw := map[string]any{}
				for _, k := range sceneKeys {
					if v, ok := rec.Raw[k]; ok {
						raw[k] = v
					}
				}
				selected[rec.Envelope.ID] = StoryEventRecord{Envelope: rec.Envelope, Raw: raw}
			}
		case StoryEventTypeTurnPresentationRevised, StoryEventTypeTurnBackgroundRevised, StoryEventTypeTurnNarrativeRevised, StoryEventTypeTurnStateRevised:
			if rec.Envelope.BranchID == branchID {
				if base, ok := selected[storyRevisionTurnID(rec)]; ok {
					overlaid, err := projectStoryEventOverlays([]StoryEventRecord{base, rec})
					if err != nil {
						return err
					}
					selected[storyRevisionTurnID(rec)] = overlaid[0]
				}
			}
		case StoryEventTypeHotChoices:
			if c, ok := latestHotChoicesForHead([]StoryEventRecord{rec}, branchID, turnID); ok && (legacyChoices.ID == "" || c.Ts >= legacyChoices.Ts) {
				legacyChoices = c
			}
		}
		return nil
	}); err != nil {
		return TurnSceneProjection{}, err
	}
	for k := range versions {
		sort.Slice(versions[k], func(i, j int) bool { return versions[k][i].Ts < versions[k][j].Ts })
	}
	turns := make(map[string]TurnEvent, len(selected))
	for id, rec := range selected {
		t, err := decodeRaw[TurnEvent](rec.Raw)
		if err != nil {
			return TurnSceneProjection{}, err
		}
		if id == turnID && (t.TurnResult == nil || len(t.TurnResult.Choices) == 0) && t.HotState == nil {
			t.HotState = normalizeHotState(&HotState{Choices: legacyChoices.Choices})
		}
		attachTurnVersions(&t, proj.ModelNodes[id].Parent, versions)
		turns[id] = t
	}
	turn, ok := turns[turnID]
	if !ok {
		return TurnSceneProjection{}, fmt.Errorf("%w: turn projection is unavailable", ErrStorySceneNotFound)
	}
	if TurnNarrativeRevision(turn) != sourceRevision {
		return TurnSceneProjection{}, ErrStorySceneRevisionConflict
	}
	state := reducer.state()
	if err := applySchemaStateProjections(state, meta.ActorStateSchema); err != nil {
		return TurnSceneProjection{}, err
	}
	if err := ctx.Err(); err != nil {
		return TurnSceneProjection{}, err
	}
	res := TurnSceneProjection{Turn: turn, State: TurnStateProjection{BranchID: branchID, SourceRevision: sourceRevision, State: state, Schema: meta.ActorStateSchema}}
	if prev, ok := turns[prevID]; ok {
		res.PreviousTurn = &prev
	}
	return res, nil
}

func (s *Store) storySnapshotForViewLocked(storyID, branchID string, limit int, view storyHistoryView) (StoryMeta, Snapshot, error) {
	release, err := s.acquireStoryReadLeaseLocked(storyID)
	if err != nil {
		return StoryMeta{}, Snapshot{}, err
	}
	defer release()
	handle, err := s.refreshStoryJournalLocked(storyID, true)
	if err != nil {
		return StoryMeta{}, Snapshot{}, err
	}
	if branchID == "" {
		branchID = handle.projection.Meta.CurrentBranch
	}
	limit = normalizeStoryHistoryPageLimit(limit)
	key, head := storySnapshotCacheKey{branchID: branchID, limit: limit, view: view}, handle.journal.Head().Cursor
	if cached, ok := handle.snapshots[key]; ok && cached.cursor == head {
		meta, snap, err := cloneStorySnapshotCache(cached.meta, cached.snapshot)
		if err != nil {
			return StoryMeta{}, Snapshot{}, err
		}
		s.rememberStoryReplayStats(storyID, StoryJournalReplayStats{})
		return meta, snap, nil
	}
	loaded, err := s.readStoryHistoryForViewLocked(storyID, branchID, "", limit, true, view)
	if err != nil {
		return StoryMeta{}, Snapshot{}, err
	}
	snap := loaded.snapshot
	if err := s.freezeLegacyActorStateSchemaFromStateLocked(storyID, &loaded.meta, loaded.projection.State); err != nil {
		return StoryMeta{}, Snapshot{}, err
	}
	if h := s.storyJournals[strings.TrimSpace(storyID)]; h != nil {
		h.projection.Meta.ActorStateSchema, h.projection.Meta.StateSchemaInitialization = loaded.meta.ActorStateSchema, loaded.meta.StateSchemaInitialization
		if view == storyHistoryModel {
			if err := cacheStoryRecentLoaded(h, snap.BranchID, loaded.meta, loaded.records); err != nil {
				return StoryMeta{}, Snapshot{}, err
			}
		}
	}
	snap.ActorStateSchema, snap.StateSchemaInitialization, snap.ContextRevision = loaded.meta.ActorStateSchema, loaded.meta.StateSchemaInitialization, loaded.projection.ContextRevision
	snap.State, snap.BranchPlan = cloneStoryState(loaded.projection.State), cloneBranchPlan(loaded.projection.Plan)
	if err := finalizeSnapshotActorState(snap.State, loaded.meta); err != nil {
		return StoryMeta{}, Snapshot{}, err
	}
	snap.TurnCount, snap.TurnStart, snap.HistoryBeforeCursor, snap.HasEarlierTurns = loaded.totalTurns, loaded.turnStart, loaded.page.BeforeCursor, loaded.page.HasMore
	for _, input := range snap.PendingPlayerInputs {
		draft, found, err := s.loadTurnDraftLocked(storyID, snap.BranchID, DomainCommitIdentity{CommandID: input.AgentCommandID, OperationID: input.AgentOperationID, Cycle: input.AgentCycle})
		if err != nil {
			return StoryMeta{}, Snapshot{}, err
		}
		if found {
			snap.PendingDisplayEvents = append(snap.PendingDisplayEvents, sanitizeDisplayEvents(draft.DisplayEvents)...)
		}
	}
	cachedMeta, cachedSnap, err := cloneStorySnapshotCache(loaded.meta, snap)
	if err != nil {
		return StoryMeta{}, Snapshot{}, err
	}
	if handle.snapshots == nil {
		handle.snapshots = make(map[storySnapshotCacheKey]storySnapshotCache)
	}
	handle.snapshots[key] = storySnapshotCache{cursor: handle.journal.Head().Cursor, meta: cachedMeta, snapshot: cachedSnap}
	return loaded.meta, snap, nil
}

func applySchemaStateProjections(state map[string]any, schema *ActorStateSchemaSnapshot) error {
	if err := applyFrozenMissingInitialActors(state, schema); err != nil {
		return fmt.Errorf("apply frozen initial actors: %w", err)
	}
	applyLegacyActorStateAliases(state, schema)
	return nil
}

func finalizeSnapshotActorState(state map[string]any, meta StoryMeta) error {
	waiting := storyStateSchemaPolicyRequiresOpeningDraft(meta.StateSchemaPolicy) && meta.StateSchemaInitialization != nil && meta.StateSchemaInitialization.Status == StateSchemaInitializationWaitingOpening
	if !waiting {
		return applySchemaStateProjections(state, meta.ActorStateSchema)
	}
	applyLegacyActorStateAliases(state, meta.ActorStateSchema)
	return nil
}

func cloneStorySnapshotCache(meta StoryMeta, snap Snapshot) (StoryMeta, Snapshot, error) {
	type pair struct {
		Meta     StoryMeta `json:"meta"`
		Snapshot Snapshot  `json:"snapshot"`
	}
	cloned, err := jsonClone(pair{Meta: meta, Snapshot: snap})
	if err != nil {
		return StoryMeta{}, Snapshot{}, err
	}
	if snap.PendingPlayerInputs != nil && cloned.Snapshot.PendingPlayerInputs == nil {
		cloned.Snapshot.PendingPlayerInputs = []PlayerInputAcceptedEvent{}
	}
	if snap.PendingModelContextBatches != nil && cloned.Snapshot.PendingModelContextBatches == nil {
		cloned.Snapshot.PendingModelContextBatches = []ModelContextBatchEvent{}
	}
	return cloned.Meta, cloned.Snapshot, nil
}

func attachTurnVersions(turn *TurnEvent, parentID string, turnVersions map[string][]TurnVersion) {
	if versions := turnVersions[turnVersionKey(turn.BranchID, parentID)]; len(versions) > 1 {
		turn.Versions = append([]TurnVersion(nil), versions...)
		for i, v := range turn.Versions {
			if v.TurnID == turn.ID {
				turn.VersionIdx, turn.Versions[i].Current = i, true
				break
			}
		}
	}
}

func snapshotFromLines(storyID, branchID string, meta StoryMeta, lines []StoryEventRecord) (Snapshot, error) {
	lines, err := projectStoryEventOverlays(lines)
	if err != nil {
		return Snapshot{}, err
	}
	continuations, err := modelContextProviderContinuationsByOwner(lines)
	if err != nil {
		return Snapshot{}, err
	}
	branchID, branch, err := resolveBranch(meta, branchID)
	if err != nil {
		return Snapshot{}, err
	}
	state := initialStoryState()
	snap := Snapshot{
		StoryID: storyID, BranchID: branchID, Turns: []TurnEvent{}, State: state,
		ActorStateSchema: meta.ActorStateSchema, StateSchemaInitialization: meta.StateSchemaInitialization,
	}
	byID := eventsByID(lines)
	path, pathSet := eventPath(branch.Head, byID)
	turnVersions := buildTurnVersionIndex(lines)
	for _, rec := range path {
		switch rec.Envelope.Type {
		case StoryEventTypeTurn:
			turn, err := decodeRaw[TurnEvent](rec.Raw)
			if err != nil {
				return Snapshot{}, err
			}
			turn.DisplayEvents = sanitizeDisplayEvents(turn.DisplayEvents)
			if turn.ModelContextMessages, err = hydrateModelContextProviderContinuations(turn.ModelContextMessages, turn.ID, continuations); err != nil {
				return Snapshot{}, err
			}
			if turn.ResolvedPlayerInputContexts, err = normalizeResolvedPlayerInputContexts(turn.ResolvedPlayerInputContexts, turn.BranchID, turn.PlayerInputID, turn.ConsumedPlayerInputIDs); err != nil {
				return Snapshot{}, err
			}
			attachTurnVersions(&turn, parentIDFromRaw(rec.Raw), turnVersions)
			snap.Turns = append(snap.Turns, turn)
			cur := turn
			snap.CurrentTurn = &cur
			applyTurnState(state, turn)
		case StoryEventTypeStateDelta:
			d, err := decodeRaw[StateDeltaEvent](rec.Raw)
			if err != nil {
				return Snapshot{}, err
			}
			applyStateDeltaToProjection(state, StateDelta{SchemaVersion: d.SchemaVersion, Ops: d.Ops, ActorOps: d.ActorOps})
		}
	}
	if err := finalizeSnapshotActorState(state, meta); err != nil {
		return Snapshot{}, err
	}
	if snap.CurrentTurn != nil && (snap.CurrentTurn.TurnResult == nil || len(snap.CurrentTurn.TurnResult.Choices) == 0) && snap.CurrentTurn.HotState == nil {
		if legacy, ok := latestHotChoicesForHead(lines, branchID, snap.CurrentTurn.ID); ok {
			hot := normalizeHotState(&HotState{Choices: legacy.Choices})
			snap.CurrentTurn.HotState = hot
			if len(snap.Turns) > 0 {
				snap.Turns[len(snap.Turns)-1].HotState = hot
			}
		}
	}
	snap.Graph = buildStoryGraph(meta, lines, byID, pathSet)
	if snap.PendingPlayerInputs, err = pendingPlayerInputsForBranch(lines, branchID, pathSet); err != nil {
		return Snapshot{}, err
	}
	if snap.PendingModelContextBatches, err = pendingModelContextBatchesForBranch(lines, branchID, pathSet, snap.PendingPlayerInputs, continuations); err != nil {
		return Snapshot{}, err
	}
	snap.TurnCount = len(snap.Turns)
	return snap, nil
}

func decodeHydratedBatch(rec StoryEventRecord, continuations map[string]map[int]map[string]any) (ModelContextBatchEvent, error) {
	ev, err := decodeRaw[ModelContextBatchEvent](rec.Raw)
	if err != nil {
		return ModelContextBatchEvent{}, err
	}
	norm, err := normalizeModelContextBatchEvent(ev)
	if err != nil {
		return ModelContextBatchEvent{}, err
	}
	norm.Messages, err = hydrateModelContextProviderContinuations(norm.Messages, norm.ID, continuations)
	return norm, err
}

func pendingModelContextBatchesForBranch(lines []StoryEventRecord, branchID string, activeAncestry map[string]bool, pendingInputs []PlayerInputAcceptedEvent, continuations map[string]map[int]map[string]any) ([]ModelContextBatchEvent, error) {
	inputOrder, inputs := make(map[string]int, len(pendingInputs)), make(map[string]PlayerInputAcceptedEvent, len(pendingInputs))
	for i, in := range pendingInputs {
		inputOrder[in.ID], inputs[in.ID] = i, in
	}
	res := []ModelContextBatchEvent{}
	for _, rec := range lines {
		if rec.Envelope.Type != StoryEventTypeModelContextBatch || rec.Envelope.BranchID != branchID {
			continue
		}
		norm, err := decodeHydratedBatch(rec, continuations)
		if err != nil {
			return nil, err
		}
		in, pending := inputs[norm.PlayerInputID]
		if !pending {
			continue
		}
		if norm.AgentCommandID != in.AgentCommandID || norm.AgentOperationID != in.AgentOperationID || norm.AgentCycle != in.AgentCycle {
			return nil, fmt.Errorf("%w: pending batch does not match accepted player input", ErrModelContextBatchIdentityConflict)
		}
		if p := strings.TrimSpace(norm.ParentID); p != "" && !activeAncestry[p] {
			continue
		}
		res = append(res, norm)
	}
	sort.SliceStable(res, func(i, j int) bool {
		if l, r := inputOrder[res[i].PlayerInputID], inputOrder[res[j].PlayerInputID]; l != r {
			return l < r
		}
		return res[i].Sequence < res[j].Sequence
	})
	lastSeq := make(map[string]int, len(pendingInputs))
	for _, ev := range res {
		if ev.Sequence != lastSeq[ev.PlayerInputID] {
			return nil, fmt.Errorf("%w: player input %s has a missing or duplicate pending batch sequence", ErrModelContextBatchIdentityConflict, ev.PlayerInputID)
		}
		lastSeq[ev.PlayerInputID]++
	}
	return res, nil
}

func pendingPlayerInputsForBranch(lines []StoryEventRecord, branchID string, activeAncestry map[string]bool) ([]PlayerInputAcceptedEvent, error) {
	consumed := map[string]bool{}
	for _, rec := range lines {
		switch rec.Envelope.Type {
		case StoryEventTypeTurnAbandoned:
			if rec.Envelope.BranchID == branchID {
				ev, err := decodeRaw[TurnAbandonedEvent](rec.Raw)
				if err != nil {
					return nil, err
				}
				consumed[ev.PlayerInputID] = true
			}
		case StoryEventTypeTurn:
			turn, err := decodeRaw[TurnEvent](rec.Raw)
			if err != nil {
				return nil, err
			}
			for _, id := range append([]string{turn.PlayerInputID}, turn.ConsumedPlayerInputIDs...) {
				if id = strings.TrimSpace(id); id != "" {
					consumed[id] = true
				}
			}
		}
	}
	pending := []PlayerInputAcceptedEvent{}
	for _, rec := range lines {
		if rec.Envelope.Type != StoryEventTypePlayerInput || rec.Envelope.BranchID != branchID || consumed[rec.Envelope.ID] {
			continue
		}
		in, err := decodeRaw[PlayerInputAcceptedEvent](rec.Raw)
		if err != nil {
			return nil, err
		}
		if p := strings.TrimSpace(in.ParentID); p == "" || activeAncestry[p] {
			pending = append(pending, in)
		}
	}
	return pending, nil
}

func pendingPlayerInputsFromProjection(inputs []PlayerInputAcceptedEvent, pendingIDs []string) []PlayerInputAcceptedEvent {
	if len(inputs) == 0 || len(pendingIDs) == 0 {
		return []PlayerInputAcceptedEvent{}
	}
	set, res := toStringSet(pendingIDs), make([]PlayerInputAcceptedEvent, 0, len(inputs))
	for _, in := range inputs {
		if set[in.ID] {
			res = append(res, in)
		}
	}
	return res
}

func (s *Store) loadStoryMetaLocked(storyID string) (StoryMeta, error) {
	release, err := s.acquireStoryReadLeaseLocked(storyID)
	if err != nil {
		return StoryMeta{}, err
	}
	defer release()
	h, err := s.refreshStoryJournalLocked(storyID, true)
	if err != nil {
		return StoryMeta{}, err
	}
	meta, err := cloneStoryMeta(h.projection.Meta)
	if err != nil {
		return StoryMeta{}, err
	}
	return normalizeStoryMeta(meta), nil
}

func (s *Store) loadBranchLocked(storyID, branchID string) (StoryMeta, []StoryEventRecord, string, BranchMeta, error) {
	meta, lines, err := s.readStoryRecentLocked(storyID, branchID)
	if err != nil {
		return StoryMeta{}, nil, "", BranchMeta{}, err
	}
	bid, branch, err := resolveBranch(meta, strings.TrimSpace(branchID))
	return meta, lines, bid, branch, err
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
	loaded, err := s.readStoryHistoryForViewLocked(storyID, branchID, "", maxStoryHistoryPageTurns, true, storyHistoryModel)
	if err != nil {
		return StoryMeta{}, nil, err
	}
	loaded.records, _ = trimStoryRecentCacheRecords(handle.projection, loaded.meta, branchID, loaded.records)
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
	bounded, cacheable := trimStoryRecentCacheRecords(handle.projection, meta, branchID, records)
	if !cacheable {
		delete(handle.recent, branchID)
		return nil
	}
	cachedMeta, err := cloneStoryMeta(meta)
	if err != nil {
		return err
	}
	cachedRecords, err := jsonClone(bounded)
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
		for _, ev := range events {
			if ev.Envelope.BranchID == branchID || ev.Envelope.BranchID == "" {
				cached.records = append(cached.records, ev)
			}
		}
		bounded, cacheable := trimStoryRecentCacheRecords(handle.projection, meta, branchID, cached.records)
		if !cacheable {
			delete(handle.recent, branchID)
			continue
		}
		handle.recent[branchID] = storyRecentCache{cursor: cursor, meta: clonedMeta, records: bounded}
	}
}

func trimStoryRecentCacheRecords(proj *storyJournalProjection, meta StoryMeta, branchID string, records []StoryEventRecord) ([]StoryEventRecord, bool) {
	bounded, branch := boundStoryRecentCacheRecords(meta, branchID, records), proj.Branches[branchID]
	if len(bounded) == len(records) || branch == nil || len(branch.PendingPlayerInputIDs) == 0 {
		return bounded, true
	}
	pending, kept := toStringSet(branch.PendingPlayerInputIDs), make(map[string]bool, len(bounded))
	for _, rec := range bounded {
		kept[rec.Envelope.ID] = true
	}
	for _, rec := range records {
		if !kept[rec.Envelope.ID] && ((rec.Envelope.Type == StoryEventTypePlayerInput && pending[rec.Envelope.ID]) ||
			(rec.Envelope.Type == StoryEventTypeModelContextBatch && pending[fmt.Sprint(rec.Raw["player_input_id"])])) {
			return records, false
		}
	}
	return bounded, true
}

func boundStoryRecentCacheRecords(meta StoryMeta, branchID string, records []StoryEventRecord) []StoryEventRecord {
	if len(records) <= storyRecentCacheRecordLimit {
		return records
	}
	branchID = firstNonEmptyString(branchID, meta.CurrentBranch)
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
	for _, activeOnly := range []bool{true, false} {
		for i := len(records) - 1; i >= 0 && kept < storyRecentCacheRecordLimit; i-- {
			if !keep[i] && (!activeOnly || activePath[records[i].Envelope.ID]) {
				keep[i], kept = true, kept+1
			}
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
	if err := s.ensureBranchStatesRebuiltLocked(handle); err != nil {
		return nil, err
	}
	if branchID == "" {
		branchID = handle.projection.Meta.CurrentBranch
	}
	if proj := handle.projection.Branches[branchID]; proj != nil {
		return proj, nil
	}
	return nil, fmt.Errorf("branch does not exist: %s", branchID)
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
		pendingInputs = toStringSet(proj.PendingPlayerInputIDs)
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
			physicalSeen[phys.Location.Cursor] = true
			if !phys.Legacy {
				transactionSeen[phys.Location.Cursor] = true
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
			pathNewestFirst, nextTargetID = append(pathNewestFirst, item), parentIDFromRaw(item.record.Raw)
			if item.record.Envelope.Type == StoryEventTypeTurn {
				turnsFound++
			}
		}
		if view == storyHistoryDisplay && turnsFound >= limit {
			if nextTargetID == "" {
				if after == 0 {
					versionBoundaryFound = true
				} else {
					scanSize = min(storyHistoryScanTransactions, int(after))
				}
			} else if _, found := byID[nextTargetID]; found {
				versionBoundaryFound = true
			} else if node, ok := handle.projection.ModelNodes[nextTargetID]; ok && node.Cursor > 0 && node.Cursor <= after {
				scanSize = min(storyHistoryScanTransactions, int(after-node.Cursor+1))
			} else {
				scanSize = min(storyHistoryScanTransactions, max(1, limit))
			}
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
	tempMeta, tempBranch := meta, meta.Branches[branchID]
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
	filtered := slices.DeleteFunc(snapshot.PendingModelContextBatches, func(b ModelContextBatchEvent) bool { return !pendingIDs[b.PlayerInputID] })
	if len(filtered) == 0 {
		snapshot.PendingModelContextBatches = []ModelContextBatchEvent{}
	} else {
		snapshot.PendingModelContextBatches = filtered
	}
	if view == storyHistoryDisplay {
		for i := range snapshot.Turns {
			if summarizeStoryExecution(&snapshot.Turns[i]) {
				if snapshot.Turns[i].ExecutionCursor, err = encodeCursorJSON(storyHistoryCursor{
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
		if nextCursor, err = encodeCursorJSON(storyHistoryCursor{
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
		page:    StoryHistoryPage{StoryID: storyID, BranchID: branchID, Turns: snapshot.Turns, BeforeCursor: nextCursor, HasMore: hasMore},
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
			parentID := parentIDFromRaw(rec.Raw)
			include = versionKeys[turnVersionKey(rec.Envelope.BranchID, parentID)] || (rec.Envelope.BranchID != branchID && pathIDs[parentID])
		case StoryEventTypeTurnPresentationRevised, StoryEventTypeTurnBackgroundRevised, StoryEventTypeTurnNarrativeRevised, StoryEventTypeTurnDisplayAppended, StoryEventTypeTurnStateRevised:
			include = pathIDs[storyRevisionTurnID(rec)]
		case StoryEventTypeHotChoices:
			include = pathIDs[parentIDFromRaw(rec.Raw)]
		case StoryEventTypePlayerInput, StoryEventTypeTurnInterrupted, StoryEventTypeTurnAbandoned, StoryEventTypeModelContextBatch:
			p := parentIDFromRaw(rec.Raw)
			include = p == "" || pathIDs[p]
		case StoryEventTypeModelContextProviderContinuation:
			ev, _ := decodeRaw[modelContextProviderContinuationEvent](rec.Raw)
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
			seen[key], result = true, append(result, item.record)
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

func decodeStoryHistoryCursor(value string) (storyHistoryCursor, error) {
	c, err := decodeCursorJSON[storyHistoryCursor](value)
	if err != nil || c.Version != storyHistoryCursorVersion || c.Generation == "" || c.BranchID == "" || c.TargetID == "" {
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

func buildTurnVersionIndex(lines []StoryEventRecord) map[string][]TurnVersion {
	res := map[string][]TurnVersion{}
	for _, rec := range lines {
		if rec.Envelope.Type == StoryEventTypeTurn && rec.Envelope.ID != "" && rec.Envelope.BranchID != "" {
			key := turnVersionKey(rec.Envelope.BranchID, parentIDFromRaw(rec.Raw))
			res[key] = append(res[key], TurnVersion{TurnID: rec.Envelope.ID, Ts: rec.Envelope.Ts})
		}
	}
	for k := range res {
		sort.Slice(res[k], func(i, j int) bool { return res[k][i].Ts < res[k][j].Ts })
	}
	return res
}

func turnVersionKey(branchID, parentID string) string { return branchID + "\x00" + parentID }

func initialStoryState() map[string]any {
	return map[string]any{
		"on_stage": []any{}, "actors": map[string]any{}, "actor_archives": map[string]any{},
		"characters": map[string]any{}, "events": []any{}, "scene": map[string]any{},
		"inventory": map[string]any{}, "resources": map[string]any{},
		"world_flags": []any{}, "rules": []any{}, "threads": []any{},
	}
}

func normalizeHotState(hot *HotState) *HotState {
	if hot == nil {
		return nil
	}
	if choices := normalizeChoiceListLimit(hot.Choices, 5); len(choices) > 0 {
		return &HotState{Choices: choices}
	}
	return nil
}

func normalizeChoiceListLimit(input []string, limit int) []string {
	if limit <= 0 {
		limit = 5
	}
	choices, seen := make([]string, 0, len(input)), map[string]bool{}
	for _, c := range input {
		c = strings.TrimSpace(c)
		if key := normalizedChoiceKey(c); key != "" && !seen[key] {
			choices, seen[key] = append(choices, c), true
			if len(choices) >= limit {
				break
			}
		}
	}
	return choices
}

func resolveBranch(meta StoryMeta, branchID string) (string, BranchMeta, error) {
	if branchID == "" {
		branchID = meta.CurrentBranch
	}
	b, ok := meta.Branches[branchID]
	if !ok {
		return "", BranchMeta{}, fmt.Errorf("branch does not exist: %s", branchID)
	}
	return branchID, b, nil
}

func latestHotChoicesForHead(lines []StoryEventRecord, branchID, parentID string) (HotChoicesEvent, bool) {
	var latest HotChoicesEvent
	for _, rec := range lines {
		if rec.Envelope.Type != StoryEventTypeHotChoices || rec.Envelope.BranchID != branchID || parentIDFromRaw(rec.Raw) != parentID {
			continue
		}
		ev, err := decodeRaw[HotChoicesEvent](rec.Raw)
		if err != nil {
			continue
		}
		if ev.Choices = normalizeChoiceListLimit(ev.Choices, 10); len(ev.Choices) > 0 && (latest.ID == "" || ev.Ts >= latest.Ts) {
			latest = ev
		}
	}
	return latest, latest.ID != ""
}

func eventsByID(lines []StoryEventRecord) map[string]StoryEventRecord {
	events := make(map[string]StoryEventRecord, len(lines))
	for _, rec := range lines {
		if rec.Envelope.ID != "" {
			events[rec.Envelope.ID] = rec
		}
	}
	return events
}

func eventPath(head string, events map[string]StoryEventRecord) ([]StoryEventRecord, map[string]bool) {
	rev, inPath := make([]StoryEventRecord, 0), map[string]bool{}
	for id := head; id != ""; {
		rec, ok := events[id]
		if !ok || inPath[id] {
			break
		}
		rev, inPath[id] = append(rev, rec), true
		id = parentIDFromRaw(rec.Raw)
	}
	slices.Reverse(rev)
	return rev, inPath
}

func buildStoryGraph(meta StoryMeta, lines []StoryEventRecord, events map[string]StoryEventRecord, currentPath map[string]bool) StoryGraph {
	headTurns := map[string]bool{}
	for _, b := range meta.Branches {
		if ht := nearestTurnAncestor(b.Head, events); ht != "" {
			headTurns[ht] = true
		}
	}
	nodes := make([]PlotNode, 0)
	for _, rec := range lines {
		if rec.Envelope.Type != StoryEventTypeTurn {
			continue
		}
		turn, err := decodeRaw[TurnEvent](rec.Raw)
		if err != nil {
			continue
		}
		parentID := parentIDFromRaw(rec.Raw)
		if parentID != "" {
			parentID = nearestTurnAncestor(parentID, events)
		}
		terminal, termType, title := false, "", turn.User
		if turn.TerminalOutcome != nil {
			terminal, termType = turn.TerminalOutcome.Terminal, turn.TerminalOutcome.Type
		}
		if turn.UserContextOnly {
			title = turn.Narrative
		}
		nodes = append(nodes, PlotNode{
			ID: turn.ID, ParentID: parentID, BranchID: turn.BranchID, Title: compactText(title, 24), Summary: compactText(turn.Narrative, 72),
			Ts: turn.Ts, Current: currentPath[turn.ID], Head: headTurns[turn.ID], Terminal: terminal, TerminalType: termType,
		})
	}
	return StoryGraph{Nodes: nodes, Branches: branchSummaries(meta)}
}

func nearestTurnAncestor(head string, events map[string]StoryEventRecord) string {
	for id := head; id != ""; {
		rec, ok := events[id]
		if !ok {
			return ""
		}
		if rec.Envelope.Type == StoryEventTypeTurn {
			return id
		}
		id = parentIDFromRaw(rec.Raw)
	}
	return ""
}

func branchSummaries(meta StoryMeta) []BranchSummary {
	res := make([]BranchSummary, 0, len(meta.Branches))
	for id, b := range meta.Branches {
		res = append(res, BranchSummary{ID: id, Head: b.Head, From: b.From, FromEvent: b.FromEvent, Title: b.Title, CreatedAt: b.CreatedAt, Current: id == meta.CurrentBranch})
	}
	sort.Slice(res, func(i, j int) bool {
		if res[i].ID == "main" || res[j].ID == "main" {
			return res[i].ID == "main"
		}
		return res[i].CreatedAt < res[j].CreatedAt
	})
	return res
}

func branchIsTerminal(lines []StoryEventRecord, head string) bool {
	turn := latestTurnForBranchHead(lines, head)
	return turn != nil && turn.TerminalOutcome != nil && turn.TerminalOutcome.Terminal
}

func stateFromPath(path []StoryEventRecord) map[string]any {
	state := initialStoryState()
	for _, rec := range path {
		switch rec.Envelope.Type {
		case StoryEventTypeStateDelta:
			if d, err := decodeRaw[StateDeltaEvent](rec.Raw); err == nil {
				applyStateDeltaToProjection(state, StateDelta{SchemaVersion: d.SchemaVersion, Ops: d.Ops, ActorOps: d.ActorOps})
			}
		case StoryEventTypeTurn:
			if t, err := decodeRaw[TurnEvent](rec.Raw); err == nil {
				applyTurnState(state, t)
			}
		}
	}
	return state
}

func (s *Store) storyDirectorForMeta(meta StoryMeta) StoryDirector {
	rt, tpl := DefaultStoryDirector(), DefaultGamePlanningTemplate()
	if strings.TrimSpace(s.novaDir) != "" {
		if selected, err := NewGamePlanningTemplateLibrary(s.novaDir).Get(meta.PlanningTemplateID); err == nil {
			tpl = selected
		}
	}
	rt.ID, rt.Name, rt.Description = tpl.ID, tpl.Name, tpl.Description
	rt.Strategy.PromptMarkdown = RenderGamePlanningTemplateMarkdown(tpl)
	rt.Strategy.RuleStateConsumptionMode, rt.Strategy.RuleVisibilityMode = meta.CheckSettings.RuleStateConsumptionMode, meta.CheckSettings.RuleVisibilityMode
	rt.ModuleRefs = DefaultStoryDirectorModuleRefs()
	if meta.ModuleRefs != nil {
		rt.ModuleRefs = NormalizeStoryDirectorModuleRefs(*meta.ModuleRefs)
	}
	rt.ResolvedSnapshot = StoryDirectorResolvedSnapshot{}
	return ResolveStoryDirectorModules(s.novaDir, rt)
}

func terminalOutcomeFromRuleResolution(res RuleResolution, turnID, narrative string) *TerminalOutcome {
	if res.TerminalCandidate == nil {
		return nil
	}
	return normalizeTerminalOutcomePointer(&TerminalOutcome{
		Terminal: true, Type: firstNonEmptyString(res.TerminalCandidate.Type, "bad_end"),
		Reason: res.TerminalCandidate.Reason, FinalNarrativeSummary: trimBytes(narrative, maxInteractiveTextBytes),
		CausedByTurnID: turnID, RuleResolutionID: res.ID,
	})
}

func parentIDFromRaw(raw map[string]any) string { return parentIDString(raw["parent_id"]) }

func parentIDString(parentID any) string {
	switch v := parentID.(type) {
	case string:
		return v
	case nil:
		return ""
	default:
		return strings.TrimSpace(fmt.Sprint(v))
	}
}

func compactText(text string, limit int) string {
	text = strings.Join(strings.Fields(strings.TrimSpace(text)), " ")
	if text == "" {
		return "未命名节点"
	}
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	if limit <= 1 {
		return string(runes[:limit])
	}
	return string(runes[:limit-1]) + "…"
}
