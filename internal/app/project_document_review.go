package app

import (
	"context"
	"errors"

	reviewapp "denova/internal/app/review"
	"denova/internal/book"
	"denova/internal/workspace/comments"
)

// WithProjectComments binds unified review comment operations and target
// snapshot resolution to one captured Project operation lease.
func (a *App) WithProjectComments(
	ctx context.Context,
	projectID string,
	action func(*comments.Service, comments.SnapshotResolver) error,
) (string, error) {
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
	resolver := reviewapp.NewTargetResolver(layout.ContentRoot, layout.StoreRoot, book.NewService(layout.ContentRoot), versionService)
	if err := action(store, resolver); err != nil {
		return "", err
	}
	return layout.ContentRoot, nil
}
