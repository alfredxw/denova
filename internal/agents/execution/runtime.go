// Package execution adapts Denova product cycles to the public Agent lifecycle.
package execution

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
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
	ErrProfileDuplicate             = errors.New("agent execution profile is already registered")
	ErrProfileNotFound              = errors.New("agent execution profile is not registered")
	ErrRecoveryActionChanged        = errors.New("Agent runtime recovery action changed")
)

type ProfileID string

const (
	ProfileWriting   ProfileID = "writing"
	ProfileAgentChat ProfileID = "agent_chat"
	ProfileGame      ProfileID = "game"
	ProfileImage     ProfileID = "image"
)

type Profile interface{ ID() ProfileID }

type QueuedCycleProfile interface {
	Profile
	PrepareCycle(context.Context, CycleRestoreRequest) (Cycle, error)
}

type CanonicalInputRequest struct {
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

type CanonicalInputProfile interface {
	Profile
	CanonicalInput(context.Context, CanonicalInputRequest) (agentcanonical.CanonicalAdapter, error)
}

type CommandKind string

const (
	CommandStartTurn    CommandKind = "start_turn"
	CommandSteer        CommandKind = "steer"
	CommandFollowUp     CommandKind = "follow_up"
	CommandNextTurn     CommandKind = "next_turn"
	CommandSteerQueued  CommandKind = "steer_queued"
	CommandCancelQueued CommandKind = "cancel_queued"
	CommandAbort        CommandKind = "abort"
	CommandSuspend      CommandKind = "suspend"
)

type CommandRequest struct {
	Kind             CommandKind
	CommandID        string
	OperationID      agentrun.OperationID
	AfterOperationID agentrun.OperationID
	TargetCommandID  agentrun.CommandID
	Reason           string
	Request          agentchat.ChatRequest
	Options          agentrun.Options
	Emit             func(agentrun.Event)
}

type Cycle struct {
	Definition   agent.Definition
	Conversation agentchat.Conversation
	BookService  *book.Service
	Request      agentchat.ChatRequest
	Options      agentrun.Options
	Successor    SuccessorPolicy
}

type CanonicalMessageSource interface {
	CanonicalMessages(context.Context) ([]*agentschema.Message, error)
}

type SuccessorPolicy func(context.Context, agentrun.OperationID, agentrun.Outcome) error

type CycleRestoreRequest struct {
	Binding          agentrun.RuntimeBinding
	Kind             CommandKind
	CommandID        agentrun.CommandID
	OperationID      agentrun.OperationID
	AfterOperationID agentrun.OperationID
	Request          agentchat.ChatRequest
	Options          agentrun.Options
	Deferred         bool
	Emit             func(agentrun.Event)
}

type StartRequest struct {
	Cycle Cycle
	Emit  func(agentrun.Event)
}

type Operation struct {
	runtime *Runtime
	handle  *runHandle
	receipt agentrun.CommandReceipt
}

func (r *Operation) Receipt() agentrun.CommandReceipt {
	if r == nil {
		return agentrun.CommandReceipt{}
	}
	return r.receipt
}

func (r *Operation) Wait(ctx context.Context) agentrun.Outcome {
	if r == nil || r.runtime == nil || r.handle == nil {
		return agentrun.NewOutcome(agentrun.OutcomeFailed, ErrUnavailable, ErrUnavailable.Error(), "", "")
	}
	return r.runtime.wait(ctx, r.handle)
}

type PermissionRuleStore struct {
	Load    func(context.Context) ([]config.AgentApprovalRule, error)
	Persist func(context.Context, config.AgentApprovalRule) error
}

type Option func(*runtimeOptions) error

type runtimeOptions struct {
	profiles            []Profile
	toolMutationApplier agenttoolruntime.ToolMutationApplier
	permissionRuleStore PermissionRuleStore
	childDefinitions    ChildDefinitionResolver
	sessionStore        agentsession.Store
}

func WithSessionStore(store agentsession.Store) Option {
	return func(o *runtimeOptions) error {
		if store == nil {
			return errors.New("Agent execution Session Store is nil")
		}
		o.sessionStore = store
		return nil
	}
}

func WithChildDefinitionResolver(resolver ChildDefinitionResolver) Option {
	return func(o *runtimeOptions) error {
		if resolver == nil {
			return errors.New("delegated Agent Definition resolver is nil")
		}
		o.childDefinitions = resolver
		return nil
	}
}

func WithPermissionRuleStore(store PermissionRuleStore) Option {
	return func(o *runtimeOptions) error {
		if store.Load == nil || store.Persist == nil {
			return errors.New("agent execution Permission rule store requires load and persist")
		}
		o.permissionRuleStore = store
		return nil
	}
}

func WithProfiles(profiles ...Profile) Option {
	return func(o *runtimeOptions) error {
		if _, err := buildProfileMap(profiles); err != nil {
			return err
		}
		o.profiles = append([]Profile(nil), profiles...)
		return nil
	}
}

func WithToolMutationApplier(applier agenttoolruntime.ToolMutationApplier) Option {
	return func(o *runtimeOptions) error {
		if applier == nil {
			return errors.New("agent execution Tool mutation applier is nil")
		}
		o.toolMutationApplier = applier
		return nil
	}
}

// Runtime adapts Denova product cycles to the public Agent -> Session -> Run lifecycle.
type Runtime struct {
	lifecycle           context.Context
	cancel              context.CancelFunc
	agent               *agent.Agent
	profiles            map[ProfileID]Profile
	effects             agenttoolruntime.ToolMutationApplier
	permissionRuleStore PermissionRuleStore
	childDefinitions    ChildDefinitionResolver

	inputMu       sync.Mutex
	mu            sync.RWMutex
	registrations map[string]*cycleRegistration
	cycles        map[string]map[int]*cycleRegistration
	runs          map[string]*runHandle
	successors    map[string]*runHandle
}

type runtimeSource struct{ rt *Runtime }

func (s runtimeSource) ResolveDefinition(ctx context.Context, req agentlifecycle.DefinitionRequest) (agent.Definition, error) {
	return s.rt.resolveDefinition(ctx, req)
}
func (s runtimeSource) ResolveCanonicalInput(ctx context.Context, req agentlifecycle.DefinitionRequest) (agentcanonical.CanonicalAdapter, error) {
	return s.rt.resolveCanonicalInput(ctx, req)
}

type cycleRegistration struct {
	mu               sync.RWMutex
	cycle            *Cycle
	request          agentchat.ChatRequest
	options          agentrun.Options
	commandKind      CommandKind
	emit             func(agentrun.Event)
	projector        *agentchat.PublicEventProjector
	mutations        map[string]agenttool.Mutation
	mutationOrder    []string
	verificationDone bool
	projectorBound   bool
	trace            *runTrace
	pendingRunStart  *pendingRunStart
}

type pendingRunStart struct {
	runID   string
	started agentevent.RunStarted
}

type cycleRegistrationAt struct {
	cycle        int
	registration *cycleRegistration
}

type runHandle struct {
	session                *agent.Session
	run                    *agent.Run
	registration           *cycleRegistration
	trace                  *runTrace
	done                   chan struct{}
	completedRegistrations []cycleRegistrationAt

	progressMu      sync.Mutex
	processedCursor agentevent.Cursor
	progressChanged chan struct{}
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
	profiles, err := buildProfileMap(resolved.profiles)
	if err != nil {
		return nil, err
	}
	if resolved.toolMutationApplier == nil {
		return nil, errors.New("Agent runtime requires a Tool mutation applier")
	}
	if resolved.sessionStore == nil {
		resolved.sessionStore = agentsession.Memory()
	}
	if ctx == nil {
		ctx = context.Background()
	}
	lifecycle, cancel := context.WithCancel(ctx)
	rt := &Runtime{
		lifecycle: lifecycle, cancel: cancel, profiles: profiles,
		effects: resolved.toolMutationApplier, permissionRuleStore: resolved.permissionRuleStore,
		childDefinitions: resolved.childDefinitions,
		registrations:    map[string]*cycleRegistration{},
		cycles:           map[string]map[int]*cycleRegistration{},
		runs:             map[string]*runHandle{},
		successors:       map[string]*runHandle{},
	}
	source, err := agentlifecycle.NewSource(runtimeSource{rt})
	if err != nil {
		cancel()
		return nil, err
	}
	owner, err := agentlifecycle.New(lifecycle, source, agentlifecycle.Config{Store: resolved.sessionStore, CacheKeyGenerator: denovaProviderCacheKey})
	if err != nil {
		cancel()
		return nil, err
	}
	rt.agent = owner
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
	if rt.agent == nil {
		return nil
	}
	return rt.agent.Close(ctx)
}

func (rt *Runtime) Run(ctx context.Context, request StartRequest) agentrun.Outcome {
	accepted, err := rt.Start(ctx, request)
	if err != nil {
		emitExecutionError(request.Emit, err)
		return agentrun.NewOutcome(agentrun.OutcomeFailed, err, err.Error(), "", "")
	}
	return accepted.Wait(ctx)
}

func (rt *Runtime) Start(ctx context.Context, request StartRequest) (_ *Operation, err error) {
	if !rt.ready() {
		return nil, ErrUnavailable
	}
	cycle, commandID, key, sess, err := rt.prepareStartSession(ctx, request.Cycle, true)
	if err != nil {
		return nil, err
	}
	reg := &cycleRegistration{
		cycle: &cycle, request: cycle.Request, options: cycle.Options, emit: request.Emit,
		commandKind:    CommandStartTurn,
		projector:      agentchat.NewPublicEventProjector(cycle.Conversation, cycle.Request, cycle.Options, request.Emit),
		projectorBound: cycle.Conversation != nil,
	}
	input, err := agentlifecycle.TurnInput(agentlifecycle.TurnStart, cycle.Request, cycle.Options)
	if err != nil {
		return nil, err
	}
	rt.inputMu.Lock()
	defer rt.inputMu.Unlock()
	registered := rt.registerInput(key, commandID, reg)
	defer func() {
		if err != nil {
			rt.forgetRegistration(key, commandID, reg)
		}
	}()
	publicRun, err := sess.Run(ctx, input)
	if err != nil {
		return nil, err
	}
	return &Operation{runtime: rt, handle: rt.trackRun(sess, publicRun, registered, ""), receipt: mapRunReceipt(publicRun)}, nil
}

func (rt *Runtime) Inspect(ctx context.Context, cycle Cycle) (agent.Inspection, error) {
	if !rt.ready() {
		return agent.Inspection{}, ErrUnavailable
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cycle, _, key, sess, err := rt.prepareStartSession(ctx, cycle, false)
	if err != nil {
		return agent.Inspection{}, err
	}
	canonical, err := agentsession.CanonicalKey(key)
	if err != nil {
		return agent.Inspection{}, err
	}
	reg := &cycleRegistration{cycle: &cycle, request: cycle.Request, options: cycle.Options, commandKind: CommandStartTurn}
	ctx = context.WithValue(ctx, inspectionRegContextKey{}, inspectionReg{canonical, reg})
	input, err := agentlifecycle.TurnInput(agentlifecycle.TurnStart, cycle.Request, cycle.Options)
	if err != nil {
		return agent.Inspection{}, err
	}
	return sess.Inspect(ctx, input)
}

func (rt *Runtime) SubmitCommand(ctx context.Context, spec CommandRequest) (_ agentrun.CommandReceipt, err error) {
	if !rt.ready() {
		return agentrun.CommandReceipt{}, ErrUnavailable
	}
	spec.Options = spec.Options.Normalize(spec.Options.Workspace)
	key, err := agentrun.AgentSessionKeyForOptions(spec.Options)
	if err != nil {
		return agentrun.CommandReceipt{}, err
	}
	commandID := strings.TrimSpace(spec.CommandID)
	if commandID == "" {
		return agentrun.CommandReceipt{}, errors.New("Denova public Agent command requires command_id")
	}
	if err := agentrun.ValidateCommandID(commandID); err != nil {
		return agentrun.CommandReceipt{}, err
	}
	spec.Request.CommandID = commandID
	spec.Request = agentchat.CaptureChatRequestCallerInput(spec.Request)
	sess, err := rt.agent.Session(ctx, key)
	if err != nil {
		return agentrun.CommandReceipt{}, err
	}
	attached, found, err := sess.AttachRun(ctx, firstNonEmpty(string(spec.OperationID), string(spec.AfterOperationID)))
	if err != nil {
		return agentrun.CommandReceipt{}, err
	}
	if !found {
		return agentrun.CommandReceipt{}, agentschema.ErrNoActiveRun
	}
	switch spec.Kind {
	case CommandSuspend:
		s, err := rt.agent.SuspendTree(ctx, key, agent.SuspendRequest{RunID: attached.ID(), Reason: spec.Reason, IdempotencyKey: commandID})
		return mapCommandReceipt(s.Receipt), err
	case CommandAbort:
		r, err := rt.agent.AbortTree(ctx, key, agentevent.AbortRequest{Reason: spec.Reason, IdempotencyKey: commandID})
		return mapCommandReceipt(r), err
	case CommandSteerQueued, CommandCancelQueued:
		return rt.submitQueueControl(ctx, sess, key, spec, commandID)
	}
	turnKind, ok := commandToTurn[spec.Kind]
	if !ok {
		return agentrun.CommandReceipt{}, fmt.Errorf("command %q does not carry a Denova Agent turn", spec.Kind)
	}
	input, err := agentlifecycle.TurnInput(turnKind, spec.Request, spec.Options)
	if err != nil {
		return agentrun.CommandReceipt{}, err
	}
	reg := &cycleRegistration{request: spec.Request, options: spec.Options, emit: spec.Emit, commandKind: spec.Kind}
	rt.inputMu.Lock()
	defer rt.inputMu.Unlock()
	registered := reg
	if _, known, err := sess.Queued(ctx, commandID); err != nil {
		return agentrun.CommandReceipt{}, err
	} else if !known {
		registered = rt.registerInput(key, commandID, reg)
	}
	defer func() {
		if err != nil {
			rt.forgetRegistration(key, commandID, reg)
		}
	}()
	switch spec.Kind {
	case CommandSteer:
		r, err := attached.Steer(ctx, input)
		return mapCommandReceipt(r), err
	case CommandFollowUp:
		q, err := sess.Queue(ctx, input)
		if err != nil {
			return agentrun.CommandReceipt{}, err
		}
		return mapCommandReceipt(q.Receipt()), nil
	case CommandNextTurn:
		r, err := sess.FollowUp(ctx, input)
		if err != nil {
			return agentrun.CommandReceipt{}, err
		}
		next, found, err := sess.AttachRun(ctx, r.RunID)
		if err != nil || !found {
			return agentrun.CommandReceipt{}, errors.Join(err, agentschema.ErrNoActiveRun)
		}
		rt.trackRun(sess, next, registered, attached.ID())
		return mapCommandReceipt(r), nil
	default:
		return agentrun.CommandReceipt{}, fmt.Errorf("unsupported Denova public Agent command %q", spec.Kind)
	}
}

func (rt *Runtime) submitQueueControl(ctx context.Context, sess *agent.Session, key agentsession.Key, spec CommandRequest, commandID string) (agentrun.CommandReceipt, error) {
	wrap := func(err error) error {
		if errors.Is(err, agent.ErrInputConsumed) || errors.Is(err, agent.ErrInputCancelled) {
			return fmt.Errorf("%w: %w", agentrun.ErrQueueConflict, err)
		}
		return err
	}
	queued, found, err := sess.Queued(ctx, string(spec.TargetCommandID))
	if err != nil || !found {
		if err == nil {
			err = agentrun.ErrQueueConflict
		}
		return agentrun.CommandReceipt{}, wrap(err)
	}
	control := agentevent.QueueControlRequest{IdempotencyKey: commandID, Reason: spec.Reason}
	var receipt agentevent.CommandReceipt
	if spec.Kind == CommandSteerQueued {
		receipt, err = queued.Interrupt(ctx, control)
	} else {
		rt.inputMu.Lock()
		reg := rt.registration(key, string(spec.TargetCommandID))
		if receipt, err = queued.Cancel(ctx, control); err == nil {
			rt.forgetRegistration(key, string(spec.TargetCommandID), reg)
		}
		rt.inputMu.Unlock()
	}
	return mapCommandReceipt(receipt), wrap(err)
}

func (rt *Runtime) trackRun(sess *agent.Session, publicRun *agent.Run, reg *cycleRegistration, parentRunID string) *runHandle {
	rt.mu.RLock()
	existing := rt.runs[publicRun.ID()]
	rt.mu.RUnlock()
	if existing != nil && existing.run == publicRun {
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
		defer close(handle.done)
		defer rt.releaseRun(handle)
		defer func() {
			if err := trace.close(); err != nil {
				slog.Warn("[agent-public-runtime] close run trace failed", "run_id", publicRun.ID(), "error", err)
			}
		}()
		defer func() {
			if recovered := recover(); recovered != nil {
				slog.Error("[agent-public-runtime] event projection panicked", "run_id", publicRun.ID(), "panic", recovered)
			}
		}()
		currentCycle := 0
		for event := range publicRun.Events() {
			if started, ok := event.Payload.(agentevent.RunStarted); ok {
				currentCycle = started.Cycle
				startedReg := rt.registration(sess.Key(), started.CommandID)
				if startedReg == nil {
					startedReg = reg
				}
				if startedReg != nil {
					if started.Cycle > 0 {
						rt.setCycleRegistration(publicRun.ID(), started.Cycle, startedReg)
					}
					startedReg.projectOrDeferRunStarted(event.RunID, started)
				}
			}
			rt.mu.RLock()
			cycleReg := rt.cycles[publicRun.ID()][currentCycle]
			rt.mu.RUnlock()
			if cycleReg == nil {
				cycleReg = reg
			}
			if err := trace.record(cycleReg, event); err != nil {
				slog.Warn("[agent-public-runtime] record run trace failed", "run_id", publicRun.ID(), "error", err)
			}
			if p := projectorForRegistration(cycleReg); p != nil {
				p.Project(event)
			}
			handle.markProcessed(event.Cursor)
		}
	}()
	return handle
}

func (h *runHandle) markProcessed(cursor agentevent.Cursor) {
	if h == nil || cursor == 0 {
		return
	}
	h.progressMu.Lock()
	if cursor > h.processedCursor {
		h.processedCursor = cursor
		if h.progressChanged != nil {
			close(h.progressChanged)
			h.progressChanged = nil
		}
	}
	h.progressMu.Unlock()
}

func (rt *Runtime) waitRunProjection(ctx context.Context, runID string) error {
	if rt == nil || runID == "" {
		return nil
	}
	rt.mu.RLock()
	h := rt.runs[runID]
	rt.mu.RUnlock()
	if h == nil || h.run == nil {
		return nil
	}
	target := h.run.EventCursor()
	if target == 0 {
		return nil
	}
	for {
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
}

func (rt *Runtime) wait(ctx context.Context, handle *runHandle) agentrun.Outcome {
	if ctx == nil {
		ctx = context.Background()
	}
	for current := handle; current != nil; {
		result, err := current.run.Wait(ctx)
		if ctx.Err() != nil {
			_, abortErr := rt.agent.AbortTree(context.Background(), current.session.Key(), agentevent.AbortRequest{Reason: "Denova display task was cancelled"})
			if abortErr != nil && !errors.Is(abortErr, agentschema.ErrRunSettled) && !errors.Is(abortErr, agentschema.ErrAgentClosed) {
				return agentrun.NewOutcome(agentrun.OutcomeFailed, abortErr, abortErr.Error(), "", "")
			}
			result, err = current.run.Wait(context.Background())
		}
		select {
		case <-current.done:
		case <-ctx.Done():
			return agentrun.NewOutcome(agentrun.OutcomeAborted, ctx.Err(), ctx.Err().Error(), "", "")
		}
		regs := current.completedRegistrations
		content, thinking := latestProjectedOutput(regs)
		outcome := publicResultOutcome(result, err, content, thinking)
		if outcome.Status != agentrun.OutcomeCompleted {
			flushCycleProjectors(regs, result.Status, result.Reason, true)
			return outcome
		}
		for _, item := range regs {
			item.registration.verifyMutations(ctx)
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
		flushCycleProjectors(regs, result.Status, result.Reason, next == nil)
		if next == nil {
			return outcome
		}
		current = next
	}
	return agentrun.NewOutcome(agentrun.OutcomeFailed, errors.New("Denova public Agent run disappeared"), "run disappeared", "", "")
}

func (rt *Runtime) releaseRun(handle *runHandle) {
	regs := rt.runCycleRegistrations(handle.run.ID(), handle.registration)
	handle.completedRegistrations = regs
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.runs[handle.run.ID()] != handle {
		return
	}
	delete(rt.runs, handle.run.ID())
	delete(rt.cycles, handle.run.ID())
	for key, reg := range rt.registrations {
		for _, item := range regs {
			if reg == item.registration {
				delete(rt.registrations, key)
				break
			}
		}
	}
}

func (rt *Runtime) runCycleRegistrations(runID string, fallback *cycleRegistration) []cycleRegistrationAt {
	rt.mu.RLock()
	byCycle := rt.cycles[runID]
	result := make([]cycleRegistrationAt, 0, len(byCycle)+1)
	for cycle, reg := range byCycle {
		if reg != nil {
			result = append(result, cycleRegistrationAt{cycle, reg})
		}
	}
	rt.mu.RUnlock()
	if len(result) == 0 && fallback != nil {
		result = append(result, cycleRegistrationAt{0, fallback})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].cycle < result[j].cycle })
	return result
}

func (rt *Runtime) prepareStartSession(ctx context.Context, cycle Cycle, requireCommandID bool) (Cycle, string, agentsession.Key, *agent.Session, error) {
	workspace := cycle.Options.Workspace
	if cycle.BookService != nil {
		workspace = cycle.BookService.Workspace()
	}
	cycle.Options = cycle.Options.Normalize(workspace)
	cycle.Request = agentchat.CaptureChatRequestCallerInput(cycle.Request)
	commandID := strings.TrimSpace(cycle.Request.CommandID)
	if requireCommandID && commandID == "" {
		return Cycle{}, "", agentsession.Key{}, nil, errors.New("Denova public Agent Start requires command_id")
	}
	if commandID != "" {
		if err := agentrun.ValidateCommandID(commandID); err != nil {
			return Cycle{}, "", agentsession.Key{}, nil, err
		}
	}
	key, err := agentrun.AgentSessionKeyForOptions(cycle.Options)
	if err != nil {
		return Cycle{}, "", agentsession.Key{}, nil, err
	}
	sess, err := rt.agent.Session(ctx, key)
	if err != nil {
		return Cycle{}, "", agentsession.Key{}, nil, err
	}
	if err := loadCanonicalMessages(ctx, sess, cycle.Conversation); err != nil {
		return Cycle{}, "", agentsession.Key{}, nil, err
	}
	return cycle, commandID, key, sess, nil
}

func loadCanonicalMessages(ctx context.Context, sess *agent.Session, conv agentchat.Conversation) error {
	source, ok := conv.(CanonicalMessageSource)
	if !ok {
		return nil
	}
	var err error
	if history, ok := source.(agentcanonical.CanonicalHistorySource); ok {
		err = sess.LoadCanonicalHistory(ctx, history)
	} else if messages, readErr := source.CanonicalMessages(ctx); readErr != nil {
		err = readErr
	} else {
		err = sess.LoadCanonicalMessages(ctx, messages)
	}
	if err != nil && errors.Is(err, agentcanonical.ErrInvalidCanonicalMessages) {
		slog.ErrorContext(ctx, "[agent] rejected invalid canonical history for Session",
			"session_namespace", sess.Key().Namespace, "session_id", sess.Key().ID, "error", err)
	}
	return err
}

func (reg *cycleRegistration) snapshotCycle() (Cycle, agentrun.Options, func(agentrun.Event)) {
	if reg == nil {
		return Cycle{}, agentrun.Options{}, nil
	}
	reg.mu.RLock()
	defer reg.mu.RUnlock()
	var cycle Cycle
	if reg.cycle != nil {
		cycle = *reg.cycle
	}
	return cycle, reg.options, reg.emit
}

func (reg *cycleRegistration) projectOrDeferRunStarted(runID string, started agentevent.RunStarted) {
	reg.mu.Lock()
	p := reg.projector
	if p == nil {
		reg.pendingRunStart = &pendingRunStart{runID: runID, started: started}
		reg.mu.Unlock()
		return
	}
	cmdID, delivery := firstNonEmpty(started.CommandID, reg.request.CommandID), firstNonEmpty(started.Delivery, string(reg.commandKind))
	reg.mu.Unlock()
	p.ProjectRunStarted(runID, started.Cycle, cmdID, delivery, started.StartedAt)
}

func (reg *cycleRegistration) recordMutation(request agentcanonical.EffectRequest, mutation agenttool.Mutation) {
	id := strings.TrimSpace(request.ID)
	if reg == nil || id == "" {
		return
	}
	reg.mu.Lock()
	defer reg.mu.Unlock()
	if reg.mutations == nil {
		reg.mutations = map[string]agenttool.Mutation{}
	}
	if _, exists := reg.mutations[id]; exists {
		return
	}
	mutation.LoreItemIDs = append([]string(nil), mutation.LoreItemIDs...)
	mutation.DeletedLoreItemIDs = append([]string(nil), mutation.DeletedLoreItemIDs...)
	reg.mutations[id] = mutation
	reg.mutationOrder = append(reg.mutationOrder, id)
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
	mutations := make([]agenttool.Mutation, 0, len(reg.mutationOrder))
	for _, id := range reg.mutationOrder {
		mutations = append(mutations, reg.mutations[id])
	}
	cycle, options, projector := reg.cycle, reg.options, reg.projector
	reg.mu.Unlock()
	if len(mutations) == 0 || cycle == nil {
		return
	}
	verification := agenttoolruntime.ApplyMutationWarnings(options, agenttool.VerifyPostRunMutations(cycle.BookService, mutations), nil)
	if projector != nil && (verification.Mutations > 0 || len(verification.Warnings) > 0) {
		projector.EmitProduct(agentrun.Event{Type: "post_run_verification", Data: verification})
		projector.EmitProduct(agentrun.Event{Type: "verification", Data: verification})
	}
	if options.OnMutationsVerified != nil {
		func() {
			defer func() {
				if recovered := recover(); recovered != nil {
					slog.ErrorContext(ctx, "[agent-public-runtime] mutation verification callback panicked", "panic", recovered)
				}
			}()
			options.OnMutationsVerified(context.WithoutCancel(ctx), mutations, verification)
		}()
	}
}

func projectorForRegistration(reg *cycleRegistration) *agentchat.PublicEventProjector {
	if reg == nil {
		return nil
	}
	reg.mu.RLock()
	defer reg.mu.RUnlock()
	return reg.projector
}

func latestProjectedOutput(regs []cycleRegistrationAt) (string, string) {
	for i := len(regs) - 1; i >= 0; i-- {
		if p := projectorForRegistration(regs[i].registration); p != nil {
			if c, th := p.Output(); c != "" || th != "" {
				return c, th
			}
		}
	}
	return "", ""
}

func flushCycleProjectors(regs []cycleRegistrationAt, status agent.ResultStatus, reason string, terminal bool) {
	for i, item := range regs {
		if p := projectorForRegistration(item.registration); p != nil {
			if i != len(regs)-1 {
				p.Flush()
			} else if terminal {
				p.Finalize(status, reason)
			} else {
				p.SummarizeRun(status)
			}
		}
	}
}

func buildProfileMap(profiles []Profile) (map[ProfileID]Profile, error) {
	result := make(map[ProfileID]Profile, len(profiles))
	for i, p := range profiles {
		if p == nil {
			return nil, fmt.Errorf("%w: profile at index %d is nil", ErrProfileInvalid, i)
		}
		id := ProfileID(strings.TrimSpace(string(p.ID())))
		if id != ProfileWriting && id != ProfileAgentChat && id != ProfileGame && id != ProfileImage {
			return nil, fmt.Errorf("%w: unsupported profile id %q", ErrProfileInvalid, id)
		}
		if _, exists := result[id]; exists {
			return nil, fmt.Errorf("%w: %q", ErrProfileDuplicate, id)
		}
		if _, ok := p.(QueuedCycleProfile); !ok {
			return nil, fmt.Errorf("%w: profile %q cannot prepare a cycle", ErrProfileInvalid, id)
		}
		if _, ok := p.(CanonicalInputProfile); !ok {
			return nil, fmt.Errorf("%w: profile %q has no provider-free canonical input boundary", ErrProfileInvalid, id)
		}
		result[id] = p
	}
	return result, nil
}

func (rt *Runtime) resolveProfile(binding agentrun.RuntimeBinding) (Profile, error) {
	id, err := binding.ProfileID()
	if err != nil {
		return nil, err
	}
	resolved := ProfileID(strings.TrimSpace(id))
	if rt != nil {
		if p, ok := rt.profiles[resolved]; ok {
			return p, nil
		}
	}
	return nil, fmt.Errorf("%w: %q", ErrProfileNotFound, resolved)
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
	hash := sha256.New()
	_, _ = hash.Write([]byte("agent-chat-request.v1\x00"))
	_, _ = hash.Write(encoded)
	return hex.EncodeToString(hash.Sum(nil))
}

func registrationKey(key agentsession.Key, commandID string) string {
	encoded, _ := json.Marshal(key)
	return string(encoded) + "\x00" + strings.TrimSpace(commandID)
}

func (rt *Runtime) registerInput(key agentsession.Key, commandID string, reg *cycleRegistration) *cycleRegistration {
	id := registrationKey(key, commandID)
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if existing := rt.registrations[id]; existing != nil {
		return existing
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

func (rt *Runtime) rememberRegistration(key agentsession.Key, commandID string, reg *cycleRegistration) {
	rt.mu.Lock()
	rt.registrations[registrationKey(key, commandID)] = reg
	rt.mu.Unlock()
}

func (rt *Runtime) setCycleRegistration(runID string, cycle int, reg *cycleRegistration) {
	rt.mu.Lock()
	if rt.cycles[runID] == nil {
		rt.cycles[runID] = map[int]*cycleRegistration{}
	}
	rt.cycles[runID][cycle] = reg
	rt.mu.Unlock()
}

var (
	turnToCommand = map[agentlifecycle.TurnKind]CommandKind{
		agentlifecycle.TurnStart: CommandStartTurn, agentlifecycle.TurnSteer: CommandSteer,
		agentlifecycle.TurnFollowUp: CommandFollowUp, agentlifecycle.TurnNext: CommandNextTurn,
	}
	commandToTurn = map[CommandKind]agentlifecycle.TurnKind{
		CommandStartTurn: agentlifecycle.TurnStart, CommandSteer: agentlifecycle.TurnSteer,
		CommandFollowUp: agentlifecycle.TurnFollowUp, CommandNextTurn: agentlifecycle.TurnNext,
	}
)

func optionsForBinding(binding agentrun.RuntimeBinding, data agentlifecycle.TurnHostData) agentrun.Options {
	return agentrun.Options{
		AgentKind: binding.AgentKind, ProjectID: binding.ProjectID, AutomationTaskID: data.AutomationID,
		SessionID: binding.SessionID, ReviewThreadID: data.ReviewThreadID, StoryID: binding.StoryID,
		BranchID: binding.BranchID, TurnID: data.TurnID, MaintenanceTask: data.MaintenanceTask,
		Workspace: binding.Workspace, Mode: data.Mode, WriteMode: data.WriteMode, WriteScope: data.WriteScope,
		RestoreData: data.RestoreData,
	}.Normalize(binding.Workspace)
}

func capabilityIdentity(kind string, value any) agentschema.CapabilityIdentity {
	encoded, _ := json.Marshal(value)
	digest := sha256.Sum256(encoded)
	return agentschema.CapabilityIdentity{Kind: kind, Version: 1, ConfigHash: hex.EncodeToString(digest[:])}
}

func publicResultOutcome(result agent.Result, err error, content, thinking string) agentrun.Outcome {
	status := agentrun.OutcomeFailed
	switch result.Status {
	case agentschema.ResultCompleted:
		status = agentrun.OutcomeCompleted
	case agentschema.ResultAborted:
		status = agentrun.OutcomeAborted
	case agentschema.ResultSuspended:
		status = agentrun.OutcomeSuspended
	}
	return agentrun.NewOutcome(status, err, result.Reason, content, thinking)
}

func mapRunReceipt(run *agent.Run) agentrun.CommandReceipt {
	if run == nil {
		return agentrun.CommandReceipt{}
	}
	return mapCommandReceipt(run.Receipt())
}

func mapCommandReceipt(r agentevent.CommandReceipt) agentrun.CommandReceipt {
	return agentrun.CommandReceipt{CommandID: agentrun.CommandID(r.CommandID), OperationID: agentrun.OperationID(r.RunID), Cursor: agentrun.Cursor(r.Cursor)}
}

func emitExecutionError(emit func(agentrun.Event), err error) {
	if emit != nil && err != nil {
		emit(agentrun.Event{Type: "error", Data: map[string]string{"message": err.Error()}})
	}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}
