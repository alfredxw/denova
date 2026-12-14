package interactiveapp

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"denova/config"
	"denova/internal/agents/decision"
	"denova/internal/book/lore"
	"denova/internal/interactive"
)

func TestPresentationBackgroundFocusCatalogAndRecovery(t *testing.T) {
	workspace := t.TempDir()
	mat := presentationLoreFixture(t, workspace, "station")
	store := interactive.NewStore(workspace)
	focus := &interactive.ImageFocus{X: 0.2, Y: 0.8}
	settings := &interactive.StoryPresentationSettings{
		Background: false, Characters: true,
		DefaultBackground: &interactive.PresentationMaterial{ItemID: "station", AssetID: mat.ID, Path: "/untrusted.png", Name: "Client", Focus: focus},
	}
	story, err := store.CreateStory(interactive.CreateStoryRequest{Title: "Stage", PlanningMode: interactive.StoryPlanningModeDisabled, PresentationSettings: settings})
	if err != nil {
		t.Fatal(err)
	}
	want := &interactive.PresentationMaterial{ItemID: "station", AssetID: mat.ID, Path: mat.Path, Name: mat.Name, Focus: focus}
	if !reflect.DeepEqual(story.PresentationSettings.DefaultBackground, want) {
		t.Fatalf("authoritative material not resolved: %+v", story.PresentationSettings)
	}

	// Opening turn inherits default background while ignoring disabled dynamic clear; focus updates & resets cleanly.
	c := NewConversation(store, t.TempDir(), workspace, story.ID, "main", "Enter", 800, nil)
	bindInteractiveCycleForTest(t, c)
	args := strings.TrimSuffix(gameStateArgs, "}") + `,"choices":["Enter","Observe","Listen","Inspect","Wait"],"presentation":{"background":null}}`
	receipt, err := c.SubmitTurnResult(t.Context(), interactive.DecodeInteractiveTurnSubmissionInput(args))
	if err != nil || !receipt.Ready || receipt.Presentation.Ignored != 1 {
		t.Fatalf("disabled dynamic clear = %+v %v", receipt, err)
	}
	if err := commitInteractiveAssistantForTest(t, c, "Station opens.", ""); err != nil {
		t.Fatal(err)
	}
	snap, _ := store.Snapshot(story.ID, "main")
	if !reflect.DeepEqual(snap.CurrentTurn.TurnResult.Presentation.Background, want) {
		t.Fatalf("opening background lost: %+v", snap.CurrentTurn.TurnResult.Presentation)
	}
	updatedFocus := &interactive.PresentationMaterial{ItemID: "station", AssetID: mat.ID, Focus: &interactive.ImageFocus{X: 0.3, Y: 0.7}}
	if err := store.UpdateTurnPresentation(story.ID, interactive.UpdateTurnPresentationRequest{BranchID: "main", TurnID: snap.CurrentTurn.ID, Presentation: presentationPatch(t, updatedFocus)}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateTurnPresentation(story.ID, interactive.UpdateTurnPresentationRequest{BranchID: "main", TurnID: snap.CurrentTurn.ID, Presentation: presentationPatch(t, &interactive.PresentationMaterial{ItemID: "station", AssetID: mat.ID, Focus: &interactive.ImageFocus{X: -1, Y: 0.5}})}); err == nil {
		t.Fatal("invalid focus accepted")
	}
	// Catalog builds stably, omits body, skips oversize items, and stays intact when disabled.
	hero := presentationLoreFixture(t, workspace, "hero")
	if _, err := lore.NewStore(workspace).MutateMaterial("hero", lore.MaterialMutation{Op: "update", AssetID: hero.ID, Description: strings.Repeat("x", presentationContextMaxBytes)}); err != nil {
		t.Fatal(err)
	}
	catalog := buildPresentationContext(workspace, nil, nil, nil, "station")
	if len(catalog.Content) > presentationContextMaxBytes || !catalog.Truncated || !strings.Contains(catalog.Content, mat.ID) || strings.Contains(catalog.Content, "Full lore body") {
		t.Fatalf("unexpected presentation catalog: len=%d truncated=%v", len(catalog.Content), catalog.Truncated)
	}
	if disabled := buildPresentationContext(workspace, &interactive.StoryPresentationSettings{}, nil, nil, "station"); !strings.Contains(disabled.Content, "All layers are disabled") {
		t.Fatalf("disabled catalog unexpected: %s", disabled.Content)
	}

	// Lore removal does not break committed turns or unrelated settings toggles; invalid default fails.
	if _, err := lore.NewStore(workspace).MutateMaterial("station", lore.MaterialMutation{Op: "remove", AssetID: mat.ID}); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(workspace, filepath.FromSlash(mat.Path)))
	settings.DefaultBackground.AssetID = "missing"
	if _, err := store.UpdateStory(story.ID, interactive.UpdateStoryRequest{PresentationSettings: settings}); !errors.Is(err, interactive.ErrDefaultBackground) {
		t.Fatalf("expected ErrDefaultBackground, got %v", err)
	}
	_ = store.Close()
	reopened := interactive.NewStore(workspace)
	defer reopened.Close()
	if after, err := reopened.Snapshot(story.ID, "main"); err != nil || after.CurrentTurn.TurnResult.Presentation.Background.Focus.X != 0.3 {
		t.Fatalf("reopened focus lost: %+v %v", after.CurrentTurn, err)
	}
}

func TestHostStageSelectionRunsOnceAfterReadyAndSurvivesColdReplay(t *testing.T) {
	for _, fail := range []bool{false, true} {
		name := "decision"
		if fail {
			name = "unavailable-fallback"
		}
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/systemone" {
					http.Error(w, "offline", 400)
					return
				}
				calls.Add(1)
				if fail {
					http.Error(w, "offline", 503)
					return
				}
				var req struct {
					State     struct{ Narrative string `json:"completed_prose"` } `json:"state"`
					Questions map[string]decision.Question                       `json:"questions"`
				}
				_ = json.NewDecoder(r.Body).Decode(&req)
				choice := ""
				for k, desc := range req.Questions["background"].Criteria {
					if strings.Contains(desc, "target") {
						choice = k
						break
					}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"answers": map[string]any{"background": map[string]any{
					"type": "choice", "choice": choice, "confidence": .99, "probabilities": map[string]float64{choice: 1},
				}}})
			}))
			defer srv.Close()

			workspace := t.TempDir()
			parent := presentationLoreFixture(t, workspace, "parent")
			target := presentationLoreFixture(t, workspace, "target")
			store := interactive.NewStore(workspace)
			story, err := store.CreateStory(interactive.CreateStoryRequest{
				Title: "Decision stage", PlanningMode: interactive.StoryPlanningModeDisabled,
				PresentationSettings: &interactive.StoryPresentationSettings{Background: true, DefaultBackground: &interactive.PresentationMaterial{ItemID: "parent", AssetID: parent.ID}},
			})
			if err != nil {
				t.Fatal(err)
			}
			cfg := &config.Config{
				Workspace: workspace,
				Decision: &config.DecisionSettings{
					Enabled: true, DefaultProfileID: "test", GamePresentation: true,
					Endpoints: []config.DecisionEndpointSettings{{ID: "local", Endpoint: srv.URL + "/v1/systemone"}},
					Profiles:  []config.DecisionProfileSettings{{ID: "test", EndpointID: "local", Model: "test"}},
				},
				ModelEndpoints: []config.ModelEndpointSettings{{ID: "test", Provider: "openai-compatible", Protocol: "openai-chat-completions", BaseURL: srv.URL + "/v1", APIKey: "test"}},
				ModelProfiles:  []config.ModelProfileSettings{{ID: "test", EndpointID: "test", Model: "test"}},
				AgentModels:    config.AgentModelSettings{Default: config.AgentModelOverride{ProfileID: "test"}},
			}
			c := NewConversation(store, t.TempDir(), workspace, story.ID, "main", "Travel", 800, cfg)
			bindInteractiveCycleForTest(t, c)
			msgs, err := assembleAndCommitInteractiveContextForTest(c, "Travel", "Travel")
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range msgs {
				if strings.Contains(m.Content, "Enabled Lore media catalog") {
					t.Fatal("host selection must not inject media catalog into narrative prompt")
				}
			}
			_ = c.AcceptNarrativeCandidate(t.Context(), "We arrive at the target.")
			if r, err := c.SubmitTurnResult(t.Context(), interactive.DecodeInteractiveTurnSubmissionInput(gameStateArgs)); err != nil || r.Ready || calls.Load() != 0 {
				t.Fatalf("selection ran before ready: %+v %v calls=%d", r, err, calls.Load())
			}
			complete := interactive.DecodeInteractiveTurnSubmissionInput(`{"choices":["Enter","Observe","Listen","Inspect","Wait"],"presentation":{"background":null}}`)
			if r, err := c.SubmitTurnResult(t.Context(), complete); err != nil || !r.Ready || calls.Load() != 1 {
				t.Fatalf("final selection = %+v %v calls=%d", r, err, calls.Load())
			}
			if _, err := c.SubmitTurnResult(t.Context(), complete); err != nil || calls.Load() != 1 {
				t.Fatal("duplicate submission reran selection")
			}
			if err := commitInteractiveAssistantForTest(t, c, "We arrive at the target.", ""); err != nil {
				t.Fatal(err)
			}
			_ = store.Close()
			reopened := interactive.NewStore(workspace)
			defer reopened.Close()
			snap, _ := reopened.Snapshot(story.ID, "main")
			wantID := target.ID
			if fail {
				wantID = parent.ID
			}
			if stage := snap.CurrentTurn.TurnResult.Presentation; stage == nil || stage.Background == nil || stage.Background.AssetID != wantID {
				t.Fatalf("selected/fallback stage lost: %+v want=%s", stage, wantID)
			}
			_ = fmt.Sprintf("verified %s", wantID)
		})
	}
}
