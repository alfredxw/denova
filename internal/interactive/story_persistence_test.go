package interactive

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"denova/internal/agents/conversationjournal"
	interactivestate "denova/internal/interactive/state"
)

func TestStoryCRUDSelectAndPreviewIsolation(t *testing.T) {
	store := newTestStore(t)
	s1 := createTestStory(t, store, CreateStoryRequest{Title: "First", Origin: "Fog pier"})
	s2 := createTestStory(t, store, CreateStoryRequest{Title: "Second"})
	preview := createTestStory(t, store, CreateStoryRequest{Title: "Preview", Preview: true})

	idx, err := store.Index()
	if err != nil || idx.CurrentStoryID != s2.ID || len(idx.Stories) != 3 {
		t.Fatalf("unexpected index: %#v err=%v", idx, err)
	}
	if err := store.SelectStory(preview.ID); err == nil {
		t.Fatal("expected selecting preview story to fail")
	}
	if err := store.SelectStory(s1.ID); err != nil {
		t.Fatalf("SelectStory failed: %v", err)
	}
	if idx, err = store.Index(); err != nil || idx.CurrentStoryID != s1.ID {
		t.Fatalf("current story = %q, want %q", idx.CurrentStoryID, s1.ID)
	}

	updated, err := store.UpdateStory(s1.ID, UpdateStoryRequest{Title: "Renamed", ReplyTargetChars: intPtr(2400), ChoiceCount: intPtr(4)})
	if err != nil || updated.Title != "Renamed" || updated.ReplyTargetChars != 2400 || updated.ChoiceCount != 4 {
		t.Fatalf("UpdateStory = %#v err=%v", updated, err)
	}
	if err := store.DeleteStory(s1.ID); err != nil {
		t.Fatalf("DeleteStory failed: %v", err)
	}
	if idx, err = store.Index(); err != nil || idx.CurrentStoryID != s2.ID || len(idx.Stories) != 2 {
		t.Fatalf("index after delete = %#v err=%v", idx, err)
	}
	if _, err := os.Stat(store.storyPath(s1.ID)); !os.IsNotExist(err) {
		t.Fatalf("expected deleted story jsonl removed, err=%v", err)
	}
}

func TestStoryAppendOnlyTransactionsTornTailAndSidecarRebuild(t *testing.T) {
	root := t.TempDir()
	store := NewStore(root)
	story := createTestStory(t, store, CreateStoryRequest{Title: "Crash Safety"})
	t1 := appendSimpleTurn(t, store, story.ID, "main", "Open door", "The iron door creaks.")
	t2 := appendSimpleTurn(t, store, story.ID, "main", "Step inside", "Dust swirls in lantern light.")
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	// Append a torn partial JSON line to the canonical journal and corrupt the rebuildable index.
	f, err := os.OpenFile(store.storyPath(story.ID), os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("{\"v\":1,\"type\":\"turn\",\"id\":\"ev_torn\""); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	if err := os.WriteFile(conversationjournal.SidecarPath(store.storyPath(story.ID)), []byte("{broken"), 0o644); err != nil {
		t.Fatal(err)
	}

	reopened := NewStore(root)
	defer func() { _ = reopened.Close() }()
	snap, err := reopened.Snapshot(story.ID, "main")
	if err != nil {
		t.Fatalf("Snapshot after torn tail + corrupt index failed: %v", err)
	}
	if len(snap.Turns) != 2 || snap.Turns[0].ID != t1.ID || snap.Turns[1].ID != t2.ID {
		t.Fatalf("recovered turns = %#v", snap.Turns)
	}

	// Removing sidecar entirely must rebuild cleanly without mutating canonical JSONL.
	_ = reopened.Close()
	rawBefore, err := os.ReadFile(reopened.storyPath(story.ID))
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(conversationjournal.SidecarPath(reopened.storyPath(story.ID)))
	reopened2 := NewStore(root)
	defer func() { _ = reopened2.Close() }()
	if snap2, err := reopened2.Snapshot(story.ID, "main"); err != nil || len(snap2.Turns) != 2 {
		t.Fatalf("rebuild after missing sidecar failed: len=%d err=%v", len(snap2.Turns), err)
	}
	rawAfter, _ := os.ReadFile(reopened2.storyPath(story.ID))
	if string(rawBefore) != string(rawAfter) {
		t.Fatal("rebuilding missing index mutated canonical Story JSONL")
	}
}

func TestLegacyV090StoryCompatSchemaFreezeAndHotChoicesFallback(t *testing.T) {
	store, novaDir := newTestStoreWithNovaDir(t)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	storyID := "st_legacy_v090"
	meta := StoryMeta{
		V: schemaVersion, Type: StoryEventTypeMeta, StoryID: storyID, Title: "Legacy Harbor",
		Origin: "Misty harbor", StoryTellerID: "rhythm", CurrentBranch: "main",
		Branches:  map[string]BranchMeta{"main": {Head: "ev_legacy_1", CreatedAt: now}},
		CreatedAt: now, UpdatedAt: now,
	}
	turn := TurnEvent{
		V: schemaVersion, Type: StoryEventTypeTurn, ID: "ev_legacy_1", ParentID: nil, BranchID: "main", Ts: now,
		User: "Inspect pier", Narrative: "A lantern swings above the tide.",
	}
	hot := HotChoicesEvent{
		V: schemaVersion, Type: StoryEventTypeHotChoices, ID: "hc_1", ParentID: turn.ID, BranchID: "main", Ts: now,
		Choices: []string{"Board skiff", "Wait for dawn"},
	}
	if err := os.MkdirAll(store.storyDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeJSONL(store.storyPath(storyID), []any{meta, turn, hot}); err != nil {
		t.Fatal(err)
	}

	ctx, err := store.StoryContext(storyID, "main")
	if err != nil {
		t.Fatalf("StoryContext on legacy story failed: %v", err)
	}
	if ctx.Meta.TitleSource != StoryTitleSourceUser || ctx.Meta.PlanningMode != StoryPlanningModeDisabled || ctx.Meta.Opening.Mode != StoryOpeningModeAI {
		t.Fatalf("legacy defaults not normalized: title_source=%q planning=%q opening=%q", ctx.Meta.TitleSource, ctx.Meta.PlanningMode, ctx.Meta.Opening.Mode)
	}
	if ctx.Meta.ActorStateSchema == nil {
		t.Fatal("expected legacy story schema frozen on first load")
	}
	if ctx.Snapshot.CurrentTurn == nil || ctx.Snapshot.CurrentTurn.HotState == nil || len(ctx.Snapshot.CurrentTurn.HotState.Choices) != 2 {
		t.Fatalf("expected legacy HotChoices fallback, got %#v", ctx.Snapshot.CurrentTurn)
	}
	// Verify backup created before legacy schema freeze.
	matches, _ := filepath.Glob(filepath.Join(novaDir, "backups", "state-system-v6", "*", filepath.Base(store.storyPath(storyID))))
	if len(matches) == 0 {
		t.Fatal("expected backup file before freezing legacy story schema")
	}
	// Replaying frozen initial actors works without rewriting history.
	if getPath(ctx.Snapshot.State, actorStateActorPath(DefaultActorID, "id")) == nil {
		t.Fatalf("expected frozen protagonist materialized in snapshot state: %#v", ctx.Snapshot.State)
	}
}

func TestCatalogProjectionFailureIsNonFatalAfterCanonicalCommit(t *testing.T) {
	store := newTestStore(t)
	story := createTestStory(t, store, CreateStoryRequest{Title: "Durable"})
	store.writeIndex = func(Index) error { return errors.New("disk full") }
	id := DomainCommitIdentity{CommandID: "cmd-1", OperationID: "op-1", Cycle: 1}
	commitCycleInput(t, store, story.ID, "main", id, "Advance")

	turn, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: "main", User: "Advance", Narrative: "Committed despite index failure.",
		AgentCommandID: id.CommandID, AgentOperationID: id.OperationID, AgentCycle: id.Cycle,
	})
	if err != nil || turn.ID == "" {
		t.Fatalf("canonical commit should succeed despite index failure: turn=%q err=%v", turn.ID, err)
	}
	if projErr := store.ConsumeStoryProjectionFailure(story.ID); projErr == nil || !strings.Contains(projErr.Error(), "disk full") {
		t.Fatalf("expected projection failure diagnostic, got %v", projErr)
	}
	if projErr := store.ConsumeStoryProjectionFailure(story.ID); projErr != nil {
		t.Fatalf("expected projection failure cleared after consume, got %v", projErr)
	}
}

func TestTokenUsageOrderingCappingAndLargeTurnSnapshot(t *testing.T) {
	store := newTestStore(t)
	story := createTestStory(t, store, CreateStoryRequest{Title: "Usage & Large Turn"})

	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < maxTokenUsageEventsPerAgent+3; i++ {
		if err := store.AppendTokenUsageEvent(story.ID, TokenUsageEvent{
			ID: fmt.Sprintf("u-%02d", i), BranchID: "main", AgentKind: "interactive_story",
			CreatedAt: base.Add(time.Duration(i) * time.Second).Format(time.RFC3339Nano),
			PromptTokens: 100 + i, CompletionTokens: 50, TotalTokens: 150 + i,
		}); err != nil {
			t.Fatalf("AppendTokenUsageEvent %d: %v", i, err)
		}
	}
	largeBody := strings.Repeat("Storm waves crash against the seawall. ", 5000)
	turn, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: "main", User: "Endure", Narrative: largeBody,
		Ops: []interactivestate.Op{setOp("scene.weather", "gale")},
	})
	if err != nil {
		t.Fatalf("AppendTurnWithState large turn failed: %v", err)
	}
	snap, err := store.Snapshot(story.ID, "main")
	if err != nil {
		t.Fatalf("Snapshot failed: %v", err)
	}
	if len(snap.TokenUsageEvents) != maxTokenUsageEventsPerAgent {
		t.Fatalf("token usage count = %d, want %d", len(snap.TokenUsageEvents), maxTokenUsageEventsPerAgent)
	}
	if snap.TokenUsageEvents[0].ID != "u-03" || snap.TokenUsageEvents[len(snap.TokenUsageEvents)-1].ID != "u-12" {
		t.Fatalf("unexpected capped usage window: first=%s last=%s", snap.TokenUsageEvents[0].ID, snap.TokenUsageEvents[len(snap.TokenUsageEvents)-1].ID)
	}
	if snap.CurrentTurn == nil || snap.CurrentTurn.ID != turn.ID || len(snap.CurrentTurn.Narrative) != len(largeBody) {
		t.Fatalf("large turn narrative mismatch: got=%d want=%d", len(snap.CurrentTurn.Narrative), len(largeBody))
	}
	// Verify JSON serialization preserves StoryGraph turn linkage when StateDelta is embedded.
	if len(snap.Graph.Nodes) != 1 || snap.Graph.Nodes[0].ID != turn.ID || !snap.Graph.Nodes[0].Head {
		t.Fatalf("unexpected story graph: %#v", snap.Graph.Nodes)
	}
	raw, err := json.Marshal(snap)
	if err != nil || len(raw) == 0 {
		t.Fatalf("marshal snapshot failed: %v", err)
	}
}
