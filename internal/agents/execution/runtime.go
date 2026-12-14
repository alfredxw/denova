// Package execution adapts Denova product cycles to the public Agent lifecycle.
package execution

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"

	"denova/config"
	agentchat "denova/internal/agents/chat"
	agentdelegation "denova/internal/agents/delegation"
	agentlifecycle "denova/internal/agents/lifecycle"
	agentrun "denova/internal/agents/run"
	agenttool "denova/internal/agents/tool"
	agenttoolruntime "denova/internal/agents/toolruntime"
	"denova/internal/book"

	"github.com/alfredxw/denova/agent"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
)

var (
	ErrUnavailable                  = errors.New("Agent execution runtime is unavailable")
	ErrRuntimeProjectionUnavailable = errors.New("agent runtime projection is unavailable")
	ErrCyclePreparationUnavailable  = errors.New("Agent execution cycle preparation dependency is unavailable")
	ErrProfileInvalid               = errors.New("agent execution profile is invalid")
	ErrProfileNotFound              = errors.New("agent execution profile is not registered")
	ErrRecoveryActionChanged        = errors.New("Agent runtime recovery action changed")

	turnToCommand = map[agentlifecycle.TurnKind]CommandKind{
		agentlifecycle.TurnStart: commandStartTurn, agentlifecycle.TurnSteer: CommandSteer,
		agentlifecycle.TurnFollowUp: CommandFollowUp, agentlifecycle.TurnNext: CommandNextTurn,
	}
	commandToTurn = map[CommandKind]agentlifecycle.TurnKind{
		CommandSteer: agentlifecycle.TurnSteer, CommandFollowUp: agentlifecycle.TurnFollowUp, CommandNextTurn: agentlifecycle.TurnNext,
	}
)

type (
	ProfileID   string
	CommandKind string
)

const (
	ProfileWriting      ProfileID   = "writing"
	ProfileAgentChat    ProfileID   = "agent_chat"
	ProfileGame         ProfileID   = "game"
	ProfileImage        ProfileID   = "image"
	commandStartTurn    CommandKind = "start_turn"
	CommandSteer        CommandKind = "steer"
	CommandFollowUp     CommandKind = "follow_up"
	CommandNextTurn     CommandKind = "next_turn"
	CommandSteerQueued  CommandKind = "steer_queued"
	CommandCancelQueued CommandKind = "cancel_queued"
	CommandAbort        CommandKind = "abort"
	CommandSuspend      CommandKind = "suspend"
)

type (
	Profile            interface{ ID() ProfileID }
	QueuedCycleProfile interface {
		Profile
		PrepareCycle(context.Context, CycleRestoreRequest) (Cycle, error)
	}
	canonicalInputProfile interface {
		CanonicalInput(context.Context, CanonicalInputRequest) (agentcanonical.CanonicalAdapter, error)
	}
	Option                func(*runtimeOptions) error
	CanonicalInputRequest struct {
		Session   agentsession.Key
		Identity  agentschema.CapabilityIdentity
		Binding   agentrun.RuntimeBinding
		Kind      CommandKind
		CommandID agentrun.CommandID
		RunID     agentrun.OperationID
		Cycle     int
		Request   agentchat.ChatRequest
		Options   agentrun.Options
		Input     agent.Input
	}
	CommandRequest struct {
		Kind                          CommandKind
		CommandID, Reason             string
		OperationID, AfterOperationID agentrun.OperationID
		TargetCommandID               agentrun.CommandID
		Request                       agentchat.ChatRequest
		Options                       agentrun.Options
		Emit                          func(agentrun.Event)
	}
	Cycle struct {
		Definition   agent.Definition
		Conversation agentchat.Conversation
		BookService  *book.Service
		Request      agentchat.ChatRequest
		Options      agentrun.Options
		Successor    func(context.Context, agentrun.OperationID, agentrun.Outcome) error
	}
	CycleRestoreRequest struct {
		Binding                       agentrun.RuntimeBinding
		Kind                          CommandKind
		CommandID                     agentrun.CommandID
		OperationID, AfterOperationID agentrun.OperationID
		Request                       agentchat.ChatRequest
		Options                       agentrun.Options
		Deferred                      bool
		Emit                          func(agentrun.Event)
	}
	StartRequest struct {
		Cycle Cycle
		Emit  func(agentrun.Event)
	}
	Operation struct {
		runtime *Runtime
		handle  *runHandle
		receipt agentrun.CommandReceipt
	}
	PermissionRuleStore struct {
		Load    func(context.Context) ([]config.AgentApprovalRule, error)
		Persist func(context.Context, config.AgentApprovalRule) error
	}
	runtimeOptions struct {
		profiles            map[ProfileID]Profile
		toolMutationApplier agenttoolruntime.ToolMutationApplier
		permissionRuleStore PermissionRuleStore
		childDefinitions    ChildDefinitionResolverFunc
		sessionStore        agentsession.Store
	}
	// Runtime adapts Denova product cycles to the public Agent -> Session -> Run lifecycle.
	Runtime struct {
		lifecycle           context.Context
		cancel              context.CancelFunc
		agent               *agent.Agent
		profiles            map[ProfileID]Profile
		effects             agenttoolruntime.ToolMutationApplier
		permissionRuleStore PermissionRuleStore
		childDefinitions    ChildDefinitionResolverFunc
		inputMu             sync.Mutex
		mu                  sync.RWMutex
		registrations       map[string]*cycleRegistration
		cycles              map[string]map[int]*cycleRegistration
		runs                map[string]*runHandle
		successors          map[string]*runHandle
	}
	runtimeSource    struct{ rt *Runtime }
	recordedMutation struct {
		id  string
		mut agenttool.Mutation
	}
	cycleRegistration struct {
		mu               sync.RWMutex
		cycle            *Cycle
		request          agentchat.ChatRequest
		options          agentrun.Options
		commandKind      CommandKind
		emit             func(agentrun.Event)
		projector        *agentchat.PublicEventProjector
		mutations        []recordedMutation
		verificationDone bool
		trace            *runTrace
		pendingRunID     string
		pendingStart     *agentevent.RunStarted
	}
	runHandle struct {
		session                *agent.Session
		run                    *agent.Run
		registration           *cycleRegistration
		trace                  *runTrace
		done                   chan struct{}
		completedRegistrations []*cycleRegistration
		progressMu             sync.Mutex
		processedCursor        agentevent.Cursor
		progressChanged        chan struct{}
	}
)

func (r *Operation) Receipt() agentrun.CommandReceipt {
	if r == nil {
		return agentrun.CommandReceipt{}
	}
	return r.receipt
}
func (r *Operation) Wait(ctx context.Context) agentrun.Outcome {
	if r == nil || r.runtime == nil || r.handle == nil {
		return failOutcome(ErrUnavailable)
	}
	return r.runtime.wait(ctx, r.handle)
}
func optCheck(bad bool, msg string, apply func(*runtimeOptions)) Option {
	return func(o *runtimeOptions) error {
		if bad {
			return errors.New(msg)
		}
		apply(o)
		return nil
	}
}
func WithSessionStore(s agentsession.Store) Option {
	return optCheck(s == nil, "Agent execution Session Store is nil", func(o *runtimeOptions) { o.sessionStore = s })
}
func WithChildDefinitionResolver(r ChildDefinitionResolverFunc) Option {
	return optCheck(r == nil, "delegated Agent Definition resolver is nil", func(o *runtimeOptions) { o.childDefinitions = r })
}
func WithPermissionRuleStore(s PermissionRuleStore) Option {
	return optCheck(s.Load == nil || s.Persist == nil, "agent execution Permission rule store requires load and persist", func(o *runtimeOptions) { o.permissionRuleStore = s })
}
func WithToolMutationApplier(a agenttoolruntime.ToolMutationApplier) Option {
	return optCheck(a == nil, "agent execution Tool mutation applier is nil", func(o *runtimeOptions) { o.toolMutationApplier = a })
}
func WithProfiles(profiles ...Profile) Option {
	return func(o *runtimeOptions) error {
		out := make(map[ProfileID]Profile, len(profiles))
		for i, p := range profiles {
			if p == nil {
				return fmt.Errorf("%w: profile at index %d is nil", ErrProfileInvalid, i)
			}
			id := ProfileID(strings.TrimSpace(string(p.ID())))
			if id != ProfileWriting && id != ProfileAgentChat && id != ProfileGame && id != ProfileImage {
				return fmt.Errorf("%w: unsupported profile id %q", ErrProfileInvalid, id)
			}
			if out[id] != nil {
				return fmt.Errorf("%w: duplicate profile %q", ErrProfileInvalid, id)
			}
			if _, ok := p.(QueuedCycleProfile); !ok {
				return fmt.Errorf("%w: profile %q cannot prepare a cycle", ErrProfileInvalid, id)
			}
			if _, ok := p.(canonicalInputProfile); !ok {
				return fmt.Errorf("%w: profile %q has no provider-free canonical input boundary", ErrProfileInvalid, id)
			}
			out[id] = p
		}
		o.profiles = out
		return nil
	}
}
func (s runtimeSource) ResolveDefinition(ctx context.Context, req agentlifecycle.DefinitionRequest) (agent.Definition, error) {
	return s.rt.resolveDefinition(ctx, req)
}
func (s runtimeSource) ResolveCanonicalInput(ctx context.Context, req agentlifecycle.DefinitionRequest) (agentcanonical.CanonicalAdapter, error) {
	return s.rt.resolveCanonicalInput(ctx, req)
}

func NewAgentRuntime(ctx context.Context, dataDir string, options ...Option) (*Runtime, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, errors.New("Agent runtime data directory is required")
	}
	var resolved runtimeOptions
	for i, apply := range options {
		if apply == nil {
			return nil, fmt.Errorf("Agent runtime option %d is nil", i)
		}
		if err := apply(&resolved); err != nil {
			return nil, err
		}
	}
	if resolved.toolMutationApplier == nil {
		return nil, errors.New("Agent runtime requires a Tool mutation applier")
	}
	if resolved.sessionStore == nil {
		resolved.sessionStore = agentsession.Memory()
	}
	lifecycle, cancel := context.WithCancel(cmp.Or(ctx, context.Background()))
	rt := &Runtime{
		lifecycle: lifecycle, cancel: cancel, profiles: resolved.profiles, effects: resolved.toolMutationApplier,
		permissionRuleStore: resolved.permissionRuleStore, childDefinitions: resolved.childDefinitions,
		registrations: map[string]*cycleRegistration{}, cycles: map[string]map[int]*cycleRegistration{},
		runs: map[string]*runHandle{}, successors: map[string]*runHandle{},
	}
	if source, err := agentlifecycle.NewSource(runtimeSource{rt}); err != nil {
		cancel()
		return nil, err
	} else if rt.agent, err = agentlifecycle.New(lifecycle, source, agentlifecycle.Config{Store: resolved.sessionStore, CacheKeyGenerator: denovaProviderCacheKey}); err != nil {
		cancel()
		return nil, err
	}
	return rt, nil
}
func NewEphemeralRuntime() *Runtime {
	rt, err := NewAgentRuntime(context.Background(), "ephemeral", WithToolMutationApplier(func(context.Context, agenttoolruntime.CommittedToolMutation) error { return nil }))
	if err != nil {
		panic(err)
	}
	return rt
}
func (rt *Runtime) ready() bool { return rt != nil && rt.agent != nil }
func (rt *Runtime) Close(ctx context.Context) error {
	if rt == nil {
		return nil
	}
	if rt.cancel != nil {
		rt.cancel()
	}
	if rt.agent != nil {
		return rt.agent.Close(ctx)
	}
	return nil
}
func (rt *Runtime) Run(ctx context.Context, request StartRequest) agentrun.Outcome {
	accepted, err := rt.Start(ctx, request)
	if err != nil {
		if request.Emit != nil {
			request.Emit(agentrun.Event{Type: "error", Data: map[string]string{"message": err.Error()}})
		}
		return failOutcome(err)
	}
	return accepted.Wait(ctx)
}
func newBoundRegistration(cycle *Cycle, kind CommandKind, emit func(agentrun.Event)) *cycleRegistration {
	reg := &cycleRegistration{cycle: cycle, request: cycle.Request, options: cycle.Options, emit: emit, commandKind: kind}
	if cycle.Conversation != nil {
		reg.projector = agentchat.NewPublicEventProjector(cycle.Conversation, cycle.Request, cycle.Options, emit)
	}
	return reg
}
func (rt *Runtime) Start(ctx context.Context, request StartRequest) (_ *Operation, err error) {
	cycle, commandID, key, sess, input, err := rt.prepareTurnStart(ctx, request.Cycle, true)
	if err != nil {
		return nil, err
	}
	reg := newBoundRegistration(&cycle, commandStartTurn, request.Emit)
	rt.inputMu.Lock()
	defer rt.inputMu.Unlock()
	registered := rt.putRegistration(key, commandID, reg, false)
	publicRun, err := sess.Run(ctx, input)
	if err != nil {
		rt.forgetRegistration(key, commandID, reg)
		return nil, err
	}
	return &Operation{rt, rt.trackRun(sess, publicRun, registered, ""), mapCommandReceipt(publicRun.Receipt())}, nil
}
func (rt *Runtime) Inspect(ctx context.Context, cycle Cycle) (agent.Inspection, error) {
	ctx = cmp.Or(ctx, context.Background())
	cycle, _, key, sess, input, err := rt.prepareTurnStart(ctx, cycle, false)
	if err != nil {
		return agent.Inspection{}, err
	}
	canonical, err := agentsession.CanonicalKey(key)
	if err != nil {
		return agent.Inspection{}, err
	}
	reg := &cycleRegistration{cycle: &cycle, request: cycle.Request, options: cycle.Options, commandKind: commandStartTurn}
	return sess.Inspect(context.WithValue(ctx, inspectionRegContextKey{}, inspectionReg{canonical, reg}), input)
}
func (rt *Runtime) SubmitCommand(ctx context.Context, spec CommandRequest) (receipt agentrun.CommandReceipt, err error) {
	if !rt.ready() {
		return receipt, ErrUnavailable
	}
	commandID := strings.TrimSpace(spec.CommandID)
	if err = agentrun.ValidateCommandID(commandID); err != nil {
		return receipt, err
	}
	spec.Options, spec.Request.CommandID = spec.Options.Normalize(spec.Options.Workspace), commandID
	spec.Request = agentchat.CaptureChatRequestCallerInput(spec.Request)
	sess, _, err := rt.openSession(ctx, spec.Options)
	if err != nil {
		return receipt, err
	}
	key := sess.Key()
	attached, found, err := sess.AttachRun(ctx, firstNonEmpty(string(spec.OperationID), string(spec.AfterOperationID)))
	if err != nil || !found {
		return receipt, cmp.Or(err, agentschema.ErrNoActiveRun)
	}
	switch spec.Kind {
	case CommandSuspend:
		s, err := rt.agent.SuspendTree(ctx, key, agent.SuspendRequest{RunID: attached.ID(), Reason: spec.Reason, IdempotencyKey: commandID})
		return mapCommandReceipt(s.Receipt), err
	case CommandAbort:
		r, err := rt.agent.AbortTree(ctx, key, agentevent.AbortRequest{Reason: spec.Reason, IdempotencyKey: commandID})
		return mapCommandReceipt(r), err
	case CommandSteerQueued, CommandCancelQueued:
		queued, ok, err := sess.Queued(ctx, string(spec.TargetCommandID))
		ctrl := agentevent.QueueControlRequest{IdempotencyKey: commandID, Reason: spec.Reason}
		var raw agentevent.CommandReceipt
		switch {
		case err != nil:
		case !ok:
			err = agentrun.ErrQueueConflict
		case spec.Kind == CommandSteerQueued:
			raw, err = queued.Interrupt(ctx, ctrl)
		default:
			rt.inputMu.Lock()
			reg := rt.registration(key, string(spec.TargetCommandID))
			if raw, err = queued.Cancel(ctx, ctrl); err == nil {
				rt.forgetRegistration(key, string(spec.TargetCommandID), reg)
			}
			rt.inputMu.Unlock()
		}
		if errors.Is(err, agent.ErrInputConsumed) || errors.Is(err, agent.ErrInputCancelled) {
			err = fmt.Errorf("%w: %w", agentrun.ErrQueueConflict, err)
		}
		return mapCommandReceipt(raw), err
	}
	turnKind, ok := commandToTurn[spec.Kind]
	if !ok {
		return receipt, fmt.Errorf("command %q does not carry a Denova Agent turn", spec.Kind)
	}
	input, err := agentlifecycle.TurnInput(turnKind, spec.Request, spec.Options)
	if err != nil {
		return receipt, err
	}
	reg := &cycleRegistration{request: spec.Request, options: spec.Options, emit: spec.Emit, commandKind: spec.Kind}
	rt.inputMu.Lock()
	defer rt.inputMu.Unlock()
	registered := reg
	if _, known, qErr := sess.Queued(ctx, commandID); qErr != nil {
		return receipt, qErr
	} else if !known {
		registered = rt.putRegistration(key, commandID, reg, false)
	}
	var raw agentevent.CommandReceipt
	switch spec.Kind {
	case CommandSteer:
		raw, err = attached.Steer(ctx, input)
	case CommandFollowUp:
		if q, qErr := sess.Queue(ctx, input); qErr != nil {
			err = qErr
		} else {
			raw = q.Receipt()
		}
	default: // CommandNextTurn
		if raw, err = sess.FollowUp(ctx, input); err == nil {
			if next, ok, aErr := sess.AttachRun(ctx, raw.RunID); aErr != nil || !ok {
				err = errors.Join(aErr, agentschema.ErrNoActiveRun)
			} else {
				rt.trackRun(sess, next, registered, attached.ID())
			}
		}
	}
	if err != nil {
		rt.forgetRegistration(key, commandID, reg)
		return receipt, err
	}
	return mapCommandReceipt(raw), nil
}

func (rt *Runtime) runHandle(runID string) *runHandle {
	if rt == nil || runID == "" {
		return nil
	}
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	return rt.runs[runID]
}
func (rt *Runtime) trackRun(sess *agent.Session, publicRun *agent.Run, reg *cycleRegistration, parentRunID string) *runHandle {
	if existing := rt.runHandle(publicRun.ID()); existing != nil && existing.run == publicRun {
		return existing
	}
	trace := reg.ensureTrace(publicRun.ID())
	handle := &runHandle{session: sess, run: publicRun, registration: reg, trace: trace, done: make(chan struct{})}
	rt.mu.Lock()
	rt.runs[publicRun.ID()] = handle
	if parentRunID != "" {
		rt.successors[parentRunID] = handle
	}
	rt.mu.Unlock()
	go func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				slog.Error("[agent-public-runtime] event projection panicked", "run_id", publicRun.ID(), "panic", recovered)
			}
			if err := trace.close(); err != nil {
				slog.Warn("[agent-public-runtime] close run trace failed", "run_id", publicRun.ID(), "error", err)
			}
			rt.mu.Lock()
			regs := rt.runCycleRegistrationsLocked(handle.run.ID(), handle.registration)
			handle.completedRegistrations = regs
			if rt.runs[handle.run.ID()] == handle {
				delete(rt.runs, handle.run.ID())
				delete(rt.cycles, handle.run.ID())
				maps.DeleteFunc(rt.registrations, func(_ string, reg *cycleRegistration) bool { return slices.Contains(regs, reg) })
			}
			rt.mu.Unlock()
			close(handle.done)
		}()
		currentCycle := 0
		for event := range publicRun.Events() {
			if started, ok := event.Payload.(agentevent.RunStarted); ok {
				currentCycle = started.Cycle
				if startedReg := cmp.Or(rt.registration(sess.Key(), started.CommandID), reg); startedReg != nil {
					if started.Cycle > 0 {
						rt.setCycleRegistration(publicRun.ID(), started.Cycle, startedReg)
					}
					startedReg.mu.Lock()
					p, cmdID, kind := startedReg.projector, startedReg.request.CommandID, startedReg.commandKind
					if p == nil {
						startedReg.pendingRunID, startedReg.pendingStart = event.RunID, &started
					}
					startedReg.mu.Unlock()
					if p != nil {
						emitRunStarted(p, event.RunID, started, cmdID, kind)
					}
				}
			}
			rt.mu.RLock()
			cycleReg := cmp.Or(rt.cycles[publicRun.ID()][currentCycle], reg)
			rt.mu.RUnlock()
			if err := trace.record(cycleReg, event); err != nil {
				slog.Warn("[agent-public-runtime] record run trace failed", "run_id", publicRun.ID(), "error", err)
			}
			if p := cycleReg.getProjector(); p != nil {
				p.Project(event)
			}
			if event.Cursor != 0 {
				handle.progressMu.Lock()
				if event.Cursor > handle.processedCursor {
					handle.processedCursor = event.Cursor
					if handle.progressChanged != nil {
						close(handle.progressChanged)
						handle.progressChanged = nil
					}
				}
				handle.progressMu.Unlock()
			}
		}
	}()
	return handle
}
func (rt *Runtime) waitRunProjection(ctx context.Context, runID string) error {
	h := rt.runHandle(runID)
	if h == nil || h.run == nil {
		return nil
	}
	for target := h.run.EventCursor(); target != 0; {
		h.progressMu.Lock()
		if h.processedCursor >= target {
			h.progressMu.Unlock()
			return nil
		}
		if h.progressChanged == nil {
			h.progressChanged = make(chan struct{})
		}
		waitCh := h.progressChanged
		h.progressMu.Unlock()
		select {
		case <-waitCh:
		case <-h.done:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}
func (rt *Runtime) wait(ctx context.Context, handle *runHandle) agentrun.Outcome {
	ctx = cmp.Or(ctx, context.Background())
	for current := handle; current != nil; {
		result, err := current.run.Wait(ctx)
		if ctx.Err() != nil {
			if _, abortErr := rt.agent.AbortTree(context.Background(), current.session.Key(), agentevent.AbortRequest{Reason: "Denova display task was cancelled"}); abortErr != nil && !errors.Is(abortErr, agentschema.ErrRunSettled) && !errors.Is(abortErr, agentschema.ErrAgentClosed) {
				return failOutcome(abortErr)
			}
			result, err = current.run.Wait(context.Background())
		}
		select {
		case <-current.done:
		case <-ctx.Done():
			return agentrun.NewOutcome(agentrun.OutcomeAborted, ctx.Err(), ctx.Err().Error(), "", "")
		}
		regs := current.completedRegistrations
		var content, thinking string
		for i := len(regs) - 1; i >= 0 && content == "" && thinking == ""; i-- {
			content, thinking = regs[i].getProjector().Output()
		}
		flush := func(terminal bool) {
			for i, reg := range regs {
				if p := reg.getProjector(); p != nil {
					if i != len(regs)-1 {
						p.Flush()
					} else if terminal {
						p.Finalize(result.Status, result.Reason)
					} else {
						p.SummarizeRun(result.Status)
					}
				}
			}
		}
		outcome := publicResultOutcome(result, err, content, thinking)
		if outcome.Status != agentrun.OutcomeCompleted {
			flush(true)
			return outcome
		}
		for _, reg := range regs {
			reg.verifyMutations(ctx)
		}
		if cycle, _, _ := current.registration.snapshotCycle(); cycle.Successor != nil {
			if err := cycle.Successor(ctx, agentrun.OperationID(current.run.ID()), outcome); err != nil {
				return agentrun.NewOutcome(agentrun.OutcomeFailed, err, err.Error(), content, thinking)
			}
		}
		rt.mu.Lock()
		next := rt.successors[current.run.ID()]
		delete(rt.successors, current.run.ID())
		rt.mu.Unlock()
		flush(next == nil)
		if next == nil {
			return outcome
		}
		current = next
	}
	return failOutcome(errors.New("Denova public Agent run disappeared"))
}
func (rt *Runtime) runCycleRegistrationsLocked(runID string, fallback *cycleRegistration) []*cycleRegistration {
	byCycle := rt.cycles[runID]
	result := make([]*cycleRegistration, 0, len(byCycle))
	for _, cycle := range slices.Sorted(maps.Keys(byCycle)) {
		if reg := byCycle[cycle]; reg != nil {
			result = append(result, reg)
		}
	}
	if len(result) == 0 && fallback != nil {
		return []*cycleRegistration{fallback}
	}
	return result
}
func (rt *Runtime) prepareTurnStart(ctx context.Context, in Cycle, requireCommandID bool) (cycle Cycle, commandID string, key agentsession.Key, sess *agent.Session, input agent.Input, err error) {
	if !rt.ready() {
		return cycle, "", key, nil, input, ErrUnavailable
	}
	ws := in.Options.Workspace
	if in.BookService != nil {
		ws = in.BookService.Workspace()
	}
	in.Options, in.Request = in.Options.Normalize(ws), agentchat.CaptureChatRequestCallerInput(in.Request)
	commandID = strings.TrimSpace(in.Request.CommandID)
	if requireCommandID || commandID != "" {
		if err = agentrun.ValidateCommandID(commandID); err != nil {
			return
		}
	}
	if sess, _, err = rt.openSession(ctx, in.Options); err != nil {
		return
	}
	if err = loadCanonicalMessages(ctx, sess, in.Conversation); err != nil {
		return
	}
	input, err = agentlifecycle.TurnInput(agentlifecycle.TurnStart, in.Request, in.Options)
	return in, commandID, sess.Key(), sess, input, err
}
func loadCanonicalMessages(ctx context.Context, sess *agent.Session, conv agentchat.Conversation) (err error) {
	source, ok := conv.(interface {
		CanonicalMessages(context.Context) ([]*agentschema.Message, error)
	})
	if !ok {
		return nil
	}
	if history, ok := source.(agentcanonical.CanonicalHistorySource); ok {
		err = sess.LoadCanonicalHistory(ctx, history)
	} else if messages, readErr := source.CanonicalMessages(ctx); readErr != nil {
		err = readErr
	} else {
		err = sess.LoadCanonicalMessages(ctx, messages)
	}
	if errors.Is(err, agentcanonical.ErrInvalidCanonicalMessages) {
		slog.ErrorContext(ctx, "[agent] rejected invalid canonical history for Session", "session_namespace", sess.Key().Namespace, "session_id", sess.Key().ID, "error", err)
	}
	return err
}
func (reg *cycleRegistration) snapshotCycle() (cycle Cycle, opts agentrun.Options, emit func(agentrun.Event)) {
	if reg != nil {
		reg.mu.RLock()
		if reg.cycle != nil {
			cycle = *reg.cycle
		}
		opts, emit = reg.options, reg.emit
		reg.mu.RUnlock()
	}
	return
}
func (reg *cycleRegistration) getProjector() *agentchat.PublicEventProjector {
	if reg == nil {
		return nil
	}
	reg.mu.RLock()
	defer reg.mu.RUnlock()
	return reg.projector
}
func emitRunStarted(p *agentchat.PublicEventProjector, runID string, started agentevent.RunStarted, reqCmdID string, kind CommandKind) {
	p.ProjectRunStarted(runID, started.Cycle, firstNonEmpty(started.CommandID, reqCmdID), firstNonEmpty(started.Delivery, string(kind)), started.StartedAt)
}
func (reg *cycleRegistration) recordMutation(req agentcanonical.EffectRequest, mut agenttool.Mutation) {
	if id := strings.TrimSpace(req.ID); reg != nil && id != "" {
		reg.mu.Lock()
		defer reg.mu.Unlock()
		if !slices.ContainsFunc(reg.mutations, func(m recordedMutation) bool { return m.id == id }) {
			mut.LoreItemIDs, mut.DeletedLoreItemIDs = slices.Clone(mut.LoreItemIDs), slices.Clone(mut.DeletedLoreItemIDs)
			reg.mutations = append(reg.mutations, recordedMutation{id, mut})
		}
	}
}
func (reg *cycleRegistration) verifyMutations(ctx context.Context) {
	if reg == nil {
		return
	}
	reg.mu.Lock()
	if reg.verificationDone {
		reg.mu.Unlock()
		return
	}
	reg.verificationDone = true
	mutations := make([]agenttool.Mutation, len(reg.mutations))
	for i, m := range reg.mutations {
		mutations[i] = m.mut
	}
	cycle, options, projector := reg.cycle, reg.options, reg.projector
	reg.mu.Unlock()
	if len(mutations) == 0 || cycle == nil {
		return
	}
	ver := agenttoolruntime.ApplyMutationWarnings(options, agenttool.VerifyPostRunMutations(cycle.BookService, mutations), nil)
	if projector != nil && (ver.Mutations > 0 || len(ver.Warnings) > 0) {
		projector.EmitProduct(agentrun.Event{Type: "post_run_verification", Data: ver})
		projector.EmitProduct(agentrun.Event{Type: "verification", Data: ver})
	}
	if options.OnMutationsVerified != nil {
		func() {
			defer func() {
				if r := recover(); r != nil {
					slog.ErrorContext(ctx, "[agent-public-runtime] mutation verification callback panicked", "panic", r)
				}
			}()
			options.OnMutationsVerified(context.WithoutCancel(ctx), mutations, ver)
		}()
	}
}
func denovaProviderCacheKey(key agentsession.Key) (string, error) {
	providerKey := key
	if strings.HasPrefix(key.Namespace, "task.") {
		var err error
		if providerKey, err = agentdelegation.ParentSession(key); err != nil {
			return "", err
		}
	}
	root, err := agentrun.SessionKeyForAgentSession(providerKey)
	if err != nil || (providerKey.Namespace == key.Namespace && providerKey.ID == key.ID) {
		return root, err
	}
	encoded, _ := json.Marshal(key)
	digest := sha256.Sum256(encoded)
	return root + "-task-" + hex.EncodeToString(digest[:16]), nil
}
func RequestSemanticFingerprint(request agentchat.ChatRequest) string {
	caller := agentchat.CallerView(request)
	caller.CommandID = ""
	encoded, err := json.Marshal(caller)
	if err != nil {
		encoded = []byte("json_error:" + err.Error())
	}
	sum := sha256.Sum256(append([]byte("agent-chat-request.v1\x00"), encoded...))
	return hex.EncodeToString(sum[:])
}
func registrationKey(key agentsession.Key, commandID string) string {
	encoded, _ := json.Marshal(key)
	return string(encoded) + "\x00" + strings.TrimSpace(commandID)
}
func (rt *Runtime) putRegistration(key agentsession.Key, commandID string, reg *cycleRegistration, overwrite bool) *cycleRegistration {
	id := registrationKey(key, commandID)
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if !overwrite && rt.registrations[id] != nil {
		return rt.registrations[id]
	}
	rt.registrations[id] = reg
	return reg
}
func (rt *Runtime) forgetRegistration(key agentsession.Key, commandID string, reg *cycleRegistration) {
	id := registrationKey(key, commandID)
	rt.mu.Lock()
	if rt.registrations[id] == reg {
		delete(rt.registrations, id)
	}
	rt.mu.Unlock()
}
func (rt *Runtime) registration(key agentsession.Key, commandID string) *cycleRegistration {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	return rt.registrations[registrationKey(key, commandID)]
}
func (rt *Runtime) setCycleRegistration(runID string, cycle int, reg *cycleRegistration) {
	rt.mu.Lock()
	if rt.cycles[runID] == nil {
		rt.cycles[runID] = map[int]*cycleRegistration{}
	}
	rt.cycles[runID][cycle] = reg
	rt.mu.Unlock()
}
func optionsForBinding(b agentrun.RuntimeBinding, d agentlifecycle.TurnHostData) agentrun.Options {
	return agentrun.Options{
		AgentKind: b.AgentKind, ProjectID: b.ProjectID, AutomationTaskID: d.AutomationID, SessionID: b.SessionID,
		ReviewThreadID: d.ReviewThreadID, StoryID: b.StoryID, BranchID: b.BranchID, TurnID: d.TurnID,
		MaintenanceTask: d.MaintenanceTask, Workspace: b.Workspace, Mode: d.Mode, WriteMode: d.WriteMode,
		WriteScope: d.WriteScope, RestoreData: d.RestoreData,
	}.Normalize(b.Workspace)
}
func capabilityIdentity(kind string, value any) agentschema.CapabilityIdentity {
	encoded, _ := json.Marshal(value)
	digest := sha256.Sum256(encoded)
	return agentschema.CapabilityIdentity{Kind: kind, Version: 1, ConfigHash: hex.EncodeToString(digest[:])}
}
func failOutcome(err error) agentrun.Outcome {
	return agentrun.NewOutcome(agentrun.OutcomeFailed, err, err.Error(), "", "")
}
func publicResultOutcome(result agent.Result, err error, content, thinking string) agentrun.Outcome {
	return agentrun.NewOutcome(agentrun.OutcomeStatusFor(result.Status), err, result.Reason, content, thinking)
}
func mapCommandReceipt(r agentevent.CommandReceipt) agentrun.CommandReceipt {
	return agentrun.CommandReceipt{CommandID: agentrun.CommandID(r.CommandID), OperationID: agentrun.OperationID(r.RunID), Cursor: agentrun.Cursor(r.Cursor)}
}
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}
