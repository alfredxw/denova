package platform

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestResourcesLibraryAssetsSharedContentAndProjectArchive(t *testing.T) {
	ctx := context.Background()
	m, projectID := testManager(t)
	pngBytes := resourcePNG(t)
	host := &resourceTestHost{
		project: projectID, profile: "test-image", image: pngBytes,
		items: []LibraryItem{
			{ID: "hero", Type: "character", Name: "Hero", Tags: []string{"lead"}, BriefDescription: "Main", Content: "Long body", Enabled: true, Image: &AssetRef{Kind: "project", Path: "assets/portrait.png"}},
			{ID: "city", Type: "location", Name: "Citadel", BriefDescription: "Fortress", Content: "Stone walls", Enabled: true},
		},
	}
	m.ConfigureResources(host)
	rel := testResourceGame(t, m, projectID)
	_, open := openResourceGame(t, m, projectID, rel)

	// Capabilities + library pagination + item read + categories + write validation
	if status, raw := testRequest(t, open.Connection, "GET", "/capabilities", "", nil); status != 200 || !strings.Contains(string(raw), `"images.generate"`) {
		t.Fatalf("capabilities: %d %s", status, raw)
	}
	status, raw := testRequest(t, open.Connection, "GET", "/library/items?limit=1&offset=0", "", nil)
	var page LibraryPage
	if status != 200 || json.Unmarshal(raw, &page) != nil || page.Total != 2 || len(page.Items) != 1 || page.Items[0].Content != "" || page.NextOffset == nil {
		t.Fatalf("library page: %d %s", status, raw)
	}
	if status, raw := testRequest(t, open.Connection, "GET", "/library/items/hero", "", nil); status != 200 || !strings.Contains(string(raw), "Long body") {
		t.Fatalf("library item: %d %s", status, raw)
	}
	if status, raw := testRequest(t, open.Connection, "GET", "/library/categories", "", nil); status != 200 || !strings.Contains(string(raw), "Abilities") {
		t.Fatalf("library categories: %d %s", status, raw)
	}
	if status, _ := testRequest(t, open.Connection, "POST", "/library/items", "", LibraryWrite{Item: LibraryItem{ID: "new-1", Name: "N", Type: "character", Content: "Body", Enabled: true}}); status != 200 {
		t.Fatalf("library write: %d", status)
	}
	if status, _ := testRequest(t, open.Connection, "POST", "/library/items", "", LibraryWrite{Item: LibraryItem{ID: "bad/id", Name: "N", Content: "Body"}}); status != 400 {
		t.Fatalf("invalid library id accepted: %d", status)
	}
	// Raster read + symlink/active-content rejection
	if status, data := testRequest(t, open.Connection, "GET", "/assets/content?kind=project&path=assets/portrait.png", "", nil); status != 200 || !bytes.Equal(data, pngBytes) {
		t.Fatalf("asset read: %d", status)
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

	// Shared content: media upload (idempotent + active rejected), JSON doc CAS, export/import archive
	status, raw = testRequest(t, open.Connection, "POST", "/assets/upload", "", pngBytes)
	var uploaded GeneratedImage
	if status != 200 || json.Unmarshal(raw, &uploaded) != nil || uploaded.Asset.Kind != "shared" {
		t.Fatalf("shared upload: %d %s", status, raw)
	}
	if status, _ := testRequest(t, open.Connection, "POST", "/assets/upload", "", []byte("<html>xss</html>")); status != 409 {
		t.Fatalf("active HTML accepted by upload: %d", status)
	}
	if status, data := testRequest(t, open.Connection, "GET", "/assets/content?kind=shared&path="+uploaded.Asset.Path, "", nil); status != 200 || !bytes.Equal(data, pngBytes) {
		t.Fatalf("shared read: %d", status)
	}
	status, raw = testRequest(t, open.Connection, "PUT", "/assets/document", "", ContentDocument{Path: "board.json", Content: `{"a":1}`})
	if status != 200 || !strings.Contains(string(raw), "revision") {
		t.Fatalf("put shared doc: %d %s", status, raw)
	}
	if status, raw := testRequest(t, open.Connection, "GET", "/assets/documents", "", nil); status != 200 || !strings.Contains(string(raw), "board.json") {
		t.Fatalf("list shared docs: %d %s", status, raw)
	}
	// Export & import project plugin content archive (reject overwrite into non-empty target)
	var archiveBuf bytes.Buffer
	if err := m.ExportProjectPluginContent(projectID, rel.Manifest.ID, &archiveBuf); err != nil {
		t.Fatal(err)
	}
	if err := m.ImportProjectPluginContent(projectID, rel.Manifest.ID, archiveBuf.Bytes()); err == nil {
		t.Fatal("import overwrote existing content")
	}
	_ = m.Stop(ctx, open.ID)
	_, layout, _ := m.registry.Resolve(projectID, true)
	_ = os.RemoveAll(filepath.Join(layout.StoreRoot, "extensions", rel.Manifest.ID, "content"))
	if err := m.ImportProjectPluginContent(projectID, rel.Manifest.ID, archiveBuf.Bytes()); err != nil {
		t.Fatalf("import into empty dir failed: %v", err)
	}

	// ContentSource pinned release ZIP SHA-256 verification
	releaseZIP := testZIP(t, map[string][]byte{"note.txt": []byte("hello")})
	sum := fmt.Sprintf("%x", sha256.Sum256(releaseZIP))
	m.githubHTTP = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{Request: req, StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(releaseZIP))}, nil
	})}
	reopen, _ := m.OpenInstance(ctx, open.ID, OpenOptions{ParentOrigin: "http://127.0.0.1:15173"})
	relURL := "https://github.com/acme/demo/releases/download/v1.0.0/pack.zip"
	if status, _ := testRequest(t, reopen.Connection, "POST", "/assets/source", "", ContentSource{URL: relURL}); status != 400 {
		t.Fatalf("missing sha256 accepted: %d", status)
	}
	if status, data := testRequest(t, reopen.Connection, "POST", "/assets/source", "", ContentSource{URL: relURL, SHA256: sum}); status != 200 || !bytes.Equal(data, releaseZIP) {
		t.Fatalf("pinned release source failed: %d", status)
	}
}

func TestImageOptionsRecoveryCancelAndStaticOpenAPI(t *testing.T) {
	ctx := context.Background()
	m, projectID := testManager(t)
	host := &resourceTestHost{project: projectID, profile: "test-image", image: resourcePNG(t), requests: make(chan ImageRequest, 4)}
	m.ConfigureResources(host)
	rel := testResourceGame(t, m, projectID)
	inst, opened := openResourceGame(t, m, projectID, rel)

	// Option roundtrip, replay, changed-option 409 conflict, invalid type 400
	for _, cmd := range []ImageRequest{
		{CommandID: "defaults", ModelSlot: "art", Prompt: "Portrait"},
		{CommandID: "explicit", ModelSlot: "art", Prompt: "Portrait", Size: "1536x1024", AspectRatio: "3:2", Resolution: " 4K ", Quality: "high", OutputFormat: " WEBP "},
	} {
		if status, data := testRequest(t, opened.Connection, "POST", "/images/generations", "", cmd); status != 202 {
			t.Fatalf("start: %d %s", status, data)
		}
		if res := awaitImage(t, opened.Connection, cmd.CommandID); res.Status != "completed" {
			t.Fatalf("did not complete: %+v", res)
		}
		if got := <-host.requests; !reflect.DeepEqual(got, cmd) {
			t.Fatalf("options mutated: got=%+v want=%+v", got, cmd)
		}
		if status, _ := testRequest(t, opened.Connection, "POST", "/images/generations", "", cmd); status != 200 {
			t.Fatalf("replay status = %d", status)
		}
		changed := cmd
		changed.Resolution = "2K"
		if status, _ := testRequest(t, opened.Connection, "POST", "/images/generations", "", changed); status != 409 {
			t.Fatalf("changed option status = %d", status)
		}
	}
	if status, _ := testRequest(t, opened.Connection, "POST", "/images/generations", "", map[string]any{"commandId": "bad", "modelSlot": "art", "prompt": "p", "resolution": 42}); status != 400 {
		t.Fatalf("non-string resolution status = %d", status)
	}
	// Legacy receipt replay + interrupted running receipt never resubmits
	dir, _ := imageResourceDirectory(m.runtimes[inst.ID], m.runtimes[inst.ID].owner)
	const legacyInput = `[{"commandId":"legacy","modelSlot":"art","prompt":"A portrait","size":"1024x1024","aspectRatio":"1:1","quality":"high"},"test-image"]`
	legacyRes := ImageResult{CommandID: "legacy", Status: "completed", Images: []GeneratedImage{}}
	_ = writeJSON(imageReceiptPath(dir, "legacy"), imageReceipt{Version: 1, InputHash: stableID(legacyInput), Result: legacyRes})
	status, data := testRequest(t, opened.Connection, "POST", "/images/generations", "", map[string]any{"commandId": "legacy", "modelSlot": "art", "prompt": "A portrait", "size": "1024x1024", "aspectRatio": "1:1", "quality": "high", "resolution": "", "outputFormat": ""})
	var replay ImageResult
	if status != 200 || json.Unmarshal(data, &replay) != nil || !reflect.DeepEqual(replay, legacyRes) || host.calls.Load() != 2 {
		t.Fatalf("legacy replay failed: %d %s calls=%d", status, data, host.calls.Load())
	}
	_ = writeJSON(imageReceiptPath(dir, "crashed"), imageReceipt{Version: 1, InputHash: "h", Result: ImageResult{CommandID: "crashed", Status: "running", Images: []GeneratedImage{}}})
	if status, raw := testRequest(t, opened.Connection, "GET", "/images/generations/crashed", "", nil); status != 200 || !strings.Contains(string(raw), `"interrupted"`) {
		t.Fatalf("interrupted recovery failed: %d %s", status, raw)
	}
	// Cancel live generation
	host.blocking = true
	host.entered = make(chan struct{})
	if status, _ := testRequest(t, opened.Connection, "POST", "/images/generations", "", ImageRequest{CommandID: "cancel-me", ModelSlot: "art", Prompt: "Slow"}); status != 202 {
		t.Fatalf("start blocking: %d", status)
	}
	<-host.entered
	if status, _ := testRequest(t, opened.Connection, "POST", "/images/generations/cancel-me/cancel", "", nil); status != 200 {
		t.Fatalf("cancel status: %d", status)
	}
	if res := awaitImage(t, opened.Connection, "cancel-me"); res.Status != "cancelled" {
		t.Fatalf("expected cancelled, got %+v", res)
	}
	_ = m.Stop(ctx, inst.ID)
	// Verify static OpenAPI ImageRequest schema
	schema := OpenAPI()["components"].(map[string]any)["schemas"].(map[string]any)["ImageRequest"].(map[string]any)
	props := schema["properties"].(map[string]any)
	required, _ := schema["required"].([]string)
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
