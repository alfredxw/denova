package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"denova/config"
	"denova/internal/agents"
	agentexecution "denova/internal/agents/execution"
	agentmodeltask "denova/internal/agents/modeltask"
	agentrun "denova/internal/agents/run"
	agentruntime "denova/internal/agents/runtime"
	"denova/internal/agents/session"
	novaskills "denova/internal/agents/skills"
	agenttool "denova/internal/agents/tool"
	"denova/internal/analytics"
	agentchatapp "denova/internal/app/agentchat"
	automationapp "denova/internal/app/automation"
	imageapp "denova/internal/app/image"
	platformapp "denova/internal/app/platform"
	projectfilesapp "denova/internal/app/projectfiles"
	resourcecatalogapp "denova/internal/app/resourcecatalog"
	appsettings "denova/internal/app/settings"
	"denova/internal/automation"
	"denova/internal/book"
	booklore "denova/internal/book/lore"
	"denova/internal/concurrency"
	"denova/internal/interactive"
	"denova/internal/platform"
	projectdomain "denova/internal/project"
)

// appHost adapts App for lore, image, model, resourcecatalog, settings, and platform services.
type appHost struct{ *App }

func platformHostError(code, diagnostic string) error {
	return &platform.Error{Code: code, MessageKey: "platform.errors." + code, Diagnostic: diagnostic}
}

func (h appHost) CurrentProjectID() string                  { return h.ProjectID() }
func (h appHost) DataDir() string                           { return h.dataDir() }
func (h appHost) Projects() ([]projectdomain.Record, error) { return h.projectRegistry.List(false) }
func (h appHost) AcquireProject(ctx context.Context, id string) (platformapp.ProjectLease, error) {
	return h.AcquireProjectOperation(ctx, id)
}

func (h appHost) WithLoreStore(ctx context.Context, projectID string, action func(*booklore.Store) error) (string, error) {
	if action == nil {
		return "", errors.New("lore action is nil")
	}
	if h.App == nil {
		return "", ErrNoWorkspace
	}
	return withProjectOp(h.App, ctx, projectID, func(op *ProjectOperation) (string, error) {
		ws := op.Layout().ContentRoot
		return ws, action(booklore.NewStore(ws))
	})
}

func (h appHost) ClassifyLoreItems(ctx context.Context, projectID string, inputs []booklore.ClassificationInput) ([]booklore.ClassificationSuggestion, error) {
	if h.App == nil {
		return nil, ErrNoWorkspace
	}
	return withProjectOp(h.App, ctx, projectID, func(op *ProjectOperation) ([]booklore.ClassificationSuggestion, error) {
		rt, err := h.AgentChat().ProjectRuntime(op.Context(), projectID)
		if err != nil {
			return nil, err
		}
		cfg := rt.Conversation.Config
		result, err := agentmodeltask.ClassifyLoreItems(op.Context(), &cfg, inputs)
		inJSON, _ := json.Marshal(inputs)
		if err != nil {
			slog.ErrorContext(ctx, fmt.Sprintf("[tool-agent] lore semantic classification failed project_id=%s items=%d err=%v", projectID, len(inputs), err))
			_ = session.PersistAgentCall(rt.SessionStore, config.AgentKindToolAgent, string(inJSON), "Execution failed: "+err.Error())
			return nil, err
		}
		outJSON, _ := json.Marshal(result)
		if err := session.PersistAgentCall(rt.SessionStore, config.AgentKindToolAgent, string(inJSON), string(outJSON)); err != nil {
			slog.ErrorContext(ctx, fmt.Sprintf("[tool-agent] persist lore classification call failed project_id=%s err=%v", projectID, err))
		}
		return result, nil
	})
}

func (h appHost) ImageConfigSnapshot() config.Config {
	cfg, ok := h.configCopy()
	if !ok {
		return config.Config{}
	}
	cfg.ImageAPIEndpoints = slices.Clone(cfg.ImageAPIEndpoints)
	cfg.ImageAPIProfiles = slices.Clone(cfg.ImageAPIProfiles)
	return cfg
}

func (h appHost) AcquireImageRuntime(ctx context.Context, expectedWorkspace string) (*imageapp.Runtime, error) {
	if h.App == nil {
		return nil, ErrNoWorkspace
	}
	h.mu.RLock()
	ws := strings.TrimSpace(h.workspace)
	if ws == "" || h.bookService == nil || h.cfg == nil {
		h.mu.RUnlock()
		return nil, ErrNoWorkspace
	}
	if strings.TrimSpace(expectedWorkspace) != "" && lifecycleWorkspaceKey(expectedWorkspace) != lifecycleWorkspaceKey(ws) {
		h.mu.RUnlock()
		return nil, fmt.Errorf("%w: expected=%q actual=%q", ErrWorkspaceChanged, expectedWorkspace, ws)
	}
	rt := &imageapp.Runtime{
		ProjectID: h.cfg.ProjectID, Workspace: ws, Config: *h.cfg, BookState: h.bookState,
		BookService: h.bookService, Interactive: h.interactive, SessionStore: h.sessionStore, ExecutionRuntime: h.executionRuntime,
	}
	h.mu.RUnlock()
	op, err := h.acquireWorkspaceOperation(ctx, ws, true)
	if err != nil {
		return nil, err
	}
	rt.Operation = op
	h.mu.RLock()
	matches := lifecycleWorkspaceKey(h.workspace) == lifecycleWorkspaceKey(rt.Workspace) &&
		h.bookState == rt.BookState && h.bookService == rt.BookService &&
		h.interactive == rt.Interactive && h.sessionStore == rt.SessionStore && h.executionRuntime == rt.ExecutionRuntime
	h.mu.RUnlock()
	if !matches {
		rt.Release()
		return nil, ErrWorkspaceChanged
	}
	rt.Config.Workspace = ws
	return rt, nil
}

func (h appHost) AcquireProjectImageRuntime(ctx context.Context, projectID string) (*imageapp.Runtime, error) {
	if h.App == nil {
		return nil, ErrNoWorkspace
	}
	op, err := h.AcquireProjectOperation(ctx, projectID)
	if err != nil {
		return nil, err
	}
	pr, err := h.AgentChat().ProjectRuntime(op.Context(), projectID)
	if err != nil {
		op.Release()
		return nil, err
	}
	conv := pr.Conversation
	if conv.State == nil || conv.BookService == nil || conv.ExecutionRuntime == nil {
		op.Release()
		return nil, fmt.Errorf("Project %q is not a Book Project", projectID)
	}
	if strings.TrimSpace(conv.ProjectID) != strings.TrimSpace(projectID) || lifecycleWorkspaceKey(conv.Workspace) != lifecycleWorkspaceKey(op.Layout().ContentRoot) {
		op.Release()
		return nil, ErrWorkspaceChanged
	}
	return &imageapp.Runtime{
		Operation: op, ProjectID: conv.ProjectID, Workspace: conv.Workspace, Config: conv.Config,
		BookState: conv.State, BookService: conv.BookService, SessionStore: pr.SessionStore, ExecutionRuntime: conv.ExecutionRuntime,
	}, nil
}

func (h appHost) StoryActivity(ctx context.Context, storyID, branchID string) platformapp.StoryActivity {
	view := h.InteractiveAgentActiveView(ctx, storyID, branchID)
	task, info := h.ActiveInteractiveTaskFor(storyID, view.Runtime.Binding.BranchID)
	if view.Task == nil || info.TaskID != view.Task.ID {
		task = nil
	}
	return platformapp.StoryActivity{Runtime: view.Runtime, RuntimeProjectionOK: view.RuntimeProjectionOK, PendingInterruptionID: view.PendingInterruptionID, Task: task}
}

func (h appHost) StartStory(ctx context.Context, r platformapp.StartRequest) error {
	_, err := h.StartInteractiveTaskWithError(ctx, InteractiveAgentStartRequest{
		CommandID: r.CommandID, StoryID: r.StoryID, BranchID: r.BranchID, Message: r.Message,
		ResumeInterruptionID: r.ResumeInterruptionID, RegenerateFromTurnID: r.RegenerateFromTurnID, Locale: r.Locale, InputVisibility: r.InputVisibility,
	})
	return err
}

func (h appHost) SuspendStory(ctx context.Context, r platformapp.SuspendRequest) error {
	_, err := h.SubmitInteractiveAgentCommand(ctx, InteractiveAgentCommand{
		Kind: agentexecution.CommandSuspend, CommandID: r.CommandID, OperationID: r.OperationID,
		StoryID: r.StoryID, BranchID: r.BranchID, Reason: r.Reason,
	})
	return err
}

func (h appHost) WithStoryOpening(ctx context.Context, storyID string, action func(platformapp.Opening) error) error {
	h.interactiveAdmission.Lock()
	defer h.interactiveAdmission.Unlock()
	store, err := h.requireInteractiveStore()
	if err != nil {
		return err
	}
	h.mu.RLock()
	active := interactiveTaskForScopeLocked(h.App, h.workspace, storyID, "")
	h.mu.RUnlock()
	if active != nil {
		return platformHostError("DOCUMENT_CONFLICT", "Stop the active Story operation before configuring its opening")
	}
	return action(platformOpening{app: h.App, store: store})
}

func (h appHost) AcquireStory(ctx context.Context, projectID string) (platformapp.Lease, error) {
	ws, current, _, _ := h.workspaceRuntimeSnapshot()
	if projectID == "" || current != projectID {
		return nil, platformHostError("NOT_CONFIGURED", "Open the bound Project before running its Story")
	}
	op, err := h.acquireWorkspaceOperation(ctx, ws, true)
	if err != nil {
		return nil, err
	}
	if h.ProjectID() != projectID {
		op.Release()
		return nil, ErrWorkspaceChanged
	}
	return op, nil
}

func (h appHost) OpenStoryStore(ctx context.Context, projectID string) (*platformapp.StoryStore, error) {
	op, err := h.AcquireProjectOperation(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if current := h.projectInteractiveStore(projectID); current != nil {
		return &platformapp.StoryStore{Store: current, Operation: op}, nil
	}
	return &platformapp.StoryStore{Store: interactive.NewStore(op.Layout().ContentRoot), Operation: op, OwnsStore: true}, nil
}

type platformOpening struct {
	app   *App
	store *interactive.Store
}

func (o platformOpening) Store() *interactive.Store { return o.store }
func (o platformOpening) ResolveProtagonist(ctx context.Context, in interactive.StoryProtagonist) (interactive.StoryProtagonist, error) {
	return o.app.resolveStoryProtagonist(ctx, in)
}
func (o platformOpening) PrepareUpdate(in interactive.UpdateStoryRequest) (interactive.UpdateStoryRequest, error) {
	return o.app.withStoryStateSchemaUpdateDefaults(in)
}
func (o platformOpening) Commit(ctx context.Context, storyID string, req interactive.UpdateStoryRequest) error {
	fence, err := o.app.drainInteractiveBinding(ctx, storyID, "")
	if err != nil {
		return err
	}
	o.app.mu.Lock()
	defer o.app.mu.Unlock()
	if err := fence.validateLocked(o.app); err != nil {
		return err
	}
	_, err = o.store.UpdateStory(storyID, req)
	return err
}

func (h appHost) resolveTargetProject(projectID string) (config.Config, projectdomain.Record, projectdomain.Layout, error) {
	if h.App == nil {
		return config.Config{}, projectdomain.Record{}, projectdomain.Layout{}, concurrency.ErrClosed
	}
	cfg, ok := h.configCopy()
	if !ok {
		return config.Config{}, projectdomain.Record{}, projectdomain.Layout{}, ErrAgentDataDirRequired
	}
	if projectID == "" {
		return cfg, projectdomain.Record{}, projectdomain.Layout{}, nil
	}
	if h.projectRegistry == nil {
		return config.Config{}, projectdomain.Record{}, projectdomain.Layout{}, projectdomain.ErrNotFound
	}
	record, layout, err := h.projectRegistry.Resolve(projectID, true)
	return cfg, record, layout, err
}

func (h appHost) SkillDirectories(target resourcecatalogapp.SkillTarget) ([]novaskills.Directory, error) {
	cfg, _, layout, err := h.resolveTargetProject(target.ProjectID())
	if err != nil {
		return nil, err
	}
	return novaskills.NewDirectories(cfg.SkillsDir, cfg.DataDir(), layout.ContentRoot), nil
}

func (h appHost) SettingsRuntime(target appsettings.Target) (appsettings.Runtime, error) {
	projectID := target.ProjectID()
	baseCfg, record, layout, err := h.resolveTargetProject(projectID)
	if err != nil {
		return appsettings.Runtime{}, err
	}
	ws, cfgPath := layout.ContentRoot, ""
	var state *book.State
	if projectID != "" {
		cfgPath = layout.ConfigPath()
		if record.Type == projectdomain.TypeBook {
			state = book.NewState(ws)
		}
	}
	runtimeCfg, layered, err := config.LoadWithProject(baseCfg.DataDir(), ws, cfgPath)
	if err != nil {
		return appsettings.Runtime{}, err
	}
	runtimeCfg.RuntimeWebPort, runtimeCfg.DevMode, runtimeCfg.ImagePresetToolPrompt = baseCfg.RuntimeWebPort, baseCfg.DevMode, baseCfg.ImagePresetToolPrompt
	runtimeCfg.ProjectID, runtimeCfg.ProjectStoreDir, runtimeCfg.Workspace = projectID, layout.StoreRoot, ws
	return appsettings.Runtime{Config: *runtimeCfg, Layered: &layered, ProjectID: projectID, Workspace: ws, ProjectConfigPath: cfgPath, BookState: state}, nil
}

func (h appHost) ApplySettings(target appsettings.Target, layered config.LayeredSettings, layer config.SettingsLayer) {
	if h.App == nil {
		return
	}
	if layer == config.SettingsLayerUser {
		enabled := layered.Effective.StatisticsEnabled
		h.statisticsApp.SetEnabled(enabled == nil || *enabled)
	}
	projectID := h.ProjectID()
	if layer == config.SettingsLayerUser || (projectID != "" && target.ProjectID() == projectID) {
		reloadTarget := appsettings.Global()
		if projectID != "" {
			reloadTarget = appsettings.Project(projectID)
		}
		if runtime, err := h.SettingsRuntime(reloadTarget); err != nil {
			slog.ErrorContext(context.Background(), "[app/hosts] reload foreground settings after persistence failed", "project_id", projectID, "error", err)
		} else {
			h.mu.Lock()
			if h.cfg != nil && strings.TrimSpace(h.cfg.ProjectID) == projectID {
				*h.cfg = runtime.Config
				syncRuntimeDiagnostics(h.cfg)
			}
			h.mu.Unlock()
		}
	}
	switch layer {
	case config.SettingsLayerUser:
		h.ProjectFiles().ConfigureAllAutoVersions()
		if err := h.ProjectFiles().ScheduleAutoVersion(projectdomain.AgentsProjectID); err != nil {
			slog.ErrorContext(context.Background(), "[app/hosts] schedule Agents Project version after user Agent settings mutation failed", "project_id", projectdomain.AgentsProjectID, "error", err)
		}
	case config.SettingsLayerWorkspace:
		if pid := target.ProjectID(); pid != "" {
			h.ProjectFiles().ConfigureAutoVersion(pid)
		}
	}
}

func syncRuntimeDiagnostics(cfg *config.Config) {
	if cfg == nil {
		agentrun.SetModelInputLoggingEnabled(false)
		agentrun.SetTraceContentCaptureEnabled(false)
		return
	}
	agentrun.SetModelInputLoggingEnabled(cfg.DevMode && cfg.LLMInputLogEnabled)
	agentrun.SetTraceRuntimeConfig(cfg.TraceCaptureLevel, cfg.TraceExporter, cfg.TraceRetentionRuns)
	agentrun.SetTraceContentCaptureEnabled(cfg.Labs.DeveloperMode)
}

func (h appHost) ModelConfigSnapshot() config.Config {
	cfg, ok := h.configCopy()
	if !ok {
		return config.Config{}
	}
	cfg.ModelEndpoints = slices.Clone(cfg.ModelEndpoints)
	for i := range cfg.ModelEndpoints {
		cfg.ModelEndpoints[i].Headers = maps.Clone(cfg.ModelEndpoints[i].Headers)
		cfg.ModelEndpoints[i].ProtocolOptions, _ = cloneJSONValue(cfg.ModelEndpoints[i].ProtocolOptions).(map[string]any)
	}
	cfg.ModelProfiles = slices.Clone(cfg.ModelProfiles)
	for i := range cfg.ModelProfiles {
		cfg.ModelProfiles[i].Headers = maps.Clone(cfg.ModelProfiles[i].Headers)
		cfg.ModelProfiles[i].ProtocolOptions, _ = cloneJSONValue(cfg.ModelProfiles[i].ProtocolOptions).(map[string]any)
	}
	return cfg
}

func cloneJSONValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		if t == nil {
			return nil
		}
		out := make(map[string]any, len(t))
		for k, item := range t {
			out[k] = cloneJSONValue(item)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, item := range t {
			out[i] = cloneJSONValue(item)
		}
		return out
	default:
		return t
	}
}

// agentChatHost adapts App for AgentChat (separate from automationHost because BaseRuntime differs).
type agentChatHost struct{ *App }

func (h agentChatHost) BeginUsageRun(cfg config.Config, origin string) analytics.Run {
	feature, trigger := analytics.Chat, analytics.User
	if origin == "automation" {
		feature, trigger = analytics.Automation, analytics.Scheduled
	}
	return h.Analytics().BeginRun(feature, analyticsEngine(cfg), trigger)
}
func (h agentChatHost) CurrentWorkspace() string { return h.Workspace() }
func (h agentChatHost) BaseRuntime() (config.Config, *agentexecution.Runtime) {
	if h.App == nil {
		return config.Config{}, nil
	}
	cfg, _ := h.configCopy()
	return cfg, h.executionRuntime
}
func (h agentChatHost) ProjectVersionService(projectID string) (*book.VersionService, error) {
	if h.App == nil {
		return nil, ErrNoWorkspace
	}
	res, err := h.ProjectFiles().ProjectVersions(projectID)
	return res.VersionService, err
}
func (h agentChatHost) ProjectAgentHostCapabilities(ctx context.Context, projectType projectdomain.Type, cfg *config.Config, agentKind string) (agents.AgentHostCapabilities, error) {
	if h.App == nil {
		return agents.AgentHostCapabilities{}, nil
	}
	if projectType == projectdomain.TypeAgents {
		return h.agentsProjectAgentHostCapabilities(ctx, cfg, agentKind)
	}
	return h.AgentHostCapabilities(ctx, cfg, agentKind)
}
func (h agentChatHost) OnVerifiedMutations(ctx context.Context, _ string, cfg config.Config, mutations []agenttool.Mutation, verification agenttool.Verification) {
	if h.App == nil {
		return
	}
	h.verifiedWorkspaceMutationCallback(cfg.ProjectID)(ctx, mutations, verification)
	if cfg.ProjectID == projectdomain.AgentsProjectID && len(mutations) > 0 {
		if _, err := h.SettingsService().Reload(appsettings.Global(), config.SettingsLayerUser); err != nil {
			slog.ErrorContext(ctx, "[app/hosts] reload Agent Profiles after Agents Project mutation failed", "project_id", projectdomain.AgentsProjectID, "error", err)
		}
	}
}
func (h agentChatHost) PageInstructions(_ context.Context, projectID, pluginID, pageID string) (string, error) {
	return h.platform.PageInstructions(projectID, pluginID, pageID)
}

// automationHost adapts App for scheduled automation tasks.
type automationHost struct{ *App }

func (h automationHost) CurrentWorkspace() string { return h.Workspace() }
func (h automationHost) BaseRuntime() automationapp.Runtime {
	cfg, _ := h.configCopy()
	return automationapp.Runtime{DataDir: cfg.DataDir(), Config: cfg}
}
func (h automationHost) AcquireRootOperation(ctx context.Context) (automationapp.Operation, error) {
	return h.acquireRootOperation(ctx)
}
func (h automationHost) AcquireProjectOperation(ctx context.Context, projectID string) (automationapp.Operation, error) {
	return h.App.AcquireProjectOperation(ctx, projectID)
}
func (h automationHost) AcquireWorkspaceOperation(ctx context.Context, ws string) (automationapp.Operation, error) {
	return h.acquireWorkspaceOperation(ctx, ws, false)
}

func (h automationHost) CurrentRuntime() (automationapp.Runtime, error) {
	if h.App == nil {
		return automationapp.Runtime{}, automationapp.ErrNoWorkspace
	}
	h.mu.RLock()
	if strings.TrimSpace(h.workspace) == "" {
		h.mu.RUnlock()
		return automationapp.Runtime{}, automationapp.ErrNoWorkspace
	}
	if h.cfg == nil {
		h.mu.RUnlock()
		return automationapp.Runtime{}, fmt.Errorf("application runtime configuration is unavailable")
	}
	cfg := *h.cfg
	rt := automationapp.Runtime{
		ProjectID: cfg.ProjectID, ProjectType: projectdomain.TypeBook, StateRoot: cfg.ProjectStoreDir,
		Workspace: h.workspace, DataDir: cfg.DataDir(), Config: cfg, BookState: h.bookState, BookService: h.bookService,
	}
	h.mu.RUnlock()
	fresh, err := appsettings.RefreshProject(rt.Config, rt.Workspace, rt.StateRoot)
	if err != nil {
		return automationapp.Runtime{}, fmt.Errorf("refresh automation runtime configuration: %w", err)
	}
	rt.Config = fresh
	return rt, nil
}

func (h automationHost) ResolveTarget(target automation.ExecutionTarget) (automation.ExecutionTarget, error) {
	if h.App == nil {
		return automation.ExecutionTarget{}, fmt.Errorf("project registry is unavailable")
	}
	if projectID := strings.TrimSpace(target.ProjectID); projectID != "" {
		if rec, _, err := h.resolveProject(projectID, true); err == nil {
			return automation.ExecutionTarget{Kind: automation.TargetKindWorkspace, ProjectID: rec.ID, Workspace: rec.WorkspacePath}, nil
		} else if !strings.HasPrefix(projectID, "workspace-") || strings.TrimSpace(target.Workspace) == "" {
			return automation.ExecutionTarget{}, err
		}
	}
	rec, _, err := h.resolveProjectByWorkspace(target.Workspace)
	if err != nil {
		return automation.ExecutionTarget{}, err
	}
	return automation.ExecutionTarget{Kind: automation.TargetKindWorkspace, ProjectID: rec.ID, Workspace: rec.WorkspacePath}, nil
}

func (h automationHost) RuntimeForTarget(ctx context.Context, target automation.ExecutionTarget) (automationapp.Runtime, error) {
	if h.App == nil {
		return automationapp.Runtime{}, fmt.Errorf("application runtime is unavailable")
	}
	resolved, err := h.ResolveTarget(target)
	if err != nil {
		return automationapp.Runtime{}, err
	}
	if current, err := h.CurrentRuntime(); err == nil && (current.ProjectID == resolved.ProjectID || lifecycleWorkspaceKey(current.Workspace) == lifecycleWorkspaceKey(resolved.Workspace)) {
		return current, nil
	}
	project, err := h.AgentChat().ProjectRuntime(ctx, resolved.ProjectID)
	if err != nil {
		return automationapp.Runtime{}, fmt.Errorf("build automation project runtime: %w", err)
	}
	rt := project.Conversation
	return automationapp.Runtime{
		ProjectID: rt.ProjectID, ProjectType: rt.ProjectType, StateRoot: rt.ProjectStore, Workspace: rt.Workspace,
		DataDir: rt.Config.DataDir(), Config: rt.Config, BookState: rt.State, BookService: rt.BookService,
	}, nil
}

func (h automationHost) ProjectConversationRun(ctx context.Context, rt automationapp.Runtime, task automation.Task, run automation.RunRecord) (automationapp.ConversationRunProjection, bool, error) {
	if h.App == nil || h.executionRuntime == nil {
		return automationapp.ConversationRunProjection{}, false, nil
	}
	agentKind := agentrun.AgentKindGeneral
	if rt.ProjectType == projectdomain.TypeBook {
		agentKind = agentrun.AgentKindIDE
	}
	if project, err := h.AgentChat().ProjectRuntime(ctx, rt.ProjectID); err == nil && project.SessionStore != nil && !project.SessionStore.Exists(run.SessionID) {
		return automationapp.ConversationRunProjection{}, false, nil
	}
	view, found, err := h.executionRuntime.CommandProjection(ctx, agentrun.Options{
		AgentKind: agentKind, ProjectID: rt.ProjectID, StateRoot: rt.StateRoot,
		TaskID: run.ID, AutomationTaskID: task.ID, SessionID: run.SessionID, Workspace: rt.Workspace, Mode: agentrun.ModeAgentChat,
	}, run.TurnID)
	if err != nil || !found {
		return automationapp.ConversationRunProjection{}, found, err
	}
	proj := automationapp.ConversationRunProjection{Status: string(view.Phase), Summary: view.Content, FinishedAt: view.FinishedAt}
	if view.Queued {
		proj.Status = automation.RunStatusQueued
	}
	if view.Outcome != nil {
		if st, ok := automationOutcomeStatus[view.Outcome.Status]; ok {
			proj.Status = st
			if view.Outcome.Status == agentrun.OutcomeFailed {
				proj.Error = view.Outcome.Reason
			}
		}
	}
	return proj, true, nil
}

var automationOutcomeStatus = map[agentrun.OutcomeStatus]string{
	agentrun.OutcomeCompleted: automation.RunStatusSuccess, agentrun.OutcomeAborted: automation.RunStatusAborted,
	agentrun.OutcomePreempted: automation.RunStatusAborted, agentrun.OutcomeFailed: automation.RunStatusFailed,
	agentrun.OutcomeSuspended: automation.RunStatusSuspended,
}

func (h automationHost) Catalog() (automationapp.Catalog, error) {
	catalog := automationapp.Catalog{DataDir: h.BaseRuntime().DataDir, CurrentWorkspace: h.CurrentWorkspace()}
	if h.App == nil || h.projectRegistry == nil {
		return catalog, nil
	}
	records, err := h.projectRegistry.List(false)
	if err != nil {
		return catalog, err
	}
	catalog.Projects = make([]automation.ProjectLocation, 0, len(records))
	for _, rec := range records {
		layout, err := h.projectRegistry.Layout(rec)
		if err != nil {
			slog.WarnContext(context.Background(), "[automation] skip Project with unavailable state", "project_id", rec.ID, "err", err)
			continue
		}
		catalog.Projects = append(catalog.Projects, automation.ProjectLocation{ProjectID: rec.ID, Workspace: rec.WorkspacePath, StateRoot: layout.StoreRoot})
	}
	return catalog, nil
}

func (h automationHost) AcceptProjectConversationTurn(ctx context.Context, turn automationapp.ProjectConversationTurn) (automationapp.ProjectConversationExecution, error) {
	if h.App == nil {
		return nil, fmt.Errorf("application runtime is unavailable")
	}
	projectID := strings.TrimSpace(turn.ProjectID)
	if projectID == "" {
		return nil, fmt.Errorf("automation execution requires a target Project")
	}
	accepted, err := h.AgentChat().AcceptTurn(ctx, agentchatapp.TurnRequest{
		Binding:     agentchatapp.Binding{ProjectID: projectID, SessionID: turn.SessionID},
		ChatRequest: agentchatapp.ChatRequest{CommandID: turn.CommandID, Message: turn.Message},
		Policy: agentchatapp.TurnPolicy{
			Origin: agentchatapp.TurnOriginAutomation, OriginID: turn.AutomationTaskID, TraceID: turn.RunID,
			SessionTitle: turn.SessionTitle, ModelProfileID: turn.ModelProfileID,
		},
	})
	switch {
	case errors.Is(err, agentruntime.ErrOperationActive):
		return nil, fmt.Errorf("%w: %w", automationapp.ErrOperationActive, err)
	case errors.Is(err, agentruntime.ErrOperationPaused):
		return nil, fmt.Errorf("%w: %w", automationapp.ErrOperationPaused, err)
	default:
		return accepted, err
	}
}

func (a *App) verifiedWorkspaceMutationCallback(projectID string) func(context.Context, []agenttool.Mutation, agenttool.Verification) {
	projectID = strings.TrimSpace(projectID)
	return func(ctx context.Context, mutations []agenttool.Mutation, _ agenttool.Verification) {
		a.Automation().NotifyWorkspaceIdle()
		if len(mutations) > 0 && projectID != "" {
			if err := a.ProjectFiles().ScheduleAutoVersion(projectID); err != nil && !errors.Is(err, projectfilesapp.ErrVersionsUnsupported) {
				slog.WarnContext(ctx, "[app] schedule auto version after verified mutations failed", "project_id", projectID, "error", err)
			}
		}
	}
}
