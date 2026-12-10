package agentui

import (
	"bytes"
	"strings"
	"testing"
	"time"

	agentrun "denova/internal/agents/run"
	"denova/internal/agents/session"
)

func TestMessagesFromHistoryAtOffsetProjectsCanonicalMessageIDOnlyForCanonicalReplies(t *testing.T) {
	createdAt := time.Date(2026, 7, 8, 12, 0, 0, 0, time.UTC)
	entries := []session.HistoryEntry{
		{ID: "u-1", Role: "user", Content: "Hello", CreatedAt: createdAt},
		{ID: "seg-progress", DisplaySegmentID: "seg-progress", DisplayPhase: session.DisplayPhaseProgress, Role: "assistant", Content: "Working..."},
		{ID: "seg-partial", DisplaySegmentID: "seg-partial", DisplayPhase: session.DisplayPhasePartial, Role: "assistant", Content: "Aborted text"},
		{ID: "sub-1", Role: "assistant", Content: "Subagent output", SubAgent: true},
		{ID: "agent-message-abc", Canonical: true, DisplayPhase: session.DisplayPhaseFinal, Role: "assistant", Content: "Final answer"},
		{Canonical: true, Role: "assistant", Content: "Legacy answer", CreatedAt: createdAt},
	}

	messages := MessagesFromHistoryAtOffset(entries, 10)
	if len(messages) != len(entries) {
		t.Fatalf("messages = %d, want %d", len(messages), len(entries))
	}
	for _, index := range []int{0, 1, 2, 3} {
		if _, exists := messages[index].Metadata["canonical_message_id"]; exists {
			t.Fatalf("entry %d should not expose canonical_message_id: %+v", index, messages[index].Metadata)
		}
	}
	if got := messages[4].Metadata["canonical_message_id"]; got != "agent-message-abc" {
		t.Fatalf("canonical reply id = %v, want agent-message-abc", got)
	}
	wantLegacy := "history-20260708120000.000000000-15"
	if got := messages[5].Metadata["canonical_message_id"]; got != wantLegacy {
		t.Fatalf("legacy canonical reply id = %v, want %s", got, wantLegacy)
	}
}

func TestStreamEncoderClosesTextBeforeAgentOutputCommitted(t *testing.T) {
	var buf bytes.Buffer
	encoder := NewStreamEncoder(&buf, "req-1")
	if err := encoder.WriteEvent(agentrun.Event{
		Type: "chunk",
		Data: map[string]any{"content": "Hello", "run_id": "run-1", "agent_name": "assistant", "display_segment_id": "seg-1"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := encoder.WriteEvent(agentrun.Event{
		Type: "agent_output_committed",
		Data: map[string]any{"message_id": "agent-message-1", "run_id": "run-1", "agent_cycle": 1},
	}); err != nil {
		t.Fatal(err)
	}
	if err := encoder.WriteEvent(agentrun.Event{Type: "done", Data: map[string]any{}}); err != nil {
		t.Fatal(err)
	}

	wire := buf.String()
	textEndPos := strings.Index(wire, `"type":"text-end"`)
	committedPos := strings.Index(wire, `"event":"agent_output_committed"`)
	msgIDPos := strings.Index(wire, `"message_id":"agent-message-1"`)
	if textEndPos < 0 || committedPos < 0 || msgIDPos < 0 || textEndPos > committedPos {
		t.Fatalf("expected text-end before agent_output_committed with message_id, wire:\n%s", wire)
	}
}
