package platform

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"denova/internal/portablepath"
	"github.com/google/uuid"
)

var supportedPermissions = []string{"agents.run", "tools.invoke", "tools.write", "gameData", "pluginData", "library.read", "library.write", "assets.read", "assets.write", "images.generate", "stories.read", "stories.write", "settings.write", "project.content.read", "project.content.write"}

type RuntimeConfiguration struct {
	Settings       map[string]any `json:"settings"`
	Setup          map[string]any `json:"setup,omitempty"`
	frozenSettings map[string]map[string]any
}

type RuntimeContext struct {
	Source      ReleaseRef `json:"source"`
	Scope       Scope      `json:"scope"`
	Locale      string     `json:"locale"`
	Theme       string     `json:"theme"`
	Environment string     `json:"environment"`
	RuntimeConfiguration
}

type Connection struct {
	BaseURL    string `json:"baseUrl"`
	Token      string `json:"token"`
	ConsumerID string `json:"consumerId,omitempty"`
}

type RuntimeSnapshot struct {
	ID         string         `json:"id"`
	Status     string         `json:"status"`
	ViewURL    string         `json:"viewUrl,omitempty"`
	Connection Connection     `json:"connection"`
	Context    RuntimeContext `json:"context"`
}

type OpenOptions struct {
	hostOnly     bool
	ParentOrigin string `json:"-"`
	Locale       string `json:"locale"`
	Theme        string `json:"theme"`
}

type ActivatePlugin struct {
	ConsumerID string            `json:"consumerId,omitempty"`
	ViewID     string            `json:"viewId,omitempty"`
	PluginID   string            `json:"pluginId"`
	ReleaseID  string            `json:"releaseId"`
	Scope      Scope             `json:"scope"`
	Settings   map[string]any    `json:"settings"`
	Models     map[string]string `json:"models"`
	OpenOptions
}

type CapabilityState struct {
	Implemented bool `json:"implemented"`
	Granted     bool `json:"granted"`
	Applicable  bool `json:"applicable"`
	Configured  bool `json:"configured"`
}

type Capabilities struct {
	APIMajor      int                        `json:"apiMajor"`
	HostVersion   string                     `json:"hostVersion"`
	Permissions   []string                   `json:"permissions"`
	Capabilities  map[string]CapabilityState `json:"capabilities"`
	Models        map[string]bool            `json:"models"`
	Limits        map[string]int             `json:"limits"`
	SchemaDialect string                     `json:"schemaDialect"`
}

type runtimeConsumer struct {
	ctx    context.Context
	cancel context.CancelFunc
	token  string
}

type consumerContextKey struct{}

type consumerRequest struct {
	id  string
	ctx context.Context
}

type activation struct {
	release    Release
	context    RuntimeContext
	connection Connection
	grants     []string
	process    *backendProcess
	dataDir    string
}

type Runtime struct {
	hostOnly     bool
	manager      *Manager
	id           string
	ctx          context.Context
	cancel       context.CancelFunc
	server       *http.Server
	baseURL      string
	parentOrigin string
	owner        *activation
	providers    map[string]*activation
	models       map[string]string
	dataMu       sync.Mutex
	mu           sync.RWMutex
	closeMu      sync.Mutex
	status       string
	consumers    map[string]runtimeConsumer
}

func (m *Manager) OpenInstance(ctx context.Context, id string, options OpenOptions) (RuntimeSnapshot, error) {
	m.runtimeMu.Lock()
	defer m.runtimeMu.Unlock()
	if cur := m.runtimes[id]; cur != nil && cur.ctx.Err() == nil {
		return cur.snapshot(), nil
	}
	if err := m.stopLocked(ctx, id); err != nil {
		return RuntimeSnapshot{}, err
	}
	inst, err := m.Instance(id)
	if err != nil {
		return RuntimeSnapshot{}, err
	}
	rel, _, err := m.release(ReleaseRef{Package: PackageRef{Kind: Game, ID: inst.GameID}, ReleaseID: inst.ReleaseID})
	if err != nil {
		return RuntimeSnapshot{}, err
	}
	pins, err := m.resolveDependencies(rel.Manifest, inst.Dependencies)
	if err != nil {
		return RuntimeSnapshot{}, err
	}
	if !slices.Equal(pins, inst.Dependencies) {
		return RuntimeSnapshot{}, failure("DEPENDENCY_UNAVAILABLE", "Saved dependency binding is incomplete")
	}
	rt, err := m.startRuntime(id, rel, Scope{Kind: "game-instance", InstanceID: id, ProjectID: inst.ProjectID, StoryID: inst.StoryID}, pins, RuntimeConfiguration{Setup: inst.Setup}, inst.Models, options)
	if err != nil {
		return RuntimeSnapshot{}, err
	}
	m.runtimes[id] = rt
	return rt.snapshot(), nil
}

func (m *Manager) ActivatePlugin(ctx context.Context, request ActivatePlugin) (RuntimeSnapshot, error) {
	if request.Scope.Kind != "project" && request.Scope.Kind != "session" {
		return RuntimeSnapshot{}, failure("INVALID_ARGUMENT", "Plugin test target must be an explicit Project or Session")
	}
	if _, _, err := m.registry.Resolve(request.Scope.ProjectID, true); err != nil {
		return RuntimeSnapshot{}, err
	}
	if request.Scope.Kind == "session" && request.Scope.SessionID == "" {
		return RuntimeSnapshot{}, failure("INVALID_ARGUMENT", "Session target is required")
	}
	m.runtimeMu.Lock()
	defer m.runtimeMu.Unlock()
	environment := (ReleaseRef{ReleaseID: request.ReleaseID}).Environment()
	id := stableID("plugin", request.PluginID, request.Scope.Kind, request.Scope.ProjectID, request.Scope.SessionID)
	if environment == "preview" {
		id = "preview-" + stableID(id, request.ReleaseID)
		request.Scope = Scope{Kind: "project", ProjectID: request.Scope.ProjectID, SessionID: id}
	}
	release, _, err := m.release(ReleaseRef{Package: PackageRef{Kind: Plugin, ID: request.PluginID}, ReleaseID: request.ReleaseID})
	if err != nil {
		return RuntimeSnapshot{}, err
	}
	pins, err := m.resolveDependencies(release.Manifest, nil)
	if err != nil {
		return RuntimeSnapshot{}, err
	}
	slots, err := m.modelRequirements(release, pins)
	if err != nil {
		return RuntimeSnapshot{}, err
	}
	models := map[string]string{}
	for _, slot := range slots {
		if value := request.Models[slot.Key]; value != "" {
			models[slot.Key] = value
		}
	}
	request.Models = models
	if cur := m.runtimes[id]; cur != nil && cur.ctx.Err() == nil {
		cfg, err := m.settingsValues(cur.owner.release, environment, request.Settings)
		if err != nil {
			return RuntimeSnapshot{}, err
		}
		requested, _ := json.Marshal([]any{request.ReleaseID, cfg, request.Models})
		existing, _ := json.Marshal([]any{cur.owner.release.Ref.ReleaseID, cur.owner.context.Settings, cur.models})
		if string(requested) != string(existing) {
			return RuntimeSnapshot{}, failure("RUNTIME_RESTART_REQUIRED", "Stop the active runtime before changing its release, models or configuration")
		}
		for _, pin := range pins {
			provider := cur.providers[pin.PluginID]
			if provider == nil || provider.release.Ref.ReleaseID != pin.ReleaseID {
				return RuntimeSnapshot{}, failure("RUNTIME_RESTART_REQUIRED", "Plugin dependency changed")
			}
			settings, err := m.settingsValues(provider.release, environment, nil)
			if err != nil {
				return RuntimeSnapshot{}, err
			}
			reqJSON, _ := json.Marshal(settings)
			frozenJSON, _ := json.Marshal(provider.context.Settings)
			if string(reqJSON) != string(frozenJSON) {
				return RuntimeSnapshot{}, failure("RUNTIME_RESTART_REQUIRED", "Plugin dependency settings changed")
			}
		}
		return cur.retainConsumer(request.ConsumerID, request.ViewID)
	}
	if err := m.stopLocked(ctx, id); err != nil {
		return RuntimeSnapshot{}, err
	}
	cfg, err := m.settingsValues(release, environment, request.Settings)
	if err != nil {
		return RuntimeSnapshot{}, err
	}
	if err := m.validateModels(release, pins, request.Scope.ProjectID, request.Models); err != nil {
		return RuntimeSnapshot{}, err
	}
	if err := validateConsumer(release.Manifest, request.ConsumerID, request.ViewID); err != nil {
		return RuntimeSnapshot{}, err
	}
	rt, err := m.startRuntime(id, release, request.Scope, pins, RuntimeConfiguration{Settings: cfg}, request.Models, request.OpenOptions)
	if err != nil {
		return RuntimeSnapshot{}, err
	}
	m.runtimes[id] = rt
	return rt.retainConsumer(request.ConsumerID, request.ViewID)
}

func (m *Manager) startRuntime(id string, owner Release, scope Scope, pins []DependencyPin, configuration RuntimeConfiguration, models map[string]string, options OpenOptions) (*Runtime, error) {
	parent, err := url.Parse(options.ParentOrigin)
	if !options.hostOnly && (err != nil || parent.Host == "" || (parent.Scheme != "http" && parent.Scheme != "https" && options.ParentOrigin != "mygo://localhost") || parent.Path != "") {
		return nil, failure("INVALID_ARGUMENT", "A trusted parent origin is required")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	rt := &Runtime{manager: m, id: id, ctx: ctx, cancel: cancel, baseURL: "http://" + listener.Addr().String(), parentOrigin: options.ParentOrigin, providers: map[string]*activation{}, models: models, status: "starting", hostOnly: options.hostOnly}
	succeeded := false
	defer func() {
		if !succeeded {
			_ = listener.Close()
			_ = rt.close(context.Background())
		}
	}()
	releases := []Release{owner}
	for _, pin := range pins {
		rel, _, err := m.release(ReleaseRef{Package: PackageRef{Kind: Plugin, ID: pin.PluginID}, ReleaseID: pin.ReleaseID})
		if err != nil {
			return nil, err
		}
		releases = append(releases, rel)
	}
	if err := m.checkProjectPlugins(scope.ProjectID, releases); err != nil {
		return nil, err
	}
	for index, release := range releases {
		_, installed, err := m.release(release.Ref)
		if err != nil {
			return nil, err
		}
		if !installed.Enabled || installed.Removed {
			return nil, failure("DEPENDENCY_UNAVAILABLE", "Package %s is disabled", release.Manifest.ID)
		}
		if err := compatibleManifest(release.Manifest); err != nil {
			return nil, err
		}
		if err := portablepath.PreflightTree(m.releasePath(release.Ref)); err != nil {
			return nil, err
		}
		env := owner.Ref.Environment()
		if scope.Kind == "upgrade" {
			env = "preview"
		}
		var settings map[string]any
		if configuration.frozenSettings != nil {
			var ok bool
			if settings, ok = configuration.frozenSettings[release.Manifest.ID]; !ok {
				return nil, failure("INVALID_CONFIGURATION", "Missing frozen plugin settings")
			}
		} else {
			supplied := map[string]any{}
			if index == 0 {
				supplied = configuration.Settings
			}
			if settings, err = m.settingsValues(release, env, supplied); err != nil {
				return nil, err
			}
		}
		locale, theme := "en-US", "dark"
		if options.Locale == "zh-CN" {
			locale = "zh-CN"
		}
		if options.Theme == "light" {
			theme = "light"
		}
		act := &activation{
			release:    release,
			context:    RuntimeContext{Source: release.Ref, Scope: scope, Locale: locale, Theme: theme, Environment: env, RuntimeConfiguration: RuntimeConfiguration{Settings: settings}},
			grants:     slices.Clone(release.Grants),
			connection: Connection{BaseURL: rt.baseURL + "/api/platform/v1", Token: randomToken()},
		}
		if release.Ref.Package.Kind == Game {
			if act.context.Setup, err = m.gameSetup(release, configuration.Setup); err != nil {
				return nil, err
			}
			act.dataDir = filepath.Join(m.instancePath(release.Manifest.ID, scope.InstanceID), "data")
			if scope.StoryID != "" {
				_, layout, err := m.registry.Resolve(scope.ProjectID, true)
				if err != nil {
					return nil, err
				}
				act.dataDir = filepath.Join(layout.StoreRoot, "extensions", release.Manifest.ID, scope.StoryID, "data")
			}
		} else {
			act.dataDir = filepath.Join(m.packagePath(release.Ref.Package), "data", stableID(scope.Kind, scope.ProjectID, scope.InstanceID, scope.SessionID, scope.StoryID, scope.BranchID))
		}
		if err := os.MkdirAll(act.dataDir, 0o700); err != nil {
			return nil, err
		}
		key := release.Manifest.ID
		if release.Ref.Package.Kind == Game {
			key = "local:"
		}
		rt.providers[key] = act
		if index == 0 {
			rt.owner = act
		}
	}
	rt.server = &http.Server{Handler: rt, ReadHeaderTimeout: 10 * time.Second, MaxHeaderBytes: 32 << 10}
	launch("platform_http_runtime", cancel, func() {
		if err := rt.server.Serve(listener); err != nil && err != http.ErrServerClosed {
			slog.Error("platform_http_runtime_failed", "runtime", id, "error", err)
			cancel()
		}
	})
	for _, provider := range rt.providers {
		if provider.release.Manifest.backend() != nil {
			proc, err := startBackend(rt, provider)
			if err != nil {
				return nil, err
			}
			provider.process = proc
		}
	}
	rt.mu.Lock()
	rt.status = "running"
	rt.mu.Unlock()
	succeeded = true
	launch("platform_runtime_cleanup", cancel, func() {
		<-ctx.Done()
		if err := rt.close(context.Background()); err != nil {
			slog.Error("platform_runtime_cleanup_failed", "runtime", id, "error", err)
		}
	})
	slog.Info("platform_runtime_started", "runtime", id, "package", owner.Manifest.ID, "scope", scope.Kind)
	return rt, nil
}

func (r *Runtime) snapshot() RuntimeSnapshot {
	r.mu.RLock()
	status := r.status
	r.mu.RUnlock()
	if r.ctx.Err() != nil && status != "stopped" {
		status = "failed"
	}
	viewURL := ""
	if r.owner.release.Manifest.Game != nil {
		viewURL = r.baseURL + "/views/" + r.owner.release.Manifest.Game.ViewID + "/"
	}
	return RuntimeSnapshot{ID: r.id, Status: status, ViewURL: viewURL, Connection: r.owner.connection, Context: r.owner.context}
}

func (r *Runtime) uses(kind Kind, id string) bool {
	for _, p := range r.providers {
		if p.release.Ref.Package == (PackageRef{Kind: kind, ID: id}) {
			return true
		}
	}
	return false
}

func (m *Manager) RuntimeSnapshots() []RuntimeSnapshot {
	m.runtimeMu.Lock()
	defer m.runtimeMu.Unlock()
	items := make([]RuntimeSnapshot, 0, len(m.runtimes))
	for _, rt := range m.runtimes {
		item := rt.snapshot()
		item.Connection = Connection{}
		items = append(items, item)
	}
	return items
}

func (m *Manager) Stop(ctx context.Context, id string) error {
	m.runtimeMu.Lock()
	defer m.runtimeMu.Unlock()
	return m.stopLocked(ctx, id)
}

func (m *Manager) stopLocked(ctx context.Context, id string) error {
	rt := m.runtimes[id]
	if rt == nil {
		return nil
	}
	if err := rt.close(ctx); err != nil {
		return err
	}
	delete(m.runtimes, id)
	return nil
}

func (m *Manager) Close(ctx context.Context) error {
	m.runtimeMu.Lock()
	defer m.runtimeMu.Unlock()
	for id := range m.runtimes {
		if err := m.stopLocked(ctx, id); err != nil {
			return err
		}
	}
	if m.agents != nil {
		return m.agents.Close(ctx)
	}
	return nil
}

func (r *Runtime) close(ctx context.Context) error {
	r.closeMu.Lock()
	defer r.closeMu.Unlock()
	r.mu.Lock()
	if r.status == "stopped" {
		r.mu.Unlock()
		return nil
	}
	r.status = "stopping"
	r.mu.Unlock()
	r.cancel()
	if r.manager.stories != nil && r.owner != nil && r.owner.context.Scope.StoryID != "" {
		if err := r.manager.stories.StopRuntime(ctx, r.owner.context.Scope); err != nil {
			return err
		}
	}
	if r.manager.resources != nil {
		if err := r.manager.resources.StopRuntime(ctx, r); err != nil {
			return err
		}
	}
	if r.manager.agents != nil {
		if err := r.manager.agents.StopRuntime(ctx, r); err != nil {
			return err
		}
	}
	for _, p := range r.providers {
		if p.process != nil {
			p.process.close()
		}
	}
	if r.server != nil {
		if err := r.server.Shutdown(ctx); err != nil {
			_ = r.server.Close()
			return err
		}
	}
	r.mu.Lock()
	r.status = "stopped"
	r.mu.Unlock()
	slog.Info("platform_runtime_stopped", "runtime", r.id)
	return nil
}

// --- Consumers, runtime settings & capabilities ---

func (r *Runtime) retainConsumer(id, viewID string) (RuntimeSnapshot, error) {
	if err := validateConsumer(r.owner.release.Manifest, id, viewID); err != nil {
		return RuntimeSnapshot{}, err
	}
	r.mu.Lock()
	if id != "" {
		if r.consumers == nil {
			r.consumers = map[string]runtimeConsumer{}
		}
		if _, exists := r.consumers[id]; !exists {
			ctx, cancel := context.WithCancel(r.ctx)
			r.consumers[id] = runtimeConsumer{ctx: ctx, cancel: cancel, token: randomToken()}
		}
	}
	consumer := r.consumers[id]
	r.mu.Unlock()
	res := r.snapshot()
	res.Connection.ConsumerID = id
	if id != "" {
		res.Connection.Token = consumer.token
	}
	if viewID != "" {
		res.ViewURL = r.baseURL + "/views/" + viewID + "/"
	}
	return res, nil
}

func validateConsumer(manifest Manifest, id, viewID string) error {
	if id != "" {
		if _, err := uuid.Parse(id); err != nil {
			return failure("INVALID_ARGUMENT", "Consumer ID must be a UUID")
		}
	}
	if viewID != "" && !slices.ContainsFunc(manifest.Views, func(v View) bool { return v.ID == viewID }) {
		return failure("NOT_FOUND", "View %s is not declared", viewID)
	}
	return nil
}

func (m *Manager) ReleaseConsumer(ctx context.Context, runtimeID, consumerID string) error {
	m.runtimeMu.Lock()
	defer m.runtimeMu.Unlock()
	rt := m.runtimes[runtimeID]
	if rt == nil {
		return nil
	}
	rt.mu.Lock()
	consumer, exists := rt.consumers[consumerID]
	if exists {
		delete(rt.consumers, consumerID)
		consumer.cancel()
	}
	empty := len(rt.consumers) == 0
	rt.mu.Unlock()
	if exists && empty {
		return m.stopLocked(ctx, runtimeID)
	}
	return nil
}

func (r *Runtime) executionContext(request context.Context) context.Context {
	if owner, ok := request.Value(consumerContextKey{}).(consumerRequest); ok {
		return owner.ctx
	}
	return r.ctx
}

func (r *Runtime) serveSettings(w http.ResponseWriter, request *http.Request, caller *activation) error {
	if caller != r.owner || r.hostOnly {
		return failure("PERMISSION_DENIED", "Settings belong to the owning extension view")
	}
	if caller.context.Environment != "installed" {
		return failure("UNSUPPORTED", "Preview settings are local to the preview")
	}
	ref := caller.release.Ref.Package
	switch request.Method {
	case http.MethodGet:
		doc, err := r.manager.PackageConfiguration(caller.release.Ref, caller.context.Locale)
		return writeJSONResult(w, doc, err)
	case http.MethodPut:
		if !slices.Contains(caller.grants, "settings.write") {
			return failure("PERMISSION_DENIED", "settings.write is not granted")
		}
		input, err := readJSONBody[ConfigurationInput](request)
		if err != nil {
			return err
		}
		if input.ReleaseID != caller.release.Ref.ReleaseID {
			return failure("PERMISSION_DENIED", "Settings belong to the bound release")
		}
		doc, err := r.manager.SavePackageConfiguration(ref.Kind, ref.ID, caller.context.Locale, input)
		return writeJSONResult(w, doc, err)
	default:
		return failure("NOT_FOUND", "Settings route is unavailable")
	}
}

func (r *Runtime) capabilities(caller *activation) Capabilities {
	result := Capabilities{
		APIMajor: APIMajor, HostVersion: hostVersion(), Permissions: slices.Clone(caller.grants),
		Capabilities: map[string]CapabilityState{}, Models: map[string]bool{},
		SchemaDialect: "https://json-schema.org/draft/2020-12/schema",
		Limits:        map[string]int{"requestBytes": MaxDefinitionBytes, "fileBytes": MaxFileBytes, "instructionsBytes": 256 << 10, "assetBytes": MaxAssetBytes, "libraryItemBytes": MaxLibraryItemBytes, "libraryPageItems": 100, "imagePromptBytes": 64 << 10},
	}
	hasProject := caller.context.Scope.ProjectID != ""
	result.Models["builtin/assistant"] = r.models["builtin/assistant"] != ""
	for _, slot := range caller.release.Manifest.ModelSlots {
		key := caller.release.Manifest.ID + "/" + slot.ID
		if caller.release.Ref.Package.Kind == Game {
			key = "local:" + slot.ID
		}
		result.Models[key] = r.models[key] != ""
	}
	for _, perm := range supportedPermissions {
		state := CapabilityState{Implemented: true, Granted: slices.Contains(caller.grants, perm), Applicable: true, Configured: true}
		switch perm {
		case "agents.run":
			state.Implemented, state.Applicable, state.Configured = r.manager.agents != nil, hasProject, result.Models["builtin/assistant"]
			for _, def := range caller.release.Manifest.privateAgents() {
				if r.manager.agents == nil {
					break
				}
				cfg, err := r.manager.agents.definition(r, caller, "local:"+def.ID)
				state.Configured = state.Configured || err == nil && cfg.ModelProfile != ""
			}
		case "library.read", "library.write", "assets.read", "assets.write", "images.generate":
			state.Implemented = r.manager.resources != nil && r.manager.resources.host != nil
			state.Applicable = hasProject
			if perm == "library.write" && state.Implemented {
				_, state.Implemented = r.manager.resources.host.(LibraryWriter)
			}
			if perm == "images.generate" {
				state.Configured = false
				if state.Implemented && hasProject {
					models, err := r.manager.resources.host.ImageModels(r.ctx, caller.context.Scope.ProjectID)
					state.Configured = err == nil && len(models) > 0
				}
			}
		case "project.content.read", "project.content.write":
			state.Applicable = hasProject && len(caller.release.Manifest.ProjectContent) > 0
			state.Implemented = false
			if r.manager.resources != nil {
				_, state.Implemented = r.manager.resources.host.(ProjectContentHost)
			}
		case "stories.read", "stories.write":
			state.Implemented = r.manager.stories != nil
			state.Applicable = caller.context.Scope.Kind == "game-instance" && caller.context.Scope.StoryID != "" && caller.context.Scope.InstanceID != ""
		case "gameData":
			state.Applicable = caller.release.Ref.Package.Kind == Game && caller.process == nil
		case "pluginData":
			state.Applicable = caller.release.Ref.Package.Kind == Plugin && caller.process == nil
		case "settings.write":
			state.Applicable = caller == r.owner && !r.hostOnly && caller.context.Environment == "installed"
		}
		result.Capabilities[perm] = state
	}
	return result
}

func randomToken() string {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		panic(fmt.Errorf("create runtime credential: %w", err))
	}
	return hex.EncodeToString(raw[:])
}

func launch(operation string, failed func(), work func()) {
	go func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				slog.Error("platform_worker_panicked", "operation", operation, "panic", recovered)
				failed()
			}
		}()
		work()
	}()
}
