package timeline

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	agentchat "denova/internal/agents/chat"
	agentconversation "denova/internal/agents/conversation"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/session"
)

type parsedSSEFrame struct {
	id    uint64
	event string
	data  map[string]any
}

func parseTimelineFrames(t *testing.T, raw string) []parsedSSEFrame {
	t.Helper()
	var frames []parsedSSEFrame
	for _, block := range strings.Split(raw, "\n\n") {
		block = strings.TrimSpace(block)
		if block == "" {
			continue
		}
		var frame parsedSSEFrame
		var dataLines []string
		for _, line := range strings.Split(block, "\n") {
			switch {
			case strings.HasPrefix(line, "id: "):
				id, err := strconv.ParseUint(strings.TrimPrefix(line, "id: "), 10, 64)
				if err != nil {
					t.Fatalf("invalid id line %q: %v", line, err)
				}
				frame.id = id
			case strings.HasPrefix(line, "event: "):
				frame.event = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				dataLines = append(dataLines, strings.TrimPrefix(line, "data: "))
			default:
				t.Fatalf("unexpected SSE line %q", line)
			}
		}
		if frame.event == "" {
			t.Fatalf("frame missing event: %q", block)
		}
		if err := json.Unmarshal([]byte(strings.Join(dataLines, "\n")), &frame.data); err != nil {
			t.Fatalf("invalid json frame %q: %v", block, err)
		}
		frames = append(frames, frame)
	}
	return frames
}

func TestProviderTodoSnapshotDoesNotReplaceNativeToolInspection(t *testing.T) {
	var out bytes.Buffer
	encoder := NewStreamEncoder(&out, "plan")
	for _, managed := range []bool{false, true} {
		if err := encoder.WriteEvent(agentrun.Event{Type: "todo_updated", Data: map[string]any{
			"schema": "agent.todo.v1", "items": []any{}, "runtime_managed": managed,
		}}); err != nil {
			t.Fatal(err)
		}
	}
	frames := parseTimelineFrames(t, out.String())
	if len(frames) != 1 || frames[0].event != EventItemUpsert || frames[0].data["kind"] != string(KindTodo) {
		t.Fatalf("unexpected todo frames: %+v", frames)
	}
}

func TestStreamEncoderMapsAgentEventsToTypedTimelineSSE(t *testing.T) {
	var out bytes.Buffer
	encoder := NewStreamEncoder(&out, "0198-stream-request")

	events := []agentrun.Event{
		{Type: "thinking", Data: map[string]any{
			"content":            "分析",
			"run_id":             "run-1",
			"display_segment_id": "run-1-thinking",
			"created_at":         "2026-07-08T12:00:00Z",
			"turn_id":            "turn-1",
		}},
		{Type: "chunk", Data: map[string]any{"content": "正文", "run_id": "run-1", "display_segment_id": "run-1-text"}},
		{Type: "tool_call", Data: map[string]any{"id": "tool-1", "run_id": "run-1", "name": "read", "args": `{"path"`, "tool_presentation": map[string]any{"call": "search", "result": "search"}}},
		{Type: "tool_args_delta", Data: map[string]any{"id": "tool-1", "delta": `:"a.md"}`}},
		{Type: "tool_started", Data: map[string]any{"id": "tool-1", "name": "read"}},
		{Type: "tool_result", Data: map[string]any{"id": "tool-1", "name": "read", "content": "ok", "display_truncated": true}},
		{Type: "workspace_change", Data: map[string]any{"id": "tool-change-1", "path": "chapters/ch01.md"}},
		{Type: "context_compaction", Data: map[string]any{"id": "ctx-1", "content": "压缩完成", "status": "completed"}},
		{Type: "token_usage", Data: map[string]any{"id": "usage-1", "total_tokens": 42}},
		{Type: "execution_summary", Data: map[string]any{"run_id": "run-1", "run_started_at": "2026-07-08T12:00:00Z", "run_finished_at": "2026-07-08T12:01:01Z", "duration_ms": 61_000, "status": "completed"}},
		{Type: "ask_pending", Data: map[string]any{"schema": "ask.pending.v1", "id": "ask-1", "status": "pending"}},
		{Type: "proposed_plan", Data: map[string]any{"id": "plan-1", "content": "执行计划"}},
		{Type: "rule_roll", Data: map[string]any{"id": "roll-1", "rule_roll": map[string]any{"label": "检定"}}},
		{Type: "tool_result", Data: map[string]any{
			"id": "tool-2", "name": "generate_interactive_image", "content": `{"schema":"interactive_image.v1"}`,
			"tool_presentation": map[string]any{"call": "image", "result": "interactive_media"},
			"interactive_image": map[string]any{"schema": "interactive_image.v1", "image_path": "assets/interactive/images/scene.png"},
		}},
		{Type: "error", Data: map[string]any{"message": "失败"}},
		{Type: "done", Data: map[string]any{}},
	}

	for i, event := range events {
		if err := encoder.WriteEventWithCursor(uint64(i+1), event); err != nil {
			t.Fatalf("WriteEvent(%s) failed: %v", event.Type, err)
		}
	}

	frames := parseTimelineFrames(t, out.String())
	if frames[len(frames)-1].event != EventTurnDone {
		t.Fatalf("last frame = %+v, want turn.done", frames[len(frames)-1])
	}

	// Verify monotonic cursor IDs and that tool_result preserved raw input_text & display_truncated.
	var lastCursor uint64
	foundToolResult := false
	foundErrorDiag := false
	foundWorkspaceChange := false
	for _, f := range frames {
		if f.id > 0 {
			if f.id <= lastCursor {
				t.Fatalf("non-monotonic cursor %d after %d", f.id, lastCursor)
			}
			lastCursor = f.id
		}
		if f.event == EventItemUpsert && f.data["kind"] == string(KindTool) && f.data["tool_call_id"] == "tool-1" && f.data["status"] == string(StatusSuccess) {
			foundToolResult = true
			if f.data["input_text"] != `{"path":"a.md"}` || f.data["display_truncated"] != true || f.data["output"] != "ok" {
				t.Fatalf("unexpected settled tool-1 frame: %+v", f.data)
			}
		}
		if f.event == EventTurnEvent && f.data["event"] == "error" {
			data, _ := f.data["data"].(map[string]any)
			if data["request_id"] == "0198-stream-request" && data["terminal"] == true {
				foundErrorDiag = true
			}
		}
		if f.event == EventTurnEvent && f.data["event"] == "workspace_change" {
			foundWorkspaceChange = true
		}
	}
	if !foundToolResult || !foundErrorDiag || !foundWorkspaceChange {
		t.Fatalf("missing expected frames: tool=%t error=%t ws=%t", foundToolResult, foundErrorDiag, foundWorkspaceChange)
	}
}

func TestStreamEncoderClosesTextAndPatchesCanonicalMessageIDOnCommit(t *testing.T) {
	var buf bytes.Buffer
	encoder := NewStreamEncoder(&buf, "req-1")
	if err := encoder.WriteEventWithCursor(1, agentrun.Event{
		Type: "chunk",
		Data: map[string]any{"content": "Hello", "run_id": "run-1", "agent_name": "assistant", "display_segment_id": "seg-1"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := encoder.WriteEventWithCursor(2, agentrun.Event{
		Type: "agent_output_committed",
		Data: map[string]any{"message_id": "agent-message-1", "run_id": "run-1", "agent_cycle": 1},
	}); err != nil {
		t.Fatal(err)
	}
	if err := encoder.WriteEventWithCursor(3, agentrun.Event{Type: "done", Data: map[string]any{}}); err != nil {
		t.Fatal(err)
	}

	frames := parseTimelineFrames(t, buf.String())
	if len(frames) != 4 || frames[0].event != EventItemDelta || frames[1].event != EventItemComplete || frames[2].event != EventItemPatch || frames[3].event != EventTurnDone {
		t.Fatalf("unexpected frame sequence: %+v", frames)
	}
	// Cursor 2 must only appear on the final frame (item.patch), NOT on item.complete.
	if frames[1].id != 0 || frames[2].id != 2 {
		t.Fatalf("cursor 2 placement wrong: complete.id=%d patch.id=%d", frames[1].id, frames[2].id)
	}
	meta, _ := frames[2].data["metadata"].(map[string]any)
	if frames[2].data["id"] != "seg-1" || meta["canonical_message_id"] != "agent-message-1" || meta["display_phase"] != "final" {
		t.Fatalf("unexpected commit patch payload: %+v", frames[2].data)
	}
}

func TestStreamEncoderSettlesCancelledToolsWithoutError(t *testing.T) {
	var out bytes.Buffer
	encoder := NewStreamEncoder(&out, "")
	for _, ev := range []agentrun.Event{
		{Type: "tool_call", Data: map[string]any{"id": "cancelled-result", "name": "read", "args": `{"path":"a.md"}`}},
		{Type: "tool_result", Data: map[string]any{"id": "cancelled-result", "name": "read", "status": "cancelled", "content": ""}},
		{Type: "tool_call", Data: map[string]any{"id": "aborted-pending", "name": "write", "args": `{"path":"b.md"}`}},
		{Type: "aborted", Data: map[string]any{"reason": agentrun.AbortReasonUserRequested}},
	} {
		if err := encoder.WriteEvent(ev); err != nil {
			t.Fatal(err)
		}
	}

	frames := parseTimelineFrames(t, out.String())
	cancelled := map[string]bool{}
	for _, f := range frames {
		if f.event == EventItemUpsert && f.data["kind"] == string(KindTool) {
			if f.data["status"] == string(StatusError) {
				t.Fatalf("cancelled tool emitted error status: %+v", f.data)
			}
			if f.data["status"] == string(StatusCancelled) {
				cancelled[f.data["tool_call_id"].(string)] = true
			}
		}
	}
	if !cancelled["cancelled-result"] || !cancelled["aborted-pending"] {
		t.Fatalf("cancelled tools = %#v, want both", cancelled)
	}
	if frames[len(frames)-1].event != EventTurnDone || frames[len(frames)-1].data["reason"] != "stop" {
		t.Fatalf("expected clean stop turn.done, got %+v", frames[len(frames)-1])
	}
}

func TestStreamSegmentsMatchHistoryAcrossInterleavedNotifications(t *testing.T) {
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	sess, err := store.GetOrCreate("stream-segments")
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	encoder := NewStreamEncoder(&out, "segments")
	projector := agentchat.NewPublicEventProjector(agentconversation.NewSessionConversation(sess), agentchat.ChatRequest{}, agentrun.Options{}, func(event agentrun.Event) {
		if err := encoder.WriteEvent(event); err != nil {
			t.Fatal(err)
		}
	})
	root := func(content string) map[string]any {
		return map[string]any{"run_id": "run", "agent_name": "root", "content": content}
	}
	child := func(content string) map[string]any {
		return map[string]any{"run_id": "run", "agent_name": "child", "subagent": true, "subagent_session_id": "child", "content": content}
	}
	projector.EmitProduct(agentrun.Event{Type: "chunk", Data: root("Root before. ")})
	projector.EmitProduct(agentrun.Event{Type: "thinking", Data: child("Child before. ")})
	for _, event := range []agentrun.Event{
		{Type: "workspace_change", Data: map[string]any{"id": "change", "project_id": "project", "path": "chapter.md"}},
		{Type: "tool_progress", Data: child("Working")},
		{Type: "tool_started", Data: map[string]any{"id": "unscoped-tool", "name": "read"}},
		{Type: "todo_updated", Data: map[string]any{"id": "todo", "runtime_managed": true}},
		{Type: "interactive_image", Data: map[string]any{"id": "image"}},
		{Type: "rule_roll", Data: map[string]any{"id": "roll"}},
		{Type: "context_compaction", Data: map[string]any{"id": "compaction", "status": "started"}},
	} {
		projector.EmitProduct(event)
		projector.EmitProduct(agentrun.Event{Type: "chunk", Data: root(event.Type + ". ")})
		projector.EmitProduct(agentrun.Event{Type: "thinking", Data: child(event.Type + ". ")})
	}
	tool := child("")
	tool["id"], tool["name"], tool["args"] = "child-tool", "read", `{}`
	projector.EmitProduct(agentrun.Event{Type: "tool_call", Data: tool})
	projector.EmitProduct(agentrun.Event{Type: "chunk", Data: root("Root after child tool. ")})
	projector.EmitProduct(agentrun.Event{Type: "thinking", Data: child("New child segment.")})
	projector.EmitProduct(agentrun.Event{Type: "token_usage", Data: root("")})
	projector.EmitProduct(agentrun.Event{Type: "chunk", Data: root("New root segment.")})
	projector.EmitProduct(agentrun.Event{Type: "done", Data: map[string]any{}})

	frames := parseTimelineFrames(t, out.String())
	bodies, completes := map[string]string{}, map[string]int{}
	for _, f := range frames {
		id, _ := f.data["id"].(string)
		switch f.event {
		case EventItemDelta:
			if delta, ok := f.data["text_delta"].(string); ok {
				bodies[id] += delta
			}
		case EventItemComplete:
			completes[id]++
		}
	}

	historyItems := ItemsFromHistory(sess.History())
	segments := 0
	for _, item := range historyItems {
		if item.Kind != KindAssistant && item.Kind != KindReasoning {
			continue
		}
		segments++
		if completes[item.ID] != 1 || bodies[item.ID] != item.Text {
			t.Errorf("segment %s: completes=%d wire=%q durable=%q", item.ID, completes[item.ID], bodies[item.ID], item.Text)
		}
	}
	if segments != 4 {
		t.Fatalf("durable segments=%d, want 4", segments)
	}
}

func TestStreamEncoderPreservesRecordedToolInputVerbatim(t *testing.T) {
	input := " {\"id\":9223372036854775807,\"id\":1,\"text\":\"\\u4e2d\"} "
	var out bytes.Buffer
	encoder := NewStreamEncoder(&out, "inspection-stream")
	for _, event := range []agentrun.Event{
		{Type: "tool_call", Data: map[string]any{"id": "call-1", "name": "custom", "args": input[:12]}},
		{Type: "tool_args_delta", Data: map[string]any{"id": "call-1", "delta": input[12:]}},
		{Type: "tool_started", Data: map[string]any{"id": "call-1", "name": "custom"}},
		{Type: "tool_result", Data: map[string]any{"id": "call-1", "name": "custom", "content": "raw output\n", "display_truncated": true}},
	} {
		if err := encoder.WriteEvent(event); err != nil {
			t.Fatal(err)
		}
	}
	frames := parseTimelineFrames(t, out.String())
	seen := 0
	for _, f := range frames {
		if f.event != EventItemUpsert || f.data["kind"] != string(KindTool) || f.data["streaming"] == true {
			continue
		}
		seen++
		if f.data["input_text"] != input {
			t.Fatalf("stream changed recorded input: %#v", f.data)
		}
		if f.data["status"] == string(StatusSuccess) && (f.data["display_truncated"] != true || f.data["output"] != "raw output\n") {
			t.Fatalf("stream changed output or truncation: %#v", f.data)
		}
	}
	if seen != 2 {
		t.Fatalf("expected started and completed tool upserts, got %d", seen)
	}
}
