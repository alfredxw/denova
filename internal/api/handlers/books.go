package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/user"
	"strconv"
	"strings"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/route"

	"denova/internal/agents/modelio"
	"denova/internal/agents/modeltask"
	"denova/internal/analytics"
	"denova/internal/api/sse"
	appsvc "denova/internal/app"
	bookapp "denova/internal/app/book"
	imageapp "denova/internal/app/image"
	projectbookapp "denova/internal/app/projectbook"
	"denova/internal/book"
	booklore "denova/internal/book/lore"
	projectdomain "denova/internal/project"
)

const MaxBookCoverUploadBytes int64 = 16 * 1024 * 1024

func scopedBook[T any](errKey string, fn func(context.Context, *app.RequestContext, projectdomain.Layout) (T, error)) app.HandlerFunc {
	return scoped(func(ctx context.Context, c *app.RequestContext, s projectdomain.Layout) {
		v, err := fn(ctx, c, s)
		respondProjectBook(c, v, err, errKey)
	})
}

func (h *Handlers) registerBooksRoutes(api, projects *route.RouterGroup) {
	b, ba := api.Group("/books"), h.app.BookAssets()
	b.GET("", func(_ context.Context, c *app.RequestContext) {
		writeJSON(c, 200, map[string]any{"books": ba.Books(), "sort_mode": ba.SortMode()})
	})
	b.POST("/create", h.handleCreateBook)
	b.GET("/cover", func(_ context.Context, c *app.RequestContext) {
		if p := string(c.Query("path")); p == "" {
			writeErrorKey(c, 400, "api.common.pathRequired")
		} else if data, ct, err := ba.ReadCover(p); err != nil {
			writeError(c, choose(os.IsNotExist(err), 404, 400), err.Error())
		} else {
			c.Data(200, ct, data)
		}
	})
	b.POST("/cover/generate", h.handleBookCoverGenerate)
	b.POST("/cover/upload", func(_ context.Context, c *app.RequestContext) {
		if p := strings.TrimSpace(string(c.FormValue("path"))); p == "" {
			writeErrorKey(c, 400, "api.books.pathRequired")
		} else if fn, data, ok := readUploadedFile(c, MaxBookCoverUploadBytes, "api.books.coverUploadRequired", "api.books.coverTooLarge", "api.books.coverReadFailed"); ok {
			res, err := ba.UploadCover(p, fn, data)
			respondJSON(c, res, err, 400)
		}
	})
	b.GET("/export", func(ctx context.Context, c *app.RequestContext) {
		if p, ok := requireQuery(c, "path", "api.books.pathQueryRequired"); ok {
			h.serveBookExport(ctx, c, "", p)
		}
	})
	b.POST("/remove", func(_ context.Context, c *app.RequestContext) {
		var req pathReq
		if c.BindJSON(&req) != nil || req.Path == "" {
			writeErrorKey(c, 400, "api.common.pathRequired")
		} else {
			ws, err := h.app.RemoveBook(req.Path)
			respondJSON(c, map[string]string{"message": messageKey(c, "api.books.removed"), "workspace": ws}, err, 400)
		}
	})
	b.POST("/reorder", bindCall("api.common.invalidRequest", 400, func(_ context.Context, c *app.RequestContext, req struct {
		Paths []string `json:"paths"`
	}) (any, error) {
		return map[string]string{"message": messageKey(c, "api.books.reordered")}, ba.Reorder(req.Paths)
	}))
	b.POST("/sort-mode", bindCall("api.common.invalidRequest", 400, func(_ context.Context, c *app.RequestContext, req struct {
		Mode projectdomain.SortMode `json:"mode"`
	}) (any, error) {
		return map[string]string{"message": messageKey(c, "api.books.reordered")}, ba.SetSortMode(req.Mode)
	}))
	b.GET("/info", func(_ context.Context, c *app.RequestContext) {
		if p := string(c.Query("path")); p == "" {
			writeErrorKey(c, 400, "api.books.pathQueryRequired")
		} else {
			meta, err := ba.Info(p)
			respondJSON(c, meta, err, 400)
		}
	})
	b.PUT("/info", func(_ context.Context, c *app.RequestContext) {
		if req, ok := bindJSON[bookInfoReq](c, "api.common.invalidRequest"); ok {
			if req.Path == "" {
				writeErrorKey(c, 400, "api.books.pathRequired")
			} else {
				meta, err := ba.UpdateInfo(req.Path, req.Title, req.Author, req.Description)
				respondJSON(c, meta, err, 500)
			}
		}
	})

	pb, pbSvc := projects.Group("/book"), h.app.ProjectBook()
	pb.GET("", scopedBook("api.projectBook.readFailed", func(ctx context.Context, _ *app.RequestContext, s projectdomain.Layout) (any, error) {
		return pbSvc.Snapshot(ctx, s.ProjectID)
	}))
	pb.GET("/tree", scopedBook("api.projectBook.readFailed", func(ctx context.Context, _ *app.RequestContext, s projectdomain.Layout) (any, error) {
		ws, tree, err := pbSvc.Tree(ctx, s.ProjectID)
		return map[string]any{"project_id": s.ProjectID, "workspace": ws, "tree": tree}, err
	}))
	pb.GET("/summary", scopedBook("api.workspace.summaryFailed", func(ctx context.Context, _ *app.RequestContext, s projectdomain.Layout) (any, error) {
		ws, sum, err := pbSvc.Summary(ctx, s.ProjectID)
		return map[string]any{"project_id": s.ProjectID, "workspace": ws, "summary": sum}, err
	}))
	pb.GET("/export", scoped(func(ctx context.Context, c *app.RequestContext, s projectdomain.Layout) {
		if s.Type != projectdomain.TypeBook {
			writeErrorKey(c, 400, "api.projectBook.bookRequired")
		} else {
			h.serveBookExport(ctx, c, s.ProjectID, s.ContentRoot)
		}
	}))
	pb.PATCH("/chapter-status", scopedBind("detail:", func(ctx context.Context, c *app.RequestContext, s projectdomain.Layout, req struct {
		Path      string `json:"path"`
		Confirmed bool   `json:"confirmed"`
	}) {
		if strings.TrimSpace(req.Path) == "" {
			writeErrorKey(c, 400, "api.workspace.chapterStatusPathRequired")
		} else {
			err := pbSvc.SetChapterConfirmed(ctx, s.ProjectID, req.Path, req.Confirmed)
			respondProjectBook(c, map[string]any{"project_id": s.ProjectID, "path": req.Path, "confirmed": req.Confirmed, "message": messageKey(c, "api.workspace.chapterStatusSaved")}, err, "api.workspace.chapterStatusFailed")
		}
	}))
	pb.POST("/structure/preview", scoped(h.handleBookStructure))
	pb.PUT("/structure", scoped(h.handleBookStructure))
	pb.POST("/chapters/insert", scopedBind("detail:", h.handleBookChapterInsert))
	pb.POST("/chapters/delete", scopedBind("detail:", h.handleBookChapterDelete))
	pb.POST("/chapters/renumber/preview", scopedBind("?detail:", h.handleBookChapterRenumber))
	pb.PUT("/chapters/renumber", scopedBind("?detail:", h.handleBookChapterRenumber))
	projects.POST("/inline-edit/stream", scoped(h.handleProjectInlineEditStream))
}

func (h *Handlers) handleCreateBook(ctx context.Context, c *app.RequestContext) {
	req, ok := bindJSON[struct {
		Structure   book.ChapterStructure `json:"structure"`
		Title       string                `json:"title"`
		Author      string                `json:"author,omitempty"`
		Description string                `json:"description,omitempty"`
	}](c, "api.common.invalidRequest")
	if !ok {
		return
	}
	if req.Title == "" {
		writeErrorKey(c, 400, "api.books.titleRequired")
		return
	}
	if req.Structure != "" && !req.Structure.Valid() {
		writeErrorKey(c, 400, "api.bookStructure.invalid")
		return
	}
	denovaDir, ok := h.requireDenovaDir(c)
	if !ok {
		return
	}
	current, _ := user.Current()
	if created, err := h.app.CreateBook(ctx, denovaDir, req.Title, resolveBookAuthor(req.Author, current), req.Description, req.Structure); err != nil {
		writeError(c, choose(strings.Contains(err.Error(), "已存在"), 409, 500), err.Error())
	} else {
		h.app.Analytics().ActionCompleted(analytics.BookCreated)
		writeJSON(c, 200, map[string]any{"project_id": created.ProjectID, "workspace": created.Workspace, "book_meta": created.Meta})
	}
}

type bookInfoReq struct {
	Path        string `json:"path"`
	Title       string `json:"title"`
	Author      string `json:"author"`
	Description string `json:"description"`
}

func resolveBookAuthor(author string, current *user.User) string {
	if author = strings.TrimSpace(author); author != "" {
		return author
	}
	if current != nil {
		if name := firstNonEmpty(current.Name, current.Username); name != "" {
			return name
		}
	}
	return "User"
}

func (h *Handlers) handleBookCoverGenerate(ctx context.Context, c *app.RequestContext) {
	req, ok := bindJSON[bookapp.CoverGenerateRequest](c, "api.common.invalidRequest")
	if !ok {
		return
	}
	if req.Path == "" {
		writeErrorKey(c, 400, "api.common.pathRequired")
		return
	}
	ba := h.app.BookAssets()
	if strings.TrimSpace(req.Mode) != "agent" {
		res, err := ba.GenerateCover(ctx, req)
		respondJSON(c, res, err, 400)
		return
	}
	meta, err := ba.Info(req.Path)
	if err != nil {
		writeError(c, 400, err.Error())
		return
	}
	projectID, err := ba.ProjectIDForPath(req.Path)
	if err != nil {
		writeError(c, 400, err.Error())
		return
	}
	source, _ := json.Marshal(map[string]string{
		"title": meta.Title, "author": meta.Author, "description": meta.Description,
		"additional_user_requirements": strings.TrimSpace(req.Instruction),
	})
	agentResult, err := h.app.Images().GenerateProjectWithAgent(ctx, projectID, imageapp.AgentGenerateRequest{
		CommandID: req.CommandID, Purpose: "book_cover", SourceContext: string(source), ImagePresetID: req.ImagePresetID,
		SystemPrompt: "Generate exactly one vertical book-cover image grounded in the supplied book metadata. Do not generate text, titles, author names, watermarks, logos, UI panels, or QR codes.",
		AltText:      "Book cover: " + meta.Title,
	})
	respondJSON(c, agentResult.BookCover, err, 400)
}

func (h *Handlers) serveBookExport(ctx context.Context, c *app.RequestContext, projectID, workspacePath string) {
	format, ok := requireQuery(c, "format", "api.books.exportFormatRequired")
	if !ok {
		return
	}
	scope := book.TextExportScope{Target: strings.TrimSpace(c.Query("target")), From: strings.TrimSpace(c.Query("from")), To: strings.TrimSpace(c.Query("to"))}
	res, err := h.app.BookAssets().Export(bookapp.BookExportRequest{Path: workspacePath, Format: bookapp.BookExportFormat(format), Scope: scope})
	if err != nil {
		slog.WarnContext(ctx, "Book export failed", "project_id", projectID, "format", format, "error", err)
		switch {
		case errors.Is(err, bookapp.ErrUnsupportedBookExportFormat):
			writeErrorKey(c, 400, "api.books.exportFormatUnsupported", "format", format)
		case errors.Is(err, book.ErrNoExportableChapters):
			writeErrorKey(c, 400, choose(scope.IsScoped(), "api.books.exportNoChaptersInScope", "api.books.exportNoChapters"))
		case !writeErrRules(c, err, []errRule{
			{400, "api.books.exportScopeInvalid", []error{book.ErrInvalidExportScope}},
			{404, "api.books.exportScopeNotFound", []error{book.ErrExportScopeNotFound}},
		}):
			writeError(c, 400, err.Error())
		}
		return
	}
	h.app.Analytics().ActionCompleted(analytics.ContentExported)
	writeAttachment(c, res.ContentType, res.Filename, res.Data)
}

func respondProjectBook[T any](c *app.RequestContext, val T, err error, fallbackKey string) {
	if err != nil {
		writeProjectBookError(c, err, fallbackKey)
	} else {
		writeJSON(c, 200, val)
	}
}

func writeProjectBookError(c *app.RequestContext, err error, fallbackKey string) {
	if errors.Is(err, booklore.ErrNameRequiredForID) {
		writeErrorKey(c, 400, "api.lore.nameRequiredForID")
		return
	}
	status := choose(errors.Is(err, os.ErrNotExist), 404, 400)
	if errors.Is(err, projectbookapp.ErrBookProjectRequired) {
		writeErrorKey(c, status, "api.projectBook.bookRequired")
	} else {
		writeErrorKey(c, status, fallbackKey, "detail", err.Error())
	}
}

var bookChaptersErrRules = []errRule{
	{400, "api.projectBook.bookRequired", []error{projectbookapp.ErrBookProjectRequired}},
	{409, "api.bookChapters.conflict", []error{book.ErrRenumberConflict}},
	{400, "api.bookChapters.invalidFormat", []error{book.ErrInvalidManuscriptFormat}},
	{400, "api.bookChapters.invalidTarget", []error{book.ErrInvalidManuscriptTarget}},
	{400, "api.bookChapters.unsupported", []error{book.ErrUnsupportedStructure}},
	{404, "api.projectFiles.notFound", []error{os.ErrNotExist}},
	{409, "api.workspace.targetExists", []error{os.ErrExist}},
}

func writeBookChaptersError(ctx context.Context, c *app.RequestContext, op, projectID string, err error) {
	slog.WarnContext(ctx, "Book chapter "+op+" failed", "project_id", projectID, "error", err)
	status, key := matchErrRule(err, bookChaptersErrRules, 500, "api.bookChapters.failed")
	writeErrorKey(c, status, key)
}

func preparePreviewOrApplyRevision(c *app.RequestContext, revision, conflictKey string) (string, bool) {
	if string(c.Method()) == "PUT" && revision == "" {
		writeErrorKey(c, 409, conflictKey)
		return "", false
	}
	if string(c.Method()) == "POST" {
		return "", true
	}
	return revision, true
}

func (h *Handlers) handleBookChapterInsert(ctx context.Context, c *app.RequestContext, scope projectdomain.Layout, in struct {
	Kind       book.ManuscriptItemKind `json:"kind"`
	Title      string                  `json:"title"`
	ParentPath string                  `json:"parent_path"`
	AnchorPath string                  `json:"anchor_path"`
	Position   book.InsertPosition     `json:"position"`
}) {
	if in.Kind == "" {
		in.Kind = book.ManuscriptItemChapter
	}
	if in.Position == "" {
		in.Position = book.InsertAppend
	}
	if !in.Kind.Valid() || !in.Position.Valid() {
		writeErrorKey(c, 400, "api.bookChapters.invalidTarget")
		return
	}
	if strings.TrimSpace(in.Title) == "" {
		writeErrorKey(c, 400, "api.bookChapters.titleRequired")
		return
	}
	opts := book.ManuscriptInsertOptions{
		Kind: in.Kind, Title: in.Title, ParentPath: in.ParentPath, AnchorPath: in.AnchorPath, Position: in.Position,
		Labels: book.OrdinalLabels{
			Chapter: func(o int) string { return messageKey(c, "api.bookChapters.chapterOrdinal", "order", strconv.Itoa(o)) },
			Section: func(o int) string { return messageKey(c, "api.bookChapters.sectionOrdinal", "order", strconv.Itoa(o)) },
		},
	}
	if res, err := h.app.InsertBookChapter(ctx, scope.ProjectID, opts, messageKey(c, "api.bookChapters.insertBackup")); err != nil {
		writeBookChaptersError(ctx, c, "insert", scope.ProjectID, err)
	} else {
		writeJSON(c, 200, map[string]any{"project_id": scope.ProjectID, "created_path": res.CreatedPath, "renames": res.Renames, "backup_id": res.BackupID})
	}
}

func (h *Handlers) handleBookChapterDelete(ctx context.Context, c *app.RequestContext, scope projectdomain.Layout, in struct {
	Path     string `json:"path"`
	Renumber bool   `json:"renumber"`
}) {
	if strings.TrimSpace(in.Path) == "" {
		writeErrorKey(c, 400, "api.bookChapters.invalidTarget")
		return
	}
	backupKey := choose(in.Renumber, "api.bookChapters.deleteRenumberBackup", "api.bookChapters.deleteBackup")
	if res, err := h.app.DeleteBookChapter(ctx, scope.ProjectID, in.Path, in.Renumber, messageKey(c, backupKey)); err != nil {
		writeBookChaptersError(ctx, c, "delete", scope.ProjectID, err)
	} else {
		writeJSON(c, 200, map[string]any{"project_id": scope.ProjectID, "deleted_path": res.DeletedPath, "renames": res.Renames, "backup_id": res.BackupID})
	}
}

func (h *Handlers) handleBookChapterRenumber(ctx context.Context, c *app.RequestContext, scope projectdomain.Layout, in struct {
	Mode     book.ChapterNumberingMode `json:"mode"`
	Revision string                    `json:"revision"`
}) {
	if !in.Mode.Valid() {
		writeErrorKey(c, 400, "api.bookChapters.invalidTarget")
	} else if rev, ok := preparePreviewOrApplyRevision(c, in.Revision, "api.bookChapters.conflict"); ok {
		if preview, backupID, err := h.app.BookChapterRenumber(ctx, scope.ProjectID, in.Mode, rev, messageKey(c, "api.bookChapters.renumberBackup")); err != nil {
			writeBookChaptersError(ctx, c, "renumber", scope.ProjectID, err)
		} else {
			payload := map[string]any{"project_id": scope.ProjectID, "structure": preview.Structure, "mode": preview.Mode, "revision": preview.Revision, "renames": preview.Renames}
			if backupID != "" {
				payload["backup_id"] = backupID
			}
			writeJSON(c, 200, payload)
		}
	}
}

func (h *Handlers) handleBookStructure(ctx context.Context, c *app.RequestContext, scope projectdomain.Layout) {
	var in struct {
		Structure book.ChapterStructure `json:"structure"`
		Revision  string                `json:"revision"`
	}
	if c.BindJSON(&in) != nil || !in.Structure.Valid() {
		writeErrorKey(c, 400, "api.bookStructure.invalid")
	} else if rev, ok := preparePreviewOrApplyRevision(c, in.Revision, "api.bookStructure.conflict"); ok {
		titles := book.StructureTitles{Volume: messageKey(c, "api.bookStructure.firstVolume"), Section: messageKey(c, "api.bookStructure.firstSection")}
		if preview, err := h.app.BookStructure(ctx, scope.ProjectID, in.Structure, rev, titles, messageKey(c, "api.bookStructure.backup")); err != nil {
			slog.WarnContext(ctx, "Book structure operation failed", "project_id", scope.ProjectID, "error", err)
			status, key := matchErrRule(err, []errRule{
				{400, "api.bookStructure.unsupported", []error{book.ErrUnsupportedStructure}},
				{409, "api.bookStructure.conflict", []error{book.ErrStructureConflict}},
			}, 500, "api.bookStructure.failed")
			writeErrorKey(c, status, key)
		} else {
			writeJSON(c, 200, preview)
		}
	}
}

func (h *Handlers) handleProjectInlineEditStream(ctx context.Context, c *app.RequestContext, layout projectdomain.Layout) {
	body, ok := bindStrict[struct {
		Mode           string   `json:"mode"`
		Instruction    string   `json:"instruction"`
		Selection      string   `json:"selection,omitempty"`
		Before         string   `json:"before,omitempty"`
		After          string   `json:"after,omitempty"`
		PreviousResult string   `json:"previous_result,omitempty"`
		LoreIDs        []string `json:"lore_ids,omitempty"`
		IncludeLore    *bool    `json:"include_lore,omitempty"`
		IncludeStyle   *bool    `json:"include_style,omitempty"`
		StoryID        string   `json:"story_id,omitempty"`
	}](c, "detail:api.inlineEdit.invalidRequest")
	if !ok {
		return
	}
	prepared, err := h.app.PrepareProjectInlineEdit(ctx, layout, appsvc.InlineEditInput{
		Mode: modeltask.InlineEditMode(body.Mode), Instruction: body.Instruction, Selection: body.Selection,
		Before: body.Before, After: body.After, PreviousResult: body.PreviousResult,
		LoreIDs: body.LoreIDs, IncludeLore: body.IncludeLore, IncludeStyle: body.IncludeStyle,
		StoryID: body.StoryID, Locale: requestLocale(c),
	})
	if err != nil {
		if !writeErrRules(c, err, []errRule{
			{400, "api.inlineEdit.invalidMode", []error{modeltask.ErrInlineEditInvalidMode}},
			{400, "api.inlineEdit.instructionRequired", []error{modeltask.ErrInlineEditInstructionRequired}},
			{400, "api.inlineEdit.selectionTooLong", []error{modeltask.ErrInlineEditSelectionTooLong}},
			{422, "api.inlineEdit.modelRequired", []error{modeltask.ErrInlineEditModelNotConfigured}},
		}) {
			writeErrorKey(c, 400, "api.inlineEdit.failed", "detail", err.Error())
		}
		return
	}
	localizer := requestLocalizer(c)
	streamCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	writer := sse.NewSubscriptionStream(ctx, c, cancel)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				slog.ErrorContext(streamCtx, "[api/inline-edit] stream panic recovered", "project_id", layout.ProjectID, "error", r)
				_ = writeSSE(writer, "error", map[string]string{"code": "api.inlineEdit.failed", "error": localizer.T("api.inlineEdit.failed", "detail", fmt.Sprint(r))})
			}
			cancel()
			_ = writer.Close()
		}()
		if writeSSE(writer, "meta", prepared.Meta) != nil {
			return
		}
		finalText, streamErr := h.app.StreamPreparedInlineEdit(streamCtx, prepared, func(delta string) error { return writeSSE(writer, "delta", map[string]string{"text": delta}) })
		if streamErr != nil {
			if errors.Is(streamErr, context.Canceled) || errors.Is(streamErr, io.ErrClosedPipe) || streamCtx.Err() != nil {
				return
			}
			slog.WarnContext(streamCtx, "[api/inline-edit] stream failed", "project_id", layout.ProjectID, "error", streamErr)
			code, msg := "api.inlineEdit.failed", localizer.T("api.inlineEdit.failed", "detail", streamErr.Error())
			if errors.Is(streamErr, modeltask.ErrInlineEditModelNotConfigured) {
				code, msg = "api.inlineEdit.modelRequired", localizer.T("api.inlineEdit.modelRequired")
			} else if modelio.ClassifyModelError(streamErr).Class == modelio.ModelErrorAuthentication {
				code, msg = "api.inlineEdit.authFailed", localizer.T("api.inlineEdit.authFailed", "detail", streamErr.Error())
			}
			_ = writeSSE(writer, "error", map[string]string{"code": code, "error": msg})
			return
		}
		_ = writeSSE(writer, "done", map[string]string{"text": finalText})
	}()
}
