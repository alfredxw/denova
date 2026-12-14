package handlers

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"

	"github.com/alfredxw/denova/agent"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/route"

	"denova/config"
	agentchat "denova/internal/agents/chat"
	"denova/internal/agents/conversationconfig"
	agentrun "denova/internal/agents/run"
	agentruntime "denova/internal/agents/runtime"
	"denova/internal/agents/runtime/external"
	externaljournal "denova/internal/agents/runtime/external/journal"
	"denova/internal/agents/session"
	"denova/internal/agents/trajectory"
	"denova/internal/api/timeline"
	appsvc "denova/internal/app"
	"denova/internal/observability"
	projectdomain "denova/internal/project"
	"denova/internal/workspace/comments"
	workspacefs "denova/internal/workspace/fs"
)

const (
	agentRuntimeProjectionTextMaxBytes = 1 << 20
	maxSessionMessagePageSize          = 500
	errMsgCommandIDRequired            = "缺少 command_id，无法安全重试请求 / command_id is required for safe request retries"
	errMsgCommandIDValidRequired       = "缺少或无效的 command_id，无法安全重试 / command_id is required and must be valid for safe retries"
	errMsgStaleTaskStream              = "旧的任务流已失效，请从 active projection 重新挂接 / The old task stream is stale; rehydrate from the active projection"
)

func (h *Handlers) registerAgentRuntimeRoutes(api, projects *route.RouterGroup) {
	api.GET("/agent-runs", func(ctx context.Context, c *app.RequestContext) {
		limit, _ := strconv.Atoi(c.Query("limit"))
		target := appsvc.GlobalAgentRunTraceTarget{ProjectID: strings.TrimSpace(c.Query("project_id")), RunID: strings.TrimSpace(c.Query("run_id"))}
		if (target.ProjectID == "") != (target.RunID == "") {
			target = appsvc.GlobalAgentRunTraceTarget{}
		}
		if catalog, err := h.app.GlobalAgentRunTraces(ctx, limit, target); errors.Is(err, appsvc.ErrDeveloperModeDisabled) {
			writeErrorKey(c, 404, "api.trajectory.disabled")
		} else {
			respondJSON(c, catalog, err, 500)
		}
	})
	api.GET("/agent-runtimes", func(_ context.Context, c *app.RequestContext) {
		writeJSON(c, 200, map[string]any{"items": h.app.AgentEngines().Catalog()})
	})
	sendEngine := func(ctx context.Context, c *app.RequestContext, res any, err error) {
		if err != nil {
			writeEngineError(ctx, c, err)
		} else {
			writeJSON(c, 200, res)
		}
	}
	api.POST("/agent-runtimes/:id/check", func(ctx context.Context, c *app.RequestContext) {
		if _, ok := bindStrict[struct{}](c, "api.common.invalidRequest"); ok {
			res, err := h.app.AgentEngines().Check(ctx, config.RuntimeID(c.Param("id")))
			sendEngine(ctx, c, res, err)
		}
	})
	api.GET("/agent-runtimes/:id/models", func(ctx context.Context, c *app.RequestContext) {
		res, err := h.app.AgentEngines().Models(ctx, config.RuntimeID(c.Param("id")))
		sendEngine(ctx, c, res, err)
	})
	api.GET("/agents/:agent/session/messages", func(ctx context.Context, c *app.RequestContext) {
		if !h.app.HasWorkspace() {
			writeJSON(c, 200, []timeline.Item{})
			return
		}
		kind := strings.TrimSpace(c.Param("agent"))
		if strings.TrimSpace(c.Query("limit")) == "" {
			entries, err := h.app.AgentSessionMessages(kind)
			respondJSON(c, timeline.ItemsFromHistory(entries), err, 400)
		} else if limit, before, ok := parseHistoryPageQuery(c, 0); ok {
			if page, err := h.app.AgentSessionMessagesPage(ctx, kind, before, limit); err != nil {
				writeError(c, 400, err.Error())
			} else {
				writeSessionMessagesPage(c, page)
			}
		}
	})
	sendOutcome := func(c *app.RequestContext, status int, res any, err error) {
		if err != nil {
			writeErrorKey(c, 400, "api.common.invalidRequestWithDetail", "detail", err.Error())
		} else {
			writeJSON(c, status, res)
		}
	}
	api.GET("/trajectory/outcomes", func(_ context.Context, c *app.RequestContext) {
		if limit, ok := queryInt(c, "limit", 50, 1, 500, false, "api.trajectory.invalidLimit"); ok {
			res, err := h.app.TrajectoryOutcomes().List(limit)
			sendOutcome(c, 200, res, err)
		}
	})
	api.POST("/trajectory/outcomes", func(_ context.Context, c *app.RequestContext) {
		if outcome, ok := bindStrict[trajectory.Outcome](c, "api.common.invalidBody"); ok {
			res, err := h.app.TrajectoryOutcomes().Append(outcome)
			sendOutcome(c, 201, res, err)
		}
	})
	api.POST("/interactive/chat/asks/:ask_id/answer", func(ctx context.Context, c *app.RequestContext) { h.handleInteractiveAsk(ctx, c, "answered") })
	api.POST("/interactive/chat/asks/:ask_id/cancel", func(ctx context.Context, c *app.RequestContext) { h.handleInteractiveAsk(ctx, c, "cancelled") })
	api.POST("/interactive/chat/recovery", h.handleInteractiveChatRecovery)

	projects.GET("/agent-runs", scoped(func(_ context.Context, c *app.RequestContext, s projectdomain.Layout) {
		limit, _ := strconv.Atoi(c.Query("limit"))
		traces, err := h.app.ProjectAgentRunTraces(s.ProjectID, limit)
		respondJSON(c, map[string]any{"runs": traces}, err, 500)
	}))
	projects.GET("/agent-runs/:id/export", scoped(func(_ context.Context, c *app.RequestContext, s projectdomain.Layout) {
		if trace, err := h.app.ExportProjectAgentRunTrace(s.ProjectID, c.Param("id")); err != nil {
			writeError(c, 404, err.Error())
		} else {
			writeAttachment(c, "application/x-ndjson; charset=utf-8", trace.Filename, trace.Data)
		}
	}))
	projects.GET("/agent-runs/:id", scoped(func(_ context.Context, c *app.RequestContext, s projectdomain.Layout) {
		trace, err := h.app.ProjectAgentRunTrace(s.ProjectID, c.Param("id"))
		respondJSON(c, trace, err, 404)
	}))

	// Conversation config is mounted at both levels; Goal is strictly project-scoped (never Game).
	for _, g := range []*route.RouterGroup{projects, api} {
		g.GET("/conversation-config", func(ctx context.Context, c *app.RequestContext) {
			if b, ok := conversationConfigQuery(c); ok {
				if snap, err := h.app.ConversationConfig(ctx, b); err != nil {
					writeConversationConfigError(c, err)
				} else {
					h.writeConversationConfigSnapshot(c, snap, "")
				}
			}
		})
		g.PATCH("/conversation-config", func(ctx context.Context, c *app.RequestContext) {
			if body, ok := bindStrict[struct {
				Binding      appsvc.ConversationConfigBinding `json:"binding"`
				BaseRevision uint64                           `json:"base_revision"`
				Changes      appsvc.ConversationConfigPatch   `json:"changes"`
			}](c, "detail:"); ok && bindConfigProject(c, &body.Binding) {
				if snap, err := h.app.PatchConversationConfig(ctx, body.Binding, body.Changes, body.BaseRevision); err != nil {
					writeConversationConfigError(c, err)
				} else {
					h.writeConversationConfigSnapshot(c, snap, h.app.ConversationProjectionWarning(ctx, body.Binding))
				}
			}
		})
	}
	projects.GET("/conversation-goal", func(ctx context.Context, c *app.RequestContext) {
		if b, ok := conversationConfigQuery(c); ok {
			if cur, found, err := h.app.ConversationGoal(ctx, b); err != nil {
				writeConversationGoalError(c, err)
			} else {
				writeJSON(c, 200, map[string]any{"goal": choose[any](found, cur, nil)})
			}
		}
	})
	projects.POST("/conversation-goal", func(ctx context.Context, c *app.RequestContext) {
		if body, ok := bindStrict[struct {
			Binding appsvc.ConversationConfigBinding `json:"binding"`
			appsvc.ConversationGoalMutation
		}](c, "detail:"); ok && bindConfigProject(c, &body.Binding) {
			if next, err := h.app.MutateConversationGoal(ctx, body.Binding, body.ConversationGoalMutation); err != nil {
				writeConversationGoalError(c, err)
			} else {
				writeJSON(c, 200, map[string]any{"goal": next})
			}
		}
	})
}

func parseHistoryPageQuery(c *app.RequestContext, defaultLimit int) (int, int, bool) {
	limit, ok := queryInt(c, "limit", defaultLimit, 1, maxSessionMessagePageSize, true, "api.common.invalidQuery")
	if !ok {
		return 0, 0, false
	}
	before, ok := queryInt(c, "before", -1, 0, 0, false, "api.common.invalidQuery")
	return limit, before, ok
}

func writeSessionMessagesPage(c *app.RequestContext, page session.HistoryPage) {
	writeJSON(c, 200, map[string]any{
		"messages": timeline.ItemsFromHistoryAtOffset(page.Entries, page.NextBefore),
		"page":     map[string]any{"next_before": strconv.Itoa(page.NextBefore), "has_more": page.HasMore, "total": page.Total},
	})
}

// HTTP projection DTO keeps internal runtime/journal fields out of the public API.
type agentRecoveryActionDTO struct {
	ActionID    string `json:"action_id,omitempty"`
	Kind        string `json:"kind"`
	CommandID   string `json:"command_id"`
	OperationID string `json:"operation_id"`
}

type agentRuntimeProjectionOptions struct {
	Available       bool
	StreamAttached  bool
	RecoveryActions []appsvc.AgentRuntimeRecoveryAction
}

func toRecoveryActionDTOs(actions []appsvc.AgentRuntimeRecoveryAction) []agentRecoveryActionDTO {
	out := make([]agentRecoveryActionDTO, len(actions))
	for i, a := range actions {
		out[i] = agentRecoveryActionDTO{a.ActionID, string(a.Kind), string(a.CommandID), string(a.OperationID)}
	}
	return out
}

func boundedRuntimeProjectionText(value string) (string, bool) {
	if len(value) <= agentRuntimeProjectionTextMaxBytes {
		return value, false
	}
	limit := agentRuntimeProjectionTextMaxBytes
	for limit > 0 && (value[limit]&0xc0) == 0x80 {
		limit--
	}
	return value[:limit], true
}

func setIfTrue(m map[string]any, key string, cond bool) {
	if cond {
		m[key] = true
	}
}

func addAgentRuntimeProjection(resp map[string]any, snap appsvc.AgentRuntimeStatus, opts agentRuntimeProjectionOptions) {
	if !opts.Available {
		return
	}
	content, cTrunc := boundedRuntimeProjectionText(snap.ActiveOutput.Content)
	thinking, tTrunc := boundedRuntimeProjectionText(snap.ActiveOutput.Thinking)
	queue := make([]map[string]any, len(snap.Queue))
	for i, q := range snap.Queue {
		msg, trunc := boundedRuntimeProjectionText(q.Message)
		queue[i] = map[string]any{"command_id": string(q.CommandID), "operation_id": string(q.OperationID), "delivery": string(q.Delivery), "message": msg}
		setIfTrue(queue[i], "message_truncated", q.MessageTruncated || trunc)
		setIfTrue(queue[i], "steer_requested", q.SteerRequested)
	}
	openTools := make([]map[string]any, len(snap.OpenToolCalls))
	for i, call := range snap.OpenToolCalls {
		openTools[i] = map[string]any{"call_id": call.CallID, "name": call.Name, "operation_id": string(call.OperationID), "cycle": call.Cycle}
	}
	phase := string(snap.Phase)
	paused, actions := phase == "suspended", toRecoveryActionDTOs(appsvc.AgentRuntimeRecoveryActions(snap))
	recoverable := len(actions) > 0
	if opts.StreamAttached && phase != "suspended" {
		paused, recoverable, actions = false, false, nil
	}
	if len(opts.RecoveryActions) > 0 {
		phase = firstNonEmpty(phase, string(appsvc.AgentRuntimePhaseIdle))
		if !opts.StreamAttached {
			paused, recoverable, actions = true, true, toRecoveryActionDTOs(opts.RecoveryActions)
		}
	}
	activeOut := map[string]any{"operation_id": string(snap.ActiveOutput.OperationID), "cycle": snap.ActiveOutput.Cycle, "content": content, "thinking": thinking}
	setIfTrue(activeOut, "content_truncated", snap.ActiveOutput.ContentTruncated || cTrunc)
	setIfTrue(activeOut, "thinking_truncated", snap.ActiveOutput.ThinkingTruncated || tTrunc)
	resp["cursor"], resp["phase"], resp["recovery_paused"] = uint64(snap.Cursor), phase, paused
	resp["active_operation_id"], resp["active_cycle"], resp["active_output"] = string(snap.ActiveOperation), snap.ActiveCycle, activeOut
	resp["queue"], resp["open_tools"] = queue, openTools
	resp["runtime_recoverable"], resp["stream_attached"], resp["recovery_actions"] = recoverable, opts.StreamAttached, actions
	if snap.LastOperation != nil {
		reason, trunc := boundedRuntimeProjectionText(snap.LastOperation.Reason)
		op := map[string]any{"operation_id": string(snap.LastOperation.OperationID), "command_id": string(snap.LastOperation.CommandID), "status": string(snap.LastOperation.Status)}
		if reason != "" {
			op["reason"] = reason
		}
		setIfTrue(op, "reason_truncated", snap.LastOperation.ReasonTruncated || trunc)
		resp["last_operation"] = op
	}
}

type runtimeErrRule struct {
	status    int
	code, msg string
	noDetails bool
	targets   []error
}

func matchRuntimeErr(c *app.RequestContext, err error, rules []runtimeErrRule, details map[string]any) bool {
	for _, r := range rules {
		for _, target := range r.targets {
			if errors.Is(err, target) {
				msg, d := r.msg, details
				if msg == "" {
					msg = err.Error()
				} else if key, ok := strings.CutPrefix(msg, "key:"); ok {
					msg = messageKey(c, key)
				}
				if r.noDetails {
					d = nil
				}
				writeAgentRuntimeError(c, r.status, r.code, msg, d)
				return true
			}
		}
	}
	return false
}

func requireValidCommandID(c *app.RequestContext, raw string) (string, bool) {
	if id := strings.TrimSpace(raw); appsvc.ValidateAgentCommandID(id) == nil {
		return id, true
	}
	writeAgentRuntimeError(c, 400, "agent_runtime.invalid_command", errMsgCommandIDValidRequired, nil)
	return "", false
}

func writeCommandReceipt(c *app.RequestContext, r agentrun.CommandReceipt) {
	c.JSON(202, map[string]any{"command_id": string(r.CommandID), "operation_id": string(r.OperationID), "cursor": uint64(r.Cursor)})
}

func parseRecoveryAction(c *app.RequestContext, raw agentRecoveryActionDTO) (appsvc.AgentRuntimeRecoveryAction, bool) {
	action := appsvc.AgentRuntimeRecoveryAction{
		ActionID: strings.TrimSpace(raw.ActionID), Kind: appsvc.AgentRuntimeRecoveryActionKind(strings.TrimSpace(raw.Kind)),
		CommandID: appsvc.AgentCommandID(strings.TrimSpace(raw.CommandID)), OperationID: appsvc.AgentOperationID(strings.TrimSpace(raw.OperationID)),
	}
	switch action.Kind {
	case appsvc.AgentRuntimeRecoveryAttach, appsvc.AgentRuntimeRecoveryResume, appsvc.AgentRuntimeRecoveryAbort:
		if appsvc.ValidateAgentRecoveryIdentity(string(action.CommandID), string(action.OperationID)) == nil {
			return action, true
		}
	}
	writeAgentRuntimeError(c, 400, "agent_runtime.invalid_recovery", "恢复操作 identity 不完整 / Recovery action identity is incomplete", nil)
	return appsvc.AgentRuntimeRecoveryAction{}, false
}

func (h *Handlers) runAgentRecovery(c *app.RequestContext, raw agentRecoveryActionDTO, run func(appsvc.AgentRuntimeRecoveryAction) (appsvc.AgentRuntimeRecoveryResult, error)) {
	if action, ok := parseRecoveryAction(c, raw); ok {
		if res, err := run(action); err != nil {
			h.writeAgentRecoveryError(c, err, action)
		} else {
			snap := res.Task.Snapshot()
			c.JSON(202, map[string]any{
				"task_id": snap.ID, "status": string(snap.Status), "stream_cursor": snap.Cursor, "cursor": uint64(res.Receipt.Cursor),
				"recovery_action": agentRecoveryActionDTO{res.Action.ActionID, string(res.Action.Kind), string(res.Action.CommandID), string(res.Action.OperationID)},
			})
		}
	}
}

func runCompactionDelete(c *app.RequestContext, run func(cmdID string) (bool, error)) {
	if cmdID, ok := requireValidCommandID(c, c.Query("command_id")); ok {
		removed, err := run(cmdID)
		respondJSON(c, map[string]bool{"removed": removed}, err, 409)
	}
}

func (h *Handlers) handleInteractiveChatRecovery(ctx context.Context, c *app.RequestContext) {
	if !h.requireWorkspace(c) {
		return
	}
	var body struct {
		Action   agentRecoveryActionDTO `json:"action"`
		StoryID  string                 `json:"story_id,omitempty"`
		BranchID string                 `json:"branch_id,omitempty"`
		Branch   string                 `json:"branch,omitempty"`
	}
	if c.BindJSON(&body) != nil {
		writeAgentRuntimeError(c, 400, "agent_runtime.invalid_recovery", "恢复请求格式无效 / Invalid recovery request", nil)
	} else if storyID := strings.TrimSpace(body.StoryID); storyID == "" {
		if _, ok := parseRecoveryAction(c, body.Action); ok {
			writeAgentRuntimeError(c, 400, "agent_runtime.invalid_recovery", "story_id 为必填项 / story_id is required", nil)
		}
	} else {
		h.runAgentRecovery(c, body.Action, func(action appsvc.AgentRuntimeRecoveryAction) (appsvc.AgentRuntimeRecoveryResult, error) {
			return h.app.RecoverInteractiveAgent(ctx, appsvc.AgentRuntimeRecoveryRequest{Action: action, StoryID: storyID, BranchID: firstNonEmpty(body.BranchID, body.Branch)})
		})
	}
}

var (
	sharedRuntimeErrRules = []runtimeErrRule{
		{409, "agent_runtime.context_changed", "Agent 运行上下文已变化 / The agent runtime context changed", false, []error{appsvc.ErrWorkspaceTransition, appsvc.ErrAgentContextChanged, appsvc.ErrWorkspaceChanged}},
		{409, "agent_runtime.no_workspace", "尚未选择工作区 / No workspace is open", true, []error{appsvc.ErrNoWorkspace}},
	}
	agentRecoveryErrRules = append([]runtimeErrRule{
		{409, "agent_runtime.recovery_changed", "可恢复操作已变化，请刷新状态 / The recoverable action changed; refresh runtime status", false, []error{appsvc.ErrAgentRecoveryActionChanged, appsvc.ErrAgentRuntimeRecoveryActionChanged}},
		{409, "agent_runtime.stream_attached", "该运行已有展示流 / This runtime already has an attached display stream", false, []error{appsvc.ErrAgentOperationActive}},
		{400, "agent_runtime.invalid_recovery", "Agent 恢复请求无效 / Invalid agent recovery request", false, []error{appsvc.ErrInvalidAgentCommand, appsvc.ErrInvalidAgentBinding}},
	}, sharedRuntimeErrRules...)
	agentCommandErrRules = append([]runtimeErrRule{
		{409, "agent_runtime.invalid_phase", "当前没有运行中的 Agent / No agent operation is running", false, []error{appsvc.ErrNoActiveAgentOperation}},
		{409, "agent_runtime.target_operation_mismatch", "目标 Agent 运行已变化 / The target agent operation has changed", false, []error{appsvc.ErrStaleAgentOperation}},
		{409, "agent_runtime.queue_conflict", "队列操作与当前状态冲突 / Queue action conflicts with the current state", false, []error{appsvc.ErrAgentQueueConflict}},
		{409, "agent_runtime.busy", "Agent 正忙 / Agent is busy", false, []error{appsvc.ErrAgentBusy, appsvc.ErrAgentOperationActive}},
		{409, "agent_runtime.commit_won", "Agent 输出已进入规范提交，当前控制命令未生效 / The agent output is already committing; this control command was not applied", false, []error{appsvc.ErrAgentDomainCommitRejected}},
		{400, "agent_runtime.invalid_command", "Agent 命令无效 / Invalid agent command", false, []error{appsvc.ErrInvalidAgentCommand, appsvc.ErrInvalidAgentBinding}},
	}, sharedRuntimeErrRules...)
	chatPreparationErrRules = []runtimeErrRule{
		{400, "agent_runtime.invalid_command", errMsgCommandIDRequired, true, []error{appsvc.ErrAgentCommandIDRequired}},
		{400, "agent_runtime.invalid_command", "", true, []error{appsvc.ErrInvalidAgentCommand}},
		{409, "agent_runtime.command_conflict", "command_id 已用于其他请求 / command_id was already used for a different request", true, []error{appsvc.ErrAgentCommandConflict}},
		{409, "agent_runtime.busy", "已有 Agent 正在运行，请使用 Follow Up、Steer 或 Stop / An agent is already running; use Follow Up, Steer, or Stop", true, []error{appsvc.ErrAgentOperationActive}},
		{409, "agent_runtime.interruption_changed", "暂停点已变化，请刷新后重试 / The paused turn changed; refresh and try again", true, []error{agentchat.ErrInterruptionNotPending}},
		{409, "agent_runtime.context_changed", "运行上下文已变化，请重试 / The agent context changed; retry the request", true, []error{appsvc.ErrWorkspaceTransition, appsvc.ErrAgentContextChanged}},
	}
	askResolutionErrRules = []runtimeErrRule{
		{409, "agent_runtime.definition_mismatch", "key:api.ask.definitionMismatch", false, []error{agentschema.ErrDefinitionMismatch}},
		{409, "agent_runtime.ask_stale", "key:api.ask.stale", false, []error{agentschema.ErrInteractionStale}},
		{400, "agent_runtime.invalid_ask_answer", "key:api.ask.invalidAnswer", false, []error{agentschema.ErrInvalidInteractionResponse}},
		{409, "agent_runtime.ask_conflict", "key:api.ask.conflict", false, []error{external.ErrAskConflict, agent.ErrIdempotencyConflict}},
		{404, "agent_runtime.ask_not_found", "key:api.ask.notFound", false, []error{appsvc.ErrAgentAskNotFound}},
		{409, "agent_runtime.no_workspace", "key:api.workspace.noWorkspace", false, []error{appsvc.ErrNoWorkspace}},
	}
	engineErrRules = []errRule{
		{404, "agentRuntime.notFound", []error{agentruntime.ErrEngineNotFound}},
		{400, "agentRuntime.capabilityUnsupported", []error{conversationconfig.ErrRuntimeCapabilityUnsupported}},
		{409, "agentRuntime.busy", []error{agentruntime.ErrOperationActive}},
		{422, "agentRuntime.modelUnavailable", []error{agentruntime.ErrEngineModelUnavailable}},
		{409, "agentRuntime.notReady", []error{agentruntime.ErrEngineNotReady}},
		{503, "agentRuntime.notInstalled", []error{agentruntime.ErrEngineNotInstalled}},
	}
	conversationConfigErrRules = append([]errRule{
		{422, "agentRuntime.apiProfileUnavailable", []error{config.ErrRuntimeModelProfile}},
		{409, "agentRuntime.busy", []error{appsvc.ErrAgentOperationActive, externaljournal.ErrBusy}},
		{400, "api.settings.workspaceMissing", []error{appsvc.ErrNoWorkspace, appsvc.ErrNoWorkspaceOpen}},
	}, engineErrRules...)
)

func (h *Handlers) writeAgentRecoveryError(c *app.RequestContext, err error, action appsvc.AgentRuntimeRecoveryAction) {
	details := map[string]any{"action_id": action.ActionID, "kind": string(action.Kind), "command_id": string(action.CommandID), "operation_id": string(action.OperationID)}
	if !matchRuntimeErr(c, err, agentRecoveryErrRules, details) {
		writeAgentRuntimeError(c, 500, "agent_runtime.recovery_failed", err.Error(), details)
	}
}

func writingAgentCommandKind(value string) (appsvc.CommandKind, error) {
	switch k := appsvc.CommandKind(strings.TrimSpace(value)); k {
	case appsvc.CommandSteer, appsvc.CommandFollowUp, appsvc.CommandNextTurn, appsvc.CommandAbort,
		appsvc.CommandSuspend, appsvc.CommandSteerQueued, appsvc.CommandCancelQueued:
		return k, nil
	default:
		return "", appsvc.ErrInvalidAgentCommand
	}
}

func (h *Handlers) writeAgentCommandError(ctx context.Context, c *app.RequestContext, err error, target string) {
	details := map[string]any{"target_operation_id": strings.TrimSpace(target), "detail": observability.DiagnosticText(err.Error())}
	if errors.Is(err, conversationconfig.ErrRuntimeCapabilityUnsupported) {
		slog.WarnContext(ctx, "agent_command_unsupported", "target_operation_id", target, "error", err)
		writeAgentRuntimeError(c, 400, "agent_runtime.capability_unsupported", messageKey(c, "agentRuntime.capabilityUnsupported"), details)
	} else if !matchRuntimeErr(c, err, agentCommandErrRules, details) {
		slog.ErrorContext(ctx, "agent_command_submit_failed", "target_operation_id", target, "error", err)
		writeAgentRuntimeError(c, 500, "agent_runtime.failed", messageKey(c, "api.agent.commandFailed"), details)
	}
}

func (h *Handlers) writeChatPreparationError(c *app.RequestContext, err error) {
	if writeAgentHistoryError(c, err) || matchRuntimeErr(c, err, chatPreparationErrRules, nil) {
		return
	}
	var fsErr *workspacefs.Error
	var cmtErr *comments.Error
	switch {
	case errors.Is(err, appsvc.ErrAgentOperationPaused):
		writeErrorKey(c, 409, "agent_runtime.operation_paused")
	case errors.Is(err, appsvc.ErrNoWorkspace):
		writeErrorKey(c, 409, "api.workspace.noWorkspace")
	case errors.Is(err, appsvc.ErrWorkspaceChanged):
		writeJSON(c, 409, map[string]any{"error": err.Error(), "code": "workspace_changed"})
	case errors.As(err, &fsErr) || errors.As(err, &cmtErr):
		writeWorkspaceFSError(c, err)
	default:
		writeError(c, 500, err.Error())
	}
}

func writeAgentHistoryError(c *app.RequestContext, err error) bool {
	if !errors.Is(err, agentcanonical.ErrInvalidCanonicalMessages) {
		return false
	}
	writeAgentRuntimeError(c, 409, "agent_runtime.invalid_history", messageKey(c, "api.chat.invalidHistory"), map[string]any{"detail": err.Error()})
	return true
}

func (h *Handlers) handleInteractiveAsk(ctx context.Context, c *app.RequestContext, status string) {
	if !h.requireWorkspace(c) {
		return
	}
	if req, ok := bindJSON[struct {
		StoryID  string                  `json:"story_id"`
		BranchID string                  `json:"branch_id"`
		Answers  []appsvc.AgentAskAnswer `json:"answers"`
		Reason   string                  `json:"reason,omitempty"`
	}](c, "api.common.invalidBody"); ok {
		if strings.TrimSpace(req.StoryID) == "" {
			writeErrorKey(c, 400, "api.interactive.storyIDRequired")
		} else if res, err := h.app.ResolveInteractiveAsk(ctx, req.StoryID, req.BranchID, strings.TrimSpace(c.Param("ask_id")), status, req.Answers, req.Reason); err != nil {
			writeAskResolutionError(ctx, c, err)
		} else {
			writeJSON(c, 200, res)
		}
	}
}

func writeAskResolutionError(ctx context.Context, c *app.RequestContext, err error) {
	slog.ErrorContext(ctx, "agent_interaction_resolution_failed", "interaction_id", c.Param("ask_id"), "error", err)
	details := map[string]any{"operation": "agent.interaction.resolve", "detail": err.Error()}
	if !matchRuntimeErr(c, err, askResolutionErrRules, details) {
		writeAgentRuntimeError(c, 500, "agent_runtime.ask_failed", messageKey(c, "api.ask.failed"), details)
	}
}

func writeEngineError(ctx context.Context, c *app.RequestContext, err error) {
	status, key := matchErrRule(err, engineErrRules, 503, "agentRuntime.connectionFailed")
	if key == "agentRuntime.connectionFailed" {
		key = firstNonEmpty(agentruntime.VersionUnsupportedReasonKey(err), key)
	}
	slog.WarnContext(ctx, "Agent runtime API operation failed", "runtime", c.Param("id"), "reason", key)
	writeErrorKey(c, status, key, "detail", err.Error())
}

func (h *Handlers) writeConversationConfigSnapshot(c *app.RequestContext, snapshot conversationconfig.Snapshot, warning string) {
	sel := snapshot.Engine()
	snapshot.Runtime = &sel
	for _, d := range h.app.AgentEngines().Catalog() {
		if d.ID == sel.Kind {
			writeJSON(c, 200, struct {
				conversationconfig.Snapshot
				Capabilities      agentruntime.EngineCapabilities `json:"runtime_capabilities"`
				Status            string                          `json:"runtime_status"`
				ProjectionWarning string                          `json:"projection_warning,omitempty"`
			}{snapshot, d.ForAgent(snapshot.AgentKind), d.Status, warning})
			return
		}
	}
	writeErrorKey(c, 404, "agentRuntime.notFound")
}

func conversationConfigQuery(c *app.RequestContext) (appsvc.ConversationConfigBinding, bool) {
	b := appsvc.ConversationConfigBinding{
		Mode: c.Query("mode"), ProjectID: c.Query("project_id"), SessionID: c.Query("session_id"),
		StoryID: c.Query("story_id"), BranchID: c.Query("branch_id"),
		Origin: c.Query("origin"), ResourceID: c.Query("resource_id"), RunID: c.Query("run_id"),
	}
	return b, bindConfigProject(c, &b)
}

func bindConfigProject(c *app.RequestContext, b *appsvc.ConversationConfigBinding) bool {
	if scope := projectScope(c); scope.ProjectID != "" {
		b.ProjectID = scope.ProjectID
		return true
	}
	writeErrorKey(c, 400, "api.project.idRequired")
	return false
}

func writeConversationConfigError(c *app.RequestContext, err error) {
	switch {
	case agentruntime.VersionUnsupportedReasonKey(err) != "":
		writeErrorKey(c, 503, agentruntime.VersionUnsupportedReasonKey(err))
	case errors.Is(err, appsvc.ErrConversationDefaultsNotSaved):
		writeErrorKey(c, 500, "api.conversationConfig.rememberSelectionFailed", "detail", err.Error())
	case appsvc.IsConversationConfigRevisionConflict(err):
		writeErrorKey(c, 409, "api.conversationConfig.revisionConflict")
	case !writeErrRules(c, err, conversationConfigErrRules):
		writeErrorKey(c, 400, "api.common.invalidRequestWithDetail", "detail", err.Error())
	}
}

func writeConversationGoalError(c *app.RequestContext, err error) {
	switch {
	case errors.Is(err, conversationconfig.ErrRuntimeCapabilityUnsupported):
		writeErrorKey(c, 400, "agentRuntime.capabilityUnsupported")
	case appsvc.IsConversationGoalRevisionConflict(err):
		writeErrorKey(c, 409, "api.goal.revisionConflict")
	case appsvc.IsConversationGoalStateChanged(err):
		writeErrorKey(c, 409, "api.goal.stateChanged")
	default:
		writeErrorKey(c, 400, "api.common.invalidRequestWithDetail", "detail", err.Error())
	}
}
