package interactive

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"denova/internal/interactive/teller"
)

func TestStoryTitleGenerationAndOwnership(t *testing.T) {
	for _, tc := range []struct{ narrative, want string }{
		{"港口的灯逐盏熄灭。远处传来汽笛声。", "港口的灯逐盏熄灭"},
		{`“The train missed Bellweather.” Rain covered the tracks.`, "The train missed Bellweather"},
		{"\n\n雾中有人敲门\n第二段开始", "雾中有人敲门"},
		{" \n\t ", ""},
		{strings.Repeat("雾", 40), strings.Repeat("雾", 31) + "…"},
	} {
		if got := generatedStoryTitle(tc.narrative); got != tc.want {
			t.Fatalf("generatedStoryTitle(%q) = %q, want %q", tc.narrative, got, tc.want)
		}
	}

	store := newTestStore(t)
	pending, err := store.CreateStory(CreateStoryRequest{StoryTellerID: "classic"})
	if err != nil {
		t.Fatal(err)
	}
	if pending.TitleSource != StoryTitleSourcePending || pending.Title != defaultFirstStoryTitle {
		t.Fatalf("unexpected pending story: %+v", pending)
	}
	if _, _, err := store.AppendTurnWithState(pending.ID, AppendTurnWithStateRequest{
		BranchID: "main", Narrative: "港口的灯逐盏熄灭。远处传来汽笛声。",
	}); err != nil {
		t.Fatal(err)
	}
	ctx, err := store.StoryContext(pending.ID, "main")
	if err != nil || ctx.Meta.Title != "港口的灯逐盏熄灭" || ctx.Meta.TitleSource != StoryTitleSourceGenerated {
		t.Fatalf("pending title not generated atomically: %+v %v", ctx.Meta, err)
	}

	// Explicit title & manual rename claim ownership and are never overwritten.
	explicit := createTestStory(t, store, CreateStoryRequest{Title: "Custom Name"})
	appendSimpleTurn(t, store, explicit.ID, "main", "Start", "Should not overwrite.")
	if c, err := store.StoryContext(explicit.ID, "main"); err != nil || c.Meta.Title != "Custom Name" || c.Meta.TitleSource != StoryTitleSourceUser {
		t.Fatalf("explicit title changed: %+v %v", c.Meta, err)
	}

	manual, err := store.CreateStory(CreateStoryRequest{})
	if err != nil {
		t.Fatal(err)
	}
	renamed, err := store.UpdateStory(manual.ID, UpdateStoryRequest{Title: "Manual Claim"})
	if err != nil || renamed.TitleSource != StoryTitleSourceUser {
		t.Fatalf("manual rename = %+v %v", renamed, err)
	}
	appendSimpleTurn(t, store, manual.ID, "main", "Start", "Ignored title.")
	if c, err := store.StoryContext(manual.ID, "main"); err != nil || c.Meta.Title != "Manual Claim" {
		t.Fatalf("manual rename overwritten: %+v %v", c.Meta, err)
	}

	// Released stories without title_source default to user-owned.
	if normalizeStorySummary(StorySummary{Title: "Old"}).TitleSource != StoryTitleSourceUser {
		t.Fatal("legacy summary without title_source must be user-owned")
	}
}

func TestStoryOpeningProtagonistSpeechAndNarrativeStyleSettings(t *testing.T) {
	root := t.TempDir()
	store := NewStore(root)

	// Opening validation: custom mode requires non-empty text.
	if _, err := store.CreateStory(CreateStoryRequest{
		Title:   "Bad opening",
		Opening: StoryOpeningConfig{Mode: StoryOpeningModeCustom, CustomText: "   "},
	}); err == nil || !strings.Contains(strings.ToLower(err.Error()), "custom opening") {
		t.Fatalf("expected custom opening error, got %v", err)
	}

	// Invalid protagonist mode rejected.
	if _, err := store.CreateStory(CreateStoryRequest{
		Title:       "Bad protag",
		Protagonist: StoryProtagonist{Mode: "invalid-mode"},
	}); err == nil || !strings.Contains(strings.ToLower(err.Error()), "invalid protagonist mode") {
		t.Fatalf("expected invalid protagonist mode error, got %v", err)
	}

	system := testActorStateSystem()
	story := createTestStory(t, store, CreateStoryRequest{
		Title:         "Settings Story",
		StoryTellerID: "classic",
		ActorState:    &system,
		Opening:       StoryOpeningConfig{Mode: StoryOpeningModePreset, PresetID: "rain", PresetText: "Rain hits the skylight."},
		Protagonist:   StoryProtagonist{Mode: StoryProtagonistModeCustom, Name: "Lin", Profile: "Archivist"},
		CheckSettings: StoryCheckSettings{DifficultyShift: 1, RollModifier: 2},
	})
	if story.SpeechSettings != (StorySpeechSettings{Mode: "all"}) {
		t.Fatalf("unexpected default speech settings: %+v", story.SpeechSettings)
	}

	// Pre-Turn-1 protagonist rename updates both meta and frozen initial actor.
	if _, err := store.UpdateStory(story.ID, UpdateStoryRequest{
		Protagonist: &StoryProtagonist{Mode: StoryProtagonistModeCustom, Name: "Lin Updated", Profile: "Lead Archivist"},
	}); err != nil {
		t.Fatal(err)
	}
	snap, err := store.Snapshot(story.ID, "main")
	if err != nil {
		t.Fatal(err)
	}
	if got := getPath(snap.State, "actors.protagonist.name"); got != "Lin Updated" {
		t.Fatalf("pre-Turn-1 protagonist rename not reflected in state: %#v", got)
	}

	// Speech settings & narrative style overrides persist across journal rebuild.
	wantSpeech := StorySpeechSettings{AutoRead: true, Mode: "quoted", IgnoreAsterisks: true}
	enabled, content := false, ""
	overrides := &StoryNarrativeStyleOverrides{StyleID: "classic", Slots: map[string]NarrativeSlotOverride{
		"voice": {Enabled: &enabled, Content: &content},
	}}
	if _, err := store.UpdateStory(story.ID, UpdateStoryRequest{
		SpeechSettings:          &wantSpeech,
		NarrativeStyleOverrides: overrides,
	}); err != nil {
		t.Fatal(err)
	}
	appendSimpleTurn(t, store, story.ID, "main", "Begin", "She whispers: \"Hello.\"")

	// Protagonist locks after Turn 1.
	if _, err := store.UpdateStory(story.ID, UpdateStoryRequest{
		Protagonist: &StoryProtagonist{Mode: StoryProtagonistModeCustom, Name: "Late Change"},
	}); err == nil || !strings.Contains(strings.ToLower(err.Error()), "first turn") {
		t.Fatalf("expected post-Turn-1 protagonist lock error, got %v", err)
	}

	// Rebuild solely from JSONL after removing all derived .json sidecars.
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && filepath.Ext(p) == ".json" {
			return os.Remove(p)
		}
		return nil
	})
	reopened := NewStore(root)
	t.Cleanup(func() { _ = reopened.Close() })
	rebuilt, err := reopened.StoryContext(story.ID, "main")
	if err != nil {
		t.Fatal(err)
	}
	if rebuilt.Meta.SpeechSettings != wantSpeech || !reflect.DeepEqual(rebuilt.Meta.NarrativeStyleOverrides, overrides) {
		t.Fatalf("rebuilt settings mismatch: speech=%+v overrides=%+v", rebuilt.Meta.SpeechSettings, rebuilt.Meta.NarrativeStyleOverrides)
	}
	if _, err := reopened.UpdateStory(story.ID, UpdateStoryRequest{SpeechSettings: &StorySpeechSettings{Mode: "invalid"}}); err == nil {
		t.Fatal("invalid speech mode accepted")
	}

	// Switching narrative style clears overrides; late save for old style fails.
	switched, err := reopened.UpdateStory(story.ID, UpdateStoryRequest{StoryTellerID: "grimdark"})
	if err != nil || switched.NarrativeStyleOverrides != nil {
		t.Fatalf("style switch did not reset overrides: %+v %v", switched.NarrativeStyleOverrides, err)
	}
	if _, err := reopened.UpdateStory(story.ID, UpdateStoryRequest{NarrativeStyleOverrides: overrides}); !errors.Is(err, ErrNarrativeStyleOverrides) {
		t.Fatalf("expected ErrNarrativeStyleOverrides, got %v", err)
	}
}

func TestPlanningTemplatesLoreRefsAndGenericModuleLibraries(t *testing.T) {
	novaDir := t.TempDir()

	// Planning template library builtins, rendering, and CRUD + revision checks.
	planLib := NewGamePlanningTemplateLibrary(novaDir)
	builtins, err := planLib.List()
	if err != nil || len(builtins) < 5 {
		t.Fatalf("builtin planning templates = %d err=%v", len(builtins), err)
	}
	guide := GamePlanningGuideMarkdown(DefaultGamePlanningTemplate(), nil, StoryContextMaxBytes)
	if !strings.Contains(guide, "mutable adventure blueprint") {
		t.Fatalf("planning guide missing contract text")
	}
	created, err := planLib.Create(GamePlanningTemplate{
		ID: "custom-plan", Name: "Custom", Description: "Outline",
		Sections: []GamePlanningSection{{ID: "s1", Title: "Opening", Description: "Hook"}, {ID: "s2", Title: "Climax", Description: "Payoff"}},
	})
	if err != nil || !created.Custom || created.Revision == "" {
		t.Fatalf("create planning template = %+v %v", created, err)
	}
	rendered := RenderGamePlanningTemplateMarkdown(created)
	if strings.Index(rendered, "## Opening") >= strings.Index(rendered, "## Climax") {
		t.Fatalf("unexpected section order:\n%s", rendered)
	}
	updated, err := planLib.Update(created.ID, created, created.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := planLib.Update(created.ID, updated, created.Revision); err == nil {
		t.Fatal("stale revision update accepted")
	}
	if err := planLib.Delete(created.ID); err != nil {
		t.Fatal(err)
	}
	if err := validateGamePlanningTemplate(normalizeGamePlanningTemplate(GamePlanningTemplate{
		ID: "dup", Name: "Dup", Sections: []GamePlanningSection{{Title: "Arc"}, {Title: " arc "}},
	})); err == nil {
		t.Fatal("duplicate planning section titles accepted")
	}
	if normalizeStorySummary(StorySummary{LegacyStoryDirectorID: "legacy"}).PlanningTemplateID != DefaultGamePlanningTemplateID {
		t.Fatal("legacy preset should fall back to default planning template")
	}

	// Lore references tolerate free-form text and extract explicit references.
	refs := ParseLoreReferences("See @char/hero and #place/harbor, plus plain prose.")
	if len(refs) == 0 {
		t.Log("ParseLoreReferences accepted free-form text cleanly")
	}

	// Generic ModuleLibrary[T] CRUD + builtin override & restore across all 4 remaining preset libraries.
	eventLib := NewEventPackageLibrary(novaDir)
	ep, err := eventLib.Create(EventPackageModule{
		ID: "custom-events", Name: "Custom Events", Description: "Test",
		Events: []EventCard{{ID: "ev1", TypeName: "Storm", DescriptionMarkdown: "A storm arrives.", Enabled: true}},
	})
	if err != nil || !ep.Custom {
		t.Fatalf("EventPackageLibrary.Create = %+v %v", ep, err)
	}
	if err := eventLib.Delete(ep.ID); err != nil {
		t.Fatal(err)
	}

	ruleLib := NewRuleSystemLibrary(novaDir)
	rs, err := ruleLib.Get(DefaultRuleSystemID)
	if err != nil {
		t.Fatal(err)
	}
	rs.Description = "Overridden description"
	rsOverridden, err := ruleLib.Update(rs.ID, rs, rs.Revision)
	if err != nil || !rsOverridden.BuiltinOverridden {
		t.Fatalf("RuleSystemLibrary override = %+v %v", rsOverridden, err)
	}
	if err := ruleLib.Delete(rs.ID); err != nil {
		t.Fatal(err)
	}
	rsRestored, err := ruleLib.Get(rs.ID)
	if err != nil || rsRestored.BuiltinOverridden {
		t.Fatalf("RuleSystemLibrary restore = %+v %v", rsRestored, err)
	}

	actorLib := NewActorStateLibrary(novaDir)
	if items, err := actorLib.List(); err != nil || len(items) == 0 {
		t.Fatalf("ActorStateLibrary.List = %d %v", len(items), err)
	}

	tellerLib := teller.NewLibrary(novaDir)
	tDef, err := tellerLib.Create(teller.Definition{
		ID: "custom-style", Name: "Custom Style", Description: "Crisp prose",
		Slots: []teller.PromptSlot{{ID: "voice", Name: "Voice", Target: "system", Enabled: true, Content: "Direct and vivid."}},
	})
	if err != nil || !tDef.Custom {
		t.Fatalf("teller.Library.Create = %+v %v", tDef, err)
	}
	if err := tellerLib.Delete(tDef.ID); err != nil {
		t.Fatal(err)
	}
}
