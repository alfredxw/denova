package interactive

import (
	"fmt"
	"sort"
	"strings"
)

func (s *Store) StoryContext(storyID, branchID string) (StoryContext, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	meta, snap, err := s.boundedStorySnapshotLocked(storyID, branchID)
	if err != nil {
		return StoryContext{}, err
	}
	if snap.TokenUsageEvents, err = s.readTokenUsageEventsLocked(storyID, snap.BranchID); err != nil {
		return StoryContext{}, err
	}
	return StoryContext{Meta: meta, Snapshot: snap}, nil
}

func (s *Store) Snapshot(storyID, branchID string) (Snapshot, error) {
	ctx, err := s.StoryContext(storyID, branchID)
	return ctx.Snapshot, err
}

func (s *Store) boundedStorySnapshotLocked(storyID, branchID string) (StoryMeta, Snapshot, error) {
	return s.boundedStorySnapshotWithLimitLocked(storyID, branchID, defaultStoryHistoryPageTurns)
}

func (s *Store) boundedStorySnapshotWithLimitLocked(storyID, branchID string, limit int) (StoryMeta, Snapshot, error) {
	return s.storySnapshotForViewLocked(storyID, branchID, limit, storyHistoryModel)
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
		h.projection.Meta.ActorStateSchema = loaded.meta.ActorStateSchema
		h.projection.Meta.StateSchemaInitialization = loaded.meta.StateSchemaInitialization
		if view == storyHistoryModel {
			if err := cacheStoryRecentLoaded(h, snap.BranchID, loaded.meta, loaded.records); err != nil {
				return StoryMeta{}, Snapshot{}, err
			}
		}
	}
	snap.ActorStateSchema, snap.StateSchemaInitialization = loaded.meta.ActorStateSchema, loaded.meta.StateSchemaInitialization
	snap.ContextRevision = loaded.projection.ContextRevision
	snap.State, snap.BranchPlan = cloneStoryState(loaded.projection.State), cloneBranchPlan(loaded.projection.Plan)
	if err := finalizeSnapshotActorState(snap.State, loaded.meta); err != nil {
		return StoryMeta{}, Snapshot{}, err
	}
	snap.TurnCount, snap.TurnStart = loaded.totalTurns, loaded.turnStart
	snap.HistoryBeforeCursor, snap.HasEarlierTurns = loaded.page.BeforeCursor, loaded.page.HasMore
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

func finalizeSnapshotActorState(state map[string]any, meta StoryMeta) error {
	waiting := storyStateSchemaPolicyRequiresOpeningDraft(meta.StateSchemaPolicy) && meta.StateSchemaInitialization != nil && meta.StateSchemaInitialization.Status == StateSchemaInitializationWaitingOpening
	if !waiting {
		if err := applyFrozenMissingInitialActors(state, meta.ActorStateSchema); err != nil {
			return fmt.Errorf("apply frozen initial actors: %w", err)
		}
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
			var turn TurnEvent
			if err := mapToStruct(rec.Raw, &turn); err != nil {
				return Snapshot{}, err
			}
			turn.DisplayEvents = sanitizeDisplayEvents(turn.DisplayEvents)
			if turn.ModelContextMessages, err = hydrateModelContextProviderContinuations(turn.ModelContextMessages, turn.ID, continuations); err != nil {
				return Snapshot{}, err
			}
			if turn.ResolvedPlayerInputContexts, err = normalizeResolvedPlayerInputContexts(turn.ResolvedPlayerInputContexts, turn.BranchID, turn.PlayerInputID, turn.ConsumedPlayerInputIDs); err != nil {
				return Snapshot{}, err
			}
			if versions := turnVersions[turnVersionKey(turn.BranchID, parentIDFromRaw(rec.Raw))]; len(versions) > 1 {
				turn.Versions = append([]TurnVersion(nil), versions...)
				for i, v := range turn.Versions {
					if v.TurnID == turn.ID {
						turn.VersionIdx, turn.Versions[i].Current = i, true
						break
					}
				}
			}
			snap.Turns = append(snap.Turns, turn)
			cur := turn
			snap.CurrentTurn = &cur
			applyTurnState(state, turn)
		case StoryEventTypeStateDelta:
			var d StateDeltaEvent
			if err := mapToStruct(rec.Raw, &d); err != nil {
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
		var ev ModelContextBatchEvent
		if err := mapToStruct(rec.Raw, &ev); err != nil {
			return nil, err
		}
		norm, err := normalizeModelContextBatchEvent(ev)
		if err != nil {
			return nil, err
		}
		if norm.Messages, err = hydrateModelContextProviderContinuations(norm.Messages, norm.ID, continuations); err != nil {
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
				var ev TurnAbandonedEvent
				if err := mapToStruct(rec.Raw, &ev); err != nil {
					return nil, err
				}
				consumed[ev.PlayerInputID] = true
			}
		case StoryEventTypeTurn:
			var turn TurnEvent
			if err := mapToStruct(rec.Raw, &turn); err != nil {
				return nil, err
			}
			if id := strings.TrimSpace(turn.PlayerInputID); id != "" {
				consumed[id] = true
			}
			for _, id := range turn.ConsumedPlayerInputIDs {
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
		var in PlayerInputAcceptedEvent
		if err := mapToStruct(rec.Raw, &in); err != nil {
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
	set := make(map[string]bool, len(pendingIDs))
	for _, id := range pendingIDs {
		if id = strings.TrimSpace(id); id != "" {
			set[id] = true
		}
	}
	res := make([]PlayerInputAcceptedEvent, 0, len(inputs))
	for _, in := range inputs {
		if set[in.ID] {
			res = append(res, in)
		}
	}
	return res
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
		var ev HotChoicesEvent
		if mapToStruct(rec.Raw, &ev) != nil {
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
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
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
		var turn TurnEvent
		if mapToStruct(rec.Raw, &turn) != nil {
			continue
		}
		parentID := parentIDFromRaw(rec.Raw)
		if parentID != "" {
			parentID = nearestTurnAncestor(parentID, events)
		}
		terminal, termType := false, ""
		if turn.TerminalOutcome != nil {
			terminal, termType = turn.TerminalOutcome.Terminal, turn.TerminalOutcome.Type
		}
		title := turn.User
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
			var d StateDeltaEvent
			if mapToStruct(rec.Raw, &d) == nil {
				applyStateDeltaToProjection(state, StateDelta{SchemaVersion: d.SchemaVersion, Ops: d.Ops, ActorOps: d.ActorOps})
			}
		case StoryEventTypeTurn:
			var t TurnEvent
			if mapToStruct(rec.Raw, &t) == nil {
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
	rt.Strategy.RuleStateConsumptionMode = meta.CheckSettings.RuleStateConsumptionMode
	rt.Strategy.RuleVisibilityMode = meta.CheckSettings.RuleVisibilityMode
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
