package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"denova/config"
	agentconversation "denova/internal/agents/conversation"
	"denova/internal/agents/session"
	appsettings "denova/internal/app/settings"
	"denova/internal/book"
	"denova/internal/interactive"
	projectdomain "denova/internal/project"
	workspacefs "denova/internal/workspace/fs"
)

type ProjectType = projectdomain.Type
type ProjectLayout = projectdomain.Layout

const ProjectTypeBook = projectdomain.TypeBook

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

// buildRuntimeExclusively initializes a runtime while holding the same
// per-workspace mutation boundary used by editors and agents. This matters for
// inactive automation targets too: selecting that workspace cannot rebuild
// session/story projections concurrently with a background write.
func buildRuntimeExclusively(ctx context.Context, cfg *config.Config, layout ProjectLayout) (*runtimeState, error) {
	workspace := layout.ContentRoot
	fsSvc, err := workspacefs.ForWorkspaceAt(workspace, layout.StoreRoot)
	if err != nil {
		return nil, err
	}
	var runtime *runtimeState
	err = fsSvc.WithWriteLock(ctx, func() error {
		var buildErr error
		runtime, buildErr = buildRuntime(ctx, cfg, layout)
		return buildErr
	})
	return runtime, err
}

func buildRuntime(ctx context.Context, cfg *config.Config, layout ProjectLayout) (*runtimeState, error) {
	workspace := layout.ContentRoot
	absWorkspace, err := filepath.Abs(workspace)
	if err != nil {
		return nil, fmt.Errorf("resolve workspace path: %w", err)
	}
	canonicalWorkspace, err := filepath.EvalSymlinks(absWorkspace)
	if err != nil {
		return nil, fmt.Errorf("resolve canonical workspace path: %w", err)
	}
	info, err := os.Stat(canonicalWorkspace)
	if err != nil || !info.IsDir() {
		return nil, fmt.Errorf("workspace directory does not exist: %s", canonicalWorkspace)
	}
	absWorkspace = filepath.Clean(canonicalWorkspace)

	state := book.NewState(absWorkspace)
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
	runtimeCfg.Workspace = absWorkspace
	runtimeCfg.ProjectID = layout.ProjectID
	runtimeCfg.ProjectStoreDir = layout.StoreRoot
	if layered, loadErr := config.LoadLayeredWithStartupConfigAt(runtimeCfg.DataDir(), absWorkspace, layout.ConfigPath()); loadErr == nil {
		appsettings.ApplyLayered(&runtimeCfg, layered)
	} else {
		return nil, fmt.Errorf("load project settings: %w", loadErr)
	}
	sess, err := activeUserSessionOrCreate(store, &runtimeCfg)
	if err != nil {
		return nil, fmt.Errorf("create conversation session: %w", err)
	}
	interactiveStore := interactive.NewStoreWithNovaDir(absWorkspace, runtimeCfg.DataDir())
	versionSvc := book.NewVersionService(absWorkspace, layout.VersionRepositoryDir())
	if fsSvc, fsErr := workspacefs.ForWorkspaceAt(absWorkspace, layout.StoreRoot); fsErr == nil {
		versionSvc.SetSnapshotGuard(fsSvc.WithReadLock)
	}
	runtime := &runtimeState{
		projectID:        layout.ProjectID,
		projectStoreRoot: layout.StoreRoot,
		workspace:        absWorkspace,
		bookState:        state,
		bookService:      book.NewService(absWorkspace),
		interactive:      interactiveStore,
		sessionStore:     store,
		session:          sess,
		versionService:   versionSvc,
	}
	keepStore = true
	return runtime, nil
}

const defaultUserSessionID = "default"

func activeUserSessionOrCreate(store *session.Store, runtimeCfg *config.Config) (*session.Session, error) {
	if store == nil {
		return nil, ErrNoWorkspace
	}
	activeID, _ := store.ActiveID()
	activeID = strings.TrimSpace(activeID)
	if activeID == "" || isAgentSessionID(activeID) {
		activeID = defaultUserSessionID
	} else if _, err := store.Get(activeID); err != nil {
		activeID = defaultUserSessionID
	}
	var sess *session.Session
	var err error
	if store.Exists(activeID) {
		sess, err = store.Get(activeID)
		if err == nil {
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
	if err := store.SetActiveID(sess.ID); err != nil {
		return nil, err
	}
	return sess, nil
}

func isAgentSessionID(id string) bool {
	return agentconversation.IsReservedSessionID(id)
}

func (a *App) resolveProject(id string, requireAvailable bool) (projectdomain.Record, projectdomain.Layout, error) {
	if a == nil || a.projectRegistry == nil {
		return projectdomain.Record{}, projectdomain.Layout{}, fmt.Errorf("project registry is unavailable")
	}
	return a.projectRegistry.Resolve(id, requireAvailable)
}

func (a *App) resolveProjectByWorkspace(workspace string) (projectdomain.Record, projectdomain.Layout, error) {
	if a == nil || a.projectRegistry == nil {
		return projectdomain.Record{}, projectdomain.Layout{}, fmt.Errorf("project registry is unavailable")
	}
	return a.projectRegistry.ResolveByPath(workspace, true)
}

func (a *App) projectLayoutForWorkspace(workspace string) (projectdomain.Layout, error) {
	_, layout, err := a.resolveProjectByWorkspace(workspace)
	return layout, err
}
