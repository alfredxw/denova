package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	agenthistory "github.com/alfredxw/denova/agent/context/history"
	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentgoal "github.com/alfredxw/denova/agent/engine/goal"
	agentmiddleware "github.com/alfredxw/denova/agent/engine/middleware"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentmodel "github.com/alfredxw/denova/agent/model"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
	agenttool "github.com/alfredxw/denova/agent/tool"
	agentpermission "github.com/alfredxw/denova/agent/tool/permission"
)

func (engine *Engine) prepareRequest(snap TurnSnapshot, input agentschema.Input, reason TurnReason, state engineTranscript, comp *agenthistory.CompactionState) PrepareRequest {
	return PrepareRequest{
		Session: agentschema.SessionView{Key: engine.key, Revision: snap.ContextCursor},
		Run:     runViewForTurn(snap), Input: input, Reason: reason,
		DefinitionKey: state.DefinitionKey, BehaviorKey: state.BehaviorKey,
		HostData: agentschema.CloneHostData(input.HostData), Compaction: comp,
	}
}

func (engine *Engine) EnsureInputMaterialized(ctx context.Context, journal CanonicalHost, snap TurnSnapshot) (*DomainCommitState, error) {
	input, err := DecodeInput(snap.Input)
	if err != nil {
		return nil, err
	}
	input.IdempotencyKey = snap.CommandID
	reason, err := turnReasonForSnapshot(snap)
	if err != nil {
		return nil, err
	}
	adapter, err := engine.source.CanonicalInput(ctx, engine.prepareRequest(snap, input, reason, engineTranscript{}, nil))
	if err != nil {
		return nil, fmt.Errorf("resolve canonical Agent input: %w", err)
	}
	if adapter == nil {
		return nil, nil
	}
	hash, err := canonicalInputHash(input, adapter.Identity())
	if err != nil {
		return nil, err
	}
	id := canonicalCommitIdentity(engine.key, snap, agentcanonical.CommitInput)
	var receipt agentcanonical.CommitReceipt
	err = commitCheckpoint(ctx, journal, CanonicalUpdate{Stage: agentcanonical.CommitInput, Snapshot: snap, Hash: hash}, func(cp agentcanonical.CanonicalCheckpoint) error {
		receipt, err = adapter.MaterializeInput(ctx, agentcanonical.InputCommitRequest{Identity: id, Hash: hash, Input: input, Checkpoint: cp})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("materialize canonical Agent input: %w", err)
	}
	rev := strings.TrimSpace(receipt.Revision)
	if rev == "" {
		return nil, errors.New("materialize canonical Agent input returned an empty revision")
	}
	return &DomainCommitState{Identity: domainCommitIdentity(snap, agentcanonical.CommitInput), Hash: hash, Revision: rev}, nil
}

func canonicalInputHash(input agentschema.Input, adapter agentschema.CapabilityIdentity) (string, error) {
	if err := adapter.Validate("Canonical"); err != nil {
		return "", err
	}
	return agentschema.HashCanonical(struct {
		Version uint16
		Adapter agentschema.CapabilityIdentity
		Input   agentschema.Input
	}{2, adapter, input})
}

func (engine *Engine) verifyCanonicalInputCommit(snap TurnSnapshot, input agentschema.Input, adapter agentcanonical.CanonicalAdapter) error {
	commit := snap.InputCommit
	if adapter == nil {
		if commit != nil {
			return fmt.Errorf("%w: canonical Agent input was committed but the prepared Definition has no Canonical Adapter", agentschema.ErrDefinitionMismatch)
		}
		return nil
	}
	if commit == nil {
		return fmt.Errorf("%w: prepared Definition requires a canonical Agent input receipt", ErrDomainCommitRejected)
	}
	if commit.Identity != domainCommitIdentity(snap, agentcanonical.CommitInput) {
		return fmt.Errorf("%w: canonical Agent input receipt identity does not match the active cycle", ErrDomainCommitRejected)
	}
	wantHash, err := canonicalInputHash(input, adapter.Identity())
	if err != nil {
		return err
	}
	if commit.Hash != wantHash || strings.TrimSpace(commit.Revision) == "" {
		return fmt.Errorf("%w: canonical Agent input receipt does not match the prepared Definition", agentschema.ErrDefinitionMismatch)
	}
	return nil
}

type committedOutput struct {
	output            *agentschema.Message
	canonicalMessages []*agentschema.Message
}

type commitOutputMode uint8

const (
	commitOutputAssistant commitOutputMode = iota
	commitOutputToolCompleted
)

func (engine *Engine) resumeCommittedOutput(ctx context.Context, req Request, input agentschema.Input, prepared preparedDefinition, state engineTranscript, emit EventSink) (Result, error) {
	commit := req.Snapshot.OutputCommit
	if commit.Identity != domainCommitIdentity(req.Snapshot, agentcanonical.CommitOutput) || commit.Revision == "" {
		return Result{}, errors.New("persisted output commit does not belong to this Agent cycle")
	}
	return engine.settleCommittedOutput(ctx, req, input, prepared, state, emit)
}

func (engine *Engine) settleCommittedOutput(ctx context.Context, req Request, input agentschema.Input, prepared preparedDefinition, state engineTranscript, emit EventSink) (Result, error) {
	if len(state.Messages) == 0 || state.Messages[len(state.Messages)-1] == nil {
		return Result{}, errors.New("committed Agent output is missing its canonical messages")
	}
	last := state.Messages[len(state.Messages)-1]
	var final *agentschema.Message
	switch {
	case last.Role == agentschema.Assistant && len(last.ToolCalls) == 0:
		final = last
	case last.Role == agentschema.ToolRole:
		if err := agentcanonical.ValidateImportedTranscript(state.Messages); err != nil {
			return Result{}, fmt.Errorf("committed tool-completed Agent output is invalid: %w", err)
		}
		cycle := trailingCycleMessages(state.Messages)
		var lastAsst *agentschema.Message
		for i := len(cycle) - 1; i >= 0; i-- {
			if cycle[i] != nil && cycle[i].Role == agentschema.Assistant {
				lastAsst = cycle[i]
				break
			}
		}
		if lastAsst == nil {
			return Result{}, errors.New("committed tool-completed Agent output is missing an assistant message")
		}
		final = toolCompletedOutputSummary(cycle, lastAsst)
	default:
		return Result{}, errors.New("committed Agent output is missing a final assistant message")
	}
	return engine.finalizeOutput(ctx, req, input, prepared, newCapabilityStateClient(req.Snapshot.Capabilities, emit), nil, final, state.Messages, emit)
}

func trailingCycleMessages(msgs []*agentschema.Message) []*agentschema.Message {
	for i := len(msgs) - 1; i >= 0; i-- {
		if m := msgs[i]; m != nil && m.Role == agentschema.User && !agenthistory.IsContextStateMessage(m) && !agentschema.IsAgentContinuationMessage(m) && m.TaskCompletion == nil {
			return msgs[i+1:]
		}
	}
	return msgs
}

func (engine *Engine) commitCanonicalOutput(ctx context.Context, req Request, msg *agentschema.Message, msgs []*agentschema.Message, activeUserIdx int, adapter agentcanonical.CanonicalAdapter, mode commitOutputMode) (committedOutput, error) {
	if adapter == nil {
		return committedOutput{output: agentschema.CloneMessage(msg)}, nil
	}
	byTool := mode == commitOutputToolCompleted
	id := canonicalCommitIdentity(engine.key, req.Snapshot, agentcanonical.CommitOutput)
	hash, err := agentschema.HashCanonical(struct {
		Version uint16
		Message agentschema.Message
	}{1, *agentschema.CloneMessage(msg)})
	if err != nil {
		return committedOutput{}, err
	}
	var receipt agentcanonical.OutputCommitReceipt
	err = commitCheckpoint(ctx, req.Journal, CanonicalUpdate{Stage: agentcanonical.CommitOutput, Snapshot: req.Snapshot, Hash: hash}, func(cp agentcanonical.CanonicalCheckpoint) error {
		receipt, err = adapter.CommitOutput(ctx, agentcanonical.OutputCommitRequest{
			Identity: id, Hash: hash, Message: *agentschema.CloneMessage(msg), CompletedByTool: byTool,
			ContextMessages: agentschema.CloneMessages(msgs), ActiveUserIndex: activeUserIdx, Checkpoint: cp,
		})
		return err
	})
	if err != nil {
		return committedOutput{}, fmt.Errorf("commit canonical Agent output: %w", err)
	}
	if strings.TrimSpace(receipt.Revision) == "" {
		return committedOutput{}, errors.New("commit canonical Agent output returned an empty revision")
	}
	eff := agentschema.CloneMessage(msg)
	if receipt.Transcript != nil {
		if eff.Content != receipt.Transcript.Content || eff.ReasoningContent != receipt.Transcript.Thinking {
			eff.Extra = agentschema.ClearProviderContinuation(eff.Extra)
		}
		eff.Content, eff.ReasoningContent = receipt.Transcript.Content, receipt.Transcript.Thinking
	}
	var canon []*agentschema.Message
	if receipt.Transcript != nil && receipt.Transcript.ContextMessages != nil {
		canon = receipt.Transcript.ContextMessages
		sameLen := len(canon) == len(msgs)
		legacyTail := byTool && len(canon) == len(msgs)+1 && canon[len(canon)-1] != nil && canon[len(canon)-1].Role == agentschema.Assistant && len(canon[len(canon)-1].ToolCalls) == 0
		if !sameLen && !legacyTail {
			return committedOutput{}, errors.New("canonical output projection changed active history coordinates")
		}
		if err := agentcanonical.ValidateImportedTranscript(canon); err != nil {
			return committedOutput{}, fmt.Errorf("invalid canonical output transcript: %w", err)
		}
		if !byTool && (len(canon) == 0 || canon[len(canon)-1].Role != agentschema.Assistant) {
			return committedOutput{}, errors.New("canonical output transcript requires a final assistant message")
		}
		if byTool && sameLen && (len(canon) == 0 || canon[len(canon)-1].Role != agentschema.ToolRole) {
			return committedOutput{}, errors.New("tool-completed canonical output transcript must end with a tool result")
		}
	}
	return committedOutput{output: eff, canonicalMessages: canon}, nil
}

func (engine *Engine) commitCanonicalContext(ctx context.Context, req Request, adapter agentcanonical.CanonicalAdapter, seq int, msgs []*agentschema.Message, cpState TranscriptUpdated) error {
	ctxAdapter, ok := adapter.(agentcanonical.CanonicalContextAdapter)
	if !ok || len(msgs) == 0 {
		return nil
	}
	if err := agentcanonical.ValidateContextCommitMessages(msgs); err != nil {
		return err
	}
	vals := make([]agentschema.Message, len(msgs))
	for i, m := range msgs {
		if m == nil {
			return fmt.Errorf("canonical context message %d is nil", i)
		}
		vals[i] = *m.Clone()
	}
	var receipt agentcanonical.CommitReceipt
	err := commitCheckpoint(ctx, req.Journal, CanonicalUpdate{Stage: agentcanonical.CommitContext, Snapshot: req.Snapshot, State: cpState.State, CapabilityStates: cpState.CapabilityStates}, func(cp agentcanonical.CanonicalCheckpoint) error {
		var err error
		receipt, err = ctxAdapter.CommitContext(ctx, agentcanonical.ContextCommitRequest{
			Identity: canonicalCommitIdentity(engine.key, req.Snapshot, agentcanonical.CommitContext), Sequence: seq, Messages: vals, Checkpoint: cp,
		})
		return err
	})
	if err != nil {
		return fmt.Errorf("commit canonical Agent context: %w", err)
	}
	if strings.TrimSpace(receipt.Revision) == "" {
		return errors.New("commit canonical Agent context returned an empty revision")
	}
	return nil
}

func canonicalCommitIdentity(key agentsession.Key, snap TurnSnapshot, stage agentcanonical.CommitStage) agentcanonical.CommitIdentity {
	return agentcanonical.CommitIdentity{Session: key, CommandID: snap.CommandID, RunID: snap.OperationID, Cycle: snap.Cycle, Stage: stage}
}

func domainCommitIdentity(snap TurnSnapshot, stage agentcanonical.CommitStage) DomainCommitIdentity {
	return DomainCommitIdentity{CommandID: snap.CommandID, OperationID: snap.OperationID, Cycle: snap.Cycle, Stage: stage}
}

func (engine *Engine) ResolveInteraction(ctx context.Context, snap TurnSnapshot, inter InteractionSnapshot, resp agentinteraction.InteractionResponse) (agentinteraction.InteractionResolution, error) {
	input, err := DecodeInput(snap.Input)
	if err != nil {
		return agentinteraction.InteractionResolution{}, err
	}
	input.IdempotencyKey = snap.CommandID
	hist, err := decodeHistoryState(snap.State, snap.Capabilities, false)
	if err != nil {
		return agentinteraction.InteractionResolution{}, err
	}
	transcript := hist.transcript
	prepReq := engine.prepareRequest(snap, input, TurnReasonInteraction, transcript, agenthistory.CompactionStatePointer(hist.comp, hist.compPresent))
	prepared, err := prepareDefinitionBase(ctx, engine.source, prepReq)
	if err != nil {
		return agentinteraction.InteractionResolution{}, err
	}
	if err := checkDefinitionIdentity(transcript, prepared); err != nil {
		return agentinteraction.InteractionResolution{}, err
	}
	// Decode header first so legacy persisted Ask JSON with object-typed prompts resolves via ResolvePersistedStandardAsk.
	var header struct {
		ID         string                                   `json:"id"`
		Kind       agentinteraction.InteractionKind         `json:"kind"`
		Permission *agentinteraction.PermissionPresentation `json:"permission,omitempty"`
	}
	if err := json.Unmarshal(inter.Request, &header); err != nil {
		return agentinteraction.InteractionResolution{}, fmt.Errorf("decode Interaction request header: %w", err)
	}
	if header.ID != inter.ID {
		return agentinteraction.InteractionResolution{}, agentschema.ErrInteractionStale
	}
	policy := agentinteraction.EffectiveInteractionPolicy(prepared.definition.Interaction)
	if header.Kind == agentinteraction.InteractionAsk && agentinteraction.IsStandardInteractionPolicy(policy) {
		return agentinteraction.ResolvePersistedStandardAsk(inter.Request, resp)
	}
	toolBound := header.Kind == agentinteraction.InteractionPermission && header.Permission != nil && header.Permission.ToolDefinitionHash != ""
	if toolBound {
		if err := materializeDefinitionTools(ctx, prepReq, &prepared); err != nil {
			return agentinteraction.InteractionResolution{}, err
		}
		if err := engine.applyGoalPreparation(ctx, Request{Snapshot: snap}, &prepared); err != nil {
			return agentinteraction.InteractionResolution{}, err
		}
	} else {
		if err := engine.materializeCycleCapabilities(ctx, prepReq, snap, transcript.PreparedContext, &prepared); err != nil {
			return agentinteraction.InteractionResolution{}, err
		}
		mat, err := materializedDefinitionFingerprint(prepared)
		if err != nil {
			return agentinteraction.InteractionResolution{}, err
		}
		if transcript.PreparationStage == enginePreparationMaterialized && transcript.MaterializedFingerprint != mat {
			return agentinteraction.InteractionResolution{}, fmt.Errorf("%w: interaction materialized Definition changed (previous=%s current=%s)", agentschema.ErrDefinitionMismatch, transcript.MaterializedFingerprint, mat)
		}
	}
	var interactionReq agentinteraction.InteractionRequest
	if err := json.Unmarshal(inter.Request, &interactionReq); err != nil {
		return agentinteraction.InteractionResolution{}, fmt.Errorf("decode Interaction request: %w", err)
	}
	if interactionReq.ID != inter.ID {
		return agentinteraction.InteractionResolution{}, agentschema.ErrInteractionStale
	}
	var descriptor agenttool.ToolDescriptor
	if interactionReq.Kind == agentinteraction.InteractionPermission {
		pres := interactionReq.Permission
		if pres == nil {
			return agentinteraction.InteractionResolution{}, errors.New("Permission Interaction has no presentation")
		}
		found := false
		for _, tool := range prepared.toolSnapshots {
			if tool.Info.Name != pres.Tool {
				continue
			}
			if toolBound {
				hash, err := agentschema.HashCanonical(tool)
				if err != nil {
					return agentinteraction.InteractionResolution{}, err
				}
				if hash != pres.ToolDefinitionHash {
					return agentinteraction.InteractionResolution{}, fmt.Errorf("%w: permission tool %q changed", agentschema.ErrDefinitionMismatch, pres.Tool)
				}
			}
			descriptor, found = tool.Descriptor, true
			break
		}
		if !found {
			return agentinteraction.InteractionResolution{}, fmt.Errorf("%w: permission tool %q is unavailable", agentschema.ErrDefinitionMismatch, pres.Tool)
		}
	}
	resolution, err := policy.Resolve(ctx, interactionReq, resp)
	if err != nil {
		return agentinteraction.InteractionResolution{}, err
	}
	if interactionReq.Kind == agentinteraction.InteractionPermission {
		pres := interactionReq.Permission
		if resolution.Cancelled {
			resolution.Permission = agentinteraction.PermissionDeny
			return resolution, nil
		}
		if resolution.Permission == agentinteraction.PermissionRemember && !pres.CanRemember {
			return agentinteraction.InteractionResolution{}, errors.New("Permission Interaction cannot remember this request")
		}
		resolved, err := agentpermission.EffectivePermissionPolicy(prepared.definition.Permission).Resolve(ctx, agentpermission.PermissionResolveRequest{
			Request: agentpermission.PermissionRequest{
				Session: agentschema.SessionView{Key: engine.key, Revision: snap.ContextCursor},
				Run:     runViewForTurn(snap), CallID: pres.CallID, Tool: pres.Tool,
				Arguments: append(json.RawMessage(nil), pres.Arguments...), Descriptor: descriptor,
			},
			Resolution: resolution,
		})
		if err != nil {
			return agentinteraction.InteractionResolution{}, err
		}
		switch resolution.Permission {
		case agentinteraction.PermissionAllowOnce:
			if !resolved.Allowed || resolved.Remembered {
				return agentinteraction.InteractionResolution{}, errors.New("Permission Policy returned an inconsistent allow-once decision")
			}
		case agentinteraction.PermissionRemember:
			if !resolved.Allowed || !resolved.Remembered {
				return agentinteraction.InteractionResolution{}, errors.New("Permission Policy returned success before the remembered rule was durable")
			}
		case agentinteraction.PermissionDeny:
			if resolved.Allowed || resolved.Remembered {
				return agentinteraction.InteractionResolution{}, errors.New("Permission Policy returned an inconsistent deny decision")
			}
		default:
			return agentinteraction.InteractionResolution{}, errors.New("Permission Policy received an invalid resolution")
		}
	}
	return resolution, nil
}

func (engine *Engine) PrepareAdmission(ctx context.Context, snap TurnSnapshot) ([]CapabilityState, error) {
	input, err := DecodeInput(snap.Input)
	if err != nil || input.Goal == nil {
		return nil, err
	}
	input.IdempotencyKey = snap.CommandID
	transcript, err := decodeEngineTranscript(snap.State)
	if err != nil {
		return nil, err
	}
	reason, err := turnReasonForSnapshot(snap)
	if err != nil {
		return nil, err
	}
	prepared, err := prepareDefinitionBase(ctx, engine.source, engine.prepareRequest(snap, input, reason, transcript, nil))
	if err != nil {
		return nil, err
	}
	if prepared.definition.Goal == nil {
		return nil, agentschema.ErrCapabilityUnsupported
	}
	raw, present := snap.Capabilities[agentgoal.GoalCapability]
	var current agentgoal.GoalState
	if present {
		if current, err = agentgoal.DecodeGoalState(raw); err != nil {
			return nil, err
		}
	}
	next, err := agentgoal.ApplyGoalMutation(ctx, prepared.definition.Goal, agentgoal.GoalApplyRequest{
		Session: agentschema.SessionView{Key: engine.key, Revision: snap.ContextCursor},
		Run:     runViewForTurn(snap), Current: current, Present: present, Mutation: *input.Goal,
	})
	if err != nil {
		return nil, err
	}
	enc, err := json.Marshal(next)
	if err != nil || (present && string(enc) == string(raw)) {
		return nil, err
	}
	return []CapabilityState{{Capability: agentgoal.GoalCapability, State: enc}}, nil
}

func (engine *Engine) applyGoalPreparation(ctx context.Context, req Request, prepared *preparedDefinition) error {
	if prepared == nil || prepared.definition.Goal == nil {
		return nil
	}
	prepared.goalReservedTokens = 0
	raw, present := req.Snapshot.Capabilities[agentgoal.GoalCapability]
	var state agentgoal.GoalState
	var err error
	if present {
		if state, err = agentgoal.DecodeGoalState(raw); err != nil {
			return err
		}
	}
	return applyPreparedGoal(ctx, prepared, agentschema.SessionView{Key: engine.key, Revision: req.Snapshot.ContextCursor}, runViewForTurn(req.Snapshot), state, present)
}

func applyPreparedGoal(ctx context.Context, prepared *preparedDefinition, session agentschema.SessionView, run agentschema.RunView, state agentgoal.GoalState, present bool) error {
	if prepared == nil || prepared.definition.Goal == nil {
		return nil
	}
	gp, err := prepared.definition.Goal.Prepare(ctx, agentgoal.GoalPrepareRequest{Session: session, Run: run, State: state, Present: present})
	if err != nil {
		return fmt.Errorf("prepare Goal capability: %w", err)
	}
	if gp.ReservedTokens < 0 {
		return errors.New("prepare Goal capability: reserved tokens cannot be negative")
	}
	reg, err := agenttool.NewRegistry(ctx, append(append([]agenttool.ToolDefinition(nil), prepared.tools...), gp.Tools...)...)
	if err != nil {
		return fmt.Errorf("prepare Goal tools: %w", err)
	}
	prepared.tools, prepared.toolSnapshots = reg.Definitions(), reg.Snapshots()
	prepared.goalFragments = append([]agentschema.ContextFragment(nil), gp.Context...)
	prepared.goalReservedTokens = gp.ReservedTokens
	prepared.fragments = append(prepared.fragments, prepared.goalFragments...)
	if err := validateContextFragments(prepared.fragments); err != nil {
		return err
	}
	return updatePreparedPrefixFingerprint(prepared)
}

func runViewForTurn(snap TurnSnapshot) agentschema.RunView {
	return agentschema.RunView{
		ID: snap.OperationID, CommandID: snap.CommandID, Cycle: snap.Cycle,
		StartedAt: snap.StartedAt, Delivery: snap.Delivery, Autonomous: snap.Autonomous,
	}
}

func turnReasonForSnapshot(snap TurnSnapshot) (TurnReason, error) {
	switch snap.Delivery {
	case agentschema.TurnDeliveryStart, agentschema.TurnDeliverySteer, agentschema.TurnDeliveryFollowUp, agentschema.TurnDeliveryNextTurn:
		return TurnReason(snap.Delivery), nil
	default:
		return "", fmt.Errorf("unsupported Agent turn delivery %q", snap.Delivery)
	}
}

func assembleCycleMessages(transcript []*agentschema.Message, userText string, attachments []agentschema.Attachment, fragments []agentschema.ContextFragment, attachmentRoot string) ([]*agentschema.Message, *agentschema.Message, error) {
	msgs := make([]*agentschema.Message, 0, len(transcript)+len(fragments)+1)
	msgs = append(msgs, leadingContextMessages(fragments)...)
	msgs = append(msgs, agentschema.CloneMessages(transcript)...)
	var prefixes []string
	text, hostBody := strings.TrimSpace(userText), false
	for _, f := range fragments {
		switch f.Placement {
		case agentschema.ContextFinalUserPrefix:
			prefixes = append(prefixes, agenthistory.RenderContextFragment(f))
		case agentschema.ContextFinalUserMessage:
			text, hostBody = agenthistory.RenderContextFragment(f), true
		}
	}
	if len(prefixes) > 0 {
		if !hostBody {
			text = "# User request\n\n" + text
		}
		text = strings.Join(append(prefixes, text), "\n\n---\n\n")
	}
	msgs = append(msgs, agentschema.UserMessageWithAttachments(text, attachments))
	resolved, err := agentschema.ResolveMessageAttachmentPaths(attachmentRoot, msgs)
	if err != nil {
		return nil, nil, err
	}
	return resolved, agentschema.CloneMessage(resolved[len(resolved)-1]), nil
}

func prepareHistoryModelCall(prepared preparedDefinition, raw []*agentschema.Message, comp agenthistory.CompactionRecord, present bool, input agentschema.Input, activeUserIdx int, mc *modelStepContext) (*preparedModelCall, *agentschema.Message, error) {
	summaryLimit := 0
	if prepared.definition.Compaction != nil {
		summaryLimit = prepared.definition.Compaction.SummaryLimitBytes()
	}
	eff, err := prepared.archive.EffectiveHistoryMessages(raw, prepared.elision, comp, present, summaryLimit)
	if err != nil {
		return nil, nil, err
	}
	userIdx := prepared.archive.CompactionMessageIndex(raw, comp, present, activeUserIdx)
	if userIdx < 0 || userIdx >= len(eff) {
		return nil, nil, errors.New("context maintenance removed the active Agent input")
	}
	msgs, modelUser, err := assembleCycleMessages(eff[:userIdx], input.Text, input.Attachments, prepared.fragments, prepared.definition.AttachmentRoot)
	if err != nil {
		return nil, nil, err
	}
	msgs = append(msgs, agentschema.CloneMessages(eff[userIdx+1:])...)
	if mc.prepareCompaction == nil {
		return nil, nil, errors.New("context maintenance requires the active model preparation seam")
	}
	cand, err := mc.prepareCompaction(msgs, stableContextPrefixMessages(prepared.fragments, comp, present))
	return cand, modelUser, err
}

func leadingContextMessages(fragments []agentschema.ContextFragment) []*agentschema.Message {
	msgs := make([]*agentschema.Message, 0, len(fragments))
	for _, f := range fragments {
		if f.Placement != agentschema.ContextLeadingMessage {
			continue
		}
		if rendered := agenthistory.RenderContextFragment(f); effectiveContextRole(f) == agentschema.User {
			msgs = append(msgs, agentschema.UserMessage(rendered))
		} else {
			msgs = append(msgs, agentschema.SystemMessage(rendered))
		}
	}
	return msgs
}

func newPreparedDefinitionLoop(ctx context.Context, prepared preparedDefinition, middlewares []agentmiddleware.Middleware, perm *permissionMiddleware, gate modelCallGate) (*modelToolLoop, error) {
	return newModelToolLoop(ctx, loopConfig{
		Name: prepared.definition.Name, Description: prepared.definition.Description, Instruction: prepared.definition.Instructions,
		Model: prepared.definition.Model, ModelIdentity: prepared.definition.ModelIdentity, Tools: prepared.tools,
		Middlewares: middlewares, ResultProcessor: prepared.definition.ResultProcessor, Artifacts: prepared.definition.Artifacts,
		Retry: prepared.definition.Execution.Retry, ModelMaxAttempts: prepared.definition.Execution.ModelMaxAttempts,
		MaxIterations: prepared.definition.Execution.MaxIterations, IdleTimeout: prepared.definition.Execution.IdleTimeout,
		ToolParallelism: prepared.definition.Execution.ToolParallelism, modelCallGate: gate, permission: perm,
	})
}

func prepareDefinitionModelRequest(ctx context.Context, prepared preparedDefinition, session agentschema.SessionView, run agentschema.RunView, msgs []*agentschema.Message, stablePrefix int) (*agentmodel.ModelRequestSnapshot, error) {
	var err error
	if msgs, err = agentschema.ResolveMessageAttachmentPaths(prepared.definition.AttachmentRoot, msgs); err != nil {
		return nil, err
	}
	perm := &permissionMiddleware{
		BaseMiddleware: &agentmiddleware.BaseMiddleware{}, policy: agentpermission.EffectivePermissionPolicy(prepared.definition.Permission),
		session: session, run: run, attachments: agentschema.AttachmentsFromMessages(msgs),
	}
	loop, err := newPreparedDefinitionLoop(ctx, prepared, append([]agentmiddleware.Middleware(nil), prepared.definition.Middlewares...), perm, nil)
	if err != nil {
		return nil, err
	}
	return loop.prepareModelRequest(ctx, msgs, stablePrefix, true)
}

func stableContextPrefixMessages(fragments []agentschema.ContextFragment, comp agenthistory.CompactionRecord, present bool) int {
	count := 0
	for _, f := range fragments {
		if f.Placement == agentschema.ContextLeadingMessage {
			count++
		}
	}
	if present && !comp.Removed && comp.ReplacementFrom == 0 {
		count++
	}
	return count
}

func normalizeLiveToolDescriptor(desc agenttool.ToolDescriptor) (*agenttool.ToolDescriptor, error) {
	if desc.Execution == "" {
		return nil, nil
	}
	pres, err := desc.Presentation.Normalize()
	if err != nil {
		return nil, fmt.Errorf("normalize tool live presentation: %w", err)
	}
	desc.Presentation = pres
	return &desc, nil
}

func (engine *Engine) emitToolExecution(ctx context.Context, req Request, ex *toolExecutionEvent, source agentevent.EventSource, effects agentcanonical.EffectApplier, started map[string]bool, emit EventSink) error {
	if ex == nil {
		return nil
	}
	callID := ex.ExecutionID
	if callID == "" {
		callID = ex.ProviderCallID
	}
	desc, err := normalizeLiveToolDescriptor(ex.Definition.Descriptor)
	if err != nil {
		return err
	}
	if ex.ParentCallID != "" && !started[callID] {
		if err := emit(LiveEvent{Payload: agentevent.ToolInputStarted{CallID: callID, ParentCallID: ex.ParentCallID, Name: ex.ToolName, Index: ex.Index, Descriptor: desc, Source: source}}); err != nil {
			return err
		}
	}
	emitStart := func(authorized bool) error {
		if started[callID] {
			return nil
		}
		if err := emit(ToolStarted{
			Event:               agentevent.ToolStarted{CallID: callID, ProviderCallID: ex.ProviderCallID, Name: ex.ToolName, Index: ex.Index, Arguments: append(json.RawMessage(nil), ex.Arguments...), Descriptor: desc, Source: source},
			ExecutionAuthorized: authorized,
		}); err != nil {
			return err
		}
		started[callID] = true
		return nil
	}
	switch ex.Phase {
	case toolExecutionStarted:
		return emitStart(true)
	case toolExecutionProgress:
		return emit(LiveEvent{Payload: agentevent.ToolProgress{CallID: callID, ProviderCallID: ex.ProviderCallID, Name: ex.ToolName, Index: ex.Index, Delta: ex.Delta, Descriptor: desc, Source: source}})
	case toolExecutionFinished:
		if err := emitStart(false); err != nil {
			return err
		}
		var res agentschema.ToolResult
		if ex.Result != nil {
			res = *ex.Result
		}
		proj := res
		proj.Effects = nil
		if len(res.Effects) > 0 {
			if effects == nil {
				return errors.New("Tool produced Effects but Definition has no Effect Applier")
			}
			if err := engine.applyCanonicalEffects(ctx, req, effects, callID, res.Effects); err != nil {
				return err
			}
		}
		for _, a := range res.Artifacts {
			if err := emit(LiveEvent{Payload: agentevent.ArtifactProduced{CallID: callID, Artifact: a, Source: source}}); err != nil {
				return err
			}
		}
		return emit(ToolFinished{Event: agentevent.ToolFinished{
			CallID: callID, ProviderCallID: ex.ProviderCallID, Name: ex.ToolName, Index: ex.Index,
			Result: res.DisplayContent, IsError: res.IsError(), Descriptor: desc, Projection: &proj, Source: source,
		}})
	default:
		return fmt.Errorf("unsupported Tool execution phase %q", ex.Phase)
	}
}

func (engine *Engine) applyCanonicalEffects(ctx context.Context, req Request, adapter agentcanonical.EffectApplier, callID string, effects []agentschema.Effect) error {
	reqs := make([]agentcanonical.EffectRequest, len(effects))
	for i, eff := range effects {
		digest, err := agentschema.HashCanonical(struct {
			Version int
			Session agentsession.Key
			RunID   string
			Cycle   int
			CallID  string
			Index   int
		}{1, engine.key, req.Snapshot.OperationID, req.Snapshot.Cycle, callID, i})
		if err != nil {
			return err
		}
		reqs[i] = agentcanonical.EffectRequest{
			ID: "effect-" + digest, Identity: canonicalCommitIdentity(engine.key, req.Snapshot, agentcanonical.CommitOutput),
			CallID: callID, Index: i, Effect: eff,
		}
	}
	results, err := adapter.ApplyEffects(ctx, reqs)
	if err != nil {
		return err
	}
	byID := make(map[string]agentcanonical.EffectResult, len(results))
	for _, r := range results {
		byID[r.ID] = r
	}
	for _, r := range reqs {
		got, ok := byID[r.ID]
		if !ok {
			return fmt.Errorf("Effect Applier omitted Tool effect %q", r.ID)
		}
		if got.Error != "" {
			return fmt.Errorf("apply canonical Tool effect %q: %s", r.ID, got.Error)
		}
		if strings.TrimSpace(got.Revision) == "" {
			return fmt.Errorf("Effect Applier Tool effect %q has no revision", r.ID)
		}
	}
	return nil
}

func modelRequestedToolNames(calls []agentschema.ToolCall) []string {
	if len(calls) == 0 {
		return nil
	}
	out, seen := make([]string, 0, len(calls)), make(map[string]struct{}, len(calls))
	for _, c := range calls {
		if name := strings.TrimSpace(c.Function.Name); name != "" {
			if _, ok := seen[name]; !ok {
				seen[name] = struct{}{}
				out = append(out, name)
			}
		}
	}
	return out
}

type capabilityStateClient struct {
	mu     sync.Mutex
	states map[string]json.RawMessage
	emit   EventSink
}

func newCapabilityStateClient(states map[string]json.RawMessage, emit EventSink) *capabilityStateClient {
	return &capabilityStateClient{states: agentschema.CloneRawStateMap(states), emit: emit}
}

func (c *capabilityStateClient) LoadState(capability string, target any) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	raw, ok := c.states[capability]
	if !ok || target == nil {
		return ok, nil
	}
	if err := json.Unmarshal(raw, target); err != nil {
		return false, fmt.Errorf("decode Session state %q: %w", capability, err)
	}
	return true, nil
}

func (c *capabilityStateClient) UpdateState(capability string, update func(json.RawMessage, bool) (json.RawMessage, bool, error)) error {
	if c.emit == nil || update == nil {
		return agentschema.ErrCapabilityUnsupported
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	cur, ok := c.states[capability]
	next, remove, err := update(append(json.RawMessage(nil), cur...), ok)
	if err != nil || (!remove && next == nil) {
		return err
	}
	if !remove && (len(next) == 0 || !json.Valid(next)) {
		return errors.New("Session state update requires valid non-empty JSON")
	}
	if !remove && ok && bytes.Equal(cur, next) {
		return nil
	}
	if err := c.emit(CapabilityState{Capability: capability, State: append(json.RawMessage(nil), next...), Delete: remove}); err != nil {
		return err
	}
	if remove {
		delete(c.states, capability)
	} else {
		c.states[capability] = append(json.RawMessage(nil), next...)
	}
	return nil
}

func (c *capabilityStateClient) updateGoal(ctx context.Context, mgr agentgoal.GoalManager, sess agentschema.SessionView, run agentschema.RunView, mut agentschema.GoalMutation) (agentgoal.GoalState, error) {
	if c == nil || c.emit == nil || mgr == nil {
		return agentgoal.GoalState{}, agentschema.ErrCapabilityUnsupported
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	curRaw, ok := c.states[agentgoal.GoalCapability]
	var cur agentgoal.GoalState
	var err error
	if ok {
		if cur, err = agentgoal.DecodeGoalState(curRaw); err != nil {
			return agentgoal.GoalState{}, err
		}
	}
	if mut.MutationID == "" {
		mut.MutationID = agentexecution.CurrentToolExecutionID(ctx)
	}
	next, err := agentgoal.ApplyGoalMutation(ctx, mgr, agentgoal.GoalApplyRequest{Session: sess, Run: run, Current: cur, Present: ok, Mutation: mut})
	if err != nil {
		return agentgoal.GoalState{}, err
	}
	enc, err := json.Marshal(next)
	if err != nil {
		return agentgoal.GoalState{}, err
	}
	if err := c.emit(CapabilityState{Capability: agentgoal.GoalCapability, State: enc, CompareCurrent: true, ExpectedPresent: ok, ExpectedState: append(json.RawMessage(nil), curRaw...)}); err != nil {
		return agentgoal.GoalState{}, err
	}
	c.states[agentgoal.GoalCapability] = append(json.RawMessage(nil), enc...)
	return next, nil
}

func (c *capabilityStateClient) assertGoalCurrent() error {
	if c == nil || c.emit == nil {
		return agentschema.ErrCapabilityUnsupported
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	cur, ok := c.states[agentgoal.GoalCapability]
	return c.emit(CapabilityState{Capability: agentgoal.GoalCapability, CompareCurrent: true, ExpectedPresent: ok, ExpectedState: append(json.RawMessage(nil), cur...), CheckOnly: true})
}

func (c *capabilityStateClient) goal() (agentgoal.GoalState, bool, error) {
	if c == nil {
		return agentgoal.GoalState{}, false, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	raw, ok := c.states[agentgoal.GoalCapability]
	if !ok {
		return agentgoal.GoalState{}, false, nil
	}
	st, err := agentgoal.DecodeGoalState(raw)
	return st, ok, err
}
