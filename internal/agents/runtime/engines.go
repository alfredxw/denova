package agentruntime

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"reflect"
	"slices"
	"sync"
	"time"

	"denova/config"
	"denova/internal/agents/conversationconfig"
	"denova/internal/agents/execution"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/runtime/external"
	"denova/internal/agents/runtime/external/antigravity"
	"denova/internal/agents/runtime/external/claude"
	"denova/internal/agents/runtime/external/codex"
	"denova/internal/agents/runtime/external/grok"
	"denova/internal/agents/session"
	"denova/internal/hostruntime"
	"denova/internal/statistics"

	agentmodel "github.com/alfredxw/denova/agent/model"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

var (
	ErrEngineNotFound         = errors.New("agent runtime is not registered")
	ErrEngineNotInstalled     = errors.New("agent runtime is not installed")
	ErrEngineNotReady         = errors.New("agent runtime is not ready")
	ErrEngineModelUnavailable = errors.New("agent runtime model or effort is unavailable")
)

const (
	engineModelsTTL  = 5 * time.Minute
	engineRetryDelay = 30 * time.Second
)

var externalRuntimeOrder = []config.RuntimeID{config.RuntimeCodex, config.RuntimeClaude, config.RuntimeGrok, config.RuntimeAntigravity}

// VersionUnsupportedReasonKey maps adapter version errors to localized guidance.
func VersionUnsupportedReasonKey(err error) string {
	for _, entry := range []struct {
		target error
		key    string
	}{
		{codex.ErrVersionUnsupported, "agentRuntime.incompatibleVersion"},
		{claude.ErrVersionUnsupported, "agentRuntime.claudeIncompatibleVersion"},
		{antigravity.ErrVersionUnsupported, "agentRuntime.antigravityIncompatibleVersion"},
		{grok.ErrVersionUnsupported, "agentRuntime.grokIncompatibleVersion"},
	} {
		if errors.Is(err, entry.target) {
			return entry.key
		}
	}
	return ""
}

// Engines owns host-local connections, leases, and external coordinators.
// Creating or listing it has no filesystem, process, account, or network side effects.
type Engines struct {
	controlsMu     sync.Mutex
	controls       map[string]*ExternalCoordinator
	admission      sync.RWMutex
	entries        map[config.RuntimeID]*engineEntry
	Operations     external.Service
	apiMu          sync.Mutex
	apiConnections map[external.Connection]struct{}
	apiClosed      bool
	apiFactory     func(context.Context, config.RuntimeID, config.ResolvedModelSettings) (external.Connection, error)
}

type engineEntry struct {
	probeMu      sync.Mutex
	mu           sync.Mutex
	id           config.RuntimeID
	factory      func(context.Context) (external.Connection, error)
	connection   external.Connection
	state        external.ConnectionState
	models       external.Models
	modelsExpiry time.Time
	retryAfter   time.Time
	users        int
	closed       bool
}

func NewEngines() *Engines {
	entries := map[config.RuntimeID]*engineEntry{}
	for _, id := range externalRuntimeOrder {
		kind := id
		entries[kind] = &engineEntry{
			id: kind, state: external.ConnectionState{Status: "unchecked"},
			factory: func(ctx context.Context) (external.Connection, error) { return connectCLI(ctx, kind, nil) },
		}
	}
	return &Engines{
		apiConnections: map[external.Connection]struct{}{},
		apiFactory: func(ctx context.Context, kind config.RuntimeID, model config.ResolvedModelSettings) (external.Connection, error) {
			return connectCLI(ctx, kind, &model)
		},
		entries: entries,
	}
}

func connectCLI(ctx context.Context, kind config.RuntimeID, api *config.ResolvedModelSettings) (external.Connection, error) {
	env := os.Environ()
	switch kind {
	case config.RuntimeCodex:
		exe := hostruntime.DiscoverCodex(env)
		if exe == "" {
			return nil, ErrEngineNotInstalled
		}
		home, err := hostruntime.CodexHome(env)
		if err != nil {
			return nil, err
		}
		return codex.Connect(ctx, codex.ProcessOptions{Executable: exe, Home: home, API: api})
	case config.RuntimeClaude:
		launch := hostruntime.DiscoverClaude(env)
		if launch.Executable == "" {
			return nil, ErrEngineNotInstalled
		}
		return claude.Connect(ctx, claude.ProcessOptions{Launch: launch, API: api})
	case config.RuntimeGrok:
		if api != nil {
			return nil, ErrEngineNotFound
		}
		exe := hostruntime.DiscoverGrok(env)
		if exe == "" {
			return nil, ErrEngineNotInstalled
		}
		return grok.Connect(ctx, grok.ProcessOptions{Executable: exe})
	case config.RuntimeAntigravity:
		if api != nil {
			return nil, ErrEngineNotFound
		}
		exe := hostruntime.DiscoverAntigravity(env)
		if exe == "" {
			return nil, ErrEngineNotInstalled
		}
		return antigravity.Connect(ctx, antigravity.ProcessOptions{Executable: exe})
	default:
		return nil, ErrEngineNotFound
	}
}

func (engines *Engines) Catalog() []EngineDescriptor {
	items := []EngineDescriptor{engineDescriptor(config.RuntimeNative)}
	for _, id := range externalRuntimeOrder {
		items = append(items, engines.entries[id].descriptor())
	}
	return items
}

func (entry *engineEntry) descriptor() EngineDescriptor {
	_, state := entry.status()
	item := engineDescriptor(entry.id)
	item.Status, item.ReasonKey = state.Status, state.ReasonKey
	return item
}

func (entry *engineEntry) status() (external.Connection, external.ConnectionState) {
	entry.mu.Lock()
	defer entry.mu.Unlock()
	if entry.connection != nil {
		return entry.connection, entry.connection.Status()
	}
	return nil, entry.state
}

func (engines *Engines) entry(id config.RuntimeID) (*engineEntry, error) {
	if entry := engines.entries[id]; entry != nil {
		return entry, nil
	}
	if id == config.RuntimeNative {
		return nil, conversationconfig.ErrRuntimeCapabilityUnsupported
	}
	return nil, ErrEngineNotFound
}

// Check bypasses TTL/backoff to explicitly refresh readiness and model catalog.
func (engines *Engines) Check(ctx context.Context, id config.RuntimeID) (EngineDescriptor, error) {
	if id == config.RuntimeNative {
		return engineDescriptor(id), nil
	}
	entry, err := engines.entry(id)
	if err != nil {
		return EngineDescriptor{}, err
	}
	entry.probeMu.Lock()
	_, _ = entry.catalog(ctx, true)
	entry.probeMu.Unlock()
	return entry.descriptor(), nil
}

// Models reads the cached model catalog without probing or spawning a CLI process.
func (engines *Engines) Models(_ context.Context, id config.RuntimeID) (external.Models, error) {
	entry, err := engines.entry(id)
	if err != nil {
		return external.Models{}, err
	}
	entry.mu.Lock()
	defer entry.mu.Unlock()
	if entry.closed || entry.connection == nil || entry.modelsExpiry.IsZero() || entry.connection.Status().Status != "ready" {
		return external.Models{}, ErrEngineNotReady
	}
	return entry.models, nil
}

func (engines *Engines) ValidateSelection(ctx context.Context, selection config.RuntimeSelection) error {
	entry, err := engines.entry(selection.Kind)
	if err != nil {
		return err
	}
	if err := selection.Validate(config.AgentKindGeneral); err != nil || selection.ModelProfileID() != "" {
		return err
	}
	entry.probeMu.Lock()
	defer entry.probeMu.Unlock()
	models, err := entry.catalog(ctx, false)
	if err != nil {
		return err
	}
	return validateEngineModel(models, selection)
}

func (entry *engineEntry) catalog(ctx context.Context, force bool) (external.Models, error) {
	connection, state := entry.status()
	entry.mu.Lock()
	closed, users, expiry, cached, retryAfter := entry.closed, entry.users, entry.modelsExpiry, entry.models, entry.retryAfter
	entry.mu.Unlock()
	if closed {
		return external.Models{}, ErrEngineNotReady
	}
	if !force {
		if state.Status == "ready" && time.Now().Before(expiry) {
			return cached, nil
		}
		if time.Now().Before(retryAfter) {
			if state.Status == "ready" && len(cached.Items) > 0 {
				return cached, nil
			}
			return external.Models{}, ErrEngineNotReady
		}
	}
	if connection != nil && ((force && users == 0) || state.Status == "unavailable") {
		if users != 0 {
			return external.Models{}, ErrOperationActive
		}
		_ = connection.Close()
		connection = nil
		entry.mu.Lock()
		entry.connection, entry.models, entry.modelsExpiry = nil, external.Models{}, time.Time{}
		entry.mu.Unlock()
	}
	if connection == nil {
		created, err := entry.factory(ctx)
		if err != nil {
			entry.record(engineFailureState(entry.id, err), nil)
			return external.Models{}, err
		}
		connection = created
		entry.mu.Lock()
		entry.connection = created
		entry.mu.Unlock()
	}
	state = connection.Status()
	var probed *external.Models
	if state.Status == "unchecked" || (force && users != 0) {
		state, probed = probeReadiness(ctx, connection)
	}
	if state.Status != "ready" {
		entry.record(state, probed)
		return external.Models{}, ErrEngineNotReady
	}
	if probed != nil {
		entry.record(state, probed)
		return *probed, nil
	}
	models, err := connection.Models(ctx)
	if err != nil {
		slog.WarnContext(ctx, "[agent-runtime] catalog read failed", "runtime", entry.id, "error", err)
		entry.mu.Lock()
		entry.retryAfter = time.Now().Add(engineRetryDelay)
		entry.mu.Unlock()
		if state.Status == "ready" && len(cached.Items) > 0 {
			return cached, nil
		}
		return external.Models{}, err
	}
	entry.record(external.ConnectionState{Status: "ready"}, &models)
	return models, nil
}

func probeReadiness(ctx context.Context, conn external.Connection) (external.ConnectionState, *external.Models) {
	norm := func(s external.ConnectionState, err error) external.ConnectionState {
		if s.Status == "" {
			s = external.ConnectionState{Status: "unavailable", ReasonKey: "agentRuntime.connectionFailed"}
		}
		if key := VersionUnsupportedReasonKey(err); key != "" {
			return external.ConnectionState{Status: "incompatible", ReasonKey: key}
		}
		return s
	}
	if probe, ok := conn.(external.CatalogProbe); ok {
		state, models, err := probe.Probe(ctx)
		if state = norm(state, err); state.Status != "ready" {
			return state, nil
		}
		return state, &models
	}
	state, err := conn.Check(ctx)
	return norm(state, err), nil
}

func (entry *engineEntry) record(state external.ConnectionState, models *external.Models) {
	if state.Status == "" {
		state = external.ConnectionState{Status: "unavailable", ReasonKey: "agentRuntime.connectionFailed"}
	}
	entry.mu.Lock()
	defer entry.mu.Unlock()
	entry.state = state
	if state.Status != "ready" {
		entry.models, entry.modelsExpiry, entry.retryAfter = external.Models{}, time.Time{}, time.Now().Add(engineRetryDelay)
		return
	}
	if models != nil {
		entry.models = *models
	}
	entry.modelsExpiry, entry.retryAfter = time.Now().Add(engineModelsTTL), time.Time{}
}

func engineFailureState(id config.RuntimeID, err error) external.ConnectionState {
	if key := VersionUnsupportedReasonKey(err); key != "" {
		return external.ConnectionState{Status: "incompatible", ReasonKey: key}
	}
	if errors.Is(err, ErrEngineNotInstalled) {
		keys := map[config.RuntimeID]string{
			config.RuntimeClaude: "agentRuntime.claudeNotInstalled", config.RuntimeGrok: "agentRuntime.grokNotInstalled",
			config.RuntimeAntigravity: "agentRuntime.antigravityNotInstalled",
		}
		key := keys[id]
		if key == "" {
			key = "agentRuntime.notInstalled"
		}
		return external.ConnectionState{Status: "not_installed", ReasonKey: key}
	}
	return external.ConnectionState{Status: "unavailable", ReasonKey: "agentRuntime.connectionFailed"}
}

func (engines *Engines) Acquire(ctx context.Context, selection config.RuntimeSelection, cfg config.Config) (external.Adapter, func(), error) {
	entry, err := engines.entry(selection.Kind)
	if err != nil {
		return nil, nil, err
	}
	if err := selection.Validate(config.AgentKindGeneral); err != nil {
		return nil, nil, err
	}
	if selection.ModelProfileID() != "" {
		return engines.acquireAPI(ctx, selection, cfg)
	}
	entry.probeMu.Lock()
	defer entry.probeMu.Unlock()
	models, err := entry.catalog(ctx, false)
	if err != nil {
		return nil, nil, err
	}
	if err := validateEngineModel(models, selection); err != nil {
		return nil, nil, err
	}
	entry.mu.Lock()
	conn := entry.connection
	if conn == nil {
		entry.mu.Unlock()
		return nil, nil, ErrEngineNotReady
	}
	entry.users++
	entry.mu.Unlock()
	var once sync.Once
	return conn, func() { once.Do(func() { entry.mu.Lock(); entry.users--; entry.mu.Unlock() }) }, nil
}

func (engines *Engines) acquireAPI(ctx context.Context, selection config.RuntimeSelection, cfg config.Config) (external.Adapter, func(), error) {
	model, err := config.ResolveRuntimeModel(&cfg, selection)
	if err != nil {
		return nil, nil, err
	}
	engines.apiMu.Lock()
	defer engines.apiMu.Unlock()
	if engines.apiClosed {
		return nil, nil, ErrEngineNotReady
	}
	conn, err := engines.apiFactory(ctx, selection.Kind, model)
	if err != nil {
		return nil, nil, err
	}
	engines.apiConnections[conn] = struct{}{}
	slog.InfoContext(ctx, "[external-runtime] acquired API connection", "runtime", selection.Kind, "profile", model.ProfileID, "model", model.Model)
	var once sync.Once
	return conn, func() {
		once.Do(func() {
			engines.apiMu.Lock()
			defer engines.apiMu.Unlock()
			if _, active := engines.apiConnections[conn]; active {
				if err := conn.Close(); err != nil {
					slog.Warn("[external-runtime] close API connection failed", "runtime", selection.Kind)
				}
				delete(engines.apiConnections, conn)
			}
		})
	}, nil
}

func selectionModelEffort(s config.RuntimeSelection) (string, string, bool) {
	switch {
	case s.Kind == config.RuntimeCodex && s.Codex != nil:
		return s.Codex.Model, s.Codex.Effort, true
	case s.Kind == config.RuntimeClaude && s.Claude != nil:
		return s.Claude.Model, s.Claude.Effort, true
	case s.Kind == config.RuntimeGrok && s.Grok != nil:
		return s.Grok.Model, s.Grok.Effort, true
	case s.Kind == config.RuntimeAntigravity && s.Antigravity != nil:
		return s.Antigravity.Model, s.Antigravity.Effort, true
	default:
		return "", "", false
	}
}

func validateEngineModel(models external.Models, selection config.RuntimeSelection) error {
	modelID, effort, ok := selectionModelEffort(selection)
	if !ok {
		return ErrEngineNotFound
	}
	for _, m := range models.Items {
		if m.ID == modelID && (effort == "" || slices.Contains(m.Efforts, effort)) {
			return nil
		}
	}
	return ErrEngineModelUnavailable
}

func (engines *Engines) Close() error {
	var failures []error
	engines.apiMu.Lock()
	engines.apiClosed = true
	for conn := range engines.apiConnections {
		failures = append(failures, conn.Close())
		delete(engines.apiConnections, conn)
	}
	engines.apiMu.Unlock()
	for _, entry := range engines.entries {
		entry.probeMu.Lock()
		entry.mu.Lock()
		entry.closed = true
		entry.models, entry.modelsExpiry = external.Models{}, time.Time{}
		conn := entry.connection
		entry.mu.Unlock()
		if conn != nil {
			if err := conn.Close(); err != nil {
				failures = append(failures, fmt.Errorf("close %s: %w", entry.id, err))
			}
			entry.mu.Lock()
			entry.state = external.ConnectionState{Status: "unavailable", ReasonKey: "agentRuntime.connectionLost"}
			entry.mu.Unlock()
		}
		entry.probeMu.Unlock()
	}
	return errors.Join(failures...)
}

// ExternalRuntime captures the selected application's engine connection.
func (engines *Engines) ExternalRuntime(cfg config.Config) *external.Runtime {
	if cfg.ActiveAgentRuntime == nil || cfg.ActiveAgentRuntime.Kind == config.RuntimeNative {
		return nil
	}
	selection, connectionKey := *cfg.ActiveAgentRuntime, ""
	if selection.ModelProfileID() != "" {
		if model, err := config.ResolveRuntimeModel(&cfg, selection); err == nil {
			encoded, _ := json.Marshal(model)
			digest := sha256.Sum256(encoded)
			connectionKey = hex.EncodeToString(digest[:])
			if selection.Kind == config.RuntimeCodex {
				connectionKey = "codex-api-v2:" + connectionKey
			}
		}
	}
	return &external.Runtime{Selection: selection, ConnectionKey: connectionKey, Acquire: func(ctx context.Context) (external.Adapter, func(), error) {
		adapter, release, err := engines.Acquire(ctx, selection, cfg)
		if err == nil {
			adapter = observeAdapter(adapter, cfg, selection)
		}
		return adapter, release, err
	}}
}

// AdmitExecution guards the final accept step against concurrent engine switches.
func (engines *Engines) AdmitExecution(ctx context.Context, sess *session.Session, prepared *config.RuntimeSelection) (func(), error) {
	engines.admission.RLock()
	want := config.RuntimeSelection{Kind: config.RuntimeNative}
	if prepared != nil {
		want = *prepared
	}
	if err := sess.ReadExternal(ctx, func(state session.ExternalState) error {
		if !reflect.DeepEqual(state.Config.Engine(), want) {
			return conversationconfig.ErrRevisionConflict
		}
		return nil
	}); err != nil {
		engines.admission.RUnlock()
		return nil, err
	}
	return engines.admission.RUnlock, nil
}

// ApplyEngineSelection validates and commits a conversation runtime switch.
func (engines *Engines) ApplyEngineSelection(ctx context.Context, native *execution.Runtime, sess *session.Session, options agentrun.Options, next conversationconfig.Config, revision uint64, cfg config.Config) (conversationconfig.Snapshot, error) {
	engines.admission.Lock()
	defer engines.admission.Unlock()
	workspace, stateRoot := options.Workspace, options.StateRoot
	if workspace == "" {
		workspace = cfg.Workspace
	}
	if stateRoot == "" {
		stateRoot = cfg.ProjectStoreDir
	}
	if err := engines.RecoverAndReconcile(ctx, options.ProjectID, sess, workspace, stateRoot); err != nil {
		return conversationconfig.Snapshot{}, err
	}
	if err := sess.ReadExternal(ctx, func(state session.ExternalState) error { return state.Projection.RequireIdle() }); err != nil {
		return conversationconfig.Snapshot{}, err
	}
	modes := []string{options.Mode}
	if options.AgentKind == config.AgentKindIDE {
		modes = []string{"ide", "agent_chat"}
	}
	for _, mode := range modes {
		candidate := options
		candidate.Mode = mode
		state, err := SessionState(candidate, sess)
		if err != nil {
			return conversationconfig.Snapshot{}, err
		}
		control, err := engines.ExternalControl(candidate, state)
		if err != nil {
			return conversationconfig.Snapshot{}, err
		}
		if status, err := control.Status(ctx); err != nil {
			return conversationconfig.Snapshot{}, err
		} else if status.Phase != agentrun.RunPhaseIdle {
			return conversationconfig.Snapshot{}, ErrOperationActive
		}
		err = native.ReleaseIdleForEngineSwitch(ctx, candidate)
		if errors.Is(err, agentschema.ErrSessionBusy) {
			return conversationconfig.Snapshot{}, ErrOperationActive
		}
		if err != nil && !errors.Is(err, execution.ErrRuntimeProjectionUnavailable) {
			return conversationconfig.Snapshot{}, err
		}
	}
	if target := next.Engine(); target.Kind != config.RuntimeNative {
		_, release, err := engines.Acquire(ctx, target, cfg)
		if err != nil {
			return conversationconfig.Snapshot{}, err
		}
		release()
	}
	return sess.SetRuntimeConfig(next, revision)
}

func (engines *Engines) RecoverAndReconcile(ctx context.Context, projectID string, sess *session.Session, workspace, stateRoot string) error {
	if err := engines.Operations.Recover(ctx, projectID, sess); err != nil {
		return err
	}
	return external.Reconcile(ctx, sess, workspace, stateRoot)
}

type statisticsAdapter struct {
	external.Adapter
	root, model, runtime string
}

func (a *statisticsAdapter) InputEstimator(input external.Input) agentmodel.InputEstimator {
	if p, ok := a.Adapter.(interface {
		InputEstimator(external.Input) agentmodel.InputEstimator
	}); ok {
		return p.InputEstimator(input)
	}
	return agentmodel.InputEstimator{}
}

func observeAdapter(adapter external.Adapter, cfg config.Config, selection config.RuntimeSelection) external.Adapter {
	model, _, _ := selectionModelEffort(selection)
	if settings, err := config.ResolveRuntimeModel(&cfg, selection); err == nil {
		model = settings.Model
	}
	return &statisticsAdapter{Adapter: adapter, root: cfg.ProjectStoreDir, model: model, runtime: string(selection.Kind)}
}

func (a *statisticsAdapter) Run(ctx context.Context, input external.Input, host external.Host) (result external.Result, err error) {
	started, finished := time.Now().UTC(), false
	defer func() {
		if errors.Is(err, external.ErrSessionUnavailable) && result.Usage == nil {
			return
		}
		call := statistics.Call{
			ID: rand.Text(), At: started, Kind: statistics.RuntimeTurn, Model: a.model,
			Runtime: a.runtime, DurationMS: time.Since(started).Milliseconds(), Failed: err != nil || !finished,
		}
		if u := result.Usage; u != nil {
			call.Usage = &statistics.Usage{
				Prompt: int64(u.PromptTokens), Cached: int64(u.PromptTokenDetails.CachedTokens),
				CacheWrite: int64(u.PromptTokenDetails.CacheWriteTokens), Output: int64(u.CompletionTokens), Total: int64(u.TotalTokens),
			}
		}
		statistics.RecordCall(a.root, call)
	}()
	result, err = a.Adapter.Run(ctx, input, host)
	finished = true
	return result, err
}
