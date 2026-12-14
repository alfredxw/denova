package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	agentplan "denova/internal/agents/plan"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/session"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

const (
	displaySegmentIDEventKey = "display_segment_id"
	displayPhaseEventKey     = "display_phase"
)

type displayEventAppender interface {
	AppendDisplayEvent(event session.DisplayEvent) error
}

type displayAskRecorder interface {
	RecordDisplayAsk(event session.DisplayEvent) error
}

type displayEventSourceKey struct {
	runID, agentName, runPath, subAgentSessionID string
	cycle                                        int
	subAgent                                     bool
}

type displayTextSegment struct {
	strings.Builder
	id   string
	meta agentEventMetadata
}

type displayPendingTool struct {
	id, name     string
	args         strings.Builder
	meta         agentEventMetadata
	presentation *agenttool.ToolPresentation
}

type displaySealedSegment struct {
	role    string
	segment displayTextSegment
}

type displaySourceRecorder struct {
	sealed                                                           []displaySealedSegment
	thinking, assistant, pendingFinalThinking, pendingFinalAssistant displayTextSegment
}

type displayEventRecorder struct {
	appender                      displayEventAppender
	sources                       map[displayEventSourceKey]*displaySourceRecorder
	sourceOrder                   []displayEventSourceKey
	segmentSeq, cycle             int
	pendingTools                  map[string]*displayPendingTool
	pendingToolOrder              []string
	suppressRootAssistantSegments bool
}

type displayEventRecorderOptions struct {
	SuppressRootAssistantSegments bool
}

func newDisplayEventRecorder(conversation Conversation, options displayEventRecorderOptions) *displayEventRecorder {
	appender, _ := conversation.(displayEventAppender)
	return &displayEventRecorder{
		appender: appender, sources: make(map[displayEventSourceKey]*displaySourceRecorder),
		pendingTools: make(map[string]*displayPendingTool), suppressRootAssistantSegments: options.SuppressRootAssistantSegments,
	}
}

func (r *displayEventRecorder) Record(ev agentrun.Event) {
	if r == nil || r.appender == nil {
		return
	}
	switch ev.Type {
	case "thinking", interactiveContentReclassifiedEvent:
		meta := eventMetadataFromData(ev.Data)
		src := r.source(meta)
		r.promotePendingFinal(src, session.DisplayPhaseProgress)
		sealSegment(&src.sealed, "assistant", &src.assistant)
		content := eventDataString(ev.Data, "content")
		if content == "" {
			return
		}
		if src.thinking.Len() == 0 {
			src.thinking.id = r.nextTextSegmentID(meta, "thinking")
		}
		setEventDataString(ev.Data, displaySegmentIDEventKey, src.thinking.id)
		src.thinking.meta = meta
		src.thinking.WriteString(content)
	case "chunk":
		meta := eventMetadataFromData(ev.Data)
		src := r.source(meta)
		r.promotePendingFinal(src, session.DisplayPhaseProgress)
		if meta.SubAgent {
			sealSegment(&src.sealed, "thinking", &src.thinking)
		}
		content := eventDataString(ev.Data, "content")
		if content == "" {
			return
		}
		if src.assistant.Len() == 0 {
			src.assistant.id = r.nextTextSegmentID(meta, "assistant")
		}
		setEventDataString(ev.Data, displaySegmentIDEventKey, src.assistant.id)
		if !meta.SubAgent {
			setEventDataString(ev.Data, displayPhaseEventKey, session.DisplayPhaseCandidate)
		}
		src.assistant.meta = meta
		src.assistant.WriteString(content)
	case "tool_call":
		meta := eventMetadataFromData(ev.Data)
		src := r.source(meta)
		r.promotePendingFinal(src, session.DisplayPhaseProgress)
		sealSegment(&src.sealed, "thinking", &src.thinking)
		sealSegment(&src.sealed, "assistant", &src.assistant)
		id, name, args := eventDataString(ev.Data, "id"), eventDataString(ev.Data, "name"), eventDataString(ev.Data, "args")
		if agentplan.IsToolName(name) {
			if handled, _ := agentplan.EmitToolCall(name, args, meta.planMetadata(), planEventEmitter(r.Record)); handled {
				return
			}
		}
		pending := &displayPendingTool{id: id, name: firstNonEmpty(name, "unknown_tool"), meta: meta, presentation: eventDataToolPresentation(ev.Data)}
		pending.args.WriteString(args)
		if id != "" {
			if _, exists := r.pendingTools[id]; !exists {
				r.pendingToolOrder = append(r.pendingToolOrder, id)
			}
			r.pendingTools[id] = pending
		}
	case "tool_args_delta":
		id, name, delta := eventDataString(ev.Data, "id"), eventDataString(ev.Data, "name"), eventDataString(ev.Data, "delta")
		if !agentplan.IsToolName(name) && delta != "" && id != "" {
			if pending := r.pendingTools[id]; pending != nil {
				pending.args.WriteString(delta)
			}
		}
	case "tool_result":
		meta := eventMetadataFromData(ev.Data)
		src := r.source(meta)
		r.promotePendingFinal(src, session.DisplayPhaseProgress)
		r.flushSourceSegments(src, phaseForSource(meta.SubAgent, session.DisplayPhaseProgress))
		id, name, result, status := eventDataString(ev.Data, "id"), eventDataString(ev.Data, "name"), eventDataString(ev.Data, "content"), firstNonEmpty(eventDataString(ev.Data, "status"), "success")
		if agentplan.IsToolName(name) {
			return
		}
		var args string
		pres := eventDataToolPresentation(ev.Data)
		if id != "" {
			if pending := r.pendingTools[id]; pending != nil {
				args, name = pending.args.String(), firstNonEmpty(name, pending.name)
				if pres == nil {
					pres = pending.presentation
				}
				delete(r.pendingTools, id)
			}
		}
		name = firstNonEmpty(name, "unknown_tool")
		evOut := baseDisplayEvent(meta, id, "tool_call")
		evOut.Content, evOut.Name, evOut.Args, evOut.Status, evOut.Result, evOut.ToolPresentation, evOut.Illustration =
			name, name, args, status, result, pres, eventDataChapterIllustration(ev.Data, "illustration")
		if err := r.appender.AppendDisplayEvent(evOut); err != nil {
			slog.ErrorContext(context.Background(), fmt.Sprintf("[agent-run] persist display tool_result failed name=%s id=%s err=%v", name, id, err))
		}
	case "ask_pending", "ask_resolved":
		meta := eventMetadataFromData(ev.Data)
		src := r.source(meta)
		r.promotePendingFinal(src, session.DisplayPhaseProgress)
		r.flushSourceSegments(src, phaseForSource(meta.SubAgent, session.DisplayPhaseProgress))
		ask := eventDataAskInteraction(ev.Data)
		if ask == nil {
			slog.ErrorContext(context.Background(), fmt.Sprintf("[agent-run] ignore invalid display Ask event type=%s", ev.Type))
			return
		}
		if recorder, ok := r.appender.(displayAskRecorder); ok {
			evOut := baseDisplayEvent(meta, ask.ID, "ask")
			evOut.Status, evOut.Ask, evOut.CreatedAt = ask.Status, ask, ask.CreatedAt
			if err := recorder.RecordDisplayAsk(evOut); err != nil {
				slog.ErrorContext(context.Background(), fmt.Sprintf("[agent-run] persist display Ask failed id=%s status=%s err=%v", ask.ID, ask.Status, err))
			}
		}
	case "subagent_settled":
		r.flushSourceSegments(r.sources[r.sourceKey(eventMetadataFromData(ev.Data))], "")
	case "context_compaction":
		status := eventDataString(ev.Data, "status")
		if status != "completed" && status != "failed" {
			return
		}
		r.flushAllSources(true, session.DisplayPhaseProgress)
		displayStatus := "success"
		if status != "completed" {
			displayStatus = "error"
		}
		meta := eventMetadataFromData(ev.Data)
		tokensBefore := firstNonZeroInt(eventDataInt(ev.Data, "tokens_before"), eventDataInt(ev.Data, "observed_prompt_tokens"), eventDataInt(ev.Data, "estimated_tokens_before"))
		tokensAfter := firstNonZeroInt(eventDataInt(ev.Data, "tokens_after"), eventDataInt(ev.Data, "estimated_tokens_after"))
		if err := r.appender.AppendDisplayEvent(session.DisplayEvent{
			ID: eventDataString(ev.Data, "id"), Role: "context_compaction", Status: displayStatus, Phase: eventDataString(ev.Data, "phase"),
			RuntimeManaged: eventDataBool(ev.Data, "runtime_managed"), Content: eventDataString(ev.Data, "summary"),
			RunID: meta.RunID, AgentKind: meta.AgentKind, AgentCycle: meta.AgentCycle, TokensBefore: tokensBefore, TokensAfter: tokensAfter,
			ProjectedTokensBefore: eventDataInt(ev.Data, "projected_tokens_before"), ProjectedTokensAfter: eventDataInt(ev.Data, "projected_tokens_after"),
			ReservedCompletionTokens: eventDataInt(ev.Data, "reserved_completion_tokens"), ReservedToolResultTokens: eventDataInt(ev.Data, "reserved_tool_result_tokens"),
			ContextWindowTokens: eventDataInt(ev.Data, "context_window_tokens"), Threshold: eventDataFloat(ev.Data, "threshold"),
			TargetRatio: eventDataFloat(ev.Data, "target_ratio"), CompactionRevision: eventDataInt(ev.Data, "revision"),
			SourceMessageCount: eventDataInt(ev.Data, "source_message_count"), MessageCountBefore: eventDataInt(ev.Data, "message_count_before"),
			MessageCountAfter: eventDataInt(ev.Data, "message_count_after"), CompactionReason: eventDataString(ev.Data, "reason"),
		}); err != nil {
			slog.ErrorContext(context.Background(), "Persist compaction display failed", "error", err)
		}
	case "token_usage":
		r.flushAllSources(false, session.DisplayPhaseProgress)
		stats := runTokenUsage{
			RunID: eventDataString(ev.Data, "run_id"), AgentKind: eventDataString(ev.Data, "agent_kind"),
			PromptTokens: eventDataInt(ev.Data, "prompt_tokens"), CachedPromptTokens: eventDataInt(ev.Data, "cached_prompt_tokens"),
			CacheWritePromptTokens: eventDataInt(ev.Data, "cache_write_prompt_tokens"), UncachedPromptTokens: eventDataInt(ev.Data, "uncached_prompt_tokens"),
			CacheHitRate: eventDataFloat(ev.Data, "cache_hit_rate"), CompletionTokens: eventDataInt(ev.Data, "completion_tokens"),
			ReasoningTokens: eventDataInt(ev.Data, "reasoning_tokens"), TotalTokens: eventDataInt(ev.Data, "total_tokens"),
			ModelCalls: eventDataInt(ev.Data, "model_calls"), GeneratedBytes: eventDataInt(ev.Data, "generated_bytes"),
			Calls: eventDataUsageCalls(ev.Data, "usage_calls"),
		}
		if err := r.appender.AppendDisplayEvent(session.DisplayEvent{
			ID: stats.RunID, Role: "token_usage", Content: tokenUsageContent(stats), Name: "token_usage", CreatedAt: eventDataTime(ev.Data, "created_at"),
			RunID: stats.RunID, AgentKind: stats.AgentKind, PromptTokens: stats.PromptTokens, CachedPromptTokens: stats.CachedPromptTokens,
			CacheWritePromptTokens: stats.CacheWritePromptTokens, UncachedPromptTokens: stats.UncachedPromptTokens, CacheHitRate: stats.CacheHitRate,
			CompletionTokens: stats.CompletionTokens, ReasoningTokens: stats.ReasoningTokens, TotalTokens: stats.TotalTokens,
			ModelCalls: stats.ModelCalls, GeneratedBytes: stats.GeneratedBytes, UsageCalls: append([]session.TokenUsageCall(nil), stats.Calls...),
		}); err != nil {
			slog.ErrorContext(context.Background(), fmt.Sprintf("[agent-run] persist token_usage failed run_id=%s err=%v", stats.RunID, err))
		}
	case "execution_summary":
		r.flushAllSources(false, session.DisplayPhaseProgress)
		meta := eventMetadataFromData(ev.Data)
		if err := r.appender.AppendDisplayEvent(session.DisplayEvent{
			ID: eventDataString(ev.Data, "run_id"), Role: "execution_summary", RunID: meta.RunID, AgentKind: meta.AgentKind,
			RunStartedAt: eventDataString(ev.Data, "run_started_at"), RunFinishedAt: eventDataString(ev.Data, "run_finished_at"),
			DurationMS: eventDataInt64(ev.Data, "duration_ms"), RunStatus: eventDataString(ev.Data, "status"),
		}); err != nil {
			slog.ErrorContext(context.Background(), fmt.Sprintf("[agent-run] persist execution summary failed run_id=%s err=%v", meta.RunID, err))
		}
	case "proposed_plan":
		meta := eventMetadataFromData(ev.Data)
		src := r.source(meta)
		r.promotePendingFinal(src, session.DisplayPhaseProgress)
		r.flushSealedSegments(src, session.DisplayPhaseProgress)
		r.flushThinking(src)
		content := eventDataString(ev.Data, "content")
		if strings.TrimSpace(content) == "" {
			return
		}
		evOut := baseDisplayEvent(meta, eventDataString(ev.Data, "id"), ev.Type)
		evOut.Content, evOut.Status = content, eventDataString(ev.Data, "status")
		if err := r.appender.AppendDisplayEvent(evOut); err != nil {
			slog.ErrorContext(context.Background(), fmt.Sprintf("[agent-run] persist display plan event failed role=%s bytes=%d err=%v", ev.Type, len(content), err))
		}
	case "error", "aborted", "suspended":
		r.flushAllSources(true, session.DisplayPhasePartial)
		status := "error"
		if ev.Type == "aborted" && ev.DataString("reason") == agentrun.AbortReasonUserRequested {
			status = "cancelled"
		}
		r.flushPendingTools(status)
	case "done":
		r.clearRootSources(false)
		r.flushAllSources(false, session.DisplayPhaseProgress)
		r.flushPendingTools("success")
	}
}

func (r *displayEventRecorder) completeModelStep(meta agentEventMetadata, hasTools bool) {
	if r == nil || r.appender == nil {
		return
	}
	src := r.sources[r.sourceKey(meta)]
	if src == nil {
		return
	}
	if meta.SubAgent {
		r.flushSourceSegments(src, "")
		return
	}
	if meta.AgentKind == agentrun.AgentKindInteractiveStory {
		r.promotePendingFinal(src, session.DisplayPhaseProgress)
		r.flushSealedSegments(src, "")
		r.flushThinking(src)
		src.assistant = displayTextSegment{}
		return
	}
	if hasTools {
		r.promotePendingFinal(src, session.DisplayPhaseProgress)
		r.flushSourceSegments(src, session.DisplayPhaseProgress)
		return
	}
	if len(src.sealed) == 0 && src.thinking.Len() == 0 && src.assistant.Len() == 0 {
		return
	}
	r.promotePendingFinal(src, session.DisplayPhaseProgress)
	r.flushSealedSegments(src, session.DisplayPhaseProgress)
	src.pendingFinalThinking, src.thinking = src.thinking, displayTextSegment{}
	src.pendingFinalAssistant, src.assistant = src.assistant, displayTextSegment{}
}

func (r *displayEventRecorder) discardPreview(meta agentEventMetadata, discardIDs []string, discardProse bool) {
	if r == nil {
		return
	}
	for _, id := range discardIDs {
		delete(r.pendingTools, id)
	}
	if discardProse {
		if src := r.sources[r.sourceKey(meta)]; src != nil {
			src.sealed, src.thinking, src.assistant = nil, displayTextSegment{}, displayTextSegment{}
		}
	}
}

func (r *displayEventRecorder) finalizeCycle(status agentschema.ResultStatus) {
	if r == nil || r.appender == nil {
		return
	}
	if status == agentschema.ResultCompleted {
		r.clearRootSources(true)
		for _, key := range r.sourceOrder {
			if key.subAgent {
				r.flushSourceSegments(r.sources[key], "")
			}
		}
		return
	}
	r.flushAllSources(true, session.DisplayPhasePartial)
}

func (r *displayEventRecorder) source(meta agentEventMetadata) *displaySourceRecorder {
	key := r.sourceKey(meta)
	if src := r.sources[key]; src != nil {
		return src
	}
	src := &displaySourceRecorder{}
	r.sources[key] = src
	r.sourceOrder = append(r.sourceOrder, key)
	return src
}

func (r *displayEventRecorder) sourceKey(meta agentEventMetadata) displayEventSourceKey {
	cycle := meta.AgentCycle
	if cycle == 0 && r != nil && r.cycle > 0 {
		cycle = r.cycle
	}
	return displayEventSourceKey{runID: meta.RunID, cycle: cycle, agentName: meta.AgentName, runPath: strings.Join(meta.RunPath, "\x00"), subAgent: meta.SubAgent, subAgentSessionID: meta.SubAgentSessionID}
}

func phaseForSource(subAgent bool, phase string) string {
	if subAgent {
		return ""
	}
	return phase
}

func sealSegment(sealed *[]displaySealedSegment, role string, seg *displayTextSegment) {
	if seg.Len() == 0 {
		return
	}
	*sealed = append(*sealed, displaySealedSegment{role: role, segment: *seg})
	*seg = displayTextSegment{}
}

func (r *displayEventRecorder) flushSealedSegments(src *displaySourceRecorder, assistantPhase string) {
	if r == nil || src == nil || len(src.sealed) == 0 {
		return
	}
	sealed := src.sealed
	src.sealed = nil
	for _, item := range sealed {
		if item.role == "thinking" {
			r.persistTextSegment(item.segment, "thinking", "")
		} else {
			r.persistTextSegment(item.segment, "assistant", assistantPhase)
		}
	}
}

func (r *displayEventRecorder) flushThinking(src *displaySourceRecorder) {
	if r == nil || src == nil || src.thinking.Len() == 0 {
		return
	}
	seg := src.thinking
	src.thinking = displayTextSegment{}
	r.persistTextSegment(seg, "thinking", "")
}

func (r *displayEventRecorder) flushSourceSegments(src *displaySourceRecorder, assistantPhase string) {
	if r == nil || src == nil {
		return
	}
	r.flushSealedSegments(src, assistantPhase)
	r.flushThinking(src)
	if src.assistant.Len() > 0 {
		seg := src.assistant
		src.assistant = displayTextSegment{}
		r.persistTextSegment(seg, "assistant", assistantPhase)
	}
}

func (r *displayEventRecorder) promotePendingFinal(src *displaySourceRecorder, assistantPhase string) {
	if r == nil || src == nil {
		return
	}
	if src.pendingFinalThinking.Len() > 0 {
		seg := src.pendingFinalThinking
		src.pendingFinalThinking = displayTextSegment{}
		r.persistTextSegment(seg, "thinking", "")
	}
	if src.pendingFinalAssistant.Len() > 0 {
		seg := src.pendingFinalAssistant
		src.pendingFinalAssistant = displayTextSegment{}
		r.persistTextSegment(seg, "assistant", assistantPhase)
	}
}

func (r *displayEventRecorder) clearRootSources(includeActive bool) {
	for _, key := range r.sourceOrder {
		if key.subAgent {
			continue
		}
		if src := r.sources[key]; src != nil {
			src.pendingFinalThinking, src.pendingFinalAssistant = displayTextSegment{}, displayTextSegment{}
			if includeActive {
				src.sealed, src.thinking, src.assistant = nil, displayTextSegment{}, displayTextSegment{}
			}
		}
	}
}

func (r *displayEventRecorder) flushAllSources(promoteFinal bool, rootPhase string) {
	for _, key := range r.sourceOrder {
		src := r.sources[key]
		phase := phaseForSource(key.subAgent, rootPhase)
		if promoteFinal {
			r.promotePendingFinal(src, phase)
		}
		r.flushSourceSegments(src, phase)
	}
}

func (r *displayEventRecorder) flushPendingTools(status string) {
	if r == nil || r.appender == nil || len(r.pendingTools) == 0 {
		return
	}
	for _, id := range r.pendingToolOrder {
		pending := r.pendingTools[id]
		if pending == nil {
			continue
		}
		delete(r.pendingTools, id)
		evOut := baseDisplayEvent(pending.meta, pending.id, "tool_call")
		evOut.Content, evOut.Name, evOut.Args, evOut.Status, evOut.ToolPresentation = pending.name, pending.name, pending.args.String(), status, pending.presentation
		if err := r.appender.AppendDisplayEvent(evOut); err != nil {
			slog.ErrorContext(context.Background(), fmt.Sprintf("[agent-run] persist display tool terminal status failed name=%s id=%s status=%s err=%v", pending.name, pending.id, status, err))
		}
	}
	r.pendingTools, r.pendingToolOrder = make(map[string]*displayPendingTool), nil
}

func (r *displayEventRecorder) persistTextSegment(seg displayTextSegment, role, phase string) {
	if r == nil || r.appender == nil || seg.Len() == 0 {
		return
	}
	content := seg.String()
	if strings.TrimSpace(content) == "" || (role == "assistant" && r.suppressRootAssistantSegments && !seg.meta.SubAgent) {
		return
	}
	evOut := baseDisplayEvent(seg.meta, seg.id, role)
	evOut.Content = content
	if role == "assistant" && !seg.meta.SubAgent {
		evOut.DisplayPhase = phase
	}
	if err := r.appender.AppendDisplayEvent(evOut); err != nil {
		slog.ErrorContext(context.Background(), fmt.Sprintf("[agent-run] persist display %s failed bytes=%d err=%v", role, len(content), err))
	}
}

func baseDisplayEvent(meta agentEventMetadata, id, role string) session.DisplayEvent {
	return session.DisplayEvent{
		ID: id, Role: role, RunID: meta.RunID, AgentCycle: meta.AgentCycle, AgentKind: meta.AgentKind,
		AgentName: meta.AgentName, RootAgentName: meta.RootAgentName, RunPath: append([]string(nil), meta.RunPath...),
		SubAgent: meta.SubAgent, SubAgentSessionID: meta.SubAgentSessionID, SubAgentType: meta.SubAgentType,
	}
}

func (r *displayEventRecorder) nextTextSegmentID(meta agentEventMetadata, role string) string {
	r.segmentSeq++
	runID := firstNonEmpty(sanitizeSubAgentSessionPart(meta.RunID), "run")
	if meta.ResponseOrdinal > 0 {
		return fmt.Sprintf("%s-cycle-%03d-response-%03d-display-%03d-%s", runID, r.cycle, meta.ResponseOrdinal, r.segmentSeq, role)
	}
	return fmt.Sprintf("%s-cycle-%03d-display-%03d-%s", runID, r.cycle, r.segmentSeq, role)
}

func firstNonZeroInt(values ...int) int {
	for _, v := range values {
		if v != 0 {
			return v
		}
	}
	return 0
}

func setEventDataString(data any, key, value string) {
	if key == "" || value == "" {
		return
	}
	switch m := data.(type) {
	case map[string]string:
		m[key] = value
	case map[string]any:
		m[key] = value
	}
}

func eventDataString(data any, key string) string {
	switch m := data.(type) {
	case map[string]string:
		return m[key]
	case map[string]any:
		if v, ok := m[key]; ok {
			return fmt.Sprint(v)
		}
	}
	return ""
}

func eventDataTime(data any, key string) time.Time {
	if parsed, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(eventDataString(data, key))); err == nil {
		return parsed.UTC()
	}
	return time.Time{}
}

func eventDataInt(data any, key string) int     { return int(eventDataFloat(data, key)) }
func eventDataInt64(data any, key string) int64 { return int64(eventDataFloat(data, key)) }

func eventDataFloat(data any, key string) float64 {
	var raw any
	switch m := data.(type) {
	case map[string]float64:
		return m[key]
	case map[string]int:
		return float64(m[key])
	case map[string]int64:
		return float64(m[key])
	case map[string]any:
		raw = m[key]
	default:
		return 0
	}
	switch v := raw.(type) {
	case float64:
		return v
	case float32:
		return float64(v)
	case int:
		return float64(v)
	case int64:
		return float64(v)
	default:
		return 0
	}
}

func eventDataBool(data any, key string) bool {
	switch m := data.(type) {
	case map[string]bool:
		return m[key]
	case map[string]string:
		return strings.EqualFold(m[key], "true")
	case map[string]any:
		switch v := m[key].(type) {
		case bool:
			return v
		case string:
			return strings.EqualFold(v, "true")
		}
	}
	return false
}

func eventDataField(data any, key string) any {
	if m, ok := data.(map[string]any); ok {
		return m[key]
	}
	return nil
}

func decodeEventJSON[T any](value any) (T, bool) {
	var out T
	if value == nil {
		return out, false
	}
	if direct, ok := value.(T); ok {
		return direct, true
	}
	if raw, err := json.Marshal(value); err == nil && json.Unmarshal(raw, &out) == nil {
		return out, true
	}
	return out, false
}

func eventDataUsageCalls(data any, key string) []session.TokenUsageCall {
	calls, _ := decodeEventJSON[[]session.TokenUsageCall](eventDataField(data, key))
	return calls
}

func eventDataChapterIllustration(data any, key string) *session.ChapterIllustration {
	if res, ok := decodeEventJSON[session.ChapterIllustration](eventDataField(data, key)); ok && strings.TrimSpace(res.Schema) != "" && strings.TrimSpace(res.ImagePath) != "" {
		return &res
	}
	return nil
}

func eventDataAskInteraction(data any) *session.AskInteraction {
	ask, ok := decodeEventJSON[session.AskInteraction](data)
	if !ok {
		return nil
	}
	ask.ID, ask.ToolCallID, ask.AgentKind, ask.Status = strings.TrimSpace(ask.ID), strings.TrimSpace(ask.ToolCallID), strings.TrimSpace(ask.AgentKind), strings.TrimSpace(ask.Status)
	if ask.ID == "" || ask.ToolCallID == "" || ask.AgentKind == "" || (ask.Status != session.AskPending && ask.Status != session.AskAnswered && ask.Status != session.AskCancelled) {
		return nil
	}
	return &ask
}

func eventDataToolPresentation(data any) *agenttool.ToolPresentation {
	if pres, ok := decodeEventJSON[agenttool.ToolPresentation](eventDataField(data, "tool_presentation")); ok {
		if norm, err := pres.Normalize(); err == nil {
			return &norm
		}
	}
	return nil
}

func parseWriteLoreItemsToolResult(toolName, content string) ([]string, []string) {
	if toolName != "write_lore_items" {
		return nil, nil
	}
	var structured struct {
		ItemIDs    []string `json:"item_ids"`
		DeletedIDs []string `json:"deleted_ids"`
	}
	if json.Unmarshal([]byte(content), &structured) == nil && (structured.ItemIDs != nil || structured.DeletedIDs != nil) {
		return structured.ItemIDs, structured.DeletedIDs
	}
	var itemIDs, deletedIDs []string
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if raw, ok := strings.CutPrefix(line, "item_ids:"); ok {
			_ = json.Unmarshal([]byte(strings.TrimSpace(raw)), &itemIDs)
		} else if raw, ok := strings.CutPrefix(line, "deleted_ids:"); ok {
			_ = json.Unmarshal([]byte(strings.TrimSpace(raw)), &deletedIDs)
		}
	}
	return itemIDs, deletedIDs
}
