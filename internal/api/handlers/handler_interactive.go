package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"strings"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/protocol/consts"

	appsvc "denova/internal/app"
	imageapp "denova/internal/app/image"
	imagepreset "denova/internal/image/preset"
	"denova/internal/interactive"
	"denova/internal/interactive/teller"
	"denova/internal/style"
)

const defaultInteractiveHistoryPageSize = 10

func writeInteractiveStoryError(c *app.RequestContext, err error, allowBusy bool) {
	switch {
	case errors.Is(err, interactive.ErrNarrativeStyleOverrides):
		writeErrorKey(c, consts.StatusBadRequest, "api.interactive.invalidNarrativeStyleOverrides")
	case errors.Is(err, interactive.ErrDefaultAmbient):
		writeErrorKey(c, consts.StatusBadRequest, "api.interactive.invalidDefaultAmbient")
	case errors.Is(err, interactive.ErrDefaultBackground):
		writeErrorKey(c, consts.StatusBadRequest, "api.interactive.invalidDefaultBackground")
	case errors.Is(err, interactive.ErrSpeechContentMode):
		writeErrorKey(c, consts.StatusBadRequest, "api.interactive.invalidSpeechContentMode")
	case allowBusy && errors.Is(err, appsvc.ErrAgentOperationActive):
		writeErrorKey(c, consts.StatusConflict, "api.interactive.storyStructureBusy")
	default:
		writeError(c, consts.StatusBadRequest, err.Error())
	}
}

func bindJSONOrBadRequest(c *app.RequestContext, dst any, allowEmpty bool) bool {
	if err := c.BindJSON(dst); err != nil && (!allowEmpty || len(c.Request.Body()) > 0) {
		writeErrorKey(c, consts.StatusBadRequest, "api.common.invalidRequestWithDetail", "detail", err.Error())
		return false
	}
	return true
}

func writeStatusOKOrBadRequest(c *app.RequestContext, err error) {
	if err != nil {
		writeError(c, consts.StatusBadRequest, err.Error())
		return
	}
	writeJSON(c, consts.StatusOK, map[string]string{"status": "ok"})
}

func (h *Handlers) HandleInteractiveStories(_ context.Context, c *app.RequestContext) {
	index, err := h.app.InteractiveStories()
	if err != nil {
		writeError(c, consts.StatusConflict, err.Error())
		return
	}
	writeJSON(c, consts.StatusOK, index)
}

func (h *Handlers) HandleInteractiveStoryCreate(ctx context.Context, c *app.RequestContext) {
	var body interactive.CreateStoryRequest
	if !bindJSONOrBadRequest(c, &body, false) {
		return
	}
	story, err := h.app.CreateInteractiveStoryContext(ctx, body)
	if err != nil {
		writeInteractiveStoryError(c, err, false)
		return
	}
	writeJSON(c, consts.StatusOK, story)
}

func (h *Handlers) HandleInteractiveActorTraitRoll(_ context.Context, c *app.RequestContext) {
	var body interactive.ActorTraitRollRequest
	if !bindJSONOrBadRequest(c, &body, false) {
		return
	}
	result, err := h.app.RollInteractiveActorTraits(body)
	if err != nil {
		writeError(c, consts.StatusBadRequest, err.Error())
		return
	}
	writeJSON(c, consts.StatusOK, result)
}

func (h *Handlers) HandleInteractiveStoryUpdate(_ context.Context, c *app.RequestContext) {
	var body interactive.UpdateStoryRequest
	if !bindJSONOrBadRequest(c, &body, false) {
		return
	}
	story, err := h.app.UpdateInteractiveStory(c.Param("id"), body)
	if err != nil {
		writeInteractiveStoryError(c, err, true)
		return
	}
	writeJSON(c, consts.StatusOK, story)
}

func (h *Handlers) HandleInteractiveStorySelect(_ context.Context, c *app.RequestContext) {
	writeStatusOKOrBadRequest(c, h.app.SelectInteractiveStory(c.Param("id")))
}

func (h *Handlers) HandleInteractiveStoryDelete(_ context.Context, c *app.RequestContext) {
	writeStatusOKOrBadRequest(c, h.app.DeleteInteractiveStory(c.Param("id")))
}

func (h *Handlers) HandleInteractiveSnapshot(_ context.Context, c *app.RequestContext) {
	snapshot, err := h.app.InteractiveSnapshot(c.Param("id"), c.Query("branch"))
	if err != nil {
		writeError(c, consts.StatusNotFound, err.Error())
		return
	}
	writeJSON(c, consts.StatusOK, snapshot)
}

func (h *Handlers) HandleInteractiveHistory(_ context.Context, c *app.RequestContext) {
	limit := defaultInteractiveHistoryPageSize
	if raw := strings.TrimSpace(c.Query("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 {
			writeErrorKey(c, consts.StatusBadRequest, "api.common.invalidQuery")
			return
		}
		limit = parsed
	}
	page, err := h.app.InteractiveHistoryPage(c.Param("id"), c.Query("branch"), c.Query("before"), limit)
	if err != nil {
		writeError(c, consts.StatusBadRequest, err.Error())
		return
	}
	writeJSON(c, consts.StatusOK, page)
}

func (h *Handlers) HandleInteractiveExecutionDetails(ctx context.Context, c *app.RequestContext) {
	details, err := h.app.InteractiveExecutionDetails(c.Param("id"), c.Query("branch"), c.Query("cursor"))
	if err != nil {
		slog.WarnContext(ctx, "[interactive-history] load execution details failed", "story_id", c.Param("id"), "branch_id", c.Query("branch"), "error", err)
		writeErrorKey(c, consts.StatusBadRequest, "api.interactive.executionDetailsFailed")
		return
	}
	writeJSON(c, consts.StatusOK, details)
}

func (h *Handlers) HandleInteractiveRuleResolutionReroll(_ context.Context, c *app.RequestContext) {
	var body interactive.RuleResolutionRerollRequest
	if !bindJSONOrBadRequest(c, &body, true) {
		return
	}
	if body.BranchID == "" {
		body.BranchID = c.Query("branch")
	}
	resolution, err := h.app.RerollInteractiveRuleResolution(c.Param("id"), c.Param("resolution_id"), body)
	if err != nil {
		writeError(c, consts.StatusBadRequest, err.Error())
		return
	}
	writeJSON(c, consts.StatusOK, resolution)
}

func (h *Handlers) HandleInteractiveImageGenerate(ctx context.Context, c *app.RequestContext) {
	var body interactive.InteractiveImageGenerateRequest
	if !bindJSONOrBadRequest(c, &body, true) {
		return
	}
	if strings.TrimSpace(body.CommandID) == "" {
		writeAgentRuntimeError(c, consts.StatusBadRequest, "agent_runtime.invalid_command", "缺少 command_id，无法安全重试请求 / command_id is required for safe request retries", nil)
		return
	}
	if err := appsvc.ValidateAgentCommandID(body.CommandID); err != nil {
		writeAgentRuntimeError(c, consts.StatusBadRequest, "agent_runtime.invalid_command", "command_id 请求标识无效 / invalid request identifier command_id", nil)
		return
	}
	if body.BranchID == "" {
		body.BranchID = c.Query("branch")
	}
	result, err := h.app.Images().GenerateInteractiveImage(ctx, c.Param("id"), body)
	if err != nil {
		switch {
		case errors.Is(err, appsvc.ErrAgentCommandIDRequired):
			writeAgentRuntimeError(c, consts.StatusBadRequest, "agent_runtime.invalid_command", "缺少 command_id，无法安全重试请求 / command_id is required for safe request retries", nil)
		case errors.Is(err, appsvc.ErrInvalidAgentCommand):
			writeAgentRuntimeError(c, consts.StatusBadRequest, "agent_runtime.invalid_command", "command_id 请求标识无效 / invalid request identifier command_id", nil)
		case errors.Is(err, appsvc.ErrAgentCommandConflict):
			writeAgentRuntimeError(c, consts.StatusConflict, "agent_runtime.command_conflict", "command_id 已用于其他请求 / command_id was already used for a different request", nil)
		case errors.Is(err, imageapp.ErrExecution):
			writeError(c, consts.StatusInternalServerError, err.Error())
		default:
			writeError(c, consts.StatusBadRequest, err.Error())
		}
		return
	}
	writeJSON(c, consts.StatusOK, result)
}

func (h *Handlers) HandleInteractiveBranches(_ context.Context, c *app.RequestContext) {
	branches, err := h.app.InteractiveBranches(c.Param("id"))
	if err != nil {
		writeError(c, consts.StatusNotFound, err.Error())
		return
	}
	writeJSON(c, consts.StatusOK, map[string]any{"branches": branches})
}

func (h *Handlers) HandleInteractiveBranchCreate(_ context.Context, c *app.RequestContext) {
	var body interactive.CreateBranchRequest
	if !bindJSONOrBadRequest(c, &body, false) {
		return
	}
	branch, err := h.app.CreateInteractiveBranch(c.Param("id"), body)
	if err != nil {
		writeError(c, consts.StatusBadRequest, err.Error())
		return
	}
	writeJSON(c, consts.StatusOK, branch)
}

func (h *Handlers) HandleInteractiveBranchDelete(_ context.Context, c *app.RequestContext) {
	writeStatusOKOrBadRequest(c, h.app.DeleteInteractiveBranch(c.Param("id"), c.Param("branch")))
}

func (h *Handlers) HandleInteractiveBranchSwitch(_ context.Context, c *app.RequestContext) {
	var body struct {
		BranchID string `json:"branch_id"`
	}
	if !bindJSONOrBadRequest(c, &body, false) {
		return
	}
	writeStatusOKOrBadRequest(c, h.app.SwitchInteractiveBranch(c.Param("id"), body.BranchID))
}

func (h *Handlers) HandleInteractiveTurnVersionSwitch(_ context.Context, c *app.RequestContext) {
	var body interactive.SwitchTurnVersionRequest
	if !bindJSONOrBadRequest(c, &body, false) {
		return
	}
	writeStatusOKOrBadRequest(c, h.app.SwitchInteractiveTurnVersion(c.Param("id"), body))
}

func (h *Handlers) HandleInteractiveTurnNarrativeUpdate(_ context.Context, c *app.RequestContext) {
	var body interactive.UpdateTurnNarrativeRequest
	if !bindJSONOrBadRequest(c, &body, false) {
		return
	}
	body.TurnID = c.Param("turn_id")
	if strings.TrimSpace(body.Narrative) == "" {
		writeError(c, consts.StatusBadRequest, "AI 回复不能为空 / AI reply cannot be empty")
		return
	}
	result, err := h.app.UpdateInteractiveTurnNarrative(c.Param("id"), body)
	if err != nil {
		writeError(c, consts.StatusConflict, err.Error())
		return
	}
	writeJSON(c, consts.StatusOK, result)
}

func (h *Handlers) HandleInteractiveBranchPlanUpdate(_ context.Context, c *app.RequestContext) {
	var body interactive.UpdateBranchPlanRequest
	if !bindJSONOrBadRequest(c, &body, false) {
		return
	}
	body.BranchID = c.Param("branch")
	if strings.TrimSpace(body.Markdown) == "" {
		writeError(c, consts.StatusBadRequest, "规划文档不能为空 / Branch plan cannot be empty")
		return
	}
	result, err := h.app.UpdateInteractiveBranchPlan(c.Param("id"), body)
	if err != nil {
		writeError(c, consts.StatusConflict, err.Error())
		return
	}
	writeJSON(c, consts.StatusOK, result)
}

func (h *Handlers) HandleInteractiveContextCompaction(ctx context.Context, c *app.RequestContext) {
	var body struct {
		CommandID string `json:"command_id"`
		BranchID  string `json:"branch_id"`
		Branch    string `json:"branch"`
	}
	if !bindJSONOrBadRequest(c, &body, true) {
		return
	}
	branchID := body.BranchID
	if strings.TrimSpace(branchID) == "" {
		branchID = body.Branch
	}
	body.CommandID = strings.TrimSpace(body.CommandID)
	if err := appsvc.ValidateAgentCommandID(body.CommandID); err != nil {
		writeAgentRuntimeError(c, consts.StatusBadRequest, "agent_runtime.invalid_command", "缺少或无效的 command_id，无法安全重试 / command_id is required and must be valid for safe retries", nil)
		return
	}
	result, err := h.app.CompactInteractiveContextCommand(ctx, c.Param("id"), branchID, body.CommandID)
	if err != nil {
		writeError(c, consts.StatusConflict, err.Error())
		return
	}
	writeJSON(c, consts.StatusOK, result)
}

func (h *Handlers) HandleInteractiveContextCompactionRemove(ctx context.Context, c *app.RequestContext) {
	commandID := strings.TrimSpace(c.Query("command_id"))
	if err := appsvc.ValidateAgentCommandID(commandID); err != nil {
		writeAgentRuntimeError(c, consts.StatusBadRequest, "agent_runtime.invalid_command", "缺少或无效的 command_id，无法安全重试 / command_id is required and must be valid for safe retries", nil)
		return
	}
	removed, err := h.app.RemoveInteractiveContextCompactionCommand(ctx, c.Param("id"), c.Query("branch"), commandID)
	if err != nil {
		writeError(c, consts.StatusConflict, err.Error())
		return
	}
	writeJSON(c, consts.StatusOK, map[string]bool{"removed": removed})
}

func (h *Handlers) HandleInteractiveTurnPresentationUpdate(_ context.Context, c *app.RequestContext) {
	var body interactive.UpdateTurnPresentationRequest
	if !bindJSONOrBadRequest(c, &body, false) {
		return
	}
	body.TurnID = c.Param("turn_id")
	if err := h.app.UpdateInteractiveTurnPresentation(c.Param("id"), body); err != nil {
		writeErrorKey(c, consts.StatusConflict, "api.interactive.presentationUpdateFailed")
		return
	}
	writeJSON(c, consts.StatusOK, map[string]string{"status": "ok"})
}

// Generic preset CRUD helpers shared by the 6 preset resource endpoints.

func handlePresetList[T any](c *app.RequestContext, key string, extra map[string]any, list func() ([]T, error)) {
	items, err := list()
	if err != nil {
		writeError(c, consts.StatusInternalServerError, err.Error())
		return
	}
	resp := map[string]any{key: items}
	for k, v := range extra {
		resp[k] = v
	}
	writeJSON(c, consts.StatusOK, resp)
}

func handlePresetGet[T any](c *app.RequestContext, get func(string) (T, error)) {
	item, err := get(c.Param("id"))
	if err != nil {
		writeError(c, consts.StatusNotFound, err.Error())
		return
	}
	writeJSON(c, consts.StatusOK, item)
}

func handlePresetCreate[T any](c *app.RequestContext, create func(T) (T, error)) {
	var body T
	if !bindJSONOrBadRequest(c, &body, false) {
		return
	}
	item, err := create(body)
	if err != nil {
		writeError(c, consts.StatusBadRequest, err.Error())
		return
	}
	writeJSON(c, consts.StatusOK, item)
}

func handlePresetUpdate[T any](c *app.RequestContext, conflictErr error, update func(string, T, string) (T, error)) {
	raw := c.Request.Body()
	var item T
	var rev struct {
		BaseRevision string `json:"base_revision"`
	}
	if err := json.Unmarshal(raw, &item); err != nil {
		writeErrorKey(c, consts.StatusBadRequest, "api.common.invalidRequestWithDetail", "detail", err.Error())
		return
	}
	_ = json.Unmarshal(raw, &rev)
	updated, err := update(c.Param("id"), item, rev.BaseRevision)
	if err != nil {
		if conflictErr != nil && errors.Is(err, conflictErr) {
			writeErrorKey(c, consts.StatusConflict, "api.resource.revisionConflict")
			return
		}
		writeError(c, consts.StatusBadRequest, err.Error())
		return
	}
	writeJSON(c, consts.StatusOK, updated)
}

func (h *Handlers) HandleInteractiveTellers(_ context.Context, c *app.RequestContext) {
	handlePresetList(c, "tellers", map[string]any{"default_id": style.DefaultID}, h.app.ResourceCatalog().Tellers)
}
func (h *Handlers) HandleInteractiveTeller(_ context.Context, c *app.RequestContext) {
	handlePresetGet(c, h.app.ResourceCatalog().Teller)
}
func (h *Handlers) HandleInteractiveTellerCreate(_ context.Context, c *app.RequestContext) {
	handlePresetCreate(c, h.app.ResourceCatalog().CreateTeller)
}
func (h *Handlers) HandleInteractiveTellerUpdate(_ context.Context, c *app.RequestContext) {
	handlePresetUpdate(c, teller.ErrRevisionConflict, h.app.ResourceCatalog().UpdateTeller)
}
func (h *Handlers) HandleInteractiveTellerDelete(_ context.Context, c *app.RequestContext) {
	writeStatusOKOrBadRequest(c, h.app.ResourceCatalog().DeleteTeller(c.Param("id")))
}

func (h *Handlers) HandleGamePlanningTemplates(_ context.Context, c *app.RequestContext) {
	handlePresetList(c, "game_planning_templates", nil, h.app.ResourceCatalog().GamePlanningTemplates)
}
func (h *Handlers) HandleGamePlanningTemplate(_ context.Context, c *app.RequestContext) {
	handlePresetGet(c, h.app.ResourceCatalog().GamePlanningTemplate)
}
func (h *Handlers) HandleGamePlanningTemplateCreate(_ context.Context, c *app.RequestContext) {
	handlePresetCreate(c, h.app.ResourceCatalog().CreateGamePlanningTemplate)
}
func (h *Handlers) HandleGamePlanningTemplateUpdate(_ context.Context, c *app.RequestContext) {
	handlePresetUpdate(c, interactive.ErrGamePlanningTemplateRevisionConflict, h.app.ResourceCatalog().UpdateGamePlanningTemplate)
}
func (h *Handlers) HandleGamePlanningTemplateDelete(_ context.Context, c *app.RequestContext) {
	writeStatusOKOrBadRequest(c, h.app.ResourceCatalog().DeleteGamePlanningTemplate(c.Param("id")))
}

func (h *Handlers) HandleEventPackages(_ context.Context, c *app.RequestContext) {
	handlePresetList(c, "event_packages", nil, h.app.ResourceCatalog().EventPackages)
}
func (h *Handlers) HandleEventPackage(_ context.Context, c *app.RequestContext) {
	handlePresetGet(c, h.app.ResourceCatalog().EventPackage)
}
func (h *Handlers) HandleEventPackageCreate(_ context.Context, c *app.RequestContext) {
	handlePresetCreate(c, h.app.ResourceCatalog().CreateEventPackage)
}
func (h *Handlers) HandleEventPackageUpdate(_ context.Context, c *app.RequestContext) {
	handlePresetUpdate(c, interactive.ErrEventPackageRevisionConflict, h.app.ResourceCatalog().UpdateEventPackage)
}
func (h *Handlers) HandleEventPackageDelete(_ context.Context, c *app.RequestContext) {
	writeStatusOKOrBadRequest(c, h.app.ResourceCatalog().DeleteEventPackage(c.Param("id")))
}

func (h *Handlers) HandleRuleSystems(_ context.Context, c *app.RequestContext) {
	handlePresetList(c, "rule_systems", nil, h.app.ResourceCatalog().RuleSystems)
}
func (h *Handlers) HandleRuleSystem(_ context.Context, c *app.RequestContext) {
	handlePresetGet(c, h.app.ResourceCatalog().RuleSystem)
}
func (h *Handlers) HandleRuleSystemCreate(_ context.Context, c *app.RequestContext) {
	handlePresetCreate(c, h.app.ResourceCatalog().CreateRuleSystem)
}
func (h *Handlers) HandleRuleSystemUpdate(_ context.Context, c *app.RequestContext) {
	handlePresetUpdate(c, interactive.ErrRuleSystemRevisionConflict, h.app.ResourceCatalog().UpdateRuleSystem)
}
func (h *Handlers) HandleRuleSystemDelete(_ context.Context, c *app.RequestContext) {
	writeStatusOKOrBadRequest(c, h.app.ResourceCatalog().DeleteRuleSystem(c.Param("id")))
}

func (h *Handlers) HandleActorStates(_ context.Context, c *app.RequestContext) {
	handlePresetList(c, "actor_states", nil, h.app.ResourceCatalog().ActorStates)
}
func (h *Handlers) HandleActorState(_ context.Context, c *app.RequestContext) {
	handlePresetGet(c, h.app.ResourceCatalog().ActorState)
}
func (h *Handlers) HandleActorStateCreate(_ context.Context, c *app.RequestContext) {
	handlePresetCreate(c, h.app.ResourceCatalog().CreateActorState)
}
func (h *Handlers) HandleActorStateUpdate(_ context.Context, c *app.RequestContext) {
	handlePresetUpdate(c, interactive.ErrActorStateRevisionConflict, h.app.ResourceCatalog().UpdateActorState)
}
func (h *Handlers) HandleActorStateDelete(_ context.Context, c *app.RequestContext) {
	writeStatusOKOrBadRequest(c, h.app.ResourceCatalog().DeleteActorState(c.Param("id")))
}

func (h *Handlers) HandleImagePresets(_ context.Context, c *app.RequestContext) {
	handlePresetList(c, "presets", nil, h.app.ResourceCatalog().ImagePresets)
}
func (h *Handlers) HandleImagePreset(_ context.Context, c *app.RequestContext) {
	handlePresetGet(c, h.app.ResourceCatalog().ImagePreset)
}
func (h *Handlers) HandleImagePresetCreate(_ context.Context, c *app.RequestContext) {
	handlePresetCreate(c, h.app.ResourceCatalog().CreateImagePreset)
}
func (h *Handlers) HandleImagePresetUpdate(_ context.Context, c *app.RequestContext) {
	handlePresetUpdate(c, imagepreset.ErrPresetRevisionConflict, h.app.ResourceCatalog().UpdateImagePreset)
}
func (h *Handlers) HandleImagePresetDelete(_ context.Context, c *app.RequestContext) {
	writeStatusOKOrBadRequest(c, h.app.ResourceCatalog().DeleteImagePreset(c.Param("id")))
}
