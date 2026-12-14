package app

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"

	"denova/config"
	"denova/internal/agents/session"
	projectfilesapp "denova/internal/app/projectfiles"
	appsettings "denova/internal/app/settings"
	"denova/internal/book"
)

// ProjectFileMutationVersioning binds Project file mutations to the shared
// Writing scheduler when available and otherwise supplies Project settings.
func (a *App) ProjectFileMutationVersioning(projectID, workspace, stateRoot string) projectfilesapp.MutationVersioning {
	fallback := projectfilesapp.MutationVersioning{Settings: book.DefaultVersionAutoSettings()}
	if a == nil {
		return fallback
	}
	a.mu.RLock()
	if a.cfg == nil || strings.TrimSpace(projectID) == "" {
		a.mu.RUnlock()
		return fallback
	}
	cfg := *a.cfg
	if a.versionService != nil && a.cfg.ProjectID == projectID && filepath.Clean(a.workspace) == filepath.Clean(workspace) {
		versioning := projectfilesapp.MutationVersioning{
			Service:  a.versionService,
			Settings: versionAutoSettingsForConfig(a.cfg),
		}
		a.mu.RUnlock()
		return versioning
	}
	a.mu.RUnlock()
	refreshed, err := appsettings.RefreshProject(cfg, workspace, stateRoot)
	if err != nil {
		slog.WarnContext(context.Background(), "[app/projectfiles] failed to load Project version settings; using runtime defaults",
			"project_id", projectID,
			"workspace", workspace,
			"error", err,
		)
		return fallback
	}
	cfg = refreshed
	return projectfilesapp.MutationVersioning{
		Settings: versionAutoSettingsForConfig(&cfg),
	}
}

func versionAutoSettingsForConfig(cfg *config.Config) book.VersionAutoSettings {
	settings := book.DefaultVersionAutoSettings()
	if cfg == nil {
		return settings
	}
	settings.TimedEnabled = cfg.VersionTimedEnabled
	settings.TimedIntervalMinutes = cfg.VersionTimedIntervalMinutes
	return settings
}

// ProjectVersionStatus returns version state for one stable Book Project.
func (a *App) ProjectVersionStatus(ctx context.Context, projectID string) (book.VersionStatus, error) {
	operation, err := a.AcquireProjectOperation(ctx, projectID)
	if err != nil {
		return book.VersionStatus{}, err
	}
	defer operation.Release()
	return a.ProjectFiles().VersionStatus(operation.Context(), operation.Layout().ProjectID)
}

func (a *App) ProjectSnapshots(ctx context.Context, projectID string, filter book.SnapshotFilter) ([]book.VersionEntry, error) {
	operation, err := a.AcquireProjectOperation(ctx, projectID)
	if err != nil {
		return nil, err
	}
	defer operation.Release()
	if err := operation.Context().Err(); err != nil {
		return nil, err
	}
	return a.ProjectFiles().ListSnapshots(operation.Layout().ProjectID, filter)
}

func (a *App) DismissProjectSnapshot(ctx context.Context, projectID, snapshotID string) (book.VersionEntry, error) {
	operation, err := a.AcquireProjectOperation(ctx, projectID)
	if err != nil {
		return book.VersionEntry{}, err
	}
	defer operation.Release()
	if err := operation.Context().Err(); err != nil {
		return book.VersionEntry{}, err
	}
	return a.ProjectFiles().DismissSnapshot(operation.Layout().ProjectID, snapshotID)
}

func (a *App) UndoProjectTurn(ctx context.Context, projectID, snapshotID string, paths []string) (book.VersionRestoreResult, error) {
	operation, err := a.AcquireProjectOperation(ctx, projectID)
	if err != nil {
		return book.VersionRestoreResult{}, err
	}
	defer operation.Release()
	result, err := a.ProjectFiles().UndoTurn(operation.Context(), operation.Layout().ProjectID, snapshotID, paths)
	if err != nil {
		return book.VersionRestoreResult{}, err
	}
	if len(result.RestoredPaths) > 0 {
		a.Automation().CheckTriggersAfterProjectMutation(
			operation.Context(), operation.Layout().ProjectID, "snapshot_undo", result.RestoredPaths,
		)
	}
	return result, nil
}

func (a *App) CreateProjectVersion(ctx context.Context, projectID, message string) (book.VersionCommandResult, error) {
	runtime, err := a.acquireProjectVersionCreateRuntime(ctx, projectID)
	if err != nil {
		return book.VersionCommandResult{}, err
	}
	defer runtime.Release()

	message, err = a.inferVersionMessageForResources(runtime.operation.Context(), message, book.VersionSourceManual, versionSummaryResources{
		workspace: runtime.resources.Workspace,
		cfg:       &runtime.cfg, bookService: runtime.resources.Files,
		versionService: runtime.resources.VersionService, sessionStore: runtime.sessionStore,
		settings: runtime.resources.Settings,
	})
	if err != nil {
		return book.VersionCommandResult{}, err
	}
	if err := runtime.operation.Context().Err(); err != nil {
		return book.VersionCommandResult{}, err
	}
	return a.ProjectFiles().CreateVersion(
		runtime.operation.Context(), runtime.resources.ProjectID, message, book.VersionSourceManual,
	)
}

func (a *App) ProjectVersionDiff(ctx context.Context, projectID, versionID string, options book.VersionDiffOptions) (book.VersionDiff, error) {
	operation, err := a.AcquireProjectOperation(ctx, projectID)
	if err != nil {
		return book.VersionDiff{}, err
	}
	defer operation.Release()
	return a.ProjectFiles().VersionDiff(operation.Context(), operation.Layout().ProjectID, versionID, options)
}

func (a *App) ProjectVersionRestorePlan(ctx context.Context, projectID, versionID string, paths []string) (book.VersionRestorePlan, error) {
	operation, err := a.AcquireProjectOperation(ctx, projectID)
	if err != nil {
		return book.VersionRestorePlan{}, err
	}
	defer operation.Release()
	return a.ProjectFiles().VersionRestorePlan(operation.Context(), operation.Layout().ProjectID, versionID, paths)
}

func (a *App) RestoreProjectVersion(ctx context.Context, projectID, versionID string, paths []string) (book.VersionRestoreResult, error) {
	operation, err := a.AcquireProjectOperation(ctx, projectID)
	if err != nil {
		return book.VersionRestoreResult{}, err
	}
	defer operation.Release()
	result, err := a.ProjectFiles().RestoreVersion(operation.Context(), operation.Layout().ProjectID, versionID, paths)
	if err != nil {
		return book.VersionRestoreResult{}, err
	}
	if len(result.RestoredPaths) > 0 {
		a.Automation().CheckTriggersAfterProjectMutation(
			operation.Context(), operation.Layout().ProjectID, "version_restore", result.RestoredPaths,
		)
	}
	return result, nil
}

type projectVersionCreateRuntime struct {
	operation        *ProjectOperation
	resources        projectfilesapp.VersionResources
	cfg              config.Config
	sessionStore     *session.Store
	ownsSessionStore bool
}

func (a *App) acquireProjectVersionCreateRuntime(ctx context.Context, projectID string) (*projectVersionCreateRuntime, error) {
	operation, err := a.AcquireProjectOperation(ctx, projectID)
	if err != nil {
		return nil, err
	}
	releaseWithError := func(err error) (*projectVersionCreateRuntime, error) {
		operation.Release()
		return nil, err
	}
	resources, err := a.ProjectFiles().ProjectVersions(operation.Layout().ProjectID)
	if err != nil {
		return releaseWithError(err)
	}

	a.mu.RLock()
	var runtimeConfig config.Config
	if a.cfg != nil {
		runtimeConfig = *a.cfg
	}
	var store *session.Store
	if a.cfg != nil && a.cfg.ProjectID == resources.ProjectID {
		store = a.sessionStore
	}
	a.mu.RUnlock()
	if runtimeConfig.DataDir() == "" {
		return releaseWithError(fmt.Errorf("application data directory is unavailable"))
	}
	runtimeConfig.Workspace = resources.Workspace
	runtimeConfig.ProjectID = resources.ProjectID
	runtimeConfig.ProjectStoreDir = resources.StateRoot
	runtimeConfig, err = appsettings.RefreshProject(runtimeConfig, resources.Workspace, resources.StateRoot)
	if err != nil {
		return releaseWithError(fmt.Errorf("load Project settings for version creation: %w", err))
	}
	runtime := &projectVersionCreateRuntime{
		operation: operation, resources: resources, cfg: runtimeConfig, sessionStore: store,
	}
	if runtime.sessionStore == nil {
		runtime.sessionStore, err = session.NewStore(operation.Layout().SessionsDir())
		if err != nil {
			return releaseWithError(fmt.Errorf("open Project Agent session store: %w", err))
		}
		runtime.ownsSessionStore = true
	}
	return runtime, nil
}

func (runtime *projectVersionCreateRuntime) Release() {
	if runtime == nil {
		return
	}
	if runtime.ownsSessionStore && runtime.sessionStore != nil {
		_ = runtime.sessionStore.Close()
	}
	if runtime.operation != nil {
		runtime.operation.Release()
	}
}
