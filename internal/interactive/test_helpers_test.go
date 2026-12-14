package interactive

import (
	"os"
	"path/filepath"
	"testing"

	interactivestate "denova/internal/interactive/state"
	"denova/internal/presetlayout"
)

func floatPtr(v float64) *float64 { return &v }
func boolPtr(v bool) *bool        { return &v }
func strPtr(v string) *string     { return &v }
func intPtr(v int) *int           { return &v }

func fiveChoices(prefix string) []string {
	return []string{prefix + " 1", prefix + " 2", prefix + " 3", prefix + " 4", prefix + " 5"}
}

func newTestStore(t *testing.T) *Store {
	t.Helper()
	store := NewStore(t.TempDir())
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func newTestStoreWithNovaDir(t *testing.T) (*Store, string) {
	t.Helper()
	novaDir := t.TempDir()
	store := NewStoreWithNovaDir(t.TempDir(), novaDir)
	t.Cleanup(func() { _ = store.Close() })
	return store, novaDir
}

func createTestStory(t *testing.T, store *Store, req CreateStoryRequest) StorySummary {
	t.Helper()
	if req.Title == "" && req.Origin == "" {
		req.Title = "Test Story"
	}
	st, err := store.CreateStory(req)
	if err != nil {
		t.Fatalf("CreateStory failed: %v", err)
	}
	return st
}

func appendSimpleTurn(t *testing.T, store *Store, storyID, branchID, user, narrative string) TurnEvent {
	t.Helper()
	turn, err := store.AppendTurn(storyID, AppendTurnRequest{BranchID: branchID, User: user, Narrative: narrative})
	if err != nil {
		t.Fatalf("AppendTurn(%q) failed: %v", user, err)
	}
	return turn
}

func commitCycleInput(t *testing.T, store *Store, storyID, branchID string, id DomainCommitIdentity, text string) PlayerInputReceipt {
	t.Helper()
	intent, err := NewPlayerInputIntent(id, branchID, text)
	if err != nil {
		t.Fatalf("NewPlayerInputIntent failed: %v", err)
	}
	receipt, err := store.CommitPlayerInput(storyID, intent)
	if err != nil {
		t.Fatalf("CommitPlayerInput failed: %v", err)
	}
	return receipt
}

func testActorStateSystem() StoryDirectorActorStateSystem {
	return normalizeActorStateSystem(StoryDirectorActorStateSystem{
		Templates: []ActorStateTemplate{
			{
				ID: DefaultActorID, Name: "Protagonist",
				Fields: []ActorStateField{
					{Name: "hp", Type: "number", Default: 100.0, Min: floatPtr(0), Max: floatPtr(100)},
					{Name: "energy", Type: "number", Default: 10.0, Min: floatPtr(0), MaxField: "energy_max"},
					{Name: "energy_max", Type: "number", Default: 20.0, Min: floatPtr(1)},
					{Name: "status", Type: "enum", Options: []string{"calm", "alert", "wounded"}, Default: "calm"},
					{Name: "flag", Type: "bool", Default: false},
					{Name: "note", Type: "string", Default: ""},
					{Name: "tags", Type: "list", Default: []any{}},
					{Name: "bag", Type: "object", Default: map[string]any{}},
				},
			},
			{
				ID: "npc", Name: "NPC",
				Fields: []ActorStateField{
					{Name: "hp", Type: "number", Default: 50.0, Min: floatPtr(0), Max: floatPtr(100)},
					{Name: "mood", Type: "string", Default: "neutral"},
					{Name: "trust", Type: "number", Default: 10.0, Min: floatPtr(-100), Max: floatPtr(100)},
					{Name: "traits_map", Type: "object", Default: map[string]any{}},
				},
			},
			{
				ID: ActorStateStoryContextTemplateID, Name: "Story Context",
				Fields: []ActorStateField{
					{Name: storyContextCurrentLocationField, Type: "string", Default: ""},
					{Name: storyContextCurrentEventField, Type: "string", Default: ""},
				},
			},
		},
		InitialActors: []ActorStateInitialActor{
			{ID: DefaultActorID, Name: "Hero", TemplateID: DefaultActorID, Role: "protagonist"},
			{ID: DefaultStoryContextActorID, Name: "Story", TemplateID: ActorStateStoryContextTemplateID, Role: "story_context"},
		},
	})
}

func writeTestAsset(t *testing.T, root, rel string, data []byte) string {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return full
}

func assertPresetDirExists(t *testing.T, novaDir string) {
	t.Helper()
	if _, err := os.Stat(presetlayout.GamePlanning(novaDir)); err != nil {
		t.Fatalf("expected preset dir: %v", err)
	}
}

func setOp(path string, val any) interactivestate.Op {
	return interactivestate.Op{Op: "set", Path: path, Value: val}
}
