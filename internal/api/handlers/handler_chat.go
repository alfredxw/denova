package handlers

import (
	"errors"

	agentchat "denova/internal/agents/chat"
	novaApp "denova/internal/app"
	"denova/internal/workspace/comments"
	workspacefs "denova/internal/workspace/fs"

	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/protocol/consts"
)

func (h *Handlers) writeChatPreparationError(c *app.RequestContext, err error) {
	if writeAgentHistoryError(c, err) {
		return
	}
	if errors.Is(err, novaApp.ErrAgentCommandIDRequired) {
		writeAgentRuntimeError(c, consts.StatusBadRequest, "agent_runtime.invalid_command", "缺少 command_id，无法安全重试请求 / command_id is required for safe request retries", nil)
		return
	}
	if errors.Is(err, novaApp.ErrInvalidAgentCommand) {
		writeAgentRuntimeError(c, consts.StatusBadRequest, "agent_runtime.invalid_command", err.Error(), nil)
		return
	}
	if errors.Is(err, novaApp.ErrAgentCommandConflict) {
		writeAgentRuntimeError(c, consts.StatusConflict, "agent_runtime.command_conflict", "command_id 已用于其他请求 / command_id was already used for a different request", nil)
		return
	}
	if errors.Is(err, novaApp.ErrAgentOperationPaused) {
		writeErrorKey(c, consts.StatusConflict, "agent_runtime.operation_paused")
		return
	}
	if errors.Is(err, novaApp.ErrAgentOperationActive) {
		writeAgentRuntimeError(c, consts.StatusConflict, "agent_runtime.busy", "已有 Agent 正在运行，请使用 Follow Up、Steer 或 Stop / An agent is already running; use Follow Up, Steer, or Stop", nil)
		return
	}
	if errors.Is(err, agentchat.ErrInterruptionNotPending) {
		writeAgentRuntimeError(c, consts.StatusConflict, "agent_runtime.interruption_changed", "暂停点已变化，请刷新后重试 / The paused turn changed; refresh and try again", nil)
		return
	}
	if errors.Is(err, novaApp.ErrWorkspaceTransition) || errors.Is(err, novaApp.ErrAgentContextChanged) {
		writeAgentRuntimeError(c, consts.StatusConflict, "agent_runtime.context_changed", "运行上下文已变化，请重试 / The agent context changed; retry the request", nil)
		return
	}
	if errors.Is(err, novaApp.ErrNoWorkspace) {
		writeErrorKey(c, consts.StatusConflict, "api.workspace.noWorkspace")
		return
	}
	if errors.Is(err, novaApp.ErrWorkspaceChanged) {
		writeJSON(c, consts.StatusConflict, map[string]any{
			"error": err.Error(),
			"code":  "workspace_changed",
		})
		return
	}
	var fsErr *workspacefs.Error
	var cmtErr *comments.Error
	if errors.As(err, &fsErr) || errors.As(err, &cmtErr) {
		writeWorkspaceFSError(c, err)
		return
	}
	writeError(c, consts.StatusInternalServerError, err.Error())
}

// An invalid imported transcript rejects only the selected conversation before
// admission. A 4xx response lets clients settle the attempt instead of retaining
// an uncertain command identity as they must for network and server failures.
func writeAgentHistoryError(c *app.RequestContext, err error) bool {
	if !errors.Is(err, agentcanonical.ErrInvalidCanonicalMessages) {
		return false
	}
	writeAgentRuntimeError(c, consts.StatusConflict, "agent_runtime.invalid_history",
		messageKey(c, "api.chat.invalidHistory"), map[string]any{"detail": err.Error()})
	return true
}
