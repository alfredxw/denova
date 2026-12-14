package interactive

import (
	"strings"
	"testing"
)

func TestGamePlanningTemplateLibraryProvidesDistinctBuiltins(t *testing.T) {
	library := NewGamePlanningTemplateLibrary(t.TempDir())
	items, err := library.List()
	if err != nil {
		t.Fatal(err)
	}
	wantIDs := []string{"default", "directed-longform", "character-relationships", "mystery-dread", "episodic-emergent"}
	if len(items) != len(wantIDs) {
		t.Fatalf("builtin planning templates = %d, want %d", len(items), len(wantIDs))
	}
	for index, item := range items {
		if item.ID != wantIDs[index] {
			t.Fatalf("builtin[%d] ID = %q, want %q", index, item.ID, wantIDs[index])
		}
		if item.Custom {
			t.Fatalf("builtin %q unexpectedly marked custom", item.ID)
		}
		if len(item.Sections) == 0 {
			t.Fatalf("builtin %q has no sections", item.ID)
		}
		if err := validateGamePlanningTemplate(item); err != nil {
			t.Fatalf("builtin %q invalid: %v", item.ID, err)
		}
		rendered := strings.ToLower(RenderGamePlanningTemplateMarkdown(item))
		for _, forbidden := range []string{"recommended choices", "exact state values", "completed-event summary"} {
			if strings.Contains(rendered, forbidden) {
				t.Fatalf("builtin %q crosses the planning boundary with %q", item.ID, forbidden)
			}
		}
	}
}

func TestGamePlanningGuideDefinesFutureBlueprintBoundary(t *testing.T) {
	guide := GamePlanningGuideMarkdown(DefaultGamePlanningTemplate(), nil, StoryContextMaxBytes)
	for _, required := range []string{
		"mutable adventure blueprint",
		"next few candidate scenes",
		"only as constraints, never as content to summarize",
		"Remove completed or invalid material",
		"Do not duplicate exact state values or action-choice labels",
	} {
		if !strings.Contains(guide, required) {
			t.Fatalf("planning guide missing %q:\n%s", required, guide)
		}
	}
}

func TestReleasedGamePresetSummaryFallsBackToDefaultPlanning(t *testing.T) {
	summary := normalizeStorySummary(StorySummary{LegacyStoryDirectorID: "legacy-mystery"})
	if summary.PlanningTemplateID != DefaultGamePlanningTemplateID {
		t.Fatalf("planning template = %q, want %q", summary.PlanningTemplateID, DefaultGamePlanningTemplateID)
	}
	if summary.LegacyStoryDirectorID != "" {
		t.Fatalf("legacy preset identity leaked after normalization: %q", summary.LegacyStoryDirectorID)
	}
}

func TestGamePlanningTemplateRendersOrderedMarkdown(t *testing.T) {
	item := GamePlanningTemplate{ID: "custom", Name: "Custom", Sections: []GamePlanningSection{
		{ID: "first", Title: "First horizon", Description: "Plan the first concern."},
		{ID: "second", Title: "Second horizon", Description: "Plan the second concern."},
	}}
	markdown := RenderGamePlanningTemplateMarkdown(item)
	first := strings.Index(markdown, "## First horizon")
	second := strings.Index(markdown, "## Second horizon")
	if first < 0 || second <= first {
		t.Fatalf("rendered order is wrong:\n%s", markdown)
	}
	if strings.Contains(markdown, "first\"") || strings.Contains(markdown, "second\"") {
		t.Fatalf("section IDs leaked into model-visible Markdown:\n%s", markdown)
	}
}

func TestGamePlanningTemplateLibraryCustomCRUD(t *testing.T) {
	library := NewGamePlanningTemplateLibrary(t.TempDir())
	created, err := library.Create(GamePlanningTemplate{
		ID: "custom-plan", Name: "Custom plan", Description: "A copied outline.",
		Sections: []GamePlanningSection{{ID: "opening", Title: "Opening pressure", Description: "Track the first pressure."}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !created.Custom || created.Revision == "" {
		t.Fatalf("created metadata = %#v", created)
	}
	created.Sections = append(created.Sections, GamePlanningSection{ID: "payoff", Title: "Payoff", Description: "Track the payoff."})
	updated, err := library.Update(created.ID, created, created.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if len(updated.Sections) != 2 || updated.Revision == created.Revision {
		t.Fatalf("updated template = %#v", updated)
	}
	if _, err := library.Update(updated.ID, updated, created.Revision); err == nil || !strings.Contains(err.Error(), "reload") {
		t.Fatalf("stale update error = %v", err)
	}
	if err := library.Delete(updated.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := library.Get(updated.ID); err == nil {
		t.Fatal("deleted planning template still exists")
	}
}

func TestGamePlanningTemplateRejectsDuplicateTitles(t *testing.T) {
	duplicate := GamePlanningTemplate{ID: "duplicate", Name: "Duplicate", Sections: []GamePlanningSection{
		{Title: "Threads"}, {Title: " threads "},
	}}
	if err := validateGamePlanningTemplate(normalizeGamePlanningTemplate(duplicate)); err == nil {
		t.Fatal("duplicate section titles were accepted")
	}
	if _, err := NewGamePlanningTemplateLibrary(t.TempDir()).Create(DefaultGamePlanningTemplate()); err == nil {
		t.Fatal("built-in planning template was accepted through create")
	}
}

func TestGamePlanningTemplateBuiltinOverrideAndRestore(t *testing.T) {
	library := NewGamePlanningTemplateLibrary(t.TempDir())
	builtin, err := library.Get(DefaultGamePlanningTemplateID)
	if err != nil {
		t.Fatal(err)
	}
	if builtin.Custom || builtin.BuiltinOverridden || builtin.Revision == "" {
		t.Fatalf("initial built-in metadata = %#v", builtin)
	}

	builtin.Name = "My classic adventure"
	builtin.Sections[0].Description = "Track my preferred long-term direction."
	overridden, err := library.Update(builtin.ID, builtin, builtin.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if overridden.Custom || !overridden.BuiltinOverridden || overridden.Name != builtin.Name {
		t.Fatalf("overridden built-in = %#v", overridden)
	}
	reloaded, err := NewGamePlanningTemplateLibrary(library.novaDir).Get(builtin.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reloaded.BuiltinOverridden || reloaded.Sections[0].Description != builtin.Sections[0].Description {
		t.Fatalf("reloaded override = %#v", reloaded)
	}

	if err := library.Delete(builtin.ID); err != nil {
		t.Fatal(err)
	}
	restored, err := library.Get(builtin.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := DefaultGamePlanningTemplate()
	if restored.Custom || restored.BuiltinOverridden || restored.Name != want.Name || restored.Sections[0] != want.Sections[0] {
		t.Fatalf("restored built-in = %#v, want %#v", restored, want)
	}
}
