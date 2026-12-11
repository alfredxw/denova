package timeline

import (
	"encoding/json"
	"testing"
	"time"

	agentcontext "denova/internal/agents/context"
	"denova/internal/agents/session"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

func TestRuntimeTodoHistoryIsAPlanSnapshotWithoutToolExecution(t *testing.T) {
	items := ItemsFromHistory([]session.HistoryEntry{{ID: "plan", Role: "todo_updated", Content: `{"schema":"agent.todo.v1","items":[]}`}})
	if len(items) != 1 || items[0].Kind != KindTodo {
		t.Fatalf("items=%+v", items)
	}
	if items[0].Data["schema"] != "agent.todo.v1" || len(items[0].Data["items"].([]any)) != 0 {
		t.Fatalf("data=%+v", items[0].Data)
	}
}

func TestItemsFromHistoryPreservesCompactionFactsWithoutSummary(t *testing.T) {
	entries := []session.HistoryEntry{
		{ID: "external-compact", Role: "context_compaction", Phase: "model_step", RuntimeManaged: true, Status: "success"},
		{ID: "native-compact", Role: "context_compaction", Phase: "agent", Content: "Saved checkpoint", Status: "success"},
	}
	items := ItemsFromHistory(entries)
	if len(items) != 2 {
		t.Fatalf("compaction cards = %d, want 2", len(items))
	}
	for index, item := range items {
		if item.Kind != KindContextCompaction || item.Status != StatusSuccess {
			t.Fatalf("unexpected compaction item: %+v", item)
		}
		if item.Data["phase"] != entries[index].Phase || item.Data["runtime_managed"] != entries[index].RuntimeManaged {
			t.Fatalf("compaction facts were lost: %+v", item.Data)
		}
	}
}

func TestItemsFromHistoryConvertsAllEntryKinds(t *testing.T) {
	createdAt := time.Date(2026, 7, 8, 12, 0, 0, 0, time.UTC)
	presentation := agenttool.ToolPresentation{
		Call:   agenttool.ToolPresentationImage,
		Result: agenttool.ToolPresentationInteractiveMedia,
	}
	entries := []session.HistoryEntry{
		{ID: "user-1", Role: "user", Content: "你好", CreatedAt: createdAt, UserReferences: []agentcontext.UserReference{{Kind: "file", Label: "chapters/ch01.md"}}},
		{ID: "assistant-1", Role: "assistant", Content: "回复", RunID: "run-1"},
		{ID: "thinking-1", Role: "thinking", Content: "思考"},
		{ID: "tool-1", Role: "tool_call", Name: "read", Args: `{"path":"a.md"}`, Status: "success", Result: "ok", RunID: "run-1", ToolPresentation: &presentation},
		{ID: "tool-result-1", Role: "tool_result", Name: "read", Content: "ok"},
		{ID: "ctx-1", Role: "context_compaction", Content: "压缩"},
		{ID: "usage-1", Role: "token_usage", Content: "用量", TotalTokens: 12},
		{ID: "run-1", Role: "execution_summary", RunID: "run-1", RunStartedAt: "2026-07-08T12:00:00Z", RunFinishedAt: "2026-07-08T12:01:01Z", DurationMS: 61_000, RunStatus: "completed"},
		{ID: "plan-1", Role: "proposed_plan", Content: "计划"},
		{ID: "roll-1", Role: "rule_roll", Content: "检定"},
		{ID: "image-1", Role: "interactive_image", Content: "图像"},
		{ID: "ask-1", Role: "ask", Ask: &session.AskInteraction{
			Schema: "ask.pending.v1", ID: "ask-1", ToolCallID: "ask-1", AgentKind: "ide", Status: session.AskAnswered,
			Questions: []session.AskQuestion{{ID: "direction", Question: "选择方向？"}},
			Answers: []session.AskAnswerResult{{
				QuestionID: "direction", Question: "选择方向？",
				SelectedOptions: []session.AskSelectedOption{{ID: "continue", Label: "继续"}},
			}},
		}},
		{ID: "system-1", Role: "system", Content: "系统"},
		{ID: "error-1", Role: "error", Content: "错误"},
		{ID: "clear-1", Type: "clear", CreatedAt: createdAt},
	}

	items := ItemsFromHistory(entries)
	wantKinds := []ItemKind{
		KindUser, KindAssistant, KindReasoning, KindTool, KindToolResult,
		KindContextCompaction, KindTokenUsage, KindExecutionSummary, KindProposedPlan,
		KindRuleRoll, KindInteractiveImage, KindAsk, KindSystem, KindError, KindClear,
	}
	if len(items) != len(wantKinds) {
		t.Fatalf("expected %d items, got %d", len(wantKinds), len(items))
	}
	for i, want := range wantKinds {
		if items[i].Kind != want {
			t.Fatalf("item[%d].Kind = %q, want %q", i, items[i].Kind, want)
		}
	}

	if items[0].Metadata == nil || len(items[0].Metadata.UserReferences) != 1 || items[0].Metadata.UserReferences[0].Label != "chapters/ch01.md" {
		t.Fatalf("user references missing: %+v", items[0].Metadata)
	}
	if items[1].Metadata == nil || items[1].Metadata.RunID != "run-1" {
		t.Fatalf("run metadata missing: %+v", items[1].Metadata)
	}
	if items[3].ID != "tool:run-1:tool-1" || items[3].ToolCallID != "tool-1" || items[3].Metadata == nil || items[3].Metadata.ToolPresentation == nil ||
		items[3].Metadata.ToolPresentation.Call != agenttool.ToolPresentationImage || items[3].Metadata.ToolPresentation.Result != agenttool.ToolPresentationInteractiveMedia {
		t.Fatalf("tool item = %+v", items[3])
	}
	if items[6].Data["total_tokens"] != 12 {
		t.Fatalf("token usage payload = %+v", items[6].Data)
	}
	if items[7].ID != "execution_summary:run-1" || items[7].Data["duration_ms"] != int64(61_000) || items[7].Data["run_status"] != "completed" {
		t.Fatalf("execution summary item = %+v", items[7])
	}
	if items[11].ID != "ask:ask-1" || items[11].Status != StatusSuccess {
		t.Fatalf("ask item = %+v", items[11])
	}
}

func TestItemsFromHistoryProjectsAttachmentMetadataWithoutLocalPath(t *testing.T) {
	items := ItemsFromHistory([]session.HistoryEntry{{
		ID: "user-files", Role: "user", Attachments: []agentschema.Attachment{{
			ID: "att-1", Name: "notes.md", MediaType: "text/markdown", Size: 42, Path: "/private/user-data/notes.md",
		}},
	}})
	if len(items) != 1 || items[0].Kind != KindUser || items[0].Text != "" || items[0].Metadata == nil {
		t.Fatalf("attachment-only item was not projected: %#v", items)
	}
	encoded, err := json.Marshal(items[0].Metadata.Attachments)
	if err != nil || string(encoded) != `[{"id":"att-1","name":"notes.md","media_type":"text/markdown","size":42}]` {
		t.Fatalf("attachment metadata changed or exposed storage details: %s, err = %v", encoded, err)
	}
}

func TestItemsFromHistoryProjectsCancelledToolAsNeutralTerminalState(t *testing.T) {
	items := ItemsFromHistory([]session.HistoryEntry{{
		ID: "tool-cancelled", Role: "tool_call", Name: "read", Status: "cancelled",
	}})
	if len(items) != 1 || items[0].Kind != KindTool || items[0].Status != StatusCancelled {
		t.Fatalf("cancelled tool item = %#v", items)
	}
}

func TestItemsFromHistoryAtOffsetProjectsCanonicalMessageIDOnlyForCanonicalReplies(t *testing.T) {
	createdAt := time.Date(2026, 7, 8, 12, 0, 0, 0, time.UTC)
	entries := []session.HistoryEntry{
		{ID: "u-1", Role: "user", Content: "Hello", CreatedAt: createdAt},
		{ID: "seg-progress", DisplaySegmentID: "seg-progress", DisplayPhase: session.DisplayPhaseProgress, Role: "assistant", Content: "Working..."},
		{ID: "seg-partial", DisplaySegmentID: "seg-partial", DisplayPhase: session.DisplayPhasePartial, Role: "assistant", Content: "Aborted text"},
		{ID: "sub-1", Role: "assistant", Content: "Subagent output", SubAgent: true},
		{ID: "agent-message-abc", DisplaySegmentID: "run-1-display-001-assistant", Canonical: true, DisplayPhase: session.DisplayPhaseFinal, Role: "assistant", Content: "Final answer"},
		{Canonical: true, Role: "assistant", Content: "Legacy answer", CreatedAt: createdAt},
	}

	items := ItemsFromHistoryAtOffset(entries, 10)
	if len(items) != len(entries) {
		t.Fatalf("items = %d, want %d", len(items), len(entries))
	}
	for _, index := range []int{0, 1, 2, 3} {
		if items[index].Metadata != nil && items[index].Metadata.CanonicalMessageID != "" {
			t.Fatalf("entry %d should not expose canonical_message_id: %+v", index, items[index].Metadata)
		}
	}
	if items[4].ID != "run-1-display-001-assistant" || items[4].Metadata == nil || items[4].Metadata.CanonicalMessageID != "agent-message-abc" {
		t.Fatalf("canonical reply item = %+v", items[4])
	}
	wantLegacy := "history-20260708120000.000000000-15"
	if items[5].Metadata == nil || items[5].Metadata.CanonicalMessageID != wantLegacy {
		t.Fatalf("legacy canonical reply metadata = %+v, want %s", items[5].Metadata, wantLegacy)
	}
}

func TestToolInspectionPreservesRecordedInputInHistory(t *testing.T) {
	input := " {\"id\":9223372036854775807,\"id\":1,\"text\":\"\\u4e2d\"} "
	for _, status := range []string{"success", "error", "cancelled"} {
		t.Run(status, func(t *testing.T) {
			items := ItemsFromHistory([]session.HistoryEntry{{
				ID: "call-1", Role: "tool_call", Name: "custom", Args: input,
				Status: status, Result: "raw output\n",
			}})
			if len(items) != 1 || items[0].InputText != input {
				t.Fatalf("history changed recorded input: %#v", items)
			}
		})
	}
}
