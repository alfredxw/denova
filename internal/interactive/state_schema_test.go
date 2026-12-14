package interactive

import (
	"bytes"
	interactivestate "denova/internal/interactive/state"
	"os"
	"reflect"
	"strings"
	"testing"
)

func floatPointer(value float64) *float64 { return &value }

func openingSchemaProposalAddingIdentity() ActorStateSchemaProposal {
	return ActorStateSchemaProposal{
		Summary: "Add protagonist identity field at opening",
		Requirements: []ActorStateSchemaRequirementReview{{
			Source: ActorStateSchemaRequirementSource{Kind: "opening", ID: "opening-draft"},
			Requirement: "Track protagonist identity established at opening",
			ValuePolicy: ActorStateSchemaValuePolicySchemaOnly, ExpectedType: "string",
			Decision: "add", TemplateID: DefaultActorID, FieldID: "身份",
		}},
		Adaptation: ActorStateSchemaAdaptation{
			TemplateOps: []ActorStateTemplateSchemaOp{{
				Op: "fields", TemplateID: DefaultActorID,
				FieldOps: []ActorStateFieldSchemaOp{{Op: "add", Field: ActorStateField{Name: "身份", Type: "string", Group: "人物设定", Display: "inline"}}},
			}},
		},
	}
}

func TestApplyActorStateSchemaAdaptationValidatesDimensionsTRPGAndFoundation(t *testing.T) {
	system, record, err := ApplyActorStateSchemaAdaptation(DefaultActorStateModule().ActorState, StoryDirectorTRPGSystem{}, ActorStateSchemaAdaptation{
		Summary: "add story fields",
		TemplateOps: []ActorStateTemplateSchemaOp{{
			Op: "fields", TemplateID: DefaultActorID,
			FieldOps: []ActorStateFieldSchemaOp{
				{Op: "add", Field: ActorStateField{Name: "境界", Type: "string", Default: "炼气一层"}},
				{Op: "add", Field: ActorStateField{Name: "幸运", Type: "number", Default: float64(10), Min: floatPointer(1), Max: floatPointer(20)}},
				{Op: "add", Field: ActorStateField{Name: "法宝", Type: "list", Default: []any{}}},
			},
		}},
	})
	if err != nil {
		t.Fatalf("ApplyActorStateSchemaAdaptation failed: %v", err)
	}
	if record.FieldOps != 3 || record.Source != "game_agent" {
		t.Fatalf("unexpected adaptation record: %#v", record)
	}
	tmpl := actorStateTemplateByID(system, DefaultActorID)
	for _, fieldID := range []string{"境界", "幸运", "法宝"} {
		if _, ok := actorStateFieldByID(tmpl, fieldID); !ok {
			t.Fatalf("adapted template missing field %s", fieldID)
		}
	}

	// Reject removing core story_context template, invalid field types, and slash-delimited field names.
	if _, _, err := ApplyActorStateSchemaAdaptation(DefaultActorStateModule().ActorState, StoryDirectorTRPGSystem{}, ActorStateSchemaAdaptation{
		TemplateOps: []ActorStateTemplateSchemaOp{{Op: "remove", TemplateID: ActorStateStoryContextTemplateID}},
	}); err == nil || !strings.Contains(err.Error(), "cannot be removed") {
		t.Fatalf("expected core template protection error, got %v", err)
	}
	if _, _, err := ApplyActorStateSchemaAdaptation(DefaultActorStateModule().ActorState, StoryDirectorTRPGSystem{}, ActorStateSchemaAdaptation{
		TemplateOps: []ActorStateTemplateSchemaOp{{Op: "fields", TemplateID: DefaultActorID, FieldOps: []ActorStateFieldSchemaOp{{Op: "add", Field: ActorStateField{Name: "经验", Type: "integer"}}}}},
	}); err == nil {
		t.Fatal("expected invalid field type error")
	}
	if _, _, err := ApplyActorStateSchemaAdaptation(DefaultActorStateModule().ActorState, StoryDirectorTRPGSystem{}, ActorStateSchemaAdaptation{
		TemplateOps: []ActorStateTemplateSchemaOp{{Op: "fields", TemplateID: DefaultActorID, FieldOps: []ActorStateFieldSchemaOp{{Op: "add", Field: ActorStateField{Name: "专注/意志", Type: "string"}}}}},
	}); err == nil {
		t.Fatal("expected slash-delimited field name error")
	}

	// Reject breaking an active TRPG binding.
	trpgBase := DefaultActorStateModule().ActorState
	idx := actorStateTemplateIndex(trpgBase.Templates, DefaultActorID)
	trpgBase.Templates[idx].Fields = append(trpgBase.Templates[idx].Fields, ActorStateField{Name: "力量", Type: "number", Default: float64(10)})
	trpgBase = normalizeActorStateSystem(trpgBase)
	trpg := StoryDirectorTRPGSystem{RuleTemplates: []RuleCheck{{
		ID: "attr", StateBindings: []RuleStateBinding{{ID: "str-check", ActorTemplateID: DefaultActorID, Modifiers: []RuleStateBindingModifier{{Source: "actor", FieldID: "力量", Effect: "advantage"}}}},
	}}}
	if _, _, err := ApplyActorStateSchemaAdaptation(trpgBase, trpg, ActorStateSchemaAdaptation{
		TemplateOps: []ActorStateTemplateSchemaOp{{Op: "fields", TemplateID: DefaultActorID, FieldOps: []ActorStateFieldSchemaOp{{Op: "remove", FieldID: "力量"}}}},
	}); err == nil || !strings.Contains(err.Error(), "TRPG binding") {
		t.Fatalf("expected broken TRPG binding error, got %v", err)
	}
}

func TestOpeningSchemaPatchSubmitRetryDepsConflictsAndGuide(t *testing.T) {
	base := StoryDirectorActorStateSystem{
		Templates: []ActorStateTemplate{
			{ID: DefaultActorID, Fields: []ActorStateField{
				{Name: "身份", Type: "string"},
				{Name: "氧气", Type: "number", Default: float64(45)},
				{Name: "力量", Type: "number", Default: float64(10)},
			}},
			{ID: ActorStateStoryContextTemplateID, Fields: []ActorStateField{{Name: storyContextCurrentEventField, Type: "string"}}},
		},
		InitialActors: []ActorStateInitialActor{
			{ID: DefaultActorID, TemplateID: DefaultActorID},
			{ID: DefaultStoryContextActorID, TemplateID: ActorStateStoryContextTemplateID},
		},
	}
	trpg := StoryDirectorTRPGSystem{RuleTemplates: []RuleCheck{{
		ID: "rule-1", StateBindings: []RuleStateBinding{{ID: "focus-check", ActorTemplateID: DefaultActorID, Modifiers: []RuleStateBindingModifier{{Source: "actor", FieldID: "专注", Effect: "advantage"}}}},
	}}}
	patch := NewOpeningActorStateSchemaBatchDraft(base, trpg)
	audit := ActorStateSchemaBatchAudit{OpeningSourceIDs: []string{"opening-draft"}, TRPGSourceIDs: []string{"rule-1"}}

	// Mixed batch: one valid remove + initial actor alias add + one lore-blocked + one dependent blocked + one invalid value_policy rejected.
	res := patch.SubmitStructureOnly(ActorStateSchemaBatch{
		Finalize: true,
		Items: []ActorStateSchemaBatchItem{
			{
				ItemID: "remove-strength",
				Requirements: []ActorStateSchemaRequirementReview{{
					Source: ActorStateSchemaRequirementSource{Kind: "opening", ID: "opening-draft"}, Requirement: "No numeric strength",
					ValuePolicy: ActorStateSchemaValuePolicySchemaOnly, Decision: "remove", TemplateID: DefaultActorID, FieldID: "力量", Reason: "Unused",
				}},
				Adaptation: ActorStateSchemaAdaptation{TemplateOps: []ActorStateTemplateSchemaOp{{Op: "fields", TemplateID: DefaultActorID, FieldOps: []ActorStateFieldSchemaOp{{Op: "remove", FieldID: "力量"}}}}},
			},
			{
				// Uses actor ID "story" as alias for template "story_context".
				ItemID: "story-hull",
				Requirements: []ActorStateSchemaRequirementReview{{
					Source: ActorStateSchemaRequirementSource{Kind: "opening", ID: "opening-draft"}, Requirement: "Track station hull",
					ValuePolicy: ActorStateSchemaValuePolicySchemaOnly, ExpectedType: "number", Decision: "add", TemplateID: DefaultStoryContextActorID, FieldID: "站体完整度",
				}},
				Adaptation: ActorStateSchemaAdaptation{TemplateOps: []ActorStateTemplateSchemaOp{{Op: "fields", TemplateID: DefaultStoryContextActorID, FieldOps: []ActorStateFieldSchemaOp{{Op: "add", Field: ActorStateField{Name: "站体完整度", Type: "number"}}}}}},
			},
			{
				ItemID: "lore-item",
				Requirements: []ActorStateSchemaRequirementReview{{
					Source: ActorStateSchemaRequirementSource{Kind: "lore", ID: "lore-1"}, Requirement: "Lore rule",
					ValuePolicy: ActorStateSchemaValuePolicySchemaOnly, ExpectedType: "string", Decision: "covered", TemplateID: DefaultActorID, FieldID: "身份",
				}},
			},
			{
				ItemID: "dep-item", DependsOn: []string{"trpg-focus"},
				Requirements: []ActorStateSchemaRequirementReview{{
					Source: ActorStateSchemaRequirementSource{Kind: "opening", ID: "opening-draft"}, Requirement: "Covered after focus",
					ValuePolicy: ActorStateSchemaValuePolicySchemaOnly, ExpectedType: "number", Decision: "covered", TemplateID: DefaultActorID, FieldID: "专注",
				}},
			},
			{
				ItemID: "bad-policy",
				Requirements: []ActorStateSchemaRequirementReview{{
					Source: ActorStateSchemaRequirementSource{Kind: "opening", ID: "opening-draft"}, Requirement: "Bad policy",
					ValuePolicy: "initialize", ActorID: DefaultActorID, ExpectedType: "string", Decision: "covered", TemplateID: DefaultActorID, FieldID: "身份",
				}},
			},
		},
	}, audit)
	if res.Finalized || len(res.Accepted) != 2 || len(res.Rejected) != 1 || len(res.Blocked) != 2 {
		t.Fatalf("unexpected mixed batch result: %#v", res)
	}

	// Idempotent re-submit + target conflict check.
	conflictRes := patch.SubmitStructureOnly(ActorStateSchemaBatch{
		Items: []ActorStateSchemaBatchItem{
			{
				ItemID: "remove-strength",
				Requirements: []ActorStateSchemaRequirementReview{{
					Source: ActorStateSchemaRequirementSource{Kind: "opening", ID: "opening-draft"}, Requirement: "No numeric strength",
					ValuePolicy: ActorStateSchemaValuePolicySchemaOnly, Decision: "remove", TemplateID: DefaultActorID, FieldID: "力量", Reason: "Unused",
				}},
				Adaptation: ActorStateSchemaAdaptation{TemplateOps: []ActorStateTemplateSchemaOp{{Op: "fields", TemplateID: DefaultActorID, FieldOps: []ActorStateFieldSchemaOp{{Op: "remove", FieldID: "力量"}}}}},
			},
			{
				ItemID: "dup-target",
				Requirements: []ActorStateSchemaRequirementReview{{
					Source: ActorStateSchemaRequirementSource{Kind: "opening", ID: "opening-draft"}, Requirement: "Duplicate hull",
					ValuePolicy: ActorStateSchemaValuePolicySchemaOnly, ExpectedType: "number", Decision: "add", TemplateID: ActorStateStoryContextTemplateID, FieldID: "站体完整度",
				}},
				Adaptation: ActorStateSchemaAdaptation{TemplateOps: []ActorStateTemplateSchemaOp{{Op: "fields", TemplateID: ActorStateStoryContextTemplateID, FieldOps: []ActorStateFieldSchemaOp{{Op: "add", Field: ActorStateField{Name: "站体完整度", Type: "number"}}}}}},
			},
		},
	}, audit)
	if len(conflictRes.Accepted) != 1 || !conflictRes.Accepted[0].AlreadyAccepted || len(conflictRes.Rejected) != 1 || conflictRes.Rejected[0].Code != "target_conflict" {
		t.Fatalf("unexpected idempotency/conflict result: %#v", conflictRes)
	}

	// Add TRPG-required field + lore after review and finalize.
	audit.ReviewedLoreIDs = []string{"lore-1"}
	finalRes := patch.SubmitStructureOnly(ActorStateSchemaBatch{
		Finalize: true,
		Items: []ActorStateSchemaBatchItem{
			{
				ItemID: "trpg-focus",
				Requirements: []ActorStateSchemaRequirementReview{{
					Source: ActorStateSchemaRequirementSource{Kind: "trpg", ID: "rule-1"}, Requirement: "Focus check attribute",
					ValuePolicy: ActorStateSchemaValuePolicySchemaOnly, ExpectedType: "number", Decision: "add", TemplateID: DefaultActorID, FieldID: "专注",
				}},
				Adaptation: ActorStateSchemaAdaptation{TemplateOps: []ActorStateTemplateSchemaOp{{Op: "fields", TemplateID: DefaultActorID, FieldOps: []ActorStateFieldSchemaOp{{Op: "add", Field: ActorStateField{Name: "专注", Type: "number"}}}}}},
			},
			{
				ItemID: "dep-item", DependsOn: []string{"trpg-focus"},
				Requirements: []ActorStateSchemaRequirementReview{{
					Source: ActorStateSchemaRequirementSource{Kind: "lore", ID: "lore-1"}, Requirement: "Lore confirms focus",
					ValuePolicy: ActorStateSchemaValuePolicySchemaOnly, ExpectedType: "number", Decision: "covered", TemplateID: DefaultActorID, FieldID: "专注",
				}},
			},
		},
	}, audit)
	if !finalRes.Finalized || finalRes.InitializationGuide == nil {
		t.Fatalf("expected finalized patch with guide: %#v", finalRes)
	}
	// Protagonist has 身份(missing), 氧气(default=45), 专注(missing); story has 当前事件(missing), 站体完整度(missing).
	guide := finalRes.InitializationGuide
	if guide.TotalWritableFields != 5 || guide.AutoInitializedFields != 1 || len(guide.RequiredStateChanges) != 4 {
		t.Fatalf("unexpected initialization guide: %#v", guide)
	}
	proposal, ok := patch.FinalProposal()
	if !ok || proposal.Adaptation.TemplateOps[1].TemplateID != ActorStateStoryContextTemplateID {
		t.Fatalf("expected canonical template ID in finalized proposal: %#v", proposal)
	}
}

func TestOpeningCommitAtomicityRollbackPolicyFreezeAndLegacyCompat(t *testing.T) {
	// Legacy stories without policy or with removed Director mode stay fixed.
	frozen := FreezeActorStateSchemaWithRules(GeneratedStoryActorStateCore(), StoryDirectorTRPGSystem{}, true)
	frozen.Revision = 5
	meta := normalizeStoryMeta(StoryMeta{
		ActorStateSchema:  frozen,
		StateSchemaPolicy: &StoryStateSchemaPolicy{Mode: "after_opening"},
		CreatedAt:         "2026-01-01T00:00:00Z", UpdatedAt: "2026-01-02T00:00:00Z",
	})
	if meta.StateSchemaPolicy.Mode != StoryStateSchemaModeFixedTemplate || meta.StateSchemaInitialization.Status != StateSchemaInitializationReady || meta.StateSchemaInitialization.TargetRevision != 5 {
		t.Fatalf("legacy policy did not normalize to fixed ready revision 5: %#v", meta)
	}

	// Dynamic opening story: failure leaves zero leaked state/schema; valid submission commits atomically and freezes policy.
	store := NewStore(t.TempDir())
	base := GeneratedStoryActorStateCore()
	policy := StoryStateSchemaPolicy{Mode: StoryStateSchemaModeAdaptTemplate}
	story, err := store.CreateStory(CreateStoryRequest{
		Title: "Atomic Opening", ActorState: &base, StateSchemaPolicy: &policy, ChoiceCount: 2,
		StateSchemaInitialization: &StateSchemaInitializationStatus{Mode: policy.Mode, Status: StateSchemaInitializationWaitingOpening, BaseRevision: 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	if story.Events != 0 {
		t.Fatalf("dynamic story materialized state before opening: %d", story.Events)
	}
	proposal := openingSchemaProposalAddingIdentity()
	if _, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: "main", Narrative: "Should not persist.", StateSchemaProposal: &proposal,
		TurnResult: &TurnResult{StateUpdates: []interactivestate.Update{{Op: interactivestate.Replace, Path: "/protagonist/不存在", Value: "bad"}}, Choices: []string{"A", "B"}},
	}); err == nil {
		t.Fatal("expected invalid opening state update to fail")
	}
	afterFail, err := store.StoryContext(story.ID, "main")
	if err != nil || len(afterFail.Snapshot.Turns) != 0 || afterFail.Meta.ActorStateSchema.Revision != 1 || afterFail.Meta.StateSchemaInitialization.Status != StateSchemaInitializationWaitingOpening {
		t.Fatalf("failed opening leaked partial state/schema: err=%v ctx=%#v", err, afterFail)
	}

	turn, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{
		BranchID: "main", User: "Start", Narrative: "The protagonist wakes at the old station.", StateSchemaProposal: &proposal,
		TurnResult: &TurnResult{
			StateUpdates: []interactivestate.Update{
				{Op: interactivestate.Replace, Path: "/protagonist/身份", Value: "失忆旅人"},
				{Op: interactivestate.Replace, Path: "/story/当前详细地点", Value: "旧车站月台"},
				{Op: interactivestate.Replace, Path: "/story/当前事件", Value: "主角在旧车站醒来"},
			},
			Choices: []string{"检查口袋", "走出站台"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := store.StoryContext(story.ID, "main")
	if err != nil {
		t.Fatal(err)
	}
	if got := getPath(loaded.Snapshot.State, "actors.protagonist.state.身份"); got != "失忆旅人" {
		t.Fatalf("unexpected initialized protagonist identity: %#v", got)
	}
	if loaded.Meta.StateSchemaInitialization.Status != StateSchemaInitializationReady || loaded.Meta.StateSchemaInitialization.SourceTurnID != turn.ID || loaded.Meta.StateSchemaInitialization.TargetRevision != 2 {
		t.Fatalf("unexpected finalized status: %#v", loaded.Meta.StateSchemaInitialization)
	}
	fixed := StoryStateSchemaPolicy{Mode: StoryStateSchemaModeFixedTemplate}
	if _, err := store.UpdateStory(story.ID, UpdateStoryRequest{Title: story.Title, StateSchemaPolicy: &fixed, ActorState: &base}); err == nil {
		t.Fatal("schema policy must freeze after Turn 1")
	}
}

func TestOpeningTemplateSelectionReplaysCreatedActorsAndRequiresCompleteState(t *testing.T) {
	workspace := t.TempDir()
	store := NewStore(workspace)
	base := StoryDirectorActorStateSystem{
		Templates: []ActorStateTemplate{
			{ID: "explorer", Name: "Explorer", Fields: []ActorStateField{{Name: "supplies", Type: "number"}}},
			actorStateTemplateByID(GeneratedStoryActorStateCore(), ActorStateStoryContextTemplateID),
		},
	}
	policy := StoryStateSchemaPolicy{Mode: StoryStateSchemaModeAdaptTemplate}
	story, err := store.CreateStory(CreateStoryRequest{
		Title: "Template Selection", ActorState: &base, StateSchemaPolicy: &policy, ChoiceCount: 2,
		StateSchemaInitialization: &StateSchemaInitializationStatus{Mode: policy.Mode, Status: StateSchemaInitializationWaitingOpening, BaseRevision: 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	draft := NewOpeningActorStateSchemaBatchDraft(base, StoryDirectorTRPGSystem{})
	res := draft.SubmitStructureOnly(ActorStateSchemaBatch{Finalize: true, Items: []ActorStateSchemaBatchItem{{
		ItemID: "opening-sheet",
		Requirements: []ActorStateSchemaRequirementReview{{
			Source: ActorStateSchemaRequirementSource{Kind: "opening", ID: "opening-draft"}, Requirement: "Track supplies",
			ValuePolicy: ActorStateSchemaValuePolicySchemaOnly, ExpectedType: "number", Decision: "covered", TemplateID: "explorer", FieldID: "supplies",
		}},
	}}}, ActorStateSchemaBatchAudit{OpeningSourceIDs: []string{"opening-draft"}})
	if !res.Finalized {
		t.Fatalf("opening rejected valid template binding: %#v", res)
	}
	proposal, _ := draft.FinalProposal()

	// Missing field on newly created actor must be rejected when RequireCompleteInitialState=true.
	incomplete := []interactivestate.Update{{Op: interactivestate.Create, Path: "/林川", Value: map[string]any{"template_id": "explorer", "name": "林川"}}}
	choices := []string{"出发", "等待"}
	_, badReceipt := PrepareTurnSubmission(TurnSubmissionContext{ActorState: base, CurrentState: initialStoryState(), ChoiceCount: 2, RequireCompleteInitialState: true}, nil, TurnSubmissionInput{StateUpdates: &incomplete, Choices: &choices})
	if badReceipt.Ready || len(badReceipt.Diagnostics) != 1 || badReceipt.Diagnostics[0].Code != TurnSubmissionDiagnosticInitialStateIncomplete {
		t.Fatalf("expected incomplete initial state diagnostic: %#v", badReceipt)
	}

	updates := []interactivestate.Update{
		{Op: interactivestate.Create, Path: "/林川", Value: map[string]any{"template_id": "explorer", "name": "林川", "role": "protagonist", "state": map[string]any{"supplies": 4}}},
		{Op: interactivestate.Create, Path: "/story", Value: map[string]any{"template_id": ActorStateStoryContextTemplateID, "name": "故事状态", "state": map[string]any{storyContextCurrentLocationField: "旧车站", storyContextCurrentEventField: "准备出发"}}},
	}
	prepared, receipt := PrepareTurnSubmission(TurnSubmissionContext{ActorState: base, CurrentState: initialStoryState(), ChoiceCount: 2, RequireCompleteInitialState: true}, nil, TurnSubmissionInput{StateUpdates: &updates, Choices: &choices})
	if !receipt.Ready {
		t.Fatalf("valid opening submission failed: %#v", receipt)
	}
	tr := prepared.TurnResult()
	turn, _, err := store.AppendTurnWithState(story.ID, AppendTurnWithStateRequest{BranchID: "main", Narrative: "出发。", StateSchemaProposal: &proposal, TurnResult: &tr})
	if err != nil {
		t.Fatal(err)
	}
	branch, err := store.CreateBranch(story.ID, CreateBranchRequest{ParentEventID: turn.ID, Title: "Alt"})
	if err != nil {
		t.Fatal(err)
	}
	journalBefore, err := os.ReadFile(store.storyPath(story.ID))
	if err != nil {
		t.Fatal(err)
	}
	reloaded := NewStore(workspace)
	for _, bid := range []string{"main", branch.ID} {
		loaded, err := reloaded.StoryContext(story.ID, bid)
		if err != nil {
			t.Fatal(err)
		}
		if got := actorStateFieldValue(loaded.Snapshot.State, "林川", "supplies"); got != float64(4) {
			t.Fatalf("replay lost supplies on branch %s: %v", bid, got)
		}
		if !reflect.DeepEqual(loaded.Meta.ActorStateSchema.System.InitialActors, normalizeActorStateSystem(base).InitialActors) {
			t.Fatal("runtime actor creation mutated reusable InitialActors")
		}
	}
	journalAfter, err := os.ReadFile(store.storyPath(story.ID))
	if err != nil || !bytes.Equal(journalBefore, journalAfter) {
		t.Fatalf("reload mutated canonical Story JSONL: %v", err)
	}
}
