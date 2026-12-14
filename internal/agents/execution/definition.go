package execution

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	agentchat "denova/internal/agents/chat"
	agentcompaction "denova/internal/agents/context/compaction"
	agentstructural "denova/internal/agents/context/structural"
	agentconversation "denova/internal/agents/conversation"
	agentdelegation "denova/internal/agents/delegation"
	agentlifecycle "denova/internal/agents/lifecycle"
	agentrun "denova/internal/agents/run"
	productsession "denova/internal/agents/session"
	agenttool "denova/internal/agents/tool"
	agenttoolartifact "denova/internal/agents/toolartifact"
	"denova/internal/statistics"

	"github.com/alfredxw/denova/agent"
	agentcontext "github.com/alfredxw/denova/agent/context"
	sdkcompaction "github.com/alfredxw/denova/agent/context/compaction"
	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentmiddleware "github.com/alfredxw/denova/agent/engine/middleware"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
	sdktool "github.com/alfredxw/denova/agent/tool"
	publictools "github.com/alfredxw/denova/agent/tool/builtin"
)

type ChildDefinitionRequest struct {
	Parent   agentsession.Key
	Child    string
	HostData *agent.HostData
}

type ChildDefinition struct {
	Definition agent.Definition
	Workspace  string
}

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

type (
	inspectionRegContextKey        struct{}
	structuralDefinitionContextKey struct{}
	inspectionReg                  struct {
		session      string
		registration *cycleRegistration
	}
	structuralDefinition struct {
		session, commandID string
		definition         agent.Definition
	}
)

func (rt *Runtime) resolveDefinition(ctx context.Context, request agentlifecycle.DefinitionRequest) (agent.Definition, error) {
	if strings.HasPrefix(request.Agent.Session.Key.Namespace, "task.") {
		return rt.resolveTaskDefinition(ctx, request.Agent)
	}
	if request.Agent.Reason == agent.TurnReasonStructural {
		prepared, ok := ctx.Value(structuralDefinitionContextKey{}).(structuralDefinition)
		if !ok {
			return agent.Definition{}, errors.New("Denova structural command has no prepared Definition")
		}
		key, err := agentsession.CanonicalKey(request.Agent.Session.Key)
		if err != nil {
			return agent.Definition{}, err
		}
		if prepared.session != key || prepared.commandID != request.Agent.Run.CommandID {
			return agent.Definition{}, errors.New("Denova structural command Definition binding changed")
		}
		return prepared.definition, nil
	}
	if request.Agent.Reason == agent.TurnReasonGoalMutation {
		return agent.Definition{Goal: agentlifecycle.NewGoalManager()}, nil
	}
	data, err := agentlifecycle.DecodeTurnHostDataFromPrepare(request.Agent)
	if err != nil {
		return agent.Definition{}, err
	}
	commandID, inspection := firstNonEmpty(data.Caller.CommandID, request.Agent.Run.CommandID), agentexecution.IsInspection(ctx)
	var reg *cycleRegistration
	if inspection {
		if reg, err = inspectionRegistrationFromContext(ctx, request.Agent.Session.Key, data); err != nil {
			return agent.Definition{}, err
		}
	} else {
		reg = rt.registration(request.Agent.Session.Key, commandID)
	}
	cycle, routedOptions, routedEmit := reg.snapshotCycle()
	if cycle.Conversation == nil {
		if cycle, err = rt.restoreCycle(ctx, request.Binding, request.Agent, data, commandID, routedOptions, routedEmit); err != nil {
			return agent.Definition{}, err
		}
		if reg == nil {
			reg = &cycleRegistration{request: data.ChatRequest(), options: cycle.Options, commandKind: turnToCommand[data.Kind]}
			if !inspection {
				rt.rememberRegistration(request.Agent.Session.Key, commandID, reg)
			}
		}
		reg.mu.Lock()
		reg.cycle = &cycle
		if reg.commandKind == "" {
			reg.commandKind = turnToCommand[data.Kind]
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
		rt.setCycleRegistration(request.Agent.Run.ID, request.Agent.Run.Cycle, reg)
	}
	return definition, nil
}

func inspectionRegistrationFromContext(ctx context.Context, key agentsession.Key, data agentlifecycle.TurnHostData) (*cycleRegistration, error) {
	v, ok := ctx.Value(inspectionRegContextKey{}).(inspectionReg)
	if !ok || v.registration == nil || v.registration.cycle == nil {
		return nil, errors.New("Denova public Agent inspection has no ephemeral cycle registration")
	}
	canonical, err := agentsession.CanonicalKey(key)
	if err != nil {
		return nil, err
	}
	if canonical != v.session {
		return nil, errors.New("Denova public Agent inspection Session changed during preparation")
	}
	cycle := *v.registration.cycle
	if strings.TrimSpace(agentchat.CallerView(cycle.Request).CommandID) != strings.TrimSpace(data.Caller.CommandID) ||
		RequestSemanticFingerprint(cycle.Request) != RequestSemanticFingerprint(data.ChatRequest()) ||
		cycle.Request.InputVisibility != data.InputVisibility {
		return nil, errors.New("Denova public Agent inspection input does not match its ephemeral cycle")
	}
	return v.registration, nil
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
	cycle, routedOptions, _ := reg.snapshotCycle()
	if cycle.Conversation != nil {
		if caller := agentchat.CallerView(cycle.Request); caller.CommandID != commandID || caller.Message != request.Agent.Input.Text {
			return nil, errors.New("registered canonical input changed after acceptance")
		}
		options := cycle.Options.Normalize(cycle.Options.Workspace)
		committer, err := newConversationCommitter(cycle.Conversation, options, cycle.Request, projectorForRegistration(reg), false)
		if err != nil {
			return nil, err
		}
		boundary, err := agentlifecycle.NewConversationBoundary(agentlifecycle.ConversationBoundaryConfig{
			Conversation: cycle.Conversation, BookService: cycle.BookService, Request: cycle.Request, Options: options, Committer: committer,
			ContextIdentity:   capabilityIdentity("denova.admission_context", request.Agent.Session.Key),
			CanonicalIdentity: capabilityIdentity("denova.canonical", request.Agent.Session.Key),
		})
		if err != nil {
			return nil, err
		}
		return boundary.CanonicalAdapter(), nil
	}
	profile, err := rt.resolveProfile(request.Binding)
	if err != nil {
		return nil, err
	}
	inputProfile, ok := profile.(CanonicalInputProfile)
	if !ok {
		return nil, fmt.Errorf("%w: profile %q has no provider-free canonical input boundary", ErrProfileInvalid, profile.ID())
	}
	chatRequest, kind := data.ChatRequest(), turnToCommand[data.Kind]
	chatRequest.CommandID = commandID
	if kind == "" {
		return nil, fmt.Errorf("resolve Denova Agent canonical input: invalid turn kind %q", data.Kind)
	}
	if request.Agent.Input.Text != agentchat.CallerView(chatRequest).Message {
		return nil, errors.New("Denova Agent canonical input does not match its durable caller payload")
	}
	adapter, err := inputProfile.CanonicalInput(ctx, CanonicalInputRequest{
		Session: request.Agent.Session.Key, Identity: capabilityIdentity("denova.canonical", request.Agent.Session.Key),
		Binding: request.Binding, Kind: kind, CommandID: agentrun.CommandID(commandID),
		RunID: agentrun.OperationID(request.Agent.Run.ID), Cycle: request.Agent.Run.Cycle,
		Request: chatRequest, Options: mergeCycleRoute(optionsForBinding(request.Binding, data), routedOptions), Input: request.Agent.Input,
	})
	if err == nil && adapter == nil {
		err = fmt.Errorf("%w: profile %q returned no canonical input adapter", ErrProfileInvalid, profile.ID())
	}
	return adapter, err
}

func newConversationCommitter(conv agentchat.Conversation, options agentrun.Options, request agentchat.ChatRequest, projector *agentchat.PublicEventProjector, emitOutputCommitted bool) (agentlifecycle.ConversationCommitter, error) {
	switch c := conv.(type) {
	case *agentconversation.SessionConversation:
		cfg := agentlifecycle.SessionCommitterConfig{Conversation: c, Session: c.CanonicalSession(), Options: options, Request: request}
		if effect := options.InputCommitEffect; effect != nil {
			cfg.InputEffect = agentrun.InputCommitEffectFuncs{ApplyFunc: func(ctx context.Context, req agentrun.InputCommitEffectRequest) error {
				if err := effect.Apply(ctx, req); err != nil {
					return err
				}
				if projector != nil {
					projector.EmitProduct(agentrun.Event{Type: "workspace_change", Data: map[string]any{
						"project_id": options.ProjectID, "review_thread_id": options.ReviewThreadID, "action": "review_feedback_consumed",
					}})
				}
				return nil
			}}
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

func (rt *Runtime) bindDefinition(ctx context.Context, request agent.PrepareRequest, cycle Cycle, reg *cycleRegistration) (agent.Definition, error) {
	options := cycle.Options.Normalize(cycle.Options.Workspace)
	reg.mu.Lock()
	if reg.projector == nil || !reg.projectorBound {
		reg.projector, reg.projectorBound = agentchat.NewPublicEventProjector(cycle.Conversation, cycle.Request, options, reg.emit), true
	}
	projector, pendingStart, commandKind := reg.projector, reg.pendingRunStart, reg.commandKind
	reg.pendingRunStart, reg.request, reg.options = nil, cycle.Request, options
	reg.mu.Unlock()
	if pendingStart != nil {
		projector.ProjectRunStarted(pendingStart.runID, pendingStart.started.Cycle,
			firstNonEmpty(pendingStart.started.CommandID, cycle.Request.CommandID),
			firstNonEmpty(pendingStart.started.Delivery, string(commandKind)), pendingStart.started.StartedAt)
	}
	effectApplier, err := agentlifecycle.NewToolEffectApplier(rt.effects, options, reg.recordMutation)
	if err != nil {
		return agent.Definition{}, err
	}
	committer, err := newConversationCommitter(cycle.Conversation, options, cycle.Request, projector, true)
	if err != nil {
		return agent.Definition{}, err
	}
	idCfg := struct {
		Definition string
		Binding    agentsession.Key
	}{cycle.Definition.Key, request.Session.Key}
	boundary, err := agentlifecycle.NewConversationBoundary(agentlifecycle.ConversationBoundaryConfig{
		Conversation: cycle.Conversation, BookService: cycle.BookService, Request: cycle.Request, Options: options, Committer: committer,
		ContextIdentity:   capabilityIdentity("denova.context", idCfg),
		CanonicalIdentity: capabilityIdentity("denova.canonical", request.Session.Key),
		OnPrepared: func(prepared agentchat.AgentContextPreparation) {
			projector.ProjectPreparedContext(request.Run, prepared)
		},
		BeforeCommitOutput: func(commitCtx context.Context) error { return rt.waitRunProjection(commitCtx, request.Run.ID) },
		ProjectOutput: func(output agentcanonical.OutputCommitRequest) (*agentschema.Message, *agentcanonical.OutputProjection) {
			return agentchat.ProjectCanonicalOutput(cycle.Request, options, output)
		},
	})
	if err != nil {
		return agent.Definition{}, err
	}
	def := cycle.Definition
	def.Effects, def.AttachmentRoot, def.Execution.IdleTimeout = effectApplier, options.StateRoot, options.IdleTimeout
	if taskCatalog, ok := agentdelegation.AsCatalog(def.Tools); ok {
		if def.Tools, err = rt.bindDelegatedTools(ctx, request, def.Name, taskCatalog); err != nil {
			return agent.Definition{}, err
		}
	}
	if provider, ok := cycle.Conversation.(agentchat.ToolArtifactStoreProvider); ok {
		if store := provider.ToolArtifactStore(); store != nil {
			if def.Artifacts, err = sdktool.IdentifyToolArtifactStorage(store, capabilityIdentity("denova.tool_artifacts", idCfg)); err != nil {
				return agent.Definition{}, err
			}
		}
	}
	if def.Context, err = agentcontext.CombineContextSources(def.Context, boundary.ContextSource()); err != nil {
		return agent.Definition{}, fmt.Errorf("compose project and conversation ContextSources: %w", err)
	}
	def.Canonical = boundary.CanonicalAdapter()
	def.Permission = agentlifecycle.BindPermissionRuleStore(def.Permission, rt.permissionRuleStore.Load, rt.permissionRuleStore.Persist)
	var trace agentchat.PublicRunTraceBinder = reg
	if agentexecution.IsInspection(ctx) {
		trace = nil
	}
	def.Middlewares = append(def.Middlewares, agentmiddleware.IdentifyMiddleware(
		agentchat.NewPublicHostMiddleware(cycle.Request, options, trace),
		capabilityIdentity("denova.public_host", idCfg),
	))
	return def, nil
}

func (rt *Runtime) bindDelegatedTools(ctx context.Context, request agent.PrepareRequest, agentName string, taskCatalog *agentdelegation.Catalog) (sdktool.Toolset, error) {
	parentAttrs, err := agentdelegation.ParentAttributes(request.Session.Key)
	if err != nil {
		return nil, err
	}
	var childHostData *agent.HostData
	if request.Reason != agent.TurnReasonStructural {
		if childHostData, err = agentdelegation.BindRun(request.Run, prepareHostData(request)); err != nil {
			return nil, err
		}
	}
	children := taskCatalog.Children()
	candidates := make([]publictools.LocalTaskAgent, len(children))
	for i, child := range children {
		candidates[i] = publictools.LocalTaskAgent{
			Name: child.Name, Description: child.Description, Opener: rt.agent, Identity: child.Identity,
			Attributes: parentAttrs, LookupAttributes: parentAttrs, HostData: childHostData,
		}
	}
	parentSession, err := rt.agent.Session(ctx, request.Session.Key)
	if err != nil {
		return nil, fmt.Errorf("open parent Agent Session for delegated completion delivery: %w", err)
	}
	executor, err := publictools.NewLocalTasks(publictools.LocalTaskOptions{
		Parallelism: taskCatalog.Parallelism(), CompletionParent: parentSession, MaxResultBytes: taskCatalog.MaxResultBytes(),
		Self: publictools.TaskRef{Agent: agentName, Session: request.Session.Key.ID},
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
	h := rt.runs[runID]
	rt.mu.RUnlock()
	if h == nil || h.trace == nil {
		return
	}
	reg.mu.Lock()
	if reg.trace == nil {
		reg.trace = h.trace
	}
	reg.mu.Unlock()
}

func (rt *Runtime) restoreCycle(ctx context.Context, binding agentrun.RuntimeBinding, request agent.PrepareRequest, data agentlifecycle.TurnHostData, commandID string, routedOptions agentrun.Options, emit func(agentrun.Event)) (Cycle, error) {
	profile, err := rt.resolveProfile(binding)
	if err != nil {
		return Cycle{}, err
	}
	queued, ok := profile.(QueuedCycleProfile)
	if !ok {
		return Cycle{}, fmt.Errorf("%w: profile %q cannot restore a public Agent cycle", ErrCyclePreparationUnavailable, profile.ID())
	}
	chatRequest, kind := data.ChatRequest(), turnToCommand[data.Kind]
	chatRequest.CommandID = commandID
	if kind == "" {
		return Cycle{}, fmt.Errorf("restore Denova Agent cycle: invalid turn kind %q", data.Kind)
	}
	return queued.PrepareCycle(ctx, CycleRestoreRequest{
		Binding: binding, Kind: kind, CommandID: agentrun.CommandID(commandID),
		OperationID: agentrun.OperationID(request.Run.ID), Request: chatRequest,
		Options:  mergeCycleRoute(optionsForBinding(binding, data), routedOptions),
		Deferred: request.Reason != agent.TurnReasonStart, Emit: emit,
	})
}

func mergeCycleRoute(durable, routed agentrun.Options) agentrun.Options {
	durable.TaskID = firstNonEmpty(routed.TaskID, durable.TaskID)
	durable.RootAgentName = firstNonEmpty(routed.RootAgentName, durable.RootAgentName)
	durable.StateRoot = firstNonEmpty(routed.StateRoot, durable.StateRoot)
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
	ownership, err := agentdelegation.DecodeRunBinding(prepareHostData(request))
	if err != nil {
		return agent.Definition{}, err
	}
	child, err := rt.childDefinitions.PrepareChildDefinition(ctx, ChildDefinitionRequest{Parent: parent, Child: childName, HostData: ownership.HostData})
	if err != nil {
		return agent.Definition{}, err
	}
	def := child.Definition
	if def.Model == nil || def.Name != childName {
		return agent.Definition{}, errors.New("delegated Agent Definition does not match its durable selector")
	}
	data, err := agentlifecycle.DecodeTurnHostData(agent.Input{HostData: ownership.HostData})
	if err != nil {
		return agent.Definition{}, err
	}
	options := optionsForBinding(binding, data)
	reg := rt.registration(parent, data.Caller.CommandID)
	if reg != nil {
		_, options, _ = reg.snapshotCycle()
	}
	options.Workspace = child.Workspace
	if def.AttachmentRoot != "" {
		options.StateRoot = def.AttachmentRoot
	}
	if !agentexecution.IsInspection(ctx) {
		mw, err := rt.bindChildTrace(ctx, request, options, reg)
		if err != nil {
			return agent.Definition{}, fmt.Errorf("bind delegated Run trace: %w", err)
		}
		def.Middlewares = append(def.Middlewares, mw)
	}
	if def.Effects, err = agentlifecycle.NewToolEffectApplier(rt.effects, options, reg.recordMutation); err != nil {
		return agent.Definition{}, fmt.Errorf("bind delegated Agent Tool effects: %w", err)
	}
	def.Permission = agentlifecycle.BindPermissionRuleStore(def.Permission, rt.permissionRuleStore.Load, rt.permissionRuleStore.Persist)
	if strings.TrimSpace(def.AttachmentRoot) != "" {
		canonical, _ := agentsession.CanonicalKey(request.Session.Key)
		store, err := agenttoolartifact.NewStateStore(def.AttachmentRoot, canonical)
		if err != nil {
			return agent.Definition{}, fmt.Errorf("create delegated Agent artifact Store: %w", err)
		}
		if def.Artifacts, err = sdktool.IdentifyToolArtifactStorage(store, capabilityIdentity("denova.task.tool_artifacts", request.Session.Key)); err != nil {
			return agent.Definition{}, err
		}
	}
	return def, nil
}

func prepareHostData(req agent.PrepareRequest) *agent.HostData {
	if req.HostData != nil {
		return req.HostData
	}
	return req.Input.HostData
}

func (rt *Runtime) bindChildTrace(ctx context.Context, request agent.PrepareRequest, options agentrun.Options, parent *cycleRegistration) (agentmiddleware.Middleware, error) {
	rt.mu.RLock()
	handle := rt.runs[request.Run.ID]
	rt.mu.RUnlock()
	if handle == nil {
		sess, err := rt.agent.Session(ctx, request.Session.Key)
		if err != nil {
			return nil, err
		}
		run, found, err := sess.AttachRun(ctx, request.Run.ID)
		if err != nil || !found {
			if err == nil {
				err = fmt.Errorf("delegated Run %q is unavailable for tracing", request.Run.ID)
			}
			return nil, err
		}
		trace := newRunTrace(run.ID())
		if parent != nil {
			parent.mu.RLock()
			pt := parent.trace
			parent.mu.RUnlock()
			if pt != nil {
				pt.mu.Lock()
				trace.parentRunID = pt.runID
				pt.mu.Unlock()
			}
		}
		traceOpts := options
		traceOpts.SessionID, traceOpts.RootAgentName = request.Session.Key.ID, request.Session.Key.Attributes["agent"]
		handle = rt.trackRun(sess, run, &cycleRegistration{options: traceOpts, trace: trace}, "")
	}
	return agentmiddleware.IdentifyMiddleware(
		agentchat.NewPublicHostMiddleware(agentchat.ChatRequest{}, options, handle.registration),
		capabilityIdentity("denova.child_trace", request.Session.Key),
	), nil
}

func (rt *Runtime) ExecuteStructuralOperation(ctx context.Context, cycle Cycle, spec agentstructural.Spec) (agentstructural.Result, error) {
	if !rt.ready() {
		return agentstructural.Result{}, ErrUnavailable
	}
	if err := agentexecution.ValidateIdempotencyKey(spec.CommandID); err != nil {
		return agentstructural.Result{}, fmt.Errorf("structural command_id is invalid: %w", err)
	}
	if spec.Action != agentstructural.Compact && spec.Action != agentstructural.Remove {
		return agentstructural.Result{}, fmt.Errorf("%w: unsupported structural action %q", agentschema.ErrInvalidInput, spec.Action)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cycle.Options = cycle.Options.Normalize(cycle.Options.Workspace)
	sess, _, err := rt.openSession(ctx, cycle.Options)
	if err != nil {
		return agentstructural.Result{}, err
	}
	if cycle.Conversation == nil || cycle.Definition.Model == nil {
		return agentstructural.Result{}, errors.New("Denova structural command requires a prepared product conversation and Definition")
	}
	if err := loadCanonicalMessages(ctx, sess, cycle.Conversation); err != nil {
		return agentstructural.Result{}, err
	}
	key, err := agentsession.CanonicalKey(sess.Key())
	if err != nil {
		return agentstructural.Result{}, err
	}
	def, err := rt.bindDefinition(ctx, agent.PrepareRequest{
		Session: agentschema.SessionView{Key: sess.Key()}, Reason: agent.TurnReasonStructural,
		Run: agentschema.RunView{ID: spec.CommandID, CommandID: spec.CommandID, Cycle: 1},
	}, cycle, &cycleRegistration{cycle: &cycle, request: cycle.Request, options: cycle.Options})
	if err != nil {
		return agentstructural.Result{}, err
	}
	ctx = context.WithValue(ctx, structuralDefinitionContextKey{}, structuralDefinition{key, spec.CommandID, def})
	slog.InfoContext(ctx, "[agent] prepared manual context operation from current product history",
		"session_namespace", sess.Key().Namespace, "session_id", sess.Key().ID, "command_id", spec.CommandID, "action", spec.Action)
	if spec.Action == agentstructural.Remove {
		removed, err := sess.RemoveCompaction(ctx, sdkcompaction.CompactionRemoveRequest{ID: spec.Ref.CompactionID, IdempotencyKey: spec.CommandID})
		return agentstructural.Result{Removed: removed}, err
	}
	res, err := sess.Compact(ctx, sdkcompaction.CompactionRequest{Force: spec.Ref.Force, IdempotencyKey: spec.CommandID, ExpectedID: spec.Ref.CompactionID})
	if err == nil && res.Changed {
		if display, ok := cycle.Conversation.(interface {
			AppendDisplayEvent(productsession.DisplayEvent) error
		}); ok {
			err = display.AppendDisplayEvent(productsession.DisplayEvent{
				ID: res.State.ID, Role: "context_compaction", Status: "success", Phase: "agent", Content: res.State.Summary,
			})
		}
	}
	projected := agentcompaction.Result{
		Triggered: res.Changed, Summary: res.State.Summary, Revision: res.State.Revision,
		TokensBefore: res.State.TokensBefore, TokensAfter: res.State.TokensAfter, SourceMessageCount: res.State.SourceMessageCount,
	}
	if !res.Changed {
		projected.SkippedReason = "no_progress"
	}
	return agentstructural.Result{Compaction: projected}, err
}

// --- Run trace ledger projection ---

type runTrace struct {
	mu                              sync.Mutex
	runID, parentRunID              string
	ledger                          *agentrun.Ledger
	rootSpan                        *agentrun.Span
	observer                        *agentrun.Observer
	openAttempted, finished, closed bool
	modelCallCount                  int
	toolArgsBytes                   map[string]int
	childRuns                       map[string]string
}

func newRunTrace(runID string) *runTrace {
	return &runTrace{runID: strings.TrimSpace(runID), toolArgsBytes: map[string]int{}, childRuns: map[string]string{}}
}

func (reg *cycleRegistration) ensureTrace(runID string) *runTrace {
	if reg == nil {
		return newRunTrace(runID)
	}
	reg.mu.Lock()
	if reg.trace == nil {
		reg.trace = newRunTrace(runID)
	}
	t := reg.trace
	reg.mu.Unlock()
	t.mu.Lock()
	if t.runID == "" {
		t.runID = strings.TrimSpace(runID)
	}
	t.mu.Unlock()
	return t
}

func (reg *cycleRegistration) BindPublicRunTrace(ctx context.Context, runID string) context.Context {
	if reg == nil {
		return ctx
	}
	t := reg.ensureTrace(runID)
	_, options, _ := reg.snapshotCycle()
	ctx = statistics.WithProject(ctx, options.StateRoot)
	t.mu.Lock()
	if err := t.openLocked(options); err != nil {
		t.mu.Unlock()
		slog.WarnContext(ctx, "[agent-public-runtime] bind run trace failed", "run_id", runID, "error", err)
		return ctx
	}
	ledger, observer := t.ledger, t.observer
	var rootSpanID string
	if t.rootSpan != nil {
		rootSpanID = t.rootSpan.SpanID()
	}
	t.mu.Unlock()
	if ledger == nil || observer == nil {
		return ctx
	}
	return agentrun.ContextWithObserver(agentrun.ContextWithRunTrace(ctx, ledger.ID(), ledger, rootSpanID), observer)
}

func (t *runTrace) record(reg *cycleRegistration, event agentevent.Event) error {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.finished || t.closed {
		return nil
	}
	_, options, _ := reg.snapshotCycle()
	if err := t.openLocked(options); err != nil || t.ledger == nil {
		return err
	}
	switch p := event.Payload.(type) {
	case agentevent.NestedEvent:
		return t.recordChildRun(agentrun.RunTraceReference{ID: p.Child.RunID, SessionID: p.SessionID, AgentName: p.Source.Name, ParentCallID: p.ParentCallID})
	case agentevent.RunAccepted:
		return t.ledger.Record("run_started", map[string]any{"phase": "accepted", "command_id": p.CommandID})
	case agentevent.RunStarted:
		return t.ledger.Record("agent_cycle", map[string]any{"phase": "started", "count": p.Cycle})
	case agentevent.ModelCompleted:
		t.modelCallCount++
		if t.observer != nil && t.observer.LLMSpanCount() >= t.modelCallCount {
			return nil
		}
		now, cached := time.Now().UTC(), p.Usage.PromptTokenDetails.CachedTokens
		attrs := map[string]any{
			"source": p.Source.Name, "finish_reason": p.FinishReason,
			"prompt_tokens": p.Usage.PromptTokens, "cached_prompt_tokens": cached,
			"uncached_prompt_tokens": max(p.Usage.PromptTokens-cached, 0), "completion_tokens": p.Usage.CompletionTokens,
			"reasoning_tokens": p.Usage.CompletionTokensDetails.ReasoningTokens, "total_tokens": p.Usage.TotalTokens,
		}
		if cw := p.Usage.PromptTokenDetails.CacheWriteTokens; cw > 0 {
			attrs["cache_write_prompt_tokens"] = cw
		}
		return t.ledger.RecordTraceSpan(agentrun.TraceSpanRecord{
			TraceID: t.runID, SpanID: fmt.Sprintf("model-%d", t.modelCallCount),
			Name: "llm_call", Status: "success", StartedAt: now, EndedAt: now, Attrs: attrs,
		})
	case agentevent.ToolStarted:
		if t.observer != nil && t.observer.HasToolDecision(p.CallID, p.Name) {
			return nil
		}
		complete, source, desc := true, sdktool.ToolSourceOther, sdktool.ToolDescriptor{}
		t.toolArgsBytes[p.CallID] = len(p.Arguments)
		if p.Descriptor != nil {
			source, desc = sdktool.ToolSource(p.Descriptor.Source), *p.Descriptor
		}
		return t.ledger.RecordToolDecision(agenttool.Decision{
			ToolName: p.Name, ProviderCallID: firstNonEmpty(p.ProviderCallID, p.CallID), ExecutionID: p.CallID,
			Source: source, Capability: desc.Capability, Action: "allowed", MutationScope: desc.MutationScope,
			PostCheck: desc.PostCheck, Descriptor: desc, ArgsBytes: len(p.Arguments), ArgsComplete: &complete,
		})
	case agentevent.ToolFinished:
		if (p.Name == "send" || p.Name == "task") && p.Projection != nil {
			for _, child := range agentrun.TaskRunTraceReferences(p.Projection.ModelContent) {
				child.ParentCallID = p.CallID
				if err := t.recordChildRun(child); err != nil {
					return err
				}
			}
		}
		if t.observer != nil && t.observer.HasToolExecution(p.CallID, p.Name) {
			return nil
		}
		status := "success"
		rec := agenttool.ExecutionRecord{ToolName: p.Name, ProviderCallID: firstNonEmpty(p.ProviderCallID, p.CallID), ExecutionID: p.CallID}
		if p.Descriptor != nil {
			rec.Descriptor = *p.Descriptor
		}
		if argsBytes, ok := t.toolArgsBytes[p.CallID]; ok {
			complete := true
			rec.ArgsBytes, rec.ArgsComplete = argsBytes, &complete
			delete(t.toolArgsBytes, p.CallID)
		}
		if proj := p.Projection; proj != nil {
			status, rec.SyntheticReason = string(proj.Status), string(proj.SyntheticReason)
			rec.OriginalBytes, rec.ReturnedBytes = proj.Metadata.OriginalModelBytes, proj.Metadata.ReturnedModelBytes
			rec.Truncated = proj.Metadata.ModelTruncated || proj.Metadata.DisplayTruncated
			rec.Target, rec.IdempotencyKey = proj.Metadata.Target, proj.Metadata.IdempotencyKey
		} else if p.IsError {
			status = "error"
		}
		rec.Status = status
		if status != "success" {
			rec.Error = "tool execution failed"
		}
		return t.ledger.RecordToolExecution(rec)
	case agentevent.RunSettled:
		t.finished = true
		status := map[agent.ResultStatus]string{agentschema.ResultCompleted: "success", agentschema.ResultAborted: "aborted", agentschema.ResultBlocked: "blocked"}[p.Status]
		if status == "" {
			status = "error"
		}
		if t.rootSpan != nil {
			t.rootSpan.Finish(status, nil)
		}
		return t.ledger.RecordFinish(status, p.Reason, 0)
	}
	return nil
}

func (t *runTrace) openLocked(options agentrun.Options) error {
	if t == nil || t.ledger != nil || t.openAttempted || t.runID == "" {
		return nil
	}
	t.openAttempted = true
	ledger, err := agentrun.NewLedgerForRun(options.Workspace, agentrun.DefaultLoopPolicy().RunLedger, options, t.runID)
	if err != nil || ledger == nil {
		return err
	}
	t.ledger = ledger
	if t.parentRunID != "" {
		if err := ledger.Record("parent_run", map[string]any{"id": t.parentRunID}); err != nil {
			return err
		}
	}
	t.rootSpan = agentrun.StartRootTraceSpan(ledger, map[string]any{"project_id": options.ProjectID, "agent_kind": options.AgentKind, "mode": options.Mode})
	var rootSpanID string
	if t.rootSpan != nil {
		rootSpanID = t.rootSpan.SpanID()
	}
	t.observer = agentrun.NewObserverWithIdentity(ledger, rootSpanID, t.runID, options.SessionID, options.ReviewThreadID)
	return nil
}

func (t *runTrace) recordChildRun(child agentrun.RunTraceReference) error {
	if callID, exists := t.childRuns[child.ID]; exists && (callID != "" || child.ParentCallID == "") {
		return nil
	}
	if err := t.ledger.Record("child_run", map[string]any{"id": child.ID, "session_id": child.SessionID, "agent_name": child.AgentName, "parent_call_id": child.ParentCallID}); err != nil {
		return err
	}
	t.childRuns[child.ID] = child.ParentCallID
	return nil
}

func (t *runTrace) close() error {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ledger == nil || t.closed {
		return nil
	}
	t.closed = true
	if !t.finished {
		if t.rootSpan != nil {
			t.rootSpan.Finish("error", nil)
		}
		if err := t.ledger.RecordFinish("error", "public Agent event stream closed before settlement", 0); err != nil {
			_ = t.ledger.Close()
			return err
		}
	}
	return t.ledger.Close()
}
