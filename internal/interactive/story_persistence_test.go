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

	if idx := ok(store.Index())(t); idx.CurrentStoryID != s2.ID || len(idx.Stories) != 3 {
		t.Fatalf("unexpected index: %#v", idx)
	}
	if err := store.SelectStory(preview.ID); err == nil {
		t.Fatal("expected selecting preview story to fail")
	}
	must(t, store.SelectStory(s1.ID))
	if ok(store.Index())(t).CurrentStoryID != s1.ID {
		t.Fatalf("current story != %q", s1.ID)
	}
	if updated := ok(store.UpdateStory(s1.ID, UpdateStoryRequest{Title: "Renamed", ReplyTargetChars: intPtr(2400), ChoiceCount: intPtr(4)}))(t); updated.Title != "Renamed" || updated.ReplyTargetChars != 2400 || updated.ChoiceCount != 4 {
		t.Fatalf("UpdateStory = %#v", updated)
	}
	must(t, store.DeleteStory(s1.ID))
	if idx := ok(store.Index())(t); idx.CurrentStoryID != s2.ID || len(idx.Stories) != 2 {
		t.Fatalf("index after delete = %#v", idx)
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
	must(t, store.Close())

	f := ok(os.OpenFile(store.storyPath(story.ID), os.O_WRONLY|os.O_APPEND, 0o644))(t)
	ok(f.WriteString("{\"v\":1,\"type\":\"turn\",\"id\":\"ev_torn\""))(t)
	_ = f.Close()
	must(t, os.WriteFile(conversationjournal.SidecarPath(store.storyPath(story.ID)), []byte("{broken"), 0o644))

	reopened := NewStore(root)
	defer reopened.Close()
	if snap := mustSnapshot(t, reopened, story.ID, "main"); len(snap.Turns) != 2 || snap.Turns[0].ID != t1.ID || snap.Turns[1].ID != t2.ID {
		t.Fatalf("recovered turns = %#v", snap.Turns)
	}

	_ = reopened.Close()
	rawBefore := ok(os.ReadFile(reopened.storyPath(story.ID)))(t)
	_ = os.Remove(conversationjournal.SidecarPath(reopened.storyPath(story.ID)))
	reopened2 := NewStore(root)
	defer reopened2.Close()
	if len(mustSnapshot(t, reopened2, story.ID, "main").Turns) != 2 {
		t.Fatal("rebuild after missing sidecar failed")
	}
	if string(rawBefore) != string(ok(os.ReadFile(reopened2.storyPath(story.ID)))(t)) {
		t.Fatal("rebuilding missing index mutated canonical Story JSONL")
	}
}

func TestLegacyV090StoryCompatSchemaFreezeAndHotChoicesFallback(t *testing.T) {
	store, novaDir := newTestStoreWithNovaDir(t)
	now, storyID := time.Now().UTC().Format(time.RFC3339Nano), "st_legacy_v090"
	meta := StoryMeta{
		V: schemaVersion, Type: StoryEventTypeMeta, StoryID: storyID, Title: "Legacy Harbor", Origin: "Misty harbor",
		StoryTellerID: "rhythm", CurrentBranch: "main", Branches: map[string]BranchMeta{"main": {Head: "ev_legacy_1", CreatedAt: now}},
		CreatedAt: now, UpdatedAt: now,
	}
	turn := TurnEvent{V: schemaVersion, Type: StoryEventTypeTurn, ID: "ev_legacy_1", BranchID: "main", Ts: now, User: "Inspect pier", Narrative: "A lantern swings above the tide."}
	hot := HotChoicesEvent{storyEventHeader: newEventHeader(StoryEventTypeHotChoices, "hc_1", turn.ID, "main", now), Choices: []string{"Board skiff", "Wait for dawn"}}
	must(t, os.MkdirAll(store.storyDir(), 0o755))
	must(t, writeJSONL(store.storyPath(storyID), []any{meta, turn, hot}))

	ctx := ok(store.StoryContext(storyID, "main"))(t)
	if ctx.Meta.TitleSource != StoryTitleSourceUser || ctx.Meta.PlanningMode != StoryPlanningModeDisabled || ctx.Meta.Opening.Mode != StoryOpeningModeAI || ctx.Meta.ActorStateSchema == nil {
		t.Fatalf("legacy defaults/schema not normalized: %+v", ctx.Meta)
	}
	if ctx.Snapshot.CurrentTurn == nil || ctx.Snapshot.CurrentTurn.HotState == nil || len(ctx.Snapshot.CurrentTurn.HotState.Choices) != 2 {
		t.Fatalf("expected legacy HotChoices fallback, got %#v", ctx.Snapshot.CurrentTurn)
	}
	if matches, _ := filepath.Glob(filepath.Join(novaDir, "backups", "state-system-v6", "*", filepath.Base(store.storyPath(storyID)))); len(matches) == 0 {
		t.Fatal("expected backup file before freezing legacy story schema")
	}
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
	for i := range maxTokenUsageEventsPerAgent + 3 {
		must(t, store.AppendTokenUsageEvent(story.ID, TokenUsageEvent{
			ID: fmt.Sprintf("u-%02d", i), BranchID: "main", AgentKind: "interactive_story",
			CreatedAt:    base.Add(time.Duration(i) * time.Second).Format(time.RFC3339Nano),
			PromptTokens: 100 + i, CompletionTokens: 50, TotalTokens: 150 + i,
		}))
	}
	largeBody := strings.Repeat("Storm waves crash against the seawall. ", 5000)
	turn, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: "main", User: "Endure", Narrative: largeBody, Ops: []interactivestate.Op{setOp("scene.weather", "gale")},
	})
	must(t, err)
	snap := mustSnapshot(t, store, story.ID, "main")
	if len(snap.TokenUsageEvents) != maxTokenUsageEventsPerAgent || snap.TokenUsageEvents[0].ID != "u-03" || snap.TokenUsageEvents[len(snap.TokenUsageEvents)-1].ID != "u-12" {
		t.Fatalf("unexpected capped usage window: %+v", snap.TokenUsageEvents)
	}
	if snap.CurrentTurn == nil || snap.CurrentTurn.ID != turn.ID || len(snap.CurrentTurn.Narrative) != len(largeBody) || len(snap.Graph.Nodes) != 1 || snap.Graph.Nodes[0].ID != turn.ID || !snap.Graph.Nodes[0].Head {
		t.Fatalf("large turn snapshot/graph mismatch")
	}
	if len(ok(json.Marshal(snap))(t)) == 0 {
		t.Fatal("empty snapshot json")
	}
}
