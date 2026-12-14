package projectfiles

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	"denova/internal/book"
	projectdomain "denova/internal/project"
	workspacefs "denova/internal/workspace/fs"
)

var ErrVersionsUnsupported = errors.New("project does not support versions")

// VersionResources is the shared versioning projection for one stable Project.
type VersionResources struct {
	ProjectID      string
	Workspace      string
	StateRoot      string
	Files          *book.Service
	VersionService *book.VersionService
	Settings       book.VersionAutoSettings
}

func (s *Service) ProjectVersions(projectID string) (VersionResources, error) {
	if s == nil {
		return VersionResources{}, fmt.Errorf("project-file service is unavailable")
	}
	rt, err := s.resolve(strings.TrimSpace(projectID))
	if err != nil {
		return VersionResources{}, err
	}
	if !supportsVersions(rt.record.Type) {
		return VersionResources{}, ErrVersionsUnsupported
	}
	versioning := s.mutationVersioning(rt)
	if versioning.Service == nil {
		return VersionResources{}, fmt.Errorf("Project version service is unavailable")
	}
	return VersionResources{
		ProjectID: rt.record.ID, Workspace: rt.layout.ContentRoot, StateRoot: rt.layout.StoreRoot,
		Files: rt.files, VersionService: versioning.Service, Settings: versioning.Settings,
	}, nil
}

func withVersionLock[T any](s *Service, ctx context.Context, projectID string, write bool, fn func(VersionResources) (T, error)) (T, error) {
	var zero T
	res, err := s.ProjectVersions(projectID)
	if err != nil {
		return zero, err
	}
	fsSvc, err := workspacefs.ForWorkspaceAt(res.Workspace, res.StateRoot)
	if err != nil {
		return zero, err
	}
	var out T
	lock := fsSvc.WithReadLock
	if write {
		lock = fsSvc.WithWriteLock
	}
	err = lock(ctx, func() error {
		var callErr error
		out, callErr = fn(res)
		return callErr
	})
	if err == nil && write {
		res.VersionService.ScheduleAutoVersion(res.Settings)
	}
	return out, err
}

func (s *Service) VersionStatus(ctx context.Context, projectID string) (book.VersionStatus, error) {
	return withVersionLock(s, ctx, projectID, false, func(r VersionResources) (book.VersionStatus, error) {
		return r.VersionService.Status(ctx, r.Settings)
	})
}

func (s *Service) ListSnapshots(projectID string, filter book.SnapshotFilter) ([]book.VersionEntry, error) {
	r, err := s.ProjectVersions(projectID)
	if err != nil {
		return nil, err
	}
	return r.VersionService.ListSnapshots(filter)
}

func (s *Service) DismissSnapshot(projectID, id string) (book.VersionEntry, error) {
	r, err := s.ProjectVersions(projectID)
	if err != nil {
		return book.VersionEntry{}, err
	}
	return r.VersionService.DismissSnapshot(id)
}

func (s *Service) UndoTurn(ctx context.Context, projectID, id string, paths []string) (book.VersionRestoreResult, error) {
	return withVersionLock(s, ctx, projectID, true, func(r VersionResources) (book.VersionRestoreResult, error) {
		return r.VersionService.UndoTurn(id, paths, r.Settings)
	})
}

func (s *Service) VersionHistory(projectID string, limit int) ([]book.VersionEntry, error) {
	r, err := s.ProjectVersions(projectID)
	if err != nil {
		return nil, err
	}
	return r.VersionService.History(limit)
}

func (s *Service) CreateVersion(ctx context.Context, projectID, message, source string) (book.VersionCommandResult, error) {
	return withVersionLock(s, ctx, projectID, false, func(r VersionResources) (book.VersionCommandResult, error) {
		return r.VersionService.Create(message, source, r.Settings)
	})
}

func (s *Service) VersionDiff(ctx context.Context, projectID, versionID string, options book.VersionDiffOptions) (book.VersionDiff, error) {
	return withVersionLock(s, ctx, projectID, false, func(r VersionResources) (book.VersionDiff, error) {
		return r.VersionService.Diff(versionID, options)
	})
}

func (s *Service) VersionRestorePlan(ctx context.Context, projectID, versionID string, paths []string) (book.VersionRestorePlan, error) {
	return withVersionLock(s, ctx, projectID, false, func(r VersionResources) (book.VersionRestorePlan, error) {
		return r.VersionService.RestorePlan(versionID, paths, r.Settings)
	})
}

func (s *Service) RestoreVersion(ctx context.Context, projectID, versionID string, paths []string) (book.VersionRestoreResult, error) {
	return withVersionLock(s, ctx, projectID, true, func(r VersionResources) (book.VersionRestoreResult, error) {
		return r.VersionService.RestoreWithPaths(versionID, paths, r.Settings)
	})
}

func (s *Service) ScheduleAutoVersion(projectID string) error {
	if s == nil {
		return fmt.Errorf("project-file service is unavailable")
	}
	rt, err := s.resolve(strings.TrimSpace(projectID))
	if err != nil {
		return err
	}
	s.scheduleAutoVersion(rt)
	return nil
}

func (s *Service) scheduleAutoVersion(rt projectRuntime) {
	if v := s.mutationVersioning(rt); v.Service != nil {
		v.Service.ScheduleAutoVersion(v.Settings)
	}
}

func (s *Service) Close() {
	if s != nil {
		s.versions.close()
	}
}

func (s *Service) CloseProject(projectID string) {
	if s != nil {
		s.versions.closeProject(projectID)
	}
}

func supportsVersions(projectType projectdomain.Type) bool {
	return projectType == projectdomain.TypeBook || projectType == projectdomain.TypeAgents || projectType == projectdomain.TypeGeneral
}

func (s *Service) mutationVersioning(rt projectRuntime) MutationVersioning {
	if !supportsVersions(rt.record.Type) {
		return MutationVersioning{}
	}
	settings := book.DefaultVersionAutoSettings()
	if s.versioningProvider != nil {
		host := s.versioningProvider.ProjectFileMutationVersioning(rt.record.ID, rt.layout.ContentRoot, rt.layout.StoreRoot)
		settings = host.Settings
		if host.Service != nil {
			return host
		}
	}
	return MutationVersioning{
		Service:  s.versions.resolve(rt.record.ID, rt.layout.ContentRoot, rt.layout.VersionRepositoryDir()),
		Settings: settings,
	}
}

type bookVersioningCache struct {
	mu      sync.Mutex
	closed  bool
	entries map[string]cachedBookVersioning
}

type cachedBookVersioning struct {
	workspace  string
	repository string
	service    *book.VersionService
}

func (c *bookVersioningCache) resolve(projectID, workspace, repository string) *book.VersionService {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	if c.entries == nil {
		c.entries = make(map[string]cachedBookVersioning)
	}
	cached := c.entries[projectID]
	if cached.service == nil || filepath.Clean(cached.workspace) != filepath.Clean(workspace) || filepath.Clean(cached.repository) != filepath.Clean(repository) {
		if cached.service != nil {
			cached.service.Close()
		}
		vs := book.NewVersionService(workspace, repository)
		if fsSvc, err := workspacefs.ForWorkspaceAt(workspace, filepath.Dir(filepath.Dir(repository))); err == nil {
			vs.SetSnapshotGuard(fsSvc.WithReadLock)
		}
		cached = cachedBookVersioning{workspace: workspace, repository: repository, service: vs}
		c.entries[projectID] = cached
	}
	return cached.service
}

func (c *bookVersioningCache) closeProject(projectID string) {
	c.mu.Lock()
	cached := c.entries[projectID]
	delete(c.entries, projectID)
	c.mu.Unlock()
	if cached.service != nil {
		cached.service.Close()
	}
}

func (c *bookVersioningCache) close() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	entries := c.entries
	c.entries = nil
	c.mu.Unlock()
	for _, cached := range entries {
		if cached.service != nil {
			cached.service.Close()
		}
	}
}
