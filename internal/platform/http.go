package platform

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"mime"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"denova/internal/portablepath"
	"denova/internal/revisionfile"
)

func ErrorResponse(err error) (int, *Error) {
	var platformError *Error
	if !errors.As(err, &platformError) {
		code := "RUNTIME_FAILED"
		if os.IsNotExist(err) {
			code = "NOT_FOUND"
		} else if errors.Is(err, revisionfile.ErrRevisionConflict) {
			code = "DOCUMENT_CONFLICT"
		}
		platformError = &Error{Code: code, MessageKey: "platform.errors." + code, Diagnostic: err.Error()}
	}
	status := http.StatusBadRequest
	switch platformError.Code {
	case "NOT_FOUND", "GITHUB_NOT_FOUND":
		status = http.StatusNotFound
	case "PERMISSION_DENIED":
		status = http.StatusForbidden
	case "NOT_CONFIGURED", "UNSUPPORTED", "API_INCOMPATIBLE", "DEPENDENCY_UNAVAILABLE", "TOOL_NAME_CONFLICT", "SESSION_BUSY", "DOCUMENT_CONFLICT", "IDEMPOTENCY_CONFLICT", "SAVE_INCOMPATIBLE", "CURSOR_EXPIRED", "RUNTIME_RESTART_REQUIRED":
		status = http.StatusConflict
	case "LIMIT_EXCEEDED":
		status = http.StatusRequestEntityTooLarge
	case "RUNTIME_FAILED", "RUNTIME_UNAVAILABLE":
		status = http.StatusServiceUnavailable
	case "GITHUB_RATE_LIMIT":
		status = http.StatusTooManyRequests
	case "GITHUB_UNAVAILABLE", "GITHUB_FORBIDDEN", "GITHUB_AUTH_FAILED":
		status = http.StatusBadGateway
	}
	return status, platformError
}

func writeError(w http.ResponseWriter, err error) {
	status, body := ErrorResponse(err)
	slog.Warn("platform_request_failed", "code", body.Code, "diagnostic", body.Diagnostic)
	writeResponse(w, status, body)
}

func writeResponse(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func readJSONBody[T any](r *http.Request) (T, error) {
	var zero T
	data, err := readLimited(r.Body, MaxDefinitionBytes, "Request")
	if err != nil {
		return zero, err
	}
	return decodeAs[T](data)
}

func writeOK(w http.ResponseWriter, body any) error {
	writeResponse(w, http.StatusOK, body)
	return nil
}

func writeJSONResult(w http.ResponseWriter, body any, err error) error {
	if err != nil {
		return err
	}
	return writeOK(w, body)
}

type (
	apiCallKey struct{}
	apiCall    struct {
		runtime *Runtime
		caller  *activation
		handled bool
	}
	apiResponseWriter struct {
		http.ResponseWriter
		call *apiCall
	}
	apiHandler        func(http.ResponseWriter, *http.Request, *Runtime, *activation) error
	apiRouteRegistrar func(string, apiHandler)
	FileSnapshot      struct {
		Content  string `json:"content"`
		Revision string `json:"revision"`
	}
	ToolResult struct {
		Content string          `json:"content"`
		Data    json.RawMessage `json:"data,omitempty"`
	}
	toolInvocationAuthority uint8
)

const (
	consumerToolInvocation toolInvocationAuthority = iota
	authorizedAgentToolInvocation
)

func (w *apiResponseWriter) WriteHeader(code int) {
	if w.call.handled {
		w.ResponseWriter.WriteHeader(code)
	}
}
func (w *apiResponseWriter) Write(p []byte) (int, error) {
	if !w.call.handled {
		return len(p), nil
	}
	return w.ResponseWriter.Write(p)
}
func (w *apiResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *apiResponseWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func handleRead(handle apiRouteRegistrar, pattern string, fn func(*http.Request, *Runtime, *activation) (any, error)) {
	handle(pattern, func(w http.ResponseWriter, req *http.Request, r *Runtime, caller *activation) error {
		res, err := fn(req, r, caller)
		return writeJSONResult(w, res, err)
	})
}

func handleStatusJSON[In any](handle apiRouteRegistrar, pattern string, fn func(*http.Request, *Runtime, *activation, In) (int, any, error)) {
	handle(pattern, func(w http.ResponseWriter, req *http.Request, r *Runtime, caller *activation) error {
		input, err := readJSONBody[In](req)
		if err != nil {
			return err
		}
		status, res, err := fn(req, r, caller, input)
		if err != nil {
			return err
		}
		if status == http.StatusNoContent {
			w.WriteHeader(http.StatusNoContent)
			return nil
		}
		if status == 0 {
			status = http.StatusOK
		}
		writeResponse(w, status, res)
		return nil
	})
}

func handleJSON[In any](handle apiRouteRegistrar, pattern string, status int, fn func(*http.Request, *Runtime, *activation, In) (any, error)) {
	handleStatusJSON(handle, pattern, func(req *http.Request, r *Runtime, c *activation, in In) (int, any, error) {
		res, err := fn(req, r, c, in)
		return status, res, err
	})
}

var runtimeAPIMux = newRuntimeAPIMux()

func newRuntimeAPIMux() *http.ServeMux {
	mux := http.NewServeMux()
	handle := func(pattern string, fn apiHandler) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodHead {
				return
			}
			call := r.Context().Value(apiCallKey{}).(*apiCall)
			call.handled = true
			if err := fn(w, r, call.runtime, call.caller); err != nil {
				writeError(w, err)
			}
		})
	}
	handleRead(handle, "GET /context", func(_ *http.Request, _ *Runtime, c *activation) (any, error) { return c.context, nil })
	handleRead(handle, "GET /capabilities", func(_ *http.Request, r *Runtime, c *activation) (any, error) { return r.capabilities(c), nil })
	handleRead(handle, "GET /openapi.json", func(_ *http.Request, _ *Runtime, _ *activation) (any, error) { return openAPI(), nil })
	handleRead(handle, "GET /contributions", func(_ *http.Request, r *Runtime, c *activation) (any, error) { return r.contributionCatalog(c), nil })
	for _, m := range []string{"GET", "PUT"} {
		handle(m+" /settings", func(w http.ResponseWriter, req *http.Request, r *Runtime, c *activation) error {
			return r.serveSettings(w, req, c)
		})
	}
	handleJSON(handle, "POST /tools/{providerId}/{toolId}/invoke", 0, func(req *http.Request, r *Runtime, c *activation, in struct {
		Input json.RawMessage `json:"input"`
	}) (any, error) {
		if !c.hasGrant("tools.invoke") {
			return nil, failure("PERMISSION_DENIED", "tools.invoke is not granted")
		}
		return r.invoke(req.Context(), c, req.PathValue("providerId"), req.PathValue("toolId"), in.Input)
	})
	for _, prefix := range []string{"/game-data", "/plugin-data"} {
		handle("GET "+prefix+"/files", func(w http.ResponseWriter, req *http.Request, r *Runtime, c *activation) error {
			return r.serveDataFiles(w, req, c)
		})
		for _, m := range []string{"GET", "PUT", "DELETE"} {
			handle(m+" "+prefix+"/file", func(w http.ResponseWriter, req *http.Request, r *Runtime, c *activation) error {
				return r.serveDataFile(w, req, c)
			})
		}
	}
	registerAgentRoutes(handle)
	registerResourceRoutes(handle)
	registerStoryRoutes(handle)
	return mux
}

var resourceRoutePerms = []struct{ prefix, read, write string }{
	{"/project-content/", "project.content.read", "project.content.write"},
	{"/library/", "library.read", "library.write"},
	{"/assets/", "assets.read", "assets.write"},
	{"/images/", "images.generate", "images.generate"},
}

func preflightAPI(r *Runtime, caller *activation, method, route string) error {
	if route == "/story/instances" && method == http.MethodPost {
		return nil
	}
	if route == "/story" || strings.HasPrefix(route, "/story/") {
		perm := "stories.read"
		if method != http.MethodGet {
			perm = "stories.write"
		}
		if !caller.hasGrant(perm) || !caller.context.Scope.boundStory() {
			return failure("PERMISSION_DENIED", "A bound Story and %s permission are required", perm)
		}
		if r.manager.stories == nil {
			return failure("UNSUPPORTED", "Story host is unavailable")
		}
		return nil
	}
	for _, spec := range resourceRoutePerms {
		if !strings.HasPrefix(route, spec.prefix) {
			continue
		}
		if r.manager.resources == nil || r.manager.resources.host == nil {
			return failure("NOT_CONFIGURED", "Resource service is unavailable")
		}
		perm := spec.read
		if method != http.MethodGet {
			perm = spec.write
		}
		if !caller.hasGrant(perm) {
			return failure("PERMISSION_DENIED", "%s is not granted", perm)
		}
		if caller.context.Scope.ProjectID == "" {
			return failure("NOT_CONFIGURED", "Select a Project for resource capabilities")
		}
		return nil
	}
	if strings.HasPrefix(route, "/game-data/") || strings.HasPrefix(route, "/plugin-data/") {
		perm, kind := "gameData", Game
		if strings.HasPrefix(route, "/plugin-data/") {
			perm, kind = "pluginData", Plugin
		}
		if !caller.hasGrant(perm) || caller.release.Ref.Package.Kind != kind {
			return failure("PERMISSION_DENIED", "Own %s permission is required", perm)
		}
		if caller.process != nil {
			return failure("UNSUPPORTED", "This backend owns dataDir directly")
		}
		return nil
	}
	if strings.HasPrefix(route, "/agents/") {
		if r.manager.agents == nil {
			return failure("NOT_CONFIGURED", "Agent service is unavailable")
		}
		if !caller.hasGrant("agents.run") {
			return failure("PERMISSION_DENIED", "agents.run is not granted")
		}
	}
	return nil
}

func (r *Runtime) serveAPI(w http.ResponseWriter, request *http.Request, caller *activation, route string) {
	if err := preflightAPI(r, caller, request.Method, route); err != nil {
		writeError(w, err)
		return
	}
	call := &apiCall{runtime: r, caller: caller}
	cloned := request.Clone(context.WithValue(request.Context(), apiCallKey{}, call))
	cloned.URL.Path = route
	runtimeAPIMux.ServeHTTP(&apiResponseWriter{ResponseWriter: w, call: call}, cloned)
	if !call.handled {
		writeError(w, failure("NOT_FOUND", "Unknown platform route %s %s", request.Method, route))
	}
}

func sameToken(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

func (r *Runtime) authenticate(req *http.Request) (*activation, string) {
	token, consumerID := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer "), req.Header.Get("X-Denova-Consumer")
	for _, p := range r.providers {
		if sameToken(token, p.connection.Token) {
			return p, consumerID
		}
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	for id, c := range r.consumers {
		if sameToken(token, c.token) && (consumerID == "" || consumerID == id) {
			return r.owner, id
		}
	}
	return nil, ""
}

func (r *Runtime) ServeHTTP(w http.ResponseWriter, request *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	if request.Host != strings.TrimPrefix(r.baseURL, "http://") {
		writeError(w, failure("PERMISSION_DENIED", "Runtime host mismatch"))
		return
	}
	r.mu.RLock()
	status := r.status
	r.mu.RUnlock()
	if r.ctx.Err() != nil || status != "running" {
		writeError(w, failure("RUNTIME_UNAVAILABLE", "Runtime is not accepting requests"))
		return
	}
	if !strings.HasPrefix(request.URL.Path, "/api/platform/v1/") {
		if r.hostOnly {
			writeError(w, failure("PERMISSION_DENIED", "Host Agent runtimes do not expose views"))
			return
		}
		w.Header().Set("Content-Security-Policy", "frame-ancestors "+r.parentOrigin+"; object-src 'none'; base-uri 'self'")
		if err := r.serveView(w, request); err != nil {
			writeError(w, err)
		}
		return
	}
	if origin := request.Header.Get("Origin"); origin != "" {
		if origin != r.baseURL && origin != r.parentOrigin {
			writeError(w, failure("PERMISSION_DENIED", "Runtime origin mismatch"))
			return
		}
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Vary", "Origin")
	}
	if request.Method == http.MethodOptions {
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE")
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Last-Event-ID, X-Denova-Consumer")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	caller, consumerID := r.authenticate(request)
	if caller == nil {
		writeError(w, failure("PERMISSION_DENIED", "A valid scope credential is required"))
		return
	}
	ctx, cancel := context.WithCancel(request.Context())
	defer cancel()
	defer context.AfterFunc(r.ctx, cancel)()
	if consumerID != "" {
		r.mu.RLock()
		consumer, exists := r.consumers[consumerID]
		r.mu.RUnlock()
		if !exists || consumer.ctx.Err() != nil {
			writeError(w, failure("RUNTIME_UNAVAILABLE", "Plugin consumer has closed"))
			return
		}
		defer context.AfterFunc(consumer.ctx, cancel)()
		ctx = context.WithValue(ctx, consumerContextKey{}, consumerRequest{id: consumerID, ctx: consumer.ctx})
	}
	r.serveAPI(w, request.WithContext(ctx), caller, strings.TrimPrefix(request.URL.Path, "/api/platform/v1"))
}

func (r *Runtime) serveView(w http.ResponseWriter, request *http.Request) error {
	if origin := request.Header.Get("Origin"); (origin != "" && origin != r.baseURL && origin != r.parentOrigin) || request.Header.Get("Sec-Fetch-Site") == "cross-site" && request.Method != "GET" && request.Method != "HEAD" {
		return failure("PERMISSION_DENIED", "View origin mismatch")
	}
	parts := strings.SplitN(strings.TrimPrefix(request.URL.Path, "/views/"), "/", 2)
	if !strings.HasPrefix(request.URL.Path, "/views/") || len(parts) != 2 {
		return failure("NOT_FOUND", "Unknown view")
	}
	idx := slices.IndexFunc(r.owner.release.Manifest.Views, func(v View) bool { return v.ID == parts[0] })
	if idx < 0 {
		return failure("NOT_FOUND", "Undeclared view")
	}
	view := r.owner.release.Manifest.Views[idx]
	if view.Source.Kind == "backend" {
		if r.owner.process == nil {
			return failure("RUNTIME_UNAVAILABLE", "Backend is not ready")
		}
		targetPath, err := backendViewTargetPath(view.Source.Path, parts[1])
		if err != nil {
			return err
		}
		target, _ := url.Parse(r.owner.process.baseURL)
		proxy := httputil.NewSingleHostReverseProxy(target)
		proxy.Transport = localHTTPClient.Transport
		orig := proxy.Director
		proxy.Director = func(req *http.Request) {
			orig(req)
			req.URL.Path = targetPath
			req.URL.RawPath = ""
			req.Header.Del("Cookie")
			req.Header.Set("Authorization", "Bearer "+r.owner.process.token)
		}
		proxy.ModifyResponse = func(resp *http.Response) error {
			resp.Header.Del("Set-Cookie")
			resp.Header.Del("Access-Control-Allow-Origin")
			resp.Header.Set("Content-Security-Policy", "frame-ancestors "+r.parentOrigin+"; object-src 'none'; base-uri 'self'")
			return nil
		}
		proxy.ServeHTTP(w, request)
		return nil
	}
	if request.Method != "GET" && request.Method != "HEAD" {
		return failure("PERMISSION_DENIED", "Static views are read-only")
	}
	name := parts[1]
	if name == "" {
		name = path.Base(view.Source.Path)
	}
	if err := portablepath.Validate(name); err != nil {
		return failure("INVALID_ARGUMENT", "%v", err)
	}
	root, err := os.OpenRoot(filepath.Join(r.manager.releasePath(r.owner.release.Ref), filepath.FromSlash(path.Dir(view.Source.Path))))
	if err != nil {
		return err
	}
	defer root.Close()
	file, err := root.Open(name)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return failure("NOT_FOUND", "View asset is unavailable")
	}
	w.Header().Set("Content-Type", mime.TypeByExtension(path.Ext(name)))
	http.ServeContent(w, request, name, info.ModTime(), file)
	return nil
}

func backendViewTargetPath(basePath, subpath string) (string, error) {
	if strings.ContainsAny(subpath, "\\\x00") {
		return "", failure("INVALID_ARGUMENT", "Invalid view path")
	}
	for _, seg := range strings.Split(subpath, "/") {
		if seg == ".." {
			return "", failure("INVALID_ARGUMENT", "View path cannot traverse parent directories")
		}
	}
	base := path.Clean("/" + basePath)
	rel := path.Clean("/" + subpath)
	target := path.Join(base, rel)
	if strings.HasSuffix(subpath, "/") && !strings.HasSuffix(target, "/") {
		target += "/"
	}
	if base != "/" && target != base && !strings.HasPrefix(target, base+"/") {
		return "", failure("PERMISSION_DENIED", "View path escapes declared backend route")
	}
	return target, nil
}

// --- Scoped files & CAS revision-file helper ---

func readContentInput(req *http.Request) (ContentDocument, error) {
	if req.Method == http.MethodGet {
		return ContentDocument{Path: req.URL.Query().Get("path")}, nil
	}
	return readJSONBody[ContentDocument](req)
}

func serveLocalRevisionFile(w http.ResponseWriter, req *http.Request, filePath string, input ContentDocument, validateWrite func(string) error, requireUTF8, rejectEmptyRev bool) error {
	snap, err := revisionfile.Read(req.Context(), filePath)
	if err != nil {
		return err
	}
	if req.Method == http.MethodGet {
		if !snap.Exists {
			return failure("NOT_FOUND", "File %s does not exist", input.Path)
		}
		if requireUTF8 && len(snap.Content) > MaxFileBytes {
			return failure("LIMIT_EXCEEDED", "File exceeds text API limit")
		}
		if requireUTF8 && !utf8.Valid(snap.Content) {
			return failure("UNSUPPORTED", "The text file API requires UTF-8 content")
		}
		return writeOK(w, FileSnapshot{string(snap.Content), snap.Revision})
	}
	expected := revisionfile.MissingRevision
	if input.ExpectedRevision != nil {
		if expected = *input.ExpectedRevision; rejectEmptyRev && expected == "" {
			return failure("INVALID_ARGUMENT", "expectedRevision must be null or a revision")
		}
	}
	if req.Method == http.MethodPut {
		if validateWrite != nil {
			if err := validateWrite(input.Content); err != nil {
				return err
			}
		}
		result, err := revisionfile.ReplaceIfRevision(req.Context(), filePath, expected, []byte(input.Content), defaultFileOpts)
		if err != nil {
			return err
		}
		return writeOK(w, map[string]string{"revision": result.Revision})
	}
	if expected != snap.Revision {
		return failure("DOCUMENT_CONFLICT", "File %s changed since it was read", input.Path)
	}
	if snap.Exists {
		if err := os.Remove(filePath); err != nil {
			return err
		}
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (r *Runtime) serveDataFiles(w http.ResponseWriter, request *http.Request, caller *activation) error {
	r.dataMu.Lock()
	defer r.dataMu.Unlock()
	if err := portablepath.PreflightTree(caller.dataDir); err != nil {
		return err
	}
	dir := request.URL.Query().Get("directory")
	if dir == "" {
		dir = "."
	} else if err := portablepath.Validate(dir); err != nil {
		return err
	}
	entries, err := os.ReadDir(filepath.Join(caller.dataDir, filepath.FromSlash(dir)))
	if err != nil {
		return err
	}
	items := make([]map[string]any, 0, len(entries))
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			return err
		}
		items = append(items, map[string]any{"path": path.Join(dir, entry.Name()), "directory": entry.IsDir(), "bytes": info.Size()})
	}
	return writeOK(w, map[string]any{"items": items})
}

func (r *Runtime) serveDataFile(w http.ResponseWriter, request *http.Request, caller *activation) error {
	r.dataMu.Lock()
	defer r.dataMu.Unlock()
	if err := portablepath.PreflightTree(caller.dataDir); err != nil {
		return err
	}
	input, err := readContentInput(request)
	if err != nil {
		return err
	}
	if err := portablepath.CheckNoCollision(caller.dataDir, input.Path); err != nil {
		return failure("INVALID_ARGUMENT", "%v", err)
	}
	return serveLocalRevisionFile(w, request, filepath.Join(caller.dataDir, filepath.FromSlash(input.Path)), input, nil, true, true)
}

// --- Contributions & tool invocation ---

func (r *Runtime) contributionCatalog(caller *activation) []map[string]any {
	items := []map[string]any{}
	for _, provider := range r.providers {
		for _, id := range contributionIDs(provider.release.Manifest.contributions()) {
			if r.visible(caller, provider, id) {
				items = append(items, map[string]any{"id": provider.release.Manifest.ID + "/" + id, "release": provider.release.Ref})
			}
		}
	}
	return items
}

func (r *Runtime) visible(caller, provider *activation, id string) bool {
	if caller == provider {
		return true
	}
	if provider.release.Ref.Package.Kind == Game {
		return false
	}
	return slices.ContainsFunc(caller.release.Manifest.Requires, func(dep Dependency) bool {
		return dep.PluginID == provider.release.Manifest.ID && slices.Contains(dep.Contributions, id)
	})
}

func (r *Runtime) invoke(ctx context.Context, caller *activation, providerID, toolID string, input json.RawMessage) (ToolResult, error) {
	return r.invokeTool(ctx, caller, providerID, toolID, input, consumerToolInvocation)
}

func (r *Runtime) invokeTool(ctx context.Context, caller *activation, providerID, toolID string, input json.RawMessage, authority toolInvocationAuthority) (ToolResult, error) {
	provider := r.providers[providerID]
	if providerID == "local" {
		if caller.release.Ref.Package.Kind != Game {
			return ToolResult{}, failure("PERMISSION_DENIED", "local tools belong to the calling game")
		}
		provider = caller
	}
	if provider == nil {
		return ToolResult{}, failure("DEPENDENCY_UNAVAILABLE", "Provider %s is unavailable", providerID)
	}
	allowed := r.visible(caller, provider, toolID) && (caller.release.Manifest.Game == nil || caller == provider)
	for _, set := range provider.release.Manifest.contributions().Toolsets {
		if !slices.Contains(set.Tools, toolID) {
			continue
		}
		if caller.release.Manifest.Game != nil {
			allowed = allowed || slices.Contains(caller.release.Manifest.Game.Uses.Toolsets, providerID+"/"+set.ID)
		} else {
			allowed = allowed || r.visible(caller, provider, set.ID)
		}
	}
	if !allowed {
		return ToolResult{}, failure("PERMISSION_DENIED", "Tool %s/%s is not selected", providerID, toolID)
	}
	idx := slices.IndexFunc(provider.release.Manifest.contributions().Tools, func(t Tool) bool { return t.ID == toolID })
	if idx < 0 {
		return ToolResult{}, failure("NOT_FOUND", "Unknown tool %s/%s", providerID, toolID)
	}
	tool := provider.release.Manifest.contributions().Tools[idx]
	if provider.process == nil {
		return ToolResult{}, failure("RUNTIME_UNAVAILABLE", "Tool backend is unavailable")
	}
	def, err := readJSONAs[ToolDefinition](filepath.Join(r.manager.releasePath(provider.release.Ref), filepath.FromSlash(tool.Definition)))
	if err != nil {
		return ToolResult{}, err
	}
	if (def.Effect == "write" || def.Effect == "propose") && authority != authorizedAgentToolInvocation && !caller.hasGrant("tools.write") {
		return ToolResult{}, failure("PERMISSION_DENIED", "Side-effecting tools require explicit tools.write authorization")
	}
	if err := validateJSONSchema(def.InputSchema, input); err != nil {
		return ToolResult{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, provider.process.baseURL+tool.Endpoint.Path, strings.NewReader(string(input)))
	if err != nil {
		return ToolResult{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+provider.process.token)
	if consumer, ok := ctx.Value(consumerContextKey{}).(consumerRequest); ok {
		req.Header.Set("X-Denova-Consumer", consumer.id)
	}
	resp, err := localHTTPClient.Do(req)
	if err != nil {
		return ToolResult{}, failure("RUNTIME_FAILED", "Call %s/%s: %v", providerID, toolID, err)
	}
	data, err := readLimitedClose(resp.Body, MaxDefinitionBytes, "Tool result")
	if err != nil {
		return ToolResult{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return ToolResult{}, failure("RUNTIME_FAILED", "Tool %s/%s returned HTTP %d", providerID, toolID, resp.StatusCode)
	}
	result, err := decodeAs[ToolResult](data)
	if err != nil {
		return ToolResult{}, err
	}
	if len(def.OutputSchema) > 0 {
		if err := validateJSONSchema(def.OutputSchema, result.Data); err != nil {
			return ToolResult{}, err
		}
	}
	slog.Info("platform_tool_completed", "runtime", r.id, "provider", providerID, "tool", toolID)
	return result, nil
}

// --- Static OpenAPI 3.1 discovery ---

func openAPI() map[string]any {
	type M = map[string]any
	ref := func(name string) M { return M{"$ref": "#/components/schemas/" + name} }
	str, integer, boolean, jsonObj := M{"type": "string"}, M{"type": "integer", "minimum": 0}, M{"type": "boolean"}, M{"type": "object", "additionalProperties": true}
	arr := func(items any) M { return M{"type": "array", "items": items} }
	obj := func(strFields string, extra M, required string) M {
		props := M{}
		for _, f := range strings.Fields(strFields) {
			props[f] = str
		}
		maps.Copy(props, extra)
		out := M{"type": "object", "properties": props, "additionalProperties": false}
		if req := strings.Fields(required); len(req) > 0 {
			out["required"] = req
		}
		return out
	}
	resolve := func(v any) any {
		s, ok := v.(string)
		if !ok {
			return v
		}
		switch s {
		case "":
			return nil
		case "*":
			return jsonObj
		case "$":
			return str
		case "[]*":
			return arr(jsonObj)
		}
		if rest, ok := strings.CutPrefix(s, "[]"); ok {
			return arr(ref(rest))
		}
		return ref(s)
	}
	schemas := M{
		"Error":              obj("code messageKey diagnostic retryAt", M{"fields": arr(jsonObj)}, "code messageKey"),
		"AssetRef":           obj("path", M{"kind": M{"type": "string", "enum": []string{"project", "generated", "shared"}}}, "kind path"),
		"File":               obj("content revision", nil, "content revision"),
		"FileMutation":       obj("path content", M{"expectedRevision": M{"type": []string{"string", "null"}}}, "path"),
		"ToolResult":         obj("content", M{"data": jsonObj}, "content"),
		"ConfigurationInput": obj("expectedRevision releaseId", M{"overrides": jsonObj}, "expectedRevision releaseId overrides"),
		"EnsureSession":      obj("projectId definition key", nil, "projectId definition key"),
		"RunInput":           obj("commandId", M{"input": obj("text", M{"context": jsonObj}, "text")}, "commandId input"),
		"History":            obj("cursor", M{"items": arr(obj("recordId role text createdAt", nil, "recordId role text createdAt"))}, "items cursor"),
		"LibraryPage":        obj("", M{"items": arr(ref("LibraryItem")), "total": integer, "nextOffset": integer}, "items total"),
		"LibraryWrite":       obj("baseRevision sourceName sourceId sourceHash", M{"item": ref("LibraryItem")}, "item"),
		"LibraryCategory":    obj("id name", nil, "id name"),
		"ContentSource":      obj("url ref path commit sha256", nil, "url"),
		"ImageRequest":       obj("commandId modelSlot modelId prompt size aspectRatio resolution quality outputFormat", M{"source": ref("AssetRef"), "references": arr(ref("AssetRef")), "mask": ref("AssetRef"), "selection": jsonObj}, "commandId prompt"),
		"GeneratedImage":     obj("mimeType revisedPrompt", M{"asset": ref("AssetRef"), "sizeBytes": integer}, "asset mimeType sizeBytes"),
		"ImageResult":        obj("commandId modelId status", M{"images": arr(ref("GeneratedImage")), "error": ref("Error")}, "commandId status images"),
		"StoryInstanceInput": obj("commandId title", M{"setup": jsonObj}, "commandId title"),
		"StoryScene":         obj("", M{"turn": jsonObj, "previousTurn": jsonObj, "state": ref("StoryState")}, "turn state"),
		"StoryHistory":       obj("beforeCursor", M{"turns": arr(jsonObj), "hasMore": boolean}, "turns hasMore"),
		"StoryPreset":        obj("kind id name description revision", M{"content": jsonObj}, "kind id name"),
		"StoryPresetImport":  obj("kind name description", M{"content": jsonObj}, "kind name content"),
		"StoryCommand":       obj("kind commandId message locale operationId interruptionId branchId turnId versionTurnId title", nil, "kind commandId"),
		"StoryRecord":        obj("", M{"revision": integer, "schemaVersion": integer, "value": jsonObj}, "revision schemaVersion value"),
		"StoryRecordRequest": obj("key branchId turnId sourceRevision", M{"expectedRevision": integer, "schemaVersion": integer, "value": jsonObj}, "key"),
	}
	for _, name := range strings.Fields("Capabilities Context ConfigurationDocument AgentSession RunResult LibraryItem StoryInstance StorySnapshot StoryState StoryConfiguration") {
		schemas[name] = jsonObj
	}
	revResp, strItems := obj("revision", nil, "revision"), obj("", M{"items": arr(str)}, "items")
	type spec struct {
		route, summary string
		req, resp      any
	}
	routes := []spec{
		{"get /context", "Read the bound runtime context", "", "Context"},
		{"get /settings", "Read settings for the owning installed release", "", "ConfigurationDocument"},
		{"put /settings", "Save owning extension preferences", "ConfigurationInput", "ConfigurationDocument"},
		{"get /capabilities", "Read capability admission conditions and limits", "", "Capabilities"},
		{"get /openapi.json", "Read this API description", "", "*"},
		{"get /contributions", "List visible pinned capabilities", "", "[]*"},
		{"get /agents/definitions", "List allowed Agent definitions", "", strItems},
		{"201 post /agents/sessions", "Ensure an immutable Agent configuration", "EnsureSession", "AgentSession"},
		{"get /agents/sessions/{sessionId}", "Read a session binding", "", "AgentSession"},
		{"get /agents/sessions/{sessionId}/history?cursor&limit", "Read a bounded history page", "", "History"},
		{"202 post /agents/sessions/{sessionId}/runs", "Durably admit or recover one commandId", "RunInput", "RunResult"},
		{"get /agents/sessions/{sessionId}/runs?commandId", "Find a command after refresh or restart", "", "RunResult"},
		{"get /agents/runs/{runId}", "Read a current or durable result", "", "RunResult"},
		{"get /agents/runs/{runId}/events", "Subscribe to run events", "", "$"},
		{"post /agents/runs/{runId}/cancel", "Request cancellation without deleting history", "", "RunResult"},
		{"204 post /agents/runs/{runId}/interactions/{interactionId}/responses", "Answer an ordinary question", "*", ""},
		{"post /tools/{providerId}/{toolId}/invoke", "Invoke a selected tool", obj("", M{"input": jsonObj}, "input"), "ToolResult"},
		{"get /library/items?query&offset&limit", "Read a page from the bound Project library", "", "LibraryPage"},
		{"get /library/categories", "Read valid category IDs and names", "", "[]LibraryCategory"},
		{"get /library/items/{id}", "Read one library item", "", "LibraryItem"},
		{"post /library/items", "Save an adopted item through the native library", "LibraryWrite", "LibraryItem"},
		{"get /project-content/file?path", "Read bounded text in a declared Project directory", "", "File"},
		{"put /project-content/file", "Save text using compare-and-swap", "FileMutation", revResp},
		{"post /project-content/adopt", "Copy authorized raster bytes into a Project file", obj("path", M{"asset": ref("AssetRef")}, "path asset"), "GeneratedImage"},
		{"post /project-content/assets?path", "Create an immutable raster file in a Project directory", "$", "GeneratedImage"},
		{"get /assets/content?kind&path", "Read authorized raster or audio bytes", "", ""},
		{"post /assets/upload", "Adopt raster or audio bytes into shared content", "$", "GeneratedImage"},
		{"get /assets/documents", "List this extension's JSON authoring content", "", strItems},
		{"get /assets/document?path", "Read a JSON authoring document and its revision", "", "File"},
		{"put /assets/document", "Save a JSON authoring document with compare-and-swap", "FileMutation", revResp},
		{"post /assets/source", "Download a public GitHub source or release ZIP", "ContentSource", ""},
		{"get /images/models", "List configured image models for the bound Project", "", "[]*"},
		{"202 post /images/generations", "Start or recover an image request", "ImageRequest", "ImageResult"},
		{"get /images/generations/{commandId}", "Find this scope's image request", "", "ImageResult"},
		{"post /images/generations/{commandId}/cancel", "Cancel this scope's image request", "", "ImageResult"},
		{"get /story/events?operationId&includeActivity", "Follow provisional prose for the observed Story operation", "", "$"},
		{"get /story", "Read the linked Story's snapshot", "", "StorySnapshot"},
		{"201 post /story/instances", "Create an independent play with this view's Project and engine", "StoryInstanceInput", "StoryInstance"},
		{"get /story/state?branchId&turnId", "Read committed current state or a historical turn", "", "StoryState"},
		{"get /story/scene?*branchId&*turnId&*sourceRevision", "Inspect one exact recorded turn version", "", "StoryScene"},
		{"get /story/presets", "Discover portable content from the Story preset libraries", "", "[]StoryPreset"},
		{"post /story/presets/import", "Create or verify a content-addressed preset copy", "StoryPresetImport", "StoryPreset"},
		{"put /story/pacing", "Update target character count for future turns", obj("", M{"replyTargetChars": integer}, "replyTargetChars"), "StorySnapshot"},
		{"put /story/configuration", "Configure Story modules and initial Actors before the first turn", "StoryConfiguration", "StorySnapshot"},
		{"get /story/history?branchId&beforeCursor&limit", "Read earlier turns in an authorized Story branch", "", "StoryHistory"},
		{"post /story/commands", "Perform a Story operation through its canonical command path", "StoryCommand", "StorySnapshot"},
		{"get /story/records?key&branchId&turnId&sourceRevision", "Read extension JSON bound to a Story or turn revision", "", "StoryRecord"},
		{"put /story/records", "Commit extension JSON to the Story journal with CAS", "StoryRecordRequest", "StoryRecord"},
	}
	for _, prefix := range []string{"/game-data", "/plugin-data"} {
		routes = append(routes,
			spec{"get " + prefix + "/files?directory", "List portable files", "", obj("", M{"items": arr(jsonObj)}, "items")},
			spec{"get " + prefix + "/file?path", "Read a UTF-8 file and revision", "", "File"},
			spec{"put " + prefix + "/file", "Write a file with CAS", "FileMutation", revResp},
			spec{"204 delete " + prefix + "/file", "Delete a file with CAS", "FileMutation", ""},
		)
	}
	jsonContent := func(schema any) M { return M{"application/json": M{"schema": schema}} }
	paths := M{}
	for _, s := range routes {
		parts, status := strings.Fields(s.route), "200"
		if len(parts) == 3 {
			status, parts = parts[0], parts[1:]
		}
		method := parts[0]
		p, query, _ := strings.Cut(parts[1], "?")
		resp := M{"description": "Operation completed"}
		if strings.HasSuffix(p, "/events") {
			resp["content"] = M{"text/event-stream": M{"schema": str}}
		} else if schema := resolve(s.resp); schema != nil {
			resp["content"] = jsonContent(schema)
		}
		op := M{"summary": s.summary, "responses": M{status: resp, "default": M{"description": "Localized error", "content": jsonContent(ref("Error"))}}}
		params := []M{}
		for _, seg := range strings.Split(p, "/") {
			if strings.HasPrefix(seg, "{") {
				params = append(params, M{"name": strings.Trim(seg, "{}"), "in": "path", "required": true, "schema": str})
			}
		}
		if query != "" {
			for _, q := range strings.Split(query, "&") {
				name, reqd := strings.CutPrefix(q, "*")
				param := M{"name": name, "in": "query", "schema": str}
				if reqd {
					param["required"] = true
				}
				params = append(params, param)
			}
		}
		if len(params) > 0 {
			op["parameters"] = params
		}
		if schema := resolve(s.req); schema != nil {
			op["requestBody"] = M{"required": true, "content": jsonContent(schema)}
		}
		if paths[p] == nil {
			paths[p] = M{}
		}
		paths[p].(M)[method] = op
	}
	return M{
		"openapi": "3.1.0", "info": map[string]string{"title": "Denova Platform", "version": "1.0.0"},
		"servers": []map[string]string{{"url": "/api/platform/v1"}}, "security": []M{{"bearerAuth": []string{}}},
		"components": M{"schemas": schemas, "securitySchemes": M{"bearerAuth": map[string]string{"type": "http", "scheme": "bearer"}}},
		"paths":      paths,
	}
}
