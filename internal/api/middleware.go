package api

import (
	"context"
	"net"
	"slices"
	"strings"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/protocol/consts"

	"denova/internal/i18n"
	"denova/internal/observability"
)

var allowedCORSOrigins = []string{
	"http://localhost:7788", "http://localhost:3000",
	"http://127.0.0.1:7788", "http://127.0.0.1:3000",
}

func corsMiddleware(ctx context.Context, c *app.RequestContext) {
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

func localHostEffectMiddleware(ctx context.Context, c *app.RequestContext) {
	if !isLocalClientIP(requestClientIP(c)) {
		abortWithLocalizedError(c, consts.StatusForbidden, "api.access.localHostEffect")
		return
	}
	c.Next(ctx)
}

// platformManagementLocalHostMiddleware keeps host-bound extension management
// actions on loopback while allowing read-only and Project-scoped LAN requests.
func platformManagementLocalHostMiddleware(ctx context.Context, c *app.RequestContext) {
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

func abortWithLocalizedError(c *app.RequestContext, status int, key string) {
	c.AbortWithStatusJSON(status, map[string]string{"error": i18n.FromHeader(localeHeader(c)).T(key), "code": key})
}

func localeHeader(c *app.RequestContext) string {
	return strings.TrimSpace(firstHeader(c, "X-Denova-Locale", "X-Nova-Locale"))
}

func firstHeader(c *app.RequestContext, names ...string) string {
	for _, name := range names {
		if v := string(c.GetHeader(name)); v != "" {
			return v
		}
	}
	return ""
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func requestClientIP(c *app.RequestContext) string {
	remote := directClientIP(c)
	if isLocalClientIP(remote) {
		if forwarded := forwardedClientIP(string(c.Request.Header.Peek("X-Forwarded-For"))); forwarded != "" {
			return forwarded
		}
	}
	return remote
}

func directClientIP(c *app.RequestContext) string {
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
