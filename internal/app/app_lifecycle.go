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
	"time"

	"denova/config"
	agentconversation "denova/internal/agents/conversation"
	"denova/internal/agents/session"
	appsettings "denova/internal/app/settings"
	apptask "denova/internal/app/task"
	"denova/internal/book"
	"denova/internal/concurrency"
	"denova/internal/interactive"
	projectdomain "denova/internal/project"
	"denova/internal/workspace/comments"
	workspacefs "denova/internal/workspace/fs"
)

// ErrForegroundProject protects the open Writing runtime from implicit detachment.
var ErrForegroundProject = errors.New("project is the foreground Writing workspace")

const defaultUserSessionID = "default"

type runtimeState struct {
	projectID        string
	projectStoreRoot string
	workspace        string
	bookState        *book.State
	bookService      *book.Service
	interactive      *interactive.Store
	sessionStore     *session.Store
	session          *session.Session
	versionService   *book.VersionService
}

type appOperation struct {
	ctx   context.Context
	lease *concurrency.Lease
}

func (o *appOperation) Context() context.Context {
	if o == nil || o.ctx == nil {
		return context.Background()
	}
	return o.ctx
}
func (o *appOperation) Release() {
	if o != nil && o.lease != nil {
		o.lease.Release()
	}
}

// ProjectOperation holds an immutable Project identity plus the lifecycle lease
// preventing archive or relink from mutating its layout mid-request.
type ProjectOperation struct {
	appOperation
	layout projectdomain.Layout
}

type projectOperationContextKey struct{}

func (o *ProjectOperation) Layout() projectdomain.Layout {
	if o == nil {
		return projectdomain.Layout{}
	}
	return o.layout
}

func (a *App) initializeLifecycleLocked() error {
	if a == nil || a.closed || a.updateRestarting {
		return concurrency.ErrClosed
	}
	if a.rootScope == nil {
		a.rootScope = concurrency.NewRoot("denova-app")
	}
	if a.workspaceScopes == nil {
		a.workspaceScopes = make(map[string]*concurrency.Scope)
	}
	if a.projectScopes == nil {
		a.projectScopes = make(map[string]*concurrency.Scope)
	}
	if a.projectTransitions == nil {
		a.projectTransitions = make(map[string]struct{})
	}
	return nil
}

func (a *App) childScopeLocked(scopes map[string]*concurrency.Scope, seq *uint64, prefix, key string) (*concurrency.Scope, error) {
	if scope := scopes[key]; scope != nil {
		return scope, nil
	}
	*seq++
	scope, err := a.rootScope.Child(fmt.Sprintf("%s:%s:g%d", prefix, key, *seq))
	if err != nil {
		return nil, err
	}
	scopes[key] = scope
	return scope, nil
}

func (a *App) projectScopeLocked(projectID string) (*concurrency.Scope, error) {
	if err := a.initializeLifecycleLocked(); err != nil {
		return nil, err
	}
	projectID = strings.TrimSpace(projectID)
	if err := projectdomain.ValidateID(projectID); err != nil {
		return nil, err
	}
	if _, transitioning := a.projectTransitions[projectID]; transitioning {
		return nil, ErrWorkspaceTransition
	}
	return a.childScopeLocked(a.projectScopes, &a.projectScopeSequence, "project", projectID)
}

func mapScopeErr(err error) error {
	if errors.Is(err, concurrency.ErrClosing) || errors.Is(err, concurrency.ErrClosed) {
		return ErrWorkspaceTransition
	}
	return err
}

// AcquireProjectOperation resolves one stable Project and admits work to that
// exact Project generation.
func (a *App) AcquireProjectOperation(ctx context.Context, projectID string) (*ProjectOperation, error) {
	if a == nil {
		return nil, concurrency.ErrClosed
	}
	projectID = strings.TrimSpace(projectID)
	if err := projectdomain.ValidateID(projectID); err != nil {
		return nil, err
	}
	if current, ok := ctx.Value(projectOperationContextKey{}).(*ProjectOperation); ok && current != nil && current.layout.ProjectID == projectID {
		if err := current.Context().Err(); err != nil {
			return nil, err
		}
		// Nested services borrow the outer lease without shortening its lifetime.
		return &ProjectOperation{appOperation: appOperation{ctx: current.Context()}, layout: current.layout}, nil
	}
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return nil, concurrency.ErrClosed
	}
	_, hasScope := a.projectScopes[projectID]
	a.mu.Unlock()
	if !hasScope {
		if _, _, err := a.resolveProject(projectID, true); err != nil {
			return nil, err
		}
	}
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return nil, concurrency.ErrClosed
	}
	scope, err := a.projectScopeLocked(projectID)
	if err != nil {
		a.mu.Unlock()
		return nil, err
	}
	opCtx, lease, err := scope.AcquireContext(ctx)
	a.mu.Unlock()
	if err != nil {
		return nil, mapScopeErr(err)
	}
	_, layout, err := a.resolveProject(projectID, true)
	if err != nil {
		lease.Release()
		return nil, err
	}
	op := &ProjectOperation{appOperation: appOperation{ctx: opCtx, lease: lease}, layout: layout}
	op.ctx = context.WithValue(op.ctx, projectOperationContextKey{}, op)
	return op, nil
}

func (a *App) beginProjectTransition(ctx context.Context, projectID string) error {
	if a == nil {
		return concurrency.ErrClosed
	}
	projectID = strings.TrimSpace(projectID)
	if err := projectdomain.ValidateID(projectID); err != nil {
		return err
	}
	a.mu.Lock()
	if err := a.initializeLifecycleLocked(); err != nil {
		a.mu.Unlock()
		return err
	}
	if _, transitioning := a.projectTransitions[projectID]; transitioning {
		a.mu.Unlock()
		return ErrWorkspaceTransition
	}
	a.projectTransitions[projectID] = struct{}{}
	scope := a.projectScopes[projectID]
	if scope != nil {
		scope.BeginClose()
	}
	a.mu.Unlock()
	if scope != nil {
		if err := scope.Wait(ctx); err != nil {
			a.finishProjectTransition(projectID, true)
			return err
		}
	}
	return nil
}

func (a *App) finishProjectTransition(projectID string, active bool) {
	if a == nil {
		return
	}
	projectID = strings.TrimSpace(projectID)
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.projectScopes, projectID)
	delete(a.projectTransitions, projectID)
	if active && !a.closed {
		_, _ = a.projectScopeLocked(projectID)
	}
}

func (a *App) detachProjectForMutation(ctx context.Context, projectID, action string) (projectdomain.Layout, func(active bool), error) {
	record, layout, err := a.resolveProject(projectID, false)
	if err != nil {
		return projectdomain.Layout{}, nil, err
	}
	if record.Type == projectdomain.TypeBook && a.ProjectID() == projectID {
		return projectdomain.Layout{}, nil, ErrForegroundProject
	}
	if err := a.beginProjectTransition(ctx, projectID); err != nil {
		return projectdomain.Layout{}, nil, err
	}
	finish := func(active bool) { a.finishProjectTransition(projectID, active) }
	if a.terminals != nil {
		if err := a.terminals.CloseProject(projectID); err != nil {
			finish(true)
			return projectdomain.Layout{}, nil, err
		}
	}
	if err := a.AgentChat().CloseProject(ctx, projectID); err != nil {
		finish(true)
		return projectdomain.Layout{}, nil, err
	}
	if a.workspaceFiles != nil {
		a.workspaceFiles.CloseProject(projectID)
	}
	a.ProjectFiles().CloseProject(projectID)
	if err := workspacefs.ForgetWorkspace(layout.ContentRoot); err != nil {
		finish(true)
		return projectdomain.Layout{}, nil, fmt.Errorf("close Project workspace handle before %s: %w", action, err)
	}
	comments.ForgetStore(layout.StoreRoot)
	return layout, finish, nil
}

// RelinkProject changes only the content directory behind a stable Project
// identity while keeping the durable Project Store at its existing root.
func (a *App) RelinkProject(ctx context.Context, projectID, path string) (projectdomain.Record, error) {
	projectID = strings.TrimSpace(projectID)
	oldLayout, finish, err := a.detachProjectForMutation(ctx, projectID, "relink")
	if err != nil {
		return projectdomain.Record{}, err
	}
	defer finish(true)
	relinked, err := a.projectRegistry.Relink(projectID, path)
	if err != nil {
		return projectdomain.Record{}, err
	}
	if _, err := a.projectRegistry.EnsureStore(relinked); err != nil {
		if _, rbErr := a.projectRegistry.Relink(projectID, oldLayout.ContentRoot); rbErr != nil {
			return projectdomain.Record{}, fmt.Errorf("prepare relinked Project Store: %w (rollback failed: %v)", err, rbErr)
		}
		return projectdomain.Record{}, fmt.Errorf("prepare relinked Project Store: %w", err)
	}
	return relinked, nil
}

// ArchiveProject drains Project-owned work before hiding the registry record.
// User files and durable Project Stores are never deleted.
func (a *App) ArchiveProject(ctx context.Context, projectID string) (projectdomain.Record, error) {
	projectID = strings.TrimSpace(projectID)
	started, archived := time.Now(), false
	slog.InfoContext(ctx, "project_archive_started", "project_id", projectID)
	defer func() {
		slog.InfoContext(ctx, "project_archive_finished", "project_id", projectID, "archived", archived, "duration", time.Since(started))
	}()
	_, finish, err := a.detachProjectForMutation(ctx, projectID, "archive")
	if err != nil {
		return projectdomain.Record{}, err
	}
	defer func() { finish(!archived) }()
	record, err := a.projectRegistry.Archive(projectID)
	if err != nil {
		return projectdomain.Record{}, err
	}
	archived = true
	return record, nil
}

func lifecycleWorkspaceKey(ws string) string {
	ws = strings.TrimSpace(ws)
	if ws == "" {
		return ""
	}
	if abs, err := filepath.Abs(ws); err == nil {
		ws = abs
	}
	if canonical, err := filepath.EvalSymlinks(ws); err == nil {
		ws = canonical
	}
	return filepath.Clean(ws)
}

func (a *App) workspaceScopeLocked(ws string) (*concurrency.Scope, error) {
	if err := a.initializeLifecycleLocked(); err != nil {
		return nil, err
	}
	key := lifecycleWorkspaceKey(ws)
	if key == "" {
		return nil, ErrNoWorkspace
	}
	return a.childScopeLocked(a.workspaceScopes, &a.workspaceScopeSequence, "workspace", key)
}

func (a *App) acquireWorkspaceOperation(ctx context.Context, ws string, strictCurrent bool) (*appOperation, error) {
	if a == nil {
		return nil, concurrency.ErrClosed
	}
	key := lifecycleWorkspaceKey(ws)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return nil, concurrency.ErrClosed
	}
	if strictCurrent && lifecycleWorkspaceKey(a.workspace) != key {
		return nil, fmt.Errorf("%w: expected=%q actual=%q", ErrWorkspaceChanged, ws, a.workspace)
	}
	if _, transitioning := a.workspaceTransitionTargets[key]; a.workspaceTransition && transitioning {
		return nil, ErrWorkspaceTransition
	}
	scope, err := a.workspaceScopeLocked(key)
	if err != nil {
		return nil, err
	}
	opCtx, lease, err := scope.AcquireContext(ctx)
	if err != nil {
		return nil, mapScopeErr(err)
	}
	return &appOperation{ctx: opCtx, lease: lease}, nil
}

func (a *App) acquireRootOperation(ctx context.Context) (*appOperation, error) {
	if a == nil {
		return nil, concurrency.ErrClosed
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.initializeLifecycleLocked(); err != nil {
		return nil, err
	}
	opCtx, lease, err := a.rootScope.AcquireContext(ctx)
	if err != nil {
		return nil, err
	}
	return &appOperation{ctx: opCtx, lease: lease}, nil
}

func (a *App) fenceWorkspaceScopesLocked(workspaces ...string) []*concurrency.Scope {
	seen := make(map[*concurrency.Scope]struct{})
	result := make([]*concurrency.Scope, 0, len(workspaces))
	for _, ws := range workspaces {
		if scope := a.workspaceScopes[lifecycleWorkspaceKey(ws)]; scope != nil {
			if _, ok := seen[scope]; !ok {
				scope.BeginClose()
				seen[scope] = struct{}{}
				result = append(result, scope)
			}
		}
	}
	return result
}

func waitLifecycleScopes(ctx context.Context, scopes []*concurrency.Scope) error {
	for _, scope := range scopes {
		if scope != nil {
			if err := scope.Wait(ctx); err != nil {
				return fmt.Errorf("wait for %s: %w", scope.Name(), err)
			}
		}
	}
	return nil
}

func (a *App) replaceWorkspaceScopeLocked(ws string) error {
	if err := a.initializeLifecycleLocked(); err != nil {
		return err
	}
	key := lifecycleWorkspaceKey(ws)
	if key == "" {
		return ErrNoWorkspace
	}
	delete(a.workspaceScopes, key)
	if _, err := a.workspaceScopeLocked(key); err != nil {
		return err
	}
	a.workspaceGeneration++
	return nil
}

func (a *App) restoreWorkspaceGenerationAfterFailedTransition(current string, attempted ...string) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, ws := range append([]string{current}, attempted...) {
		delete(a.workspaceScopes, lifecycleWorkspaceKey(ws))
	}
	if strings.TrimSpace(current) != "" && !a.closed {
		_ = a.replaceWorkspaceScopeLocked(current)
	}
}

func (a *App) closeWorkspaceRuntimeBindings(ctx context.Context, workspaces ...string) error {
	if a == nil || a.executionRuntime == nil {
		return nil
	}
	seen := make(map[string]struct{}, len(workspaces))
	for _, ws := range workspaces {
		ws = lifecycleWorkspaceKey(ws)
		if ws == "" {
			continue
		}
		record, found, err := a.projectRegistry.FindByPath(ws, true)
		if err != nil {
			return err
		}
		if !found {
			continue
		}
		if _, exists := seen[record.ID]; !exists {
			seen[record.ID] = struct{}{}
			if err := a.executionRuntime.CloseForegroundProjectBindings(ctx, record.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

// registerWorkspaceTaskLocked binds a task to the exact workspace resources it
// captured. The caller must hold a.mu.
func (a *App) registerWorkspaceTaskLocked(task *apptask.Task, ws string, strictCurrent bool) error {
	ws = strings.TrimSpace(ws)
	if task == nil || ws == "" {
		return ErrNoWorkspace
	}
	if strictCurrent && a.workspace != ws {
		return fmt.Errorf("%w: expected=%q actual=%q", ErrWorkspaceChanged, ws, a.workspace)
	}
	if _, transitioning := a.workspaceTransitionTargets[lifecycleWorkspaceKey(ws)]; a.workspaceTransition && transitioning {
		return ErrWorkspaceTransition
	}
	scope, err := a.workspaceScopeLocked(ws)
	if err != nil {
		return err
	}
	return a.registerOwnedTaskLocked(task, ws, scope)
}

func (a *App) registerOwnedTaskLocked(task *apptask.Task, ws string, scope *concurrency.Scope) error {
	if a.closed || a.updateRestarting {
		return ErrWorkspaceTransition
	}
	if _, exists := a.workspaceTasks[task]; exists {
		return fmt.Errorf("Task %q is already registered", task.ID())
	}
	lease, err := scope.Acquire()
	if err != nil {
		return mapScopeErr(err)
	}
	replay, err := a.activeTaskReplay.Reserve(task)
	if err != nil {
		lease.Release()
		return err
	}
	if a.workspaceTasks == nil {
		a.workspaceTasks = make(map[*apptask.Task]registeredWorkspaceTask)
	}
	a.workspaceTasks[task] = registeredWorkspaceTask{
		workspace: ws, lease: lease, stop: context.AfterFunc(scope.Context(), task.Abort), replay: replay,
	}
	return nil
}

func (a *App) unregisterWorkspaceTask(task *apptask.Task) {
	if a == nil || task == nil {
		return
	}
	a.mu.Lock()
	entry, ok := a.workspaceTasks[task]
	if !ok {
		a.mu.Unlock()
		return
	}
	delete(a.workspaceTasks, task)
	a.mu.Unlock()
	if entry.stop != nil {
		entry.stop()
	}
	entry.lease.Release()
	entry.replay.Release()
	a.Automation().NotifyWorkspaceIdle()
}

func (a *App) beginWorkspaceTransitionTo(targets ...string) ([]*apptask.Task, []*concurrency.Scope, string, error) {
	if a == nil {
		return nil, nil, "", ErrNoWorkspace
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.workspaceTransition {
		return nil, nil, a.workspace, ErrWorkspaceTransition
	}
	if err := a.initializeLifecycleLocked(); err != nil {
		return nil, nil, a.workspace, err
	}
	a.workspaceTransition = true
	ws := a.workspace
	a.workspaceTransitionTargets = make(map[string]struct{}, len(targets)+1)
	all := append([]string{ws}, targets...)
	for _, candidate := range all {
		if key := lifecycleWorkspaceKey(candidate); key != "" {
			a.workspaceTransitionTargets[key] = struct{}{}
			if _, err := a.workspaceScopeLocked(key); err != nil {
				a.workspaceTransition, a.workspaceTransitionTargets = false, nil
				return nil, nil, ws, err
			}
		}
	}
	scopes := a.fenceWorkspaceScopesLocked(all...)
	unique := make(map[*apptask.Task]struct{})
	add := func(t *apptask.Task) {
		if t != nil && !t.Finished() {
			unique[t] = struct{}{}
		}
	}
	for t, entry := range a.workspaceTasks {
		if entry.workspace == ws {
			add(t)
		}
	}
	if a.activeInteractiveRun != nil {
		add(a.activeInteractiveRun.task)
	}
	return slices.Collect(maps.Keys(unique)), scopes, ws, nil
}

func (a *App) endWorkspaceTransition() {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.workspaceTransition, a.workspaceTransitionTargets = false, nil
	a.mu.Unlock()
}

func abortAndWaitTasks(ctx context.Context, tasks []*apptask.Task, ws string) error {
	for _, t := range tasks {
		if t != nil && !t.Finished() {
			slog.InfoContext(ctx, fmt.Sprintf("[workspace-runtime] abort task before transition workspace=%q task_id=%s status=%s", ws, t.ID(), t.Status()))
			t.Abort()
		}
	}
	for _, t := range tasks {
		if t == nil || t.Finished() {
			continue
		}
		select {
		case <-t.Done():
		case <-ctx.Done():
			return fmt.Errorf("wait for workspace task %s: %w", t.ID(), ctx.Err())
		}
	}
	return nil
}

func buildRuntimeExclusively(ctx context.Context, cfg *config.Config, layout projectdomain.Layout) (*runtimeState, error) {
	fsSvc, err := workspacefs.ForWorkspaceAt(layout.ContentRoot, layout.StoreRoot)
	if err != nil {
		return nil, err
	}
	var rt *runtimeState
	err = fsSvc.WithWriteLock(ctx, func() error {
		var buildErr error
		rt, buildErr = buildRuntime(ctx, cfg, layout)
		return buildErr
	})
	return rt, err
}

func buildRuntime(_ context.Context, cfg *config.Config, layout projectdomain.Layout) (*runtimeState, error) {
	absWS, err := filepath.Abs(layout.ContentRoot)
	if err != nil {
		return nil, fmt.Errorf("resolve workspace path: %w", err)
	}
	canonicalWS, err := filepath.EvalSymlinks(absWS)
	if err != nil {
		return nil, fmt.Errorf("resolve canonical workspace path: %w", err)
	}
	if info, err := os.Stat(canonicalWS); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("workspace directory does not exist: %s", canonicalWS)
	}
	absWS = filepath.Clean(canonicalWS)

	state := book.NewState(absWS)
	if err := state.InitWorkspace(); err != nil {
		return nil, fmt.Errorf("initialize workspace: %w", err)
	}
	store, err := session.NewStore(layout.SessionsDir())
	if err != nil {
		return nil, fmt.Errorf("create session store: %w", err)
	}
	keepStore := false
	defer func() {
		if !keepStore {
			_ = store.Close()
		}
	}()
	runtimeCfg := *cfg
	runtimeCfg.Workspace, runtimeCfg.ProjectID, runtimeCfg.ProjectStoreDir = absWS, layout.ProjectID, layout.StoreRoot
	layered, err := config.LoadLayeredWithStartupConfigAt(runtimeCfg.DataDir(), absWS, layout.ConfigPath())
	if err != nil {
		return nil, fmt.Errorf("load project settings: %w", err)
	}
	appsettings.ApplyLayered(&runtimeCfg, layered)
	sess, err := activeUserSessionOrCreate(store, &runtimeCfg)
	if err != nil {
		return nil, fmt.Errorf("create conversation session: %w", err)
	}
	versionSvc := book.NewVersionService(absWS, layout.VersionRepositoryDir())
	if fsSvc, err := workspacefs.ForWorkspaceAt(absWS, layout.StoreRoot); err == nil {
		versionSvc.SetSnapshotGuard(fsSvc.WithReadLock)
	}
	keepStore = true
	return &runtimeState{
		projectID: layout.ProjectID, projectStoreRoot: layout.StoreRoot, workspace: absWS,
		bookState: state, bookService: book.NewService(absWS),
		interactive:  interactive.NewStoreWithNovaDir(absWS, runtimeCfg.DataDir()),
		sessionStore: store, session: sess, versionService: versionSvc,
	}, nil
}

func activeUserSessionOrCreate(store *session.Store, runtimeCfg *config.Config) (*session.Session, error) {
	if store == nil {
		return nil, ErrNoWorkspace
	}
	activeID, _ := store.ActiveID()
	activeID = strings.TrimSpace(activeID)
	if activeID == "" || agentconversation.IsReservedSessionID(activeID) {
		activeID = defaultUserSessionID
	} else if _, err := store.Get(activeID); err != nil {
		activeID = defaultUserSessionID
	}
	var sess *session.Session
	var err error
	if store.Exists(activeID) {
		if sess, err = store.Get(activeID); err == nil {
			_, err = agentconversation.EnsureSession(sess, runtimeCfg, config.AgentKindIDE)
		}
	} else {
		seed, seedErr := agentconversation.RecentSessionSeed(store, runtimeCfg, config.AgentKindIDE, activeID)
		if seedErr != nil {
			return nil, seedErr
		}
		sess, err = store.GetOrCreateWithRuntimeConfig(activeID, seed)
	}
	if err != nil {
		return nil, err
	}
	return sess, store.SetActiveID(sess.ID)
}

func (a *App) resolveProject(id string, requireAvailable bool) (projectdomain.Record, projectdomain.Layout, error) {
	if a == nil || a.projectRegistry == nil {
		return projectdomain.Record{}, projectdomain.Layout{}, fmt.Errorf("project registry is unavailable")
	}
	return a.projectRegistry.Resolve(id, requireAvailable)
}

func (a *App) resolveProjectByWorkspace(ws string) (projectdomain.Record, projectdomain.Layout, error) {
	if a == nil || a.projectRegistry == nil {
		return projectdomain.Record{}, projectdomain.Layout{}, fmt.Errorf("project registry is unavailable")
	}
	return a.projectRegistry.ResolveByPath(ws, true)
}
