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

	toolStreamEndedErr = "Tool stream ended before a result was received / 工具流结束时尚未收到结果"
)

type (
	ItemDeltaPayload struct {
		ID         string        `json:"id"`
		Kind       ItemKind      `json:"kind"`
		TextDelta  string        `json:"text_delta,omitempty"`
		ToolCallID string        `json:"tool_call_id,omitempty"`
		ToolName   string        `json:"tool_name,omitempty"`
		InputDelta string        `json:"input_delta,omitempty"`
		Metadata   *ItemMetadata `json:"metadata,omitempty"`
	}
	ItemCompletePayload struct {
		ID       string        `json:"id"`
		Kind     ItemKind      `json:"kind"`
		Metadata *ItemMetadata `json:"metadata,omitempty"`
	}
	ItemPatchPayload struct {
		ID       string        `json:"id"`
		Status   ItemStatus    `json:"status,omitempty"`
		Metadata *ItemMetadata `json:"metadata,omitempty"`
	}
	ItemRetractPayload struct {
		IDs   []string       `json:"ids,omitempty"`
		Retry map[string]any `json:"retry,omitempty"`
	}
	TurnEventPayload struct {
		Event string         `json:"event"`
		Data  map[string]any `json:"data,omitempty"`
	}
	TurnDonePayload struct {
		Reason string `json:"reason"`
	}
	sseFrame struct {
		event string
		data  any
	}
	activeToolState struct {
		itemID, callID, name, runID string
		inputBuilder                strings.Builder
		inputSettled                bool
		metadata                    *ItemMetadata
	}
)

// StreamEncoder encodes Agent runtime events into monotonic-cursor SSE frames.
type StreamEncoder struct {
	w                               io.Writer
	requestID, lastRootTextID       string
	replayAttachment, finished      bool
	textSeq, reasonSeq, toolSeq     int
	textIDs, reasonIDs              map[string]string
	lastRootTextIDByRun, runStarted map[string]string
	activeTools                     map[string]*activeToolState
	pendingFrames                   []sseFrame
}

func NewStreamEncoder(w io.Writer, requestID string) *StreamEncoder {
	return &StreamEncoder{
		w: w, requestID: strings.TrimSpace(requestID),
		textIDs: map[string]string{}, reasonIDs: map[string]string{},
		lastRootTextIDByRun: map[string]string{}, activeTools: map[string]*activeToolState{}, runStarted: map[string]string{},
	}
}

func (e *StreamEncoder) SetReplayAttachment(replay bool)       { e.replayAttachment = replay }
func (e *StreamEncoder) WriteEvent(ev appsvc.AgentEvent) error { return e.WriteEventWithCursor(0, ev) }

func (e *StreamEncoder) WriteEventWithCursor(cursor uint64, ev appsvc.AgentEvent) error {
	if e.finished {
		return nil
	}
	e.pendingFrames = e.pendingFrames[:0]
	e.collectEvent(ev)
	return e.flushFrames(cursor)
}

func (e *StreamEncoder) WriteCheckpointStart(m map[string]any) error {
	return writeSSEFrame(e.w, 0, EventCheckpointStart, m)
}
func (e *StreamEncoder) WriteCheckpointCommit(cursor uint64, m map[string]any) error {
	return writeSSEFrame(e.w, cursor, EventCheckpointDone, m)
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
	e.finishTurn(firstNonEmpty(reason, "stop"), StatusError, toolStreamEndedErr)
	return e.flushFrames(0)
}

func (e *StreamEncoder) finishTurn(reason string, toolStatus ItemStatus, toolErr string) {
	e.closeOpenContent()
	if toolStatus != "" {
		e.settlePendingTools(toolStatus, toolErr)
	}
	e.emit(EventTurnDone, TurnDonePayload{Reason: reason})
	e.finished = true
}

func (e *StreamEncoder) emit(event string, data any) {
	e.pendingFrames = append(e.pendingFrames, sseFrame{event, data})
}
func (e *StreamEncoder) emitTurnEvent(event string, data map[string]any) {
	e.emit(EventTurnEvent, TurnEventPayload{Event: event, Data: data})
}

func (e *StreamEncoder) flushFrames(cursor uint64) error {
	for i, frame := range e.pendingFrames {
		frameCursor := uint64(0)
		if i == len(e.pendingFrames)-1 {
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
	} else {
		_, err = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, raw)
	}
	return err
}

var (
	directTurnEvents = map[string]string{
		"workspace_change": "workspace_change", "snapshot_updated": "workspace_change",
		"goal_evaluation_failed": "goal_evaluation_failed", "runtime_recovery_required": "recovery_required",
		"task_rehydrate_required": "rehydrate_required",
	}
	turnEventByCode = map[string]string{
		"agent_runtime.goal_evaluation_failed": "goal_evaluation_failed",
		"agent_runtime.recovery_required":      "recovery_required",
		"agent_stream.rehydrate_required":      "rehydrate_required",
	}
)

func (e *StreamEncoder) collectEvent(ev appsvc.AgentEvent) {
	data := toMap(ev.Data)
	meta, src := itemMetadataFromData(data), contentSourceKey(data)

	switch ev.Type {
	case "tool_call", "tool_result", "ask_pending", "ask_resolved", "proposed_plan", "subagent_settled", "agent_guidance_delivered":
		e.closeStream(e.textIDs, src, KindAssistant)
		e.closeStream(e.reasonIDs, src, KindReasoning)
	case "token_usage", "execution_summary", "agent_output_committed":
		e.closeOpenContent()
	case "context_compaction":
		if st := readString(data, "status"); data["runtime_managed"] == true && (st == "completed" || st == "failed") {
			e.closeOpenContent()
		}
	}
	if turnEv, ok := directTurnEvents[ev.Type]; ok {
		e.emitTurnEvent(turnEv, data)
		return
	}
	text := firstNonEmpty(readString(data, "content"), readString(data, "message"))
	status := normalizeItemStatus(readString(data, "status"))

	switch ev.Type {
	case "chunk":
		e.closeStream(e.reasonIDs, src, KindReasoning)
		if id := e.collectStreamDelta(e.textIDs, &e.textSeq, "text", KindAssistant, readString(data, "content"), meta, readString(data, "display_segment_id"), src); id != "" && (meta == nil || !meta.SubAgent) {
			e.lastRootTextID = id
			if meta != nil && strings.TrimSpace(meta.RunID) != "" {
				e.lastRootTextIDByRun[strings.TrimSpace(meta.RunID)] = id
			}
		}
	case "thinking":
		e.closeStream(e.textIDs, src, KindAssistant)
		e.collectStreamDelta(e.reasonIDs, &e.reasonSeq, "reasoning", KindReasoning, readString(data, "content"), meta, readString(data, "display_segment_id"), src)
	case "interactive_content_reclassified":
		retractID := e.textIDs[src]
		if retractID != "" {
			delete(e.textIDs, src)
		} else if (meta == nil || !meta.SubAgent) && e.lastRootTextID != "" {
			retractID = e.lastRootTextID
		}
		if retractID != "" {
			if e.lastRootTextID == retractID {
				e.lastRootTextID = ""
			}
			maps.DeleteFunc(e.lastRootTextIDByRun, func(_ string, id string) bool { return id == retractID })
			e.emit(EventItemRetract, ItemRetractPayload{IDs: []string{retractID}})
		}
		e.collectStreamDelta(e.reasonIDs, &e.reasonSeq, "reasoning", KindReasoning, readString(data, "content"), meta, "", src)
	case "interactive_turn_persisted":
		e.closeOpenContent()
		payload := maps.Clone(data)
		if e.replayAttachment {
			payload["replayed"] = true
		}
		e.emitTurnEvent("interactive_turn_persisted", payload)
	case "tool_call":
		e.collectToolCall(data, meta)
	case "tool_args_delta":
		if delta := readString(data, "delta"); delta != "" {
			st := e.ensureToolState(data, meta)
			st.inputBuilder.WriteString(delta)
			e.emit(EventItemDelta, ItemDeltaPayload{ID: st.itemID, Kind: KindTool, ToolCallID: st.callID, ToolName: st.name, InputDelta: delta})
		}
	case "tool_started":
		if st := e.ensureToolState(data, meta); !st.inputSettled {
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
		if status == "" && ev.Type == "ask_pending" {
			status = StatusRunning
		}
		e.emit(EventItemUpsert, Item{
			ID: askItemID(firstNonEmpty(readString(data, "id"), eventID(data, "ask"))), Kind: KindAsk, Status: status,
			Streaming: strings.EqualFold(strings.TrimSpace(readString(data, "status")), "pending") || ev.Type == "ask_pending",
			Data:      data, Metadata: meta,
		})
	case "context_compaction":
		if status == "" {
			status = StatusRunning
		}
		e.emit(EventItemUpsert, Item{ID: eventID(data, "context-compaction"), Kind: KindContextCompaction, Text: text, Status: status, Streaming: status == StatusRunning, Data: data, Metadata: meta})
	case "todo_updated":
		if data["runtime_managed"] == true {
			e.emit(EventItemUpsert, Item{ID: eventID(data, "todo"), Kind: KindTodo, Status: StatusSuccess, Data: data, Metadata: meta})
		}
	case "interactive_image":
		e.emit(EventItemUpsert, Item{ID: eventID(data, "interactive-image"), Kind: KindInteractiveImage, ToolName: firstNonEmpty(readString(data, "name"), "generate_interactive_image"), Text: text, Status: status, Data: data, Metadata: meta})
	case "proposed_plan":
		e.emit(EventItemUpsert, Item{ID: eventID(data, "proposed-plan"), Kind: KindProposedPlan, Text: text, Status: status, Streaming: status == StatusRunning, Data: data, Metadata: meta})
	case "rule_roll":
		e.emit(EventItemUpsert, Item{ID: eventID(data, "rule-roll"), Kind: KindRuleRoll, Text: text, Data: data, Metadata: meta})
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
		e.emitTurnEvent("cycle_started", data)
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
		if msgID := strings.TrimSpace(readString(data, "message_id")); msgID != "" {
			if targetID := firstNonEmpty(e.lastRootTextIDByRun[strings.TrimSpace(readString(data, "run_id"))], e.lastRootTextID); targetID != "" {
				e.emit(EventItemPatch, ItemPatchPayload{ID: targetID, Metadata: &ItemMetadata{DisplayPhase: "final", CanonicalMessageID: msgID}})
			}
		}
	case "model_retry":
		discardIDs := readStringSlice(data["discard_ids"])
		if len(discardIDs) > 0 {
			for _, m := range []map[string]string{e.textIDs, e.reasonIDs} {
				maps.DeleteFunc(m, func(_ string, id string) bool { return slices.Contains(discardIDs, id) })
			}
			maps.DeleteFunc(e.activeTools, func(_ string, st *activeToolState) bool {
				return slices.Contains(discardIDs, st.callID) || slices.Contains(discardIDs, st.itemID)
			})
		}
		e.emit(EventItemRetract, ItemRetractPayload{
			IDs:   discardIDs,
			Retry: map[string]any{"attempt": data["attempt"], "max_attempts": data["max_attempts"], "delay_ms": data["delay_ms"], "output_state": readString(data, "output_state")},
		})
	case "subagent_settled":
		e.emit(EventItemUpsert, Item{ID: eventID(data, "subagent_settled"), Kind: KindSubAgentStatus, Status: status, Data: data, Metadata: meta})
	case "error":
		e.closeOpenContent()
		diagData, _ := ev.WithErrorDiagnostics(e.requestID, "").Data.(map[string]any)
		if diagData == nil {
			diagData = maps.Clone(data)
		}
		diagData["terminal"] = true
		e.emitTurnEvent("error", diagData)
	case "aborted":
		reason := firstNonEmpty(readString(data, "reason"), "user cancelled")
		abortData := maps.Clone(data)
		abortData["reason"] = reason
		e.closeOpenContent()
		e.emitTurnEvent("aborted", abortData)
		if reason == agentrun.AbortReasonUserRequested {
			e.finishTurn("stop", StatusCancelled, "")
		} else {
			e.finishTurn(reason, StatusError, toolStreamEndedErr)
		}
	case "suspended":
		e.closeOpenContent()
		e.emitTurnEvent("suspended", data)
		e.finishTurn("suspended", "", "")
	case "done":
		e.finishTurn("stop", StatusError, toolStreamEndedErr)
	default:
		if turnEv, ok := turnEventByCode[readString(data, "code")]; ok {
			e.emitTurnEvent(turnEv, data)
		} else if content := readString(data, "content"); content != "" {
			payload := maps.Clone(data)
			payload["event"] = ev.Type
			e.emit(EventItemUpsert, Item{ID: eventID(data, ev.Type), Kind: KindActivity, Text: content, Status: status, Streaming: status == StatusRunning, Data: payload, Metadata: meta})
		}
	}
}

func (e *StreamEncoder) collectStreamDelta(ids map[string]string, seq *int, prefix string, kind ItemKind, delta string, meta *ItemMetadata, segmentID, source string) string {
	if delta == "" {
		return ""
	}
	if cur := ids[source]; cur != "" && segmentID != "" && cur != segmentID {
		e.closeStream(ids, source, kind)
	}
	if ids[source] == "" {
		ids[source] = segmentID
		if ids[source] == "" {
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
		st = &activeToolState{itemID: toolItemID(runID, callID), callID: callID, name: firstNonEmpty(readString(data, "name"), "unknown_tool"), runID: runID, metadata: cloneItemMetadata(meta)}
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
	_, existed := e.activeTools[toolCallID(data, &e.toolSeq)]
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
	} else if args != "" {
		e.emit(EventItemDelta, ItemDeltaPayload{ID: st.itemID, Kind: KindTool, ToolCallID: st.callID, ToolName: st.name, InputDelta: args, Metadata: meta})
	}
}

func (e *StreamEncoder) collectToolResult(data map[string]any, meta *ItemMetadata) {
	st := e.ensureToolState(data, meta)
	rawInput, output, rawStatus := st.inputBuilder.String(), readString(data, "content"), strings.ToLower(strings.TrimSpace(readString(data, "status")))
	item := Item{
		ID: st.itemID, Kind: KindTool, ToolCallID: st.callID, ToolName: st.name,
		InputText: rawInput, Input: parseJSONValue(rawInput), Illustration: data["illustration"], Metadata: cloneItemMetadata(st.metadata),
	}
	item.DisplayTruncated, _ = data["display_truncated"].(bool)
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
		e.emit(EventItemUpsert, Item{
			ID: st.itemID, Kind: KindTool, Status: status, ToolCallID: st.callID,
			ToolName: firstNonEmpty(st.name, "unknown_tool"), InputText: rawInput, Input: parseJSONValue(rawInput),
			ErrorText: errText, Metadata: cloneItemMetadata(st.metadata),
		})
		delete(e.activeTools, callID)
	}
}

func contentSourceKey(data map[string]any) string {
	if sid := readString(data, "subagent_session_id"); sid != "" {
		return "subagent:" + sid
	}
	if runID, agentName := readString(data, "run_id"), readString(data, "agent_name"); runID != "" || agentName != "" {
		return "agent:" + runID + ":" + agentName
	}
	return "default"
}

func toolCallID(data map[string]any, seq *int) string {
	if id := readString(data, "id"); id != "" {
		return id
	}
	if idx := readString(data, "index"); idx != "" {
		return "index:" + idx
	}
	*seq++
	return fmt.Sprintf("tool-%d", *seq)
}

func eventID(data map[string]any, fallback string) string {
	if id := readString(data, "id"); id != "" {
		return id
	}
	parts := []string{fallback}
	for _, k := range []string{"run_id", "subagent_session_id"} {
		if v := readString(data, k); v != "" {
			parts = append(parts, v)
		}
	}
	return strings.Join(parts, "-")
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
		return slices.Clone(v)
	case []any:
		var out []string
		for _, item := range v {
			if s, ok := item.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}
