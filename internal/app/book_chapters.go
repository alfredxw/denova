package app

import (
	"context"
	"errors"
	"log/slog"

	projectbookapp "denova/internal/app/projectbook"
	projectfilesapp "denova/internal/app/projectfiles"
	appsettings "denova/internal/app/settings"
	"denova/internal/book"
	projectdomain "denova/internal/project"
	"denova/internal/workspace/filewatch"
	workspacefs "denova/internal/workspace/fs"
)

func (a *App) withBookManuscriptLock(
	ctx context.Context,
	projectID string,
	write bool,
	nonBookErr error,
	action func(projectfilesapp.VersionResources) error,
) (projectfilesapp.VersionResources, error) {
	operation, err := a.AcquireProjectOperation(ctx, projectID)
	if err != nil {
		return projectfilesapp.VersionResources{}, err
	}
	defer operation.Release()
	if operation.Layout().Type != projectdomain.TypeBook {
		return projectfilesapp.VersionResources{}, nonBookErr
	}
	resources, err := a.ProjectFiles().ProjectVersions(projectID)
	if err != nil {
		return projectfilesapp.VersionResources{}, err
	}
	fsSvc, err := workspacefs.ForWorkspaceAt(resources.Workspace, resources.StateRoot)
	if err != nil {
		return projectfilesapp.VersionResources{}, err
	}
	lockFn := fsSvc.WithReadLock
	if write {
		lockFn = fsSvc.WithWriteLock
	}
	return resources, lockFn(operation.Context(), func() error { return action(resources) })
}

func createManuscriptBackup(resources projectfilesapp.VersionResources, nodesBefore []book.ManuscriptNode, backupMessage string) (string, error) {
	if err := resources.Files.PreserveEmptyManuscriptDirectories(nodesBefore); err != nil {
		return "", err
	}
	version, err := resources.VersionService.Create(backupMessage, book.VersionSourceRollbackBackup, resources.Settings)
	if err != nil {
		return "", err
	}
	return version.Version.ID, nil
}

// InsertBookChapter inserts a chapter or section at the requested position under
// the project's exclusive workspace lease.
func (a *App) InsertBookChapter(ctx context.Context, projectID string, opts book.ManuscriptInsertOptions, backupMessage string) (book.ManuscriptMutationResult, error) {
	if opts.ChapterFilenameFormat == "" {
		if layered, err := a.SettingsService().Snapshot(appsettings.Project(projectID)); err == nil {
			opts.ChapterFilenameFormat = layered.Effective.ChapterFilenameFormat
		}
	}
	var result book.ManuscriptMutationResult
	resources, err := a.withBookManuscriptLock(ctx, projectID, true, projectbookapp.ErrBookProjectRequired, func(resources projectfilesapp.VersionResources) error {
		plan, err := resources.Files.PlanInsertManuscriptItem(opts)
		if err != nil {
			return err
		}
		var backupID string
		if plan.NeedsBackup() {
			if backupID, err = createManuscriptBackup(resources, plan.NodesBefore(), backupMessage); err != nil {
				return err
			}
		}
		applied, err := resources.Files.ApplyManuscriptPlan(plan)
		if err != nil {
			return err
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
	var result book.ManuscriptMutationResult
	resources, err := a.withBookManuscriptLock(ctx, projectID, true, projectbookapp.ErrBookProjectRequired, func(resources projectfilesapp.VersionResources) error {
		plan, err := resources.Files.PlanDeleteManuscriptItem(relPath, renumber)
		if err != nil {
			return err
		}
		backupID, err := createManuscriptBackup(resources, plan.NodesBefore(), backupMessage)
		if err != nil {
			return err
		}
		applied, err := resources.Files.ApplyManuscriptPlan(plan)
		if err != nil {
			return err
		}
		applied.BackupID = backupID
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
	var (
		preview  book.ManuscriptRenumberPreview
		backupID string
	)
	resources, err := a.withBookManuscriptLock(ctx, projectID, revision != "", projectbookapp.ErrBookProjectRequired, func(resources projectfilesapp.VersionResources) error {
		var err error
		if preview, err = resources.Files.PreviewRenumber(mode); err != nil || revision == "" {
			return err
		}
		if revision != preview.Revision {
			return book.ErrRenumberConflict
		}
		if len(preview.Renames) == 0 {
			return nil
		}
		if backupID, err = createManuscriptBackup(resources, preview.NodesBefore(), backupMessage); err != nil {
			return err
		}
		_, err = resources.Files.ApplyRenumber(preview)
		return err
	})
	if err == nil && revision != "" && len(preview.Renames) > 0 {
		a.invalidateBookManuscript(projectID, resources.Workspace, true, "chapters")
		resources.VersionService.ScheduleAutoVersion(resources.Settings)
		slog.InfoContext(ctx, "Renumbered book manuscript", "project_id", projectID, "mode", preview.Mode, "renamed", len(preview.Renames))
	}
	return preview, backupID, err
}

// BookStructure resolves by stable Project ID, never by the foreground book.
func (a *App) BookStructure(ctx context.Context, projectID string, target book.ChapterStructure, revision string, titles book.StructureTitles, backupMessage string) (book.StructurePreview, error) {
	var preview book.StructurePreview
	resources, err := a.withBookManuscriptLock(ctx, projectID, revision != "", errors.New("book project required"), func(resources projectfilesapp.VersionResources) error {
		var err error
		if preview, err = resources.Files.PreviewStructure(target, titles); err != nil || revision == "" {
			return err
		}
		if revision != preview.Revision {
			return book.ErrStructureConflict
		}
		if target == preview.From {
			return nil
		}
		if _, err := createManuscriptBackup(resources, preview.Before, backupMessage); err != nil {
			return err
		}
		return resources.Files.ApplyStructure(preview)
	})
	if err == nil && revision != "" {
		a.ProjectBook().InvalidateSummary(projectID, nil, true)
		resources.VersionService.ScheduleAutoVersion(resources.Settings)
		slog.InfoContext(ctx, "Changed book chapter structure", "project_id", projectID, "from", preview.From, "to", target)
	}
	return preview, err
}

func (a *App) invalidateBookManuscript(projectID, workspace string, resync bool, path string) {
	var paths []string
	if path != "" {
		paths = []string{path}
	}
	a.observeProjectFileChange(filewatch.Event{ProjectID: projectID, Workspace: workspace, Paths: paths, Resync: resync})
}
