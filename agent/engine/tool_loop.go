package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"unicode/utf8"

	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentmiddleware "github.com/alfredxw/denova/agent/engine/middleware"
	agentasync "github.com/alfredxw/denova/agent/internal/async"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
	agenttool "github.com/alfredxw/denova/agent/tool"
	agentpermission "github.com/alfredxw/denova/agent/tool/permission"
	agenttoolresult "github.com/alfredxw/denova/agent/tool/result"
)

const (
	toolProgressTruncatedMarker = "\n[tool progress truncated]"
	fallbackToolResultMaxBytes  = 128 * 1024
)

var fallbackToolResultDescriptor = agenttool.ToolDescriptor{
	Source: agenttool.ToolSourceOther, Execution: agenttool.ToolExecutionParallelRead,
	MutationScope: agenttool.ToolMutationNone, PostCheck: agenttool.ToolPostCheckNone,
	Recovery: agenttool.ToolRecoveryReadOnly, ResultProjection: agentschema.ToolResultBoundedModelContext,
	ResultRetention: agentschema.ToolResultProtected, Steering: agenttool.SteeringFinishCurrent,
	MaxResultBytes: fallbackToolResultMaxBytes,
}

type toolExecutionResult struct {
	message        *agentschema.Message
	result         agentschema.ToolResult
	executionID    string
	providerCallID string
	err            error
}

type preparedToolCall struct {
	index        int
	batchSize    int
	call         agentschema.ToolCall
	executionID  string
	parentCallID string
	registry     *agenttool.Registry
	definition   agenttool.ToolDefinition
	snapshot     agenttool.ToolDefinitionSnapshot
	precomputed  *toolExecutionResult
}

type indexedToolExecutionResult struct {
	index  int
	result toolExecutionResult
}

func (agent *modelToolLoop) executePreparedToolBatch(ctx context.Context, prepared []preparedToolCall, observer *loopObserver, cancel *cancelControl) ([]toolExecutionResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	results := make([]toolExecutionResult, len(prepared))
	for i := range prepared {
		prepared[i].batchSize = len(prepared)
	}
	for i := 0; i < len(prepared); {
		if err := ctx.Err(); err != nil {
			return results, err
		}
		if cancel.pending(cancelAfterTools | cancelAfterModel) {
			return results, agent.fillSkippedTools(prepared[i:], results, observer, agentschema.ToolSyntheticSteeringBeforeStart, "user steering is pending")
		}
		cur := prepared[i]
		if cur.precomputed != nil {
			results[i] = *cur.precomputed
			if err := agent.emitToolFinished(observer, cur, cur.precomputed.result); err != nil {
				return results, err
			}
			i++
			continue
		}
		if cur.snapshot.Descriptor.Execution != agenttool.ToolExecutionParallelRead {
			done := make(chan indexedToolExecutionResult, 1)
			agent.launchToolCall(ctx, 0, cur, observer, cancel, done)
			comp := (<-done).result
			results[i] = comp
			if comp.err != nil {
				_ = agent.fillSkippedTools(prepared[i+1:], results, observer, agentschema.ToolSyntheticPolicyBlocked, "a lifecycle or control failure stopped later tool stages")
				return results, comp.err
			}
			i++
			continue
		}
		end := i
		for end < len(prepared) && prepared[end].precomputed == nil && prepared[end].snapshot.Descriptor.Execution == agenttool.ToolExecutionParallelRead {
			end++
		}
		stageResults, started, err := agent.runParallelToolStage(ctx, prepared[i:end], observer, cancel)
		copy(results[i:end], stageResults)
		if err != nil {
			if started < end-i {
				_ = agent.fillSkippedTools(prepared[i+started:end], results, observer, agentschema.ToolSyntheticPolicyBlocked, "a lifecycle or control failure stopped the parallel stage")
			}
			_ = agent.fillSkippedTools(prepared[end:], results, observer, agentschema.ToolSyntheticPolicyBlocked, "a lifecycle or control failure stopped later tool stages")
			return results, err
		}
		if started < end-i {
			return results, agent.fillSkippedTools(prepared[i+started:], results, observer, agentschema.ToolSyntheticSteeringBeforeStart, "user steering is pending")
		}
		i = end
	}
	return results, nil
}

func (agent *modelToolLoop) prepareToolCalls(ctx context.Context, registry *agenttool.Registry, calls []agentschema.ToolCall, ordinal int) []preparedToolCall {
	prepared := make([]preparedToolCall, len(calls))
	for i, c := range calls {
		prepared[i] = prepareToolCall(registry, c, i, agentexecution.ToolExecutionIDForOrdinal(ctx, ordinal, i), "")
	}
	return prepared
}

func prepareToolCall(registry *agenttool.Registry, call agentschema.ToolCall, index int, executionID, parentCallID string) preparedToolCall {
	call = agentschema.CloneToolCalls([]agentschema.ToolCall{call})[0]
	orig := agentschema.CloneToolCalls([]agentschema.ToolCall{call})[0]
	canonicalArgs, argErr := agenttool.CanonicalizeToolArgumentsJSON(call.Function.Arguments)
	if argErr != nil {
		call.Function.Arguments = `{}`
	} else {
		call.Function.Arguments = canonicalArgs
	}
	item := preparedToolCall{index: index, call: call, executionID: executionID, parentCallID: parentCallID, registry: registry}
	name := call.Function.Name
	switch {
	case call.Type != "" && call.Type != "function":
		r := syntheticCallResult(call, agentschema.ToolResultError, agentschema.ToolSyntheticInvalidCall, fmt.Sprintf("tool %q has unsupported call type %q", name, call.Type))
		item.precomputed = &r
	case strings.TrimSpace(name) == "":
		r := syntheticCallResult(call, agentschema.ToolResultError, agentschema.ToolSyntheticInvalidCall, "tool call has no name")
		item.precomputed = &r
	default:
		def, exists := registry.Lookup(name)
		if !exists {
			r := syntheticCallResult(call, agentschema.ToolResultError, agentschema.ToolSyntheticUnknownTool, fmt.Sprintf("unknown tool %q", name))
			item.precomputed = &r
			break
		}
		snap, _ := registry.Snapshot(name)
		item.definition, item.snapshot = def, snap
		if argErr != nil {
			r := invalidToolArgumentsResult(orig, argErr)
			item.precomputed = &r
		} else if norm, err := agenttool.NormalizeToolArguments(snap.Info, call.Function.Arguments); err != nil {
			r := invalidToolArgumentsResult(orig, err)
			item.precomputed = &r
		} else {
			item.call.Function.Arguments = norm
		}
	}
	if item.precomputed != nil {
		bindToolExecutionIdentity(item.precomputed, item)
		desc := fallbackToolResultDescriptor
		if item.snapshot.Info != nil {
			desc = item.snapshot.Descriptor
		}
		normalizeToolExecutionResult(item.precomputed, desc)
	}
	return item
}

func (agent *modelToolLoop) runParallelToolStage(ctx context.Context, calls []preparedToolCall, observer *loopObserver, cancel *cancelControl) ([]toolExecutionResult, int, error) {
	results := make([]toolExecutionResult, len(calls))
	completed := make(chan indexedToolExecutionResult, len(calls))
	started, running := 0, 0
	var terminalErr error
	launch := func(idx int) {
		agent.launchToolCall(ctx, idx, calls[idx], observer, cancel, completed)
		started++
		running++
	}
	for running < agent.toolParallelism && started < len(calls) && !cancel.pending(cancelAfterTools|cancelAfterModel) {
		launch(started)
	}
	for running > 0 {
		select {
		case comp := <-completed:
			running--
			results[comp.index] = comp.result
			if terminalErr == nil && comp.result.err != nil {
				terminalErr = comp.result.err
			}
			for terminalErr == nil && running < agent.toolParallelism && started < len(calls) && !cancel.pending(cancelAfterTools|cancelAfterModel) {
				launch(started)
			}
		case <-ctx.Done():
			for running > 0 {
				comp := <-completed
				running--
				results[comp.index] = comp.result
			}
			return results, started, ctx.Err()
		}
	}
	return results, started, terminalErr
}

func (agent *modelToolLoop) launchToolCall(ctx context.Context, slot int, call preparedToolCall, observer *loopObserver, cancel *cancelControl, completed chan<- indexedToolExecutionResult) {
	agentasync.SafeGo(func() {
		completed <- indexedToolExecutionResult{index: slot, result: agent.executePreparedTool(ctx, call, observer, cancel)}
	}, func(err error) {
		res := toolFailureResult(call.call, err)
		normalizeToolExecutionResult(&res, call.snapshot.Descriptor)
		bindToolExecutionIdentity(&res, call)
		res.err = errors.Join(res.err, agent.emitToolFinished(observer, call, res.result))
		completed <- indexedToolExecutionResult{index: slot, result: res}
	})
}

func (agent *modelToolLoop) executePreparedTool(ctx context.Context, prepared preparedToolCall, observer *loopObserver, cancel *cancelControl) toolExecutionResult {
	authorizedArgs := prepared.call.Function.Arguments
	callCtx := agentexecution.ContextWithToolExecution(ctx, prepared.executionID, prepared.call.ID, prepared.call.Function.Name)
	callCtx = agentevent.ContextWithNestedEventForwarder(callCtx, func(ev agentevent.NestedEvent) error {
		cloned := agentevent.CloneNestedEvent(ev)
		if cloned.ParentCallID == "" {
			cloned.ParentCallID = prepared.executionID
		}
		return observer.nestedEvent(cloned)
	})
	dispatcher := nestedToolDispatcher{loop: agent, registry: prepared.registry, observer: observer, cancel: cancel, parentCallID: prepared.executionID}
	callCtx = agenttool.ContextWithNestedToolInvoker(callCtx, dispatcher.call)
	callCtx = agenttool.ContextWithToolSteering(callCtx, cancel.requestedSignal(), func() bool { return cancel.pending(cancelAfterTools | cancelAfterModel) })

	var progressMu sync.Mutex
	var progress strings.Builder
	progressTruncated := false
	limit := prepared.snapshot.Descriptor.MaxResultBytes
	callCtx = agenttool.ContextWithToolProgress(callCtx, func(delta string) {
		delta = strings.ToValidUTF8(delta, "\uFFFD")
		progressMu.Lock()
		if progressTruncated {
			progressMu.Unlock()
			return
		}
		remaining := max(0, limit-progress.Len())
		emitted := delta
		if len(emitted) > remaining {
			emitted = trimUTF8Prefix(emitted, remaining) + toolProgressTruncatedMarker
			progressTruncated = true
		}
		content := emitted
		if progressTruncated {
			content = strings.TrimSuffix(emitted, toolProgressTruncatedMarker)
		}
		progress.WriteString(content)
		progressMu.Unlock()
		if emitted != "" {
			_ = observer.toolExecution(agent.buildToolExecutionEvent(prepared, toolExecutionProgress, emitted, nil))
		}
	})
	if prepared.snapshot.Descriptor.Steering == agenttool.SteeringInterruptibleWait {
		interruptCtx, stop := context.WithCancel(callCtx)
		callCtx = interruptCtx
		defer stop()
		if sig := cancel.requestedSignal(); sig != nil {
			agentasync.SafeGo(func() {
				select {
				case <-sig:
					if cancel.pending(cancelAfterTools | cancelAfterModel) {
						stop()
					}
				case <-interruptCtx.Done():
				}
			}, func(error) {})
		}
	}

	var started sync.Once
	var startErr error
	endpoint := agentmiddleware.ToolCallEndpoint(func(runCtx context.Context, arguments string, options ...agenttool.ToolOption) (agentschema.ToolResult, error) {
		runCtx = agenttool.ContextWithDefinitionToolArtifactStorage(runCtx, agent.artifacts)
		if err := runCtx.Err(); err != nil {
			return agentschema.ToolResult{}, err
		}
		norm, err := agenttool.NormalizeToolArguments(prepared.snapshot.Info, arguments)
		if err != nil {
			return invalidToolArgumentsToolResult(prepared.call.Function.Name, arguments, err), nil
		}
		if agent.permission != nil && norm != authorizedArgs {
			return agentschema.ToolResult{}, fmt.Errorf("%w: tool %q", agentschema.ErrPermissionArgumentsChanged, prepared.call.Function.Name)
		}
		started.Do(func() {
			ev := agent.buildToolExecutionEvent(prepared, toolExecutionStarted, "", nil)
			ev.Arguments = json.RawMessage(norm)
			startErr = observer.toolExecution(ev)
		})
		if startErr != nil {
			return agentschema.ToolResult{}, startErr
		}
		res, err := runToolSafely(prepared.definition.Tool, runCtx, norm, options...)
		if err == nil && res.ModelContent == "" && res.DisplayContent == "" {
			progressMu.Lock()
			pc := progress.String()
			if progressTruncated {
				if len(toolProgressTruncatedMarker) >= limit {
					pc = toolProgressTruncatedMarker[:limit]
				} else {
					pc = trimUTF8Prefix(pc, limit-len(toolProgressTruncatedMarker)) + toolProgressTruncatedMarker
				}
			}
			progressMu.Unlock()
			if pc != "" {
				res.ModelContent, res.DisplayContent = pc, pc
			}
		}
		return res, err
	})
	toolCtx := &agentmiddleware.ToolContext{
		Index: prepared.index, Name: prepared.call.Function.Name, ExecutionID: prepared.executionID,
		ProviderCallID: prepared.call.ID, ParentCallID: prepared.parentCallID, Definition: prepared.snapshot,
	}
	failWrap := func(err error) toolExecutionResult {
		r := toolFailureResult(prepared.call, err)
		bindToolExecutionIdentity(&r, prepared)
		r.err = errors.Join(r.err, agent.emitToolFinished(observer, prepared, r.result))
		return r
	}
	for i := len(agent.middlewares) - 1; i >= 0; i-- {
		wrapped, err := agent.middlewares[i].WrapToolCall(callCtx, endpoint, toolCtx)
		if err != nil {
			return failWrap(fmt.Errorf("wrap tool %q: %w", prepared.call.Function.Name, err))
		}
		if wrapped == nil {
			return failWrap(fmt.Errorf("wrap tool %q returned nil endpoint", prepared.call.Function.Name))
		}
		endpoint = wrapped
	}
	if agent.permission != nil {
		wrapped, err := agent.permission.WrapToolCall(callCtx, endpoint, toolCtx)
		if err != nil {
			return failWrap(fmt.Errorf("build permission fence for tool %q: %w", prepared.call.Function.Name, err))
		}
		if wrapped == nil {
			return failWrap(fmt.Errorf("permission fence for tool %q returned nil endpoint", prepared.call.Function.Name))
		}
		endpoint = wrapped
	}

	result, err := endpoint(callCtx, prepared.call.Function.Arguments)
	var terminalErr error
	if err != nil {
		switch {
		case prepared.snapshot.Descriptor.Steering == agenttool.SteeringInterruptibleWait &&
			cancel.pending(cancelAfterTools|cancelAfterModel) && errors.Is(callCtx.Err(), context.Canceled):
			if cancel.pending(cancelModel) {
				return toolExecutionResult{executionID: prepared.executionID, providerCallID: prepared.call.ID, err: &cancelError{Info: &cancelInfo{Mode: cancelAfterTools | cancelModel}}}
			}
			result = agenttool.SyntheticToolResult(agentschema.ToolResultSkipped, agentschema.ToolSyntheticSteeringInterrupted, fmt.Sprintf("tool %q was interrupted to apply pending user steering", prepared.call.Function.Name))
		case agenttool.IsToolControlError(err):
			terminalErr = err
			if result.Status == "" {
				result = agenttool.ToolErrorResult(toolErrorContent(prepared.call, err), err.Error())
			}
		case ctx.Err() != nil:
			return toolExecutionResult{executionID: prepared.executionID, providerCallID: prepared.call.ID, err: err}
		default:
			result = agenttool.ToolErrorResult(toolErrorContent(prepared.call, err), err.Error())
		}
	}
	if result.Status == "" {
		result.Status = agentschema.ToolResultSuccess
	}
	if agent.resultProcessor != nil {
		processed, procErr := agent.resultProcessor.Process(callCtx, agenttoolresult.ToolResultProcessRequest{
			ToolName: prepared.call.Function.Name, Arguments: prepared.call.Function.Arguments,
			ExecutionID: prepared.executionID, ProviderCallID: prepared.call.ID, BatchSize: prepared.batchSize,
			Definition: prepared.snapshot, Result: result,
		})
		result = processed
		if procErr != nil {
			if agenttool.IsToolControlError(procErr) {
				terminalErr = procErr
			}
			result = retainToolResultProcessorFailure(prepared.call, result, procErr)
		}
	}
	norm, normErr := agenttool.NormalizeToolResult(result, prepared.snapshot.Descriptor)
	if normErr != nil {
		norm, _ = agenttool.NormalizeToolResult(agenttool.ToolErrorResult(toolErrorContent(prepared.call, normErr), normErr.Error()), prepared.snapshot.Descriptor)
	}
	comp := toolExecutionResult{
		result: norm, message: agentschema.ToolMessage(norm, prepared.call.ID, agentschema.WithToolName(prepared.call.Function.Name)),
		executionID: prepared.executionID, providerCallID: prepared.call.ID, err: terminalErr,
	}
	comp.err = errors.Join(comp.err, agent.emitToolFinished(observer, prepared, norm))
	return comp
}

func trimUTF8Prefix(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	s = s[:maxBytes]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

func retainToolResultProcessorFailure(call agentschema.ToolCall, result agentschema.ToolResult, err error) agentschema.ToolResult {
	diag := toolErrorContent(call, err)
	if !agenttool.IsToolControlError(err) {
		result.Status, result.SyntheticReason = agentschema.ToolResultError, ""
	}
	if strings.TrimSpace(result.ModelContent) == "" {
		result.ModelContent = diag
	} else {
		result.ModelContent += "\n\n[Tool result processing failed]\n" + diag
	}
	if strings.TrimSpace(result.DisplayContent) == "" {
		result.DisplayContent = diag
	} else {
		result.DisplayContent += "\n\nTool result processing failed: " + err.Error()
	}
	return result
}

func runToolSafely(tool agenttool.Tool, ctx context.Context, args string, opts ...agenttool.ToolOption) (res agentschema.ToolResult, err error) {
	defer func() {
		if v := recover(); v != nil {
			res, err = agentschema.ToolResult{}, agentasync.RecoveredPanic(v)
		}
	}()
	return tool.Run(ctx, args, opts...)
}

func (agent *modelToolLoop) fillSkippedTools(calls []preparedToolCall, results []toolExecutionResult, observer *loopObserver, syntheticReason agentschema.ToolSyntheticReason, reason string) error {
	for _, p := range calls {
		if p.precomputed != nil {
			results[p.index] = *p.precomputed
			if err := agent.emitToolFinished(observer, p, p.precomputed.result); err != nil {
				return err
			}
			continue
		}
		r := syntheticCallResult(p.call, agentschema.ToolResultSkipped, syntheticReason, fmt.Sprintf("tool %q was not started because %s", p.call.Function.Name, reason))
		if norm, err := agenttool.NormalizeToolResult(r.result, p.snapshot.Descriptor); err == nil {
			r.result, r.message = norm, agentschema.ToolMessage(norm, p.call.ID, agentschema.WithToolName(p.call.Function.Name))
		}
		bindToolExecutionIdentity(&r, p)
		results[p.index] = r
		if err := agent.emitToolFinished(observer, p, r.result); err != nil {
			return err
		}
	}
	return nil
}

func (agent *modelToolLoop) emitToolFinished(observer *loopObserver, p preparedToolCall, r agentschema.ToolResult) error {
	return observer.toolExecution(agent.buildToolExecutionEvent(p, toolExecutionFinished, "", &r))
}

func (agent *modelToolLoop) buildToolExecutionEvent(p preparedToolCall, phase toolExecutionPhase, delta string, res *agentschema.ToolResult) *toolExecutionEvent {
	var cloned *agentschema.ToolResult
	if res != nil {
		v := *res
		v.Details = append(json.RawMessage(nil), res.Details...)
		v.Artifacts = append([]agentschema.ToolArtifactRef(nil), res.Artifacts...)
		v.Effects = make([]agentschema.Effect, len(res.Effects))
		for i, ef := range res.Effects {
			v.Effects[i] = ef
			v.Effects[i].Data = append(json.RawMessage(nil), ef.Data...)
		}
		cloned = &v
	}
	return &toolExecutionEvent{
		Phase: phase, Index: p.index, ExecutionID: p.executionID, ProviderCallID: p.call.ID, ParentCallID: p.parentCallID,
		ToolName: p.call.Function.Name, Arguments: json.RawMessage(p.call.Function.Arguments), Definition: p.snapshot, Delta: delta, Result: cloned,
	}
}

func syntheticCallResult(call agentschema.ToolCall, status agentschema.ToolResultStatus, reason agentschema.ToolSyntheticReason, message string) toolExecutionResult {
	r := agenttool.SyntheticToolResult(status, reason, toolErrorContent(call, errors.New(message)))
	return toolExecutionResult{result: r, message: agentschema.ToolMessage(r, call.ID, agentschema.WithToolName(call.Function.Name))}
}

func invalidToolArgumentsResult(call agentschema.ToolCall, err error) toolExecutionResult {
	r := invalidToolArgumentsToolResult(call.Function.Name, call.Function.Arguments, err)
	return toolExecutionResult{result: r, message: agentschema.ToolMessage(r, call.ID, agentschema.WithToolName(call.Function.Name))}
}

func invalidToolArgumentsToolResult(toolName, received string, err error) agentschema.ToolResult {
	issues := []agenttool.ToolArgumentIssue{{Code: "constraint_violation", Path: "$", Message: "invalid tool arguments"}}
	var argErr *agenttool.ToolArgumentsError
	if errors.As(err, &argErr) && argErr != nil && len(argErr.Issues) > 0 {
		issues = append([]agenttool.ToolArgumentIssue(nil), argErr.Issues...)
	} else if err != nil {
		issues[0].Message = err.Error()
	}
	var payload struct {
		Error struct {
			Code              string                        `json:"code"`
			Tool              string                        `json:"tool"`
			Message           string                        `json:"message"`
			Issues            []agenttool.ToolArgumentIssue `json:"issues"`
			ReceivedArguments *string                       `json:"received_arguments,omitempty"`
		} `json:"error"`
	}
	payload.Error.Code = string(agentschema.ToolSyntheticInvalidArguments)
	payload.Error.Tool = strings.TrimSpace(toolName)
	payload.Error.Message = "Tool arguments could not be normalized safely; correct the listed issues and retry."
	payload.Error.Issues = issues
	displayEnc, mErr := json.Marshal(payload)
	if mErr != nil {
		displayEnc = []byte(`{"error":{"code":"invalid_arguments","message":"invalid tool arguments"}}`)
	}
	payload.Error.ReceivedArguments = &received
	modelEnc, mErr := json.Marshal(payload)
	if mErr != nil {
		modelEnc = displayEnc
	}
	r := agenttool.SyntheticToolResult(agentschema.ToolResultError, agentschema.ToolSyntheticInvalidArguments, string(modelEnc))
	r.DisplayContent = string(displayEnc)
	r.Details = append(json.RawMessage(nil), displayEnc...)
	return r
}

func toolFailureResult(call agentschema.ToolCall, err error) toolExecutionResult {
	r := agenttool.ToolErrorResult(toolErrorContent(call, err), err.Error())
	var termErr error
	if agenttool.IsToolControlError(err) || errors.Is(err, context.Canceled) {
		termErr = err
	}
	return toolExecutionResult{result: r, message: agentschema.ToolMessage(r, call.ID, agentschema.WithToolName(call.Function.Name)), err: termErr}
}

func normalizeToolExecutionResult(res *toolExecutionResult, desc agenttool.ToolDescriptor) {
	if res == nil {
		return
	}
	norm, err := agenttool.NormalizeToolResult(res.result, desc)
	if err != nil {
		norm, _ = agenttool.NormalizeToolResult(agenttool.ToolErrorResult(toolErrorContent(agentschema.ToolCall{}, err), err.Error()), fallbackToolResultDescriptor)
	}
	res.result = norm
	name, id := "", ""
	if res.message != nil {
		name, id = res.message.ToolName, res.message.ToolCallID
	}
	res.message = agentschema.ToolMessage(norm, id, agentschema.WithToolName(name))
}

func bindToolExecutionIdentity(res *toolExecutionResult, p preparedToolCall) {
	if res != nil {
		res.executionID, res.providerCallID = p.executionID, p.call.ID
	}
}

func toolErrorContent(call agentschema.ToolCall, err error) string {
	msg := "tool execution failed"
	if err != nil {
		msg = err.Error()
	}
	b, mErr := json.Marshal(map[string]any{"error": map[string]string{"message": msg, "tool": call.Function.Name}})
	if mErr != nil {
		return fmt.Sprintf(`{"error":{"message":%q}}`, msg)
	}
	return string(b)
}

func (agent *modelToolLoop) incompleteModelToolResults(calls []preparedToolCall, finishReason string, observer *loopObserver) ([]toolExecutionResult, error) {
	results := make([]toolExecutionResult, len(calls))
	if finishReason = strings.TrimSpace(finishReason); finishReason == "" {
		finishReason = "incomplete"
	}
	for i, p := range calls {
		r := syntheticCallResult(p.call, agentschema.ToolResultSkipped, agentschema.ToolSyntheticModelIncomplete,
			fmt.Sprintf("tool call was not executed because the model response ended with finish_reason %q; arguments may be incomplete", finishReason))
		desc := fallbackToolResultDescriptor
		if p.snapshot.Info != nil {
			desc = p.snapshot.Descriptor
		}
		normalizeToolExecutionResult(&r, desc)
		bindToolExecutionIdentity(&r, p)
		results[i] = r
		if err := agent.emitToolFinished(observer, p, r.result); err != nil {
			return results, err
		}
	}
	return results, nil
}

// --- Nested tool dispatch, artifact path projection, permission & interaction ---

type nestedToolDispatcher struct {
	loop         *modelToolLoop
	registry     *agenttool.Registry
	observer     *loopObserver
	cancel       *cancelControl
	parentCallID string
	sequence     uint64
}

func (d *nestedToolDispatcher) call(ctx context.Context, calls []agenttool.NestedToolCall) ([]agenttool.NestedToolOutcome, error) {
	if d == nil || d.loop == nil || d.registry == nil {
		return nil, errors.New("nested tool dispatcher is unavailable")
	}
	parentID := strings.TrimSpace(d.parentCallID)
	if parentID == "" {
		return nil, errors.New("nested tool dispatcher has no parent call identity")
	}
	prepared := make([]preparedToolCall, len(calls))
	for i, n := range calls {
		d.sequence++
		c := agentschema.ToolCall{Type: "function", Function: agentschema.FunctionCall{Name: strings.TrimSpace(n.Name), Arguments: string(n.Arguments)}}
		prepared[i] = prepareToolCall(d.registry, c, i, agentexecution.HashedExecutionID("tool", parentID, fmt.Sprintf("nested:%d", d.sequence)), parentID)
	}
	results, err := d.loop.executePreparedToolBatch(ctx, prepared, d.observer, d.cancel)
	if err != nil {
		return nil, err
	}
	outcomes := make([]agenttool.NestedToolOutcome, len(results))
	for i, r := range results {
		out, _ := json.Marshal(r.result.ModelContent)
		if r.result.Status == agentschema.ToolResultSuccess && !r.result.Metadata.ModelTruncated && json.Valid([]byte(r.result.ModelContent)) {
			out = append(json.RawMessage(nil), r.result.ModelContent...)
		}
		outcomes[i] = agenttool.NestedToolOutcome{
			Name: prepared[i].call.Function.Name, Status: r.result.Status, Reason: r.result.SyntheticReason,
			Output: out, Truncated: r.result.Metadata.ModelTruncated,
			Artifacts: append([]agentschema.ToolArtifactRef(nil), r.result.Artifacts...),
		}
	}
	return outcomes, nil
}

func projectToolArtifactPaths(ctx context.Context, storage agenttool.ToolArtifactStorage, messages []*agentschema.Message) ([]*agentschema.Message, error) {
	result := agentschema.CloneMessages(messages)
	resolver, hasResolver := storage.(agenttool.ToolArtifactPathResolver)
	for _, msg := range result {
		if msg == nil {
			continue
		}
		if msg.Role == agentschema.ToolRole {
			for i := range msg.Attachments {
				if !hasResolver {
					return nil, errors.New("tool image requires artifact path resolution")
				}
				resolved, err := resolver.ResolveToolArtifactPath(ctx, msg.Attachments[i].Path)
				if err != nil {
					return nil, fmt.Errorf("resolve tool image %q: %w", msg.Attachments[i].Name, err)
				}
				msg.Attachments[i].RuntimePath = resolved
			}
		}
		if !hasResolver || msg.ToolResult == nil {
			continue
		}
		paths := make(map[string]string)
		for i := range msg.ToolResult.Artifacts {
			stored := strings.TrimSpace(msg.ToolResult.Artifacts[i].ReadablePath)
			if stored == "" {
				continue
			}
			resolved, err := resolver.ResolveToolArtifactPath(ctx, stored)
			if err != nil {
				return nil, fmt.Errorf("resolve tool artifact %q: %w", msg.ToolResult.Artifacts[i].ID, err)
			}
			paths[stored] = resolved
			msg.ToolResult.Artifacts[i].ReadablePath = resolved
		}
		for stored, resolved := range paths {
			msg.Content = strings.ReplaceAll(msg.Content, stored, resolved)
			if msg.ToolResult.ContextHints != nil {
				msg.ToolResult.ContextHints.Recovery.ArtifactPath = strings.ReplaceAll(msg.ToolResult.ContextHints.Recovery.ArtifactPath, stored, resolved)
			}
			if msg.ToolResult.ProtectedReceipt != nil {
				msg.ToolResult.ProtectedReceipt.Outcome = strings.ReplaceAll(msg.ToolResult.ProtectedReceipt.Outcome, stored, resolved)
			}
		}
	}
	return result, nil
}

func canonicalToolBatchAssistant(current, candidate *agentschema.Message) (*agentschema.Message, error) {
	if current == nil || current.Role != agentschema.Assistant || len(current.ToolCalls) == 0 {
		return nil, errors.New("canonical tool batch has no pending assistant owner")
	}
	if _, err := agentcanonical.ValidateCanonicalToolCallMessage(candidate); err != nil {
		return nil, err
	}
	canonical := candidate.Clone()
	if canonical.AgentMeta == nil {
		canonical.AgentMeta = current.Clone().AgentMeta
	} else if current.AgentMeta != nil && canonical.AgentMeta.ModelResponseOrdinal != current.AgentMeta.ModelResponseOrdinal {
		return nil, errors.New("canonical tool batch changed its model response identity")
	}
	return canonical, nil
}

func completedCanonicalToolBatch(current *agentschema.Message, messages []*agentschema.Message) ([]*agentschema.Message, error) {
	if err := agentcanonical.ValidateContextCommitMessages(messages); err != nil {
		return nil, err
	}
	res := agentschema.CloneMessages(messages)
	assistant, err := canonicalToolBatchAssistant(current, res[0])
	if err != nil {
		return nil, err
	}
	res[0] = assistant
	return res, nil
}

type permissionMiddleware struct {
	*agentmiddleware.BaseMiddleware
	policy      agentpermission.PermissionPolicy
	session     agentschema.SessionView
	run         agentschema.RunView
	attachments []agentschema.Attachment
}

func (m *permissionMiddleware) WrapToolCall(_ context.Context, endpoint agentmiddleware.ToolCallEndpoint, tool *agentmiddleware.ToolContext) (agentmiddleware.ToolCallEndpoint, error) {
	if m == nil || m.policy == nil || endpoint == nil || tool == nil {
		return nil, errors.New("Permission middleware is incomplete")
	}
	return func(ctx context.Context, arguments string, options ...agenttool.ToolOption) (agentschema.ToolResult, error) {
		req := agentpermission.PermissionRequest{
			Session: m.session, Run: m.run, CallID: tool.ExecutionID, Tool: tool.Name,
			Arguments: json.RawMessage(arguments), Descriptor: tool.Definition.Descriptor, Attachments: agentschema.CloneAttachments(m.attachments),
		}
		decision, err := m.policy.Evaluate(ctx, req)
		if err != nil {
			return agentschema.ToolResult{}, fmt.Errorf("evaluate permission for tool %q: %w", tool.Name, err)
		}
		switch decision.Kind {
		case agentpermission.PermissionAllow:
			return endpoint(ctx, arguments, options...)
		case agentpermission.PermissionBlock:
			return agentschema.ToolResult{}, fmt.Errorf("%w: tool %q", agentschema.ErrPermissionDenied, tool.Name)
		case agentpermission.PermissionAsk:
			if err := agentinteraction.ValidateLocalizedText(decision.Reason); err != nil {
				return agentschema.ToolResult{}, fmt.Errorf("permission reason for tool %q: %w", tool.Name, err)
			}
			if strings.TrimSpace(tool.ExecutionID) == "" {
				return agentschema.ToolResult{}, errors.New("Permission requires a durable tool execution ID")
			}
			pres := agentpermission.PermissionPresentation(req, decision)
			if pres.ToolDefinitionHash, err = agentschema.HashCanonical(tool.Definition); err != nil {
				return agentschema.ToolResult{}, fmt.Errorf("capture permission tool %q: %w", tool.Name, err)
			}
			res, err := agentinteraction.RequestInteraction(ctx, agentinteraction.InteractionRequest{
				ID: "permission-" + strings.TrimSpace(tool.ExecutionID), Kind: agentinteraction.InteractionPermission, Permission: &pres,
			})
			if err != nil {
				return agentschema.ToolResult{}, err
			}
			if res.Cancelled || res.Permission == agentinteraction.PermissionDeny {
				return agentschema.ToolResult{}, fmt.Errorf("%w: tool %q", agentschema.ErrPermissionDenied, tool.Name)
			}
			if res.Permission != agentinteraction.PermissionAllowOnce && res.Permission != agentinteraction.PermissionRemember {
				return agentschema.ToolResult{}, errors.New("Permission Interaction returned an invalid resolution")
			}
			return endpoint(ctx, arguments, options...)
		default:
			return agentschema.ToolResult{}, fmt.Errorf("Permission Policy returned unsupported decision %q", decision.Kind)
		}
	}, nil
}

type engineInteractionClient struct {
	policy        agentinteraction.InteractionPolicy
	emit          EventSink
	mu            sync.Mutex
	waiters       map[string]chan agentinteraction.InteractionResolution
	interrupted   chan struct{}
	interruptOnce sync.Once
}

func newEngineInteractionClient(policy agentinteraction.InteractionPolicy, emit EventSink) *engineInteractionClient {
	return &engineInteractionClient{policy: policy, emit: emit, waiters: make(map[string]chan agentinteraction.InteractionResolution), interrupted: make(chan struct{})}
}

func (c *engineInteractionClient) interrupt() {
	c.interruptOnce.Do(func() { close(c.interrupted) })
}

func (c *engineInteractionClient) Request(ctx context.Context, req agentinteraction.InteractionRequest) (agentinteraction.InteractionResolution, error) {
	if c == nil || c.policy == nil || c.emit == nil {
		return agentinteraction.InteractionResolution{}, agentschema.ErrCapabilityUnsupported
	}
	if err := c.policy.ValidateRequest(ctx, req); err != nil {
		return agentinteraction.InteractionResolution{}, err
	}
	c.mu.Lock()
	if _, dup := c.waiters[req.ID]; dup {
		c.mu.Unlock()
		return agentinteraction.InteractionResolution{}, fmt.Errorf("Interaction %q already has a waiter", req.ID)
	}
	waiter := make(chan agentinteraction.InteractionResolution, 1)
	c.waiters[req.ID] = waiter
	c.mu.Unlock()

	cleanup := func() {
		c.mu.Lock()
		delete(c.waiters, req.ID)
		c.mu.Unlock()
	}
	if err := c.emit(InteractionRequested{ID: req.ID, ToolCallID: agentexecution.CurrentToolExecutionID(ctx), Request: req}); err != nil {
		cleanup()
		return agentinteraction.InteractionResolution{}, err
	}
	agentasync.TouchIdleActivity(ctx)
	select {
	case res := <-waiter:
		return res, nil
	case <-c.interrupted:
		cleanup()
		return agentinteraction.InteractionResolution{}, agenttool.MarkToolControlError(context.Canceled)
	case <-ctx.Done():
		cleanup()
		return agentinteraction.InteractionResolution{}, ctx.Err()
	}
}

func (c *engineInteractionClient) deliver(id string, res agentinteraction.InteractionResolution) {
	c.mu.Lock()
	if w := c.waiters[id]; w != nil {
		delete(c.waiters, id)
		w <- res
	}
	c.mu.Unlock()
}
