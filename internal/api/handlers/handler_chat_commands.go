package handlers

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/protocol/consts"

	"denova/internal/agents/conversationconfig"
	novaApp "denova/internal/app"
	"denova/internal/observability"
)

type chatAgentCommandRequest struct {
	SessionID         string                   `json:"session_id"`
	Type              string                   `json:"type"`
	CommandID         string                   `json:"command_id"`
	TargetOperationID string                   `json:"target_operation_id"`
	TargetCommandID   string                   `json:"target_command_id,omitempty"`
	Input             novaApp.AgentChatRequest `json:"input"`
	Reason            string                   `json:"reason,omitempty"`
}

type agentCommandReceiptResponse struct {
	CommandID   string `json:"command_id"`
	OperationID string `json:"operation_id"`
	Cursor      uint64 `json:"cursor"`
}

type agentRuntimeErrorResponse struct {
	Error   string         `json:"error"`
	Code    string         `json:"code"`
	Details map[string]any `json:"details,omitempty"`
}

func writingAgentCommandKind(value string) (novaApp.CommandKind, error) {
	switch strings.TrimSpace(value) {
	case string(novaApp.CommandSteer):
		return novaApp.CommandSteer, nil
	case string(novaApp.CommandFollowUp):
		return novaApp.CommandFollowUp, nil
	case string(novaApp.CommandNextTurn):
		return novaApp.CommandNextTurn, nil
	case string(novaApp.CommandAbort):
		return novaApp.CommandAbort, nil
	case string(novaApp.CommandSuspend):
		return novaApp.CommandSuspend, nil
	case string(novaApp.CommandSteerQueued):
		return novaApp.CommandSteerQueued, nil
	case string(novaApp.CommandCancelQueued):
		return novaApp.CommandCancelQueued, nil
	default:
		return "", novaApp.ErrInvalidAgentCommand
	}
}

func (h *Handlers) writeAgentCommandError(ctx context.Context, c *app.RequestContext, err error, target string) {
	details := map[string]any{"target_operation_id": strings.TrimSpace(target)}
	details["detail"] = observability.DiagnosticText(err.Error())
	switch {
	case errors.Is(err, conversationconfig.ErrRuntimeCapabilityUnsupported):
		slog.WarnContext(ctx, "agent_command_unsupported", "target_operation_id", target, "error", err)
		writeAgentRuntimeError(c, consts.StatusBadRequest, "agent_runtime.capability_unsupported", messageKey(c, "agentRuntime.capabilityUnsupported"), details)
	case errors.Is(err, novaApp.ErrNoActiveAgentOperation):
		writeAgentRuntimeError(c, consts.StatusConflict, "agent_runtime.invalid_phase", "当前没有运行中的 Agent / No agent operation is running", details)
	case errors.Is(err, novaApp.ErrStaleAgentOperation):
		writeAgentRuntimeError(c, consts.StatusConflict, "agent_runtime.target_operation_mismatch", "目标 Agent 运行已变化 / The target agent operation has changed", details)
	case errors.Is(err, novaApp.ErrAgentQueueConflict):
		writeAgentRuntimeError(c, consts.StatusConflict, "agent_runtime.queue_conflict", "队列操作与当前状态冲突 / Queue action conflicts with the current state", details)
	case errors.Is(err, novaApp.ErrAgentBusy):
		writeAgentRuntimeError(c, consts.StatusConflict, "agent_runtime.busy", "Agent 正忙 / Agent is busy", details)
	case errors.Is(err, novaApp.ErrAgentOperationActive):
		writeAgentRuntimeError(c, consts.StatusConflict, "agent_runtime.busy", "Agent 正忙 / Agent is busy", details)
	case errors.Is(err, novaApp.ErrAgentDomainCommitRejected):
		writeAgentRuntimeError(c, consts.StatusConflict, "agent_runtime.commit_won", "Agent 输出已进入规范提交，当前控制命令未生效 / The agent output is already committing; this control command was not applied", details)
	case errors.Is(err, novaApp.ErrWorkspaceTransition), errors.Is(err, novaApp.ErrAgentContextChanged), errors.Is(err, novaApp.ErrWorkspaceChanged):
		writeAgentRuntimeError(c, consts.StatusConflict, "agent_runtime.context_changed", "Agent 运行上下文已变化 / The agent runtime context changed", details)
	case errors.Is(err, novaApp.ErrInvalidAgentCommand), errors.Is(err, novaApp.ErrInvalidAgentBinding):
		writeAgentRuntimeError(c, consts.StatusBadRequest, "agent_runtime.invalid_command", "Agent 命令无效 / Invalid agent command", details)
	case errors.Is(err, novaApp.ErrNoWorkspace):
		writeAgentRuntimeError(c, consts.StatusConflict, "agent_runtime.no_workspace", "尚未选择工作区 / No workspace is open", nil)
	default:
		slog.ErrorContext(ctx, "agent_command_submit_failed", "target_operation_id", target, "error", err)
		writeAgentRuntimeError(c, consts.StatusInternalServerError, "agent_runtime.failed", messageKey(c, "api.agent.commandFailed"), details)
	}
}

func writeAgentRuntimeError(c *app.RequestContext, status int, code, message string, details map[string]any) {
	if detail, ok := details["detail"].(string); ok {
		details["detail"] = observability.DiagnosticText(detail)
	}
	c.JSON(status, agentRuntimeErrorResponse{Error: observability.DiagnosticText(message), Code: code, Details: details})
}
