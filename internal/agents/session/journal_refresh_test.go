package session

import (
	"context"
	"fmt"
	"testing"

	agentschema "github.com/alfredxw/denova/agent/schema"
)

func TestRefreshCanonicalReplaysOnlyAppendedJournalTail(t *testing.T) {
	dir := t.TempDir()
	writerStore, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	readerStore, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}

	writer, err := writerStore.GetOrCreate("incremental-refresh")
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.Append(agentschema.UserMessage("first")); err != nil {
		t.Fatal(err)
	}
	reader, err := readerStore.GetOrCreate("incremental-refresh")
	if err != nil {
		t.Fatal(err)
	}
	initialSize := reader.journalSize

	if err := writer.Append(agentschema.AssistantMessage("second", nil)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Append(agentschema.UserMessage("third")); err != nil {
		t.Fatal(err)
	}
	if err := reader.RefreshCanonical(context.Background()); err != nil {
		t.Fatal(err)
	}

	if got := reader.MessageCountTotal(); got != 3 {
		t.Fatalf("message count = %d, want 3", got)
	}
	if got := reader.lastReplayRecords; got != 2 {
		t.Fatalf("tail replay records = %d, want 2", got)
	}
	if got, want := reader.lastReplayBytes, reader.journalSize-initialSize; got != want {
		t.Fatalf("tail replay bytes = %d, want appended delta %d", got, want)
	}
	if reader.lastReplayBytes >= reader.journalSize {
		t.Fatalf("tail refresh replayed the full journal: tail=%d journal=%d", reader.lastReplayBytes, reader.journalSize)
	}

	if err := reader.RefreshCanonical(context.Background()); err != nil {
		t.Fatal(err)
	}
	if reader.lastReplayBytes != 0 || reader.lastReplayRecords != 0 {
		t.Fatalf("unchanged refresh replayed data: bytes=%d records=%d", reader.lastReplayBytes, reader.lastReplayRecords)
	}
}

func TestRefreshCanonicalAppliesDisplayPatchToIsolatedSnapshot(t *testing.T) {
	dir := t.TempDir()
	writerStore, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	readerStore, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}

	writer, err := writerStore.GetOrCreate("display-refresh")
	if err != nil {
		t.Fatal(err)
	}
	pending := &AskInteraction{
		Schema: "ask.pending.v1", ID: "ask-1", ToolCallID: "ask-1",
		AgentKind: "ide", Status: AskPending,
		Questions: []AskQuestion{{ID: "q1", Question: "Proceed?"}},
	}
	if err := writer.RecordDisplayAsk(DisplayEvent{
		ID: "ask-1", Role: "ask", Status: AskPending, Ask: pending,
		RunPath:    []string{"root", "researcher"},
		UsageCalls: []TokenUsageCall{{RequestedTools: []string{"read"}}},
	}); err != nil {
		t.Fatal(err)
	}
	reader, err := readerStore.GetOrCreate("display-refresh")
	if err != nil {
		t.Fatal(err)
	}
	previousDisplay := reader.records[0].display

	resolved := cloneAskInteraction(pending)
	resolved.Status = AskAnswered
	resolved.Answers = []AskAnswerResult{{QuestionID: "q1", Question: "Proceed?", CustomInput: "yes"}}
	if err := writer.RecordDisplayAsk(DisplayEvent{
		ID: "ask-1", Role: "ask", Status: AskAnswered, Ask: resolved,
	}); err != nil {
		t.Fatal(err)
	}
	if err := reader.RefreshCanonical(context.Background()); err != nil {
		t.Fatal(err)
	}

	history := reader.History()
	if len(history) != 1 {
		t.Fatalf("history length = %d, want 1", len(history))
	}
	if history[0].Status != AskAnswered || history[0].Ask == nil || len(history[0].Ask.Answers) != 1 {
		t.Fatalf("display patch not applied: status=%q ask=%#v", history[0].Status, history[0].Ask)
	}

	// The candidate replay must not retain nested slices from the prior
	// materialized state after it becomes canonical.
	previousDisplay.RunPath[0] = "mutated"
	previousDisplay.UsageCalls[0].RequestedTools[0] = "mutated"
	readerHistory := reader.History()
	if readerHistory[0].RunPath[0] != "root" || readerHistory[0].UsageCalls[0].RequestedTools[0] != "read" {
		t.Fatalf("incremental snapshot aliases prior state: %#v", readerHistory[0])
	}
}

func TestRefreshCanonicalToleratesPreWindowDisplayPatchInToolHeavySession(t *testing.T) {
	dir := t.TempDir()
	writerStore, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	readerStore, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}

	writer, err := writerStore.GetOrCreate("tool-heavy-refresh")
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.Append(agentschema.UserMessage("Heavy turn")); err != nil {
		t.Fatal(err)
	}
	pending := &AskInteraction{
		Schema: "ask.pending.v1", ID: "ask-old", ToolCallID: "ask-old",
		AgentKind: "ide", Status: AskPending,
		Questions: []AskQuestion{{ID: "q1", Question: "Continue?"}},
	}
	if err := writer.RecordDisplayAsk(DisplayEvent{
		ID: "ask-old", Role: "ask", Status: AskPending, Ask: pending,
	}); err != nil {
		t.Fatal(err)
	}
	// Exceed sessionRecentTransactionLimit (200) with display events while keeping
	// logical messages == 1 (so messageBaseIndex remains 0).
	for i := 0; i < sessionRecentTransactionLimit+15; i++ {
		if err := writer.AppendDisplayEvent(DisplayEvent{
			ID: fmt.Sprintf("tool-%d", i), Role: "tool_call", Name: "read", Status: "success",
		}); err != nil {
			t.Fatal(err)
		}
	}

	reader, err := readerStore.GetOrCreate("tool-heavy-refresh")
	if err != nil {
		t.Fatal(err)
	}
	if reader.messageBaseIndex != 0 || reader.windowStartCursor <= 1 {
		t.Fatalf("expected messageBaseIndex=0 and windowStartCursor>1, got base=%d start=%d", reader.messageBaseIndex, reader.windowStartCursor)
	}

	resolved := cloneAskInteraction(pending)
	resolved.Status = AskAnswered
	resolved.Answers = []AskAnswerResult{{QuestionID: "q1", Question: "Continue?", CustomInput: "yes"}}
	if err := writer.RecordDisplayAsk(DisplayEvent{
		ID: "ask-old", Role: "ask", Status: AskAnswered, Ask: resolved,
	}); err != nil {
		t.Fatal(err)
	}

	if err := reader.RefreshCanonical(context.Background()); err != nil {
		t.Fatalf("RefreshCanonical failed on pre-window display_patch: %v", err)
	}
}
