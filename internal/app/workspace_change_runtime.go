package app

import (
	"context"
	"errors"
	"strings"

	projectdomain "denova/internal/project"
	workspacefs "denova/internal/workspace/fs"
)

// ErrWorkspaceChanged means a mutation was submitted for a workspace that is
// no longer active. Callers must not silently redirect it to the new workspace.
var ErrWorkspaceChanged = errors.New("workspace changed during request")

// ReadWorkspaceFileWithRevision returns content, revision, and workspace from
// one runtime lease so a concurrent workspace switch cannot mix identities.
func (a *App) ReadWorkspaceFileWithRevision(path string) (content, revision, workspace string, err error) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.workspace == "" || a.bookService == nil {
		return "", "", "", ErrNoWorkspace
	}
	content, revision, err = a.bookService.ReadFileWithRevision(path)
	if err != nil {
		return "", "", "", err
	}
	return content, revision, a.workspace, nil
}

// WorkspaceFSService returns the shared workspacefs.Service for the active workspace.
func (a *App) WorkspaceFSService() (*workspacefs.Service, error) {
	a.mu.RLock()
	workspace := a.workspace
	stateRoot := ""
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

// WithProjectFSMutation executes a workspace mutation and its post-mutation
// hooks under one Project operation lease.
func (a *App) WithProjectFSMutation(
	ctx context.Context,
	projectID string,
	action func(*workspacefs.Service) (WorkspaceMutationHooks, error),
) (projectdomain.Layout, error) {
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
		a.Automation().CheckTriggersAfterProjectMutation(
			operation.Context(), layout.ProjectID, hooks.AutomationSource, hooks.Paths,
		)
	}
	return layout, nil
}
