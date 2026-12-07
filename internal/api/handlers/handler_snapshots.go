package handlers

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"denova/internal/analytics"
	"denova/internal/book"
	"denova/internal/workspace/comments"
	workspacefs "denova/internal/workspace/fs"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/protocol/consts"
)

type snapshotRestoreRequest struct {
	Paths []string `json:"paths"`
	Mode  string   `json:"mode,omitempty"` // "" / "snapshot" | "undo_turn"
}

// HandleSnapshotStatus returns local snapshot status for the scoped Project.
func (h *Handlers) HandleSnapshotStatus(ctx context.Context, c *app.RequestContext) {
	scope, ok := requireProjectScope(c)
	if !ok {
		return
	}
	status, err := h.app.ProjectVersionStatus(ctx, scope.ProjectID)
	if err != nil {
		writeSnapshotError(c, err)
		return
	}
	writeJSON(c, consts.StatusOK, status)
}

// HandleSnapshots lists version history snapshots and/or per-turn checkpoints.
func (h *Handlers) HandleSnapshots(ctx context.Context, c *app.RequestContext) {
	scope, ok := requireProjectScope(c)
	if !ok {
		return
	}
	limit := 50
	if raw := c.Query("limit"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil {
			limit = parsed
		}
	}
	snapshots, err := h.app.ProjectSnapshots(ctx, scope.ProjectID, book.SnapshotFilter{
		Source:    c.Query("source"),
		SessionID: c.Query("session_id"),
		Limit:     limit,
	})
	if err != nil {
		writeSnapshotError(c, err)
		return
	}
	writeJSON(c, consts.StatusOK, map[string]any{
		"project_id": scope.ProjectID,
		"snapshots":  snapshots,
	})
}

// HandleSnapshotCreate creates a manual snapshot for the scoped Project.
func (h *Handlers) HandleSnapshotCreate(ctx context.Context, c *app.RequestContext) {
	scope, ok := requireProjectScope(c)
	if !ok {
		return
	}
	var req struct {
		Message string `json:"message"`
	}
	if len(c.Request.Body()) > 0 {
		if err := c.BindJSON(&req); err != nil {
			writeErrorKey(c, consts.StatusBadRequest, "api.versions.invalidCreateRequest")
			return
		}
	}
	result, err := h.app.CreateProjectVersion(ctx, scope.ProjectID, req.Message)
	if err != nil {
		writeSnapshotError(c, err)
		return
	}
	writeJSON(c, consts.StatusOK, result)
}

// HandleSnapshotDiff returns a diff comparing a snapshot against the current
// workspace, its parent commit, or an explicit base snapshot id.
func (h *Handlers) HandleSnapshotDiff(ctx context.Context, c *app.RequestContext) {
	scope, ok := requireProjectScope(c)
	if !ok {
		return
	}
	id := strings.TrimSpace(c.Param("id"))
	if id == "" {
		writeErrorKey(c, consts.StatusBadRequest, "api.versions.idRequired")
		return
	}
	baseID := strings.TrimSpace(c.Query("base"))
	comparison := book.VersionDiffComparison(strings.TrimSpace(c.Query("comparison")))
	if comparison == "" {
		if baseID != "" {
			comparison = book.VersionDiffComparisonRange
		} else {
			comparison = book.VersionDiffComparisonWorkspace
		}
	}
	switch comparison {
	case book.VersionDiffComparisonWorkspace, book.VersionDiffComparisonParent, book.VersionDiffComparisonRange:
	default:
		writeErrorKey(c, consts.StatusBadRequest, "api.versions.invalidDiffComparison")
		return
	}
	var paths []string
	if rawPaths := strings.TrimSpace(c.Query("paths")); rawPaths != "" {
		for _, part := range strings.Split(rawPaths, ",") {
			if p := strings.TrimSpace(part); p != "" {
				paths = append(paths, p)
			}
		}
	}
	diff, err := h.app.ProjectVersionDiff(ctx, scope.ProjectID, id, book.VersionDiffOptions{
		Path:       c.Query("path"),
		Paths:      paths,
		BaseID:     baseID,
		Comparison: comparison,
		Initial:    c.Query("view") == "initial",
	})
	if err != nil {
		writeSnapshotError(c, err)
		return
	}
	writeJSON(c, consts.StatusOK, diff)
}

// HandleSnapshotRestorePlan previews a whole-workspace or per-path restore.
func (h *Handlers) HandleSnapshotRestorePlan(ctx context.Context, c *app.RequestContext) {
	scope, ok := requireProjectScope(c)
	if !ok {
		return
	}
	id := strings.TrimSpace(c.Param("id"))
	if id == "" {
		writeErrorKey(c, consts.StatusBadRequest, "api.versions.idRequired")
		return
	}
	req, ok := bindSnapshotRestoreRequest(c)
	if !ok {
		return
	}
	plan, err := h.app.ProjectVersionRestorePlan(ctx, scope.ProjectID, id, req.Paths)
	if err != nil {
		writeSnapshotError(c, err)
		return
	}
	writeJSON(c, consts.StatusOK, plan)
}

// HandleSnapshotRestore restores a snapshot (or undoes a turn checkpoint when mode="undo_turn").
func (h *Handlers) HandleSnapshotRestore(ctx context.Context, c *app.RequestContext) {
	scope, ok := requireProjectScope(c)
	if !ok {
		return
	}
	id := strings.TrimSpace(c.Param("id"))
	if id == "" {
		writeErrorKey(c, consts.StatusBadRequest, "api.versions.idRequired")
		return
	}
	req, ok := bindSnapshotRestoreRequest(c)
	if !ok {
		return
	}
	var (
		result book.VersionRestoreResult
		err    error
	)
	if strings.EqualFold(strings.TrimSpace(req.Mode), "undo_turn") {
		result, err = h.app.UndoProjectTurn(ctx, scope.ProjectID, id, req.Paths)
	} else {
		result, err = h.app.RestoreProjectVersion(ctx, scope.ProjectID, id, req.Paths)
	}
	if err != nil {
		writeSnapshotError(c, err)
		return
	}
	h.app.Analytics().ActionCompleted(analytics.VersionRestored)
	writeJSON(c, consts.StatusOK, result)
}

// HandleSnapshotDismiss marks a turn checkpoint as reviewed/dismissed.
func (h *Handlers) HandleSnapshotDismiss(ctx context.Context, c *app.RequestContext) {
	scope, ok := requireProjectScope(c)
	if !ok {
		return
	}
	id := strings.TrimSpace(c.Param("id"))
	if id == "" {
		writeErrorKey(c, consts.StatusBadRequest, "api.versions.idRequired")
		return
	}
	entry, err := h.app.DismissProjectSnapshot(ctx, scope.ProjectID, id)
	if err != nil {
		writeSnapshotError(c, err)
		return
	}
	writeJSON(c, consts.StatusOK, map[string]any{
		"project_id": scope.ProjectID,
		"snapshot":   entry,
	})
}

func bindSnapshotRestoreRequest(c *app.RequestContext) (snapshotRestoreRequest, bool) {
	var req snapshotRestoreRequest
	if len(c.Request.Body()) == 0 {
		return req, true
	}
	if err := c.BindJSON(&req); err != nil {
		writeErrorKey(c, consts.StatusBadRequest, "api.versions.invalidRestoreRequest")
		return snapshotRestoreRequest{}, false
	}
	return req, true
}

func writeSnapshotError(c *app.RequestContext, err error) {
	switch {
	case errors.Is(err, book.ErrVersionNotFound):
		writeError(c, consts.StatusNotFound, err.Error())
	case errors.Is(err, book.ErrVersionClean):
		writeErrorKey(c, consts.StatusBadRequest, "api.versions.noChanges")
	default:
		writeError(c, consts.StatusBadRequest, err.Error())
	}
}

func writeWorkspaceFSError(c *app.RequestContext, err error) {
	var fsErr *workspacefs.Error
	if errors.As(err, &fsErr) {
		status := consts.StatusInternalServerError
		switch fsErr.Code {
		case workspacefs.ErrorCodeNotFound:
			status = consts.StatusNotFound
		case workspacefs.ErrorCodeRevisionConflict, workspacefs.ErrorCodeConflict, workspacefs.ErrorCodeNoChange:
			status = consts.StatusConflict
		case workspacefs.ErrorCodeInvalidEdit:
			status = consts.StatusBadRequest
		}
		payload := map[string]any{"error": fsErr.Message, "code": fsErr.Code}
		if len(fsErr.Details) > 0 {
			payload["details"] = fsErr.Details
		}
		writeJSON(c, status, payload)
		return
	}
	var cmtErr *comments.Error
	if errors.As(err, &cmtErr) {
		status := consts.StatusInternalServerError
		switch cmtErr.Code {
		case comments.ErrorCodeNotFound:
			status = consts.StatusNotFound
		case comments.ErrorCodeConflict:
			status = consts.StatusConflict
		case comments.ErrorCodeInvalid:
			status = consts.StatusBadRequest
		}
		payload := map[string]any{"error": cmtErr.Message, "code": cmtErr.Code}
		if len(cmtErr.Details) > 0 {
			payload["details"] = cmtErr.Details
		}
		writeJSON(c, status, payload)
		return
	}
	writeError(c, consts.StatusInternalServerError, err.Error())
}
