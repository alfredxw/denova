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

func TestBranchImmediateRegeneratePreservesStatePlanAndVersionSwitch(t *testing.T) {
	store, sys := newTestStore(t), testActorStateSystem()
	story := createTestStory(t, store, CreateStoryRequest{Title: "Branch Regen", ActorState: &sys, PlanningMode: StoryPlanningModeEnabled})
	p1, p1Edited, p2, p2Alt, p2Third := "## Arc\n\nP1.", "## Arc\n\nP1 edited.", "## Arc\n\nP2.", "## Arc\n\nP2 alt.", "## Arc\n\nP2 third."
	hpDelta := func(delta float64) ActorStateOp {
		return ActorStateOp{Op: "inc", ActorID: DefaultActorID, FieldID: "hp", Value: delta, Reason: "test"}
	}

	t1, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: "main", User: "Arrive", Narrative: "Harbor fog.",
		Ops: []interactivestate.Op{setOp("characters.Lin.key", "brass")}, ActorOps: []ActorStateOp{hpDelta(-15)},
		TurnResult: &TurnResult{Choices: fiveChoices("c1"), PlanUpdate: strPtr(p1)},
	})
	must(t, err)
	snap1 := mustSnapshot(t, store, story.ID, "main")
	ok(store.UpdateBranchPlan(story.ID, UpdateBranchPlanRequest{BranchID: "main", BaseRevision: snap1.BranchPlan.Revision, Markdown: p1Edited}))(t)

	t2, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: "main", User: "Open gate", Narrative: "Iron hinges groan.",
		Ops: []interactivestate.Op{setOp("characters.Lin.location", "gate")}, ActorOps: []ActorStateOp{hpDelta(-10)},
		TurnResult: &TurnResult{Choices: fiveChoices("c2"), PlanUpdate: strPtr(p2)},
	})
	must(t, err)
	_, _, err = store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: "main", User: "Advance", Narrative: "Further in.", ActorOps: []ActorStateOp{hpDelta(-5)},
		TurnResult: &TurnResult{Choices: fiveChoices("c3")},
	})
	must(t, err)

	// Fork at historical turn K=2 and immediately regenerate/replace twice + switch version.
	br := ok(store.CreateBranch(story.ID, CreateBranchRequest{ParentEventID: t2.ID, Title: "Alt K2"}))(t)
	ctxParent := ok(store.StoryContextAtTurnParent(story.ID, br.ID, t2.ID))(t)
	if getPath(ctxParent.Snapshot.State, actorStateFieldPath(DefaultActorID, "hp")) != 85.0 ||
		getPath(ctxParent.Snapshot.State, "characters.Lin.key") != "brass" ||
		getPath(ctxParent.Snapshot.State, "characters.Lin.location") != nil ||
		ctxParent.Snapshot.TurnCount != 1 || ctxParent.Snapshot.BranchPlan == nil || ctxParent.Snapshot.BranchPlan.Markdown != p1Edited {
		t.Fatalf("StoryContextAtTurnParent after CreateBranch(t2) = %+v", ctxParent.Snapshot)
	}

	t2v2, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: br.ID, ReplaceTurnID: t2.ID, User: "Open gate", Narrative: "A hidden crypt opens.",
		Ops: []interactivestate.Op{setOp("characters.Lin.location", "crypt")}, ActorOps: []ActorStateOp{hpDelta(-20)},
		TurnResult: &TurnResult{Choices: fiveChoices("c2v2"), PlanUpdate: strPtr(p2Alt)},
	})
	must(t, err)
	snapV2 := mustSnapshot(t, store, story.ID, br.ID)
	if snapV2.CurrentTurn == nil || snapV2.CurrentTurn.ID != t2v2.ID || snapV2.TurnCount != 2 ||
		getPath(snapV2.State, actorStateFieldPath(DefaultActorID, "hp")) != 65.0 ||
		getPath(snapV2.State, "characters.Lin.key") != "brass" ||
		getPath(snapV2.State, "characters.Lin.location") != "crypt" ||
		snapV2.BranchPlan == nil || snapV2.BranchPlan.Markdown != p2Alt {
		t.Fatalf("snapshot after immediate branch replace = %+v", snapV2)
	}

	t2v3, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: br.ID, ReplaceTurnID: t2v2.ID, User: "Open gate", Narrative: "A spiral tower rises.",
		Ops: []interactivestate.Op{setOp("characters.Lin.location", "tower")}, ActorOps: []ActorStateOp{hpDelta(-5)},
		TurnResult: &TurnResult{Choices: fiveChoices("c2v3"), PlanUpdate: strPtr(p2Third)},
	})
	must(t, err)
	must(t, store.SwitchTurnVersion(story.ID, SwitchTurnVersionRequest{BranchID: br.ID, TurnID: t2v3.ID, VersionTurnID: t2v2.ID}))
	snapSwitched := mustSnapshot(t, store, story.ID, br.ID)
	if snapSwitched.CurrentTurn.ID != t2v2.ID ||
		getPath(snapSwitched.State, actorStateFieldPath(DefaultActorID, "hp")) != 65.0 ||
		getPath(snapSwitched.State, "characters.Lin.location") != "crypt" ||
		snapSwitched.BranchPlan == nil || snapSwitched.BranchPlan.Markdown != p2Alt {
		t.Fatalf("snapshot after SwitchTurnVersion on branch = %+v", snapSwitched)
	}

	_, _, err = store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: br.ID, User: "Descend", Narrative: "Cold stone.", ActorOps: []ActorStateOp{hpDelta(-5)},
		TurnResult: &TurnResult{Choices: fiveChoices("c3br")},
	})
	must(t, err)

	// Fork at Turn 1 (whose parent is initial StateDeltaEvent) and immediately regenerate.
	br1 := ok(store.CreateBranch(story.ID, CreateBranchRequest{ParentEventID: t1.ID, Title: "Alt K1"}))(t)
	ctxT1Parent := ok(store.StoryContextAtTurnParent(story.ID, br1.ID, t1.ID))(t)
	if getPath(ctxT1Parent.Snapshot.State, actorStateFieldPath(DefaultActorID, "hp")) != 100.0 || ctxT1Parent.Snapshot.TurnCount != 0 {
		t.Fatalf("StoryContextAtTurnParent after CreateBranch(t1) = %+v", ctxT1Parent.Snapshot)
	}
	t1v2, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: br1.ID, ReplaceTurnID: t1.ID, User: "Arrive", Narrative: "Clear sky.",
		ActorOps: []ActorStateOp{hpDelta(-25)}, TurnResult: &TurnResult{Choices: fiveChoices("c1v2")},
	})
	must(t, err)
	if s1 := mustSnapshot(t, store, story.ID, br1.ID); s1.CurrentTurn.ID != t1v2.ID || getPath(s1.State, actorStateFieldPath(DefaultActorID, "hp")) != 75.0 {
		t.Fatalf("br1 snapshot after replace = %+v", s1)
	}

	// Cold reload without sidecar .idx.json must reproduce exact branch states and plans.
	must(t, store.Close())
	_ = os.Remove(conversationjournal.SidecarPath(store.storyPath(story.ID)))
	cold := NewStore(store.Root())
	t.Cleanup(func() { _ = cold.Close() })
	coldBr := mustSnapshot(t, cold, story.ID, br.ID)
	if coldBr.TurnCount != 3 || getPath(coldBr.State, actorStateFieldPath(DefaultActorID, "hp")) != 60.0 ||
		getPath(coldBr.State, "characters.Lin.key") != "brass" ||
		getPath(coldBr.State, "characters.Lin.location") != "crypt" ||
		coldBr.BranchPlan == nil || coldBr.BranchPlan.Markdown != p2Alt {
		t.Fatalf("cold replay br mismatch = %+v", coldBr)
	}
	coldBr1 := mustSnapshot(t, cold, story.ID, br1.ID)
	if coldBr1.TurnCount != 1 || coldBr1.CurrentTurn.ID != t1v2.ID || getPath(coldBr1.State, actorStateFieldPath(DefaultActorID, "hp")) != 75.0 {
		t.Fatalf("cold replay br1 mismatch = %+v", coldBr1)
	}
}

func TestBranchImmediateRerollAppendDeltaAndConsecutiveRewinds(t *testing.T) {
	store, sys := newTestStore(t), testActorStateSystem()
	story := createTestStory(t, store, CreateStoryRequest{Title: "Branch Reroll Rewind", ActorState: &sys, PlanningMode: StoryPlanningModeEnabled})
	p1, p2, p3 := "## Arc\n\nP1.", "## Arc\n\nP2.", "## Arc\n\nP3."
	hpDelta := func(delta float64) ActorStateOp {
		return ActorStateOp{Op: "inc", ActorID: DefaultActorID, FieldID: "hp", Value: delta, Reason: "test"}
	}

	t1, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: "main", User: "Start", Narrative: "At camp.",
		Ops: []interactivestate.Op{setOp("characters.Lin.gold", 40)}, ActorOps: []ActorStateOp{hpDelta(-15)},
		TurnResult: &TurnResult{Choices: fiveChoices("c1"), PlanUpdate: strPtr(p1)},
	})
	must(t, err)
	req := sampleTurnCheckRequest()
	damage := TurnCheckOutcome{Result: "Scraped.", StateChanges: []TurnStateChange{{ActorID: DefaultActorID, FieldID: "hp", Change: -10, Reason: "scrape"}}}
	req.Outcomes = TurnCheckOutcomes{CriticalSuccess: damage, Success: damage, Failure: damage, CriticalFailure: damage}
	t2, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: "main", User: "Climb wall", Narrative: "Stones slip.",
		RuleResolution: &RuleResolution{ID: "rr_fork", Request: req, Result: RuleResult{Outcome: "failure", StateChanges: damage.StateChanges}},
		TurnResult:     &TurnResult{Choices: fiveChoices("c2"), PlanUpdate: strPtr(p2)},
	})
	must(t, err)
	t3, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: "main", User: "Cross roof", Narrative: "Tiles rattle.",
		Ops: []interactivestate.Op{setOp("characters.Lin.gold", 99)}, ActorOps: []ActorStateOp{hpDelta(-5)},
		TurnResult: &TurnResult{Choices: fiveChoices("c3"), PlanUpdate: strPtr(p3)},
	})
	must(t, err)

	// Immediate RerollRuleResolution + AppendStateDelta after CreateBranch must retain t1 state.
	br := ok(store.CreateBranch(story.ID, CreateBranchRequest{ParentEventID: t2.ID, Title: "Reroll Branch"}))(t)
	if rerolled := ok(store.RerollRuleResolution(story.ID, "rr_fork", RuleResolutionRerollRequest{BranchID: br.ID, TurnID: t2.ID}))(t); rerolled.ID == "" {
		t.Fatal("expected rerolled rule resolution")
	}
	snapAfterReroll := mustSnapshot(t, store, story.ID, br.ID)
	if getPath(snapAfterReroll.State, actorStateFieldPath(DefaultActorID, "hp")) != 75.0 || getPath(snapAfterReroll.State, "characters.Lin.gold") != 40.0 {
		t.Fatalf("state wiped after branch reroll: hp=%v gold=%v", getPath(snapAfterReroll.State, actorStateFieldPath(DefaultActorID, "hp")), getPath(snapAfterReroll.State, "characters.Lin.gold"))
	}
	ok(store.AppendStateDelta(story.ID, AppendStateDeltaRequest{BranchID: br.ID, ParentID: t2.ID, Ops: []interactivestate.Op{setOp("characters.Lin.badge", "silver")}}))(t)
	snapAfterDelta := mustSnapshot(t, store, story.ID, br.ID)
	if getPath(snapAfterDelta.State, actorStateFieldPath(DefaultActorID, "hp")) != 75.0 || getPath(snapAfterDelta.State, "characters.Lin.gold") != 40.0 || getPath(snapAfterDelta.State, "characters.Lin.badge") != "silver" {
		t.Fatalf("state mismatch after branch AppendStateDelta: %+v", snapAfterDelta.State)
	}

	// Consecutive rewinds on main (t3 -> t2 -> t1 -> t0) must never wipe accumulated state.
	must(t, store.RewindToTurnParent(story.ID, RewindTurnRequest{BranchID: "main", TurnID: t3.ID}))
	s2 := mustSnapshot(t, store, story.ID, "main")
	if s2.TurnCount != 2 || s2.CurrentTurn.ID != t2.ID || getPath(s2.State, actorStateFieldPath(DefaultActorID, "hp")) != 75.0 || getPath(s2.State, "characters.Lin.gold") != 40.0 || s2.BranchPlan == nil || s2.BranchPlan.Markdown != p2 {
		t.Fatalf("after 1st rewind mismatch: %+v", s2)
	}
	must(t, store.RewindToTurnParent(story.ID, RewindTurnRequest{BranchID: "main", TurnID: t2.ID}))
	s1 := mustSnapshot(t, store, story.ID, "main")
	if s1.TurnCount != 1 || s1.CurrentTurn.ID != t1.ID || getPath(s1.State, actorStateFieldPath(DefaultActorID, "hp")) != 85.0 || getPath(s1.State, "characters.Lin.gold") != 40.0 || s1.BranchPlan == nil || s1.BranchPlan.Markdown != p1 {
		t.Fatalf("after 2nd consecutive rewind mismatch: %+v", s1)
	}
	must(t, store.RewindToTurnParent(story.ID, RewindTurnRequest{BranchID: "main", TurnID: t1.ID}))
	s0 := mustSnapshot(t, store, story.ID, "main")
	if s0.TurnCount != 0 || s0.CurrentTurn != nil || getPath(s0.State, actorStateFieldPath(DefaultActorID, "hp")) != 100.0 || getPath(s0.State, "characters.Lin.gold") != nil || s0.BranchPlan != nil {
		t.Fatalf("after 3rd consecutive rewind mismatch: %+v", s0)
	}

	must(t, store.Close())
	_ = os.Remove(conversationjournal.SidecarPath(store.storyPath(story.ID)))
	cold := NewStore(store.Root())
	t.Cleanup(func() { _ = cold.Close() })
	if coldBr := mustSnapshot(t, cold, story.ID, br.ID); getPath(coldBr.State, actorStateFieldPath(DefaultActorID, "hp")) != 75.0 || getPath(coldBr.State, "characters.Lin.gold") != 40.0 || getPath(coldBr.State, "characters.Lin.badge") != "silver" {
		t.Fatalf("cold replay br reroll/delta mismatch: %+v", coldBr.State)
	}
	if coldMain := mustSnapshot(t, cold, story.ID, "main"); coldMain.TurnCount != 0 || getPath(coldMain.State, actorStateFieldPath(DefaultActorID, "hp")) != 100.0 {
		t.Fatalf("cold replay main rewind mismatch: %+v", coldMain)
	}
}

func TestLegacyBranchAndRewindJSONLWithoutParentCheckpointsSelfHeal(t *testing.T) {
	store, sys := newTestStore(t), testActorStateSystem()
	story := createTestStory(t, store, CreateStoryRequest{Title: "Legacy Replay", ActorState: &sys, PlanningMode: StoryPlanningModeEnabled})
	p1, p2, p2Alt := "## Arc\n\nLegacy P1.", "## Arc\n\nLegacy P2.", "## Arc\n\nLegacy P2 Alt."
	hpDelta := func(delta float64) ActorStateOp {
		return ActorStateOp{Op: "inc", ActorID: DefaultActorID, FieldID: "hp", Value: delta, Reason: "test"}
	}

	t1, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: "main", User: "Enter", Narrative: "Hallway.",
		Ops: []interactivestate.Op{setOp("characters.Lin.gold", 55)}, ActorOps: []ActorStateOp{hpDelta(-15)},
		TurnResult: &TurnResult{Choices: fiveChoices("c1"), PlanUpdate: strPtr(p1)},
	})
	must(t, err)
	t2, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: "main", User: "Search", Narrative: "Chest found.",
		Ops: []interactivestate.Op{setOp("characters.Lin.location", "hall")}, ActorOps: []ActorStateOp{hpDelta(-10)},
		TurnResult: &TurnResult{Choices: fiveChoices("c2"), PlanUpdate: strPtr(p2)},
	})
	must(t, err)

	// Persist two legacy BranchEvents omitting ParentStateCheckpoint / ParentPlanCheckpoint.
	legacyReplaceBranch, legacyFreshBranch := "br_legacy_replaced", "br_legacy_fresh"
	must(t, store.withStoryMutation(story.ID, func() error {
		meta, err := store.loadStoryMetaLocked(story.ID)
		if err != nil {
			return err
		}
		cp, err := store.checkpointAtTurnLocked(story.ID, t2.ID)
		if err != nil {
			return err
		}
		now := nowUTC()
		for _, bid := range []string{legacyReplaceBranch, legacyFreshBranch} {
			meta.Branches[bid] = BranchMeta{Head: t2.ID, CreatedAt: now, From: "main", FromEvent: t2.ID, Title: bid}
		}
		meta.CurrentBranch, meta.UpdatedAt = legacyFreshBranch, now
		ev1 := BranchEvent{storyEventHeader: newEventHeader(StoryEventTypeBranch, newID("ev"), t2.ID, legacyReplaceBranch, now), From: "main", Title: legacyReplaceBranch, StateCheckpoint: cloneStoryState(cp.State), LatestTurnID: t2.ID, Depth: cp.Depth, PlanCheckpoint: cloneBranchPlan(cp.Plan)}
		ev2 := BranchEvent{storyEventHeader: newEventHeader(StoryEventTypeBranch, newID("ev"), t2.ID, legacyFreshBranch, now), From: "main", Title: legacyFreshBranch, StateCheckpoint: cloneStoryState(cp.State), LatestTurnID: t2.ID, Depth: cp.Depth, PlanCheckpoint: cloneBranchPlan(cp.Plan)}
		return store.appendAndSyncLocked(story.ID, meta, ev1, ev2)
	}))

	// Case 1: Legacy branch already had a replacement turn + subsequent forward turn before cold reopen.
	t2v2, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: legacyReplaceBranch, ReplaceTurnID: t2.ID, User: "Search", Narrative: "Vault discovered.",
		Ops: []interactivestate.Op{setOp("characters.Lin.location", "vault")}, ActorOps: []ActorStateOp{hpDelta(-20)},
		TurnResult: &TurnResult{Choices: fiveChoices("c2v2"), PlanUpdate: strPtr(p2Alt)},
	})
	must(t, err)
	t3br, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: legacyReplaceBranch, User: "Take relic", Narrative: "Relic glows.",
		Ops: []interactivestate.Op{setOp("characters.Lin.relic", "sun")}, ActorOps: []ActorStateOp{hpDelta(-5)},
		TurnResult: &TurnResult{Choices: fiveChoices("c3br")},
	})
	must(t, err)

	// Cold reload without .idx.json to force full replay over legacy BranchEvents.
	must(t, store.Close())
	_ = os.Remove(conversationjournal.SidecarPath(store.storyPath(story.ID)))
	cold := NewStore(store.Root())
	t.Cleanup(func() { _ = cold.Close() })

	rebuilt := mustSnapshot(t, cold, story.ID, legacyReplaceBranch)
	if rebuilt.TurnCount != 3 || rebuilt.CurrentTurn.ID != t3br.ID ||
		getPath(rebuilt.State, actorStateFieldPath(DefaultActorID, "hp")) != 60.0 ||
		getPath(rebuilt.State, "characters.Lin.gold") != 55.0 ||
		getPath(rebuilt.State, "characters.Lin.location") != "vault" ||
		getPath(rebuilt.State, "characters.Lin.relic") != "sun" ||
		rebuilt.BranchPlan == nil || rebuilt.BranchPlan.Markdown != p2Alt {
		t.Fatalf("legacy replaced branch self-heal mismatch = %+v", rebuilt)
	}
	if ctxBeforeT3 := ok(cold.StoryContextAtTurnParent(story.ID, legacyReplaceBranch, t3br.ID))(t); getPath(ctxBeforeT3.Snapshot.State, actorStateFieldPath(DefaultActorID, "hp")) != 65.0 || ctxBeforeT3.Snapshot.CurrentTurn.ID != t2v2.ID {
		t.Fatalf("legacy replaced branch parent after self-heal = %+v", ctxBeforeT3.Snapshot)
	}

	// Case 2: Legacy branch with no post-branch turns yet must still resolve parent state and heal on replace/rewind.
	freshCtx := ok(cold.StoryContextAtTurnParent(story.ID, legacyFreshBranch, t2.ID))(t)
	if getPath(freshCtx.Snapshot.State, actorStateFieldPath(DefaultActorID, "hp")) != 85.0 ||
		getPath(freshCtx.Snapshot.State, "characters.Lin.gold") != 55.0 ||
		freshCtx.Snapshot.BranchPlan == nil || freshCtx.Snapshot.BranchPlan.Markdown != p1 {
		t.Fatalf("legacy fresh branch StoryContextAtTurnParent = %+v", freshCtx.Snapshot)
	}
	t2FreshV2, _, err := cold.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: legacyFreshBranch, ReplaceTurnID: t2.ID, User: "Search", Narrative: "Fresh alt.",
		Ops: []interactivestate.Op{setOp("characters.Lin.location", "attic")}, ActorOps: []ActorStateOp{hpDelta(-5)},
		TurnResult: &TurnResult{Choices: fiveChoices("cf2"), PlanUpdate: strPtr(p2Alt)},
	})
	must(t, err)
	t2FreshV3, _, err := cold.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: legacyFreshBranch, ReplaceTurnID: t2FreshV2.ID, User: "Search", Narrative: "Fresh third.",
		Ops: []interactivestate.Op{setOp("characters.Lin.location", "cellar")}, ActorOps: []ActorStateOp{hpDelta(-15)},
		TurnResult: &TurnResult{Choices: fiveChoices("cf3")},
	})
	must(t, err)
	must(t, cold.SwitchTurnVersion(story.ID, SwitchTurnVersionRequest{BranchID: legacyFreshBranch, TurnID: t2FreshV3.ID, VersionTurnID: t2FreshV2.ID}))
	if freshSnap := mustSnapshot(t, cold, story.ID, legacyFreshBranch); freshSnap.CurrentTurn.ID != t2FreshV2.ID ||
		getPath(freshSnap.State, actorStateFieldPath(DefaultActorID, "hp")) != 80.0 ||
		getPath(freshSnap.State, "characters.Lin.gold") != 55.0 ||
		getPath(freshSnap.State, "characters.Lin.location") != "attic" {
		t.Fatalf("legacy fresh branch after replace+switch = %+v", freshSnap)
	}
	must(t, cold.RewindToTurnParent(story.ID, RewindTurnRequest{BranchID: legacyFreshBranch, TurnID: t2FreshV2.ID}))
	if rewound := mustSnapshot(t, cold, story.ID, legacyFreshBranch); rewound.TurnCount != 1 || rewound.CurrentTurn.ID != t1.ID ||
		getPath(rewound.State, actorStateFieldPath(DefaultActorID, "hp")) != 85.0 ||
		getPath(rewound.State, "characters.Lin.gold") != 55.0 ||
		rewound.BranchPlan == nil || rewound.BranchPlan.Markdown != p1 {
		t.Fatalf("legacy fresh branch after rewind = %+v", rewound)
	}

	// Case 3: Legacy BranchHeadMovedEvent omitting ParentStateCheckpoint must self-heal on subsequent delta/rewind.
	t3Main, _, err := cold.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: "main", User: "Leave", Narrative: "Outside.",
		Ops: []interactivestate.Op{setOp("characters.Lin.gold", 90)}, ActorOps: []ActorStateOp{hpDelta(-5)},
		TurnResult: &TurnResult{Choices: fiveChoices("c3m")},
	})
	must(t, err)
	must(t, cold.withStoryMutation(story.ID, func() error {
		meta, err := cold.loadStoryMetaLocked(story.ID)
		if err != nil {
			return err
		}
		cp, err := cold.checkpointAtTurnLocked(story.ID, t2.ID)
		if err != nil {
			return err
		}
		now := nowUTC()
		b := meta.Branches["main"]
		b.Head = t2.ID
		meta.Branches["main"], meta.UpdatedAt = b, now
		return cold.appendAndSyncLocked(story.ID, meta, BranchHeadMovedEvent{
			storyEventHeaderOptParent: newOptParentHeader(StoryEventTypeBranchHeadMoved, newID("bhm"), t2.ID, "main", now),
			PreviousHead:              t3Main.ID, NextHead: t2.ID, NextLatestTurnID: t2.ID, NextDepth: 2,
			StateCheckpoint: cloneStoryState(cp.State), PlanCheckpoint: cloneBranchPlan(cp.Plan), Reason: "rewind_to_turn_parent",
		})
	}))
	must(t, cold.Close())
	_ = os.Remove(conversationjournal.SidecarPath(cold.storyPath(story.ID)))
	cold2 := NewStore(store.Root())
	t.Cleanup(func() { _ = cold2.Close() })
	ok(cold2.AppendStateDelta(story.ID, AppendStateDeltaRequest{BranchID: "main", ParentID: t2.ID, Ops: []interactivestate.Op{setOp("characters.Lin.tag", "ok")}}))(t)
	if mSnap := mustSnapshot(t, cold2, story.ID, "main"); getPath(mSnap.State, actorStateFieldPath(DefaultActorID, "hp")) != 75.0 || getPath(mSnap.State, "characters.Lin.gold") != 55.0 || getPath(mSnap.State, "characters.Lin.tag") != "ok" {
		t.Fatalf("legacy BranchHeadMoved after AppendStateDelta = %+v", mSnap.State)
	}
	must(t, cold2.RewindToTurnParent(story.ID, RewindTurnRequest{BranchID: "main", TurnID: t2.ID}))
	if mRewound := mustSnapshot(t, cold2, story.ID, "main"); mRewound.TurnCount != 1 || mRewound.CurrentTurn.ID != t1.ID ||
		getPath(mRewound.State, actorStateFieldPath(DefaultActorID, "hp")) != 85.0 ||
		getPath(mRewound.State, "characters.Lin.gold") != 55.0 ||
		mRewound.BranchPlan == nil || mRewound.BranchPlan.Markdown != p1 {
		t.Fatalf("legacy BranchHeadMoved after consecutive rewind = %+v", mRewound)
	}
}

func TestAppendTurnMediaEventAllowsHistoricalTurnOnActiveBranchAndRejectsOffPath(t *testing.T) {
	store := newTestStore(t)
	story := createTestStory(t, store, CreateStoryRequest{Title: "Media Attachment"})
	t1 := appendSimpleTurn(t, store, story.ID, "main", "Open gate", "The iron gate creaks open.")
	t2 := appendSimpleTurn(t, store, story.ID, "main", "Step inside", "A lantern sways above the hall.")

	// Causal execution display events remain restricted to the latest turn.
	if err := store.AppendTurnDisplayEvent(story.ID, "main", t1.ID, DisplayEvent{ID: "late-thought", Role: "thinking", Content: "late"}); !errors.Is(err, ErrHistoricalTurnRequiresBranch) {
		t.Fatalf("AppendTurnDisplayEvent on historical turn = %v, want ErrHistoricalTurnRequiresBranch", err)
	}

	// Non-causal media attachment succeeds on historical Turn 1 even after Turn 2 is committed.
	mediaEv := DisplayEvent{
		ID: "img-t1", Role: "tool_call", Content: "generate_interactive_image", Name: "generate_interactive_image",
		Status: "success", Result: `{"schema":"interactive_image.v1","story_id":"` + story.ID + `","branch_id":"main","turn_id":"` + t1.ID + `","image_path":"assets/game/` + story.ID + `/scene.png"}`,
	}
	must(t, store.AppendTurnMediaEvent(story.ID, "main", t1.ID, mediaEv))

	snap := mustSnapshot(t, store, story.ID, "main")
	if len(snap.Turns) != 2 || snap.Turns[0].ID != t1.ID || snap.Turns[1].ID != t2.ID {
		t.Fatalf("unexpected turns after media append: %+v", snap.Turns)
	}
	if len(snap.Turns[0].DisplayEvents) != 1 || snap.Turns[0].DisplayEvents[0].ID != "img-t1" || snap.Turns[0].DisplayEvents[0].Status != "success" {
		t.Fatalf("historical turn missing projected media event: %+v", snap.Turns[0].DisplayEvents)
	}

	// Sibling branch turn must be rejected when targeting main.
	b2 := ok(store.CreateBranch(story.ID, CreateBranchRequest{ParentEventID: t1.ID, Title: "Alt"}))(t)
	t3Alt := appendSimpleTurn(t, store, story.ID, b2.ID, "Climb wall", "Rain pours on the roof.")
	if err := store.AppendTurnMediaEvent(story.ID, "main", t3Alt.ID, mediaEv); err == nil {
		t.Fatal("expected off-path turn media append to fail")
	}
}
