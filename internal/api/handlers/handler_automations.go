package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/protocol/consts"

	automationapp "denova/internal/app/automation"
	"denova/internal/automation"
)

func (h *Handlers) HandleAutomations(ctx context.Context, c *app.RequestContext) {
	projectID := strings.TrimSpace(c.Query("project_id"))
	workspace := strings.TrimSpace(c.Query("workspace"))
	if projectID == "" && workspace == "" {
		writeError(c, consts.StatusBadRequest, "Automation catalog requires a Project target")
		return
	}
	tasks, err := h.app.Automation().ListForProject(projectID, workspace)
	if err != nil {
		writeError(c, consts.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(c, consts.StatusOK, automation.ListResult{Tasks: tasks})
}

func (h *Handlers) HandleAutomationTemplates(ctx context.Context, c *app.RequestContext) {
	writeJSON(c, consts.StatusOK, automation.TemplateListResult{
		Templates: h.app.Automation().Templates(c.Query("locale")),
	})
}

func (h *Handlers) HandleAutomationCatalog(ctx context.Context, c *app.RequestContext) {
	groups, err := h.app.Automation().CatalogSnapshot()
	if err != nil {
		slog.ErrorContext(ctx, "[automation] failed to resolve Project catalog", "err", err)
		writeErrorKey(c, consts.StatusInternalServerError, "api.automation.catalogReadFailed")
		return
	}
	writeJSON(c, consts.StatusOK, struct {
		Projects []automationapp.ProjectCatalog `json:"projects"`
	}{Projects: groups})
}

func (h *Handlers) HandleAutomationInbox(ctx context.Context, c *app.RequestContext) {
	projectID := strings.TrimSpace(c.Query("project_id"))
	workspace := strings.TrimSpace(c.Query("workspace"))
	if projectID == "" && workspace == "" {
		writeError(c, consts.StatusBadRequest, "Automation inbox requires a Project target")
		return
	}
	items, err := h.app.Automation().InboxForProject(projectID, workspace)
	if err != nil {
		writeError(c, consts.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(c, consts.StatusOK, automation.InboxListResult{Items: items})
}

func (h *Handlers) HandleAutomationCheck(ctx context.Context, c *app.RequestContext) {
	items, err := h.app.Automation().CheckTriggers(ctx, c.Param("id"))
	if err != nil {
		writeError(c, consts.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(c, consts.StatusOK, automation.InboxListResult{Items: items})
}

func (h *Handlers) HandleAutomationInboxDismiss(ctx context.Context, c *app.RequestContext) {
	item, err := h.app.Automation().DismissInboxItem(c.Param("item_id"))
	if err != nil {
		writeError(c, consts.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(c, consts.StatusOK, item)
}

func (h *Handlers) HandleAutomationInboxRead(ctx context.Context, c *app.RequestContext) {
	item, err := h.app.Automation().MarkInboxItemRead(c.Param("item_id"))
	if err != nil {
		writeError(c, consts.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(c, consts.StatusOK, item)
}

func (h *Handlers) HandleAutomationCreate(ctx context.Context, c *app.RequestContext) {
	var req automation.TaskDefinition
	if err := c.BindJSON(&req); err != nil {
		writeError(c, consts.StatusBadRequest, err.Error())
		return
	}
	task, err := h.app.Automation().Create(req)
	if err != nil {
		writeError(c, consts.StatusBadRequest, err.Error())
		return
	}
	writeJSON(c, consts.StatusOK, task)
}

func (h *Handlers) HandleAutomationUpdate(ctx context.Context, c *app.RequestContext) {
	id := c.Param("id")
	var req automation.Task
	if err := c.BindJSON(&req); err != nil {
		writeError(c, consts.StatusBadRequest, err.Error())
		return
	}
	task, err := h.app.Automation().Update(id, req)
	if err != nil {
		if errors.Is(err, automation.ErrTaskNotFound) {
			writeError(c, consts.StatusNotFound, err.Error())
			return
		}
		writeError(c, consts.StatusBadRequest, err.Error())
		return
	}
	writeJSON(c, consts.StatusOK, task)
}

func (h *Handlers) HandleAutomationDelete(ctx context.Context, c *app.RequestContext) {
	if err := h.app.Automation().Delete(c.Param("id")); err != nil {
		if errors.Is(err, automation.ErrTaskNotFound) {
			writeError(c, consts.StatusNotFound, err.Error())
			return
		}
		writeError(c, consts.StatusBadRequest, err.Error())
		return
	}
	writeJSON(c, consts.StatusOK, map[string]string{"message": "deleted"})
}

type automationRunRequest struct {
	CommandID       string                       `json:"command_id"`
	TriggerEvidence []automation.TriggerEvidence `json:"trigger_evidence"`
}

func (h *Handlers) HandleAutomationRun(ctx context.Context, c *app.RequestContext) {
	var req automationRunRequest
	if body := c.Request.Body(); len(body) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			writeError(c, consts.StatusBadRequest, err.Error())
			return
		}
	}
	run, err := h.app.Automation().StartTask(ctx, c.Param("id"), req.CommandID, req.TriggerEvidence)
	if err != nil {
		if errors.Is(err, automation.ErrTaskNotFound) {
			writeError(c, consts.StatusNotFound, err.Error())
			return
		}
		writeError(c, consts.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(c, consts.StatusAccepted, map[string]automation.RunRecord{"run": run})
}
