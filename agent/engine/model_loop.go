package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentmiddleware "github.com/alfredxw/denova/agent/engine/middleware"
	agentasync "github.com/alfredxw/denova/agent/internal/async"
	agentretry "github.com/alfredxw/denova/agent/internal/retry"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentmodel "github.com/alfredxw/denova/agent/model"
	agentstream "github.com/alfredxw/denova/agent/model/stream"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

type modelStepContext struct {
	agentmiddleware.ModelContext
	prepareCompaction func([]*agentschema.Message, int) (*preparedModelCall, error)
	instruction       string
	stablePrefixSeed  []*agentschema.Message
	activeUserMessage *agentschema.Message
}

type modelCall struct {
	Model                agentmodel.BaseChatModel
	Messages             []*agentschema.Message
	Options              []agentmodel.ModelOption
	Streaming            bool
	modelIdentity        agentschema.CapabilityIdentity
	inputEstimator       agentmodel.InputEstimator
	stablePrefixMessages int
	providerMessages     []*agentschema.Message
}

func (c *modelCall) Snapshot() *agentmodel.ModelRequestSnapshot {
	if c == nil {
		return nil
	}
	req := agentmodel.ModelCall{Model: c.Model, Messages: c.Messages, Options: c.Options, Streaming: c.Streaming}
	if c.providerMessages != nil {
		req.Messages = c.providerMessages
	}
	return agentmodel.CaptureModelRequest(&req, agentmodel.SnapshotMetadata{
		ModelIdentity: c.modelIdentity, InputEstimator: c.inputEstimator, StablePrefixMessages: c.stablePrefixMessages,
	})
}

func (agent *modelToolLoop) applyModelCallGate(ctx context.Context, call *modelCall, meta *modelStepContext, cancel *cancelControl) (*preparedModelCall, error) {
	gateCtx, stop := context.WithCancel(ctx)
	prev := cancel.bindModel(stop)
	defer func() { cancel.bindModel(prev); stop() }()
	return agent.modelCallGate(gateCtx, call, meta)
}

func (agent *modelToolLoop) prepareModelStep(ctx context.Context, state *agentmiddleware.RunState, modelCtx *modelStepContext, streaming bool) (*preparedModelCall, error) {
	entryCtx, entryTools, entryExtra := ctx, agentschema.CloneToolInfos(state.ToolInfos), agentschema.CloneStringAnyMap(state.Extra)
	var err error
	for _, mw := range agent.Middlewares {
		if ctx, state, err = mw.BeforeModelRewriteState(ctx, state, &modelCtx.ModelContext); err != nil {
			return nil, fmt.Errorf("before model middleware: %w", err)
		}
		if ctx == nil || state == nil {
			return nil, errors.New("before model middleware returned nil state or context")
		}
	}
	modelCtx.Tools = agentschema.CloneToolInfos(state.ToolInfos)
	opts := []agentmodel.ModelOption{agentmodel.WithTools(state.ToolInfos)}
	if key, ok := agentmodel.SessionKeyFromContext(ctx); ok {
		opts = append(opts, agentmodel.WithSessionKey(key))
	}
	ctx, call, err := agent.buildModelCall(ctx, agentschema.CloneMessages(state.Messages), opts, streaming, modelCtx)
	if err != nil {
		return nil, err
	}
	modelCtx.prepareCompaction = func(messages []*agentschema.Message, stable int) (*preparedModelCall, error) {
		messages, stable = prependInstruction(modelCtx.instruction, messages, stable)
		nextCtx := &modelStepContext{
			ModelContext:      agentmiddleware.ModelContext{Tools: agentschema.CloneToolInfos(entryTools), Iteration: modelCtx.Iteration},
			stablePrefixSeed:  agentschema.CloneMessages(messages[:min(stable, len(messages))]),
			activeUserMessage: agentschema.CloneMessage(modelCtx.activeUserMessage),
			instruction:       modelCtx.instruction,
		}
		next, err := agent.prepareModelStep(entryCtx, &agentmiddleware.RunState{
			Messages: agentschema.CloneMessages(messages), ToolInfos: agentschema.CloneToolInfos(entryTools), Extra: agentschema.CloneStringAnyMap(entryExtra),
		}, nextCtx, streaming)
		if err != nil {
			return nil, err
		}
		return agent.freezeCompactionCall(next)
	}
	return &preparedModelCall{ctx: ctx, call: call, modelContext: modelCtx, state: state}, nil
}

func (agent *modelToolLoop) buildModelCall(ctx context.Context, messages []*agentschema.Message, opts []agentmodel.ModelOption, streaming bool, modelCtx *modelStepContext) (context.Context, *modelCall, error) {
	model := agent.Model
	if tc, ok := model.(agentmodel.ToolCallingChatModel); ok {
		var err error
		if model, err = tc.WithTools(modelCtx.Tools); err != nil {
			return ctx, nil, fmt.Errorf("bind model tools: %w", err)
		}
	}
	for i := len(agent.Middlewares) - 1; i >= 0; i-- {
		wrapped, err := agent.Middlewares[i].WrapModel(ctx, model, &modelCtx.ModelContext)
		if err != nil {
			return ctx, nil, fmt.Errorf("wrap model middleware: %w", err)
		}
		if wrapped == nil {
			return ctx, nil, errors.New("wrap model middleware returned nil model")
		}
		model = wrapped
	}
	call := &modelCall{Model: model, Messages: messages, Options: opts, Streaming: streaming}
	for _, mw := range agent.Middlewares {
		req := agentmodel.ModelCall{Model: call.Model, Messages: call.Messages, Options: call.Options, Streaming: call.Streaming}
		rewrittenCtx, rewritten, err := mw.BeforeModelCall(ctx, &req, &modelCtx.ModelContext)
		if err != nil {
			return ctx, nil, fmt.Errorf("before model call middleware: %w", err)
		}
		if rewrittenCtx == nil || rewritten == nil || rewritten.Model == nil {
			return ctx, nil, errors.New("before model call middleware returned nil context or model call")
		}
		ctx = rewrittenCtx
		call.Model, call.Messages, call.Options, call.Streaming = rewritten.Model, rewritten.Messages, rewritten.Options, rewritten.Streaming
	}
	call.modelIdentity, call.inputEstimator = agent.ModelIdentity, agentmodel.InputEstimatorForModel(agent.Model)
	if m, ok := call.Model.(agentmodel.DefinitionModel); ok {
		call.modelIdentity = m.ModelIdentity()
	}
	if m, ok := call.Model.(agentmodel.ModelInputEstimator); ok {
		call.inputEstimator = m.InputEstimator()
	}
	bindCachePrefix(call, modelCtx)
	return ctx, call, nil
}

func bindCachePrefix(call *modelCall, modelCtx *modelStepContext) {
	call.stablePrefixMessages = authenticatedStablePrefixMessages(call.Messages, modelCtx.stablePrefixSeed)
	prefix := min(max(0, call.stablePrefixMessages), len(call.Messages))
	if modelCtx.activeUserMessage != nil {
		for i := len(call.Messages) - 1; i >= prefix; i-- {
			if m := call.Messages[i]; m != nil && m.Role == agentschema.User {
				if eq, err := canonicalMessagesEqual(m, modelCtx.activeUserMessage); err == nil && eq {
					prefix = i
					break
				}
			}
		}
	}
	call.Options = append(call.Options, agentmodel.WithCachePrefixMessages(prefix))
}

func prependInstruction(instruction string, messages []*agentschema.Message, prefix int) ([]*agentschema.Message, int) {
	if instruction != "" {
		return append([]*agentschema.Message{agentschema.SystemMessage(instruction)}, messages...), prefix + 1
	}
	return messages, prefix
}

func (agent *modelToolLoop) freezeCompactionCall(step *preparedModelCall) (*preparedModelCall, error) {
	msgs, err := projectToolArtifactPaths(step.ctx, agent.Artifacts, step.call.Messages)
	if err != nil {
		return nil, err
	}
	step.call.providerMessages = msgs
	return step, nil
}

func emitAssistantChunk(chunk *agentschema.Message, ordinal int, source agentevent.EventSource, projector *toolInputProjector, observer *loopObserver) error {
	if chunk == nil {
		return nil
	}
	if chunk.Content != "" {
		if err := observer.liveEvent(agentevent.AssistantDelta{Source: source, Delta: chunk.Content, ResponseOrdinal: ordinal}); err != nil {
			return err
		}
	}
	if chunk.ReasoningContent != "" {
		if err := observer.liveEvent(agentevent.ThinkingDelta{Source: source, Delta: chunk.ReasoningContent, ResponseOrdinal: ordinal}); err != nil {
			return err
		}
	}
	return projector.observeChunk(chunk, observer)
}

func (agent *modelToolLoop) callModelWithRetry(
	ctx context.Context, initial *modelCall, initialCtx *modelStepContext, registry *agenttool.Registry,
	observer *loopObserver, cancel *cancelControl, deferFinal bool,
) (*agentschema.Message, int, []*agentschema.Message, context.Context, error) {
	if initial == nil || initial.Model == nil || initialCtx == nil {
		return nil, 0, nil, ctx, errors.New("model retry boundary requires an initial model call and context")
	}
	modelCtx, stopModel := context.WithCancel(ctx)
	cancel.bindModel(stopModel)
	defer func() { cancel.bindModel(nil); stopModel() }()

	current := &modelCall{
		Model: initial.Model, Messages: agentschema.CloneMessages(initial.Messages),
		Options: append([]agentmodel.ModelOption(nil), initial.Options...), Streaming: initial.Streaming,
		modelIdentity: initial.modelIdentity, inputEstimator: initial.inputEstimator,
		stablePrefixMessages: initial.stablePrefixMessages, providerMessages: agentschema.CloneMessages(initial.providerMessages),
	}
	accepted := agentschema.CloneMessages(initial.Messages)
	stableOpts, source := initial.Snapshot().ResolvedOptions(), agent.eventSource()
	var retryFeedback []*agentschema.Message
	ordinal := 0

	emitPreview := func(m *agentschema.Message) error {
		if m == nil || m.Role != agentschema.Assistant {
			return nil
		}
		return emitAssistantChunk(m, ordinal, source, newToolInputProjector(ctx, ordinal, registry.Snapshots(), source), observer)
	}

	msg, err := agentretry.ExecuteModelAttempts(modelCtx, agent.ModelMaxAttempts, agent.Retry,
		func(attempt int) (agentretry.ModelAttemptResult, error) {
			if attempt > 1 {
				step, prepErr := agent.prepareRetryCall(ctx, current, initialCtx, accepted, retryFeedback, stableOpts, attempt-1)
				if prepErr != nil {
					return agentretry.ModelAttemptResult{}, prepErr
				}
				if agent.modelCallGate != nil {
					if rep, gateErr := agent.applyModelCallGate(step.ctx, step.call, step.modelContext, cancel); gateErr != nil {
						return agentretry.ModelAttemptResult{}, fmt.Errorf("agent model call gate: %w", gateErr)
					} else if rep != nil {
						step = rep
					}
				}
				base, baseErr := removeRetryFeedbackIndexes(step.call.Messages, step.feedbackIndexes)
				if baseErr != nil {
					return agentretry.ModelAttemptResult{}, baseErr
				}
				initialCtx.stablePrefixSeed = agentschema.CloneMessages(step.modelContext.stablePrefixSeed)
				ctx, current, accepted = step.ctx, step.call, base
			}
			ordinal = agentexecution.NextModelResponseOrdinal(ctx)
			observer.touch()
			if observer.onModelAttempt != nil {
				if err := observer.onModelAttempt(ordinal); err != nil {
					return agentretry.ModelAttemptResult{}, err
				}
			}
			providerMsgs := current.providerMessages
			if providerMsgs == nil {
				var projErr error
				if providerMsgs, projErr = projectToolArtifactPaths(ctx, agent.Artifacts, current.Messages); projErr != nil {
					return agentretry.ModelAttemptResult{}, projErr
				}
			}
			size, estErr := current.inputEstimator.Estimate(providerMsgs, agentmodel.GetCommonOptions(nil, current.Options...).Tools)
			if estErr != nil {
				return agentretry.ModelAttemptResult{}, estErr
			}
			estimate := agentschema.ModelInputEstimate{Version: agentmodel.InputEstimateVersion, Tokens: size.Tokens, Model: current.modelIdentity}
			callCtx, stopCall := context.WithCancel(ctx)
			stopProp := context.AfterFunc(modelCtx, stopCall)
			output, callErr, delivered, fatalSinkErr := agent.callModel(
				callCtx, current.Model, registry, providerMsgs, current.Options,
				current.Streaming, current.Streaming && !deferFinal, observer, ordinal, estimate,
			)
			stopProp()
			stopCall()
			if fatalSinkErr != nil {
				return agentretry.ModelAttemptResult{}, fatalSinkErr
			}
			if cErr := contextError(ctx); cErr != nil {
				return agentretry.ModelAttemptResult{}, cErr
			}
			res := agentretry.ModelAttemptResult{Message: output, Failure: callErr, OutputState: agentretry.ModelOutputComplete, Review: agentretry.ModelOutputAccept}
			if callErr != nil {
				res.OutputState = agentretry.ModelOutputNone
				if delivered {
					res.OutputState = agentretry.ModelOutputPartial
				}
				return res, nil
			}
			for _, mw := range agent.Middlewares {
				review, rErr := mw.ReviewModelOutput(ctx, agentmodel.ModelOutput{Attempt: attempt, Message: output.Clone(), Request: current.Snapshot()})
				if rErr != nil {
					return res, fmt.Errorf("review model output: %w", rErr)
				}
				switch review.Action {
				case agentretry.ModelOutputAccept:
					continue
				case agentretry.ModelOutputRepair:
					fb, fbErr := agentmodel.ModelFeedbackMessages(review.Feedback)
					if fbErr != nil {
						return res, fbErr
					}
					retryFeedback = fb
					res.Review, res.Reason = review.Action, review.Reason
				default:
					return res, fmt.Errorf("unsupported model output review action %q", review.Action)
				}
				break
			}
			return res, nil
		},
		func(attempt int, res agentretry.ModelAttemptResult, decision agentretry.RetryDecision) error {
			observer.touch()
			if !current.Streaming && !deferFinal && res.Message != nil {
				if err := emitPreview(res.Message); err != nil {
					return err
				}
			}
			return observer.liveEvent(agentevent.ModelRetry{
				Source: source, Attempt: attempt, MaxAttempts: agent.ModelMaxAttempts,
				ResponseOrdinal: ordinal, OutputState: res.OutputState, Delay: decision.Delay, Reason: decision.Reason,
			})
		},
	)
	if err != nil {
		return nil, 0, accepted, ctx, err
	}
	discarded := deferFinal && len(msg.ToolCalls) == 0
	if (!current.Streaming || deferFinal) && !discarded {
		if err := emitPreview(msg); err != nil {
			return nil, 0, accepted, ctx, err
		}
	}
	observer.touch()
	if observer.onAssistantMessage != nil {
		if err := observer.onAssistantMessage(msg.Clone(), ordinal, discarded); err != nil {
			return nil, 0, accepted, ctx, err
		}
	}
	return msg, ordinal, accepted, ctx, nil
}

func (agent *modelToolLoop) prepareRetryCall(
	ctx context.Context, current *modelCall, initial *modelStepContext,
	accepted, feedback []*agentschema.Message, stable *agentmodel.Options, attempt int,
) (*preparedModelCall, error) {
	entryCtx := ctx
	modelCtx := &modelStepContext{
		ModelContext:      agentmiddleware.ModelContext{Tools: agentschema.CloneToolInfos(initial.Tools), Iteration: initial.Iteration, Attempt: attempt},
		stablePrefixSeed:  agentschema.CloneMessages(initial.stablePrefixSeed),
		activeUserMessage: agentschema.CloneMessage(initial.activeUserMessage),
		instruction:       initial.instruction,
	}
	appendStableOpts := func(base []agentmodel.ModelOption) []agentmodel.ModelOption {
		out := append(base, agentmodel.WithTools(modelCtx.Tools))
		if stable != nil && stable.SessionKey != "" {
			out = append(out, agentmodel.WithSessionKey(stable.SessionKey))
		}
		return out
	}
	ctx, call, err := agent.buildModelCall(ctx, markedRetryMessages(accepted, feedback), appendStableOpts(append([]agentmodel.ModelOption(nil), current.Options...)), current.Streaming, modelCtx)
	if err != nil {
		return nil, err
	}
	call.Options = appendStableOpts(call.Options)
	cleaned, fbIdx, err := stripRetryFeedbackMarkers(call.Messages, len(feedback))
	if err != nil {
		return nil, err
	}
	call.Messages = cleaned
	bindCachePrefix(call, modelCtx)
	modelCtx.prepareCompaction = func(messages []*agentschema.Message, prefix int) (*preparedModelCall, error) {
		messages, prefix = prependInstruction(modelCtx.instruction, messages, prefix)
		nextCtx := *modelCtx
		nextCtx.stablePrefixSeed = agentschema.CloneMessages(messages[:min(prefix, len(messages))])
		next, err := agent.prepareRetryCall(entryCtx, call, &nextCtx, messages, feedback, stable, attempt)
		if err != nil {
			return nil, err
		}
		return agent.freezeCompactionCall(next)
	}
	return &preparedModelCall{ctx: ctx, call: call, modelContext: modelCtx, feedbackIndexes: fbIdx}, nil
}

func authenticatedStablePrefixMessages(messages, seed []*agentschema.Message) int {
	if len(seed) == 0 || len(messages) < len(seed) {
		return 0
	}
	for i := range seed {
		if eq, err := canonicalMessagesEqual(messages[i], seed[i]); err != nil || !eq {
			return 0
		}
	}
	return len(seed)
}

const (
	retryFeedbackMarker       = "__agent_internal_retry_feedback_v1"
	retryFeedbackMarkerPrefix = "feedback:"
)

func markedRetryMessages(accepted, feedback []*agentschema.Message) []*agentschema.Message {
	res := agentschema.CloneMessages(accepted)
	for i, m := range agentschema.CloneMessages(feedback) {
		if m == nil {
			m = &agentschema.Message{}
		}
		if m.Extra == nil {
			m.Extra = make(map[string]any)
		}
		m.Extra[retryFeedbackMarker] = retryFeedbackMarkerPrefix + strconv.Itoa(i+1)
		res = append(res, m)
	}
	return res
}

func stripRetryFeedbackMarkers(messages []*agentschema.Message, want int) ([]*agentschema.Message, []int, error) {
	res, indexes, seen := agentschema.CloneMessages(messages), make([]int, 0, want), make(map[int]struct{}, want)
	for i, m := range res {
		if m == nil || m.Extra == nil {
			continue
		}
		val, marked := m.Extra[retryFeedbackMarker]
		if !marked {
			continue
		}
		enc, ok := val.(string)
		ord, err := strconv.Atoi(strings.TrimPrefix(enc, retryFeedbackMarkerPrefix))
		if !ok || !strings.HasPrefix(enc, retryFeedbackMarkerPrefix) || err != nil || ord <= 0 || ord > want {
			return nil, nil, errors.New("retry middleware corrupted an ephemeral feedback marker")
		}
		if _, dup := seen[ord]; dup {
			return nil, nil, errors.New("retry middleware duplicated an ephemeral feedback message")
		}
		seen[ord] = struct{}{}
		delete(m.Extra, retryFeedbackMarker)
		if len(m.Extra) == 0 {
			m.Extra = nil
		}
		indexes = append(indexes, i)
	}
	if len(indexes) != want {
		return nil, nil, errors.New("retry middleware removed an ephemeral feedback message")
	}
	return res, indexes, nil
}

func removeRetryFeedbackIndexes(messages []*agentschema.Message, indexes []int) ([]*agentschema.Message, error) {
	if len(indexes) == 0 {
		return agentschema.CloneMessages(messages), nil
	}
	rm := make(map[int]struct{}, len(indexes))
	for _, idx := range indexes {
		if idx < 0 || idx >= len(messages) {
			return nil, errors.New("context maintenance changed the retry feedback message layout")
		}
		rm[idx] = struct{}{}
	}
	res := make([]*agentschema.Message, 0, len(messages)-len(rm))
	for i, m := range messages {
		if _, skip := rm[i]; !skip {
			res = append(res, m.Clone())
		}
	}
	return res, nil
}

func canonicalMessagesEqual(left, right *agentschema.Message) (bool, error) {
	lh, err := agentschema.HashCanonical(agentschema.CanonicalMessage(left))
	if err != nil {
		return false, err
	}
	rh, err := agentschema.HashCanonical(agentschema.CanonicalMessage(right))
	return err == nil && lh == rh, err
}

func (agent *modelToolLoop) callModel(
	ctx context.Context, model agentmodel.BaseChatModel, registry *agenttool.Registry,
	messages []*agentschema.Message, options []agentmodel.ModelOption,
	streaming, streamDeltas bool, observer *loopObserver, responseOrdinal int, inputEstimate agentschema.ModelInputEstimate,
) (*agentschema.Message, error, bool, error) {
	if !streaming {
		msg, err := agentasync.AwaitContextCall(ctx, func() (*agentschema.Message, error) {
			return model.Generate(ctx, agentschema.CloneMessages(messages), options...)
		}, nil, nil)
		if err != nil {
			return nil, err, false, nil
		}
		if msg == nil {
			return nil, errors.New("model Generate returned nil message"), false, nil
		}
		if err := ctx.Err(); err != nil {
			return nil, err, false, nil
		}
		msg = msg.Clone()
		bindModelInputEstimate(msg, inputEstimate)
		if msg.Role == "" {
			msg.Role = agentschema.Assistant
		}
		return msg, nil, false, nil
	}
	stream, err := agentasync.AwaitContextCall(ctx, func() (*agentstream.StreamReader[*agentschema.Message], error) {
		return model.Stream(ctx, agentschema.CloneMessages(messages), options...)
	}, nil, func(s *agentstream.StreamReader[*agentschema.Message]) {
		if s != nil {
			s.Close()
		}
	})
	if err != nil {
		return nil, err, false, nil
	}
	if stream == nil {
		return nil, errors.New("model Stream returned nil reader"), false, nil
	}
	closeStream := func() {
		if ctx.Err() == nil {
			stream.Close()
		} else {
			agentasync.SafeGo(stream.Close, func(error) {})
		}
	}
	if err := ctx.Err(); err != nil {
		closeStream()
		return nil, err, false, nil
	}
	defer closeStream()
	source := agent.eventSource()
	var projector *toolInputProjector
	if streamDeltas {
		projector = newToolInputProjector(ctx, responseOrdinal, registry.Snapshots(), source)
	}
	chunks := make([]*agentschema.Message, 0, 16)
	type streamRecvResult struct {
		chunk *agentschema.Message
		err   error
	}
	// Run a single reader goroutine for the lifetime of this stream so every
	// token avoids spawning a fresh goroutine while still isolating streams
	// whose Recv ignores Close on context cancellation.
	recvCh := make(chan streamRecvResult, 32)
	recvDone := make(chan struct{})
	defer close(recvDone)
	agentasync.SafeGo(func() {
		for {
			chunk, recvErr := stream.Recv()
			select {
			case recvCh <- streamRecvResult{chunk: chunk, err: recvErr}:
			case <-recvDone:
				return
			}
			if recvErr != nil {
				return
			}
		}
	}, func(panicErr error) {
		select {
		case recvCh <- streamRecvResult{err: panicErr}:
		case <-recvDone:
		}
	})
	for {
		var res streamRecvResult
		select {
		case res = <-recvCh:
			if err := ctx.Err(); err != nil {
				closeStream()
				return nil, err, len(chunks) > 0, nil
			}
		case <-ctx.Done():
			closeStream()
			return nil, ctx.Err(), len(chunks) > 0, nil
		}
		chunk, recvErr := res.chunk, res.err
		if errors.Is(recvErr, io.EOF) {
			if len(chunks) == 0 {
				return nil, errors.New("model stream ended before first message chunk"), false, nil
			}
			msg, err := agentschema.ConcatMessages(chunks)
			if err != nil {
				return nil, err, true, nil
			}
			if msg.Role == "" {
				msg.Role = agentschema.Assistant
			}
			return msg, nil, true, nil
		}
		if recvErr != nil {
			return nil, recvErr, len(chunks) > 0, nil
		}
		if chunk == nil {
			return nil, errors.New("model stream returned nil message chunk"), len(chunks) > 0, nil
		}
		chunk = chunk.Clone()
		agentasync.TouchIdleActivity(ctx)
		bindModelInputEstimate(chunk, inputEstimate)
		chunks = append(chunks, chunk)
		if streamDeltas {
			if err := emitAssistantChunk(chunk, responseOrdinal, source, projector, observer); err != nil {
				return nil, nil, true, err
			}
		}
	}
}

func bindModelInputEstimate(message *agentschema.Message, estimate agentschema.ModelInputEstimate) {
	if message == nil || message.ResponseMeta == nil {
		return
	}
	message.ResponseMeta.InputEstimate = nil
	if message.ResponseMeta.Usage != nil && message.ResponseMeta.Usage.PromptTokens > 0 && estimate.Model.Validate("Model") == nil {
		message.ResponseMeta.InputEstimate = &estimate
	}
}

// --- Streaming tool input projector ---

type projectedToolInput struct {
	id, name, pendingArgs string
	started               bool
}

type toolInputProjector struct {
	namespace       string
	responseOrdinal int
	definitions     []agenttool.ToolDefinitionSnapshot
	source          agentevent.EventSource
	calls           map[int]*projectedToolInput
	nextUnindexed   int
}

func newToolInputProjector(ctx context.Context, responseOrdinal int, defs []agenttool.ToolDefinitionSnapshot, source agentevent.EventSource) *toolInputProjector {
	ns := ""
	if scope, ok := agentexecution.InvocationScopeFromContext(ctx); ok {
		ns = scope.ToolNamespace
	}
	return &toolInputProjector{namespace: ns, responseOrdinal: responseOrdinal, definitions: defs, source: source, calls: make(map[int]*projectedToolInput)}
}

func (p *toolInputProjector) observeChunk(chunk *agentschema.Message, observer *loopObserver) error {
	if p == nil || chunk == nil || observer == nil || observer.onLiveEvent == nil || (chunk.Role != "" && chunk.Role != agentschema.Assistant) {
		return nil
	}
	for _, call := range chunk.ToolCalls {
		ord := p.nextUnindexed
		if call.Index != nil {
			ord = *call.Index
		} else {
			p.nextUnindexed++
		}
		st := p.calls[ord]
		if st == nil {
			st = &projectedToolInput{}
			p.calls[ord] = st
		}
		if call.ID != "" && st.id == "" {
			st.id = call.ID
		}
		if call.Function.Name != "" {
			if st.name != "" && st.name != call.Function.Name {
				return fmt.Errorf("streamed tool input at ordinal %d changed name from %q to %q", ord, st.name, call.Function.Name)
			}
			st.name = call.Function.Name
		}
		if strings.TrimSpace(st.name) == "" {
			st.pendingArgs += call.Function.Arguments
			continue
		}
		callID := ""
		if p.responseOrdinal > 0 && ord >= 0 && p.namespace != "" {
			callID = agentexecution.ExecutionIDForNamespace(p.namespace, p.responseOrdinal, ord)
		}
		if strings.TrimSpace(callID) == "" {
			return fmt.Errorf("assistant tool %q at ordinal %d is missing an execution ID", st.name, ord)
		}
		if !st.started {
			var desc *agenttool.ToolDescriptor
			for _, d := range p.definitions {
				if d.Info != nil && d.Info.Name == st.name {
					var err error
					if desc, err = normalizeLiveToolDescriptor(d.Descriptor); err != nil {
						return err
					}
					break
				}
			}
			if err := observer.liveEvent(agentevent.ToolInputStarted{
				CallID: callID, ProviderCallID: st.id, Name: st.name, Index: ord, Descriptor: desc, Source: p.source,
			}); err != nil {
				return err
			}
			st.started = true
		}
		delta := st.pendingArgs + call.Function.Arguments
		st.pendingArgs = ""
		if delta != "" {
			if err := observer.liveEvent(agentevent.ToolInputDelta{
				CallID: callID, ProviderCallID: st.id, Name: st.name, Delta: delta, Source: p.source,
			}); err != nil {
				return err
			}
		}
	}
	return nil
}
