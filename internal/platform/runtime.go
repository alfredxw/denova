package platform

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"denova/internal/portablepath"
	"github.com/Masterminds/semver/v3"
	"github.com/google/uuid"
)

var supportedPermissions = []string{"agents.run", "tools.invoke", "tools.write", "gameData", "pluginData", "library.read", "library.write", "assets.read", "assets.write", "images.generate", "stories.read", "stories.write", "settings.write", "project.content.read", "project.content.write"}

type (
	RuntimeConfiguration struct {
		Settings       map[string]any `json:"settings"`
		Setup          map[string]any `json:"setup,omitempty"`
		frozenSettings map[string]map[string]any
	}
	RuntimeContext struct {
		Source      ReleaseRef `json:"source"`
		Scope       Scope      `json:"scope"`
		Locale      string     `json:"locale"`
		Theme       string     `json:"theme"`
		Environment string     `json:"environment"`
		RuntimeConfiguration
	}
	Connection struct {
		BaseURL    string `json:"baseUrl"`
		Token      string `json:"token"`
		ConsumerID string `json:"consumerId,omitempty"`
	}
	RuntimeSnapshot struct {
		ID         string         `json:"id"`
		Status     string         `json:"status"`
		ViewURL    string         `json:"viewUrl,omitempty"`
		Connection Connection     `json:"connection"`
		Context    RuntimeContext `json:"context"`
	}
	OpenOptions struct {
		hostOnly     bool
		ParentOrigin string `json:"-"`
		Locale       string `json:"locale"`
		Theme        string `json:"theme"`
	}
	ActivatePlugin struct {
		ConsumerID string            `json:"consumerId,omitempty"`
		ViewID     string            `json:"viewId,omitempty"`
		PluginID   string            `json:"pluginId"`
		ReleaseID  string            `json:"releaseId"`
		Scope      Scope             `json:"scope"`
		Settings   map[string]any    `json:"settings"`
		Models     map[string]string `json:"models"`
		OpenOptions
	}
	CapabilityState struct {
		Implemented bool `json:"implemented"`
		Granted     bool `json:"granted"`
		Applicable  bool `json:"applicable"`
		Configured  bool `json:"configured"`
	}
	Capabilities struct {
		APIMajor      int                        `json:"apiMajor"`
		HostVersion   string                     `json:"hostVersion"`
		Permissions   []string                   `json:"permissions"`
		Capabilities  map[string]CapabilityState `json:"capabilities"`
		Models        map[string]bool            `json:"models"`
		Limits        map[string]int             `json:"limits"`
		SchemaDialect string                     `json:"schemaDialect"`
	}
	runtimeConsumer struct {
		ctx    context.Context
		cancel context.CancelFunc
		token  string
	}
	consumerContextKey struct{}
	consumerRequest    struct {
		id  string
		ctx context.Context
	}
	activation struct {
		release    Release
		context    RuntimeContext
		connection Connection
		grants     []string
		process    *backendProcess
		dataDir    string
	}
	Runtime struct {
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
	backendProcess struct {
		command   *exec.Cmd
		baseURL   string
		token     string
		stdin     io.WriteCloser
		done      chan struct{}
		once      sync.Once
		tempDir   string
		terminate func()
	}
)

func (c *activation) hasGrant(perm string) bool { return slices.Contains(c.grants, perm) }

var localHTTPClient = &http.Client{
	Transport:     &http.Transport{Proxy: nil, ResponseHeaderTimeout: 0},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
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

func (m *Manager) ActivatePlugin(ctx context.Context, req ActivatePlugin) (RuntimeSnapshot, error) {
	if req.Scope.Kind != "project" && req.Scope.Kind != "session" {
		return RuntimeSnapshot{}, failure("INVALID_ARGUMENT", "Plugin test target must be an explicit Project or Session")
	}
	if _, _, err := m.registry.Resolve(req.Scope.ProjectID, true); err != nil {
		return RuntimeSnapshot{}, err
	}
	if req.Scope.Kind == "session" && req.Scope.SessionID == "" {
		return RuntimeSnapshot{}, failure("INVALID_ARGUMENT", "Session target is required")
	}
	m.runtimeMu.Lock()
	defer m.runtimeMu.Unlock()
	env := (ReleaseRef{ReleaseID: req.ReleaseID}).Environment()
	id := stableID("plugin", req.PluginID, req.Scope.Kind, req.Scope.ProjectID, req.Scope.SessionID)
	if env == "preview" {
		id = "preview-" + stableID(id, req.ReleaseID)
		req.Scope = Scope{Kind: "project", ProjectID: req.Scope.ProjectID, SessionID: id}
	}
	rel, _, err := m.release(ReleaseRef{Package: PackageRef{Kind: Plugin, ID: req.PluginID}, ReleaseID: req.ReleaseID})
	if err != nil {
		return RuntimeSnapshot{}, err
	}
	pins, err := m.resolveDependencies(rel.Manifest, nil)
	if err != nil {
		return RuntimeSnapshot{}, err
	}
	slots, err := m.modelRequirements(rel, pins)
	if err != nil {
		return RuntimeSnapshot{}, err
	}
	models := map[string]string{}
	for _, slot := range slots {
		if value := req.Models[slot.Key]; value != "" {
			models[slot.Key] = value
		}
	}
	req.Models = models
	if cur := m.runtimes[id]; cur != nil && cur.ctx.Err() == nil {
		cfg, err := m.settingsValues(cur.owner.release, env, req.Settings)
		if err != nil {
			return RuntimeSnapshot{}, err
		}
		if !sameJSON([]any{req.ReleaseID, cfg, req.Models}, []any{cur.owner.release.Ref.ReleaseID, cur.owner.context.Settings, cur.models}) {
			return RuntimeSnapshot{}, failure("RUNTIME_RESTART_REQUIRED", "Stop the active runtime before changing its release, models or configuration")
		}
		for _, pin := range pins {
			p := cur.providers[pin.PluginID]
			if p == nil || p.release.Ref.ReleaseID != pin.ReleaseID {
				return RuntimeSnapshot{}, failure("RUNTIME_RESTART_REQUIRED", "Plugin dependency changed")
			}
			if settings, err := m.settingsValues(p.release, env, nil); err != nil {
				return RuntimeSnapshot{}, err
			} else if !sameJSON(settings, p.context.Settings) {
				return RuntimeSnapshot{}, failure("RUNTIME_RESTART_REQUIRED", "Plugin dependency settings changed")
			}
		}
		return cur.retainConsumer(req.ConsumerID, req.ViewID)
	}
	if err := m.stopLocked(ctx, id); err != nil {
		return RuntimeSnapshot{}, err
	}
	cfg, err := m.settingsValues(rel, env, req.Settings)
	if err != nil {
		return RuntimeSnapshot{}, err
	}
	if err := m.validateModels(rel, pins, req.Scope.ProjectID, req.Models); err != nil {
		return RuntimeSnapshot{}, err
	}
	if err := validateConsumer(rel.Manifest, req.ConsumerID, req.ViewID); err != nil {
		return RuntimeSnapshot{}, err
	}
	rt, err := m.startRuntime(id, rel, req.Scope, pins, RuntimeConfiguration{Settings: cfg}, req.Models, req.OpenOptions)
	if err != nil {
		return RuntimeSnapshot{}, err
	}
	m.runtimes[id] = rt
	return rt.retainConsumer(req.ConsumerID, req.ViewID)
}

func (m *Manager) startRuntime(id string, owner Release, scope Scope, pins []DependencyPin, cfg RuntimeConfiguration, models map[string]string, options OpenOptions) (*Runtime, error) {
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
	type bound struct {
		rel  Release
		inst Installed
	}
	_, ownerInst, err := m.release(owner.Ref)
	if err != nil {
		return nil, err
	}
	entries, releases := []bound{{owner, ownerInst}}, []Release{owner}
	for _, pin := range pins {
		rel, inst, err := m.release(ReleaseRef{Package: PackageRef{Kind: Plugin, ID: pin.PluginID}, ReleaseID: pin.ReleaseID})
		if err != nil {
			return nil, err
		}
		entries, releases = append(entries, bound{rel, inst}), append(releases, rel)
	}
	if err := m.checkProjectPlugins(scope.ProjectID, releases); err != nil {
		return nil, err
	}
	locale, theme, env := "en-US", "dark", owner.Ref.Environment()
	if options.Locale == "zh-CN" {
		locale = "zh-CN"
	}
	if options.Theme == "light" {
		theme = "light"
	}
	if scope.Kind == "upgrade" {
		env = "preview"
	}
	for index, entry := range entries {
		rel := entry.rel
		if !entry.inst.active() {
			return nil, failure("DEPENDENCY_UNAVAILABLE", "Package %s is disabled", rel.Manifest.ID)
		}
		if err := compatibleManifest(rel.Manifest); err != nil {
			return nil, err
		}
		if err := portablepath.PreflightTree(m.releasePath(rel.Ref)); err != nil {
			return nil, err
		}
		var settings map[string]any
		if cfg.frozenSettings != nil {
			var ok bool
			if settings, ok = cfg.frozenSettings[rel.Manifest.ID]; !ok {
				return nil, failure("INVALID_CONFIGURATION", "Missing frozen plugin settings")
			}
		} else {
			var supplied map[string]any
			if index == 0 {
				supplied = cfg.Settings
			}
			if settings, err = m.settingsValues(rel, env, supplied); err != nil {
				return nil, err
			}
		}
		act := &activation{
			release: rel, grants: slices.Clone(rel.Grants),
			context:    RuntimeContext{Source: rel.Ref, Scope: scope, Locale: locale, Theme: theme, Environment: env, RuntimeConfiguration: RuntimeConfiguration{Settings: settings}},
			connection: Connection{BaseURL: rt.baseURL + "/api/platform/v1", Token: randomToken()},
		}
		key := rel.Manifest.ID
		if rel.Ref.Package.Kind == Game {
			key = "local:"
			if act.context.Setup, err = m.gameSetup(rel, cfg.Setup); err != nil {
				return nil, err
			}
			act.dataDir = filepath.Join(m.instancePath(rel.Manifest.ID, scope.InstanceID), "data")
			if scope.StoryID != "" {
				_, layout, err := m.registry.Resolve(scope.ProjectID, true)
				if err != nil {
					return nil, err
				}
				act.dataDir = filepath.Join(layout.StoreRoot, "extensions", rel.Manifest.ID, scope.StoryID, "data")
			}
		} else {
			act.dataDir = filepath.Join(m.packagePath(rel.Ref.Package), "data", stableID(scope.Kind, scope.ProjectID, scope.InstanceID, scope.SessionID, scope.StoryID, scope.BranchID))
		}
		if err := os.MkdirAll(act.dataDir, 0o700); err != nil {
			return nil, err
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
	for _, p := range rt.providers {
		if p.release.Manifest.backend() != nil {
			if p.process, err = startBackend(rt, p); err != nil {
				return nil, err
			}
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

func (m *Manager) stopRuntimesLocked(ctx context.Context, match func(*Runtime) bool) error {
	ids := []string{}
	for id, rt := range m.runtimes {
		if match(rt) {
			rt.cancel()
			ids = append(ids, id)
		}
	}
	for _, id := range ids {
		if err := m.stopLocked(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) Close(ctx context.Context) error {
	m.runtimeMu.Lock()
	defer m.runtimeMu.Unlock()
	if err := m.stopRuntimesLocked(ctx, func(*Runtime) bool { return true }); err != nil {
		return err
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
	if request.Method == http.MethodGet {
		doc, err := r.manager.PackageConfiguration(caller.release.Ref, caller.context.Locale)
		return writeJSONResult(w, doc, err)
	}
	if !caller.hasGrant("settings.write") {
		return failure("PERMISSION_DENIED", "settings.write is not granted")
	}
	input, err := readJSONBody[ConfigurationInput](request)
	if err != nil {
		return err
	}
	if input.ReleaseID != caller.release.Ref.ReleaseID {
		return failure("PERMISSION_DENIED", "Settings belong to the bound release")
	}
	ref := caller.release.Ref.Package
	doc, err := r.manager.SavePackageConfiguration(ref.Kind, ref.ID, caller.context.Locale, input)
	return writeJSONResult(w, doc, err)
}

func (r *Runtime) capabilities(caller *activation) Capabilities {
	res := Capabilities{
		APIMajor: APIMajor, HostVersion: hostVersion(), Permissions: slices.Clone(caller.grants),
		Capabilities: map[string]CapabilityState{}, Models: map[string]bool{"builtin/assistant": r.models["builtin/assistant"] != ""},
		SchemaDialect: "https://json-schema.org/draft/2020-12/schema",
		Limits:        map[string]int{"requestBytes": MaxDefinitionBytes, "fileBytes": MaxFileBytes, "instructionsBytes": 256 << 10, "assetBytes": MaxAssetBytes, "libraryItemBytes": MaxLibraryItemBytes, "libraryPageItems": 100, "imagePromptBytes": 64 << 10},
	}
	hasProject, hasResources := caller.context.Scope.ProjectID != "", r.manager.resources != nil && r.manager.resources.host != nil
	for _, slot := range caller.release.Manifest.ModelSlots {
		key := modelSlotKey(caller.release.Ref.Package.Kind, caller.release.Manifest.ID, slot.ID)
		res.Models[key] = r.models[key] != ""
	}
	for _, perm := range supportedPermissions {
		st := CapabilityState{Implemented: true, Granted: caller.hasGrant(perm), Applicable: true, Configured: true}
		switch perm {
		case "agents.run":
			st.Implemented, st.Applicable, st.Configured = r.manager.agents != nil, hasProject, res.Models["builtin/assistant"]
			for _, def := range caller.release.Manifest.privateAgents() {
				if r.manager.agents == nil {
					break
				}
				cfg, err := r.manager.agents.definition(r, caller, "local:"+def.ID)
				st.Configured = st.Configured || err == nil && cfg.ModelProfile != ""
			}
		case "library.read", "library.write", "assets.read", "assets.write", "images.generate":
			st.Implemented, st.Applicable = hasResources, hasProject
			if perm == "images.generate" {
				st.Configured = false
				if hasResources && hasProject {
					models, err := r.manager.resources.host.ImageModels(r.ctx, caller.context.Scope.ProjectID)
					st.Configured = err == nil && len(models) > 0
				}
			}
		case "project.content.read", "project.content.write":
			st.Implemented, st.Applicable = hasResources, hasProject && len(caller.release.Manifest.ProjectContent) > 0
		case "stories.read", "stories.write":
			st.Implemented, st.Applicable = r.manager.stories != nil, caller.context.Scope.boundStory()
		case "gameData":
			st.Applicable = caller.release.Ref.Package.Kind == Game && caller.process == nil
		case "pluginData":
			st.Applicable = caller.release.Ref.Package.Kind == Plugin && caller.process == nil
		case "settings.write":
			st.Applicable = caller == r.owner && !r.hostOnly && caller.context.Environment == "installed"
		}
		res.Capabilities[perm] = st
	}
	return res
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

// --- Node backend process lifecycle ---

func pipeBackendLogs(r io.Reader, owner *activation, hostToken string, onFirst func([]byte)) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 4096), 64<<10)
	first := onFirst != nil
	for scanner.Scan() {
		if first {
			first = false
			onFirst(scanner.Bytes())
			continue
		}
		line := strings.ReplaceAll(strings.ReplaceAll(scanner.Text(), hostToken, "[redacted]"), owner.connection.Token, "[redacted]")
		slog.Info("platform_backend_log", "package", owner.release.Manifest.ID, "scope", owner.context.Scope, "message", line)
	}
}

func startBackend(runtime *Runtime, owner *activation) (*backendProcess, error) {
	backend := owner.release.Manifest.backend()
	node, err := exec.LookPath("node")
	if err != nil {
		return nil, failure("NOT_CONFIGURED", "Node.js is required to run %s", owner.release.Manifest.ID)
	}
	vCtx, vCancel := context.WithTimeout(runtime.ctx, 3*time.Second)
	vOut, vErr := exec.CommandContext(vCtx, node, "--version").Output()
	vCancel()
	if v, parseErr := semver.NewVersion(strings.TrimSpace(string(vOut))); vErr != nil || parseErr != nil || v.Major() < 22 {
		return nil, failure("NOT_CONFIGURED", "Node.js 22 or newer is required to run %s", owner.release.Manifest.ID)
	}
	tempDir, err := os.MkdirTemp("", "denova-runtime-")
	if err != nil {
		return nil, err
	}
	owned, started := false, false
	defer func() {
		if !owned {
			_ = os.RemoveAll(tempDir)
		}
	}()
	proc := &backendProcess{token: randomToken(), done: make(chan struct{}), tempDir: tempDir}
	dir := runtime.manager.releasePath(owner.release.Ref)
	proc.command = exec.Command(node, append([]string{filepath.Join(dir, filepath.FromSlash(backend.Launch.Entry))}, backend.Launch.Args...)...)
	proc.command.Dir = dir
	// Do not implicitly pass host model credentials to third-party processes.
	for _, name := range []string{"PATH", "Path", "SystemRoot", "WINDIR", "HOME", "USERPROFILE", "TEMP", "TMP", "LANG", "LC_ALL"} {
		if value, ok := os.LookupEnv(name); ok {
			proc.command.Env = append(proc.command.Env, name+"="+value)
		}
	}
	configureBackendProcess(proc.command)
	var stdout, stderr io.ReadCloser
	if proc.stdin, err = proc.command.StdinPipe(); err != nil {
		return nil, err
	}
	if stdout, err = proc.command.StdoutPipe(); err != nil {
		return nil, err
	}
	if stderr, err = proc.command.StderrPipe(); err != nil {
		return nil, err
	}
	if err := proc.command.Start(); err != nil {
		return nil, failure("RUNTIME_FAILED", "Start backend %s: %v", owner.release.Manifest.ID, err)
	}
	terminate, err := ownBackendProcess(proc.command.Process)
	if err != nil {
		_ = proc.command.Process.Kill()
		_ = proc.command.Wait()
		return nil, failure("RUNTIME_FAILED", "Own backend process tree: %v", err)
	}
	proc.terminate, owned = sync.OnceFunc(terminate), true
	defer func() {
		if !started {
			proc.close()
		}
	}()
	type readyMsg struct {
		Port     int    `json:"port"`
		Protocol string `json:"protocol"`
		Type     string `json:"type"`
	}
	ready, finishedReading := make(chan readyMsg, 1), make(chan struct{})
	launch("platform_backend_stdout", runtime.cancel, func() {
		defer close(finishedReading)
		pipeBackendLogs(stdout, owner, proc.token, func(line []byte) {
			var resp readyMsg
			if json.Unmarshal(line, &resp) == nil {
				ready <- resp
			}
		})
	})
	launch("platform_backend_stderr", runtime.cancel, func() { pipeBackendLogs(stderr, owner, proc.token, nil) })
	launch("platform_backend_wait", runtime.cancel, func() {
		defer close(proc.done)
		err := proc.command.Wait()
		proc.terminate()
		if runtime.ctx.Err() == nil {
			slog.Error("platform_backend_exited", "package", owner.release.Manifest.ID, "error", err)
			runtime.cancel()
		}
	})
	if err := json.NewEncoder(proc.stdin).Encode(struct {
		Type       string         `json:"type"`
		Protocol   string         `json:"protocol"`
		Context    RuntimeContext `json:"context"`
		Connection Connection     `json:"connection"`
		PackageDir string         `json:"packageDir"`
		DataDir    string         `json:"dataDir"`
		TempDir    string         `json:"tempDir"`
		HostToken  string         `json:"hostToken"`
	}{"bootstrap", "denova-runtime-v1", owner.context, owner.connection, dir, owner.dataDir, tempDir, proc.token}); err != nil {
		return nil, err
	}
	timer := time.NewTimer(15 * time.Second)
	defer timer.Stop()
	select {
	case resp := <-ready:
		if resp.Type != "ready" || resp.Protocol != "denova-runtime-v1" || resp.Port < 1 || resp.Port > 65535 {
			return nil, failure("RUNTIME_FAILED", "Invalid readiness response from %s", owner.release.Manifest.ID)
		}
		proc.baseURL = fmt.Sprintf("http://127.0.0.1:%d", resp.Port)
	case <-finishedReading:
		return nil, failure("RUNTIME_FAILED", "Backend %s exited before readiness", owner.release.Manifest.ID)
	case <-runtime.ctx.Done():
		return nil, failure("RUNTIME_FAILED", "Backend startup was cancelled")
	case <-timer.C:
		return nil, failure("RUNTIME_FAILED", "Backend %s did not become ready within 15 seconds", owner.release.Manifest.ID)
	}
	ctx, cancel := context.WithTimeout(runtime.ctx, 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", proc.baseURL+"/__denova/ready", nil)
	req.Header.Set("Authorization", "Bearer "+proc.token)
	resp, err := localHTTPClient.Do(req)
	if err != nil {
		return nil, failure("RUNTIME_FAILED", "Verify backend readiness: %v", err)
	}
	proof, err := readLimitedClose(resp.Body, 1024, "Readiness proof")
	if err != nil || resp.StatusCode != 200 || !bytes.Equal(proof, []byte("denova-runtime-v1")) {
		return nil, failure("RUNTIME_FAILED", "Backend readiness verification failed")
	}
	started = true
	return proc, nil
}

func (process *backendProcess) close() {
	process.once.Do(func() {
		if process.stdin != nil {
			_, _ = io.WriteString(process.stdin, "{\"type\":\"shutdown\"}\n")
			_ = process.stdin.Close()
		}
		select {
		case <-process.done:
		case <-time.After(2 * time.Second):
		}
		process.terminate()
		select {
		case <-process.done:
		case <-time.After(3 * time.Second):
			slog.Error("platform_backend_cleanup_timeout", "pid", process.command.Process.Pid)
		}
		_ = os.RemoveAll(process.tempDir)
	})
}
