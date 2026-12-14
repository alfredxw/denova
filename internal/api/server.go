package api

import (
	"cmp"
	"compress/gzip"
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"

	hertzapp "github.com/cloudwego/hertz/pkg/app"
	hertzserver "github.com/cloudwego/hertz/pkg/app/server"
	"github.com/cloudwego/hertz/pkg/common/adaptor"
	hertzconfig "github.com/cloudwego/hertz/pkg/common/config"
	"github.com/cloudwego/hertz/pkg/protocol/consts"
	hertzgzip "github.com/hertz-contrib/gzip"

	"denova/config"
	"denova/internal/api/handlers"
	"denova/internal/api/sse"
	"denova/internal/app"
	"denova/internal/i18n"
	"denova/internal/observability"
	"denova/internal/update"
	"denova/internal/webfs"
)

// Release uploads need multipart overhead above the archive limit. Hertz spills
// large multipart files to disk; individual handlers enforce their content limits.
const maxRequestBodyBytes = int(update.MaxLocalArchiveBytes) + (1 << 20)

var allowedCORSOrigins = []string{
	"http://localhost:7788", "http://localhost:3000",
	"http://127.0.0.1:7788", "http://127.0.0.1:3000",
}

// Server owns the Hertz HTTP engine and its bound application runtime.
type Server struct {
	engine *hertzserver.Hertz
	app    *app.App
	port   string
	host   string
	access *remoteAccessGate
}

// NewServer constructs an HTTP server listening on the configured host and port.
func NewServer(application *app.App, port string) *Server {
	return NewServerWithListener(application, port, nil)
}

// NewServerWithListener constructs an HTTP server using a pre-bound listener.
func NewServerWithListener(application *app.App, port string, listener net.Listener) *Server {
	configureHertzLogging()
	host := config.HTTPListenHost(application.RemoteAccessConfig().AllowLANAccess)
	options := []hertzconfig.Option{
		hertzserver.WithHostPorts(host + ":" + port),
		hertzserver.WithMaxRequestBodySize(maxRequestBodyBytes),
	}
	if listener != nil {
		options = append(options, hertzserver.WithListener(listener))
	}
	h := hertzserver.Default(options...)
	streamShutdown, closeStreams := context.WithCancel(context.Background())
	h.OnShutdown = append(h.OnShutdown, func(context.Context) {
		slog.Info("http_server_shutdown_started")
		closeStreams()
	})
	accessGate := newRemoteAccessGate(application.RemoteAccessConfig, port)
	s := &Server{app: application, port: port, host: host, access: accessGate, engine: h}

	h.Use(sse.ShutdownMiddleware(streamShutdown), requestObservabilityMiddleware, corsMiddleware, accessGate.middleware, analyticsMiddleware(application))
	accessGate.registerRoutes(h)
	// Exclude every SSE route from gzip so browsers receive events as they arrive.
	h.Use(hertzgzip.Gzip(gzip.BestSpeed, hertzgzip.WithExcludedPathRegexes([]string{
		`^/api/.*/stream(?:\?.*)?$`,
		`^/api/(?:chat|interactive/chat|projects/[^/]+/(?:agent-chat/chat|events)|workspace/events)(?:\?.*)?$`,
	})))
	// Error envelopes must be correlated before gzip compresses the body.
	h.Use(errorEnvelopeMiddleware)

	ah := handlers.New(application)
	h.Any("/api/platform/manage/*path", platformManagementLocalHostMiddleware, ah.HandlePlatformManagement)
	apiGroup := h.Group("/api")
	ah.RegisterRoutes(apiGroup, apiGroup.Group("/projects/:project_id", ah.ProjectScopeMiddleware), localHostEffectMiddleware)
	registerStaticRoutes(h)
	return s
}

// Run starts the HTTP server and blocks until shutdown.
func (s *Server) Run() {
	slog.InfoContext(context.Background(), "http_server_started", "host", s.host, "port", s.port)
	s.engine.Spin()
	slog.InfoContext(context.Background(), "http_server_stopped")
}

// EnableDesktopAccess grants the owned desktop transport access. Call once before serving.
func (s *Server) EnableDesktopAccess(token, origin string) {
	s.access.desktopToken, s.access.desktopOrigin = token, origin
}

// RunUntil serves HTTP until ctx is canceled, triggering graceful shutdown.
func (s *Server) RunUntil(ctx context.Context) {
	s.engine.SetCustomSignalWaiter(func(failures chan error) error {
		select {
		case <-ctx.Done():
			return nil
		case err := <-failures:
			return err
		}
	})
	s.Run()
}

func registerStaticRoutes(h *hertzserver.Hertz) {
	if embedded := webfs.Handler(); embedded != nil {
		slog.InfoContext(context.Background(), "[startup] Serving embedded frontend")
		static := func(ctx context.Context, c *hertzapp.RequestContext) {
			req, err := adaptor.GetCompatRequest(&c.Request)
			if err != nil {
				c.AbortWithStatus(consts.StatusBadRequest)
				return
			}
			embedded.ServeHTTP(adaptor.GetCompatResponseWriter(&c.Response), req.WithContext(ctx))
		}
		h.GET("/*filepath", static)
		h.HEAD("/*filepath", static)
		return
	}
	if webRoot := resolveWebRoot(); webRoot != "" {
		slog.InfoContext(context.Background(), fmt.Sprintf("[startup] Web static asset directory: %s", webRoot))
		h.StaticFS("/", &hertzapp.FS{Root: webRoot, IndexNames: []string{"index.html"}, PathNotFound: spaFallbackHandler(webRoot)})
		return
	}
	slog.InfoContext(context.Background(), "[startup] Web static asset directory not found; registering API routes only")
}

func spaFallbackHandler(webRoot string) hertzapp.HandlerFunc {
	indexHTML, err := os.ReadFile(filepath.Join(webRoot, "index.html"))
	if err != nil {
		slog.ErrorContext(context.Background(), fmt.Sprintf("[startup] failed to read index.html; disabling SPA fallback: %v", err))
		return nil
	}
	return func(_ context.Context, c *hertzapp.RequestContext) {
		if m := string(c.Request.Method()); m != "GET" && m != "HEAD" {
			c.SetStatusCode(consts.StatusNotFound)
			return
		}
		c.SetContentType("text/html; charset=utf-8")
		c.SetStatusCode(consts.StatusOK)
		c.SetBodyString(string(indexHTML))
	}
}

func resolveWebRoot() string {
	var candidates []string
	if v := cmp.Or(os.Getenv("DENOVA_WEB_DIR"), os.Getenv("NOVA_WEB_DIR")); v != "" {
		candidates = append(candidates, v)
	}
	candidates = append(candidates, "web")
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		candidates = append(candidates, filepath.Join(dir, "web"), filepath.Join(dir, "..", "web"), filepath.Join(dir, "..", "..", "web"))
	}
	for _, candidate := range candidates {
		root := normalizeStaticRoot(candidate)
		if root == "" {
			continue
		}
		if _, err := os.Stat(filepath.Join(root, "src", "main.tsx")); err == nil {
			root = filepath.Join(root, "dist")
			if _, err := os.Stat(filepath.Join(root, "index.html")); err != nil {
				slog.WarnContext(context.Background(), "[startup] Compiled frontend missing; run pnpm --dir web build to enable browser access", "path", root)
				continue
			}
		}
		if fi, err := os.Stat(root); err == nil && fi.IsDir() {
			if _, err := os.Stat(filepath.Join(root, "index.html")); err == nil {
				return root
			}
		}
	}
	return ""
}

func normalizeStaticRoot(root string) string {
	if root == "" {
		return ""
	}
	if abs, err := filepath.Abs(root); err == nil {
		return abs
	}
	return filepath.Clean(root)
}

func corsMiddleware(ctx context.Context, c *hertzapp.RequestContext) {
	origin := string(c.Request.Header.Peek("Origin"))
	if slices.ContainsFunc(allowedCORSOrigins, func(o string) bool { return strings.EqualFold(origin, o) }) {
		c.Response.Header.Set("Access-Control-Allow-Origin", origin)
	}
	c.Response.Header.Set("Access-Control-Allow-Methods", "GET, POST, PATCH, DELETE, PUT, OPTIONS")
	c.Response.Header.Set("Access-Control-Allow-Headers", "Content-Type, X-Denova-Locale, X-Nova-Locale, Authorization")
	c.Response.Header.Set("Access-Control-Expose-Headers", observability.RequestIDHeader+", X-Denova-Auth")
	if string(c.Request.Method()) == "OPTIONS" {
		c.AbortWithStatus(consts.StatusNoContent)
		return
	}
	c.Next(ctx)
}

func localHostEffectMiddleware(ctx context.Context, c *hertzapp.RequestContext) {
	if !isLocalClientIP(requestClientIP(c)) {
		abortWithLocalizedError(c, consts.StatusForbidden, "api.access.localHostEffect")
		return
	}
	c.Next(ctx)
}

// platformManagementLocalHostMiddleware keeps host-bound extension management
// actions on loopback while allowing read-only and Project-scoped LAN requests.
func platformManagementLocalHostMiddleware(ctx context.Context, c *hertzapp.RequestContext) {
	if platformManagementHostOnly(string(c.Path()), string(c.Method())) && !isLocalClientIP(requestClientIP(c)) {
		c.AbortWithStatusJSON(consts.StatusForbidden, map[string]string{
			"error":      i18n.FromHeader(localeHeader(c)).T("api.access.localHostEffect"),
			"code":       "LOCAL_HOST_ONLY",
			"messageKey": "platform.errors.LOCAL_HOST_ONLY",
		})
		return
	}
	c.Next(ctx)
}

func platformManagementHostOnly(path, method string) bool {
	if method == "OPTIONS" {
		return false
	}
	parts := strings.Split(strings.Trim(strings.TrimPrefix(path, "/api/platform/manage"), "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		return true
	}
	if method == "GET" || method == "HEAD" {
		return (len(parts) == 3 && parts[0] == "instances" && parts[2] == "export") ||
			(len(parts) == 3 && parts[0] == "development" && parts[2] == "check") ||
			(len(parts) == 4 && parts[0] == "packages" && parts[3] == "update")
	}
	switch parts[0] {
	case "game-preferences":
		return !(len(parts) == 1 && method == "PATCH")
	case "instances":
		return !((len(parts) == 2 && (method == "PATCH" || method == "DELETE")) || (len(parts) == 3 && parts[2] == "stop" && method == "POST"))
	case "runtimes":
		return !((len(parts) == 3 && parts[2] == "stop" && method == "POST") || (len(parts) == 4 && parts[2] == "consumers" && method == "DELETE"))
	case "projects":
		return !((len(parts) == 3 && parts[2] == "extensions" && method == "PUT") || (len(parts) == 5 && parts[2] == "plugins" && parts[4] == "content" && method == "POST"))
	}
	return true
}

func abortWithLocalizedError(c *hertzapp.RequestContext, status int, key string) {
	c.AbortWithStatusJSON(status, map[string]string{"error": i18n.FromHeader(localeHeader(c)).T(key), "code": key})
}

func localeHeader(c *hertzapp.RequestContext) string {
	return strings.TrimSpace(firstHeader(c, "X-Denova-Locale", "X-Nova-Locale"))
}

func firstHeader(c *hertzapp.RequestContext, names ...string) string {
	for _, name := range names {
		if v := string(c.GetHeader(name)); v != "" {
			return v
		}
	}
	return ""
}

func requestClientIP(c *hertzapp.RequestContext) string {
	remote := directClientIP(c)
	if isLocalClientIP(remote) {
		if forwarded := forwardedClientIP(string(c.Request.Header.Peek("X-Forwarded-For"))); forwarded != "" {
			return forwarded
		}
	}
	return remote
}

func directClientIP(c *hertzapp.RequestContext) string {
	if addr := c.RemoteAddr(); addr != nil {
		if host, _, err := net.SplitHostPort(strings.TrimSpace(addr.String())); err == nil {
			return host
		}
		if s := addr.String(); s != "" {
			return s
		}
	}
	return c.ClientIP()
}

func forwardedClientIP(header string) string {
	for _, part := range strings.Split(header, ",") {
		if value := strings.TrimSpace(part); net.ParseIP(value) != nil {
			return value
		}
	}
	return ""
}

func isLocalClientIP(value string) bool {
	ip := net.ParseIP(strings.TrimSpace(value))
	return ip != nil && (ip.IsLoopback() || ip.IsUnspecified())
}
