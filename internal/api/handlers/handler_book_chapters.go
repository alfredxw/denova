package handlers

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"strconv"
	"strings"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/protocol/consts"

	projectbookapp "denova/internal/app/projectbook"
	"denova/internal/book"
)

func (h *Handlers) HandleBookChapterInsert(ctx context.Context, c *app.RequestContext) {
	scope, ok := requireProjectScope(c)
	if !ok {
		return
	}
	var input struct {
		Kind       book.ManuscriptItemKind `json:"kind"`
		Title      string                  `json:"title"`
		ParentPath string                  `json:"parent_path"`
		AnchorPath string                  `json:"anchor_path"`
		Position   book.InsertPosition     `json:"position"`
	}
	if err := c.BindJSON(&input); err != nil {
		writeErrorKey(c, consts.StatusBadRequest, "api.common.invalidRequestWithDetail", "detail", err.Error())
		return
	}
	if input.Kind == "" {
		input.Kind = book.ManuscriptItemChapter
	}
	if input.Position == "" {
		input.Position = book.InsertAppend
	}
	if !input.Kind.Valid() || !input.Position.Valid() {
		writeErrorKey(c, consts.StatusBadRequest, "api.bookChapters.invalidTarget")
		return
	}
	if strings.TrimSpace(input.Title) == "" {
		writeErrorKey(c, consts.StatusBadRequest, "api.bookChapters.titleRequired")
		return
	}

	opts := book.ManuscriptInsertOptions{
		Kind:       input.Kind,
		Title:      input.Title,
		ParentPath: input.ParentPath,
		AnchorPath: input.AnchorPath,
		Position:   input.Position,
		Labels: book.OrdinalLabels{
			Chapter: func(order int) string {
				return messageKey(c, "api.bookChapters.chapterOrdinal", "order", strconv.Itoa(order))
			},
			Section: func(order int) string {
				return messageKey(c, "api.bookChapters.sectionOrdinal", "order", strconv.Itoa(order))
			},
		},
	}
	result, err := h.app.InsertBookChapter(ctx, scope.ProjectID, opts, messageKey(c, "api.bookChapters.insertBackup"))
	if err != nil {
		slog.WarnContext(ctx, "Book chapter insert failed", "project_id", scope.ProjectID, "kind", input.Kind, "position", input.Position, "anchor", input.AnchorPath, "error", err)
		writeBookChaptersError(c, err)
		return
	}
	writeJSON(c, consts.StatusOK, map[string]any{
		"project_id":   scope.ProjectID,
		"created_path": result.CreatedPath,
		"renames":      result.Renames,
		"backup_id":    result.BackupID,
	})
}

func (h *Handlers) HandleBookChapterDelete(ctx context.Context, c *app.RequestContext) {
	scope, ok := requireProjectScope(c)
	if !ok {
		return
	}
	var input struct {
		Path     string `json:"path"`
		Renumber bool   `json:"renumber"`
	}
	if err := c.BindJSON(&input); err != nil {
		writeErrorKey(c, consts.StatusBadRequest, "api.common.invalidRequestWithDetail", "detail", err.Error())
		return
	}
	if strings.TrimSpace(input.Path) == "" {
		writeErrorKey(c, consts.StatusBadRequest, "api.bookChapters.invalidTarget")
		return
	}
	backupKey := "api.bookChapters.deleteBackup"
	if input.Renumber {
		backupKey = "api.bookChapters.deleteRenumberBackup"
	}
	result, err := h.app.DeleteBookChapter(ctx, scope.ProjectID, input.Path, input.Renumber, messageKey(c, backupKey))
	if err != nil {
		slog.WarnContext(ctx, "Book chapter delete failed", "project_id", scope.ProjectID, "path", input.Path, "renumber", input.Renumber, "error", err)
		writeBookChaptersError(c, err)
		return
	}
	writeJSON(c, consts.StatusOK, map[string]any{
		"project_id":   scope.ProjectID,
		"deleted_path": result.DeletedPath,
		"renames":      result.Renames,
		"backup_id":    result.BackupID,
	})
}

func (h *Handlers) HandleBookChapterRenumber(ctx context.Context, c *app.RequestContext) {
	scope, ok := requireProjectScope(c)
	if !ok {
		return
	}
	var input struct {
		Mode     book.ChapterNumberingMode `json:"mode"`
		Revision string                    `json:"revision"`
	}
	if len(c.Request.Body()) > 0 {
		if err := c.BindJSON(&input); err != nil {
			writeErrorKey(c, consts.StatusBadRequest, "api.common.invalidRequestWithDetail", "detail", err.Error())
			return
		}
	}
	if !input.Mode.Valid() {
		writeErrorKey(c, consts.StatusBadRequest, "api.bookChapters.invalidTarget")
		return
	}
	if string(c.Method()) == "PUT" && input.Revision == "" {
		writeErrorKey(c, consts.StatusConflict, "api.bookChapters.conflict")
		return
	}
	if string(c.Method()) == "POST" {
		input.Revision = ""
	}
	preview, backupID, err := h.app.BookChapterRenumber(ctx, scope.ProjectID, input.Mode, input.Revision, messageKey(c, "api.bookChapters.renumberBackup"))
	if err != nil {
		slog.WarnContext(ctx, "Book chapter renumber failed", "project_id", scope.ProjectID, "mode", input.Mode, "error", err)
		writeBookChaptersError(c, err)
		return
	}
	payload := map[string]any{
		"project_id": scope.ProjectID,
		"structure":  preview.Structure,
		"mode":       preview.Mode,
		"revision":   preview.Revision,
		"renames":    preview.Renames,
	}
	if backupID != "" {
		payload["backup_id"] = backupID
	}
	writeJSON(c, consts.StatusOK, payload)
}

func writeBookChaptersError(c *app.RequestContext, err error) {
	switch {
	case errors.Is(err, projectbookapp.ErrBookProjectRequired):
		writeErrorKey(c, consts.StatusBadRequest, "api.projectBook.bookRequired")
	case errors.Is(err, book.ErrRenumberConflict):
		writeErrorKey(c, consts.StatusConflict, "api.bookChapters.conflict")
	case errors.Is(err, book.ErrInvalidManuscriptFormat):
		writeErrorKey(c, consts.StatusBadRequest, "api.bookChapters.invalidFormat")
	case errors.Is(err, book.ErrInvalidManuscriptTarget):
		writeErrorKey(c, consts.StatusBadRequest, "api.bookChapters.invalidTarget")
	case errors.Is(err, book.ErrUnsupportedStructure):
		writeErrorKey(c, consts.StatusBadRequest, "api.bookChapters.unsupported")
	case errors.Is(err, os.ErrNotExist):
		writeErrorKey(c, consts.StatusNotFound, "api.projectFiles.notFound")
	case errors.Is(err, os.ErrExist):
		writeErrorKey(c, consts.StatusConflict, "api.workspace.targetExists")
	default:
		writeErrorKey(c, consts.StatusInternalServerError, "api.bookChapters.failed")
	}
}
