package interactive

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"denova/config"
	"denova/internal/agents/conversationconfig"
	interactivestate "denova/internal/interactive/state"

	agentcontext "github.com/alfredxw/denova/agent/context"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

const (
	StoryEventTypeMeta                             = "meta"
	StoryEventTypePlayerInput                      = "player_input_accepted"
	StoryEventTypeTurnDraft                        = "turn_draft"
	StoryEventTypeTurnInterrupted                  = "turn_interrupted"
	StoryEventTypeTurnAbandoned                    = "turn_abandoned"
	StoryEventTypeModelContextBatch                = "model_context_batch"
	StoryEventTypeModelContextProviderContinuation = "model_context_provider_continuation"
	StoryEventTypeTurn                             = "turn"
	StoryEventTypeStateDelta                       = "state_delta"
	StoryEventTypeBranch                           = "branch"
	StoryEventTypeHotChoices                       = "hot_choices"
	StoryEventTypeTurnVersionSelected              = "turn_version_selected"
	StoryEventTypeTurnPresentationRevised          = "turn_presentation_revised"
	StoryEventTypeTurnBackgroundRevised            = "turn_background_revised"
	StoryEventTypeTurnNarrativeRevised             = "turn_narrative_revised"
	StoryEventTypeTurnDisplayAppended              = "turn_display_appended"
	StoryEventTypeTurnStateRevised                 = "turn_state_revised"
	StoryEventTypeStoryConfigUpdated               = "story_config_updated"
	StoryEventTypeBranchSwitched                   = "branch_switched"
	StoryEventTypeBranchArchived                   = "branch_archived"
	StoryEventTypeBranchHeadMoved                  = "branch_head_moved"
	StoryEventTypeBranchPlanUpdated                = "branch_plan_updated"
	StoryEventTypeBranchPlanRevised                = "branch_plan_revised"

	stateOpSchemaVersion = 2
)

var persistedStoryEventModelContextChanges = map[string]bool{
	StoryEventTypeExtensionRecord:                  false,
	StoryEventTypePlayerInput:                      true,
	StoryEventTypeTurnDraft:                        false,
	StoryEventTypeTurnInterrupted:                  true,
	StoryEventTypeTurnAbandoned:                    true,
	StoryEventTypeModelContextBatch:                true,
	StoryEventTypeModelContextProviderContinuation: false,
	StoryEventTypeTurn:                             true,
	StoryEventTypeStateDelta:                       true,
	StoryEventTypeBranch:                           true,
	StoryEventTypeHotChoices:                       false,
	StoryEventTypeTurnVersionSelected:              true,
	StoryEventTypeTurnBackgroundRevised:            true,
	StoryEventTypeTurnPresentationRevised:          true,
	StoryEventTypeTurnNarrativeRevised:             true,
	StoryEventTypeTurnDisplayAppended:              false,
	StoryEventTypeTurnStateRevised:                 true,
	StoryEventTypeStoryConfigUpdated:               true,
	StoryEventTypeBranchSwitched:                   false,
	StoryEventTypeBranchArchived:                   false,
	StoryEventTypeBranchHeadMoved:                  true,
	StoryEventTypeBranchPlanUpdated:                false,
	StoryEventTypeBranchPlanRevised:                true,
}

func storyEventChangesModelContext(eventType string) (bool, error) {
	v, ok := persistedStoryEventModelContextChanges[eventType]
	if !ok {
		return false, fmt.Errorf("unknown story event type: %q", eventType)
	}
	return v, nil
}

type StoryEventEnvelope struct {
	V        int    `json:"v"`
	Type     string `json:"type"`
	ID       string `json:"id,omitempty"`
	ParentID any    `json:"parent_id,omitempty"`
	BranchID string `json:"branch_id,omitempty"`
	Ts       string `json:"ts,omitempty"`
}

type StoryEventRecord struct {
	Envelope StoryEventEnvelope
	Raw      map[string]any
}

func decodeStoryEventRecord(data []byte, forWrite bool) (StoryEventRecord, error) {
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return StoryEventRecord{}, err
	}
	return mapToStoryEventRecord(raw, forWrite)
}

func decodeAndValidateRecord[T any](raw map[string]any, validate func(T) error) error {
	ev, err := decodeRaw[T](raw)
	if err != nil {
		return err
	}
	return validate(ev)
}

func mapToStoryEventRecord(raw map[string]any, forWrite bool) (StoryEventRecord, error) {
	if raw == nil {
		return StoryEventRecord{}, fmt.Errorf("story event payload is empty")
	}
	env, err := decodeRaw[StoryEventEnvelope](raw)
	if err != nil {
		return StoryEventRecord{}, err
	}
	if err := validateStoryEventEnvelope(env); err != nil {
		return StoryEventRecord{}, err
	}
	switch env.Type {
	case StoryEventTypeExtensionRecord:
		err = decodeAndValidateRecord(raw, func(e extensionRecordEvent) error { return validateExtensionRecord(e.ExtensionRecord) })
	case StoryEventTypeTurn:
		err = decodeAndValidateRecord(raw, func(t TurnEvent) error {
			if _, err := normalizeResolvedPlayerInputContexts(t.ResolvedPlayerInputContexts, t.BranchID, t.PlayerInputID, t.ConsumedPlayerInputIDs); err != nil {
				return err
			}
			if t.StateDelta != nil {
				return validateStateDelta(*t.StateDelta, forWrite)
			}
			return nil
		})
	case StoryEventTypeModelContextProviderContinuation:
		err = decodeAndValidateRecord(raw, func(e modelContextProviderContinuationEvent) error {
			_, err := normalizeModelContextProviderContinuationEvent(e)
			return err
		})
	case StoryEventTypeStateDelta:
		err = decodeAndValidateRecord(raw, func(d StateDeltaEvent) error {
			return validateStateDelta(StateDelta{SchemaVersion: d.SchemaVersion, Ops: d.Ops, ActorOps: d.ActorOps}, forWrite)
		})
	case StoryEventTypeTurnVersionSelected:
		err = decodeAndValidateRecord(raw, validateTurnVersionSelection)
	case StoryEventTypeTurnStateRevised:
		err = decodeAndValidateRecord(raw, func(r TurnStateRevisedEvent) error {
			if r.StateDelta != nil {
				return validateStateDelta(*r.StateDelta, forWrite)
			}
			return nil
		})
	case StoryEventTypeModelContextBatch:
		err = decodeAndValidateRecord(raw, func(b ModelContextBatchEvent) error { _, err := normalizeModelContextBatchEvent(b); return err })
	case StoryEventTypePlayerInput:
		err = decodeAndValidateRecord(raw, func(i PlayerInputAcceptedEvent) error { _, err := normalizePlayerInputAcceptedEvent(i); return err })
	case StoryEventTypeTurnDraft:
		err = decodeAndValidateRecord(raw, func(e TurnDraftEvent) error { return validateTurnDraft(e.Draft) })
	case StoryEventTypeTurnInterrupted:
		err = decodeAndValidateRecord(raw, validateTurnInterruptedEvent)
	case StoryEventTypeTurnAbandoned:
		err = decodeAndValidateRecord(raw, validateTurnAbandonedEvent)
	case StoryEventTypeBranchPlanUpdated, StoryEventTypeBranchPlanRevised:
		err = decodeAndValidateRecord(raw, func(e BranchPlanUpdatedEvent) error {
			if strings.TrimSpace(e.TurnID) == "" {
				return fmt.Errorf("branch plan update must reference its latest turn")
			}
			if env.Type == StoryEventTypeBranchPlanUpdated && strings.TrimSpace(e.ParentID) != strings.TrimSpace(e.TurnID) {
				return fmt.Errorf("agent branch plan update must reference its owning turn")
			}
			if err := validateBranchPlanMarkdown(e.Markdown); err != nil {
				return err
			}
			if env.Type == StoryEventTypeBranchPlanRevised {
				if strings.TrimSpace(e.ParentID) == "" {
					return fmt.Errorf("creator branch plan revision must reference the current branch head")
				}
				return validateEditableBranchPlanMarkdown(e.Markdown)
			}
			return nil
		})
	}
	if err != nil {
		return StoryEventRecord{}, err
	}
	return StoryEventRecord{Envelope: env, Raw: raw}, nil
}

func storyEventRecordForWrite(event any) (StoryEventRecord, error) {
	data, err := json.Marshal(event)
	if err != nil {
		return StoryEventRecord{}, err
	}
	return decodeStoryEventRecord(data, true)
}

func validateStoryMeta(meta StoryMeta) error {
	meta = normalizeStoryMeta(meta)
	if meta.Type != StoryEventTypeMeta || meta.V <= 0 || meta.V > schemaVersion {
		return fmt.Errorf("invalid story meta type=%q version=%d", meta.Type, meta.V)
	}
	if strings.TrimSpace(meta.StoryID) == "" || strings.TrimSpace(meta.CurrentBranch) == "" || len(meta.Branches) == 0 {
		return fmt.Errorf("story meta is missing story_id, current_branch, or branches")
	}
	for branchID, branch := range meta.Branches {
		if _, ok, err := branchRuntimeConfigSnapshot(branch); err != nil {
			return fmt.Errorf("branch %q %w", branchID, err)
		} else if ok {
			if err := conversationconfig.ValidateShape(*branch.RuntimeConfig, config.AgentKindInteractiveStory); err != nil {
				return fmt.Errorf("branch %q runtime config: %w", branchID, err)
			}
		}
	}
	if meta.ReplyTargetChars <= 0 {
		return fmt.Errorf("invalid reply_target_chars: %d", meta.ReplyTargetChars)
	}
	for _, err := range []error{
		validateStoryChoiceCount(meta.ChoiceCount), validateStoryPlanningMode(meta.PlanningMode),
		validateStoryProtagonist(meta.Protagonist), validateStorySpeechSettings(meta.SpeechSettings),
		validateStoryCheckSettings(meta.CheckSettings),
	} {
		if err != nil {
			return err
		}
	}
	if (meta.ImageSettings.Mode != StoryImageModeManual && meta.ImageSettings.Mode != StoryImageModeInterval) || meta.ImageSettings.IntervalTurns <= 0 || strings.TrimSpace(meta.ImageSettings.PresetID) == "" {
		return fmt.Errorf("invalid image settings: mode=%q interval=%d preset=%q", meta.ImageSettings.Mode, meta.ImageSettings.IntervalTurns, meta.ImageSettings.PresetID)
	}
	switch meta.Opening.Mode {
	case StoryOpeningModeAI:
	case StoryOpeningModePreset:
		if strings.TrimSpace(meta.Opening.PresetText) == "" {
			return fmt.Errorf("preset opening text is required")
		}
	case StoryOpeningModeCustom:
		if strings.TrimSpace(meta.Opening.CustomText) == "" {
			return fmt.Errorf("custom opening text is required")
		}
	default:
		return fmt.Errorf("invalid opening mode: %q", meta.Opening.Mode)
	}
	return nil
}

func validateStoryEventEnvelope(env StoryEventEnvelope) error {
	if env.V <= 0 || env.V > schemaVersion {
		return fmt.Errorf("unsupported story event schema version: %d", env.V)
	}
	if _, err := storyEventChangesModelContext(env.Type); err != nil {
		return err
	}
	if strings.TrimSpace(env.ID) == "" || strings.TrimSpace(env.BranchID) == "" || strings.TrimSpace(env.Ts) == "" {
		return fmt.Errorf("story event missing required id, branch_id, or ts: type=%s id=%s", env.Type, env.ID)
	}
	return nil
}

func validateTurnVersionSelection(sel TurnVersionSelectionEvent) error {
	if strings.TrimSpace(sel.ReplacedTurnID) == "" || strings.TrimSpace(sel.SelectedTurnID) == "" || strings.TrimSpace(sel.ProjectedHeadID) == "" || strings.TrimSpace(sel.ParentID) != strings.TrimSpace(sel.ProjectedHeadID) {
		return fmt.Errorf("turn version selection requires replaced_turn_id, selected_turn_id, and matching projected_head_id")
	}
	seenSrc, seenProj := make(map[string]bool, len(sel.ProjectedEvents)), make(map[string]bool, len(sel.ProjectedEvents))
	for _, p := range sel.ProjectedEvents {
		src, proj := strings.TrimSpace(p.SourceID), strings.TrimSpace(p.ProjectedID)
		if src == "" || proj == "" || strings.TrimSpace(p.EventType) == "" || seenSrc[src] || seenProj[proj] {
			return fmt.Errorf("invalid or duplicate turn version suffix projection")
		}
		seenSrc[src], seenProj[proj] = true, true
	}
	return nil
}

func newStateDeltaWithActorOps(ops []interactivestate.Op, actorOps []ActorStateOp) StateDelta {
	return StateDelta{SchemaVersion: stateOpSchemaVersion, Ops: ops, ActorOps: actorOps}
}

func newStateDeltaEventWithActorOps(id, parentID, branchID, ts string, ops []interactivestate.Op, actorOps []ActorStateOp) StateDeltaEvent {
	return StateDeltaEvent{storyEventHeader: newEventHeader(StoryEventTypeStateDelta, id, parentID, branchID, ts), SchemaVersion: stateOpSchemaVersion, Ops: ops, ActorOps: actorOps}
}

func validateStateDelta(delta StateDelta, forWrite bool) error {
	if delta.SchemaVersion < 0 || delta.SchemaVersion > stateOpSchemaVersion {
		return fmt.Errorf("unsupported state delta schema version: %d", delta.SchemaVersion)
	}
	for _, op := range delta.Ops {
		if err := validateStateOp(op); err != nil {
			return err
		}
		if forWrite && strings.TrimSpace(op.Op) == "set" && op.Value == nil {
			return fmt.Errorf("state op set requires value: path=%s", op.Path)
		}
	}
	for _, op := range delta.ActorOps {
		if err := validateActorStateOp(op); err != nil {
			return err
		}
		if forWrite && strings.TrimSpace(op.Op) == "set" && op.Value == nil {
			return fmt.Errorf("actor state op set requires value: actor_id=%s field_id=%s", op.ActorID, op.FieldID)
		}
	}
	return nil
}

func validateActorStateOp(op ActorStateOp) error {
	if !slices.Contains([]string{"set", "inc", "unset"}, strings.TrimSpace(op.Op)) {
		return fmt.Errorf("unknown actor state op: %q", op.Op)
	}
	if normalizeStatePanelActorID(op.ActorID) == "" || normalizeActorStateFieldName(op.FieldID) == "" {
		return fmt.Errorf("actor state op requires actor_id and field_id")
	}
	return nil
}

func validateStateOp(op interactivestate.Op) error {
	if !slices.Contains([]string{"set", "merge", "push", "pull", "inc", "unset"}, strings.TrimSpace(op.Op)) {
		return fmt.Errorf("unknown state op: %q", op.Op)
	}
	if path := strings.TrimSpace(op.Path); path == "" || strings.HasPrefix(path, ".") || strings.HasSuffix(path, ".") || strings.Contains(path, "..") {
		return fmt.Errorf("invalid state op path: %q", op.Path)
	}
	return nil
}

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

func trimStringSlice(values []string) (out []string) {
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
	return TokenUsageEvent{
		V: schemaVersion, Type: TokenUsageEventType, ID: firstNonEmptyString(e.ID, e.RunID, newID("usage")),
		StoryID: strings.TrimSpace(e.StoryID), BranchID: strings.TrimSpace(e.BranchID), CreatedAt: strings.TrimSpace(e.CreatedAt),
		RunID: strings.TrimSpace(e.RunID), AgentKind: strings.TrimSpace(e.AgentKind),
		PromptTokens: max(0, e.PromptTokens), CachedPromptTokens: max(0, e.CachedPromptTokens),
		CacheWritePromptTokens: max(0, e.CacheWritePromptTokens), UncachedPromptTokens: max(0, e.UncachedPromptTokens),
		CacheHitRate: max(0.0, min(1.0, e.CacheHitRate)), CompletionTokens: max(0, e.CompletionTokens),
		ReasoningTokens: max(0, e.ReasoningTokens), TotalTokens: max(0, e.TotalTokens),
		ModelCalls: max(0, e.ModelCalls), GeneratedBytes: max(0, e.GeneratedBytes), UsageCalls: calls,
	}
}

func appendDisplayEvent(existing []DisplayEvent, next DisplayEvent) []DisplayEvent {
	events := sanitizeDisplayEvents(append(append([]DisplayEvent(nil), existing...), next))
	if len(events) == 0 || strings.TrimSpace(next.ID) == "" {
		return events
	}
	key, last := strings.TrimSpace(next.Role)+":"+strings.TrimSpace(next.ID), events[len(events)-1]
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
	ensureMap := func(parent map[string]any, key string, init map[string]any) map[string]any {
		m, _ := parent[key].(map[string]any)
		if m == nil {
			m = init
			parent[key] = m
		}
		return m
	}
	fields := ensureMap(ensureMap(ensureMap(state, actorStateRoot, map[string]any{}), aid, map[string]any{"id": aid}), "state", map[string]any{})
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

func normalizeActorStateOps(ops []ActorStateOp) (out []ActorStateOp) {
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
	parts, cur := strings.Split(canonicalStatePath(path), "."), root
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
	parts, cur := strings.Split(canonicalStatePath(path), "."), root
	for _, part := range parts[:len(parts)-1] {
		next, _ := cur[part].(map[string]any)
		if next == nil {
			return
		}
		cur = next
	}
	delete(cur, parts[len(parts)-1])
}
