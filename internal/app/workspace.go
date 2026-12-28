package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"denova/config"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/session"
	"denova/internal/analytics"
	projectbookapp "denova/internal/app/projectbook"
	projectfilesapp "denova/internal/app/projectfiles"
	reviewapp "denova/internal/app/review"
	appsettings "denova/internal/app/settings"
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

// ErrWorkspaceChanged means a mutation was submitted for a workspace that is no longer active.
var ErrWorkspaceChanged = errors.New("workspace changed during request")

func (a *App) drainWorkspaceTransition(ctx context.Context, targets ...string) (string, func(), error) {
	tasks, scopes, current, err := a.beginWorkspaceTransitionTo(targets...)
	if err != nil {
		return "", nil, err
	}
	fail := func(err error) (string, func(), error) {
		a.restoreWorkspaceGenerationAfterFailedTransition(current, targets...)
		a.endWorkspaceTransition()
		return "", nil, err
	}
	if err := abortAndWaitTasks(ctx, tasks, current); err != nil {
		return fail(errors.Join(err, waitLifecycleScopes(context.Background(), scopes)))
	}
	if err := waitLifecycleScopes(context.Background(), scopes); err != nil {
		return fail(err)
	}
	if err := a.closeWorkspaceRuntimeBindings(context.Background(), append([]string{current}, targets...)...); err != nil {
		return fail(err)
	}
	return current, a.endWorkspaceTransition, nil
}

func closeDetachedStores(ctx context.Context, label, ws string, intStore *interactive.Store, sessStore *session.Store) {
	if intStore != nil {
		if err := intStore.Close(); err != nil {
			slog.ErrorContext(ctx, fmt.Sprintf("[app] flush %s interactive journals failed workspace=%s err=%v", label, ws, err))
		}
	}
	if sessStore != nil {
		if err := sessStore.Close(); err != nil {
			slog.ErrorContext(ctx, fmt.Sprintf("[app] flush %s session journals failed workspace=%s err=%v", label, ws, err))
		}
	}
}

// SwitchWorkspace switches the foreground workspace and rebuilds its runtime state.
func (a *App) SwitchWorkspace(ctx context.Context, path string) (string, error) {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("路径无效: %w", err)
	}
	if info, err := os.Stat(absPath); err != nil || !info.IsDir() {
		return "", fmt.Errorf("目录不存在: %s", absPath)
	}
	current, endTransition, err := a.drainWorkspaceTransition(ctx, absPath)
	if err != nil {
		return "", err
	}
	defer endTransition()
	restore := func(err error) (string, error) {
		a.restoreWorkspaceGenerationAfterFailedTransition(current, absPath)
		return "", err
	}
	rt, err := a.buildBookRuntime(ctx, a.cfg, absPath)
	if err != nil {
		return restore(err)
	}
	a.mu.Lock()
	if err := a.replaceWorkspaceScopeLocked(rt.workspace); err != nil {
		a.mu.Unlock()
		return restore(err)
	}
	if oldKey := lifecycleWorkspaceKey(current); oldKey != "" && oldKey != lifecycleWorkspaceKey(rt.workspace) {
		delete(a.workspaceScopes, oldKey)
	}
	prevInt, prevSess := a.interactive, a.sessionStore
	a.applyRuntime(rt)
	a.cfg.Workspace = rt.workspace
	a.mu.Unlock()
	if prevInt == rt.interactive {
		prevInt = nil
	}
	if prevSess == rt.sessionStore {
		prevSess = nil
	}
	closeDetachedStores(ctx, "previous", current, prevInt, prevSess)
	_, _ = a.projectRegistry.TouchBook(rt.workspace)
	return rt.workspace, nil
}

// RemoveBook removes a book record without deleting its directory on disk.
func (a *App) RemoveBook(path string) (string, error) {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("路径无效: %w", err)
	}
	wasCurrent := a.Workspace() == absPath
	rec, found, err := a.projectRegistry.FindByPath(absPath, false)
	if err != nil {
		return "", err
	}
	result := a.Workspace()
	if found && rec.Type == projectdomain.TypeBook {
		if wasCurrent {
			if result, err = a.activateFallbackWorkspaceExcluding(context.Background(), rec.ID); err != nil {
				return "", err
			}
		}
		if _, err := a.ArchiveProject(context.Background(), rec.ID); err != nil {
			return "", err
		}
	}
	return result, nil
}

func (a *App) activateFallbackWorkspaceExcluding(ctx context.Context, excludedID string) (string, error) {
	records, err := a.projectRegistry.Books()
	if err != nil {
		return "", err
	}
	for _, rec := range records {
		if rec.WorkspacePath == "" || rec.ID == excludedID {
			continue
		}
		if ws, err := a.SwitchWorkspace(ctx, rec.WorkspacePath); err == nil {
			return ws, nil
		} else {
			slog.ErrorContext(ctx, fmt.Sprintf("[app/workspace] switch to fallback Book failed path=%s err=%v", rec.WorkspacePath, err))
		}
	}
	current, endTransition, err := a.drainWorkspaceTransition(ctx)
	if err != nil {
		return "", err
	}
	defer endTransition()
	a.mu.Lock()
	prevInt, prevSess := a.interactive, a.sessionStore
	delete(a.workspaceScopes, lifecycleWorkspaceKey(current))
	a.clearRuntime()
	a.mu.Unlock()
	closeDetachedStores(ctx, "cleared", current, prevInt, prevSess)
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
	structure = cmp.Or(structure, book.StructureChapters)
	if !structure.Valid() {
		return BookCreationResult{}, book.ErrInvalidStructure
	}
	novaDir := a.dataDir()
	absParent, err := projectdomain.BookCreationParent(parentDir, novaDir)
	if err != nil {
		return BookCreationResult{}, fmt.Errorf("路径无效: %w", err)
	}
	dirName, err := portablepath.NormalizeComponent(title)
	if err != nil {
		return BookCreationResult{}, fmt.Errorf("书名不能作为跨平台目录名: %w", err)
	}
	if err := portablepath.CheckNoCollision(absParent, dirName); err != nil {
		return BookCreationResult{}, fmt.Errorf("书籍目录名在其他平台会发生冲突: %w", err)
	}
	title, dir := dirName, filepath.Join(absParent, dirName)
	if _, err := os.Stat(dir); err == nil {
		return BookCreationResult{}, fmt.Errorf("目录已存在: %s", dir)
	}
	if novaDir != "" {
		if absNovaDir, err := filepath.Abs(novaDir); err == nil && absParent == filepath.Join(absNovaDir, projectdomain.ContentDirectoryName) {
			legacyDir := filepath.Join(absNovaDir, title)
			if legacyType, err := projectdomain.DetectType(legacyDir); legacyDir != dir && err == nil && legacyType == projectdomain.TypeBook {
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
	proj, err := a.projectRegistry.EnsureBook(dir)
	if err != nil {
		return BookCreationResult{}, fmt.Errorf("注册书籍 Project 失败: %w", err)
	}
	layout, err := a.projectRegistry.EnsureStore(proj)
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
	ws, err := a.SwitchWorkspace(ctx, dir)
	if err != nil {
		return BookCreationResult{}, fmt.Errorf("切换工作区失败: %w", err)
	}
	if proj, _, err = a.resolveProjectByWorkspace(ws); err != nil {
		return BookCreationResult{}, fmt.Errorf("resolve created Book Project: %w", err)
	}
	return BookCreationResult{ProjectID: proj.ID, Workspace: ws, Meta: meta}, nil
}

// ImportNovelToNewBook creates a new Book Project and writes already-parsed novel
// chapters into it, rolling back the new Book on write failure so no orphan book remains.
func (a *App) ImportNovelToNewBook(ctx context.Context, parentDir string, parsed book.ParsedNovel, title, author, description string) (book.NovelImportResult, error) {
	prevWS := a.Workspace()
	created, err := a.CreateBook(
		ctx, parentDir,
		cmp.Or(strings.TrimSpace(title), parsed.Preview.Title),
		strings.TrimSpace(author),
		strings.TrimSpace(description),
		parsed.Preview.Structure,
	)
	if err != nil {
		return book.NovelImportResult{}, err
	}
	importPreview, paths, err := book.ImportParsedNovelToWorkspace(created.Workspace, parsed)
	if err != nil {
		if _, rmErr := a.RemoveBook(created.Workspace); rmErr != nil {
			slog.ErrorContext(ctx, "novel_import_rollback_archive_failed", "project_id", created.ProjectID, "workspace", created.Workspace, "error", rmErr)
		}
		if rmErr := os.RemoveAll(created.Workspace); rmErr != nil {
			slog.ErrorContext(ctx, "novel_import_rollback_remove_failed", "project_id", created.ProjectID, "workspace", created.Workspace, "error", rmErr)
		}
		if prevWS != "" && prevWS != created.Workspace && a.Workspace() != prevWS {
			if _, swErr := a.SwitchWorkspace(ctx, prevWS); swErr != nil {
				slog.WarnContext(ctx, "novel_import_rollback_restore_workspace_failed", "workspace", prevWS, "error", swErr)
			}
		}
		return book.NovelImportResult{}, err
	}
	return book.NovelImportResult{
		Workspace: created.Workspace, BookMeta: &created.Meta, Title: importPreview.Title,
		ChapterCount: importPreview.ChapterCount, TotalChars: importPreview.TotalChars, ChapterPaths: paths,
	}, nil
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

func (a *App) HasState() bool {
	a.mu.RLock()
	state := a.bookState
	a.mu.RUnlock()
	if state == nil {
		return false
	}
	return state.HasState()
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

func (a *App) observeProjectFileChange(ev filewatch.Event) {
	if a == nil {
		return
	}
	a.mu.RLock()
	files, state, ws, projBook, chat := a.bookService, a.bookState, a.workspace, a.projectBook, a.agentChatApp
	a.mu.RUnlock()
	if filepath.Clean(ws) == filepath.Clean(ev.Workspace) {
		if files != nil {
			files.InvalidateSummary(ev.Paths, ev.Resync)
		}
		if state != nil {
			state.InvalidateChapterPaths(ev.Paths, ev.Resync)
		}
	}
	if projBook != nil {
		projBook.InvalidateSummary(ev.ProjectID, ev.Paths, ev.Resync)
	}
	if a.statisticsApp != nil {
		a.statisticsApp.Queue(ev)
	}
	if chat != nil {
		chat.InvalidateBookSummary(ev.ProjectID, ev.Paths, ev.Resync)
	}
}

func (a *App) WorkspaceFSService() (*workspacefs.Service, error) {
	a.mu.RLock()
	ws, stateRoot := a.workspace, ""
	if a.cfg != nil {
		stateRoot = a.cfg.ProjectStoreDir
	}
	a.mu.RUnlock()
	if ws == "" {
		return nil, ErrNoWorkspace
	}
	if strings.TrimSpace(stateRoot) != "" {
		return workspacefs.ForWorkspaceAt(ws, stateRoot)
	}
	return workspacefs.ForWorkspace(ws)
}

type workspaceMutationHooks struct {
	ScheduleAutoVersion bool
	AutomationSource    string
	Paths               []string
}

func (a *App) withProjectFSMutation(ctx context.Context, projectID string, action func(*workspacefs.Service) (workspaceMutationHooks, error)) (projectdomain.Layout, error) {
	a.ensureServices()
	return withProjectOp(a, ctx, projectID, func(op *ProjectOperation) (projectdomain.Layout, error) {
		layout := op.Layout()
		svc, err := workspacefs.ForWorkspaceAt(layout.ContentRoot, layout.StoreRoot)
		if err != nil {
			return projectdomain.Layout{}, err
		}
		hooks, err := action(svc)
		if err != nil || op.Context().Err() != nil {
			return projectdomain.Layout{}, errors.Join(err, op.Context().Err())
		}
		if hooks.ScheduleAutoVersion {
			if err := a.ProjectFiles().ScheduleAutoVersion(layout.ProjectID); err != nil {
				return projectdomain.Layout{}, err
			}
		}
		if strings.TrimSpace(hooks.AutomationSource) != "" && len(hooks.Paths) > 0 {
			a.Automation().CheckTriggersAfterProjectMutation(op.Context(), layout.ProjectID, hooks.AutomationSource, hooks.Paths)
		}
		return layout, nil
	})
}

func (a *App) RecordAutosaveConflict(ctx context.Context, input autosave.Input) (autosave.AppendResult, error) {
	if a == nil {
		return autosave.AppendResult{}, fmt.Errorf("record autosave conflict: app is nil")
	}
	dataDir := a.dataDir()
	if dataDir == "" {
		return autosave.AppendResult{}, fmt.Errorf("record autosave conflict: Denova data directory is not configured")
	}
	res, err := autosave.NewStore(dataDir).Append(ctx, input)
	if err != nil {
		return autosave.AppendResult{}, fmt.Errorf("record autosave conflict: %w", err)
	}
	slog.InfoContext(ctx, fmt.Sprintf("[autosave-conflict] recorded resource=%q scope=%q id=%q record_id=%q path=%q", input.Resource, input.Scope, input.ID, res.Record.ID, res.Path))
	return res, nil
}

func (a *App) SearchProjectWorkspace(ctx context.Context, projectID, query string, limit int, opts book.SearchOptions) ([]book.SearchResult, error) {
	return withProjectOp(a, ctx, projectID, func(op *ProjectOperation) ([]book.SearchResult, error) {
		return a.ProjectFiles().Search(op.Context(), op.Layout().ProjectID, query, limit, opts)
	})
}

func (a *App) ReplaceProjectWorkspace(ctx context.Context, projectID string, req projectfilesapp.ReplaceRequest) (projectfilesapp.ReplaceResult, error) {
	return withProjectOp(a, ctx, projectID, func(op *ProjectOperation) (projectfilesapp.ReplaceResult, error) {
		res, err := a.ProjectFiles().Replace(op.Context(), op.Layout().ProjectID, req)
		if err == nil && len(res.Files) > 0 {
			paths := make([]string, len(res.Files))
			for i, f := range res.Files {
				paths[i] = f.Path
			}
			a.Automation().CheckTriggersAfterProjectMutation(op.Context(), op.Layout().ProjectID, "workspace_replace", paths)
		}
		return res, err
	})
}

func (a *App) WithProjectComments(ctx context.Context, projectID string, action func(*comments.Service, comments.SnapshotResolver) error) (string, error) {
	if action == nil {
		return "", errors.New("comments action is nil")
	}
	return withProjectOp(a, ctx, projectID, func(op *ProjectOperation) (string, error) {
		layout := op.Layout()
		store, err := comments.ForStore(layout.StoreRoot)
		if err != nil {
			return "", err
		}
		var verSvc *book.VersionService
		if res, err := a.ProjectFiles().ProjectVersions(layout.ProjectID); err == nil {
			verSvc = res.VersionService
		}
		return layout.ContentRoot, action(store, reviewapp.NewTargetResolver(layout.ContentRoot, layout.StoreRoot, book.NewService(layout.ContentRoot), verSvc))
	})
}

func withProjectStoryRead[T any](a *App, ctx context.Context, projectID string, read func(context.Context, *interactive.Store) (T, error)) (T, error) {
	return withProjectOp(a, ctx, projectID, func(op *ProjectOperation) (T, error) {
		var zero T
		store := a.projectInteractiveStore(projectID)
		if store == nil {
			store = interactive.NewStore(op.Layout().ContentRoot)
			defer func() {
				if err := store.Close(); err != nil {
					slog.WarnContext(ctx, "[project-story-read] close temporary story store failed", "project_id", projectID, "error", err)
				}
			}()
		}
		if err := op.Context().Err(); err != nil {
			return zero, err
		}
		return read(op.Context(), store)
	})
}

func filterVisibleStories(stories []interactive.StorySummary) []interactive.StorySummary {
	visible := make([]interactive.StorySummary, 0, len(stories))
	for _, s := range stories {
		if !s.Preview {
			visible = append(visible, s)
		}
	}
	return visible
}

func (a *App) ProjectStoryIndex(ctx context.Context, projectID string) (interactive.Index, error) {
	return withProjectStoryRead(a, ctx, projectID, func(_ context.Context, store *interactive.Store) (interactive.Index, error) {
		idx, err := store.Index()
		idx.Stories = filterVisibleStories(idx.Stories)
		return idx, err
	})
}
func (a *App) ProjectStoryBranches(ctx context.Context, projectID, storyID string) ([]interactive.BranchSummary, error) {
	return withProjectStoryRead(a, ctx, projectID, func(_ context.Context, store *interactive.Store) ([]interactive.BranchSummary, error) {
		return store.Branches(storyID)
	})
}
func (a *App) ProjectStoryMentions(ctx context.Context, projectID, storyID, branchID, query, before string) (interactive.NarrativeMentionPage, error) {
	return withProjectStoryRead(a, ctx, projectID, func(ctx context.Context, store *interactive.Store) (interactive.NarrativeMentionPage, error) {
		return store.FindNarrativeMentions(ctx, storyID, branchID, query, before)
	})
}
func (a *App) ProjectStoryNarrative(ctx context.Context, projectID, storyID, branchID, turnID, revision string) (interactive.NarrativeSource, error) {
	return withProjectStoryRead(a, ctx, projectID, func(ctx context.Context, store *interactive.Store) (interactive.NarrativeSource, error) {
		scene, err := store.ReadSceneAtTurn(ctx, storyID, branchID, turnID, revision)
		return interactive.NarrativeSource{TurnID: scene.Turn.ID, Timestamp: scene.Turn.Ts, Narrative: scene.Turn.Narrative}, err
	})
}

func (a *App) withBookManuscriptLock(ctx context.Context, projectID string, write bool, nonBookErr error, action func(projectfilesapp.VersionResources) error) (projectfilesapp.VersionResources, error) {
	return withProjectOp(a, ctx, projectID, func(op *ProjectOperation) (projectfilesapp.VersionResources, error) {
		if op.Layout().Type != projectdomain.TypeBook {
			return projectfilesapp.VersionResources{}, nonBookErr
		}
		res, err := a.ProjectFiles().ProjectVersions(projectID)
		if err != nil {
			return projectfilesapp.VersionResources{}, err
		}
		fsSvc, err := workspacefs.ForWorkspaceAt(res.Workspace, res.StateRoot)
		if err != nil {
			return projectfilesapp.VersionResources{}, err
		}
		lockFn := fsSvc.WithReadLock
		if write {
			lockFn = fsSvc.WithWriteLock
		}
		return res, lockFn(op.Context(), func() error { return action(res) })
	})
}

func createManuscriptBackup(res projectfilesapp.VersionResources, before []book.ManuscriptNode, msg string) (string, error) {
	if err := res.Files.PreserveEmptyManuscriptDirectories(before); err != nil {
		return "", err
	}
	v, err := res.VersionService.Create(msg, book.VersionSourceRollbackBackup, res.Settings)
	if err != nil {
		return "", err
	}
	return v.Version.ID, nil
}

func (a *App) applyManuscriptMutation(ctx context.Context, projectID, backupMsg string, fn func(*book.Service, func([]book.ManuscriptNode) (string, error)) (book.ManuscriptMutationResult, error)) (book.ManuscriptMutationResult, projectfilesapp.VersionResources, error) {
	var result book.ManuscriptMutationResult
	res, err := a.withBookManuscriptLock(ctx, projectID, true, projectbookapp.ErrBookProjectRequired, func(res projectfilesapp.VersionResources) error {
		var err error
		result, err = fn(res.Files, func(before []book.ManuscriptNode) (string, error) {
			return createManuscriptBackup(res, before, backupMsg)
		})
		return err
	})
	return result, res, err
}

func (a *App) finishManuscriptMutation(projectID string, res projectfilesapp.VersionResources, resync bool, path string) {
	a.invalidateBookManuscript(projectID, res.Workspace, resync, path)
	res.VersionService.ScheduleAutoVersion(res.Settings)
}

func (a *App) InsertBookChapter(ctx context.Context, projectID string, opts book.ManuscriptInsertOptions, backupMessage string) (book.ManuscriptMutationResult, error) {
	if opts.ChapterFilenameFormat == "" {
		if layered, err := a.SettingsService().Snapshot(appsettings.Project(projectID)); err == nil {
			opts.ChapterFilenameFormat = layered.Effective.ChapterFilenameFormat
		}
	}
	result, res, err := a.applyManuscriptMutation(ctx, projectID, backupMessage, func(files *book.Service, backup func([]book.ManuscriptNode) (string, error)) (book.ManuscriptMutationResult, error) {
		p, err := files.PlanInsertManuscriptItem(opts)
		if err != nil {
			return book.ManuscriptMutationResult{}, err
		}
		var backupID string
		if p.NeedsBackup() {
			if backupID, err = backup(p.NodesBefore()); err != nil {
				return book.ManuscriptMutationResult{}, err
			}
		}
		r, err := files.ApplyManuscriptPlan(p)
		r.BackupID = backupID
		return r, err
	})
	if err == nil {
		a.finishManuscriptMutation(projectID, res, len(result.Renames) > 0, result.CreatedPath)
		slog.InfoContext(ctx, "Inserted book manuscript item", "project_id", projectID, "kind", opts.Kind, "position", opts.Position, "created_path", result.CreatedPath, "renamed", len(result.Renames))
	}
	return result, err
}

func (a *App) DeleteBookChapter(ctx context.Context, projectID, relPath string, renumber bool, backupMessage string) (book.ManuscriptMutationResult, error) {
	result, res, err := a.applyManuscriptMutation(ctx, projectID, backupMessage, func(files *book.Service, backup func([]book.ManuscriptNode) (string, error)) (book.ManuscriptMutationResult, error) {
		p, err := files.PlanDeleteManuscriptItem(relPath, renumber)
		if err != nil {
			return book.ManuscriptMutationResult{}, err
		}
		backupID, err := backup(p.NodesBefore())
		if err != nil {
			return book.ManuscriptMutationResult{}, err
		}
		r, err := files.ApplyManuscriptPlan(p)
		r.BackupID = backupID
		return r, err
	})
	if err == nil {
		a.finishManuscriptMutation(projectID, res, true, result.DeletedPath)
		slog.InfoContext(ctx, "Deleted book manuscript item", "project_id", projectID, "path", relPath, "renumber", renumber, "renamed", len(result.Renames))
	}
	return result, err
}

func (a *App) BookChapterRenumber(ctx context.Context, projectID string, mode book.ChapterNumberingMode, revision, backupMessage string) (book.ManuscriptRenumberPreview, string, error) {
	var preview book.ManuscriptRenumberPreview
	var backupID string
	res, err := a.withBookManuscriptLock(ctx, projectID, revision != "", projectbookapp.ErrBookProjectRequired, func(res projectfilesapp.VersionResources) error {
		var err error
		if preview, err = res.Files.PreviewRenumber(mode); err != nil || revision == "" {
			return err
		}
		if revision != preview.Revision {
			return book.ErrRenumberConflict
		}
		if len(preview.Renames) == 0 {
			return nil
		}
		if backupID, err = createManuscriptBackup(res, preview.NodesBefore(), backupMessage); err != nil {
			return err
		}
		_, err = res.Files.ApplyRenumber(preview)
		return err
	})
	if err == nil && revision != "" && len(preview.Renames) > 0 {
		a.finishManuscriptMutation(projectID, res, true, "chapters")
		slog.InfoContext(ctx, "Renumbered book manuscript", "project_id", projectID, "mode", preview.Mode, "renamed", len(preview.Renames))
	}
	return preview, backupID, err
}

func (a *App) BookStructure(ctx context.Context, projectID string, target book.ChapterStructure, revision string, titles book.StructureTitles, backupMessage string) (book.StructurePreview, error) {
	var preview book.StructurePreview
	res, err := a.withBookManuscriptLock(ctx, projectID, revision != "", errors.New("book project required"), func(res projectfilesapp.VersionResources) error {
		var err error
		if preview, err = res.Files.PreviewStructure(target, titles); err != nil || revision == "" {
			return err
		}
		if revision != preview.Revision {
			return book.ErrStructureConflict
		}
		if target == preview.From {
			return nil
		}
		if _, err := createManuscriptBackup(res, preview.Before, backupMessage); err != nil {
			return err
		}
		return res.Files.ApplyStructure(preview)
	})
	if err == nil && revision != "" {
		a.ProjectBook().InvalidateSummary(projectID, nil, true)
		res.VersionService.ScheduleAutoVersion(res.Settings)
		slog.InfoContext(ctx, "Changed book chapter structure", "project_id", projectID, "from", preview.From, "to", target)
	}
	return preview, err
}

func (a *App) invalidateBookManuscript(projectID, ws string, resync bool, path string) {
	var paths []string
	if path != "" {
		paths = []string{path}
	}
	a.observeProjectFileChange(filewatch.Event{ProjectID: projectID, Workspace: ws, Paths: paths, Resync: resync})
}

func (a *App) Statistics(ctx context.Context, projectID string, days int, location *time.Location) (statisticsapp.Report, error) {
	a.ensureServices()
	return a.statisticsApp.Query(ctx, projectID, days, location, time.Now())
}

// StartAnalytics installs the optional host service at process startup.
func (a *App) StartAnalytics(version string) {
	svc, err := analytics.Open(analytics.Options{Version: version, Development: a.cfg.DevMode})
	if err != nil {
		slog.Warn("analytics_initialization_failed", "error", err)
		return
	}
	a.mu.Lock()
	a.analytics = svc
	a.mu.Unlock()
}

var analyticsEngineMap = map[config.RuntimeID]analytics.Engine{
	"": analytics.Native, config.RuntimeNative: analytics.Native, config.RuntimeCodex: analytics.Codex,
	config.RuntimeClaude: analytics.Claude, config.RuntimeGrok: analytics.Grok, config.RuntimeAntigravity: analytics.Antigravity,
}

func analyticsEngine(cfg config.Config) analytics.Engine {
	if cfg.ActiveAgentRuntime == nil {
		return analytics.Native
	}
	if engine, ok := analyticsEngineMap[cfg.ActiveAgentRuntime.Kind]; ok {
		return engine
	}
	slog.Error("analytics_runtime_unknown", "runtime", cfg.ActiveAgentRuntime.Kind)
	return ""
}

var analyticsOutcomeMap = map[agentrun.OutcomeStatus]analytics.Result{
	agentrun.OutcomeCompleted: analytics.Success, agentrun.OutcomeAborted: analytics.Cancelled,
	agentrun.OutcomePreempted: analytics.Preempted, agentrun.OutcomeSuspended: analytics.Suspended,
}

func finishAnalyticsRun(run analytics.Run, outcome agentrun.Outcome) {
	if outcome.Status == agentrun.OutcomeFailed {
		run.Fail(outcome.Error)
	} else if res, ok := analyticsOutcomeMap[outcome.Status]; ok {
		run.Finish(res)
	} else {
		slog.Error("analytics_outcome_unknown", "status", outcome.Status)
	}
}
