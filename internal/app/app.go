package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"denova/config"
	agentattachment "denova/internal/agents/attachment"
	"denova/internal/agents/canonicalstore"
	agentchat "denova/internal/agents/chat"
	agentcontext "denova/internal/agents/context"
	agentexecution "denova/internal/agents/execution"
	agentrun "denova/internal/agents/run"
	agentruntime "denova/internal/agents/runtime"
	"denova/internal/agents/session"
	"denova/internal/agents/skills"
	"denova/internal/agents/trajectory"
	"denova/internal/analytics"
	activityapp "denova/internal/app/activity"
	agentchatapp "denova/internal/app/agentchat"
	appagentruntime "denova/internal/app/agentruntime"
	automationapp "denova/internal/app/automation"
	bookapp "denova/internal/app/book"
	imageapp "denova/internal/app/image"
	loreapp "denova/internal/app/lore"
	modelsapp "denova/internal/app/models"
	platformapp "denova/internal/app/platform"
	projectbookapp "denova/internal/app/projectbook"
	projectfilesapp "denova/internal/app/projectfiles"
	resourcecatalogapp "denova/internal/app/resourcecatalog"
	"denova/internal/app/resourceexchange"
	settingsapp "denova/internal/app/settings"
	statisticsapp "denova/internal/app/statistics"
	apptask "denova/internal/app/task"
	"denova/internal/book"
	"denova/internal/concurrency"
	"denova/internal/interactive"
	"denova/internal/localfs"
	"denova/internal/observability"
	"denova/internal/platform"
	"denova/internal/portablepath"
	projectdomain "denova/internal/project"
	"denova/internal/terminal"
	"denova/internal/update"
	"denova/internal/workspace/filewatch"
	workspacefs "denova/internal/workspace/fs"
)

// Shared transport contract aliases exposed to internal/api so HTTP packages
// depend only on App rather than internal runtime engines or stores.
type (
	AgentEvent                       = agentrun.Event
	AgentChatRequest                 = agentchat.ChatRequest
	AgentAttachmentUpload            = agentattachment.Upload
	CommandKind                      = agentexecution.CommandKind
	AgentOperationID                 = agentrun.OperationID
	AgentCommandID                   = agentrun.CommandID
	AgentRuntimeStatus               = agentrun.RuntimeStatus
	AgentRuntimeRecoveryActionKind   = agentexecution.RuntimeRecoveryActionKind
	AgentRuntimeRecoveryAction       = agentexecution.RuntimeRecoveryAction
	AgentSessionHistoryEntry         = session.HistoryEntry
	AgentSessionUserMessageReference = agentcontext.UserReference
	SkillScope                       = skills.Scope
	SkillCreateMetadata              = skills.CreateMetadata
	ProjectRecord                    = projectdomain.Record
)

const (
	AgentKindIDE               = agentrun.AgentKindIDE
	CommandSteer               = agentexecution.CommandSteer
	CommandFollowUp            = agentexecution.CommandFollowUp
	CommandNextTurn            = agentexecution.CommandNextTurn
	CommandSteerQueued         = agentexecution.CommandSteerQueued
	CommandCancelQueued        = agentexecution.CommandCancelQueued
	CommandAbort               = agentexecution.CommandAbort
	CommandSuspend             = agentexecution.CommandSuspend
	AgentRuntimePhaseIdle      = agentrun.RunPhaseIdle
	AgentRuntimeRecoveryAttach = agentexecution.RuntimeRecoveryAttach
	AgentRuntimeRecoveryResume = agentexecution.RuntimeRecoveryResume
	AgentRuntimeRecoveryAbort  = agentexecution.RuntimeRecoveryAbort
)

var (
	ErrNoWorkspace                = appagentruntime.ErrNoWorkspace
	ErrAgentDataDirRequired       = errors.New("agent runtime data directory is required")
	ErrNoWorkspaceOpen            = settingsapp.ErrProjectRequired
	ErrAgentOperationActive       = agentruntime.ErrOperationActive
	ErrAgentOperationPaused       = agentruntime.ErrOperationPaused
	ErrWorkspaceTransition        = appagentruntime.ErrWorkspaceTransition
	ErrAgentContextChanged        = appagentruntime.ErrContextChanged
	ErrAgentReplayCapacity        = apptask.ErrReplayCapacity
	ErrAgentRecoveryActionChanged = agentexecution.ErrRecoveryActionChanged
	ErrInvalidAgentCommand        = agentrun.ErrInvalidCommand
	ErrInvalidAgentBinding        = agentrun.ErrInvalidBinding
	ErrStaleAgentOperation        = agentrun.ErrStaleOperation
	ErrAgentQueueConflict         = agentrun.ErrQueueConflict
	ErrAgentBusy                  = agentrun.ErrBusy
	ErrAgentDomainCommitRejected  = agentrun.ErrDomainCommitRejected
	ErrSkillRevisionConflict      = skills.ErrRevisionConflict
)

func ValidateAgentCommandID(commandID string) error { return agentrun.ValidateCommandID(commandID) }
func ValidateAgentRecoveryIdentity(commandID, operationID string) error {
	return agentrun.ValidateRecoveryIdentity(commandID, strings.TrimSpace(operationID))
}
func AgentRuntimeRecoveryActions(status AgentRuntimeStatus) []AgentRuntimeRecoveryAction {
	return agentexecution.RuntimeRecoveryActions(status)
}

type registeredWorkspaceTask struct {
	workspace string
	lease     *concurrency.Lease
	stop      func() bool
	replay    *apptask.ReplayReservation
}

// App is the application facade consumed by the API layer while domain services
// own individual feature flows.
type App struct {
	cfg                        *config.Config
	analytics                  *analytics.Service
	workspace                  string
	bookState                  *book.State
	bookService                *book.Service
	interactive                *interactive.Store
	sessionStore               *session.Store
	session                    *session.Session
	executionRuntime           *agentexecution.Runtime
	agentEngines               *agentruntime.Engines
	projectRegistry            *projectdomain.Registry
	bookMetaStore              *book.MetaStore
	activeInteractiveRun       *interactiveTaskRun
	workspaceTasks             map[*apptask.Task]registeredWorkspaceTask
	workspaceTransition        bool
	workspaceTransitionTargets map[string]struct{}
	workspaceFiles             *filewatch.Service
	rootScope                  *concurrency.Scope
	workspaceScopes            map[string]*concurrency.Scope
	workspaceScopeSequence     uint64
	projectScopes              map[string]*concurrency.Scope
	projectScopeSequence       uint64
	projectTransitions         map[string]struct{}
	workspaceGeneration        uint64
	closed                     bool
	closeOnce                  sync.Once
	rootCtx                    context.Context
	rootCancel                 context.CancelFunc
	updates                    *update.Service
	updateRestartMu            sync.Mutex
	updateWaitID               string
	updateRestarting           bool
	updateRestartError         string
	updateRestartErrorID       string
	activeTaskReplay           apptask.ReplayAdmission
	terminals                  *terminal.Manager
	agentChatApp               *agentchatapp.Service
	interactiveAdmission       sync.RWMutex
	interactiveStarts          apptask.StartRegistry
	loreApp                    *loreapp.Service
	trajectoryOutcomes         *trajectory.OutcomeStore
	automationApp              *automationapp.Service
	activityApp                *activityapp.Service
	bookApp                    *bookapp.Service
	resourceCatalog            *resourcecatalogapp.Service
	resourceMarket             *resourceexchange.Market
	resourceExchange           *resourceexchange.Service
	settingsApp                *settingsapp.Service
	modelsApp                  *modelsapp.Service
	imageApp                   *imageapp.Service
	projectBook                *projectbookapp.Service
	statisticsApp              *statisticsapp.Service
	projectFiles               *projectfilesapp.Service
	servicesOnce               sync.Once
	platform                   *platform.Manager
	mu                         sync.RWMutex
	conversationSelectionMu    sync.Mutex
}

// New creates the application runtime. When neither an explicit nor resumable
// workspace exists, App stays unbound until the user selects or creates a Book.
func New(ctx context.Context, cfg *config.Config) (_ *App, err error) {
	finishStage := observability.StartStartupStage(ctx, "data_directory_lock")
	defer func() { finishStage(err) }()
	if cfg == nil || strings.TrimSpace(cfg.DataDir()) == "" {
		return nil, ErrAgentDataDirRequired
	}
	dataDir := strings.TrimSpace(cfg.DataDir())
	if err := portablepath.CheckDirectory(dataDir); err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("inspect Denova data directory: %w", err)
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("initialize Denova data directory: %w", err)
	}
	if err := portablepath.CheckPath(dataDir, "runtime/portable-startup.lock"); err != nil {
		return nil, fmt.Errorf("inspect Denova startup lock path: %w", err)
	}
	releaseStartupLease, err := localfs.AcquireLease(ctx, filepath.Join(dataDir, "runtime", "portable-startup.lock"))
	if err != nil {
		return nil, fmt.Errorf("acquire Denova data migration lock: %w", err)
	}
	defer func() {
		if releaseErr := releaseStartupLease(); releaseErr != nil {
			slog.ErrorContext(context.Background(), "[internal/app/app.go] release portable startup lock failed", "error", releaseErr)
		}
	}()
	finishStage(nil)
	finishStage = observability.StartStartupStage(ctx, "data_migration")
	// Inspect only paths used by global initialization; unused Project content is checked on demand.
	for _, rel := range []string{"config.toml", "projects.json", "books.json", "agents", "presets", "book_meta", "project-state"} {
		if err := portablepath.CheckPath(dataDir, rel); err != nil {
			return nil, fmt.Errorf("inspect startup data path %s: %w", rel, err)
		}
	}
	if err := config.EnsureAgentProfiles(dataDir); err != nil {
		return nil, fmt.Errorf("initialize Agents Project profiles: %w", err)
	}
	registry := projectdomain.NewRegistry(dataDir)
	if err := resourceexchange.Recover(dataDir, registry); err != nil {
		return nil, fmt.Errorf("recover resource installation: %w", err)
	}
	agentsRec, err := registry.EnsureAgents(config.AgentProfilesRoot(dataDir))
	if err != nil {
		return nil, fmt.Errorf("register Agents Project: %w", err)
	}
	agentsLayout, err := registry.EnsureStore(agentsRec)
	if err != nil {
		return nil, fmt.Errorf("initialize Agents Project Store: %w", err)
	}
	outcomes, err := trajectory.NewOutcomeStore(agentsLayout.StoreRoot)
	if err != nil {
		return nil, fmt.Errorf("initialize trajectory outcomes: %w", err)
	}
	registered, err := registry.List(true)
	if err != nil {
		return nil, fmt.Errorf("load registered Projects for metadata migration: %w", err)
	}
	if rules, changed := portableApprovalRules(registered, cfg.AgentApprovalRules); changed {
		cfg.AgentApprovalRules = rules
	}
	parentCtx := ctx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	rootCtx, rootCancel := context.WithCancel(parentCtx)
	app := &App{
		cfg: cfg, projectRegistry: registry, bookMetaStore: book.NewMetaStore(dataDir),
		trajectoryOutcomes: outcomes, workspaceFiles: filewatch.NewService(),
		terminals: terminal.NewManager(terminalConfigFromAppConfig(cfg)),
		rootCtx:   rootCtx, rootCancel: rootCancel,
	}
	app.automationApp = automationapp.NewService(automationHost{app})
	canonicalSessions, err := canonicalstore.New(dataDir, registry)
	if err != nil {
		return nil, fmt.Errorf("initialize canonical Agent Session Store: %w", err)
	}
	app.platform = platform.New(dataDir, registry)
	app.platform.ConfigureGitHubToken(func() string { c, _ := app.configCopy(); return c.Market.GitHubToken })
	finishStage(nil)
	finishStage = observability.StartStartupStage(ctx, "application_runtime")
	host := appHost{app}
	app.platform.ConfigureAgents(canonicalSessions, platformapp.NewModels(host).Resolve)
	app.platform.ConfigureResources(platformapp.NewResources(host))
	app.platform.ConfigureStories(platformapp.NewStories(host))
	execRuntime, err := agentexecution.NewAgentRuntime(
		app.rootCtx, dataDir,
		agentexecution.WithProfiles(app.executionProfiles()...),
		agentexecution.WithSessionStore(canonicalSessions),
		agentexecution.WithChildDefinitionResolver(agentexecution.ChildDefinitionResolverFunc(app.prepareChildDefinition)),
		agentexecution.WithToolMutationApplier(app.automationApp.NotifyToolMutation),
		agentexecution.WithPermissionRuleStore(agentexecution.PermissionRuleStore{
			Load: func(context.Context) ([]config.AgentApprovalRule, error) {
				layered, err := app.SettingsService().Snapshot(settingsapp.Global())
				if err != nil {
					return nil, err
				}
				return config.NormalizeAgentApprovalRules(layered.Effective.AgentApprovalRules), nil
			},
			Persist: func(_ context.Context, rule config.AgentApprovalRule) error {
				_, err := app.SettingsService().EnsureAgentApprovalRule(canonicalApprovalRuleForPersistence(app.projectRegistry, rule))
				return err
			},
		}),
	)
	if err != nil {
		return nil, fmt.Errorf("initialize Agent runtime: %w", err)
	}
	app.executionRuntime = execRuntime
	ws := cfg.Workspace
	if ws == "" && cfg.ResumeLastWorkspace {
		ws = registry.CurrentBookPath()
	}
	app.mu.Lock()
	if err := app.initializeLifecycleLocked(); err != nil {
		app.mu.Unlock()
		_ = execRuntime.Close(context.Background())
		return nil, fmt.Errorf("initialize app lifecycle: %w", err)
	}
	app.mu.Unlock()
	app.ensureServices()
	finishStage(nil)
	finishStage = observability.StartStartupStage(ctx, "workspace_restore")
	if ws != "" {
		rt, err := app.buildBookRuntime(ctx, cfg, ws)
		if err != nil && errors.Is(err, projectdomain.ErrArchived) {
			fallback := app.projectRegistry.CurrentBookPath()
			if fallback != "" && fallback != ws {
				slog.WarnContext(ctx, "[app] Configured workspace is archived; resuming current book", "workspace", ws, "fallback", fallback)
				ws = fallback
				cfg.Workspace = ws
				rt, err = app.buildBookRuntime(ctx, cfg, ws)
			}
		}
		if err != nil && errors.Is(err, projectdomain.ErrArchived) {
			slog.WarnContext(ctx, "[app] Configured workspace is archived; starting without an open workspace", "workspace", ws)
			ws = ""
			cfg.Workspace = ""
		} else if err != nil {
			app.Close()
			return nil, err
		} else {
			cfg.Workspace = rt.workspace
			_, _ = registry.TouchBook(rt.workspace)
			app.mu.Lock()
			if err := app.replaceWorkspaceScopeLocked(rt.workspace); err != nil {
				app.mu.Unlock()
				app.Close()
				return nil, err
			}
			app.applyRuntime(rt)
			app.mu.Unlock()
		}
	}
	if ws == "" {
		slog.InfoContext(ctx, "[app] No workspace or previously opened book at startup; waiting for frontend selection")
		cfg.Workspace = ""
	}
	app.Automation().StartScheduler(app.rootCtx)
	app.startResourceUpdates(app.rootCtx)
	app.startSoftwareUpdates(app.rootCtx)
	return app, nil
}

func (a *App) ensureServices() {
	a.servicesOnce.Do(func() {
		host := appHost{a}
		a.updates = update.NewService()
		a.agentEngines = agentruntime.NewEngines()
		a.agentChatApp = agentchatapp.NewService(agentChatHost{a}, a.projectRegistry)
		if a.automationApp == nil {
			a.automationApp = automationapp.NewService(automationHost{a})
		}
		a.agentChatApp.SetOnRunSettled(a.automationApp.NotifyWorkspaceIdle)
		a.interactiveStarts = apptask.NewStartRegistry(apptask.StartRegistryOptions{Label: "Game", MaxRecords: maxRememberedInteractiveStarts})
		dataDir := ""
		if a.cfg != nil {
			dataDir = a.cfg.DataDir()
		}
		a.activityApp = activityapp.NewService(dataDir, a.automationApp, a.updates)
		a.bookApp = bookapp.NewService(dataDir, a.projectRegistry, a.bookMetaStore)
		a.resourceCatalog = resourcecatalogapp.NewService(dataDir, host)
		a.resourceMarket = resourceexchange.NewMarket(dataDir)
		a.resourceExchange = resourceexchange.New(dataDir, a.projectRegistry, a.resourceCatalog, a.platform)
		a.settingsApp = settingsapp.NewService(host)
		a.modelsApp = modelsapp.NewService(host)
		a.imageApp = imageapp.NewService(host)
		a.loreApp = loreapp.NewService(host, a.imageApp)
		a.projectBook = projectbookapp.NewService(a.projectRegistry)
		a.statisticsApp = statisticsapp.New(a.projectRegistry, a.projectBook)
		var fileOpts []projectfilesapp.ServiceOption
		if a.cfg != nil {
			a.statisticsApp.SetEnabled(a.cfg.StatisticsEnabled)
			fileOpts = append(fileOpts, projectfilesapp.WithTreeEntryLimit(a.cfg.ProjectFileTreeEntryLimit))
		}
		if a.workspaceFiles != nil {
			a.workspaceFiles.SetObserver(a.observeProjectFileChange)
		}
		a.projectFiles = projectfilesapp.NewServiceWithVersioning(a.projectRegistry, a, fileOpts...)
	})
}

func (a *App) AgentChat() *agentchatapp.Service       { a.ensureServices(); return a.agentChatApp }
func (a *App) AgentEngines() *agentruntime.Engines    { a.ensureServices(); return a.agentEngines }
func (a *App) ProjectBook() *projectbookapp.Service   { a.ensureServices(); return a.projectBook }
func (a *App) ProjectFiles() *projectfilesapp.Service { a.ensureServices(); return a.projectFiles }
func (a *App) Lore() *loreapp.Service                 { a.ensureServices(); return a.loreApp }
func (a *App) Images() *imageapp.Service              { a.ensureServices(); return a.imageApp }
func (a *App) Automation() *automationapp.Service     { a.ensureServices(); return a.automationApp }
func (a *App) Activity() *activityapp.Service         { a.ensureServices(); return a.activityApp }
func (a *App) BookAssets() *bookapp.Service           { a.ensureServices(); return a.bookApp }
func (a *App) ResourceCatalog() *resourcecatalogapp.Service {
	a.ensureServices()
	return a.resourceCatalog
}
func (a *App) ResourceExchange() *resourceexchange.Service {
	a.ensureServices()
	return a.resourceExchange
}
func (a *App) SettingsService() *settingsapp.Service        { a.ensureServices(); return a.settingsApp }
func (a *App) Models() *modelsapp.Service                   { a.ensureServices(); return a.modelsApp }
func (a *App) TrajectoryOutcomes() *trajectory.OutcomeStore { return a.trajectoryOutcomes }
func (a *App) Platform() *platform.Manager                  { return a.platform }
func (a *App) ExecutionRuntime() *agentexecution.Runtime    { return a.executionRuntime }
func (a *App) HasWorkspace() bool                           { return a.Workspace() != "" }
func (a *App) Workspace() string {
	if a == nil {
		return ""
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.workspace
}
func (a *App) BookService() *book.Service    { a.mu.RLock(); defer a.mu.RUnlock(); return a.bookService }
func (a *App) Session() *session.Session     { a.mu.RLock(); defer a.mu.RUnlock(); return a.session }
func (a *App) Analytics() *analytics.Service { a.mu.RLock(); defer a.mu.RUnlock(); return a.analytics }
func (a *App) ProjectID() string {
	cfg, _ := a.configCopy()
	return strings.TrimSpace(cfg.ProjectID)
}

func (a *App) dataDir() string {
	cfg, _ := a.configCopy()
	return strings.TrimSpace(cfg.DataDir())
}

func (a *App) configCopy() (config.Config, bool) {
	if a == nil {
		return config.Config{}, false
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.cfg == nil {
		return config.Config{}, false
	}
	return *a.cfg, true
}

func (a *App) projectInteractiveStore(projectID string) *interactive.Store {
	if a == nil {
		return nil
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.cfg != nil && a.cfg.ProjectID == projectID {
		return a.interactive
	}
	return nil
}

func (a *App) workspaceRuntimeSnapshot() (workspace, projectID string, store *interactive.Store, rt *agentexecution.Runtime) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.cfg != nil {
		projectID = strings.TrimSpace(a.cfg.ProjectID)
	}
	return strings.TrimSpace(a.workspace), projectID, a.interactive, a.executionRuntime
}

// WarmUpAgentRuntimes populates the cached status and model catalog for each
// external engine concurrently once after startup.
func (a *App) WarmUpAgentRuntimes(ctx context.Context) {
	engines := a.AgentEngines()
	runtimes := []config.RuntimeID{config.RuntimeCodex, config.RuntimeClaude, config.RuntimeGrok, config.RuntimeAntigravity}
	var wg sync.WaitGroup
	for _, id := range runtimes {
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		go func(runtimeID config.RuntimeID) {
			defer wg.Done()
			defer func() {
				if recovered := recover(); recovered != nil {
					slog.ErrorContext(ctx, "[agent-runtime] startup probe panic recovered", "runtime", runtimeID, "error", recovered)
				}
			}()
			if desc, err := engines.Check(ctx, runtimeID); err != nil {
				slog.InfoContext(ctx, "[agent-runtime] startup probe incomplete", "runtime", runtimeID, "error", err)
			} else if desc.Status != "ready" {
				slog.InfoContext(ctx, "[agent-runtime] startup probe incomplete", "runtime", runtimeID, "status", desc.Status, "reason", desc.ReasonKey)
			}
		}(id)
	}
	wg.Wait()
}

func (a *App) buildBookRuntime(ctx context.Context, cfg *config.Config, ws string) (*runtimeState, error) {
	rec, err := a.projectRegistry.EnsureBook(ws)
	if err != nil {
		return nil, err
	}
	layout, err := a.projectRegistry.EnsureStore(rec)
	if err != nil {
		return nil, err
	}
	return buildRuntimeExclusively(ctx, cfg, layout)
}

func (a *App) applyRuntime(rt *runtimeState) {
	a.workspace, a.bookState, a.bookService = rt.workspace, rt.bookState, rt.bookService
	a.interactive, a.sessionStore, a.session = rt.interactive, rt.sessionStore, rt.session
	if a.cfg != nil {
		a.cfg.ProjectID, a.cfg.ProjectStoreDir = rt.projectID, rt.projectStoreRoot
	}
	a.activeInteractiveRun = nil
}

func (a *App) clearRuntime() {
	a.workspace, a.cfg.Workspace, a.cfg.ProjectID, a.cfg.ProjectStoreDir = "", "", "", ""
	a.bookState, a.bookService, a.interactive, a.sessionStore, a.session, a.activeInteractiveRun = nil, nil, nil, nil, nil, nil
}

const appShutdownTimeout = 6 * time.Second

// Close stops background work owned by the current workspace runtime within a bounded deadline.
func (a *App) Close() {
	a.closeWithTimeout(appShutdownTimeout)
}

func (a *App) closeWithTimeout(timeout time.Duration) {
	if a == nil {
		return
	}
	a.closeOnce.Do(func() {
		started := time.Now()
		slog.Info("app_shutdown_started", "timeout", timeout)
		defer func() { slog.Info("app_shutdown_finished", "duration", time.Since(started)) }()
		a.ensureServices()
		a.mu.Lock()
		a.closed = true
		rootCancel := a.rootCancel
		rootScope, wsFiles, intStore, sessStore := a.rootScope, a.workspaceFiles, a.interactive, a.sessionStore
		a.mu.Unlock()

		// Cancel the root application context first so in-flight warmups,
		// schedulers, and external runtime probes unblock before draining.
		if rootCancel != nil {
			rootCancel()
		}
		if timeout <= 0 {
			timeout = appShutdownTimeout
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		logErr := func(msg string, err error) {
			if err != nil {
				slog.ErrorContext(ctx, msg, "error", err)
			}
		}
		a.analytics.Close()
		if wsFiles != nil {
			wsFiles.Close()
		}
		if a.statisticsApp != nil {
			a.statisticsApp.Close()
		}
		if a.terminals != nil {
			a.terminals.CloseAll()
		}
		if a.platform != nil {
			logErr("platform_close_failed", a.platform.Close(ctx))
		}
		// Admission closes before cancellation so no task can slip between the
		// final registry snapshot and the resource barrier.
		if rootScope != nil {
			rootScope.BeginClose()
		}
		if a.automationApp != nil {
			logErr("[app] close automation service failed", a.automationApp.Close(ctx))
		}
		a.agentChatApp.Close(ctx)
		a.abortOwnedAgentTasks(ctx)
		if rootScope != nil {
			logErr("[app] wait lifecycle scope failed", rootScope.Wait(ctx))
		}
		a.projectFiles.Close()
		closeDetachedStores(ctx, "shutdown", a.workspace, intStore, sessStore)
		if a.executionRuntime != nil {
			logErr("[app] close durable agent runtime failed", a.executionRuntime.Close(ctx))
		}
		if a.agentEngines != nil {
			logErr("Close external Agent connections failed", a.agentEngines.CloseContext(ctx))
		}
	})
}

func (a *App) abortOwnedAgentTasks(ctx context.Context) {
	if a == nil {
		return
	}
	a.mu.RLock()
	unique := make(map[*apptask.Task]struct{}, 1+len(a.workspaceTasks))
	if a.activeInteractiveRun != nil && a.activeInteractiveRun.task != nil {
		unique[a.activeInteractiveRun.task] = struct{}{}
	}
	for task := range a.workspaceTasks {
		if task != nil {
			unique[task] = struct{}{}
		}
	}
	a.mu.RUnlock()
	if err := abortAndWaitTasks(ctx, slices.Collect(maps.Keys(unique)), "app_close"); err != nil {
		slog.ErrorContext(ctx, fmt.Sprintf("[app] wait for owned agent tasks failed: %v", err))
	}
}

// RemoteAccessConfig returns the current process-level access policy used by the HTTP gateway.
func (a *App) RemoteAccessConfig() config.RemoteAccessConfig {
	cfg, ok := a.configCopy()
	if !ok {
		return config.RemoteAccessConfig{}
	}
	return cfg.RemoteAccessConfig()
}

// ResourceMarketCatalog captures the current user-wide registry for one fetch.
func (a *App) ResourceMarketCatalog(ctx context.Context, refresh bool) (resourceexchange.MarketSnapshot, error) {
	a.ensureServices()
	a.mu.RLock()
	market, url := a.resourceMarket, a.cfg.Market.RegistryURL
	a.mu.RUnlock()
	return market.Catalog(ctx, url, refresh)
}

func (a *App) ApplyResourcePlan(ctx context.Context, id string) (resourceexchange.Installation, error) {
	service := a.ResourceExchange()
	plan, err := service.ReadPlan(ctx, id)
	if err != nil {
		return resourceexchange.Installation{}, err
	}
	if plan.Installation.ProjectID == "" {
		return a.applyIdleResourcePlan(ctx, service, id)
	}
	var result resourceexchange.Installation
	_, err = a.withProjectFSMutation(ctx, plan.Installation.ProjectID, func(fsSvc *workspacefs.Service) (workspaceMutationHooks, error) {
		applyErr := fsSvc.WithWriteLock(ctx, func() error {
			var err error
			result, err = a.applyIdleResourcePlan(ctx, service, id)
			return err
		})
		return workspaceMutationHooks{ScheduleAutoVersion: applyErr == nil}, applyErr
	})
	return result, err
}

// InstallExtensionCandidate preserves the extension confirmation UI while
// routing commits through resource ownership and durable recovery.
func (a *App) InstallExtensionCandidate(ctx context.Context, id string, grants []string) (platform.Release, error) {
	plan, err := a.ResourceExchange().PlanExtension(ctx, id, grants)
	if err != nil {
		return platform.Release{}, err
	}
	if _, err := a.ApplyResourcePlan(ctx, plan.ID); err != nil {
		return platform.Release{}, err
	}
	cand, err := a.platform.CandidateInfo(id)
	if err != nil {
		return platform.Release{}, err
	}
	items, err := a.platform.List(cand.Kind)
	if err != nil {
		return platform.Release{}, err
	}
	for _, item := range items {
		if item.ID != cand.Manifest.ID {
			continue
		}
		if i := slices.IndexFunc(item.Releases, func(r platform.Release) bool { return r.Digest == item.CurrentRelease }); i >= 0 {
			return item.Releases[i], nil
		}
	}
	return platform.Release{}, fmt.Errorf("installed extension release missing")
}

// Keep task registration fenced while a resource set changes.
func (a *App) applyIdleResourcePlan(ctx context.Context, service *resourceexchange.Service, id string) (resourceexchange.Installation, error) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	for task := range a.workspaceTasks {
		select {
		case <-task.Done():
		default:
			return resourceexchange.Installation{}, resourceexchange.ErrResourcesBusy
		}
	}
	return service.Apply(ctx, id)
}

func terminalConfigFromAppConfig(cfg *config.Config) terminal.Config {
	resolved := terminal.DefaultConfig()
	if cfg == nil {
		return resolved
	}
	resolved.Enabled, resolved.Shell = cfg.TerminalEnabled, strings.TrimSpace(cfg.TerminalShell)
	if cfg.TerminalCommands != nil {
		resolved.Commands = make([]terminal.CommandProfile, len(cfg.TerminalCommands))
		for i, c := range cfg.TerminalCommands {
			resolved.Commands[i] = terminal.CommandProfile{ID: c.ID, Name: c.Name, Command: c.Command, Enabled: c.Enabled}
		}
	}
	if cfg.TerminalMaxSessions > 0 {
		resolved.MaxSessions = cfg.TerminalMaxSessions
	}
	if cfg.TerminalScrollbackKB > 0 {
		resolved.ScrollbackBytes = cfg.TerminalScrollbackKB * 1024
	}
	return resolved
}

// Terminals syncs layered settings on each call so changes take effect without a restart.
func (a *App) Terminals() *terminal.Manager {
	if a == nil || a.terminals == nil {
		return nil
	}
	a.mu.RLock()
	cfg := a.cfg
	a.mu.RUnlock()
	a.terminals.SetConfig(terminalConfigFromAppConfig(cfg))
	return a.terminals
}

// TerminalDefaultCwd prefers the current workspace, then home dir, then process cwd.
func (a *App) TerminalDefaultCwd() string {
	if a == nil {
		return ""
	}
	home, _ := os.UserHomeDir()
	for _, candidate := range []string{a.Workspace(), home} {
		if dir := strings.TrimSpace(candidate); dir != "" {
			if info, err := os.Stat(dir); err == nil && info.IsDir() {
				return dir
			}
		}
	}
	cwd, err := os.Getwd()
	if err != nil {
		slog.ErrorContext(context.Background(), fmt.Sprintf("[app] resolve process cwd failed: %v", err))
		return ""
	}
	return cwd
}
