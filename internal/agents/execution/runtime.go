package execution

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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
	// ErrUnavailable reports that a Runtime has no live public Agent backend.
	ErrUnavailable = errors.New("Agent execution runtime is unavailable")
	// ErrRuntimeProjectionUnavailable means this Runtime has no live Agent owner.
	ErrRuntimeProjectionUnavailable = errors.New("agent runtime projection is unavailable")
	// ErrCyclePreparationUnavailable means a durable Agent turn cannot be rebound
	// to its Denova product dependencies in the current process.
	ErrCyclePreparationUnavailable = errors.New("Agent execution cycle preparation dependency is unavailable")

	ErrProfileInvalid   = errors.New("agent execution profile is invalid")
	ErrProfileDuplicate = errors.New("agent execution profile is already registered")
	ErrProfileNotFound  = errors.New("agent execution profile is not registered")
)

// ProfileID is the stable product execution profile persisted in a durable binding.
type ProfileID string

const (
	ProfileWriting   ProfileID = "writing"
	ProfileAgentChat ProfileID = "agent_chat"
	ProfileGame      ProfileID = "game"
	ProfileImage     ProfileID = "image"
)

// Profile identifies one Denova product adapter that can rebuild a public Agent
// Definition from durable host data.
type Profile interface {
	ID() ProfileID
}

// QueuedCycleProfile rebuilds process-local dependencies for accepted or recovered cycles.
type QueuedCycleProfile interface {
	Profile
	PrepareCycle(context.Context, CycleRestoreRequest) (Cycle, error)
}

// CanonicalInputRequest is the provider-free accepted turn descriptor used to
// close the user-input outbox before queued cycle preparation can block.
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

// CanonicalInputProfile returns only the canonical product adapter needed at admission.
type CanonicalInputProfile interface {
	Profile
	CanonicalInput(context.Context, CanonicalInputRequest) (agentcanonical.CanonicalAdapter, error)
}

// CommandKind is the closed command vocabulary exposed by Denova's Agent adapter.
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

// Cycle is the process-local Denova composition for one public Agent cycle.
type Cycle struct {
	Definition   agent.Definition
	Conversation agentchat.Conversation
	BookService  *book.Service
	Request      agentchat.ChatRequest
	Options      agentrun.Options
	Successor    SuccessorPolicy
}

// CanonicalMessageSource returns the complete model-visible history from the
// product's sole conversation journal before public Run admission.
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

// StartRequest contains one fully prepared initial cycle and its display sink.
type StartRequest struct {
	Cycle Cycle
	Emit  func(agentrun.Event)
}

// Operation is a StartTurn command that has crossed durable acceptance.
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

// PermissionRuleStore is the process-owned durable authorization catalog.
type PermissionRuleStore struct {
	Load    func(context.Context) ([]config.AgentApprovalRule, error)
	Persist func(context.Context, config.AgentApprovalRule) error
}

// Option configures process-level adapter seams before any Session opens.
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
			return fmt.Errorf("Agent execution Session Store is nil")
		}
		o.sessionStore = store
		return nil
	}
}

func WithChildDefinitionResolver(resolver ChildDefinitionResolver) Option {
	return func(o *runtimeOptions) error {
		if resolver == nil {
			return fmt.Errorf("delegated Agent Definition resolver is nil")
		}
		o.childDefinitions = resolver
		return nil
	}
}

func WithPermissionRuleStore(store PermissionRuleStore) Option {
	return func(o *runtimeOptions) error {
		if store.Load == nil || store.Persist == nil {
			return fmt.Errorf("agent execution Permission rule store requires load and persist")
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
			return fmt.Errorf("agent execution Tool mutation applier is nil")
		}
		o.toolMutationApplier = applier
		return nil
	}
}

// Runtime adapts Denova product cycles to the public Agent -> Session -> Run
// lifecycle. Agent owns in-process ordering and the capability protocol;
// Denova journals own canonical conversations and durable root state.
type Runtime struct {
	lifecycle           context.Context
	cancel              context.CancelFunc
	agent               *agent.Agent
	profiles            map[ProfileID]Profile
	effects             agenttoolruntime.ToolMutationApplier
	permissionRuleStore PermissionRuleStore
	childDefinitions    ChildDefinitionResolver

	// Input routing and durable admission share one boundary. Execution and
	// event projection never hold this lock.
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

// NewAgentRuntime constructs the Denova host on the public Agent -> Session -> Run lifecycle.
func NewAgentRuntime(ctx context.Context, dataDir string, options ...Option) (*Runtime, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, errors.New("Agent runtime data directory is required")
	}
	var resolved runtimeOptions
	for index, apply := range options {
		if apply == nil {
			return nil, fmt.Errorf("Agent runtime option %d is nil", index)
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
	rt := newRuntimeState(lifecycle, cancel, profiles, resolved.toolMutationApplier, resolved.permissionRuleStore, resolved.childDefinitions)
	source, err := agentlifecycle.NewSource(runtimeSource{rt})
	if err != nil {
		cancel()
		return nil, err
	}
	owner, err := agentlifecycle.New(lifecycle, source, agentlifecycle.Config{
		Store: resolved.sessionStore, CacheKeyGenerator: denovaProviderCacheKey,
	})
	if err != nil {
		cancel()
		return nil, err
	}
	rt.agent = owner
	return rt, nil
}

// NewEphemeralRuntime constructs the same public lifecycle over an in-memory Session store.
func NewEphemeralRuntime() *Runtime {
	lifecycle, cancel := context.WithCancel(context.Background())
	rt := newRuntimeState(
		lifecycle, cancel, make(map[ProfileID]Profile),
		func(context.Context, agenttoolruntime.CommittedToolMutation) error { return nil },
		PermissionRuleStore{}, nil,
	)
	source, err := agentlifecycle.NewSource(runtimeSource{rt})
	if err != nil {
		cancel()
		panic(err)
	}
	owner, err := agent.New(
		lifecycle, source,
		agent.WithSessionStore(agentsession.Memory()),
		agent.WithRunIDGenerator(agentlifecycle.DefaultRunIDGenerator),
		agent.WithCacheKeyGenerator(denovaProviderCacheKey),
	)
	if err != nil {
		cancel()
		panic(err)
	}
	rt.agent = owner
	return rt
}

func newRuntimeState(
	lifecycle context.Context,
	cancel context.CancelFunc,
	profiles map[ProfileID]Profile,
	effects agenttoolruntime.ToolMutationApplier,
	rules PermissionRuleStore,
	children ChildDefinitionResolver,
) *Runtime {
	return &Runtime{
		lifecycle: lifecycle, cancel: cancel, profiles: profiles,
		effects: effects, permissionRuleStore: rules, childDefinitions: children,
		registrations: make(map[string]*cycleRegistration),
		cycles:        make(map[string]map[int]*cycleRegistration),
		runs:          make(map[string]*runHandle),
		successors:    make(map[string]*runHandle),
	}
}

func (rt *Runtime) ready() bool { return rt != nil && rt.agent != nil }

// Close stops all Agent Sessions owned by this runtime.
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

func buildProfileMap(profiles []Profile) (map[ProfileID]Profile, error) {
	result := make(map[ProfileID]Profile, len(profiles))
	for index, profile := range profiles {
		if profile == nil {
			return nil, fmt.Errorf("%w: profile at index %d is nil", ErrProfileInvalid, index)
		}
		id := ProfileID(strings.TrimSpace(string(profile.ID())))
		switch id {
		case ProfileWriting, ProfileAgentChat, ProfileGame, ProfileImage:
		default:
			return nil, fmt.Errorf("%w: unsupported profile id %q", ErrProfileInvalid, id)
		}
		if _, exists := result[id]; exists {
			return nil, fmt.Errorf("%w: %q", ErrProfileDuplicate, id)
		}
		if _, ok := profile.(QueuedCycleProfile); !ok {
			return nil, fmt.Errorf("%w: profile %q cannot prepare a cycle", ErrProfileInvalid, id)
		}
		if _, ok := profile.(CanonicalInputProfile); !ok {
			return nil, fmt.Errorf("%w: profile %q has no provider-free canonical input boundary", ErrProfileInvalid, id)
		}
		result[id] = profile
	}
	return result, nil
}

func (rt *Runtime) profile(id string) (Profile, error) {
	resolved := ProfileID(strings.TrimSpace(id))
	if rt != nil {
		if profile, ok := rt.profiles[resolved]; ok {
			return profile, nil
		}
	}
	return nil, fmt.Errorf("%w: %q", ErrProfileNotFound, resolved)
}

func denovaProviderCacheKey(key agentsession.Key) (string, error) {
	providerKey := key
	if strings.HasPrefix(key.Namespace, "task.") {
		parent, err := agentdelegation.ParentSession(key)
		if err != nil {
			return "", err
		}
		providerKey = parent
	}
	root, err := agentrun.SessionKeyForAgentSession(providerKey)
	if err != nil {
		return "", err
	}
	if providerKey.Namespace == key.Namespace && providerKey.ID == key.ID {
		return root, nil
	}
	encoded, _ := json.Marshal(key)
	digest := sha256.Sum256(encoded)
	return root + "-task-" + hex.EncodeToString(digest[:16]), nil
}

// RequestSemanticFingerprint identifies one caller-visible logical request
// independently from server-resolved context and display task state.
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

func (rt *Runtime) registerInput(key agentsession.Key, commandID string, reg *cycleRegistration) *cycleRegistration {
	identity := registrationKey(key, commandID)
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if existing := rt.registrations[identity]; existing != nil {
		return existing
	}
	rt.registrations[identity] = reg
	return reg
}

func (rt *Runtime) forgetRegistration(key agentsession.Key, commandID string, reg *cycleRegistration) {
	identity := registrationKey(key, commandID)
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.registrations[identity] == reg {
		delete(rt.registrations, identity)
	}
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

func (rt *Runtime) bindRecoveryRoute(key agentsession.Key, commandID string, options agentrun.Options, emit func(agentrun.Event)) *cycleRegistration {
	reg := rt.registration(key, commandID)
	if reg == nil {
		reg = &cycleRegistration{options: options, emit: emit}
		rt.rememberRegistration(key, commandID, reg)
		return reg
	}
	reg.mu.Lock()
	reg.options = options
	reg.emit = emit
	projector := reg.projector
	reg.mu.Unlock()
	if projector != nil {
		projector.SetEmit(emit)
	}
	return reg
}

func registrationKey(key agentsession.Key, commandID string) string {
	encoded, _ := json.Marshal(key)
	return string(encoded) + "\x00" + strings.TrimSpace(commandID)
}

func emitExecutionError(emit func(agentrun.Event), err error) {
	if emit != nil && err != nil {
		emit(agentrun.Event{Type: "error", Data: map[string]string{"message": err.Error()}})
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return ""
}
