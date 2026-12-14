package platform

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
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
		}
		if errors.Is(err, revisionfile.ErrRevisionConflict) {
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

func readRequest(r *http.Request, out any) error {
	data, err := io.ReadAll(io.LimitReader(r.Body, MaxDefinitionBytes+1))
	if err != nil {
		return err
	}
	if len(data) > MaxDefinitionBytes {
		return failure("LIMIT_EXCEEDED", "Request exceeds %d bytes", MaxDefinitionBytes)
	}
	return decodeJSON(data, out)
}

type apiCallKey struct{}

type apiCall struct {
	runtime *Runtime
	caller  *activation
	handled bool
}

type apiResponseWriter struct {
	http.ResponseWriter
	call *apiCall
}

func (w *apiResponseWriter) WriteHeader(code int) {
	if !w.call.handled {
		return
	}
	w.ResponseWriter.WriteHeader(code)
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

type apiHandler func(http.ResponseWriter, *http.Request, *Runtime, *activation) error
type apiRouteRegistrar func(string, apiHandler)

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

func readJSONBody[T any](r *http.Request) (T, error) {
	var out T
	err := readRequest(r, &out)
	return out, err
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

	// Core discovery, settings, tools, and scoped data
	handle("GET /context", func(w http.ResponseWriter, _ *http.Request, _ *Runtime, caller *activation) error {
		return writeOK(w, caller.context)
	})
	handle("GET /settings", func(w http.ResponseWriter, req *http.Request, r *Runtime, caller *activation) error {
		return r.serveSettings(w, req, caller)
	})
	handle("PUT /settings", func(w http.ResponseWriter, req *http.Request, r *Runtime, caller *activation) error {
		return r.serveSettings(w, req, caller)
	})
	handle("GET /capabilities", func(w http.ResponseWriter, _ *http.Request, r *Runtime, caller *activation) error {
		return writeOK(w, r.capabilities(caller))
	})
	handle("GET /openapi.json", func(w http.ResponseWriter, _ *http.Request, _ *Runtime, _ *activation) error {
		return writeOK(w, OpenAPI())
	})
	handle("GET /contributions", func(w http.ResponseWriter, _ *http.Request, r *Runtime, caller *activation) error {
		return writeOK(w, r.contributionCatalog(caller))
	})
	handle("POST /tools/{providerId}/{toolId}/invoke", func(w http.ResponseWriter, req *http.Request, r *Runtime, caller *activation) error {
		if !slices.Contains(caller.grants, "tools.invoke") {
			return failure("PERMISSION_DENIED", "tools.invoke is not granted")
		}
		input, err := readJSONBody[struct {
			Input json.RawMessage `json:"input"`
		}](req)
		if err != nil {
			return err
		}
		result, err := r.invoke(req.Context(), caller, req.PathValue("providerId"), req.PathValue("toolId"), input.Input)
		return writeJSONResult(w, result, err)
	})
	for _, prefix := range []string{"/game-data", "/plugin-data"} {
		handle("GET "+prefix+"/files", func(w http.ResponseWriter, req *http.Request, r *Runtime, caller *activation) error {
			return r.serveDataFiles(w, req, caller)
		})
		for _, method := range []string{"GET", "PUT", "DELETE"} {
			handle(method+" "+prefix+"/file", func(w http.ResponseWriter, req *http.Request, r *Runtime, caller *activation) error {
				return r.serveDataFile(w, req, caller)
			})
		}
	}

	registerAgentRoutes(handle)
	registerResourceRoutes(handle)
	registerImageRoutes(handle)
	registerStoryRoutes(handle)
	return mux
}

func preflightAPI(r *Runtime, caller *activation, method, route string) error {
	switch {
	case route == "/story/instances" && method == http.MethodPost:
		return nil
	case route == "/story" || strings.HasPrefix(route, "/story/"):
		perm := "stories.read"
		if method != http.MethodGet {
			perm = "stories.write"
		}
		if !slices.Contains(caller.grants, perm) || caller.context.Scope.StoryID == "" || caller.context.Scope.Kind != "game-instance" || caller.context.Scope.InstanceID == "" {
			return failure("PERMISSION_DENIED", "A bound Story and %s permission are required", perm)
		}
		if r.manager.stories == nil {
			return failure("UNSUPPORTED", "Story host is unavailable")
		}
	case strings.HasPrefix(route, "/project-content/"), strings.HasPrefix(route, "/library/"), strings.HasPrefix(route, "/assets/"), strings.HasPrefix(route, "/images/"):
		if r.manager.resources == nil {
			return failure("NOT_CONFIGURED", "Resource service is unavailable")
		}
		var perm string
		switch {
		case strings.HasPrefix(route, "/project-content/"):
			perm = "project.content.read"
			if method != http.MethodGet {
				perm = "project.content.write"
			}
		case strings.HasPrefix(route, "/library/"):
			perm = "library.read"
			if method != http.MethodGet {
				perm = "library.write"
			}
		case strings.HasPrefix(route, "/assets/"):
			perm = "assets.read"
			if method != http.MethodGet {
				perm = "assets.write"
			}
		case strings.HasPrefix(route, "/images/"):
			perm = "images.generate"
		}
		if !slices.Contains(caller.grants, perm) {
			return failure("PERMISSION_DENIED", "%s is not granted", perm)
		}
		if caller.context.Scope.ProjectID == "" {
			return failure("NOT_CONFIGURED", "Select a Project for resource capabilities")
		}
		if r.manager.resources.host == nil {
			return failure("NOT_CONFIGURED", "Resource service is unavailable")
		}
	case strings.HasPrefix(route, "/game-data/"), strings.HasPrefix(route, "/plugin-data/"):
		perm, kind := "gameData", Game
		if strings.HasPrefix(route, "/plugin-data/") {
			perm, kind = "pluginData", Plugin
		}
		if !slices.Contains(caller.grants, perm) || caller.release.Ref.Package.Kind != kind {
			return failure("PERMISSION_DENIED", "Own %s permission is required", perm)
		}
		if caller.process != nil {
			return failure("UNSUPPORTED", "This backend owns dataDir directly")
		}
	case strings.HasPrefix(route, "/agents/"):
		if r.manager.agents == nil {
			return failure("NOT_CONFIGURED", "Agent service is unavailable")
		}
		if !slices.Contains(caller.grants, "agents.run") {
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

func (r *Runtime) ServeHTTP(w http.ResponseWriter, request *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	if request.Host != strings.TrimPrefix(r.baseURL, "http://") {
		writeError(w, failure("PERMISSION_DENIED", "Runtime host mismatch"))
		return
	}
	if r.ctx.Err() != nil {
		writeError(w, failure("RUNTIME_UNAVAILABLE", "Runtime has stopped"))
		return
	}
	r.mu.RLock()
	status := r.status
	r.mu.RUnlock()
	if status != "running" {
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
	origin := request.Header.Get("Origin")
	if origin != "" && origin != r.baseURL && origin != r.parentOrigin {
		writeError(w, failure("PERMISSION_DENIED", "Runtime origin mismatch"))
		return
	}
	if origin != "" {
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Vary", "Origin")
	}
	if request.Method == http.MethodOptions {
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE")
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Last-Event-ID, X-Denova-Consumer")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var caller *activation
	token := strings.TrimPrefix(request.Header.Get("Authorization"), "Bearer ")
	consumerID := request.Header.Get("X-Denova-Consumer")
	for _, provider := range r.providers {
		if subtle.ConstantTimeCompare([]byte(token), []byte(provider.connection.Token)) == 1 {
			caller = provider
			break
		}
	}
	if caller == nil {
		r.mu.RLock()
		for id, consumer := range r.consumers {
			if subtle.ConstantTimeCompare([]byte(token), []byte(consumer.token)) == 1 && (consumerID == "" || consumerID == id) {
				caller, consumerID = r.owner, id
				break
			}
		}
		r.mu.RUnlock()
	}
	if caller == nil {
		writeError(w, failure("PERMISSION_DENIED", "A valid scope credential is required"))
		return
	}
	ctx, cancel := context.WithCancel(request.Context())
	defer cancel()
	stop := context.AfterFunc(r.ctx, cancel)
	defer stop()
	if consumerID != "" {
		r.mu.RLock()
		consumer, exists := r.consumers[consumerID]
		r.mu.RUnlock()
		if !exists || consumer.ctx.Err() != nil {
			writeError(w, failure("RUNTIME_UNAVAILABLE", "Plugin consumer has closed"))
			return
		}
		stopConsumer := context.AfterFunc(consumer.ctx, cancel)
		defer stopConsumer()
		ctx = context.WithValue(ctx, consumerContextKey{}, consumerRequest{id: consumerID, ctx: consumer.ctx})
	}
	request = request.WithContext(ctx)
	r.serveAPI(w, request, caller, strings.TrimPrefix(request.URL.Path, "/api/platform/v1"))
}

func (r *Runtime) serveView(w http.ResponseWriter, request *http.Request) error {
	if origin := request.Header.Get("Origin"); (origin != "" && origin != r.baseURL && origin != r.parentOrigin) || request.Header.Get("Sec-Fetch-Site") == "cross-site" && request.Method != "GET" && request.Method != "HEAD" {
		return failure("PERMISSION_DENIED", "View origin mismatch")
	}
	parts := strings.SplitN(strings.TrimPrefix(request.URL.Path, "/views/"), "/", 2)
	if !strings.HasPrefix(request.URL.Path, "/views/") || len(parts) != 2 {
		return failure("NOT_FOUND", "Unknown view")
	}
	for _, view := range r.owner.release.Manifest.Views {
		if view.ID != parts[0] {
			continue
		}
		if view.Source.Kind == "backend" {
			if r.owner.process == nil {
				return failure("RUNTIME_UNAVAILABLE", "Backend is not ready")
			}
			target, _ := url.Parse(r.owner.process.baseURL)
			proxy := httputil.NewSingleHostReverseProxy(target)
			proxy.Transport = localHTTPClient.Transport
			original := proxy.Director
			proxy.Director = func(req *http.Request) {
				original(req)
				req.URL.Path = path.Join(view.Source.Path, parts[1])
				req.Header.Del("Cookie")
				req.Header.Set("Authorization", "Bearer "+r.owner.process.token)
			}
			proxy.ModifyResponse = func(response *http.Response) error {
				response.Header.Del("Set-Cookie")
				response.Header.Del("Access-Control-Allow-Origin")
				response.Header.Set("Content-Security-Policy", "frame-ancestors "+r.parentOrigin)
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
	return failure("NOT_FOUND", "Undeclared view")
}

type FileSnapshot struct {
	Content  string `json:"content"`
	Revision string `json:"revision"`
}

func (r *Runtime) serveDataFiles(w http.ResponseWriter, request *http.Request, caller *activation) error {
	r.dataMu.Lock()
	defer r.dataMu.Unlock()
	if err := portablepath.PreflightTree(caller.dataDir); err != nil {
		return err
	}
	directory := request.URL.Query().Get("directory")
	if directory == "" {
		directory = "."
	} else if err := portablepath.Validate(directory); err != nil {
		return err
	}
	entries, err := os.ReadDir(filepath.Join(caller.dataDir, filepath.FromSlash(directory)))
	if err != nil {
		return err
	}
	items := make([]map[string]any, 0, len(entries))
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			return err
		}
		items = append(items, map[string]any{"path": path.Join(directory, entry.Name()), "directory": entry.IsDir(), "bytes": info.Size()})
	}
	return writeOK(w, map[string]any{"items": items})
}

func (r *Runtime) serveDataFile(w http.ResponseWriter, request *http.Request, caller *activation) error {
	r.dataMu.Lock()
	defer r.dataMu.Unlock()
	if err := portablepath.PreflightTree(caller.dataDir); err != nil {
		return err
	}
	name := request.URL.Query().Get("path")
	var mutation ContentDocument
	if request.Method == http.MethodPut || request.Method == http.MethodDelete {
		if err := readRequest(request, &mutation); err != nil {
			return err
		}
		name = mutation.Path
	}
	if err := portablepath.CheckNoCollision(caller.dataDir, name); err != nil {
		return failure("INVALID_ARGUMENT", "%v", err)
	}
	filePath := filepath.Join(caller.dataDir, filepath.FromSlash(name))
	snapshot, err := revisionfile.Read(request.Context(), filePath)
	if err != nil {
		return err
	}
	if request.Method == http.MethodGet {
		if !snapshot.Exists {
			return failure("NOT_FOUND", "File %s does not exist", name)
		}
		if len(snapshot.Content) > MaxFileBytes {
			return failure("LIMIT_EXCEEDED", "File exceeds text API limit")
		}
		if !utf8.Valid(snapshot.Content) {
			return failure("UNSUPPORTED", "The text file API requires UTF-8 content")
		}
		return writeOK(w, FileSnapshot{string(snapshot.Content), snapshot.Revision})
	}
	expected := revisionfile.MissingRevision
	if mutation.ExpectedRevision != nil {
		expected = *mutation.ExpectedRevision
		if expected == "" {
			return failure("INVALID_ARGUMENT", "expectedRevision must be null or a revision")
		}
	}
	if expected != snapshot.Revision {
		return failure("DOCUMENT_CONFLICT", "File %s changed since it was read", name)
	}
	if request.Method == http.MethodPut {
		result, err := revisionfile.ReplaceIfRevision(request.Context(), filePath, expected, []byte(mutation.Content), revisionfile.Options{FileMode: 0o600, DirectoryMode: 0o700})
		if err != nil {
			return err
		}
		return writeOK(w, map[string]string{"revision": result.Revision})
	}
	if snapshot.Exists {
		if err := os.Remove(filePath); err != nil {
			return err
		}
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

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
	for _, dep := range caller.release.Manifest.Requires {
		if dep.PluginID == provider.release.Manifest.ID && slices.Contains(dep.Contributions, id) {
			return true
		}
	}
	return false
}

type ToolResult struct {
	Content string          `json:"content"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (r *Runtime) invoke(ctx context.Context, caller *activation, providerID, toolID string, input json.RawMessage) (ToolResult, error) {
	return r.invokeTool(ctx, caller, providerID, toolID, input, consumerToolInvocation)
}

type toolInvocationAuthority uint8

const (
	consumerToolInvocation toolInvocationAuthority = iota
	authorizedAgentToolInvocation
)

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
	allowed := r.visible(caller, provider, toolID)
	if caller.release.Manifest.Game != nil && caller != provider {
		allowed = false
	}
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
	for _, tool := range provider.release.Manifest.contributions().Tools {
		if tool.ID != toolID {
			continue
		}
		if provider.process == nil {
			return ToolResult{}, failure("RUNTIME_UNAVAILABLE", "Tool backend is unavailable")
		}
		var definition ToolDefinition
		if err := readJSON(filepath.Join(r.manager.releasePath(provider.release.Ref), filepath.FromSlash(tool.Definition)), &definition); err != nil {
			return ToolResult{}, err
		}
		if (definition.Effect == "write" || definition.Effect == "propose") && authority != authorizedAgentToolInvocation && !slices.Contains(caller.grants, "tools.write") {
			return ToolResult{}, failure("PERMISSION_DENIED", "Side-effecting tools require explicit tools.write authorization")
		}
		schema, err := compileSchema(definition.InputSchema)
		if err != nil {
			return ToolResult{}, err
		}
		if err := validateValue(schema, input); err != nil {
			return ToolResult{}, err
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, provider.process.baseURL+tool.Endpoint.Path, strings.NewReader(string(input)))
		if err != nil {
			return ToolResult{}, err
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+provider.process.token)
		if consumer, ok := ctx.Value(consumerContextKey{}).(consumerRequest); ok {
			request.Header.Set("X-Denova-Consumer", consumer.id)
		}
		response, err := localHTTPClient.Do(request)
		if err != nil {
			return ToolResult{}, failure("RUNTIME_FAILED", "Call %s/%s: %v", providerID, toolID, err)
		}
		defer response.Body.Close()
		data, err := io.ReadAll(io.LimitReader(response.Body, MaxDefinitionBytes+1))
		if err != nil {
			return ToolResult{}, err
		}
		if len(data) > MaxDefinitionBytes {
			return ToolResult{}, failure("LIMIT_EXCEEDED", "Tool result exceeds limit")
		}
		if response.StatusCode != http.StatusOK {
			return ToolResult{}, failure("RUNTIME_FAILED", "Tool %s/%s returned HTTP %d", providerID, toolID, response.StatusCode)
		}
		var result ToolResult
		if err := decodeJSON(data, &result); err != nil {
			return ToolResult{}, err
		}
		if len(definition.OutputSchema) > 0 {
			schema, err := compileSchema(definition.OutputSchema)
			if err != nil {
				return ToolResult{}, err
			}
			if err := validateValue(schema, result.Data); err != nil {
				return ToolResult{}, err
			}
		}
		slog.Info("platform_tool_completed", "runtime", r.id, "provider", providerID, "tool", toolID)
		return result, nil
	}
	return ToolResult{}, failure("NOT_FOUND", "Unknown tool %s/%s", providerID, toolID)
}
