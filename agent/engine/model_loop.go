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
	prepareCompaction   func([]*agentschema.Message, int) (*preparedModelCall, error)
	instruction         string
	maintenanceMessages []*agentschema.Message
	stablePrefixSeed    []*agentschema.Message
	activeUserMessage   *agentschema.Message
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

func (c *modelCall) request() agentmodel.ModelCall {
	return agentmodel.ModelCall{Model: c.Model, Messages: c.Messages, Options: c.Options, Streaming: c.Streaming}
}

func (c *modelCall) Snapshot() *agentmodel.ModelRequestSnapshot {
	if c == nil {
		return nil
	}
	req := c.request()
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
	entryCtx := ctx
	entryTools := agentschema.CloneToolInfos(state.ToolInfos)
	entryExtra := agentschema.CloneStringAnyMap(state.Extra)
	var err error
	for _, mw := range agent.middlewares {
		ctx, state, err = mw.BeforeModelRewriteState(ctx, state, &modelCtx.ModelContext)
		if err != nil {
			return nil, fmt.Errorf("before model middleware: %w", err)
		}
		if ctx == nil || state == nil {
			return nil, errors.New("before model middleware returned nil state or context")
		}
	}
	modelCtx.Tools = agentschema.CloneToolInfos(state.ToolInfos)
	model, err := agent.modelForCall(ctx, modelCtx)
	if err != nil {
		return nil, err
	}
	opts := []agentmodel.ModelOption{agentmodel.WithTools(state.ToolInfos)}
	if key, ok := agentmodel.SessionKeyFromContext(ctx); ok {
		opts = append(opts, agentmodel.WithSessionKey(key))
	}
	call := &modelCall{Model: model, Messages: agentschema.CloneMessages(state.Messages), Options: opts, Streaming: streaming}
	modelCtx.maintenanceMessages = agentschema.CloneMessages(call.Messages)
	ctx, call, err = agent.beforeModelCall(ctx, call, modelCtx)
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

func (agent *modelToolLoop) beforeModelCall(ctx context.Context, call *modelCall, modelCtx *modelStepContext) (context.Context, *modelCall, error) {
	var err error
	for _, mw := range agent.middlewares {
		req := call.request()
		var rewritten *agentmodel.ModelCall
		ctx, rewritten, err = mw.BeforeModelCall(ctx, &req, &modelCtx.ModelContext)
		if err != nil {
			return ctx, nil, fmt.Errorf("before model call middleware: %w", err)
		}
		if ctx == nil || rewritten == nil || rewritten.Model == nil {
			return ctx, nil, errors.New("before model call middleware returned nil context or model call")
		}
		call.Model, call.Messages, call.Options, call.Streaming = rewritten.Model, rewritten.Messages, rewritten.Options, rewritten.Streaming
	}
	call.modelIdentity = agent.modelIdentity
	call.inputEstimator = agentmodel.InputEstimatorForModel(agent.model)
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
	call.Options = append(call.Options, agentmodel.WithCachePrefixMessages(
		resolvedCachePrefixMessages(call.Messages, call.stablePrefixMessages, modelCtx.activeUserMessage),
	))
}

func prependInstruction(instruction string, messages []*agentschema.Message, prefix int) ([]*agentschema.Message, int) {
	if instruction != "" {
		messages = append([]*agentschema.Message{agentschema.SystemMessage(instruction)}, messages...)
		prefix++
	}
	return messages, prefix
}

func resolvedCachePrefixMessages(messages []*agentschema.Message, stablePrefix int, activeUser *agentschema.Message) int {
	prefix := min(max(0, stablePrefix), len(messages))
	if activeUser == nil {
		return prefix
	}
	for i := len(messages) - 1; i >= prefix; i-- {
		if m := messages[i]; m != nil && m.Role == agentschema.User {
			if eq, err := canonicalMessagesEqual(m, activeUser); err == nil && eq {
				return i
			}
		}
	}
	return prefix
}

func (agent *modelToolLoop) freezeCompactionCall(step *preparedModelCall) (*preparedModelCall, error) {
	msgs, err := projectToolArtifactPaths(step.ctx, agent.artifacts, step.call.Messages)
	if err != nil {
		return nil, err
	}
	step.call.providerMessages = msgs
	return step, nil
}

func (agent *modelToolLoop) modelForCall(ctx context.Context, modelCtx *modelStepContext) (agentmodel.BaseChatModel, error) {
	model := agent.model
	if tc, ok := model.(agentmodel.ToolCallingChatModel); ok {
		bound, err := tc.WithTools(modelCtx.Tools)
		if err != nil {
			return nil, fmt.Errorf("bind model tools: %w", err)
		}
		model = bound
	}
	for i := len(agent.middlewares) - 1; i >= 0; i-- {
		wrapped, err := agent.middlewares[i].WrapModel(ctx, model, &modelCtx.ModelContext)
		if err != nil {
			return nil, fmt.Errorf("wrap model middleware: %w", err)
		}
		if wrapped == nil {
			return nil, errors.New("wrap model middleware returned nil model")
		}
		model = wrapped
	}
	return model, nil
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
	stableOpts := initial.Snapshot().ResolvedOptions()
	var retryFeedback []*agentschema.Message
	ordinal := 0

	emitPreview := func(m *agentschema.Message) error {
		if m == nil || m.Role != agentschema.Assistant {
			return nil
		}
		if err := observer.assistantDelta(ordinal, m.Content, false); err != nil {
			return err
		}
		if err := observer.assistantDelta(ordinal, m.ReasoningContent, true); err != nil {
			return err
		}
		return newToolInputProjector(ctx, ordinal, registry.Snapshots(), agent.eventSource()).observeChunk(m, observer)
	}

	msg, err := agentretry.ExecuteModelAttempts(modelCtx, agent.modelMaxAttempts, agent.retry,
		func(attempt int) (agentretry.ModelAttemptResult, error) {
			if attempt > 1 {
				var prepErr error
				ctx, current, accepted, prepErr = agent.prepareRetryModelCall(ctx, current, initialCtx, accepted, retryFeedback, stableOpts, attempt-1, cancel)
				if prepErr != nil {
					return agentretry.ModelAttemptResult{}, prepErr
				}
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
				providerMsgs, projErr = projectToolArtifactPaths(ctx, agent.artifacts, current.Messages)
				if projErr != nil {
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
			if cErr := agent.contextError(ctx, cancel); cErr != nil {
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
			for _, mw := range agent.middlewares {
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
			if (!current.Streaming || deferFinal) && res.Message != nil && !deferFinal {
				if err := emitPreview(res.Message); err != nil {
					return err
				}
			}
			observer.touch()
			if observer.onModelRetry == nil {
				return nil
			}
			return observer.onModelRetry(agentevent.ModelRetry{
				Source: agent.eventSource(), Attempt: attempt, MaxAttempts: agent.modelMaxAttempts,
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

func (agent *modelToolLoop) prepareRetryModelCall(
	ctx context.Context, current *modelCall, initial *modelStepContext,
	accepted, feedback []*agentschema.Message, stable *agentmodel.Options, attempt int, cancel *cancelControl,
) (context.Context, *modelCall, []*agentschema.Message, error) {
	step, err := agent.prepareRetryCall(ctx, current, initial, accepted, feedback, stable, attempt)
	if err != nil {
		return ctx, nil, nil, err
	}
	if agent.modelCallGate != nil {
		rep, gateErr := agent.applyModelCallGate(step.ctx, step.call, step.modelContext, cancel)
		if gateErr != nil {
			return ctx, nil, nil, fmt.Errorf("agent model call gate: %w", gateErr)
		}
		if rep != nil {
			step = rep
		}
	}
	base, err := removeRetryFeedbackIndexes(step.call.Messages, step.feedbackIndexes)
	if err != nil {
		return ctx, nil, nil, err
	}
	initial.stablePrefixSeed = agentschema.CloneMessages(step.modelContext.stablePrefixSeed)
	return step.ctx, step.call, base, nil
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
	opts := append(append([]agentmodel.ModelOption(nil), current.Options...), agentmodel.WithTools(modelCtx.Tools))
	if stable != nil && stable.SessionKey != "" {
		opts = append(opts, agentmodel.WithSessionKey(stable.SessionKey))
	}
	model, err := agent.modelForCall(ctx, modelCtx)
	if err != nil {
		return nil, err
	}
	call := &modelCall{Model: model, Messages: markedRetryMessages(accepted, feedback), Options: opts, Streaming: current.Streaming}
	modelCtx.maintenanceMessages = append(agentschema.CloneMessages(accepted), agentschema.CloneMessages(feedback)...)
	ctx, call, err = agent.beforeModelCall(ctx, call, modelCtx)
	if err != nil {
		return nil, err
	}
	call.Options = append(call.Options, agentmodel.WithTools(modelCtx.Tools))
	if stable != nil && stable.SessionKey != "" {
		call.Options = append(call.Options, agentmodel.WithSessionKey(stable.SessionKey))
	}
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
	res := agentschema.CloneMessages(messages)
	indexes := make([]int, 0, want)
	seen := make(map[int]struct{}, want)
	for i, m := range res {
		if m == nil || m.Extra == nil {
			continue
		}
		val, marked := m.Extra[retryFeedbackMarker]
		if !marked {
			continue
		}
		enc, ok := val.(string)
		if !ok || !strings.HasPrefix(enc, retryFeedbackMarkerPrefix) {
			return nil, nil, errors.New("retry middleware corrupted an ephemeral feedback marker")
		}
		ord, err := strconv.Atoi(strings.TrimPrefix(enc, retryFeedbackMarkerPrefix))
		if err != nil || ord <= 0 || ord > want {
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
) (assembled *agentschema.Message, callErr error, delivered bool, fatalSinkErr error) {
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
	if err := ctx.Err(); err != nil {
		agentasync.SafeGo(stream.Close, func(error) {})
		return nil, err, false, nil
	}
	defer func() {
		if ctx.Err() == nil {
			stream.Close()
		} else {
			agentasync.SafeGo(stream.Close, func(error) {})
		}
	}()
	var projector *toolInputProjector
	if streamDeltas {
		projector = newToolInputProjector(ctx, responseOrdinal, registry.Snapshots(), agent.eventSource())
	}
	chunks := make([]*agentschema.Message, 0, 16)
	for {
		chunk, recvErr := agentasync.AwaitContextCall(ctx, stream.Recv, stream.Close, nil)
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
			if err := observer.assistantDelta(responseOrdinal, chunk.Content, false); err != nil {
				return nil, nil, true, err
			}
			if err := observer.assistantDelta(responseOrdinal, chunk.ReasoningContent, true); err != nil {
				return nil, nil, true, err
			}
			if err := projector.observeChunk(chunk, observer); err != nil {
				return nil, nil, true, err
			}
		}
	}
}

func bindModelInputEstimate(message *agentschema.Message, estimate agentschema.ModelInputEstimate) {
	if message == nil || message.ResponseMeta == nil {
		return
	}
	meta := message.ResponseMeta
	meta.InputEstimate = nil
	if meta.Usage != nil && meta.Usage.PromptTokens > 0 && estimate.Model.Validate("Model") == nil {
		meta.InputEstimate = &estimate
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
	if p == nil || chunk == nil || observer == nil || (observer.onToolInputStarted == nil && observer.onToolInputDelta == nil) {
		return nil
	}
	if chunk.Role != "" && chunk.Role != agentschema.Assistant {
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
			observer.touch()
			if observer.onToolInputStarted != nil {
				if err := observer.onToolInputStarted(agentevent.ToolInputStarted{
					CallID: callID, ProviderCallID: st.id, Name: st.name, Index: ord, Descriptor: desc, Source: p.source,
				}); err != nil {
					return err
				}
			}
			st.started = true
		}
		delta := st.pendingArgs + call.Function.Arguments
		st.pendingArgs = ""
		if delta != "" && observer.onToolInputDelta != nil {
			observer.touch()
			if err := observer.onToolInputDelta(agentevent.ToolInputDelta{
				CallID: callID, ProviderCallID: st.id, Name: st.name, Delta: delta, Source: p.source,
			}); err != nil {
				return err
			}
		}
	}
	return nil
}
