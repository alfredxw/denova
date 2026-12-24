package handlers

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/route"

	agentruntime "denova/internal/agents/runtime"
	"denova/internal/agents/session"
	"denova/internal/api/sse"
	appsvc "denova/internal/app"
	agentchatapp "denova/internal/app/agentchat"
	appagentruntime "denova/internal/app/agentruntime"
	"denova/internal/project"
)

const (
	defaultAgentChatHistoryPageSize = 80
	maxAgentChatHistoryPageSize     = 200
)

type (
	agentChatTurnRequest struct {
		SessionID string `json:"session_id"`
		agentchatapp.ChatRequest
	}
	agentChatAskReq struct {
		SessionID string                  `json:"session_id"`
		Answers   []appsvc.AgentAskAnswer `json:"answers"`
		Reason    string                  `json:"reason"`
	}
)

func (h *Handlers) registerAgentChatRoutes(api, projects *route.RouterGroup) {
	ac, svc := api.Group("/agent-chat"), h.app.AgentChat()
	ac.GET("/projects", func(_ context.Context, c *app.RequestContext) {
		writeJSON(c, 200, map[string]any{"projects": svc.Projects(strings.TrimSpace(c.Query("project_id")))})
	})
	ac.GET("/activity", func(_ context.Context, c *app.RequestContext) {
		writeJSON(c, 200, map[string]any{"bindings": svc.Activity()})
	})
	ac.POST("/projects", func(_ context.Context, c *app.RequestContext) {
		var req pathReq
		if c.BindJSON(&req) != nil || !filepath.IsAbs(strings.TrimSpace(req.Path)) {
			writeError(c, 400, "项目目录无效 / Invalid project directory")
		} else if rec, err := svc.AddProject(req.Path); err != nil {
			writeAgentChatProjectError(c, 400, "添加项目失败", "Failed to add project", err)
		} else {
			writeJSON(c, 201, rec)
		}
	})
	ac.POST("/projects/directory", func(_ context.Context, c *app.RequestContext) {
		var req project.CreateDirectoryRequest
		if decodeStrictJSONRequest(c.Request.Body(), &req) != nil {
			c.JSON(400, map[string]string{"messageKey": "platform.errors.INVALID_ARGUMENT"})
		} else if rec, err := svc.CreateDirectoryProject(req); err != nil {
			slog.Warn("project_directory_create_failed", "error", err)
			c.JSON(400, map[string]string{"messageKey": "platform.errors.PROJECT_CREATE_FAILED"})
		} else {
			writeJSON(c, 201, rec)
		}
	})
	ac.POST("/projects/reorder", func(_ context.Context, c *app.RequestContext) {
		var req struct {
			ProjectIDs []string `json:"project_ids"`
		}
		if c.BindJSON(&req) != nil || len(req.ProjectIDs) == 0 {
			writeErrorKey(c, 400, "api.common.invalidBody")
		} else if err := svc.ReorderProjects(req.ProjectIDs); err != nil {
			writeAgentChatProjectError(c, 400, "项目排序失败", "Failed to reorder projects", err)
		} else {
			writeJSON(c, 200, map[string]any{"project_ids": req.ProjectIDs})
		}
	})
	ac.PATCH("/projects/:id", h.handleAgentChatProjectUpdate)
	ac.DELETE("/projects/:id", func(ctx context.Context, c *app.RequestContext) {
		if rec, err := h.app.ArchiveProject(ctx, strings.TrimSpace(c.Param("id"))); err != nil {
			writeAgentChatProjectError(c, 409, "移除项目失败", "Failed to remove project", err)
		} else {
			writeJSON(c, 200, rec)
		}
	})
	ac.GET("/history", func(ctx context.Context, c *app.RequestContext) {
		if offset, ok := queryInt(c, "offset", 0, 0, 0, false, "api.common.invalidQuery"); ok {
			if limit, ok := queryInt(c, "limit", defaultAgentChatHistoryPageSize, 1, maxAgentChatHistoryPageSize, true, "api.common.invalidQuery"); ok {
				if page, err := svc.History(ctx, agentchatapp.HistoryQuery{ProjectID: c.Query("project_id"), Search: c.Query("query"), Offset: offset, Limit: limit}); err != nil {
					slog.ErrorContext(ctx, "Search conversation history failed", "project_id", c.Query("project_id"), "error", err)
					writeErrorKey(c, 500, "api.agentChat.searchFailed")
				} else {
					writeJSON(c, 200, page)
				}
			}
		}
	})

	pac := projects.Group("/agent-chat")
	pac.POST("/sessions", scopedBind("api.common.invalidBody", func(ctx context.Context, c *app.RequestContext, s project.Layout, req struct {
		Title         string  `json:"title"`
		CustomAgentID *string `json:"custom_agent_id"`
	}) {
		sess, err := svc.CreateSession(s.ProjectID, strings.TrimSpace(req.Title), req.CustomAgentID)
		if err != nil {
			slog.ErrorContext(ctx, fmt.Sprintf("[agent-chat] creating session failed project_id=%q err=%v", s.ProjectID, err))
		}
		respondJSON(c, sess, err, 400)
	}))
	pac.POST("/sessions/branch", scoped(h.handleAgentChatSessionBranch))
	pac.POST("/sessions/rename", scoped(func(_ context.Context, c *app.RequestContext, s project.Layout) {
		var req struct {
			SessionID string `json:"session_id"`
			Title     string `json:"title"`
		}
		if c.BindJSON(&req) != nil || strings.TrimSpace(req.SessionID) == "" || strings.TrimSpace(req.Title) == "" {
			writeErrorKey(c, 400, "api.common.invalidBody")
		} else {
			respondJSON(c, map[string]any{"session_id": req.SessionID, "title": req.Title}, svc.RenameSession(s.ProjectID, req.SessionID, req.Title), 400)
		}
	}))
	pac.POST("/sessions/delete", h.HandleAgentChatSessionDelete)
	pac.POST("/chat", scopedBind("api.common.invalidBody", h.handleAgentChat))
	pac.GET("/chat/stream", scoped(func(ctx context.Context, c *app.RequestContext, s project.Layout) {
		if taskID := strings.TrimSpace(c.Query("task_id")); taskID == "" {
			writeAgentRuntimeError(c, 400, "agent_runtime.invalid_command", "缺少 task_id，无法精确恢复 Agent 流 / task_id is required for exact Agent stream recovery", nil)
		} else if task := svc.DisplayTask(agentChatBinding(s, c.Query("session_id")), taskID); task == nil {
			writeAgentRuntimeError(c, 409, "agent_runtime.rehydrate_required", errMsgStaleTaskStream, map[string]any{"task_id": taskID})
		} else {
			sse.StreamTaskTimeline(ctx, c, task)
		}
	}))
	pac.GET("/chat/active", scoped(h.handleAgentChatActive))
	pac.POST("/chat/commands", scoped(h.handleAgentChatCommand))
	pac.POST("/chat/recovery", scoped(func(ctx context.Context, c *app.RequestContext, s project.Layout) {
		var body struct {
			SessionID string                 `json:"session_id"`
			Action    agentRecoveryActionDTO `json:"action"`
		}
		if c.BindJSON(&body) != nil {
			writeAgentRuntimeError(c, 400, "agent_runtime.invalid_recovery", "恢复请求格式无效 / Invalid recovery request", nil)
		} else {
			h.runAgentRecovery(c, body.Action, func(action appsvc.AgentRuntimeRecoveryAction) (appsvc.AgentRuntimeRecoveryResult, error) {
				return svc.Recover(ctx, agentChatBinding(s, body.SessionID), appagentruntime.RecoveryRequest{Action: action})
			})
		}
	}))
	pac.POST("/chat/context-analysis", scoped(func(ctx context.Context, c *app.RequestContext, s project.Layout) {
		var req agentChatTurnRequest
		if c.BindJSON(&req) != nil || strings.TrimSpace(req.Message) == "" {
			writeErrorKey(c, 400, "api.common.invalidBody")
		} else {
			req.Locale = requestLocale(c)
			if analysis, err := svc.AnalyzeContext(ctx, agentChatBinding(s, req.SessionID), req.ChatRequest); err != nil {
				h.writeChatPreparationError(c, err)
			} else {
				writeJSON(c, 200, analysis)
			}
		}
	}))
	pac.POST("/chat/context-compaction", scoped(func(ctx context.Context, c *app.RequestContext, s project.Layout) {
		var body struct {
			SessionID string `json:"session_id"`
			CommandID string `json:"command_id"`
		}
		if c.BindJSON(&body) != nil {
			writeAgentRuntimeError(c, 400, "agent_runtime.invalid_command", "命令格式无效 / Invalid compaction command", nil)
		} else if cmdID, ok := requireValidCommandID(c, body.CommandID); ok {
			res, err := svc.CompactContext(ctx, agentChatBinding(s, body.SessionID), cmdID)
			respondJSON(c, res, err, 409)
		}
	}))
	pac.DELETE("/chat/context-compaction/active", scoped(func(ctx context.Context, c *app.RequestContext, s project.Layout) {
		runCompactionDelete(c, func(cmdID string) (bool, error) {
			return svc.RemoveContextCompaction(ctx, agentChatBinding(s, c.Query("session_id")), cmdID)
		})
	}))
	pac.GET("/session/messages", scoped(func(ctx context.Context, c *app.RequestContext, s project.Layout) {
		if limit, before, ok := parseHistoryPageQuery(c, 100); ok {
			if page, err := svc.MessagesPage(ctx, agentChatBinding(s, c.Query("session_id")), before, limit); err != nil {
				writeError(c, 404, err.Error())
			} else {
				writeSessionMessagesPage(c, page)
			}
		}
	}))
	pac.GET("/session/export", scoped(h.handleAgentChatExport))
	pac.POST("/session/asks/:ask_id/answer", scopedBind("api.common.invalidBody", func(ctx context.Context, c *app.RequestContext, s project.Layout, req agentChatAskReq) {
		h.handleAgentChatAsk(ctx, c, s, req, false)
	}))
	pac.POST("/session/asks/:ask_id/cancel", scopedBind("api.common.invalidBody", func(ctx context.Context, c *app.RequestContext, s project.Layout, req agentChatAskReq) {
		h.handleAgentChatAsk(ctx, c, s, req, true)
	}))
	pac.POST("/command", scopedBind("api.common.invalidBody", h.handleAgentChatSlashCommand))
}

func agentChatBinding(scope project.Layout, sessionID string) agentchatapp.Binding {
	return agentchatapp.Binding{ProjectID: strings.TrimSpace(scope.ProjectID), SessionID: strings.TrimSpace(sessionID)}
}

func writeAgentChatProjectError(c *app.RequestContext, status int, zh, en string, err error) {
	writeError(c, status, fmt.Sprintf("%s / %s: %v", zh, en, err))
}

func (h *Handlers) handleAgentChatProjectUpdate(ctx context.Context, c *app.RequestContext) {
	var req struct {
		Name *string `json:"name"`
		Path *string `json:"path"`
	}
	if c.BindJSON(&req) != nil || (req.Name == nil) == (req.Path == nil) {
		writeError(c, 400, "每次只能重命名或重新关联目录 / Rename or relink one project field at a time")
		return
	}
	pid := strings.TrimSpace(c.Param("id"))
	var rec appsvc.ProjectRecord
	var err error
	if req.Name != nil {
		rec, err = h.app.AgentChat().RenameProject(pid, *req.Name)
	} else if !filepath.IsAbs(strings.TrimSpace(*req.Path)) {
		writeError(c, 400, "项目目录必须是绝对路径 / Project directory must be an absolute path")
		return
	} else {
		rec, err = h.app.RelinkProject(ctx, pid, *req.Path)
	}
	if err != nil {
		writeAgentChatProjectError(c, 409, "更新项目失败", "Failed to update project", err)
	} else {
		writeJSON(c, 200, rec)
	}
}

func (h *Handlers) handleAgentChatExport(ctx context.Context, c *app.RequestContext, scope project.Layout) {
	binding := agentChatBinding(scope, c.Query("session_id"))
	var data []byte
	var err error
	var ext, mime string
	switch strings.ToLower(strings.TrimSpace(c.Query("format"))) {
	case "", "markdown":
		ext, mime = ".md", "text/markdown; charset=utf-8"
		data, err = h.app.AgentChat().ExportMarkdown(ctx, binding, requestLocale(c))
	case "jsonl":
		ext, mime = ".jsonl", "application/x-ndjson; charset=utf-8"
		data, err = h.app.AgentChat().ExportJSONL(ctx, binding)
	default:
		writeErrorKey(c, 400, "api.common.invalidQuery")
		return
	}
	if err != nil {
		slog.ErrorContext(ctx, "Export conversation failed", "project_id", binding.ProjectID, "session_id", binding.SessionID, "error", err)
		writeErrorKey(c, 500, "api.agentChat.exportFailed")
	} else {
		writeAttachment(c, mime, binding.SessionID+ext, data)
	}
}

func (h *Handlers) handleAgentChatSessionBranch(ctx context.Context, c *app.RequestContext, scope project.Layout) {
	var req struct {
		SessionID string `json:"session_id"`
		MessageID string `json:"message_id"`
		Title     string `json:"title"`
	}
	if c.BindJSON(&req) != nil || strings.TrimSpace(req.SessionID) == "" || strings.TrimSpace(req.MessageID) == "" {
		writeErrorKey(c, 400, "api.common.invalidBody")
		return
	}
	sid, mid := strings.TrimSpace(req.SessionID), strings.TrimSpace(req.MessageID)
	if branched, err := h.app.AgentChat().BranchSession(ctx, agentchatapp.BranchSessionRequest{
		ProjectID: scope.ProjectID, SessionID: sid, MessageID: mid, Title: strings.TrimSpace(req.Title), Locale: requestLocale(c),
	}); err != nil {
		slog.ErrorContext(ctx, "[agent-chat] branch conversation failed", "project_id", scope.ProjectID, "session_id", sid, "message_id", mid, "error", err)
		status, key := matchErrRule(err, []errRule{
			{404, "api.session.notFound", []error{session.ErrSessionNotFound}},
			{404, "api.session.branchTargetNotFound", []error{session.ErrBranchTargetNotFound}},
		}, 500, "api.session.branchFailed")
		writeErrorKey(c, status, key)
	} else {
		writeJSON(c, 200, branched)
	}
}

func (h *Handlers) HandleAgentChatSessionDelete(_ context.Context, c *app.RequestContext) {
	scope, ok := requireProjectScope(c)
	if !ok {
		return
	}
	var req struct {
		SessionID string `json:"session_id"`
	}
	if c.BindJSON(&req) != nil || strings.TrimSpace(req.SessionID) == "" {
		writeErrorKey(c, 400, "api.common.invalidBody")
	} else if err := h.app.AgentChat().DeleteSession(scope.ProjectID, req.SessionID); err != nil {
		slog.ErrorContext(context.Background(), "[agent-chat] delete conversation failed", "project_id", scope.ProjectID, "session_id", req.SessionID, "error", err)
		status, key := matchErrRule(err, []errRule{
			{409, "api.session.onlySession", []error{session.ErrOnlySession}},
			{409, "agentRuntime.busy", []error{agentruntime.ErrOperationActive}},
		}, 409, "api.session.deleteFailed")
		writeErrorKey(c, status, key)
	} else {
		writeJSON(c, 200, map[string]any{"session_id": req.SessionID, "deleted": true})
	}
}

func (h *Handlers) handleAgentChat(ctx context.Context, c *app.RequestContext, scope project.Layout, req agentChatTurnRequest) {
	if strings.TrimSpace(req.Message) == "" && len(req.AttachmentUploads) == 0 {
		writeErrorKey(c, 400, "api.common.messageRequired")
		return
	}
	if strings.TrimSpace(req.CommandID) == "" {
		writeAgentRuntimeError(c, 400, "agent_runtime.invalid_command", errMsgCommandIDRequired, nil)
		return
	}
	req.Locale = requestLocale(c)
	binding := agentChatBinding(scope, req.SessionID)
	if err := h.app.AgentChat().MaterializeAttachments(ctx, binding, req.CommandID, &req.ChatRequest); err != nil {
		writeErrorKey(c, 400, "api.common.invalidRequestWithDetail", "detail", err.Error())
	} else if task, err := h.app.AgentChat().StartTask(ctx, binding, req.ChatRequest); err != nil {
		h.writeChatPreparationError(c, err)
	} else {
		slog.InfoContext(ctx, fmt.Sprintf("[agent-chat-sse] attach new task_id=%s project_id=%s session_id=%s", task.ID(), binding.ProjectID, req.SessionID))
		sse.StreamTaskTimeline(ctx, c, task)
	}
}

func (h *Handlers) handleAgentChatActive(ctx context.Context, c *app.RequestContext, scope project.Layout) {
	view := h.app.AgentChat().ActiveView(ctx, agentChatBinding(scope, c.Query("session_id")))
	resp := map[string]any{"active": false}
	if view.Task != nil {
		resp["active"], resp["status"], resp["task_id"], resp["stream_cursor"] = !view.Task.Finished, view.Task.Status, view.Task.ID, view.Task.Cursor
	}
	if len(view.PendingAsks) > 0 {
		resp["pending_asks"] = view.PendingAsks
	}
	if view.PendingInterruptionID != "" {
		resp["pending_interruption_id"] = view.PendingInterruptionID
	}
	addAgentRuntimeProjection(resp, view.Runtime, agentRuntimeProjectionOptions{Available: view.RuntimeProjectionOK, StreamAttached: view.StreamAttached})
	writeJSON(c, 200, resp)
}

func (h *Handlers) handleAgentChatCommand(ctx context.Context, c *app.RequestContext, scope project.Layout) {
	var body struct {
		SessionID         string                   `json:"session_id"`
		Type              string                   `json:"type"`
		CommandID         string                   `json:"command_id"`
		TargetOperationID string                   `json:"target_operation_id"`
		TargetCommandID   string                   `json:"target_command_id,omitempty"`
		Input             agentchatapp.ChatRequest `json:"input"`
		Reason            string                   `json:"reason,omitempty"`
	}
	if c.BindJSON(&body) != nil {
		writeAgentRuntimeError(c, 400, "agent_runtime.invalid_command", "命令格式无效 / Invalid agent command", nil)
		return
	}
	kind, err := writingAgentCommandKind(body.Type)
	queueControl := kind == appsvc.CommandSteerQueued || kind == appsvc.CommandCancelQueued
	needsMessage := kind != appsvc.CommandAbort && kind != appsvc.CommandSuspend && !queueControl
	if err != nil || strings.TrimSpace(body.CommandID) == "" || strings.TrimSpace(body.TargetOperationID) == "" ||
		(queueControl && strings.TrimSpace(body.TargetCommandID) == "") ||
		(needsMessage && strings.TrimSpace(body.Input.Message) == "" && len(body.Input.AttachmentUploads) == 0) {
		writeAgentRuntimeError(c, 400, "agent_runtime.invalid_command", "AgentChat 命令 identity 或消息不完整 / AgentChat command identity or message is incomplete", nil)
		return
	}
	body.Input.Locale = requestLocale(c)
	binding := agentChatBinding(scope, body.SessionID)
	if needsMessage {
		if err := h.app.AgentChat().MaterializeAttachments(ctx, binding, body.CommandID, &body.Input); err != nil {
			writeErrorKey(c, 400, "api.common.invalidRequestWithDetail", "detail", err.Error())
			return
		}
	}
	if receipt, err := h.app.AgentChat().SubmitCommand(ctx, binding, agentruntime.Command{
		Kind: kind, CommandID: strings.TrimSpace(body.CommandID),
		OperationID:     appsvc.AgentOperationID(strings.TrimSpace(body.TargetOperationID)),
		TargetCommandID: appsvc.AgentCommandID(strings.TrimSpace(body.TargetCommandID)),
		Reason:          body.Reason, Input: body.Input,
	}); err != nil {
		h.writeAgentCommandError(ctx, c, err, body.TargetOperationID)
	} else {
		writeCommandReceipt(c, receipt)
	}
}

func (h *Handlers) handleAgentChatAsk(ctx context.Context, c *app.RequestContext, scope project.Layout, req agentChatAskReq, cancel bool) {
	binding, askID := agentChatBinding(scope, req.SessionID), strings.TrimSpace(c.Param("ask_id"))
	var res any
	var err error
	if cancel {
		res, err = h.app.AgentChat().CancelAsk(ctx, binding, askID, req.Reason)
	} else {
		res, err = h.app.AgentChat().AnswerAsk(ctx, binding, askID, req.Answers)
	}
	if err != nil {
		writeAskResolutionError(ctx, c, err)
	} else {
		writeJSON(c, 200, res)
	}
}

func (h *Handlers) handleAgentChatSlashCommand(ctx context.Context, c *app.RequestContext, scope project.Layout, req struct {
	SessionID string `json:"session_id"`
	Command   string `json:"command"`
}) {
	binding := agentChatBinding(scope, req.SessionID)
	switch strings.TrimSpace(req.Command) {
	case "status":
		status := "空闲 / Idle"
		if view := h.app.AgentChat().ActiveView(ctx, binding); view.Task != nil && !view.Task.Finished {
			status = "运行中 / Running"
		}
		writeJSON(c, 200, map[string]string{"result": status})
	case "help":
		writeJSON(c, 200, map[string]string{"result": messageKey(c, "api.command.help")})
	case "compact":
		if compacted, err := h.app.AgentChat().CompactContext(ctx, binding, ""); err != nil {
			h.writeAgentCommandError(ctx, c, err, "")
		} else if compacted.RuntimeManaged {
			writeJSON(c, 200, map[string]string{"result": messageKey(c, "api.command.runtimeCompacted")})
		} else {
			writeJSON(c, 200, map[string]string{"result": messageKey(c, "api.command.compacted", "epoch", compacted.Revision, "before", compacted.TokensBefore, "after", compacted.TokensAfter)})
		}
	default:
		writeErrorKey(c, 400, "api.common.invalidBody")
	}
}
