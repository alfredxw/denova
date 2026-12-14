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
	t1, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{BranchID: "main", User: "Enter town", Narrative: "Bells ring.", Ops: []interactivestate.Op{setOp("characters.Lin.hp", 80)}})
	must(t, err)
	_, _, err = store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{BranchID: "main", User: "Visit tavern", Narrative: "Warm fire.", Ops: []interactivestate.Op{setOp("characters.Lin.hp", 70)}})
	must(t, err)

	br := ok(store.CreateBranch(story.ID, CreateBranchRequest{ParentEventID: t1.ID, Title: "Alt Path"}))(t)
	if br.From != "main" || br.FromEvent != t1.ID || !br.Current {
		t.Fatalf("CreateBranch = %#v", br)
	}
	if snap := mustSnapshot(t, store, story.ID, br.ID); snap.TurnCount != 1 || getPath(snap.State, "characters.Lin.hp") != 80.0 {
		t.Fatalf("branch snapshot = count:%d hp:%v", snap.TurnCount, getPath(snap.State, "characters.Lin.hp"))
	}
	if err := store.DeleteBranch(story.ID, "main"); err == nil {
		t.Fatal("expected deleting main branch to fail")
	}
	must(t, store.DeleteBranch(story.ID, br.ID))

	br2 := ok(store.CreateBranch(story.ID, CreateBranchRequest{ParentEventID: t1.ID, Title: "Occupied"}))(t)
	appendSimpleTurn(t, store, story.ID, br2.ID, "Take roof", "Wind howls.")
	if err := store.DeleteBranch(story.ID, br2.ID); err == nil {
		t.Fatal("expected deleting non-empty branch to fail")
	}
	must(t, store.SwitchBranch(story.ID, "main"))
	if branches := ok(store.Branches(story.ID))(t); len(branches) != 2 || !branches[0].Current || branches[0].ID != "main" {
		t.Fatalf("Branches = %#v", branches)
	}
}

func TestRegenerateVersionSwitchRewindAndColdReplay(t *testing.T) {
	store := newTestStore(t)
	story := createTestStory(t, store, CreateStoryRequest{Title: "Versions", PlanningMode: StoryPlanningModeEnabled})
	parentPlan, selectedPlan := "## Direction\n\nLook for the observatory.", "## Direction\n\nExplore the garden."

	t1, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: "main", User: "Arrive", Narrative: "You reach the courtyard.",
		Ops: []interactivestate.Op{setOp("characters.Lin.hp", 67)}, TurnResult: &TurnResult{Choices: fiveChoices("c1"), PlanUpdate: strPtr(parentPlan)},
	})
	must(t, err)
	selected, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: "main", User: "Open gate", Narrative: "You step into the garden.",
		Ops: []interactivestate.Op{setOp("characters.Lin.location", "garden")}, TurnResult: &TurnResult{Choices: fiveChoices("c2"), PlanUpdate: strPtr(selectedPlan)},
	})
	must(t, err)
	ok(store.AppendStateDelta(story.ID, AppendStateDeltaRequest{BranchID: "main", ParentID: selected.ID, Ops: []interactivestate.Op{setOp("characters.Lin.location", "garden path")}}))(t)

	alt, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: "main", ReplaceTurnID: selected.ID, User: "Open gate", Narrative: "The gate opens into a vault.",
		Ops: []interactivestate.Op{setOp("characters.Lin.location", "vault")}, TurnResult: &TurnResult{Choices: fiveChoices("c3")},
	})
	must(t, err)
	if err := store.SwitchTurnVersion(story.ID, SwitchTurnVersionRequest{BranchID: "main", TurnID: t1.ID, VersionTurnID: selected.ID}); err == nil {
		t.Fatal("expected switching non-latest turn to fail")
	}
	must(t, store.SwitchTurnVersion(story.ID, SwitchTurnVersionRequest{BranchID: "main", TurnID: alt.ID, VersionTurnID: selected.ID}))
	snap := mustSnapshot(t, store, story.ID, "main")
	if getPath(snap.State, "characters.Lin.hp") != 67.0 || getPath(snap.State, "characters.Lin.location") != "garden path" || snap.TurnCount != 2 || snap.BranchPlan == nil || snap.BranchPlan.Markdown != selectedPlan || len(snap.CurrentTurn.Versions) != 2 {
		t.Fatalf("selected state/plan/versions mismatch: %+v", snap.CurrentTurn)
	}

	_ = store.Close()
	_ = os.Remove(conversationjournal.SidecarPath(store.storyPath(story.ID)))
	before := ok(store.StoryContextAtTurnParent(story.ID, "main", selected.ID))(t)
	if getPath(before.Snapshot.State, "characters.Lin.hp") != 67.0 || getPath(before.Snapshot.State, "characters.Lin.location") != nil || before.Snapshot.TurnCount != 1 || before.Snapshot.BranchPlan == nil || before.Snapshot.BranchPlan.Markdown != parentPlan {
		t.Fatalf("regeneration parent mismatch: %+v", before.Snapshot)
	}
	must(t, store.RewindToTurnParent(story.ID, RewindTurnRequest{BranchID: "main", TurnID: selected.ID}))
	if rewound := mustSnapshot(t, store, story.ID, "main"); rewound.TurnCount != 1 || rewound.CurrentTurn.ID != t1.ID {
		t.Fatalf("rewound snapshot = count:%d cur:%v", rewound.TurnCount, rewound.CurrentTurn)
	}
}

func TestBranchPlanEditsAndMarkdownSectionReplacement(t *testing.T) {
	store := newTestStore(t)
	story := createTestStory(t, store, CreateStoryRequest{Title: "Planning", PlanningMode: StoryPlanningModeEnabled})
	initMD := "## Current Arc\n\nTrack the courier.\n\n## Hooks\n\n- Sealed note"
	_, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: "main", User: "Start", Narrative: "Rain falls.", TurnResult: &TurnResult{Choices: fiveChoices("p"), PlanUpdate: strPtr(initMD)},
	})
	must(t, err)
	snap := mustSnapshot(t, store, story.ID, "main")
	if snap.BranchPlan == nil {
		t.Fatal("expected branch plan")
	}
	if _, err := store.UpdateBranchPlan(story.ID, UpdateBranchPlanRequest{BranchID: "main", BaseRevision: "stale", Markdown: "## Current Arc\n\nNew"}); !errors.Is(err, ErrBranchPlanRevisionConflict) {
		t.Fatalf("expected revision conflict, got %v", err)
	}
	if _, err := store.UpdateBranchPlan(story.ID, UpdateBranchPlanRequest{BranchID: "main", BaseRevision: snap.BranchPlan.Revision, Markdown: "No headings"}); err == nil {
		t.Fatal("expected unstructured plan rejection")
	}
	if updated := ok(store.UpdateBranchPlan(story.ID, UpdateBranchPlanRequest{
		BranchID: "main", BaseRevision: snap.BranchPlan.Revision, Markdown: "## Current Arc\n\nIntercept the courier at dusk.\n\n## Hooks\n\n- Sealed note",
	}))(t); updated.ContextRevision <= snap.ContextRevision {
		t.Fatalf("UpdateBranchPlan = %#v", updated)
	}

	fenced := "## Arc\n\n```md\n## Fake Heading\n```\n\nBody.\n\n## Hooks\n\nOld hook."
	if next, accepted, errs, err := applyBranchPlanSectionUpdates(fenced, []TurnPlanSectionUpdate{{Heading: "Hooks", Markdown: "New hook."}}); err != nil || len(errs) != 0 || len(accepted) != 1 || !strings.Contains(next, "## Fake Heading") || !strings.Contains(next, "New hook.") {
		t.Fatalf("section replacement failed: next=%q accepted=%v errs=%v err=%v", next, accepted, errs, err)
	}
	if _, _, _, err := applyBranchPlanSectionUpdates("## Arc\n\nA\n\n## arc\n\nB", []TurnPlanSectionUpdate{{Heading: "Arc", Markdown: "C"}}); err == nil {
		t.Fatal("expected duplicate H2 headings error")
	}
}

func TestTurnNarrativeDisplayBackgroundAndRuleRerollMutations(t *testing.T) {
	store, sys := newTestStore(t), testActorStateSystem()
	story := createTestStory(t, store, CreateStoryRequest{Title: "Turn Edits", ActorState: &sys})
	req := sampleTurnCheckRequest()
	damage := TurnCheckOutcome{Result: "Bruise.", StateChanges: []TurnStateChange{{ActorID: DefaultActorID, FieldID: "hp", Change: -10, Reason: "bruise"}}}
	req.Outcomes = TurnCheckOutcomes{CriticalSuccess: damage, Success: damage, Failure: damage, CriticalFailure: damage}
	t1, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: "main", User: "Draw blade", Narrative: "Original prose.",
		TurnResult:     &TurnResult{Choices: fiveChoices("Move"), Presentation: &TurnPresentation{Background: &PresentationMaterial{ItemID: "loc1", AssetID: "img1", Path: "assets/pier.png", Name: "Pier"}}},
		RuleResolution: &RuleResolution{ID: "rr_1", Request: req, Result: RuleResult{Outcome: "failure", StateChanges: damage.StateChanges}},
	})
	must(t, err)
	if getPath(mustSnapshot(t, store, story.ID, "main").State, actorStateFieldPath(DefaultActorID, "hp")) != 90.0 {
		t.Fatal("expected rule consumption applied hp=90")
	}
	if rerolled := ok(store.RerollRuleResolution(story.ID, "rr_1", RuleResolutionRerollRequest{BranchID: "main", TurnID: t1.ID}))(t); rerolled.ID == "" || getPath(mustSnapshot(t, store, story.ID, "main").State, actorStateFieldPath(DefaultActorID, "hp")) != 90.0 {
		t.Fatalf("RerollRuleResolution = %#v", rerolled)
	}

	if _, err := store.UpdateTurnNarrative(story.ID, UpdateTurnNarrativeRequest{BranchID: "main", TurnID: t1.ID, Narrative: "Edited prose.", ExpectedNarrative: strPtr("Wrong")}); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("expected CAS conflict on narrative edit, got %v", err)
	}
	if edited := ok(store.UpdateTurnNarrative(story.ID, UpdateTurnNarrativeRequest{BranchID: "main", TurnID: t1.ID, Narrative: "Edited prose.", ExpectedNarrative: strPtr("Original prose.")}))(t); edited.Turn.Narrative != "Edited prose." {
		t.Fatalf("UpdateTurnNarrative = %#v", edited)
	}
	must(t, store.AppendTurnDisplayEvent(story.ID, "main", t1.ID, DisplayEvent{ID: "d1", Role: "tool_call", Name: "lookup", Status: "success"}))
	must(t, store.UpdateTurnPresentation(story.ID, UpdateTurnPresentationRequest{BranchID: "main", TurnID: t1.ID, Presentation: json.RawMessage(`{"background":null}`)}))
	if snap := mustSnapshot(t, store, story.ID, "main"); snap.CurrentTurn.Narrative != "Edited prose." || snap.CurrentTurn.TurnResult == nil || snap.CurrentTurn.TurnResult.Presentation.Background != nil || len(snap.CurrentTurn.DisplayEvents) != 1 {
		t.Fatalf("mutations not reflected in snapshot: %#v", snap.CurrentTurn)
	}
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
	seed := conversationconfig.Config{AgentKind: config.AgentKindInteractiveStory, ProfileID: "p1", ThinkingLevel: "low", ApprovalMode: config.AgentApprovalWrite, Runtime: &config.RuntimeSelection{Kind: config.RuntimeNative}}
	story := createTestStory(t, store, CreateStoryRequest{Title: "Runtime Config", RuntimeConfig: &seed})
	if cfgSnap, ok, err := store.BranchRuntimeConfig(story.ID, "main"); err != nil || !ok || cfgSnap.Revision != 1 || cfgSnap.Config.ProfileID != "p1" {
		t.Fatalf("BranchRuntimeConfig = %#v ok=%t err=%v", cfgSnap, ok, err)
	}
	changedAgent := seed
	changedAgent.CustomAgentID = "other-agent"
	if _, err := store.SetBranchRuntimeConfig(story.ID, "main", changedAgent, 1); err == nil {
		t.Fatal("expected immutable custom_agent_id error")
	}
	next := seed
	next.ProfileID = "p2"
	if _, err := store.SetBranchRuntimeConfig(story.ID, "main", next, 99); !errors.Is(err, conversationconfig.ErrRevisionConflict) {
		t.Fatalf("expected revision conflict, got %v", err)
	}
	key := agentsession.Key{Namespace: "game", ID: story.ID + "/main"}
	if updated := ok(store.SetBranchRuntimeConfigWithCapabilities(story.ID, "main", next, 1, key, func(sessionjournal.CapabilityReader) (map[string]json.RawMessage, error) {
		return map[string]json.RawMessage{"thread": json.RawMessage(`{"id":"th_1"}`)}, nil
	}))(t); updated.Revision != 2 || updated.Config.ProfileID != "p2" {
		t.Fatalf("SetBranchRuntimeConfigWithCapabilities = %#v", updated)
	}
	if rawCap, found, err := store.LoadCapability(context.Background(), story.ID, key, "thread"); err != nil || !found || string(rawCap) != `{"id":"th_1"}` {
		t.Fatalf("LoadCapability = %s found=%t err=%v", rawCap, found, err)
	}
	t1 := appendSimpleTurn(t, store, story.ID, "main", "Go", "Forward.")
	br := ok(store.CreateBranch(story.ID, CreateBranchRequest{ParentEventID: t1.ID, Title: "Custom", RuntimeConfig: &changedAgent}))(t)
	if brCfg, ok, err := store.BranchRuntimeConfig(story.ID, br.ID); err != nil || !ok || brCfg.Config.CustomAgentID != "other-agent" {
		t.Fatalf("branch custom agent config = %#v ok=%t err=%v", brCfg, ok, err)
	}
}
