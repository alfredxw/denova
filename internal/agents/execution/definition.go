package execution

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	agentchat "denova/internal/agents/chat"
	agentcompaction "denova/internal/agents/context/compaction"
	agentstructural "denova/internal/agents/context/structural"
	agentconversation "denova/internal/agents/conversation"
	agentdelegation "denova/internal/agents/delegation"
	agentlifecycle "denova/internal/agents/lifecycle"
	agentrun "denova/internal/agents/run"
	productsession "denova/internal/agents/session"
	agenttoolartifact "denova/internal/agents/toolartifact"

	"github.com/alfredxw/denova/agent"
	agentcontext "github.com/alfredxw/denova/agent/context"
	sdkcompaction "github.com/alfredxw/denova/agent/context/compaction"
	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentmiddleware "github.com/alfredxw/denova/agent/engine/middleware"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
	sdktool "github.com/alfredxw/denova/agent/tool"
	publictools "github.com/alfredxw/denova/agent/tool/builtin"
)

// ChildDefinitionRequest rebuilds one named child from the exact durable parent Session.
type ChildDefinitionRequest struct {
	Parent   agentsession.Key
	Child    string
	HostData *agent.HostData
}

// ChildDefinition carries executable child composition and current runtime workspace.
type ChildDefinition struct {
	Definition agent.Definition
	Workspace  string
}

// ChildDefinitionResolver rebuilds child composition from stable product identity.
type ChildDefinitionResolver interface {
	PrepareChildDefinition(context.Context, ChildDefinitionRequest) (ChildDefinition, error)
}

type ChildDefinitionResolverFunc func(context.Context, ChildDefinitionRequest) (ChildDefinition, error)

func (resolve ChildDefinitionResolverFunc) PrepareChildDefinition(ctx context.Context, req ChildDefinitionRequest) (ChildDefinition, error) {
	if resolve == nil || strings.TrimSpace(req.Child) == "" {
		return ChildDefinition{}, errors.New("delegated Agent Definition resolver is unavailable")
	}
	return resolve(ctx, req)
}

func (rt *Runtime) resolveDefinition(ctx context.Context, request agentlifecycle.DefinitionRequest) (agent.Definition, error) {
	if strings.HasPrefix(request.Agent.Session.Key.Namespace, "task.") {
		return rt.resolveTaskDefinition(ctx, request.Agent)
	}
	if request.Agent.Reason == agent.TurnReasonStructural {
		return resolveStructuralDefinition(ctx, request.Agent)
	}
	if request.Agent.Reason == agent.TurnReasonGoalMutation {
		return agent.Definition{Goal: agentlifecycle.NewGoalManager()}, nil
	}
	data, err := agentlifecycle.DecodeTurnHostDataFromPrepare(request.Agent)
	if err != nil {
		return agent.Definition{}, err
	}
	commandID := firstNonEmpty(data.Caller.CommandID, request.Agent.Run.CommandID)
	inspection := agentexecution.IsInspection(ctx)
	var reg *cycleRegistration
	if inspection {
		if reg, err = inspectionRegistrationFromContext(ctx, request.Agent.Session.Key, data); err != nil {
			return agent.Definition{}, err
		}
	} else {
		reg = rt.registration(request.Agent.Session.Key, commandID)
	}
	var cycle Cycle
	if reg != nil {
		reg.mu.RLock()
		if reg.cycle != nil {
			cycle = *reg.cycle
		}
		reg.mu.RUnlock()
	}
	if cycle.Conversation == nil {
		var routedOptions agentrun.Options
		var routedEmit func(agentrun.Event)
		if reg != nil {
			reg.mu.RLock()
			routedOptions, routedEmit = reg.options, reg.emit
			reg.mu.RUnlock()
		}
		if cycle, err = rt.restoreCycle(ctx, request.Binding, request.Agent, data, commandID, routedOptions, routedEmit); err != nil {
			return agent.Definition{}, err
		}
		if reg == nil {
			reg = &cycleRegistration{request: data.ChatRequest(), options: cycle.Options, commandKind: commandKindFromTurn(data.Kind)}
			if !inspection {
				rt.rememberRegistration(request.Agent.Session.Key, commandID, reg)
			}
		}
		reg.mu.Lock()
		reg.cycle = &cycle
		if reg.commandKind == "" {
			reg.commandKind = commandKindFromTurn(data.Kind)
		}
		reg.mu.Unlock()
	}
	if cycle.Definition.Model == nil {
		return agent.Definition{}, errors.New("Denova public Agent cycle has no Definition")
	}
	if !inspection {
		rt.bindSharedRunTrace(request.Agent.Run.ID, reg)
	}
	definition, err := rt.bindDefinition(ctx, request.Agent, cycle, reg)
	if err != nil {
		return agent.Definition{}, err
	}
	if !inspection {
		rt.mu.Lock()
		if rt.cycles[request.Agent.Run.ID] == nil {
			rt.cycles[request.Agent.Run.ID] = make(map[int]*cycleRegistration)
		}
		rt.cycles[request.Agent.Run.ID][request.Agent.Run.Cycle] = reg
		rt.mu.Unlock()
	}
	return definition, nil
}

func (rt *Runtime) resolveCanonicalInput(ctx context.Context, request agentlifecycle.DefinitionRequest) (agentcanonical.CanonicalAdapter, error) {
	if strings.HasPrefix(request.Agent.Session.Key.Namespace, "task.") {
		return nil, nil
	}
	data, err := agentlifecycle.DecodeTurnHostDataFromPrepare(request.Agent)
	if err != nil {
		return nil, err
	}
	commandID := firstNonEmpty(data.Caller.CommandID, request.Agent.Run.CommandID)
	reg := rt.registration(request.Agent.Session.Key, commandID)
	if reg != nil {
		reg.mu.RLock()
		prepared := reg.cycle
		reg.mu.RUnlock()
		if prepared != nil && prepared.Conversation != nil {
			cycle := *prepared
			if caller := agentchat.CallerView(cycle.Request); caller.CommandID != commandID || caller.Message != request.Agent.Input.Text {
				return nil, errors.New("registered canonical input changed after acceptance")
			}
			return rt.preparedCycleCanonicalInput(request.Agent, cycle, reg)
		}
	}
	profileID, err := request.Binding.ProfileID()
	if err != nil {
		return nil, err
	}
	profile, err := rt.profile(profileID)
	if err != nil {
		return nil, err
	}
	inputProfile, ok := profile.(CanonicalInputProfile)
	if !ok {
		return nil, fmt.Errorf("%w: profile %q has no provider-free canonical input boundary", ErrProfileInvalid, profile.ID())
	}
	var routedOptions agentrun.Options
	if reg != nil {
		reg.mu.RLock()
		routedOptions = reg.options
		reg.mu.RUnlock()
	}
	options := mergeCycleRoute(optionsForBinding(request.Binding, data), routedOptions)
	chatRequest := data.ChatRequest()
	chatRequest.CommandID = commandID
	kind := commandKindFromTurn(data.Kind)
	if kind == "" {
		return nil, fmt.Errorf("resolve Denova Agent canonical input: invalid turn kind %q", data.Kind)
	}
	if request.Agent.Input.Text != agentchat.CallerView(chatRequest).Message {
		return nil, errors.New("Denova Agent canonical input does not match its durable caller payload")
	}
	adapter, err := inputProfile.CanonicalInput(ctx, CanonicalInputRequest{
		Session: request.Agent.Session.Key, Identity: denovaCanonicalIdentity(request.Agent.Session.Key),
		Binding: request.Binding, Kind: kind, CommandID: agentrun.CommandID(commandID),
		RunID: agentrun.OperationID(request.Agent.Run.ID), Cycle: request.Agent.Run.Cycle,
		Request: chatRequest, Options: options, Input: request.Agent.Input,
	})
	if err != nil {
		return nil, err
	}
	if adapter == nil {
		return nil, fmt.Errorf("%w: profile %q returned no canonical input adapter", ErrProfileInvalid, profile.ID())
	}
	return adapter, nil
}

func (rt *Runtime) preparedCycleCanonicalInput(request agent.PrepareRequest, cycle Cycle, reg *cycleRegistration) (agentcanonical.CanonicalAdapter, error) {
	options := cycle.Options.Normalize(cycle.Options.Workspace)
	committer, err := newConversationCommitter(cycle.Conversation, options, cycle.Request, projectorForRegistration(reg), false)
	if err != nil {
		return nil, err
	}
	boundary, err := agentlifecycle.NewConversationBoundary(agentlifecycle.ConversationBoundaryConfig{
		Conversation: cycle.Conversation, BookService: cycle.BookService,
		Request: cycle.Request, Options: options, Committer: committer,
		ContextIdentity:   capabilityIdentity("denova.admission_context", request.Session.Key),
		CanonicalIdentity: denovaCanonicalIdentity(request.Session.Key),
	})
	if err != nil {
		return nil, err
	}
	return boundary.CanonicalAdapter(), nil
}

func newConversationCommitter(
	conv agentchat.Conversation,
	options agentrun.Options,
	request agentchat.ChatRequest,
	projector *agentchat.PublicEventProjector,
	emitOutputCommitted bool,
) (agentlifecycle.ConversationCommitter, error) {
	switch c := conv.(type) {
	case *agentconversation.SessionConversation:
		cfg := agentlifecycle.SessionCommitterConfig{
			Conversation: c, Session: c.CanonicalSession(), Options: options, Request: request,
			InputEffect: projectInputCommitEffect(options.InputCommitEffect, projector, options),
		}
		if emitOutputCommitted {
			cfg.OnOutputCommitted = func(messageID, runID string, cycleNumber int) {
				projector.EmitProduct(agentrun.Event{
					Type: "agent_output_committed",
					Data: map[string]any{"message_id": messageID, "run_id": runID, "agent_cycle": cycleNumber},
				})
			}
		}
		return agentlifecycle.NewSessionConversationCommitter(cfg)
	case agentlifecycle.ConversationCommitterProvider:
		return c.NewAgentConversationCommitter(options)
	default:
		return nil, fmt.Errorf("Denova conversation %T has no public canonical committer", conv)
	}
}

func projectInputCommitEffect(effect agentrun.InputCommitEffect, projector *agentchat.PublicEventProjector, options agentrun.Options) agentrun.InputCommitEffect {
	if effect == nil {
		return nil
	}
	return agentrun.InputCommitEffectFuncs{
		ApplyFunc: func(ctx context.Context, req agentrun.InputCommitEffectRequest) error {
			if err := effect.Apply(ctx, req); err != nil {
				return err
			}
			if projector != nil {
				projector.EmitProduct(agentrun.Event{Type: "workspace_change", Data: map[string]any{
					"project_id": options.ProjectID, "review_thread_id": options.ReviewThreadID, "action": "review_feedback_consumed",
				}})
			}
			return nil
		},
	}
}

func (rt *Runtime) bindDefinition(ctx context.Context, request agent.PrepareRequest, cycle Cycle, reg *cycleRegistration) (agent.Definition, error) {
	options := cycle.Options.Normalize(cycle.Options.Workspace)
	reg.mu.Lock()
	if reg.projector == nil || !reg.projectorBound {
		reg.projector = agentchat.NewPublicEventProjector(cycle.Conversation, cycle.Request, options, reg.emit)
		reg.projectorBound = true
	}
	projector, pendingStart, commandKind := reg.projector, reg.pendingRunStart, reg.commandKind
	reg.pendingRunStart = nil
	reg.request, reg.options = cycle.Request, options
	reg.mu.Unlock()
	if pendingStart != nil {
		projector.ProjectRunStarted(
			pendingStart.runID, pendingStart.started.Cycle,
			firstNonEmpty(pendingStart.started.CommandID, cycle.Request.CommandID),
			firstNonEmpty(pendingStart.started.Delivery, string(commandKind)),
			pendingStart.started.StartedAt,
		)
	}
	effectApplier, err := agentlifecycle.NewToolEffectApplier(rt.effects, options, reg.recordMutation)
	if err != nil {
		return agent.Definition{}, err
	}
	committer, err := newConversationCommitter(cycle.Conversation, options, cycle.Request, projector, true)
	if err != nil {
		return agent.Definition{}, err
	}
	identityConfig := struct {
		Definition string
		Binding    agentsession.Key
	}{cycle.Definition.Key, request.Session.Key}
	boundary, err := agentlifecycle.NewConversationBoundary(agentlifecycle.ConversationBoundaryConfig{
		Conversation: cycle.Conversation, BookService: cycle.BookService,
		Request: cycle.Request, Options: options, Committer: committer,
		ContextIdentity:   capabilityIdentity("denova.context", identityConfig),
		CanonicalIdentity: denovaCanonicalIdentity(request.Session.Key),
		OnPrepared:        func(prepared agentchat.AgentContextPreparation) { projector.ProjectPreparedContext(request.Run, prepared) },
		BeforeCommitOutput: func(commitCtx context.Context) error {
			return rt.waitRunProjection(commitCtx, request.Run.ID)
		},
		ProjectOutput: func(output agentcanonical.OutputCommitRequest) (*agentschema.Message, *agentcanonical.OutputProjection) {
			return agentchat.ProjectCanonicalOutput(cycle.Request, options, output)
		},
	})
	if err != nil {
		return agent.Definition{}, err
	}
	definition := cycle.Definition
	definition.Effects = effectApplier
	definition.AttachmentRoot = options.StateRoot
	definition.Execution.IdleTimeout = options.IdleTimeout
	if taskCatalog, ok := agentdelegation.AsCatalog(definition.Tools); ok {
		if definition.Tools, err = rt.bindDelegatedTools(ctx, request, definition.Name, taskCatalog); err != nil {
			return agent.Definition{}, err
		}
	}
	if provider, ok := cycle.Conversation.(agentchat.ToolArtifactStoreProvider); ok {
		if store := provider.ToolArtifactStore(); store != nil {
			if definition.Artifacts, err = sdktool.IdentifyToolArtifactStorage(store, capabilityIdentity("denova.tool_artifacts", identityConfig)); err != nil {
				return agent.Definition{}, err
			}
		}
	}
	if definition.Context, err = agentcontext.CombineContextSources(definition.Context, boundary.ContextSource()); err != nil {
		return agent.Definition{}, fmt.Errorf("compose project and conversation ContextSources: %w", err)
	}
	definition.Canonical = boundary.CanonicalAdapter()
	definition.Permission = agentlifecycle.BindPermissionRuleStore(definition.Permission, rt.permissionRuleStore.Load, rt.permissionRuleStore.Persist)
	var trace agentchat.PublicRunTraceBinder = reg
	if agentexecution.IsInspection(ctx) {
		trace = nil
	}
	definition.Middlewares = append(definition.Middlewares, agentmiddleware.IdentifyMiddleware(
		agentchat.NewPublicHostMiddleware(cycle.Request, options, trace),
		capabilityIdentity("denova.public_host", identityConfig),
	))
	return definition, nil
}

func (rt *Runtime) bindDelegatedTools(ctx context.Context, request agent.PrepareRequest, agentName string, taskCatalog *agentdelegation.Catalog) (sdktool.Toolset, error) {
	parentAttributes, err := agentdelegation.ParentAttributes(request.Session.Key)
	if err != nil {
		return nil, err
	}
	route := request.HostData
	if route == nil {
		route = request.Input.HostData
	}
	var childHostData *agent.HostData
	if request.Reason != agent.TurnReasonStructural {
		if childHostData, err = agentdelegation.BindRun(request.Run, route); err != nil {
			return nil, err
		}
	}
	children := taskCatalog.Children()
	candidates := make([]publictools.LocalTaskAgent, len(children))
	for i, child := range children {
		candidates[i] = publictools.LocalTaskAgent{
			Name: child.Name, Description: child.Description, Opener: rt.agent, Identity: child.Identity,
			Attributes: parentAttributes, LookupAttributes: parentAttributes, HostData: childHostData,
		}
	}
	parentSession, err := rt.agent.Session(ctx, request.Session.Key)
	if err != nil {
		return nil, fmt.Errorf("open parent Agent Session for delegated completion delivery: %w", err)
	}
	executor, err := publictools.NewLocalTasks(publictools.LocalTaskOptions{
		Parallelism: taskCatalog.Parallelism(), CompletionParent: parentSession,
		MaxResultBytes: taskCatalog.MaxResultBytes(),
		Self:           publictools.TaskRef{Agent: agentName, Session: request.Session.Key.ID},
	}, candidates...)
	if err != nil {
		return nil, fmt.Errorf("bind delegated Agent executor: %w", err)
	}
	if request.Reason != agent.TurnReasonStructural {
		if err = executor.ReconcileTaskCompletions(ctx); err != nil {
			return nil, fmt.Errorf("reconcile delegated Agent completions: %w", err)
		}
	}
	tools, err := taskCatalog.Bind(executor)
	if err != nil {
		return nil, fmt.Errorf("bind delegated Agent Toolset: %w", err)
	}
	return tools, nil
}

func (rt *Runtime) bindSharedRunTrace(runID string, reg *cycleRegistration) {
	if rt == nil || reg == nil || strings.TrimSpace(runID) == "" {
		return
	}
	rt.mu.RLock()
	handle := rt.runs[runID]
	rt.mu.RUnlock()
	if handle == nil || handle.trace == nil {
		return
	}
	reg.mu.Lock()
	if reg.trace == nil {
		reg.trace = handle.trace
	}
	reg.mu.Unlock()
}

func (rt *Runtime) restoreCycle(
	ctx context.Context,
	binding agentrun.RuntimeBinding,
	request agent.PrepareRequest,
	data agentlifecycle.TurnHostData,
	commandID string,
	routedOptions agentrun.Options,
	emit func(agentrun.Event),
) (Cycle, error) {
	profileID, err := binding.ProfileID()
	if err != nil {
		return Cycle{}, err
	}
	profile, err := rt.profile(profileID)
	if err != nil {
		return Cycle{}, err
	}
	queued, ok := profile.(QueuedCycleProfile)
	if !ok {
		return Cycle{}, fmt.Errorf("%w: profile %q cannot restore a public Agent cycle", ErrCyclePreparationUnavailable, profile.ID())
	}
	chatRequest := data.ChatRequest()
	chatRequest.CommandID = commandID
	kind := commandKindFromTurn(data.Kind)
	if kind == "" {
		return Cycle{}, fmt.Errorf("restore Denova Agent cycle: invalid turn kind %q", data.Kind)
	}
	return queued.PrepareCycle(ctx, CycleRestoreRequest{
		Binding: binding, Kind: kind, CommandID: agentrun.CommandID(commandID),
		OperationID: agentrun.OperationID(request.Run.ID), Request: chatRequest,
		Options: mergeCycleRoute(optionsForBinding(binding, data), routedOptions),
		Deferred: request.Reason != agent.TurnReasonStart, Emit: emit,
	})
}

func mergeCycleRoute(durable, routed agentrun.Options) agentrun.Options {
	if routed.TaskID != "" {
		durable.TaskID = routed.TaskID
	}
	if routed.RootAgentName != "" {
		durable.RootAgentName = routed.RootAgentName
	}
	if routed.StateRoot != "" {
		durable.StateRoot = routed.StateRoot
	}
	if routed.IdleTimeout != 0 {
		durable.IdleTimeout = routed.IdleTimeout
	}
	if routed.ToolResultMaxBytes > 0 {
		durable.ToolResultMaxBytes = routed.ToolResultMaxBytes
	}
	if routed.Controls != nil {
		durable.Controls = routed.Controls
	}
	if routed.OnMutationsVerified != nil {
		durable.OnMutationsVerified = routed.OnMutationsVerified
	}
	if routed.InputCommitEffect != nil {
		durable.InputCommitEffect = routed.InputCommitEffect
	}
	return durable.Normalize(durable.Workspace)
}

func (rt *Runtime) resolveTaskDefinition(ctx context.Context, request agent.PrepareRequest) (agent.Definition, error) {
	parent, err := agentdelegation.ParentSession(request.Session.Key)
	if err != nil {
		return agent.Definition{}, err
	}
	childName, err := agentdelegation.ChildName(request.Session.Key)
	if err != nil {
		return agent.Definition{}, err
	}
	binding, err := agentrun.RuntimeBindingFromAgentSessionKey(parent)
	if err != nil {
		return agent.Definition{}, fmt.Errorf("resolve delegated parent binding: %w", err)
	}
	profileID, err := binding.ProfileID()
	if err != nil {
		return agent.Definition{}, err
	}
	if rt.childDefinitions == nil {
		return agent.Definition{}, fmt.Errorf("%w: profile %q cannot rebuild delegated Agents", ErrCyclePreparationUnavailable, profileID)
	}
	hostData := request.HostData
	if hostData == nil {
		hostData = request.Input.HostData
	}
	ownership, err := agentdelegation.DecodeRunBinding(hostData)
	if err != nil {
		return agent.Definition{}, err
	}
	child, err := rt.childDefinitions.PrepareChildDefinition(ctx, ChildDefinitionRequest{
		Parent: parent, Child: childName, HostData: ownership.HostData,
	})
	if err != nil {
		return agent.Definition{}, err
	}
	definition := child.Definition
	if definition.Model == nil || definition.Name != childName {
		return agent.Definition{}, errors.New("delegated Agent Definition does not match its durable selector")
	}
	data, err := agentlifecycle.DecodeTurnHostData(agent.Input{HostData: ownership.HostData})
	if err != nil {
		return agent.Definition{}, err
	}
	options := optionsForBinding(binding, data)
	reg := rt.registration(parent, data.Caller.CommandID)
	if reg != nil {
		reg.mu.RLock()
		options = reg.options
		reg.mu.RUnlock()
	}
	options.Workspace = child.Workspace
	if child.Definition.AttachmentRoot != "" {
		options.StateRoot = child.Definition.AttachmentRoot
	}
	if !agentexecution.IsInspection(ctx) {
		middleware, traceErr := rt.bindChildTrace(ctx, request, options, reg)
		if traceErr != nil {
			return agent.Definition{}, fmt.Errorf("bind delegated Run trace: %w", traceErr)
		}
		definition.Middlewares = append(definition.Middlewares, middleware)
	}
	if definition.Effects, err = agentlifecycle.NewToolEffectApplier(rt.effects, options, reg.recordMutation); err != nil {
		return agent.Definition{}, fmt.Errorf("bind delegated Agent Tool effects: %w", err)
	}
	definition.Permission = agentlifecycle.BindPermissionRuleStore(definition.Permission, rt.permissionRuleStore.Load, rt.permissionRuleStore.Persist)
	if strings.TrimSpace(definition.AttachmentRoot) != "" {
		canonical, _ := agentsession.CanonicalKey(request.Session.Key)
		store, storeErr := agenttoolartifact.NewStateStore(definition.AttachmentRoot, canonical)
		if storeErr != nil {
			return agent.Definition{}, fmt.Errorf("create delegated Agent artifact Store: %w", storeErr)
		}
		if definition.Artifacts, err = sdktool.IdentifyToolArtifactStorage(store, capabilityIdentity("denova.task.tool_artifacts", request.Session.Key)); err != nil {
			return agent.Definition{}, err
		}
	}
	return definition, nil
}

func (rt *Runtime) bindChildTrace(ctx context.Context, request agent.PrepareRequest, options agentrun.Options, parent *cycleRegistration) (agentmiddleware.Middleware, error) {
	rt.mu.RLock()
	handle := rt.runs[request.Run.ID]
	rt.mu.RUnlock()
	if handle == nil {
		session, err := rt.agent.Session(ctx, request.Session.Key)
		if err != nil {
			return nil, err
		}
		run, found, err := session.AttachRun(ctx, request.Run.ID)
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, fmt.Errorf("delegated Run %q is unavailable for tracing", request.Run.ID)
		}
		trace := newRunTrace(run.ID())
		if parent != nil {
			parent.mu.RLock()
			parentTrace := parent.trace
			parent.mu.RUnlock()
			if parentTrace != nil {
				parentTrace.mu.Lock()
				trace.parentRunID = parentTrace.runID
				parentTrace.mu.Unlock()
			}
		}
		traceOptions := options
		traceOptions.SessionID = request.Session.Key.ID
		traceOptions.RootAgentName = request.Session.Key.Attributes["agent"]
		handle = rt.trackRun(session, run, &cycleRegistration{options: traceOptions, trace: trace}, "")
	}
	return agentmiddleware.IdentifyMiddleware(
		agentchat.NewPublicHostMiddleware(agentchat.ChatRequest{}, options, handle.registration),
		capabilityIdentity("denova.child_trace", request.Session.Key),
	), nil
}

type structuralDefinitionContextKey struct{}

type structuralDefinition struct {
	session    string
	commandID  string
	definition agent.Definition
}

func resolveStructuralDefinition(ctx context.Context, request agent.PrepareRequest) (agent.Definition, error) {
	prepared, ok := ctx.Value(structuralDefinitionContextKey{}).(structuralDefinition)
	if !ok {
		return agent.Definition{}, errors.New("Denova structural command has no prepared Definition")
	}
	key, err := agentsession.CanonicalKey(request.Session.Key)
	if err != nil {
		return agent.Definition{}, err
	}
	if prepared.session != key || prepared.commandID != request.Run.CommandID {
		return agent.Definition{}, errors.New("Denova structural command Definition binding changed")
	}
	return prepared.definition, nil
}

// ExecuteStructuralOperation applies one manual compaction mutation to the public Agent Session.
func (rt *Runtime) ExecuteStructuralOperation(ctx context.Context, cycle Cycle, spec agentstructural.Spec) (agentstructural.Result, error) {
	if !rt.ready() {
		return agentstructural.Result{}, ErrUnavailable
	}
	if err := agentexecution.ValidateIdempotencyKey(spec.CommandID); err != nil {
		return agentstructural.Result{}, fmt.Errorf("structural command_id is invalid: %w", err)
	}
	switch spec.Action {
	case agentstructural.Compact, agentstructural.Remove:
	default:
		return agentstructural.Result{}, fmt.Errorf("%w: unsupported structural action %q", agentschema.ErrInvalidInput, spec.Action)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cycle.Options = cycle.Options.Normalize(cycle.Options.Workspace)
	session, _, err := rt.openSession(ctx, cycle.Options)
	if err != nil {
		return agentstructural.Result{}, err
	}
	if cycle.Conversation == nil || cycle.Definition.Model == nil {
		return agentstructural.Result{}, errors.New("Denova structural command requires a prepared product conversation and Definition")
	}
	if err := loadCanonicalMessages(ctx, session, cycle.Conversation); err != nil {
		return agentstructural.Result{}, err
	}
	key, err := agentsession.CanonicalKey(session.Key())
	if err != nil {
		return agentstructural.Result{}, err
	}
	definition, err := rt.bindDefinition(ctx, agent.PrepareRequest{
		Session: agentschema.SessionView{Key: session.Key()}, Reason: agent.TurnReasonStructural,
		Run: agentschema.RunView{ID: spec.CommandID, CommandID: spec.CommandID, Cycle: 1},
	}, cycle, &cycleRegistration{cycle: &cycle, request: cycle.Request, options: cycle.Options})
	if err != nil {
		return agentstructural.Result{}, err
	}
	ctx = context.WithValue(ctx, structuralDefinitionContextKey{}, structuralDefinition{
		session: key, commandID: spec.CommandID, definition: definition,
	})
	slog.InfoContext(ctx, "[agent] prepared manual context operation from current product history",
		"session_namespace", session.Key().Namespace, "session_id", session.Key().ID,
		"command_id", spec.CommandID, "action", spec.Action)
	switch spec.Action {
	case agentstructural.Compact:
		result, err := session.Compact(ctx, sdkcompaction.CompactionRequest{
			Force: spec.Ref.Force, IdempotencyKey: spec.CommandID, ExpectedID: spec.Ref.CompactionID,
		})
		if err == nil && result.Changed {
			if display, ok := cycle.Conversation.(interface {
				AppendDisplayEvent(productsession.DisplayEvent) error
			}); ok {
				err = display.AppendDisplayEvent(productsession.DisplayEvent{
					ID: result.State.ID, Role: "context_compaction", Status: "success", Phase: "agent", Content: result.State.Summary,
				})
			}
		}
		projected := agentcompaction.Result{
			Triggered: result.Changed, Summary: result.State.Summary, Revision: result.State.Revision,
			TokensBefore: result.State.TokensBefore, TokensAfter: result.State.TokensAfter,
			SourceMessageCount: result.State.SourceMessageCount,
		}
		if !result.Changed {
			projected.SkippedReason = "no_progress"
		}
		return agentstructural.Result{Compaction: projected}, err
	case agentstructural.Remove:
		removed, err := session.RemoveCompaction(ctx, sdkcompaction.CompactionRemoveRequest{
			ID: spec.Ref.CompactionID, IdempotencyKey: spec.CommandID,
		})
		return agentstructural.Result{Removed: removed}, err
	default:
		return agentstructural.Result{}, fmt.Errorf("%w: structural action changed after validation", agentschema.ErrInvalidInput)
	}
}
