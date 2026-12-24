package execution

import (
	"cmp"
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

type (
	ChildDefinitionRequest struct {
		Parent   agentsession.Key
		Child    string
		HostData *agent.HostData
	}
	ChildDefinition struct {
		Definition agent.Definition
		Workspace  string
	}
	ChildDefinitionResolverFunc    func(context.Context, ChildDefinitionRequest) (ChildDefinition, error)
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
	runTrace struct {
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
)

var traceSettledStatus = map[agent.ResultStatus]string{
	agentschema.ResultCompleted: "success", agentschema.ResultAborted: "aborted", agentschema.ResultBlocked: "blocked",
}

func (rt *Runtime) resolveDefinition(ctx context.Context, req agentlifecycle.DefinitionRequest) (def agent.Definition, err error) {
	if strings.HasPrefix(req.Agent.Session.Key.Namespace, "task.") {
		return rt.resolveTaskDefinition(ctx, req.Agent)
	}
	switch req.Agent.Reason {
	case agent.TurnReasonStructural:
		prepared, ok := ctx.Value(structuralDefinitionContextKey{}).(structuralDefinition)
		if !ok {
			return def, errors.New("Denova structural command has no prepared Definition")
		}
		if key, err := agentsession.CanonicalKey(req.Agent.Session.Key); err != nil {
			return def, err
		} else if prepared.session != key || prepared.commandID != req.Agent.Run.CommandID {
			return def, errors.New("Denova structural command Definition binding changed")
		}
		return prepared.definition, nil
	case agent.TurnReasonGoalMutation:
		return agent.Definition{Goal: agentlifecycle.NewGoalManager()}, nil
	}
	data, commandID, inspection, reg, err := rt.prepareTurnContext(ctx, req.Agent, true)
	if err != nil {
		return def, err
	}
	cycle, routedOptions, routedEmit := reg.snapshotCycle()
	if cycle.Conversation == nil {
		if cycle, err = rt.restoreCycle(ctx, req.Binding, req.Agent, data, commandID, routedOptions, routedEmit); err != nil {
			return def, err
		}
		if reg == nil {
			reg = &cycleRegistration{request: data.ChatRequest(), options: cycle.Options, commandKind: turnToCommand[data.Kind]}
			if !inspection {
				rt.putRegistration(req.Agent.Session.Key, commandID, reg, true)
			}
		}
	}
	if cycle.Definition.Model == nil {
		return def, errors.New("Denova public Agent cycle has no Definition")
	}
	var trace *runTrace
	if !inspection {
		if h := rt.runHandle(req.Agent.Run.ID); h != nil {
			trace = h.trace
		}
	}
	if def, err = rt.bindDefinition(ctx, req.Agent, cycle, reg, turnToCommand[data.Kind], trace); err == nil && !inspection {
		rt.setCycleRegistration(req.Agent.Run.ID, req.Agent.Run.Cycle, reg)
	}
	return def, err
}
func (rt *Runtime) prepareTurnContext(ctx context.Context, req agent.PrepareRequest, allowInspect bool) (data agentlifecycle.TurnHostData, commandID string, inspection bool, reg *cycleRegistration, err error) {
	if data, err = agentlifecycle.DecodeTurnHostDataFromPrepare(req); err != nil {
		return
	}
	commandID = firstNonEmpty(data.Caller.CommandID, req.Run.CommandID)
	if !allowInspect || !agentexecution.IsInspection(ctx) {
		return data, commandID, false, rt.registration(req.Session.Key, commandID), nil
	}
	v, ok := ctx.Value(inspectionRegContextKey{}).(inspectionReg)
	if !ok || v.registration == nil || v.registration.cycle == nil {
		return data, commandID, true, nil, errors.New("Denova public Agent inspection has no ephemeral cycle registration")
	}
	if canonical, err := agentsession.CanonicalKey(req.Session.Key); err != nil || canonical != v.session {
		return data, commandID, true, nil, cmp.Or(err, errors.New("Denova public Agent inspection Session changed during preparation"))
	}
	cycle := *v.registration.cycle
	if strings.TrimSpace(agentchat.CallerView(cycle.Request).CommandID) != strings.TrimSpace(data.Caller.CommandID) ||
		RequestSemanticFingerprint(cycle.Request) != RequestSemanticFingerprint(data.ChatRequest()) ||
		cycle.Request.InputVisibility != data.InputVisibility {
		return data, commandID, true, nil, errors.New("Denova public Agent inspection input does not match its ephemeral cycle")
	}
	return data, commandID, true, v.registration, nil
}
func (rt *Runtime) resolveCanonicalInput(ctx context.Context, req agentlifecycle.DefinitionRequest) (agentcanonical.CanonicalAdapter, error) {
	if strings.HasPrefix(req.Agent.Session.Key.Namespace, "task.") {
		return nil, nil
	}
	data, commandID, _, reg, err := rt.prepareTurnContext(ctx, req.Agent, false)
	if err != nil {
		return nil, err
	}
	cycle, routedOptions, _ := reg.snapshotCycle()
	if cycle.Conversation != nil {
		if caller := agentchat.CallerView(cycle.Request); caller.CommandID != commandID || caller.Message != req.Agent.Input.Text {
			return nil, errors.New("registered canonical input changed after acceptance")
		}
		boundary, err := rt.newConversationBoundary(cycle, cycle.Options.Normalize(cycle.Options.Workspace), reg.getProjector(), false, capabilityIdentity("denova.admission_context", req.Agent.Session.Key), req.Agent.Session.Key, "", nil)
		if err != nil {
			return nil, err
		}
		return boundary.CanonicalAdapter(), nil
	}
	profile, chatReq, kind, opts, err := rt.decodeRestoreInputs(req.Binding, data, commandID, routedOptions)
	if err != nil {
		return nil, err
	}
	if req.Agent.Input.Text != agentchat.CallerView(chatReq).Message {
		return nil, errors.New("Denova Agent canonical input does not match its durable caller payload")
	}
	adapter, err := profile.(canonicalInputProfile).CanonicalInput(ctx, CanonicalInputRequest{
		Session: req.Agent.Session.Key, Identity: capabilityIdentity("denova.canonical", req.Agent.Session.Key), Binding: req.Binding,
		Kind: kind, CommandID: agentrun.CommandID(commandID), RunID: agentrun.OperationID(req.Agent.Run.ID), Cycle: req.Agent.Run.Cycle,
		Request: chatReq, Options: opts, Input: req.Agent.Input,
	})
	if err == nil && adapter == nil {
		err = fmt.Errorf("%w: profile %q returned no canonical input adapter", ErrProfileInvalid, profile.ID())
	}
	return adapter, err
}
func (rt *Runtime) decodeRestoreInputs(binding agentrun.RuntimeBinding, data agentlifecycle.TurnHostData, commandID string, routed agentrun.Options) (profile Profile, chatReq agentchat.ChatRequest, kind CommandKind, opts agentrun.Options, err error) {
	id, err := binding.ProfileID()
	if err != nil {
		return
	}
	if profile = rt.profiles[ProfileID(strings.TrimSpace(id))]; profile == nil {
		return nil, chatReq, "", opts, fmt.Errorf("%w: %q", ErrProfileNotFound, strings.TrimSpace(id))
	}
	if chatReq, kind = data.ChatRequest(), turnToCommand[data.Kind]; kind == "" {
		return nil, chatReq, "", opts, fmt.Errorf("invalid turn kind %q", data.Kind)
	}
	chatReq.CommandID = commandID
	return profile, chatReq, kind, mergeCycleRoute(optionsForBinding(binding, data), routed), nil
}
func hostMiddleware(req agentchat.ChatRequest, opts agentrun.Options, trace agentchat.PublicRunTraceBinder, kind string, idVal any) agentmiddleware.Middleware {
	return agentmiddleware.IdentifyMiddleware(agentchat.NewPublicHostMiddleware(req, opts, trace), capabilityIdentity(kind, idVal))
}
func (rt *Runtime) newConversationBoundary(cycle Cycle, options agentrun.Options, projector *agentchat.PublicEventProjector, forRun bool, ctxID agentschema.CapabilityIdentity, sessionKey agentsession.Key, runID string, onPrepared func(agentchat.AgentContextPreparation)) (*agentlifecycle.ConversationBoundary, error) {
	var committer agentlifecycle.ConversationCommitter
	var err error
	switch c := cycle.Conversation.(type) {
	case *agentconversation.SessionConversation:
		cfg := agentlifecycle.SessionCommitterConfig{Conversation: c, Session: c.CanonicalSession(), Options: options, Request: cycle.Request}
		if effect := options.InputCommitEffect; effect != nil {
			cfg.InputEffect = agentrun.InputCommitEffectFuncs{ApplyFunc: func(ctx context.Context, req agentrun.InputCommitEffectRequest) error {
				if err := effect.Apply(ctx, req); err != nil {
					return err
				}
				if projector != nil {
					projector.EmitProduct(agentrun.Event{Type: "workspace_change", Data: map[string]any{"project_id": options.ProjectID, "review_thread_id": options.ReviewThreadID, "action": "review_feedback_consumed"}})
				}
				return nil
			}}
		}
		if forRun {
			cfg.OnOutputCommitted = func(messageID, rID string, cycleNum int) {
				projector.EmitProduct(agentrun.Event{Type: "agent_output_committed", Data: map[string]any{"message_id": messageID, "run_id": rID, "agent_cycle": cycleNum}})
			}
		}
		committer, err = agentlifecycle.NewSessionConversationCommitter(cfg)
	case agentlifecycle.ConversationCommitterProvider:
		committer, err = c.NewAgentConversationCommitter(options)
	default:
		return nil, fmt.Errorf("Denova conversation %T has no public canonical committer", cycle.Conversation)
	}
	if err != nil {
		return nil, err
	}
	cfg := agentlifecycle.ConversationBoundaryConfig{
		Conversation: cycle.Conversation, BookService: cycle.BookService, Request: cycle.Request, Options: options, Committer: committer,
		ContextIdentity: ctxID, CanonicalIdentity: capabilityIdentity("denova.canonical", sessionKey), OnPrepared: onPrepared,
	}
	if forRun {
		cfg.BeforeCommitOutput = func(commitCtx context.Context) error { return rt.waitRunProjection(commitCtx, runID) }
		cfg.ProjectOutput = func(output agentcanonical.OutputCommitRequest) (*agentschema.Message, *agentcanonical.OutputProjection) {
			return agentchat.ProjectCanonicalOutput(cycle.Request, options, output)
		}
	}
	return agentlifecycle.NewConversationBoundary(cfg)
}
func (rt *Runtime) bindDefinition(ctx context.Context, req agent.PrepareRequest, cycle Cycle, reg *cycleRegistration, fallbackKind CommandKind, runTr *runTrace) (agent.Definition, error) {
	options := cycle.Options.Normalize(cycle.Options.Workspace)
	reg.mu.Lock()
	if reg.projector == nil {
		reg.projector = agentchat.NewPublicEventProjector(cycle.Conversation, cycle.Request, options, reg.emit)
	}
	reg.cycle, reg.commandKind, reg.trace = cmp.Or(reg.cycle, &cycle), cmp.Or(reg.commandKind, fallbackKind), cmp.Or(reg.trace, runTr)
	projector, pendingRunID, pendingStart, commandKind := reg.projector, reg.pendingRunID, reg.pendingStart, reg.commandKind
	reg.pendingRunID, reg.pendingStart, reg.request, reg.options = "", nil, cycle.Request, options
	reg.mu.Unlock()
	if pendingStart != nil {
		emitRunStarted(projector, pendingRunID, *pendingStart, cycle.Request.CommandID, commandKind)
	}
	idCfg := struct {
		Definition string
		Binding    agentsession.Key
	}{cycle.Definition.Key, req.Session.Key}
	boundary, err := rt.newConversationBoundary(cycle, options, projector, true, capabilityIdentity("denova.context", idCfg), req.Session.Key, req.Run.ID,
		func(prepared agentchat.AgentContextPreparation) { projector.ProjectPreparedContext(req.Run, prepared) })
	if err != nil {
		return agent.Definition{}, err
	}
	def := cycle.Definition
	def.AttachmentRoot, def.Execution.IdleTimeout = options.StateRoot, options.IdleTimeout
	var artifactStore sdktool.ToolArtifactBackend
	if provider, ok := cycle.Conversation.(agentchat.ToolArtifactStoreProvider); ok {
		artifactStore = provider.ToolArtifactStore()
	}
	if err := rt.bindToolRuntime(&def, options, reg, artifactStore, "denova.tool_artifacts", idCfg); err != nil {
		return agent.Definition{}, err
	}
	if taskCatalog, ok := agentdelegation.AsCatalog(def.Tools); ok {
		if def.Tools, err = rt.bindDelegatedTools(ctx, req, def.Name, taskCatalog); err != nil {
			return agent.Definition{}, err
		}
	}
	if def.Context, err = agentcontext.CombineContextSources(def.Context, boundary.ContextSource()); err != nil {
		return agent.Definition{}, fmt.Errorf("compose project and conversation ContextSources: %w", err)
	}
	def.Canonical = boundary.CanonicalAdapter()
	var trace agentchat.PublicRunTraceBinder = reg
	if agentexecution.IsInspection(ctx) {
		trace = nil
	}
	def.Middlewares = append(def.Middlewares, hostMiddleware(cycle.Request, options, trace, "denova.public_host", idCfg))
	return def, nil
}
func (rt *Runtime) bindToolRuntime(def *agent.Definition, options agentrun.Options, reg *cycleRegistration, artifacts sdktool.ToolArtifactBackend, artifactKind string, idVal any) (err error) {
	if def.Effects, err = agentlifecycle.NewToolEffectApplier(rt.effects, options, reg.recordMutation); err != nil {
		return err
	}
	def.Permission = agentlifecycle.BindPermissionRuleStore(def.Permission, rt.permissionRuleStore.Load, rt.permissionRuleStore.Persist)
	if artifacts != nil {
		def.Artifacts, err = sdktool.IdentifyToolArtifactStorage(artifacts, capabilityIdentity(artifactKind, idVal))
	}
	return err
}
func (rt *Runtime) bindDelegatedTools(ctx context.Context, req agent.PrepareRequest, agentName string, taskCatalog *agentdelegation.Catalog) (sdktool.Toolset, error) {
	parentAttrs, err := agentdelegation.ParentAttributes(req.Session.Key)
	if err != nil {
		return nil, err
	}
	var childHostData *agent.HostData
	if req.Reason != agent.TurnReasonStructural {
		if childHostData, err = agentdelegation.BindRun(req.Run, cmp.Or(req.HostData, req.Input.HostData)); err != nil {
			return nil, err
		}
	}
	children := taskCatalog.Children()
	candidates := make([]publictools.LocalTaskAgent, len(children))
	for i, c := range children {
		candidates[i] = publictools.LocalTaskAgent{Name: c.Name, Description: c.Description, Opener: rt.agent, Identity: c.Identity, Attributes: parentAttrs, LookupAttributes: parentAttrs, HostData: childHostData}
	}
	parentSession, err := rt.agent.Session(ctx, req.Session.Key)
	if err != nil {
		return nil, fmt.Errorf("open parent Agent Session for delegated completion delivery: %w", err)
	}
	executor, err := publictools.NewLocalTasks(publictools.LocalTaskOptions{
		Parallelism: taskCatalog.Parallelism(), CompletionParent: parentSession, MaxResultBytes: taskCatalog.MaxResultBytes(),
		Self: publictools.TaskRef{Agent: agentName, Session: req.Session.Key.ID},
	}, candidates...)
	if err != nil {
		return nil, fmt.Errorf("bind delegated Agent executor: %w", err)
	}
	if req.Reason != agent.TurnReasonStructural {
		if err = executor.ReconcileTaskCompletions(ctx); err != nil {
			return nil, fmt.Errorf("reconcile delegated Agent completions: %w", err)
		}
	}
	return taskCatalog.Bind(executor)
}
func (rt *Runtime) restoreCycle(ctx context.Context, binding agentrun.RuntimeBinding, req agent.PrepareRequest, data agentlifecycle.TurnHostData, commandID string, routed agentrun.Options, emit func(agentrun.Event)) (Cycle, error) {
	profile, chatReq, kind, opts, err := rt.decodeRestoreInputs(binding, data, commandID, routed)
	if err != nil {
		return Cycle{}, err
	}
	return profile.(QueuedCycleProfile).PrepareCycle(ctx, CycleRestoreRequest{
		Binding: binding, Kind: kind, CommandID: agentrun.CommandID(commandID), OperationID: agentrun.OperationID(req.Run.ID),
		Request: chatReq, Options: opts, Deferred: req.Reason != agent.TurnReasonStart, Emit: emit,
	})
}
func mergeCycleRoute(durable, routed agentrun.Options) agentrun.Options {
	durable.TaskID, durable.RootAgentName, durable.StateRoot = firstNonEmpty(routed.TaskID, durable.TaskID), firstNonEmpty(routed.RootAgentName, durable.RootAgentName), firstNonEmpty(routed.StateRoot, durable.StateRoot)
	durable.IdleTimeout, durable.ToolResultMaxBytes = cmp.Or(routed.IdleTimeout, durable.IdleTimeout), cmp.Or(routed.ToolResultMaxBytes, durable.ToolResultMaxBytes)
	if routed.OnMutationsVerified != nil {
		durable.OnMutationsVerified = routed.OnMutationsVerified
	}
	if routed.InputCommitEffect != nil {
		durable.InputCommitEffect = routed.InputCommitEffect
	}
	return durable.Normalize(durable.Workspace)
}
func (rt *Runtime) resolveTaskDefinition(ctx context.Context, req agent.PrepareRequest) (def agent.Definition, err error) {
	parent, err1 := agentdelegation.ParentSession(req.Session.Key)
	childName, err2 := agentdelegation.ChildName(req.Session.Key)
	if err = cmp.Or(err1, err2); err != nil {
		return
	}
	binding, err := agentrun.RuntimeBindingFromAgentSessionKey(parent)
	if err != nil {
		return def, fmt.Errorf("resolve delegated parent binding: %w", err)
	}
	if rt.childDefinitions == nil {
		profileID, _ := binding.ProfileID()
		return def, fmt.Errorf("%w: profile %q cannot rebuild delegated Agents", ErrCyclePreparationUnavailable, profileID)
	}
	ownership, err := agentdelegation.DecodeRunBinding(cmp.Or(req.HostData, req.Input.HostData))
	if err != nil {
		return
	}
	child, err := rt.childDefinitions(ctx, ChildDefinitionRequest{parent, childName, ownership.HostData})
	if err != nil {
		return
	}
	if def = child.Definition; def.Model == nil || def.Name != childName {
		return agent.Definition{}, errors.New("delegated Agent Definition does not match its durable selector")
	}
	data, err := agentlifecycle.DecodeTurnHostData(agent.Input{HostData: ownership.HostData})
	if err != nil {
		return agent.Definition{}, err
	}
	options, reg := optionsForBinding(binding, data), rt.registration(parent, data.Caller.CommandID)
	if reg != nil {
		_, options, _ = reg.snapshotCycle()
	}
	options.Workspace, options.StateRoot = child.Workspace, cmp.Or(def.AttachmentRoot, options.StateRoot)
	if !agentexecution.IsInspection(ctx) {
		mw, err := rt.bindChildTrace(ctx, req, options, reg)
		if err != nil {
			return agent.Definition{}, fmt.Errorf("bind delegated Run trace: %w", err)
		}
		def.Middlewares = append(def.Middlewares, mw)
	}
	var store sdktool.ToolArtifactBackend
	if strings.TrimSpace(def.AttachmentRoot) != "" {
		canonical, _ := agentsession.CanonicalKey(req.Session.Key)
		if store, err = agenttoolartifact.NewStateStore(def.AttachmentRoot, canonical); err != nil {
			return agent.Definition{}, fmt.Errorf("create delegated Agent artifact Store: %w", err)
		}
	}
	return def, rt.bindToolRuntime(&def, options, reg, store, "denova.task.tool_artifacts", req.Session.Key)
}
func (rt *Runtime) bindChildTrace(ctx context.Context, req agent.PrepareRequest, options agentrun.Options, parent *cycleRegistration) (agentmiddleware.Middleware, error) {
	handle := rt.runHandle(req.Run.ID)
	if handle == nil {
		sess, err := rt.agent.Session(ctx, req.Session.Key)
		if err != nil {
			return nil, err
		}
		run, found, err := sess.AttachRun(ctx, req.Run.ID)
		if err != nil || !found {
			return nil, cmp.Or(err, fmt.Errorf("delegated Run %q is unavailable for tracing", req.Run.ID))
		}
		trace, traceOpts := newRunTrace(run.ID()), options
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
		traceOpts.SessionID, traceOpts.RootAgentName = req.Session.Key.ID, req.Session.Key.Attributes["agent"]
		handle = rt.trackRun(sess, run, &cycleRegistration{options: traceOpts, trace: trace}, "")
	}
	return hostMiddleware(agentchat.ChatRequest{}, options, handle.registration, "denova.child_trace", req.Session.Key), nil
}
func (rt *Runtime) ExecuteStructuralOperation(ctx context.Context, cycle Cycle, spec agentstructural.Spec) (out agentstructural.Result, err error) {
	if !rt.ready() {
		return out, ErrUnavailable
	}
	if err = agentexecution.ValidateIdempotencyKey(spec.CommandID); err != nil {
		return out, fmt.Errorf("structural command_id is invalid: %w", err)
	}
	if spec.Action != agentstructural.Compact && spec.Action != agentstructural.Remove {
		return out, fmt.Errorf("%w: unsupported structural action %q", agentschema.ErrInvalidInput, spec.Action)
	}
	ctx, cycle.Options = cmp.Or(ctx, context.Background()), cycle.Options.Normalize(cycle.Options.Workspace)
	sess, _, err := rt.openSession(ctx, cycle.Options)
	if err != nil {
		return
	}
	if cycle.Conversation == nil || cycle.Definition.Model == nil {
		return out, errors.New("Denova structural command requires a prepared product conversation and Definition")
	}
	if err = loadCanonicalMessages(ctx, sess, cycle.Conversation); err != nil {
		return
	}
	key, err := agentsession.CanonicalKey(sess.Key())
	if err != nil {
		return
	}
	def, err := rt.bindDefinition(ctx, agent.PrepareRequest{
		Session: agentschema.SessionView{Key: sess.Key()}, Reason: agent.TurnReasonStructural,
		Run: agentschema.RunView{ID: spec.CommandID, CommandID: spec.CommandID, Cycle: 1},
	}, cycle, &cycleRegistration{cycle: &cycle, request: cycle.Request, options: cycle.Options}, "", nil)
	if err != nil {
		return
	}
	ctx = context.WithValue(ctx, structuralDefinitionContextKey{}, structuralDefinition{key, spec.CommandID, def})
	slog.InfoContext(ctx, "[agent] prepared manual context operation from current product history", "session_namespace", sess.Key().Namespace, "session_id", sess.Key().ID, "command_id", spec.CommandID, "action", spec.Action)
	if spec.Action == agentstructural.Remove {
		out.Removed, err = sess.RemoveCompaction(ctx, sdkcompaction.CompactionRemoveRequest{ID: spec.Ref.CompactionID, IdempotencyKey: spec.CommandID})
		return out, err
	}
	res, err := sess.Compact(ctx, sdkcompaction.CompactionRequest{Force: spec.Ref.Force, IdempotencyKey: spec.CommandID, ExpectedID: spec.Ref.CompactionID})
	if err == nil && res.Changed {
		if display, ok := cycle.Conversation.(interface {
			AppendDisplayEvent(productsession.DisplayEvent) error
		}); ok {
			err = display.AppendDisplayEvent(productsession.DisplayEvent{ID: res.State.ID, Role: "context_compaction", Status: "success", Phase: "agent", Content: res.State.Summary})
		}
	}
	out.Compaction = agentcompaction.Result{Triggered: res.Changed, Summary: res.State.Summary, Revision: res.State.Revision, TokensBefore: res.State.TokensBefore, TokensAfter: res.State.TokensAfter, SourceMessageCount: res.State.SourceMessageCount}
	if !res.Changed {
		out.Compaction.SkippedReason = "no_progress"
	}
	return out, err
}

func newRunTrace(runID string) *runTrace {
	return &runTrace{runID: strings.TrimSpace(runID), toolArgsBytes: map[string]int{}, childRuns: map[string]string{}}
}
func (reg *cycleRegistration) ensureTrace(runID string) *runTrace {
	if reg == nil {
		return newRunTrace(runID)
	}
	reg.mu.Lock()
	reg.trace = cmp.Or(reg.trace, newRunTrace(runID))
	t := reg.trace
	reg.mu.Unlock()
	t.mu.Lock()
	t.runID = cmp.Or(t.runID, strings.TrimSpace(runID))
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
	err := t.openLocked(options)
	ledger, observer, rootSpanID := t.ledger, t.observer, t.rootSpan.SpanID()
	t.mu.Unlock()
	if err != nil || ledger == nil || observer == nil {
		if err != nil {
			slog.WarnContext(ctx, "[agent-public-runtime] bind run trace failed", "run_id", runID, "error", err)
		}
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
		if t.modelCallCount++; t.observer != nil && t.observer.LLMSpanCount() >= t.modelCallCount {
			return nil
		}
		now, attrs := time.Now().UTC(), map[string]any{"source": p.Source.Name, "finish_reason": p.FinishReason}
		agentrun.AddTokenUsageAttrs(attrs, &p.Usage)
		return t.ledger.RecordTraceSpan(agentrun.TraceSpanRecord{TraceID: t.runID, SpanID: fmt.Sprintf("model-%d", t.modelCallCount), Name: "llm_call", Status: "success", StartedAt: now, EndedAt: now, Attrs: attrs})
	case agentevent.ToolStarted:
		if t.observer != nil && t.observer.HasToolDecision(p.CallID, p.Name) {
			return nil
		}
		complete, desc := true, sdktool.ToolDescriptor{Source: sdktool.ToolSourceOther}
		if p.Descriptor != nil {
			desc = *p.Descriptor
		}
		t.toolArgsBytes[p.CallID] = len(p.Arguments)
		return t.ledger.RecordToolDecision(agenttool.Decision{
			ToolName: p.Name, ProviderCallID: firstNonEmpty(p.ProviderCallID, p.CallID), ExecutionID: p.CallID, Source: desc.Source,
			Capability: desc.Capability, Action: "allowed", MutationScope: desc.MutationScope, PostCheck: desc.PostCheck, Descriptor: desc, ArgsBytes: len(p.Arguments), ArgsComplete: &complete,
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
		rec := agenttool.ExecutionRecord{ToolName: p.Name, ProviderCallID: firstNonEmpty(p.ProviderCallID, p.CallID), ExecutionID: p.CallID, Status: "success"}
		if p.Descriptor != nil {
			rec.Descriptor = *p.Descriptor
		}
		if n, ok := t.toolArgsBytes[p.CallID]; ok {
			complete := true
			rec.ArgsBytes, rec.ArgsComplete = n, &complete
			delete(t.toolArgsBytes, p.CallID)
		}
		if proj := p.Projection; proj != nil {
			rec.Status, rec.SyntheticReason, rec.OriginalBytes, rec.ReturnedBytes = string(proj.Status), string(proj.SyntheticReason), proj.Metadata.OriginalModelBytes, proj.Metadata.ReturnedModelBytes
			rec.Truncated, rec.Target, rec.IdempotencyKey = proj.Metadata.ModelTruncated || proj.Metadata.DisplayTruncated, proj.Metadata.Target, proj.Metadata.IdempotencyKey
		} else if p.IsError {
			rec.Status = "error"
		}
		if rec.Status != "success" {
			rec.Error = "tool execution failed"
		}
		return t.ledger.RecordToolExecution(rec)
	case agentevent.RunSettled:
		return t.finishLocked(cmp.Or(traceSettledStatus[p.Status], "error"), p.Reason)
	}
	return nil
}
func (t *runTrace) finishLocked(status, reason string) error {
	t.finished = true
	t.rootSpan.Finish(status, nil)
	return t.ledger.RecordFinish(status, reason, 0)
}
func (t *runTrace) openLocked(options agentrun.Options) error {
	if t.ledger != nil || t.openAttempted || t.runID == "" {
		return nil
	}
	t.openAttempted = true
	ledger, err := agentrun.NewLedgerForRun(options.Workspace, agentrun.LedgerPolicy{Enabled: true}, options, t.runID)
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
	t.observer = agentrun.NewObserverWithIdentity(ledger, t.rootSpan.SpanID(), t.runID, options.SessionID)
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
	var err error
	if !t.finished {
		err = t.finishLocked("error", "public Agent event stream closed before settlement")
	}
	return cmp.Or(err, t.ledger.Close())
}
