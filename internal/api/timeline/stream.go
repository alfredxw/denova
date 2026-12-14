package timeline

import (
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"

	agentattachment "denova/internal/agents/attachment"
	agentrun "denova/internal/agents/run"
	appsvc "denova/internal/app"

	agenttool "github.com/alfredxw/denova/agent/tool"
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
	ID          string        `json:"id"`
	Kind        ItemKind      `json:"kind"`
	TextDelta   string        `json:"text_delta,omitempty"`
	ToolCallID  string        `json:"tool_call_id,omitempty"`
	ToolName    string        `json:"tool_name,omitempty"`
	InputDelta  string        `json:"input_delta,omitempty"`
	Metadata    *ItemMetadata `json:"metadata,omitempty"`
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

// ItemRetractPayload removes provisional items on retry and optionally carries
// retry status for the composer activity indicator.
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
	itemID        string
	callID        string
	name          string
	runID         string
	inputBuilder  strings.Builder
	inputSettled  bool
	metadata      *ItemMetadata
}

// StreamEncoder encodes Agent runtime events into monotonic-cursor SSE frames
// using the single typed TimelineItem contract.
type StreamEncoder struct {
	w                io.Writer
	requestID        string
	replayAttachment bool

	finished bool

	// Root and SubAgent content can interleave during delegated execution.
	// Each source owns its active text and reasoning items independently.
	textIDs   map[string]string
	textSeq   int
	reasonIDs map[string]string
	reasonSeq int

	lastRootTextID      string
	lastRootTextIDByRun map[string]string

	toolSeq     int
	activeTools map[string]*activeToolState
	runStarted  map[string]string

	pendingFrames []sseFrame
}

func NewStreamEncoder(w io.Writer, requestID string) *StreamEncoder {
	return &StreamEncoder{
		w:                   w,
		requestID:           strings.TrimSpace(requestID),
		textIDs:             make(map[string]string),
		reasonIDs:           make(map[string]string),
		lastRootTextIDByRun: make(map[string]string),
		activeTools:         make(map[string]*activeToolState),
		runStarted:          make(map[string]string),
	}
}

// SetReplayAttachment marks subsequent interactive_turn_persisted frames as
// replayed (e.g. GET reconnect replay) without mutating underlying task events.
func (e *StreamEncoder) SetReplayAttachment(replay bool) {
	e.replayAttachment = replay
}

// WriteEvent encodes an event without advancing the SSE cursor.
func (e *StreamEncoder) WriteEvent(ev appsvc.AgentEvent) error {
	return e.WriteEventWithCursor(0, ev)
}

// WriteEventWithCursor encodes one Task event into one or more SSE frames and
// attaches `id: <cursor>` exclusively to the final frame of that event so
// mid-event disconnects never advance Last-Event-ID past unwritten frames.
func (e *StreamEncoder) WriteEventWithCursor(cursor uint64, ev appsvc.AgentEvent) error {
	if e.finished {
		return nil
	}
	e.pendingFrames = e.pendingFrames[:0]
	e.collectEvent(ev)
	return e.flushFrames(cursor)
}

// WriteCheckpointStart writes a checkpoint start frame without advancing cursor.
func (e *StreamEncoder) WriteCheckpointStart(metadata map[string]any) error {
	return writeSSEFrame(e.w, 0, EventCheckpointStart, metadata)
}

// WriteCheckpointCommit advances the SSE cursor once all checkpoint events are sent.
func (e *StreamEncoder) WriteCheckpointCommit(cursor uint64, metadata map[string]any) error {
	return writeSSEFrame(e.w, cursor, EventCheckpointDone, metadata)
}

// WriteRehydrateRequired signals that canonical history reload is required before resuming.
func (e *StreamEncoder) WriteRehydrateRequired(data map[string]any) error {
	if e.finished {
		return nil
	}
	if err := writeSSEFrame(e.w, 0, EventTurnEvent, TurnEventPayload{
		Event: "rehydrate_required",
		Data:  data,
	}); err != nil {
		return err
	}
	e.finished = true
	return writeSSEFrame(e.w, 0, EventTurnDone, TurnDonePayload{Reason: "rehydrate_required"})
}

// Finish closes any open content segments, settles unfinished tools as errored,
// and emits the terminal turn.done frame.
func (e *StreamEncoder) Finish(reason string) error {
	return e.finishWithCursor(0, reason)
}

func (e *StreamEncoder) finishWithCursor(cursor uint64, reason string) error {
	if e.finished {
		return nil
	}
	e.pendingFrames = e.pendingFrames[:0]
	e.closeOpenContent()
	e.settlePendingToolsError()
	e.emit(EventTurnDone, TurnDonePayload{Reason: firstNonEmpty(reason, "stop")})
	e.finished = true
	return e.flushFrames(cursor)
}

func (e *StreamEncoder) emit(event string, data any) {
	e.pendingFrames = append(e.pendingFrames, sseFrame{event: event, data: data})
}

func (e *StreamEncoder) flushFrames(cursor uint64) error {
	n := len(e.pendingFrames)
	if n == 0 {
		return nil
	}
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
	data := eventDataMap(ev.Data)
	meta := itemMetadataFromData(data)
	contentSource := contentSourceKey(data)

	// Match the durable display recorder's segment boundaries. Notifications do
	// not end prose, and an event without a source never closes other Agents.
	switch ev.Type {
	case "tool_call", "tool_result", "ask_pending", "ask_resolved", "proposed_plan", "subagent_settled", "agent_guidance_delivered":
		e.closeOpenContentFor(contentSource)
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
		e.closeReasoning(contentSource)
		e.collectTextDelta(readString(data, "content"), meta, readString(data, "display_segment_id"), contentSource)
	case "thinking":
		e.closeText(contentSource)
		e.collectReasoningDelta(readString(data, "content"), meta, readString(data, "display_segment_id"), contentSource)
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
		e.collectReasoningDelta(readString(data, "content"), meta, "", contentSource)
	case "interactive_turn_persisted":
		e.closeOpenContent()
		payload := cloneMap(data)
		if e.replayAttachment {
			payload["replayed"] = true
		}
		e.emit(EventTurnEvent, TurnEventPayload{Event: "interactive_turn_persisted", Data: payload})
	case "tool_call":
		e.collectToolCall(data, meta)
	case "tool_args_delta":
		e.collectToolArgsDelta(data)
	case "tool_started":
		e.collectToolStarted(data, meta)
	case "tool_result":
		e.collectToolResult(data, meta)
	case "ask_pending", "ask_resolved":
		askID := firstNonEmpty(readString(data, "id"), eventID(data, "ask"))
		status := normalizeItemStatus(readString(data, "status"))
		if status == "" && ev.Type == "ask_pending" {
			status = StatusRunning
		}
		e.emit(EventItemUpsert, Item{
			ID:        askItemID(askID),
			Kind:      KindAsk,
			Status:    status,
			Streaming: strings.EqualFold(strings.TrimSpace(readString(data, "status")), "pending") || ev.Type == "ask_pending",
			Data:      data,
			Metadata:  meta,
		})
	case "workspace_change", "snapshot_updated":
		e.emit(EventTurnEvent, TurnEventPayload{Event: "workspace_change", Data: data})
	case "context_compaction":
		status := normalizeItemStatus(readString(data, "status"))
		if status == "" {
			status = StatusRunning
		}
		e.emit(EventItemUpsert, Item{
			ID:        eventID(data, "context-compaction"),
			Kind:      KindContextCompaction,
			Text:      firstNonEmpty(readString(data, "content"), readString(data, "message")),
			Status:    status,
			Streaming: status == StatusRunning,
			Data:      data,
			Metadata:  meta,
		})
	case "todo_updated":
		// Native already supplies an inspectable Todo tool card. Provider plans
		// have no host tool call, so only those need a separate display snapshot.
		if data["runtime_managed"] != true {
			return
		}
		e.emit(EventItemUpsert, Item{
			ID:       eventID(data, "todo"),
			Kind:     KindTodo,
			Status:   StatusSuccess,
			Data:     data,
			Metadata: meta,
		})
	case "interactive_image":
		e.emit(EventItemUpsert, Item{
			ID:       eventID(data, "interactive-image"),
			Kind:     KindInteractiveImage,
			ToolName: firstNonEmpty(readString(data, "name"), "generate_interactive_image"),
			Text:     firstNonEmpty(readString(data, "content"), readString(data, "message")),
			Status:   normalizeItemStatus(readString(data, "status")),
			Data:     data,
			Metadata: meta,
		})
	case "proposed_plan":
		status := normalizeItemStatus(readString(data, "status"))
		e.emit(EventItemUpsert, Item{
			ID:        eventID(data, "proposed-plan"),
			Kind:      KindProposedPlan,
			Text:      firstNonEmpty(readString(data, "content"), readString(data, "message")),
			Status:    status,
			Streaming: status == StatusRunning,
			Data:      data,
			Metadata:  meta,
		})
	case "rule_roll":
		e.emit(EventItemUpsert, Item{
			ID:       eventID(data, "rule-roll"),
			Kind:     KindRuleRoll,
			Text:     firstNonEmpty(readString(data, "content"), readString(data, "message")),
			Data:     data,
			Metadata: meta,
		})
	case "token_usage":
		runID := readString(data, "run_id")
		subSession := readString(data, "subagent_session_id")
		id := tokenUsageItemID(readString(data, "id"), runID, subSession, eventID(data, "token-usage"))
		e.emit(EventItemUpsert, Item{
			ID:       id,
			Kind:     KindTokenUsage,
			Text:     readString(data, "content"),
			Data:     data,
			Metadata: meta,
		})
	case "execution_summary":
		runID := firstNonEmpty(readString(data, "run_id"), readString(data, "operation_id"))
		if runID != "" {
			if startedAt := e.runStarted[runID]; startedAt != "" && readString(data, "run_started_at") == "" {
				data["run_started_at"] = startedAt
			}
		}
		e.emit(EventItemUpsert, Item{
			ID:       executionSummaryItemID(runID, eventID(data, "execution-summary")),
			Kind:     KindExecutionSummary,
			Data:     data,
			Metadata: meta,
		})
	case "agent_cycle_started":
		e.emit(EventTurnEvent, TurnEventPayload{Event: "cycle_started", Data: data})
		runID := readString(data, "run_id")
		runStartedAt := readString(data, "run_started_at")
		if runID != "" && runStartedAt != "" {
			e.runStarted[runID] = runStartedAt
			e.emit(EventItemUpsert, Item{
				ID:       executionSummaryItemID(runID, "execution_summary:"+runID),
				Kind:     KindExecutionSummary,
				Data:     map[string]any{"run_id": runID, "run_started_at": runStartedAt},
				Metadata: &ItemMetadata{RunID: runID},
			})
		}
	case "agent_guidance_delivered":
		if msg := readString(data, "message"); msg != "" {
			userMeta := itemMetadataFromData(data)
			e.emit(EventItemUpsert, Item{
				ID:       eventID(data, "guidance"),
				Kind:     KindUser,
				Text:     msg,
				Metadata: userMeta,
			})
		}
	case "agent_output_committed":
		messageID := strings.TrimSpace(readString(data, "message_id"))
		runID := strings.TrimSpace(readString(data, "run_id"))
		if messageID != "" {
			targetID := ""
			if runID != "" {
				targetID = e.lastRootTextIDByRun[runID]
			}
			if targetID == "" {
				targetID = e.lastRootTextID
			}
			if targetID != "" {
				e.emit(EventItemPatch, ItemPatchPayload{
					ID: targetID,
					Metadata: &ItemMetadata{
						DisplayPhase:       "final",
						CanonicalMessageID: messageID,
					},
				})
			}
		}
	case "model_retry":
		discardIDs := readStringSlice(data["discard_ids"])
		retryInfo := map[string]any{
			"attempt":      data["attempt"],
			"max_attempts": data["max_attempts"],
			"delay_ms":     data["delay_ms"],
			"output_state": readString(data, "output_state"),
		}
		// Close retracted segments locally so future deltas open cleanly.
		if len(discardIDs) > 0 {
			discardSet := make(map[string]bool, len(discardIDs))
			for _, id := range discardIDs {
				discardSet[id] = true
			}
			for src, id := range e.textIDs {
				if discardSet[id] {
					delete(e.textIDs, src)
				}
			}
			for src, id := range e.reasonIDs {
				if discardSet[id] {
					delete(e.reasonIDs, src)
				}
			}
			for toolKey, st := range e.activeTools {
				if discardSet[st.callID] || discardSet[st.itemID] {
					delete(e.activeTools, toolKey)
				}
			}
		}
		e.emit(EventItemRetract, ItemRetractPayload{IDs: discardIDs, Retry: retryInfo})
	case "subagent_settled":
		e.emit(EventItemUpsert, Item{
			ID:       eventID(data, "subagent_settled"),
			Kind:     KindSubAgentStatus,
			Status:   normalizeItemStatus(readString(data, "status")),
			Data:     data,
			Metadata: meta,
		})
	case "goal_evaluation_failed":
		e.emit(EventTurnEvent, TurnEventPayload{Event: "goal_evaluation_failed", Data: data})
	case "runtime_recovery_required":
		e.emit(EventTurnEvent, TurnEventPayload{Event: "recovery_required", Data: data})
	case "task_rehydrate_required":
		e.emit(EventTurnEvent, TurnEventPayload{Event: "rehydrate_required", Data: data})
	case "error":
		e.closeOpenContent()
		diagnostic := ev.WithErrorDiagnostics(e.requestID, "")
		diagData, _ := diagnostic.Data.(map[string]any)
		if diagData == nil {
			diagData = cloneMap(data)
		}
		diagData["terminal"] = true
		e.emit(EventTurnEvent, TurnEventPayload{Event: "error", Data: diagData})
	case "aborted":
		e.closeOpenContent()
		reason := firstNonEmpty(readString(data, "reason"), "user cancelled")
		abortData := cloneMap(data)
		abortData["reason"] = reason
		e.emit(EventTurnEvent, TurnEventPayload{Event: "aborted", Data: abortData})
		if reason == agentrun.AbortReasonUserRequested {
			e.settlePendingToolsCancelled()
			e.emit(EventTurnDone, TurnDonePayload{Reason: "stop"})
			e.finished = true
			return
		}
		e.settlePendingToolsError()
		e.emit(EventTurnDone, TurnDonePayload{Reason: reason})
		e.finished = true
	case "suspended":
		e.closeOpenContent()
		e.emit(EventTurnEvent, TurnEventPayload{Event: "suspended", Data: data})
		e.emit(EventTurnDone, TurnDonePayload{Reason: "suspended"})
		e.finished = true
	case "done":
		e.closeOpenContent()
		e.settlePendingToolsError()
		e.emit(EventTurnDone, TurnDonePayload{Reason: "stop"})
		e.finished = true
	default:
		if code := readString(data, "code"); code == "agent_runtime.goal_evaluation_failed" {
			e.emit(EventTurnEvent, TurnEventPayload{Event: "goal_evaluation_failed", Data: data})
			return
		} else if code == "agent_runtime.recovery_required" {
			e.emit(EventTurnEvent, TurnEventPayload{Event: "recovery_required", Data: data})
			return
		} else if code == "agent_stream.rehydrate_required" {
			e.emit(EventTurnEvent, TurnEventPayload{Event: "rehydrate_required", Data: data})
			return
		}
		// Only emit visible activity items when explicit presentation content is present.
		if content := readString(data, "content"); content != "" {
			payload := cloneMap(data)
			payload["event"] = ev.Type
			status := normalizeItemStatus(readString(data, "status"))
			e.emit(EventItemUpsert, Item{
				ID:        eventID(data, ev.Type),
				Kind:      KindActivity,
				Text:      content,
				Status:    status,
				Streaming: status == StatusRunning,
				Data:      payload,
				Metadata:  meta,
			})
		}
	}
}

func (e *StreamEncoder) collectTextDelta(delta string, meta *ItemMetadata, segmentID, source string) {
	if delta == "" {
		return
	}
	if current := e.textIDs[source]; current != "" && segmentID != "" && current != segmentID {
		e.closeText(source)
	}
	if e.textIDs[source] == "" {
		if segmentID != "" {
			e.textIDs[source] = segmentID
		} else {
			e.textSeq++
			e.textIDs[source] = fmt.Sprintf("text-%d", e.textSeq)
		}
	}
	id := e.textIDs[source]
	if meta == nil || !meta.SubAgent {
		e.lastRootTextID = id
		if meta != nil && strings.TrimSpace(meta.RunID) != "" {
			e.lastRootTextIDByRun[strings.TrimSpace(meta.RunID)] = id
		}
	}
	e.emit(EventItemDelta, ItemDeltaPayload{
		ID:        id,
		Kind:      KindAssistant,
		TextDelta: delta,
		Metadata:  meta,
	})
}

func (e *StreamEncoder) collectReasoningDelta(delta string, meta *ItemMetadata, segmentID, source string) {
	if delta == "" {
		return
	}
	if current := e.reasonIDs[source]; current != "" && segmentID != "" && current != segmentID {
		e.closeReasoning(source)
	}
	if e.reasonIDs[source] == "" {
		if segmentID != "" {
			e.reasonIDs[source] = segmentID
		} else {
			e.reasonSeq++
			e.reasonIDs[source] = fmt.Sprintf("reasoning-%d", e.reasonSeq)
		}
	}
	e.emit(EventItemDelta, ItemDeltaPayload{
		ID:        e.reasonIDs[source],
		Kind:      KindReasoning,
		TextDelta: delta,
		Metadata:  meta,
	})
}

func (e *StreamEncoder) closeOpenContent() {
	for _, source := range sortedContentSources(e.textIDs) {
		e.closeText(source)
	}
	for _, source := range sortedContentSources(e.reasonIDs) {
		e.closeReasoning(source)
	}
}

func (e *StreamEncoder) closeOpenContentFor(source string) {
	e.closeText(source)
	e.closeReasoning(source)
}

func (e *StreamEncoder) closeText(source string) {
	id := e.textIDs[source]
	if id == "" {
		return
	}
	delete(e.textIDs, source)
	e.emit(EventItemComplete, ItemCompletePayload{ID: id, Kind: KindAssistant})
}

func (e *StreamEncoder) closeReasoning(source string) {
	id := e.reasonIDs[source]
	if id == "" {
		return
	}
	delete(e.reasonIDs, source)
	e.emit(EventItemComplete, ItemCompletePayload{ID: id, Kind: KindReasoning})
}

func (e *StreamEncoder) ensureToolState(data map[string]any, meta *ItemMetadata) *activeToolState {
	callID := toolCallID(data, &e.toolSeq)
	st := e.activeTools[callID]
	runID := readString(data, "run_id")
	toolName := firstNonEmpty(readString(data, "name"), "unknown_tool")
	if st == nil {
		st = &activeToolState{
			itemID:   toolItemID(runID, callID),
			callID:   callID,
			name:     toolName,
			runID:    runID,
			metadata: cloneItemMetadata(meta),
		}
		e.activeTools[callID] = st
	} else {
		if st.name == "" || st.name == "unknown_tool" {
			if name := readString(data, "name"); name != "" {
				st.name = name
			}
		}
		if meta != nil {
			st.metadata = mergeItemMetadata(st.metadata, meta)
		}
	}
	return st
}

func (e *StreamEncoder) collectToolCall(data map[string]any, meta *ItemMetadata) {
	callID := toolCallID(data, &e.toolSeq)
	_, existed := e.activeTools[callID]
	st := e.ensureToolState(data, meta)
	args := readString(data, "args")
	if !existed {
		if args != "" {
			st.inputBuilder.WriteString(args)
		}
		e.emit(EventItemUpsert, Item{
			ID:         st.itemID,
			Kind:       KindTool,
			Status:     StatusRunning,
			Streaming:  true,
			ToolCallID: st.callID,
			ToolName:   st.name,
			InputText:  st.inputBuilder.String(),
			Metadata:   cloneItemMetadata(st.metadata),
		})
		return
	}
	if args != "" {
		st.inputBuilder.WriteString(args)
		e.emit(EventItemDelta, ItemDeltaPayload{
			ID:         st.itemID,
			Kind:       KindTool,
			ToolCallID: st.callID,
			ToolName:   st.name,
			InputDelta: args,
			Metadata:   meta,
		})
	}
}

func (e *StreamEncoder) collectToolArgsDelta(data map[string]any) {
	delta := readString(data, "delta")
	if delta == "" {
		return
	}
	st := e.ensureToolState(data, itemMetadataFromData(data))
	st.inputBuilder.WriteString(delta)
	e.emit(EventItemDelta, ItemDeltaPayload{
		ID:         st.itemID,
		Kind:       KindTool,
		ToolCallID: st.callID,
		ToolName:   st.name,
		InputDelta: delta,
	})
}

func (e *StreamEncoder) collectToolStarted(data map[string]any, meta *ItemMetadata) {
	st := e.ensureToolState(data, meta)
	if st.inputSettled {
		return
	}
	st.inputSettled = true
	rawInput := st.inputBuilder.String()
	e.emit(EventItemUpsert, Item{
		ID:         st.itemID,
		Kind:       KindTool,
		Status:     StatusRunning,
		Streaming:  false,
		ToolCallID: st.callID,
		ToolName:   st.name,
		InputText:  rawInput,
		Input:      parseJSONValue(rawInput),
		Metadata:   cloneItemMetadata(st.metadata),
	})
}

func (e *StreamEncoder) collectToolResult(data map[string]any, meta *ItemMetadata) {
	st := e.ensureToolState(data, meta)
	rawInput := st.inputBuilder.String()
	output := readString(data, "content")
	rawStatus := strings.ToLower(strings.TrimSpace(readString(data, "status")))

	item := Item{
		ID:         st.itemID,
		Kind:       KindTool,
		Streaming:  false,
		ToolCallID: st.callID,
		ToolName:   st.name,
		InputText:  rawInput,
		Input:      parseJSONValue(rawInput),
		Metadata:   cloneItemMetadata(st.metadata),
	}
	if truncated, ok := data["display_truncated"].(bool); ok {
		item.DisplayTruncated = truncated
	}
	if illustration, ok := data["illustration"]; ok && illustration != nil {
		item.Illustration = illustration
	}
	switch rawStatus {
	case "", "success":
		item.Status = StatusSuccess
		item.Output = output
	case "cancelled":
		item.Status = StatusCancelled
		item.Output = output
	case "error", "blocked", "skipped":
		item.Status = StatusError
		item.ErrorText = firstNonEmpty(
			output,
			readString(data, "synthetic_reason"),
			"Tool execution did not complete",
		)
	default:
		item.Status = StatusError
		item.ErrorText = firstNonEmpty(
			output,
			"Unknown tool result status: "+rawStatus,
		)
	}
	delete(e.activeTools, st.callID)
	e.emit(EventItemUpsert, item)

	if data["interactive_image"] != nil || data["interactive_image_error"] != nil {
		e.emit(EventItemUpsert, Item{
			ID:       firstNonEmpty(readString(data, "id"), "interactive-image:"+st.callID),
			Kind:     KindInteractiveImage,
			ToolName: st.name,
			Text:     output,
			Status:   item.Status,
			Data:     data,
			Metadata: cloneItemMetadata(st.metadata),
		})
	}
}

func (e *StreamEncoder) settlePendingToolsCancelled() {
	for _, callID := range sortedToolKeys(e.activeTools) {
		st := e.activeTools[callID]
		rawInput := st.inputBuilder.String()
		e.emit(EventItemUpsert, Item{
			ID:         st.itemID,
			Kind:       KindTool,
			Status:     StatusCancelled,
			Streaming:  false,
			ToolCallID: st.callID,
			ToolName:   firstNonEmpty(st.name, "unknown_tool"),
			InputText:  rawInput,
			Input:      parseJSONValue(rawInput),
			Output:     "",
			Metadata:   cloneItemMetadata(st.metadata),
		})
		delete(e.activeTools, callID)
	}
}

func (e *StreamEncoder) settlePendingToolsError() {
	for _, callID := range sortedToolKeys(e.activeTools) {
		st := e.activeTools[callID]
		rawInput := st.inputBuilder.String()
		e.emit(EventItemUpsert, Item{
			ID:         st.itemID,
			Kind:       KindTool,
			Status:     StatusError,
			Streaming:  false,
			ToolCallID: st.callID,
			ToolName:   firstNonEmpty(st.name, "unknown_tool"),
			InputText:  rawInput,
			Input:      parseJSONValue(rawInput),
			ErrorText:  "Tool stream ended before a result was received / 工具流结束时尚未收到结果",
			Metadata:   cloneItemMetadata(st.metadata),
		})
		delete(e.activeTools, callID)
	}
}

func sortedToolKeys(m map[string]*activeToolState) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func sortedContentSources(streams map[string]string) []string {
	sources := make([]string, 0, len(streams))
	for source := range streams {
		sources = append(sources, source)
	}
	sort.Strings(sources)
	return sources
}

func contentSourceKey(data map[string]any) string {
	if sessionID := readString(data, "subagent_session_id"); sessionID != "" {
		return "subagent:" + sessionID
	}
	runID := readString(data, "run_id")
	agentName := readString(data, "agent_name")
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
	if value, ok := data["index"].(float64); ok {
		return fmt.Sprintf("index:%d", int(value))
	}
	*seq++
	return fmt.Sprintf("tool-%d", *seq)
}

func eventID(data map[string]any, fallback string) string {
	if id := readString(data, "id"); id != "" {
		return id
	}
	subAgentSessionID := readString(data, "subagent_session_id")
	if runID := readString(data, "run_id"); runID != "" {
		if subAgentSessionID != "" {
			return fallback + "-" + runID + "-" + subAgentSessionID
		}
		return fallback + "-" + runID
	}
	if subAgentSessionID != "" {
		return fallback + "-" + subAgentSessionID
	}
	return fallback
}

func itemMetadataFromData(data map[string]any) *ItemMetadata {
	if len(data) == 0 {
		return nil
	}
	meta := &ItemMetadata{
		CreatedAt:          readString(data, "created_at"),
		DisplayRole:        readString(data, "display_role"),
		DisplayPhase:       readString(data, "display_phase"),
		HistoryType:        readString(data, "history_type"),
		RunID:              readString(data, "run_id"),
		AgentCycle:         readInt(data, "agent_cycle"),
		DisplaySegmentID:   readString(data, "display_segment_id"),
		CanonicalMessageID: readString(data, "canonical_message_id"),
		AgentKind:          readString(data, "agent_kind"),
		AgentName:          readString(data, "agent_name"),
		RootAgentName:      readString(data, "root_agent_name"),
		RunPath:            readStringSlice(data["run_path"]),
		SubAgent:           data["subagent"] == true,
		SubAgentSessionID:  readString(data, "subagent_session_id"),
		SubAgentType:       readString(data, "subagent_type"),
		ProviderCallID:     readString(data, "provider_call_id"),
		ParentCallID:       readString(data, "parent_call_id"),
		TurnID:             readString(data, "turn_id"),
		NavigationTurnID:   readString(data, "navigation_turn_id"),
		TurnVersions:       data["turn_versions"],
	}
	if _, hasIdx := data["turn_version_index"]; hasIdx {
		idx := readInt(data, "turn_version_index")
		meta.TurnVersionIndex = &idx
	}
	if rawTP, ok := data["tool_presentation"]; ok && rawTP != nil {
		if tp := decodeToolPresentation(rawTP); tp != nil {
			meta.ToolPresentation = tp
		}
	}
	if rawRefs, ok := data["user_references"]; ok && rawRefs != nil {
		meta.UserReferences = decodeUserReferences(rawRefs)
	}
	if rawAttachments, ok := data["attachments"]; ok && rawAttachments != nil {
		meta.Attachments = decodeAttachmentDescriptors(rawAttachments)
	}
	if meta.isEmpty() {
		return nil
	}
	return meta
}

func mergeItemMetadata(base, next *ItemMetadata) *ItemMetadata {
	if base == nil {
		return cloneItemMetadata(next)
	}
	if next == nil {
		return base
	}
	merged := cloneItemMetadata(base)
	if next.CreatedAt != "" {
		merged.CreatedAt = next.CreatedAt
	}
	if next.DisplayRole != "" {
		merged.DisplayRole = next.DisplayRole
	}
	if next.DisplayPhase != "" {
		merged.DisplayPhase = next.DisplayPhase
	}
	if next.HistoryType != "" {
		merged.HistoryType = next.HistoryType
	}
	if next.RunID != "" {
		merged.RunID = next.RunID
	}
	if next.AgentCycle != 0 {
		merged.AgentCycle = next.AgentCycle
	}
	if next.DisplaySegmentID != "" {
		merged.DisplaySegmentID = next.DisplaySegmentID
	}
	if next.CanonicalMessageID != "" {
		merged.CanonicalMessageID = next.CanonicalMessageID
	}
	if next.AgentKind != "" {
		merged.AgentKind = next.AgentKind
	}
	if next.AgentName != "" {
		merged.AgentName = next.AgentName
	}
	if next.RootAgentName != "" {
		merged.RootAgentName = next.RootAgentName
	}
	if len(next.RunPath) > 0 {
		merged.RunPath = append([]string(nil), next.RunPath...)
	}
	if next.SubAgent {
		merged.SubAgent = true
	}
	if next.SubAgentSessionID != "" {
		merged.SubAgentSessionID = next.SubAgentSessionID
	}
	if next.SubAgentType != "" {
		merged.SubAgentType = next.SubAgentType
	}
	if next.ProviderCallID != "" {
		merged.ProviderCallID = next.ProviderCallID
	}
	if next.ParentCallID != "" {
		merged.ParentCallID = next.ParentCallID
	}
	if next.TurnID != "" {
		merged.TurnID = next.TurnID
	}
	if next.NavigationTurnID != "" {
		merged.NavigationTurnID = next.NavigationTurnID
	}
	if next.TurnVersions != nil {
		merged.TurnVersions = next.TurnVersions
	}
	if next.TurnVersionIndex != nil {
		v := *next.TurnVersionIndex
		merged.TurnVersionIndex = &v
	}
	if len(next.UserReferences) > 0 {
		merged.UserReferences = append([]appsvc.AgentSessionUserMessageReference(nil), next.UserReferences...)
	}
	if next.ToolPresentation != nil {
		tp := *next.ToolPresentation
		merged.ToolPresentation = &tp
	}
	if len(next.Attachments) > 0 {
		merged.Attachments = append([]agentattachment.Descriptor(nil), next.Attachments...)
	}
	return merged
}

func decodeToolPresentation(value any) *agenttool.ToolPresentation {
	switch v := value.(type) {
	case agenttool.ToolPresentation:
		if norm, err := v.Normalize(); err == nil {
			return &norm
		}
	case *agenttool.ToolPresentation:
		if v != nil {
			if norm, err := v.Normalize(); err == nil {
				return &norm
			}
		}
	default:
		raw, err := json.Marshal(value)
		if err != nil {
			return nil
		}
		var tp agenttool.ToolPresentation
		if err := json.Unmarshal(raw, &tp); err == nil {
			if norm, err := tp.Normalize(); err == nil {
				return &norm
			}
		}
	}
	return nil
}

func decodeUserReferences(value any) []appsvc.AgentSessionUserMessageReference {
	if refs, ok := value.([]appsvc.AgentSessionUserMessageReference); ok {
		return append([]appsvc.AgentSessionUserMessageReference(nil), refs...)
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	var refs []appsvc.AgentSessionUserMessageReference
	if err := json.Unmarshal(raw, &refs); err != nil {
		return nil
	}
	return refs
}

func decodeAttachmentDescriptors(value any) []agentattachment.Descriptor {
	if descs, ok := value.([]agentattachment.Descriptor); ok {
		return append([]agentattachment.Descriptor(nil), descs...)
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	var descs []agentattachment.Descriptor
	if err := json.Unmarshal(raw, &descs); err != nil {
		return nil
	}
	return descs
}

func eventDataMap(data any) map[string]any {
	if data == nil {
		return map[string]any{}
	}
	if value, ok := data.(map[string]any); ok {
		return cloneMap(value)
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return map[string]any{}
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return map[string]any{}
	}
	return out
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

func readInt(data map[string]any, key string) int {
	value, ok := data[key]
	if !ok || value == nil {
		return 0
	}
	switch v := value.(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	default:
		return 0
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

func cloneMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}
