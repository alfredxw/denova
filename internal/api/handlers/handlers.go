package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/route"

	"denova/internal/api/sse"
	novaApp "denova/internal/app"
	appsettings "denova/internal/app/settings"
	"denova/internal/concurrency"
	"denova/internal/hostdialog"
	"denova/internal/i18n"
	"denova/internal/observability"
	projectdomain "denova/internal/project"
	"denova/internal/speech"
	"denova/internal/workspace/comments"
	workspacefs "denova/internal/workspace/fs"
)

const projectScopeContextKey = "denova.project.scope"

// Handlers owns HTTP request handlers and adapts requests to application services.
type Handlers struct {
	app             *novaApp.App
	directoryPicker hostdialog.DirectoryPicker
	pathRevealer    hostdialog.PathRevealer
	speechRequests  speech.Requests
}

// New creates a handler set bound to one application runtime.
func New(application *novaApp.App) *Handlers {
	return &Handlers{app: application, directoryPicker: hostdialog.NewDirectoryPicker(), pathRevealer: hostdialog.NewPathRevealer()}
}

// RegisterRoutes mounts all API endpoints onto api (/api) and projects (/api/projects/:project_id).
func (h *Handlers) RegisterRoutes(api, projects *route.RouterGroup, local app.HandlerFunc) {
	h.registerResourceRoutes(api, projects, local)
	h.registerAgentRuntimeRoutes(api, projects)
	h.registerAgentChatRoutes(api, projects)
	h.registerBooksRoutes(api, projects)
	h.registerImportRoutes(api, projects)
	h.registerWorkspaceRoutes(api, projects, local)
	h.registerInteractiveRoutes(api, projects)
	h.registerSettingsRoutes(api, projects)
	h.registerSystemRoutes(api, projects)
}

func scoped(fn func(context.Context, *app.RequestContext, projectdomain.Layout)) app.HandlerFunc {
	return func(ctx context.Context, c *app.RequestContext) {
		if scope, ok := requireProjectScope(c); ok {
			fn(ctx, c, scope)
		}
	}
}
func scopedBind[Req any](errKey string, fn func(context.Context, *app.RequestContext, projectdomain.Layout, Req)) app.HandlerFunc {
	return scoped(func(ctx context.Context, c *app.RequestContext, s projectdomain.Layout) {
		if req, ok := bindJSON[Req](c, errKey); ok {
			fn(ctx, c, s, req)
		}
	})
}
func callJSON[T any](errStatus int, fn func(context.Context, *app.RequestContext) (T, error)) app.HandlerFunc {
	return func(ctx context.Context, c *app.RequestContext) {
		v, err := fn(ctx, c)
		respondJSON(c, v, err, errStatus)
	}
}
func callOK(fn func(context.Context, *app.RequestContext) error) app.HandlerFunc {
	return func(ctx context.Context, c *app.RequestContext) { respondStatusOK(c, fn(ctx, c)) }
}
func bindCall[Req, Res any](errKey string, errStatus int, fn func(context.Context, *app.RequestContext, Req) (Res, error)) app.HandlerFunc {
	return func(ctx context.Context, c *app.RequestContext) {
		if req, ok := bindJSON[Req](c, errKey); ok {
			v, err := fn(ctx, c, req)
			respondJSON(c, v, err, errStatus)
		}
	}
}
func bindOK[Req any](errKey string, fn func(context.Context, *app.RequestContext, Req) error) app.HandlerFunc {
	return func(ctx context.Context, c *app.RequestContext) {
		if req, ok := bindJSON[Req](c, errKey); ok {
			respondStatusOK(c, fn(ctx, c, req))
		}
	}
}

type pathReq struct {
	Path string `json:"path"`
}

// ProjectScopeMiddleware resolves and leases every /projects/:project_id request once.
func (h *Handlers) ProjectScopeMiddleware(ctx context.Context, c *app.RequestContext) {
	pid := strings.TrimSpace(c.Param("project_id"))
	if pid == "" {
		abortProjectScopeError(c, 400, "api.project.idRequired")
		return
	}
	if projectdomain.ValidateID(pid) != nil {
		abortProjectScopeError(c, 400, "api.project.idInvalid")
		return
	}
	op, err := h.app.AcquireProjectOperation(ctx, pid)
	if err != nil {
		slog.WarnContext(context.Background(), "[handlers] project scope resolution failed", "project_id", pid, "error", err)
		status, key := matchErrRule(err, projectScopeErrRules, 500, "api.project.resolveFailed")
		abortProjectScopeError(c, status, key)
		return
	}
	defer op.Release()
	layout := op.Layout()
	c.Set(projectScopeContextKey, layout)
	slog.DebugContext(op.Context(), "[handlers] resolved project scope", "project_id", layout.ProjectID, "project_type", layout.Type)
	c.Next(op.Context())
}

var projectScopeErrRules = []errRule{
	{404, "api.project.notFound", []error{projectdomain.ErrNotFound}},
	{409, "api.project.archived", []error{projectdomain.ErrArchived}},
	{409, "api.project.unavailable", []error{projectdomain.ErrUnavailable}},
	{409, "api.project.transitioning", []error{novaApp.ErrWorkspaceTransition, concurrency.ErrClosing, concurrency.ErrClosed}},
}

func projectScope(c *app.RequestContext) projectdomain.Layout {
	if c != nil {
		if layout, ok := c.Value(projectScopeContextKey).(projectdomain.Layout); ok {
			return layout
		}
	}
	return projectdomain.Layout{}
}

func requireProjectScope(c *app.RequestContext) (projectdomain.Layout, bool) {
	if layout := projectScope(c); strings.TrimSpace(layout.ProjectID) != "" {
		return layout, true
	}
	abortProjectScopeError(c, 500, "api.project.scopeMissing")
	return projectdomain.Layout{}, false
}

func abortProjectScopeError(c *app.RequestContext, status int, key string) {
	c.AbortWithStatusJSON(status, map[string]string{"error": messageKey(c, key)})
}

func decodeStrictJSONRequest(data []byte, target any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(target); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("unexpected trailing JSON value")
		}
		return err
	}
	return nil
}

// bindJSON binds JSON body; errKey="" writes raw err.Error(), "detail:<key>" includes detail,
// and plain "<key>" writes localized key. Prefix "?" allows empty request bodies.
func bindJSON[T any](c *app.RequestContext, errKey string) (T, bool) {
	return bindBody[T](c, errKey, false)
}
func bindStrict[T any](c *app.RequestContext, errKey string) (T, bool) {
	return bindBody[T](c, errKey, true)
}

func bindBody[T any](c *app.RequestContext, errKey string, strict bool) (T, bool) {
	var body T
	if !strict {
		if rest, opt := strings.CutPrefix(errKey, "?"); opt {
			errKey = rest
			if len(c.Request.Body()) == 0 {
				return body, true
			}
		}
	}
	var err error
	if strict {
		err = decodeStrictJSONRequest(c.Request.Body(), &body)
	} else {
		err = c.BindJSON(&body)
	}
	if err == nil {
		return body, true
	}
	if errKey == "" {
		writeError(c, 400, err.Error())
	} else if rest, ok := strings.CutPrefix(errKey, "detail:"); ok {
		writeErrorKey(c, 400, firstNonEmpty(rest, "api.common.invalidRequestWithDetail"), "detail", err.Error())
	} else {
		writeErrorKey(c, 400, errKey)
	}
	return body, false
}

func queryInt(c *app.RequestContext, name string, fallback, minVal, maxVal int, clampMax bool, errKey string) (int, bool) {
	raw := strings.TrimSpace(c.Query(name))
	if raw == "" {
		return fallback, true
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v < minVal || (maxVal > 0 && !clampMax && v > maxVal) {
		writeErrorKey(c, 400, errKey)
		return 0, false
	}
	if clampMax && maxVal > 0 && v > maxVal {
		return maxVal, true
	}
	return v, true
}

func requireQuery(c *app.RequestContext, name, errKey string) (string, bool) {
	if v := strings.TrimSpace(c.Query(name)); v != "" {
		return v, true
	}
	writeErrorKey(c, 400, errKey)
	return "", false
}

func isTruthyQueryFlag(raw string) bool { return raw == "1" || raw == "true" }

func choose[T any](cond bool, t, f T) T {
	if cond {
		return t
	}
	return f
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func writeJSON(c *app.RequestContext, code int, obj any) { c.JSON(code, obj) }
func writeError(c *app.RequestContext, code int, msg string) {
	c.JSON(code, map[string]string{"error": msg})
}
func respondJSON[T any](c *app.RequestContext, value T, err error, errStatus int) {
	if err != nil {
		writeError(c, errStatus, err.Error())
	} else {
		c.JSON(200, value)
	}
}
func respondStatusOK(c *app.RequestContext, err error) {
	respondJSON(c, map[string]string{"status": "ok"}, err, 400)
}

type agentRuntimeErrorResponse struct {
	Error   string         `json:"error"`
	Code    string         `json:"code"`
	Details map[string]any `json:"details,omitempty"`
}

func writeAgentRuntimeError(c *app.RequestContext, status int, code, message string, details map[string]any) {
	if detail, ok := details["detail"].(string); ok {
		details["detail"] = observability.DiagnosticText(detail)
	}
	c.JSON(status, agentRuntimeErrorResponse{observability.DiagnosticText(message), code, details})
}

func requestLocaleHeader(c *app.RequestContext) string {
	return firstNonEmpty(string(c.Request.Header.Peek("X-Denova-Locale")), string(c.Request.Header.Peek("X-Nova-Locale")))
}
func requestLocalizer(c *app.RequestContext) i18n.Localizer {
	return i18n.FromHeader(requestLocaleHeader(c))
}
func requestLocale(c *app.RequestContext) string {
	if h := requestLocaleHeader(c); h != "" {
		return i18n.FromHeader(h).Locale()
	}
	return ""
}
func messageKey(c *app.RequestContext, key string, args ...any) string {
	return requestLocalizer(c).T(key, args...)
}

func writeErrorKey(c *app.RequestContext, code int, key string, args ...any) {
	values, details := append([]any(nil), args...), map[string]any{}
	for i := 0; i+1 < len(values); i += 2 {
		if v, ok := values[i+1].(string); values[i] == "detail" && ok {
			values[i+1] = observability.DiagnosticText(v)
			details["detail"] = values[i+1]
		}
	}
	writeAgentRuntimeError(c, code, key, requestLocalizer(c).T(key, values...), details)
}

type errRule struct {
	status  int
	key     string
	targets []error
}

func matchErrRule(err error, rules []errRule, fallbackStatus int, fallbackKey string) (int, string) {
	for _, r := range rules {
		for _, target := range r.targets {
			if errors.Is(err, target) {
				return r.status, r.key
			}
		}
	}
	return fallbackStatus, fallbackKey
}

func writeErrRules(c *app.RequestContext, err error, rules []errRule) bool {
	if status, key := matchErrRule(err, rules, 0, ""); key != "" {
		writeErrorKey(c, status, key)
		return true
	}
	return false
}

func (h *Handlers) requireWorkspace(c *app.RequestContext) bool {
	if h.app.HasWorkspace() {
		return true
	}
	writeErrorKey(c, 409, "api.workspace.noWorkspace")
	return false
}

func (h *Handlers) requireDenovaDir(c *app.RequestContext) (string, bool) {
	if layered, err := h.app.SettingsService().Snapshot(appsettings.Global()); err != nil {
		writeError(c, 500, err.Error())
	} else if layered.Paths.DenovaDir == "" {
		writeErrorKey(c, 500, "api.books.novaDirMissing")
	} else {
		return layered.Paths.DenovaDir, true
	}
	return "", false
}

func readUploadedFile(c *app.RequestContext, maxBytes int64, requiredKey, tooLargeKey, readFailedKey string) (string, []byte, bool) {
	header, err := c.FormFile("file")
	if err != nil {
		writeErrorKey(c, 400, requiredKey)
		return "", nil, false
	}
	if header.Size > maxBytes {
		writeErrorKey(c, 400, tooLargeKey)
		return "", nil, false
	}
	file, err := header.Open()
	if err == nil {
		defer file.Close()
		var data []byte
		if data, err = io.ReadAll(io.LimitReader(file, maxBytes+1)); err == nil {
			if int64(len(data)) > maxBytes {
				writeErrorKey(c, 400, tooLargeKey)
				return "", nil, false
			}
			return header.Filename, data, true
		}
	}
	writeErrorKey(c, 400, readFailedKey, "detail", err.Error())
	return "", nil, false
}

func writeSSE(w io.Writer, event string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, raw)
	return err
}

// startSSE runs a streaming producer goroutine with panic recovery and guaranteed pipe close.
func startSSE(ctx context.Context, c *app.RequestContext, onClose func(), onPanic func(io.Writer, any), run func(io.Writer)) {
	if onClose == nil {
		onClose = func() {}
	}
	pw := sse.NewSubscriptionStream(ctx, c, onClose)
	go func() {
		defer func() {
			if r := recover(); r != nil && onPanic != nil {
				onPanic(pw, r)
			}
			_ = pw.Close()
		}()
		run(pw)
	}()
}

func writeAttachment(c *app.RequestContext, contentType, filename string, data []byte) {
	encoded := strings.ReplaceAll(url.PathEscape(filename), "+", "%20")
	c.Response.Header.Set("Content-Disposition", `attachment; filename="`+asciiDownloadFilename(filename)+`"; filename*=UTF-8''`+encoded)
	c.Response.Header.Set("Cache-Control", "no-store")
	c.Data(200, contentType, data)
}

func asciiDownloadFilename(filename string) string {
	if filename = strings.TrimSpace(filename); filename == "" {
		return "book.txt"
	}
	ext := path.Ext(filename)
	var b strings.Builder
	for _, r := range strings.TrimSuffix(filename, ext) {
		if r == '\\' || r == '"' {
			b.WriteByte('_')
		} else if r >= 0x20 && r <= 0x7e {
			b.WriteRune(r)
		}
	}
	stem := firstNonEmpty(strings.Trim(b.String(), " .-_"), "book")
	if ext == "" || strings.ContainsAny(ext, "\\\"/") || strings.IndexFunc(ext, func(r rune) bool { return r < 0x21 || r > 0x7e }) >= 0 {
		ext = ".txt"
	}
	return stem + ext
}

var workspaceFSStatusByCode = map[string]int{
	workspacefs.ErrorCodeNotFound: 404, workspacefs.ErrorCodeRevisionConflict: 409,
	workspacefs.ErrorCodeConflict: 409, workspacefs.ErrorCodeNoChange: 409, workspacefs.ErrorCodeInvalidEdit: 400,
}

func writeWorkspaceFSError(c *app.RequestContext, err error) {
	var fsErr *workspacefs.Error
	var cmtErr *comments.Error
	var msg, code string
	var details map[string]any
	switch {
	case errors.As(err, &fsErr):
		msg, code, details = fsErr.Message, fsErr.Code, fsErr.Details
	case errors.As(err, &cmtErr):
		msg, code, details = cmtErr.Message, cmtErr.Code, cmtErr.Details
	default:
		writeError(c, 500, err.Error())
		return
	}
	writeJSON(c, choose(workspaceFSStatusByCode[code] != 0, workspaceFSStatusByCode[code], 500), agentRuntimeErrorResponse{msg, code, details})
}

func fileReadStatus(err error) int {
	if os.IsNotExist(err) {
		return 404
	}
	switch err.Error() {
	case "路径不能为空", "不允许使用绝对路径", "路径不在 workspace 范围内", "不允许操作隐藏文件或隐藏目录":
		return 403
	}
	return 400
}
