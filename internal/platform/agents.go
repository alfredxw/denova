package platform

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"denova/config"
	"denova/internal/agents/canonicalstore"
	agentlifecycle "denova/internal/agents/lifecycle"
	agentrun "denova/internal/agents/run"
	productsession "denova/internal/agents/session"
	"github.com/alfredxw/denova/agent"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentmodel "github.com/alfredxw/denova/agent/model"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
	agenttool "github.com/alfredxw/denova/agent/tool"
	publictools "github.com/alfredxw/denova/agent/tool/builtin"
	"github.com/invopop/jsonschema"
)

type ModelResolver func(context.Context, string) (agentmodel.BaseChatModel, agentschema.CapabilityIdentity, error)

type AgentService struct {
	manager  *Manager
	store    *canonicalstore.Store
	model    ModelResolver
	mu       sync.Mutex
	projects map[string]*productsession.Store
	live     map[string]*agentExecution
}

type agentConfig struct {
	Caller        PackageRef                     `json:"caller"`
	Scope         Scope                          `json:"scope"`
	Key           string                         `json:"key"`
	Definition    string                         `json:"definition"`
	Provider      ReleaseRef                     `json:"provider"`
	Content       AgentDefinition                `json:"content"`
	ModelProfile  string                         `json:"modelProfile"`
	ModelIdentity agentschema.CapabilityIdentity `json:"modelIdentity"`
}

type AgentRef struct {
	Owner struct {
		Kind      string `json:"kind"`
		ProjectID string `json:"projectId"`
		SessionID string `json:"sessionId"`
	} `json:"owner"`
	SessionID string `json:"sessionId"`
}

type AgentSession struct {
	Ref        AgentRef `json:"ref"`
	Definition string   `json:"definition"`
	Key        string   `json:"key"`
}

type RunRef struct {
	Agent AgentRef `json:"agent"`
	RunID string   `json:"runId"`
}

type RunResult struct {
	Interactions []agentinteraction.InteractionRequest `json:"interactions,omitempty"`
	Run          RunRef                                `json:"run"`
	Status       string                                `json:"status"`
	Text         string                                `json:"text"`
	Error        *Error                                `json:"error,omitempty"`
	Completion   *struct {
		Agent    AgentRef `json:"agent"`
		RecordID string   `json:"recordId"`
	} `json:"completion,omitempty"`
}

type EnsureAgentSession struct {
	ProjectID  string `json:"projectId"`
	Definition string `json:"definition"`
	Key        string `json:"key"`
}

type agentReceipt struct {
	CommandID string    `json:"commandId"`
	InputHash string    `json:"inputHash"`
	Result    RunResult `json:"result"`
}

type agentExecution struct {
	runtime      *Runtime
	owner        *agent.Agent
	session      *agent.Session
	product      *productsession.Session
	run          *agent.Run
	receipt      agentReceipt
	revision     uint64
	done         chan struct{}
	generation   string
	events       []streamEvent
	interactions []agentinteraction.InteractionRequest
	next         uint64
	mu           sync.Mutex
}

func (m *Manager) ConfigureAgents(store *canonicalstore.Store, resolver ModelResolver) {
	m.agents = &AgentService{manager: m, store: store, model: resolver, projects: map[string]*productsession.Store{}, live: map[string]*agentExecution{}}
}

func stableID(parts ...string) string {
	raw, _ := json.Marshal(parts)
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}

func agentReference(projectID, sessionID string) AgentRef {
	ref := AgentRef{SessionID: sessionID}
	ref.Owner.Kind, ref.Owner.ProjectID, ref.Owner.SessionID = "session", projectID, sessionID
	return ref
}

func (s *AgentService) product(projectID, sessionID string, create bool) (*productsession.Session, error) {
	_, layout, err := s.manager.registry.Resolve(projectID, true)
	if err != nil {
		return nil, err
	}
	store := s.projects[projectID]
	if store == nil {
		if store, err = productsession.NewStore(layout.SessionsDir()); err != nil {
			return nil, err
		}
		s.projects[projectID] = store
	}
	if !create && !store.Exists(sessionID) {
		return nil, failure("NOT_FOUND", "Session is unavailable")
	}
	return store.GetOrCreate(sessionID)
}

func (s *AgentService) definition(runtime *Runtime, caller *activation, id string) (agentConfig, error) {
	cfg := agentConfig{Caller: caller.release.Ref.Package, Scope: caller.context.Scope, Definition: id}
	if id == "builtin/assistant" {
		if caller.release.Manifest.Game != nil && !slices.Contains(caller.release.Manifest.Game.Uses.Agents, id) {
			return cfg, failure("PERMISSION_DENIED", "Built-in assistant is not selected by this game")
		}
		cfg.Content = AgentDefinition{Instructions: "Help the user with their requested creative task.", ModelSlot: "assistant"}
		cfg.Provider = ReleaseRef{Package: PackageRef{Kind: Plugin, ID: "builtin"}, ReleaseID: "v1"}
		cfg.ModelProfile = runtime.models["builtin/assistant"]
		return cfg, nil
	}
	if caller.release.Ref.Package.Kind != Game || !strings.HasPrefix(id, "local:") {
		return cfg, failure("PERMISSION_DENIED", "Only the calling game's private Agent definitions are available")
	}
	localID := strings.TrimPrefix(id, "local:")
	for _, item := range caller.release.Manifest.privateAgents() {
		if item.ID != localID {
			continue
		}
		if err := readJSON(filepath.Join(s.manager.releasePath(caller.release.Ref), filepath.FromSlash(item.Definition)), &cfg.Content); err != nil {
			return cfg, err
		}
		cfg.Provider = caller.release.Ref
		cfg.ModelProfile = runtime.models["local:"+cfg.Content.ModelSlot]
		return cfg, nil
	}
	return cfg, failure("NOT_FOUND", "Agent definition %s is unavailable", id)
}

func (s *AgentService) ensure(ctx context.Context, runtime *Runtime, caller *activation, request EnsureAgentSession) (AgentSession, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if request.ProjectID == "" || request.ProjectID != caller.context.Scope.ProjectID {
		return AgentSession{}, false, failure("PERMISSION_DENIED", "Select and authorize a Project when starting this scope")
	}
	if strings.TrimSpace(request.Key) == "" || len(request.Key) > 256 {
		return AgentSession{}, false, failure("INVALID_ARGUMENT", "Session key must contain 1..256 bytes")
	}
	cfg, err := s.definition(runtime, caller, request.Definition)
	if err != nil {
		return AgentSession{}, false, err
	}
	cfg.Key = request.Key
	if cfg.ModelProfile == "" {
		return AgentSession{}, false, failure("NOT_CONFIGURED", "Select a model for %s", request.Definition)
	}
	if _, cfg.ModelIdentity, err = s.model(ctx, cfg.ModelProfile); err != nil {
		return AgentSession{}, false, failure("NOT_CONFIGURED", "Resolve model profile %s: %v", cfg.ModelProfile, err)
	}
	id := "platform-" + stableID(string(caller.release.Ref.Package.Kind), caller.release.Manifest.ID, cfg.Scope.Kind, cfg.Scope.InstanceID, cfg.Scope.ProjectID, cfg.Scope.SessionID, cfg.Key)
	product, err := s.product(request.ProjectID, id, true)
	if err != nil {
		return AgentSession{}, false, err
	}
	existing, revision, err := product.PlatformRecord(ctx, "configuration")
	if err != nil {
		return AgentSession{}, false, err
	}
	raw, _ := json.Marshal(cfg)
	if revision == 0 {
		if _, err := product.SetPlatformRecord(ctx, "configuration", 0, raw); err != nil {
			return AgentSession{}, false, err
		}
	} else {
		var frozen agentConfig
		if err := json.Unmarshal(existing, &frozen); err != nil {
			return AgentSession{}, false, err
		}
		if canonical, _ := json.Marshal(frozen); string(canonical) != string(raw) {
			return AgentSession{}, false, failure("IDEMPOTENCY_CONFLICT", "Session key %s already has another frozen definition or model selection", request.Key)
		}
	}
	return AgentSession{Ref: agentReference(request.ProjectID, id), Definition: cfg.Definition, Key: cfg.Key}, revision == 0, nil
}

func (s *AgentService) authorizedSession(ctx context.Context, caller *activation, id string) (*productsession.Session, agentConfig, error) {
	if !strings.HasPrefix(id, "platform-") || len(id) != len("platform-")+64 {
		return nil, agentConfig{}, failure("NOT_FOUND", "Session is unavailable")
	}
	product, err := s.product(caller.context.Scope.ProjectID, id, false)
	if err != nil {
		return nil, agentConfig{}, err
	}
	raw, _, err := product.PlatformRecord(ctx, "configuration")
	if err != nil {
		return nil, agentConfig{}, err
	}
	var cfg agentConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, cfg, err
	}
	if cfg.Caller != caller.release.Ref.Package || cfg.Scope != caller.context.Scope {
		return nil, cfg, failure("PERMISSION_DENIED", "Session belongs to another product or scope")
	}
	return product, cfg, nil
}

func (s *AgentService) start(ctx context.Context, runtime *Runtime, caller *activation, id, commandID, text string, pageContext ...json.RawMessage) (RunResult, error) {
	if commandID == "" || len(commandID) > 256 || strings.TrimSpace(text) == "" || len(text) > 256<<10 {
		return RunResult{}, failure("INVALID_ARGUMENT", "commandId and bounded input text are required")
	}
	hasPageCtx := len(pageContext) > 0 && len(pageContext[0]) > 0 && string(pageContext[0]) != "null"
	if hasPageCtx && (len(pageContext[0]) > 32<<10 || !json.Valid(pageContext[0])) {
		return RunResult{}, failure("LIMIT_EXCEEDED", "Page context must be valid JSON up to 32 KiB")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	product, frozen, err := s.authorizedSession(ctx, caller, id)
	if err != nil {
		return RunResult{}, err
	}
	requestKey, inputHash := stableID(commandID), stableID(text)
	var fragments []agentschema.ContextFragment
	if hasPageCtx {
		inputHash = stableID(text, string(pageContext[0]))
		fragments = []agentschema.ContextFragment{{Source: "platform_page", Purpose: "User-provided current page, selected region and references", Resource: frozen.Definition, Stability: agentschema.ContextTurn, Placement: agentschema.ContextFinalUserPrefix, Rendering: agentschema.ContextRenderAttributed, Content: string(pageContext[0]), HardLimit: 32 << 10}}
	}
	existing, _, err := product.PlatformRecord(ctx, "request/"+requestKey)
	if err != nil {
		return RunResult{}, err
	}
	if len(existing) != 0 {
		var receipt agentReceipt
		if err := json.Unmarshal(existing, &receipt); err != nil {
			return RunResult{}, err
		}
		if receipt.InputHash != inputHash {
			return RunResult{}, failure("IDEMPOTENCY_CONFLICT", "commandId %s already has another input", commandID)
		}
		return s.resultLocked(receipt), nil
	}
	if cur := s.live[id]; cur != nil {
		select {
		case <-cur.done:
			_ = cur.owner.Close(context.Background())
			delete(s.live, id)
		default:
			return RunResult{}, failure("SESSION_BUSY", "Session %s already has an active run", id)
		}
	}
	curDef, err := s.definition(runtime, caller, frozen.Definition)
	if err != nil {
		return RunResult{}, err
	}
	if curDef.Provider != frozen.Provider {
		return RunResult{}, failure("API_INCOMPATIBLE", "Session requires its frozen definition release")
	}
	ownerContext := runtime.executionContext(ctx)
	model, modelIdentity, err := s.model(ownerContext, frozen.ModelProfile)
	if err != nil {
		return RunResult{}, failure("NOT_CONFIGURED", "Resolve model profile %s: %v", frozen.ModelProfile, err)
	}
	if modelIdentity != frozen.ModelIdentity {
		return RunResult{}, failure("DOCUMENT_CONFLICT", "The saved session's model configuration changed; use a new session key")
	}
	tools, err := s.agentTools(runtime, caller, frozen.Content)
	if err != nil {
		return RunResult{}, err
	}
	key, err := (agentrun.RuntimeBinding{AgentKind: agentrun.AgentKindGeneral, Mode: agentrun.ModeAgentChat, ProjectID: frozen.Scope.ProjectID, SessionID: id}).AgentSessionKey()
	if err != nil {
		return RunResult{}, err
	}
	mode := config.AgentApprovalAsk
	if slices.Contains(caller.grants, "tools.write") {
		mode = config.AgentApprovalFullAccess
	}
	permission, err := agentlifecycle.NewPermissionPolicy(agentlifecycle.PermissionConfig{Mode: mode, ProjectID: frozen.Scope.ProjectID, NonInteractive: true})
	if err != nil {
		return RunResult{}, err
	}
	def := agent.Definition{Key: "platform/" + frozen.Definition, Name: frozen.Definition, Model: model, ModelIdentity: modelIdentity, Instructions: frozen.Content.Instructions, Tools: tools, Canonical: productCanonical{product: product}, Permission: permission}
	owner, err := agent.New(ownerContext, def, agent.WithSessionStore(s.store))
	if err != nil {
		return RunResult{}, err
	}
	session, err := owner.Session(ownerContext, key)
	if err != nil {
		_ = owner.Close(context.Background())
		return RunResult{}, err
	}
	messages, err := product.ReadCanonicalMessages(ownerContext)
	if err == nil {
		err = session.LoadCanonicalMessages(ownerContext, messages)
	}
	if err != nil {
		_ = owner.Close(context.Background())
		return RunResult{}, err
	}
	publicRunID := id + "." + requestKey
	receipt := agentReceipt{CommandID: commandID, InputHash: inputHash, Result: RunResult{Run: RunRef{Agent: agentReference(frozen.Scope.ProjectID, id), RunID: publicRunID}, Status: "accepted"}}
	raw, _ := json.Marshal(receipt)
	revision, err := product.SetPlatformRecord(ctx, "request/"+requestKey, 0, raw)
	if err != nil {
		_ = owner.Close(context.Background())
		return RunResult{}, err
	}
	execution := &agentExecution{runtime: runtime, owner: owner, session: session, product: product, receipt: receipt, revision: revision, done: make(chan struct{}), generation: randomToken()[:16]}
	s.live[id] = execution
	run, err := session.Run(ownerContext, agent.Input{Text: text, Context: fragments, IdempotencyKey: commandID})
	if err != nil {
		execution.finish("failed", err)
		return execution.receipt.Result, nil
	}
	execution.run = run
	launch("platform_agent_events", func() { execution.finish("incomplete", fmt.Errorf("Agent event worker panicked")) }, func() {
		for event := range run.Events() {
			execution.consume(event)
		}
		result, runErr := run.Wait(context.Background())
		status := string(result.Status)
		if result.Status == agentschema.ResultBlocked {
			status = "failed"
		}
		execution.finish(status, runErr)
	})
	slog.Info("platform_agent_run_accepted", "session", id, "run", publicRunID, "scope", frozen.Scope.Kind)
	return receipt.Result, nil
}

func (s *AgentService) resultLocked(receipt agentReceipt) RunResult {
	if cur := s.live[receipt.Result.Run.Agent.SessionID]; cur != nil {
		cur.mu.Lock()
		defer cur.mu.Unlock()
		if cur.receipt.CommandID == receipt.CommandID {
			res := cur.receipt.Result
			res.Interactions = slices.Clone(cur.interactions)
			return res
		}
	}
	if receipt.Result.Status == "accepted" || receipt.Result.Status == "running" || receipt.Result.Status == "waiting" {
		receipt.Result.Status = "incomplete"
	}
	return receipt.Result
}

func (s *AgentService) StopRuntime(ctx context.Context, runtime *Runtime) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, live := range s.live {
		if live.runtime != runtime {
			continue
		}
		if live.run != nil {
			_, _ = live.run.Abort(ctx, agentevent.AbortRequest{Reason: "Owning runtime stopped"})
		}
		select {
		case <-live.done:
		case <-ctx.Done():
			return ctx.Err()
		}
		if err := live.owner.Close(ctx); err != nil {
			return err
		}
		delete(s.live, id)
	}
	return nil
}

func (s *AgentService) Close(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, live := range s.live {
		if err := live.owner.Close(ctx); err != nil {
			return err
		}
	}
	for _, store := range s.projects {
		if err := store.Close(); err != nil {
			return err
		}
	}
	return nil
}

// --- Canonical journal adapter & Agent tools ---

type productCanonical struct{ product *productsession.Session }

func (productCanonical) Identity() agentschema.CapabilityIdentity {
	return agentschema.CapabilityIdentity{Kind: "denova.platform.canonical", Version: 1}
}

func commitIdentity(id agentcanonical.CommitIdentity) productsession.DomainCommitIdentity {
	return productsession.DomainCommitIdentity{CommandID: id.CommandID, OperationID: id.RunID, Cycle: id.Cycle}
}

func (c productCanonical) MaterializeInput(ctx context.Context, req agentcanonical.InputCommitRequest) (agentcanonical.CommitReceipt, error) {
	intent, err := productsession.NewDomainCommitIntent(commitIdentity(req.Identity), &agentschema.Message{Role: agentschema.User, Content: req.Input.Text}, productsession.MessageMetadata{RunID: req.Identity.RunID})
	if err != nil {
		return agentcanonical.CommitReceipt{}, err
	}
	intent.Checkpoint = req.Checkpoint
	receipt, err := c.product.CommitDomainMessageContext(ctx, intent)
	return agentcanonical.CommitReceipt{Revision: fmt.Sprint(receipt.ContextRevision)}, err
}

func (c productCanonical) CommitOutput(ctx context.Context, req agentcanonical.OutputCommitRequest) (agentcanonical.OutputCommitReceipt, error) {
	intent, err := productsession.NewDomainCommitIntent(commitIdentity(req.Identity), &req.Message, productsession.MessageMetadata{RunID: req.Identity.RunID})
	if err != nil {
		return agentcanonical.OutputCommitReceipt{}, err
	}
	intent.Checkpoint = req.Checkpoint
	receipt, err := c.product.CommitDomainMessageContext(ctx, intent)
	return agentcanonical.OutputCommitReceipt{Revision: fmt.Sprint(receipt.ContextRevision)}, err
}

func (c productCanonical) CommitContext(ctx context.Context, req agentcanonical.ContextCommitRequest) (agentcanonical.CommitReceipt, error) {
	snapshot, err := c.product.SnapshotContext()
	if err != nil {
		return agentcanonical.CommitReceipt{}, err
	}
	messages := make([]*agentschema.Message, len(req.Messages))
	for i := range req.Messages {
		messages[i] = &req.Messages[i]
	}
	receipt, err := c.product.CommitContextBatch(ctx, snapshot.Cursor, commitIdentity(req.Identity), req.Sequence, messages, req.Checkpoint)
	return agentcanonical.CommitReceipt{Revision: fmt.Sprint(receipt.ContextRevision)}, err
}

type httpAgentTool struct {
	invoke func(context.Context, json.RawMessage) (ToolResult, error)
	info   *agentschema.ToolInfo
}

func (t *httpAgentTool) Info(context.Context) (*agentschema.ToolInfo, error) { return t.info, nil }
func (t *httpAgentTool) Run(ctx context.Context, arguments string, _ ...agenttool.ToolOption) (agentschema.ToolResult, error) {
	input, err := agenttool.NormalizeToolArguments(t.info, arguments)
	if err != nil {
		return agentschema.ToolResult{}, err
	}
	result, err := t.invoke(ctx, json.RawMessage(input))
	if err != nil {
		return agentschema.ToolResult{}, err
	}
	content := result.Content
	if len(result.Data) > 0 {
		content += "\n\nStructured result:\n" + string(result.Data)
	}
	return agentschema.TextToolResult(content), nil
}

func (m *Manager) agentTool(release Release, tool Tool, settings map[string]any, invoke func(context.Context, json.RawMessage) (ToolResult, error)) (agenttool.ToolDefinition, error) {
	var def ToolDefinition
	if err := readJSON(filepath.Join(m.releasePath(release.Ref), filepath.FromSlash(tool.Definition)), &def); err != nil {
		return agenttool.ToolDefinition{}, err
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(def.InputSchema, &schema); err != nil {
		return agenttool.ToolDefinition{}, err
	}
	info := &agentschema.ToolInfo{Name: agentToolName(release.Ref.Package.Kind, tool.ID), Desc: def.Description, ParamsOneOf: agentschema.NewParamsOneOfByJSONSchema(&schema)}
	descriptor := agenttool.ToolDescriptor{
		Source: agenttool.ToolSourceOther, Execution: agenttool.ToolExecutionParallelRead, MutationScope: agenttool.ToolMutationNone,
		PostCheck: agenttool.ToolPostCheckNone, Recovery: agenttool.ToolRecoveryReadOnly, ResultProjection: agentschema.ToolResultBoundedModelContext,
		ResultRetention: agentschema.ToolResultDeferred, Steering: agenttool.SteeringFinishCurrent, MaxResultBytes: MaxDefinitionBytes,
	}
	switch def.Effect {
	case "pure", "read":
	case "propose", "write":
		descriptor.Execution, descriptor.MutationScope, descriptor.Recovery = agenttool.ToolExecutionSessionExclusive, agenttool.ToolMutationExternal, agenttool.ToolRecoveryNonIdempotent
	default:
		return agenttool.ToolDefinition{}, failure("INVALID_ARGUMENT", "Unsupported tool effect %s", def.Effect)
	}
	raw, err := json.Marshal(settings)
	if err != nil {
		return agenttool.ToolDefinition{}, err
	}
	return agenttool.ToolDefinition{
		Tool: &httpAgentTool{info: info, invoke: invoke}, Descriptor: descriptor,
		ImplementationIdentity: agentschema.CapabilityIdentity{Kind: "denova.platform.http_tool", Version: 1, ConfigHash: stableID(release.Digest, string(raw))},
	}, nil
}

func (s *AgentService) agentTools(runtime *Runtime, caller *activation, def AgentDefinition) (agenttool.Toolset, error) {
	resolve := func(ref string) (*activation, string, error) {
		if strings.HasPrefix(ref, "local:") {
			if caller.release.Ref.Package.Kind != Game {
				return nil, "", failure("PERMISSION_DENIED", "Private reference outside a game")
			}
			return caller, strings.TrimPrefix(ref, "local:"), nil
		}
		providerID, id, external := strings.Cut(ref, "/")
		if !external {
			return caller, ref, nil
		}
		provider := runtime.providers[providerID]
		if provider == nil || !runtime.visible(caller, provider, id) {
			return nil, "", failure("PERMISSION_DENIED", "Capability %s is not selected", ref)
		}
		return provider, id, nil
	}
	refs := append([]string{}, def.Tools...)
	for _, ref := range def.Toolsets {
		provider, id, err := resolve(ref)
		if err != nil {
			return nil, err
		}
		found := false
		for _, set := range provider.release.Manifest.contributions().Toolsets {
			if set.ID != id {
				continue
			}
			found = true
			for _, tool := range set.Tools {
				if provider.release.Ref.Package.Kind == Game {
					refs = append(refs, "local:"+tool)
				} else {
					refs = append(refs, provider.release.Manifest.ID+"/"+tool)
				}
			}
		}
		if !found {
			return nil, failure("DEPENDENCY_UNAVAILABLE", "Selected capability %s is not a toolset", ref)
		}
	}
	definitions := []agenttool.ToolDefinition{}
	seen := map[string]bool{}
	for _, ref := range refs {
		providerID, id, external := strings.Cut(ref, "/")
		provider := caller
		if strings.HasPrefix(ref, "local:") {
			id = strings.TrimPrefix(ref, "local:")
		} else if external {
			provider = runtime.providers[providerID]
		} else {
			id = ref
		}
		if provider == nil {
			return nil, failure("DEPENDENCY_UNAVAILABLE", "Tool provider is unavailable")
		}
		key := string(provider.release.Ref.Package.Kind) + "/" + provider.release.Manifest.ID + "/" + id
		if seen[key] {
			continue
		}
		seen[key] = true
		found := false
		for _, tool := range provider.release.Manifest.contributions().Tools {
			if tool.ID != id {
				continue
			}
			found = true
			pid := provider.release.Manifest.ID
			if provider.release.Ref.Package.Kind == Game {
				pid = "local"
			}
			toolDef, err := s.manager.agentTool(provider.release, tool, provider.context.Settings, func(ctx context.Context, input json.RawMessage) (ToolResult, error) {
				return runtime.invoke(ctx, caller, pid, tool.ID, input)
			})
			if err != nil {
				return nil, err
			}
			definitions = append(definitions, toolDef)
		}
		if !found {
			return nil, failure("DEPENDENCY_UNAVAILABLE", "Selected capability %s is not a tool", ref)
		}
	}
	selected, err := agenttool.StaticTools(definitions...)
	if err != nil {
		return nil, err
	}
	return agenttool.CombineToolsets(publictools.Ask(), selected)
}
