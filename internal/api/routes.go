package api

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	hertzapp "github.com/cloudwego/hertz/pkg/app"
	hertzserver "github.com/cloudwego/hertz/pkg/app/server"
	"github.com/cloudwego/hertz/pkg/common/adaptor"
	"github.com/cloudwego/hertz/pkg/protocol/consts"

	"denova/internal/api/handlers"
	"denova/internal/webfs"
)

func (s *Server) registerRoutes(h *hertzserver.Hertz) {
	ah := handlers.New(s.app)
	h.Any("/api/platform/manage/*path", platformManagementLocalHostMiddleware, ah.HandlePlatformManagement)
	api := h.Group("/api")
	projects := api.Group("/projects/:project_id", ah.ProjectScopeMiddleware)
	ah.RegisterRoutes(api, projects, localHostEffectMiddleware)
	registerStaticRoutes(h)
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
	if v := os.Getenv("DENOVA_WEB_DIR"); v != "" {
		candidates = append(candidates, v)
	} else if v := os.Getenv("NOVA_WEB_DIR"); v != "" {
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
