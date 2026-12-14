package interactive

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"denova/config"
	"denova/internal/agents/conversationconfig"
	"denova/internal/agents/conversationjournal"
	"denova/internal/agents/sessionjournal"
	interactivestate "denova/internal/interactive/state"
	agentsession "github.com/alfredxw/denova/agent/session"
)

func TestBranchLifecycleSwitchDeleteAndParentChain(t *testing.T) {
	store := newTestStore(t)
	story := createTestStory(t, store, CreateStoryRequest{Title: "Forking Paths"})
	t1, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: "main", User: "Enter town", Narrative: "Bells ring.",
		Ops: []interactivestate.Op{setOp("characters.Lin.hp", 80)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: "main", User: "Visit tavern", Narrative: "Warm fire.",
		Ops: []interactivestate.Op{setOp("characters.Lin.hp", 70)},
	}); err != nil {
		t.Fatal(err)
	}

	br, err := store.CreateBranch(story.ID, CreateBranchRequest{ParentEventID: t1.ID, Title: "Alt Path"})
	if err != nil || br.From != "main" || br.FromEvent != t1.ID || !br.Current {
		t.Fatalf("CreateBranch = %#v err=%v", br, err)
	}
	snap, err := store.Snapshot(story.ID, br.ID)
	if err != nil || snap.TurnCount != 1 || getPath(snap.State, "characters.Lin.hp") != 80.0 {
		t.Fatalf("branch snapshot = count:%d hp:%v err=%v", snap.TurnCount, getPath(snap.State, "characters.Lin.hp"), err)
	}

	// Empty branch can be deleted; main cannot.
	if err := store.DeleteBranch(story.ID, "main"); err == nil {
		t.Fatal("expected deleting main branch to fail")
	}
	if err := store.DeleteBranch(story.ID, br.ID); err != nil {
		t.Fatalf("DeleteBranch empty failed: %v", err)
	}

	// Non-empty branch cannot be deleted.
	br2, err := store.CreateBranch(story.ID, CreateBranchRequest{ParentEventID: t1.ID, Title: "Occupied"})
	if err != nil {
		t.Fatal(err)
	}
	appendSimpleTurn(t, store, story.ID, br2.ID, "Take roof", "Wind howls.")
	if err := store.DeleteBranch(story.ID, br2.ID); err == nil {
		t.Fatal("expected deleting non-empty branch to fail")
	}
	if err := store.SwitchBranch(story.ID, "main"); err != nil {
		t.Fatalf("SwitchBranch failed: %v", err)
	}
	branches, err := store.Branches(story.ID)
	if err != nil || len(branches) != 2 || !branches[0].Current || branches[0].ID != "main" {
		t.Fatalf("Branches = %#v err=%v", branches, err)
	}
}

func TestRegenerateVersionSwitchRewindAndColdReplay(t *testing.T) {
	store := newTestStore(t)
	story := createTestStory(t, store, CreateStoryRequest{Title: "Versions", PlanningMode: StoryPlanningModeEnabled})
	parentPlan, selectedPlan := "## Direction\n\nLook for the observatory.", "## Direction\n\nExplore the garden."

	t1, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: "main", User: "Arrive", Narrative: "You reach the courtyard.",
		Ops:        []interactivestate.Op{setOp("characters.Lin.hp", 67)},
		TurnResult: &TurnResult{Choices: fiveChoices("c1"), PlanUpdate: strPtr(parentPlan)},
	})
	if err != nil {
		t.Fatal(err)
	}
	selected, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: "main", User: "Open gate", Narrative: "You step into the garden.",
		Ops:        []interactivestate.Op{setOp("characters.Lin.location", "garden")},
		TurnResult: &TurnResult{Choices: fiveChoices("c2"), PlanUpdate: strPtr(selectedPlan)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendStateDelta(story.ID, AppendStateDeltaRequest{
		BranchID: "main", ParentID: selected.ID,
		Ops: []interactivestate.Op{setOp("characters.Lin.location", "garden path")},
	}); err != nil {
		t.Fatal(err)
	}

	// Regenerating latest turn replaces it while preserving parent plan when PlanUpdate is omitted.
	alt, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: "main", ReplaceTurnID: selected.ID, User: "Open gate", Narrative: "The gate opens into a vault.",
		Ops:        []interactivestate.Op{setOp("characters.Lin.location", "vault")},
		TurnResult: &TurnResult{Choices: fiveChoices("c3")},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Historical turn cannot be switched.
	if err := store.SwitchTurnVersion(story.ID, SwitchTurnVersionRequest{BranchID: "main", TurnID: t1.ID, VersionTurnID: selected.ID}); err == nil {
		t.Fatal("expected switching non-latest turn to fail")
	}
	// Switch back to selected version; both state delta and selected plan must be restored.
	if err := store.SwitchTurnVersion(story.ID, SwitchTurnVersionRequest{BranchID: "main", TurnID: alt.ID, VersionTurnID: selected.ID}); err != nil {
		t.Fatalf("SwitchTurnVersion failed: %v", err)
	}
	snap, err := store.Snapshot(story.ID, "main")
	if err != nil {
		t.Fatal(err)
	}
	if getPath(snap.State, "characters.Lin.hp") != 67.0 || getPath(snap.State, "characters.Lin.location") != "garden path" || snap.TurnCount != 2 {
		t.Fatalf("selected state = hp:%v loc:%v depth:%d", getPath(snap.State, "characters.Lin.hp"), getPath(snap.State, "characters.Lin.location"), snap.TurnCount)
	}
	if snap.BranchPlan == nil || snap.BranchPlan.Markdown != selectedPlan {
		t.Fatalf("selected plan = %#v, want %q", snap.BranchPlan, selectedPlan)
	}
	if len(snap.CurrentTurn.Versions) != 2 {
		t.Fatalf("expected 2 versions on latest turn, got %d", len(snap.CurrentTurn.Versions))
	}

	// Cold reload after removing rebuildable index preserves regeneration parent context.
	_ = store.Close()
	_ = os.Remove(conversationjournal.SidecarPath(store.storyPath(story.ID)))
	before, err := store.StoryContextAtTurnParent(story.ID, "main", selected.ID)
	if err != nil {
		t.Fatal(err)
	}
	if getPath(before.Snapshot.State, "characters.Lin.hp") != 67.0 || getPath(before.Snapshot.State, "characters.Lin.location") != nil || before.Snapshot.TurnCount != 1 {
		t.Fatalf("regeneration parent state = hp:%v loc:%v depth:%d", getPath(before.Snapshot.State, "characters.Lin.hp"), getPath(before.Snapshot.State, "characters.Lin.location"), before.Snapshot.TurnCount)
	}
	if before.Snapshot.BranchPlan == nil || before.Snapshot.BranchPlan.Markdown != parentPlan {
		t.Fatalf("regeneration parent plan = %#v, want %q", before.Snapshot.BranchPlan, parentPlan)
	}

	// RewindToTurnParent restores parent state and depth.
	if err := store.RewindToTurnParent(story.ID, RewindTurnRequest{BranchID: "main", TurnID: selected.ID}); err != nil {
		t.Fatalf("RewindToTurnParent failed: %v", err)
	}
	rewound, err := store.Snapshot(story.ID, "main")
	if err != nil || rewound.TurnCount != 1 || rewound.CurrentTurn.ID != t1.ID {
		t.Fatalf("rewound snapshot = count:%d cur:%v err=%v", rewound.TurnCount, rewound.CurrentTurn, err)
	}
}

func TestBranchPlanEditsAndMarkdownSectionReplacement(t *testing.T) {
	store := newTestStore(t)
	story := createTestStory(t, store, CreateStoryRequest{Title: "Planning", PlanningMode: StoryPlanningModeEnabled})
	initMD := "## Current Arc\n\nTrack the courier.\n\n## Hooks\n\n- Sealed note"
	if _, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: "main", User: "Start", Narrative: "Rain falls.",
		TurnResult: &TurnResult{Choices: fiveChoices("p"), PlanUpdate: strPtr(initMD)},
	}); err != nil {
		t.Fatal(err)
	}
	snap, err := store.Snapshot(story.ID, "main")
	if err != nil || snap.BranchPlan == nil {
		t.Fatalf("expected branch plan, err=%v", err)
	}
	// Reject stale revision and unstructured document.
	if _, err := store.UpdateBranchPlan(story.ID, UpdateBranchPlanRequest{BranchID: "main", BaseRevision: "stale", Markdown: "## Current Arc\n\nNew"}); !errors.Is(err, ErrBranchPlanRevisionConflict) {
		t.Fatalf("expected revision conflict, got %v", err)
	}
	if _, err := store.UpdateBranchPlan(story.ID, UpdateBranchPlanRequest{BranchID: "main", BaseRevision: snap.BranchPlan.Revision, Markdown: "No headings"}); err == nil {
		t.Fatal("expected unstructured plan rejection")
	}
	updated, err := store.UpdateBranchPlan(story.ID, UpdateBranchPlanRequest{
		BranchID: "main", BaseRevision: snap.BranchPlan.Revision,
		Markdown: "## Current Arc\n\nIntercept the courier at dusk.\n\n## Hooks\n\n- Sealed note",
	})
	if err != nil || updated.ContextRevision <= snap.ContextRevision {
		t.Fatalf("UpdateBranchPlan = %#v err=%v", updated, err)
	}

	// Section replacement ignores fenced headings and rejects ambiguous duplicate headings.
	fenced := "## Arc\n\n```md\n## Fake Heading\n```\n\nBody.\n\n## Hooks\n\nOld hook."
	next, accepted, errs, err := applyBranchPlanSectionUpdates(fenced, []TurnPlanSectionUpdate{{Heading: "Hooks", Markdown: "New hook."}})
	if err != nil || len(errs) != 0 || len(accepted) != 1 || !strings.Contains(next, "## Fake Heading") || !strings.Contains(next, "New hook.") {
		t.Fatalf("section replacement failed: next=%q accepted=%v errs=%v err=%v", next, accepted, errs, err)
	}
	if _, _, _, err := applyBranchPlanSectionUpdates("## Arc\n\nA\n\n## arc\n\nB", []TurnPlanSectionUpdate{{Heading: "Arc", Markdown: "C"}}); err == nil {
		t.Fatal("expected duplicate H2 headings error")
	}
}

func TestTurnNarrativeDisplayBackgroundAndRuleRerollMutations(t *testing.T) {
	store := newTestStore(t)
	sys := testActorStateSystem()
	story := createTestStory(t, store, CreateStoryRequest{Title: "Turn Edits", ActorState: &sys})
	req := sampleTurnCheckRequest()
	damage := TurnCheckOutcome{Result: "Bruise.", StateChanges: []TurnStateChange{{ActorID: DefaultActorID, FieldID: "hp", Change: -10, Reason: "bruise"}}}
	req.Outcomes = TurnCheckOutcomes{CriticalSuccess: damage, Success: damage, Failure: damage, CriticalFailure: damage}
	t1, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: "main", User: "Draw blade", Narrative: "Original prose.",
		TurnResult: &TurnResult{Choices: fiveChoices("Move"), Presentation: &TurnPresentation{Background: &PresentationMaterial{ItemID: "loc1", AssetID: "img1", Path: "assets/pier.png", Name: "Pier"}}},
		RuleResolution: &RuleResolution{
			ID:      "rr_1",
			Request: req,
			Result:  RuleResult{Outcome: "failure", StateChanges: damage.StateChanges},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if getPath(mustSnapshot(t, store, story.ID, "main").State, actorStateFieldPath(DefaultActorID, "hp")) != 90.0 {
		t.Fatalf("expected rule consumption applied hp=90")
	}

	// Reroll recomputes rule resolution cleanly while preserving single-turn state semantics.
	rerolled, err := store.RerollRuleResolution(story.ID, "rr_1", RuleResolutionRerollRequest{BranchID: "main", TurnID: t1.ID})
	if err != nil || rerolled.ID == "" {
		t.Fatalf("RerollRuleResolution = %#v err=%v", rerolled, err)
	}
	if hp := getPath(mustSnapshot(t, store, story.ID, "main").State, actorStateFieldPath(DefaultActorID, "hp")); hp != 90.0 {
		t.Fatalf("expected hp=90 after reroll, got %v", hp)
	}

	// Edit narrative with CAS check, append display event, clear background without moving head.
	if _, err := store.UpdateTurnNarrative(story.ID, UpdateTurnNarrativeRequest{BranchID: "main", TurnID: t1.ID, Narrative: "Edited prose.", ExpectedNarrative: strPtr("Wrong")}); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("expected CAS conflict on narrative edit, got %v", err)
	}
	edited, err := store.UpdateTurnNarrative(story.ID, UpdateTurnNarrativeRequest{BranchID: "main", TurnID: t1.ID, Narrative: "Edited prose.", ExpectedNarrative: strPtr("Original prose.")})
	if err != nil || edited.Turn.Narrative != "Edited prose." {
		t.Fatalf("UpdateTurnNarrative = %#v err=%v", edited, err)
	}
	if err := store.AppendTurnDisplayEvent(story.ID, "main", t1.ID, DisplayEvent{ID: "d1", Role: "tool_call", Name: "lookup", Status: "success"}); err != nil {
		t.Fatalf("AppendTurnDisplayEvent failed: %v", err)
	}
	if err := store.UpdateTurnPresentation(story.ID, UpdateTurnPresentationRequest{BranchID: "main", TurnID: t1.ID, Presentation: json.RawMessage(`{"background":null}`)}); err != nil {
		t.Fatalf("UpdateTurnPresentation failed: %v", err)
	}
	snap := mustSnapshot(t, store, story.ID, "main")
	if snap.CurrentTurn.Narrative != "Edited prose." || snap.CurrentTurn.TurnResult == nil || snap.CurrentTurn.TurnResult.Presentation.Background != nil || len(snap.CurrentTurn.DisplayEvents) != 1 {
		t.Fatalf("mutations not reflected in snapshot: %#v", snap.CurrentTurn)
	}
	// Non-latest turn rejects AppendTurnDisplayEvent and AppendStateDelta.
	appendSimpleTurn(t, store, story.ID, "main", "Next", "Later.")
	if err := store.AppendTurnDisplayEvent(story.ID, "main", t1.ID, DisplayEvent{ID: "d2", Role: "thinking", Content: "late"}); err == nil {
		t.Fatal("expected display append on non-latest turn to fail")
	}
	if _, err := store.AppendStateDelta(story.ID, AppendStateDeltaRequest{BranchID: "main", ParentID: t1.ID, Ops: []interactivestate.Op{setOp("scene.x", 1)}}); err == nil {
		t.Fatal("expected state delta on non-head turn to fail")
	}
}

func TestBranchRuntimeConfigCASAndAtomicCapabilities(t *testing.T) {
	store := newTestStore(t)
	seed := conversationconfig.Config{
		AgentKind: config.AgentKindInteractiveStory, ProfileID: "p1", ThinkingLevel: "low",
		ApprovalMode: config.AgentApprovalWrite,
		Runtime:      &config.RuntimeSelection{Kind: config.RuntimeNative},
	}
	story := createTestStory(t, store, CreateStoryRequest{Title: "Runtime Config", RuntimeConfig: &seed})
	cfgSnap, ok, err := store.BranchRuntimeConfig(story.ID, "main")
	if err != nil || !ok || cfgSnap.Revision != 1 || cfgSnap.Config.ProfileID != "p1" {
		t.Fatalf("BranchRuntimeConfig = %#v ok=%t err=%v", cfgSnap, ok, err)
	}
	// CustomAgentID is immutable per branch.
	changedAgent := seed
	changedAgent.CustomAgentID = "other-agent"
	if _, err := store.SetBranchRuntimeConfig(story.ID, "main", changedAgent, 1); err == nil {
		t.Fatal("expected immutable custom_agent_id error")
	}
	// CAS revision conflict rejected.
	next := seed
	next.ProfileID = "p2"
	if _, err := store.SetBranchRuntimeConfig(story.ID, "main", next, 99); !errors.Is(err, conversationconfig.ErrRevisionConflict) {
		t.Fatalf("expected revision conflict, got %v", err)
	}
	// Atomic update with peer-runtime capability persists in one transaction.
	key := agentsession.Key{Namespace: "game", ID: story.ID + "/main"}
	updated, err := store.SetBranchRuntimeConfigWithCapabilities(story.ID, "main", next, 1, key, func(sessionjournal.CapabilityReader) (map[string]json.RawMessage, error) {
		return map[string]json.RawMessage{"thread": json.RawMessage(`{"id":"th_1"}`)}, nil
	})
	if err != nil || updated.Revision != 2 || updated.Config.ProfileID != "p2" {
		t.Fatalf("SetBranchRuntimeConfigWithCapabilities = %#v err=%v", updated, err)
	}
	rawCap, found, err := store.LoadCapability(context.Background(), story.ID, key, "thread")
	if err != nil || !found || string(rawCap) != `{"id":"th_1"}` {
		t.Fatalf("LoadCapability = %s found=%t err=%v", rawCap, found, err)
	}
	// Forking branch inherits runtime config (or accepts explicit custom agent).
	t1 := appendSimpleTurn(t, store, story.ID, "main", "Go", "Forward.")
	br, err := store.CreateBranch(story.ID, CreateBranchRequest{ParentEventID: t1.ID, Title: "Custom", RuntimeConfig: &changedAgent})
	if err != nil {
		t.Fatal(err)
	}
	brCfg, ok, err := store.BranchRuntimeConfig(story.ID, br.ID)
	if err != nil || !ok || brCfg.Config.CustomAgentID != "other-agent" {
		t.Fatalf("branch custom agent config = %#v ok=%t err=%v", brCfg, ok, err)
	}
}

func mustSnapshot(t *testing.T, store *Store, storyID, branchID string) Snapshot {
	t.Helper()
	snap, err := store.Snapshot(storyID, branchID)
	if err != nil {
		t.Fatalf("Snapshot failed: %v", err)
	}
	return snap
}
