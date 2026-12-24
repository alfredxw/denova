package platform

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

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

type (
	ModelResolver func(context.Context, string) (agentmodel.BaseChatModel, agentschema.CapabilityIdentity, error)
	AgentService  struct {
		manager  *Manager
		store    *canonicalstore.Store
		model    ModelResolver
		mu       sync.Mutex
		projects map[string]*productsession.Store
		live     map[string]*agentExecution
	}
	agentConfig struct {
		Caller        PackageRef                     `json:"caller"`
		Scope         Scope                          `json:"scope"`
		Key           string                         `json:"key"`
		Definition    string                         `json:"definition"`
		Provider      ReleaseRef                     `json:"provider"`
		Content       AgentDefinition                `json:"content"`
		ModelProfile  string                         `json:"modelProfile"`
		ModelIdentity agentschema.CapabilityIdentity `json:"modelIdentity"`
	}
	AgentRef struct {
		Owner struct {
			Kind      string `json:"kind"`
			ProjectID string `json:"projectId"`
			SessionID string `json:"sessionId"`
		} `json:"owner"`
		SessionID string `json:"sessionId"`
	}
	AgentSession struct {
		Ref        AgentRef `json:"ref"`
		Definition string   `json:"definition"`
		Key        string   `json:"key"`
	}
	RunRef struct {
		Agent AgentRef `json:"agent"`
		RunID string   `json:"runId"`
	}
	AgentCompletion struct {
		Agent    AgentRef `json:"agent"`
		RecordID string   `json:"recordId"`
	}
	RunResult struct {
		Interactions []agentinteraction.InteractionRequest `json:"interactions,omitempty"`
		Run          RunRef                                `json:"run"`
		Status       string                                `json:"status"`
		Text         string                                `json:"text"`
		Error        *Error                                `json:"error,omitempty"`
		Completion   *AgentCompletion                      `json:"completion,omitempty"`
	}
	EnsureAgentSession struct {
		ProjectID  string `json:"projectId"`
		Definition string `json:"definition"`
		Key        string `json:"key"`
	}
	agentRunInput struct {
		CommandID string `json:"commandId"`
		Input     struct {
			Text    string          `json:"text"`
			Context json.RawMessage `json:"context,omitempty"`
		} `json:"input"`
	}
	agentReceipt struct {
		CommandID string    `json:"commandId"`
		InputHash string    `json:"inputHash"`
		Result    RunResult `json:"result"`
	}
	streamEvent struct {
		sequence uint64
		Kind     string
		Data     any
	}
	agentExecution struct {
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
)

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

func readAgentReceipt(ctx context.Context, product *productsession.Session, key string) (agentReceipt, bool, error) {
	raw, _, err := product.PlatformRecord(ctx, "request/"+key)
	if err != nil || len(raw) == 0 {
		return agentReceipt{}, false, err
	}
	var receipt agentReceipt
	return receipt, true, json.Unmarshal(raw, &receipt)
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
	localID, isLocal := strings.CutPrefix(id, "local:")
	if caller.release.Ref.Package.Kind != Game || !isLocal {
		return cfg, failure("PERMISSION_DENIED", "Only the calling game's private Agent definitions are available")
	}
	for _, item := range caller.release.Manifest.privateAgents() {
		if item.ID == localID {
			if err := readJSON(filepath.Join(s.manager.releasePath(caller.release.Ref), filepath.FromSlash(item.Definition)), &cfg.Content); err != nil {
				return cfg, err
			}
			cfg.Provider, cfg.ModelProfile = caller.release.Ref, runtime.models["local:"+cfg.Content.ModelSlot]
			return cfg, nil
		}
	}
	return cfg, failure("NOT_FOUND", "Agent definition %s is unavailable", id)
}

func (s *AgentService) ensure(ctx context.Context, runtime *Runtime, caller *activation, req EnsureAgentSession) (AgentSession, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if req.ProjectID == "" || req.ProjectID != caller.context.Scope.ProjectID {
		return AgentSession{}, false, failure("PERMISSION_DENIED", "Select and authorize a Project when starting this scope")
	}
	if strings.TrimSpace(req.Key) == "" || len(req.Key) > 256 {
		return AgentSession{}, false, failure("INVALID_ARGUMENT", "Session key must contain 1..256 bytes")
	}
	cfg, err := s.definition(runtime, caller, req.Definition)
	if err != nil {
		return AgentSession{}, false, err
	}
	if cfg.Key = req.Key; cfg.ModelProfile == "" {
		return AgentSession{}, false, failure("NOT_CONFIGURED", "Select a model for %s", req.Definition)
	}
	if _, cfg.ModelIdentity, err = s.model(ctx, cfg.ModelProfile); err != nil {
		return AgentSession{}, false, failure("NOT_CONFIGURED", "Resolve model profile %s: %v", cfg.ModelProfile, err)
	}
	id := "platform-" + stableID(string(caller.release.Ref.Package.Kind), caller.release.Manifest.ID, cfg.Scope.Kind, cfg.Scope.InstanceID, cfg.Scope.ProjectID, cfg.Scope.SessionID, cfg.Key)
	product, err := s.product(req.ProjectID, id, true)
	if err != nil {
		return AgentSession{}, false, err
	}
	existing, rev, err := product.PlatformRecord(ctx, "configuration")
	if err != nil {
		return AgentSession{}, false, err
	}
	if rev == 0 {
		raw, _ := json.Marshal(cfg)
		if _, err := product.SetPlatformRecord(ctx, "configuration", 0, raw); err != nil {
			return AgentSession{}, false, err
		}
	} else {
		var frozen agentConfig
		if err := json.Unmarshal(existing, &frozen); err != nil {
			return AgentSession{}, false, err
		}
		if !sameJSON(frozen, cfg) {
			return AgentSession{}, false, failure("IDEMPOTENCY_CONFLICT", "Session key %s already has another frozen definition or model selection", req.Key)
		}
	}
	return AgentSession{Ref: agentReference(req.ProjectID, id), Definition: cfg.Definition, Key: cfg.Key}, rev == 0, nil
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

func (s *AgentService) withSession(req *http.Request, caller *activation, fn func(*productsession.Session, agentConfig) (any, error)) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	product, cfg, err := s.authorizedSession(req.Context(), caller, req.PathValue("sessionId"))
	if err != nil {
		return nil, err
	}
	return fn(product, cfg)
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
	if receipt, found, err := readAgentReceipt(ctx, product, requestKey); err != nil {
		return RunResult{}, err
	} else if found {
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
	if curDef, err := s.definition(runtime, caller, frozen.Definition); err != nil {
		return RunResult{}, err
	} else if curDef.Provider != frozen.Provider {
		return RunResult{}, failure("API_INCOMPATIBLE", "Session requires its frozen definition release")
	}
	ownerCtx := runtime.executionContext(ctx)
	model, modelIdentity, err := s.model(ownerCtx, frozen.ModelProfile)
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
	if caller.hasGrant("tools.write") {
		mode = config.AgentApprovalFullAccess
	}
	permission, err := agentlifecycle.NewPermissionPolicy(agentlifecycle.PermissionConfig{Mode: mode, ProjectID: frozen.Scope.ProjectID, NonInteractive: true})
	if err != nil {
		return RunResult{}, err
	}
	owner, err := agent.New(ownerCtx, agent.Definition{
		Key: "platform/" + frozen.Definition, Name: frozen.Definition, Model: model, ModelIdentity: modelIdentity,
		Instructions: frozen.Content.Instructions, Tools: tools, Canonical: productCanonical{product: product}, Permission: permission,
	}, agent.WithSessionStore(s.store))
	if err != nil {
		return RunResult{}, err
	}
	keepOwner := false
	defer func() {
		if !keepOwner {
			_ = owner.Close(context.Background())
		}
	}()
	session, err := owner.Session(ownerCtx, key)
	if err != nil {
		return RunResult{}, err
	}
	if messages, err := product.ReadCanonicalMessages(ownerCtx); err != nil {
		return RunResult{}, err
	} else if err := session.LoadCanonicalMessages(ownerCtx, messages); err != nil {
		return RunResult{}, err
	}
	publicRunID := id + "." + requestKey
	receipt := agentReceipt{CommandID: commandID, InputHash: inputHash, Result: RunResult{Run: RunRef{Agent: agentReference(frozen.Scope.ProjectID, id), RunID: publicRunID}, Status: "accepted"}}
	raw, _ := json.Marshal(receipt)
	revision, err := product.SetPlatformRecord(ctx, "request/"+requestKey, 0, raw)
	if err != nil {
		return RunResult{}, err
	}
	exec := &agentExecution{runtime: runtime, owner: owner, session: session, product: product, receipt: receipt, revision: revision, done: make(chan struct{}), generation: randomToken()[:16]}
	s.live[id], keepOwner = exec, true
	run, err := session.Run(ownerCtx, agent.Input{Text: text, Context: fragments, IdempotencyKey: commandID})
	if err != nil {
		exec.finish("failed", err)
		return exec.receipt.Result, nil
	}
	exec.run = run
	launch("platform_agent_events", func() { exec.finish("incomplete", fmt.Errorf("Agent event worker panicked")) }, func() {
		for event := range run.Events() {
			exec.consume(event)
		}
		result, runErr := run.Wait(context.Background())
		status := string(result.Status)
		if result.Status == agentschema.ResultBlocked {
			status = "failed"
		}
		exec.finish(status, runErr)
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
	if slices.Contains([]string{"accepted", "running", "waiting"}, receipt.Result.Status) {
		receipt.Result.Status = "incomplete"
	}
	return receipt.Result
}

func (s *AgentService) loadRun(ctx context.Context, caller *activation, runID string) (RunResult, *agentExecution, error) {
	sessionID, key, ok := strings.Cut(runID, ".")
	if !ok || len(key) != 64 {
		return RunResult{}, nil, failure("NOT_FOUND", "Unknown run")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	product, _, err := s.authorizedSession(ctx, caller, sessionID)
	if err != nil {
		return RunResult{}, nil, err
	}
	receipt, found, err := readAgentReceipt(ctx, product, key)
	if err != nil {
		return RunResult{}, nil, err
	}
	if !found {
		return RunResult{}, nil, failure("NOT_FOUND", "Unknown run")
	}
	exec := s.live[sessionID]
	if exec != nil && exec.receipt.CommandID != receipt.CommandID {
		exec = nil
	}
	return s.resultLocked(receipt), exec, nil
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

func (e *agentExecution) consume(event agentevent.Event) {
	e.mu.Lock()
	defer e.mu.Unlock()
	kind := "state"
	var data any
	switch payload := event.Payload.(type) {
	case agentevent.RunStarted:
		e.receipt.Result.Status = "running"
	case agentevent.AssistantDelta:
		e.receipt.Result.Text += payload.Delta
		kind, data = "delta", map[string]string{"delta": payload.Delta}
	case agentevent.InteractionRequested:
		e.receipt.Result.Status = "waiting"
		e.interactions = append(e.interactions, payload.Request)
		kind, data = "interaction", payload.Request
	case agentevent.InteractionResolved:
		e.receipt.Result.Status = "running"
		e.interactions = slices.DeleteFunc(e.interactions, func(req agentinteraction.InteractionRequest) bool { return req.ID == payload.ID })
	default:
		return
	}
	if kind == "state" {
		data = map[string]string{"status": e.receipt.Result.Status}
	}
	e.next++
	e.events = append(e.events, streamEvent{sequence: e.next, Kind: kind, Data: data})
	if len(e.events) > 256 {
		e.events = slices.Clone(e.events[len(e.events)-256:])
	}
}

func (e *agentExecution) finish(status string, runErr error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	select {
	case <-e.done:
		return
	default:
	}
	defer close(e.done)
	e.interactions, e.receipt.Result.Status = nil, status
	if runErr != nil {
		_, e.receipt.Result.Error = ErrorResponse(runErr)
		slog.Warn("platform_agent_run_failed", "run", e.receipt.Result.Run.RunID, "error", runErr)
	}
	if snap, err := e.session.Snapshot(context.Background()); err == nil && e.run != nil {
		for _, run := range snap.RecentRuns {
			if run.ID == e.run.ID() {
				e.receipt.Result.Text = run.Output
			}
		}
	}
	if status == "completed" {
		page, err := e.product.ReadHistoryPage(context.Background(), -1, 100)
		if err != nil {
			e.receipt.Result.Status = "incomplete"
			_, e.receipt.Result.Error = ErrorResponse(err)
		}
		for i := len(page.Entries) - 1; i >= 0; i-- {
			entry := page.Entries[i]
			if e.run != nil && entry.RunID == e.run.ID() && entry.Role == "assistant" && entry.ID != "" {
				e.receipt.Result.Completion = &AgentCompletion{Agent: e.receipt.Result.Run.Agent, RecordID: entry.ID}
				break
			}
		}
	}
	raw, err := json.Marshal(e.receipt)
	if err == nil {
		_, err = e.product.SetPlatformRecord(context.Background(), "request/"+stableID(e.receipt.CommandID), e.revision, raw)
	}
	if err != nil {
		e.receipt.Result.Status = "incomplete"
		_, e.receipt.Result.Error = ErrorResponse(err)
		slog.Error("platform_agent_receipt_commit_failed", "run", e.receipt.Result.Run.RunID, "error", err)
	}
	e.next++
	e.events = append(e.events, streamEvent{sequence: e.next, Kind: "result", Data: e.receipt.Result})
	slog.Info("platform_agent_run_settled", "run", e.receipt.Result.Run.RunID, "status", e.receipt.Result.Status)
}

// --- Agent HTTP & SSE routes ---

func registerAgentRoutes(handle apiRouteRegistrar) {
	handleRead(handle, "GET /agents/definitions", func(_ *http.Request, r *Runtime, caller *activation) (any, error) {
		ids := []string{"builtin/assistant"}
		for _, entry := range caller.release.Manifest.privateAgents() {
			ids = append(ids, "local:"+entry.ID)
		}
		items := []string{}
		for _, id := range ids {
			if _, err := r.manager.agents.definition(r, caller, id); err == nil {
				items = append(items, id)
			}
		}
		return map[string]any{"items": items}, nil
	})
	handleStatusJSON(handle, "POST /agents/sessions", func(req *http.Request, r *Runtime, caller *activation, in EnsureAgentSession) (int, any, error) {
		sess, created, err := r.manager.agents.ensure(req.Context(), r, caller, in)
		if created {
			return http.StatusCreated, sess, err
		}
		return http.StatusOK, sess, err
	})
	handleRead(handle, "GET /agents/sessions/{sessionId}", func(req *http.Request, r *Runtime, caller *activation) (any, error) {
		return r.manager.agents.withSession(req, caller, func(_ *productsession.Session, cfg agentConfig) (any, error) {
			return AgentSession{Ref: agentReference(cfg.Scope.ProjectID, req.PathValue("sessionId")), Definition: cfg.Definition, Key: cfg.Key}, nil
		})
	})
	handleRead(handle, "GET /agents/sessions/{sessionId}/history", func(req *http.Request, r *Runtime, caller *activation) (any, error) {
		return r.manager.agents.withSession(req, caller, func(product *productsession.Session, _ agentConfig) (any, error) {
			before, limit := -1, 50
			if c := req.URL.Query().Get("cursor"); c != "" {
				before, _ = strconv.Atoi(c)
			}
			if v, _ := strconv.Atoi(req.URL.Query().Get("limit")); v > 0 && v <= 100 {
				limit = v
			}
			page, err := product.ReadHistoryPage(req.Context(), before, limit)
			if err != nil {
				return nil, err
			}
			items := make([]map[string]any, len(page.Entries))
			for i, e := range page.Entries {
				items[i] = map[string]any{"recordId": e.ID, "role": e.Role, "text": e.Content, "createdAt": e.CreatedAt}
			}
			cursor := ""
			if page.HasMore {
				cursor = strconv.Itoa(page.NextBefore)
			}
			return map[string]any{"items": items, "cursor": cursor}, nil
		})
	})
	handleJSON(handle, "POST /agents/sessions/{sessionId}/runs", http.StatusAccepted, func(req *http.Request, r *Runtime, caller *activation, in agentRunInput) (any, error) {
		return r.manager.agents.start(req.Context(), r, caller, req.PathValue("sessionId"), in.CommandID, in.Input.Text, in.Input.Context)
	})
	handleRead(handle, "GET /agents/sessions/{sessionId}/runs", func(req *http.Request, r *Runtime, caller *activation) (any, error) {
		return r.manager.agents.withSession(req, caller, func(product *productsession.Session, _ agentConfig) (any, error) {
			receipt, found, err := readAgentReceipt(req.Context(), product, stableID(req.URL.Query().Get("commandId")))
			if err != nil {
				return nil, err
			}
			if !found {
				return nil, failure("NOT_FOUND", "Unknown commandId")
			}
			return r.manager.agents.resultLocked(receipt), nil
		})
	})
	withRun := func(pattern string, fn func(*http.Request, *agentExecution, RunResult) (any, error)) {
		handleRead(handle, pattern, func(req *http.Request, r *Runtime, caller *activation) (any, error) {
			res, exec, err := r.manager.agents.loadRun(req.Context(), caller, req.PathValue("runId"))
			if err != nil {
				return nil, err
			}
			return fn(req, exec, res)
		})
	}
	withRun("GET /agents/runs/{runId}", func(_ *http.Request, _ *agentExecution, res RunResult) (any, error) { return res, nil })
	withRun("POST /agents/runs/{runId}/cancel", func(req *http.Request, exec *agentExecution, res RunResult) (any, error) {
		if exec != nil && exec.run != nil {
			if _, err := exec.run.Abort(req.Context(), agentevent.AbortRequest{Reason: "Cancelled by caller"}); err != nil {
				return nil, err
			}
		}
		return res, nil
	})
	handle("GET /agents/runs/{runId}/events", func(w http.ResponseWriter, req *http.Request, r *Runtime, caller *activation) error {
		res, exec, err := r.manager.agents.loadRun(req.Context(), caller, req.PathValue("runId"))
		if err != nil {
			return err
		}
		return serveAgentEvents(w, req, exec, res)
	})
	handleJSON(handle, "POST /agents/runs/{runId}/interactions/{interactionId}/responses", http.StatusNoContent, func(req *http.Request, r *Runtime, caller *activation, answer agentinteraction.InteractionResponse) (any, error) {
		_, exec, err := r.manager.agents.loadRun(req.Context(), caller, req.PathValue("runId"))
		if err != nil {
			return nil, err
		}
		if exec == nil || exec.run == nil {
			return nil, failure("RUNTIME_UNAVAILABLE", "Run is not active")
		}
		snap, err := exec.session.Snapshot(req.Context())
		if err != nil {
			return nil, err
		}
		id := req.PathValue("interactionId")
		if !slices.ContainsFunc(snap.PendingInteractions, func(i agentinteraction.InteractionRequest) bool {
			return i.ID == id && i.Kind == agentinteraction.InteractionAsk
		}) {
			return nil, failure("PERMISSION_DENIED", "Only ordinary questions can be answered through the consumer API")
		}
		return nil, exec.run.Respond(req.Context(), id, answer)
	})
}

func serveAgentEvents(w http.ResponseWriter, req *http.Request, exec *agentExecution, result RunResult) error {
	flusher, ok := w.(http.Flusher)
	if !ok {
		return failure("UNSUPPORTED", "Streaming is unavailable")
	}
	lastID := req.Header.Get("Last-Event-ID")
	var after uint64
	var interactions []agentinteraction.InteractionRequest
	if exec != nil {
		exec.mu.Lock()
		if lastID != "" {
			gen, seq, _ := strings.Cut(lastID, ":")
			after, _ = strconv.ParseUint(seq, 10, 64)
			if gen != exec.generation || after > exec.next || (len(exec.events) > 0 && after+1 < exec.events[0].sequence) {
				exec.mu.Unlock()
				return failure("CURSOR_EXPIRED", "Request a new snapshot")
			}
		}
		result, after, interactions = exec.receipt.Result, exec.next, slices.Clone(exec.interactions)
		exec.mu.Unlock()
	} else if lastID != "" {
		return failure("CURSOR_EXPIRED", "Request a new snapshot after restart")
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	cursorOf := func(seq uint64) string { return exec.generation + ":" + strconv.FormatUint(seq, 10) }
	send := func(kind, cursor string, data any) error {
		encoded, err := json.Marshal(data)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(w, "id: %s\nevent: %s\ndata: %s\n\n", cursor, kind, encoded)
		flusher.Flush()
		return err
	}
	cursor := ""
	if exec != nil {
		cursor = cursorOf(after)
	}
	if send("snapshot", cursor, map[string]any{"snapshot": result, "cursor": cursor}) != nil || exec == nil {
		return nil
	}
	for _, interaction := range interactions {
		if send("interaction", cursor, interaction) != nil {
			return nil
		}
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-req.Context().Done():
			return nil
		case <-ticker.C:
		}
		exec.mu.Lock()
		events, next := slices.Clone(exec.events), exec.next
		exec.mu.Unlock()
		if len(events) > 0 && after+1 < events[0].sequence {
			_ = send("error", "", map[string]string{"code": "CURSOR_EXPIRED"})
			return nil
		}
		for _, ev := range events {
			if ev.sequence > after && send(ev.Kind, cursorOf(ev.sequence), ev.Data) != nil {
				return nil
			}
		}
		after = next
		select {
		case <-exec.done:
			return nil
		default:
		}
	}
}

// --- Canonical journal adapter & Agent tools ---

type productCanonical struct{ product *productsession.Session }

func (productCanonical) Identity() agentschema.CapabilityIdentity {
	return agentschema.CapabilityIdentity{Kind: "denova.platform.canonical", Version: 1}
}

func commitIdentity(id agentcanonical.CommitIdentity) productsession.DomainCommitIdentity {
	return productsession.DomainCommitIdentity{CommandID: id.CommandID, OperationID: id.RunID, Cycle: id.Cycle}
}

func (c productCanonical) commitMessage(ctx context.Context, id agentcanonical.CommitIdentity, msg *agentschema.Message, checkpoint agentcanonical.CanonicalCheckpoint) (string, error) {
	intent, err := productsession.NewDomainCommitIntent(commitIdentity(id), msg, productsession.MessageMetadata{RunID: id.RunID})
	if err != nil {
		return "", err
	}
	intent.Checkpoint = checkpoint
	receipt, err := c.product.CommitDomainMessageContext(ctx, intent)
	return fmt.Sprint(receipt.ContextRevision), err
}

func (c productCanonical) MaterializeInput(ctx context.Context, req agentcanonical.InputCommitRequest) (agentcanonical.CommitReceipt, error) {
	rev, err := c.commitMessage(ctx, req.Identity, &agentschema.Message{Role: agentschema.User, Content: req.Input.Text}, req.Checkpoint)
	return agentcanonical.CommitReceipt{Revision: rev}, err
}

func (c productCanonical) CommitOutput(ctx context.Context, req agentcanonical.OutputCommitRequest) (agentcanonical.OutputCommitReceipt, error) {
	rev, err := c.commitMessage(ctx, req.Identity, &req.Message, req.Checkpoint)
	return agentcanonical.OutputCommitReceipt{Revision: rev}, err
}

func (c productCanonical) CommitContext(ctx context.Context, req agentcanonical.ContextCommitRequest) (agentcanonical.CommitReceipt, error) {
	snap, err := c.product.SnapshotContext()
	if err != nil {
		return agentcanonical.CommitReceipt{}, err
	}
	messages := make([]*agentschema.Message, len(req.Messages))
	for i := range req.Messages {
		messages[i] = &req.Messages[i]
	}
	receipt, err := c.product.CommitContextBatch(ctx, snap.Cursor, commitIdentity(req.Identity), req.Sequence, messages, req.Checkpoint)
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
	def, err := readJSONAs[ToolDefinition](filepath.Join(m.releasePath(release.Ref), filepath.FromSlash(tool.Definition)))
	if err != nil {
		return agenttool.ToolDefinition{}, err
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(def.InputSchema, &schema); err != nil {
		return agenttool.ToolDefinition{}, err
	}
	info := &agentschema.ToolInfo{Name: agentToolName(release.Ref.Package.Kind, tool.ID), Desc: def.Description, ParamsOneOf: agentschema.NewParamsOneOfByJSONSchema(&schema)}
	desc := agenttool.ToolDescriptor{
		Source: agenttool.ToolSourceOther, Execution: agenttool.ToolExecutionParallelRead, MutationScope: agenttool.ToolMutationNone,
		PostCheck: agenttool.ToolPostCheckNone, Recovery: agenttool.ToolRecoveryReadOnly, ResultProjection: agentschema.ToolResultBoundedModelContext,
		ResultRetention: agentschema.ToolResultDeferred, Steering: agenttool.SteeringFinishCurrent, MaxResultBytes: MaxDefinitionBytes,
	}
	switch def.Effect {
	case "pure", "read":
	case "propose", "write":
		desc.Execution, desc.MutationScope, desc.Recovery = agenttool.ToolExecutionSessionExclusive, agenttool.ToolMutationExternal, agenttool.ToolRecoveryNonIdempotent
	default:
		return agenttool.ToolDefinition{}, failure("INVALID_ARGUMENT", "Unsupported tool effect %s", def.Effect)
	}
	raw, err := json.Marshal(settings)
	if err != nil {
		return agenttool.ToolDefinition{}, err
	}
	return agenttool.ToolDefinition{
		Tool: &httpAgentTool{info: info, invoke: invoke}, Descriptor: desc,
		ImplementationIdentity: agentschema.CapabilityIdentity{Kind: "denova.platform.http_tool", Version: 1, ConfigHash: stableID(release.Digest, string(raw))},
	}, nil
}

func (s *AgentService) agentTools(runtime *Runtime, caller *activation, def AgentDefinition) (agenttool.Toolset, error) {
	resolve := func(ref string) (*activation, string, error) {
		if rest, ok := strings.CutPrefix(ref, "local:"); ok {
			if caller.release.Ref.Package.Kind != Game {
				return nil, "", failure("PERMISSION_DENIED", "Private reference outside a game")
			}
			return caller, rest, nil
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
	definitions, seen := []agenttool.ToolDefinition{}, map[string]bool{}
	addTool := func(provider *activation, id string) error {
		key := string(provider.release.Ref.Package.Kind) + "/" + provider.release.Manifest.ID + "/" + id
		if seen[key] {
			return nil
		}
		seen[key] = true
		idx := slices.IndexFunc(provider.release.Manifest.contributions().Tools, func(t Tool) bool { return t.ID == id })
		if idx < 0 {
			return failure("DEPENDENCY_UNAVAILABLE", "Selected capability %s is not a tool", id)
		}
		tool, pid := provider.release.Manifest.contributions().Tools[idx], provider.release.Manifest.ID
		if provider.release.Ref.Package.Kind == Game {
			pid = "local"
		}
		toolDef, err := s.manager.agentTool(provider.release, tool, provider.context.Settings, func(ctx context.Context, input json.RawMessage) (ToolResult, error) {
			return runtime.invoke(ctx, caller, pid, tool.ID, input)
		})
		if err != nil {
			return err
		}
		definitions = append(definitions, toolDef)
		return nil
	}
	for _, ref := range def.Tools {
		if provider, id, err := resolve(ref); err != nil {
			return nil, err
		} else if err := addTool(provider, id); err != nil {
			return nil, err
		}
	}
	for _, ref := range def.Toolsets {
		provider, id, err := resolve(ref)
		if err != nil {
			return nil, err
		}
		idx := slices.IndexFunc(provider.release.Manifest.contributions().Toolsets, func(ts Toolset) bool { return ts.ID == id })
		if idx < 0 {
			return nil, failure("DEPENDENCY_UNAVAILABLE", "Selected capability %s is not a toolset", ref)
		}
		for _, toolID := range provider.release.Manifest.contributions().Toolsets[idx].Tools {
			if err := addTool(provider, toolID); err != nil {
				return nil, err
			}
		}
	}
	selected, err := agenttool.StaticTools(definitions...)
	if err != nil {
		return nil, err
	}
	return agenttool.CombineToolsets(publictools.Ask(), selected)
}

// --- Host Agent plugin tools ---

func (m *Manager) buildContextTools(release Release, scene ContributionContext, settings map[string]any, invoke func(Tool) func(context.Context, json.RawMessage) (ToolResult, error)) ([]agenttool.ToolDefinition, error) {
	defs := []agenttool.ToolDefinition{}
	for _, tool := range release.Manifest.contributions().Tools {
		if !slices.Contains(tool.AgentContexts, scene) {
			continue
		}
		var fn func(context.Context, json.RawMessage) (ToolResult, error)
		if invoke != nil {
			fn = invoke(tool)
		}
		def, err := m.agentTool(release, tool, settings, fn)
		if err != nil {
			return nil, err
		}
		defs = append(defs, def)
	}
	return defs, nil
}

// HostAgentTools reads installed plugins and shared settings for a new execution.
func (m *Manager) HostAgentTools(cfg *config.Config, agentKind string) (agenttool.Toolset, error) {
	if cfg == nil || cfg.AgentPluginScope == (config.AgentPluginScope{}) {
		return nil, nil
	}
	scope := Scope{ProjectID: cfg.ProjectID, SessionID: cfg.AgentPluginScope.SessionID, StoryID: cfg.AgentPluginScope.StoryID, BranchID: cfg.AgentPluginScope.BranchID}
	switch {
	case scope.ProjectID == "":
		return nil, failure("INVALID_ARGUMENT", "Plugin tools require a Project")
	case scope.SessionID != "" && scope.StoryID == "" && scope.BranchID == "":
		scope.Kind = "session"
	case scope.SessionID == "" && scope.StoryID != "" && scope.BranchID != "":
		scope.Kind = "story"
	default:
		return nil, failure("INVALID_ARGUMENT", "Plugin tools require a Product Session or Story branch")
	}
	if _, _, err := m.registry.Resolve(scope.ProjectID, true); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	items, err := m.List(Plugin)
	if err != nil {
		return nil, err
	}
	projectConfig, err := m.ProjectConfiguration(scope.ProjectID)
	if err != nil {
		return nil, err
	}
	scene := map[string]ContributionContext{config.AgentKindIDE: ContextWriting, config.AgentKindInteractiveStory: ContextGame}[agentKind]
	if scene == "" {
		scene = ContextGeneral
	}
	models := maps.Clone(projectConfig.Extensions.Models)
	if models["builtin/assistant"] = config.ResolveAgentModel(cfg, agentKind).ProfileID; models["builtin/assistant"] == "" {
		models["builtin/assistant"] = "default"
	}
	set := &hostPluginToolset{manager: m, context: scene, pins: map[string][]DependencyPin{}, releases: map[string]Release{}, settings: map[string]map[string]any{}, scope: scope, models: models}
	admit := func(item Installed) error {
		release, _, err := m.release(ReleaseRef{Package: PackageRef{Kind: Plugin, ID: item.ID}, ReleaseID: item.CurrentRelease})
		if err != nil || !slices.ContainsFunc(release.Manifest.contributions().Tools, func(tool Tool) bool { return slices.Contains(tool.AgentContexts, scene) }) {
			return err
		}
		pins, releases, settings, err := m.resolveReleaseBindings(release, projectConfig.Extensions.DisabledPlugins)
		if err != nil {
			return err
		}
		if !slices.Contains(release.Grants, "tools.invoke") {
			return failure("PERMISSION_DENIED", "tools.invoke is not granted")
		}
		if err := m.validateModels(release, pins, scope.ProjectID, models); err != nil {
			return err
		}
		if _, err := m.buildContextTools(release, scene, settings[item.ID], nil); err != nil {
			return err
		}
		set.providers = append(set.providers, item.ID)
		set.pins[item.ID] = pins
		maps.Copy(set.releases, releases)
		maps.Copy(set.settings, settings)
		return nil
	}
	for _, item := range items {
		if !item.active() || slices.Contains(projectConfig.Extensions.DisabledPlugins, item.ID) {
			continue
		}
		if err := admit(item); err != nil {
			slog.Warn("platform_agent_plugin_unavailable", "plugin", item.ID, "release", item.CurrentRelease, "scope", scope, "error", err)
		}
	}
	if len(set.providers) == 0 {
		return nil, nil
	}
	return set, nil
}

type (
	hostPluginToolset struct {
		context   ContributionContext
		manager   *Manager
		providers []string
		pins      map[string][]DependencyPin
		releases  map[string]Release
		settings  map[string]map[string]any
		scope     Scope
		models    map[string]string
	}
	hostPluginInvocation struct {
		toolset  *hostPluginToolset
		owner    context.Context
		releases map[string]Release
		settings map[string]map[string]any
		mu       sync.Mutex
		runtimes map[string]*Runtime
	}
)

func (t *hostPluginToolset) Identity() agentschema.CapabilityIdentity {
	cfg := make(map[string]any, len(t.releases))
	for id, rel := range t.releases {
		cfg[id] = []any{rel.Ref.ReleaseID, t.settings[id]}
	}
	raw, _ := json.Marshal([]any{cfg, t.providers, t.context, t.models})
	return agentschema.CapabilityIdentity{Kind: "denova.plugin.tools", Version: 1, ConfigHash: stableID(string(raw))}
}

func (t *hostPluginToolset) PrepareTools(ctx context.Context, _ agenttool.ToolRequest) ([]agenttool.ToolDefinition, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	inv := &hostPluginInvocation{toolset: t, owner: ctx, releases: t.releases, settings: t.settings, runtimes: map[string]*Runtime{}}
	defs := []agenttool.ToolDefinition{}
	for _, id := range t.providers {
		prepared, err := t.manager.buildContextTools(t.releases[id], t.context, t.settings[id], func(tool Tool) func(context.Context, json.RawMessage) (ToolResult, error) {
			return func(ctx context.Context, input json.RawMessage) (ToolResult, error) {
				return inv.invoke(ctx, id, tool.ID, input)
			}
		})
		if err != nil {
			slog.Warn("platform_agent_plugin_unavailable", "plugin", id, "operation", "prepare_tools", "error", err)
			continue
		}
		defs = append(defs, prepared...)
	}
	return defs, nil
}

func (call *hostPluginInvocation) invoke(ctx context.Context, provider, tool string, input json.RawMessage) (ToolResult, error) {
	if err := ctx.Err(); err != nil {
		return ToolResult{}, err
	}
	call.mu.Lock()
	rt, err := call.runtime(provider)
	call.mu.Unlock()
	if err != nil {
		return ToolResult{}, err
	}
	if rt.ctx.Err() != nil {
		return ToolResult{}, failure("RUNTIME_UNAVAILABLE", "Plugin runtime was stopped; start a new task")
	}
	linked, cancel := context.WithCancel(ctx)
	defer context.AfterFunc(rt.ctx, cancel)()
	defer cancel()
	return rt.invokeTool(linked, rt.owner, provider, tool, input, authorizedAgentToolInvocation)
}

func (call *hostPluginInvocation) runtime(provider string) (*Runtime, error) {
	if rt := call.runtimes[provider]; rt != nil {
		return rt, nil
	}
	if err := call.owner.Err(); err != nil {
		return nil, err
	}
	m := call.toolset.manager
	m.runtimeMu.Lock()
	defer m.runtimeMu.Unlock()
	rel, pins := call.releases[provider], call.toolset.pins[provider]
	for _, pin := range append([]DependencyPin{{PluginID: provider, ReleaseID: rel.Ref.ReleaseID}}, pins...) {
		admitted := call.releases[pin.PluginID]
		cur, inst, err := m.release(admitted.Ref)
		if err != nil {
			return nil, err
		}
		if !inst.active() || !slices.Equal(cur.Grants, admitted.Grants) {
			return nil, failure("PERMISSION_DENIED", "Plugin %s authorization changed", pin.PluginID)
		}
	}
	id := "agent-" + randomToken()
	rt, err := m.startRuntime(id, rel, call.toolset.scope, pins, RuntimeConfiguration{frozenSettings: call.settings}, call.toolset.models, OpenOptions{hostOnly: true})
	if err != nil {
		return nil, err
	}
	m.runtimes[id], call.runtimes[provider] = rt, rt
	context.AfterFunc(call.owner, func() {
		launch("platform_agent_cleanup", func() {}, func() {
			if err := m.Stop(context.Background(), id); err != nil {
				slog.Error("platform_agent_cleanup_failed", "runtime", id, "error", err)
			}
		})
	})
	return rt, nil
}
