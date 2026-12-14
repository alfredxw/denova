package interactive

import (
	"testing"

	interactivestate "denova/internal/interactive/state"
)

func floatPtr(v float64) *float64 { return &v }
func strPtr(v string) *string     { return &v }
func intPtr(v int) *int           { return &v }

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func ok[T any](v T, err error) func(testing.TB) T {
	return func(t testing.TB) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func mustSnapshot(t testing.TB, store *Store, storyID, branchID string) Snapshot {
	t.Helper()
	return ok(store.Snapshot(storyID, branchID))(t)
}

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
	return ok(store.CreateStory(req))(t)
}

func appendSimpleTurn(t *testing.T, store *Store, storyID, branchID, user, narrative string) TurnEvent {
	t.Helper()
	return ok(store.AppendTurn(storyID, AppendTurnRequest{BranchID: branchID, User: user, Narrative: narrative}))(t)
}

func commitCycleInput(t *testing.T, store *Store, storyID, branchID string, id DomainCommitIdentity, text string) PlayerInputReceipt {
	t.Helper()
	return ok(store.CommitPlayerInput(storyID, ok(NewPlayerInputIntent(id, branchID, text))(t)))(t)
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

func setOp(path string, val any) interactivestate.Op {
	return interactivestate.Op{Op: "set", Path: path, Value: val}
}
