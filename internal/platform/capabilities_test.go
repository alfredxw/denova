package platform

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"denova/config"
	productagents "denova/internal/agents"
	"denova/internal/agents/canonicalstore"
	"denova/internal/agents/prompts"
	"github.com/alfredxw/denova/agent"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentmodel "github.com/alfredxw/denova/agent/model"
	agentstream "github.com/alfredxw/denova/agent/model/stream"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	agenttool "github.com/alfredxw/denova/agent/tool"
	"github.com/google/uuid"
)

type testChatModel func(context.Context, []*agentschema.Message, ...agentmodel.ModelOption) (*agentschema.Message, error)

func (f testChatModel) Generate(ctx context.Context, in []*agentschema.Message, opts ...agentmodel.ModelOption) (*agentschema.Message, error) {
	return f(ctx, in, opts...)
}
func (f testChatModel) Stream(ctx context.Context, in []*agentschema.Message, opts ...agentmodel.ModelOption) (*agentstream.StreamReader[*agentschema.Message], error) {
	msg, err := f(ctx, in, opts...)
	return agentstream.StreamReaderFromArray([]*agentschema.Message{msg}), err
}

type resourceTestHost struct {
	project, profile string
	items            []LibraryItem
	image            []byte
	calls            atomic.Int32
	blocking         bool
	entered          chan struct{}
	requests         chan ImageRequest
	files            map[string]FileSnapshot
	assets           map[string][]byte
}

func (h *resourceTestHost) wrongProj(p string) error {
	if p != h.project {
		return failure("PERMISSION_DENIED", "Wrong Project")
	}
	return nil
}
func (h *resourceTestHost) ImageModels(ctx context.Context, p string) ([]ImageModel, error) {
	return []ImageModel{{ID: h.profile, Name: "Test image", ImageInput: true}}, firstErr(h.wrongProj(p), ctx.Err())
}
func (h *resourceTestHost) LibraryCategories(ctx context.Context, p string) ([]LibraryCategory, error) {
	return []LibraryCategory{{ID: "character", Name: "Character"}, {ID: "custom", Name: "Abilities"}}, firstErr(h.wrongProj(p), ctx.Err())
}
func (h *resourceTestHost) LibraryItems(ctx context.Context, p string) ([]LibraryItem, error) {
	return h.items, firstErr(h.wrongProj(p), ctx.Err())
}
func (h *resourceTestHost) WriteLibraryItem(_ context.Context, p string, in LibraryWrite) (LibraryItem, error) {
	in.Item.UpdatedAt = "rev-1"
	return in.Item, h.wrongProj(p)
}
func (h *resourceTestHost) ReadAsset(ctx context.Context, p, name string) ([]byte, error) {
	if p != h.project || name != "assets/portrait.png" {
		return nil, failure("NOT_FOUND", "Unknown asset")
	}
	return h.image, ctx.Err()
}
func (h *resourceTestHost) ReadProjectAsset(_ context.Context, p, name string) ([]byte, error) {
	if p != h.project || h.assets[name] == nil {
		return nil, failure("NOT_FOUND", "Unknown asset")
	}
	return h.assets[name], nil
}
func (h *resourceTestHost) ReadProjectContent(_ context.Context, p, name string) (FileSnapshot, error) {
	if err := h.wrongProj(p); err != nil {
		return FileSnapshot{}, err
	}
	if snap, ok := h.files[name]; ok {
		return snap, nil
	}
	return FileSnapshot{}, os.ErrNotExist
}
func (h *resourceTestHost) SaveProjectContent(_ context.Context, p string, in ContentDocument) (string, error) {
	if err := h.wrongProj(p); err != nil {
		return "", err
	}
	if h.files == nil {
		h.files = map[string]FileSnapshot{}
	}
	rev := "rev-" + stableID(in.Content)[:8]
	h.files[in.Path] = FileSnapshot{Content: in.Content, Revision: rev}
	return rev, nil
}
func (h *resourceTestHost) CreateProjectAsset(_ context.Context, p, name string, data []byte) error {
	if err := h.wrongProj(p); err != nil {
		return err
	}
	if h.assets == nil {
		h.assets = map[string][]byte{}
	}
	h.assets[name] = data
	return nil
}
func (h *resourceTestHost) GenerateImage(ctx context.Context, p, profile string, input ImageRequest) (ImageBytes, error) {
	h.calls.Add(1)
	if p != h.project || profile != h.profile {
		return ImageBytes{}, failure("PERMISSION_DENIED", "Unexpected Project or model binding")
	}
	if h.requests != nil {
		h.requests <- input
	}
	if h.entered != nil {
		close(h.entered)
	}
	if h.blocking {
		<-ctx.Done()
		return ImageBytes{}, ctx.Err()
	}
	return ImageBytes{Data: h.image, RevisedPrompt: "A test image"}, nil
}

func firstErr(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

type stubStoryHost struct {
	mu           sync.Mutex
	records      map[string]StoryRecord
	bound        []Instance
	sceneScope   Scope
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
func (*stubStoryHost) SaveBinding(context.Context, Instance) error       { return nil }
func (*stubStoryHost) RemoveBinding(context.Context, Instance) error     { return nil }
func (*stubStoryHost) Export(context.Context, Instance, io.Writer) error { return nil }
func (*stubStoryHost) StopRuntime(context.Context, Scope) error          { return nil }
func (*stubStoryHost) Snapshot(_ context.Context, s Scope) (StorySnapshot, error) {
	return StorySnapshot{StoryID: s.StoryID, BranchID: "main", Status: "idle", State: map[string]any{}}, nil
}
func (*stubStoryHost) State(_ context.Context, s Scope, turnID string) (StoryState, error) {
	return StoryState{StoryID: s.StoryID, BranchID: s.BranchID, TurnID: turnID, State: map[string]any{}}, nil
}
func (h *stubStoryHost) Scene(_ context.Context, s Scope, turnID, rev string) (StoryScene, error) {
	h.sceneScope = s
	return StoryScene{Turn: StoryTurn{ID: turnID, Revision: rev}, State: StoryState{StoryID: s.StoryID, BranchID: s.BranchID, TurnID: turnID, SourceRevision: rev}}, nil
}
func (*stubStoryHost) Presets(context.Context, Scope) ([]StoryPreset, error) {
	return []StoryPreset{{Kind: "events", ID: "e1", Name: "E"}}, nil
}
func (*stubStoryHost) ImportPreset(_ context.Context, _ Scope, in StoryPresetImport) (StoryPreset, error) {
	return StoryPreset{Kind: in.Kind, ID: "imported-1", Name: in.Name}, nil
}
func (*stubStoryHost) Configure(_ context.Context, s Scope, _ StoryConfiguration) (StorySnapshot, error) {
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
func (*stubStoryHost) History(context.Context, Scope, string, int) (StoryHistory, error) {
	return StoryHistory{Turns: []StoryTurn{}}, nil
}
func (*stubStoryHost) Command(_ context.Context, s Scope, _ StoryCommand) (StorySnapshot, error) {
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
	if h.records[key].Revision != req.ExpectedRevision {
		return StoryRecord{}, failure("DOCUMENT_CONFLICT", "revision mismatch")
	}
	next := StoryRecord{Revision: h.records[key].Revision + 1, SchemaVersion: req.SchemaVersion, Value: req.Value}
	h.records[key] = next
	return next, nil
}

func openResourceGame(t *testing.T, m *Manager, projectID string) (Release, Instance, RuntimeSnapshot) {
	t.Helper()
	dev := testSource(t, m, projectID, "resource-game", "static", "test.resources", Game)
	patchManifest(t, m, projectID, "resource-game", Game, func(mf *Manifest) {
		mf.Permissions.Required = []string{"library.read", "library.write", "assets.read", "assets.write", "images.generate"}
		mf.ModelSlots = []ModelSlot{{ID: "art", TitleKey: "writer", Kind: "image", Required: true}}
	})
	rel := testInstall(t, m, must(m.CheckDevelopment(dev.ID))(t))
	inst := must(m.CreateInstance(CreateInstance{GameID: rel.Manifest.ID, ReleaseID: rel.Ref.ReleaseID, ProjectID: projectID, Title: "Resource game", Models: map[string]string{"local:art": "test-image"}}))(t)
	return rel, inst, must(m.OpenInstance(context.Background(), inst.ID, OpenOptions{ParentOrigin: "http://127.0.0.1:15173"}))(t)
}

func awaitImage(t *testing.T, conn Connection, command string) ImageResult {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		if res := testJSON[ImageResult](t, conn, "GET", "/images/generations/"+command, nil, 200); res.Status != "running" {
			return res
		}
	}
	t.Fatal("image generation did not settle")
	return ImageResult{}
}

func pluginTestConfig(t *testing.T, m *Manager, projectID string) *config.Config {
	t.Helper()
	_, layout, err := m.registry.Resolve(projectID, true)
	mustDo(t, err)
	disabled := config.AgentToolOverride{}
	for _, item := range config.AgentToolCapabilityCatalogForGOOS("") {
		disabled[item.Capability] = false
	}
	return &config.Config{
		ProjectID: projectID, Workspace: layout.ContentRoot, ProjectStoreDir: layout.StoreRoot, DenovaDir: m.root,
		OpenAIModel: "test-model", OpenAIBaseURL: "https://example.invalid",
		AgentApprovalMode: config.AgentApprovalAsk, AgentPluginScope: config.AgentPluginScope{SessionID: "writing"},
		AgentTools: config.AgentToolSettings{Default: disabled},
	}
}

func TestAgentSessionsReplayCancelAndEvents(t *testing.T) {
	ctx := context.Background()
	m, projectID := testManager(t)
	m.ConfigureAgents(must(canonicalstore.New(m.root, m.registry))(t), func(context.Context, string) (agentmodel.BaseChatModel, agentschema.CapabilityIdentity, error) {
		return testChatModel(func(context.Context, []*agentschema.Message, ...agentmodel.ModelOption) (*agentschema.Message, error) {
			return agentschema.AssistantMessage("Hello writer", nil), nil
		}), agentschema.CapabilityIdentity{Kind: "test", Version: 1, ConfigHash: "h1"}, nil
	})
	rel := testInstall(t, m, testCandidate(t, m, projectID, "agent", "test.agent", Game))
	inst := must(m.CreateInstance(CreateInstance{GameID: rel.Manifest.ID, ReleaseID: rel.Ref.ReleaseID, ProjectID: projectID, Title: "Agent", Models: map[string]string{"local:writer": "p1"}}))(t)
	open := must(m.OpenInstance(ctx, inst.ID, OpenOptions{ParentOrigin: "http://127.0.0.1:15173"}))(t)

	if raw := expectStatus(t, open.Connection, "GET", "/agents/definitions", "", nil, 200); !strings.Contains(string(raw), "local:character") {
		t.Fatalf("definitions: %s", raw)
	}
	sess := testJSON[AgentSession](t, open.Connection, "POST", "/agents/sessions", EnsureAgentSession{ProjectID: projectID, Definition: "local:character", Key: "hero"}, 201)
	expectStatus(t, open.Connection, "POST", "/agents/sessions", "", EnsureAgentSession{ProjectID: projectID, Definition: "local:character", Key: "hero"}, 200)
	accepted := testJSON[RunResult](t, open.Connection, "POST", "/agents/sessions/"+sess.Ref.SessionID+"/runs", map[string]any{"commandId": "cmd-1", "input": map[string]any{"text": "Greet me"}}, 202)
	var final RunResult
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if final = testJSON[RunResult](t, open.Connection, "GET", "/agents/runs/"+accepted.Run.RunID, nil, 200); final.Status == "completed" {
			break
		}
	}
	if final.Status != "completed" || final.Text != "Hello writer" || final.Completion == nil {
		t.Fatalf("run did not complete: %+v", final)
	}
	expectStatus(t, open.Connection, "POST", "/agents/sessions/"+sess.Ref.SessionID+"/runs", "", map[string]any{"commandId": "cmd-1", "input": map[string]any{"text": "Different"}}, 409)
	for _, route := range []string{"/agents/sessions/" + sess.Ref.SessionID + "/runs?commandId=cmd-1", "/agents/sessions/" + sess.Ref.SessionID + "/history"} {
		if raw := expectStatus(t, open.Connection, "GET", route, "", nil, 200); !strings.Contains(string(raw), "Hello writer") {
			t.Fatalf("%s: %s", route, raw)
		}
	}
	exec := &agentExecution{generation: "gen1", done: make(chan struct{})}
	exec.consume(agentevent.Event{Payload: agentevent.RunStarted{}})
	exec.consume(agentevent.Event{Payload: agentevent.InteractionRequested{Request: agentinteraction.InteractionRequest{ID: "q1", Kind: agentinteraction.InteractionAsk}}})
	close(exec.done)
	rec := httptest.NewRecorder()
	_ = serveAgentEvents(rec, httptest.NewRequest("GET", "http://localhost/events", nil), exec, exec.receipt.Result)
	if !strings.Contains(rec.Body.String(), "event: interaction") || !strings.Contains(rec.Body.String(), `"q1"`) {
		t.Fatalf("SSE omitted pending interaction: %s", rec.Body.String())
	}
}

func TestHostAgentToolsIsolationAndConsumerCancellation(t *testing.T) {
	ctx := context.Background()
	m, projectID := testManager(t)
	plugRel := testInstall(t, m, testCandidate(t, m, projectID, "tool", "test.shared-tools", Plugin))
	brokenDir := filepath.Join(m.root, "plugins", "test.broken")
	_ = os.MkdirAll(brokenDir, 0o700)
	_ = os.WriteFile(filepath.Join(brokenDir, "installed.json"), []byte("{bad"), 0o600)

	callerModel := testChatModel(func(_ context.Context, messages []*agentschema.Message, options ...agentmodel.ModelOption) (*agentschema.Message, error) {
		for i := len(messages) - 1; i >= 0; i-- {
			if messages[i].Role == agentschema.ToolRole {
				return agentschema.AssistantMessage("Used plugin: "+messages[i].Content, nil), nil
			}
		}
		for _, tool := range agentmodel.GetCommonOptions(nil, options...).Tools {
			if strings.HasPrefix(tool.Name, "plugin_") {
				return agentschema.AssistantMessage("", []agentschema.ToolCall{{ID: "c1", Type: "function", Function: agentschema.FunctionCall{Name: tool.Name, Arguments: `{"text":"A🌷中"}`}}}), nil
			}
		}
		return nil, fmt.Errorf("plugin tool missing")
	})
	for _, kind := range []string{config.AgentKindIDE, config.AgentKindGeneral, config.AgentKindInteractiveStory} {
		cfg := pluginTestConfig(t, m, projectID)
		if kind == config.AgentKindInteractiveStory {
			cfg.AgentPluginScope = config.AgentPluginScope{StoryID: "story", BranchID: "main"}
		}
		plugins := must(m.HostAgentTools(cfg, kind))(t)
		if plugins == nil {
			t.Fatalf("HostAgentTools(%s) returned nil", kind)
		}
		host := productagents.AgentHostCapabilities{PluginTools: plugins}
		runCtx, cancel := context.WithCancel(ctx)
		var def agent.Definition
		var err error
		switch kind {
		case config.AgentKindIDE:
			def, _, err = productagents.BuildDefinitionWithCompositionForHost(runCtx, cfg, nil, prompts.IDEStoryTeller{}, host)
		case config.AgentKindGeneral:
			def, _, err = productagents.BuildGeneralDefinitionWithCompositionForHost(runCtx, cfg, nil, host)
		case config.AgentKindInteractiveStory:
			def, _, err = productagents.BuildInteractiveStoryDefinitionWithCompositionForHost(runCtx, cfg, nil, prompts.InteractiveStorySystemInstructionInput{}, host)
		}
		mustDo(t, err)
		must(def.Tools.PrepareTools(runCtx, agenttool.ToolRequest{}))(t)
		if len(m.RuntimeSnapshots()) != 0 {
			cancel()
			t.Fatal("schema inspection started plugin code")
		}
		def.Model, def.ModelIdentity = callerModel, agentschema.CapabilityIdentity{Kind: "test.plugin_model", Version: 1}
		owner := must(agent.New(runCtx, def))(t)
		sess := must(owner.Session(runCtx, agentsession.Key{Namespace: "test", ID: kind}))(t)
		res, err := must(sess.Run(runCtx, agent.Input{Text: "Count characters"}))(t).Wait(runCtx)
		snap, snapErr := sess.Snapshot(runCtx)
		_ = owner.Close(ctx)
		cancel()
		if err != nil || snapErr != nil || res.Status != agentschema.ResultCompleted || len(snap.RecentRuns) == 0 || !strings.Contains(snap.RecentRuns[0].Output, `"value":3`) {
			t.Fatalf("host tool (%s) status=%v snap=%+v err=%v", kind, res.Status, snap.RecentRuns, err)
		}
	}

	_ = os.RemoveAll(brokenDir)
	imgHost := &resourceTestHost{project: projectID, profile: "img", image: resourcePNG(t), blocking: true, entered: make(chan struct{})}
	m.ConfigureResources(imgHost)
	dev := testSource(t, m, projectID, "cons-plug", "tool", "test.consumer-plug", Plugin)
	patchManifest(t, m, projectID, "cons-plug", Plugin, func(mf *Manifest) {
		mf.Permissions.Required = []string{"images.generate", "assets.read"}
		mf.Contributes.Tools, mf.Contributes.Toolsets = nil, nil
	})
	cRel, cid := testInstall(t, m, must(m.CheckDevelopment(dev.ID))(t)), uuid.NewString()
	act := must(m.ActivatePlugin(ctx, ActivatePlugin{ConsumerID: cid, PluginID: cRel.Manifest.ID, ReleaseID: cRel.Ref.ReleaseID, Scope: Scope{Kind: "project", ProjectID: projectID}, OpenOptions: OpenOptions{ParentOrigin: "http://127.0.0.1:15173"}}))(t)
	expectStatus(t, act.Connection, "POST", "/images/generations", "", ImageRequest{CommandID: "c-img", ModelID: "img", Prompt: "Sky"}, 202)
	<-imgHost.entered
	mustDo(t, m.ReleaseConsumer(ctx, act.ID, cid))

	cfg := pluginTestConfig(t, m, projectID)
	t1, _ := m.HostAgentTools(cfg, config.AgentKindIDE)
	doc, _ := m.PackageConfiguration(plugRel.Ref, "en-US")
	_, _ = m.SavePackageConfiguration(Plugin, plugRel.Manifest.ID, "en-US", ConfigurationInput{ExpectedRevision: doc.Revision, ReleaseID: plugRel.Ref.ReleaseID, Overrides: map[string]any{"enabled": true}})
	t2, _ := m.HostAgentTools(cfg, config.AgentKindIDE)
	if t1.Identity().ConfigHash == t2.Identity().ConfigHash {
		t.Fatal("host toolset identity did not change after settings update")
	}
}

func TestResourcesLibraryAssetsSharedContentAndProjectArchive(t *testing.T) {
	ctx := context.Background()
	m, projectID := testManager(t)
	pngBytes := resourcePNG(t)
	m.ConfigureResources(&resourceTestHost{
		project: projectID, profile: "test-image", image: pngBytes,
		items: []LibraryItem{
			{ID: "hero", Type: "character", Name: "Hero", Tags: []string{"lead"}, BriefDescription: "Main", Content: "Long body", Enabled: true, Image: &AssetRef{Kind: "project", Path: "assets/portrait.png"}},
			{ID: "city", Type: "location", Name: "Citadel", BriefDescription: "Fortress", Content: "Stone walls", Enabled: true},
		},
	})
	rel, _, open := openResourceGame(t, m, projectID)

	if raw := expectStatus(t, open.Connection, "GET", "/capabilities", "", nil, 200); !strings.Contains(string(raw), `"images.generate"`) {
		t.Fatalf("capabilities: %s", raw)
	}
	if page := testJSON[LibraryPage](t, open.Connection, "GET", "/library/items?limit=1&offset=0", nil, 200); page.Total != 2 || len(page.Items) != 1 || page.Items[0].Content != "" || page.NextOffset == nil {
		t.Fatalf("library page: %+v", page)
	}
	if raw := expectStatus(t, open.Connection, "GET", "/library/items/hero", "", nil, 200); !strings.Contains(string(raw), "Long body") {
		t.Fatalf("library item: %s", raw)
	}
	if raw := expectStatus(t, open.Connection, "GET", "/library/categories", "", nil, 200); !strings.Contains(string(raw), "Abilities") {
		t.Fatalf("library categories: %s", raw)
	}
	expectStatus(t, open.Connection, "POST", "/library/items", "", LibraryWrite{Item: LibraryItem{ID: "new-1", Name: "N", Type: "character", Content: "Body", Enabled: true}}, 200)
	expectStatus(t, open.Connection, "POST", "/library/items", "", LibraryWrite{Item: LibraryItem{ID: "bad/id", Name: "N", Content: "Body"}}, 400)
	if data := expectStatus(t, open.Connection, "GET", "/assets/content?kind=project&path=assets/portrait.png", "", nil, 200); !bytes.Equal(data, pngBytes) {
		t.Fatal("asset bytes mismatch")
	}
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "bad.svg"), []byte("<svg><script>alert(1)</script></svg>"), 0o600)
	if _, err := ReadRasterAsset(dir, "bad.svg"); err == nil {
		t.Fatal("active SVG accepted")
	}
	_ = os.WriteFile(filepath.Join(dir, "real.png"), pngBytes, 0o600)
	if err := os.Symlink(filepath.Join(dir, "real.png"), filepath.Join(dir, "link.png")); err == nil {
		if _, err := ReadRasterAsset(dir, "link.png"); err == nil {
			t.Fatal("symlink raster accepted")
		}
	}
	uploaded := testJSON[GeneratedImage](t, open.Connection, "POST", "/assets/upload", pngBytes, 200)
	if uploaded.Asset.Kind != "shared" {
		t.Fatalf("shared upload: %+v", uploaded)
	}
	expectStatus(t, open.Connection, "POST", "/assets/upload", "", []byte("<html>xss</html>"), 409)
	if data := expectStatus(t, open.Connection, "GET", "/assets/content?kind=shared&path="+uploaded.Asset.Path, "", nil, 200); !bytes.Equal(data, pngBytes) {
		t.Fatal("shared bytes mismatch")
	}
	if raw := expectStatus(t, open.Connection, "PUT", "/assets/document", "", ContentDocument{Path: "board.json", Content: `{"a":1}`}, 200); !strings.Contains(string(raw), "revision") {
		t.Fatalf("put shared doc: %s", raw)
	}
	if raw := expectStatus(t, open.Connection, "GET", "/assets/documents", "", nil, 200); !strings.Contains(string(raw), "board.json") {
		t.Fatalf("list shared docs: %s", raw)
	}
	var archiveBuf bytes.Buffer
	mustDo(t, m.ExportProjectPluginContent(projectID, rel.Manifest.ID, &archiveBuf))
	if m.ImportProjectPluginContent(projectID, rel.Manifest.ID, archiveBuf.Bytes()) == nil {
		t.Fatal("import overwrote existing content")
	}
	_ = m.Stop(ctx, open.ID)
	_, layout, _ := m.registry.Resolve(projectID, true)
	_ = os.RemoveAll(filepath.Join(layout.StoreRoot, "extensions", rel.Manifest.ID, "content"))
	mustDo(t, m.ImportProjectPluginContent(projectID, rel.Manifest.ID, archiveBuf.Bytes()))

	releaseZIP := testZIP(t, map[string][]byte{"note.txt": []byte("hello")})
	sum := fmt.Sprintf("%x", sha256.Sum256(releaseZIP))
	m.githubHTTP = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) { return httpResp(req, 200, releaseZIP), nil })}
	reopen := must(m.OpenInstance(ctx, open.ID, OpenOptions{ParentOrigin: "http://127.0.0.1:15173"}))(t)
	relURL := "https://github.com/acme/demo/releases/download/v1.0.0/pack.zip"
	expectStatus(t, reopen.Connection, "POST", "/assets/source", "", ContentSource{URL: relURL}, 400)
	if data := expectStatus(t, reopen.Connection, "POST", "/assets/source", "", ContentSource{URL: relURL, SHA256: sum}, 200); !bytes.Equal(data, releaseZIP) {
		t.Fatal("pinned release source bytes mismatch")
	}
}

func TestImageOptionsRecoveryCancelAndStaticOpenAPI(t *testing.T) {
	ctx := context.Background()
	m, projectID := testManager(t)
	host := &resourceTestHost{project: projectID, profile: "test-image", image: resourcePNG(t), requests: make(chan ImageRequest, 4)}
	m.ConfigureResources(host)
	_, inst, opened := openResourceGame(t, m, projectID)

	for _, cmd := range []ImageRequest{
		{CommandID: "defaults", ModelSlot: "art", Prompt: "Portrait"},
		{CommandID: "explicit", ModelSlot: "art", Prompt: "Portrait", Size: "1536x1024", AspectRatio: "3:2", Resolution: " 4K ", Quality: "high", OutputFormat: " WEBP "},
	} {
		expectStatus(t, opened.Connection, "POST", "/images/generations", "", cmd, 202)
		if res := awaitImage(t, opened.Connection, cmd.CommandID); res.Status != "completed" {
			t.Fatalf("did not complete: %+v", res)
		}
		if got := <-host.requests; !reflect.DeepEqual(got, cmd) {
			t.Fatalf("options mutated: got=%+v want=%+v", got, cmd)
		}
		expectStatus(t, opened.Connection, "POST", "/images/generations", "", cmd, 200)
		changed := cmd
		changed.Resolution = "2K"
		expectStatus(t, opened.Connection, "POST", "/images/generations", "", changed, 409)
	}
	expectStatus(t, opened.Connection, "POST", "/images/generations", "", map[string]any{"commandId": "bad", "modelSlot": "art", "prompt": "p", "resolution": 42}, 400)

	dir, _ := imageResourceDirectory(m.runtimes[inst.ID], m.runtimes[inst.ID].owner)
	const legacyInput = `[{"commandId":"legacy","modelSlot":"art","prompt":"A portrait","size":"1024x1024","aspectRatio":"1:1","quality":"high"},"test-image"]`
	legacyRes := ImageResult{CommandID: "legacy", Status: "completed", Images: []GeneratedImage{}}
	_ = writeJSON(imageReceiptPath(dir, "legacy"), imageReceipt{Version: 1, InputHash: stableID(legacyInput), Result: legacyRes})
	replay := testJSON[ImageResult](t, opened.Connection, "POST", "/images/generations", map[string]any{"commandId": "legacy", "modelSlot": "art", "prompt": "A portrait", "size": "1024x1024", "aspectRatio": "1:1", "quality": "high", "resolution": "", "outputFormat": ""}, 200)
	if !reflect.DeepEqual(replay, legacyRes) || host.calls.Load() != 2 {
		t.Fatalf("legacy replay failed: %+v calls=%d", replay, host.calls.Load())
	}
	_ = writeJSON(imageReceiptPath(dir, "crashed"), imageReceipt{Version: 1, InputHash: "h", Result: ImageResult{CommandID: "crashed", Status: "running", Images: []GeneratedImage{}}})
	if raw := expectStatus(t, opened.Connection, "GET", "/images/generations/crashed", "", nil, 200); !strings.Contains(string(raw), `"interrupted"`) {
		t.Fatalf("interrupted recovery failed: %s", raw)
	}
	host.blocking, host.entered = true, make(chan struct{})
	expectStatus(t, opened.Connection, "POST", "/images/generations", "", ImageRequest{CommandID: "cancel-me", ModelSlot: "art", Prompt: "Slow"}, 202)
	<-host.entered
	expectStatus(t, opened.Connection, "POST", "/images/generations/cancel-me/cancel", "", nil, 200)
	if res := awaitImage(t, opened.Connection, "cancel-me"); res.Status != "cancelled" {
		t.Fatalf("expected cancelled, got %+v", res)
	}
	_ = m.Stop(ctx, inst.ID)

	schema := openAPI()["components"].(map[string]any)["schemas"].(map[string]any)["ImageRequest"].(map[string]any)
	props, required := schema["properties"].(map[string]any), schema["required"].([]string)
	for _, field := range []string{"resolution", "outputFormat"} {
		if prop, ok := props[field].(map[string]any); !ok || prop["type"] != "string" {
			t.Fatalf("OpenAPI ImageRequest missing %s", field)
		}
		for _, r := range required {
			if r == field {
				t.Fatalf("OpenAPI ImageRequest should keep %s optional", field)
			}
		}
	}
}

func TestStoryRoutesSceneStreamAndRuntimeInstanceCreation(t *testing.T) {
	ctx := context.Background()
	m, projectID := testManager(t)
	host := &stubStoryHost{streamEvents: []StoryStreamEvent{{Kind: "reset"}, {Kind: "activity", Phase: "writing"}, {Kind: "delta", Text: "hi"}, {Kind: "settled"}}}
	m.ConfigureStories(host)

	caller := &activation{grants: []string{"stories.read"}, context: RuntimeContext{Scope: Scope{Kind: "game-instance", ProjectID: projectID, StoryID: "s1", InstanceID: "i1"}}}
	rt := &Runtime{manager: m, owner: caller}
	callScene := func(q string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		rt.serveAPI(w, httptest.NewRequest("GET", "http://localhost/story/scene?"+q, nil), caller, "/story/scene")
		return w
	}
	validQ := "branchId=main&turnId=t1&sourceRevision=r1"
	if w := callScene(validQ + "&storyId=other"); w.Code != 200 || host.sceneScope.StoryID != "s1" {
		t.Fatalf("scene valid call: %d %s", w.Code, w.Body.String())
	}
	for _, badQ := range []string{"", "branchId=main&turnId=t1", validQ + "&turnId=t2", "branchId=%20main&turnId=t1&sourceRevision=r1"} {
		if w := callScene(badQ); w.Code != 400 {
			t.Fatalf("ambiguous scene query %q returned %d", badQ, w.Code)
		}
	}
	op := openAPI()["paths"].(map[string]any)["/story/scene"].(map[string]any)["get"].(map[string]any)
	for _, p := range op["parameters"].([]map[string]any) {
		if p["required"] != true {
			t.Fatalf("scene param optional in OpenAPI: %+v", p)
		}
	}

	cand, _, err := m.PreviewFiles(Game, map[string][]byte{
		"index.html":       []byte("<p>Story</p>"),
		"en.json":          []byte(`{"writer":"Writer"}`),
		"zh.json":          []byte(`{"writer":"作者"}`),
		"denova.game.json": []byte(`{"manifestVersion":1,"id":"test.story-game","version":"1.0.0","apiMajor":1,"minHostVersion":"0.6.0","name":{"zh-CN":"故事","en-US":"Story"},"locales":{"en-US":"en.json","zh-CN":"zh.json"},"permissions":{"required":["stories.read","stories.write"],"optional":[]},"modelSlots":[{"id":"writer","titleKey":"writer","kind":"text","required":false}],"views":[{"id":"stage","source":{"kind":"static","path":"index.html"}}],"game":{"viewId":"stage","storage":{"kind":"story","saveFormat":"v1"},"story":{"modelSlot":"writer"}}}`),
	}, false)
	mustDo(t, err)
	rel := testInstall(t, m, cand)
	inst := must(m.CreateInstance(CreateInstance{GameID: rel.Manifest.ID, ReleaseID: rel.Ref.ReleaseID, ProjectID: projectID, Title: "Main"}))(t)
	open := must(m.OpenInstance(ctx, inst.ID, OpenOptions{ParentOrigin: "http://127.0.0.1:15173"}))(t)

	expectStatus(t, open.Connection, "GET", "/story", "", nil, 200)
	expectStatus(t, open.Connection, "PUT", "/story/pacing", "", StoryPacing{ReplyTargetChars: 1500}, 200)
	if host.pacingChars != 1500 {
		t.Fatalf("pacingChars = %d", host.pacingChars)
	}
	expectStatus(t, open.Connection, "POST", "/story/presets/import", "", StoryPresetImport{Kind: "events", Name: "Pack", Content: json.RawMessage(`[]`)}, 200)
	if raw := expectStatus(t, open.Connection, "GET", "/story/events?operationId=op1", "", nil, 200); strings.Contains(string(raw), `"activity"`) || !strings.Contains(string(raw), `"delta"`) {
		t.Fatalf("stream default: %s", raw)
	}
	if raw := expectStatus(t, open.Connection, "GET", "/story/events?operationId=op1&includeActivity=true", "", nil, 200); !strings.Contains(string(raw), `"activity"`) {
		t.Fatalf("stream activity: %s", raw)
	}
	in := createStoryInput{CommandID: "c1", Title: "Play 2", Setup: map[string]any{}}
	raw1 := expectStatus(t, open.Connection, "POST", "/story/instances", "", in, 201)
	if raw2 := expectStatus(t, open.Connection, "POST", "/story/instances", "", in, 200); string(raw1) != string(raw2) {
		t.Fatalf("replay story instance: %s vs %s", raw1, raw2)
	}
	in.Title = "Different"
	expectStatus(t, open.Connection, "POST", "/story/instances", "", in, 409)
}

func TestPluginPagesContributionsAndProjectConfigPreservation(t *testing.T) {
	ctx := context.Background()
	m, projectID := testManager(t)
	_, layout, _ := m.registry.Resolve(projectID, true)
	_ = config.WriteSettingsFile(layout.ConfigPath(), config.Settings{OpenAIModel: "keep-me"})

	cand, _, err := m.PreviewFiles(Plugin, map[string][]byte{
		"index.html":         []byte("<p>Page</p>"),
		"en.json":            []byte(`{"page":"Studio","panel":"Notes","cmd":"Open Notes"}`),
		"zh.json":            []byte(`{"page":"工作室","panel":"笔记","cmd":"打开笔记"}`),
		"denova.plugin.json": []byte(`{"manifestVersion":1,"id":"test.ui-plug","version":"1.0.0","apiMajor":1,"minHostVersion":"0.6.0","name":{"zh-CN":"界面插件","en-US":"UI Plugin"},"locales":{"en-US":"en.json","zh-CN":"zh.json"},"permissions":{"required":["pluginData"],"optional":[]},"views":[{"id":"main","source":{"kind":"static","path":"index.html"}}],"contributes":{"pages":[{"id":"studio","titleKey":"page","viewId":"main","agent":{"instructions":"Guide the user."}}],"panels":[{"id":"notes","titleKey":"panel","contexts":["writing"],"viewId":"main"}],"commands":[{"id":"open-notes","titleKey":"cmd","contexts":["writing"],"target":{"kind":"panel","id":"notes"}}]}}`),
	}, false)
	mustDo(t, err)
	rel := testInstall(t, m, cand)
	if pages := must(m.PluginPages())(t); len(pages) != 1 || pages[0].ID != "studio" || !pages[0].Agent {
		t.Fatalf("PluginPages = %+v", pages)
	}
	if instr := must(m.PageInstructions(projectID, rel.Manifest.ID, "studio"))(t); instr != "Guide the user." {
		t.Fatalf("PageInstructions = %q", instr)
	}
	if projs := must(m.ProjectPlugins(projectID, ContextWriting, "en-US"))(t); len(projs) != 1 || len(projs[0].Actions) != 2 {
		t.Fatalf("ProjectPlugins = %+v", projs)
	}
	opened := must(m.OpenPluginAction(ctx, OpenPluginAction{
		ReleaseID: rel.Ref.ReleaseID, PluginID: rel.Manifest.ID, ProjectID: projectID,
		Context: ContextWriting, Kind: "command", ActionID: "open-notes", ConsumerID: uuid.NewString(),
		OpenOptions: OpenOptions{ParentOrigin: "http://127.0.0.1:15173"},
	}))(t)
	if !strings.HasSuffix(opened.ViewURL, "/views/main/") {
		t.Fatalf("OpenPluginAction: %+v", opened)
	}
	expectStatus(t, Connection{BaseURL: opened.ViewURL}, http.MethodPost, "", "", nil, 403)

	pCfg := must(m.ProjectConfiguration(projectID))(t)
	must(m.SaveProjectConfiguration(ctx, projectID, ProjectConfigurationInput{ExpectedRevision: pCfg.Revision, Extensions: config.ExtensionSettings{DisabledPlugins: []string{rel.Manifest.ID}, Models: map[string]string{}}}))(t)
	if len(m.RuntimeSnapshots()) != 0 {
		t.Fatal("disabled plugin runtime remained active")
	}
	if _, err := m.PageInstructions(projectID, rel.Manifest.ID, "studio"); err == nil {
		t.Fatal("disabled plugin returned page instructions")
	}
	if raw, _ := os.ReadFile(layout.ConfigPath()); !strings.Contains(string(raw), "keep-me") {
		t.Fatalf("SaveProjectConfiguration clobbered unrelated settings: %s", raw)
	}
}

func TestBackendViewProxyBlocksPathTraversalAndPreservesCSP(t *testing.T) {
	var upstreamHits atomic.Int32
	var lastPath, lastAuth string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		upstreamHits.Add(1)
		lastPath, lastAuth = req.URL.Path, req.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer upstream.Close()

	var view View
	view.ID, view.Source.Kind, view.Source.Path = "main", "backend", "/ui"
	rt := &Runtime{
		ctx:          context.Background(),
		status:       "running",
		baseURL:      "http://127.0.0.1:49152",
		parentOrigin: "http://127.0.0.1:7788",
		owner: &activation{
			release: Release{Manifest: Manifest{Views: []View{view}}},
			process: &backendProcess{baseURL: upstream.URL, token: "host-secret-token"},
		},
	}

	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:49152/views/main/assets/app.js", nil)
	rec := httptest.NewRecorder()
	rt.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || lastPath != "/ui/assets/app.js" || lastAuth != "Bearer host-secret-token" {
		t.Fatalf("legitimate backend view failed: status=%d path=%q auth=%q", rec.Code, lastPath, lastAuth)
	}
	wantCSP := "frame-ancestors http://127.0.0.1:7788; object-src 'none'; base-uri 'self'"
	if got := rec.Header().Get("Content-Security-Policy"); got != wantCSP {
		t.Fatalf("CSP = %q, want %q", got, wantCSP)
	}

	upstreamHits.Store(0)
	for _, target := range []string{
		"http://127.0.0.1:49152/views/main/../../tools/secret",
		"http://127.0.0.1:49152/views/main/..%2f..%2ftools/secret",
		"http://127.0.0.1:49152/views/main/sub/../../tools/secret",
		`http://127.0.0.1:49152/views/main/..\tools/secret`,
	} {
		badReq := httptest.NewRequest(http.MethodGet, target, nil)
		badRec := httptest.NewRecorder()
		rt.ServeHTTP(badRec, badReq)
		if badRec.Code != http.StatusBadRequest {
			t.Fatalf("traversal %q got status=%d body=%s, want 400", target, badRec.Code, badRec.Body.String())
		}
	}
	if upstreamHits.Load() != 0 {
		t.Fatalf("traversal requests reached backend %d times", upstreamHits.Load())
	}
}
