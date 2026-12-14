package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	agentcompaction "github.com/alfredxw/denova/agent/context/compaction"
	agenthistory "github.com/alfredxw/denova/agent/context/history"
	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentmodel "github.com/alfredxw/denova/agent/model"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

type compactionHealthState struct {
	Fingerprint         string `json:"fingerprint"`
	ConsecutiveFailures int    `json:"consecutive_failures"`
	FailureCode         string `json:"failure_code,omitempty"`
}

func normalizedAutomaticCompactionFailureLimit(policy agentexecution.ExecutionPolicy) int {
	if policy.MaxAutomaticCompactionFailures > 0 {
		return policy.MaxAutomaticCompactionFailures
	}
	return agenthistory.DefaultMaxAutomaticCompactionFailures
}

type CompactionCall struct {
	Session      agentschema.SessionView
	CommandID    string
	OperationID  string
	State        json.RawMessage
	Capabilities map[string]json.RawMessage
	History      agentcanonical.CanonicalHistorySource
}

type CompactionOutcome struct {
	State           json.RawMessage
	CompactionState json.RawMessage
	Record          agenthistory.CompactionRecord
	Changed         bool
}

type preparedCompaction struct {
	prepared   preparedDefinition
	transcript engineTranscript
	state      json.RawMessage
	current    agenthistory.CompactionRecord
	present    bool
	storageRev uint64
}

func (engine *Engine) prepareCompactionCall(ctx context.Context, call CompactionCall, expandArchive bool) (preparedCompaction, error) {
	if engine == nil || engine.source == nil {
		return preparedCompaction{}, agentschema.ErrDefinitionUnavailable
	}
	state := call.State
	hist, err := decodeHistoryState(state, call.Capabilities, true)
	if err != nil {
		return preparedCompaction{}, err
	}
	transcript, current, present, storageRev := hist.transcript, hist.comp, hist.compPresent, hist.compStorage.Revision
	prepared, err := prepareDefinition(ctx, engine.source, PrepareRequest{
		Session: call.Session, Run: structuralDefinitionRun(call.CommandID), Reason: TurnReasonStructural,
		HostData: agentschema.CloneHostData(transcript.HostData), Compaction: agenthistory.CompactionStatePointer(current, present),
	})
	if err != nil {
		return preparedCompaction{}, err
	}
	if prepared.definition.Compaction == nil {
		return preparedCompaction{}, agentschema.ErrCapabilityUnsupported
	}
	if transcript.Archive != nil && (expandArchive || len(current.Summary) > prepared.definition.Compaction.SummaryLimitBytes()) {
		if transcript, err = expandCanonicalArchive(ctx, call.History, transcript); err != nil {
			return preparedCompaction{}, err
		}
		if state, err = json.Marshal(transcript); err != nil {
			return preparedCompaction{}, err
		}
	}
	prepared.contextState = agenthistory.CloneContextStateSnapshot(transcript.ContextState)
	prepared.archive, prepared.historyHead = transcript.Archive, transcript.HistoryHead
	if prepared.elision, err = agenthistory.ElisionStateFrom(call.Capabilities); err != nil {
		return preparedCompaction{}, err
	}
	return preparedCompaction{prepared: prepared, transcript: transcript, state: state, current: current, present: present, storageRev: storageRev}, nil
}

func (engine *Engine) Compact(ctx context.Context, call CompactionCall, req agentcompaction.CompactionRequest, onStarted func(id string)) (CompactionOutcome, error) {
	prep, err := engine.prepareCompactionCall(ctx, call, false)
	if err != nil {
		return CompactionOutcome{}, err
	}
	if req.ExpectedID != "" && (!prep.present || prep.current.ID != req.ExpectedID) ||
		req.ExpectedRevision != 0 && (!prep.present || prep.current.Revision != req.ExpectedRevision) {
		return CompactionOutcome{}, agentschema.ErrDefinitionMismatch
	}
	if prep.current.ID == compactionID(call.OperationID) && !prep.current.Removed {
		return CompactionOutcome{State: prep.state, Record: prep.current}, nil
	}
	forkCtx, err := contextWithProviderCacheKey(ctx, engine.key, engine.cacheKeys)
	if err != nil {
		return CompactionOutcome{}, err
	}
	modelSnap, err := prepareStructuralCompactionSnapshot(forkCtx, prep.prepared, call.Session, structuralDefinitionRun(call.CommandID), prep.transcript.Messages, prep.current, prep.present)
	if err != nil {
		return CompactionOutcome{}, err
	}
	if onStarted != nil {
		onStarted(call.OperationID)
	}
	buildAfter := func(next agenthistory.CompactionRecord) (*agentmodel.ModelRequestSnapshot, error) {
		nextPrep := prep.prepared
		if err := rematerializeDefinitionContext(ctx, PrepareRequest{
			Session: call.Session, Run: structuralDefinitionRun(call.CommandID), Reason: TurnReasonStructural,
			DefinitionKey: prep.prepared.definitionKey, BehaviorKey: prep.prepared.behaviorKey,
			HostData: agentschema.CloneHostData(prep.transcript.HostData), Compaction: agenthistory.CompactionStatePointer(next, true),
		}, &nextPrep); err != nil {
			return nil, err
		}
		return prepareStructuralCompactionSnapshot(forkCtx, nextPrep, call.Session, structuralDefinitionRun(call.CommandID), prep.transcript.Messages, next, true)
	}
	ctxMsgs, err := agenthistory.ElisionForHistory(prep.prepared.elision, prep.current, prep.present).ProjectArchive(prep.transcript.Messages, prep.prepared.archive)
	if err != nil {
		return CompactionOutcome{}, err
	}
	if ctxMsgs, err = projectToolArtifactPaths(forkCtx, prep.prepared.definition.Artifacts, ctxMsgs); err != nil {
		return CompactionOutcome{}, err
	}
	run := agentschema.RunView{ID: call.OperationID, CommandID: call.CommandID, Cycle: 1}
	next, changed, _, err := executeCompaction(
		ctx, prep.prepared, call.Session, run, prep.transcript.Messages, ctxMsgs,
		prep.current, prep.present, prep.storageRev, req, compactionID(call.OperationID), modelSnap, buildAfter, nil, nil,
	)
	if err != nil {
		return CompactionOutcome{}, err
	}
	outcome := CompactionOutcome{State: prep.state, Record: next, Changed: changed}
	if changed {
		if outcome.CompactionState, err = json.Marshal(next); err != nil {
			return CompactionOutcome{}, err
		}
	}
	return outcome, nil
}

func (engine *Engine) RemoveCompaction(ctx context.Context, call CompactionCall, req agentcompaction.CompactionRemoveRequest, onStarted func(id string)) (CompactionOutcome, error) {
	prep, err := engine.prepareCompactionCall(ctx, call, true)
	if err != nil {
		return CompactionOutcome{}, err
	}
	if !prep.present || prep.current.Removed {
		return CompactionOutcome{State: prep.state, Record: prep.current}, nil
	}
	if strings.TrimSpace(req.ID) == "" {
		req.ID = prep.current.ID
	}
	if req.ID != prep.current.ID || req.ExpectedRevision != 0 && req.ExpectedRevision != prep.current.Revision {
		return CompactionOutcome{}, agentschema.ErrDefinitionMismatch
	}
	if onStarted != nil {
		onStarted(prep.current.ID)
	}
	prep.current.Revision++
	prep.current.Removed = true
	encoded, err := json.Marshal(prep.current)
	if err != nil {
		return CompactionOutcome{}, err
	}
	return CompactionOutcome{State: prep.state, CompactionState: encoded, Record: prep.current, Changed: true}, nil
}

func structuralDefinitionRun(commandID string) agentschema.RunView {
	return agentschema.RunView{ID: commandID, CommandID: commandID, Cycle: 1}
}

func contextWithProviderCacheKey(ctx context.Context, key agentsession.Key, generate agentschema.CacheKeyGenerator) (context.Context, error) {
	if generate == nil {
		generate = defaultCacheKey
	}
	ck, err := generate(key)
	if err != nil {
		return nil, fmt.Errorf("derive Agent provider Cache Key: %w", err)
	}
	ck = strings.TrimSpace(ck)
	if ck == "" || len(ck) > 256 {
		return nil, errors.New("Agent provider Cache Key is empty or exceeds 256 bytes")
	}
	return agentmodel.ContextWithSessionKey(ctx, ck), nil
}

func prepareStructuralCompactionSnapshot(ctx context.Context, prep preparedDefinition, session agentschema.SessionView, run agentschema.RunView, raw []*agentschema.Message, comp agenthistory.CompactionRecord, compPresent bool) (*agentmodel.ModelRequestSnapshot, error) {
	stateMsgs, nextCS, err := prep.archive.AdvanceContextState(raw, prep.fragments, prep.contextState, comp, compPresent)
	if err != nil {
		return nil, err
	}
	prep.contextState = nextCS
	raw = append(agentschema.CloneMessages(raw), agentschema.CloneMessages(stateMsgs)...)
	effective, err := prep.archive.EffectiveHistoryMessages(raw, prep.elision, comp, compPresent, prep.definition.Compaction.SummaryLimitBytes())
	visible := err == nil
	if err != nil {
		if !errors.Is(err, agentschema.ErrContextLimit) {
			return nil, err
		}
		if effective, err = agenthistory.ElisionForHistory(prep.elision, comp, compPresent).ProjectArchive(raw, prep.archive); err != nil {
			return nil, err
		}
	}
	msgs := append(leadingContextMessages(prep.fragments), effective...)
	prefix := stableContextPrefixMessages(prep.fragments, comp, compPresent)
	if !visible && compPresent && !comp.Removed && comp.ReplacementFrom == 0 {
		prefix--
	}
	return prepareDefinitionModelRequest(ctx, prep, session, run, msgs, prefix)
}

func executeCompaction(
	ctx context.Context, prep preparedDefinition, session agentschema.SessionView, run agentschema.RunView,
	messages, contextMessages []*agentschema.Message, current agenthistory.CompactionRecord, present bool, revisionBase uint64,
	req agentcompaction.CompactionRequest, checkpointID string, modelSnap *agentmodel.ModelRequestSnapshot,
	buildAfter func(agenthistory.CompactionRecord) (*agentmodel.ModelRequestSnapshot, error),
	onSkip func(string, agenthistory.CompactionMetrics) error, onCreate func(agenthistory.CompactionMetrics) error,
) (agenthistory.CompactionRecord, bool, agenthistory.CompactionMetrics, error) {
	if present && current.ID == checkpointID && !current.Removed {
		return current, false, current.Metrics, nil
	}
	if req.ExpectedID != "" && (!present || current.ID != req.ExpectedID) ||
		req.ExpectedRevision != 0 && (!present || current.Revision != req.ExpectedRevision) {
		return agenthistory.CompactionRecord{}, false, agenthistory.CompactionMetrics{}, agentschema.ErrDefinitionMismatch
	}
	summaryLimit := prep.definition.Compaction.SummaryLimitBytes()
	if len(contextMessages) != len(messages) || present && current.ReplacementTo > prep.archive.Count(messages) {
		return agenthistory.CompactionRecord{}, false, agenthistory.CompactionMetrics{}, errors.New("Compaction runtime source does not match journal coverage")
	}
	var err error
	if contextMessages, err = agentschema.ResolveMessageAttachmentPaths(prep.definition.AttachmentRoot, contextMessages); err != nil {
		return agenthistory.CompactionRecord{}, false, agenthistory.CompactionMetrics{}, err
	}
	groups, ends, retainedBytes := prep.archive.CompactionGroups(messages, contextMessages, current, present)
	base := agenthistory.CompactionRecord{Version: 2, ID: checkpointID, Revision: max(uint64(1), revisionBase+1), CreatedAt: time.Now().UTC()}
	if present {
		base.Revision = max(base.Revision, current.Revision+1)
		if !current.Removed {
			base.ReplacementFrom = current.ReplacementFrom
		}
	}
	recordThrough := func(end int) agenthistory.CompactionRecord {
		next := base
		next.ReplacementTo = end
		if prep.activeModelUser != nil && prep.activeUserIndex >= next.ReplacementFrom && prep.activeUserIndex < end {
			idx := prep.activeUserIndex
			next.RetainedUserFrom = &idx
		}
		return next
	}
	proposal, err := prep.definition.Compaction.Plan(ctx, agentcompaction.CompactionPlanRequest{
		Session: session, Run: run, Groups: groups, RetainedBytes: retainedBytes,
		EstimateAfter: func(count int) (agentmodel.InputSize, error) {
			if count <= 0 || count > len(ends) || buildAfter == nil {
				return agentmodel.InputSize{}, errors.New("Compaction estimate requires an eligible group prefix and request projection")
			}
			next := recordThrough(ends[count-1])
			next.Summary = agenthistory.MergeProtectedReceiptContext("", current.Summary, compactionReceiptMessages(contextMessages[prep.archive.Local(next.ReplacementFrom):prep.archive.Local(next.ReplacementTo)], modelSnap), summaryLimit)
			after, err := buildAfter(next)
			if err != nil {
				return agentmodel.InputSize{}, err
			}
			return after.EstimateInput()
		},
		ModelSnapshot: modelSnap, LifecycleReservedTokens: prep.goalReservedTokens,
		Force: req.Force || present && len(current.Summary) > summaryLimit, Current: agenthistory.CompactionStatePointer(current, present),
	})
	if err != nil {
		return agenthistory.CompactionRecord{}, false, agenthistory.CompactionMetrics{}, err
	}
	plan := agenthistory.CompactionExecutionPlan{CompactionPlan: proposal}
	if present && !current.Removed {
		plan.SourceFrom = current.ReplacementFrom
	}
	if proposal.GroupCount > 0 && proposal.GroupCount <= len(ends) {
		plan.SourceTo = ends[proposal.GroupCount-1]
	}
	if plan.Action == agenthistory.CompactionNone {
		if onSkip != nil && strings.TrimSpace(plan.SkippedReason) != "" {
			if err := onSkip(plan.SkippedReason, plan.Metrics); err != nil {
				return agenthistory.CompactionRecord{}, false, plan.Metrics, err
			}
		}
		return current, false, plan.Metrics, nil
	}
	if plan.Action != agenthistory.CompactionCreate || plan.SourceFrom < 0 || plan.SourceTo <= plan.SourceFrom || plan.SourceTo > prep.archive.Count(messages) {
		return agenthistory.CompactionRecord{}, false, plan.Metrics, errors.New("Compaction Manager returned an invalid source range")
	}
	wantHash, err := agentschema.HashCanonical(messages[prep.archive.Local(plan.SourceFrom):prep.archive.Local(plan.SourceTo)])
	if err != nil {
		return agenthistory.CompactionRecord{}, false, plan.Metrics, err
	}
	if onCreate != nil {
		if err := onCreate(plan.Metrics); err != nil {
			return agenthistory.CompactionRecord{}, false, plan.Metrics, err
		}
	}
	cp, err := prep.definition.Compaction.Compact(ctx, agentcompaction.CompactionCompactRequest{
		Session: session, Run: run, Messages: prep.archive.CompactionIncrementalSource(contextMessages, plan, current, present, summaryLimit),
		ModelSnapshot: modelSnap, Current: agenthistory.CompactionStatePointer(current, present),
	})
	if err != nil {
		return agenthistory.CompactionRecord{}, false, plan.Metrics, err
	}
	if err := ctx.Err(); err != nil {
		return agenthistory.CompactionRecord{}, false, plan.Metrics, err
	}
	cp.Summary = strings.TrimSpace(agenthistory.MergeProtectedReceiptContext(cp.Summary, current.Summary, compactionReceiptMessages(contextMessages[prep.archive.Local(plan.SourceFrom):prep.archive.Local(plan.SourceTo)], modelSnap), summaryLimit))
	if cp.Summary == "" {
		return agenthistory.CompactionRecord{}, false, plan.Metrics, errors.New("Compaction Manager returned an invalid checkpoint")
	}
	if len(cp.Summary) > summaryLimit {
		return agenthistory.CompactionRecord{}, false, plan.Metrics, fmt.Errorf("%w: Compaction checkpoint is %d bytes and exceeds the target Agent summary limit %d", agentschema.ErrContextLimit, len(cp.Summary), summaryLimit)
	}
	if err := agenthistory.ValidateCompactionContextData(cp.ContextData); err != nil {
		return agenthistory.CompactionRecord{}, false, plan.Metrics, err
	}
	next := recordThrough(plan.SourceTo)
	next.SourceHash, next.Summary, next.SummaryTokenEstimate, next.ContextData = wantHash, cp.Summary, agentmodel.EstimateTextTokens(cp.Summary), agentschema.CloneHostData(cp.ContextData)
	if modelSnap == nil || buildAfter == nil {
		return agenthistory.CompactionRecord{}, false, plan.Metrics, errors.New("Compaction requires exact before and after model request snapshots")
	}
	after, err := buildAfter(next)
	if err != nil {
		return agenthistory.CompactionRecord{}, false, plan.Metrics, fmt.Errorf("rebuild post-Compaction model request: %w", err)
	}
	metrics, err := validateCompactionProjection(modelSnap, after, plan)
	if err != nil || ctx.Err() != nil {
		if err == nil {
			err = ctx.Err()
		}
		return agenthistory.CompactionRecord{}, false, metrics, err
	}
	next.Metrics, next.TokenEstimate = metrics, metrics.ProjectedTokensAfter
	return next, true, metrics, nil
}

func validateCompactionProjection(before, after *agentmodel.ModelRequestSnapshot, plan agenthistory.CompactionExecutionPlan) (agenthistory.CompactionMetrics, error) {
	m := plan.Metrics
	if before == nil || after == nil {
		return m, errors.New("Compaction validation requires exact before and after model request snapshots")
	}
	p := plan.Validation
	if p.ReservedTokens < 0 || p.ContextWindowTokens < 0 || p.HardLimitBytes < 0 {
		return m, errors.New("Compaction validation policy contains negative limits")
	}
	beforeMsgs, afterMsgs := before.Messages(), after.Messages()
	beforeSize, err := before.EstimateInput()
	if err != nil {
		return m, err
	}
	afterSize, err := after.EstimateInput()
	if err != nil {
		return m, err
	}
	m.EstimatedTokensBefore, m.EstimatedTokensAfter, m.ReservedTokens = beforeSize.Tokens, afterSize.Tokens, p.ReservedTokens
	m.ProjectedTokensBefore, m.ProjectedTokensAfter = m.CalibratedTokens(beforeSize.Tokens)+p.ReservedTokens, m.CalibratedTokens(afterSize.Tokens)+p.ReservedTokens
	m.ContextWindowTokens, m.Threshold, m.RecoveryBand = p.ContextWindowTokens, p.Threshold, p.RecoveryBand
	m.MessageCountBefore, m.MessageCountAfter, m.SourceMessageCount = len(beforeMsgs), len(afterMsgs), plan.SourceTo-plan.SourceFrom
	if m.StablePrefixTokens, err = stableSnapshotTokens(after); err != nil {
		return m, err
	}
	if m.CacheExpectedPrefixTokens, err = stableSnapshotTokens(before); err != nil {
		return m, err
	}
	m.CandidateFingerprint, m.CandidateGeneration = agenthistory.CompactionCandidateIdentity(afterMsgs)
	if p.HardLimitBytes > 0 && afterSize.Bytes > p.HardLimitBytes {
		return m, fmt.Errorf("%w: post-Compaction request exceeds the %d-byte provider input limit", agentschema.ErrContextLimit, p.HardLimitBytes)
	}
	progress := m.ProjectedTokensBefore - m.ProjectedTokensAfter
	if progress <= 0 {
		return m, fmt.Errorf("Compaction made no progress: before=%d after=%d", m.ProjectedTokensBefore, m.ProjectedTokensAfter)
	}
	if p.MinimumChangeTokens > 0 && progress < p.MinimumChangeTokens {
		return m, fmt.Errorf("Compaction progress %d tokens is below the required minimum %d", progress, p.MinimumChangeTokens)
	}
	if p.ContextWindowTokens == 0 {
		return m, nil
	}
	if p.Threshold <= 0 || p.Threshold >= 1 || p.RecoveryBand <= 0 || p.RecoveryBand > 1 {
		return m, errors.New("Compaction validation requires threshold and recovery band within (0,1)")
	}
	publishLimit := int(float64(p.ContextWindowTokens) * p.Threshold)
	m.RecoveryTargetTokens = int(float64(publishLimit) * p.RecoveryBand)
	m.RecoveryBandMet = m.ProjectedTokensAfter <= m.RecoveryTargetTokens
	m.Degraded = !m.RecoveryBandMet && m.ProjectedTokensAfter < publishLimit
	if m.ProjectedTokensAfter >= publishLimit {
		return m, fmt.Errorf("%w: post-Compaction request remains above hard publish band: after=%d limit=%d", agentschema.ErrContextLimit, m.ProjectedTokensAfter, publishLimit)
	}
	return m, nil
}

func stableSnapshotTokens(snap *agentmodel.ModelRequestSnapshot) (int, error) {
	if snap == nil {
		return 0, nil
	}
	msgs := snap.Messages()
	size, err := snap.WithMessages(msgs[:min(snap.StablePrefixMessages(), len(msgs))]).EstimateInput()
	return size.Tokens, err
}

func compactionID(op string) string { return "compaction-" + op }

func (engine *Engine) prepareAutomaticCompaction(
	ctx context.Context, req Request, prep preparedDefinition, messages, contextMessages []*agentschema.Message,
	modelSnap *agentmodel.ModelRequestSnapshot, current agenthistory.CompactionRecord, present bool, storage agenthistory.CompactionRecord,
	buildAfter func(agenthistory.CompactionRecord) (*agentmodel.ModelRequestSnapshot, error), emit EventSink,
) (agenthistory.CompactionRecord, bool, bool, agenthistory.CompactionMetrics, error) {
	if prep.definition.Compaction == nil {
		return current, present, false, agenthistory.CompactionMetrics{}, nil
	}
	cpID := fmt.Sprintf("compaction-%s-%d-%d", req.Snapshot.OperationID, req.Snapshot.Cycle, max(current.Revision, storage.Revision)+1)
	next, changed, metrics, err := executeCompaction(
		ctx, prep, agentschema.SessionView{Key: engine.key, Revision: req.Snapshot.ContextCursor}, runViewForTurn(req.Snapshot),
		messages, contextMessages, current, present, storage.Revision, agentcompaction.CompactionRequest{}, cpID, modelSnap, buildAfter,
		func(reason string, m agenthistory.CompactionMetrics) error {
			if reason != "degraded_no_progress_latch" {
				return nil
			}
			return emit(LiveEvent{Payload: agentevent.CompactionSkipped{ID: cpID, Reason: reason, Automatic: true, Metrics: m}})
		},
		func(m agenthistory.CompactionMetrics) error {
			return emit(LiveEvent{Payload: agentevent.CompactionStarted{ID: cpID, Automatic: true, Metrics: m}})
		},
	)
	if err != nil {
		return agenthistory.CompactionRecord{}, false, false, metrics, err
	}
	if !changed {
		return current, present, false, metrics, nil
	}
	return next, true, true, metrics, nil
}

func automaticCompactionFingerprint(prep preparedDefinition, cur agenthistory.CompactionRecord, present bool, snap *agentmodel.ModelRequestSnapshot) (string, error) {
	if snap == nil {
		return "", errors.New("automatic Compaction requires a final model request snapshot")
	}
	fp, gen := agenthistory.CompactionCandidateIdentity(snap.Messages())
	return agentschema.HashCanonical(struct {
		Model                agentschema.CapabilityIdentity
		Manager              agentschema.CapabilityIdentity
		PrefixFingerprint    string
		Options              *agentmodel.Options
		Compaction           *agenthistory.CompactionState
		CandidateFingerprint string
		CandidateGeneration  uint64
		ClearRevision        uint64
	}{prep.definition.ModelIdentity, prep.definition.Compaction.Identity(), prep.prefixFingerprint, snap.ResolvedOptions(),
		agenthistory.CompactionStatePointer(cur, present), fp, gen, prep.clearRevision})
}

func compactionHealthStateFrom(states map[string]json.RawMessage) (compactionHealthState, bool, error) {
	raw, ok := states[agenthistory.CompactionHealthCapability]
	if !ok {
		return compactionHealthState{}, false, nil
	}
	var h compactionHealthState
	if err := json.Unmarshal(raw, &h); err != nil {
		return compactionHealthState{}, false, fmt.Errorf("decode Compaction health: %w", err)
	}
	if strings.TrimSpace(h.Fingerprint) == "" || h.ConsecutiveFailures <= 0 {
		return compactionHealthState{}, false, errors.New("durable Compaction health state is invalid")
	}
	return h, true, nil
}

func nextCompactionHealth(prev compactionHealthState, present bool, fp string, failure error) compactionHealthState {
	n := 1
	if present && prev.Fingerprint == fp {
		n = prev.ConsecutiveFailures + 1
	}
	reason := strings.TrimSpace(failure.Error())
	if len(reason) > 512 {
		reason = reason[:512]
	}
	return compactionHealthState{Fingerprint: fp, ConsecutiveFailures: n, FailureCode: reason}
}

func compactionReceiptMessages(source []*agentschema.Message, snap *agentmodel.ModelRequestSnapshot) []*agentschema.Message {
	visible := make(map[string]*agentschema.Message)
	for _, m := range snap.Messages() {
		if m != nil && m.Role == agentschema.ToolRole {
			visible[m.ToolCallID] = m
		}
	}
	var res []*agentschema.Message
	for _, m := range source {
		if m != nil && m.Role == agentschema.ToolRole {
			if proj := visible[m.ToolCallID]; proj != nil {
				res = append(res, proj)
			}
		}
	}
	return res
}

func defaultCacheKey(key agentsession.Key) (string, error) {
	canonical, err := agentsession.CanonicalKey(key)
	if err != nil {
		return "", err
	}
	digest, err := agentschema.HashCanonical(struct {
		Version uint16
		Session string
	}{1, canonical})
	if err != nil {
		return "", err
	}
	return "agent-" + digest[:32], nil
}

// --- Tool-output elision ---

func prepareElision(
	ctx context.Context, prep preparedDefinition, raw []*agentschema.Message, comp agenthistory.CompactionRecord, compPresent bool,
	before *agentmodel.ModelRequestSnapshot, buildAfter func(agenthistory.ElisionRecord) (*preparedModelCall, error),
) (agenthistory.ElisionRecord, *preparedModelCall, error) {
	policy := prep.definition.Elision
	if policy == nil {
		return prep.elision, nil, nil
	}
	size, err := before.EstimateInput()
	if err != nil {
		return agenthistory.ElisionRecord{}, nil, err
	}
	obs, est, _ := agentmodel.LatestPromptUsage(before)
	cal := agenthistory.CompactionMetrics{ObservedPromptTokens: obs, ObservedEstimateTokens: est}
	reserve := policy.ReservedTokens + prep.goalReservedTokens
	if out := before.ResolvedOptions().MaxTokens; out != nil {
		reserve = agentmodel.CapacityAwareTokenReserve(reserve, *out, policy.ContextWindowTokens, policy.TriggerRatio)
	}
	pressure := cal.CalibratedTokens(size.Tokens) + reserve
	if pressure < int(float64(policy.ContextWindowTokens)*policy.TriggerRatio) {
		return prep.elision, nil, nil
	}
	projected, err := agenthistory.ElisionForHistory(prep.elision, comp, compPresent).ProjectArchive(raw, prep.archive)
	if err != nil {
		return agenthistory.ElisionRecord{}, nil, err
	}
	bounds := agenthistory.InteractionBoundaries(raw)
	end := len(bounds) - 1
	recentTok := agentmodel.EstimateMessagesTextTokens(projected[bounds[end]:])
	for kept := 0; end > 0 && (kept < 2 || recentTok < policy.ContextWindowTokens*3/10); kept++ {
		recentTok += agentmodel.EstimateMessagesTextTokens(projected[bounds[end-1]:bounds[end]])
		end--
	}
	start := 0
	if compPresent && !comp.Removed {
		start = prep.archive.Local(comp.ReplacementTo)
	}
	next := agenthistory.ElisionRecord{Version: 1, Revision: prep.elision.Revision + 1, ClearRevision: prep.clearRevision}
	selected := make(map[int]bool)
	for _, rep := range prep.elision.Replacements {
		if prep.archive.Local(rep.MessageIndex) >= start && prep.archive.Contains(rep.MessageIndex) {
			next.Replacements = append(next.Replacements, rep)
			selected[prep.archive.Local(rep.MessageIndex)] = true
		}
	}
	prevCount := len(next.Replacements)
	target := max(policy.MinimumSavingsTokens, pressure-int(float64(policy.ContextWindowTokens)*policy.TriggerRatio*.85))
	saved := 0
	for group := end - 1; group >= 0 && saved < target; group-- {
		if err := ctx.Err(); err != nil {
			return agenthistory.ElisionRecord{}, nil, err
		}
		from, to := bounds[group], bounds[group+1]
		if from < start {
			break
		}
		calls := make(map[string]agentschema.ToolCall)
		eligible := true
		for _, m := range raw[from:to] {
			if m == nil {
				continue
			}
			for _, c := range m.ToolCalls {
				calls[c.ID] = c
			}
			if m.Role == agentschema.ToolRole && (agenthistory.ElisionPlaceholder(m) == "" || !elisionRecoveryAvailable(m, calls[m.ToolCallID], prep)) {
				eligible = false
				break
			}
		}
		if !eligible {
			continue
		}
		for i := from; i < to && len(next.Replacements) < agenthistory.MaxElisionReplacements; i++ {
			m := raw[i]
			if m == nil || m.Role != agentschema.ToolRole || selected[i] {
				continue
			}
			if gain := agentmodel.EstimateTextTokens(projected[i].Content) - agentmodel.EstimateTextTokens(agenthistory.ElisionPlaceholder(m)); gain >= 256 {
				next.Replacements = append(next.Replacements, agenthistory.ElisionReplacement{MessageIndex: prep.archive.Raw(i)})
				selected[i] = true
				saved += gain
			}
		}
	}
	if len(next.Replacements) == prevCount || saved < policy.MinimumSavingsTokens {
		return prep.elision, nil, nil
	}
	sort.Slice(next.Replacements, func(i, j int) bool { return next.Replacements[i].MessageIndex < next.Replacements[j].MessageIndex })
	after, err := buildAfter(next)
	if err != nil {
		return agenthistory.ElisionRecord{}, nil, err
	}
	snap := after.call.Snapshot()
	afterSize, err := snap.EstimateInput()
	if err != nil {
		return agenthistory.ElisionRecord{}, nil, err
	}
	if size.Bytes <= afterSize.Bytes || cal.CalibratedTokens(size.Tokens)-cal.CalibratedTokens(afterSize.Tokens) < policy.MinimumSavingsTokens {
		return prep.elision, nil, nil
	}
	beforeMsgs, afterMsgs := before.Messages(), snap.Messages()
	common := 0
	for common < min(len(beforeMsgs), len(afterMsgs)) {
		if eq, err := canonicalMessagesEqual(beforeMsgs[common], afterMsgs[common]); err != nil {
			return agenthistory.ElisionRecord{}, nil, err
		} else if !eq {
			break
		}
		common++
	}
	if common < before.StablePrefixMessages() {
		return agenthistory.ElisionRecord{}, nil, errors.New("Elision changed the stable context prefix")
	}
	prefix, err := before.WithMessages(beforeMsgs[:common]).EstimateInput()
	if err != nil {
		return agenthistory.ElisionRecord{}, nil, err
	}
	next.Metrics = agenthistory.ElisionMetrics{
		TokensBefore: cal.CalibratedTokens(size.Tokens), TokensAfter: cal.CalibratedTokens(afterSize.Tokens),
		ResultsElided: len(next.Replacements) - prevCount, CacheExpectedPrefixTokens: prefix.Tokens,
	}
	return next, after, ctx.Err()
}

func elisionRecoveryAvailable(msg *agentschema.Message, call agentschema.ToolCall, prep preparedDefinition) bool {
	res := msg.ToolResult
	kind := res.ContextHints.Recovery.Kind
	origReadOnly := false
	for _, d := range prep.toolSnapshots {
		if d.Info != nil && d.Info.Name == call.Function.Name {
			origReadOnly = d.Descriptor.Recovery == agenttool.ToolRecoveryReadOnly && d.Descriptor.MutationScope == agenttool.ToolMutationNone
			break
		}
	}
	for _, d := range prep.toolSnapshots {
		if d.Info == nil {
			continue
		}
		desc := d.Descriptor
		if kind == agentschema.ToolResultRecoveryArtifact {
			if desc.ResultRecoveryKind == agentschema.ToolResultRecoveryRead && desc.Recovery == agenttool.ToolRecoveryReadOnly &&
				(origReadOnly || res.ProtectedReceipt != nil && res.ProtectedReceipt.Outcome != "") {
				return true
			}
		} else if d.Info.Name == call.Function.Name && desc.ResultRecoveryKind == kind && origReadOnly {
			return true
		}
	}
	return false
}
