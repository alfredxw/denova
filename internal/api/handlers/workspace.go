package handlers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/route"

	"denova/internal/analytics"
	"denova/internal/api/sse"
	novaApp "denova/internal/app"
	projectfilesapp "denova/internal/app/projectfiles"
	"denova/internal/book"
	"denova/internal/hostdialog"
	projectdomain "denova/internal/project"
	"denova/internal/workspace/autosave"
	"denova/internal/workspace/comments"
	"denova/internal/workspace/filewatch"
	workspacefs "denova/internal/workspace/fs"
)

func (h *Handlers) registerWorkspaceRoutes(api, projects *route.RouterGroup, local app.HandlerFunc) {
	api.POST("/workspace/switch", func(ctx context.Context, c *app.RequestContext) {
		var req pathReq
		if c.BindJSON(&req) != nil || req.Path == "" {
			writeErrorKey(c, 400, "api.common.pathRequired")
		} else {
			ws, err := h.app.SwitchWorkspace(ctx, req.Path)
			respondJSON(c, map[string]string{"workspace": ws, "message": messageKey(c, "api.workspace.switched", "workspace", ws)}, err, 400)
		}
	})
	api.GET("/workspace/current", func(_ context.Context, c *app.RequestContext) {
		c.JSON(200, map[string]any{"workspace": h.app.Workspace(), "project_id": h.app.ProjectID(), "has_state": h.app.HasState()})
	})
	api.POST("/host/dialogs/directory", local, func(ctx context.Context, c *app.RequestContext) {
		if req, ok := bindJSON[struct {
			InitialPath string `json:"initial_path"`
		}](c, "?api.common.invalidBody"); ok {
			if sel, err := h.directoryPicker.SelectDirectory(ctx, hostdialog.DirectoryOptions{
				Title: messageKey(c, "api.hostDialog.projectDirectoryTitle"), InitialPath: req.InitialPath,
			}); err != nil {
				writeHostDialogError(ctx, c, err, "api.hostDialog.unavailable", "api.hostDialog.failed")
			} else {
				c.JSON(200, sel)
			}
		}
	})
	api.POST("/autosave-conflicts", func(ctx context.Context, c *app.RequestContext) {
		if input, ok := bindJSON[autosave.Input](c, "detail:"); ok {
			if res, err := h.app.RecordAutosaveConflict(ctx, input); err == nil {
				c.JSON(201, map[string]string{"id": res.Record.ID, "path": res.Path})
			} else if errors.Is(err, autosave.ErrInvalidInput) {
				writeErrorKey(c, 400, "api.common.invalidRequestWithDetail", "detail", err.Error())
			} else {
				writeError(c, 500, err.Error())
			}
		}
	})

	pf := projects.Group("/files")
	pf.POST("/resolve", scoped(h.handleProjectFileTreeResolve))
	pf.GET("/file", scoped(h.handleProjectFileRead))
	pf.GET("/asset", scoped(h.handleProjectFileAsset))
	pf.PUT("/file", scoped(h.handleProjectFileSave))
	pf.POST("/operations", scoped(h.handleProjectFileOperations))
	pf.POST("/reveal", local, scoped(h.handleProjectFileReveal))

	projects.GET("/events", scoped(h.handleProjectFileEvents))
	projects.GET("/workspace/search", scoped(h.handleWorkspaceSearch))
	projects.POST("/workspace/replace", scoped(h.handleWorkspaceReplace))

	cm := projects.Group("/comments")
	cm.GET("", scoped(func(ctx context.Context, c *app.RequestContext, s projectdomain.Layout) {
		filter := comments.Filter{
			Kind: c.Query("kind"), Path: c.Query("path"), LoreID: c.Query("lore_id"),
			SnapshotID: c.Query("snapshot_id"), SessionID: c.Query("session_id"), IncludeConsumed: isTruthyQueryFlag(c.Query("include_consumed")),
		}
		var items []comments.Comment
		if ws, err := h.app.WithProjectComments(ctx, s.ProjectID, func(st *comments.Service, _ comments.SnapshotResolver) error {
			items = st.List(filter)
			return nil
		}); err != nil {
			writeCommentError(c, err)
		} else {
			c.JSON(200, map[string]any{"project_id": s.ProjectID, "workspace": ws, "comments": items})
		}
	}))
	cm.POST("", scopedBind("detail:", func(ctx context.Context, c *app.RequestContext, s projectdomain.Layout, req comments.AddRequest) {
		h.mutateProjectComment(ctx, c, s, 201, func(st *comments.Service, res comments.SnapshotResolver) (comments.Comment, error) {
			resolved, err := res.ResolveTarget(ctx, req.Target)
			if err != nil {
				return comments.Comment{}, err
			}
			req.Target = resolved.Target
			return st.Add(req, &resolved.Snapshot)
		})
	}))
	cm.PATCH("/:id", scopedBind("detail:", func(ctx context.Context, c *app.RequestContext, s projectdomain.Layout, req struct {
		Body string `json:"body"`
	}) {
		h.mutateProjectComment(ctx, c, s, 200, func(st *comments.Service, _ comments.SnapshotResolver) (comments.Comment, error) {
			return st.Update(strings.TrimSpace(c.Param("id")), req.Body)
		})
	}))
	cm.DELETE("/:id", scoped(func(ctx context.Context, c *app.RequestContext, s projectdomain.Layout) {
		h.mutateProjectComment(ctx, c, s, 200, func(st *comments.Service, _ comments.SnapshotResolver) (comments.Comment, error) {
			return st.Delete(strings.TrimSpace(c.Param("id")))
		})
	}))

	snapByID := func(fn func(context.Context, *app.RequestContext, projectdomain.Layout, string)) app.HandlerFunc {
		return scoped(func(ctx context.Context, c *app.RequestContext, s projectdomain.Layout) {
			if id := strings.TrimSpace(c.Param("id")); id == "" {
				writeErrorKey(c, 400, "api.versions.idRequired")
			} else {
				fn(ctx, c, s, id)
			}
		})
	}
	sn := projects.Group("/snapshots")
	sn.GET("/status", scoped(func(ctx context.Context, c *app.RequestContext, s projectdomain.Layout) {
		st, err := h.app.ProjectVersionStatus(ctx, s.ProjectID)
		respondSnapshot(c, st, err)
	}))
	sn.GET("", scoped(func(ctx context.Context, c *app.RequestContext, s projectdomain.Layout) {
		limit := 50
		if parsed, err := strconv.Atoi(c.Query("limit")); err == nil {
			limit = parsed
		}
		snaps, err := h.app.ProjectSnapshots(ctx, s.ProjectID, book.SnapshotFilter{Source: c.Query("source"), SessionID: c.Query("session_id"), Limit: limit})
		respondSnapshot(c, map[string]any{"project_id": s.ProjectID, "snapshots": snaps}, err)
	}))
	sn.POST("", scopedBind("?api.versions.invalidCreateRequest", func(ctx context.Context, c *app.RequestContext, s projectdomain.Layout, req struct {
		Message string `json:"message"`
	}) {
		res, err := h.app.CreateProjectVersion(ctx, s.ProjectID, req.Message)
		respondSnapshot(c, res, err)
	}))
	sn.GET("/:id/diff", snapByID(h.handleSnapshotDiff))
	sn.POST("/:id/restore-plan", snapByID(func(ctx context.Context, c *app.RequestContext, s projectdomain.Layout, id string) {
		if req, ok := bindJSON[snapshotRestoreRequest](c, "?api.versions.invalidRestoreRequest"); ok {
			plan, err := h.app.ProjectVersionRestorePlan(ctx, s.ProjectID, id, req.Paths)
			respondSnapshot(c, plan, err)
		}
	}))
	sn.POST("/:id/restore", snapByID(h.handleSnapshotRestore))
	sn.POST("/:id/dismiss", snapByID(func(ctx context.Context, c *app.RequestContext, s projectdomain.Layout, id string) {
		entry, err := h.app.DismissProjectSnapshot(ctx, s.ProjectID, id)
		respondSnapshot(c, map[string]any{"project_id": s.ProjectID, "snapshot": entry}, err)
	}))
}

func (h *Handlers) handleWorkspaceSearch(ctx context.Context, c *app.RequestContext, scope projectdomain.Layout) {
	if limit, ok := queryInt(c, "limit", book.DefaultSearchLimit, 0, 0, false, "api.workspace.limitInvalid"); ok {
		opts := book.SearchOptions{Regex: isTruthyQueryFlag(c.Query("regex")), TextMentions: isTruthyQueryFlag(c.Query("text_mentions"))}
		if results, err := h.app.SearchProjectWorkspace(ctx, scope.ProjectID, c.Query("q"), limit, opts); err == nil {
			c.JSON(200, map[string]any{"results": results})
		} else if errors.Is(err, book.ErrInvalidSearchRegex) {
			writeErrorKey(c, 400, "api.workspace.invalidRegex", "detail", err.Error())
		} else {
			writeErrorKey(c, 500, "api.workspace.searchFailed", "detail", err.Error())
		}
	}
}

func (h *Handlers) handleWorkspaceReplace(ctx context.Context, c *app.RequestContext, scope projectdomain.Layout) {
	var req projectfilesapp.ReplaceRequest
	if c.BindJSON(&req) != nil || strings.TrimSpace(req.Query) == "" {
		writeErrorKey(c, 400, "api.workspace.queryRequired")
		return
	}
	res, err := h.app.ReplaceProjectWorkspace(ctx, scope.ProjectID, req)
	if err == nil {
		c.JSON(200, res)
		return
	}
	var fsErr *workspacefs.Error
	if errors.As(err, &fsErr) {
		writeWorkspaceFSError(c, err)
		return
	}
	status, key := matchErrRule(err, []errRule{
		{400, "api.workspace.invalidRegex", []error{book.ErrInvalidSearchRegex}},
		{400, "api.workspace.regexMatchesEmpty", []error{book.ErrRegexMatchesEmpty}},
	}, 500, "api.workspace.replaceFailed")
	writeErrorKey(c, status, key, "detail", err.Error())
}

func (h *Handlers) handleProjectFileEvents(ctx context.Context, c *app.RequestContext, scope projectdomain.Layout) {
	events, unsubscribe, err := h.app.SubscribeProjectFileChanges(scope.ProjectID)
	if err != nil {
		slog.WarnContext(ctx, "[filewatch-sse] Project watcher unavailable", "project_id", scope.ProjectID, "workspace", scope.ContentRoot, "error", err)
	}
	pid, ws := scope.ProjectID, scope.ContentRoot
	startSSE(ctx, c, unsubscribe, func(_ io.Writer, r any) {
		slog.ErrorContext(ctx, fmt.Sprintf("[filewatch-sse] stream panic recovered project_id=%q workspace=%q err=%v", pid, ws, r))
	}, func(w io.Writer) {
		heartbeat := time.NewTicker(sse.HeartbeatInterval)
		defer heartbeat.Stop()
		slog.InfoContext(ctx, fmt.Sprintf("[filewatch-sse] stream connected project_id=%q workspace=%q", pid, ws))
		for {
			select {
			case ev, ok := <-events:
				if !ok || writeProjectFileEvent(w, ev) != nil {
					return
				}
			case <-heartbeat.C:
				if sse.WriteHeartbeat(w) != nil {
					return
				}
			}
		}
	})
}

func writeProjectFileEvent(writer io.Writer, event filewatch.Event) error {
	return writeSSE(writer, "workspace-change", event)
}

func (h *Handlers) handleProjectFileTreeResolve(ctx context.Context, c *app.RequestContext, scope projectdomain.Layout) {
	var req projectfilesapp.TreeResolveRequest
	if c.BindJSON(&req) != nil || len(req.Targets) == 0 {
		writeErrorKey(c, 400, "api.projectFiles.resolveTargetsRequired")
	} else if resp, err := h.app.ProjectFiles().ResolveTree(ctx, scope.ProjectID, req); err != nil {
		writeProjectFilesError(c, err, "api.projectFiles.resolveFailed")
	} else {
		for i := range resp.Results {
			if !resp.Results[i].OK {
				resp.Results[i].Error = projectFileCodeMessage(c, resp.Results[i].Code, resp.Results[i].Error, treeResolveMessageKeys, "api.projectFiles.resolveFailed")
			}
		}
		c.JSON(200, resp)
	}
}

func (h *Handlers) handleProjectFileRead(ctx context.Context, c *app.RequestContext, scope projectdomain.Layout) {
	if p, ok := requireQuery(c, "path", "api.workspace.pathMissing"); ok {
		optional := strings.EqualFold(strings.TrimSpace(c.Query("optional")), "true")
		if doc, err := h.app.ProjectFiles().ReadFile(ctx, scope.ProjectID, p); err != nil {
			var fsErr *workspacefs.Error
			if optional && (os.IsNotExist(err) || (errors.As(err, &fsErr) && fsErr.Code == workspacefs.ErrorCodeNotFound)) {
				c.JSON(200, map[string]any{"project_id": scope.ProjectID, "path": p, "found": false})
			} else {
				writeProjectFilesError(c, err, "api.projectFiles.readFailed")
			}
		} else if optional {
			c.JSON(200, map[string]any{"project_id": doc.ProjectID, "path": doc.Path, "found": true, "document": doc})
		} else {
			if doc.Revision != "" {
				etag := `"` + doc.Revision + `"`
				c.Response.Header.Set("Cache-Control", "no-cache")
				c.Response.Header.Set("ETag", etag)
				if strings.TrimSpace(string(c.Request.Header.Peek("If-None-Match"))) == etag {
					c.SetStatusCode(304)
					return
				}
			}
			c.JSON(200, doc)
		}
	}
}

func (h *Handlers) handleProjectFileAsset(ctx context.Context, c *app.RequestContext, scope projectdomain.Layout) {
	if p, ok := requireQuery(c, "path", "api.workspace.pathMissing"); ok {
		res, err := h.app.ProjectFiles().ReadAssetConditional(
			ctx, scope.ProjectID, p,
			string(c.Request.Header.Peek("If-None-Match")),
			c.Request.Header.Peek("Range"),
			app.ParseByteRange,
		)
		if err != nil {
			writeProjectFilesError(c, err, "api.projectFiles.readFailed")
			return
		}
		if res.Immutable {
			c.Response.Header.Set("Cache-Control", "private, max-age=31536000, immutable")
		} else {
			c.Response.Header.Set("Cache-Control", "no-cache")
		}
		c.Response.Header.Set("X-Content-Type-Options", "nosniff")
		c.Response.Header.Set("Accept-Ranges", "bytes")
		if res.ETag != "" {
			c.Response.Header.Set("ETag", res.ETag)
		}
		if res.NotModified {
			c.SetStatusCode(304)
			return
		}
		if res.InvalidRange {
			c.Response.Header.Set("Content-Range", fmt.Sprintf("bytes */%d", res.TotalSize))
			c.SetStatusCode(416)
			return
		}
		if res.Partial {
			c.Response.Header.SetContentRange(res.RangeStart, res.RangeEnd, res.TotalSize)
			c.Data(206, res.ContentType, res.Data)
			return
		}
		c.Data(200, res.ContentType, res.Data)
	}
}

func (h *Handlers) handleProjectFileSave(ctx context.Context, c *app.RequestContext, scope projectdomain.Layout) {
	var req projectfilesapp.SaveRequest
	if c.BindJSON(&req) != nil || strings.TrimSpace(req.Path) == "" {
		writeErrorKey(c, 400, "api.workspace.pathContentRequired")
	} else if res, err := h.app.ProjectFiles().SaveFile(ctx, scope.ProjectID, req); err != nil {
		writeProjectFilesError(c, err, "api.projectFiles.saveFailed")
	} else {
		if res.Changed && scope.Type == projectdomain.TypeBook && strings.HasPrefix(res.Path, "chapters/") && strings.HasSuffix(strings.ToLower(res.Path), ".md") {
			h.app.Analytics().ContentEdited()
		}
		c.JSON(200, map[string]any{"project_id": res.ProjectID, "path": res.Path, "revision": res.Revision, "changed": res.Changed, "message": messageKey(c, "api.projectFiles.saved")})
	}
}

func (h *Handlers) handleProjectFileOperations(ctx context.Context, c *app.RequestContext, scope projectdomain.Layout) {
	var req struct {
		Operations []projectfilesapp.Operation `json:"operations"`
	}
	if c.BindJSON(&req) != nil || len(req.Operations) == 0 {
		writeErrorKey(c, 400, "api.projectFiles.operationsRequired")
	} else if results, err := h.app.ProjectFiles().ApplyOperations(ctx, scope.ProjectID, req.Operations); err != nil {
		writeProjectFilesError(c, err, "api.projectFiles.operationFailed")
	} else {
		items := make([]map[string]any, len(results))
		for i, r := range results {
			items[i] = map[string]any{"id": r.ID, "kind": r.Kind, "ok": r.OK, "path": r.Path}
			if !r.OK {
				items[i]["code"], items[i]["error"] = r.Code, projectFileCodeMessage(c, r.Code, r.Error, fileOpMessageKeys, "api.projectFiles.operationFailed")
			}
		}
		c.JSON(200, map[string]any{"project_id": scope.ProjectID, "results": items})
	}
}

var (
	fileOpMessageKeys = map[string]string{
		"target_exists": "api.workspace.targetExists", "symlink_path": "api.projectFiles.symlinkPath",
		workspacefs.ErrorCodeNotFound: "api.projectFiles.notFound",
	}
	treeResolveMessageKeys = map[string]string{
		"not_found": "api.projectFiles.notFound", "not_directory": "api.projectFiles.notDirectory",
		"cursor_stale": "api.projectFiles.cursorStale", "invalid_cursor": "api.projectFiles.invalidCursor",
		"invalid_path": "api.projectFiles.invalidPath", "budget_exhausted": "api.projectFiles.budgetExhausted",
	}
)

func projectFileCodeMessage(c *app.RequestContext, code, detail string, table map[string]string, fallbackKey string) string {
	if key, ok := table[code]; ok {
		return messageKey(c, key)
	}
	return messageKey(c, fallbackKey, "detail", detail)
}

func writeProjectFilesError(c *app.RequestContext, err error, fallbackKey string) {
	status, code, msg := 400, "project_files_error", messageKey(c, fallbackKey, "detail", err.Error())
	var details map[string]any
	var fsErr *workspacefs.Error
	if os.IsNotExist(err) {
		status, code, msg = 404, workspacefs.ErrorCodeNotFound, messageKey(c, "api.projectFiles.notFound")
	}
	if errors.As(err, &fsErr) {
		code, details = fsErr.Code, fsErr.Details
		status = choose(workspaceFSStatusByCode[code] != 0, workspaceFSStatusByCode[code], 500)
		if code == workspacefs.ErrorCodeNotFound {
			msg = messageKey(c, "api.projectFiles.notFound")
		} else if code == workspacefs.ErrorCodeRevisionConflict {
			msg = messageKey(c, "api.workspace.fileRevisionConflict")
		}
	}
	c.JSON(status, agentRuntimeErrorResponse{msg, code, details})
}

func writeHostDialogError(ctx context.Context, c *app.RequestContext, err error, unavailKey, failKey string) {
	slog.ErrorContext(ctx, "[handlers] host dialog action failed", "error", err)
	if errors.Is(err, hostdialog.ErrUnavailable) {
		writeErrorKey(c, 503, unavailKey)
	} else {
		writeErrorKey(c, 500, failKey, "detail", err.Error())
	}
}

func (h *Handlers) handleProjectFileReveal(ctx context.Context, c *app.RequestContext, scope projectdomain.Layout) {
	var req pathReq
	if c.BindJSON(&req) != nil || req.Path == "" {
		writeErrorKey(c, 400, "api.workspace.pathMissing")
	} else if hostPath, err := h.app.ProjectFiles().ResolveHostPath(scope.ProjectID, req.Path); err != nil {
		writeProjectFilesError(c, err, "api.projectFiles.revealFailed")
	} else if err := h.pathRevealer.RevealPath(ctx, hostPath); err != nil {
		writeHostDialogError(ctx, c, err, "api.hostReveal.unavailable", "api.hostReveal.failed")
	} else {
		c.JSON(200, map[string]any{"project_id": scope.ProjectID, "path": req.Path})
	}
}

type snapshotRestoreRequest struct {
	Paths []string `json:"paths"`
	Mode  string   `json:"mode,omitempty"`
}

func respondSnapshot[T any](c *app.RequestContext, val T, err error) {
	switch {
	case err == nil:
		c.JSON(200, val)
	case errors.Is(err, book.ErrVersionNotFound):
		writeError(c, 404, err.Error())
	case errors.Is(err, book.ErrVersionClean):
		writeErrorKey(c, 400, "api.versions.noChanges")
	case errors.Is(err, novaApp.ErrAgentOperationActive):
		writeErrorKey(c, 409, "api.versions.interactiveRunActive")
	default:
		writeError(c, 400, err.Error())
	}
}

func (h *Handlers) handleSnapshotDiff(ctx context.Context, c *app.RequestContext, scope projectdomain.Layout, id string) {
	baseID, comparison := strings.TrimSpace(c.Query("base")), book.VersionDiffComparison(strings.TrimSpace(c.Query("comparison")))
	if comparison == "" {
		comparison = choose(baseID != "", book.VersionDiffComparisonRange, book.VersionDiffComparisonWorkspace)
	}
	if comparison != book.VersionDiffComparisonWorkspace && comparison != book.VersionDiffComparisonParent && comparison != book.VersionDiffComparisonRange {
		writeErrorKey(c, 400, "api.versions.invalidDiffComparison")
		return
	}
	var paths []string
	for _, part := range strings.Split(strings.TrimSpace(c.Query("paths")), ",") {
		if p := strings.TrimSpace(part); p != "" {
			paths = append(paths, p)
		}
	}
	diff, err := h.app.ProjectVersionDiff(ctx, scope.ProjectID, id, book.VersionDiffOptions{
		Path: c.Query("path"), Paths: paths, BaseID: baseID, Comparison: comparison, Initial: c.Query("view") == "initial",
	})
	respondSnapshot(c, diff, err)
}

func (h *Handlers) handleSnapshotRestore(ctx context.Context, c *app.RequestContext, scope projectdomain.Layout, id string) {
	if req, ok := bindJSON[snapshotRestoreRequest](c, "?api.versions.invalidRestoreRequest"); ok {
		res, err := choose(strings.EqualFold(strings.TrimSpace(req.Mode), "undo_turn"), h.app.UndoProjectTurn, h.app.RestoreProjectVersion)(ctx, scope.ProjectID, id, req.Paths)
		if err == nil {
			h.app.Analytics().ActionCompleted(analytics.VersionRestored)
		}
		respondSnapshot(c, res, err)
	}
}

func (h *Handlers) mutateProjectComment(ctx context.Context, c *app.RequestContext, scope projectdomain.Layout, status int, mutate func(*comments.Service, comments.SnapshotResolver) (comments.Comment, error)) {
	var item comments.Comment
	var all []comments.Comment
	if ws, err := h.app.WithProjectComments(ctx, scope.ProjectID, func(store *comments.Service, resolver comments.SnapshotResolver) error {
		var mErr error
		if item, mErr = mutate(store, resolver); mErr != nil {
			return mErr
		}
		all = store.List(comments.Filter{})
		return nil
	}); err != nil {
		writeCommentError(c, err)
	} else {
		c.JSON(status, map[string]any{"project_id": scope.ProjectID, "workspace": ws, "comment": item, "comments": all})
	}
}

func writeCommentError(c *app.RequestContext, err error) {
	var cmtErr *comments.Error
	var fsErr *workspacefs.Error
	switch {
	case errors.As(err, &cmtErr) || errors.As(err, &fsErr):
		writeWorkspaceFSError(c, err)
	case errors.Is(err, os.ErrNotExist):
		c.JSON(404, map[string]any{"error": err.Error(), "code": comments.ErrorCodeNotFound})
	default:
		writeErrorKey(c, 400, "api.projectBook.reviewFailed", "detail", err.Error())
	}
}
