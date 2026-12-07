package handlers

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/protocol/consts"

	projectfilesapp "denova/internal/app/projectfiles"
	projectdomain "denova/internal/project"
	workspacefs "denova/internal/workspace/fs"
)

func (h *Handlers) HandleProjectFileTreeResolve(ctx context.Context, c *app.RequestContext) {
	scope, ok := requireProjectScope(c)
	if !ok {
		return
	}
	var request projectfilesapp.TreeResolveRequest
	if err := c.BindJSON(&request); err != nil || len(request.Targets) == 0 {
		writeErrorKey(c, consts.StatusBadRequest, "api.projectFiles.resolveTargetsRequired")
		return
	}
	response, err := h.app.ProjectFiles().ResolveTree(ctx, scope.ProjectID, request)
	if err != nil {
		writeProjectFilesError(c, err, "api.projectFiles.resolveFailed")
		return
	}
	for index := range response.Results {
		if !response.Results[index].OK {
			response.Results[index].Error = projectFileTreeResolveMessage(c, response.Results[index].Code, response.Results[index].Error)
		}
	}
	writeJSON(c, consts.StatusOK, response)
}

func (h *Handlers) HandleProjectFileRead(ctx context.Context, c *app.RequestContext) {
	scope, ok := requireProjectScope(c)
	if !ok {
		return
	}
	path := strings.TrimSpace(c.Query("path"))
	if path == "" {
		writeErrorKey(c, consts.StatusBadRequest, "api.workspace.pathMissing")
		return
	}
	document, err := h.app.ProjectFiles().ReadFile(ctx, scope.ProjectID, path)
	if err != nil {
		var changeErr *workspacefs.Error
		notFound := os.IsNotExist(err) || (errors.As(err, &changeErr) && changeErr.Code == workspacefs.ErrorCodeNotFound)
		// Optional reads retain path validation and Project scoping, but represent
		// an expected missing configuration file as data instead of a noisy 404.
		if strings.EqualFold(strings.TrimSpace(c.Query("optional")), "true") && notFound {
			writeJSON(c, consts.StatusOK, map[string]any{
				"project_id": scope.ProjectID,
				"path":       path,
				"found":      false,
			})
			return
		}
		writeProjectFilesError(c, err, "api.projectFiles.readFailed")
		return
	}
	if strings.EqualFold(strings.TrimSpace(c.Query("optional")), "true") {
		writeJSON(c, consts.StatusOK, map[string]any{
			"project_id": document.ProjectID,
			"path":       document.Path,
			"found":      true,
			"document":   document,
		})
		return
	}
	writeJSON(c, consts.StatusOK, document)
}

func (h *Handlers) HandleProjectFileAsset(ctx context.Context, c *app.RequestContext) {
	scope, ok := requireProjectScope(c)
	if !ok {
		return
	}
	path := strings.TrimSpace(c.Query("path"))
	if path == "" {
		writeErrorKey(c, consts.StatusBadRequest, "api.workspace.pathMissing")
		return
	}
	data, contentType, err := h.app.ProjectFiles().ReadAsset(ctx, scope.ProjectID, path)
	if err != nil {
		writeProjectFilesError(c, err, "api.projectFiles.readFailed")
		return
	}
	c.Response.Header.Set("Cache-Control", "no-cache")
	c.Response.Header.Set("X-Content-Type-Options", "nosniff")
	c.Response.Header.Set("Accept-Ranges", "bytes")
	if requested := c.Request.Header.Peek("Range"); len(requested) > 0 {
		start, end, err := app.ParseByteRange(requested, len(data))
		if err != nil {
			c.Response.Header.Set("Content-Range", fmt.Sprintf("bytes */%d", len(data)))
			c.SetStatusCode(consts.StatusRequestedRangeNotSatisfiable)
			return
		}
		c.Response.Header.SetContentRange(start, end, len(data))
		c.Data(consts.StatusPartialContent, contentType, data[start:end+1])
		return
	}
	c.Data(consts.StatusOK, contentType, data)
}

func (h *Handlers) HandleProjectFileSave(ctx context.Context, c *app.RequestContext) {
	scope, ok := requireProjectScope(c)
	if !ok {
		return
	}
	var request projectfilesapp.SaveRequest
	if err := c.BindJSON(&request); err != nil || strings.TrimSpace(request.Path) == "" {
		writeErrorKey(c, consts.StatusBadRequest, "api.workspace.pathContentRequired")
		return
	}
	result, err := h.app.ProjectFiles().SaveFile(ctx, scope.ProjectID, request)
	if err != nil {
		writeProjectFilesError(c, err, "api.projectFiles.saveFailed")
		return
	}
	if result.Changed && scope.Type == projectdomain.TypeBook && strings.HasPrefix(result.Path, "chapters/") && strings.HasSuffix(strings.ToLower(result.Path), ".md") {
		h.app.Analytics().ContentEdited()
	}
	writeJSON(c, consts.StatusOK, map[string]any{
		"project_id": result.ProjectID,
		"path":       result.Path,
		"revision":   result.Revision,
		"changed":    result.Changed,
		"message":    messageKey(c, "api.projectFiles.saved"),
	})
}

func (h *Handlers) HandleProjectFileOperations(ctx context.Context, c *app.RequestContext) {
	scope, ok := requireProjectScope(c)
	if !ok {
		return
	}
	var request struct {
		Operations []projectfilesapp.Operation `json:"operations"`
	}
	if err := c.BindJSON(&request); err != nil || len(request.Operations) == 0 {
		writeErrorKey(c, consts.StatusBadRequest, "api.projectFiles.operationsRequired")
		return
	}
	results, err := h.app.ProjectFiles().ApplyOperations(ctx, scope.ProjectID, request.Operations)
	if err != nil {
		writeProjectFilesError(c, err, "api.projectFiles.operationFailed")
		return
	}
	items := make([]map[string]any, 0, len(results))
	for _, result := range results {
		item := map[string]any{
			"id":   result.ID,
			"kind": result.Kind,
			"ok":   result.OK,
			"path": result.Path,
		}
		if !result.OK {
			item["code"] = result.Code
			item["error"] = projectFileOperationMessage(c, result.Code, result.Error)
		}
		items = append(items, item)
	}
	writeJSON(c, consts.StatusOK, map[string]any{"project_id": scope.ProjectID, "results": items})
}

func writeProjectFilesError(c *app.RequestContext, err error, fallbackKey string) {
	status := consts.StatusBadRequest
	code := "project_files_error"
	details := map[string]any(nil)
	message := messageKey(c, fallbackKey, "detail", err.Error())
	if os.IsNotExist(err) {
		status = consts.StatusNotFound
		code = workspacefs.ErrorCodeNotFound
		message = messageKey(c, "api.projectFiles.notFound")
	}
	var changeErr *workspacefs.Error
	if errors.As(err, &changeErr) {
		code = changeErr.Code
		details = changeErr.Details
		switch changeErr.Code {
		case workspacefs.ErrorCodeNotFound:
			status = consts.StatusNotFound
			message = messageKey(c, "api.projectFiles.notFound")
		case workspacefs.ErrorCodeRevisionConflict:
			status = consts.StatusConflict
			message = messageKey(c, "api.workspace.fileRevisionConflict")
		case workspacefs.ErrorCodeConflict:
			status = consts.StatusConflict
		case workspacefs.ErrorCodeInvalidEdit:
			status = consts.StatusBadRequest
		default:
			status = consts.StatusInternalServerError
		}
	}
	payload := map[string]any{"error": message, "code": code}
	if len(details) > 0 {
		payload["details"] = details
	}
	writeJSON(c, status, payload)
}

func projectFileOperationMessage(c *app.RequestContext, code, detail string) string {
	switch code {
	case "target_exists":
		return messageKey(c, "api.workspace.targetExists")
	case "symlink_path":
		return messageKey(c, "api.projectFiles.symlinkPath")
	case workspacefs.ErrorCodeNotFound:
		return messageKey(c, "api.projectFiles.notFound")
	default:
		return messageKey(c, "api.projectFiles.operationFailed", "detail", detail)
	}
}

func projectFileTreeResolveMessage(c *app.RequestContext, code, detail string) string {
	switch code {
	case "not_found":
		return messageKey(c, "api.projectFiles.notFound")
	case "not_directory":
		return messageKey(c, "api.projectFiles.notDirectory")
	case "cursor_stale":
		return messageKey(c, "api.projectFiles.cursorStale")
	case "invalid_cursor":
		return messageKey(c, "api.projectFiles.invalidCursor")
	case "invalid_path":
		return messageKey(c, "api.projectFiles.invalidPath")
	case "budget_exhausted":
		return messageKey(c, "api.projectFiles.budgetExhausted")
	default:
		return messageKey(c, "api.projectFiles.resolveFailed", "detail", detail)
	}
}
