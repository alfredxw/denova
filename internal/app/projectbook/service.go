// Package projectbook owns Book-specific resources addressed by stable Project ID.
// Operations resolve the current content directory for every request and never
// activate or otherwise mutate the foreground Writing workspace.
package projectbook

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"denova/internal/book"
	projectdomain "denova/internal/project"
	workspacefs "denova/internal/workspace/fs"
)

var ErrBookProjectRequired = errors.New("project is not a Book")

// Snapshot is the shared read model used by Writing and embedded project pages.
type Snapshot struct {
	ProjectID string                `json:"project_id"`
	Workspace string                `json:"workspace"`
	Tree      []*book.FileNode      `json:"tree"`
	Summary   book.WorkspaceSummary `json:"summary"`
}

// Service keeps all Book-only resource resolution behind one Project-ID seam.
// File content and assets remain in projectfiles because those also support
// General projects.
type Service struct {
	registry *projectdomain.Registry
	mu       sync.Mutex
	files    map[string]cachedBookFiles
	sequence uint64
}

func NewService(registry *projectdomain.Registry) *Service {
	return &Service{registry: registry, files: make(map[string]cachedBookFiles)}
}

func (service *Service) Snapshot(ctx context.Context, projectID string) (Snapshot, error) {
	runtime, err := service.resolve(projectID)
	if err != nil {
		return Snapshot{}, err
	}
	var tree []*book.FileNode
	var summary book.WorkspaceSummary
	err = runtime.fs.WithReadLock(ctx, func() error {
		var err error
		tree, err = runtime.files.Tree()
		if err != nil {
			return err
		}
		summary, err = runtime.files.Summary()
		return err
	})
	if err != nil {
		return Snapshot{}, err
	}
	return Snapshot{
		ProjectID: runtime.record.ID,
		Workspace: runtime.layout.ContentRoot,
		Tree:      tree,
		Summary:   summary,
	}, nil
}

func (service *Service) Tree(ctx context.Context, projectID string) (string, []*book.FileNode, error) {
	runtime, err := service.resolve(projectID)
	if err != nil {
		return "", nil, err
	}
	var tree []*book.FileNode
	err = runtime.fs.WithReadLock(ctx, func() error {
		var err error
		tree, err = runtime.files.Tree()
		return err
	})
	return runtime.layout.ContentRoot, tree, err
}

func (service *Service) Summary(ctx context.Context, projectID string) (string, book.WorkspaceSummary, error) {
	runtime, err := service.resolve(projectID)
	if err != nil {
		return "", book.WorkspaceSummary{}, err
	}
	var summary book.WorkspaceSummary
	err = runtime.fs.WithReadLock(ctx, func() error {
		var err error
		summary, err = runtime.files.Summary()
		return err
	})
	return runtime.layout.ContentRoot, summary, err
}

func (service *Service) SetChapterConfirmed(ctx context.Context, projectID, path string, confirmed bool) error {
	_, err := service.SetChaptersConfirmed(ctx, projectID, []string{path}, confirmed)
	return err
}

func (service *Service) SetChaptersConfirmed(ctx context.Context, projectID string, paths []string, confirmed bool) ([]string, error) {
	runtime, err := service.resolve(projectID)
	if err != nil {
		return nil, err
	}
	var normalized []string
	err = runtime.fs.WithWriteLock(ctx, func() error {
		var writeErr error
		normalized, writeErr = runtime.files.SetChaptersConfirmed(paths, confirmed)
		return writeErr
	})
	return normalized, err
}

type runtime struct {
	fs     *workspacefs.Service
	record projectdomain.Record
	layout projectdomain.Layout
	files  *book.Service
}

func (service *Service) resolve(projectID string) (runtime, error) {
	if service == nil || service.registry == nil {
		return runtime{}, fmt.Errorf("project registry is unavailable")
	}
	projectID = strings.TrimSpace(projectID)
	if projectID == "" {
		return runtime{}, fmt.Errorf("project ID is required")
	}
	record, layout, err := service.registry.Resolve(projectID, true)
	if err != nil {
		return runtime{}, err
	}
	if record.Type != projectdomain.TypeBook {
		return runtime{}, fmt.Errorf("%w: project_id=%s", ErrBookProjectRequired, record.ID)
	}
	fsSvc, err := workspacefs.ForWorkspaceAt(layout.ContentRoot, layout.StoreRoot)
	if err != nil {
		return runtime{}, err
	}
	return runtime{record: record, layout: layout, files: service.bookFiles(record.ID, layout.ContentRoot), fs: fsSvc}, nil
}

const bookFilesCacheLimit = 8

type cachedBookFiles struct {
	workspace string
	files     *book.Service
	used      uint64
}

func (service *Service) bookFiles(projectID, workspace string) *book.Service {
	service.mu.Lock()
	defer service.mu.Unlock()
	service.sequence++
	if cached, exists := service.files[projectID]; exists && cached.workspace == workspace {
		cached.used = service.sequence
		service.files[projectID] = cached
		return cached.files
	}
	files := book.NewService(workspace)
	service.files[projectID] = cachedBookFiles{workspace: workspace, files: files, used: service.sequence}
	if len(service.files) <= bookFilesCacheLimit {
		return files
	}
	oldestID := ""
	oldestUse := service.sequence
	for id, candidate := range service.files {
		if id != projectID && candidate.used <= oldestUse {
			oldestID, oldestUse = id, candidate.used
		}
	}
	delete(service.files, oldestID)
	return files
}

// InvalidateSummary forwards an ephemeral filesystem invalidation to an
// already-open Book projection. Cold projects need no work: their first read
// builds from canonical files.
func (service *Service) InvalidateSummary(projectID string, paths []string, resync bool) {
	if service == nil {
		return
	}
	service.mu.Lock()
	cached, exists := service.files[strings.TrimSpace(projectID)]
	service.mu.Unlock()
	if exists {
		cached.files.InvalidateSummary(paths, resync)
	}
}
