package timeline

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	agentrun "denova/internal/agents/run"
	appsvc "denova/internal/app"
)

// SSE event types for the typed timeline stream protocol.
const (
	EventItemUpsert      = "item.upsert"
	EventItemDelta       = "item.delta"
	EventItemComplete    = "item.complete"
	EventItemPatch       = "item.patch"
	EventItemRetract     = "item.retract"
	EventTurnEvent       = "turn.event"
	EventCheckpointStart = "checkpoint.start"
	EventCheckpointDone  = "checkpoint.commit"
	EventTurnDone        = "turn.done"
)

// ItemDeltaPayload carries an incremental text or tool-input delta for one item.
type ItemDeltaPayload struct {
	ID         string        `json:"id"`
	Kind       ItemKind      `json:"kind"`
	TextDelta  string        `json:"text_delta,omitempty"`
	ToolCallID string        `json:"tool_call_id,omitempty"`
	ToolName   string        `json:"tool_name,omitempty"`
	InputDelta string        `json:"input_delta,omitempty"`
	Metadata   *ItemMetadata `json:"metadata,omitempty"`
}

// ItemCompletePayload closes an active streaming text or reasoning item.
type ItemCompletePayload struct {
	ID       string        `json:"id"`
	Kind     ItemKind      `json:"kind"`
	Metadata *ItemMetadata `json:"metadata,omitempty"`
}

// ItemPatchPayload updates metadata or status on an existing item by exact ID.
type ItemPatchPayload struct {
	ID       string        `json:"id"`
	Status   ItemStatus    `json:"status,omitempty"`
	Metadata *ItemMetadata `json:"metadata,omitempty"`
}

// ItemRetractPayload removes provisional items on retry and optionally carries retry status.
type ItemRetractPayload struct {
	IDs   []string       `json:"ids,omitempty"`
	Retry map[string]any `json:"retry,omitempty"`
}

// TurnEventPayload carries typed non-item lifecycle side effects.
type TurnEventPayload struct {
	Event string         `json:"event"`
	Data  map[string]any `json:"data,omitempty"`
}

// TurnDonePayload certifies terminal completion of the display stream.
type TurnDonePayload struct {
	Reason string `json:"reason"`
}

type sseFrame struct {
	event string
	data  any
}

type activeToolState struct {
	itemID       string
	callID       string
	name         string
	runID        string
	inputBuilder strings.Builder
	inputSettled bool
	metadata     *ItemMetadata
}

// StreamEncoder encodes Agent runtime events into monotonic-cursor SSE frames.
type StreamEncoder struct {
	w                io.Writer
	requestID        string
	replayAttachment bool
	finished         bool

	textIDs   map[string]string
	textSeq   int
	reasonIDs map[string]string
	reasonSeq int

	lastRootTextID      string
	lastRootTextIDByRun map[string]string

	toolSeq       int
	activeTools   map[string]*activeToolState
	runStarted    map[string]string
	pendingFrames []sseFrame
}

func NewStreamEncoder(w io.Writer, requestID string) *StreamEncoder {
	return &StreamEncoder{
		w: w, requestID: strings.TrimSpace(requestID),
		textIDs: make(map[string]string), reasonIDs: make(map[string]string),
		lastRootTextIDByRun: make(map[string]string),
		activeTools:         make(map[string]*activeToolState), runStarted: make(map[string]string),
	}
}

func (e *StreamEncoder) SetReplayAttachment(replay bool) { e.replayAttachment = replay }

func (e *StreamEncoder) WriteEvent(ev appsvc.AgentEvent) error {
	return e.WriteEventWithCursor(0, ev)
}

func (e *StreamEncoder) WriteEventWithCursor(cursor uint64, ev appsvc.AgentEvent) error {
	if e.finished {
		return nil
	}
	e.pendingFrames = e.pendingFrames[:0]
	e.collectEvent(ev)
	return e.flushFrames(cursor)
}

func (e *StreamEncoder) WriteCheckpointStart(metadata map[string]any) error {
	return writeSSEFrame(e.w, 0, EventCheckpointStart, metadata)
}

func (e *StreamEncoder) WriteCheckpointCommit(cursor uint64, metadata map[string]any) error {
	return writeSSEFrame(e.w, cursor, EventCheckpointDone, metadata)
}

func (e *StreamEncoder) WriteRehydrateRequired(data map[string]any) error {
	if e.finished {
		return nil
	}
	if err := writeSSEFrame(e.w, 0, EventTurnEvent, TurnEventPayload{Event: "rehydrate_required", Data: data}); err != nil {
		return err
	}
	e.finished = true
	return writeSSEFrame(e.w, 0, EventTurnDone, TurnDonePayload{Reason: "rehydrate_required"})
}

func (e *StreamEncoder) Finish(reason string) error {
	if e.finished {
		return nil
	}
	e.pendingFrames = e.pendingFrames[:0]
	e.closeOpenContent()
	e.settlePendingTools(StatusError, "Tool stream ended before a result was received / 工具流结束时尚未收到结果")
	e.emit(EventTurnDone, TurnDonePayload{Reason: firstNonEmpty(reason, "stop")})
	e.finished = true
	return e.flushFrames(0)
}

func (e *StreamEncoder) emit(event string, data any) {
	e.pendingFrames = append(e.pendingFrames, sseFrame{event: event, data: data})
}

func (e *StreamEncoder) flushFrames(cursor uint64) error {
	n := len(e.pendingFrames)
	for i, frame := range e.pendingFrames {
		frameCursor := uint64(0)
		if i == n-1 {
			frameCursor = cursor
		}
		if err := writeSSEFrame(e.w, frameCursor, frame.event, frame.data); err != nil {
			e.pendingFrames = e.pendingFrames[:0]
			return err
		}
	}
	e.pendingFrames = e.pendingFrames[:0]
	return nil
}

func writeSSEFrame(w io.Writer, cursor uint64, event string, data any) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	if cursor > 0 {
		_, err = fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", cursor, event, raw)
		return err
	}
	_, err = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, raw)
	return err
}

func (e *StreamEncoder) collectEvent(ev appsvc.AgentEvent) {
	data := toMap(ev.Data)
	meta := itemMetadataFromData(data)
	contentSource := contentSourceKey(data)

	// Match the durable display recorder's segment boundaries.
	switch ev.Type {
	case "tool_call", "tool_result", "ask_pending", "ask_resolved", "proposed_plan", "subagent_settled", "agent_guidance_delivered":
		e.closeStream(e.textIDs, contentSource, KindAssistant)
		e.closeStream(e.reasonIDs, contentSource, KindReasoning)
	case "token_usage", "execution_summary", "agent_output_committed":
		e.closeOpenContent()
	case "context_compaction":
		status := readString(data, "status")
		if data["runtime_managed"] == true && (status == "completed" || status == "failed") {
			e.closeOpenContent()
		}
	}

	switch ev.Type {
	case "chunk":
		e.closeStream(e.reasonIDs, contentSource, KindReasoning)
		id := e.collectStreamDelta(e.textIDs, &e.textSeq, "text", KindAssistant, readString(data, "content"), meta, readString(data, "display_segment_id"), contentSource)
		if id != "" && (meta == nil || !meta.SubAgent) {
			e.lastRootTextID = id
			if meta != nil && strings.TrimSpace(meta.RunID) != "" {
				e.lastRootTextIDByRun[strings.TrimSpace(meta.RunID)] = id
			}
		}
	case "thinking":
		e.closeStream(e.textIDs, contentSource, KindAssistant)
		e.collectStreamDelta(e.reasonIDs, &e.reasonSeq, "reasoning", KindReasoning, readString(data, "content"), meta, readString(data, "display_segment_id"), contentSource)
	case "interactive_content_reclassified":
		retractID := e.textIDs[contentSource]
		if retractID != "" {
			delete(e.textIDs, contentSource)
		} else if (meta == nil || !meta.SubAgent) && e.lastRootTextID != "" {
			retractID = e.lastRootTextID
		}
		if retractID != "" {
			if e.lastRootTextID == retractID {
				e.lastRootTextID = ""
			}
			for runID, id := range e.lastRootTextIDByRun {
				if id == retractID {
					delete(e.lastRootTextIDByRun, runID)
				}
			}
			e.emit(EventItemRetract, ItemRetractPayload{IDs: []string{retractID}})
		}
		e.collectStreamDelta(e.reasonIDs, &e.reasonSeq, "reasoning", KindReasoning, readString(data, "content"), meta, "", contentSource)
	case "interactive_turn_persisted":
		e.closeOpenContent()
		payload := maps.Clone(data)
		if e.replayAttachment {
			payload["replayed"] = true
		}
		e.emit(EventTurnEvent, TurnEventPayload{Event: "interactive_turn_persisted", Data: payload})
	case "tool_call":
		e.collectToolCall(data, meta)
	case "tool_args_delta":
		if delta := readString(data, "delta"); delta != "" {
			st := e.ensureToolState(data, meta)
			st.inputBuilder.WriteString(delta)
			e.emit(EventItemDelta, ItemDeltaPayload{ID: st.itemID, Kind: KindTool, ToolCallID: st.callID, ToolName: st.name, InputDelta: delta})
		}
	case "tool_started":
		st := e.ensureToolState(data, meta)
		if !st.inputSettled {
			st.inputSettled = true
			rawInput := st.inputBuilder.String()
			e.emit(EventItemUpsert, Item{
				ID: st.itemID, Kind: KindTool, Status: StatusRunning, ToolCallID: st.callID, ToolName: st.name,
				InputText: rawInput, Input: parseJSONValue(rawInput), Metadata: cloneItemMetadata(st.metadata),
			})
		}
	case "tool_result":
		e.collectToolResult(data, meta)
	case "ask_pending", "ask_resolved":
		status := normalizeItemStatus(readString(data, "status"))
		if status == "" && ev.Type == "ask_pending" {
			status = StatusRunning
		}
		e.emit(EventItemUpsert, Item{
			ID: askItemID(firstNonEmpty(readString(data, "id"), eventID(data, "ask"))), Kind: KindAsk, Status: status,
			Streaming: strings.EqualFold(strings.TrimSpace(readString(data, "status")), "pending") || ev.Type == "ask_pending",
			Data:      data, Metadata: meta,
		})
	case "workspace_change", "snapshot_updated":
		e.emit(EventTurnEvent, TurnEventPayload{Event: "workspace_change", Data: data})
	case "context_compaction":
		status := normalizeItemStatus(readString(data, "status"))
		if status == "" {
			status = StatusRunning
		}
		e.emit(EventItemUpsert, Item{
			ID: eventID(data, "context-compaction"), Kind: KindContextCompaction,
			Text: firstNonEmpty(readString(data, "content"), readString(data, "message")), Status: status, Streaming: status == StatusRunning, Data: data, Metadata: meta,
		})
	case "todo_updated":
		if data["runtime_managed"] == true {
			e.emit(EventItemUpsert, Item{ID: eventID(data, "todo"), Kind: KindTodo, Status: StatusSuccess, Data: data, Metadata: meta})
		}
	case "interactive_image":
		e.emit(EventItemUpsert, Item{
			ID: eventID(data, "interactive-image"), Kind: KindInteractiveImage, ToolName: firstNonEmpty(readString(data, "name"), "generate_interactive_image"),
			Text: firstNonEmpty(readString(data, "content"), readString(data, "message")), Status: normalizeItemStatus(readString(data, "status")), Data: data, Metadata: meta,
		})
	case "proposed_plan":
		status := normalizeItemStatus(readString(data, "status"))
		e.emit(EventItemUpsert, Item{
			ID: eventID(data, "proposed-plan"), Kind: KindProposedPlan, Text: firstNonEmpty(readString(data, "content"), readString(data, "message")),
			Status: status, Streaming: status == StatusRunning, Data: data, Metadata: meta,
		})
	case "rule_roll":
		e.emit(EventItemUpsert, Item{ID: eventID(data, "rule-roll"), Kind: KindRuleRoll, Text: firstNonEmpty(readString(data, "content"), readString(data, "message")), Data: data, Metadata: meta})
	case "token_usage":
		id := tokenUsageItemID(readString(data, "id"), readString(data, "run_id"), readString(data, "subagent_session_id"), eventID(data, "token-usage"))
		e.emit(EventItemUpsert, Item{ID: id, Kind: KindTokenUsage, Text: readString(data, "content"), Data: data, Metadata: meta})
	case "execution_summary":
		runID := firstNonEmpty(readString(data, "run_id"), readString(data, "operation_id"))
		if runID != "" && e.runStarted[runID] != "" && readString(data, "run_started_at") == "" {
			data["run_started_at"] = e.runStarted[runID]
		}
		e.emit(EventItemUpsert, Item{ID: executionSummaryItemID(runID, eventID(data, "execution-summary")), Kind: KindExecutionSummary, Data: data, Metadata: meta})
	case "agent_cycle_started":
		e.emit(EventTurnEvent, TurnEventPayload{Event: "cycle_started", Data: data})
		if runID, startedAt := readString(data, "run_id"), readString(data, "run_started_at"); runID != "" && startedAt != "" {
			e.runStarted[runID] = startedAt
			e.emit(EventItemUpsert, Item{
				ID: executionSummaryItemID(runID, "execution_summary:"+runID), Kind: KindExecutionSummary,
				Data: map[string]any{"run_id": runID, "run_started_at": startedAt}, Metadata: &ItemMetadata{RunID: runID},
			})
		}
	case "agent_guidance_delivered":
		if msg := readString(data, "message"); msg != "" {
			e.emit(EventItemUpsert, Item{ID: eventID(data, "guidance"), Kind: KindUser, Text: msg, Metadata: meta})
		}
	case "agent_output_committed":
		if messageID := strings.TrimSpace(readString(data, "message_id")); messageID != "" {
			targetID := firstNonEmpty(e.lastRootTextIDByRun[strings.TrimSpace(readString(data, "run_id"))], e.lastRootTextID)
			if targetID != "" {
				e.emit(EventItemPatch, ItemPatchPayload{ID: targetID, Metadata: &ItemMetadata{DisplayPhase: "final", CanonicalMessageID: messageID}})
			}
		}
	case "model_retry":
		discardIDs := readStringSlice(data["discard_ids"])
		if len(discardIDs) > 0 {
			discardSet := make(map[string]bool, len(discardIDs))
			for _, id := range discardIDs {
				discardSet[id] = true
			}
			for _, m := range []map[string]string{e.textIDs, e.reasonIDs} {
				for src, id := range m {
					if discardSet[id] {
						delete(m, src)
					}
				}
			}
			for toolKey, st := range e.activeTools {
				if discardSet[st.callID] || discardSet[st.itemID] {
					delete(e.activeTools, toolKey)
				}
			}
		}
		e.emit(EventItemRetract, ItemRetractPayload{
			IDs:   discardIDs,
			Retry: map[string]any{"attempt": data["attempt"], "max_attempts": data["max_attempts"], "delay_ms": data["delay_ms"], "output_state": readString(data, "output_state")},
		})
	case "subagent_settled":
		e.emit(EventItemUpsert, Item{ID: eventID(data, "subagent_settled"), Kind: KindSubAgentStatus, Status: normalizeItemStatus(readString(data, "status")), Data: data, Metadata: meta})
	case "goal_evaluation_failed":
		e.emit(EventTurnEvent, TurnEventPayload{Event: "goal_evaluation_failed", Data: data})
	case "runtime_recovery_required":
		e.emit(EventTurnEvent, TurnEventPayload{Event: "recovery_required", Data: data})
	case "task_rehydrate_required":
		e.emit(EventTurnEvent, TurnEventPayload{Event: "rehydrate_required", Data: data})
	case "error":
		e.closeOpenContent()
		diagData, _ := ev.WithErrorDiagnostics(e.requestID, "").Data.(map[string]any)
		if diagData == nil {
			diagData = maps.Clone(data)
		}
		diagData["terminal"] = true
		e.emit(EventTurnEvent, TurnEventPayload{Event: "error", Data: diagData})
	case "aborted":
		e.closeOpenContent()
		reason := firstNonEmpty(readString(data, "reason"), "user cancelled")
		abortData := maps.Clone(data)
		abortData["reason"] = reason
		e.emit(EventTurnEvent, TurnEventPayload{Event: "aborted", Data: abortData})
		if reason == agentrun.AbortReasonUserRequested {
			e.settlePendingTools(StatusCancelled, "")
			e.emit(EventTurnDone, TurnDonePayload{Reason: "stop"})
		} else {
			e.settlePendingTools(StatusError, "Tool stream ended before a result was received / 工具流结束时尚未收到结果")
			e.emit(EventTurnDone, TurnDonePayload{Reason: reason})
		}
		e.finished = true
	case "suspended":
		e.closeOpenContent()
		e.emit(EventTurnEvent, TurnEventPayload{Event: "suspended", Data: data})
		e.emit(EventTurnDone, TurnDonePayload{Reason: "suspended"})
		e.finished = true
	case "done":
		e.closeOpenContent()
		e.settlePendingTools(StatusError, "Tool stream ended before a result was received / 工具流结束时尚未收到结果")
		e.emit(EventTurnDone, TurnDonePayload{Reason: "stop"})
		e.finished = true
	default:
		switch readString(data, "code") {
		case "agent_runtime.goal_evaluation_failed":
			e.emit(EventTurnEvent, TurnEventPayload{Event: "goal_evaluation_failed", Data: data})
			return
		case "agent_runtime.recovery_required":
			e.emit(EventTurnEvent, TurnEventPayload{Event: "recovery_required", Data: data})
			return
		case "agent_stream.rehydrate_required":
			e.emit(EventTurnEvent, TurnEventPayload{Event: "rehydrate_required", Data: data})
			return
		}
		if content := readString(data, "content"); content != "" {
			payload := maps.Clone(data)
			payload["event"] = ev.Type
			status := normalizeItemStatus(readString(data, "status"))
			e.emit(EventItemUpsert, Item{ID: eventID(data, ev.Type), Kind: KindActivity, Text: content, Status: status, Streaming: status == StatusRunning, Data: payload, Metadata: meta})
		}
	}
}

func (e *StreamEncoder) collectStreamDelta(ids map[string]string, seq *int, prefix string, kind ItemKind, delta string, meta *ItemMetadata, segmentID, source string) string {
	if delta == "" {
		return ""
	}
	if current := ids[source]; current != "" && segmentID != "" && current != segmentID {
		e.closeStream(ids, source, kind)
	}
	if ids[source] == "" {
		if segmentID != "" {
			ids[source] = segmentID
		} else {
			*seq++
			ids[source] = fmt.Sprintf("%s-%d", prefix, *seq)
		}
	}
	id := ids[source]
	e.emit(EventItemDelta, ItemDeltaPayload{ID: id, Kind: kind, TextDelta: delta, Metadata: meta})
	return id
}

func (e *StreamEncoder) closeStream(ids map[string]string, source string, kind ItemKind) {
	if id := ids[source]; id != "" {
		delete(ids, source)
		e.emit(EventItemComplete, ItemCompletePayload{ID: id, Kind: kind})
	}
}

func (e *StreamEncoder) closeOpenContent() {
	for _, src := range slices.Sorted(maps.Keys(e.textIDs)) {
		e.closeStream(e.textIDs, src, KindAssistant)
	}
	for _, src := range slices.Sorted(maps.Keys(e.reasonIDs)) {
		e.closeStream(e.reasonIDs, src, KindReasoning)
	}
}

func (e *StreamEncoder) ensureToolState(data map[string]any, meta *ItemMetadata) *activeToolState {
	callID := toolCallID(data, &e.toolSeq)
	st := e.activeTools[callID]
	if st == nil {
		runID := readString(data, "run_id")
		st = &activeToolState{
			itemID: toolItemID(runID, callID), callID: callID,
			name: firstNonEmpty(readString(data, "name"), "unknown_tool"), runID: runID, metadata: cloneItemMetadata(meta),
		}
		e.activeTools[callID] = st
		return st
	}
	if (st.name == "" || st.name == "unknown_tool") && readString(data, "name") != "" {
		st.name = readString(data, "name")
	}
	if meta != nil {
		st.metadata = mergeItemMetadata(st.metadata, meta)
	}
	return st
}

func (e *StreamEncoder) collectToolCall(data map[string]any, meta *ItemMetadata) {
	callID := toolCallID(data, &e.toolSeq)
	_, existed := e.activeTools[callID]
	st := e.ensureToolState(data, meta)
	args := readString(data, "args")
	if args != "" {
		st.inputBuilder.WriteString(args)
	}
	if !existed {
		e.emit(EventItemUpsert, Item{
			ID: st.itemID, Kind: KindTool, Status: StatusRunning, Streaming: true,
			ToolCallID: st.callID, ToolName: st.name, InputText: st.inputBuilder.String(), Metadata: cloneItemMetadata(st.metadata),
		})
		return
	}
	if args != "" {
		e.emit(EventItemDelta, ItemDeltaPayload{ID: st.itemID, Kind: KindTool, ToolCallID: st.callID, ToolName: st.name, InputDelta: args, Metadata: meta})
	}
}

func (e *StreamEncoder) collectToolResult(data map[string]any, meta *ItemMetadata) {
	st := e.ensureToolState(data, meta)
	rawInput := st.inputBuilder.String()
	output := readString(data, "content")
	rawStatus := strings.ToLower(strings.TrimSpace(readString(data, "status")))

	item := Item{
		ID: st.itemID, Kind: KindTool, ToolCallID: st.callID, ToolName: st.name,
		InputText: rawInput, Input: parseJSONValue(rawInput), Metadata: cloneItemMetadata(st.metadata),
	}
	if truncated, ok := data["display_truncated"].(bool); ok {
		item.DisplayTruncated = truncated
	}
	if illustration, ok := data["illustration"]; ok && illustration != nil {
		item.Illustration = illustration
	}
	switch rawStatus {
	case "", "success":
		item.Status, item.Output = StatusSuccess, output
	case "cancelled":
		item.Status, item.Output = StatusCancelled, output
	case "error", "blocked", "skipped":
		item.Status, item.ErrorText = StatusError, firstNonEmpty(output, readString(data, "synthetic_reason"), "Tool execution did not complete")
	default:
		item.Status, item.ErrorText = StatusError, firstNonEmpty(output, "Unknown tool result status: "+rawStatus)
	}
	delete(e.activeTools, st.callID)
	e.emit(EventItemUpsert, item)

	if data["interactive_image"] != nil || data["interactive_image_error"] != nil {
		e.emit(EventItemUpsert, Item{
			ID: firstNonEmpty(readString(data, "id"), "interactive-image:"+st.callID), Kind: KindInteractiveImage,
			ToolName: st.name, Text: output, Status: item.Status, Data: data, Metadata: cloneItemMetadata(st.metadata),
		})
	}
}

func (e *StreamEncoder) settlePendingTools(status ItemStatus, errText string) {
	for _, callID := range slices.Sorted(maps.Keys(e.activeTools)) {
		st := e.activeTools[callID]
		rawInput := st.inputBuilder.String()
		item := Item{
			ID: st.itemID, Kind: KindTool, Status: status, ToolCallID: st.callID,
			ToolName: firstNonEmpty(st.name, "unknown_tool"), InputText: rawInput, Input: parseJSONValue(rawInput),
			ErrorText: errText, Metadata: cloneItemMetadata(st.metadata),
		}
		if status == StatusCancelled {
			item.Output = ""
		}
		e.emit(EventItemUpsert, item)
		delete(e.activeTools, callID)
	}
}

func contentSourceKey(data map[string]any) string {
	if sessionID := readString(data, "subagent_session_id"); sessionID != "" {
		return "subagent:" + sessionID
	}
	runID, agentName := readString(data, "run_id"), readString(data, "agent_name")
	if runID != "" || agentName != "" {
		return "agent:" + runID + ":" + agentName
	}
	return "default"
}

func toolCallID(data map[string]any, seq *int) string {
	if id := readString(data, "id"); id != "" {
		return id
	}
	if index := readString(data, "index"); index != "" {
		return "index:" + index
	}
	*seq++
	return fmt.Sprintf("tool-%d", *seq)
}

func eventID(data map[string]any, fallback string) string {
	if id := readString(data, "id"); id != "" {
		return id
	}
	sub := readString(data, "subagent_session_id")
	if runID := readString(data, "run_id"); runID != "" {
		if sub != "" {
			return fallback + "-" + runID + "-" + sub
		}
		return fallback + "-" + runID
	}
	if sub != "" {
		return fallback + "-" + sub
	}
	return fallback
}

func itemMetadataFromData(data map[string]any) *ItemMetadata {
	if len(data) == 0 {
		return nil
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return nil
	}
	var meta ItemMetadata
	_ = json.Unmarshal(raw, &meta)
	if data["turn_versions"] != nil {
		meta.TurnVersions = data["turn_versions"]
	}
	if meta.ToolPresentation != nil {
		if norm, err := meta.ToolPresentation.Normalize(); err == nil {
			meta.ToolPresentation = &norm
		} else {
			meta.ToolPresentation = nil
		}
	}
	if meta.isEmpty() {
		return nil
	}
	return &meta
}

func mergeItemMetadata(base, next *ItemMetadata) *ItemMetadata {
	if base == nil {
		return cloneItemMetadata(next)
	}
	if next == nil {
		return base
	}
	merged := cloneItemMetadata(base)
	if raw, err := json.Marshal(next); err == nil {
		_ = json.Unmarshal(raw, merged)
	}
	if next.TurnVersions != nil {
		merged.TurnVersions = next.TurnVersions
	}
	return merged
}

func readString(data map[string]any, key string) string {
	value, ok := data[key]
	if !ok || value == nil {
		return ""
	}
	switch v := value.(type) {
	case string:
		return v
	case fmt.Stringer:
		return v.String()
	case float64:
		return fmt.Sprintf("%.0f", v)
	default:
		return fmt.Sprint(v)
	}
}

func readStringSlice(value any) []string {
	switch v := value.(type) {
	case []string:
		if len(v) == 0 {
			return nil
		}
		return append([]string(nil), v...)
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	default:
		return nil
	}
}
