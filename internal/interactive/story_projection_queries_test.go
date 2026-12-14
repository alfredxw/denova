package interactive

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"denova/internal/agents/conversationjournal"
	"denova/internal/localfs"
)

func TestHistoryPagingAndDisplayExecutionDetails(t *testing.T) {
	store := newTestStore(t)
	story := createTestStory(t, store, CreateStoryRequest{Title: "History Paging"})
	turns := make([]TurnEvent, 0, 14)
	for i := 1; i <= 14; i++ {
		turn, err := store.AppendTurn(story.ID, AppendTurnRequest{
			BranchID:             "main",
			User:                 fmt.Sprintf("action %d", i),
			Narrative:            fmt.Sprintf("narrative %d", i),
			Thinking:             fmt.Sprintf("thought %d", i),
			DisplayEvents:        []DisplayEvent{{Role: "tool_call", Name: "lookup", Result: fmt.Sprintf("detail-%d", i)}},
			ModelContextMessages: []ModelContextMessage{{Role: "assistant", Content: fmt.Sprintf("narrative %d", i)}},
		})
		if err != nil {
			t.Fatal(err)
		}
		turns = append(turns, turn)
	}

	// Walk ReadHistoryPage backwards without duplicates.
	seen := map[string]bool{}
	var cursor string
	for {
		page, err := store.ReadHistoryPage(story.ID, "main", cursor, 5)
		if err != nil {
			t.Fatal(err)
		}
		for _, turn := range page.Turns {
			if seen[turn.ID] {
				t.Fatalf("duplicate turn %s across history pages", turn.ID)
			}
			seen[turn.ID] = true
		}
		if !page.HasMore {
			break
		}
		cursor = page.BeforeCursor
	}
	if len(seen) != len(turns) {
		t.Fatalf("paged %d turns, want %d", len(seen), len(turns))
	}

	// Reject malformed/stale cursors.
	if _, err := store.ReadHistoryPage(story.ID, "main", "not-a-cursor", 5); err == nil {
		t.Fatal("expected invalid cursor rejection")
	}

	// DisplaySnapshot defers heavy execution details, recoverable via ReadExecutionDetails.
	display, err := store.DisplaySnapshot(story.ID, "main")
	if err != nil {
		t.Fatal(err)
	}
	if len(display.Turns) != storyDisplayPageTurns {
		t.Fatalf("display turns = %d, want %d", len(display.Turns), storyDisplayPageTurns)
	}
	latest := display.Turns[len(display.Turns)-1]
	if latest.ExecutionCursor == "" {
		t.Fatalf("latest display turn should expose execution cursor: %+v", latest)
	}
	if len(latest.ModelContextMessages) != 0 || len(latest.DisplayEvents) != 1 || latest.DisplayEvents[0].Result != "" {
		t.Fatalf("display turn should defer heavy tool results and omit model context: %+v", latest)
	}
	details, err := store.ReadExecutionDetails(story.ID, "main", latest.ExecutionCursor)
	if err != nil {
		t.Fatal(err)
	}
	if details.TurnID != latest.ID || details.Thinking != "thought 14" || len(details.DisplayEvents) != 1 || details.DisplayEvents[0].Result != "detail-14" {
		t.Fatalf("unexpected execution details: %+v", details)
	}
	olderPage, err := store.ReadDisplayHistoryPage(story.ID, "main", display.HistoryBeforeCursor, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(olderPage.Turns) != 4 || olderPage.HasMore {
		t.Fatalf("older display page = %d has_more=%v, want 4 false", len(olderPage.Turns), olderPage.HasMore)
	}
}

func TestReadSceneAtTurnAncestryRevisionsAndCancellation(t *testing.T) {
	workspace := t.TempDir()
	store := NewStore(workspace)
	story := createTestStory(t, store, CreateStoryRequest{Title: "Recorded scenes"})
	appendTurn := func(branch, text string, affection int) TurnEvent {
		t.Helper()
		turn, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
			BranchID: branch, Narrative: text,
			ActorOps: []ActorStateOp{{Op: "set", ActorID: "protagonist", FieldID: "affection", Value: affection}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return turn
	}

	first := appendTurn("main", "Opening", 1)
	original := appendTurn("main", "Original promise", 7)
	originalSnap, err := store.Snapshot(story.ID, "main")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RewindToTurnParent(story.ID, RewindTurnRequest{BranchID: "main", TurnID: original.ID}); err != nil {
		t.Fatal(err)
	}
	alt := appendTurn("main", "Different promise", 3)
	branch, err := store.CreateBranch(story.ID, CreateBranchRequest{ParentEventID: first.ID, Title: "Other"})
	if err != nil {
		t.Fatal(err)
	}
	appendTurn(branch.ID, "Other branch future", 50)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	store = NewStore(workspace)
	t.Cleanup(func() { _ = store.Close() })
	journalBefore, err := os.ReadFile(store.storyPath(story.ID))
	if err != nil {
		t.Fatal(err)
	}

	scene, err := store.ReadSceneAtTurn(context.Background(), story.ID, "main", original.ID, original.ID)
	if err != nil {
		t.Fatal(err)
	}
	if scene.Turn.ID != original.ID || scene.PreviousTurn == nil || scene.PreviousTurn.ID != first.ID || !reflect.DeepEqual(scene.State.State, originalSnap.State) {
		t.Fatalf("unexpected discarded scene projection: %+v", scene)
	}
	if _, err := store.ReadSceneAtTurn(context.Background(), story.ID, branch.ID, alt.ID, alt.ID); !errors.Is(err, ErrStorySceneNotFound) {
		t.Fatalf("expected ErrStorySceneNotFound for unreachable turn, got %v", err)
	}

	// Branch-scoped narrative revision conflict check on latest turn of a forked story.
	s2 := createTestStory(t, store, CreateStoryRequest{Title: "Branch edit"})
	shared := appendSimpleTurn(t, store, s2.ID, "main", "Start", "Shared opening")
	b2, err := store.CreateBranch(s2.ID, CreateBranchRequest{ParentEventID: shared.ID, Title: "Fork"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateTurnNarrative(s2.ID, UpdateTurnNarrativeRequest{BranchID: "main", TurnID: shared.ID, Narrative: "Main-only edit"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ReadSceneAtTurn(context.Background(), s2.ID, "main", shared.ID, shared.ID); !errors.Is(err, ErrStorySceneRevisionConflict) {
		t.Fatalf("stale main revision should conflict, got %v", err)
	}
	branchScene, err := store.ReadSceneAtTurn(context.Background(), s2.ID, b2.ID, shared.ID, shared.ID)
	if err != nil || branchScene.Turn.Narrative != "Shared opening" {
		t.Fatalf("branch should keep original inherited narrative: %+v %v", branchScene.Turn, err)
	}

	// Cancellation under lease contention and pre-canceled context.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := store.ReadSceneAtTurn(ctx, story.ID, "main", alt.ID, alt.ID); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	release, err := localfs.AcquireLease(context.Background(), store.storyPath(story.ID)+".mutation.lock")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	store.mu.Lock()
	defer store.mu.Unlock()
	tctx, tcancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer tcancel()
	if _, err := store.ReadSceneAtTurn(tctx, story.ID, "main", alt.ID, alt.ID); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline exceeded under writer lease, got %v", err)
	}

	// Canonical journal was untouched by read-only scene projections.
	journalAfter, err := os.ReadFile(store.storyPath(story.ID))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(journalAfter, journalBefore) {
		t.Fatal("read-only scene projection unexpectedly rewrote historical bytes")
	}
}

func TestReadActivityMentionsAndHistorySearch(t *testing.T) {
	store := newTestStore(t)
	story := createTestStory(t, store, CreateStoryRequest{Title: "Queries"})
	first := appendSimpleTurn(t, store, story.ID, "main", "Enter harbor", "Lanterns flicker over the foggy harbor pier.")
	second := appendSimpleTurn(t, store, story.ID, "main", "Inspect lock", "A rusty brass key rests beside the harbor gate.")
	branch, err := store.CreateBranch(story.ID, CreateBranchRequest{ParentEventID: first.ID, Title: "Alt"})
	if err != nil {
		t.Fatal(err)
	}
	old := appendSimpleTurn(t, store, story.ID, branch.ID, "Flee", "Footsteps vanish down the alley.")
	if _, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: branch.ID, ExpectedParentID: &old.ID, ReplaceTurnID: old.ID,
		User: "Flee", Narrative: "A different alley leads back to the brass lantern.",
	}); err != nil {
		t.Fatal(err)
	}

	from, until := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	activity, err := store.ReadActivity(context.Background(), story.ID, from, until)
	if err != nil || len(activity.TurnTimes) != 3 || activity.NewBranches != 1 {
		t.Fatalf("activity = %+v err=%v, want 3 distinct retained turns and 1 branch", activity, err)
	}

	// Rebuilding missing index must preserve activity without altering canonical JSONL.
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	path := store.storyPath(story.ID)
	canonical, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(conversationjournal.SidecarPath(path))
	reopened := NewStore(store.Root())
	t.Cleanup(func() { _ = reopened.Close() })
	rebuilt, err := reopened.ReadActivity(context.Background(), story.ID, from, until)
	if err != nil || !reflect.DeepEqual(rebuilt, activity) {
		t.Fatalf("rebuilt activity = %+v want %+v err=%v", rebuilt, activity, err)
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(after, canonical) {
		t.Fatalf("index rebuild mutated canonical JSONL: %v", err)
	}

	// FindNarrativeMentions.
	mentions, err := reopened.FindNarrativeMentions(context.Background(), story.ID, "main", "harbor", "")
	if err != nil || len(mentions.Hits) != 2 {
		t.Fatalf("mentions = %+v err=%v", mentions, err)
	}
	if _, err := reopened.FindNarrativeMentions(context.Background(), story.ID, "main", "  ", ""); err == nil {
		t.Fatal("expected empty mention query error")
	}

	// SearchStoryHistory (match=all, before_turn_id, paging).
	allRes, err := reopened.SearchStoryHistory(story.ID, "main", StoryHistorySearchRequest{
		Keywords: []string{"harbor", "brass"}, Match: "all", Limit: 5,
	})
	if err != nil || len(allRes.Hits) != 1 || allRes.Hits[0].TurnID != second.ID {
		t.Fatalf("match=all search = %+v err=%v", allRes, err)
	}
	anyRes, err := reopened.SearchStoryHistory(story.ID, "main", StoryHistorySearchRequest{
		Keywords: []string{"harbor"}, Match: "any", Limit: 1,
	})
	if err != nil || len(anyRes.Hits) != 1 || anyRes.NextCursor == "" {
		t.Fatalf("paged search page 1 = %+v err=%v", anyRes, err)
	}
	page2, err := reopened.SearchStoryHistory(story.ID, "main", StoryHistorySearchRequest{
		Keywords: []string{"harbor"}, Match: "any", Limit: 1, Cursor: anyRes.NextCursor,
	})
	if err != nil || len(page2.Hits) != 1 || page2.Hits[0].TurnID == anyRes.Hits[0].TurnID {
		t.Fatalf("paged search page 2 = %+v err=%v", page2, err)
	}
	beforeRes, err := reopened.SearchStoryHistory(story.ID, "main", StoryHistorySearchRequest{
		Keywords: []string{"harbor"}, BeforeTurnID: second.ID, Limit: 5,
	})
	if err != nil || len(beforeRes.Hits) != 1 || beforeRes.Hits[0].TurnID != first.ID {
		t.Fatalf("before_turn_id search = %+v err=%v", beforeRes, err)
	}
}

func TestExtensionRecordsPreviewStoriesAndPresentationPatches(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	story := createTestStory(t, store, CreateStoryRequest{Title: "Extensions"})
	turn := appendSimpleTurn(t, store, story.ID, "main", "Enter", "Original prose")
	before, err := store.Snapshot(story.ID, "main")
	if err != nil {
		t.Fatal(err)
	}

	rec := ExtensionRecord{Owner: "game/test", Key: "scene", TurnID: turn.ID, SourceRevision: turn.ID, SchemaVersion: 1, Value: json.RawMessage(`{"lines":["Original prose"]}`)}
	rev, err := store.SetExtensionRecord(ctx, story.ID, "main", 0, rec)
	if err != nil || rev == 0 {
		t.Fatalf("SetExtensionRecord = %d, %v", rev, err)
	}
	if _, err := store.SetExtensionRecord(ctx, story.ID, "main", 0, rec); !errors.Is(err, conversationjournal.ErrConflict) {
		t.Fatalf("expected CAS conflict, got %v", err)
	}
	after, err := store.Snapshot(story.ID, "main")
	if err != nil || after.ContextRevision != before.ContextRevision {
		t.Fatalf("extension record should not alter story context revision: %v", err)
	}
	prefs := ExtensionRecord{Owner: "game/test", Key: "prefs", SchemaVersion: 2, Value: json.RawMessage(`{"speed":2}`)}
	if _, err := store.SetExtensionRecord(ctx, story.ID, "", 0, prefs); err != nil {
		t.Fatal(err)
	}
	addrs, err := store.ExtensionRecordAddresses(story.ID, "game/test")
	if err != nil || len(addrs) != 1 || addrs[0].Key != "prefs" {
		t.Fatalf("ExtensionRecordAddresses = %+v %v", addrs, err)
	}

	// Rebuild from JSONL after removing sidecars.
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if indices, err := filepath.Glob(filepath.Join(store.Root(), "interactive", "story", "*.idx.json")); err == nil {
		for _, p := range indices {
			_ = os.Remove(p)
		}
	}
	reopened := NewStore(store.Root())
	t.Cleanup(func() { _ = reopened.Close() })
	loaded, loadedRev, err := reopened.ExtensionRecord(ctx, story.ID, "main", rec)
	if err != nil || loadedRev != rev || string(loaded.Value) != string(rec.Value) {
		t.Fatalf("recovered extension = %+v %d %v", loaded, loadedRev, err)
	}
	if _, err := reopened.UpdateTurnNarrative(story.ID, UpdateTurnNarrativeRequest{BranchID: "main", TurnID: turn.ID, Narrative: "Edited"}); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.SetExtensionRecord(ctx, story.ID, "main", rev, rec); !errors.Is(err, conversationjournal.ErrConflict) {
		t.Fatalf("stale narrative source accepted: %v", err)
	}

	// Preview stories do not steal ordinary selection.
	preview, err := reopened.CreateStory(CreateStoryRequest{Title: "Preview", Preview: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := reopened.SelectStory(preview.ID); err == nil {
		t.Fatal("preview story should not be selectable via SelectStory")
	}

	// Presentation patch preserves user focus, ignores invalid items, and honors disabled layers.
	bg := PresentationMaterial{ItemID: "station", AssetID: "day", Path: "assets/day.png", Name: "Day", Focus: &ImageFocus{X: 0.2, Y: 0.8}}
	hero := PresentationMaterial{ItemID: "hero", AssetID: "calm", Path: "assets/calm.png", Name: "Calm"}
	base := &TurnPresentation{Background: &bg, Characters: []PresentationMaterial{hero}}
	resolve := func(item, asset, _ string) (PresentationMaterial, error) {
		if asset == "missing" {
			return PresentationMaterial{}, errors.New("missing")
		}
		return PresentationMaterial{ItemID: item, AssetID: asset, Path: "assets/" + asset + ".png", Name: asset}, nil
	}
	retained, _ := ApplyPresentationPatch(base, json.RawMessage(`{"background":{"item_id":"station","asset_id":"day","focus":{"x":1,"y":1}}}`), nil, resolve)
	if !reflect.DeepEqual(retained.Background.Focus, bg.Focus) {
		t.Fatal("same-image selection should preserve user focus")
	}
	got, receipt := ApplyPresentationPatch(base, json.RawMessage(`{"background":{"item_id":"station","asset_id":"missing"},"characters":[{"item_id":"hero","asset_id":"happy"},false,{"item_id":"friend","asset_id":"calm"}]}`), nil, resolve)
	if receipt.Applied != 2 || receipt.Ignored != 2 || got.Background.AssetID != "day" || len(got.Characters) != 2 {
		t.Fatalf("partial presentation patch = %+v %+v", got, receipt)
	}
	cleared, receipt := ApplyPresentationPatch(got, json.RawMessage(`{"background":null,"characters":[{"item_id":"hero","asset_id":null}]}`), nil, resolve)
	if cleared.Background != nil || len(cleared.Characters) != 1 || receipt.Applied != 2 {
		t.Fatalf("explicit removal = %+v %+v", cleared, receipt)
	}
	disabled, receipt := ApplyPresentationPatch(base, json.RawMessage(`{"background":null}`), &StoryPresentationSettings{}, resolve)
	if !reflect.DeepEqual(disabled, base) || receipt.Ignored != 1 {
		t.Fatalf("disabled layer modified: %+v %+v", disabled, receipt)
	}

	// Verify presentation settings & snapshots survive reopen and branching.
	presStory := createTestStory(t, reopened, CreateStoryRequest{Title: "PresPersist", PlanningMode: StoryPlanningModeDisabled})
	t1, _, err := reopened.AppendTurnWithState(presStory.ID, AppendTurnWithStateRequest{
		BranchID: "main", User: "Enter", Narrative: "Day.",
		TurnResult: &TurnResult{Choices: fiveChoices("Go"), Presentation: base},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.UpdateStory(presStory.ID, UpdateStoryRequest{PresentationSettings: &StoryPresentationSettings{Background: false, Characters: true}}); err != nil {
		t.Fatal(err)
	}
	ctxData, err := reopened.StoryContext(presStory.ID, "main")
	if err != nil || ctxData.Meta.PresentationSettings.Background || ctxData.Snapshot.CurrentTurn.ID != t1.ID || !strings.Contains(ctxData.Snapshot.CurrentTurn.TurnResult.Presentation.Background.Path, "day.png") {
		t.Fatalf("presentation persistence mismatch: %+v %v", ctxData.Meta.PresentationSettings, err)
	}
}
