package interactive

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"denova/internal/agents/sessionjournal"
	interactivestate "denova/internal/interactive/state"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

var ErrAgentTurnIdentityConflict = errors.New("agent turn identity conflict")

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
	if id.CommandID == "" || id.OperationID == "" || id.Cycle <= 0 {
		return DomainCommitIntent{}, fmt.Errorf("%w: command_id, operation_id, and positive cycle are required together", ErrAgentTurnIdentityConflict)
	}
	hash, err := agentTurnRequestHash(req)
	if err != nil {
		return DomainCommitIntent{}, err
	}
	return DomainCommitIntent{Identity: id, Hash: hash, Request: req}, nil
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
		meta, lines, err := s.readStoryRecentLocked(storyID, req.BranchID)
		if err != nil {
			return err
		}
		if lines, err = projectStoryEventOverlays(lines); err != nil {
			return err
		}
		branchID, branch, err := resolveBranch(meta, req.BranchID)
		if err != nil {
			return err
		}
		proj, err := s.storyBranchProjectionLocked(storyID, branchID)
		if err != nil {
			return err
		}
		if existing, delta, found, err := committedAgentTurnForRequest(lines, branchID, req); err != nil {
			return err
		} else if found {
			s.syncStoryIndexProjectionLocked(storyID)
			outTurn, outDelta = existing, delta
			return nil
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
			consumedIDs = make([]string, 0, len(pending))
			hasCur := false
			for _, p := range pending {
				consumedIDs = append(consumedIDs, p.ID)
				hasCur = hasCur || p.ID == playerInput.ID
			}
			if !hasCur {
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
		if strings.TrimSpace(req.ReplaceTurnID) != "" {
			state = cloneStoryState(proj.StateBeforeLatest)
		}
		director := s.storyDirectorForMeta(meta)
		actorState := actorStateSystemFromSnapshot(meta.ActorStateSchema, director.ActorState)
		applyLegacyActorStateAliases(state, meta.ActorStateSchema)
		now := time.Now().UTC().Format(time.RFC3339Nano)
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
			for _, op := range ops {
				if err := validateStateOp(op); err != nil {
					return err
				}
			}
			for _, op := range actorOps {
				if err := validateActorStateOp(op); err != nil {
					return err
				}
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
					V: schemaVersion, Type: StoryEventTypeBranchPlanUpdated, ID: newID("bpu"),
					ParentID: turn.ID, BranchID: turn.BranchID, Ts: turn.Ts, TurnID: turn.ID, Markdown: normalizeBranchPlanMarkdown(*planUpd),
				})
			}
		}
		contEvents, err := newModelContextProviderContinuationEvents(turn.ID, turn.BranchID, turn.Ts, turn.ModelContextMessages)
		if err != nil {
			return err
		}
		newEvents = append(newEvents, contEvents...)
		agentRecs, err := sessionjournal.CheckpointRecords(&s.storyJournals[storyID].projection.AgentSessions, req.Checkpoint, turn.ID)
		if err != nil {
			return err
		}
		if err := s.appendStoryTransactionLocked(storyID, meta, append(newEvents, agentRecs...)...); err != nil {
			return err
		}
		if titleGen {
			slog.InfoContext(context.Background(), fmt.Sprintf("[interactive-story] generated story title from first committed narrative story_id=%s", storyID))
		}
		s.syncStoryIndexProjectionLocked(storyID)
		outTurn, outDelta = turn, delta
		return nil
	})
	return outTurn, outDelta, err
}

func committedAgentTurnForRequest(lines []StoryEventRecord, branchID string, req AppendTurnWithStateRequest) (TurnEvent, *StateDeltaEvent, bool, error) {
	cmdID, opID := strings.TrimSpace(req.AgentCommandID), strings.TrimSpace(req.AgentOperationID)
	if (cmdID != "" || opID != "" || req.AgentCycle != 0) && (cmdID == "" || opID == "" || req.AgentCycle <= 0) {
		return TurnEvent{}, nil, false, fmt.Errorf("%w: command_id, operation_id, and positive cycle are required together", ErrAgentTurnIdentityConflict)
	}
	if cmdID == "" {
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
		var turn TurnEvent
		if err := mapToStruct(rec.Raw, &turn); err != nil {
			return TurnEvent{}, nil, false, fmt.Errorf("decode committed agent turn: %w", err)
		}
		if strings.TrimSpace(turn.AgentCommandID) != cmdID {
			continue
		}
		if turn.BranchID != branchID || strings.TrimSpace(turn.AgentOperationID) != opID || turn.AgentCycle != req.AgentCycle || strings.TrimSpace(turn.AgentCommitHash) == "" || turn.AgentCommitHash != hash {
			return TurnEvent{}, nil, false, fmt.Errorf("%w: command_id=%q existing_operation=%q requested_operation=%q existing_cycle=%d requested_cycle=%d", ErrAgentTurnIdentityConflict, cmdID, turn.AgentOperationID, opID, turn.AgentCycle, req.AgentCycle)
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
	payload := struct {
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
	}
	data, err := json.Marshal(payload)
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
