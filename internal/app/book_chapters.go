package app

import (
	"context"
	"log/slog"

	projectbookapp "denova/internal/app/projectbook"
	appsettings "denova/internal/app/settings"
	"denova/internal/book"
	projectdomain "denova/internal/project"
	workspacechange "denova/internal/workspace/change"
	"denova/internal/workspace/filewatch"
)

// InsertBookChapter inserts a chapter or section at the requested position under
// the project's exclusive workspace lease. When existing items are renumbered, a
// rollback backup snapshot is created first.
func (a *App) InsertBookChapter(ctx context.Context, projectID string, opts book.ManuscriptInsertOptions, backupMessage string) (book.ManuscriptMutationResult, error) {
	operation, err := a.AcquireProjectOperation(ctx, projectID)
	if err != nil {
		return book.ManuscriptMutationResult{}, err
	}
	defer operation.Release()
	if operation.Layout().Type != projectdomain.TypeBook {
		return book.ManuscriptMutationResult{}, projectbookapp.ErrBookProjectRequired
	}
	resources, err := a.ProjectFiles().ProjectVersions(projectID)
	if err != nil {
		return book.ManuscriptMutationResult{}, err
	}
	changes, err := workspacechange.ForWorkspaceAt(resources.Workspace, resources.StateRoot)
	if err != nil {
		return book.ManuscriptMutationResult{}, err
	}
	if opts.ChapterFilenameFormat == "" {
		if layered, settingsErr := a.SettingsService().Snapshot(appsettings.Project(projectID)); settingsErr == nil {
			opts.ChapterFilenameFormat = layered.Effective.ChapterFilenameFormat
		}
	}

	var result book.ManuscriptMutationResult
	err = changes.WithExclusiveWorkspace(operation.Context(), func() error {
		plan, planErr := resources.Files.PlanInsertManuscriptItem(opts)
		if planErr != nil {
			return planErr
		}
		var backupID string
		if plan.NeedsBackup() {
			if preserveErr := resources.Files.PreserveEmptyManuscriptDirectories(plan.NodesBefore()); preserveErr != nil {
				return preserveErr
			}
			version, versionErr := resources.VersionService.Create(backupMessage, book.VersionSourceRollbackBackup, resources.Settings)
			if versionErr != nil {
				return versionErr
			}
			backupID = version.Version.ID
		}
		applied, applyErr := resources.Files.ApplyManuscriptPlan(plan)
		if applyErr != nil {
			return applyErr
		}
		applied.BackupID = backupID
		result = applied
		return nil
	})
	if err == nil {
		a.invalidateBookManuscript(projectID, resources.Workspace, len(result.Renames) > 0, result.CreatedPath)
		resources.VersionService.ScheduleAutoVersion(resources.Settings)
		slog.InfoContext(ctx, "Inserted book manuscript item", "project_id", projectID, "kind", opts.Kind, "position", opts.Position, "created_path", result.CreatedPath, "renamed", len(result.Renames))
	}
	return result, err
}

// DeleteBookChapter deletes a chapter, section, or volume under chapters/ and
// optionally renumbers remaining entries after creating a version backup.
func (a *App) DeleteBookChapter(ctx context.Context, projectID, relPath string, renumber bool, backupMessage string) (book.ManuscriptMutationResult, error) {
	operation, err := a.AcquireProjectOperation(ctx, projectID)
	if err != nil {
		return book.ManuscriptMutationResult{}, err
	}
	defer operation.Release()
	if operation.Layout().Type != projectdomain.TypeBook {
		return book.ManuscriptMutationResult{}, projectbookapp.ErrBookProjectRequired
	}
	resources, err := a.ProjectFiles().ProjectVersions(projectID)
	if err != nil {
		return book.ManuscriptMutationResult{}, err
	}
	changes, err := workspacechange.ForWorkspaceAt(resources.Workspace, resources.StateRoot)
	if err != nil {
		return book.ManuscriptMutationResult{}, err
	}

	var result book.ManuscriptMutationResult
	err = changes.WithExclusiveWorkspace(operation.Context(), func() error {
		plan, planErr := resources.Files.PlanDeleteManuscriptItem(relPath, renumber)
		if planErr != nil {
			return planErr
		}
		if preserveErr := resources.Files.PreserveEmptyManuscriptDirectories(plan.NodesBefore()); preserveErr != nil {
			return preserveErr
		}
		version, versionErr := resources.VersionService.Create(backupMessage, book.VersionSourceRollbackBackup, resources.Settings)
		if versionErr != nil {
			return versionErr
		}
		applied, applyErr := resources.Files.ApplyManuscriptPlan(plan)
		if applyErr != nil {
			return applyErr
		}
		applied.BackupID = version.Version.ID
		result = applied
		return nil
	})
	if err == nil {
		a.invalidateBookManuscript(projectID, resources.Workspace, true, result.DeletedPath)
		resources.VersionService.ScheduleAutoVersion(resources.Settings)
		slog.InfoContext(ctx, "Deleted book manuscript item", "project_id", projectID, "path", relPath, "renumber", renumber, "renamed", len(result.Renames))
	}
	return result, err
}

// BookChapterRenumber previews (revision == "") or applies (revision != "") a
// sequential renumbering of the project's manuscript under the exclusive workspace lease.
func (a *App) BookChapterRenumber(ctx context.Context, projectID string, mode book.ChapterNumberingMode, revision, backupMessage string) (book.ManuscriptRenumberPreview, string, error) {
	operation, err := a.AcquireProjectOperation(ctx, projectID)
	if err != nil {
		return book.ManuscriptRenumberPreview{}, "", err
	}
	defer operation.Release()
	if operation.Layout().Type != projectdomain.TypeBook {
		return book.ManuscriptRenumberPreview{}, "", projectbookapp.ErrBookProjectRequired
	}
	resources, err := a.ProjectFiles().ProjectVersions(projectID)
	if err != nil {
		return book.ManuscriptRenumberPreview{}, "", err
	}
	changes, err := workspacechange.ForWorkspaceAt(resources.Workspace, resources.StateRoot)
	if err != nil {
		return book.ManuscriptRenumberPreview{}, "", err
	}

	var preview book.ManuscriptRenumberPreview
	var backupID string
	action := func() error {
		var previewErr error
		preview, previewErr = resources.Files.PreviewRenumber(mode)
		if previewErr != nil || revision == "" {
			return previewErr
		}
		if revision != preview.Revision {
			return book.ErrRenumberConflict
		}
		if len(preview.Renames) == 0 {
			return nil
		}
		if preserveErr := resources.Files.PreserveEmptyManuscriptDirectories(preview.NodesBefore()); preserveErr != nil {
			return preserveErr
		}
		version, versionErr := resources.VersionService.Create(backupMessage, book.VersionSourceRollbackBackup, resources.Settings)
		if versionErr != nil {
			return versionErr
		}
		backupID = version.Version.ID
		_, applyErr := resources.Files.ApplyRenumber(preview)
		return applyErr
	}
	if revision == "" {
		err = changes.WithConsistentWorkspaceSnapshot(operation.Context(), action)
	} else {
		err = changes.WithExclusiveWorkspace(operation.Context(), action)
		if err == nil && len(preview.Renames) > 0 {
			a.invalidateBookManuscript(projectID, resources.Workspace, true, "chapters")
			resources.VersionService.ScheduleAutoVersion(resources.Settings)
			slog.InfoContext(ctx, "Renumbered book manuscript", "project_id", projectID, "mode", preview.Mode, "renamed", len(preview.Renames))
		}
	}
	return preview, backupID, err
}

func (a *App) invalidateBookManuscript(projectID, workspace string, resync bool, path string) {
	var paths []string
	if path != "" {
		paths = []string{path}
	}
	a.observeProjectFileChange(filewatch.Event{
		ProjectID: projectID,
		Workspace: workspace,
		Paths:     paths,
		Resync:    resync,
	})
}
