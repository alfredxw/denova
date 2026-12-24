package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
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

var errMaxIterations = errors.New("agent reached configured maximum iterations")

type loopConfig struct {
	Name, Description, Instruction string
	Model                          agentmodel.BaseChatModel
	ModelIdentity                  agentschema.CapabilityIdentity
	Tools                          []agenttool.ToolDefinition
	ResultProcessor                agenttoolresult.ToolResultProcessor
	Artifacts                      agenttool.ToolArtifactStorage
	Middlewares                    []agentmiddleware.Middleware
	Retry                          *agentretry.RetryConfig
	ModelMaxAttempts               int
	MaxIterations                  int
	IdleTimeout                    time.Duration
	ToolParallelism                int
	modelCallGate                  modelCallGate
	permission                     *permissionChecker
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

type (
	toolBatchPhase     string
	toolExecutionPhase string
)

const (
	toolBatchPrepared     toolBatchPhase     = "prepared"
	toolBatchCompleted    toolBatchPhase     = "completed"
	toolExecutionStarted  toolExecutionPhase = "started"
	toolExecutionProgress toolExecutionPhase = "progress"
	toolExecutionFinished toolExecutionPhase = "finished"
)

type toolExecutionEvent struct {
	Phase                                     toolExecutionPhase
	Index                                     int
	ExecutionID, ProviderCallID, ParentCallID string
	ToolName, Delta                           string
	Arguments                                 json.RawMessage
	Definition                                agenttool.ToolDefinitionSnapshot
	Result                                    *agentschema.ToolResult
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
	onLiveEvent        func(payload agentevent.EventPayload) error
	onAssistantMessage func(msg *agentschema.Message, ordinal int, discarded bool) error
	onToolMessage      func(msg *agentschema.Message, executionID, providerCallID string) error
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

func (o *loopObserver) liveEvent(payload agentevent.EventPayload) error {
	o.touch()
	if o == nil || o.onLiveEvent == nil {
		return nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.onLiveEvent(payload)
}

type modelToolLoop struct{ loopConfig }

func newModelToolLoop(ctx context.Context, cfg loopConfig) (*modelToolLoop, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if cfg.Model == nil {
		return nil, errors.New("new agent: model is required")
	}
	cfg.Tools = append([]agenttool.ToolDefinition(nil), cfg.Tools...)
	if _, err := agenttool.NewRegistry(ctx, cfg.Tools...); err != nil {
		return nil, fmt.Errorf("new agent: %w", err)
	}
	cfg.Middlewares = append([]agentmiddleware.Middleware(nil), cfg.Middlewares...)
	for i, mw := range cfg.Middlewares {
		if mw == nil {
			return nil, fmt.Errorf("new agent: nil middleware at index %d", i)
		}
	}
	if cfg.ResultProcessor != nil {
		if err := cfg.ResultProcessor.Identity().Validate("ToolResultProcessor"); err != nil {
			return nil, fmt.Errorf("new agent: %w", err)
		}
	}
	if cfg.Artifacts != nil {
		if err := cfg.Artifacts.Identity().Validate("ToolArtifactStorage"); err != nil {
			return nil, fmt.Errorf("new agent: %w", err)
		}
	}
	if cfg.ModelMaxAttempts < 0 || cfg.MaxIterations < 0 || cfg.IdleTimeout < 0 {
		return nil, errors.New("new agent: execution limits cannot be negative")
	}
	cfg.ModelMaxAttempts = max(1, cfg.ModelMaxAttempts)
	if cfg.ToolParallelism < 1 {
		cfg.ToolParallelism = defaultToolParallelism
	} else {
		cfg.ToolParallelism = min(cfg.ToolParallelism, maxToolParallelism)
	}
	return &modelToolLoop{loopConfig: cfg}, nil
}

func (agent *modelToolLoop) eventSource() agentevent.EventSource {
	if agent == nil || agent.Name == "" {
		return agentevent.EventSource{}
	}
	return agentevent.EventSource{Name: agent.Name, Path: []string{agent.Name}}
}

func (agent *modelToolLoop) initRunState(ctx context.Context, messages []*agentschema.Message, stablePrefix int) (context.Context, *agentmiddleware.RunContext, *agenttool.Registry, *agentmiddleware.RunState, []*agentschema.Message, error) {
	if stablePrefix < 0 || stablePrefix > len(messages) {
		return ctx, nil, nil, nil, nil, errors.New("stable prefix boundary is outside messages")
	}
	if err := contextError(ctx); err != nil {
		return ctx, nil, nil, nil, nil, err
	}
	runCtx := &agentmiddleware.RunContext{Instruction: agent.Instruction, Tools: append([]agenttool.ToolDefinition(nil), agent.Tools...)}
	var err error
	for _, mw := range agent.Middlewares {
		if ctx, runCtx, err = mw.BeforeAgent(ctx, runCtx); err != nil {
			return ctx, nil, nil, nil, nil, fmt.Errorf("before agent middleware: %w", err)
		}
		if ctx == nil || runCtx == nil {
			return ctx, nil, nil, nil, nil, errors.New("before agent middleware returned nil context")
		}
	}
	ctx = agenttool.ContextWithDefinitionToolArtifactStorage(ctx, agent.Artifacts)
	registry, err := agenttool.NewRegistry(ctx, runCtx.Tools...)
	if err != nil {
		return ctx, nil, nil, nil, nil, fmt.Errorf("prepare tool registry: %w", err)
	}
	state := &agentmiddleware.RunState{ToolInfos: registry.Schemas()}
	state.Messages, stablePrefix = prependInstruction(runCtx.Instruction, agentschema.CloneMessages(messages), stablePrefix)
	return ctx, runCtx, registry, state, agentschema.CloneMessages(state.Messages[:stablePrefix]), nil
}

func (agent *modelToolLoop) prepareModelRequest(ctx context.Context, messages []*agentschema.Message, stablePrefix int, enableStreaming bool) (*agentmodel.ModelRequestSnapshot, error) {
	if agent == nil {
		return nil, errors.New("prepare model request: nil agent")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, finish, err := agentexecution.BeginRootInvocation(ctx, agent.Name)
	if err != nil {
		return nil, fmt.Errorf("start Agent invocation: %w", err)
	}
	defer func() { _ = finish() }()
	ctx, runCtx, _, state, seed, err := agent.initRunState(ctx, messages, stablePrefix)
	if err != nil {
		return nil, err
	}
	step, err := agent.prepareModelStep(ctx, state, &modelStepContext{
		ModelContext:     agentmiddleware.ModelContext{Tools: agentschema.CloneToolInfos(state.ToolInfos)},
		stablePrefixSeed: agentschema.CloneMessages(seed), instruction: runCtx.Instruction,
	}, enableStreaming)
	if err != nil {
		return nil, err
	}
	step.call.stablePrefixMessages = authenticatedStablePrefixMessages(step.call.Messages, seed)
	projected, err := projectToolArtifactPaths(step.ctx, agent.Artifacts, step.call.Messages)
	if err != nil {
		return nil, err
	}
	call := *step.call
	call.Messages = projected
	return call.Snapshot(), nil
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
	if agent != nil && agent.IdleTimeout > 0 {
		var touch, stopIdle func()
		ctx, touch, stopIdle = agentasync.StartIdleTimeout(ctx, agent.IdleTimeout)
		defer stopIdle()
		observer.activity = touch
	}
	if agent == nil || input == nil {
		return errors.New("run agent: nil agent or input")
	}
	ctx, finish, err := agentexecution.BeginRootInvocation(ctx, agent.Name)
	if err != nil {
		return fmt.Errorf("start Agent invocation: %w", err)
	}
	defer func() {
		if finishErr := finish(); finishErr != nil && runErr == nil {
			runErr = fmt.Errorf("finish Agent invocation: %w", finishErr)
		}
	}()
	ctx, runCtx, registry, state, stableSeed, err := agent.initRunState(ctx, input.Messages, input.stablePrefixMessages)
	if err != nil {
		return err
	}
	activeUser := agentschema.CloneMessage(input.activeUserMessage)

	for iteration := 0; ; iteration++ {
		if err := contextError(ctx); err != nil {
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
		if agent.MaxIterations > 0 && iteration >= agent.MaxIterations {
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
		ctx, stableSeed = nextCtx, agentschema.CloneMessages(modelCtx.stablePrefixSeed)
		if err != nil {
			var cancelErr *cancelError
			if !errors.As(err, &cancelErr) {
				if cErr := contextError(ctx); cErr != nil {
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
		for _, mw := range agent.Middlewares {
			if ctx, state, err = mw.AfterModelRewriteState(ctx, state, &modelCtx.ModelContext); err != nil {
				return fmt.Errorf("after model middleware: %w", err)
			}
			if ctx == nil || state == nil {
				return errors.New("after model middleware returned nil state or context")
			}
		}
		if idx := lastAssistantIndex(state.Messages); idx >= 0 {
			assistant = state.Messages[idx].Clone()
		}
		if err := contextError(ctx); err != nil {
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
			for _, mw := range agent.Middlewares {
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
		if idx := lastAssistantIndex(state.Messages); idx >= 0 {
			state.Messages[idx] = assistant.Clone()
		}
		if err := agent.publishToolBatchBoundary(toolBatchPrepared, []*agentschema.Message{assistant}, observer); err != nil {
			return err
		}
		var toolResults []toolExecutionResult
		if finishReason, class := agentmodel.ClassifyResponseFinishReason(assistant.ResponseMeta); class.Incomplete() {
			if finishReason = strings.TrimSpace(finishReason); finishReason == "" {
				finishReason = "incomplete"
			}
			toolResults = make([]toolExecutionResult, len(preparedCalls))
			err = agent.finishSyntheticTools(preparedCalls, toolResults, observer, agentschema.ToolSyntheticModelIncomplete, false, func(preparedToolCall) string {
				return fmt.Sprintf("tool call was not executed because the model response ended with finish_reason %q; arguments may be incomplete", finishReason)
			})
		} else {
			toolResults, err = agent.executePreparedToolBatch(ctx, preparedCalls, observer, cancel)
		}
		completedBatch := make([]*agentschema.Message, 1, len(toolResults)+1)
		completedBatch[0] = assistant.Clone()
		for _, r := range toolResults {
			if r.message == nil {
				continue
			}
			state.Messages = append(state.Messages, r.message.Clone())
			completedBatch = append(completedBatch, r.message.Clone())
			observer.touch()
			if observer.onToolMessage != nil {
				if emitErr := observer.onToolMessage(r.message.Clone(), r.executionID, r.providerCallID); emitErr != nil && err == nil {
					err = emitErr
				}
			}
		}
		if err != nil {
			if cErr := contextError(ctx); cErr != nil {
				err = cErr
			}
			return err
		}
		if err := agent.publishToolBatchBoundary(toolBatchCompleted, completedBatch, observer); err != nil {
			return err
		}
		if cancelErr := cancel.safePoint(cancelAfterTools | cancelAfterModel); cancelErr != nil {
			return cancelErr
		}
		if err := contextError(ctx); err != nil {
			return err
		}
	}
}

func lastAssistantIndex(messages []*agentschema.Message) int {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i] != nil && messages[i].Role == agentschema.Assistant {
			return i
		}
	}
	return -1
}

func (agent *modelToolLoop) continueAfterResponse(ctx context.Context, state *agentmiddleware.RunState, assistant *agentschema.Message, observer *loopObserver) (context.Context, bool, error) {
	var feedback []*agentschema.Message
	for _, mw := range agent.Middlewares {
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

func contextError(ctx context.Context) error {
	if ctx == nil || ctx.Err() == nil {
		return nil
	}
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	return ctx.Err()
}

// --- Safe-point cancellation control ---

type cancelMode int

const (
	cancelAfterModel cancelMode = 1 << iota
	cancelAfterTools
	cancelModel
)

type cancelError struct{ mode cancelMode }

func (e *cancelError) Error() string { return fmt.Sprintf("agent canceled: mode=%v", e.mode) }

type cancelControl struct {
	mu            sync.Mutex
	mode          cancelMode
	modelCancel   context.CancelFunc
	terminal      bool
	requestedDone chan struct{}
	requestedOnce sync.Once
}

func newLoopCancellation() *cancelControl {
	return &cancelControl{requestedDone: make(chan struct{})}
}

func (c *cancelControl) request(mode cancelMode) bool {
	if c == nil || mode == 0 {
		return false
	}
	c.mu.Lock()
	if c.terminal {
		c.mu.Unlock()
		return false
	}
	c.mode |= mode
	modelCancel, stopModel := c.modelCancel, c.mode&cancelModel != 0
	c.mu.Unlock()
	c.requestedOnce.Do(func() { close(c.requestedDone) })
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
	stop := !c.terminal && c.mode&cancelModel != 0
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
	return !c.terminal && c.mode&point != 0
}

func (c *cancelControl) requestedSignal() <-chan struct{} {
	if c == nil {
		return nil
	}
	return c.requestedDone
}

func (c *cancelControl) safePoint(point cancelMode) *cancelError {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.terminal || c.mode&point == 0 {
		return nil
	}
	c.terminal = true
	return &cancelError{mode: c.mode}
}

func (c *cancelControl) finish() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.terminal = true
	c.mu.Unlock()
}
