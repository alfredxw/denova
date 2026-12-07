package handlers

import (
	"context"
	"errors"
	"os"
	"strings"

	"denova/internal/workspace/comments"
	workspacefs "denova/internal/workspace/fs"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/protocol/consts"
)

// HandleCommentsList returns pending (or all) unified review comments for a Project.
func (h *Handlers) HandleCommentsList(ctx context.Context, c *app.RequestContext) {
	scope, ok := requireProjectScope(c)
	if !ok {
		return
	}
	filter := comments.Filter{
		Kind:            c.Query("kind"),
		Path:            c.Query("path"),
		LoreID:          c.Query("lore_id"),
		SnapshotID:      c.Query("snapshot_id"),
		SessionID:       c.Query("session_id"),
		IncludeConsumed: isTruthyQueryFlag(c.Query("include_consumed")),
	}
	var items []comments.Comment
	workspace, err := h.app.WithProjectComments(ctx, scope.ProjectID, func(store *comments.Service, _ comments.SnapshotResolver) error {
		items = store.List(filter)
		return nil
	})
	if err != nil {
		writeCommentError(c, err)
		return
	}
	writeJSON(c, consts.StatusOK, map[string]any{
		"project_id": scope.ProjectID,
		"workspace":  workspace,
		"comments":   items,
	})
}

// HandleCommentCreate creates one review comment against a file, lore item, or snapshot diff side.
func (h *Handlers) HandleCommentCreate(ctx context.Context, c *app.RequestContext) {
	scope, ok := requireProjectScope(c)
	if !ok {
		return
	}
	var req comments.AddRequest
	if err := c.BindJSON(&req); err != nil {
		writeErrorKey(c, consts.StatusBadRequest, "api.common.invalidRequestWithDetail", "detail", err.Error())
		return
	}
	var (
		created comments.Comment
		all     []comments.Comment
	)
	workspace, err := h.app.WithProjectComments(ctx, scope.ProjectID, func(store *comments.Service, resolver comments.SnapshotResolver) error {
		resolved, resolveErr := resolver.ResolveTarget(ctx, req.Target)
		if resolveErr != nil {
			return resolveErr
		}
		req.Target = resolved.Target
		var addErr error
		created, addErr = store.Add(req, &resolved.Snapshot)
		if addErr != nil {
			return addErr
		}
		all = store.List(comments.Filter{})
		return nil
	})
	if err != nil {
		writeCommentError(c, err)
		return
	}
	writeJSON(c, consts.StatusCreated, map[string]any{
		"project_id": scope.ProjectID,
		"workspace":  workspace,
		"comment":    created,
		"comments":   all,
	})
}

// HandleCommentUpdate edits an existing unconsumed review comment.
func (h *Handlers) HandleCommentUpdate(ctx context.Context, c *app.RequestContext) {
	scope, ok := requireProjectScope(c)
	if !ok {
		return
	}
	var req struct {
		Body string `json:"body"`
	}
	if err := c.BindJSON(&req); err != nil {
		writeErrorKey(c, consts.StatusBadRequest, "api.common.invalidRequestWithDetail", "detail", err.Error())
		return
	}
	id := strings.TrimSpace(c.Param("id"))
	var (
		updated comments.Comment
		all     []comments.Comment
	)
	workspace, err := h.app.WithProjectComments(ctx, scope.ProjectID, func(store *comments.Service, _ comments.SnapshotResolver) error {
		var uErr error
		updated, uErr = store.Update(id, req.Body)
		if uErr != nil {
			return uErr
		}
		all = store.List(comments.Filter{})
		return nil
	})
	if err != nil {
		writeCommentError(c, err)
		return
	}
	writeJSON(c, consts.StatusOK, map[string]any{
		"project_id": scope.ProjectID,
		"workspace":  workspace,
		"comment":    updated,
		"comments":   all,
	})
}

// HandleCommentDelete permanently removes a review comment.
func (h *Handlers) HandleCommentDelete(ctx context.Context, c *app.RequestContext) {
	scope, ok := requireProjectScope(c)
	if !ok {
		return
	}
	id := strings.TrimSpace(c.Param("id"))
	var (
		deleted comments.Comment
		all     []comments.Comment
	)
	workspace, err := h.app.WithProjectComments(ctx, scope.ProjectID, func(store *comments.Service, _ comments.SnapshotResolver) error {
		var dErr error
		deleted, dErr = store.Delete(id)
		if dErr != nil {
			return dErr
		}
		all = store.List(comments.Filter{})
		return nil
	})
	if err != nil {
		writeCommentError(c, err)
		return
	}
	writeJSON(c, consts.StatusOK, map[string]any{
		"project_id": scope.ProjectID,
		"workspace":  workspace,
		"comment":    deleted,
		"comments":   all,
	})
}

func writeCommentError(c *app.RequestContext, err error) {
	var cmtErr *comments.Error
	var fsErr *workspacefs.Error
	if errors.As(err, &cmtErr) || errors.As(err, &fsErr) {
		writeWorkspaceFSError(c, err)
		return
	}
	if errors.Is(err, os.ErrNotExist) {
		writeJSON(c, consts.StatusNotFound, map[string]any{"error": err.Error(), "code": comments.ErrorCodeNotFound})
		return
	}
	writeErrorKey(c, consts.StatusBadRequest, "api.projectBook.reviewFailed", "detail", err.Error())
}
