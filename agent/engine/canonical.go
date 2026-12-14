package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	agenthistory "github.com/alfredxw/denova/agent/context/history"
	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

const (
	messageCheckpointLegacyHashVersion    uint16 = 0
	messageCheckpointCanonicalHashVersion uint16 = 1
)

type inputEnvelope struct {
	Version     uint16                        `json:"version"`
	Context     []agentschema.ContextFragment `json:"context,omitempty"`
	Attachments []agentschema.Attachment      `json:"attachments,omitempty"`
	Goal        *agentschema.GoalMutation     `json:"goal,omitempty"`
	HostData    *agentschema.HostData         `json:"host_data,omitempty"`
}

type PersistedMessageCheckpoint struct {
	Version      uint16                       `json:"version,omitempty"`
	Archive      *agenthistory.HistoryArchive `json:"archive,omitempty"`
	Hash         string                       `json:"hash"`
	MessageCount int                          `json:"message_count"`
	Metadata     json.RawMessage              `json:"metadata,omitempty"`
	Pending      []*agentschema.Message       `json:"pending,omitempty"`
}

func EncodeInput(input agentschema.Input) (json.RawMessage, UserInput, error) {
	if strings.TrimSpace(input.Text) == "" && len(input.Attachments) == 0 {
		return nil, UserInput{}, errors.New("Agent Input requires Text or Attachments")
	}
	if input.HostData != nil && (strings.TrimSpace(input.HostData.Type) == "" || input.HostData.Version == 0 || !json.Valid(input.HostData.Data)) {
		return nil, UserInput{}, errors.New("Agent Input HostData requires Type, Version, and valid JSON Data")
	}
	if err := validateContextFragments(input.Context); err != nil {
		return nil, UserInput{}, err
	}
	encoded, err := json.Marshal(inputEnvelope{
		Version: 1, Context: append([]agentschema.ContextFragment(nil), input.Context...),
		Attachments: agentschema.CloneAttachments(input.Attachments),
		Goal:        agentschema.CloneGoalMutation(input.Goal), HostData: agentschema.CloneHostData(input.HostData),
	})
	if err != nil {
		return nil, UserInput{}, fmt.Errorf("encode Agent Input: %w", err)
	}
	return encoded, UserInput{Text: input.Text, Envelope: encoded}, nil
}

func DecodeInput(input UserInput) (agentschema.Input, error) {
	result := agentschema.Input{Text: input.Text}
	if len(input.Envelope) == 0 {
		return result, nil
	}
	var env inputEnvelope
	if err := json.Unmarshal(input.Envelope, &env); err != nil {
		return agentschema.Input{}, fmt.Errorf("decode Agent Input: %w", err)
	}
	if env.Version != 1 {
		return agentschema.Input{}, fmt.Errorf("unsupported Agent Input version %d", env.Version)
	}
	result.Context = append([]agentschema.ContextFragment(nil), env.Context...)
	result.Attachments = agentschema.CloneAttachments(env.Attachments)
	result.Goal = agentschema.CloneGoalMutation(env.Goal)
	result.HostData = agentschema.CloneHostData(env.HostData)
	return result, nil
}

func transcriptVersion(archive *agenthistory.HistoryArchive) uint16 {
	if archive != nil {
		return 2
	}
	return engineTranscriptVersion
}

func applyClearToTranscript(transcript *engineTranscript, capabilities map[string]json.RawMessage) (agenthistory.ClearState, bool, error) {
	clearState, present, err := agenthistory.ClearStateFrom(capabilities)
	if err != nil || !present || transcript == nil {
		return clearState, present, err
	}
	if clearState.Revision > transcript.ClearRevision {
		transcript.Messages, transcript.Archive = nil, nil
		transcript.ContextState = agenthistory.ContextStateSnapshot{}
		transcript.ClearRevision = clearState.Revision
	}
	return clearState, true, nil
}

func activeCompactionFrom(capabilities map[string]json.RawMessage) (agenthistory.CompactionRecord, bool, error) {
	clear, clearPresent, err := agenthistory.ClearStateFrom(capabilities)
	if err != nil {
		return agenthistory.CompactionRecord{}, false, err
	}
	compact, present, err := agenthistory.CompactionStateFrom(capabilities)
	if err != nil {
		return agenthistory.CompactionRecord{}, false, err
	}
	compact, present = agenthistory.ClearCompaction(compact, present, clear, clearPresent)
	return compact, present, nil
}

func collectTaskCompletionIDs(messages []*agentschema.Message) []string {
	var ids []string
	for _, m := range messages {
		if m != nil && m.TaskCompletion != nil {
			if id := strings.TrimSpace(m.TaskCompletion.CompletionID); id != "" {
				ids = append(ids, id)
			}
		}
	}
	return ids
}

func projectCanonicalWindow(state engineTranscript, capabilities map[string]json.RawMessage) (engineTranscript, error) {
	if state.HistoryHead.Identity == "" && state.Archive == nil {
		return state, nil
	}
	compact, present, err := activeCompactionFrom(capabilities)
	if err != nil {
		return engineTranscript{}, err
	}
	if state.HistoryHead.Identity != "" && present && !compact.Removed {
		state.Messages, state.Archive = agenthistory.ArchiveHistory(state.Messages, state.Archive, compact, state.ContextState)
	}
	if state.Archive != nil && (!present || compact.Removed) {
		return engineTranscript{}, errors.New("canonical archive requires its accepted compaction")
	}
	state.Version = transcriptVersion(state.Archive)
	return state, nil
}

func CanonicalMessageCheckpoint(encoded json.RawMessage) (PersistedMessageCheckpoint, error) {
	state, err := decodeEngineTranscript(encoded)
	if err != nil {
		return PersistedMessageCheckpoint{}, err
	}
	return canonicalMessageCheckpoint(state)
}

func canonicalMessageCheckpoint(state engineTranscript) (PersistedMessageCheckpoint, error) {
	committed := len(state.Messages)
	for i := len(state.Messages) - 1; i >= 0; i-- {
		m := state.Messages[i]
		if m.Role == agentschema.Assistant && len(m.ToolCalls) > 0 {
			if len(state.Messages)-i-1 < len(m.ToolCalls) {
				committed = i
			}
			break
		}
		if m.Role != agentschema.ToolRole {
			break
		}
	}
	hash, err := agentschema.HashCanonicalMessages(state.Messages[:committed])
	if err != nil {
		return PersistedMessageCheckpoint{}, err
	}
	pending := agentschema.CloneMessages(state.Messages[committed:])
	state.Messages = nil
	metadata, err := json.Marshal(state)
	if err != nil {
		return PersistedMessageCheckpoint{}, err
	}
	return PersistedMessageCheckpoint{
		Version: messageCheckpointCanonicalHashVersion, Hash: hash,
		MessageCount: state.Archive.Raw(committed), Archive: state.Archive, Metadata: metadata, Pending: pending,
	}, nil
}

func checkpointHashMatches(cp PersistedMessageCheckpoint, messages []*agentschema.Message) (bool, error) {
	switch cp.Version {
	case messageCheckpointLegacyHashVersion:
		h, err := agentschema.HashCanonical(messages)
		return err == nil && cp.Hash == h, err
	case messageCheckpointCanonicalHashVersion:
		h, err := agentschema.HashCanonicalMessages(messages)
		return err == nil && cp.Hash == h, err
	default:
		return false, nil
	}
}

func ProjectCheckpoint(raw json.RawMessage, capabilities map[string]json.RawMessage) (json.RawMessage, PersistedMessageCheckpoint, error) {
	state, err := decodeEngineTranscript(raw)
	if err != nil {
		return nil, PersistedMessageCheckpoint{}, err
	}
	if state, err = projectCanonicalWindow(state, capabilities); err != nil {
		return nil, PersistedMessageCheckpoint{}, err
	}
	cp, err := canonicalMessageCheckpoint(state)
	if err != nil {
		return nil, PersistedMessageCheckpoint{}, err
	}
	encoded, err := json.Marshal(state)
	return encoded, cp, err
}

func AlignCheckpoint(raw json.RawMessage, previous PersistedMessageCheckpoint, output *DomainCommitState) (json.RawMessage, error) {
	state, err := decodeEngineTranscript(raw)
	if err != nil {
		return nil, err
	}
	if len(previous.Metadata) != 0 {
		var committed engineTranscript
		if err := json.Unmarshal(previous.Metadata, &committed); err != nil {
			return nil, err
		}
		state.HistoryHead = committed.HistoryHead
	}
	if output != nil {
		state.HistoryHead.Revision = ""
		if state.ActiveModelUser == nil {
			state.HistoryHead.Revision = output.Revision
		}
	}
	return json.Marshal(state)
}

func AlignedCanonicalState(raw json.RawMessage, head agentcanonical.CanonicalHistoryHead) (json.RawMessage, bool, error) {
	if len(raw) == 0 {
		return nil, false, nil
	}
	state, err := decodeEngineTranscript(raw)
	if err != nil {
		return nil, false, err
	}
	return append(json.RawMessage(nil), raw...), state.HistoryHead == head, nil
}

type CanonicalCommit struct {
	State         json.RawMessage
	Snapshot      TurnSnapshot
	Checkpoint    PersistedMessageCheckpoint
	CompletionIDs []string
}

func PrepareCanonicalCommit(current json.RawMessage, capabilities map[string]json.RawMessage, update CanonicalUpdate, receipt agentcanonical.CommitReceipt) (CanonicalCommit, error) {
	result := CanonicalCommit{Snapshot: update.Snapshot}
	var state engineTranscript
	var err error
	switch update.Stage {
	case agentcanonical.CommitInput:
		input, err := DecodeInput(result.Snapshot.Input)
		if err != nil {
			return CanonicalCommit{}, err
		}
		if state, err = decodeEngineTranscript(current); err != nil {
			return CanonicalCommit{}, err
		}
		state.DefinitionKey, state.BehaviorKey, state.MaterializedFingerprint, state.PreparationStage = "", "", "", ""
		state.PreparedContext = nil
		state.DefinitionOperationID, state.DefinitionCommandID, state.DefinitionCycle = result.Snapshot.OperationID, result.Snapshot.CommandID, result.Snapshot.Cycle
		state.ContextSequence, state.LastResponseOrdinal = 0, 0
		state.ActiveUserIndex, state.ActiveModelUser = state.Archive.Count(state.Messages), agentschema.UserMessageWithAttachments(input.Text, input.Attachments)
		state.Messages = append(state.Messages, state.ActiveModelUser.Clone())
		state.HostData = agentschema.CloneHostData(input.HostData)
		result.Snapshot.InputCommit = &DomainCommitState{Identity: domainCommitIdentity(result.Snapshot, agentcanonical.CommitInput), Hash: update.Hash, Revision: receipt.Revision}
	case agentcanonical.CommitContext:
		if state, err = decodeEngineTranscript(update.State); err != nil {
			return CanonicalCommit{}, err
		}
	case agentcanonical.CommitOutput:
		result.Snapshot.OutputCommit = &DomainCommitState{Identity: domainCommitIdentity(result.Snapshot, agentcanonical.CommitOutput), Hash: update.Hash, Revision: receipt.Revision}
		raw := update.State
		if len(raw) == 0 {
			raw = current
		}
		if state, err = decodeEngineTranscript(raw); err != nil {
			return CanonicalCommit{}, err
		}
	default:
		return CanonicalCommit{}, fmt.Errorf("unsupported canonical checkpoint stage %q", update.Stage)
	}
	state.HistoryHead.Revision = receipt.Revision
	if update.Stage == agentcanonical.CommitOutput {
		state.HistoryHead.Revision = ""
	}
	states := agentschema.CloneRawStateMap(capabilities)
	for k, v := range update.CapabilityStates {
		states[k] = v
	}
	if state, err = projectCanonicalWindow(state, states); err != nil {
		return CanonicalCommit{}, err
	}
	if err := validateEngineTranscript(&state); err != nil {
		return CanonicalCommit{}, err
	}
	if result.State, err = json.Marshal(state); err != nil {
		return CanonicalCommit{}, err
	}
	if result.Checkpoint, err = canonicalMessageCheckpoint(state); err != nil {
		return CanonicalCommit{}, err
	}
	result.CompletionIDs = collectTaskCompletionIDs(state.Messages)
	return result, nil
}

func expandCanonicalArchive(ctx context.Context, source agentcanonical.CanonicalHistorySource, state engineTranscript) (engineTranscript, error) {
	if source == nil {
		return engineTranscript{}, errors.New("canonical history source is unavailable for compaction removal")
	}
	head, err := source.CanonicalHistoryHead(ctx)
	if err != nil {
		return engineTranscript{}, err
	}
	if head != state.HistoryHead {
		return engineTranscript{}, agentschema.ErrDefinitionMismatch
	}
	messages, err := source.CanonicalMessages(ctx)
	if err != nil {
		return engineTranscript{}, err
	}
	if after, err := source.CanonicalHistoryHead(ctx); err != nil {
		return engineTranscript{}, err
	} else if head != after {
		return engineTranscript{}, agentschema.ErrSessionBusy
	}
	ordered := agentcanonical.CanonicalContextStateOrder(messages)
	if err := agentcanonical.ValidateImportedTranscript(ordered); err != nil {
		return engineTranscript{}, err
	}
	if len(ordered) != state.Archive.Count(state.Messages) {
		return engineTranscript{}, agentschema.ErrDefinitionMismatch
	}
	state.Messages, state.Archive, state.Version = ordered, nil, engineTranscriptVersion
	return state, nil
}

func (engine *Engine) restorePendingToolBatch(ctx context.Context, request Request, prepared *preparedDefinition, state *engineTranscript, emit EventSink) error {
	if request.Journal == nil {
		return nil
	}
	cp, err := CanonicalMessageCheckpoint(request.Snapshot.State)
	if err != nil || len(cp.Pending) == 0 {
		return err
	}
	assistant := cp.Pending[0]
	if assistant.Role != agentschema.Assistant || len(assistant.ToolCalls) == 0 || assistant.AgentMeta == nil || assistant.AgentMeta.ModelResponseOrdinal < 1 {
		return errors.New("pending tool checkpoint is missing assistant calls or response identity")
	}
	scope, err := agentsession.CanonicalKey(engine.key)
	if err != nil {
		return err
	}
	ns := agentexecution.RootToolNamespace(agentexecution.InvocationIdentity{Scope: scope, OperationID: request.Snapshot.OperationID, Cycle: request.Snapshot.Cycle}, prepared.definition.Name)
	facts := request.Journal.ToolFacts()
	batch := []*agentschema.Message{assistant.Clone()}
	for i, call := range assistant.ToolCalls {
		fact, found := facts[agentexecution.ExecutionIDForNamespace(ns, assistant.AgentMeta.ModelResponseOrdinal, i)]
		res := agenttool.SyntheticToolResult(agentschema.ToolResultSkipped, agentschema.ToolSyntheticSteeringBeforeStart, "The tool did not start before execution stopped. No effect was applied.")
		if found && fact.Result != nil {
			res = *fact.Result
		} else if found && fact.Started {
			if fact.Descriptor == nil || fact.Descriptor.MutationScope != agenttool.ToolMutationNone {
				return errors.New("unverified tool effect cannot enter model execution")
			}
			res = agenttool.SyntheticToolResult(agentschema.ToolResultSkipped, agentschema.ToolSyntheticSteeringInterrupted, "The read or wait stopped without a confirmed result. It may be requested again if still needed.")
		}
		batch = append(batch, agentschema.ToolMessage(res, call.ID, agentschema.WithToolName(call.Function.Name)))
	}
	state.Messages = append(agentschema.CloneMessages(state.Messages[:cp.MessageCount]), batch...)
	seq := prepared.contextSequence
	prepared.contextSequence++
	encoded, err := encodeEngineTranscriptState(*prepared, state.Messages, state.ActiveModelUser, state.ActiveUserIndex)
	if err != nil {
		return err
	}
	if err := engine.commitCanonicalContext(ctx, request, prepared.definition.Canonical, seq, batch, TranscriptUpdated{State: encoded}); err != nil {
		return err
	}
	return emit(TranscriptUpdated{State: encoded})
}

func RestoreCanonicalCheckpoint(ctx context.Context, cp PersistedMessageCheckpoint, head agentcanonical.CanonicalHistoryHead, source agentcanonical.CanonicalHistorySource) (json.RawMessage, bool, error) {
	if len(cp.Metadata) == 0 || cp.Hash == "" {
		return nil, false, nil
	}
	if cp.Version != messageCheckpointLegacyHashVersion && cp.Version != messageCheckpointCanonicalHashVersion {
		declineCanonicalCheckpoint(ctx, head, cp, "unsupported checkpoint version", fmt.Errorf("%w: unsupported message checkpoint version %d", agentcanonical.ErrInvalidCanonicalMessages, cp.Version))
		return nil, false, nil
	}
	var state engineTranscript
	if err := json.Unmarshal(cp.Metadata, &state); err != nil {
		return nil, false, err
	}
	if state.HistoryHead != head {
		return nil, false, nil
	}
	state.Messages = nil
	count := 0
	appendMsg := func(m *agentschema.Message) {
		if cp.Archive.Contains(count) {
			state.Messages = append(state.Messages, m)
		}
		count++
	}
	var pendingUser *agentschema.Message
	visit := func(m *agentschema.Message) error {
		if pendingUser != nil && !agenthistory.IsContextStateMessage(m) {
			appendMsg(pendingUser)
			pendingUser = nil
		}
		if m != nil && m.Role == agentschema.User && !agenthistory.IsContextStateMessage(m) && !agentschema.IsAgentContinuationMessage(m) {
			pendingUser = m
			return nil
		}
		appendMsg(m)
		return nil
	}
	if window, ok := source.(agentcanonical.CanonicalHistoryWindow); ok {
		msgs, err := window.ReadCanonicalWindow(ctx, cp.MessageCount, cp.Archive)
		if err != nil {
			if errors.Is(err, agentcanonical.ErrInvalidCanonicalMessages) {
				declineCanonicalCheckpoint(ctx, head, cp, "window coordinates changed", err)
				return nil, false, nil
			}
			return nil, false, err
		}
		state.Messages, count = msgs, cp.MessageCount
	} else if visitor, ok := source.(agentcanonical.CanonicalHistoryVisitor); ok {
		if err := visitor.VisitCanonicalMessages(ctx, visit); err != nil {
			return nil, false, err
		}
	} else {
		msgs, err := source.CanonicalMessages(ctx)
		if err != nil {
			return nil, false, err
		}
		for _, m := range msgs {
			if err := visit(m); err != nil {
				return nil, false, err
			}
		}
	}
	if pendingUser != nil {
		appendMsg(pendingUser)
	}
	if count != cp.MessageCount {
		declineCanonicalCheckpoint(ctx, head, cp, "message count changed", fmt.Errorf("%w: aligned checkpoint message count changed (%d != %d)", agentcanonical.ErrInvalidCanonicalMessages, count, cp.MessageCount))
		return nil, false, nil
	}
	if matched, err := checkpointHashMatches(cp, state.Messages); err != nil {
		return nil, false, err
	} else if !matched {
		declineCanonicalCheckpoint(ctx, head, cp, "content changed", fmt.Errorf("%w: aligned checkpoint content changed", agentcanonical.ErrInvalidCanonicalMessages))
		return nil, false, nil
	}
	state.Messages = append(state.Messages, agentschema.CloneMessages(cp.Pending)...)
	if err := validateEngineTranscript(&state); err != nil {
		return nil, false, err
	}
	encoded, err := json.Marshal(state)
	return encoded, err == nil, err
}

func declineCanonicalCheckpoint(ctx context.Context, head agentcanonical.CanonicalHistoryHead, cp PersistedMessageCheckpoint, reason string, err error) {
	slog.WarnContext(ctx, "canonical Agent checkpoint declined; rebuilding from the canonical journal",
		"reason", reason, "history_identity", head.Identity, "history_revision", head.Revision,
		"checkpoint_message_count", cp.MessageCount, "checkpoint_has_archive", cp.Archive != nil,
		"checkpoint_pending_messages", len(cp.Pending), "error", err)
}

type CanonicalImportRequest struct {
	Session         agentsession.Key
	Messages        []*agentschema.Message
	Head            agentcanonical.CanonicalHistoryHead
	State           json.RawMessage
	Checkpoint      PersistedMessageCheckpoint
	Capabilities    map[string]json.RawMessage
	Active          bool
	OutputCommitted bool
	Canonical       bool
}

type CanonicalImport struct {
	State         json.RawMessage
	Checkpoint    PersistedMessageCheckpoint
	Invalidated   []string
	CompletionIDs []string
	Persist       bool
}

func PrepareCanonicalImport(ctx context.Context, req CanonicalImportRequest) (CanonicalImport, error) {
	ordered := agentcanonical.CanonicalContextStateOrder(req.Messages)
	if err := agentcanonical.ValidateImportedTranscript(ordered); err != nil {
		return CanonicalImport{}, fmt.Errorf("%w: %v", agentcanonical.ErrInvalidCanonicalMessages, err)
	}
	contextState, err := agenthistory.RebuildContextStateSnapshot(ordered)
	if err != nil {
		return CanonicalImport{}, fmt.Errorf("%w: %v", agentcanonical.ErrInvalidCanonicalMessages, err)
	}
	result := CanonicalImport{}
	caps := agentschema.CloneRawStateMap(req.Capabilities)
	hadCurrent := len(req.State) != 0
	currentCount, currentMatches, currentCompatible := 0, false, false
	if hadCurrent {
		cur, err := decodeEngineTranscript(req.State)
		if err != nil {
			return CanonicalImport{}, err
		}
		currentCount = cur.Archive.Count(cur.Messages)
		if currentCount <= len(ordered) && (req.Head.Identity == "" || cur.HistoryHead.Identity == "" || req.Head.Identity == cur.HistoryHead.Identity) {
			curHash, err := agentschema.HashCanonicalMessages(cur.Messages)
			if err != nil {
				return CanonicalImport{}, err
			}
			prefix, err := cur.Archive.SelectMessages(ordered[:currentCount])
			if err != nil {
				return CanonicalImport{}, err
			}
			prefHash, err := agentschema.HashCanonicalMessages(prefix)
			if err != nil {
				return CanonicalImport{}, err
			}
			currentCompatible = curHash == prefHash
			currentMatches = currentCompatible && currentCount == len(ordered)
		}
	}
	hadCP, cpCompatible := strings.TrimSpace(req.Checkpoint.Hash) != "", false
	var meta engineTranscript
	if len(req.Checkpoint.Metadata) != 0 {
		if err := json.Unmarshal(req.Checkpoint.Metadata, &meta); err != nil {
			return CanonicalImport{}, err
		}
	}
	if hadCP && req.Checkpoint.MessageCount <= len(ordered) && (req.Head.Identity == "" || meta.HistoryHead.Identity == "" || req.Head.Identity == meta.HistoryHead.Identity) {
		prefix, err := req.Checkpoint.Archive.SelectMessages(ordered[:req.Checkpoint.MessageCount])
		if err != nil {
			return CanonicalImport{}, err
		}
		if cpCompatible, err = checkpointHashMatches(req.Checkpoint, prefix); err != nil {
			return CanonicalImport{}, err
		}
	}
	if req.Active && hadCP && !cpCompatible && !req.OutputCommitted {
		return CanonicalImport{}, fmt.Errorf("%w: canonical history changed under an unfinished Run (imported=%d checkpoint=%d)", agentcanonical.ErrInvalidCanonicalMessages, len(ordered), req.Checkpoint.MessageCount)
	}
	if (hadCurrent || hadCP) && !currentCompatible && !cpCompatible {
		for _, capKey := range []string{agenthistory.ClearCapability, "agent.cleanup", agenthistory.ElisionCapability, agenthistory.CompactionCapability, agenthistory.CompactionHealthCapability} {
			if _, ok := caps[capKey]; ok {
				result.Invalidated = append(result.Invalidated, capKey)
			}
		}
		if len(result.Invalidated) > 0 {
			comp, _, compErr := agenthistory.CompactionStateFrom(caps)
			slog.InfoContext(ctx, "invalidating Agent history-dependent capabilities after canonical history changed",
				"session_namespace", req.Session.Namespace, "session_id", req.Session.ID,
				"reason", "canonical_history_prefix_mismatch", "capabilities", result.Invalidated,
				"compaction_id", comp.ID, "compaction_decode_error", compErr, "message_count", len(ordered))
			for _, capKey := range result.Invalidated {
				delete(caps, capKey)
			}
		}
	}
	next := engineTranscript{Version: engineTranscriptVersion, Messages: agentschema.CloneMessages(ordered), ContextState: contextState}
	if req.Active && len(req.Checkpoint.Metadata) != 0 {
		if err := json.Unmarshal(req.Checkpoint.Metadata, &next); err != nil {
			return CanonicalImport{}, err
		}
		next.Archive, next.Messages = nil, agentschema.CloneMessages(ordered)
		if req.OutputCommitted {
			next.ActiveModelUser, next.ActiveUserIndex, next.ContextState = nil, 0, contextState
		} else {
			next.Messages = append(next.Messages, agentschema.CloneMessages(req.Checkpoint.Pending)...)
		}
	}
	next.HistoryHead = req.Head
	if req.Canonical && req.Head.Identity != "" {
		compact, present, err := activeCompactionFrom(caps)
		if err != nil {
			return CanonicalImport{}, err
		}
		if present {
			next.Messages, next.Archive = agenthistory.ArchiveHistory(next.Messages, nil, compact, next.ContextState)
			next.Version = transcriptVersion(next.Archive)
		}
	}
	if err := validateEngineTranscript(&next); err != nil {
		return CanonicalImport{}, err
	}
	if result.State, err = json.Marshal(next); err != nil {
		return CanonicalImport{}, fmt.Errorf("encode canonical Agent messages: %w", err)
	}
	result.Persist = req.Canonical || !currentMatches
	if result.Checkpoint, err = canonicalMessageCheckpoint(next); err != nil {
		return CanonicalImport{}, err
	}
	result.CompletionIDs = collectTaskCompletionIDs(ordered)
	return result, nil
}
