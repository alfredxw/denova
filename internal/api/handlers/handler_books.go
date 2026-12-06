package handlers

import (
	"context"
	"denova/internal/analytics"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/url"
	"os"
	"os/user"
	"path"
	"strings"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/protocol/consts"

	bookapp "denova/internal/app/book"
	imageapp "denova/internal/app/image"
	appsettings "denova/internal/app/settings"
	"denova/internal/book"
	projectdomain "denova/internal/project"
)

const MaxBookCoverUploadBytes int64 = 16 * 1024 * 1024

// handleBooks GET /api/books — 返回当前 Nova 数据目录下实际存在的书籍工作目录。
func (h *Handlers) HandleBooks(ctx context.Context, c *app.RequestContext) {
	writeJSON(c, consts.StatusOK, map[string]interface{}{
		"books":     h.app.BookAssets().Books(),
		"sort_mode": h.app.BookAssets().SortMode(),
	})
}

// handleCreateBook POST /api/books/create — 创建新书籍工作区。
func (h *Handlers) HandleCreateBook(ctx context.Context, c *app.RequestContext) {
	var req struct {
		Structure   book.ChapterStructure `json:"structure"`
		Title       string                `json:"title"`
		Author      string                `json:"author,omitempty"`
		Description string                `json:"description,omitempty"`
	}
	if err := c.BindJSON(&req); err != nil {
		writeErrorKey(c, consts.StatusBadRequest, "api.common.invalidRequest")
		return
	}
	if req.Title == "" {
		writeErrorKey(c, consts.StatusBadRequest, "api.books.titleRequired")
		return
	}
	if req.Structure != "" && !req.Structure.Valid() {
		writeErrorKey(c, consts.StatusBadRequest, "api.bookStructure.invalid")
		return
	}
	req.Author = defaultBookAuthor(req.Author)
	layered, err := h.app.SettingsService().Snapshot(appsettings.Global())
	if err != nil {
		writeError(c, consts.StatusInternalServerError, err.Error())
		return
	}
	if layered.Paths.DenovaDir == "" {
		writeErrorKey(c, consts.StatusInternalServerError, "api.books.novaDirMissing")
		return
	}
	created, err := h.app.CreateBook(ctx, layered.Paths.DenovaDir, req.Title, req.Author, req.Description, req.Structure)
	if err != nil {
		status := consts.StatusInternalServerError
		if strings.Contains(err.Error(), "已存在") {
			status = consts.StatusConflict
		}
		writeError(c, status, err.Error())
		return
	}
	h.app.Analytics().ActionCompleted(analytics.BookCreated)
	writeJSON(c, consts.StatusOK, map[string]interface{}{
		"project_id": created.ProjectID,
		"workspace":  created.Workspace,
		"book_meta":  created.Meta,
	})
}

func defaultBookAuthor(author string) string {
	current, _ := user.Current()
	return resolveBookAuthor(author, current)
}

func resolveBookAuthor(author string, current *user.User) string {
	if author = strings.TrimSpace(author); author != "" {
		return author
	}
	if current != nil {
		if name := strings.TrimSpace(current.Name); name != "" {
			return name
		}
		if username := strings.TrimSpace(current.Username); username != "" {
			return username
		}
	}
	return "User"
}

// HandleBookCover GET /api/books/cover?path=... — 读取指定书籍固定封面。
func (h *Handlers) HandleBookCover(ctx context.Context, c *app.RequestContext) {
	path := string(c.Query("path"))
	if path == "" {
		writeErrorKey(c, consts.StatusBadRequest, "api.common.pathRequired")
		return
	}
	data, contentType, err := h.app.BookAssets().ReadCover(path)
	if err != nil {
		status := consts.StatusBadRequest
		if os.IsNotExist(err) {
			status = consts.StatusNotFound
		}
		writeError(c, status, err.Error())
		return
	}
	c.Data(consts.StatusOK, contentType, data)
}

// HandleBookCoverGenerate POST /api/books/cover/generate — 为指定书籍生成并应用封面。
func (h *Handlers) HandleBookCoverGenerate(ctx context.Context, c *app.RequestContext) {
	var req bookapp.CoverGenerateRequest
	if err := c.BindJSON(&req); err != nil {
		writeErrorKey(c, consts.StatusBadRequest, "api.common.invalidRequest")
		return
	}
	if req.Path == "" {
		writeErrorKey(c, consts.StatusBadRequest, "api.common.pathRequired")
		return
	}
	if strings.TrimSpace(req.Mode) == "agent" {
		meta, err := h.app.BookAssets().Info(req.Path)
		if err != nil {
			writeError(c, consts.StatusBadRequest, err.Error())
			return
		}
		projectID, err := h.app.BookAssets().ProjectIDForPath(req.Path)
		if err != nil {
			writeError(c, consts.StatusBadRequest, err.Error())
			return
		}
		source, err := json.Marshal(map[string]string{
			"title": meta.Title, "author": meta.Author, "description": meta.Description,
			"additional_user_requirements": strings.TrimSpace(req.Instruction),
		})
		if err != nil {
			writeError(c, consts.StatusInternalServerError, err.Error())
			return
		}
		agentResult, err := h.app.Images().GenerateProjectWithAgent(ctx, projectID, imageapp.AgentGenerateRequest{
			CommandID: req.CommandID, Purpose: "book_cover", SourceContext: string(source), ImagePresetID: req.ImagePresetID,
			SystemPrompt: "Generate exactly one vertical book-cover image grounded in the supplied book metadata. Do not generate text, titles, author names, watermarks, logos, UI panels, or QR codes.",
			AltText:      "Book cover: " + meta.Title,
		})
		if err != nil {
			writeError(c, consts.StatusBadRequest, err.Error())
			return
		}
		writeJSON(c, consts.StatusOK, agentResult.BookCover)
		return
	}
	result, err := h.app.BookAssets().GenerateCover(ctx, req)
	if err != nil {
		writeError(c, consts.StatusBadRequest, err.Error())
		return
	}
	writeJSON(c, consts.StatusOK, result)
}

// HandleBookCoverUpload POST /api/books/cover/upload — 上传并应用指定书籍固定封面。
func (h *Handlers) HandleBookCoverUpload(ctx context.Context, c *app.RequestContext) {
	path := strings.TrimSpace(string(c.FormValue("path")))
	if path == "" {
		writeErrorKey(c, consts.StatusBadRequest, "api.books.pathRequired")
		return
	}
	filename, data, ok := readBookCoverUpload(c)
	if !ok {
		return
	}
	result, err := h.app.BookAssets().UploadCover(path, filename, data)
	if err != nil {
		writeError(c, consts.StatusBadRequest, err.Error())
		return
	}
	writeJSON(c, consts.StatusOK, result)
}

// HandleBookExport handles GET /api/books/export?path=...&format=txt[&target=... | &from=...&to=...].
func (h *Handlers) HandleBookExport(ctx context.Context, c *app.RequestContext) {
	workspacePath := strings.TrimSpace(string(c.Query("path")))
	if workspacePath == "" {
		writeErrorKey(c, consts.StatusBadRequest, "api.books.pathQueryRequired")
		return
	}
	h.serveBookExport(ctx, c, "", workspacePath)
}

// HandleProjectBookExport handles GET /api/projects/:project_id/book/export?format=txt[&target=... | &from=...&to=...].
func (h *Handlers) HandleProjectBookExport(ctx context.Context, c *app.RequestContext) {
	scope, ok := requireProjectScope(c)
	if !ok {
		return
	}
	if scope.Type != projectdomain.TypeBook {
		writeErrorKey(c, consts.StatusBadRequest, "api.projectBook.bookRequired")
		return
	}
	h.serveBookExport(ctx, c, scope.ProjectID, scope.ContentRoot)
}

func (h *Handlers) serveBookExport(ctx context.Context, c *app.RequestContext, projectID, workspacePath string) {
	format := strings.TrimSpace(string(c.Query("format")))
	if format == "" {
		writeErrorKey(c, consts.StatusBadRequest, "api.books.exportFormatRequired")
		return
	}
	exportScope := book.TextExportScope{
		Target: strings.TrimSpace(string(c.Query("target"))),
		From:   strings.TrimSpace(string(c.Query("from"))),
		To:     strings.TrimSpace(string(c.Query("to"))),
	}

	result, err := h.app.BookAssets().Export(bookapp.BookExportRequest{
		Path:   workspacePath,
		Format: bookapp.BookExportFormat(format),
		Scope:  exportScope,
	})
	if err != nil {
		slog.WarnContext(ctx, "Book export failed",
			"project_id", projectID,
			"format", format,
			"target", exportScope.Target,
			"from", exportScope.From,
			"to", exportScope.To,
			"error", err,
		)
		switch {
		case errors.Is(err, bookapp.ErrUnsupportedBookExportFormat):
			writeErrorKey(c, consts.StatusBadRequest, "api.books.exportFormatUnsupported", "format", format)
		case errors.Is(err, book.ErrInvalidExportScope):
			writeErrorKey(c, consts.StatusBadRequest, "api.books.exportScopeInvalid")
		case errors.Is(err, book.ErrExportScopeNotFound):
			writeErrorKey(c, consts.StatusNotFound, "api.books.exportScopeNotFound")
		case errors.Is(err, book.ErrNoExportableChapters):
			if exportScope.IsScoped() {
				writeErrorKey(c, consts.StatusBadRequest, "api.books.exportNoChaptersInScope")
			} else {
				writeErrorKey(c, consts.StatusBadRequest, "api.books.exportNoChapters")
			}
		default:
			writeError(c, consts.StatusBadRequest, err.Error())
		}
		return
	}
	c.Response.Header.Set("Content-Disposition", attachmentContentDisposition(result.Filename))
	h.app.Analytics().ActionCompleted(analytics.ContentExported)
	c.Response.Header.Set("Cache-Control", "no-store")
	c.Data(consts.StatusOK, result.ContentType, result.Data)
}

func attachmentContentDisposition(filename string) string {
	fallback := asciiDownloadFilename(filename)
	encoded := strings.ReplaceAll(url.PathEscape(filename), "+", "%20")
	return `attachment; filename="` + fallback + `"; filename*=UTF-8''` + encoded
}

func asciiDownloadFilename(filename string) string {
	filename = strings.TrimSpace(filename)
	if filename == "" {
		return "book.txt"
	}
	ext := path.Ext(filename)
	stem := strings.TrimSuffix(filename, ext)
	var b strings.Builder
	for _, r := range stem {
		switch {
		case r == '\\' || r == '"':
			b.WriteByte('_')
		case r >= 0x20 && r <= 0x7e:
			b.WriteRune(r)
		}
	}
	asciiStem := strings.Trim(b.String(), " .-_")
	if asciiStem == "" {
		asciiStem = "book"
	}
	asciiExt := ".txt"
	if ext != "" && isSafeASCIIExt(ext) {
		asciiExt = ext
	}
	return asciiStem + asciiExt
}

func isSafeASCIIExt(ext string) bool {
	for _, r := range ext {
		if r < 0x21 || r > 0x7e || r == '\\' || r == '"' || r == '/' {
			return false
		}
	}
	return true
}

func readBookCoverUpload(c *app.RequestContext) (string, []byte, bool) {
	fileHeader, err := c.FormFile("file")
	if err != nil {
		writeErrorKey(c, consts.StatusBadRequest, "api.books.coverUploadRequired")
		return "", nil, false
	}
	if fileHeader.Size > MaxBookCoverUploadBytes {
		writeErrorKey(c, consts.StatusBadRequest, "api.books.coverTooLarge")
		return "", nil, false
	}

	file, err := fileHeader.Open()
	if err != nil {
		writeErrorKey(c, consts.StatusBadRequest, "api.books.coverReadFailed", "detail", err.Error())
		return "", nil, false
	}
	defer file.Close()

	data, err := io.ReadAll(io.LimitReader(file, MaxBookCoverUploadBytes+1))
	if err != nil {
		writeErrorKey(c, consts.StatusBadRequest, "api.books.coverReadFailed", "detail", err.Error())
		return "", nil, false
	}
	if int64(len(data)) > MaxBookCoverUploadBytes {
		writeErrorKey(c, consts.StatusBadRequest, "api.books.coverTooLarge")
		return "", nil, false
	}
	return fileHeader.Filename, data, true
}

// handleBookRemove POST /api/books/remove — 移除书籍记录，不删除磁盘目录。
func (h *Handlers) HandleBookRemove(ctx context.Context, c *app.RequestContext) {
	var req struct {
		Path string `json:"path"`
	}
	if err := c.BindJSON(&req); err != nil || req.Path == "" {
		writeErrorKey(c, consts.StatusBadRequest, "api.common.pathRequired")
		return
	}
	workspace, err := h.app.RemoveBook(req.Path)
	if err != nil {
		writeError(c, consts.StatusBadRequest, err.Error())
		return
	}
	writeJSON(c, consts.StatusOK, map[string]string{
		"message":   messageKey(c, "api.books.removed"),
		"workspace": workspace,
	})
}

// handleBookReorder POST /api/books/reorder — 保存书籍管理页自定义排序。
func (h *Handlers) HandleBookReorder(ctx context.Context, c *app.RequestContext) {
	var req struct {
		Paths []string `json:"paths"`
	}
	if err := c.BindJSON(&req); err != nil {
		writeErrorKey(c, consts.StatusBadRequest, "api.common.invalidRequest")
		return
	}
	if err := h.app.BookAssets().Reorder(req.Paths); err != nil {
		writeError(c, consts.StatusBadRequest, err.Error())
		return
	}
	writeJSON(c, consts.StatusOK, map[string]string{"message": messageKey(c, "api.books.reordered")})
}

// HandleBookSortMode POST /api/books/sort-mode — 切换书架与快捷入口共用的排序方式。
func (h *Handlers) HandleBookSortMode(ctx context.Context, c *app.RequestContext) {
	var req struct {
		Mode projectdomain.SortMode `json:"mode"`
	}
	if err := c.BindJSON(&req); err != nil {
		writeErrorKey(c, consts.StatusBadRequest, "api.common.invalidRequest")
		return
	}
	if err := h.app.BookAssets().SetSortMode(req.Mode); err != nil {
		writeError(c, consts.StatusBadRequest, err.Error())
		return
	}
	writeJSON(c, consts.StatusOK, map[string]string{"message": messageKey(c, "api.books.reordered")})
}

// handleBookInfo GET /api/books/info — 读取指定工作区的书籍元信息。
func (h *Handlers) HandleBookInfo(ctx context.Context, c *app.RequestContext) {
	path := string(c.Query("path"))
	if path == "" {
		writeErrorKey(c, consts.StatusBadRequest, "api.books.pathQueryRequired")
		return
	}
	meta, err := h.app.BookAssets().Info(path)
	if err != nil {
		writeError(c, consts.StatusBadRequest, err.Error())
		return
	}
	writeJSON(c, consts.StatusOK, meta)
}

// handleUpdateBookInfo PUT /api/books/info — 更新指定工作区的书籍元信息。
func (h *Handlers) HandleUpdateBookInfo(ctx context.Context, c *app.RequestContext) {
	var req struct {
		Path        string `json:"path"`
		Title       string `json:"title"`
		Author      string `json:"author"`
		Description string `json:"description"`
	}
	if err := c.BindJSON(&req); err != nil {
		writeErrorKey(c, consts.StatusBadRequest, "api.common.invalidRequest")
		return
	}
	if req.Path == "" {
		writeErrorKey(c, consts.StatusBadRequest, "api.books.pathRequired")
		return
	}
	meta, err := h.app.BookAssets().UpdateInfo(req.Path, req.Title, req.Author, req.Description)
	if err != nil {
		writeError(c, consts.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(c, consts.StatusOK, meta)
}
