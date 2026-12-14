package platform

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"denova/config"
	"github.com/google/uuid"
)

type stubStoryHost struct {
	mu      sync.Mutex
	records map[string]StoryRecord
	bound   []Instance
	scene   struct {
		scope            Scope
		turnID, revision string
		calls            int
	}
	presetsCalls int
	pacingChars  int
	streamEvents []StoryStreamEvent
}

func (h *stubStoryHost) Instances(context.Context) ([]Instance, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]Instance{}, h.bound...), nil
}
func (h *stubStoryHost) Bind(_ context.Context, inst Instance, _ StoryBindingOptions) (Instance, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	inst.StoryID = "story-" + uuid.NewString()[:8]
	h.bound = append(h.bound, inst)
	return inst, nil
}
func (h *stubStoryHost) SaveBinding(context.Context, Instance) error   { return nil }
func (h *stubStoryHost) RemoveBinding(context.Context, Instance) error { return nil }
func (h *stubStoryHost) Export(context.Context, Instance, io.Writer) error {
	return nil
}
func (h *stubStoryHost) StopRuntime(context.Context, Scope) error { return nil }
func (h *stubStoryHost) Snapshot(_ context.Context, s Scope) (StorySnapshot, error) {
	return StorySnapshot{StoryID: s.StoryID, BranchID: "main", Status: "idle", State: map[string]any{}}, nil
}
func (h *stubStoryHost) State(_ context.Context, s Scope, turnID string) (StoryState, error) {
	return StoryState{StoryID: s.StoryID, BranchID: s.BranchID, TurnID: turnID, State: map[string]any{}}, nil
}
func (h *stubStoryHost) Scene(_ context.Context, s Scope, turnID, rev string) (StoryScene, error) {
	h.scene.scope, h.scene.turnID, h.scene.revision = s, turnID, rev
	h.scene.calls++
	return StoryScene{Turn: StoryTurn{ID: turnID, Revision: rev}, State: StoryState{StoryID: s.StoryID, BranchID: s.BranchID, TurnID: turnID, SourceRevision: rev}}, nil
}
func (h *stubStoryHost) Presets(context.Context, Scope) ([]StoryPreset, error) {
	h.presetsCalls++
	return []StoryPreset{{Kind: "events", ID: "e1", Name: "E"}}, nil
}
func (h *stubStoryHost) ImportPreset(_ context.Context, _ Scope, in StoryPresetImport) (StoryPreset, error) {
	return StoryPreset{Kind: in.Kind, ID: "imported-1", Name: in.Name}, nil
}
func (h *stubStoryHost) Configure(_ context.Context, s Scope, _ StoryConfiguration) (StorySnapshot, error) {
	return StorySnapshot{StoryID: s.StoryID, BranchID: "main"}, nil
}
func (h *stubStoryHost) Tune(_ context.Context, s Scope, in StoryPacing) (StorySnapshot, error) {
	h.pacingChars = in.ReplyTargetChars
	return StorySnapshot{StoryID: s.StoryID, Configuration: StoryConfiguration{ReplyTargetChars: in.ReplyTargetChars}}, nil
}
func (h *stubStoryHost) Stream(_ context.Context, _ Scope, _ string, emit func(StoryStreamEvent) error) error {
	for _, ev := range h.streamEvents {
		if err := emit(ev); err != nil {
			return err
		}
	}
	return nil
}
func (h *stubStoryHost) History(context.Context, Scope, string, int) (StoryHistory, error) {
	return StoryHistory{Turns: []StoryTurn{}}, nil
}
func (h *stubStoryHost) Command(_ context.Context, s Scope, _ StoryCommand) (StorySnapshot, error) {
	return StorySnapshot{StoryID: s.StoryID}, nil
}
func (h *stubStoryHost) ReadRecord(_ context.Context, _ Scope, owner string, req StoryRecordRequest) (StoryRecord, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.records[owner+"/"+req.Key], nil
}
func (h *stubStoryHost) WriteRecord(_ context.Context, _ Scope, owner string, req StoryRecordRequest) (StoryRecord, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.records == nil {
		h.records = map[string]StoryRecord{}
	}
	key := owner + "/" + req.Key
	cur := h.records[key]
	if cur.Revision != req.ExpectedRevision {
		return StoryRecord{}, failure("DOCUMENT_CONFLICT", "revision mismatch")
	}
	next := StoryRecord{Revision: cur.Revision + 1, SchemaVersion: req.SchemaVersion, Value: req.Value}
	h.records[key] = next
	return next, nil
}

func TestStoryRoutesSceneStreamAndRuntimeInstanceCreation(t *testing.T) {
	ctx := context.Background()
	m, projectID := testManager(t)
	host := &stubStoryHost{streamEvents: []StoryStreamEvent{{Kind: "reset"}, {Kind: "activity", Phase: "writing"}, {Kind: "delta", Text: "hi"}, {Kind: "settled"}}}
	m.ConfigureStories(host)

	// Scene exact address validation + OpenAPI required parameters
	caller := &activation{grants: []string{"stories.read"}, context: RuntimeContext{Scope: Scope{Kind: "game-instance", ProjectID: projectID, StoryID: "s1", InstanceID: "i1"}}}
	rt := &Runtime{manager: m, owner: caller}
	callScene := func(q string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		rt.serveStory(w, httptest.NewRequest("GET", "http://localhost/story/scene?"+q, nil), caller, "/story/scene")
		return w
	}
	validQ := "branchId=main&turnId=t1&sourceRevision=r1"
	if w := callScene(validQ + "&storyId=other"); w.Code != 200 || host.scene.scope.StoryID != "s1" {
		t.Fatalf("scene valid call: %d %s", w.Code, w.Body.String())
	}
	for _, badQ := range []string{"", "branchId=main&turnId=t1", validQ + "&turnId=t2", "branchId=%20main&turnId=t1&sourceRevision=r1"} {
		if w := callScene(badQ); w.Code != 400 {
			t.Fatalf("ambiguous scene query %q returned %d", badQ, w.Code)
		}
	}
	op := OpenAPI()["paths"].(map[string]any)["/story/scene"].(map[string]any)["get"].(map[string]any)
	for _, p := range op["parameters"].([]map[string]any) {
		if p["required"] != true {
			t.Fatalf("scene param optional in OpenAPI: %+v", p)
		}
	}

	// Install & open a Story-backed game to test full HTTP /story/* + /story/instances receipts
	src := t.TempDir()
	for name, content := range map[string]string{
		"index.html": "<p>Story</p>", "en.json": `{"writer":"Writer"}`, "zh.json": `{"writer":"作者"}`,
		"denova.game.json": `{"manifestVersion":1,"id":"test.story-game","version":"1.0.0","apiMajor":1,"minHostVersion":"0.6.0","name":{"zh-CN":"故事","en-US":"Story"},"locales":{"en-US":"en.json","zh-CN":"zh.json"},"permissions":{"required":["stories.read","stories.write"],"optional":[]},"modelSlots":[{"id":"writer","titleKey":"writer","kind":"text","required":false}],"views":[{"id":"stage","source":{"kind":"static","path":"index.html"}}],"game":{"viewId":"stage","storage":{"kind":"story","saveFormat":"v1"},"story":{"modelSlot":"writer"}}}`,
	} {
		_ = os.WriteFile(filepath.Join(src, name), []byte(content), 0o600)
	}
	cand, err := m.PreviewDirectory(Game, src)
	if err != nil {
		t.Fatal(err)
	}
	rel := testInstall(t, m, cand)
	inst, err := m.CreateInstance(CreateInstance{GameID: rel.Manifest.ID, ReleaseID: rel.Ref.ReleaseID, ProjectID: projectID, Title: "Main"})
	if err != nil {
		t.Fatal(err)
	}
	open, err := m.OpenInstance(ctx, inst.ID, OpenOptions{ParentOrigin: "http://127.0.0.1:15173"})
	if err != nil {
		t.Fatal(err)
	}
	if status, _ := testRequest(t, open.Connection, "GET", "/story", "", nil); status != 200 {
		t.Fatalf("GET /story: %d", status)
	}
	if status, _ := testRequest(t, open.Connection, "PUT", "/story/pacing", "", StoryPacing{ReplyTargetChars: 1500}); status != 200 || host.pacingChars != 1500 {
		t.Fatalf("PUT /story/pacing: %d chars=%d", status, host.pacingChars)
	}
	if status, _ := testRequest(t, open.Connection, "POST", "/story/presets/import", "", StoryPresetImport{Kind: "events", Name: "Pack", Content: json.RawMessage(`[]`)}); status != 200 {
		t.Fatalf("POST /story/presets/import: %d", status)
	}
	// Stream without includeActivity omits activity events, with includeActivity includes them
	if status, raw := testRequest(t, open.Connection, "GET", "/story/events?operationId=op1", "", nil); status != 200 || strings.Contains(string(raw), `"activity"`) || !strings.Contains(string(raw), `"delta"`) {
		t.Fatalf("stream default: %d %s", status, raw)
	}
	if status, raw := testRequest(t, open.Connection, "GET", "/story/events?operationId=op1&includeActivity=true", "", nil); status != 200 || !strings.Contains(string(raw), `"activity"`) {
		t.Fatalf("stream activity: %d %s", status, raw)
	}
	// /story/instances creation, idempotent replay, conflict on changed input
	in := createStoryInput{CommandID: "c1", Title: "Play 2", Setup: map[string]any{}}
	status, raw1 := testRequest(t, open.Connection, "POST", "/story/instances", "", in)
	if status != 201 {
		t.Fatalf("create story instance: %d %s", status, raw1)
	}
	status, raw2 := testRequest(t, open.Connection, "POST", "/story/instances", "", in)
	if status != 200 || string(raw1) != string(raw2) {
		t.Fatalf("replay story instance: %d %s vs %s", status, raw1, raw2)
	}
	in.Title = "Different"
	if status, _ := testRequest(t, open.Connection, "POST", "/story/instances", "", in); status != 409 {
		t.Fatalf("conflicting story instance status = %d", status)
	}
}

func TestPluginPagesContributionsAndProjectConfigPreservation(t *testing.T) {
	ctx := context.Background()
	m, projectID := testManager(t)
	_, layout, _ := m.registry.Resolve(projectID, true)
	// Seed an unrelated setting in project config and verify SaveProjectConfiguration preserves it
	_ = config.WriteSettingsFile(layout.ConfigPath(), config.Settings{OpenAIModel: "keep-me"})

	src := t.TempDir()
	for name, content := range map[string]string{
		"index.html": "<p>Page</p>",
		"en.json":    `{"page":"Studio","panel":"Notes","cmd":"Open Notes"}`,
		"zh.json":    `{"page":"工作室","panel":"笔记","cmd":"打开笔记"}`,
		"denova.plugin.json": `{
			"manifestVersion":1,"id":"test.ui-plug","version":"1.0.0","apiMajor":1,"minHostVersion":"0.6.0",
			"name":{"zh-CN":"界面插件","en-US":"UI Plugin"},
			"locales":{"en-US":"en.json","zh-CN":"zh.json"},
			"permissions":{"required":["pluginData"],"optional":[]},
			"views":[{"id":"main","source":{"kind":"static","path":"index.html"}}],
			"contributes":{
				"pages":[{"id":"studio","titleKey":"page","viewId":"main","agent":{"instructions":"Guide the user."}}],
				"panels":[{"id":"notes","titleKey":"panel","contexts":["writing"],"viewId":"main"}],
				"commands":[{"id":"open-notes","titleKey":"cmd","contexts":["writing"],"target":{"kind":"panel","id":"notes"}}]
			}
		}`,
	} {
		_ = os.WriteFile(filepath.Join(src, name), []byte(content), 0o600)
	}
	cand, err := m.PreviewDirectory(Plugin, src)
	if err != nil {
		t.Fatal(err)
	}
	rel := testInstall(t, m, cand)
	pages, err := m.PluginPages()
	if err != nil || len(pages) != 1 || pages[0].ID != "studio" || !pages[0].Agent {
		t.Fatalf("PluginPages = %+v %v", pages, err)
	}
	if instr, err := m.PageInstructions(projectID, rel.Manifest.ID, "studio"); err != nil || instr != "Guide the user." {
		t.Fatalf("PageInstructions = %q %v", instr, err)
	}
	projs, err := m.ProjectPlugins(projectID, ContextWriting, "en-US")
	if err != nil || len(projs) != 1 || len(projs[0].Actions) != 2 {
		t.Fatalf("ProjectPlugins = %+v %v", projs, err)
	}
	cid := uuid.NewString()
	opened, err := m.OpenPluginAction(ctx, OpenPluginAction{
		ReleaseID: rel.Ref.ReleaseID, PluginID: rel.Manifest.ID, ProjectID: projectID,
		Context: ContextWriting, Kind: "command", ActionID: "open-notes", ConsumerID: cid,
		OpenOptions: OpenOptions{ParentOrigin: "http://127.0.0.1:15173"},
	})
	if err != nil || !strings.HasSuffix(opened.ViewURL, "/views/main/") {
		t.Fatalf("OpenPluginAction: %+v %v", opened, err)
	}
	// Static view rejects POST
	if status, _ := testRequest(t, Connection{BaseURL: opened.ViewURL}, http.MethodPost, "", "", nil); status != 403 {
		t.Fatalf("static view allowed POST: %d", status)
	}
	// Disabling plugin in ProjectConfiguration stops active runtime & preserves DefaultModel
	pCfg, err := m.ProjectConfiguration(projectID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.SaveProjectConfiguration(ctx, projectID, ProjectConfigurationInput{
		ExpectedRevision: pCfg.Revision,
		Extensions:       config.ExtensionSettings{DisabledPlugins: []string{rel.Manifest.ID}, Models: map[string]string{}},
	}); err != nil {
		t.Fatal(err)
	}
	if len(m.RuntimeSnapshots()) != 0 {
		t.Fatalf("disabled plugin runtime remained active")
	}
	if _, err := m.PageInstructions(projectID, rel.Manifest.ID, "studio"); err == nil {
		t.Fatal("disabled plugin returned page instructions")
	}
	if raw, _ := os.ReadFile(layout.ConfigPath()); !strings.Contains(string(raw), "keep-me") {
		t.Fatalf("SaveProjectConfiguration clobbered unrelated settings: %s", raw)
	}
}
