package timeline

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	agentattachment "denova/internal/agents/attachment"
	appsvc "denova/internal/app"

	agenttool "github.com/alfredxw/denova/agent/tool"
)

// ItemKind enumerates every finite timeline item kind projected to the web UI.
type ItemKind string

const (
	KindUser              ItemKind = "user"
	KindAssistant         ItemKind = "assistant"
	KindReasoning         ItemKind = "reasoning"
	KindTool              ItemKind = "tool"
	KindToolResult        ItemKind = "tool_result"
	KindAsk               ItemKind = "ask"
	KindProposedPlan      ItemKind = "proposed_plan"
	KindTodo              ItemKind = "todo"
	KindContextCompaction ItemKind = "context_compaction"
	KindTokenUsage        ItemKind = "token_usage"
	KindExecutionSummary  ItemKind = "execution_summary"
	KindInteractiveImage  ItemKind = "interactive_image"
	KindRuleRoll          ItemKind = "rule_roll"
	KindSubAgentStatus    ItemKind = "subagent_status"
	KindClear             ItemKind = "clear"
	KindSystem            ItemKind = "system"
	KindError             ItemKind = "error"
	KindActivity          ItemKind = "activity"
)

// ItemStatus enumerates the lifecycle status of timeline items that execute or resolve.
type ItemStatus string

const (
	StatusRunning   ItemStatus = "running"
	StatusSuccess   ItemStatus = "success"
	StatusError     ItemStatus = "error"
	StatusCancelled ItemStatus = "cancelled"
)

// ItemMetadata is the single canonical metadata envelope for a timeline item,
// replacing the former multi-layer message/provider/data metadata merging.
type ItemMetadata struct {
	CreatedAt          string                                   `json:"created_at,omitempty"`
	DisplayRole        string                                   `json:"display_role,omitempty"`
	DisplayPhase       string                                   `json:"display_phase,omitempty"`
	HistoryType        string                                   `json:"history_type,omitempty"`
	RunID              string                                   `json:"run_id,omitempty"`
	AgentCycle         int                                      `json:"agent_cycle,omitempty"`
	DisplaySegmentID   string                                   `json:"display_segment_id,omitempty"`
	CanonicalMessageID string                                   `json:"canonical_message_id,omitempty"`
	AgentKind          string                                   `json:"agent_kind,omitempty"`
	AgentName          string                                   `json:"agent_name,omitempty"`
	RootAgentName      string                                   `json:"root_agent_name,omitempty"`
	RunPath            []string                                 `json:"run_path,omitempty"`
	SubAgent           bool                                     `json:"subagent,omitempty"`
	SubAgentSessionID  string                                   `json:"subagent_session_id,omitempty"`
	SubAgentType       string                                   `json:"subagent_type,omitempty"`
	ProviderCallID     string                                   `json:"provider_call_id,omitempty"`
	ParentCallID       string                                   `json:"parent_call_id,omitempty"`
	TurnID             string                                   `json:"turn_id,omitempty"`
	NavigationTurnID   string                                   `json:"navigation_turn_id,omitempty"`
	TurnVersions       any                                      `json:"turn_versions,omitempty"`
	TurnVersionIndex   *int                                     `json:"turn_version_index,omitempty"`
	UserReferences     []appsvc.AgentSessionUserMessageReference `json:"user_references,omitempty"`
	ToolPresentation   *agenttool.ToolPresentation              `json:"tool_presentation,omitempty"`
	Attachments        []agentattachment.Descriptor             `json:"attachments,omitempty"`
}

func (m *ItemMetadata) isEmpty() bool {
	if m == nil {
		return true
	}
	return m.CreatedAt == "" &&
		m.DisplayRole == "" &&
		m.DisplayPhase == "" &&
		m.HistoryType == "" &&
		m.RunID == "" &&
		m.AgentCycle == 0 &&
		m.DisplaySegmentID == "" &&
		m.CanonicalMessageID == "" &&
		m.AgentKind == "" &&
		m.AgentName == "" &&
		m.RootAgentName == "" &&
		len(m.RunPath) == 0 &&
		!m.SubAgent &&
		m.SubAgentSessionID == "" &&
		m.SubAgentType == "" &&
		m.ProviderCallID == "" &&
		m.ParentCallID == "" &&
		m.TurnID == "" &&
		m.NavigationTurnID == "" &&
		m.TurnVersions == nil &&
		m.TurnVersionIndex == nil &&
		len(m.UserReferences) == 0 &&
		m.ToolPresentation == nil &&
		len(m.Attachments) == 0
}

// Item is the single strongly-typed timeline unit shared by history pagination
// and live SSE streaming. One item maps directly to one timeline node.
type Item struct {
	ID               string         `json:"id"`
	Kind             ItemKind       `json:"kind"`
	Status           ItemStatus     `json:"status,omitempty"`
	Streaming        bool           `json:"streaming,omitempty"`
	Text             string         `json:"text,omitempty"`
	ToolCallID       string         `json:"tool_call_id,omitempty"`
	ToolName         string         `json:"tool_name,omitempty"`
	InputText        string         `json:"input_text,omitempty"`
	Input            any            `json:"input,omitempty"`
	Output           any            `json:"output,omitempty"`
	ErrorText        string         `json:"error_text,omitempty"`
	DisplayTruncated bool           `json:"display_truncated,omitempty"`
	Illustration     any            `json:"illustration,omitempty"`
	Data             map[string]any `json:"data,omitempty"`
	Metadata         *ItemMetadata  `json:"metadata,omitempty"`
}

// ItemsFromHistory converts durable session history into flat timeline items at read time.
func ItemsFromHistory(entries []appsvc.AgentSessionHistoryEntry) []Item {
	return ItemsFromHistoryAtOffset(entries, 0)
}

// ItemsFromHistoryAtOffset preserves deterministic position-derived IDs for
// paginated windows of a session's history.
func ItemsFromHistoryAtOffset(entries []appsvc.AgentSessionHistoryEntry, offset int) []Item {
	result := make([]Item, 0, len(entries))
	for index, entry := range entries {
		result = append(result, itemsFromHistoryEntry(entry, offset+index)...)
	}
	return result
}

func itemsFromHistoryEntry(entry appsvc.AgentSessionHistoryEntry, index int) []Item {
	if entry.Status == "discarded" {
		return nil
	}
	fallbackID := historyEntryID(entry, index)
	meta := metadataFromHistoryEntry(entry)

	if entry.Type == "clear" {
		return []Item{{
			ID:       fallbackID,
			Kind:     KindClear,
			Data:     map[string]any{"created_at": formatEntryTime(entry)},
			Metadata: meta,
		}}
	}
	if entry.Content == "" && entry.ReasoningContent == "" && len(entry.Attachments) == 0 &&
		entry.Role != "tool_call" && entry.Role != "ask" && entry.Role != "context_compaction" {
		if entry.Role == "execution_summary" {
			return []Item{{
				ID:       executionSummaryItemID(entry.RunID, fallbackID),
				Kind:     KindExecutionSummary,
				Data:     entryPayload(entry),
				Metadata: meta,
			}}
		}
		return nil
	}

	switch entry.Role {
	case "user":
		if len(entry.Attachments) > 0 {
			if meta == nil {
				meta = &ItemMetadata{}
			}
			meta.Attachments = agentattachment.Descriptors(entry.Attachments)
		}
		return []Item{{
			ID:       fallbackID,
			Kind:     KindUser,
			Text:     entry.Content,
			Metadata: meta,
		}}
	case "assistant":
		items := make([]Item, 0, 2)
		baseID := fallbackID
		if entry.DisplaySegmentID != "" {
			baseID = entry.DisplaySegmentID
		}
		if entry.ReasoningContent != "" {
			reasonID := baseID
			if entry.Content != "" {
				reasonID = baseID + ":reasoning"
			}
			items = append(items, Item{
				ID:       reasonID,
				Kind:     KindReasoning,
				Text:     entry.ReasoningContent,
				Metadata: cloneItemMetadata(meta),
			})
		}
		if entry.Content != "" {
			assistantMeta := cloneItemMetadata(meta)
			if entry.Canonical {
				if assistantMeta == nil {
					assistantMeta = &ItemMetadata{}
				}
				assistantMeta.CanonicalMessageID = fallbackID
			}
			items = append(items, Item{
				ID:       baseID,
				Kind:     KindAssistant,
				Text:     entry.Content,
				Metadata: assistantMeta,
			})
		}
		return items
	case "thinking":
		id := fallbackID
		if entry.DisplaySegmentID != "" {
			id = entry.DisplaySegmentID
		}
		return []Item{{
			ID:       id,
			Kind:     KindReasoning,
			Text:     entry.Content,
			Metadata: meta,
		}}
	case "tool_call":
		return []Item{toolItemFromHistory(entry, meta)}
	case "tool_result":
		return []Item{{
			ID:           fallbackID,
			Kind:         KindToolResult,
			ToolName:     entry.Name,
			Text:         entry.Content,
			Output:       firstNonEmpty(entry.Result, entry.Content),
			Status:       normalizeItemStatus(entry.Status),
			Illustration: entry.Illustration,
			Data:         entryPayload(entry),
			Metadata:     meta,
		}}
	case "ask":
		if entry.Ask == nil {
			return nil
		}
		askData := structToMap(entry.Ask)
		askID := firstNonEmpty(entry.Ask.ID, fallbackID)
		return []Item{{
			ID:        askItemID(askID),
			Kind:      KindAsk,
			Status:    normalizeItemStatus(entry.Ask.Status),
			Streaming: strings.EqualFold(strings.TrimSpace(entry.Ask.Status), "pending"),
			Data:      askData,
			Metadata:  meta,
		}}
	case "rule_roll":
		return []Item{{
			ID:       fallbackID,
			Kind:     KindRuleRoll,
			Text:     entry.Content,
			Data:     entryPayload(entry),
			Metadata: meta,
		}}
	case "interactive_image":
		return []Item{{
			ID:       fallbackID,
			Kind:     KindInteractiveImage,
			ToolName: firstNonEmpty(entry.Name, "generate_interactive_image"),
			Text:     entry.Content,
			Status:   normalizeItemStatus(entry.Status),
			Data:     entryPayload(entry),
			Metadata: meta,
		}}
	case "context_compaction":
		status := normalizeItemStatus(entry.Status)
		if status == "" {
			status = StatusSuccess
		}
		return []Item{{
			ID:       fallbackID,
			Kind:     KindContextCompaction,
			Text:     entry.Content,
			Status:   status,
			Data:     entryPayload(entry),
			Metadata: meta,
		}}
	case "token_usage":
		return []Item{{
			ID:       tokenUsageItemID(entry.ID, entry.RunID, entry.SubAgentSessionID, fallbackID),
			Kind:     KindTokenUsage,
			Text:     entry.Content,
			Data:     entryPayload(entry),
			Metadata: meta,
		}}
	case "execution_summary":
		return []Item{{
			ID:       executionSummaryItemID(entry.RunID, fallbackID),
			Kind:     KindExecutionSummary,
			Data:     entryPayload(entry),
			Metadata: meta,
		}}
	case "proposed_plan":
		return []Item{{
			ID:       fallbackID,
			Kind:     KindProposedPlan,
			Text:     entry.Content,
			Status:   normalizeItemStatus(entry.Status),
			Data:     entryPayload(entry),
			Metadata: meta,
		}}
	case "todo_updated":
		todoData, _ := parseJSONValue(entry.Content).(map[string]any)
		return []Item{{
			ID:       fallbackID,
			Kind:     KindTodo,
			Status:   StatusSuccess,
			Data:     todoData,
			Metadata: meta,
		}}
	case "system":
		return []Item{{
			ID:       fallbackID,
			Kind:     KindSystem,
			Text:     entry.Content,
			Data:     entryPayload(entry),
			Metadata: meta,
		}}
	case "error":
		return []Item{{
			ID:       fallbackID,
			Kind:     KindError,
			Text:     entry.Content,
			Status:   StatusError,
			Data:     entryPayload(entry),
			Metadata: meta,
		}}
	default:
		return []Item{{
			ID:       fallbackID,
			Kind:     KindActivity,
			Text:     entry.Content,
			Status:   normalizeItemStatus(entry.Status),
			Data:     entryPayload(entry),
			Metadata: meta,
		}}
	}
}

func toolItemFromHistory(entry appsvc.AgentSessionHistoryEntry, meta *ItemMetadata) Item {
	callID := historyToolCallID(entry)
	item := Item{
		ID:           toolItemID(entry.RunID, callID),
		Kind:         KindTool,
		ToolCallID:   callID,
		ToolName:     firstNonEmpty(entry.Name, "unknown_tool"),
		InputText:    entry.Args,
		Input:        parseJSONValue(entry.Args),
		Status:       StatusRunning,
		Illustration: entry.Illustration,
		Metadata:     meta,
	}
	switch strings.ToLower(strings.TrimSpace(entry.Status)) {
	case "error", "blocked", "skipped":
		item.Status = StatusError
		item.ErrorText = firstNonEmpty(entry.Result, entry.Content, "tool failed")
	case "cancelled":
		item.Status = StatusCancelled
		if entry.Result != "" {
			item.Output = entry.Result
		}
	case "success":
		item.Status = StatusSuccess
		item.Output = entry.Result
	default:
		if entry.Result != "" {
			item.Status = StatusSuccess
			item.Output = entry.Result
		}
	}
	return item
}

// Deterministic cross-history/live ID helpers.
func toolItemID(runID, callID string) string {
	if runID = strings.TrimSpace(runID); runID != "" {
		return "tool:" + runID + ":" + callID
	}
	return "tool:" + callID
}

func askItemID(askID string) string {
	if strings.HasPrefix(askID, "ask:") {
		return askID
	}
	return "ask:" + askID
}

func executionSummaryItemID(runID, fallback string) string {
	if runID = strings.TrimSpace(runID); runID != "" {
		return "execution_summary:" + runID
	}
	return fallback
}

func tokenUsageItemID(id, runID, subAgentSessionID, fallback string) string {
	if id = strings.TrimSpace(id); id != "" {
		return id
	}
	if runID = strings.TrimSpace(runID); runID != "" {
		if sub := strings.TrimSpace(subAgentSessionID); sub != "" {
			return "token_usage:" + runID + ":" + sub
		}
		return "token_usage:" + runID
	}
	return fallback
}

func historyEntryID(entry appsvc.AgentSessionHistoryEntry, index int) string {
	if entry.ID != "" {
		return entry.ID
	}
	if !entry.CreatedAt.IsZero() {
		return fmt.Sprintf("history-%s-%d", entry.CreatedAt.Format("20060102150405.000000000"), index)
	}
	return fmt.Sprintf("history-%d", index)
}

func historyToolCallID(entry appsvc.AgentSessionHistoryEntry) string {
	if entry.ID != "" {
		return entry.ID
	}
	return "tool-" + firstNonEmpty(entry.Name, "unknown")
}

func metadataFromHistoryEntry(entry appsvc.AgentSessionHistoryEntry) *ItemMetadata {
	meta := &ItemMetadata{
		CreatedAt:         formatEntryTime(entry),
		HistoryType:       entry.Type,
		DisplayRole:       entry.Role,
		DisplayPhase:      entry.DisplayPhase,
		RunID:             entry.RunID,
		AgentCycle:        entry.AgentCycle,
		AgentKind:         entry.AgentKind,
		AgentName:         entry.AgentName,
		RootAgentName:     entry.RootAgentName,
		SubAgent:          entry.SubAgent,
		SubAgentSessionID: entry.SubAgentSessionID,
		SubAgentType:      entry.SubAgentType,
	}
	if entry.DisplaySegmentID != "" && (entry.Role == "assistant" || entry.Role == "thinking") {
		meta.DisplaySegmentID = entry.DisplaySegmentID
	}
	if len(entry.RunPath) > 0 {
		meta.RunPath = append([]string(nil), entry.RunPath...)
	}
	if len(entry.UserReferences) > 0 {
		meta.UserReferences = append([]appsvc.AgentSessionUserMessageReference(nil), entry.UserReferences...)
	}
	if entry.ToolPresentation != nil {
		if normalized, err := entry.ToolPresentation.Normalize(); err == nil {
			meta.ToolPresentation = &normalized
		}
	}
	if meta.isEmpty() {
		return nil
	}
	return meta
}

func cloneItemMetadata(in *ItemMetadata) *ItemMetadata {
	if in == nil {
		return nil
	}
	copied := *in
	if len(in.RunPath) > 0 {
		copied.RunPath = append([]string(nil), in.RunPath...)
	}
	if len(in.UserReferences) > 0 {
		copied.UserReferences = append([]appsvc.AgentSessionUserMessageReference(nil), in.UserReferences...)
	}
	if len(in.Attachments) > 0 {
		copied.Attachments = append([]agentattachment.Descriptor(nil), in.Attachments...)
	}
	if in.ToolPresentation != nil {
		tp := *in.ToolPresentation
		copied.ToolPresentation = &tp
	}
	return &copied
}

func entryPayload(entry appsvc.AgentSessionHistoryEntry) map[string]any {
	payload := map[string]any{
		"type":       entry.Type,
		"id":         entry.ID,
		"role":       entry.Role,
		"content":    entry.Content,
		"name":       entry.Name,
		"args":       entry.Args,
		"status":     entry.Status,
		"result":     entry.Result,
		"created_at": formatEntryTime(entry),
	}
	if entry.Role == "context_compaction" {
		payload["phase"], payload["runtime_managed"] = entry.Phase, entry.RuntimeManaged
		if entry.TokensBefore > 0 {
			payload["tokens_before"] = entry.TokensBefore
		}
		if entry.TokensAfter > 0 {
			payload["tokens_after"] = entry.TokensAfter
		}
		if entry.ProjectedTokensBefore > 0 {
			payload["projected_tokens_before"] = entry.ProjectedTokensBefore
		}
		if entry.ProjectedTokensAfter > 0 {
			payload["projected_tokens_after"] = entry.ProjectedTokensAfter
		}
		if entry.ReservedCompletionTokens > 0 {
			payload["reserved_completion_tokens"] = entry.ReservedCompletionTokens
		}
		if entry.ReservedToolResultTokens > 0 {
			payload["reserved_tool_result_tokens"] = entry.ReservedToolResultTokens
		}
		if entry.ContextWindowTokens > 0 {
			payload["context_window_tokens"] = entry.ContextWindowTokens
		}
		if entry.Threshold > 0 {
			payload["threshold"] = entry.Threshold
		}
		if entry.TargetRatio > 0 {
			payload["target_ratio"] = entry.TargetRatio
		}
		if entry.CompactionRevision > 0 {
			payload["revision"] = entry.CompactionRevision
		}
		if entry.SourceMessageCount > 0 {
			payload["source_message_count"] = entry.SourceMessageCount
		}
		if entry.MessageCountBefore > 0 {
			payload["message_count_before"] = entry.MessageCountBefore
		}
		if entry.MessageCountAfter > 0 {
			payload["message_count_after"] = entry.MessageCountAfter
		}
		if entry.CompactionReason != "" {
			payload["reason"] = entry.CompactionReason
		}
	}
	if entry.Role == "execution_summary" {
		payload["run_id"] = entry.RunID
		payload["run_started_at"] = entry.RunStartedAt
		payload["run_finished_at"] = entry.RunFinishedAt
		payload["duration_ms"] = entry.DurationMS
		payload["run_status"] = entry.RunStatus
	}
	if entry.Illustration != nil {
		payload["illustration"] = entry.Illustration
	}
	if entry.ToolPresentation != nil {
		if presentation, err := entry.ToolPresentation.Normalize(); err == nil {
			payload["tool_presentation"] = presentation
		}
	}
	addUsagePayload(payload, entry)
	if entry.RunID != "" {
		payload["run_id"] = entry.RunID
	}
	if entry.AgentKind != "" {
		payload["agent_kind"] = entry.AgentKind
	}
	return payload
}

func addUsagePayload(target map[string]any, entry appsvc.AgentSessionHistoryEntry) {
	if entry.PromptTokens > 0 {
		target["prompt_tokens"] = entry.PromptTokens
	}
	if entry.CachedPromptTokens > 0 {
		target["cached_prompt_tokens"] = entry.CachedPromptTokens
	}
	if entry.CacheWritePromptTokens > 0 {
		target["cache_write_prompt_tokens"] = entry.CacheWritePromptTokens
	}
	if entry.UncachedPromptTokens > 0 {
		target["uncached_prompt_tokens"] = entry.UncachedPromptTokens
	}
	if entry.CacheHitRate > 0 {
		target["cache_hit_rate"] = entry.CacheHitRate
	}
	if entry.CompletionTokens > 0 {
		target["completion_tokens"] = entry.CompletionTokens
	}
	if entry.ReasoningTokens > 0 {
		target["reasoning_tokens"] = entry.ReasoningTokens
	}
	if entry.TotalTokens > 0 {
		target["total_tokens"] = entry.TotalTokens
	}
	if entry.ModelCalls > 0 {
		target["model_calls"] = entry.ModelCalls
	}
	if entry.GeneratedBytes > 0 {
		target["generated_bytes"] = entry.GeneratedBytes
	}
	if len(entry.UsageCalls) > 0 {
		target["usage_calls"] = entry.UsageCalls
	}
}

func normalizeItemStatus(raw string) ItemStatus {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "running", "pending", "started", "in_progress":
		return StatusRunning
	case "success", "completed", "done", "answered":
		return StatusSuccess
	case "error", "failed", "blocked", "skipped":
		return StatusError
	case "cancelled", "canceled":
		return StatusCancelled
	default:
		return ""
	}
}

func parseJSONValue(raw string) any {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return map[string]any{}
	}
	var value any
	if err := json.Unmarshal([]byte(raw), &value); err == nil {
		return value
	}
	return raw
}

func structToMap(value any) map[string]any {
	if value == nil {
		return nil
	}
	if m, ok := value.(map[string]any); ok {
		return cloneMap(m)
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil
	}
	return out
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

func formatEntryTime(entry appsvc.AgentSessionHistoryEntry) string {
	if entry.CreatedAt.IsZero() {
		return ""
	}
	return entry.CreatedAt.Format(time.RFC3339)
}
