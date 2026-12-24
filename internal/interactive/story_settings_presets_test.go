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
	pending := ok(store.CreateStory(CreateStoryRequest{StoryTellerID: "classic"}))(t)
	if pending.TitleSource != StoryTitleSourcePending || pending.Title != defaultFirstStoryTitle {
		t.Fatalf("unexpected pending story: %+v", pending)
	}
	_, _, err := store.AppendTurnWithState(pending.ID, AppendTurnWithStateRequest{BranchID: "main", Narrative: "港口的灯逐盏熄灭。远处传来汽笛声。"})
	must(t, err)
	if ctx := ok(store.StoryContext(pending.ID, "main"))(t); ctx.Meta.Title != "港口的灯逐盏熄灭" || ctx.Meta.TitleSource != StoryTitleSourceGenerated {
		t.Fatalf("pending title not generated atomically: %+v", ctx.Meta)
	}

	explicit := createTestStory(t, store, CreateStoryRequest{Title: "Custom Name"})
	appendSimpleTurn(t, store, explicit.ID, "main", "Start", "Should not overwrite.")
	if c := ok(store.StoryContext(explicit.ID, "main"))(t); c.Meta.Title != "Custom Name" || c.Meta.TitleSource != StoryTitleSourceUser {
		t.Fatalf("explicit title changed: %+v", c.Meta)
	}

	manual := ok(store.CreateStory(CreateStoryRequest{}))(t)
	if renamed := ok(store.UpdateStory(manual.ID, UpdateStoryRequest{Title: "Manual Claim"}))(t); renamed.TitleSource != StoryTitleSourceUser {
		t.Fatalf("manual rename = %+v", renamed)
	}
	appendSimpleTurn(t, store, manual.ID, "main", "Start", "Ignored title.")
	if ok(store.StoryContext(manual.ID, "main"))(t).Meta.Title != "Manual Claim" {
		t.Fatal("manual rename overwritten")
	}
	if normalizeStorySummary(StorySummary{Title: "Old"}).TitleSource != StoryTitleSourceUser {
		t.Fatal("legacy summary without title_source must be user-owned")
	}
}

func TestStoryOpeningProtagonistSpeechAndNarrativeStyleSettings(t *testing.T) {
	root := t.TempDir()
	store := NewStore(root)
	if _, err := store.CreateStory(CreateStoryRequest{Title: "Bad opening", Opening: StoryOpeningConfig{Mode: StoryOpeningModeCustom, CustomText: "   "}}); err == nil || !strings.Contains(strings.ToLower(err.Error()), "custom opening") {
		t.Fatalf("expected custom opening error, got %v", err)
	}
	if _, err := store.CreateStory(CreateStoryRequest{Title: "Bad protag", Protagonist: StoryProtagonist{Mode: "invalid-mode"}}); err == nil || !strings.Contains(strings.ToLower(err.Error()), "invalid protagonist mode") {
		t.Fatalf("expected invalid protagonist mode error, got %v", err)
	}

	system := testActorStateSystem()
	story := createTestStory(t, store, CreateStoryRequest{
		Title: "Settings Story", StoryTellerID: "classic", ActorState: &system,
		Opening:       StoryOpeningConfig{Mode: StoryOpeningModePreset, PresetID: "rain", PresetText: "Rain hits the skylight."},
		Protagonist:   StoryProtagonist{Mode: StoryProtagonistModeCustom, Name: "Lin", Profile: "Archivist"},
		CheckSettings: StoryCheckSettings{DifficultyShift: 1, RollModifier: 2},
	})
	if story.SpeechSettings != (StorySpeechSettings{Mode: "all"}) {
		t.Fatalf("unexpected default speech settings: %+v", story.SpeechSettings)
	}

	ok(store.UpdateStory(story.ID, UpdateStoryRequest{Protagonist: &StoryProtagonist{Mode: StoryProtagonistModeCustom, Name: "Lin Updated", Profile: "Lead Archivist"}}))(t)
	if got := getPath(mustSnapshot(t, store, story.ID, "main").State, "actors.protagonist.name"); got != "Lin Updated" {
		t.Fatalf("pre-Turn-1 protagonist rename not reflected in state: %#v", got)
	}

	wantSpeech, enabled, content := StorySpeechSettings{AutoRead: true, Mode: "quoted", IgnoreAsterisks: true}, false, ""
	overrides := &StoryNarrativeStyleOverrides{StyleID: "classic", Slots: map[string]NarrativeSlotOverride{"voice": {Enabled: &enabled, Content: &content}}}
	ok(store.UpdateStory(story.ID, UpdateStoryRequest{SpeechSettings: &wantSpeech, NarrativeStyleOverrides: overrides}))(t)
	appendSimpleTurn(t, store, story.ID, "main", "Begin", "She whispers: \"Hello.\"")
	if _, err := store.UpdateStory(story.ID, UpdateStoryRequest{Protagonist: &StoryProtagonist{Mode: StoryProtagonistModeCustom, Name: "Late Change"}}); err == nil || !strings.Contains(strings.ToLower(err.Error()), "first turn") {
		t.Fatalf("expected post-Turn-1 protagonist lock error, got %v", err)
	}

	must(t, store.Close())
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && filepath.Ext(p) == ".json" {
			return os.Remove(p)
		}
		return nil
	})
	reopened := NewStore(root)
	t.Cleanup(func() { _ = reopened.Close() })
	if rebuilt := ok(reopened.StoryContext(story.ID, "main"))(t); rebuilt.Meta.SpeechSettings != wantSpeech || !reflect.DeepEqual(rebuilt.Meta.NarrativeStyleOverrides, overrides) {
		t.Fatalf("rebuilt settings mismatch: speech=%+v overrides=%+v", rebuilt.Meta.SpeechSettings, rebuilt.Meta.NarrativeStyleOverrides)
	}
	if _, err := reopened.UpdateStory(story.ID, UpdateStoryRequest{SpeechSettings: &StorySpeechSettings{Mode: "invalid"}}); err == nil {
		t.Fatal("invalid speech mode accepted")
	}
	if switched := ok(reopened.UpdateStory(story.ID, UpdateStoryRequest{StoryTellerID: "grimdark"}))(t); switched.NarrativeStyleOverrides != nil {
		t.Fatalf("style switch did not reset overrides: %+v", switched.NarrativeStyleOverrides)
	}
	if _, err := reopened.UpdateStory(story.ID, UpdateStoryRequest{NarrativeStyleOverrides: overrides}); !errors.Is(err, ErrNarrativeStyleOverrides) {
		t.Fatalf("expected ErrNarrativeStyleOverrides, got %v", err)
	}
}

func TestPlanningTemplatesLoreRefsAndGenericModuleLibraries(t *testing.T) {
	novaDir := t.TempDir()
	planLib := NewGamePlanningTemplateLibrary(novaDir)
	if builtins := ok(planLib.List())(t); len(builtins) < 5 {
		t.Fatalf("builtin planning templates = %d", len(builtins))
	}
	if !strings.Contains(GamePlanningGuideMarkdown(DefaultGamePlanningTemplate(), nil, StoryContextMaxBytes), "mutable adventure blueprint") {
		t.Fatal("planning guide missing contract text")
	}
	created := ok(planLib.Create(GamePlanningTemplate{
		ID: "custom-plan", Name: "Custom", Description: "Outline",
		Sections: []GamePlanningSection{{ID: "s1", Title: "Opening", Description: "Hook"}, {ID: "s2", Title: "Climax", Description: "Payoff"}},
	}))(t)
	if !created.Custom || created.Revision == "" {
		t.Fatalf("create planning template = %+v", created)
	}
	if rendered := RenderGamePlanningTemplateMarkdown(created); strings.Index(rendered, "## Opening") >= strings.Index(rendered, "## Climax") {
		t.Fatalf("unexpected section order:\n%s", rendered)
	}
	updated := ok(planLib.Update(created.ID, created, created.Revision))(t)
	if _, err := planLib.Update(created.ID, updated, created.Revision); err == nil {
		t.Fatal("stale revision update accepted")
	}
	must(t, planLib.Delete(created.ID))
	if err := validateGamePlanningTemplate(normalizeGamePlanningTemplate(GamePlanningTemplate{ID: "dup", Name: "Dup", Sections: []GamePlanningSection{{Title: "Arc"}, {Title: " arc "}}})); err == nil {
		t.Fatal("duplicate planning section titles accepted")
	}
	if normalizeStorySummary(StorySummary{LegacyStoryDirectorID: "legacy"}).PlanningTemplateID != DefaultGamePlanningTemplateID {
		t.Fatal("legacy preset should fall back to default planning template")
	}
	_ = ParseLoreReferences("See @char/hero and #place/harbor, plus plain prose.")

	eventLib := NewEventPackageLibrary(novaDir)
	ep := ok(eventLib.Create(EventPackageModule{ID: "custom-events", Name: "Custom Events", Description: "Test", Events: []EventCard{{ID: "ev1", TypeName: "Storm", DescriptionMarkdown: "A storm arrives.", Enabled: true}}}))(t)
	if !ep.Custom {
		t.Fatalf("EventPackageLibrary.Create = %+v", ep)
	}
	must(t, eventLib.Delete(ep.ID))

	ruleLib := NewRuleSystemLibrary(novaDir)
	rs := ok(ruleLib.Get(DefaultRuleSystemID))(t)
	rs.Description = "Overridden description"
	if ov := ok(ruleLib.Update(rs.ID, rs, rs.Revision))(t); !ov.BuiltinOverridden {
		t.Fatalf("RuleSystemLibrary override = %+v", ov)
	}
	must(t, ruleLib.Delete(rs.ID))
	if restored := ok(ruleLib.Get(rs.ID))(t); restored.BuiltinOverridden {
		t.Fatalf("RuleSystemLibrary restore = %+v", restored)
	}
	if items := ok(NewActorStateLibrary(novaDir).List())(t); len(items) == 0 {
		t.Fatal("ActorStateLibrary.List empty")
	}
	tellerLib := teller.NewLibrary(novaDir)
	tDef := ok(tellerLib.Create(teller.Definition{ID: "custom-style", Name: "Custom Style", Description: "Crisp prose", Slots: []teller.PromptSlot{{ID: "voice", Name: "Voice", Target: "system", Enabled: true, Content: "Direct and vivid."}}}))(t)
	if !tDef.Custom {
		t.Fatalf("teller.Library.Create = %+v", tDef)
	}
	must(t, tellerLib.Delete(tDef.ID))
}
