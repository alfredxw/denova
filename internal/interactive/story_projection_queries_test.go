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
	for i := 1; i <= 14; i++ {
		ok(store.AppendTurn(story.ID, AppendTurnRequest{
			BranchID: "main", User: fmt.Sprintf("action %d", i), Narrative: fmt.Sprintf("narrative %d", i), Thinking: fmt.Sprintf("thought %d", i),
			DisplayEvents:        []DisplayEvent{{Role: "tool_call", Name: "lookup", Result: fmt.Sprintf("detail-%d", i)}},
			ModelContextMessages: []ModelContextMessage{{Role: "assistant", Content: fmt.Sprintf("narrative %d", i)}},
		}))(t)
	}

	seen := map[string]bool{}
	for cursor := ""; ; {
		page := ok(store.ReadHistoryPage(story.ID, "main", cursor, 5))(t)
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
	if len(seen) != 14 {
		t.Fatalf("paged %d turns, want 14", len(seen))
	}
	if _, err := store.ReadHistoryPage(story.ID, "main", "not-a-cursor", 5); err == nil {
		t.Fatal("expected invalid cursor rejection")
	}

	display := ok(store.DisplaySnapshot(story.ID, "main"))(t)
	if len(display.Turns) != storyDisplayPageTurns {
		t.Fatalf("display turns = %d, want %d", len(display.Turns), storyDisplayPageTurns)
	}
	latest := display.Turns[len(display.Turns)-1]
	if latest.ExecutionCursor == "" || len(latest.ModelContextMessages) != 0 || len(latest.DisplayEvents) != 1 || latest.DisplayEvents[0].Result != "" {
		t.Fatalf("display turn should defer heavy details: %+v", latest)
	}
	details := ok(store.ReadExecutionDetails(story.ID, "main", latest.ExecutionCursor))(t)
	if details.TurnID != latest.ID || details.Thinking != "thought 14" || len(details.DisplayEvents) != 1 || details.DisplayEvents[0].Result != "detail-14" {
		t.Fatalf("unexpected execution details: %+v", details)
	}
	if older := ok(store.ReadDisplayHistoryPage(story.ID, "main", display.HistoryBeforeCursor, 5))(t); len(older.Turns) != 4 || older.HasMore {
		t.Fatalf("older display page = %d has_more=%v, want 4 false", len(older.Turns), older.HasMore)
	}
}

func TestDisplaySnapshotAvoidsSingleCursorRescanStorm(t *testing.T) {
	store := newTestStore(t)
	story := createTestStory(t, store, CreateStoryRequest{Title: "Branched Display Perf"})
	rootTurn := ok(store.AppendTurn(story.ID, AppendTurnRequest{BranchID: "main", User: "u0", Narrative: "root"}))(t)
	branch := ok(store.CreateBranch(story.ID, CreateBranchRequest{ParentEventID: rootTurn.ID, Title: "Side"}))(t)
	// Advance main ahead so the fork point is distant from branch turns.
	for i := 1; i <= 35; i++ {
		ok(store.AppendTurn(story.ID, AppendTurnRequest{BranchID: "main", User: fmt.Sprintf("m%d", i), Narrative: strings.Repeat("main ", 20)}))(t)
	}
	for i := 1; i <= storyDisplayPageTurns; i++ {
		ok(store.AppendTurn(story.ID, AppendTurnRequest{BranchID: branch.ID, User: fmt.Sprintf("b%d", i), Narrative: fmt.Sprintf("side %d", i)}))(t)
	}

	fi := ok(os.Stat(store.storyPath(story.ID)))(t)
	snap := ok(store.DisplaySnapshot(story.ID, branch.ID))(t)
	stats := store.LastStoryJournalReplayStats(story.ID)
	if len(snap.Turns) != storyDisplayPageTurns || !snap.HasEarlierTurns {
		t.Fatalf("branch display turns=%d has_earlier=%v", len(snap.Turns), snap.HasEarlierTurns)
	}
	// With batched version-boundary scanning, bytes read stays near a single pass over the gap
	// rather than O(gap * SparseEvery) repeated rescans.
	if stats.BytesRead > fi.Size()*2 {
		t.Fatalf("branched DisplaySnapshot rescanned excessively: bytes_read=%d file_size=%d", stats.BytesRead, fi.Size())
	}

	// Also verify earliest 10-turn page where nextTargetID == "" avoids single-cursor stepping.
	story2 := createTestStory(t, store, CreateStoryRequest{Title: "Exact Page Size"})
	for i := 1; i <= 12; i++ {
		rewound := ok(store.AppendTurn(story2.ID, AppendTurnRequest{BranchID: "main", User: fmt.Sprintf("retry-%d", i), Narrative: strings.Repeat("draft ", 12)}))(t)
		must(t, store.RewindToTurnParent(story2.ID, RewindTurnRequest{BranchID: "main", TurnID: rewound.ID}))
	}
	for i := 1; i <= storyDisplayPageTurns; i++ {
		ok(store.AppendTurn(story2.ID, AppendTurnRequest{BranchID: "main", User: fmt.Sprintf("t%d", i), Narrative: fmt.Sprintf("n%d", i)}))(t)
	}
	fi2 := ok(os.Stat(store.storyPath(story2.ID)))(t)
	snap2 := ok(store.DisplaySnapshot(story2.ID, "main"))(t)
	stats2 := store.LastStoryJournalReplayStats(story2.ID)
	if len(snap2.Turns) != storyDisplayPageTurns || snap2.HasEarlierTurns {
		t.Fatalf("exact page turns=%d has_earlier=%v", len(snap2.Turns), snap2.HasEarlierTurns)
	}
	if stats2.BytesRead > fi2.Size()*2 {
		t.Fatalf("earliest page DisplaySnapshot rescanned excessively: bytes_read=%d file_size=%d", stats2.BytesRead, fi2.Size())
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
		must(t, err)
		return turn
	}

	first := appendTurn("main", "Opening", 1)
	original := appendTurn("main", "Original promise", 7)
	originalSnap := mustSnapshot(t, store, story.ID, "main")
	must(t, store.RewindToTurnParent(story.ID, RewindTurnRequest{BranchID: "main", TurnID: original.ID}))
	alt := appendTurn("main", "Different promise", 3)
	branch := ok(store.CreateBranch(story.ID, CreateBranchRequest{ParentEventID: first.ID, Title: "Other"}))(t)
	appendTurn(branch.ID, "Other branch future", 50)
	must(t, store.Close())

	store = NewStore(workspace)
	t.Cleanup(func() { _ = store.Close() })
	journalBefore := ok(os.ReadFile(store.storyPath(story.ID)))(t)

	scene := ok(store.ReadSceneAtTurn(context.Background(), story.ID, "main", original.ID, original.ID))(t)
	if scene.Turn.ID != original.ID || scene.PreviousTurn == nil || scene.PreviousTurn.ID != first.ID || !reflect.DeepEqual(scene.State.State, originalSnap.State) {
		t.Fatalf("unexpected discarded scene projection: %+v", scene)
	}
	if _, err := store.ReadSceneAtTurn(context.Background(), story.ID, branch.ID, alt.ID, alt.ID); !errors.Is(err, ErrStorySceneNotFound) {
		t.Fatalf("expected ErrStorySceneNotFound for unreachable turn, got %v", err)
	}

	s2 := createTestStory(t, store, CreateStoryRequest{Title: "Branch edit"})
	shared := appendSimpleTurn(t, store, s2.ID, "main", "Start", "Shared opening")
	b2 := ok(store.CreateBranch(s2.ID, CreateBranchRequest{ParentEventID: shared.ID, Title: "Fork"}))(t)
	ok(store.UpdateTurnNarrative(s2.ID, UpdateTurnNarrativeRequest{BranchID: "main", TurnID: shared.ID, Narrative: "Main-only edit"}))(t)
	if _, err := store.ReadSceneAtTurn(context.Background(), s2.ID, "main", shared.ID, shared.ID); !errors.Is(err, ErrStorySceneRevisionConflict) {
		t.Fatalf("stale main revision should conflict, got %v", err)
	}
	if branchScene, err := store.ReadSceneAtTurn(context.Background(), s2.ID, b2.ID, shared.ID, shared.ID); err != nil || branchScene.Turn.Narrative != "Shared opening" {
		t.Fatalf("branch should keep original inherited narrative: %+v %v", branchScene.Turn, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := store.ReadSceneAtTurn(ctx, story.ID, "main", alt.ID, alt.ID); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	release := ok(localfs.AcquireLease(context.Background(), store.storyPath(story.ID)+".mutation.lock"))(t)
	defer release()
	store.mu.Lock()
	defer store.mu.Unlock()
	tctx, tcancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer tcancel()
	if _, err := store.ReadSceneAtTurn(tctx, story.ID, "main", alt.ID, alt.ID); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline exceeded under writer lease, got %v", err)
	}
	if !bytes.HasPrefix(ok(os.ReadFile(store.storyPath(story.ID)))(t), journalBefore) {
		t.Fatal("read-only scene projection unexpectedly rewrote historical bytes")
	}
}

func TestReadActivityMentionsAndHistorySearch(t *testing.T) {
	store := newTestStore(t)
	story := createTestStory(t, store, CreateStoryRequest{Title: "Queries"})
	first := appendSimpleTurn(t, store, story.ID, "main", "Enter harbor", "Lanterns flicker over the foggy harbor pier.")
	second := appendSimpleTurn(t, store, story.ID, "main", "Inspect lock", "A rusty brass key rests beside the harbor gate.")
	branch := ok(store.CreateBranch(story.ID, CreateBranchRequest{ParentEventID: first.ID, Title: "Alt"}))(t)
	old := appendSimpleTurn(t, store, story.ID, branch.ID, "Flee", "Footsteps vanish down the alley.")
	_, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: branch.ID, ExpectedParentID: &old.ID, ReplaceTurnID: old.ID,
		User: "Flee", Narrative: "A different alley leads back to the brass lantern.",
	})
	must(t, err)

	from, until := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	activity := ok(store.ReadActivity(context.Background(), story.ID, from, until))(t)
	if len(activity.TurnTimes) != 3 || activity.NewBranches != 1 {
		t.Fatalf("activity = %+v, want 3 turns and 1 branch", activity)
	}

	must(t, store.Close())
	path := store.storyPath(story.ID)
	canonical := ok(os.ReadFile(path))(t)
	_ = os.Remove(conversationjournal.SidecarPath(path))
	reopened := NewStore(store.Root())
	t.Cleanup(func() { _ = reopened.Close() })
	if rebuilt, err := reopened.ReadActivity(context.Background(), story.ID, from, until); err != nil || !reflect.DeepEqual(rebuilt, activity) {
		t.Fatalf("rebuilt activity = %+v want %+v err=%v", rebuilt, activity, err)
	}
	if !bytes.Equal(ok(os.ReadFile(path))(t), canonical) {
		t.Fatal("index rebuild mutated canonical JSONL")
	}

	if mentions, err := reopened.FindNarrativeMentions(context.Background(), story.ID, "main", "harbor", ""); err != nil || len(mentions.Hits) != 2 {
		t.Fatalf("mentions = %+v err=%v", mentions, err)
	}
	if _, err := reopened.FindNarrativeMentions(context.Background(), story.ID, "main", "  ", ""); err == nil {
		t.Fatal("expected empty mention query error")
	}

	if allRes := ok(reopened.SearchStoryHistory(story.ID, "main", StoryHistorySearchRequest{Keywords: []string{"harbor", "brass"}, Match: "all", Limit: 5}))(t); len(allRes.Hits) != 1 || allRes.Hits[0].TurnID != second.ID {
		t.Fatalf("match=all search = %+v", allRes)
	}
	anyRes := ok(reopened.SearchStoryHistory(story.ID, "main", StoryHistorySearchRequest{Keywords: []string{"harbor"}, Match: "any", Limit: 1}))(t)
	if len(anyRes.Hits) != 1 || anyRes.NextCursor == "" {
		t.Fatalf("paged search page 1 = %+v", anyRes)
	}
	if page2 := ok(reopened.SearchStoryHistory(story.ID, "main", StoryHistorySearchRequest{Keywords: []string{"harbor"}, Match: "any", Limit: 1, Cursor: anyRes.NextCursor}))(t); len(page2.Hits) != 1 || page2.Hits[0].TurnID == anyRes.Hits[0].TurnID {
		t.Fatalf("paged search page 2 = %+v", page2)
	}
	if beforeRes := ok(reopened.SearchStoryHistory(story.ID, "main", StoryHistorySearchRequest{Keywords: []string{"harbor"}, BeforeTurnID: second.ID, Limit: 5}))(t); len(beforeRes.Hits) != 1 || beforeRes.Hits[0].TurnID != first.ID {
		t.Fatalf("before_turn_id search = %+v", beforeRes)
	}
}

func TestExtensionRecordsPreviewStoriesAndPresentationPatches(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	story := createTestStory(t, store, CreateStoryRequest{Title: "Extensions"})
	turn := appendSimpleTurn(t, store, story.ID, "main", "Enter", "Original prose")
	before := mustSnapshot(t, store, story.ID, "main")

	rec := ExtensionRecord{Owner: "game/test", Key: "scene", TurnID: turn.ID, SourceRevision: turn.ID, SchemaVersion: 1, Value: json.RawMessage(`{"lines":["Original prose"]}`)}
	rev := ok(store.SetExtensionRecord(ctx, story.ID, "main", 0, rec))(t)
	if rev == 0 {
		t.Fatal("expected non-zero extension revision")
	}
	if _, err := store.SetExtensionRecord(ctx, story.ID, "main", 0, rec); !errors.Is(err, conversationjournal.ErrConflict) {
		t.Fatalf("expected CAS conflict, got %v", err)
	}
	if mustSnapshot(t, store, story.ID, "main").ContextRevision != before.ContextRevision {
		t.Fatal("extension record should not alter story context revision")
	}
	ok(store.SetExtensionRecord(ctx, story.ID, "", 0, ExtensionRecord{Owner: "game/test", Key: "prefs", SchemaVersion: 2, Value: json.RawMessage(`{"speed":2}`)}))(t)
	if addrs := ok(store.ExtensionRecordAddresses(story.ID, "game/test"))(t); len(addrs) != 1 || addrs[0].Key != "prefs" {
		t.Fatalf("ExtensionRecordAddresses = %+v", addrs)
	}

	must(t, store.Close())
	if indices, err := filepath.Glob(filepath.Join(store.Root(), "interactive", "story", "*.idx.json")); err == nil {
		for _, p := range indices {
			_ = os.Remove(p)
		}
	}
	reopened := NewStore(store.Root())
	t.Cleanup(func() { _ = reopened.Close() })
	if loaded, loadedRev, err := reopened.ExtensionRecord(ctx, story.ID, "main", rec); err != nil || loadedRev != rev || string(loaded.Value) != string(rec.Value) {
		t.Fatalf("recovered extension = %+v %d %v", loaded, loadedRev, err)
	}
	ok(reopened.UpdateTurnNarrative(story.ID, UpdateTurnNarrativeRequest{BranchID: "main", TurnID: turn.ID, Narrative: "Edited"}))(t)
	if _, err := reopened.SetExtensionRecord(ctx, story.ID, "main", rev, rec); !errors.Is(err, conversationjournal.ErrConflict) {
		t.Fatalf("stale narrative source accepted: %v", err)
	}

	preview := createTestStory(t, reopened, CreateStoryRequest{Title: "Preview", Preview: true})
	if err := reopened.SelectStory(preview.ID); err == nil {
		t.Fatal("preview story should not be selectable via SelectStory")
	}

	bg := PresentationMaterial{ItemID: "station", AssetID: "day", Path: "assets/day.png", Name: "Day", Focus: &ImageFocus{X: 0.2, Y: 0.8}}
	hero := PresentationMaterial{ItemID: "hero", AssetID: "calm", Path: "assets/calm.png", Name: "Calm"}
	base := &TurnPresentation{Background: &bg, Characters: []PresentationMaterial{hero}}
	resolve := func(item, asset, _ string) (PresentationMaterial, error) {
		if asset == "missing" {
			return PresentationMaterial{}, errors.New("missing")
		}
		return PresentationMaterial{ItemID: item, AssetID: asset, Path: "assets/" + asset + ".png", Name: asset}, nil
	}
	if retained, _ := ApplyPresentationPatch(base, json.RawMessage(`{"background":{"item_id":"station","asset_id":"day","focus":{"x":1,"y":1}}}`), nil, resolve); !reflect.DeepEqual(retained.Background.Focus, bg.Focus) {
		t.Fatal("same-image selection should preserve user focus")
	}
	got, receipt := ApplyPresentationPatch(base, json.RawMessage(`{"background":{"item_id":"station","asset_id":"missing"},"characters":[{"item_id":"hero","asset_id":"happy"},false,{"item_id":"friend","asset_id":"calm"}]}`), nil, resolve)
	if receipt.Applied != 2 || receipt.Ignored != 2 || got.Background.AssetID != "day" || len(got.Characters) != 2 {
		t.Fatalf("partial presentation patch = %+v %+v", got, receipt)
	}
	if cleared, r := ApplyPresentationPatch(got, json.RawMessage(`{"background":null,"characters":[{"item_id":"hero","asset_id":null}]}`), nil, resolve); cleared.Background != nil || len(cleared.Characters) != 1 || r.Applied != 2 {
		t.Fatalf("explicit removal = %+v %+v", cleared, r)
	}
	if disabled, r := ApplyPresentationPatch(base, json.RawMessage(`{"background":null}`), &StoryPresentationSettings{}, resolve); !reflect.DeepEqual(disabled, base) || r.Ignored != 1 {
		t.Fatalf("disabled layer modified: %+v %+v", disabled, r)
	}

	presStory := createTestStory(t, reopened, CreateStoryRequest{Title: "PresPersist", PlanningMode: StoryPlanningModeDisabled})
	t1, _, err := reopened.AppendTurnWithState(presStory.ID, AppendTurnWithStateRequest{
		BranchID: "main", User: "Enter", Narrative: "Day.", TurnResult: &TurnResult{Choices: fiveChoices("Go"), Presentation: base},
	})
	must(t, err)
	ok(reopened.UpdateStory(presStory.ID, UpdateStoryRequest{PresentationSettings: &StoryPresentationSettings{Background: false, Characters: true}}))(t)
	if ctxData := ok(reopened.StoryContext(presStory.ID, "main"))(t); ctxData.Meta.PresentationSettings.Background || ctxData.Snapshot.CurrentTurn.ID != t1.ID || !strings.Contains(ctxData.Snapshot.CurrentTurn.TurnResult.Presentation.Background.Path, "day.png") {
		t.Fatalf("presentation persistence mismatch: %+v", ctxData.Meta.PresentationSettings)
	}
}
