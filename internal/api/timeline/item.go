package timeline

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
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

// ItemMetadata is the canonical metadata envelope for a timeline item.
type ItemMetadata struct {
	CreatedAt          string                                    `json:"created_at,omitempty"`
	DisplayRole        string                                    `json:"display_role,omitempty"`
	DisplayPhase       string                                    `json:"display_phase,omitempty"`
	HistoryType        string                                    `json:"history_type,omitempty"`
	RunID              string                                    `json:"run_id,omitempty"`
	AgentCycle         int                                       `json:"agent_cycle,omitempty"`
	DisplaySegmentID   string                                    `json:"display_segment_id,omitempty"`
	CanonicalMessageID string                                    `json:"canonical_message_id,omitempty"`
	AgentKind          string                                    `json:"agent_kind,omitempty"`
	AgentName          string                                    `json:"agent_name,omitempty"`
	RootAgentName      string                                    `json:"root_agent_name,omitempty"`
	RunPath            []string                                  `json:"run_path,omitempty"`
	SubAgent           bool                                      `json:"subagent,omitempty"`
	SubAgentSessionID  string                                    `json:"subagent_session_id,omitempty"`
	SubAgentType       string                                    `json:"subagent_type,omitempty"`
	ProviderCallID     string                                    `json:"provider_call_id,omitempty"`
	ParentCallID       string                                    `json:"parent_call_id,omitempty"`
	TurnID             string                                    `json:"turn_id,omitempty"`
	NavigationTurnID   string                                    `json:"navigation_turn_id,omitempty"`
	TurnVersions       any                                       `json:"turn_versions,omitempty"`
	TurnVersionIndex   *int                                      `json:"turn_version_index,omitempty"`
	UserReferences     []appsvc.AgentSessionUserMessageReference `json:"user_references,omitempty"`
	ToolPresentation   *agenttool.ToolPresentation               `json:"tool_presentation,omitempty"`
	Attachments        []agentattachment.Descriptor              `json:"attachments,omitempty"`
}

func (m *ItemMetadata) isEmpty() bool {
	if m == nil {
		return true
	}
	raw, err := json.Marshal(m)
	return err == nil && string(raw) == "{}"
}

// Item is the single strongly-typed timeline unit shared by history pagination and live SSE streaming.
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

func ItemsFromHistory(entries []appsvc.AgentSessionHistoryEntry) []Item {
	return ItemsFromHistoryAtOffset(entries, 0)
}

func ItemsFromHistoryAtOffset(entries []appsvc.AgentSessionHistoryEntry, offset int) []Item {
	result := make([]Item, 0, len(entries))
	for i, entry := range entries {
		result = append(result, itemsFromHistoryEntry(entry, offset+i)...)
	}
	return result
}

func itemsFromHistoryEntry(entry appsvc.AgentSessionHistoryEntry, index int) []Item {
	if entry.Status == "discarded" {
		return nil
	}
	id, meta := historyEntryID(entry, index), metadataFromHistoryEntry(entry)
	if entry.Type == "clear" {
		return []Item{{ID: id, Kind: KindClear, Data: map[string]any{"created_at": formatEntryTime(entry)}, Metadata: meta}}
	}
	if entry.Content == "" && entry.ReasoningContent == "" && len(entry.Attachments) == 0 &&
		entry.Role != "tool_call" && entry.Role != "ask" && entry.Role != "context_compaction" && entry.Role != "execution_summary" {
		return nil
	}
	payloadItem := func(itemID string, kind ItemKind, status ItemStatus, text string) []Item {
		return []Item{{ID: itemID, Kind: kind, Text: text, Status: status, Data: entryPayload(entry), Metadata: meta}}
	}
	switch entry.Role {
	case "user":
		if len(entry.Attachments) > 0 {
			if meta == nil {
				meta = &ItemMetadata{}
			}
			meta.Attachments = agentattachment.Descriptors(entry.Attachments)
		}
		return []Item{{ID: id, Kind: KindUser, Text: entry.Content, Metadata: meta}}
	case "assistant":
		items, baseID := make([]Item, 0, 2), firstNonEmpty(entry.DisplaySegmentID, id)
		if entry.ReasoningContent != "" {
			rid := baseID
			if entry.Content != "" {
				rid += ":reasoning"
			}
			items = append(items, Item{ID: rid, Kind: KindReasoning, Text: entry.ReasoningContent, Metadata: cloneItemMetadata(meta)})
		}
		if entry.Content != "" {
			am := cloneItemMetadata(meta)
			if entry.Canonical {
				if am == nil {
					am = &ItemMetadata{}
				}
				am.CanonicalMessageID = id
			}
			items = append(items, Item{ID: baseID, Kind: KindAssistant, Text: entry.Content, Metadata: am})
		}
		return items
	case "thinking":
		return []Item{{ID: firstNonEmpty(entry.DisplaySegmentID, id), Kind: KindReasoning, Text: entry.Content, Metadata: meta}}
	case "tool_call":
		return []Item{toolItemFromHistory(entry, meta)}
	case "tool_result":
		return []Item{{
			ID: id, Kind: KindToolResult, ToolName: entry.Name, Text: entry.Content,
			Output: firstNonEmpty(entry.Result, entry.Content), Status: normalizeItemStatus(entry.Status),
			Illustration: entry.Illustration, Data: entryPayload(entry), Metadata: meta,
		}}
	case "ask":
		if entry.Ask == nil {
			return nil
		}
		return []Item{{
			ID: askItemID(firstNonEmpty(entry.Ask.ID, id)), Kind: KindAsk,
			Status: normalizeItemStatus(entry.Ask.Status), Streaming: strings.EqualFold(strings.TrimSpace(entry.Ask.Status), "pending"),
			Data: toMap(entry.Ask), Metadata: meta,
		}}
	case "interactive_image":
		return []Item{{ID: id, Kind: KindInteractiveImage, ToolName: firstNonEmpty(entry.Name, "generate_interactive_image"), Text: entry.Content, Status: normalizeItemStatus(entry.Status), Data: entryPayload(entry), Metadata: meta}}
	case "context_compaction":
		status := normalizeItemStatus(entry.Status)
		if status == "" {
			status = StatusSuccess
		}
		return payloadItem(id, KindContextCompaction, status, entry.Content)
	case "token_usage":
		return payloadItem(tokenUsageItemID(entry.ID, entry.RunID, entry.SubAgentSessionID, id), KindTokenUsage, "", entry.Content)
	case "execution_summary":
		return payloadItem(executionSummaryItemID(entry.RunID, id), KindExecutionSummary, "", "")
	case "todo_updated":
		todoData, _ := parseJSONValue(entry.Content).(map[string]any)
		return []Item{{ID: id, Kind: KindTodo, Status: StatusSuccess, Data: todoData, Metadata: meta}}
	case "rule_roll":
		return payloadItem(id, KindRuleRoll, "", entry.Content)
	case "proposed_plan":
		return payloadItem(id, KindProposedPlan, normalizeItemStatus(entry.Status), entry.Content)
	case "system":
		return payloadItem(id, KindSystem, "", entry.Content)
	case "error":
		return payloadItem(id, KindError, StatusError, entry.Content)
	default:
		return payloadItem(id, KindActivity, normalizeItemStatus(entry.Status), entry.Content)
	}
}

func toolItemFromHistory(entry appsvc.AgentSessionHistoryEntry, meta *ItemMetadata) Item {
	callID := firstNonEmpty(entry.ID, "tool-"+firstNonEmpty(entry.Name, "unknown"))
	item := Item{
		ID: toolItemID(entry.RunID, callID), Kind: KindTool, ToolCallID: callID,
		ToolName: firstNonEmpty(entry.Name, "unknown_tool"), InputText: entry.Args,
		Input: parseJSONValue(entry.Args), Status: StatusRunning, Illustration: entry.Illustration, Metadata: meta,
	}
	switch strings.ToLower(strings.TrimSpace(entry.Status)) {
	case "error", "blocked", "skipped":
		item.Status, item.ErrorText = StatusError, firstNonEmpty(entry.Result, entry.Content, "tool failed")
	case "cancelled":
		item.Status = StatusCancelled
		if entry.Result != "" {
			item.Output = entry.Result
		}
	case "success":
		item.Status, item.Output = StatusSuccess, entry.Result
	default:
		if entry.Result != "" {
			item.Status, item.Output = StatusSuccess, entry.Result
		}
	}
	return item
}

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

func tokenUsageItemID(id, runID, subID, fallback string) string {
	if id = strings.TrimSpace(id); id != "" {
		return id
	}
	if runID = strings.TrimSpace(runID); runID != "" {
		if subID = strings.TrimSpace(subID); subID != "" {
			return "token_usage:" + runID + ":" + subID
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

func metadataFromHistoryEntry(entry appsvc.AgentSessionHistoryEntry) *ItemMetadata {
	meta := &ItemMetadata{
		CreatedAt: formatEntryTime(entry), HistoryType: entry.Type, DisplayRole: entry.Role, DisplayPhase: entry.DisplayPhase,
		RunID: entry.RunID, AgentCycle: entry.AgentCycle, AgentKind: entry.AgentKind, AgentName: entry.AgentName,
		RootAgentName: entry.RootAgentName, SubAgent: entry.SubAgent, SubAgentSessionID: entry.SubAgentSessionID, SubAgentType: entry.SubAgentType,
		RunPath: slices.Clone(entry.RunPath), UserReferences: slices.Clone(entry.UserReferences),
	}
	if entry.DisplaySegmentID != "" && (entry.Role == "assistant" || entry.Role == "thinking") {
		meta.DisplaySegmentID = entry.DisplaySegmentID
	}
	if entry.ToolPresentation != nil {
		if n, err := entry.ToolPresentation.Normalize(); err == nil {
			meta.ToolPresentation = &n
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
	copied.RunPath, copied.UserReferences, copied.Attachments = slices.Clone(in.RunPath), slices.Clone(in.UserReferences), slices.Clone(in.Attachments)
	if in.ToolPresentation != nil {
		copied.ToolPresentation = new(*in.ToolPresentation)
	}
	if in.TurnVersionIndex != nil {
		copied.TurnVersionIndex = new(*in.TurnVersionIndex)
	}
	return &copied
}

func entryPayload(e appsvc.AgentSessionHistoryEntry) map[string]any {
	p := map[string]any{
		"type": e.Type, "id": e.ID, "role": e.Role, "content": e.Content,
		"name": e.Name, "args": e.Args, "status": e.Status, "result": e.Result, "created_at": formatEntryTime(e),
	}
	putInts := func(vals map[string]int) {
		for k, v := range vals {
			if v > 0 {
				p[k] = v
			}
		}
	}
	putPos := func(k string, v float64) {
		if v > 0 {
			p[k] = v
		}
	}
	putStr := func(k, v string) {
		if v != "" {
			p[k] = v
		}
	}
	if e.Role == "context_compaction" {
		p["phase"], p["runtime_managed"] = e.Phase, e.RuntimeManaged
		putInts(map[string]int{
			"tokens_before": e.TokensBefore, "tokens_after": e.TokensAfter,
			"projected_tokens_before": e.ProjectedTokensBefore, "projected_tokens_after": e.ProjectedTokensAfter,
			"reserved_completion_tokens": e.ReservedCompletionTokens, "reserved_tool_result_tokens": e.ReservedToolResultTokens,
			"context_window_tokens": e.ContextWindowTokens, "revision": e.CompactionRevision,
			"source_message_count": e.SourceMessageCount, "message_count_before": e.MessageCountBefore, "message_count_after": e.MessageCountAfter,
		})
		putPos("threshold", e.Threshold)
		putPos("target_ratio", e.TargetRatio)
		putStr("reason", e.CompactionReason)
	}
	if e.Role == "execution_summary" {
		p["run_id"], p["run_started_at"], p["run_finished_at"], p["duration_ms"], p["run_status"] = e.RunID, e.RunStartedAt, e.RunFinishedAt, e.DurationMS, e.RunStatus
	}
	if e.Illustration != nil {
		p["illustration"] = e.Illustration
	}
	if e.ToolPresentation != nil {
		if norm, err := e.ToolPresentation.Normalize(); err == nil {
			p["tool_presentation"] = norm
		}
	}
	putInts(map[string]int{
		"prompt_tokens": e.PromptTokens, "cached_prompt_tokens": e.CachedPromptTokens,
		"cache_write_prompt_tokens": e.CacheWritePromptTokens, "uncached_prompt_tokens": e.UncachedPromptTokens,
		"completion_tokens": e.CompletionTokens, "reasoning_tokens": e.ReasoningTokens,
		"total_tokens": e.TotalTokens, "model_calls": e.ModelCalls, "generated_bytes": e.GeneratedBytes,
	})
	putPos("cache_hit_rate", e.CacheHitRate)
	if len(e.UsageCalls) > 0 {
		p["usage_calls"] = e.UsageCalls
	}
	putStr("run_id", e.RunID)
	putStr("agent_kind", e.AgentKind)
	return p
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
	if raw = strings.TrimSpace(raw); raw == "" {
		return map[string]any{}
	}
	var value any
	if json.Unmarshal([]byte(raw), &value) == nil {
		return value
	}
	return raw
}

func toMap(value any) map[string]any {
	if value == nil {
		return map[string]any{}
	}
	if m, ok := value.(map[string]any); ok {
		return maps.Clone(m)
	}
	raw, err := json.Marshal(value)
	var out map[string]any
	if err != nil || json.Unmarshal(raw, &out) != nil || out == nil {
		return map[string]any{}
	}
	return out
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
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
