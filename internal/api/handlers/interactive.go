package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/route"

	agentchat "denova/internal/agents/chat"
	agentrun "denova/internal/agents/run"
	"denova/internal/api/sse"
	appsvc "denova/internal/app"
	imageapp "denova/internal/app/image"
	imagepreset "denova/internal/image/preset"
	"denova/internal/interactive"
	"denova/internal/interactive/teller"
	projectdomain "denova/internal/project"
	"denova/internal/style"
)

const defaultInteractiveHistoryPageSize = 10

func (h *Handlers) registerInteractiveRoutes(api, projects *route.RouterGroup) {
	byIDOK := func(fn func(string) error) app.HandlerFunc {
		return callOK(func(_ context.Context, c *app.RequestContext) error { return fn(c.Param("id")) })
	}
	is := api.Group("/interactive/stories")
	is.GET("", callJSON(409, func(_ context.Context, _ *app.RequestContext) (any, error) { return h.app.InteractiveStories() }))
	is.POST("", func(ctx context.Context, c *app.RequestContext) {
		if body, ok := bindJSON[interactive.CreateStoryRequest](c, "detail:"); ok {
			story, err := h.app.CreateInteractiveStoryContext(ctx, body)
			respondInteractiveStory(c, story, err, false)
		}
	})
	is.PATCH("/:id", func(_ context.Context, c *app.RequestContext) {
		if body, ok := bindJSON[interactive.UpdateStoryRequest](c, "detail:"); ok {
			story, err := h.app.UpdateInteractiveStory(c.Param("id"), body)
			respondInteractiveStory(c, story, err, true)
		}
	})
	is.POST("/:id/select", byIDOK(h.app.SelectInteractiveStory))
	is.DELETE("/:id", byIDOK(h.app.DeleteInteractiveStory))
	is.GET("/:id/snapshot", callJSON(404, func(_ context.Context, c *app.RequestContext) (any, error) {
		return h.app.InteractiveSnapshot(c.Param("id"), c.Query("branch"))
	}))
	is.GET("/:id/history", func(_ context.Context, c *app.RequestContext) {
		if limit, ok := queryInt(c, "limit", defaultInteractiveHistoryPageSize, 1, 0, false, "api.common.invalidQuery"); ok {
			page, err := h.app.InteractiveHistoryPage(c.Param("id"), c.Query("branch"), c.Query("before"), limit)
			respondJSON(c, page, err, 400)
		}
	})
	is.GET("/:id/history/execution", func(ctx context.Context, c *app.RequestContext) {
		if details, err := h.app.InteractiveExecutionDetails(c.Param("id"), c.Query("branch"), c.Query("cursor")); err != nil {
			slog.WarnContext(ctx, "[interactive-history] load execution details failed", "story_id", c.Param("id"), "branch_id", c.Query("branch"), "error", err)
			writeErrorKey(c, 400, "api.interactive.executionDetailsFailed")
		} else {
			writeJSON(c, 200, details)
		}
	})
	is.POST("/:id/rules/resolutions/:resolution_id/reroll", bindCall("?detail:", 400, func(_ context.Context, c *app.RequestContext, body interactive.RuleResolutionRerollRequest) (any, error) {
		body.BranchID = firstNonEmpty(body.BranchID, c.Query("branch"))
		return h.app.RerollInteractiveRuleResolution(c.Param("id"), c.Param("resolution_id"), body)
	}))
	is.GET("/:id/branches", callJSON(404, func(_ context.Context, c *app.RequestContext) (any, error) {
		branches, err := h.app.InteractiveBranches(c.Param("id"))
		return map[string]any{"branches": branches}, err
	}))
	is.POST("/:id/branches", bindCall("detail:", 400, func(_ context.Context, c *app.RequestContext, body interactive.CreateBranchRequest) (any, error) {
		return h.app.CreateInteractiveBranch(c.Param("id"), body)
	}))
	is.DELETE("/:id/branches/:branch", callOK(func(_ context.Context, c *app.RequestContext) error {
		return h.app.DeleteInteractiveBranch(c.Param("id"), c.Param("branch"))
	}))
	is.PUT("/:id/branches/:branch/plan", func(_ context.Context, c *app.RequestContext) {
		if body, ok := bindJSON[interactive.UpdateBranchPlanRequest](c, "detail:"); ok {
			if strings.TrimSpace(body.Markdown) == "" {
				writeError(c, 400, "规划文档不能为空 / Branch plan cannot be empty")
			} else {
				body.BranchID = c.Param("branch")
				res, err := h.app.UpdateInteractiveBranchPlan(c.Param("id"), body)
				respondJSON(c, res, err, 409)
			}
		}
	})
	is.POST("/:id/switch-branch", bindOK("detail:", func(_ context.Context, c *app.RequestContext, body struct {
		BranchID string `json:"branch_id"`
	}) error {
		return h.app.SwitchInteractiveBranch(c.Param("id"), body.BranchID)
	}))
	is.POST("/:id/switch-turn-version", bindOK("detail:", func(_ context.Context, c *app.RequestContext, body interactive.SwitchTurnVersionRequest) error {
		return h.app.SwitchInteractiveTurnVersion(c.Param("id"), body)
	}))
	is.PATCH("/:id/turns/:turn_id/presentation", func(_ context.Context, c *app.RequestContext) {
		if body, ok := bindJSON[interactive.UpdateTurnPresentationRequest](c, "detail:"); ok {
			body.TurnID = c.Param("turn_id")
			if h.app.UpdateInteractiveTurnPresentation(c.Param("id"), body) != nil {
				writeErrorKey(c, 409, "api.interactive.presentationUpdateFailed")
			} else {
				writeJSON(c, 200, map[string]string{"status": "ok"})
			}
		}
	})
	is.PATCH("/:id/turns/:turn_id/narrative", func(_ context.Context, c *app.RequestContext) {
		if body, ok := bindJSON[interactive.UpdateTurnNarrativeRequest](c, "detail:"); ok {
			if strings.TrimSpace(body.Narrative) == "" {
				writeError(c, 400, "AI 回复不能为空 / AI reply cannot be empty")
			} else {
				body.TurnID = c.Param("turn_id")
				res, err := h.app.UpdateInteractiveTurnNarrative(c.Param("id"), body)
				respondJSON(c, res, err, 409)
			}
		}
	})
	is.POST("/:id/images/generate", h.handleInteractiveImageGenerate)
	is.POST("/:id/context-compaction", func(ctx context.Context, c *app.RequestContext) {
		if body, ok := bindJSON[struct {
			CommandID string `json:"command_id"`
			BranchID  string `json:"branch_id"`
			Branch    string `json:"branch"`
		}](c, "?detail:"); ok {
			if cmdID, ok := requireValidCommandID(c, body.CommandID); ok {
				res, err := h.app.CompactInteractiveContextCommand(ctx, c.Param("id"), firstNonEmpty(body.BranchID, body.Branch), cmdID)
				respondJSON(c, res, err, 409)
			}
		}
	})
	is.DELETE("/:id/context-compaction/active", func(ctx context.Context, c *app.RequestContext) {
		runCompactionDelete(c, func(cmdID string) (bool, error) {
			return h.app.RemoveInteractiveContextCompactionCommand(ctx, c.Param("id"), c.Query("branch"), cmdID)
		})
	})

	api.POST("/interactive/actor-traits/roll", bindCall("detail:", 400, func(_ context.Context, _ *app.RequestContext, body interactive.ActorTraitRollRequest) (any, error) {
		return h.app.RollInteractiveActorTraits(body)
	}))
	api.POST("/interactive/chat", h.handleInteractiveChat)
	api.POST("/interactive/chat/commands", h.handleInteractiveChatCommand)
	api.POST("/interactive/chat/context-analysis", h.handleInteractiveChatContextAnalysis)
	api.GET("/interactive/chat/stream", h.handleInteractiveChatStream)
	api.GET("/interactive/chat/active", h.handleInteractiveChatActive)

	pis := projects.Group("/interactive/stories")
	pisGet := func(path, key, warn string, fn func(context.Context, *app.RequestContext, string) (any, error)) {
		pis.GET(path, scopedLore(func(ctx context.Context, c *app.RequestContext, s projectdomain.Layout) (any, error) {
			val, err := fn(ctx, c, s.ProjectID)
			if err != nil && warn != "" {
				slog.WarnContext(ctx, warn, "project_id", s.ProjectID, "story_id", c.Param("id"), "error", err)
			}
			return map[string]any{"project_id": s.ProjectID, key: val}, err
		}))
	}
	pis.GET("", scopedLore(func(ctx context.Context, _ *app.RequestContext, s projectdomain.Layout) (any, error) {
		idx, err := h.app.ProjectStoryIndex(ctx, s.ProjectID)
		return map[string]any{"project_id": s.ProjectID, "current_story_id": idx.CurrentStoryID, "stories": idx.Stories}, err
	}))
	pisGet("/:id/branches", "branches", "", func(ctx context.Context, c *app.RequestContext, pid string) (any, error) {
		return h.app.ProjectStoryBranches(ctx, pid, c.Param("id"))
	})
	pisGet("/:id/mentions", "page", "[lore-mentions] story lookup failed", func(ctx context.Context, c *app.RequestContext, pid string) (any, error) {
		return h.app.ProjectStoryMentions(ctx, pid, c.Param("id"), c.Query("branch"), c.Query("q"), c.Query("before"))
	})
	pisGet("/:id/narrative", "source", "[lore-mentions] read narrative source failed", func(ctx context.Context, c *app.RequestContext, pid string) (any, error) {
		return h.app.ProjectStoryNarrative(ctx, pid, c.Param("id"), c.Query("branch"), c.Query("turn_id"), c.Query("revision"))
	})

	cat := h.app.ResourceCatalog()
	registerPresetCRUD(api, "/interactive/tellers", "tellers", map[string]any{"default_id": style.DefaultID},
		teller.ErrRevisionConflict, cat.Tellers, cat.Teller, cat.CreateTeller, cat.UpdateTeller, cat.DeleteTeller)
	registerPresetCRUD(api, "/game-planning-templates", "game_planning_templates", nil,
		interactive.ErrGamePlanningTemplateRevisionConflict, cat.GamePlanningTemplates, cat.GamePlanningTemplate, cat.CreateGamePlanningTemplate, cat.UpdateGamePlanningTemplate, cat.DeleteGamePlanningTemplate)
	registerPresetCRUD(api, "/event-packages", "event_packages", nil,
		interactive.ErrEventPackageRevisionConflict, cat.EventPackages, cat.EventPackage, cat.CreateEventPackage, cat.UpdateEventPackage, cat.DeleteEventPackage)
	registerPresetCRUD(api, "/rule-systems", "rule_systems", nil,
		interactive.ErrRuleSystemRevisionConflict, cat.RuleSystems, cat.RuleSystem, cat.CreateRuleSystem, cat.UpdateRuleSystem, cat.DeleteRuleSystem)
	registerPresetCRUD(api, "/actor-states", "actor_states", nil,
		interactive.ErrActorStateRevisionConflict, cat.ActorStates, cat.ActorState, cat.CreateActorState, cat.UpdateActorState, cat.DeleteActorState)
	registerPresetCRUD(api, "/image-presets", "presets", nil,
		imagepreset.ErrPresetRevisionConflict, cat.ImagePresets, cat.ImagePreset, cat.CreateImagePreset, cat.UpdateImagePreset, cat.DeleteImagePreset)
}

var (
	interactiveStoryErrRules = []errRule{
		{400, "api.interactive.invalidNarrativeStyleOverrides", []error{interactive.ErrNarrativeStyleOverrides}},
		{400, "api.interactive.invalidDefaultAmbient", []error{interactive.ErrDefaultAmbient}},
		{400, "api.interactive.invalidDefaultBackground", []error{interactive.ErrDefaultBackground}},
		{400, "api.interactive.invalidSpeechContentMode", []error{interactive.ErrSpeechContentMode}},
	}
	interactiveImageErrRules = []runtimeErrRule{
		{400, "agent_runtime.invalid_command", errMsgCommandIDRequired, true, []error{appsvc.ErrAgentCommandIDRequired}},
		{400, "agent_runtime.invalid_command", "command_id 请求标识无效 / invalid request identifier command_id", true, []error{appsvc.ErrInvalidAgentCommand}},
		{409, "agent_runtime.command_conflict", "command_id 已用于其他请求 / command_id was already used for a different request", true, []error{appsvc.ErrAgentCommandConflict}},
	}
)

func respondInteractiveStory[T any](c *app.RequestContext, val T, err error, allowBusy bool) {
	if err == nil {
		writeJSON(c, 200, val)
	} else if !writeErrRules(c, err, interactiveStoryErrRules) {
		if allowBusy && errors.Is(err, appsvc.ErrAgentOperationActive) {
			writeErrorKey(c, 409, "api.interactive.storyStructureBusy")
		} else {
			writeError(c, 400, err.Error())
		}
	}
}

func (h *Handlers) handleInteractiveImageGenerate(ctx context.Context, c *app.RequestContext) {
	body, ok := bindJSON[interactive.InteractiveImageGenerateRequest](c, "?detail:")
	if !ok {
		return
	}
	if strings.TrimSpace(body.CommandID) == "" {
		writeAgentRuntimeError(c, 400, "agent_runtime.invalid_command", errMsgCommandIDRequired, nil)
	} else if appsvc.ValidateAgentCommandID(body.CommandID) != nil {
		writeAgentRuntimeError(c, 400, "agent_runtime.invalid_command", "command_id 请求标识无效 / invalid request identifier command_id", nil)
	} else {
		body.BranchID = firstNonEmpty(body.BranchID, c.Query("branch"))
		if res, err := h.app.Images().GenerateInteractiveImage(ctx, c.Param("id"), body); err == nil {
			writeJSON(c, 200, res)
		} else if !matchRuntimeErr(c, err, interactiveImageErrRules, nil) {
			writeError(c, choose(errors.Is(err, imageapp.ErrExecution), 500, 400), err.Error())
		}
	}
}

func (h *Handlers) handleInteractiveChat(ctx context.Context, c *app.RequestContext) {
	body, ok := bindJSON[struct {
		CommandID            string                         `json:"command_id"`
		Mode                 string                         `json:"mode"`
		StoryID              string                         `json:"story_id"`
		Branch               string                         `json:"branch"`
		Message              string                         `json:"message"`
		StartOpening         bool                           `json:"start_opening,omitempty"`
		ResumeInterruptionID string                         `json:"resume_interruption_id,omitempty"`
		StyleScenes          []string                       `json:"style_scenes"`
		RegenerateFromTurn   string                         `json:"regenerate_from_turn_id"`
		Attachments          []appsvc.AgentAttachmentUpload `json:"attachments,omitempty"`
	}](c, "detail:")
	if !ok {
		return
	}
	if !body.StartOpening && strings.TrimSpace(body.Message) == "" && len(body.Attachments) == 0 {
		writeErrorKey(c, 400, "api.common.messageRequired")
		return
	}
	if !validateInteractiveStoryMode(c, body.StoryID, body.Mode) {
		return
	}
	if strings.TrimSpace(body.CommandID) == "" {
		writeAgentRuntimeError(c, 400, "agent_runtime.invalid_command", errMsgCommandIDRequired, nil)
		return
	}
	visibility := agentrun.InputVisible
	if body.StartOpening {
		if strings.TrimSpace(body.Message) != "" || len(body.Attachments) > 0 || strings.TrimSpace(body.ResumeInterruptionID) != "" || strings.TrimSpace(body.RegenerateFromTurn) != "" {
			writeError(c, 400, "开局请求不能包含玩家输入或附件 / Story opening cannot include player input or attachments")
			return
		}
		opening, err := h.app.InteractiveStoryOpeningInstruction(body.StoryID, body.Branch)
		if err != nil {
			writeError(c, 409, err.Error())
			return
		}
		body.Message, visibility = opening, agentrun.InputModelOnly
	}
	chatReq := appsvc.AgentChatRequest{CommandID: body.CommandID, Message: body.Message, AttachmentUploads: body.Attachments}
	if err := h.app.MaterializeInteractiveAttachments(body.StoryID, body.CommandID, &chatReq); err != nil {
		writeErrorKey(c, 400, "api.common.invalidRequestWithDetail", "detail", err.Error())
		return
	}
	if task, err := h.app.StartInteractiveTaskWithError(ctx, appsvc.InteractiveAgentStartRequest{
		CommandID: body.CommandID, StoryID: body.StoryID, BranchID: body.Branch, Message: body.Message,
		StyleScenes: body.StyleScenes, ResumeInterruptionID: body.ResumeInterruptionID,
		RegenerateFromTurnID: body.RegenerateFromTurn, Locale: requestLocale(c),
		InputVisibility: visibility, AttachmentIDs: chatReq.AttachmentIDs, AttachedFiles: chatReq.AttachedFiles,
	}); err != nil {
		h.writeChatPreparationError(c, err)
	} else {
		sse.StreamTaskTimeline(ctx, c, task)
	}
}

func (h *Handlers) handleInteractiveChatContextAnalysis(_ context.Context, c *app.RequestContext) {
	body, ok := bindJSON[struct {
		Mode        string   `json:"mode"`
		StoryID     string   `json:"story_id"`
		Branch      string   `json:"branch"`
		Message     string   `json:"message"`
		StyleScenes []string `json:"style_scenes"`
	}](c, "detail:")
	if !ok {
		return
	}
	if strings.TrimSpace(body.Message) == "" {
		writeErrorKey(c, 400, "api.common.messageRequired")
	} else if validateInteractiveStoryMode(c, body.StoryID, body.Mode) {
		if analysis, err := h.app.AnalyzeInteractiveContext(body.StoryID, body.Branch, body.Message, body.StyleScenes, requestLocale(c)); err == nil {
			writeJSON(c, 200, analysis)
		} else if !writeAgentHistoryError(c, err) {
			writeError(c, 409, err.Error())
		}
	}
}

func validateInteractiveStoryMode(c *app.RequestContext, storyID, mode string) bool {
	if strings.TrimSpace(storyID) == "" {
		writeErrorKey(c, 400, "api.interactive.storyIDRequired")
		return false
	}
	if mode != "" && mode != "story" {
		writeErrorKey(c, 400, "api.interactive.storyModeOnly")
		return false
	}
	return true
}

func (h *Handlers) handleInteractiveChatStream(ctx context.Context, c *app.RequestContext) {
	if storyID, ok := requireQuery(c, "story_id", "api.interactive.storyIDRequired"); ok {
		if taskID := strings.TrimSpace(c.Query("task_id")); taskID == "" {
			writeError(c, 400, "缺少 task_id，无法精确恢复 Agent 流 / task_id is required for exact Agent stream recovery")
		} else if task, info := h.app.ActiveInteractiveTaskFor(storyID, strings.TrimSpace(c.Query("branch"))); task == nil || info.TaskID != taskID {
			writeAgentRuntimeError(c, 409, "agent_runtime.rehydrate_required", errMsgStaleTaskStream, map[string]any{"task_id": taskID})
		} else {
			slog.InfoContext(ctx, fmt.Sprintf("[interactive-agent-sse] attach active task_id=%s command_id=%s story_id=%s branch_id=%s status=%s", task.ID(), info.CommandID, info.StoryID, info.BranchID, task.Status()))
			sse.StreamTaskTimeline(ctx, c, task)
		}
	}
}

func (h *Handlers) handleInteractiveChatActive(ctx context.Context, c *app.RequestContext) {
	storyID, ok := requireQuery(c, "story_id", "api.interactive.storyIDRequired")
	if !ok {
		return
	}
	view := h.app.InteractiveAgentActiveView(ctx, storyID, strings.TrimSpace(c.Query("branch")))
	var pendingAsk any
	if len(view.Runtime.PendingInteractions) > 0 {
		pendingAsk = agentchat.ProjectPendingInteraction(view.Runtime.PendingInteractions[0], view.Runtime)
	}
	resp := map[string]any{"active": false, "pending_ask": pendingAsk}
	if view.PendingInterruptionID != "" {
		resp["pending_interruption_id"] = view.PendingInterruptionID
	}
	if view.Task != nil {
		resp["active"], resp["status"], resp["task_id"], resp["command_id"] = !view.Task.Finished, view.Task.Status, view.Info.TaskID, view.Info.CommandID
		resp["stream_cursor"], resp["story_id"], resp["branch_id"], resp["message"] = view.Task.Cursor, view.Info.StoryID, view.Info.BranchID, view.Info.Message
		resp["regenerate_from_turn_id"] = view.Info.RegenerateFromTurnID
		if len(view.Info.Attachments) > 0 {
			resp["attachments"] = view.Info.Attachments
		}
	}
	addAgentRuntimeProjection(resp, view.Runtime, agentRuntimeProjectionOptions{Available: view.RuntimeProjectionOK, StreamAttached: view.Task != nil})
	writeJSON(c, 200, resp)
}

func (h *Handlers) handleInteractiveChatCommand(ctx context.Context, c *app.RequestContext) {
	if !h.requireWorkspace(c) {
		return
	}
	var body struct {
		Type                 string                  `json:"type"`
		CommandID            string                  `json:"command_id"`
		TargetOperationID    string                  `json:"target_operation_id"`
		TargetCommandID      string                  `json:"target_command_id,omitempty"`
		StoryID              string                  `json:"story_id"`
		BranchID             string                  `json:"branch_id,omitempty"`
		Branch               string                  `json:"branch,omitempty"`
		Input                appsvc.AgentChatRequest `json:"input"`
		Reason               string                  `json:"reason,omitempty"`
		ResumeInterruptionID string                  `json:"resume_interruption_id,omitempty"`
	}
	reject := func(msg string) { writeAgentRuntimeError(c, 400, "agent_runtime.invalid_command", msg, nil) }
	if c.BindJSON(&body) != nil {
		reject("命令格式无效 / Invalid agent command")
		return
	}
	branchID := firstNonEmpty(body.BranchID, body.Branch)
	if strings.TrimSpace(body.Type) == "abandon_pending" {
		if strings.TrimSpace(body.StoryID) == "" || strings.TrimSpace(body.ResumeInterruptionID) == "" {
			reject("story_id and resume_interruption_id are required")
		} else if err := h.app.AbandonInteractiveInterruption(ctx, body.StoryID, branchID, body.ResumeInterruptionID); err != nil {
			h.writeAgentCommandError(ctx, c, err, body.ResumeInterruptionID)
		} else {
			c.JSON(202, map[string]bool{"ok": true})
		}
		return
	}
	kind := appsvc.CommandKind(strings.TrimSpace(body.Type))
	if !slices.Contains([]appsvc.CommandKind{appsvc.CommandFollowUp, appsvc.CommandSteerQueued, appsvc.CommandCancelQueued, appsvc.CommandAbort, appsvc.CommandSuspend}, kind) {
		kind = ""
	}
	switch {
	case kind == "" || strings.TrimSpace(body.CommandID) == "" || strings.TrimSpace(body.TargetOperationID) == "" || strings.TrimSpace(body.StoryID) == "":
		reject("命令类型、command_id、target_operation_id 和 story_id 为必填项 / Command type, command_id, target_operation_id, and story_id are required")
		return
	case (kind == appsvc.CommandSteerQueued || kind == appsvc.CommandCancelQueued) && strings.TrimSpace(body.TargetCommandID) == "":
		reject("target_command_id 为必填项 / target_command_id is required")
		return
	case kind == appsvc.CommandFollowUp && strings.TrimSpace(body.Input.Message) == "" && len(body.Input.AttachmentUploads) == 0:
		reject("消息不能为空 / Message is required")
		return
	}
	body.Input.Locale = requestLocale(c)
	if kind == appsvc.CommandFollowUp {
		if err := h.app.MaterializeInteractiveAttachments(body.StoryID, body.CommandID, &body.Input); err != nil {
			writeErrorKey(c, 400, "api.common.invalidRequestWithDetail", "detail", err.Error())
			return
		}
	}
	if receipt, err := h.app.SubmitInteractiveAgentCommand(ctx, appsvc.InteractiveAgentCommand{
		Kind: kind, CommandID: strings.TrimSpace(body.CommandID),
		OperationID:     appsvc.AgentOperationID(strings.TrimSpace(body.TargetOperationID)),
		TargetCommandID: appsvc.AgentCommandID(strings.TrimSpace(body.TargetCommandID)),
		StoryID:         strings.TrimSpace(body.StoryID), BranchID: branchID, Reason: body.Reason, Input: body.Input,
	}); err != nil {
		h.writeAgentCommandError(ctx, c, err, body.TargetOperationID)
	} else {
		writeCommandReceipt(c, receipt)
	}
}

func registerPresetCRUD[T any](
	g *route.RouterGroup, base, listKey string, extra map[string]any, conflictErr error,
	list func() ([]T, error), get func(string) (T, error), create func(T) (T, error),
	update func(string, T, string) (T, error), del func(string) error,
) {
	g.GET(base, callJSON(500, func(_ context.Context, _ *app.RequestContext) (any, error) {
		items, err := list()
		resp := map[string]any{listKey: items}
		maps.Copy(resp, extra)
		return resp, err
	}))
	g.POST(base, bindCall("detail:", 400, func(_ context.Context, _ *app.RequestContext, body T) (T, error) { return create(body) }))
	g.GET(base+"/:id", callJSON(404, func(_ context.Context, c *app.RequestContext) (T, error) { return get(c.Param("id")) }))
	g.PATCH(base+"/:id", func(_ context.Context, c *app.RequestContext) {
		raw := c.Request.Body()
		var item T
		var rev struct {
			BaseRevision string `json:"base_revision"`
		}
		if err := json.Unmarshal(raw, &item); err != nil {
			writeErrorKey(c, 400, "api.common.invalidRequestWithDetail", "detail", err.Error())
			return
		}
		_ = json.Unmarshal(raw, &rev)
		if updated, err := update(c.Param("id"), item, rev.BaseRevision); conflictErr != nil && errors.Is(err, conflictErr) {
			writeErrorKey(c, 409, "api.resource.revisionConflict")
		} else {
			respondJSON(c, updated, err, 400)
		}
	})
	g.DELETE(base+"/:id", callOK(func(_ context.Context, c *app.RequestContext) error { return del(c.Param("id")) }))
}
