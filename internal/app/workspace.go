package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"denova/config"
	agentexecution "denova/internal/agents/execution"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/session"
	"denova/internal/analytics"
	projectfilesapp "denova/internal/app/projectfiles"
	reviewapp "denova/internal/app/review"
	statisticsapp "denova/internal/app/statistics"
	"denova/internal/book"
	"denova/internal/interactive"
	"denova/internal/portablepath"
	projectdomain "denova/internal/project"
	"denova/internal/workspace/autosave"
	"denova/internal/workspace/comments"
	"denova/internal/workspace/filewatch"
	workspacefs "denova/internal/workspace/fs"
)

// ErrWorkspaceChanged means a mutation was submitted for a workspace that is
// no longer active. Callers must not silently redirect it to the new workspace.
var ErrWorkspaceChanged = errors.New("workspace changed during request")

func (a *App) HasWorkspace() bool                      { a.mu.RLock(); defer a.mu.RUnlock(); return a.workspace != "" }
func (a *App) Workspace() string                       { a.mu.RLock(); defer a.mu.RUnlock(); return a.workspace }
func (a *App) BookService() *book.Service              { a.mu.RLock(); defer a.mu.RUnlock(); return a.bookService }
func (a *App) Session() *session.Session               { a.mu.RLock(); defer a.mu.RUnlock(); return a.session }
func (a *App) ExecutionRuntime() *agentexecution.Runtime { return a.executionRuntime }

func (a *App) ProjectID() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.cfg == nil {
		return ""
	}
	return a.cfg.ProjectID
}

func (a *App) drainWorkspaceTransition(ctx context.Context, targets ...string) (string, func(), error) {
	tasks, scopes, currentWorkspace, err := a.beginWorkspaceTransitionTo(targets...)
	if err != nil {
		return "", nil, err
	}
	fail := func(err error) (string, func(), error) {
		a.restoreWorkspaceGenerationAfterFailedTransition(currentWorkspace, targets...)
		a.endWorkspaceTransition()
		return "", nil, err
	}
	if err := abortAndWaitTasks(ctx, tasks, currentWorkspace); err != nil {
		drainErr := waitLifecycleScopes(context.Background(), scopes)
		return fail(errors.Join(err, drainErr))
	}
	if err := waitLifecycleScopes(context.Background(), scopes); err != nil {
		return fail(err)
	}
	if err := a.closeWorkspaceRuntimeBindings(context.Background(), append([]string{currentWorkspace}, targets...)...); err != nil {
		return fail(err)
	}
	return currentWorkspace, a.endWorkspaceTransition, nil
}

func closeDetachedStores(ctx context.Context, label, workspace string, interactiveStore *interactive.Store, sessionStore *session.Store, versionService *book.VersionService) {
	if interactiveStore != nil {
		if err := interactiveStore.Close(); err != nil {
			slog.ErrorContext(ctx, fmt.Sprintf("[app] flush %s interactive journals failed workspace=%s err=%v", label, workspace, err))
		}
	}
	if sessionStore != nil {
		if err := sessionStore.Close(); err != nil {
			slog.ErrorContext(ctx, fmt.Sprintf("[app] flush %s session journals failed workspace=%s err=%v", label, workspace, err))
		}
	}
	if versionService != nil {
		versionService.Close()
	}
}

// SwitchWorkspace switches the workspace and rebuilds state, sessions, and the Agent runtime.
func (a *App) SwitchWorkspace(ctx context.Context, path string) (string, error) {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("路径无效: %w", err)
	}
	if info, err := os.Stat(absPath); err != nil || !info.IsDir() {
		return "", fmt.Errorf("目录不存在: %s", absPath)
	}
	currentWorkspace, endTransition, err := a.drainWorkspaceTransition(ctx, absPath)
	if err != nil {
		return "", err
	}
	defer endTransition()
	projectRecord, err := a.projectRegistry.EnsureBook(absPath)
	if err != nil {
		a.restoreWorkspaceGenerationAfterFailedTransition(currentWorkspace, absPath)
		return "", err
	}
	layout, err := a.projectRegistry.EnsureStore(projectRecord)
	if err != nil {
		a.restoreWorkspaceGenerationAfterFailedTransition(currentWorkspace, absPath)
		return "", err
	}
	runtime, err := buildRuntimeExclusively(ctx, a.cfg, layout)
	if err != nil {
		a.restoreWorkspaceGenerationAfterFailedTransition(currentWorkspace, absPath)
		return "", err
	}

	a.mu.Lock()
	if err := a.replaceWorkspaceScopeLocked(runtime.workspace); err != nil {
		a.mu.Unlock()
		a.restoreWorkspaceGenerationAfterFailedTransition(currentWorkspace, absPath)
		return "", err
	}
	if oldKey := lifecycleWorkspaceKey(currentWorkspace); oldKey != "" && oldKey != lifecycleWorkspaceKey(runtime.workspace) {
		delete(a.workspaceScopes, oldKey)
	}
	prevVer, prevInteractive, prevSession := a.versionService, a.interactive, a.sessionStore
	a.applyRuntime(runtime)
	a.cfg.Workspace = runtime.workspace
	a.mu.Unlock()

	if prevInteractive == runtime.interactive {
		prevInteractive = nil
	}
	if prevSession == runtime.sessionStore {
		prevSession = nil
	}
	if prevVer == runtime.versionService {
		prevVer = nil
	}
	closeDetachedStores(ctx, "previous", currentWorkspace, prevInteractive, prevSession, prevVer)
	_, _ = a.projectRegistry.TouchBook(runtime.workspace)
	return runtime.workspace, nil
}

// RemoveBook removes a book record without deleting its directory on disk.
func (a *App) RemoveBook(path string) (string, error) {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("路径无效: %w", err)
	}
	wasCurrent := a.Workspace() == absPath
	record, found, err := a.projectRegistry.FindByPath(absPath, false)
	if err != nil {
		return "", err
	}
	resultWorkspace := a.Workspace()
	if found && record.Type == projectdomain.TypeBook {
		if wasCurrent {
			if resultWorkspace, err = a.activateFallbackWorkspaceExcluding(context.Background(), record.ID); err != nil {
				return "", err
			}
		}
		if _, err := a.ArchiveProject(context.Background(), record.ID); err != nil {
			return "", err
		}
	}
	return resultWorkspace, nil
}

func (a *App) activateFallbackWorkspaceExcluding(ctx context.Context, excludedProjectID string) (string, error) {
	records, err := a.projectRegistry.Books()
	if err != nil {
		return "", err
	}
	for _, record := range records {
		if record.WorkspacePath == "" || record.ID == excludedProjectID {
			continue
		}
		if workspace, err := a.SwitchWorkspace(ctx, record.WorkspacePath); err == nil {
			return workspace, nil
		} else {
			slog.ErrorContext(ctx, fmt.Sprintf("[app/runtime_manager.go] switch to fallback Book failed path=%s err=%v", record.WorkspacePath, err))
		}
	}
	currentWorkspace, endTransition, err := a.drainWorkspaceTransition(ctx)
	if err != nil {
		return "", err
	}
	defer endTransition()
	a.mu.Lock()
	prevVer, prevInteractive, prevSession := a.versionService, a.interactive, a.sessionStore
	delete(a.workspaceScopes, lifecycleWorkspaceKey(currentWorkspace))
	a.clearRuntime()
	a.mu.Unlock()
	closeDetachedStores(ctx, "cleared", currentWorkspace, prevInteractive, prevSession, prevVer)
	return "", nil
}

// BookCreationResult returns the stable identity together with the new content directory.
type BookCreationResult struct {
	ProjectID string
	Workspace string
	Meta      book.BookMeta
}

// CreateBook creates and selects a new Book Project below parentDir.
func (a *App) CreateBook(ctx context.Context, parentDir, title, author, description string, structure book.ChapterStructure) (BookCreationResult, error) {
	if structure == "" {
		structure = book.StructureChapters
	}
	if !structure.Valid() {
		return BookCreationResult{}, book.ErrInvalidStructure
	}
	novaDir := ""
	if a.cfg != nil {
		novaDir = strings.TrimSpace(a.cfg.DataDir())
	}
	absParent, err := projectdomain.BookCreationParent(parentDir, novaDir)
	if err != nil {
		return BookCreationResult{}, fmt.Errorf("路径无效: %w", err)
	}
	directoryName, err := portablepath.NormalizeComponent(title)
	if err != nil {
		return BookCreationResult{}, fmt.Errorf("书名不能作为跨平台目录名: %w", err)
	}
	if err := portablepath.CheckNoCollision(absParent, directoryName); err != nil {
		return BookCreationResult{}, fmt.Errorf("书籍目录名在其他平台会发生冲突: %w", err)
	}
	title, dir := directoryName, filepath.Join(absParent, directoryName)
	if _, err := os.Stat(dir); err == nil {
		return BookCreationResult{}, fmt.Errorf("目录已存在: %s", dir)
	}
	if novaDir != "" {
		if absNovaDir, err := filepath.Abs(novaDir); err == nil && absParent == filepath.Join(absNovaDir, projectdomain.ContentDirectoryName) {
			legacyDir := filepath.Join(absNovaDir, title)
			if legacyType, detectErr := projectdomain.DetectType(legacyDir); legacyDir != dir && detectErr == nil && legacyType == projectdomain.TypeBook {
				return BookCreationResult{}, fmt.Errorf("目录已存在: %s", legacyDir)
			}
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return BookCreationResult{}, fmt.Errorf("创建目录失败: %w", err)
	}
	if err := book.NewState(dir).InitWorkspace(); err != nil {
		return BookCreationResult{}, fmt.Errorf("初始化工作目录失败: %w", err)
	}
	if err := book.InitializeChapterStructure(dir, structure); err != nil {
		return BookCreationResult{}, err
	}
	project, err := a.projectRegistry.EnsureBook(dir)
	if err != nil {
		return BookCreationResult{}, fmt.Errorf("注册书籍 Project 失败: %w", err)
	}
	layout, err := a.projectRegistry.EnsureStore(project)
	if err != nil {
		return BookCreationResult{}, fmt.Errorf("初始化书籍状态失败: %w", err)
	}
	meta, err := a.bookMetaStore.Write(layout.ContentRoot, layout.StoreRoot, book.BookMeta{Title: title, Author: author, Description: description})
	if err != nil {
		return BookCreationResult{}, fmt.Errorf("写入书籍元信息失败: %w", err)
	}
	if _, err := interactive.NewStore(dir).CreateStory(interactive.CreateStoryRequest{}); err != nil {
		return BookCreationResult{}, fmt.Errorf("初始化默认故事线失败: %w", err)
	}
	workspace, err := a.SwitchWorkspace(ctx, dir)
	if err != nil {
		return BookCreationResult{}, fmt.Errorf("切换工作区失败: %w", err)
	}
	if project, _, err = a.resolveProjectByWorkspace(workspace); err != nil {
		return BookCreationResult{}, fmt.Errorf("resolve created Book Project: %w", err)
	}
	return BookCreationResult{ProjectID: project.ID, Workspace: workspace, Meta: meta}, nil
}

func (a *App) Status() (bool, string) {
	a.mu.RLock()
	state := a.bookState
	a.mu.RUnlock()
	if state == nil {
		return false, ""
	}
	return state.HasState(), state.WorkspaceContext().Markdown()
}

func (a *App) SubscribeProjectFileChanges(projectID string) (<-chan filewatch.Event, func(), error) {
	closed := func(err error) (<-chan filewatch.Event, func(), error) {
		ch := make(chan filewatch.Event)
		close(ch)
		return ch, func() {}, err
	}
	if a == nil || a.workspaceFiles == nil {
		return closed(nil)
	}
	_, layout, err := a.resolveProject(projectID, true)
	if err != nil {
		return closed(err)
	}
	return a.workspaceFiles.Subscribe(layout.ProjectID, layout.ContentRoot)
}

func (a *App) observeProjectFileChange(event filewatch.Event) {
	if a == nil {
		return
	}
	a.mu.RLock()
	activeFiles, activeState, activeWorkspace := a.bookService, a.bookState, a.workspace
	projectBook, agentChat := a.projectBook, a.agentChatApp
	a.mu.RUnlock()
	if filepath.Clean(activeWorkspace) == filepath.Clean(event.Workspace) {
		if activeFiles != nil {
			activeFiles.InvalidateSummary(event.Paths, event.Resync)
		}
		if activeState != nil {
			activeState.InvalidateChapterPaths(event.Paths, event.Resync)
		}
	}
	if projectBook != nil {
		projectBook.InvalidateSummary(event.ProjectID, event.Paths, event.Resync)
	}
	if a.statisticsApp != nil {
		a.statisticsApp.Queue(event)
	}
	if agentChat != nil {
		agentChat.InvalidateBookSummary(event.ProjectID, event.Paths, event.Resync)
	}
}

func (a *App) WorkspaceFSService() (*workspacefs.Service, error) {
	a.mu.RLock()
	workspace, stateRoot := a.workspace, ""
	if a.cfg != nil {
		stateRoot = a.cfg.ProjectStoreDir
	}
	a.mu.RUnlock()
	if workspace == "" {
		return nil, ErrNoWorkspace
	}
	return workspaceFSService(workspace, stateRoot)
}

func workspaceFSService(workspace, stateRoot string) (*workspacefs.Service, error) {
	if strings.TrimSpace(stateRoot) != "" {
		return workspacefs.ForWorkspaceAt(workspace, stateRoot)
	}
	return workspacefs.ForWorkspace(workspace)
}

// WorkspaceMutationHooks describes post-mutation side effects bound to a Project lease.
type WorkspaceMutationHooks struct {
	ScheduleAutoVersion bool
	AutomationSource    string
	Paths               []string
}

func (a *App) WithProjectFSMutation(ctx context.Context, projectID string, action func(*workspacefs.Service) (WorkspaceMutationHooks, error)) (projectdomain.Layout, error) {
	a.ensureServices()
	operation, err := a.AcquireProjectOperation(ctx, projectID)
	if err != nil {
		return projectdomain.Layout{}, err
	}
	defer operation.Release()
	layout := operation.Layout()
	svc, err := workspaceFSService(layout.ContentRoot, layout.StoreRoot)
	if err != nil {
		return projectdomain.Layout{}, err
	}
	hooks, err := action(svc)
	if err != nil {
		return projectdomain.Layout{}, err
	}
	if err := operation.Context().Err(); err != nil {
		return projectdomain.Layout{}, err
	}
	if hooks.ScheduleAutoVersion {
		if err := a.ProjectFiles().ScheduleAutoVersion(layout.ProjectID); err != nil {
			return projectdomain.Layout{}, err
		}
	}
	if strings.TrimSpace(hooks.AutomationSource) != "" && len(hooks.Paths) > 0 {
		a.Automation().CheckTriggersAfterProjectMutation(operation.Context(), layout.ProjectID, hooks.AutomationSource, hooks.Paths)
	}
	return layout, nil
}

func (a *App) RecordAutosaveConflict(ctx context.Context, input autosave.Input) (autosave.AppendResult, error) {
	if a == nil {
		return autosave.AppendResult{}, fmt.Errorf("record autosave conflict: app is nil")
	}
	a.mu.RLock()
	dataDir := ""
	if a.cfg != nil {
		dataDir = strings.TrimSpace(a.cfg.DataDir())
	}
	a.mu.RUnlock()
	if dataDir == "" {
		return autosave.AppendResult{}, fmt.Errorf("record autosave conflict: Denova data directory is not configured")
	}
	result, err := autosave.NewStore(dataDir).Append(ctx, input)
	if err != nil {
		return autosave.AppendResult{}, fmt.Errorf("record autosave conflict: %w", err)
	}
	slog.InfoContext(ctx, fmt.Sprintf("[autosave-conflict] recorded resource=%q scope=%q id=%q record_id=%q path=%q", input.Resource, input.Scope, input.ID, result.Record.ID, result.Path))
	return result, nil
}

func (a *App) SearchProjectWorkspace(ctx context.Context, projectID, query string, limit int, options book.SearchOptions) ([]book.SearchResult, error) {
	operation, err := a.AcquireProjectOperation(ctx, projectID)
	if err != nil {
		return nil, err
	}
	defer operation.Release()
	return a.ProjectFiles().Search(operation.Context(), operation.Layout().ProjectID, query, limit, options)
}

func (a *App) ReplaceProjectWorkspace(ctx context.Context, projectID string, request projectfilesapp.ReplaceRequest) (projectfilesapp.ReplaceResult, error) {
	operation, err := a.AcquireProjectOperation(ctx, projectID)
	if err != nil {
		return projectfilesapp.ReplaceResult{}, err
	}
	defer operation.Release()
	result, err := a.ProjectFiles().Replace(operation.Context(), operation.Layout().ProjectID, request)
	if err != nil {
		return projectfilesapp.ReplaceResult{}, err
	}
	if len(result.Files) > 0 {
		paths := make([]string, 0, len(result.Files))
		for _, file := range result.Files {
			paths = append(paths, file.Path)
		}
		a.Automation().CheckTriggersAfterProjectMutation(operation.Context(), operation.Layout().ProjectID, "workspace_replace", paths)
	}
	return result, nil
}

func (a *App) WithProjectComments(ctx context.Context, projectID string, action func(*comments.Service, comments.SnapshotResolver) error) (string, error) {
	if action == nil {
		return "", errors.New("comments action is nil")
	}
	operation, err := a.AcquireProjectOperation(ctx, projectID)
	if err != nil {
		return "", err
	}
	defer operation.Release()
	layout := operation.Layout()
	store, err := comments.ForStore(layout.StoreRoot)
	if err != nil {
		return "", err
	}
	var versionService *book.VersionService
	if res, vErr := a.ProjectFiles().ProjectVersions(layout.ProjectID); vErr == nil {
		versionService = res.VersionService
	}
	if err := action(store, reviewapp.NewTargetResolver(layout.ContentRoot, layout.StoreRoot, book.NewService(layout.ContentRoot), versionService)); err != nil {
		return "", err
	}
	return layout.ContentRoot, nil
}

func (a *App) withProjectStoryRead(ctx context.Context, projectID string, read func(context.Context, *interactive.Store) error) error {
	operation, err := a.AcquireProjectOperation(ctx, projectID)
	if err != nil {
		return err
	}
	defer operation.Release()
	a.mu.RLock()
	var store *interactive.Store
	if a.cfg != nil && a.cfg.ProjectID == projectID {
		store = a.interactive
	}
	a.mu.RUnlock()
	if store == nil {
		store = interactive.NewStore(operation.Layout().ContentRoot)
		defer func() {
			if err := store.Close(); err != nil {
				slog.WarnContext(ctx, "[project-story-read] close temporary story store failed", "project_id", projectID, "error", err)
			}
		}()
	}
	if err := operation.Context().Err(); err != nil {
		return err
	}
	return read(operation.Context(), store)
}

func (a *App) ProjectStoryIndex(ctx context.Context, projectID string) (interactive.Index, error) {
	var result interactive.Index
	err := a.withProjectStoryRead(ctx, projectID, func(_ context.Context, store *interactive.Store) error {
		var err error
		result, err = store.Index()
		visible := make([]interactive.StorySummary, 0, len(result.Stories))
		for _, story := range result.Stories {
			if !story.Preview {
				visible = append(visible, story)
			}
		}
		result.Stories = visible
		return err
	})
	return result, err
}

func (a *App) ProjectStoryBranches(ctx context.Context, projectID, storyID string) ([]interactive.BranchSummary, error) {
	var result []interactive.BranchSummary
	err := a.withProjectStoryRead(ctx, projectID, func(_ context.Context, store *interactive.Store) error {
		var err error
		result, err = store.Branches(storyID)
		return err
	})
	return result, err
}

func (a *App) ProjectStoryMentions(ctx context.Context, projectID, storyID, branchID, query, before string) (interactive.NarrativeMentionPage, error) {
	var result interactive.NarrativeMentionPage
	err := a.withProjectStoryRead(ctx, projectID, func(ctx context.Context, store *interactive.Store) error {
		var err error
		result, err = store.FindNarrativeMentions(ctx, storyID, branchID, query, before)
		return err
	})
	return result, err
}

func (a *App) ProjectStoryNarrative(ctx context.Context, projectID, storyID, branchID, turnID, revision string) (interactive.NarrativeSource, error) {
	var result interactive.NarrativeSource
	err := a.withProjectStoryRead(ctx, projectID, func(ctx context.Context, store *interactive.Store) error {
		scene, err := store.ReadSceneAtTurn(ctx, storyID, branchID, turnID, revision)
		result = interactive.NarrativeSource{TurnID: scene.Turn.ID, Timestamp: scene.Turn.Ts, Narrative: scene.Turn.Narrative}
		return err
	})
	return result, err
}

func (a *App) Statistics(ctx context.Context, projectID string, days int, location *time.Location) (statisticsapp.Report, error) {
	a.ensureServices()
	return a.statisticsApp.Query(ctx, projectID, days, location, time.Now())
}

// StartAnalytics installs the optional host service at process startup.
func (a *App) StartAnalytics(version string) {
	service, err := analytics.Open(analytics.Options{Version: version, Development: a.cfg.DevMode})
	if err != nil {
		slog.Warn("analytics_initialization_failed", "error", err)
		return
	}
	a.mu.Lock()
	a.analytics = service
	a.mu.Unlock()
}

func (a *App) Analytics() *analytics.Service {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.analytics
}

func analyticsEngine(cfg config.Config) analytics.Engine {
	if cfg.ActiveAgentRuntime == nil {
		return analytics.Native
	}
	switch cfg.ActiveAgentRuntime.Kind {
	case "", config.RuntimeNative:
		return analytics.Native
	case config.RuntimeCodex:
		return analytics.Codex
	case config.RuntimeClaude:
		return analytics.Claude
	case config.RuntimeGrok:
		return analytics.Grok
	case config.RuntimeAntigravity:
		return analytics.Antigravity
	}
	slog.Error("analytics_runtime_unknown", "runtime", cfg.ActiveAgentRuntime.Kind)
	return ""
}

func finishAnalyticsRun(run analytics.Run, outcome agentrun.Outcome) {
	switch outcome.Status {
	case agentrun.OutcomeCompleted:
		run.Finish(analytics.Success)
	case agentrun.OutcomeFailed:
		run.Fail(outcome.Error)
	case agentrun.OutcomeAborted:
		run.Finish(analytics.Cancelled)
	case agentrun.OutcomePreempted:
		run.Finish(analytics.Preempted)
	case agentrun.OutcomeSuspended:
		run.Finish(analytics.Suspended)
	default:
		slog.Error("analytics_outcome_unknown", "status", outcome.Status)
	}
}
