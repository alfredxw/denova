package interactive

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	interactivestate "denova/internal/interactive/state"
)

func turnSubmissionFixture(t *testing.T) (StoryDirectorActorStateSystem, map[string]any) {
	t.Helper()
	sys := StoryDirectorActorStateSystem{
		Templates: []ActorStateTemplate{
			{ID: DefaultActorID, Name: "Protagonist", Fields: []ActorStateField{
				{Name: "hp", Type: "number", Default: 10.0, Min: floatPtr(0), Max: floatPtr(20)},
				{Name: "scene", Type: "string", Default: "harbor"},
				{Name: "active", Type: "bool", Default: true},
				{Name: "bag", Type: "object", Default: map[string]any{"coins": 5.0}},
				{Name: "tags", Type: "list", Default: []any{}},
				{Name: "a~b", Type: "string", Default: "tilde"},
			}},
			{ID: "important_character", Name: "NPC", Fields: []ActorStateField{
				{Name: "affection", Type: "number", Default: 0.0}, {Name: "known", Type: "list", Default: []any{}},
				{Name: "relations", Type: "object", Default: map[string]any{}}, {Name: "present", Type: "bool", Default: false}, {Name: "note", Type: "string", Default: ""},
			}},
			{ID: ActorStateStoryContextTemplateID, Name: "Story", Fields: []ActorStateField{
				{Name: storyContextCurrentLocationField, Type: "string"}, {Name: storyContextCurrentEventField, Type: "string"},
			}},
		},
		InitialActors: []ActorStateInitialActor{
			{ID: DefaultActorID, Name: "Hero", TemplateID: DefaultActorID, Role: "protagonist"},
			{ID: "ally", Name: "Lin", TemplateID: "important_character", Role: "companion"},
		},
	}
	return sys, ok(BuildActorStateInitialSnapshot(sys, nil))(t)
}

func TestDecodeAndPrepareTurnSubmissionModulesAndRetries(t *testing.T) {
	sys, state := turnSubmissionFixture(t)
	decoded := DecodeInteractiveTurnSubmissionInput(`{"state_changes":[{"op":"replace","actor_id":"protagonist","field_id":"scene","value":"station"}],"choices":["a","b","c","d","e"]}`)
	if decoded.StateChanges == nil || len(*decoded.StateChanges) != 1 || decoded.Choices == nil {
		t.Fatalf("decoded structured input mismatch: %+v", decoded)
	}
	prepared, receipt := PrepareTurnSubmission(TurnSubmissionContext{ActorState: sys, CurrentState: state, ChoiceCount: 5}, nil, decoded)
	if !receipt.Ready || !prepared.Ready() {
		t.Fatalf("expected ready submission: %+v", receipt)
	}
	if raw, _ := json.Marshal(receipt); !strings.Contains(string(raw), `"state_changes":"accepted"`) || strings.Contains(string(raw), "actor_state_patches") {
		t.Fatalf("unexpected receipt wire vocabulary: %s", raw)
	}
	if wrapped := DecodeInteractiveTurnSubmissionInput(`{"state_changes":"[{\"op\":\"replace\",\"actor_id\":\"protagonist\",\"field_id\":\"scene\",\"value\":\"station\"}]"}`); wrapped.StateChanges == nil || len(*wrapped.StateChanges) != 1 || len(wrapped.Diagnostics) != 0 {
		t.Fatalf("one-layer string-encoded state_changes failed: %+v", wrapped)
	}

	goodUpdates, badChoices := []interactivestate.Update{{Op: interactivestate.Replace, Path: "/protagonist/scene", Value: "outpost"}}, []string{"only one"}
	prepared, receipt = PrepareTurnSubmission(TurnSubmissionContext{ActorState: sys, CurrentState: state, ChoiceCount: 5}, nil, TurnSubmissionInput{StateUpdates: &goodUpdates, Choices: &badChoices})
	if receipt.Ready || receipt.ModuleStatus.StateChanges != TurnSubmissionModuleAccepted || receipt.ModuleStatus.Choices != TurnSubmissionModuleRejected {
		t.Fatalf("partial receipt mismatch: %+v", receipt)
	}
	validChoices := fiveChoices("Action")
	prepared, receipt = PrepareTurnSubmission(TurnSubmissionContext{ActorState: sys, CurrentState: state, ChoiceCount: 5}, prepared, TurnSubmissionInput{
		Choices: &validChoices, Diagnostics: []TurnSubmissionDiagnostic{{Module: TurnSubmissionModuleStateChanges, Code: TurnSubmissionDiagnosticInvalidModule}},
	})
	if !receipt.Ready || !prepared.Ready() || len(prepared.TurnResult().StateUpdates) != 1 || len(prepared.TurnResult().Choices) != 5 {
		t.Fatalf("retry should settle choices without revalidating accepted state_changes: %+v", receipt)
	}

	mixed := []TurnStateChangeInput{{Op: "replace", ActorID: "protagonist", FieldID: "scene", Value: "pier"}, {Op: "replace", ActorID: "protagonist", FieldID: "hp", Value: "not-a-number"}}
	if prepared, receipt = PrepareTurnSubmission(TurnSubmissionContext{ActorState: sys, CurrentState: state, ChoiceCount: 5}, nil, TurnSubmissionInput{StateChanges: &mixed, Choices: &validChoices}); receipt.Ready || receipt.ModuleStatus.StateChanges != TurnSubmissionModuleRejected || len(prepared.TurnResult().StateUpdates) != 0 || len(receipt.Diagnostics) != 1 || *receipt.Diagnostics[0].Index != 1 {
		t.Fatalf("state module must fail atomically at index 1: %+v", receipt)
	}

	openSys := sys
	openSys.InitialActors = []ActorStateInitialActor{{ID: DefaultActorID, Name: "Hero", TemplateID: DefaultActorID, Role: "protagonist"}, {ID: DefaultStoryContextActorID, Name: "Story", TemplateID: ActorStateStoryContextTemplateID, Role: "story_context"}}
	openState := ok(BuildActorStateInitialSnapshot(openSys, nil))(t)
	incomplete := []TurnStateChangeInput{{Op: "replace", ActorID: "story", FieldID: storyContextCurrentLocationField, Value: "Dock"}}
	prepared, receipt = PrepareTurnSubmission(TurnSubmissionContext{ActorState: openSys, CurrentState: openState, ChoiceCount: 5, RequireCompleteInitialState: true}, nil, TurnSubmissionInput{StateChanges: &incomplete, Choices: &validChoices})
	if receipt.Ready || receipt.ModuleStatus.StateChanges != TurnSubmissionModuleRejected || !slices.ContainsFunc(receipt.Diagnostics, func(d TurnSubmissionDiagnostic) bool { return d.Code == TurnSubmissionDiagnosticInitialStateIncomplete }) {
		t.Fatalf("expected initial_state_incomplete diagnostic: %+v", receipt)
	}
	complete := append(incomplete, TurnStateChangeInput{Op: "replace", ActorID: "story", FieldID: storyContextCurrentEventField, Value: "Arrival"})
	if prepared, receipt = PrepareTurnSubmission(TurnSubmissionContext{ActorState: openSys, CurrentState: openState, ChoiceCount: 5, RequireCompleteInitialState: true}, prepared, TurnSubmissionInput{StateChanges: &complete}); !receipt.Ready || !prepared.Ready() {
		t.Fatalf("completing required fields should settle opening submission: %+v", receipt)
	}
}

func TestTurnSubmissionToleranceAndPlanUpdate(t *testing.T) {
	sys, state := turnSubmissionFixture(t)
	input := DecodeInteractiveTurnSubmissionInput(`{
		"state_changes":[
			{"op":"create","actor_id":"Maya","template_id":"important_character","name":"Maya","initial_state":{"affection":"0","known":"[]","relations":"{}","present":"false","note":"{}"}},
			{"op":"replace","actor_id":"protagonist","field_id":"hp","value":"12"},
			{"op":"delta","actor_id":"protagonist","field_id":"bag","subpath":["coins"],"value":"-2"}
		],
		"choices":["a","b","c","d","e"]
	}`)
	prepared, receipt := PrepareTurnSubmission(TurnSubmissionContext{ActorState: sys, CurrentState: state, ChoiceCount: 5}, nil, input)
	if !receipt.Ready || !prepared.Ready() {
		t.Fatalf("lossless typed coercion failed: %+v", receipt)
	}
	updates := prepared.TurnResult().StateUpdates
	if cs := updates[0].Value.(map[string]any)["state"].(map[string]any); cs["affection"] != 0.0 || cs["present"] != false || cs["note"] != "{}" || updates[1].Value != 12.0 || updates[2].Value != -2.0 {
		t.Fatalf("normalized updates mismatch: %#v", updates)
	}

	basePlan := &BranchPlan{Markdown: "## Threads\nOld thread.\n\n## Next\nOld next."}
	secInput := DecodeInteractiveTurnSubmissionInput(`{"state_changes":[],"choices":["a","b","c","d","e"],"plan_update":{"mode":"replace_sections","sections":[{"heading":"Next","markdown":"New next scene."}]}}`)
	if prepared, receipt = PrepareTurnSubmission(TurnSubmissionContext{ActorState: sys, CurrentState: state, ChoiceCount: 5, PlanningMode: StoryPlanningModeEnabled, CurrentPlan: basePlan}, nil, secInput); !receipt.Ready || prepared.TurnResult().PlanUpdate == nil || !strings.Contains(*prepared.TurnResult().PlanUpdate, "New next scene.") || !strings.Contains(*prepared.TurnResult().PlanUpdate, "Old thread.") {
		t.Fatalf("plan section update failed: receipt=%+v plan=%v", receipt, prepared.TurnResult().PlanUpdate)
	}
	if _, receipt = PrepareTurnSubmission(TurnSubmissionContext{ActorState: sys, CurrentState: state, ChoiceCount: 5, PlanningMode: StoryPlanningModeDisabled}, nil, DecodeInteractiveTurnSubmissionInput(`{"state_changes":[],"choices":["a","b","c","d","e"]}`)); !receipt.Ready {
		t.Fatalf("disabled planning should not require plan_update: %+v", receipt)
	}

	dupChoices, three, emptyChoices := []string{"Look", " look ", "Run", "Wait", "Hide"}, []string{"Look", "Run", "Wait"}, []string{}
	if _, receipt = PrepareTurnSubmission(TurnSubmissionContext{ActorState: sys, CurrentState: state, ChoiceCount: 5}, nil, TurnSubmissionInput{StateChanges: &[]TurnStateChangeInput{}, Choices: &dupChoices}); receipt.ModuleStatus.Choices != TurnSubmissionModuleRejected || receipt.Diagnostics[0].Code != TurnSubmissionDiagnosticDuplicateChoice {
		t.Fatalf("duplicate choice should fail: %+v", receipt)
	}
	if _, receipt = PrepareTurnSubmission(TurnSubmissionContext{ActorState: sys, CurrentState: state, ChoiceCount: 3}, nil, TurnSubmissionInput{StateChanges: &[]TurnStateChangeInput{}, Choices: &three}); !receipt.Ready {
		t.Fatalf("custom ChoiceCount=3 should pass: %+v", receipt)
	}
	if _, receipt = PrepareTurnSubmission(TurnSubmissionContext{ActorState: sys, CurrentState: state, ChoiceCount: 5, RuleResolution: &RuleResolution{TerminalCandidate: &TerminalCandidate{Type: "ending", Reason: "complete"}}}, nil, TurnSubmissionInput{StateChanges: &[]TurnStateChangeInput{}, Choices: &emptyChoices}); !receipt.Ready {
		t.Fatalf("terminal turn should allow zero choices: %+v", receipt)
	}
}

func TestCompileTurnStateUpdatesArchiveRestoreAndLimits(t *testing.T) {
	sys, state := turnSubmissionFixture(t)
	compiled := ok(CompileTurnStateUpdates(sys, state, []interactivestate.Update{
		{Op: interactivestate.Replace, Path: "/protagonist/a~0b", Value: "updated-tilde"},
		{Op: interactivestate.Delta, Path: "/protagonist/bag/coins", Value: 3},
	}, TurnStateUpdateCompileOptions{SourceTurnID: "turn-1"}))(t)
	if len(compiled.ActorOps) != 2 || compiled.ActorOps[0].FieldID != "a~b" || compiled.ActorOps[1].Value.(map[string]any)["coins"] != 8.0 {
		t.Fatalf("unexpected compiled ops: %+v", compiled.ActorOps)
	}

	_, err := CompileTurnStateUpdates(sys, state, []interactivestate.Update{
		{Op: interactivestate.Replace, Path: "/protagonist/hp", Value: 5},
		{Op: interactivestate.Delta, Path: "/protagonist/hp", Value: 1},
	}, TurnStateUpdateCompileOptions{})
	var multi *StateUpdateValidationErrors
	if !errors.As(err, &multi) || len(multi.Items) == 0 || multi.Items[0].Code != "overlapping_state_path" {
		t.Fatalf("expected overlapping_state_path error, got %v", err)
	}
	rr := &RuleResolution{ID: "rr-1", Result: RuleResult{StateChanges: []TurnStateChange{{ActorID: "protagonist", FieldID: "hp", Change: -2}}}}
	if _, err := CompileTurnStateUpdates(sys, state, []interactivestate.Update{{Op: interactivestate.Delta, Path: "/protagonist/hp", Value: -2}}, TurnStateUpdateCompileOptions{RuleResolution: rr, RuleStateConsumptionMode: RuleStateConsumptionModeHybridAuto}); err == nil {
		t.Fatal("expected rule resolution conflict error")
	}
	if _, err := CompileTurnStateUpdates(sys, state, []interactivestate.Update{{Op: interactivestate.Archive, Path: "/protagonist", Value: map[string]any{"reason": "invalid"}}}, TurnStateUpdateCompileOptions{}); err == nil {
		t.Fatal("protagonist must not be archivable")
	}

	store := newTestStore(t)
	story := createTestStory(t, store, CreateStoryRequest{Title: "Archive Replay", ActorState: &sys})
	_, _, err = store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: "main", Narrative: "Lin departs.",
		TurnResult: &TurnResult{Choices: fiveChoices("Go"), StateUpdates: []interactivestate.Update{
			{Op: interactivestate.Replace, Path: "/ally/affection", Value: 25},
			{Op: interactivestate.Archive, Path: "/ally", Value: map[string]any{"reason": "Left the city permanently."}},
		}},
	})
	must(t, err)
	if snap := mustSnapshot(t, store, story.ID, "main"); !actorIsArchived(snap.State, "ally") || actorStateFieldValue(snap.State, "ally", "affection") != 25.0 {
		t.Fatalf("archive should preserve state while marking archived: %#v", snap.State)
	}
	if _, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: "main", Narrative: "Mutate archived.",
		TurnResult: &TurnResult{Choices: fiveChoices("Go"), StateUpdates: []interactivestate.Update{{Op: interactivestate.Replace, Path: "/ally/affection", Value: 30}}},
	}); err == nil {
		t.Fatal("archived actor must reject mutation without restore")
	}
	_, _, err = store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: "main", Narrative: "Lin returns.",
		TurnResult: &TurnResult{Choices: fiveChoices("Go"), StateUpdates: []interactivestate.Update{
			{Op: interactivestate.Replace, Path: "/ally/affection", Value: 40},
			{Op: interactivestate.Restore, Path: "/ally", Value: map[string]any{"reason": "Returned to the harbor."}},
		}},
	})
	must(t, err)
	afterRestore := mustSnapshot(t, store, story.ID, "main")
	if actorIsArchived(afterRestore.State, "ally") || actorStateFieldValue(afterRestore.State, "ally", "affection") != 40.0 {
		t.Fatalf("restore + mutate mismatch: %#v", afterRestore.State)
	}
	reopened := NewStore(store.Root())
	defer reopened.Close()
	if !reflect.DeepEqual(mustSnapshot(t, reopened, story.ID, "main").State, afterRestore.State) {
		t.Fatal("reopened archive/restore state mismatch")
	}

	bulk := make([]TurnStateChangeInput, 40)
	for i := range bulk {
		name := fmt.Sprintf("NPC %d", i)
		bulk[i] = TurnStateChangeInput{Op: "create", ActorID: name, TemplateID: "important_character", Name: name}
	}
	if _, errs := compileTurnStateChanges(sys, state, bulk, TurnStateUpdateCompileOptions{}); len(errs) != 0 {
		t.Fatalf("bulk creates unexpectedly failed: %v", errs)
	}
}
