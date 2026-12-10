package agentui

import (
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"

	agentrun "denova/internal/agents/run"
	appsvc "denova/internal/app"
)

// StreamEncoder writes Agent events using the AI SDK UI message stream
// protocol. It only translates display transport; model context remains owned
// by the existing Go Agent runtime.
type StreamEncoder struct {
	w         io.Writer
	requestID string

	started  bool
	finished bool

	// Root and SubAgent content can interleave during child execution. Each
	// source therefore owns its open AI SDK content segments independently.
	textIDs       map[string]string
	textSeq       int
	reasonIDs     map[string]string
	reasonSeq     int
	toolSeq       int
	toolInputs    map[string]*strings.Builder
	startedTool   map[string]string
	availableTool map[string]bool
}

func NewStreamEncoder(w io.Writer, requestID string) *StreamEncoder {
	return &StreamEncoder{
		w:             w,
		requestID:     strings.TrimSpace(requestID),
		textIDs:       make(map[string]string),
		reasonIDs:     make(map[string]string),
		toolInputs:    make(map[string]*strings.Builder),
		startedTool:   make(map[string]string),
		availableTool: make(map[string]bool),
	}
}

func (e *StreamEncoder) WriteEvent(ev appsvc.AgentEvent) error {
	if e.finished {
		return nil
	}
	if err := e.ensureStarted(ev); err != nil {
		return err
	}
	data := eventDataMap(ev.Data)
	meta := providerMetadataFromData(data)
	contentSource := contentSourceKey(data)
	// Match the durable display recorder's segment boundaries. Notifications
	// do not end prose, and an event without a source never closes other Agents.
	switch ev.Type {
	case "tool_call", "tool_result", "ask_pending", "ask_resolved", "proposed_plan", "subagent_settled", "agent_guidance_delivered":
		if err := e.closeOpenContentFor(contentSource); err != nil {
			return err
		}
	case "token_usage", "execution_summary", "agent_output_committed":
		if err := e.closeOpenContent(); err != nil {
			return err
		}
	case "context_compaction":
		status := readString(data, "status")
		if data["runtime_managed"] == true && (status == "completed" || status == "failed") {
			if err := e.closeOpenContent(); err != nil {
				return err
			}
		}
	}

	switch ev.Type {
	case "chunk":
		if err := e.closeReasoning(contentSource); err != nil {
			return err
		}
		return e.writeTextDelta(readString(data, "content"), meta, readString(data, "display_segment_id"), contentSource)
	case "thinking":
		if err := e.closeText(contentSource); err != nil {
			return err
		}
		return e.writeReasoningDelta(readString(data, "content"), meta, readString(data, "display_segment_id"), contentSource)
	case "tool_call":
		return e.writeToolCall(data, meta)
	case "tool_args_delta":
		return e.writeToolArgsDelta(data)
	case "tool_started":
		return e.writeToolStarted(data, meta)
	case "tool_result":
		if err := e.writeToolResult(data, meta); err != nil {
			return err
		}
		if data["interactive_image"] != nil || data["interactive_image_error"] != nil {
			return e.writeData(DataTypeInteractiveImage, eventID(data, "interactive-image"), data)
		}
		return nil
	case "ask_pending", "ask_resolved":
		return e.writeData(DataTypeAsk, eventID(data, "ask"), data)
	case "workspace_change", "snapshot_updated":
		return e.writeData(DataTypeWorkspaceChange, eventID(data, "workspace-change"), data)
	case "context_compaction":
		return e.writeData(DataTypeContextCompaction, eventID(data, "context-compaction"), data)
	case "todo_updated":
		// Native already supplies an inspectable Todo tool card. Provider plans
		// have no host tool call, so only those need a separate display snapshot.
		if data["runtime_managed"] != true {
			return nil
		}
		return e.writeData(DataTypeTodo, eventID(data, "todo"), data)
	case "interactive_image":
		return e.writeData(DataTypeInteractiveImage, eventID(data, "interactive-image"), data)
	case "proposed_plan":
		return e.writeData(DataTypeProposedPlan, eventID(data, "proposed-plan"), data)
	case "rule_roll":
		return e.writeData(DataTypeRuleRoll, eventID(data, "rule-roll"), data)
	case "token_usage":
		return e.writeData(DataTypeTokenUsage, eventID(data, "token-usage"), data)
	case "execution_summary":
		return e.writeData(DataTypeExecutionSummary, eventID(data, "execution-summary"), data)
	case "error":
		if err := e.closeOpenContent(); err != nil {
			return err
		}
		diagnostic := ev.WithErrorDiagnostics(e.requestID, "")
		data = diagnostic.Data.(map[string]any)
		data["terminal"] = true
		if err := e.writeData(DataTypeError, eventID(data, "error"), data); err != nil {
			return err
		}
		message := firstNonEmpty(readString(data, "message"), readString(data, "error"), "Agent request failed")
		return e.writeChunk(map[string]any{"type": "error", "errorText": message})
	case "aborted":
		if err := e.closeOpenContent(); err != nil {
			return err
		}
		reason := firstNonEmpty(readString(data, "reason"), "user cancelled")
		if reason == agentrun.AbortReasonUserRequested {
			if err := e.settlePendingToolsCancelled(); err != nil {
				return err
			}
			return e.Finish("stop")
		}
		return e.writeChunk(map[string]any{"type": "abort", "reason": reason})
	case "suspended":
		if err := e.writeData(DataTypeActivity, eventID(data, "suspended"), map[string]any{"event": "suspended"}); err != nil {
			return err
		}
		return e.Finish("stop")
	case "done":
		return e.Finish("stop")
	default:
		payload := cloneMap(data)
		payload["event"] = ev.Type
		return e.writeData(DataTypeActivity, eventID(data, ev.Type), payload)
	}
}

func (e *StreamEncoder) Finish(reason string) error {
	if e.finished {
		return nil
	}
	if err := e.closeOpenContent(); err != nil {
		return err
	}
	if err := e.settlePendingTools(); err != nil {
		return err
	}
	if err := e.writeChunk(map[string]any{"type": "finish", "finishReason": firstNonEmpty(reason, "stop")}); err != nil {
		return err
	}
	if _, err := fmt.Fprint(e.w, "data: [DONE]\n\n"); err != nil {
		return err
	}
	e.finished = true
	return nil
}

func (e *StreamEncoder) ensureStarted(ev appsvc.AgentEvent) error {
	if e.started {
		return nil
	}
	data := eventDataMap(ev.Data)
	start := map[string]any{
		"type":      "start",
		"messageId": eventID(data, "assistant"),
	}
	if metadata := messageMetadataFromData(data); len(metadata) > 0 {
		start["messageMetadata"] = metadata
	}
	e.started = true
	return e.writeChunk(start)
}

func (e *StreamEncoder) writeTextDelta(delta string, providerMetadata map[string]any, segmentID, source string) error {
	if delta == "" {
		return nil
	}
	if current := e.textIDs[source]; current != "" && segmentID != "" && current != segmentID {
		if err := e.closeText(source); err != nil {
			return err
		}
	}
	if e.textIDs[source] == "" {
		if segmentID != "" {
			e.textIDs[source] = segmentID
		} else {
			e.textSeq++
			e.textIDs[source] = fmt.Sprintf("text-%d", e.textSeq)
		}
		start := map[string]any{"type": "text-start", "id": e.textIDs[source]}
		if len(providerMetadata) > 0 {
			start["providerMetadata"] = providerMetadata
		}
		if err := e.writeChunk(start); err != nil {
			return err
		}
	}
	chunk := map[string]any{"type": "text-delta", "id": e.textIDs[source], "delta": delta}
	if len(providerMetadata) > 0 {
		chunk["providerMetadata"] = providerMetadata
	}
	return e.writeChunk(chunk)
}

func (e *StreamEncoder) writeReasoningDelta(delta string, providerMetadata map[string]any, segmentID, source string) error {
	if delta == "" {
		return nil
	}
	if current := e.reasonIDs[source]; current != "" && segmentID != "" && current != segmentID {
		if err := e.closeReasoning(source); err != nil {
			return err
		}
	}
	if e.reasonIDs[source] == "" {
		if segmentID != "" {
			e.reasonIDs[source] = segmentID
		} else {
			e.reasonSeq++
			e.reasonIDs[source] = fmt.Sprintf("reasoning-%d", e.reasonSeq)
		}
		start := map[string]any{"type": "reasoning-start", "id": e.reasonIDs[source]}
		if len(providerMetadata) > 0 {
			start["providerMetadata"] = providerMetadata
		}
		if err := e.writeChunk(start); err != nil {
			return err
		}
	}
	chunk := map[string]any{"type": "reasoning-delta", "id": e.reasonIDs[source], "delta": delta}
	if len(providerMetadata) > 0 {
		chunk["providerMetadata"] = providerMetadata
	}
	return e.writeChunk(chunk)
}

func (e *StreamEncoder) closeOpenContent() error {
	for _, source := range sortedContentSources(e.textIDs) {
		if err := e.closeText(source); err != nil {
			return err
		}
	}
	for _, source := range sortedContentSources(e.reasonIDs) {
		if err := e.closeReasoning(source); err != nil {
			return err
		}
	}
	return nil
}

func (e *StreamEncoder) closeOpenContentFor(source string) error {
	if err := e.closeText(source); err != nil {
		return err
	}
	return e.closeReasoning(source)
}

func (e *StreamEncoder) closeText(source string) error {
	id := e.textIDs[source]
	if id == "" {
		return nil
	}
	delete(e.textIDs, source)
	return e.writeChunk(map[string]any{"type": "text-end", "id": id})
}

func (e *StreamEncoder) closeReasoning(source string) error {
	id := e.reasonIDs[source]
	if id == "" {
		return nil
	}
	delete(e.reasonIDs, source)
	return e.writeChunk(map[string]any{"type": "reasoning-end", "id": id})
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

func (e *StreamEncoder) writeToolCall(data map[string]any, providerMetadata map[string]any) error {
	toolID := toolCallID(data, &e.toolSeq)
	toolName := firstNonEmpty(readString(data, "name"), "unknown_tool")
	if e.startedTool[toolID] == "" {
		chunk := map[string]any{
			"type":       "tool-input-start",
			"toolCallId": toolID,
			"toolName":   toolName,
			"dynamic":    true,
		}
		if len(providerMetadata) > 0 {
			chunk["providerMetadata"] = providerMetadata
		}
		if err := e.writeChunk(chunk); err != nil {
			return err
		}
		e.startedTool[toolID] = toolName
	}
	args := readString(data, "args")
	if args == "" {
		return nil
	}
	e.appendToolInput(toolID, args)
	return e.writeChunk(map[string]any{
		"type":           "tool-input-delta",
		"toolCallId":     toolID,
		"inputTextDelta": args,
	})
}

func (e *StreamEncoder) writeToolArgsDelta(data map[string]any) error {
	toolID := toolCallID(data, &e.toolSeq)
	delta := readString(data, "delta")
	if delta == "" {
		return nil
	}
	e.appendToolInput(toolID, delta)
	return e.writeChunk(map[string]any{
		"type":           "tool-input-delta",
		"toolCallId":     toolID,
		"inputTextDelta": delta,
	})
}

func (e *StreamEncoder) appendToolInput(toolID, delta string) {
	builder := e.toolInputs[toolID]
	if builder == nil {
		builder = &strings.Builder{}
		e.toolInputs[toolID] = builder
	}
	builder.WriteString(delta)
}

func (e *StreamEncoder) toolInputText(toolID string) string {
	if builder := e.toolInputs[toolID]; builder != nil {
		return builder.String()
	}
	return ""
}

func (e *StreamEncoder) writeToolStarted(data map[string]any, providerMetadata map[string]any) error {
	toolID := toolCallID(data, &e.toolSeq)
	toolName := firstNonEmpty(e.startedTool[toolID], readString(data, "name"), "unknown_tool")
	if e.startedTool[toolID] == "" {
		if err := e.writeToolCall(map[string]any{
			"id": toolID, "name": toolName,
		}, providerMetadata); err != nil {
			return err
		}
	}
	return e.writeToolInputAvailable(toolID, toolName, providerMetadata)
}

func (e *StreamEncoder) writeToolResult(data map[string]any, providerMetadata map[string]any) error {
	toolID := toolCallID(data, &e.toolSeq)
	toolName := firstNonEmpty(e.startedTool[toolID], readString(data, "name"), "unknown_tool")
	if e.startedTool[toolID] == "" {
		if err := e.writeToolCall(map[string]any{
			"id":   toolID,
			"name": toolName,
		}, providerMetadata); err != nil {
			return err
		}
	}
	if err := e.writeToolInputAvailable(toolID, toolName, providerMetadata); err != nil {
		return err
	}
	output := readString(data, "content")
	status := strings.ToLower(strings.TrimSpace(readString(data, "status")))
	chunk := map[string]any{
		"toolCallId": toolID,
		"dynamic":    true,
	}
	toolMetadata := map[string]any{"input_text": e.toolInputText(toolID)}
	switch status {
	case "", "success":
		chunk["type"] = "tool-output-available"
		chunk["output"] = output
	case "cancelled":
		chunk["type"] = "tool-output-available"
		chunk["output"] = output
		toolMetadata["status"] = "cancelled"
	case "error", "blocked", "skipped":
		chunk["type"] = "tool-output-error"
		chunk["errorText"] = firstNonEmpty(
			output,
			readString(data, "synthetic_reason"),
			"Tool execution did not complete / 工具执行未完成",
		)
	default:
		chunk["type"] = "tool-output-error"
		chunk["errorText"] = firstNonEmpty(
			output,
			"Unknown tool result status: "+status+" / 未知工具结果状态："+status,
		)
	}
	if len(providerMetadata) > 0 {
		chunk["providerMetadata"] = providerMetadata
	}
	if truncated, ok := data["display_truncated"].(bool); ok {
		toolMetadata["display_truncated"] = truncated
	}
	if illustration, ok := data["illustration"]; ok && illustration != nil {
		toolMetadata["illustration"] = illustration
	}
	chunk["toolMetadata"] = toolMetadata
	delete(e.toolInputs, toolID)
	delete(e.startedTool, toolID)
	delete(e.availableTool, toolID)
	return e.writeChunk(chunk)
}

func (e *StreamEncoder) writeToolInputAvailable(toolID, toolName string, providerMetadata map[string]any) error {
	if e.availableTool[toolID] {
		return nil
	}
	inputRaw := e.toolInputText(toolID)
	chunk := map[string]any{
		"type":         "tool-input-available",
		"toolCallId":   toolID,
		"toolName":     toolName,
		"input":        parseJSONValue(inputRaw),
		"dynamic":      true,
		"toolMetadata": map[string]any{"input_text": inputRaw},
	}
	if len(providerMetadata) > 0 {
		chunk["providerMetadata"] = providerMetadata
	}
	if err := e.writeChunk(chunk); err != nil {
		return err
	}
	e.availableTool[toolID] = true
	return nil
}

func (e *StreamEncoder) settlePendingToolsCancelled() error {
	for toolID, toolName := range e.startedTool {
		if err := e.writeToolInputAvailable(toolID, firstNonEmpty(toolName, "unknown_tool"), nil); err != nil {
			return err
		}
		if err := e.writeChunk(map[string]any{
			"type":         "tool-output-available",
			"toolCallId":   toolID,
			"output":       "",
			"dynamic":      true,
			"toolMetadata": map[string]any{"input_text": e.toolInputText(toolID), "status": "cancelled"},
		}); err != nil {
			return err
		}
		delete(e.toolInputs, toolID)
		delete(e.startedTool, toolID)
		delete(e.availableTool, toolID)
	}
	return nil
}

func (e *StreamEncoder) settlePendingTools() error {
	for toolID, toolName := range e.startedTool {
		if err := e.writeToolInputAvailable(toolID, firstNonEmpty(toolName, "unknown_tool"), nil); err != nil {
			return err
		}
		if err := e.writeChunk(map[string]any{
			"type":       "tool-output-error",
			"toolCallId": toolID,
			"errorText":  "Tool stream ended before a result was received / 工具流结束时尚未收到结果",
			"dynamic":    true,
		}); err != nil {
			return err
		}
		delete(e.toolInputs, toolID)
		delete(e.startedTool, toolID)
		delete(e.availableTool, toolID)
	}
	return nil
}

func (e *StreamEncoder) writeData(dataType, id string, data map[string]any) error {
	// AI SDK data chunks are strict objects: unlike text, reasoning, and tool
	// chunks, they do not accept providerMetadata. Agent display metadata stays
	// in data, where the client already reads run and presentation fields.
	return e.writeChunk(map[string]any{
		"type": dataType,
		"id":   id,
		"data": data,
	})
}

func (e *StreamEncoder) writeChunk(chunk map[string]any) error {
	raw, err := json.Marshal(chunk)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(e.w, "data: %s\n\n", raw)
	return err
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

func providerMetadataFromData(data map[string]any) map[string]any {
	meta := messageMetadataFromData(data)
	if segmentID := readString(data, "display_segment_id"); segmentID != "" {
		if meta == nil {
			meta = map[string]any{}
		}
		meta["display_segment_id"] = segmentID
	}
	if len(meta) == 0 {
		return nil
	}
	return map[string]any{"agent": meta}
}

func messageMetadataFromData(data map[string]any) map[string]any {
	keys := []string{
		"created_at",
		"display_role",
		"display_phase",
		"history_type",
		"run_id",
		"agent_cycle",
		"agent_kind",
		"agent_name",
		"root_agent_name",
		"run_path",
		"subagent",
		"subagent_session_id",
		"subagent_type",
		"provider_call_id",
		"parent_call_id",
		"turn_id",
		"navigation_turn_id",
		"turn_versions",
		"turn_version_index",
		"tool_presentation",
	}
	meta := map[string]any{}
	for _, key := range keys {
		if value, ok := data[key]; ok && !emptyValue(value) {
			meta[key] = value
		}
	}
	if len(meta) == 0 {
		return nil
	}
	return meta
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

func cloneMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}

func emptyValue(value any) bool {
	switch v := value.(type) {
	case nil:
		return true
	case string:
		return strings.TrimSpace(v) == ""
	case bool:
		return !v
	case []string:
		return len(v) == 0
	case []any:
		return len(v) == 0
	default:
		return false
	}
}
