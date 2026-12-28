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
	"time"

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
		hertzserver.WithExitWaitTime(3 * time.Second),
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
	// Exclude SSE streams and already-compressed binary/range endpoints from gzip
	// so events flush immediately and images/audio/archives never waste CPU or break 206 ranges.
	h.Use(hertzgzip.Gzip(gzip.BestSpeed,
		hertzgzip.WithExcludedExtensions([]string{
			".png", ".gif", ".jpeg", ".jpg", ".webp", ".ico",
			".woff2", ".woff", ".mp3", ".mp4", ".wav", ".ogg",
			".zip", ".gz", ".br", ".zst", ".pdf",
		}),
		hertzgzip.WithExcludedPathRegexes([]string{
			`^/api/.*/stream(?:\?.*)?$`,
			`^/api/(?:chat|interactive/chat|projects/[^/]+/(?:agent-chat/chat|events)|workspace/events)(?:\?.*)?$`,
			`^/api/books/cover(?:\?.*)?$`,
			`^/api/projects/[^/]+/(?:files/asset|attachments/[^/]+)(?:\?.*)?$`,
			`^/api/speech(?:\?.*)?$`,
			`^/api/platform/manage/.*(?:/cover|/archive|/export|/content)(?:\?.*)?$`,
			`^/api/resource-exchange/(?:export|(?:exports|backups)/[^/]+/download)(?:\?.*)?$`,
		}),
	))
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
	if !classifyClientAccess(c).isDirectLocal {
		abortWithLocalizedError(c, consts.StatusForbidden, "api.access.localHostEffect")
		return
	}
	c.Next(ctx)
}

// platformManagementLocalHostMiddleware keeps host-bound extension management
// actions on loopback while allowing read-only and Project-scoped LAN requests.
func platformManagementLocalHostMiddleware(ctx context.Context, c *hertzapp.RequestContext) {
	if platformManagementHostOnly(string(c.Path()), string(c.Method())) && !classifyClientAccess(c).isDirectLocal {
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

type clientAccess struct {
	clientIP      string
	isDirectLocal bool
	isProxied     bool
}

// classifyClientAccess resolves the effective client IP and whether the request
// is a direct local-host call. Any non-loopback peer, remote forwarding hop,
// non-local Host/X-Forwarded-Host, bare HTTPS reverse proxy, or malformed
// forwarding header fails closed as non-local.
func classifyClientAccess(c *hertzapp.RequestContext) clientAccess {
	direct := directClientIP(c)
	if !isLocalClientIP(direct) {
		return clientAccess{clientIP: direct, isDirectLocal: false, isProxied: false}
	}
	xff := strings.TrimSpace(string(c.Request.Header.Peek("X-Forwarded-For")))
	xRealIP := strings.TrimSpace(string(c.Request.Header.Peek("X-Real-IP")))
	cfIP := strings.TrimSpace(string(c.Request.Header.Peek("CF-Connecting-IP")))
	trueClientIP := strings.TrimSpace(string(c.Request.Header.Peek("True-Client-IP")))
	forwarded := strings.TrimSpace(string(c.Request.Header.Peek("Forwarded")))
	xfHost := strings.TrimSpace(string(c.Request.Header.Peek("X-Forwarded-Host")))
	xfProto := strings.TrimSpace(string(c.Request.Header.Peek("X-Forwarded-Proto")))
	proxied := xff != "" || xRealIP != "" || cfIP != "" || trueClientIP != "" || forwarded != "" || xfHost != "" || xfProto != ""

	for _, hdr := range []string{cfIP, trueClientIP, xRealIP} {
		if hdr == "" {
			continue
		}
		ip, ok := parseHeaderIP(hdr)
		if !ok {
			return clientAccess{clientIP: "", isDirectLocal: false, isProxied: true}
		}
		if !isLocalClientIP(ip) {
			return clientAccess{clientIP: ip, isDirectLocal: false, isProxied: true}
		}
	}
	if forwarded != "" {
		ip, ok := rfcForwardedClientIP(forwarded)
		if !ok {
			return clientAccess{clientIP: "", isDirectLocal: false, isProxied: true}
		}
		if !isLocalClientIP(ip) {
			return clientAccess{clientIP: ip, isDirectLocal: false, isProxied: true}
		}
	}
	clientIP := direct
	if xff != "" {
		ip, ok := forwardedClientIP(xff)
		if !ok {
			return clientAccess{clientIP: "", isDirectLocal: false, isProxied: true}
		}
		clientIP = ip
		if !isLocalClientIP(ip) {
			return clientAccess{clientIP: ip, isDirectLocal: false, isProxied: true}
		}
	}
	if host := strings.TrimSpace(string(c.Host())); host != "" && !isLocalHostHeader(host) {
		return clientAccess{clientIP: clientIP, isDirectLocal: false, isProxied: proxied}
	}
	if xfHost != "" && !isLocalHostHeader(xfHost) {
		return clientAccess{clientIP: clientIP, isDirectLocal: false, isProxied: true}
	}
	if (strings.EqualFold(xfProto, "https") || strings.EqualFold(xfProto, "wss")) && xfHost == "" {
		return clientAccess{clientIP: clientIP, isDirectLocal: false, isProxied: true}
	}
	return clientAccess{clientIP: clientIP, isDirectLocal: true, isProxied: proxied}
}

func requestClientIP(c *hertzapp.RequestContext) string {
	return classifyClientAccess(c).clientIP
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

func parseHeaderIP(raw string) (string, bool) {
	v := strings.TrimSpace(strings.Trim(raw, `"`))
	if v == "" {
		return "", false
	}
	if strings.HasPrefix(v, "[") {
		if host, _, err := net.SplitHostPort(v); err == nil {
			v = host
		} else if strings.HasSuffix(v, "]") {
			v = v[1 : len(v)-1]
		}
	} else if strings.Count(v, ":") == 1 {
		if host, _, err := net.SplitHostPort(v); err == nil {
			v = host
		}
	}
	ip := net.ParseIP(v)
	if ip == nil {
		return "", false
	}
	return ip.String(), true
}

// forwardedClientIP walks X-Forwarded-For right-to-left, skipping trusted local
// loopback proxy hops, and returns the rightmost non-loopback IP. Any malformed
// token fails closed (valid=false).
func forwardedClientIP(header string) (string, bool) {
	parts := strings.Split(header, ",")
	lastLocal := ""
	for i := len(parts) - 1; i >= 0; i-- {
		raw := strings.TrimSpace(parts[i])
		if raw == "" {
			continue
		}
		ip, ok := parseHeaderIP(raw)
		if !ok {
			return "", false
		}
		if !isLocalClientIP(ip) {
			return ip, true
		}
		if lastLocal == "" {
			lastLocal = ip
		}
	}
	return lastLocal, lastLocal != ""
}

func rfcForwardedClientIP(header string) (string, bool) {
	entries := strings.Split(header, ",")
	lastLocal := ""
	seenFor := false
	for i := len(entries) - 1; i >= 0; i-- {
		entry := strings.TrimSpace(entries[i])
		if entry == "" {
			continue
		}
		for _, param := range strings.Split(entry, ";") {
			k, v, ok := strings.Cut(strings.TrimSpace(param), "=")
			if !ok || !strings.EqualFold(strings.TrimSpace(k), "for") {
				continue
			}
			seenFor = true
			ip, valid := parseHeaderIP(v)
			if !valid {
				return "", false
			}
			if !isLocalClientIP(ip) {
				return ip, true
			}
			if lastLocal == "" {
				lastLocal = ip
			}
		}
	}
	if !seenFor {
		return "", false
	}
	return lastLocal, lastLocal != ""
}

func isLocalHostHeader(raw string) bool {
	parts := strings.Split(raw, ",")
	seen := false
	for _, part := range parts {
		h := strings.TrimSpace(part)
		if h == "" {
			continue
		}
		seen = true
		host := h
		if strings.HasPrefix(host, "[") {
			if splitHost, _, err := net.SplitHostPort(host); err == nil {
				host = splitHost
			} else if strings.HasSuffix(host, "]") {
				host = host[1 : len(host)-1]
			}
		} else if strings.Count(host, ":") == 1 {
			if splitHost, _, err := net.SplitHostPort(host); err == nil {
				host = splitHost
			}
		}
		if !strings.EqualFold(host, "localhost") && !isLocalClientIP(host) {
			return false
		}
	}
	return seen
}

func isLocalClientIP(value string) bool {
	ip := net.ParseIP(strings.TrimSpace(value))
	return ip != nil && (ip.IsLoopback() || ip.IsUnspecified())
}
