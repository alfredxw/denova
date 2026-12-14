package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/common/hlog"

	"denova/internal/analytics"
	application "denova/internal/app"
	"denova/internal/observability"
)

const errorDiagnosticsKey = "denova.error_diagnostics"

type errorDiagnostics struct{ message, code, detail string }

// requestObservabilityMiddleware assigns a server-owned request ID and logs one completion record.
func requestObservabilityMiddleware(ctx context.Context, c *app.RequestContext) {
	started := time.Now()
	requestID, genErr := observability.NewRequestID()
	ctx = observability.WithRequestID(ctx, requestID)
	c.Header(observability.RequestIDHeader, requestID)
	if genErr != nil {
		slog.ErrorContext(ctx, "request_id_generation_degraded", "error", genErr)
	}
	c.Next(ctx)

	status := c.Response.StatusCode()
	diag, _ := c.Value(errorDiagnosticsKey).(errorDiagnostics)
	if diag == (errorDiagnostics{}) {
		diag = enrichJSONErrorResponse(c, requestID, status)
	}
	level := slog.LevelDebug
	if status >= 500 {
		level = slog.LevelError
	} else if status >= 400 {
		level = slog.LevelWarn
	}
	attrs := []slog.Attr{
		slog.String("method", string(c.Request.Method())),
		slog.String("route", firstNonEmpty(strings.TrimSpace(c.FullPath()), string(c.Request.Path()))),
		slog.Int("status", status), slog.Duration("duration", time.Since(started)),
	}
	for _, pair := range [][2]string{{"error_code", diag.code}, {"error", diag.message}, {"error_detail", diag.detail}} {
		if pair[1] != "" {
			attrs = append(attrs, slog.String(pair[0], pair[1]))
		}
	}
	slog.LogAttrs(ctx, level, "http_request_completed", attrs...)
}

// errorEnvelopeMiddleware correlates JSON error envelopes before gzip compresses the body.
func errorEnvelopeMiddleware(ctx context.Context, c *app.RequestContext) {
	c.Next(ctx)
	if diag := enrichJSONErrorResponse(c, observability.RequestID(ctx), c.Response.StatusCode()); diag != (errorDiagnostics{}) {
		c.Set(errorDiagnosticsKey, diag)
	}
}

func enrichJSONErrorResponse(c *app.RequestContext, requestID string, status int) errorDiagnostics {
	ct := strings.ToLower(string(c.Response.Header.ContentType()))
	if status < 400 || c.Response.IsBodyStream() || (!strings.Contains(ct, "application/json") && !strings.Contains(ct, "+json")) {
		return errorDiagnostics{}
	}
	var payload map[string]any
	if body := c.Response.Body(); len(body) == 0 || json.Unmarshal(body, &payload) != nil || payload == nil {
		return errorDiagnostics{}
	}
	payload[observability.RequestIDField] = requestID
	if code, _ := payload["code"].(string); code == "" {
		payload["code"] = fmt.Sprintf("http.%d", status)
	}
	observability.EnrichError(payload, string(c.Method())+" "+c.FullPath())
	updated, err := json.Marshal(payload)
	if err != nil {
		return errorDiagnostics{}
	}
	c.Response.SetBody(updated)
	msg, _ := payload["error"].(string)
	code, _ := payload["code"].(string)
	details, _ := payload["details"].(map[string]any)
	detail, _ := details["detail"].(string)
	return errorDiagnostics{strings.TrimSpace(msg), strings.TrimSpace(code), detail}
}

// analyticsMiddleware records coarse API error metrics without capturing user content or paths.
func analyticsMiddleware(appSvc *application.App) app.HandlerFunc {
	return func(ctx context.Context, c *app.RequestContext) {
		defer func() {
			if recovered := recover(); recovered != nil {
				appSvc.Analytics().RecoveredPanic()
				panic(recovered)
			}
		}()
		c.Next(ctx)
		if route, status := c.FullPath(), c.Response.StatusCode(); status >= 400 && strings.HasPrefix(route, "/api/") && !strings.HasPrefix(route, "/api/analytics") {
			appSvc.Analytics().APIError(analyticsRouteFeature(route), analyticsOperation(c), analyticsAPIError(c), status)
		}
	}
}

var (
	analyticsFeatureRoutes = []struct {
		part    string
		feature analytics.Feature
	}{
		{"/interactive", analytics.Game}, {"/agent-chat", analytics.Chat}, {"/images", analytics.Image},
		{"/lore", analytics.Library}, {"/snapshots", analytics.Versions}, {"/automation", analytics.Automation},
		{"/resource-market", analytics.Resources}, {"/resource-exchange", analytics.Resources}, {"/platform", analytics.Resources},
		{"/book", analytics.Writing}, {"/chat", analytics.Writing}, {"/comments", analytics.Writing},
		{"/projects", analytics.Projects},
	}
	platformManageOps = map[string]string{
		"/plugin-pages": "plugin_pages", "/catalog": "extension_catalog", "/development": "extension_development",
		"/runtimes": "extension_runtimes", "/instances": "game_instances", "/game-preferences": "game_preferences",
	}
	analyticsMethodOps = map[string]string{"GET": "read", "HEAD": "read", "POST": "create", "PUT": "update", "PATCH": "update", "DELETE": "delete"}
	analyticsStatusErr = map[int]analytics.ErrorCode{
		400: analytics.ErrorInvalidRequest, 422: analytics.ErrorInvalidRequest, 401: analytics.ErrorAuthentication,
		403: analytics.ErrorPermission, 404: analytics.ErrorNotFound, 408: analytics.ErrorTimeout,
		504: analytics.ErrorTimeout, 409: analytics.ErrorConflict, 429: analytics.ErrorRateLimit,
	}
)

func analyticsRouteFeature(route string) analytics.Feature {
	for _, r := range analyticsFeatureRoutes {
		if strings.Contains(route, r.part) {
			return r.feature
		}
	}
	return ""
}

func analyticsOperation(c *app.RequestContext) string {
	method := string(c.Method())
	if method == "GET" {
		if c.FullPath() == "/api/books/cover" {
			return "book_cover"
		}
		if c.FullPath() == "/api/platform/manage/*path" {
			if op, ok := platformManageOps[c.Param("path")]; ok {
				return op
			}
		}
	}
	return firstNonEmpty(analyticsMethodOps[method], "other")
}

func analyticsAPIError(c *app.RequestContext) analytics.ErrorCode {
	var resp struct {
		Code string `json:"code"`
	}
	if body := c.Response.Body(); len(body) <= 64*1024 {
		_ = json.Unmarshal(body, &resp)
	}
	switch resp.Code {
	case "api.access.localHostEffect":
		return analytics.ErrorLocalOnly
	case "NOT_CONFIGURED", "api.workspace.noWorkspace":
		return analytics.ErrorNotConfigured
	}
	if code, ok := analyticsStatusErr[c.Response.StatusCode()]; ok {
		return code
	}
	return analytics.ErrorHTTP
}

var (
	installHertzLogger sync.Once
	hertzSlogLevels    = map[hlog.Level]slog.Level{
		hlog.LevelTrace: slog.LevelDebug - 4, hlog.LevelDebug: slog.LevelDebug, hlog.LevelInfo: slog.LevelInfo,
		hlog.LevelNotice: slog.LevelInfo + 2, hlog.LevelWarn: slog.LevelWarn, hlog.LevelError: slog.LevelError,
		hlog.LevelFatal: slog.LevelError + 4,
	}
)

func configureHertzLogging() { installHertzLogger.Do(func() { hlog.SetLogger(&hertzSlogLogger{}) }) }

type hertzSlogLogger struct{ minimumLevel atomic.Int32 }

var _ hlog.FullLogger = (*hertzSlogLogger)(nil)

func (l *hertzSlogLogger) Trace(v ...any)             { l.p(hlog.LevelTrace, v) }
func (l *hertzSlogLogger) Debug(v ...any)             { l.p(hlog.LevelDebug, v) }
func (l *hertzSlogLogger) Info(v ...any)              { l.p(hlog.LevelInfo, v) }
func (l *hertzSlogLogger) Notice(v ...any)            { l.p(hlog.LevelNotice, v) }
func (l *hertzSlogLogger) Warn(v ...any)              { l.p(hlog.LevelWarn, v) }
func (l *hertzSlogLogger) Error(v ...any)             { l.p(hlog.LevelError, v) }
func (l *hertzSlogLogger) Fatal(v ...any)             { l.p(hlog.LevelFatal, v) }
func (l *hertzSlogLogger) Tracef(f string, v ...any)  { l.pf(hlog.LevelTrace, f, v) }
func (l *hertzSlogLogger) Debugf(f string, v ...any)  { l.pf(hlog.LevelDebug, f, v) }
func (l *hertzSlogLogger) Infof(f string, v ...any)   { l.pf(hlog.LevelInfo, f, v) }
func (l *hertzSlogLogger) Noticef(f string, v ...any) { l.pf(hlog.LevelNotice, f, v) }
func (l *hertzSlogLogger) Warnf(f string, v ...any)   { l.pf(hlog.LevelWarn, f, v) }
func (l *hertzSlogLogger) Errorf(f string, v ...any)  { l.pf(hlog.LevelError, f, v) }
func (l *hertzSlogLogger) Fatalf(f string, v ...any)  { l.pf(hlog.LevelFatal, f, v) }
func (l *hertzSlogLogger) CtxTracef(c context.Context, f string, v ...any) {
	l.cf(c, hlog.LevelTrace, f, v)
}
func (l *hertzSlogLogger) CtxDebugf(c context.Context, f string, v ...any) {
	l.cf(c, hlog.LevelDebug, f, v)
}
func (l *hertzSlogLogger) CtxInfof(c context.Context, f string, v ...any) {
	l.cf(c, hlog.LevelInfo, f, v)
}
func (l *hertzSlogLogger) CtxNoticef(c context.Context, f string, v ...any) {
	l.cf(c, hlog.LevelNotice, f, v)
}
func (l *hertzSlogLogger) CtxWarnf(c context.Context, f string, v ...any) {
	l.cf(c, hlog.LevelWarn, f, v)
}
func (l *hertzSlogLogger) CtxErrorf(c context.Context, f string, v ...any) {
	l.cf(c, hlog.LevelError, f, v)
}
func (l *hertzSlogLogger) CtxFatalf(c context.Context, f string, v ...any) {
	l.cf(c, hlog.LevelFatal, f, v)
}
func (l *hertzSlogLogger) SetLevel(level hlog.Level) { l.minimumLevel.Store(int32(level)) }
func (*hertzSlogLogger) SetOutput(io.Writer)         {}

func (l *hertzSlogLogger) p(lv hlog.Level, v []any) {
	l.log(context.Background(), lv, fmt.Sprint(v...))
}
func (l *hertzSlogLogger) pf(lv hlog.Level, f string, v []any) {
	l.log(context.Background(), lv, fmt.Sprintf(f, v...))
}
func (l *hertzSlogLogger) cf(c context.Context, lv hlog.Level, f string, v []any) {
	l.log(c, lv, fmt.Sprintf(f, v...))
}

func (l *hertzSlogLogger) log(ctx context.Context, level hlog.Level, message string) {
	if ctx == nil {
		ctx = context.Background()
	}
	if level >= hlog.Level(l.minimumLevel.Load()) {
		slevel, ok := hertzSlogLevels[level]
		if !ok {
			slevel = slog.LevelInfo
		}
		slog.Default().Log(ctx, slevel, strings.TrimSpace(message), "component", "hertz")
	}
	if level == hlog.LevelFatal {
		os.Exit(1)
	}
}
