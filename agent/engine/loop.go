package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentmiddleware "github.com/alfredxw/denova/agent/engine/middleware"
	agentasync "github.com/alfredxw/denova/agent/internal/async"
	agentretry "github.com/alfredxw/denova/agent/internal/retry"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentmodel "github.com/alfredxw/denova/agent/model"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
	agenttool "github.com/alfredxw/denova/agent/tool"
	agenttoolresult "github.com/alfredxw/denova/agent/tool/result"
)

const (
	defaultToolParallelism = 8
	maxToolParallelism     = 64
)

var (
	errMaxIterations  = errors.New("agent reached configured maximum iterations")
	errCancelTimeout  = errors.New("cancel timed out")
	errExecutionEnded = errors.New("execution already ended")
)

type loopConfig struct {
	Name             string
	Description      string
	Instruction      string
	Model            agentmodel.BaseChatModel
	ModelIdentity    agentschema.CapabilityIdentity
	Tools            []agenttool.ToolDefinition
	ResultProcessor  agenttoolresult.ToolResultProcessor
	Artifacts        agenttool.ToolArtifactStorage
	Middlewares      []agentmiddleware.Middleware
	Retry            *agentretry.RetryConfig
	ModelMaxAttempts int
	MaxIterations    int
	IdleTimeout      time.Duration
	ToolParallelism  int
	modelCallGate    modelCallGate
	permission       *permissionMiddleware
}

type preparedModelCall struct {
	ctx             context.Context
	call            *modelCall
	modelContext    *modelStepContext
	state           *agentmiddleware.RunState
	feedbackIndexes []int
}

type modelCallGate func(context.Context, *modelCall, *modelStepContext) (*preparedModelCall, error)

type loopInput struct {
	Messages             []*agentschema.Message
	EnableStreaming      bool
	stablePrefixMessages int
	activeUserMessage    *agentschema.Message
}

type toolBatchPhase string

const (
	toolBatchPrepared  toolBatchPhase = "prepared"
	toolBatchCompleted toolBatchPhase = "completed"
)

type toolExecutionPhase string

const (
	toolExecutionStarted  toolExecutionPhase = "started"
	toolExecutionProgress toolExecutionPhase = "progress"
	toolExecutionFinished toolExecutionPhase = "finished"
)

type toolExecutionEvent struct {
	Phase          toolExecutionPhase
	Index          int
	ExecutionID    string
	ProviderCallID string
	ParentCallID   string
	ToolName       string
	Arguments      json.RawMessage
	Definition     agenttool.ToolDefinitionSnapshot
	Delta          string
	Result         *agentschema.ToolResult
}

// loopObserver receives synchronous callbacks from modelToolLoop.
type loopObserver struct {
	mu                 sync.Mutex
	activity           func()
	onModelAttempt     func(ordinal int) error
	onTaskCompletions  func(completions []agentschema.TaskCompletion) error
	onContinuation     func(messages []*agentschema.Message) error
	onToolBatch        func(phase toolBatchPhase, messages []*agentschema.Message) error
	onToolExecution    func(event *toolExecutionEvent) error
	onAssistantDelta   func(ordinal int, delta string, thinking bool) error
	onToolInputStarted func(event agentevent.ToolInputStarted) error
	onToolInputDelta   func(event agentevent.ToolInputDelta) error
	onAssistantMessage func(msg *agentschema.Message, ordinal int, discarded bool) error
	onToolMessage      func(msg *agentschema.Message, executionID, providerCallID string) error
	onModelRetry       func(retry agentevent.ModelRetry) error
	onNestedEvent      func(event agentevent.NestedEvent) error
}

func (o *loopObserver) touch() {
	if o != nil && o.activity != nil {
		o.activity()
	}
}
func (o *loopObserver) toolExecution(ev *toolExecutionEvent) error {
	o.touch()
	if o == nil || o.onToolExecution == nil {
		return nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.onToolExecution(ev)
}
func (o *loopObserver) assistantDelta(n int, d string, thinking bool) error {
	o.touch()
	if o == nil || o.onAssistantDelta == nil || d == "" {
		return nil
	}
	return o.onAssistantDelta(n, d, thinking)
}
func (o *loopObserver) nestedEvent(ev agentevent.NestedEvent) error {
	o.touch()
	if o == nil || o.onNestedEvent == nil {
		return nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.onNestedEvent(ev)
}

type modelToolLoop struct {
	name             string
	description      string
	instruction      string
	model            agentmodel.BaseChatModel
	modelIdentity    agentschema.CapabilityIdentity
	tools            []agenttool.ToolDefinition
	middlewares      []agentmiddleware.Middleware
	resultProcessor  agenttoolresult.ToolResultProcessor
	artifacts        agenttool.ToolArtifactStorage
	retry            *agentretry.RetryConfig
	modelMaxAttempts int
	maxIterations    int
	idleTimeout      time.Duration
	toolParallelism  int
	modelCallGate    modelCallGate
	permission       *permissionMiddleware
}

func newModelToolLoop(ctx context.Context, config loopConfig) (*modelToolLoop, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if config.Model == nil {
		return nil, errors.New("new agent: model is required")
	}
	tools := append([]agenttool.ToolDefinition(nil), config.Tools...)
	if _, err := agenttool.NewRegistry(ctx, tools...); err != nil {
		return nil, fmt.Errorf("new agent: %w", err)
	}
	middlewares := append([]agentmiddleware.Middleware(nil), config.Middlewares...)
	for i, mw := range middlewares {
		if mw == nil {
			return nil, fmt.Errorf("new agent: nil middleware at index %d", i)
		}
	}
	if config.ResultProcessor != nil {
		if err := config.ResultProcessor.Identity().Validate("ToolResultProcessor"); err != nil {
			return nil, fmt.Errorf("new agent: %w", err)
		}
	}
	if config.Artifacts != nil {
		if err := config.Artifacts.Identity().Validate("ToolArtifactStorage"); err != nil {
			return nil, fmt.Errorf("new agent: %w", err)
		}
	}
	if config.ModelMaxAttempts < 0 || config.MaxIterations < 0 || config.IdleTimeout < 0 {
		return nil, errors.New("new agent: execution limits cannot be negative")
	}
	parallelism := config.ToolParallelism
	if parallelism < 1 {
		parallelism = defaultToolParallelism
	} else if parallelism > maxToolParallelism {
		parallelism = maxToolParallelism
	}
	return &modelToolLoop{
		name: config.Name, description: config.Description, instruction: config.Instruction,
		model: config.Model, modelIdentity: config.ModelIdentity, tools: tools, middlewares: middlewares,
		resultProcessor: config.ResultProcessor, artifacts: config.Artifacts, retry: config.Retry,
		modelMaxAttempts: max(1, config.ModelMaxAttempts), maxIterations: config.MaxIterations,
		idleTimeout: config.IdleTimeout, toolParallelism: parallelism,
		modelCallGate: config.modelCallGate, permission: config.permission,
	}, nil
}

func (agent *modelToolLoop) eventSource() agentevent.EventSource {
	if agent == nil || agent.name == "" {
		return agentevent.EventSource{}
	}
	return agentevent.EventSource{Name: agent.name, Path: []string{agent.name}}
}

func (agent *modelToolLoop) prepareModelRequest(ctx context.Context, messages []*agentschema.Message, stablePrefixMessages int, enableStreaming bool) (*agentmodel.ModelRequestSnapshot, error) {
	if agent == nil {
		return nil, errors.New("prepare model request: nil agent")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if stablePrefixMessages < 0 || stablePrefixMessages > len(messages) {
		return nil, errors.New("runner: stable prefix boundary is outside messages")
	}
	ctx, finish, err := agentexecution.BeginRootInvocation(ctx, agent.name)
	if err != nil {
		return nil, fmt.Errorf("start Agent invocation: %w", err)
	}
	defer func() { _ = finish() }()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx, runCtx, registry, err := agent.runBeforeAgent(ctx)
	if err != nil {
		return nil, err
	}
	state := &agentmiddleware.RunState{ToolInfos: registry.Schemas()}
	if runCtx.Instruction != "" {
		state.Messages = append(state.Messages, agentschema.SystemMessage(runCtx.Instruction))
		stablePrefixMessages++
	}
	state.Messages = append(state.Messages, agentschema.CloneMessages(messages)...)
	seed := agentschema.CloneMessages(state.Messages[:stablePrefixMessages])
	step, err := agent.prepareModelStep(ctx, state, &modelStepContext{
		ModelContext:     agentmiddleware.ModelContext{Tools: agentschema.CloneToolInfos(state.ToolInfos)},
		stablePrefixSeed: agentschema.CloneMessages(seed), instruction: runCtx.Instruction,
	}, enableStreaming)
	if err != nil {
		return nil, err
	}
	step.call.stablePrefixMessages = authenticatedStablePrefixMessages(step.call.Messages, seed)
	projected, err := projectToolArtifactPaths(step.ctx, agent.artifacts, step.call.Messages)
	if err != nil {
		return nil, err
	}
	call := *step.call
	call.Messages = projected
	return call.Snapshot(), nil
}

func (agent *modelToolLoop) runBeforeAgent(ctx context.Context) (context.Context, *agentmiddleware.RunContext, *agenttool.Registry, error) {
	runCtx := &agentmiddleware.RunContext{Instruction: agent.instruction, Tools: append([]agenttool.ToolDefinition(nil), agent.tools...)}
	var err error
	for _, mw := range agent.middlewares {
		if ctx, runCtx, err = mw.BeforeAgent(ctx, runCtx); err != nil {
			return ctx, nil, nil, fmt.Errorf("before agent middleware: %w", err)
		}
		if ctx == nil || runCtx == nil {
			return ctx, nil, nil, errors.New("before agent middleware returned nil context")
		}
	}
	ctx = agenttool.ContextWithDefinitionToolArtifactStorage(ctx, agent.artifacts)
	registry, err := agenttool.NewRegistry(ctx, runCtx.Tools...)
	if err != nil {
		return ctx, nil, nil, fmt.Errorf("prepare tool registry: %w", err)
	}
	return ctx, runCtx, registry, nil
}

func (agent *modelToolLoop) run(parent context.Context, input *loopInput, cancel *cancelControl, observer *loopObserver) (runErr error) {
	defer func() {
		if r := recover(); r != nil {
			runErr = agentasync.RecoveredPanic(r)
		}
		cancel.finish()
	}()
	if parent == nil {
		parent = context.Background()
	}
	ctx, stop := context.WithCancel(parent)
	defer stop()
	if observer == nil {
		observer = &loopObserver{}
	}
	if agent != nil && agent.idleTimeout > 0 {
		var touch, stopIdle func()
		ctx, touch, stopIdle = agentasync.StartIdleTimeout(ctx, agent.idleTimeout)
		defer stopIdle()
		observer.activity = touch
	}
	cancel.bind(stop)
	if agent == nil || input == nil {
		return errors.New("run agent: nil agent or input")
	}
	ctx, finish, err := agentexecution.BeginRootInvocation(ctx, agent.name)
	if err != nil {
		return fmt.Errorf("start Agent invocation: %w", err)
	}
	defer func() {
		if finishErr := finish(); finishErr != nil && runErr == nil {
			runErr = fmt.Errorf("finish Agent invocation: %w", finishErr)
		}
	}()
	if input.stablePrefixMessages < 0 || input.stablePrefixMessages > len(input.Messages) {
		return errors.New("run agent: stable prefix boundary is outside input messages")
	}
	if err := agent.contextError(ctx, cancel); err != nil {
		return err
	}
	ctx, runCtx, registry, err := agent.runBeforeAgent(ctx)
	if err != nil {
		return err
	}
	state := &agentmiddleware.RunState{ToolInfos: registry.Schemas()}
	stablePrefix := input.stablePrefixMessages
	if runCtx.Instruction != "" {
		state.Messages = append(state.Messages, agentschema.SystemMessage(runCtx.Instruction))
		stablePrefix++
	}
	state.Messages = append(state.Messages, agentschema.CloneMessages(input.Messages)...)
	stableSeed := agentschema.CloneMessages(state.Messages[:stablePrefix])
	activeUser := agentschema.CloneMessage(input.activeUserMessage)

	for iteration := 0; ; iteration++ {
		if err := agent.contextError(ctx, cancel); err != nil {
			return err
		}
		if reader := completionReaderFromContext(ctx); reader != nil {
			if comps := reader.PendingCompletions(); len(comps) > 0 {
				for _, c := range comps {
					state.Messages = append(state.Messages, c.Message.Clone())
				}
				observer.touch()
				if observer.onTaskCompletions != nil {
					if err := observer.onTaskCompletions(comps); err != nil {
						return err
					}
				}
			}
		}
		if agent.maxIterations > 0 && iteration >= agent.maxIterations {
			return errMaxIterations
		}
		step, err := agent.prepareModelStep(ctx, state, &modelStepContext{
			ModelContext:      agentmiddleware.ModelContext{Tools: agentschema.CloneToolInfos(state.ToolInfos), Iteration: iteration},
			stablePrefixSeed:  agentschema.CloneMessages(stableSeed),
			activeUserMessage: agentschema.CloneMessage(activeUser),
			instruction:       runCtx.Instruction,
		}, input.EnableStreaming)
		if err != nil {
			return err
		}
		ctx, state = step.ctx, step.state
		modelCtx, call := step.modelContext, step.call
		if agent.modelCallGate != nil {
			restart, gateErr := agent.applyModelCallGate(ctx, call, modelCtx, cancel)
			if gateErr != nil {
				return fmt.Errorf("agent model call gate: %w", gateErr)
			}
			if restart != nil {
				ctx, state, modelCtx, call = restart.ctx, restart.state, restart.modelContext, restart.call
				stableSeed = agentschema.CloneMessages(modelCtx.stablePrefixSeed)
			}
		}
		call.stablePrefixMessages = authenticatedStablePrefixMessages(call.Messages, stableSeed)
		reader := completionReaderFromContext(ctx)
		deferFinal := reader != nil && reader.HasCompletions()
		assistant, ordinal, accepted, nextCtx, err := agent.callModelWithRetry(ctx, call, modelCtx, registry, observer, cancel, deferFinal)
		ctx = nextCtx
		stableSeed = agentschema.CloneMessages(modelCtx.stablePrefixSeed)
		if err != nil {
			var cancelErr *cancelError
			if !errors.As(err, &cancelErr) {
				if cErr := agent.contextError(ctx, cancel); cErr != nil {
					err = cErr
				}
			}
			return err
		}
		if assistant == nil {
			return errors.New("model returned nil assistant message")
		}
		if assistant.Role == "" {
			assistant.Role = agentschema.Assistant
		}
		if assistant.Role != agentschema.Assistant {
			return fmt.Errorf("model returned role %q, want assistant", assistant.Role)
		}
		state.Messages = agentschema.CloneMessages(accepted)
		if deferFinal && len(assistant.ToolCalls) == 0 {
			if _, waitErr := waitForTrackedTaskCompletionsAtSafePoint(ctx, cancel, cancelAfterModel); waitErr != nil {
				return waitErr
			}
			continue
		}
		assistant.AgentMeta = &agentschema.AgentMessageMeta{ModelResponseOrdinal: ordinal}
		state.Messages = append(state.Messages, assistant.Clone())
		for _, mw := range agent.middlewares {
			if ctx, state, err = mw.AfterModelRewriteState(ctx, state, &modelCtx.ModelContext); err != nil {
				return fmt.Errorf("after model middleware: %w", err)
			}
			if ctx == nil || state == nil {
				return errors.New("after model middleware returned nil state or context")
			}
		}
		for i := len(state.Messages) - 1; i >= 0; i-- {
			if state.Messages[i] != nil && state.Messages[i].Role == agentschema.Assistant {
				assistant = state.Messages[i].Clone()
				break
			}
		}
		if err := agent.contextError(ctx, cancel); err != nil {
			return err
		}
		if len(assistant.ToolCalls) == 0 {
			var continued bool
			if ctx, continued, err = agent.continueAfterResponse(ctx, state, assistant, observer); err != nil {
				return err
			}
			if cancelErr := cancel.safePoint(cancelAfterModel); cancelErr != nil {
				return cancelErr
			}
			if continued {
				continue
			}
			if ready, waitErr := waitForTrackedTaskCompletionsAtSafePoint(ctx, cancel, cancelAfterModel); waitErr != nil {
				return waitErr
			} else if ready {
				continue
			}
			for _, mw := range agent.middlewares {
				if ctx, err = mw.AfterAgent(ctx, state); err != nil {
					return fmt.Errorf("after agent middleware: %w", err)
				}
				if ctx == nil {
					return errors.New("after agent middleware returned nil Go context")
				}
			}
			return nil
		}

		preparedCalls := agent.prepareToolCalls(ctx, registry, assistant.ToolCalls, ordinal)
		for i := range preparedCalls {
			assistant.ToolCalls[i] = preparedCalls[i].call
		}
		for i := len(state.Messages) - 1; i >= 0; i-- {
			if state.Messages[i] != nil && state.Messages[i].Role == agentschema.Assistant {
				state.Messages[i] = assistant.Clone()
				break
			}
		}
		if err := agent.publishToolBatchBoundary(toolBatchPrepared, []*agentschema.Message{assistant}, observer); err != nil {
			return err
		}
		var toolResults []toolExecutionResult
		if finishReason, class := agentmodel.ClassifyResponseFinishReason(assistant.ResponseMeta); class.Incomplete() {
			toolResults, err = agent.incompleteModelToolResults(preparedCalls, finishReason, observer)
		} else {
			toolResults, err = agent.executePreparedToolBatch(ctx, preparedCalls, observer, cancel)
		}
		for _, r := range toolResults {
			if r.message == nil {
				continue
			}
			state.Messages = append(state.Messages, r.message.Clone())
			observer.touch()
			if observer.onToolMessage != nil {
				if emitErr := observer.onToolMessage(r.message.Clone(), r.executionID, r.providerCallID); emitErr != nil && err == nil {
					err = emitErr
				}
			}
		}
		if err != nil {
			if cErr := agent.contextError(ctx, cancel); cErr != nil {
				err = cErr
			}
			return err
		}
		completedBatch := make([]*agentschema.Message, 1, len(toolResults)+1)
		completedBatch[0] = assistant.Clone()
		for _, r := range toolResults {
			if r.message != nil {
				completedBatch = append(completedBatch, r.message.Clone())
			}
		}
		if err := agent.publishToolBatchBoundary(toolBatchCompleted, completedBatch, observer); err != nil {
			return err
		}
		if cancelErr := cancel.safePoint(cancelAfterTools | cancelAfterModel); cancelErr != nil {
			return cancelErr
		}
		if err := agent.contextError(ctx, cancel); err != nil {
			return err
		}
	}
}

func (agent *modelToolLoop) continueAfterResponse(ctx context.Context, state *agentmiddleware.RunState, assistant *agentschema.Message, observer *loopObserver) (context.Context, bool, error) {
	var feedback []*agentschema.Message
	for _, mw := range agent.middlewares {
		nextCtx, frags, err := mw.BeforeAgentCompletion(ctx, state)
		if err != nil {
			return ctx, false, fmt.Errorf("before agent completion middleware: %w", err)
		}
		if nextCtx == nil {
			return ctx, false, errors.New("before agent completion middleware returned nil Go context")
		}
		ctx = nextCtx
		msgs, err := agentmodel.ModelFeedbackMessages(frags)
		if err != nil {
			return ctx, false, err
		}
		for _, m := range msgs {
			if m.Role != agentschema.User {
				return ctx, false, errors.New("agent completion feedback must use user role")
			}
			m.Extra = map[string]any{agentschema.ExtraKeyAgentContinuation: true}
		}
		feedback = append(feedback, msgs...)
	}
	if len(feedback) == 0 {
		return ctx, false, nil
	}
	state.Messages = append(state.Messages, feedback...)
	observer.touch()
	if observer.onContinuation != nil {
		if err := observer.onContinuation(append([]*agentschema.Message{assistant.Clone()}, agentschema.CloneMessages(feedback)...)); err != nil {
			return ctx, false, err
		}
	}
	return ctx, true, nil
}

func waitForTrackedTaskCompletionsAtSafePoint(ctx context.Context, cancel *cancelControl, point cancelMode) (bool, error) {
	reader := completionReaderFromContext(ctx)
	if reader == nil {
		return false, nil
	}
	ready, err := reader.WaitCompletions(ctx, cancel.requestedSignal())
	if !errors.Is(err, ErrTaskCompletionWaitInterrupted) {
		return ready, err
	}
	if cancelErr := cancel.safePoint(point); cancelErr != nil {
		return false, cancelErr
	}
	return reader.WaitCompletions(ctx, nil)
}

func (agent *modelToolLoop) publishToolBatchBoundary(phase toolBatchPhase, messages []*agentschema.Message, observer *loopObserver) error {
	if observer == nil || observer.onToolBatch == nil {
		return nil
	}
	switch phase {
	case toolBatchPrepared:
		if len(messages) != 1 {
			return errors.New("prepared canonical tool batch requires one assistant message")
		}
		if _, err := agentcanonical.ValidateCanonicalToolCallMessage(messages[0]); err != nil {
			return err
		}
	case toolBatchCompleted:
		if err := agentcanonical.ValidateContextCommitMessages(messages); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unsupported canonical tool batch phase %q", phase)
	}
	observer.touch()
	return observer.onToolBatch(phase, agentschema.CloneMessages(messages))
}

func (agent *modelToolLoop) contextError(ctx context.Context, cancel *cancelControl) error {
	if ctx == nil || ctx.Err() == nil {
		return nil
	}
	if cancelErr := cancel.immediateError(); cancelErr != nil {
		return cancelErr
	}
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	return ctx.Err()
}

// --- Cancellation & early completion control ---

type cancelMode int

const (
	cancelImmediately cancelMode = 0
	cancelAfterModel  cancelMode = 1 << iota
	cancelAfterTools
	cancelModel
)

type cancelInfo struct {
	Mode      cancelMode
	Escalated bool
	Timeout   bool
}

type cancelError struct{ Info *cancelInfo }

func (e *cancelError) Error() string {
	if e == nil || e.Info == nil {
		return "agent canceled"
	}
	return fmt.Sprintf("agent canceled: mode=%v, escalated=%v", e.Info.Mode, e.Info.Escalated)
}

type cancelControl struct {
	mu            sync.Mutex
	requested     bool
	immediate     bool
	mode          cancelMode
	escalated     bool
	timedOut      bool
	cancel        context.CancelFunc
	modelCancel   context.CancelFunc
	timer         *time.Timer
	terminal      bool
	handled       bool
	result        error
	done          chan struct{}
	requestedDone chan struct{}
	requestedOnce sync.Once
}

func newLoopCancellation() *cancelControl {
	return &cancelControl{done: make(chan struct{}), requestedDone: make(chan struct{})}
}

func (c *cancelControl) wait() error {
	<-c.done
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.result
}

func (c *cancelControl) request(mode cancelMode, timeout time.Duration) bool {
	c.mu.Lock()
	if c.terminal || c.handled {
		c.mu.Unlock()
		return false
	}
	c.requested = true
	if mode == cancelImmediately {
		c.immediate = true
		if c.timer != nil {
			c.timer.Stop()
			c.timer = nil
		}
	} else {
		c.mode |= mode
	}
	cancel, modelCancel := c.cancel, c.modelCancel
	stopModel, shouldCancel := c.mode&cancelModel != 0, c.immediate
	if timeout > 0 && !c.immediate {
		if c.timer != nil {
			c.timer.Stop()
		}
		c.timer = time.AfterFunc(timeout, func() {
			defer func() { _ = recover() }()
			c.mu.Lock()
			if c.terminal || c.handled || !c.requested {
				c.mu.Unlock()
				return
			}
			c.immediate, c.escalated, c.timedOut = true, true, true
			fn := c.cancel
			c.mu.Unlock()
			if fn != nil {
				fn()
			}
		})
	}
	c.mu.Unlock()
	c.requestedOnce.Do(func() { close(c.requestedDone) })
	if shouldCancel && cancel != nil {
		cancel()
	}
	if stopModel && modelCancel != nil {
		modelCancel()
	}
	return true
}

func (c *cancelControl) bindModel(fn context.CancelFunc) context.CancelFunc {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	prev := c.modelCancel
	c.modelCancel = fn
	stop := c.requested && c.mode&cancelModel != 0
	c.mu.Unlock()
	if stop && fn != nil {
		fn()
	}
	return prev
}

func (c *cancelControl) pending(point cancelMode) bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.requested && !c.immediate && !c.terminal && !c.handled && c.mode&point != 0
}

func (c *cancelControl) requestedSignal() <-chan struct{} {
	if c == nil {
		return nil
	}
	return c.requestedDone
}

func (c *cancelControl) bind(fn context.CancelFunc) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.cancel = fn
	shouldCancel := c.requested && c.immediate && !c.terminal
	c.mu.Unlock()
	if shouldCancel {
		fn()
	}
}

func (c *cancelControl) safePoint(point cancelMode) *cancelError {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.requested || c.terminal || c.handled || (!c.immediate && c.mode&point == 0) {
		return nil
	}
	return c.markHandledLocked()
}

func (c *cancelControl) immediateError() *cancelError {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.requested || !c.immediate || c.terminal || c.handled {
		return nil
	}
	return c.markHandledLocked()
}

func (c *cancelControl) markHandledLocked() *cancelError {
	c.handled, c.terminal = true, true
	if c.timer != nil {
		c.timer.Stop()
	}
	if c.timedOut {
		c.result = errCancelTimeout
	}
	close(c.done)
	mode := c.mode
	if !c.escalated && c.immediate {
		mode = cancelImmediately
	}
	return &cancelError{Info: &cancelInfo{Mode: mode, Escalated: c.escalated, Timeout: c.timedOut}}
}

func (c *cancelControl) finish() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.terminal {
		return
	}
	c.terminal = true
	if c.timer != nil {
		c.timer.Stop()
	}
	c.result = errExecutionEnded
	close(c.done)
}

type runCompletionControl struct {
	mu        sync.RWMutex
	requested bool
	cancel    *cancelControl
}

func (c *runCompletionControl) requestCompletion() bool {
	c.mu.Lock()
	c.requested = true
	ctrl := c.cancel
	c.mu.Unlock()
	if ctrl == nil {
		return false
	}
	return ctrl.request(cancelAfterTools, 0)
}

func (c *runCompletionControl) requestedCompletion() bool {
	if c == nil {
		return false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.requested
}
