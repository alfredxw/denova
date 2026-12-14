package interactive

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	interactivestate "denova/internal/interactive/state"
)

func sampleTurnCheckRequest() TurnCheckRequest {
	return TurnCheckRequest{
		Action:     "Pick the warehouse lock",
		Intent:     "Slip inside to find clues",
		Challenge:  "Old lock under patrol pressure",
		Cost:       "Consumes stamina and risks alert",
		State:      "Protagonist holds lockpicks.",
		Rule:       TurnCheckRule{Template: "dice_check", RollMode: "normal"},
		Difficulty: "normal",
		Outcomes: TurnCheckOutcomes{
			CriticalSuccess: TurnCheckOutcome{Result: "Opened effortlessly without a sound."},
			Success:         TurnCheckOutcome{Result: "Lock opened; stamina -1."},
			Failure:         TurnCheckOutcome{Result: "Lock holds; stamina -1."},
			CriticalFailure: TurnCheckOutcome{Result: "Pick snaps and patrols notice; stamina -2."},
		},
	}
}

func seedForOutcome(t *testing.T, mode, difficulty string, modifier, bonus float64, want string) int64 {
	t.Helper()
	baseTarget, ok := turnCheckDifficultyTarget(difficulty)
	if !ok {
		t.Fatalf("invalid difficulty %q", difficulty)
	}
	target := baseTarget + modifier
	for seed := int64(1); seed < 10000; seed++ {
		_, kept, err := rollTurnCheck(seed, mode)
		if err != nil {
			t.Fatal(err)
		}
		if resolveTurnCheckOutcome(kept, float64(kept)+bonus, target) == want {
			return seed
		}
	}
	t.Fatalf("no seed found for outcome %s", want)
	return 0
}

func TestActorStateSchemaFreezingAndLegacyMigrationBackup(t *testing.T) {
	// Field IDs accept Unicode & dots, reject '/', and reject duplicate normalized names.
	fieldID := "体力与行动.值"
	system := normalizeActorStateSystem(StoryDirectorActorStateSystem{
		Templates:     []ActorStateTemplate{{ID: "protagonist", Fields: []ActorStateField{{Name: fieldID, Type: "number", Default: 5.0}}}},
		InitialActors: []ActorStateInitialActor{{ID: "protagonist", TemplateID: "protagonist", State: map[string]any{fieldID: 5.0}}},
	})
	state := initialStoryState()
	ops, actorOps, err := BuildActorStateInitialChanges(system, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range ops {
		applyStateOp(state, op)
	}
	for _, op := range actorOps {
		applyActorStateOp(state, op)
	}
	resolution := RuleResolution{ID: "rr-1", Result: RuleResult{StateChanges: []TurnStateChange{{ActorID: "protagonist", FieldID: fieldID, Change: -2}}}}
	_, applied := applyRuleStateConsumptionV2(state, system, "turn-1", &resolution, RuleStateConsumptionModeHybridAuto)
	if len(applied) != 1 || applied[0].FieldID != fieldID || actorStateFieldValue(state, "protagonist", fieldID) != 3.0 {
		t.Fatalf("structured rule change failed: applied=%#v val=%#v", applied, actorStateFieldValue(state, "protagonist", fieldID))
	}
	if data, _ := json.Marshal(resolution.Result.StateChanges[0]); strings.Contains(string(data), `"path"`) {
		t.Fatalf("structured state change must not emit path: %s", data)
	}
	if err := validateActorStateSystem(StoryDirectorActorStateSystem{
		Templates: []ActorStateTemplate{{ID: "protagonist", Fields: []ActorStateField{{Name: "a/b", Type: "string"}}}},
	}); err == nil {
		t.Fatal("slash in field ID must be rejected")
	}

	// Legacy story without frozen schema creates byte-exact backup and freezes schema without rewriting JSONL.
	root := t.TempDir()
	novaDir := filepath.Join(root, ".nova")
	legacyStore := NewStore(root)
	story, err := legacyStore.CreateStory(CreateStoryRequest{
		Title: "Legacy",
		InitialStateOps: []interactivestate.Op{
			setOp("actors.protagonist.id", "protagonist"),
			setOp("actors.protagonist.template_id", "protagonist"),
			setOp("actors.protagonist.state.旧系统.自定义值", "still-here"),
			setOp("actors.orphan.id", "orphan"),
			setOp("actors.orphan.name", "OldNPC"),
			setOp("actors.orphan.state.flag", true),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	legacyBytes, err := os.ReadFile(legacyStore.storyPath(story.ID))
	if err != nil {
		t.Fatal(err)
	}
	migrated := NewStoreWithNovaDir(root, novaDir)
	t.Cleanup(func() { _ = migrated.Close() })
	snap, err := migrated.Snapshot(story.ID, "main")
	if err != nil {
		t.Fatal(err)
	}
	if snap.ActorStateSchema == nil || actorStateFieldValue(snap.State, "protagonist", "旧系统.自定义值") != "still-here" || actorStateFieldValue(snap.State, "orphan", "flag") != true {
		t.Fatalf("legacy state lost during freeze: %+v", snap.State)
	}
	if backups, err := filepath.Glob(filepath.Join(novaDir, "backups", "state-system-v6", "*", "story-"+story.ID+".jsonl")); err != nil || len(backups) != 1 {
		t.Fatalf("expected single backup, got %#v err=%v", backups, err)
	}
	if afterBytes, _ := os.ReadFile(legacyStore.storyPath(story.ID)); string(afterBytes) != string(legacyBytes) {
		t.Fatal("freezing legacy schema must not rewrite historical JSONL")
	}
}

func TestResourceCapacityAtomicReplayAndRollTraits(t *testing.T) {
	for _, capacityFirst := range []bool{false, true} {
		t.Run(map[bool]string{false: "current-first", true: "capacity-first"}[capacityFirst], func(t *testing.T) {
			dir := t.TempDir()
			system := StoryDirectorActorStateSystem{
				Templates: []ActorStateTemplate{{ID: "protagonist", Fields: []ActorStateField{
					{Name: "hp", Type: "number", Min: floatPtr(0), MaxField: "hp_max"},
					{Name: "hp_max", Type: "number", Min: floatPtr(0)},
				}}},
				InitialActors: []ActorStateInitialActor{
					{ID: "protagonist", TemplateID: "protagonist", State: map[string]any{"hp": 8, "hp_max": 10}},
					{ID: "ally", TemplateID: "protagonist", State: map[string]any{"hp": 30, "hp_max": 40}},
				},
			}
			store := NewStore(dir)
			story := createTestStory(t, store, CreateStoryRequest{Title: "Capacity", ActorState: &system})
			updates := []interactivestate.Update{
				{Op: interactivestate.Replace, Path: "/protagonist/hp", Value: 18},
				{Op: interactivestate.Replace, Path: "/protagonist/hp_max", Value: 20},
			}
			if capacityFirst {
				updates[0], updates[1] = updates[1], updates[0]
			}
			turn, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
				BranchID: "main", Narrative: "Max hp grows.",
				TurnResult: &TurnResult{Choices: fiveChoices("Act"), StateUpdates: updates},
			})
			if err != nil {
				t.Fatal(err)
			}
			snap, _ := store.Snapshot(story.ID, "main")
			if actorStateFieldValue(snap.State, "protagonist", "hp") != 18.0 || actorStateFieldValue(snap.State, "ally", "hp_max") != 40.0 {
				t.Fatalf("per-actor capacity failed: %#v", snap.State)
			}

			// Rule recovery saturates at updated capacity & survives reroll.
			req := sampleTurnCheckRequest()
			rec := TurnCheckOutcome{Result: "Full heal.", StateChanges: []TurnStateChange{{ActorID: "protagonist", FieldID: "hp", Change: 100}}}
			req.Outcomes = TurnCheckOutcomes{CriticalSuccess: rec, Success: rec, Failure: rec, CriticalFailure: rec}
			turn, _, err = store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
				BranchID: "main", Narrative: "Heal + grow.",
				TurnResult:     &TurnResult{Choices: fiveChoices("Act"), StateUpdates: []interactivestate.Update{{Op: interactivestate.Replace, Path: "/protagonist/hp_max", Value: 40}}},
				RuleResolution: &RuleResolution{ID: "rr-cap", Request: req, Result: RuleResult{Outcome: "success", StateChanges: rec.StateChanges}},
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.RerollRuleResolution(story.ID, "rr-cap", RuleResolutionRerollRequest{BranchID: "main", TurnID: turn.ID}); err != nil {
				t.Fatal(err)
			}
			// Reject capacity below current value.
			if _, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
				BranchID: "main", Narrative: "Invalid shrink.",
				TurnResult: &TurnResult{Choices: fiveChoices("Act"), StateUpdates: []interactivestate.Update{{Op: interactivestate.Replace, Path: "/protagonist/hp_max", Value: 4}}},
			}); err == nil {
				t.Fatal("capacity below current must be rejected")
			}

			before, _ := store.Snapshot(story.ID, "main")
			_ = store.Close()
			reopened := NewStore(dir)
			defer reopened.Close()
			after, err := reopened.Snapshot(story.ID, "main")
			if err != nil || !reflect.DeepEqual(after.State, before.State) {
				t.Fatalf("replayed capacity state mismatch: %v", err)
			}
		})
	}

	// Deterministic trait rolling.
	traitSys := StoryDirectorActorStateSystem{
		Templates:  []ActorStateTemplate{{ID: "protagonist", TraitRules: []ActorTraitRule{{PoolID: "p1", DrawCount: 1}}}},
		TraitPools: []ActorTraitPool{{ID: "p1", Name: "Traits", Traits: []ActorTraitDefinition{{ID: "brave", Name: "Brave"}, {ID: "calm", Name: "Calm"}}}},
	}
	reqRoll := ActorTraitRollRequest{ActorID: "protagonist", TemplateID: "protagonist", Seed: 42}
	r1, err := RollActorTraits(traitSys, reqRoll)
	r2, err2 := RollActorTraits(traitSys, reqRoll)
	if err != nil || err2 != nil || !reflect.DeepEqual(r1, r2) || len(r1.Traits) != 1 {
		t.Fatalf("trait roll determinism failed: r1=%#v r2=%#v err=%v %v", r1, r2, err, err2)
	}
}

func TestTRPGChecksBindingsAndRuleConsumption(t *testing.T) {
	if got := normalizeRuleStateConsumptionMode("director_only"); got != RuleStateConsumptionModeSuggestionsOnly {
		t.Fatalf("legacy director_only mode = %q", got)
	}

	// Single d20 check with story settings & authoritative template modifier.
	req := sampleTurnCheckRequest()
	req.Rule.TemplateID = "stealth-lock"
	req.Bonuses = []TurnCheckBonus{{Kind: "equipment", ActorID: "protagonist", FieldID: "tools", Reason: "Lockpicks", Value: 2}}
	req.Outcomes.Failure.StateChanges = []TurnStateChange{{ActorID: "protagonist", FieldID: "stamina", Change: -1}}
	director := StoryDirector{TRPGSystem: StoryDirectorTRPGSystem{RuleTemplates: []RuleCheck{{
		ID: "stealth-lock", Label: "Stealth Lock", Dice: "1d20", Modifier: 3, FailurePolicy: "blocked",
	}}}}
	settings := StoryCheckSettings{DifficultyShift: 1, RollModifier: 2}
	seed := seedForOutcome(t, "normal", "hard", 3, 4, "failure")
	res, err := resolveTurnRulesWithSeedAndDirectorAndSettings("st_1", "main", initialStoryState(), director, settings, req, seed)
	if err != nil {
		t.Fatal(err)
	}
	if res.Result.Outcome != "failure" || res.Result.EffectiveDifficulty != "hard" || res.Result.BaseTarget != 15 || res.Result.Modifier != 3 || res.Result.BonusTotal != 4 {
		t.Fatalf("unexpected rule resolution: %+v", res.Result)
	}
	if res.ToolOutput().Target != 18 {
		t.Fatalf("expected effective target 18, got %+v", res.ToolOutput())
	}
	if storyCheckDifficulty("very_hard", 2) != "very_hard" {
		t.Fatal("difficulty shift must clamp at very_hard")
	}

	// Natural 20 / natural 1 critical outcomes only.
	if resolveTurnCheckOutcome(20, 20, 30) != "critical_success" || resolveTurnCheckOutcome(1, 30, 5) != "critical_failure" {
		t.Fatal("natural 20/1 critical rules broken")
	}
	if resolveTurnCheckOutcome(19, 30, 10) != "success" || resolveTurnCheckOutcome(2, 2, 25) != "failure" {
		t.Fatal("non-natural rolls must not trigger criticals")
	}

	// State bindings compute advantage/resistance modifiers and formula-driven outcome state changes.
	sys := StoryDirectorActorStateSystem{
		Templates: []ActorStateTemplate{
			{ID: "protagonist", Fields: []ActorStateField{
				{Name: "agi", Type: "number", Default: 14.0},
				{Name: "stamina", Type: "number", Default: 10.0, Min: floatPtr(0), Max: floatPtr(20)},
			}},
			{ID: "guard", Fields: []ActorStateField{
				{Name: "alert", Type: "number", Default: 6.0},
			}},
		},
		InitialActors: []ActorStateInitialActor{
			{ID: "protagonist", TemplateID: "protagonist", State: map[string]any{"agi": 14.0, "stamina": 10.0}},
			{ID: "guard_1", TemplateID: "guard", State: map[string]any{"alert": 6.0}},
		},
	}
	state, err := BuildActorStateInitialSnapshot(sys, nil)
	if err != nil {
		t.Fatal(err)
	}
	boundDirector := StoryDirector{
		ActorState: sys,
		TRPGSystem: StoryDirectorTRPGSystem{
			RuleTemplates: []RuleCheck{{
				ID: "stealth", Label: "Stealth", Dice: "1d20",
				StateBindings: []RuleStateBinding{{
					ID: "sneak", Trigger: "stealth", ActorTemplateID: "protagonist", TargetTemplateID: "guard",
					Modifiers: []RuleStateBindingModifier{
						{Source: "actor", FieldID: "agi", Effect: "advantage", Scale: 0.5, Offset: -5, Rounding: "floor"},
						{Source: "target", FieldID: "alert", Effect: "resistance", Scale: 0.5, Rounding: "floor"},
					},
					OutcomeStateChanges: []RuleOutcomeStateChangeBinding{{
						Outcome: "failure",
						StateChanges: []RuleComputedStateChange{{
							Source: "actor", FieldID: "stamina",
							ChangeFormula: RuleStateChangeFormula{Base: -1, Terms: []RuleStateFormulaTerm{{Source: "target", FieldID: "alert", Scale: -0.5}}, Rounding: "floor"},
						}},
					}},
				}},
			}},
		},
	}
	boundReq := sampleTurnCheckRequest()
	boundReq.Rule.TemplateID = "stealth"
	boundReq.Rule.BindingID = "sneak"
	boundReq.Rule.ActorID = "protagonist"
	boundReq.Rule.TargetActorID = "guard_1"
	failSeed := seedForOutcome(t, "normal", "normal", 3, 2, "failure")
	boundRes, err := resolveTurnRulesWithSeedAndDirectorAndSettings("st_b", "main", state, boundDirector, StoryCheckSettings{}, boundReq, failSeed)
	if err != nil {
		t.Fatal(err)
	}
	if boundRes.StateBinding == nil || boundRes.StateBinding.BindingBonusTotal != 2 || boundRes.StateBinding.BindingResistanceTotal != 3 {
		t.Fatalf("binding modifiers mismatch: %+v", boundRes.StateBinding)
	}
	if len(boundRes.Result.StateChanges) != 1 || boundRes.Result.StateChanges[0].Change != -4 {
		t.Fatalf("computed outcome state change = %+v, want -4", boundRes.Result.StateChanges)
	}

	// Validation rejects unknown difficulty/roll_mode and lists allowed tokens.
	bad := sampleTurnCheckRequest()
	bad.Difficulty = "impossible"
	if _, err := resolveTurnRulesWithSeed("st_bad", "main", initialStoryState(), bad, 1); err == nil || !strings.Contains(err.Error(), "very_hard") {
		t.Fatalf("expected allowed difficulty list in error, got %v", err)
	}
}
