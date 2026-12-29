package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"

	agentcompaction "github.com/alfredxw/denova/agent/context/compaction"
	agenthistory "github.com/alfredxw/denova/agent/context/history"
	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentgoal "github.com/alfredxw/denova/agent/engine/goal"
	agentmiddleware "github.com/alfredxw/denova/agent/engine/middleware"
	agentasync "github.com/alfredxw/denova/agent/internal/async"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentmodel "github.com/alfredxw/denova/agent/model"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
	agenttool "github.com/alfredxw/denova/agent/tool"
	agentpermission "github.com/alfredxw/denova/agent/tool/permission"
)

const engineTranscriptVersion = 1

type enginePreparationStage string

const (
	enginePreparationBase         enginePreparationStage = "base"
	enginePreparationMaterialized enginePreparationStage = "materialized"
)

type engineTranscript struct {
	HistoryHead             agentcanonical.CanonicalHistoryHead `json:"history_head,omitempty"`
	Version                 uint16                              `json:"version"`
	DefinitionKey           string                              `json:"definition_key"`
	BehaviorKey             string                              `json:"behavior_key"`
	PrefixFingerprint       string                              `json:"prefix_fingerprint"`
	MaterializedFingerprint string                              `json:"materialized_fingerprint,omitempty"`
	DefinitionOperationID   string                              `json:"definition_operation_id,omitempty"`
	DefinitionCommandID     string                              `json:"definition_command_id,omitempty"`
	DefinitionCycle         int                                 `json:"definition_cycle,omitempty"`
	PreparationStage        enginePreparationStage              `json:"preparation_stage,omitempty"`
	PreparedContext         *preparedContext                    `json:"prepared_context,omitempty"`
	Archive                 *agenthistory.HistoryArchive        `json:"archive,omitempty"`
	Messages                []*agentschema.Message              `json:"messages,omitempty"`
	ContextState            agenthistory.ContextStateSnapshot   `json:"context_state,omitempty"`
	ContextSequence         int                                 `json:"context_sequence,omitempty"`
	LastResponseOrdinal     int                                 `json:"last_response_ordinal,omitempty"`
	ActiveModelUser         *agentschema.Message                `json:"active_model_user,omitempty"`
	ActiveUserIndex         int                                 `json:"active_user_index,omitempty"`
	HostData                *agentschema.HostData               `json:"host_data,omitempty"`
	ClearRevision           uint64                              `json:"clear_revision,omitempty"`
}

func (s engineTranscript) ownsDefinition(snap TurnSnapshot) bool {
	return s.DefinitionOperationID != "" && s.DefinitionOperationID == snap.OperationID &&
		s.DefinitionCommandID == snap.CommandID && s.DefinitionCycle == snap.Cycle
}

// Config binds a Native execution engine to one stable Session identity.
type Config struct {
	Source    Source
	Session   agentsession.Key
	CacheKeys agentschema.CacheKeyGenerator
}

// Engine executes Native model/tool cycles without owning a Session or journal.
type Engine struct {
	source    Source
	key       agentsession.Key
	cacheKeys agentschema.CacheKeyGenerator
}

func New(config Config) (*Engine, error) {
	if config.Source == nil {
		return nil, agentschema.ErrDefinitionUnavailable
	}
	key, err := agentsession.NormalizeKey(config.Session)
	if err != nil {
		return nil, err
	}
	return &Engine{source: config.Source, key: key, cacheKeys: config.CacheKeys}, nil
}

type decodedHistoryState struct {
	transcript                engineTranscript
	clearState                agenthistory.ClearState
	clearPresent, compPresent bool
	comp, compStorage         agenthistory.CompactionRecord
}

func decodeHistoryState(rawState json.RawMessage, caps map[string]json.RawMessage, applyClear bool) (decodedHistoryState, error) {
	var out decodedHistoryState
	var err error
	if out.transcript, err = decodeEngineTranscript(rawState); err != nil {
		return out, err
	}
	if out.clearState, out.clearPresent, err = agenthistory.ClearStateFrom(caps); err != nil {
		return out, err
	}
	if applyClear && out.clearPresent && out.clearState.Revision > out.transcript.ClearRevision {
		out.transcript.Messages, out.transcript.Archive = nil, nil
		out.transcript.ContextState = agenthistory.ContextStateSnapshot{}
		out.transcript.ClearRevision = out.clearState.Revision
	}
	var storagePresent bool
	if out.compStorage, storagePresent, err = agenthistory.CompactionStateFrom(caps); err != nil {
		return out, err
	}
	out.comp, out.compPresent = agenthistory.ClearCompaction(out.compStorage, storagePresent, out.clearState, out.clearPresent)
	return out, nil
}

// cycleRun holds mutable execution state for one Engine.Run invocation.
type cycleRun struct {
	engine                           *Engine
	req                              Request
	input                            agentschema.Input
	prep                             preparedDefinition
	prepReq                          PrepareRequest
	transcript, baseTranscript       []*agentschema.Message
	activeModelUser                  *agentschema.Message
	activeUserIndex, pendingToolIdx  int
	comp, compStorage                agenthistory.CompactionRecord
	compPresent                      bool
	clearState                       agenthistory.ClearState
	clearPresent                     bool
	final                            *agentschema.Message
	finalModelRequest                *agentmodel.ModelRequestSnapshot
	emit                             EventSink
}

func (engine *Engine) sessionView(snap TurnSnapshot) agentschema.SessionView {
	return agentschema.SessionView{Key: engine.key, Revision: snap.ContextCursor}
}

func (r *cycleRun) controlledTranscript() []*agentschema.Message {
	if r.pendingToolIdx >= 0 {
		return agentschema.CloneMessages(r.transcript[:r.pendingToolIdx+1])
	}
	return agentschema.CloneMessages(r.transcript)
}

func (r *cycleRun) emitActive(ids []string) error {
	cp, err := r.prep.encodeActive(r.transcript, r.activeModelUser, r.activeUserIndex)
	if err != nil {
		return err
	}
	return r.emit(TranscriptUpdated{State: cp, TaskCompletionIDs: ids})
}

func (r *cycleRun) commitAndEmit(ctx context.Context, msgs []*agentschema.Message, ids []string) error {
	seq := r.prep.state.ContextSequence
	r.prep.state.ContextSequence++
	cp, err := r.prep.encodeActive(r.transcript, r.activeModelUser, r.activeUserIndex)
	if err != nil {
		return err
	}
	if err := r.engine.commitCanonicalContext(ctx, r.req, r.prep.definition.Canonical, seq, msgs, TranscriptUpdated{State: cp}); err != nil {
		return err
	}
	return r.emit(TranscriptUpdated{State: cp, TaskCompletionIDs: ids})
}

func (engine *Engine) Run(ctx context.Context, request Request, emit EventSink) (result Result, resultErr error) {
	if engine == nil || engine.source == nil {
		return Result{}, agentschema.ErrDefinitionUnavailable
	}
	if emit == nil {
		return Result{}, errors.New("Agent Engine Event sink is required")
	}
	ctx, controls := startEngineControls(ctx, request.Controls, request.Snapshot.Cycle)
	loopBound := false
	var prepCheckpoint func() error
	defer func() {
		controls.close()
		if !loopBound {
			if ctrl, ctrlErr, handled := controls.result(resultErr); handled {
				if ctrl.Status != Suspended && prepCheckpoint != nil {
					if cpErr := prepCheckpoint(); cpErr != nil {
						result, resultErr = Result{}, cpErr
						return
					}
				}
				result, resultErr = ctrl, ctrlErr
			}
		}
	}()
	input, err := DecodeInput(request.Snapshot.Input)
	if err != nil {
		return Result{}, err
	}
	input.IdempotencyKey = request.Snapshot.CommandID
	hist, err := decodeHistoryState(request.Snapshot.State, request.Snapshot.Capabilities, true)
	if err != nil {
		return Result{}, err
	}
	state := hist.transcript
	sameCycle := state.ownsDefinition(request.Snapshot)
	continuingInput := sameCycle && state.ActiveModelUser != nil
	controlTranscript := agentschema.CloneMessages(state.Messages)
	if !continuingInput {
		controlTranscript = append(controlTranscript, agentschema.UserMessageWithAttachments(strings.TrimSpace(input.Text), input.Attachments))
	}
	var controlPrepared *preparedDefinition
	prepCheckpoint = func() error {
		var enc json.RawMessage
		var cpErr error
		if controlPrepared != nil {
			enc, cpErr = controlPrepared.encode(controlTranscript, nil, 0)
		} else {
			interrupted := state
			interrupted.Messages, interrupted.HostData = agentschema.CloneMessages(controlTranscript), agentschema.CloneHostData(input.HostData)
			enc, cpErr = json.Marshal(interrupted)
		}
		if cpErr != nil {
			return fmt.Errorf("encode controlled Agent preparation transcript: %w", cpErr)
		}
		return emit(TranscriptUpdated{State: enc})
	}
	reason, err := turnReasonForSnapshot(request.Snapshot)
	if err != nil {
		return Result{}, err
	}
	prepReq := engine.prepareRequest(request.Snapshot, input, reason, state, agenthistory.CompactionStatePointer(hist.comp, hist.compPresent))
	if !sameCycle {
		prepReq.DefinitionKey, prepReq.BehaviorKey = "", ""
	}
	prepared, err := prepareDefinitionBase(ctx, engine.source, prepReq)
	if err != nil {
		return Result{}, err
	}
	if sameCycle {
		prepared.state.ContextSequence, prepared.state.LastResponseOrdinal = state.ContextSequence, state.LastResponseOrdinal
		prepared.state.ActiveModelUser, prepared.state.ActiveUserIndex = agentschema.CloneMessage(state.ActiveModelUser), state.ActiveUserIndex
	}
	prepared.state.HostData, prepared.state.ClearRevision = agentschema.CloneHostData(input.HostData), state.ClearRevision
	prepared.state.ContextState = agenthistory.CloneContextStateSnapshot(state.ContextState)
	prepared.state.Archive, prepared.state.HistoryHead = state.Archive, state.HistoryHead
	if prepared.elision, err = agenthistory.ElisionStateFrom(request.Snapshot.Capabilities); err != nil {
		return Result{}, err
	}
	prepared.state.DefinitionOperationID, prepared.state.DefinitionCommandID, prepared.state.DefinitionCycle = request.Snapshot.OperationID, request.Snapshot.CommandID, request.Snapshot.Cycle
	prepared.state.PreparationStage = enginePreparationBase
	resumeMaterialized := sameCycle && state.PreparationStage == enginePreparationMaterialized
	if sameCycle {
		if err := checkDefinitionIdentity(state, prepared); err != nil {
			return Result{}, err
		}
	}
	emitState := func(label string) error {
		cp, err := prepared.encode(state.Messages, prepared.state.ActiveModelUser, prepared.state.ActiveUserIndex)
		if err != nil {
			return fmt.Errorf("encode %s Agent transcript: %w", label, err)
		}
		return emit(TranscriptUpdated{State: cp})
	}
	if !resumeMaterialized {
		controlPrepared = &prepared
		if err := emitState("pre-commit"); err != nil {
			return Result{}, err
		}
	}
	if err := engine.verifyCanonicalInputCommit(request.Snapshot, input, prepared.definition.Canonical); err != nil {
		return Result{}, err
	}
	if request.Snapshot.OutputCommit != nil {
		return engine.resumeCommittedOutput(ctx, request, input, prepared, state, emit)
	}
	var savedContext *preparedContext
	if resumeMaterialized {
		savedContext = state.PreparedContext
	}
	if err := engine.materializeCycleCapabilities(ctx, prepReq, request.Snapshot, savedContext, &prepared); err != nil {
		return Result{}, err
	}
	matFP, err := materializedDefinitionFingerprint(prepared)
	if err != nil {
		return Result{}, err
	}
	if sameCycle && state.PreparationStage == enginePreparationMaterialized && state.MaterializedFingerprint != matFP {
		return Result{}, fmt.Errorf("%w: materialized Definition changed", agentschema.ErrDefinitionMismatch)
	}
	prepared.state.MaterializedFingerprint, prepared.state.PreparationStage = matFP, enginePreparationMaterialized
	controlPrepared = &prepared
	if err := emitState("materialized"); err != nil {
		return Result{}, err
	}
	if continuingInput {
		if err := engine.restorePendingToolBatch(ctx, request, &prepared, &state, emit); err != nil {
			return Result{}, err
		}
		if accepted, ok := prepared.definition.Canonical.(agentcanonical.CanonicalPreparedOutput); ok {
			if final, err := accepted.PendingOutput(ctx, canonicalCommitIdentity(engine.key, request.Snapshot, agentcanonical.CommitOutput)); err != nil {
				return Result{}, err
			} else if final != nil {
				if final.Role != agentschema.Assistant || len(final.ToolCalls) != 0 {
					return Result{}, errors.New("prepared product output must be a final assistant message")
				}
				if err := agentasync.AdmitWork(ctx); err != nil {
					return Result{}, err
				}
				mode, commitWindow := commitOutputAssistant, append(agentschema.CloneMessages(state.Messages), final)
				if len(state.Messages) > 0 && state.Messages[len(state.Messages)-1] != nil && state.Messages[len(state.Messages)-1].Role == agentschema.ToolRole {
					mode, commitWindow = commitOutputToolCompleted, agentschema.CloneMessages(state.Messages)
				}
				committed, err := engine.commitCanonicalOutput(ctx, request, final, commitWindow, prepared.state.Archive.Local(state.ActiveUserIndex), prepared.definition.Canonical, mode)
				if err != nil {
					return Result{}, err
				}
				if mode == commitOutputAssistant {
					state.Messages = append(state.Messages, committed.output)
				}
				if committed.canonicalMessages != nil {
					state.Messages = committed.canonicalMessages
				}
				return engine.settleCommittedOutput(ctx, request, input, prepared, state, emit)
			}
		}
	}
	request.Snapshot.State = nil
	stateMessages, nextCS, err := prepared.state.Archive.AdvanceContextState(state.Messages, prepared.fragments, prepared.state.ContextState, hist.comp, hist.compPresent)
	if err != nil {
		return Result{}, err
	}
	prepared.state.ContextState = nextCS
	cycleStateTranscript := append(agentschema.CloneMessages(state.Messages), agentschema.CloneMessages(stateMessages)...)
	if len(stateMessages) > 0 {
		seq := prepared.state.ContextSequence
		prepared.state.ContextSequence++
		cp, err := prepared.encode(cycleStateTranscript, prepared.state.ActiveModelUser, prepared.state.ActiveUserIndex)
		if err != nil {
			return Result{}, err
		}
		if err := engine.commitCanonicalContext(ctx, request, prepared.definition.Canonical, seq, stateMessages, TranscriptUpdated{State: cp}); err != nil {
			return Result{}, err
		}
	}
	effectiveTranscript, err := prepared.state.Archive.EffectiveHistoryMessages(cycleStateTranscript, prepared.elision, hist.comp, hist.compPresent, prepared.summaryLimit())
	if err != nil {
		return Result{}, err
	}
	activeUserIndex := prepared.state.Archive.Count(cycleStateTranscript)
	var resumedTail []*agentschema.Message
	if continuingInput {
		activeUserIndex = state.ActiveUserIndex
		modelUserIndex := prepared.state.Archive.CompactionMessageIndex(cycleStateTranscript, hist.comp, hist.compPresent, activeUserIndex)
		if modelUserIndex < 0 || modelUserIndex >= len(effectiveTranscript) {
			return Result{}, errors.New("active Agent input was removed from the recoverable context")
		}
		resumedTail = agentschema.CloneMessages(effectiveTranscript[modelUserIndex+1:])
		effectiveTranscript = effectiveTranscript[:modelUserIndex]
	}
	modelMessages, activeModelUser, err := assembleCycleMessages(effectiveTranscript, input.Text, input.Attachments, prepared.fragments, prepared.definition.AttachmentRoot)
	if err != nil {
		return Result{}, err
	}
	modelMessages = append(modelMessages, resumedTail...)
	prepared.state.ActiveModelUser, prepared.state.ActiveUserIndex = activeModelUser, activeUserIndex
	stablePrefixMessages := stableContextPrefixMessages(prepared.fragments, hist.comp, hist.compPresent)
	baseTranscript := agentschema.CloneMessages(cycleStateTranscript)
	if !continuingInput {
		baseTranscript = append(baseTranscript, agentschema.UserMessageWithAttachments(strings.TrimSpace(input.Text), input.Attachments))
	}
	if cp, err := prepared.encodeActive(baseTranscript, activeModelUser, activeUserIndex); err != nil {
		return Result{}, err
	} else if err := emit(TranscriptUpdated{State: cp}); err != nil {
		return Result{}, err
	}
	controlTranscript = agentschema.CloneMessages(baseTranscript)
	cr := &cycleRun{
		engine: engine, req: request, input: input, prep: prepared, prepReq: prepReq,
		transcript: agentschema.CloneMessages(baseTranscript), baseTranscript: baseTranscript,
		activeModelUser: activeModelUser, activeUserIndex: activeUserIndex, pendingToolIdx: -1,
		comp: hist.comp, compStorage: hist.compStorage, compPresent: hist.compPresent,
		clearState: hist.clearState, clearPresent: hist.clearPresent, emit: emit,
	}
	gate, err := cr.buildModelCallGate()
	if err != nil {
		return Result{}, err
	}
	perm := &permissionChecker{
		policy:      agentpermission.EffectivePermissionPolicy(cr.prep.definition.Permission),
		session:     engine.sessionView(request.Snapshot),
		run:         runViewForTurn(request.Snapshot),
		attachments: agentschema.AttachmentsFromMessages(modelMessages),
	}
	loop, err := newPreparedDefinitionLoop(ctx, cr.prep, append([]agentmiddleware.Middleware(nil), cr.prep.definition.Middlewares...), perm, gate)
	if err != nil {
		return Result{}, err
	}
	cancelCtrl := newLoopCancellation()
	var completionRequested atomic.Bool
	interactions := newEngineInteractionClient(agentinteraction.EffectiveInteractionPolicy(cr.prep.definition.Interaction), emit)
	acceptedCtrl := controls.bindLoop(cancelCtrl, interactions)
	loopBound = true
	state.Messages, controlTranscript, cycleStateTranscript, effectiveTranscript = nil, nil, nil, nil
	if res, ctrlErr, handled := engine.settledControl(acceptedCtrl, nil, cr.prep, cr.baseTranscript, emit); handled {
		return res, ctrlErr
	}
	capabilities := newCapabilityStateClient(request.Snapshot.Capabilities, emit)
	scope, _ := agentsession.CanonicalKey(engine.key)
	loopCtx := agentexecution.ContextWithCapabilityState(ctx, capabilities)
	loopCtx = agentinteraction.ContextWithInteractionClient(loopCtx, interactions)
	loopCtx = agentexecution.ContextWithCompletionRequest(loopCtx, func() bool {
		completionRequested.Store(true)
		return cancelCtrl.request(cancelAfterTools)
	})
	loopCtx = agentexecution.ContextWithInvocationIdentity(loopCtx, agentexecution.InvocationIdentity{Scope: scope, OperationID: request.Snapshot.OperationID, Cycle: request.Snapshot.Cycle})
	loopCtx = context.WithValue(loopCtx, agentexecution.ModelResponseSeedKey{}, cr.prep.state.LastResponseOrdinal)
	if loopCtx, err = contextWithProviderCacheKey(loopCtx, engine.key, engine.cacheKeys); err != nil {
		return Result{}, err
	}
	loopErr := loop.run(loopCtx, &loopInput{
		Messages: modelMessages, EnableStreaming: true, stablePrefixMessages: stablePrefixMessages, activeUserMessage: activeModelUser,
	}, cancelCtrl, cr.buildLoopObserver(ctx, loop.eventSource()))
	controls.stop()
	if res, ctrlErr, handled := engine.settledControl(controls.kind(), controls.err(), cr.prep, cr.controlledTranscript(), emit); handled {
		return res, ctrlErr
	}
	if loopErr != nil {
		var cancelErr *cancelError
		if !completionRequested.Load() || !errors.As(loopErr, &cancelErr) || cancelErr.mode&cancelAfterTools == 0 {
			return Result{}, loopErr
		}
	}
	outputMode, final := commitOutputAssistant, cr.final
	if completionRequested.Load() && final != nil && len(final.ToolCalls) != 0 {
		final, outputMode = toolCompletedOutputSummary(cr.transcript[len(cr.baseTranscript):], final), commitOutputToolCompleted
	}
	if final == nil || len(final.ToolCalls) != 0 {
		return Result{}, errors.New("Agent modelToolLoop completed without a final assistant message")
	}
	committed, err := engine.commitCanonicalOutput(ctx, request, final, cr.transcript, cr.prep.state.Archive.Local(activeUserIndex), cr.prep.definition.Canonical, outputMode)
	if err != nil {
		return Result{}, err
	}
	final = committed.output
	if outputMode == commitOutputAssistant {
		if len(cr.transcript) == 0 || cr.transcript[len(cr.transcript)-1] == nil || cr.transcript[len(cr.transcript)-1].Role != agentschema.Assistant {
			return Result{}, errors.New("Agent transcript lost the final assistant message")
		}
		cr.transcript[len(cr.transcript)-1] = agentschema.CloneMessage(final)
	}
	if committed.canonicalMessages != nil {
		cr.transcript = committed.canonicalMessages
	}
	return engine.finalizeOutput(ctx, request, input, cr.prep, capabilities, cr.finalModelRequest, final, cr.transcript, emit)
}

func (r *cycleRun) buildModelCallGate() (modelCallGate, error) {
	var maintenance modelCallGate
	if len(r.prep.definition.Middlewares) != 0 || r.prep.definition.Compaction != nil || r.prep.definition.Elision != nil {
		maintenance = r.runMaintenanceGate
	}
	if r.prep.definition.Goal != nil {
		activeGoal, ok, err := decodeGoalCapability(r.req.Snapshot.Capabilities)
		if err != nil {
			return nil, err
		}
		if ok && activeGoal.Active() {
			return func(gateCtx context.Context, call *modelCall, mc *modelStepContext) (*preparedModelCall, error) {
				if maintenance != nil {
					if restart, err := maintenance(gateCtx, call, mc); err != nil {
						return nil, err
					} else if restart != nil {
						r.finalModelRequest = restart.call.Snapshot()
						return restart, nil
					}
				}
				if call == nil || call.Model == nil {
					return nil, errors.New("Goal evaluation received no final model request")
				}
				r.finalModelRequest = call.Snapshot()
				return nil, nil
			}, nil
		}
	}
	return maintenance, nil
}

func (r *cycleRun) runMaintenanceGate(gateCtx context.Context, call *modelCall, mc *modelStepContext) (*preparedModelCall, error) {
	if metrics, ok := mc.TakeContextNormalization(); ok {
		if err := r.emit(LiveEvent{Payload: agentevent.ContextNormalized{
			RepairCount: metrics.RepairCount, MessagesBefore: metrics.MessagesBefore, MessagesAfter: metrics.MessagesAfter,
		}}); err != nil {
			return nil, err
		}
	}
	if call == nil {
		return nil, errors.New("Agent maintenance gate received a nil model call")
	}
	provMsgs, err := projectToolArtifactPaths(gateCtx, r.prep.definition.Artifacts, call.Messages)
	if err != nil {
		return nil, err
	}
	call.providerMessages = provMsgs
	nextElision, elided, elisionErr := prepareElision(gateCtx, r.prep, r.controlledTranscript(), r.comp, r.compPresent, call.Snapshot(),
		func(next agenthistory.ElisionRecord) (*preparedModelCall, error) {
			np := r.prep
			np.elision = next
			cand, _, err := prepareHistoryModelCall(np, r.transcript, r.comp, r.compPresent, r.input, r.activeUserIndex, mc)
			return cand, err
		})
	if gateCtx.Err() != nil {
		return nil, gateCtx.Err()
	}
	if elisionErr != nil {
		slog.WarnContext(gateCtx, "Agent Elision preparation failed; retaining tool bodies", "session", r.engine.key, "error", elisionErr)
	} else if elided != nil {
		enc, err := json.Marshal(nextElision)
		if err != nil {
			return nil, err
		}
		if err := r.emit(CapabilityState{Capability: agenthistory.ElisionCapability, State: enc}); err != nil {
			return nil, err
		}
		r.prep.elision, call = nextElision, elided.call
		slog.InfoContext(gateCtx, "Agent Elision committed", "session", r.engine.key, "revision", nextElision.Revision,
			"results_elided", nextElision.Metrics.ResultsElided, "tokens_before", nextElision.Metrics.TokensBefore,
			"tokens_after", nextElision.Metrics.TokensAfter, "cache_prefix_tokens", nextElision.Metrics.CacheExpectedPrefixTokens)
	}
	if r.prep.definition.Compaction == nil {
		return elided, nil
	}
	compCtx, err := agenthistory.ElisionForHistory(r.prep.elision, r.comp, r.compPresent).ProjectArchive(r.controlledTranscript(), r.prep.state.Archive)
	if err != nil {
		return nil, err
	}
	compCtx[r.prep.state.Archive.Local(r.activeUserIndex)] = r.activeModelUser.Clone()
	if compCtx, err = projectToolArtifactPaths(gateCtx, r.prep.definition.Artifacts, compCtx); err != nil {
		return nil, err
	}
	modelSnap := call.Snapshot()
	fp, err := automaticCompactionFingerprint(r.prep, r.comp, r.compPresent, modelSnap)
	if err != nil {
		return nil, err
	}
	health, healthPresent, err := compactionHealthStateFrom(r.req.Snapshot.Capabilities)
	if err != nil {
		return nil, err
	}
	operationID := string(r.req.Snapshot.OperationID)
	failureLimit := normalizedAutomaticCompactionFailureLimit(r.prep.definition.Execution)
	checkpointID := fmt.Sprintf("compaction-%s-%d-%d", r.req.Snapshot.OperationID, r.req.Snapshot.Cycle, max(r.comp.Revision, r.compStorage.Revision)+1)
	if healthPresent && health.matchesAttempt(operationID, fp) && health.ConsecutiveFailures >= failureLimit {
		if err := r.emit(LiveEvent{Payload: agentevent.CompactionSkipped{
			ID: checkpointID, Reason: "consecutive_failure_fuse", Automatic: true,
			ConsecutiveFailures: health.ConsecutiveFailures, FailureFuseOpen: true, Metrics: r.comp.Metrics,
		}}); err != nil {
			return nil, err
		}
		return elided, nil
	}
	var (
		cand          *preparedModelCall
		candPrepared  preparedDefinition
		candStateMsgs []*agentschema.Message
		candModelUser *agentschema.Message
	)
	buildAfter := func(next agenthistory.CompactionRecord) (*agentmodel.ModelRequestSnapshot, error) {
		np, nr := r.prep, r.prepReq
		nr.Compaction = agenthistory.CompactionStatePointer(next, true)
		if err := rematerializeDefinitionContext(gateCtx, nr, &np); err != nil {
			return nil, err
		}
		sMsgs, cs, err := r.prep.state.Archive.AdvanceContextState(r.transcript, np.fragments, np.state.ContextState, next, true)
		if err != nil {
			return nil, err
		}
		np.state.ContextState = cs
		candRaw := append(agentschema.CloneMessages(r.transcript), agentschema.CloneMessages(sMsgs)...)
		var mu *agentschema.Message
		if cand, mu, err = prepareHistoryModelCall(np, candRaw, next, true, r.input, r.activeUserIndex, mc); err != nil {
			return nil, err
		}
		candPrepared, candStateMsgs, candModelUser = np, sMsgs, mu
		return cand.call.Snapshot(), nil
	}
	next, changed, compactMetrics, compactErr := executeCompaction(
		gateCtx, r.prep, r.engine.sessionView(r.req.Snapshot), runViewForTurn(r.req.Snapshot),
		r.controlledTranscript(), compCtx, r.comp, r.compPresent, r.compStorage.Revision,
		agentcompaction.CompactionRequest{}, checkpointID, modelSnap, buildAfter,
		func(reason string, m agenthistory.CompactionMetrics) error {
			if reason != "degraded_no_progress_latch" {
				return nil
			}
			return r.emit(LiveEvent{Payload: agentevent.CompactionSkipped{ID: checkpointID, Reason: reason, Automatic: true, Metrics: m}})
		},
		func(m agenthistory.CompactionMetrics) error {
			return r.emit(LiveEvent{Payload: agentevent.CompactionStarted{ID: checkpointID, Automatic: true, Metrics: m}})
		},
	)
	if compactErr != nil {
		if gateCtx.Err() != nil {
			return nil, gateCtx.Err()
		}
		nextHealth := nextCompactionHealth(health, healthPresent, operationID, fp, compactErr)
		enc, err := json.Marshal(nextHealth)
		if err != nil {
			return nil, err
		}
		if err := r.emit(CapabilityState{Capability: agenthistory.CompactionHealthCapability, State: enc}); err != nil {
			return nil, err
		}
		if r.req.Snapshot.Capabilities == nil {
			r.req.Snapshot.Capabilities = make(map[string]json.RawMessage)
		}
		r.req.Snapshot.Capabilities[agenthistory.CompactionHealthCapability] = enc
		if err := r.emit(LiveEvent{Payload: agentevent.CompactionFailed{
			ID: checkpointID, Reason: nextHealth.FailureCode, Automatic: true,
			ConsecutiveFailures: nextHealth.ConsecutiveFailures, FailureFuseOpen: nextHealth.ConsecutiveFailures >= failureLimit, Metrics: compactMetrics,
		}}); err != nil {
			return nil, err
		}
		slog.WarnContext(gateCtx, "automatic Agent Compaction failed; continuing with the unchanged model request",
			"session", r.engine.key, "run_id", r.req.Snapshot.OperationID, "cycle", r.req.Snapshot.Cycle,
			"consecutive_failures", nextHealth.ConsecutiveFailures, "failure_fuse_open", nextHealth.ConsecutiveFailures >= failureLimit, "error", compactErr)
		return elided, nil
	}
	if healthPresent {
		if err := r.emit(CapabilityState{Capability: agenthistory.CompactionHealthCapability, Delete: true}); err != nil {
			return nil, err
		}
	}
	delete(r.req.Snapshot.Capabilities, agenthistory.CompactionHealthCapability)
	if !changed {
		return elided, nil
	}
	next, nextPresent := agenthistory.ClearCompaction(next, true, r.clearState, r.clearPresent)
	candTranscript := append(agentschema.CloneMessages(r.transcript), agentschema.CloneMessages(candStateMsgs)...)
	seq := candPrepared.state.ContextSequence
	if len(candStateMsgs) > 0 {
		candPrepared.state.ContextSequence++
	}
	candPrepared.state.ActiveModelUser, candPrepared.state.ActiveUserIndex = candModelUser, r.activeUserIndex
	cp, err := candPrepared.encodeActive(candTranscript, candModelUser, r.activeUserIndex)
	if err != nil {
		return nil, err
	}
	compState, err := json.Marshal(next)
	if err != nil {
		return nil, err
	}
	transition := TranscriptUpdated{State: cp, CapabilityStates: map[string]json.RawMessage{agenthistory.CompactionCapability: compState}}
	if err := r.engine.commitCanonicalContext(gateCtx, r.req, r.prep.definition.Canonical, seq, candStateMsgs, transition); err != nil {
		return nil, err
	}
	if err := r.emit(transition); err != nil {
		return nil, err
	}
	r.comp, r.compPresent, r.compStorage = next, nextPresent, next
	r.prepReq.Compaction = agenthistory.CompactionStatePointer(next, nextPresent)
	r.prep, r.transcript, r.activeModelUser = candPrepared, candTranscript, candModelUser
	if r.prep.state.HistoryHead.Identity != "" {
		r.transcript, r.prep.state.Archive = agenthistory.ArchiveHistory(r.transcript, r.prep.state.Archive, next, r.prep.state.ContextState)
		r.baseTranscript = r.transcript[:r.prep.state.Archive.Local(r.activeUserIndex)+1]
	}
	return cand, nil
}

func (r *cycleRun) buildLoopObserver(ctx context.Context, source agentevent.EventSource) *loopObserver {
	startedTools := make(map[string]bool)
	return &loopObserver{
		onModelAttempt: func(ordinal int) error {
			r.prep.state.LastResponseOrdinal = ordinal
			return r.emitActive(nil)
		},
		onTaskCompletions: func(comps []agentschema.TaskCompletion) error {
			ids, msgs := make([]string, len(comps)), make([]*agentschema.Message, len(comps))
			for i, c := range comps {
				ids[i], msgs[i] = c.ID, c.Message.Clone()
			}
			r.transcript = append(r.transcript, agentschema.CloneMessages(msgs)...)
			return r.commitAndEmit(ctx, msgs, ids)
		},
		onContinuation: func(msgs []*agentschema.Message) error {
			if len(r.transcript) == 0 || r.transcript[len(r.transcript)-1].Role != agentschema.Assistant || r.pendingToolIdx >= 0 {
				return errors.New("Agent continuation has no accepted assistant response")
			}
			if err := agentcanonical.ValidateContextCommitMessages(msgs); err != nil {
				return err
			}
			r.transcript = append(r.transcript[:len(r.transcript)-1], agentschema.CloneMessages(msgs)...)
			return r.commitAndEmit(ctx, msgs, nil)
		},
		onToolBatch: func(phase toolBatchPhase, msgs []*agentschema.Message) error {
			if r.pendingToolIdx < 0 || r.pendingToolIdx != len(r.transcript)-1 {
				return errors.New("canonical tool batch has no pending transcript owner")
			}
			switch phase {
			case toolBatchPrepared:
				if len(msgs) != 1 {
					return errors.New("prepared canonical tool batch requires one assistant message")
				}
				canon, err := canonicalToolBatchAssistant(r.transcript[r.pendingToolIdx], msgs[0])
				if err != nil {
					return err
				}
				r.transcript[r.pendingToolIdx], r.final = canon, canon.Clone()
				return r.emitActive(nil)
			case toolBatchCompleted:
				completed, err := completedCanonicalToolBatch(r.transcript[r.pendingToolIdx], msgs)
				if err != nil {
					return err
				}
				r.transcript, r.final, r.pendingToolIdx = append(r.transcript[:r.pendingToolIdx], completed...), completed[0].Clone(), -1
				return r.commitAndEmit(ctx, completed, nil)
			default:
				return fmt.Errorf("unsupported canonical tool batch phase %q", phase)
			}
		},
		onToolExecution: func(ev *toolExecutionEvent) error {
			return r.engine.emitToolExecution(ctx, r.req, ev, source, r.prep.definition.Effects, startedTools, r.emit)
		},
		onLiveEvent: func(payload agentevent.EventPayload) error {
			return r.emit(LiveEvent{Payload: payload})
		},
		onAssistantMessage: func(msg *agentschema.Message, ordinal int, discarded bool) error {
			if msg == nil {
				return nil
			}
			if ordinal > 0 {
				msg.AgentMeta = &agentschema.AgentMessageMeta{ModelResponseOrdinal: ordinal}
			}
			var usage agentschema.TokenUsage
			finishReason := ""
			if msg.ResponseMeta != nil {
				finishReason = msg.ResponseMeta.FinishReason
				if msg.ResponseMeta.Usage != nil {
					usage = *msg.ResponseMeta.Usage
				}
			}
			if err := r.emit(LiveEvent{Payload: agentevent.ModelCompleted{Usage: usage, FinishReason: finishReason, RequestedTools: modelRequestedToolNames(msg.ToolCalls), Source: source}}); err != nil {
				return err
			}
			if discarded {
				return nil
			}
			r.transcript = append(r.transcript, agentschema.CloneMessage(msg))
			if len(msg.ToolCalls) > 0 {
				if r.pendingToolIdx >= 0 {
					return errors.New("assistant tool batch arrived before the prior batch completed")
				}
				r.pendingToolIdx = len(r.transcript) - 1
			}
			r.final = agentschema.CloneMessage(msg)
			if len(msg.ToolCalls) > 0 {
				return r.emitActive(nil)
			}
			return nil
		},
		onToolMessage: func(_ *agentschema.Message, _, _ string) error {
			if r.pendingToolIdx < 0 {
				return errors.New("tool result arrived without a canonical tool batch boundary")
			}
			return nil
		},
	}
}

var controlStatusMap = map[ControlKind]Status{
	ControlPreempt: Preempted,
	ControlAbort:   Aborted,
	ControlSuspend: Suspended,
}

func checkDefinitionIdentity(state engineTranscript, prepared preparedDefinition) error {
	if state.DefinitionKey != "" && state.DefinitionKey != prepared.state.DefinitionKey {
		return fmt.Errorf("%w: definition_key have=%q want=%q", agentschema.ErrDefinitionMismatch, prepared.state.DefinitionKey, state.DefinitionKey)
	}
	if state.BehaviorKey != "" && state.BehaviorKey != prepared.state.BehaviorKey {
		return fmt.Errorf("%w: behavior_key changed", agentschema.ErrDefinitionMismatch)
	}
	return nil
}

func (engine *Engine) finalizeOutput(
	ctx context.Context, req Request, input agentschema.Input, prepared preparedDefinition,
	capabilities *capabilityStateClient, modelRequest *agentmodel.ModelRequestSnapshot,
	final *agentschema.Message, transcript []*agentschema.Message, emit EventSink,
) (Result, error) {
	_, finish := agentmodel.ClassifyResponseFinishReason(final.ResponseMeta)
	var cont *Continuation
	var err error
	if !finish.Incomplete() {
		if cont, err = engine.evaluateGoal(ctx, req, input, prepared, capabilities, modelRequest, final, emit); err != nil {
			return Result{}, err
		}
	}
	enc, err := prepared.encode(transcript, nil, 0)
	if err != nil {
		return Result{}, err
	}
	if err := emit(AssistantFinal{Content: final.Content, Thinking: final.ReasoningContent, State: enc, Continuation: cont}); err != nil {
		return Result{}, err
	}
	if finish.Incomplete() {
		return Result{Status: Incomplete, Reason: finish.TerminalReason()}, nil
	}
	return Result{Status: Completed}, nil
}

func (engine *Engine) settledControl(kind ControlKind, ctrlErr error, prepared preparedDefinition, msgs []*agentschema.Message, emit EventSink) (Result, error, bool) {
	if ctrlErr != nil {
		return Result{}, ctrlErr, true
	}
	status, ok := controlStatusMap[kind]
	if !ok {
		return Result{}, nil, false
	}
	enc, err := prepared.encode(msgs, prepared.state.ActiveModelUser, prepared.state.ActiveUserIndex)
	if err != nil {
		return Result{}, err, true
	}
	if err := emit(TranscriptUpdated{State: enc}); err != nil {
		return Result{}, err, true
	}
	return Result{Status: status}, nil, true
}

func toolCompletedOutputSummary(transcript []*agentschema.Message, final *agentschema.Message) *agentschema.Message {
	summary := &agentschema.Message{Role: agentschema.Assistant}
	if final != nil {
		cp := final.Clone()
		summary.Content, summary.ReasoningContent, summary.ResponseMeta = cp.Content, cp.ReasoningContent, cp.ResponseMeta
	}
	if strings.TrimSpace(summary.Content) != "" {
		return summary
	}
	for i := len(transcript) - 1; i >= 0; i-- {
		if c := transcript[i]; c != nil && c.Role == agentschema.Assistant && strings.TrimSpace(c.Content) != "" {
			summary.Content = c.Content
			return summary
		}
	}
	return summary
}

func (engine *Engine) evaluateGoal(
	ctx context.Context, request Request, acceptedInput agentschema.Input, prepared preparedDefinition,
	capabilities *capabilityStateClient, modelRequest *agentmodel.ModelRequestSnapshot, final *agentschema.Message, emit EventSink,
) (*Continuation, error) {
	manager := prepared.definition.Goal
	if manager == nil {
		return nil, nil
	}
	state, present, err := capabilities.goal()
	if err != nil {
		return nil, err
	}
	decision, err := manager.AfterRun(ctx, agentgoal.GoalAfterRunRequest{
		Session: engine.sessionView(request.Snapshot),
		Run:     runViewForTurn(request.Snapshot), Input: acceptedInput,
		State: state, Present: present, Result: agentschema.Result{Status: agentschema.ResultCompleted},
		ModelRequest: modelRequest, Final: agentschema.CloneMessage(final),
	})
	if decision.Usage != nil {
		if err := emit(LiveEvent{Payload: agentevent.ModelCompleted{Usage: *decision.Usage, FinishReason: decision.FinishReason}}); err != nil {
			return nil, err
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if emitErr := emit(LiveEvent{Payload: agentevent.GoalEvaluationFailed{
			GoalID: state.ID, GoalRevision: state.Revision, Code: agentevent.GoalEvaluationFailedCode, Detail: err.Error(),
		}}); emitErr != nil {
			return nil, emitErr
		}
		slog.WarnContext(ctx, "Agent Goal evaluation failed; stopping autonomous continuation without changing Goal state",
			"session", engine.key, "run_id", request.Snapshot.OperationID, "cycle", request.Snapshot.Cycle, "goal_id", state.ID, "goal_revision", state.Revision, "error", err)
		return nil, nil
	}
	slog.InfoContext(ctx, "Agent Goal evaluation completed",
		"session", engine.key, "run_id", request.Snapshot.OperationID, "cycle", request.Snapshot.Cycle, "goal_id", state.ID, "goal_revision", state.Revision, "verdict", decision.Verdict, "reason", decision.Reason)
	switch decision.Verdict {
	case agentgoal.GoalVerdictComplete, agentgoal.GoalVerdictBlocked:
		kind := agentschema.GoalComplete
		if decision.Verdict == agentgoal.GoalVerdictBlocked {
			kind = agentschema.GoalBlock
		}
		_, updErr := capabilities.updateGoal(ctx, manager, engine.sessionView(request.Snapshot), runViewForTurn(request.Snapshot), agentschema.GoalMutation{
				Kind: kind, ExpectedID: state.ID, ExpectedRevision: state.Revision, Report: decision.Reason,
				MutationID: fmt.Sprintf("goal-evaluation-%s-%d-%s", request.Snapshot.OperationID, request.Snapshot.Cycle, decision.Verdict),
			})
		if errors.Is(updErr, agentexecution.ErrCapabilityStateConflict) {
			slog.InfoContext(ctx, "discarded stale Agent Goal terminal evaluation", "session", engine.key, "run_id", request.Snapshot.OperationID, "cycle", request.Snapshot.Cycle, "goal_id", state.ID, "goal_revision", state.Revision, "verdict", decision.Verdict)
			return nil, nil
		}
		if updErr != nil {
			return nil, fmt.Errorf("commit Goal evaluation: %w", updErr)
		}
		return nil, nil
	case agentgoal.GoalVerdictContinue:
		if strings.TrimSpace(decision.Input.Text) == "" {
			return nil, errors.New("Goal continuation requires a non-empty prompt")
		}
		if err := capabilities.assertGoalCurrent(); errors.Is(err, agentexecution.ErrCapabilityStateConflict) {
			slog.InfoContext(ctx, "discarded stale Agent Goal continuation", "session", engine.key, "run_id", request.Snapshot.OperationID, "cycle", request.Snapshot.Cycle, "goal_id", state.ID, "goal_revision", state.Revision)
			return nil, nil
		} else if err != nil {
			return nil, fmt.Errorf("fence Goal continuation: %w", err)
		}
	default:
		slog.WarnContext(ctx, "Agent Goal evaluator returned no actionable verdict; stopping autonomous continuation", "session", engine.key, "run_id", request.Snapshot.OperationID, "cycle", request.Snapshot.Cycle, "goal_id", state.ID, "goal_revision", state.Revision, "verdict", decision.Verdict)
		return nil, nil
	}
	in := decision.Input
	in.IdempotencyKey = ""
	encoded, runInput, err := EncodeInput(in)
	if err != nil {
		return nil, fmt.Errorf("encode Goal continuation: %w", err)
	}
	runInput.Envelope = encoded
	fp, err := agentschema.HashCanonical(struct {
		OperationID string
		Cycle       int
		GoalID      string
		Revision    uint64
		Input       json.RawMessage
	}{request.Snapshot.OperationID, request.Snapshot.Cycle, state.ID, state.Revision, encoded})
	if err != nil {
		return nil, err
	}
	return &Continuation{CommandID: "goal-continuation-" + fp[:32], Input: runInput, Autonomous: true}, nil
}

func validActiveUserBoundary(archive *agenthistory.HistoryArchive, messages []*agentschema.Message, activeModelUser *agentschema.Message, activeUserIndex int) bool {
	if activeModelUser == nil || activeModelUser.Role != agentschema.User ||
		activeUserIndex < 0 || activeUserIndex >= archive.Count(messages) || !archive.Contains(activeUserIndex) {
		return false
	}
	m := messages[archive.Local(activeUserIndex)]
	return m != nil && m.Role == agentschema.User && !agenthistory.IsContextStateMessage(m)
}

func (p preparedDefinition) encodeActive(messages []*agentschema.Message, activeModelUser *agentschema.Message, activeUserIndex int) (json.RawMessage, error) {
	if !validActiveUserBoundary(p.state.Archive, messages, activeModelUser, activeUserIndex) {
		return nil, errors.New("encode active Agent transcript requires a valid model user boundary")
	}
	return p.encode(messages, activeModelUser, activeUserIndex)
}

func (p preparedDefinition) encode(messages []*agentschema.Message, activeModelUser *agentschema.Message, activeUserIndex int) (json.RawMessage, error) {
	st := p.state
	st.Version = transcriptVersion(st.Archive)
	st.PreparedContext = snapshotPreparedContext(p)
	st.Messages = agentschema.CloneMessages(messages)
	st.ContextState = agenthistory.CloneContextStateSnapshot(st.ContextState)
	st.ActiveModelUser, st.ActiveUserIndex = agentschema.CloneMessage(activeModelUser), activeUserIndex
	st.HostData = agentschema.CloneHostData(st.HostData)
	encoded, err := json.Marshal(st)
	if err != nil {
		return nil, fmt.Errorf("encode Agent transcript: %w", err)
	}
	return encoded, nil
}

func materializedDefinitionFingerprint(prepared preparedDefinition) (string, error) {
	return agentschema.HashCanonical(struct {
		BehaviorKey        string
		Tools              []agenttool.ToolDefinitionSnapshot
		Context            []agenthistory.ContextFragmentIdentity
		GoalReservedTokens int
	}{prepared.state.BehaviorKey, append([]agenttool.ToolDefinitionSnapshot(nil), prepared.toolSnapshots...), contextFragmentIdentities(prepared.fragments), prepared.goalReservedTokens})
}

func decodeEngineTranscript(encoded json.RawMessage) (engineTranscript, error) {
	if len(encoded) == 0 || string(encoded) == "null" {
		return engineTranscript{Version: engineTranscriptVersion}, nil
	}
	var state engineTranscript
	if err := json.Unmarshal(encoded, &state); err != nil {
		return engineTranscript{}, fmt.Errorf("decode Agent transcript: %w", err)
	}
	return state, validateEngineTranscript(&state)
}

func validateEngineTranscript(state *engineTranscript) error {
	if state.Version != engineTranscriptVersion && state.Version != 2 {
		return fmt.Errorf("unsupported Agent transcript version %d", state.Version)
	}
	if state.ContextSequence < 0 {
		return errors.New("decode Agent transcript: context sequence cannot be negative")
	}
	if state.PreparedContext != nil {
		if state.PreparationStage != enginePreparationMaterialized {
			return errors.New("prepared Agent context has no materialized cycle")
		}
		if err := state.PreparedContext.validate(); err != nil {
			return err
		}
	}
	if err := state.Archive.Validate(state.Messages); err != nil {
		return err
	}
	state.Messages = agentschema.CloneMessages(state.Messages)
	state.ContextState = agenthistory.CloneContextStateSnapshot(state.ContextState)
	state.ActiveModelUser = agentschema.CloneMessage(state.ActiveModelUser)
	state.HostData = agentschema.CloneHostData(state.HostData)
	if state.ActiveModelUser != nil && !validActiveUserBoundary(state.Archive, state.Messages, state.ActiveModelUser, state.ActiveUserIndex) {
		return errors.New("Agent transcript has an invalid active model user projection")
	}
	return agenthistory.ValidateContextStateSnapshotInArchive(state.ContextState, state.Messages, state.Archive)
}

// engineControls consumes run controls across preparation and loop execution.
type engineControls struct {
	ctx         context.Context
	cancel      context.CancelFunc
	done, ended chan struct{}
	stopOnce    sync.Once
	cycle       int
	mu          sync.Mutex
	control     ControlKind
	failure     error
	loop        *cancelControl
	client      *engineInteractionClient
}

func startEngineControls(ctx context.Context, controls <-chan Control, cycle int) (context.Context, *engineControls) {
	if ctx == nil {
		ctx = context.Background()
	}
	workCtx, cancel := context.WithCancel(ctx)
	w := &engineControls{ctx: workCtx, cancel: cancel, done: make(chan struct{}), ended: make(chan struct{}), cycle: cycle}
	var endOnce sync.Once
	finish := func() { endOnce.Do(func() { close(w.ended) }) }
	drain := func() {
		for {
			select {
			case c, ok := <-controls:
				if !ok {
					return
				}
				w.handle(c)
			default:
				return
			}
		}
	}
	agentasync.SafeGo(func() {
		defer finish()
		for {
			select {
			case c, ok := <-controls:
				if !ok {
					return
				}
				w.handle(c)
			case <-w.done:
				// Drain already-buffered controls before returning so a preempt,
				// abort, or suspend queued right as the loop finishes is not lost.
				drain()
				return
			case <-w.ctx.Done():
				drain()
				return
			}
		}
	}, func(err error) {
		w.mu.Lock()
		w.failure = err
		w.mu.Unlock()
		w.cancel()
		finish()
	})
	return workCtx, w
}

func (w *engineControls) handle(c Control) {
	switch c.Kind {
	case ControlPreempt, ControlAbort, ControlSuspend:
		// Ignore a preemption targeted at an earlier cycle that already finished
		// before its control goroutine drained the channel.
		if c.Kind == ControlPreempt && c.TargetCycle > 0 && w.cycle > 0 && c.TargetCycle != w.cycle {
			return
		}
		w.mu.Lock()
		if c.Kind == ControlAbort || (c.Kind == ControlSuspend && w.control != ControlAbort) || w.control == "" {
			w.control = c.Kind
		}
		loop, client := w.loop, w.client
		w.mu.Unlock()
		if loop == nil {
			w.cancel()
			return
		}
		mode := cancelAfterModel | cancelAfterTools
		if c.Kind == ControlAbort || c.Kind == ControlSuspend {
			mode |= cancelModel
			if client != nil {
				client.interrupt()
			}
		}
		loop.request(mode)
	case ControlInteractionResolved:
		w.mu.Lock()
		client := w.client
		w.mu.Unlock()
		if client != nil {
			client.deliver(c.InteractionID, c.Resolution)
		}
	}
}

func (w *engineControls) bindLoop(cancel *cancelControl, client *engineInteractionClient) ControlKind {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.loop, w.client = cancel, client
	return w.control
}
func (w *engineControls) kind() ControlKind { w.mu.Lock(); defer w.mu.Unlock(); return w.control }
func (w *engineControls) err() error        { w.mu.Lock(); defer w.mu.Unlock(); return w.failure }
func (w *engineControls) stop()             { w.stopOnce.Do(func() { close(w.done) }); <-w.ended }
func (w *engineControls) close()            { w.stop(); w.cancel() }

func (w *engineControls) result(fallback error) (Result, error, bool) {
	w.mu.Lock()
	ctrl, fail := w.control, w.failure
	w.mu.Unlock()
	if fail != nil {
		return Result{}, fail, true
	}
	if status, ok := controlStatusMap[ctrl]; ok {
		return Result{Status: status}, nil, true
	}
	return Result{}, fallback, false
}
