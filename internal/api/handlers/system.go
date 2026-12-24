package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	_ "time/tzdata" // Keep viewer date boundaries available in native release binaries.

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/route"
	"github.com/hertz-contrib/websocket"

	"denova/internal/analytics"
	"denova/internal/api/sse"
	"denova/internal/app/activity"
	automationapp "denova/internal/app/automation"
	statisticsapp "denova/internal/app/statistics"
	"denova/internal/automation"
	projectdomain "denova/internal/project"
	"denova/internal/terminal"
	"denova/internal/update"
)

const terminalWriteWait = 30 * time.Second

var terminalUpgrader = websocket.HertzUpgrader{ReadBufferSize: 16 * 1024, WriteBufferSize: 16 * 1024, CheckOrigin: allowedTerminalOrigin}

type (
	analyticsEnabledReq struct {
		Enabled *bool `json:"enabled"`
	}
	analyticsFeatureReq struct {
		Feature analytics.Feature `json:"feature"`
	}
	analyticsErrReq struct {
		Code analytics.ErrorCode `json:"error_code"`
	}
	terminalSessionResponse struct {
		terminal.Info
		Token string `json:"token"`
	}
	terminalSocket interface {
		Close() error
		ReadMessage() (int, []byte, error)
		SetWriteDeadline(time.Time) error
		WriteMessage(int, []byte) error
	}
)

func (h *Handlers) registerSystemRoutes(api, projects *route.RouterGroup) {
	au, auto := api.Group("/automations"), h.app.Automation()
	au.GET("", func(_ context.Context, c *app.RequestContext) {
		if pid, ws, ok := requireAutomationTarget(c, "catalog"); ok {
			tasks, err := auto.ListForProject(pid, ws)
			respondJSON(c, automation.ListResult{Tasks: tasks}, err, 500)
		}
	})
	au.GET("/templates", func(_ context.Context, c *app.RequestContext) {
		c.JSON(200, automation.TemplateListResult{Templates: auto.Templates(c.Query("locale"))})
	})
	au.GET("/catalog", func(ctx context.Context, c *app.RequestContext) {
		if groups, err := auto.CatalogSnapshot(); err != nil {
			slog.ErrorContext(ctx, "[automation] failed to resolve Project catalog", "err", err)
			writeErrorKey(c, 500, "api.automation.catalogReadFailed")
		} else {
			c.JSON(200, struct {
				Projects []automationapp.ProjectCatalog `json:"projects"`
			}{groups})
		}
	})
	au.POST("", bindCall("", 400, func(_ context.Context, _ *app.RequestContext, req automation.TaskDefinition) (any, error) {
		return auto.Create(req)
	}))
	au.GET("/inbox", func(_ context.Context, c *app.RequestContext) {
		if pid, ws, ok := requireAutomationTarget(c, "inbox"); ok {
			items, err := auto.InboxForProject(pid, ws)
			respondJSON(c, automation.InboxListResult{Items: items}, err, 500)
		}
	})
	au.POST("/inbox/:item_id/dismiss", callJSON(500, func(_ context.Context, c *app.RequestContext) (any, error) {
		return auto.DismissInboxItem(c.Param("item_id"))
	}))
	au.POST("/inbox/:item_id/read", callJSON(500, func(_ context.Context, c *app.RequestContext) (any, error) {
		return auto.MarkInboxItemRead(c.Param("item_id"))
	}))
	au.PATCH("/:id", func(_ context.Context, c *app.RequestContext) {
		if req, ok := bindJSON[automation.Task](c, ""); ok {
			task, err := auto.Update(c.Param("id"), req)
			respondAutomationTask(c, task, err, 400)
		}
	})
	au.DELETE("/:id", func(_ context.Context, c *app.RequestContext) {
		respondAutomationTask(c, map[string]string{"message": "deleted"}, auto.Delete(c.Param("id")), 400)
	})
	au.POST("/:id/check", callJSON(500, func(ctx context.Context, c *app.RequestContext) (any, error) {
		items, err := auto.CheckTriggers(ctx, c.Param("id"))
		return automation.InboxListResult{Items: items}, err
	}))
	au.POST("/:id/run", func(ctx context.Context, c *app.RequestContext) {
		if req, ok := bindJSON[struct {
			CommandID       string                       `json:"command_id"`
			TriggerEvidence []automation.TriggerEvidence `json:"trigger_evidence"`
		}](c, "?"); ok {
			if run, err := auto.StartTask(ctx, c.Param("id"), req.CommandID, req.TriggerEvidence); err == nil {
				c.JSON(202, map[string]automation.RunRecord{"run": run})
			} else {
				writeError(c, choose(errors.Is(err, automation.ErrTaskNotFound), 404, 500), err.Error())
			}
		}
	})

	act, up := h.app.Activity(), api.Group("/update")
	up.GET("/status", func(ctx context.Context, c *app.RequestContext) {
		if res, err := h.app.UpdateStatus(); err != nil {
			slog.ErrorContext(ctx, "update_status_failed", "error", err)
			writeErrorKey(c, 500, "api.update.checkFailed", "detail", err.Error())
		} else {
			c.Header("Cache-Control", "no-store")
			c.JSON(200, res)
		}
	})
	up.GET("/check", h.HandleUpdateCheck)
	up.GET("/notes", func(ctx context.Context, c *app.RequestContext) {
		if res, err := act.UpdateNotes(ctx, c.Query("from"), c.Query("to"), requestLocale(c)); err == nil {
			c.JSON(200, res)
		} else {
			slog.WarnContext(ctx, "update_notes_failed", "from_version", c.Query("from"), "to_version", c.Query("to"), "error", err)
			writeErrorKey(c, choose(errors.Is(err, activity.ErrUpdateNotesRange), 400, 502), choose(errors.Is(err, activity.ErrUpdateNotesRange), "api.update.notesRangeInvalid", "api.update.notesFailed"))
		}
	})
	up.POST("/install", h.HandleUpdateInstall)
	up.POST("/install/stream", func(ctx context.Context, c *app.RequestContext) {
		task := h.app.StartInstallUpdateTask(requestLocale(c))
		slog.InfoContext(ctx, fmt.Sprintf("[update-sse] attach install task_id=%s", task.ID()))
		sse.StreamTask(ctx, c, task)
	})
	up.POST("/upload", h.HandleUpdateUpload)
	up.POST("/apply", func(ctx context.Context, c *app.RequestContext) {
		req := struct {
			When string `json:"when"`
		}{When: "now"}
		if len(c.Request.Body()) != 0 && c.BindJSON(&req) != nil {
			writeErrorKey(c, 400, "api.update.applyFailed")
			return
		}
		res, err := h.app.ScheduleUpdateRestart(ctx, req.When)
		respondUpdateGateway(ctx, c, "apply", "api.update.applyFailed", res, err)
	})

	an, stats := api.Group("/analytics"), h.app.Analytics()
	an.GET("", func(_ context.Context, c *app.RequestContext) { c.JSON(200, stats.Preferences()) })
	an.PATCH("", func(ctx context.Context, c *app.RequestContext) {
		if req, ok := bindAnalyticsJSON(c, func(r analyticsEnabledReq) bool { return r.Enabled != nil }); ok {
			if prefs, err := stats.SetEnabled(*req.Enabled); err != nil {
				slog.ErrorContext(ctx, "analytics_preferences_save_failed", "error", err)
				writeErrorKey(c, 500, "settings.analytics.saveFailed")
			} else {
				c.JSON(200, prefs)
			}
		}
	})
	an.POST("/activity", analyticsNoop(func(r analyticsFeatureReq) bool { return r.Feature.Valid() }, func(r analyticsFeatureReq) { stats.Activity(r.Feature) }))
	an.POST("/open", analyticsNoop[struct{}](nil, func(struct{}) { stats.Opened() }))
	an.POST("/error", analyticsNoop(func(r analyticsErrReq) bool { return analytics.ValidClientError(r.Code) }, func(r analyticsErrReq) { stats.ClientError(r.Code) }))

	api.GET("/activity/summary", localeCall(act.ActivitySummary))
	api.GET("/messages", localeCall(act.Messages))
	api.POST("/messages/read-all", localeCall(act.MarkAllMessagesRead))
	api.POST("/messages/:id/read", func(_ context.Context, c *app.RequestContext) {
		if id, err := url.PathUnescape(c.Param("id")); err != nil {
			writeError(c, 400, err.Error())
		} else {
			item, err := act.MarkMessageRead(id, requestLocale(c))
			respondJSON(c, item, err, 400)
		}
	})
	api.GET("/statistics", h.handleStatistics)
	api.GET("/status", func(_ context.Context, c *app.RequestContext) {
		hasState, stateCtx := h.app.Status()
		c.JSON(200, map[string]any{"has_state": hasState, "context": stateCtx})
	})

	projects.POST("/terminal/sessions", scoped(func(ctx context.Context, c *app.RequestContext, scope projectdomain.Layout) {
		h.withTerminal(func(ctx context.Context, c *app.RequestContext, mgr *terminal.Manager) {
			var req struct {
				OwnerTabID string `json:"owner_tab_id"`
				ProfileID  string `json:"profile_id"`
				Title      string `json:"title"`
				Cols       int    `json:"cols"`
				Rows       int    `json:"rows"`
			}
			if c.BindAndValidate(&req) != nil || strings.TrimSpace(req.OwnerTabID) == "" {
				writeErrorKey(c, 400, "api.common.invalidBody")
				return
			}
			profileID := strings.TrimSpace(req.ProfileID)
			cmd, err := mgr.ResolveStartupCommand(profileID)
			if err != nil {
				writeTerminalError(ctx, c, err)
				return
			}
			if sess, err := mgr.Create(terminal.Spec{
				OwnerTabID: strings.TrimSpace(req.OwnerTabID), ProfileID: profileID, Title: strings.TrimSpace(req.Title),
				StartupCommand: cmd, Cwd: scope.ContentRoot, Cols: req.Cols, Rows: req.Rows,
				Workspace: scope.ContentRoot, ProjectID: scope.ProjectID,
			}); err != nil {
				writeTerminalError(ctx, c, err)
			} else {
				c.JSON(200, terminalSessionResponse{sess.Info(), sess.Token()})
			}
		})(ctx, c)
	}))
	api.GET("/terminal/sessions", h.withTerminal(func(_ context.Context, c *app.RequestContext, mgr *terminal.Manager) {
		cfg, infos := mgr.Config(), mgr.List()
		sessions := make([]terminalSessionResponse, 0, len(infos))
		for _, info := range infos {
			if sess, err := mgr.Get(info.ID); err == nil {
				sessions = append(sessions, terminalSessionResponse{info, sess.Token()})
			}
		}
		c.JSON(200, map[string]any{
			"enabled": cfg.Enabled, "shell": mgr.ResolveShell(), "commands": mgr.AvailableCommands(),
			"default_cwd": h.app.TerminalDefaultCwd(), "max_sessions": cfg.MaxSessions,
			"sessions": sessions, "scrollback_kb": cfg.ScrollbackBytes / 1024,
		})
	}))
	api.DELETE("/terminal/sessions/:id", h.withTerminal(func(ctx context.Context, c *app.RequestContext, mgr *terminal.Manager) {
		id := c.Param("id")
		if err := mgr.Close(id); err != nil && !errors.Is(err, terminal.ErrNotFound) {
			writeTerminalError(ctx, c, err)
		} else {
			c.JSON(200, map[string]any{"id": id, "closed": err == nil})
		}
	}))
	api.GET("/terminal/sessions/:id/attach", h.withTerminal(func(ctx context.Context, c *app.RequestContext, mgr *terminal.Manager) {
		id := c.Param("id")
		sess, err := mgr.Get(id)
		if err != nil {
			writeTerminalError(ctx, c, err)
			return
		}
		if token := strings.TrimSpace(c.Query("token")); token == "" || token != sess.Token() {
			slog.InfoContext(ctx, fmt.Sprintf("[terminal] attach rejected id=%s reason=token_mismatch", id))
			writeErrorKey(c, 403, "api.terminal.tokenInvalid")
			return
		}
		if err := terminalUpgrader.Upgrade(c, func(conn *websocket.Conn) { serveTerminalSocket(ctx, sess, conn, 0) }); err != nil {
			slog.ErrorContext(ctx, fmt.Sprintf("[terminal] websocket upgrade failed id=%s err=%v", id, err))
		}
	}))
}

func (h *Handlers) withTerminal(fn func(context.Context, *app.RequestContext, *terminal.Manager)) app.HandlerFunc {
	return func(ctx context.Context, c *app.RequestContext) {
		if mgr := h.app.Terminals(); mgr == nil {
			writeErrorKey(c, 503, "api.terminal.disabled")
		} else {
			fn(ctx, c, mgr)
		}
	}
}

func localeCall[T any](fn func(string) (T, error)) app.HandlerFunc {
	return callJSON(500, func(_ context.Context, c *app.RequestContext) (T, error) { return fn(requestLocale(c)) })
}

func requireAutomationTarget(c *app.RequestContext, label string) (string, string, bool) {
	pid, ws := strings.TrimSpace(c.Query("project_id")), strings.TrimSpace(c.Query("workspace"))
	if pid == "" && ws == "" {
		writeError(c, 400, "Automation "+label+" requires a Project target")
		return "", "", false
	}
	return pid, ws, true
}

func respondAutomationTask[T any](c *app.RequestContext, val T, err error, fallback int) {
	respondJSON(c, val, err, choose(errors.Is(err, automation.ErrTaskNotFound), 404, fallback))
}

func respondUpdateGateway[T any](ctx context.Context, c *app.RequestContext, op, errKey string, val T, err error) {
	if err != nil {
		slog.ErrorContext(ctx, "[update] "+op+" failed", "error", err)
		writeErrorKey(c, 502, errKey, "detail", err.Error())
	} else {
		c.JSON(200, val)
	}
}

func (h *Handlers) HandleUpdateCheck(ctx context.Context, c *app.RequestContext) {
	res, err := h.app.CheckUpdate(ctx)
	respondUpdateGateway(ctx, c, "check", "api.update.checkFailed", res, err)
}

func (h *Handlers) HandleUpdateInstall(ctx context.Context, c *app.RequestContext) {
	res, err := h.app.InstallUpdate(ctx)
	respondUpdateGateway(ctx, c, "install", "api.update.installFailed", res, err)
}

var (
	updateUploadErrRules = []errRule{
		{400, "api.update.newerRequired", []error{update.ErrPackageVersion}},
		{400, "api.update.wrongPlatform", []error{update.ErrPackagePlatform}},
		{413, "api.update.tooLarge", []error{update.ErrPackageTooLarge}},
		{409, "api.update.busy", []error{update.ErrUpdateBusy}},
		{400, "api.update.invalidPackage", []error{update.ErrInvalidPackage}},
	}
	terminalErrRules = []errRule{
		{503, "api.terminal.disabled", []error{terminal.ErrDisabled}},
		{404, "api.terminal.notFound", []error{terminal.ErrNotFound}},
		{429, "api.terminal.tooMany", []error{terminal.ErrTooManySessions}},
		{409, "api.terminal.ownerConflict", []error{terminal.ErrOwnerConflict}},
		{400, "api.terminal.invalidProfile", []error{terminal.ErrInvalidProfile}},
		{400, "api.terminal.invalidLaunchCommand", []error{terminal.ErrInvalidLaunchCommand}},
	}
)

func (h *Handlers) HandleUpdateUpload(ctx context.Context, c *app.RequestContext) {
	header, err := c.FormFile("file")
	if err != nil {
		writeErrorKey(c, 400, "api.update.uploadRequired")
		return
	}
	if header.Size > update.MaxLocalArchiveBytes {
		writeErrorKey(c, 413, "api.update.tooLarge")
		return
	}
	file, err := header.Open()
	if err != nil {
		slog.ErrorContext(ctx, "Could not open local update upload", "error", err)
		writeErrorKey(c, 400, "api.update.invalidPackage", "detail", err.Error())
		return
	}
	defer file.Close()
	if res, err := h.app.InstallLocalUpdate(ctx, header.Filename, file); err != nil {
		slog.ErrorContext(ctx, "Local update installation failed", "asset", header.Filename, "error", err)
		status, key := matchErrRule(err, updateUploadErrRules, 500, "api.update.installFailed")
		writeErrorKey(c, status, key, "detail", err.Error())
	} else {
		c.JSON(200, res)
	}
}

func bindAnalyticsJSON[T any](c *app.RequestContext, valid func(T) bool) (T, bool) {
	var body T
	if len(c.Request.Body()) > 1024 || decodeStrictJSONRequest(c.Request.Body(), &body) != nil || (valid != nil && !valid(body)) {
		writeErrorKey(c, 400, "settings.analytics.invalidRequest")
		return body, false
	}
	return body, true
}

func analyticsNoop[T any](valid func(T) bool, fn func(T)) app.HandlerFunc {
	return func(_ context.Context, c *app.RequestContext) {
		if req, ok := bindAnalyticsJSON(c, valid); ok {
			fn(req)
			c.JSON(200, struct{}{})
		}
	}
}

func (h *Handlers) handleStatistics(ctx context.Context, c *app.RequestContext) {
	days, err := strconv.Atoi(c.DefaultQuery("days", "7"))
	location, locErr := time.LoadLocation(c.DefaultQuery("timezone", "UTC"))
	if err != nil || locErr != nil || (days != 1 && days != 7 && days != 30 && days != 90) {
		writeErrorKey(c, 400, "api.statistics.invalidRange")
		return
	}
	if report, err := h.app.Statistics(ctx, strings.TrimSpace(c.Query("project_id")), days, location); err == nil {
		c.Response.Header.Set("Cache-Control", "no-store")
		c.JSON(200, report)
	} else if errors.Is(err, statisticsapp.ErrDisabled) {
		writeErrorKey(c, 403, "api.statistics.disabled")
	} else {
		slog.ErrorContext(ctx, "Load statistics failed", "error", err)
		writeErrorKey(c, 500, "api.statistics.loadFailed")
	}
}

// serveTerminalSocket relays PTY bytes (binary frames) and JSON control messages (text frames).
func serveTerminalSocket(ctx context.Context, sess *terminal.Session, conn terminalSocket, subscriberQueue int) {
	done, writes := make(chan struct{}), make(chan func() error, 64)
	var closeOnce sync.Once
	closeSocket := func() { closeOnce.Do(func() { close(done); _ = conn.Close() }) }
	defer func() {
		if r := recover(); r != nil {
			slog.ErrorContext(ctx, fmt.Sprintf("[terminal] socket panic recovered id=%s err=%v", sess.ID(), r))
		}
		closeSocket()
	}()
	history, output, detach := sess.Attach(subscriberQueue)
	defer detach()

	go func() {
		defer func() {
			if r := recover(); r != nil {
				slog.ErrorContext(ctx, fmt.Sprintf("[terminal] writer panic recovered id=%s err=%v", sess.ID(), r))
			}
			closeSocket()
		}()
		for {
			select {
			case <-done:
				return
			case write := <-writes:
				if err := write(); err != nil {
					slog.ErrorContext(ctx, fmt.Sprintf("[terminal] write failed id=%s err=%v", sess.ID(), err))
					return
				}
			}
		}
	}()

	writeFrame := func(msgType int, payload []byte) bool {
		write := func() error {
			_ = conn.SetWriteDeadline(time.Now().Add(terminalWriteWait))
			return conn.WriteMessage(msgType, payload)
		}
		select {
		case <-done:
			return false
		case writes <- write:
			return true
		default:
			slog.InfoContext(ctx, fmt.Sprintf("[terminal] write queue saturated, closing socket id=%s", sess.ID()))
			closeSocket()
			return false
		}
	}
	writeControl := func(msg map[string]any) bool {
		payload, err := json.Marshal(msg)
		return err != nil || writeFrame(websocket.TextMessage, payload)
	}
	writePTY := func(data []byte) {
		if err := sess.Write(data); err != nil {
			writeControl(map[string]any{"type": "error", "error": err.Error()})
		}
	}
	if len(history) > 0 {
		writeFrame(websocket.BinaryMessage, history)
	}
	writeControl(map[string]any{"type": "ready", "session": sess.Info()})

	go func() {
		defer func() {
			if r := recover(); r != nil {
				slog.ErrorContext(ctx, fmt.Sprintf("[terminal] output relay panic recovered id=%s err=%v", sess.ID(), r))
			}
		}()
		for {
			select {
			case <-done:
				return
			case chunk, ok := <-output:
				if !ok {
					select {
					case <-sess.Exited():
						code, msg := sess.ExitStatus()
						writeControl(map[string]any{"type": "exit", "code": code, "error": msg})
					default:
						closeSocket()
					}
					return
				}
				if !writeFrame(websocket.BinaryMessage, chunk) {
					return
				}
			}
		}
	}()

	for {
		msgType, payload, err := conn.ReadMessage()
		if err != nil {
			return
		}
		if msgType == websocket.BinaryMessage {
			writePTY(payload)
			continue
		}
		var msg struct {
			Type string `json:"type"`
			Data string `json:"data,omitempty"`
			Cols int    `json:"cols,omitempty"`
			Rows int    `json:"rows,omitempty"`
		}
		if msgType != websocket.TextMessage || json.Unmarshal(payload, &msg) != nil {
			continue
		}
		switch msg.Type {
		case "input":
			writePTY([]byte(msg.Data))
		case "resize":
			if err := sess.Resize(msg.Cols, msg.Rows); err != nil && !errors.Is(err, terminal.ErrSessionExited) {
				slog.ErrorContext(ctx, fmt.Sprintf("[terminal] resize failed id=%s err=%v", sess.ID(), err))
			}
		case "ping":
			writeControl(map[string]any{"type": "pong"})
		}
	}
}

func writeTerminalError(ctx context.Context, c *app.RequestContext, err error) {
	if !writeErrRules(c, err, terminalErrRules) {
		slog.ErrorContext(ctx, fmt.Sprintf("[terminal] request failed err=%v", err))
		writeError(c, 500, err.Error())
	}
}

func allowedTerminalOrigin(c *app.RequestContext) bool {
	origin := strings.TrimSpace(string(c.Request.Header.Peek("Origin")))
	host := strings.TrimSpace(string(c.Request.Header.Peek("Host")))
	if origin == "" || strings.EqualFold(origin, "http://"+host) || strings.EqualFold(origin, "https://"+host) {
		return true
	}
	lowered := strings.ToLower(origin)
	return slices.ContainsFunc([]string{"http://localhost:", "http://127.0.0.1:", "https://localhost:", "https://127.0.0.1:"}, func(p string) bool {
		return strings.HasPrefix(lowered, p)
	})
}
