package interactive

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	interactivestate "denova/internal/interactive/state"

	agentcontext "github.com/alfredxw/denova/agent/context"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

func sanitizeDisplayEvents(events []DisplayEvent) []DisplayEvent {
	if len(events) == 0 {
		return nil
	}
	out := make([]DisplayEvent, 0, len(events))
	for _, e := range events {
		role := strings.TrimSpace(e.Role)
		if role == "" || (!slices.Contains([]string{"context_compaction", "todo_updated", "tool_call", "tool_result", "thinking", DisplayEventRoleNarrative}, role) && !(role == "assistant" && e.SubAgent)) {
			continue
		}
		name, content, status := strings.TrimSpace(e.Name), strings.TrimSpace(e.Content), strings.TrimSpace(e.Status)
		if role == "tool_call" {
			name = firstNonEmptyString(name, content, "unknown_tool")
			content, status = name, firstNonEmptyString(status, "running")
		}
		var tp *agenttool.ToolPresentation
		if e.ToolPresentation != nil {
			if norm, err := e.ToolPresentation.Normalize(); err == nil {
				tp = &norm
			}
		}
		out = append(out, DisplayEvent{
			Phase: e.Phase, RuntimeManaged: e.RuntimeManaged, ID: strings.TrimSpace(e.ID), Role: role, Content: content,
			Name: name, Args: e.Args, Status: status, Result: e.Result, ToolPresentation: tp,
			CreatedAt: strings.TrimSpace(e.CreatedAt), AgentKind: strings.TrimSpace(e.AgentKind),
			AgentName: strings.TrimSpace(e.AgentName), RootAgentName: strings.TrimSpace(e.RootAgentName),
			RunPath: trimStringSlice(e.RunPath), SubAgent: e.SubAgent, RunID: strings.TrimSpace(e.RunID),
			SubAgentSessionID: strings.TrimSpace(e.SubAgentSessionID), SubAgentType: strings.TrimSpace(e.SubAgentType),
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func trimStringSlice(values []string) []string {
	var out []string
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func sanitizeModelContextMessages(messages []ModelContextMessage) []ModelContextMessage {
	if len(messages) == 0 {
		return nil
	}
	out := make([]ModelContextMessage, 0, len(messages))
	for _, msg := range messages {
		m := AgentMessageFromModelContext(msg)
		if m == nil {
			continue
		}
		switch m.Role {
		case agentschema.Assistant:
		case agentschema.ToolRole:
			if strings.TrimSpace(m.ToolCallID) == "" && strings.TrimSpace(m.ToolName) == "" {
				continue
			}
		case agentschema.User:
			if m.TaskCompletion == nil && !agentcontext.IsContextStateMessage(m) && !agentschema.IsAgentContinuationMessage(m) && UserGuidanceCommand(m) == "" {
				continue
			}
		default:
			continue
		}
		out = append(out, ModelContextMessageFromAgent(m, msg.ProviderContinuation))
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func AgentMessageFromModelContext(msg ModelContextMessage) *agentschema.Message {
	return (&agentschema.Message{
		Role: agentschema.RoleType(strings.TrimSpace(msg.Role)), Content: msg.Content,
		Attachments: msg.Attachments, MultiContent: msg.MultiContent,
		UserInputMultiContent: msg.UserInputMultiContent, AssistantGenMultiContent: msg.AssistantGenMultiContent,
		Name: strings.TrimSpace(msg.Name), ToolCalls: sanitizeModelContextToolCalls(msg.ToolCalls),
		ToolCallID: strings.TrimSpace(msg.ToolCallID), ToolName: strings.TrimSpace(msg.ToolName), ToolResult: msg.ToolResult,
		ResponseMeta: msg.ResponseMeta, AgentMeta: msg.AgentMeta, TaskCompletion: msg.TaskCompletion,
		ReasoningContent: msg.ReasoningContent, Extra: msg.Extra,
	}).Clone()
}

func ModelContextMessageFromAgent(m *agentschema.Message, continuation map[string]any) ModelContextMessage {
	c := m.Clone()
	return ModelContextMessage{
		Role: string(c.Role), Content: c.Content, Attachments: c.Attachments,
		MultiContent: c.MultiContent, UserInputMultiContent: c.UserInputMultiContent,
		AssistantGenMultiContent: c.AssistantGenMultiContent, Name: c.Name,
		ToolCalls: c.ToolCalls, ToolCallID: c.ToolCallID, ToolName: c.ToolName, ToolResult: c.ToolResult,
		ResponseMeta: c.ResponseMeta, AgentMeta: c.AgentMeta, TaskCompletion: c.TaskCompletion,
		ReasoningContent: c.ReasoningContent, Extra: c.Extra,
		ProviderContinuation: cloneProviderContinuation(continuation),
	}
}

func CloneModelContextMessages(messages []ModelContextMessage) []ModelContextMessage {
	return sanitizeModelContextMessages(messages)
}

func sanitizeModelContextToolCalls(calls []ModelContextToolCall) []ModelContextToolCall {
	if len(calls) == 0 {
		return nil
	}
	out := make([]ModelContextToolCall, 0, len(calls))
	for _, c := range calls {
		if c.Function.Name = strings.TrimSpace(c.Function.Name); c.Function.Name == "" {
			continue
		}
		c.ID = strings.TrimSpace(c.ID)
		if c.Index != nil {
			idx := *c.Index
			c.Index = &idx
		}
		if c.Extra != nil {
			if cloned, err := jsonClone(c.Extra); err == nil {
				c.Extra = cloned
			} else {
				c.Extra = nil
			}
		}
		if c.Type == "" {
			c.Type = "function"
		}
		out = append(out, c)
	}
	return out
}

func sanitizeTokenUsageEvent(e TokenUsageEvent) TokenUsageEvent {
	var calls []TokenUsageCall
	for _, c := range e.UsageCalls {
		c.Index, c.PromptTokens, c.CachedPromptTokens = max(0, c.Index), max(0, c.PromptTokens), max(0, c.CachedPromptTokens)
		c.CacheWritePromptTokens, c.UncachedPromptTokens = max(0, c.CacheWritePromptTokens), max(0, c.UncachedPromptTokens)
		c.CompletionTokens, c.ReasoningTokens, c.TotalTokens = max(0, c.CompletionTokens), max(0, c.ReasoningTokens), max(0, c.TotalTokens)
		c.CacheHitRate = max(0.0, min(1.0, c.CacheHitRate))
		c.RequestedTools, c.AfterTools = append([]string(nil), c.RequestedTools...), append([]string(nil), c.AfterTools...)
		if c.PromptTokens != 0 || c.CompletionTokens != 0 || c.TotalTokens != 0 {
			calls = append(calls, c)
		}
	}
	next := TokenUsageEvent{
		V: schemaVersion, Type: TokenUsageEventType, ID: firstNonEmptyString(e.ID, e.RunID),
		StoryID: strings.TrimSpace(e.StoryID), BranchID: strings.TrimSpace(e.BranchID), CreatedAt: strings.TrimSpace(e.CreatedAt),
		RunID: strings.TrimSpace(e.RunID), AgentKind: strings.TrimSpace(e.AgentKind),
		PromptTokens: max(0, e.PromptTokens), CachedPromptTokens: max(0, e.CachedPromptTokens),
		CacheWritePromptTokens: max(0, e.CacheWritePromptTokens), UncachedPromptTokens: max(0, e.UncachedPromptTokens),
		CacheHitRate: max(0.0, min(1.0, e.CacheHitRate)), CompletionTokens: max(0, e.CompletionTokens),
		ReasoningTokens: max(0, e.ReasoningTokens), TotalTokens: max(0, e.TotalTokens),
		ModelCalls: max(0, e.ModelCalls), GeneratedBytes: max(0, e.GeneratedBytes), UsageCalls: calls,
	}
	if next.ID == "" {
		next.ID = newID("usage")
	}
	return next
}

func appendDisplayEvent(existing []DisplayEvent, next DisplayEvent) []DisplayEvent {
	events := sanitizeDisplayEvents(append(append([]DisplayEvent(nil), existing...), next))
	if len(events) == 0 || strings.TrimSpace(next.ID) == "" {
		return events
	}
	key := strings.TrimSpace(next.Role) + ":" + strings.TrimSpace(next.ID)
	last := events[len(events)-1]
	for i := 0; i < len(events)-1; i++ {
		if strings.TrimSpace(events[i].Role)+":"+strings.TrimSpace(events[i].ID) == key {
			events[i] = last
			return events[:len(events)-1]
		}
	}
	return events
}

func applyStateOp(state map[string]any, op interactivestate.Op) {
	op.Path = canonicalStatePath(op.Path)
	switch op.Op {
	case "set":
		if op.Value == nil {
			slog.WarnContext(context.Background(), fmt.Sprintf("[interactive-state] skip legacy set operation without value path=%q", op.Path))
			return
		}
		setPath(state, op.Path, op.Value)
	case "merge":
		cur, _ := getPath(state, op.Path).(map[string]any)
		if cur == nil {
			cur = map[string]any{}
		}
		if m, ok := op.Value.(map[string]any); ok {
			for k, v := range m {
				cur[k] = v
			}
		}
		setPath(state, op.Path, cur)
	case "push":
		cur, _ := getPath(state, op.Path).([]any)
		setPath(state, op.Path, append(cur, op.Value))
	case "pull":
		cur, _ := getPath(state, op.Path).([]any)
		next := cur[:0]
		for _, item := range cur {
			if fmt.Sprint(item) != fmt.Sprint(op.Value) {
				next = append(next, item)
			}
		}
		setPath(state, op.Path, next)
	case "inc":
		by := 1.0
		if v, ok := actorStateNumber(op.Value); ok {
			by = v
		}
		setPath(state, op.Path, numberFromAny(getPath(state, op.Path))+by)
	case "unset":
		unsetPath(state, op.Path)
	}
}

func applyActorStateOp(state map[string]any, op ActorStateOp) {
	aid, fid, opName := normalizeStatePanelActorID(op.ActorID), normalizeActorStateFieldName(op.FieldID), strings.TrimSpace(op.Op)
	if aid == "" || fid == "" {
		return
	}
	if opName == "set" && op.Value == nil {
		slog.WarnContext(context.Background(), fmt.Sprintf("[interactive-state] skip legacy Actor set operation without value actor_id=%q field_id=%q", aid, fid))
		return
	}
	actors, _ := state[actorStateRoot].(map[string]any)
	if actors == nil {
		actors = map[string]any{}
		state[actorStateRoot] = actors
	}
	actor, _ := actors[aid].(map[string]any)
	if actor == nil {
		actor = map[string]any{"id": aid}
		actors[aid] = actor
	}
	fields, _ := actor["state"].(map[string]any)
	if fields == nil {
		fields = map[string]any{}
		actor["state"] = fields
	}
	switch opName {
	case "set":
		fields[fid] = op.Value
	case "inc":
		by := 1.0
		if v, ok := actorStateNumber(op.Value); ok {
			by = v
		}
		fields[fid] = numberFromAny(fields[fid]) + by
	case "unset":
		delete(fields, fid)
	}
}

func normalizeActorStateOps(ops []ActorStateOp) []ActorStateOp {
	var out []ActorStateOp
	for _, op := range ops {
		op.Op, op.ActorID, op.FieldID = strings.TrimSpace(op.Op), normalizeStatePanelActorID(op.ActorID), normalizeActorStateFieldName(op.FieldID)
		op.Reason, op.SourceTurnID, op.SourceKind, op.SourceID = trimBytes(op.Reason, maxInteractiveTextBytes), trimBytes(op.SourceTurnID, 128), trimBytes(op.SourceKind, 128), trimBytes(op.SourceID, 128)
		if validateActorStateOp(op) == nil {
			out = append(out, op)
		}
	}
	return out
}

func getPath(root map[string]any, path string) any {
	path = strings.TrimSpace(path)
	if v := getPathExact(root, path); v != nil {
		return v
	}
	if next, ok := legacyActorStatePath(path); ok {
		return getPathExact(root, next)
	}
	return nil
}

func getPathExact(root map[string]any, path string) any {
	var cur any = root
	for _, part := range strings.Split(path, ".") {
		obj, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = obj[part]
	}
	return cur
}

func setPath(root map[string]any, path string, value any) {
	parts := strings.Split(canonicalStatePath(path), ".")
	cur := root
	for _, part := range parts[:len(parts)-1] {
		next, _ := cur[part].(map[string]any)
		if next == nil {
			next = map[string]any{}
			cur[part] = next
		}
		cur = next
	}
	cur[parts[len(parts)-1]] = value
}

func unsetPath(root map[string]any, path string) {
	parts := strings.Split(canonicalStatePath(path), ".")
	cur := root
	for _, part := range parts[:len(parts)-1] {
		next, _ := cur[part].(map[string]any)
		if next == nil {
			return
		}
		cur = next
	}
	delete(cur, parts[len(parts)-1])
}
