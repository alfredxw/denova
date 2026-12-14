package timeline

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	agentchat "denova/internal/agents/chat"
	agentcontext "denova/internal/agents/context"
	agentconversation "denova/internal/agents/conversation"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/session"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

func TestItemsFromHistoryKindsAttachmentsAndCanonical(t *testing.T) {
	createdAt := time.Date(2026, 7, 8, 12, 0, 0, 0, time.UTC)
	pres := agenttool.ToolPresentation{Call: agenttool.ToolPresentationImage, Result: agenttool.ToolPresentationInteractiveMedia}
	items := ItemsFromHistory([]session.HistoryEntry{
		{ID: "user-1", Role: "user", Content: "你好", CreatedAt: createdAt, UserReferences: []agentcontext.UserReference{{Kind: "file", Label: "chapters/ch01.md"}}},
		{ID: "assistant-1", Role: "assistant", Content: "回复", RunID: "run-1"},
		{ID: "thinking-1", Role: "thinking", Content: "思考"},
		{ID: "tool-1", Role: "tool_call", Name: "read", Args: `{"path":"a.md"}`, Status: "success", Result: "ok", RunID: "run-1", ToolPresentation: &pres},
		{ID: "tool-result-1", Role: "tool_result", Name: "read", Content: "ok"},
		{ID: "ctx-1", Role: "context_compaction", Phase: "agent", Content: "压缩", Status: "success"},
		{ID: "ctx-ext", Role: "context_compaction", Phase: "model_step", RuntimeManaged: true, Status: "success"},
		{ID: "usage-1", Role: "token_usage", Content: "用量", TotalTokens: 12},
		{ID: "run-1", Role: "execution_summary", RunID: "run-1", RunStartedAt: "2026-07-08T12:00:00Z", RunFinishedAt: "2026-07-08T12:01:01Z", DurationMS: 61_000, RunStatus: "completed"},
		{ID: "plan-1", Role: "proposed_plan", Content: "计划"},
		{ID: "todo-1", Role: "todo_updated", Content: `{"schema":"agent.todo.v1","items":[]}`},
		{ID: "roll-1", Role: "rule_roll", Content: "检定"},
		{ID: "image-1", Role: "interactive_image", Content: "图像"},
		{ID: "ask-1", Role: "ask", Ask: &session.AskInteraction{
			Schema: "ask.pending.v1", ID: "ask-1", ToolCallID: "ask-1", AgentKind: "ide", Status: session.AskAnswered,
			Questions: []session.AskQuestion{{ID: "direction", Question: "选择方向？"}},
			Answers:   []session.AskAnswerResult{{QuestionID: "direction", Question: "选择方向？", SelectedOptions: []session.AskSelectedOption{{ID: "continue", Label: "继续"}}}},
		}},
		{ID: "system-1", Role: "system", Content: "系统"},
		{ID: "error-1", Role: "error", Content: "错误"},
		{ID: "clear-1", Type: "clear", CreatedAt: createdAt},
	})
	wantKinds := []ItemKind{
		KindUser, KindAssistant, KindReasoning, KindTool, KindToolResult, KindContextCompaction, KindContextCompaction,
		KindTokenUsage, KindExecutionSummary, KindProposedPlan, KindTodo, KindRuleRoll, KindInteractiveImage, KindAsk, KindSystem, KindError, KindClear,
	}
	if len(items) != len(wantKinds) {
		t.Fatalf("items=%d want=%d", len(items), len(wantKinds))
	}
	for i, want := range wantKinds {
		if items[i].Kind != want {
			t.Fatalf("item[%d].Kind = %q, want %q", i, items[i].Kind, want)
		}
	}
	if items[0].Metadata.UserReferences[0].Label != "chapters/ch01.md" || items[1].Metadata.RunID != "run-1" ||
		items[3].ID != "tool:run-1:tool-1" || items[3].Metadata.ToolPresentation.Call != agenttool.ToolPresentationImage ||
		items[6].Status != StatusSuccess || items[6].Data["runtime_managed"] != true || items[6].Data["phase"] != "model_step" ||
		items[7].Data["total_tokens"] != 12 || items[8].ID != "execution_summary:run-1" || items[8].Data["duration_ms"] != int64(61_000) ||
		items[10].Data["schema"] != "agent.todo.v1" || len(items[10].Data["items"].([]any)) != 0 ||
		items[13].ID != "ask:ask-1" || items[13].Status != StatusSuccess {
		t.Fatalf("unexpected projected items: %+v", items)
	}

	att := ItemsFromHistory([]session.HistoryEntry{{ID: "user-files", Role: "user", Attachments: []agentschema.Attachment{{ID: "att-1", Name: "notes.md", MediaType: "text/markdown", Size: 42, Path: "/private/user-data/notes.md"}}}})
	if encoded, err := json.Marshal(att[0].Metadata.Attachments); err != nil || string(encoded) != `[{"id":"att-1","name":"notes.md","media_type":"text/markdown","size":42}]` {
		t.Fatalf("attachment metadata = %s err=%v", encoded, err)
	}
	input := " {\"id\":9223372036854775807,\"id\":1,\"text\":\"\\u4e2d\"} "
	for _, status := range []string{"success", "error", "cancelled"} {
		if got := ItemsFromHistory([]session.HistoryEntry{{ID: "call-1", Role: "tool_call", Name: "custom", Args: input, Status: status, Result: "raw\n"}}); len(got) != 1 || got[0].InputText != input || (status == "cancelled" && got[0].Status != StatusCancelled) {
			t.Fatalf("tool status=%s got=%#v", status, got)
		}
	}
	atOffset := ItemsFromHistoryAtOffset([]session.HistoryEntry{
		{ID: "u-1", Role: "user", Content: "Hello", CreatedAt: createdAt},
		{ID: "seg-progress", DisplaySegmentID: "seg-progress", DisplayPhase: session.DisplayPhaseProgress, Role: "assistant", Content: "Working..."},
		{ID: "seg-partial", DisplaySegmentID: "seg-partial", DisplayPhase: session.DisplayPhasePartial, Role: "assistant", Content: "Aborted text"},
		{ID: "sub-1", Role: "assistant", Content: "Subagent output", SubAgent: true},
		{ID: "agent-message-abc", DisplaySegmentID: "run-1-display-001-assistant", Canonical: true, DisplayPhase: session.DisplayPhaseFinal, Role: "assistant", Content: "Final answer"},
		{Canonical: true, Role: "assistant", Content: "Legacy answer", CreatedAt: createdAt},
	}, 10)
	for _, i := range []int{0, 1, 2, 3} {
		if atOffset[i].Metadata != nil && atOffset[i].Metadata.CanonicalMessageID != "" {
			t.Fatalf("entry %d leaked canonical_message_id: %+v", i, atOffset[i].Metadata)
		}
	}
	if atOffset[4].ID != "run-1-display-001-assistant" || atOffset[4].Metadata.CanonicalMessageID != "agent-message-abc" ||
		atOffset[5].Metadata.CanonicalMessageID != "history-20260708120000.000000000-15" {
		t.Fatalf("canonical reply mismatch: %+v %+v", atOffset[4], atOffset[5])
	}
}

type parsedSSEFrame struct {
	id    uint64
	event string
	data  map[string]any
}

func parseTimelineFrames(t *testing.T, raw string) []parsedSSEFrame {
	t.Helper()
	var frames []parsedSSEFrame
	for block := range strings.SplitSeq(raw, "\n\n") {
		if block = strings.TrimSpace(block); block == "" {
			continue
		}
		var frame parsedSSEFrame
		var dataLines []string
		for line := range strings.SplitSeq(block, "\n") {
			if rest, ok := strings.CutPrefix(line, "id: "); ok {
				id, err := strconv.ParseUint(rest, 10, 64)
				if err != nil {
					t.Fatalf("invalid id %q: %v", line, err)
				}
				frame.id = id
			} else if rest, ok := strings.CutPrefix(line, "event: "); ok {
				frame.event = rest
			} else if rest, ok := strings.CutPrefix(line, "data: "); ok {
				dataLines = append(dataLines, rest)
			} else {
				t.Fatalf("unexpected SSE line %q", line)
			}
		}
		if frame.event == "" || json.Unmarshal([]byte(strings.Join(dataLines, "\n")), &frame.data) != nil {
			t.Fatalf("invalid frame %q", block)
		}
		frames = append(frames, frame)
	}
	return frames
}

func writeStreamEvents(t *testing.T, reqID string, withCursor bool, events []agentrun.Event) []parsedSSEFrame {
	t.Helper()
	var out bytes.Buffer
	enc := NewStreamEncoder(&out, reqID)
	for i, ev := range events {
		cursor := uint64(0)
		if withCursor {
			cursor = uint64(i + 1)
		}
		if err := enc.WriteEventWithCursor(cursor, ev); err != nil {
			t.Fatalf("WriteEvent(%s): %v", ev.Type, err)
		}
	}
	return parseTimelineFrames(t, out.String())
}

func TestStreamEncoderMappingsTodoCommitAndCancellation(t *testing.T) {
	if todo := writeStreamEvents(t, "plan", false, []agentrun.Event{
		{Type: "todo_updated", Data: map[string]any{"schema": "agent.todo.v1", "items": []any{}, "runtime_managed": false}},
		{Type: "todo_updated", Data: map[string]any{"schema": "agent.todo.v1", "items": []any{}, "runtime_managed": true}},
	}); len(todo) != 1 || todo[0].event != EventItemUpsert || todo[0].data["kind"] != string(KindTodo) {
		t.Fatalf("unexpected todo frames: %+v", todo)
	}

	frames := writeStreamEvents(t, "0198-stream-request", true, []agentrun.Event{
		{Type: "thinking", Data: map[string]any{"content": "分析", "run_id": "run-1", "display_segment_id": "run-1-thinking", "created_at": "2026-07-08T12:00:00Z", "turn_id": "turn-1"}},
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
		{Type: "tool_result", Data: map[string]any{"id": "tool-2", "name": "generate_interactive_image", "content": `{"schema":"interactive_image.v1"}`, "tool_presentation": map[string]any{"call": "image", "result": "interactive_media"}, "interactive_image": map[string]any{"schema": "interactive_image.v1", "image_path": "assets/interactive/images/scene.png"}}},
		{Type: "error", Data: map[string]any{"message": "失败"}},
		{Type: "done", Data: map[string]any{}},
	})
	if frames[len(frames)-1].event != EventTurnDone {
		t.Fatalf("last frame = %+v, want turn.done", frames[len(frames)-1])
	}
	var lastCursor uint64
	var foundTool, foundErr, foundWS bool
	for _, f := range frames {
		if f.id > 0 {
			if f.id <= lastCursor {
				t.Fatalf("non-monotonic cursor %d after %d", f.id, lastCursor)
			}
			lastCursor = f.id
		}
		if f.event == EventItemUpsert && f.data["kind"] == string(KindTool) && f.data["tool_call_id"] == "tool-1" && f.data["status"] == string(StatusSuccess) {
			foundTool = true
			if f.data["input_text"] != `{"path":"a.md"}` || f.data["display_truncated"] != true || f.data["output"] != "ok" {
				t.Fatalf("settled tool-1 = %+v", f.data)
			}
		}
		if f.event == EventTurnEvent && f.data["event"] == "error" {
			if d, _ := f.data["data"].(map[string]any); d["request_id"] == "0198-stream-request" && d["terminal"] == true {
				foundErr = true
			}
		}
		if f.event == EventTurnEvent && f.data["event"] == "workspace_change" {
			foundWS = true
		}
	}
	if !foundTool || !foundErr || !foundWS {
		t.Fatalf("missing frames: tool=%t error=%t ws=%t", foundTool, foundErr, foundWS)
	}

	cf := writeStreamEvents(t, "req-1", true, []agentrun.Event{
		{Type: "chunk", Data: map[string]any{"content": "Hello", "run_id": "run-1", "agent_name": "assistant", "display_segment_id": "seg-1"}},
		{Type: "agent_output_committed", Data: map[string]any{"message_id": "agent-message-1", "run_id": "run-1", "agent_cycle": 1}},
		{Type: "done", Data: map[string]any{}},
	})
	if meta, _ := cf[2].data["metadata"].(map[string]any); len(cf) != 4 || cf[1].event != EventItemComplete || cf[1].id != 0 ||
		cf[2].event != EventItemPatch || cf[2].id != 2 || cf[2].data["id"] != "seg-1" || meta["canonical_message_id"] != "agent-message-1" || meta["display_phase"] != "final" {
		t.Fatalf("unexpected commit frames: %+v", cf)
	}

	cancelFrames := writeStreamEvents(t, "", false, []agentrun.Event{
		{Type: "tool_call", Data: map[string]any{"id": "cancelled-result", "name": "read", "args": `{"path":"a.md"}`}},
		{Type: "tool_result", Data: map[string]any{"id": "cancelled-result", "name": "read", "status": "cancelled", "content": ""}},
		{Type: "tool_call", Data: map[string]any{"id": "aborted-pending", "name": "write", "args": `{"path":"b.md"}`}},
		{Type: "aborted", Data: map[string]any{"reason": agentrun.AbortReasonUserRequested}},
	})
	cancelled := map[string]bool{}
	for _, f := range cancelFrames {
		if f.event == EventItemUpsert && f.data["kind"] == string(KindTool) {
			if f.data["status"] == string(StatusError) {
				t.Fatalf("cancelled tool emitted error status: %+v", f.data)
			}
			if f.data["status"] == string(StatusCancelled) {
				cancelled[f.data["tool_call_id"].(string)] = true
			}
		}
	}
	if !cancelled["cancelled-result"] || !cancelled["aborted-pending"] || cancelFrames[len(cancelFrames)-1].data["reason"] != "stop" {
		t.Fatalf("cancelled=%#v last=%+v", cancelled, cancelFrames[len(cancelFrames)-1])
	}

	input := " {\"id\":9223372036854775807,\"id\":1,\"text\":\"\\u4e2d\"} "
	seen := 0
	for _, f := range writeStreamEvents(t, "inspection-stream", false, []agentrun.Event{
		{Type: "tool_call", Data: map[string]any{"id": "call-1", "name": "custom", "args": input[:12]}},
		{Type: "tool_args_delta", Data: map[string]any{"id": "call-1", "delta": input[12:]}},
		{Type: "tool_started", Data: map[string]any{"id": "call-1", "name": "custom"}},
		{Type: "tool_result", Data: map[string]any{"id": "call-1", "name": "custom", "content": "raw output\n", "display_truncated": true}},
	}) {
		if f.event == EventItemUpsert && f.data["kind"] == string(KindTool) && f.data["streaming"] != true {
			seen++
			if f.data["input_text"] != input || (f.data["status"] == string(StatusSuccess) && (f.data["display_truncated"] != true || f.data["output"] != "raw output\n")) {
				t.Fatalf("stream changed recorded tool payload: %#v", f.data)
			}
		}
	}
	if seen != 2 {
		t.Fatalf("expected 2 tool upserts, got %d", seen)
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
	proj := agentchat.NewPublicEventProjector(agentconversation.NewSessionConversation(sess), agentchat.ChatRequest{}, agentrun.Options{}, func(ev agentrun.Event) {
		if err := encoder.WriteEvent(ev); err != nil {
			t.Fatal(err)
		}
	})
	root := func(c string) map[string]any {
		return map[string]any{"run_id": "run", "agent_name": "root", "content": c}
	}
	child := func(c string) map[string]any {
		return map[string]any{"run_id": "run", "agent_name": "child", "subagent": true, "subagent_session_id": "child", "content": c}
	}
	proj.EmitProduct(agentrun.Event{Type: "chunk", Data: root("Root before. ")})
	proj.EmitProduct(agentrun.Event{Type: "thinking", Data: child("Child before. ")})
	for _, ev := range []agentrun.Event{
		{Type: "workspace_change", Data: map[string]any{"id": "change", "project_id": "project", "path": "chapter.md"}},
		{Type: "tool_progress", Data: child("Working")},
		{Type: "tool_started", Data: map[string]any{"id": "unscoped-tool", "name": "read"}},
		{Type: "todo_updated", Data: map[string]any{"id": "todo", "runtime_managed": true}},
		{Type: "interactive_image", Data: map[string]any{"id": "image"}},
		{Type: "rule_roll", Data: map[string]any{"id": "roll"}},
		{Type: "context_compaction", Data: map[string]any{"id": "compaction", "status": "started"}},
	} {
		proj.EmitProduct(ev)
		proj.EmitProduct(agentrun.Event{Type: "chunk", Data: root(ev.Type + ". ")})
		proj.EmitProduct(agentrun.Event{Type: "thinking", Data: child(ev.Type + ". ")})
	}
	tool := child("")
	tool["id"], tool["name"], tool["args"] = "child-tool", "read", `{}`
	proj.EmitProduct(agentrun.Event{Type: "tool_call", Data: tool})
	proj.EmitProduct(agentrun.Event{Type: "chunk", Data: root("Root after child tool. ")})
	proj.EmitProduct(agentrun.Event{Type: "thinking", Data: child("New child segment.")})
	proj.EmitProduct(agentrun.Event{Type: "token_usage", Data: root("")})
	proj.EmitProduct(agentrun.Event{Type: "chunk", Data: root("New root segment.")})
	proj.EmitProduct(agentrun.Event{Type: "done", Data: map[string]any{}})

	bodies, completes := map[string]string{}, map[string]int{}
	for _, f := range parseTimelineFrames(t, out.String()) {
		id, _ := f.data["id"].(string)
		if f.event == EventItemDelta {
			if delta, ok := f.data["text_delta"].(string); ok {
				bodies[id] += delta
			}
		} else if f.event == EventItemComplete {
			completes[id]++
		}
	}
	segments := 0
	for _, item := range ItemsFromHistory(sess.History()) {
		if item.Kind == KindAssistant || item.Kind == KindReasoning {
			segments++
			if completes[item.ID] != 1 || bodies[item.ID] != item.Text {
				t.Errorf("segment %s: completes=%d wire=%q durable=%q", item.ID, completes[item.ID], bodies[item.ID], item.Text)
			}
		}
	}
	if segments != 4 {
		t.Fatalf("durable segments=%d, want 4", segments)
	}
}
