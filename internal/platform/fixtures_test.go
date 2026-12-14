package platform

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"denova/config"
	"denova/internal/project"
)

func testManager(t *testing.T) (*Manager, string) {
	t.Helper()
	root := t.TempDir()
	registry := project.NewRegistry(root)
	dir := filepath.Join(root, "projects", "Author")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	rec, err := registry.Add(dir, project.TypeGeneral, "Author")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.EnsureStore(rec); err != nil {
		t.Fatal(err)
	}
	m := New(root, registry)
	t.Cleanup(func() {
		if err := m.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return m, rec.ID
}

func testSource(t *testing.T, m *Manager, projectID, relative, fixture, id string, kind Kind) Development {
	t.Helper()
	_, layout, err := m.registry.Resolve(projectID, true)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(layout.ContentRoot, filepath.FromSlash(relative))
	for _, src := range []string{"runtime", fixture} {
		if err := os.CopyFS(dir, os.DirFS(filepath.Join("testdata", src))); err != nil {
			t.Fatal(err)
		}
	}
	mp := filepath.Join(dir, kind.manifestFile())
	var manifest Manifest
	if err := readJSON(mp, &manifest); err != nil {
		t.Fatal(err)
	}
	manifest.ID = id
	if err := writeJSON(mp, manifest); err != nil {
		t.Fatal(err)
	}
	dev, err := m.LinkDevelopment(kind, projectID, relative)
	if err != nil {
		t.Fatal(err)
	}
	return dev
}

func testCandidate(t *testing.T, m *Manager, projectID, fixture, id string, kind Kind) Candidate {
	t.Helper()
	dev := testSource(t, m, projectID, id, fixture, id, kind)
	cand, err := m.CheckDevelopment(dev.ID)
	if err != nil {
		t.Fatal(err)
	}
	return cand
}

func testInstall(t *testing.T, m *Manager, candidate Candidate, extraGrants ...string) Release {
	t.Helper()
	grants := append(append([]string{}, candidate.Manifest.Permissions.Required...), extraGrants...)
	rel, err := m.Install(candidate.ID, grants)
	if err != nil {
		t.Fatal(err)
	}
	return rel
}

func testRequest(t *testing.T, conn Connection, method, route, origin string, body any) (int, []byte) {
	t.Helper()
	var input io.Reader
	if body != nil {
		switch v := body.(type) {
		case []byte:
			input = bytes.NewReader(v)
		default:
			data, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			input = bytes.NewReader(data)
		}
	}
	req, err := http.NewRequest(method, conn.BaseURL+route, input)
	if err != nil {
		t.Fatal(err)
	}
	if conn.Token != "" {
		req.Header.Set("Authorization", "Bearer "+conn.Token)
	}
	if conn.ConsumerID != "" {
		req.Header.Set("X-Denova-Consumer", conn.ConsumerID)
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, data
}

func testZIP(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, data := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func resourcePNG(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

type resourceTestHost struct {
	project  string
	profile  string
	items    []LibraryItem
	image    []byte
	calls    atomic.Int32
	blocking bool
	entered  chan struct{}
	release  <-chan struct{}
	requests chan ImageRequest
	files    map[string]FileSnapshot
	assets   map[string][]byte
	written  []LibraryWrite
}

func (h *resourceTestHost) ImageModels(ctx context.Context, project string) ([]ImageModel, error) {
	if project != h.project {
		return nil, failure("PERMISSION_DENIED", "Wrong Project")
	}
	return []ImageModel{{ID: h.profile, Name: "Test image", ImageInput: true}}, ctx.Err()
}

func (h *resourceTestHost) LibraryCategories(ctx context.Context, project string) ([]LibraryCategory, error) {
	if project != h.project {
		return nil, failure("PERMISSION_DENIED", "Wrong Project")
	}
	return []LibraryCategory{{ID: "character", Name: "Character"}, {ID: "custom", Name: "Abilities"}}, ctx.Err()
}

func (h *resourceTestHost) LibraryItems(ctx context.Context, project string) ([]LibraryItem, error) {
	if project != h.project {
		return nil, failure("PERMISSION_DENIED", "Unexpected Project")
	}
	return h.items, ctx.Err()
}

func (h *resourceTestHost) WriteLibraryItem(_ context.Context, project string, in LibraryWrite) (LibraryItem, error) {
	if project != h.project {
		return LibraryItem{}, failure("PERMISSION_DENIED", "Wrong Project")
	}
	h.written = append(h.written, in)
	in.Item.UpdatedAt = "rev-1"
	return in.Item, nil
}

func (h *resourceTestHost) ReadAsset(ctx context.Context, project, name string) ([]byte, error) {
	if project != h.project || name != "assets/portrait.png" {
		return nil, failure("NOT_FOUND", "Unknown asset")
	}
	return h.image, ctx.Err()
}

func (h *resourceTestHost) ReadProjectAsset(_ context.Context, project, name string) ([]byte, error) {
	if project != h.project || h.assets[name] == nil {
		return nil, failure("NOT_FOUND", "Unknown asset")
	}
	return h.assets[name], nil
}

func (h *resourceTestHost) ReadProjectContent(_ context.Context, project, p string) (FileSnapshot, error) {
	if project != h.project {
		return FileSnapshot{}, failure("PERMISSION_DENIED", "Wrong Project")
	}
	snap, ok := h.files[p]
	if !ok {
		return FileSnapshot{}, os.ErrNotExist
	}
	return snap, nil
}

func (h *resourceTestHost) SaveProjectContent(_ context.Context, project string, in ContentDocument) (string, error) {
	if project != h.project {
		return "", failure("PERMISSION_DENIED", "Wrong Project")
	}
	if h.files == nil {
		h.files = map[string]FileSnapshot{}
	}
	rev := "rev-" + stableID(in.Content)[:8]
	h.files[in.Path] = FileSnapshot{Content: in.Content, Revision: rev}
	return rev, nil
}

func (h *resourceTestHost) CreateProjectAsset(_ context.Context, project, p string, data []byte) error {
	if project != h.project {
		return failure("PERMISSION_DENIED", "Wrong Project")
	}
	if h.assets == nil {
		h.assets = map[string][]byte{}
	}
	h.assets[p] = data
	return nil
}

func (h *resourceTestHost) GenerateImage(ctx context.Context, project, profile string, input ImageRequest) (ImageBytes, error) {
	h.calls.Add(1)
	if project != h.project || profile != h.profile {
		return ImageBytes{}, failure("PERMISSION_DENIED", "Unexpected Project or model binding")
	}
	if h.requests != nil {
		h.requests <- input
	}
	if h.entered != nil {
		close(h.entered)
	}
	if h.release != nil {
		select {
		case <-h.release:
		case <-ctx.Done():
			return ImageBytes{}, ctx.Err()
		}
	}
	if h.blocking {
		<-ctx.Done()
		return ImageBytes{}, ctx.Err()
	}
	return ImageBytes{Data: h.image, RevisedPrompt: "A test image"}, nil
}

func testResourceGame(t *testing.T, m *Manager, projectID string) Release {
	t.Helper()
	dev := testSource(t, m, projectID, "resource-game", "static", "test.resources", Game)
	_, layout, _ := m.registry.Resolve(projectID, true)
	mp := filepath.Join(layout.ContentRoot, "resource-game", "denova.game.json")
	var manifest Manifest
	_ = readJSON(mp, &manifest)
	manifest.Permissions.Required = []string{"library.read", "library.write", "assets.read", "assets.write", "images.generate"}
	manifest.ModelSlots = []ModelSlot{{ID: "art", TitleKey: "writer", Kind: "image", Required: true}}
	_ = writeJSON(mp, manifest)
	cand, err := m.CheckDevelopment(dev.ID)
	if err != nil {
		t.Fatal(err)
	}
	return testInstall(t, m, cand)
}

func openResourceGame(t *testing.T, m *Manager, projectID string, release Release) (Instance, RuntimeSnapshot) {
	t.Helper()
	inst, err := m.CreateInstance(CreateInstance{GameID: release.Manifest.ID, ReleaseID: release.Ref.ReleaseID, ProjectID: projectID, Title: "Resource game", Models: map[string]string{"local:art": "test-image"}})
	if err != nil {
		t.Fatal(err)
	}
	opened, err := m.OpenInstance(context.Background(), inst.ID, OpenOptions{ParentOrigin: "http://127.0.0.1:15173"})
	if err != nil {
		t.Fatal(err)
	}
	return inst, opened
}

func awaitImage(t *testing.T, conn Connection, command string) ImageResult {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		status, data := testRequest(t, conn, "GET", "/images/generations/"+command, "", nil)
		if status != 200 {
			t.Fatalf("image status: %d %s", status, data)
		}
		var result ImageResult
		if err := json.Unmarshal(data, &result); err != nil {
			t.Fatal(err)
		}
		if result.Status != "running" {
			return result
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("image generation did not settle")
	return ImageResult{}
}

func pluginTestConfig(t *testing.T, m *Manager, projectID string) *config.Config {
	t.Helper()
	_, layout, err := m.registry.Resolve(projectID, true)
	if err != nil {
		t.Fatal(err)
	}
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
