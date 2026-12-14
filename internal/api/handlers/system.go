package handlers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // Keep viewer date boundaries available in native release binaries.

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/route"

	"denova/internal/analytics"
	"denova/internal/api/sse"
	"denova/internal/app/activity"
	automationapp "denova/internal/app/automation"
	statisticsapp "denova/internal/app/statistics"
	"denova/internal/automation"
	"denova/internal/update"
)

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
)

func (h *Handlers) registerSystemRoutes(api *route.RouterGroup) {
	au, auto := api.Group("/automations"), h.app.Automation()
	au.GET("", func(_ context.Context, c *app.RequestContext) {
		if pid, ws, ok := requireAutomationTarget(c, "catalog"); ok {
			tasks, err := auto.ListForProject(pid, ws)
			respondJSON(c, automation.ListResult{Tasks: tasks}, err, 500)
		}
	})
	au.GET("/templates", func(_ context.Context, c *app.RequestContext) {
		writeJSON(c, 200, automation.TemplateListResult{Templates: auto.Templates(c.Query("locale"))})
	})
	au.GET("/catalog", func(ctx context.Context, c *app.RequestContext) {
		if groups, err := auto.CatalogSnapshot(); err != nil {
			slog.ErrorContext(ctx, "[automation] failed to resolve Project catalog", "err", err)
			writeErrorKey(c, 500, "api.automation.catalogReadFailed")
		} else {
			writeJSON(c, 200, struct {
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
				writeJSON(c, 202, map[string]automation.RunRecord{"run": run})
			} else if errors.Is(err, automation.ErrTaskNotFound) {
				writeError(c, 404, err.Error())
			} else {
				writeError(c, 500, err.Error())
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
			writeJSON(c, 200, res)
		}
	})
	up.GET("/check", h.HandleUpdateCheck)
	up.GET("/notes", func(ctx context.Context, c *app.RequestContext) {
		if res, err := act.UpdateNotes(ctx, c.Query("from"), c.Query("to"), requestLocale(c)); err == nil {
			writeJSON(c, 200, res)
		} else {
			slog.WarnContext(ctx, "update_notes_failed", "from_version", c.Query("from"), "to_version", c.Query("to"), "error", err)
			if errors.Is(err, activity.ErrUpdateNotesRange) {
				writeErrorKey(c, 400, "api.update.notesRangeInvalid")
			} else {
				writeErrorKey(c, 502, "api.update.notesFailed")
			}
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
	an.GET("", func(_ context.Context, c *app.RequestContext) { writeJSON(c, 200, stats.Preferences()) })
	an.PATCH("", func(ctx context.Context, c *app.RequestContext) {
		if req, ok := bindAnalyticsJSON(c, func(r analyticsEnabledReq) bool { return r.Enabled != nil }); ok {
			if prefs, err := stats.SetEnabled(*req.Enabled); err != nil {
				slog.ErrorContext(ctx, "analytics_preferences_save_failed", "error", err)
				writeErrorKey(c, 500, "settings.analytics.saveFailed")
			} else {
				writeJSON(c, 200, prefs)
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
		writeJSON(c, 200, map[string]any{"has_state": hasState, "context": stateCtx})
	})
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
	if errors.Is(err, automation.ErrTaskNotFound) {
		fallback = 404
	}
	respondJSON(c, val, err, fallback)
}

func respondUpdateGateway[T any](ctx context.Context, c *app.RequestContext, op, errKey string, val T, err error) {
	if err != nil {
		slog.ErrorContext(ctx, "[update] "+op+" failed", "error", err)
		writeErrorKey(c, 502, errKey, "detail", err.Error())
	} else {
		writeJSON(c, 200, val)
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

var updateUploadErrRules = []errRule{
	{400, "api.update.newerRequired", []error{update.ErrPackageVersion}},
	{400, "api.update.wrongPlatform", []error{update.ErrPackagePlatform}},
	{413, "api.update.tooLarge", []error{update.ErrPackageTooLarge}},
	{409, "api.update.busy", []error{update.ErrUpdateBusy}},
	{400, "api.update.invalidPackage", []error{update.ErrInvalidPackage}},
}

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
		writeJSON(c, 200, res)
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
			writeJSON(c, 200, struct{}{})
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
		writeJSON(c, 200, report)
	} else if errors.Is(err, statisticsapp.ErrDisabled) {
		writeErrorKey(c, 403, "api.statistics.disabled")
	} else {
		slog.ErrorContext(ctx, "Load statistics failed", "error", err)
		writeErrorKey(c, 500, "api.statistics.loadFailed")
	}
}
