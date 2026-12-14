package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"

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
	transcript   engineTranscript
	clearState   agenthistory.ClearState
	clearPresent bool
	comp         agenthistory.CompactionRecord
	compPresent  bool
	compStorage  agenthistory.CompactionRecord
}

func decodeHistoryState(rawState json.RawMessage, caps map[string]json.RawMessage, applyClear bool) (decodedHistoryState, error) {
	var out decodedHistoryState
	var err error
	if out.transcript, err = decodeEngineTranscript(rawState); err != nil {
		return out, err
	}
	if applyClear {
		out.clearState, out.clearPresent, err = applyClearToTranscript(&out.transcript, caps)
	} else {
		out.clearState, out.clearPresent, err = agenthistory.ClearStateFrom(caps)
	}
	if err != nil {
		return out, err
	}
	var storagePresent bool
	if out.compStorage, storagePresent, err = agenthistory.CompactionStateFrom(caps); err != nil {
		return out, err
	}
	out.comp, out.compPresent = agenthistory.ClearCompaction(out.compStorage, storagePresent, out.clearState, out.clearPresent)
	return out, nil
}

func (engine *Engine) Run(ctx context.Context, request Request, emit EventSink) (result Result, resultErr error) {
	if engine == nil || engine.source == nil {
		return Result{}, agentschema.ErrDefinitionUnavailable
	}
	if emit == nil {
		return Result{}, errors.New("Agent Engine Event sink is required")
	}
	ctx, controls := startEngineControls(ctx, request.Controls)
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
	state, clearState, clearPresent := hist.transcript, hist.clearState, hist.clearPresent
	comp, compPresent, compStorage := hist.comp, hist.compPresent, hist.compStorage
	continuingInput := state.ownsDefinition(request.Snapshot) && state.ActiveModelUser != nil
	controlTranscript := agentschema.CloneMessages(state.Messages)
	if !continuingInput {
		controlTranscript = append(controlTranscript, agentschema.UserMessageWithAttachments(strings.TrimSpace(input.Text), input.Attachments))
	}
	var controlPrepared *preparedDefinition
	prepCheckpoint = func() error {
		var enc json.RawMessage
		var cpErr error
		if controlPrepared != nil {
			enc, cpErr = encodeEngineTranscript(*controlPrepared, controlTranscript)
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
	sameCycle := state.ownsDefinition(request.Snapshot)
	prepReq := engine.prepareRequest(request.Snapshot, input, reason, state, agenthistory.CompactionStatePointer(comp, compPresent))
	if !sameCycle {
		prepReq.DefinitionKey, prepReq.BehaviorKey = "", ""
	}
	prepared, err := prepareDefinitionBase(ctx, engine.source, prepReq)
	if err != nil {
		return Result{}, err
	}
	if sameCycle {
		prepared.contextSequence, prepared.lastResponseOrdinal = state.ContextSequence, state.LastResponseOrdinal
		prepared.activeModelUser, prepared.activeUserIndex = agentschema.CloneMessage(state.ActiveModelUser), state.ActiveUserIndex
	}
	prepared.hostData, prepared.clearRevision = agentschema.CloneHostData(input.HostData), state.ClearRevision
	prepared.contextState = agenthistory.CloneContextStateSnapshot(state.ContextState)
	prepared.archive, prepared.historyHead = state.Archive, state.HistoryHead
	if prepared.elision, err = agenthistory.ElisionStateFrom(request.Snapshot.Capabilities); err != nil {
		return Result{}, err
	}
	prepared.definitionOperationID, prepared.definitionCommandID, prepared.definitionCycle = request.Snapshot.OperationID, request.Snapshot.CommandID, request.Snapshot.Cycle
	prepared.preparationStage = enginePreparationBase
	resumeMaterialized := sameCycle && state.PreparationStage == enginePreparationMaterialized
	if sameCycle {
		if err := checkDefinitionIdentity(state, prepared); err != nil {
			return Result{}, err
		}
	}
	if !resumeMaterialized {
		controlPrepared = &prepared
		if cp, err := encodeEngineTranscriptState(prepared, state.Messages, prepared.activeModelUser, prepared.activeUserIndex); err != nil {
			return Result{}, fmt.Errorf("encode pre-commit Agent transcript: %w", err)
		} else if err := emit(TranscriptUpdated{State: cp}); err != nil {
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
	prepared.materializedFingerprint, prepared.preparationStage = matFP, enginePreparationMaterialized
	controlPrepared = &prepared
	if cp, err := encodeEngineTranscriptState(prepared, state.Messages, prepared.activeModelUser, prepared.activeUserIndex); err != nil {
		return Result{}, fmt.Errorf("encode materialized Agent transcript: %w", err)
	} else if err := emit(TranscriptUpdated{State: cp}); err != nil {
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
				committed, err := engine.commitCanonicalOutput(ctx, request, final, commitWindow, prepared.archive.Local(state.ActiveUserIndex), prepared.definition.Canonical, mode)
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
	stateMessages, nextCS, err := prepared.archive.AdvanceContextState(state.Messages, prepared.fragments, prepared.contextState, comp, compPresent)
	if err != nil {
		return Result{}, err
	}
	prepared.contextState = nextCS
	cycleStateTranscript := append(agentschema.CloneMessages(state.Messages), agentschema.CloneMessages(stateMessages)...)
	if len(stateMessages) > 0 {
		seq := prepared.contextSequence
		prepared.contextSequence++
		cp, err := encodeEngineTranscriptState(prepared, cycleStateTranscript, prepared.activeModelUser, prepared.activeUserIndex)
		if err != nil {
			return Result{}, err
		}
		if err := engine.commitCanonicalContext(ctx, request, prepared.definition.Canonical, seq, stateMessages, TranscriptUpdated{State: cp}); err != nil {
			return Result{}, err
		}
	}
	summaryLimit := 0
	if prepared.definition.Compaction != nil {
		summaryLimit = prepared.definition.Compaction.SummaryLimitBytes()
	}
	effectiveTranscript, err := prepared.archive.EffectiveHistoryMessages(cycleStateTranscript, prepared.elision, comp, compPresent, summaryLimit)
	if err != nil {
		return Result{}, err
	}
	activeUserIndex := prepared.archive.Count(cycleStateTranscript)
	var resumedTail []*agentschema.Message
	if continuingInput {
		activeUserIndex = state.ActiveUserIndex
		modelUserIndex := prepared.archive.CompactionMessageIndex(cycleStateTranscript, comp, compPresent, activeUserIndex)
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
	prepared.activeModelUser, prepared.activeUserIndex = activeModelUser, activeUserIndex
	stablePrefixMessages := stableContextPrefixMessages(prepared.fragments, comp, compPresent)
	baseTranscript := agentschema.CloneMessages(cycleStateTranscript)
	if !continuingInput {
		baseTranscript = append(baseTranscript, agentschema.UserMessageWithAttachments(strings.TrimSpace(input.Text), input.Attachments))
	}
	if cp, err := encodeActiveEngineTranscript(prepared, baseTranscript, activeModelUser, activeUserIndex); err != nil {
		return Result{}, err
	} else if err := emit(TranscriptUpdated{State: cp}); err != nil {
		return Result{}, err
	}
	controlTranscript = agentschema.CloneMessages(baseTranscript)
	permissionStage := &permissionMiddleware{
		BaseMiddleware: &agentmiddleware.BaseMiddleware{},
		policy:         agentpermission.EffectivePermissionPolicy(prepared.definition.Permission),
		session:        agentschema.SessionView{Key: engine.key, Revision: request.Snapshot.ContextCursor},
		run:            runViewForTurn(request.Snapshot),
		attachments:    agentschema.AttachmentsFromMessages(modelMessages),
	}
	transcript := agentschema.CloneMessages(baseTranscript)
	pendingToolIdx := -1
	controlledTranscript := func() []*agentschema.Message {
		if pendingToolIdx >= 0 {
			return agentschema.CloneMessages(transcript[:pendingToolIdx+1])
		}
		return agentschema.CloneMessages(transcript)
	}
	var finalModelRequest *agentmodel.ModelRequestSnapshot
	gate, err := engine.buildModelCallGate(request, &prepared, &prepReq, input, &transcript, &baseTranscript, &activeModelUser, activeUserIndex,
		&comp, &compPresent, &compStorage, clearState, clearPresent, controlledTranscript, &finalModelRequest, emit)
	if err != nil {
		return Result{}, err
	}
	loop, err := newPreparedDefinitionLoop(ctx, prepared, append([]agentmiddleware.Middleware(nil), prepared.definition.Middlewares...), permissionStage, gate)
	if err != nil {
		return Result{}, err
	}
	cancelCtrl := newLoopCancellation()
	completion := &runCompletionControl{cancel: cancelCtrl}
	interactions := newEngineInteractionClient(agentinteraction.EffectiveInteractionPolicy(prepared.definition.Interaction), emit)
	acceptedCtrl := controls.bindLoop(cancelCtrl, interactions)
	loopBound = true
	state.Messages, controlTranscript, cycleStateTranscript, effectiveTranscript = nil, nil, nil, nil
	if res, ctrlErr, handled := engine.settledControl(acceptedCtrl, nil, prepared, baseTranscript, emit); handled {
		return res, ctrlErr
	}
	capabilities := newCapabilityStateClient(request.Snapshot.Capabilities, emit)
	scope, _ := agentsession.CanonicalKey(engine.key)
	loopCtx := agentexecution.ContextWithCapabilityState(ctx, capabilities)
	loopCtx = agentinteraction.ContextWithInteractionClient(loopCtx, interactions)
	loopCtx = agentexecution.ContextWithCompletionRequest(loopCtx, completion.requestCompletion)
	loopCtx = agentexecution.ContextWithInvocationIdentity(loopCtx, agentexecution.InvocationIdentity{Scope: scope, OperationID: request.Snapshot.OperationID, Cycle: request.Snapshot.Cycle})
	loopCtx = context.WithValue(loopCtx, agentexecution.ModelResponseSeedKey{}, prepared.lastResponseOrdinal)
	if loopCtx, err = contextWithProviderCacheKey(loopCtx, engine.key, engine.cacheKeys); err != nil {
		return Result{}, err
	}
	var final *agentschema.Message
	observer := engine.buildLoopObserver(ctx, request, loop.eventSource(), &prepared, &transcript, &activeModelUser, activeUserIndex, &pendingToolIdx, &final, emit)
	loopErr := loop.run(loopCtx, &loopInput{
		Messages: modelMessages, EnableStreaming: true, stablePrefixMessages: stablePrefixMessages, activeUserMessage: activeModelUser,
	}, cancelCtrl, observer)
	controls.stop()
	if loopErr != nil {
		if res, ctrlErr, handled := engine.settledControl(controls.kind(), controls.err(), prepared, controlledTranscript(), emit); handled {
			return res, ctrlErr
		}
		var cancelErr *cancelError
		if !completion.requestedCompletion() || !errors.As(loopErr, &cancelErr) || cancelErr.Info == nil || cancelErr.Info.Mode&cancelAfterTools == 0 {
			return Result{}, loopErr
		}
	}
	if res, ctrlErr, handled := engine.settledControl(controls.kind(), controls.err(), prepared, controlledTranscript(), emit); handled {
		return res, ctrlErr
	}
	outputMode := commitOutputAssistant
	if completion.requestedCompletion() && final != nil && len(final.ToolCalls) != 0 {
		final, outputMode = toolCompletedOutputSummary(transcript[len(baseTranscript):], final), commitOutputToolCompleted
	}
	if final == nil || len(final.ToolCalls) != 0 {
		return Result{}, errors.New("Agent modelToolLoop completed without a final assistant message")
	}
	committed, err := engine.commitCanonicalOutput(ctx, request, final, transcript, prepared.archive.Local(activeUserIndex), prepared.definition.Canonical, outputMode)
	if err != nil {
		return Result{}, err
	}
	final = committed.output
	if outputMode == commitOutputAssistant {
		if len(transcript) == 0 || transcript[len(transcript)-1] == nil || transcript[len(transcript)-1].Role != agentschema.Assistant {
			return Result{}, errors.New("Agent transcript lost the final assistant message")
		}
		transcript[len(transcript)-1] = agentschema.CloneMessage(final)
	}
	if committed.canonicalMessages != nil {
		transcript = committed.canonicalMessages
	}
	return engine.finalizeOutput(ctx, request, input, prepared, capabilities, finalModelRequest, final, transcript, emit)
}

func (engine *Engine) buildModelCallGate(
	request Request, prepared *preparedDefinition, prepReq *PrepareRequest, input agentschema.Input,
	transcript, baseTranscript *[]*agentschema.Message, activeModelUser **agentschema.Message, activeUserIndex int,
	comp *agenthistory.CompactionRecord, compPresent *bool, compStorage *agenthistory.CompactionRecord,
	clearState agenthistory.ClearState, clearPresent bool, controlledTranscript func() []*agentschema.Message,
	finalModelRequest **agentmodel.ModelRequestSnapshot, emit EventSink,
) (modelCallGate, error) {
	var maintenance modelCallGate
	if len(prepared.definition.Middlewares) != 0 || prepared.definition.Compaction != nil || prepared.definition.Elision != nil {
		maintenance = func(gateCtx context.Context, call *modelCall, mc *modelStepContext) (*preparedModelCall, error) {
			if metrics, ok := mc.TakeContextNormalization(); ok {
				if err := emit(LiveEvent{Payload: agentevent.ContextNormalized{
					RepairCount: metrics.RepairCount, MessagesBefore: metrics.MessagesBefore, MessagesAfter: metrics.MessagesAfter,
				}}); err != nil {
					return nil, err
				}
			}
			if call == nil {
				return nil, errors.New("Agent maintenance gate received a nil model call")
			}
			provMsgs, err := projectToolArtifactPaths(gateCtx, prepared.definition.Artifacts, call.Messages)
			if err != nil {
				return nil, err
			}
			call.providerMessages = provMsgs
			nextElision, elided, elisionErr := prepareElision(gateCtx, *prepared, controlledTranscript(), *comp, *compPresent, call.Snapshot(),
				func(next agenthistory.ElisionRecord) (*preparedModelCall, error) {
					np := *prepared
					np.elision = next
					cand, _, err := prepareHistoryModelCall(np, *transcript, *comp, *compPresent, input, activeUserIndex, mc)
					return cand, err
				})
			if gateCtx.Err() != nil {
				return nil, gateCtx.Err()
			}
			if elisionErr != nil {
				slog.WarnContext(gateCtx, "Agent Elision preparation failed; retaining tool bodies", "session", engine.key, "error", elisionErr)
			} else if elided != nil {
				enc, err := json.Marshal(nextElision)
				if err != nil {
					return nil, err
				}
				if err := emit(CapabilityState{Capability: agenthistory.ElisionCapability, State: enc}); err != nil {
					return nil, err
				}
				prepared.elision, call = nextElision, elided.call
				slog.InfoContext(gateCtx, "Agent Elision committed", "session", engine.key, "revision", nextElision.Revision,
					"results_elided", nextElision.Metrics.ResultsElided, "tokens_before", nextElision.Metrics.TokensBefore,
					"tokens_after", nextElision.Metrics.TokensAfter, "cache_prefix_tokens", nextElision.Metrics.CacheExpectedPrefixTokens)
			}
			if prepared.definition.Compaction == nil {
				return elided, nil
			}
			compCtx, err := agenthistory.ElisionForHistory(prepared.elision, *comp, *compPresent).ProjectArchive(controlledTranscript(), prepared.archive)
			if err != nil {
				return nil, err
			}
			compCtx[prepared.archive.Local(activeUserIndex)] = (*activeModelUser).Clone()
			if compCtx, err = projectToolArtifactPaths(gateCtx, prepared.definition.Artifacts, compCtx); err != nil {
				return nil, err
			}
			modelSnap := call.Snapshot()
			fp, err := automaticCompactionFingerprint(*prepared, *comp, *compPresent, modelSnap)
			if err != nil {
				return nil, err
			}
			health, healthPresent, err := compactionHealthStateFrom(request.Snapshot.Capabilities)
			if err != nil {
				return nil, err
			}
			failureLimit := normalizedAutomaticCompactionFailureLimit(prepared.definition.Execution)
			checkpointID := fmt.Sprintf("compaction-%s-%d-%d", request.Snapshot.OperationID, request.Snapshot.Cycle, max(comp.Revision, compStorage.Revision)+1)
			if healthPresent && health.Fingerprint == fp && health.ConsecutiveFailures >= failureLimit {
				if err := emit(LiveEvent{Payload: agentevent.CompactionSkipped{
					ID: checkpointID, Reason: "consecutive_failure_fuse", Automatic: true,
					ConsecutiveFailures: health.ConsecutiveFailures, FailureFuseOpen: true, Metrics: comp.Metrics,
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
				np, nr := *prepared, *prepReq
				nr.Compaction = agenthistory.CompactionStatePointer(next, true)
				if err := rematerializeDefinitionContext(gateCtx, nr, &np); err != nil {
					return nil, err
				}
				sMsgs, cs, err := prepared.archive.AdvanceContextState(*transcript, np.fragments, np.contextState, next, true)
				if err != nil {
					return nil, err
				}
				np.contextState = cs
				candRaw := append(agentschema.CloneMessages(*transcript), agentschema.CloneMessages(sMsgs)...)
				var mu *agentschema.Message
				if cand, mu, err = prepareHistoryModelCall(np, candRaw, next, true, input, activeUserIndex, mc); err != nil {
					return nil, err
				}
				candPrepared, candStateMsgs, candModelUser = np, sMsgs, mu
				return cand.call.Snapshot(), nil
			}
			next, nextPresent, changed, compactMetrics, compactErr := engine.prepareAutomaticCompaction(
				gateCtx, request, *prepared, controlledTranscript(), compCtx, modelSnap, *comp, *compPresent, *compStorage, buildAfter, emit,
			)
			if compactErr != nil {
				if gateCtx.Err() != nil {
					return nil, gateCtx.Err()
				}
				nextHealth := nextCompactionHealth(health, healthPresent, fp, compactErr)
				if enc, err := json.Marshal(nextHealth); err != nil {
					return nil, err
				} else if err := emit(CapabilityState{Capability: agenthistory.CompactionHealthCapability, State: enc}); err != nil {
					return nil, err
				} else {
					if request.Snapshot.Capabilities == nil {
						request.Snapshot.Capabilities = make(map[string]json.RawMessage)
					}
					request.Snapshot.Capabilities[agenthistory.CompactionHealthCapability] = enc
				}
				if err := emit(LiveEvent{Payload: agentevent.CompactionFailed{
					ID: checkpointID, Reason: nextHealth.FailureCode, Automatic: true,
					ConsecutiveFailures: nextHealth.ConsecutiveFailures, FailureFuseOpen: nextHealth.ConsecutiveFailures >= failureLimit, Metrics: compactMetrics,
				}}); err != nil {
					return nil, err
				}
				slog.WarnContext(gateCtx, "automatic Agent Compaction failed; continuing with the unchanged model request",
					"session", engine.key, "run_id", request.Snapshot.OperationID, "cycle", request.Snapshot.Cycle,
					"consecutive_failures", nextHealth.ConsecutiveFailures, "failure_fuse_open", nextHealth.ConsecutiveFailures >= failureLimit, "error", compactErr)
				return elided, nil
			}
			if healthPresent {
				if err := emit(CapabilityState{Capability: agenthistory.CompactionHealthCapability, Delete: true}); err != nil {
					return nil, err
				}
			}
			delete(request.Snapshot.Capabilities, agenthistory.CompactionHealthCapability)
			next, nextPresent = agenthistory.ClearCompaction(next, nextPresent, clearState, clearPresent)
			if !changed {
				return elided, nil
			}
			candTranscript := append(agentschema.CloneMessages(*transcript), agentschema.CloneMessages(candStateMsgs)...)
			seq := candPrepared.contextSequence
			if len(candStateMsgs) > 0 {
				candPrepared.contextSequence++
			}
			candPrepared.activeModelUser, candPrepared.activeUserIndex = candModelUser, activeUserIndex
			cp, err := encodeActiveEngineTranscript(candPrepared, candTranscript, candModelUser, activeUserIndex)
			if err != nil {
				return nil, err
			}
			compState, err := json.Marshal(next)
			if err != nil {
				return nil, err
			}
			transition := TranscriptUpdated{State: cp, CapabilityStates: map[string]json.RawMessage{agenthistory.CompactionCapability: compState}}
			if err := engine.commitCanonicalContext(gateCtx, request, prepared.definition.Canonical, seq, candStateMsgs, transition); err != nil {
				return nil, err
			}
			if err := emit(transition); err != nil {
				return nil, err
			}
			*comp, *compPresent, *compStorage = next, nextPresent, next
			prepReq.Compaction = agenthistory.CompactionStatePointer(next, nextPresent)
			*prepared, *transcript, *activeModelUser = candPrepared, candTranscript, candModelUser
			if prepared.historyHead.Identity != "" {
				*transcript, prepared.archive = agenthistory.ArchiveHistory(*transcript, prepared.archive, next, prepared.contextState)
				*baseTranscript = (*transcript)[:prepared.archive.Local(activeUserIndex)+1]
			}
			return cand, nil
		}
	}
	if rawGoal, ok := request.Snapshot.Capabilities[agentgoal.GoalCapability]; prepared.definition.Goal != nil && ok {
		activeGoal, err := agentgoal.DecodeGoalState(rawGoal)
		if err != nil {
			return nil, err
		}
		if activeGoal.Active() {
			return func(gateCtx context.Context, call *modelCall, mc *modelStepContext) (*preparedModelCall, error) {
				if maintenance != nil {
					restart, err := maintenance(gateCtx, call, mc)
					if err != nil {
						return nil, err
					}
					if restart != nil {
						*finalModelRequest = restart.call.Snapshot()
						return restart, nil
					}
				}
				if call == nil || call.Model == nil {
					return nil, errors.New("Goal evaluation received no final model request")
				}
				*finalModelRequest = call.Snapshot()
				return nil, nil
			}, nil
		}
	}
	return maintenance, nil
}

func (engine *Engine) buildLoopObserver(
	ctx context.Context, request Request, source agentevent.EventSource, prepared *preparedDefinition,
	transcript *[]*agentschema.Message, activeModelUser **agentschema.Message, activeUserIndex int,
	pendingToolIdx *int, final **agentschema.Message, emit EventSink,
) *loopObserver {
	startedTools := make(map[string]bool)
	emitActive := func(taskCompletionIDs []string) error {
		cp, err := encodeActiveEngineTranscript(*prepared, *transcript, *activeModelUser, activeUserIndex)
		if err != nil {
			return err
		}
		return emit(TranscriptUpdated{State: cp, TaskCompletionIDs: taskCompletionIDs})
	}
	commitAndEmit := func(msgs []*agentschema.Message, ids []string) error {
		seq := prepared.contextSequence
		prepared.contextSequence++
		cp, err := encodeActiveEngineTranscript(*prepared, *transcript, *activeModelUser, activeUserIndex)
		if err != nil {
			return err
		}
		if err := engine.commitCanonicalContext(ctx, request, prepared.definition.Canonical, seq, msgs, TranscriptUpdated{State: cp}); err != nil {
			return err
		}
		return emit(TranscriptUpdated{State: cp, TaskCompletionIDs: ids})
	}
	return &loopObserver{
		onModelAttempt: func(ordinal int) error {
			prepared.lastResponseOrdinal = ordinal
			return emitActive(nil)
		},
		onTaskCompletions: func(comps []agentschema.TaskCompletion) error {
			ids, msgs := make([]string, len(comps)), make([]*agentschema.Message, len(comps))
			for i, c := range comps {
				ids[i], msgs[i] = c.ID, c.Message.Clone()
			}
			*transcript = append(*transcript, agentschema.CloneMessages(msgs)...)
			return commitAndEmit(msgs, ids)
		},
		onContinuation: func(msgs []*agentschema.Message) error {
			if len(*transcript) == 0 || (*transcript)[len(*transcript)-1].Role != agentschema.Assistant || *pendingToolIdx >= 0 {
				return errors.New("Agent continuation has no accepted assistant response")
			}
			if err := agentcanonical.ValidateContextCommitMessages(msgs); err != nil {
				return err
			}
			*transcript = append((*transcript)[:len(*transcript)-1], agentschema.CloneMessages(msgs)...)
			return commitAndEmit(msgs, nil)
		},
		onToolBatch: func(phase toolBatchPhase, msgs []*agentschema.Message) error {
			if *pendingToolIdx < 0 || *pendingToolIdx != len(*transcript)-1 {
				return errors.New("canonical tool batch has no pending transcript owner")
			}
			switch phase {
			case toolBatchPrepared:
				if len(msgs) != 1 {
					return errors.New("prepared canonical tool batch requires one assistant message")
				}
				canon, err := canonicalToolBatchAssistant((*transcript)[*pendingToolIdx], msgs[0])
				if err != nil {
					return err
				}
				(*transcript)[*pendingToolIdx], *final = canon, canon.Clone()
				return emitActive(nil)
			case toolBatchCompleted:
				completed, err := completedCanonicalToolBatch((*transcript)[*pendingToolIdx], msgs)
				if err != nil {
					return err
				}
				*transcript, *final, *pendingToolIdx = append((*transcript)[:*pendingToolIdx], completed...), completed[0].Clone(), -1
				return commitAndEmit(completed, nil)
			default:
				return fmt.Errorf("unsupported canonical tool batch phase %q", phase)
			}
		},
		onNestedEvent:      func(n agentevent.NestedEvent) error { return emit(LiveEvent{Payload: agentevent.CloneNestedEvent(n)}) },
		onModelRetry:       func(r agentevent.ModelRetry) error { r.Source = source; return emit(LiveEvent{Payload: r}) },
		onToolExecution:    func(ev *toolExecutionEvent) error { return engine.emitToolExecution(ctx, request, ev, source, prepared.definition.Effects, startedTools, emit) },
		onToolInputStarted: func(ev agentevent.ToolInputStarted) error { return emit(LiveEvent{Payload: ev}) },
		onToolInputDelta:   func(ev agentevent.ToolInputDelta) error { return emit(LiveEvent{Payload: ev}) },
		onAssistantDelta: func(ordinal int, delta string, thinking bool) error {
			if thinking {
				return emit(LiveEvent{Payload: agentevent.ThinkingDelta{Source: source, Delta: delta, ResponseOrdinal: ordinal}})
			}
			return emit(LiveEvent{Payload: agentevent.AssistantDelta{Source: source, Delta: delta, ResponseOrdinal: ordinal}})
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
			if err := emit(LiveEvent{Payload: agentevent.ModelCompleted{Usage: usage, FinishReason: finishReason, RequestedTools: modelRequestedToolNames(msg.ToolCalls), Source: source}}); err != nil {
				return err
			}
			if discarded {
				return nil
			}
			*transcript = append(*transcript, agentschema.CloneMessage(msg))
			if len(msg.ToolCalls) > 0 {
				if *pendingToolIdx >= 0 {
					return errors.New("assistant tool batch arrived before the prior batch completed")
				}
				*pendingToolIdx = len(*transcript) - 1
			}
			*final = agentschema.CloneMessage(msg)
			if len(msg.ToolCalls) > 0 {
				return emitActive(nil)
			}
			return nil
		},
		onToolMessage: func(_ *agentschema.Message, _, _ string) error {
			if *pendingToolIdx < 0 {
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
	if state.DefinitionKey != "" && state.DefinitionKey != prepared.definitionKey {
		return fmt.Errorf("%w: definition_key have=%q want=%q", agentschema.ErrDefinitionMismatch, prepared.definitionKey, state.DefinitionKey)
	}
	if state.BehaviorKey != "" && state.BehaviorKey != prepared.behaviorKey {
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
	enc, err := encodeEngineTranscript(prepared, transcript)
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
	enc, err := encodeEngineTranscriptState(prepared, msgs, prepared.activeModelUser, prepared.activeUserIndex)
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
		Session: agentschema.SessionView{Key: engine.key, Revision: request.Snapshot.ContextCursor},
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
		_, updErr := capabilities.updateGoal(ctx, manager,
			agentschema.SessionView{Key: engine.key, Revision: request.Snapshot.ContextCursor},
			runViewForTurn(request.Snapshot), agentschema.GoalMutation{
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

func encodeEngineTranscript(prepared preparedDefinition, messages []*agentschema.Message) (json.RawMessage, error) {
	return encodeEngineTranscriptState(prepared, messages, nil, 0)
}

func validActiveUserBoundary(archive *agenthistory.HistoryArchive, messages []*agentschema.Message, activeModelUser *agentschema.Message, activeUserIndex int) bool {
	if activeModelUser == nil || activeModelUser.Role != agentschema.User ||
		activeUserIndex < 0 || activeUserIndex >= archive.Count(messages) || !archive.Contains(activeUserIndex) {
		return false
	}
	m := messages[archive.Local(activeUserIndex)]
	return m != nil && m.Role == agentschema.User && !agenthistory.IsContextStateMessage(m)
}

func encodeActiveEngineTranscript(prepared preparedDefinition, messages []*agentschema.Message, activeModelUser *agentschema.Message, activeUserIndex int) (json.RawMessage, error) {
	if !validActiveUserBoundary(prepared.archive, messages, activeModelUser, activeUserIndex) {
		return nil, errors.New("encode active Agent transcript requires a valid model user boundary")
	}
	return encodeEngineTranscriptState(prepared, messages, activeModelUser, activeUserIndex)
}

func encodeEngineTranscriptState(prepared preparedDefinition, messages []*agentschema.Message, activeModelUser *agentschema.Message, activeUserIndex int) (json.RawMessage, error) {
	encoded, err := json.Marshal(engineTranscript{
		Version: transcriptVersion(prepared.archive), HistoryHead: prepared.historyHead,
		DefinitionKey: prepared.definitionKey, BehaviorKey: prepared.behaviorKey,
		PrefixFingerprint: prepared.prefixFingerprint, MaterializedFingerprint: prepared.materializedFingerprint,
		DefinitionOperationID: prepared.definitionOperationID, DefinitionCommandID: prepared.definitionCommandID,
		DefinitionCycle: prepared.definitionCycle, PreparationStage: prepared.preparationStage,
		PreparedContext: snapshotPreparedContext(prepared), Archive: prepared.archive,
		Messages: agentschema.CloneMessages(messages), ContextState: agenthistory.CloneContextStateSnapshot(prepared.contextState),
		ContextSequence: prepared.contextSequence, LastResponseOrdinal: prepared.lastResponseOrdinal,
		ActiveModelUser: agentschema.CloneMessage(activeModelUser), ActiveUserIndex: activeUserIndex,
		HostData: agentschema.CloneHostData(prepared.hostData), ClearRevision: prepared.clearRevision,
	})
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
	}{prepared.behaviorKey, append([]agenttool.ToolDefinitionSnapshot(nil), prepared.toolSnapshots...), contextFragmentIdentities(prepared.fragments), prepared.goalReservedTokens})
}

func decodeEngineTranscript(encoded json.RawMessage) (engineTranscript, error) {
	if len(encoded) == 0 || string(encoded) == "null" {
		return engineTranscript{Version: engineTranscriptVersion}, nil
	}
	var state engineTranscript
	if err := json.Unmarshal(encoded, &state); err != nil {
		return engineTranscript{}, fmt.Errorf("decode Agent transcript: %w", err)
	}
	if err := validateEngineTranscript(&state); err != nil {
		return engineTranscript{}, err
	}
	return state, nil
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
	ctx      context.Context
	cancel   context.CancelFunc
	done     chan struct{}
	ended    chan struct{}
	stopOnce sync.Once
	mu       sync.Mutex
	control  ControlKind
	failure  error
	loop     *cancelControl
	client   *engineInteractionClient
}

func startEngineControls(ctx context.Context, controls <-chan Control) (context.Context, *engineControls) {
	if ctx == nil {
		ctx = context.Background()
	}
	workCtx, cancel := context.WithCancel(ctx)
	w := &engineControls{ctx: workCtx, cancel: cancel, done: make(chan struct{}), ended: make(chan struct{})}
	var endOnce sync.Once
	finish := func() { endOnce.Do(func() { close(w.ended) }) }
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
				return
			case <-w.ctx.Done():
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
		loop.request(mode, 0)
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
