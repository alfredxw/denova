package platform

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"denova/internal/project"
)

func must[T any](v T, err error) func(*testing.T) T {
	return func(t *testing.T) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func mustDo(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func testManager(t *testing.T) (*Manager, string) {
	t.Helper()
	root := t.TempDir()
	registry, dir := project.NewRegistry(root), filepath.Join(root, "projects", "Author")
	mustDo(t, os.MkdirAll(dir, 0o700))
	rec := must(registry.Add(dir, project.TypeGeneral, "Author"))(t)
	must(registry.EnsureStore(rec))(t)
	m := New(root, registry)
	t.Cleanup(func() {
		if err := m.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return m, rec.ID
}

func patchManifest(t *testing.T, m *Manager, projectID, relative string, kind Kind, edit func(*Manifest)) {
	t.Helper()
	_, layout, err := m.registry.Resolve(projectID, true)
	mustDo(t, err)
	mp := filepath.Join(layout.ContentRoot, filepath.FromSlash(relative), kind.manifestFile())
	mf := must(readJSONAs[Manifest](mp))(t)
	edit(&mf)
	mustDo(t, writeJSON(mp, mf))
}

func testSource(t *testing.T, m *Manager, projectID, relative, fixture, id string, kind Kind) Development {
	t.Helper()
	_, layout, err := m.registry.Resolve(projectID, true)
	mustDo(t, err)
	dir := filepath.Join(layout.ContentRoot, filepath.FromSlash(relative))
	for _, src := range []string{"runtime", fixture} {
		mustDo(t, os.CopyFS(dir, os.DirFS(filepath.Join("testdata", src))))
	}
	patchManifest(t, m, projectID, relative, kind, func(mf *Manifest) { mf.ID = id })
	return must(m.LinkDevelopment(kind, projectID, relative))(t)
}

func testCandidate(t *testing.T, m *Manager, projectID, fixture, id string, kind Kind) Candidate {
	t.Helper()
	return must(m.CheckDevelopment(testSource(t, m, projectID, id, fixture, id, kind).ID))(t)
}

func testInstall(t *testing.T, m *Manager, candidate Candidate, extraGrants ...string) Release {
	t.Helper()
	return must(m.Install(candidate.ID, append(append([]string{}, candidate.Manifest.Permissions.Required...), extraGrants...)))(t)
}

func testRequest(t *testing.T, conn Connection, method, route, origin string, body any) (int, []byte) {
	t.Helper()
	var input io.Reader
	if body != nil {
		if raw, ok := body.([]byte); ok {
			input = bytes.NewReader(raw)
		} else {
			input = bytes.NewReader(must(json.Marshal(body))(t))
		}
	}
	req := must(http.NewRequest(method, conn.BaseURL+route, input))(t)
	if conn.Token != "" {
		req.Header.Set("Authorization", "Bearer "+conn.Token)
	}
	if conn.ConsumerID != "" {
		req.Header.Set("X-Denova-Consumer", conn.ConsumerID)
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	resp := must(http.DefaultClient.Do(req))(t)
	defer resp.Body.Close()
	return resp.StatusCode, must(io.ReadAll(resp.Body))(t)
}

func expectStatus(t *testing.T, conn Connection, method, route, origin string, body any, want int) []byte {
	t.Helper()
	status, data := testRequest(t, conn, method, route, origin, body)
	if status != want {
		t.Fatalf("%s %s: status=%d want=%d body=%s", method, route, status, want, data)
	}
	return data
}

func testJSON[T any](t *testing.T, conn Connection, method, route string, body any, want int) T {
	t.Helper()
	var out T
	mustDo(t, json.Unmarshal(expectStatus(t, conn, method, route, "", body, want), &out))
	return out
}

func testZIP(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	mustDo(t, writeFilesZIP(files, nil, &buf))
	return buf.Bytes()
}

func resourcePNG(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	mustDo(t, png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2))))
	return buf.Bytes()
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func httpResp(req *http.Request, code int, body []byte, headers ...string) *http.Response {
	h := http.Header{}
	for i := 0; i+1 < len(headers); i += 2 {
		h.Set(headers[i], headers[i+1])
	}
	return &http.Response{Request: req, StatusCode: code, Header: h, Body: io.NopCloser(bytes.NewReader(body))}
}

func TestFrozenPackageSafetyCoverExportAndWorkflows(t *testing.T) {
	m, projectID := testManager(t)
	for template, kind := range map[string]Kind{"tool": Plugin, "agent": Game, "static": Game, "backend": Game} {
		cand := testCandidate(t, m, projectID, template, "test."+template, kind)
		rel := testInstall(t, m, cand)
		var buf, instBuf bytes.Buffer
		mustDo(t, m.ExportCandidate(cand.ID, &buf))
		if imported, err := m.PreviewExtensionZIP(buf.Bytes()); err != nil || imported.Digest != rel.Digest {
			t.Fatalf("export/import %s: %v", template, err)
		}
		mustDo(t, m.ExportInstalled(rel.Ref, &instBuf))
		if imported, err := m.PreviewZIP(kind, instBuf.Bytes()); err != nil || imported.Digest != rel.Digest {
			t.Fatalf("export installed %s: %v", template, err)
		}
	}
	for _, name := range []string{"../outside", "CON.txt", "foo\\bar", "/absolute", "foo:bar"} {
		if _, err := m.PreviewZIP(Game, testZIP(t, map[string][]byte{name: []byte("bad")})); err == nil {
			t.Fatalf("accepted unsafe ZIP path %q", name)
		}
	}
	coverPNG := resourcePNG(t)
	cand, _, err := m.PreviewFiles(Game, map[string][]byte{
		"denova.game.json": []byte(`{"manifestVersion":1,"id":"test.cover","version":"1.0.0","apiMajor":1,"minHostVersion":"0.6.0","name":{"zh-CN":"封面","en-US":"Cover"},"views":[{"id":"stage","source":{"kind":"static","path":"index.html"}}],"game":{"viewId":"stage","cover":"cover.png","storage":{"kind":"self"}}}`),
		"index.html":       []byte("<p>hi</p>"),
		"cover.png":        coverPNG,
	}, false)
	mustDo(t, err)
	prevRel := must(m.PreparePreview(cand.ID, nil))(t)
	if _, _, err := m.GameCover("test.cover", prevRel.Ref.ReleaseID); err == nil {
		t.Fatal("preview release exposed game cover")
	}
	rel := testInstall(t, m, cand)
	if gotCover, ct, err := m.GameCover("test.cover", rel.Ref.ReleaseID); err != nil || ct != "image/png" || !bytes.Equal(gotCover, coverPNG) {
		t.Fatalf("game cover = %q %v", ct, err)
	}
	if prefs := must(m.GamePreferences())(t); prefs.DefaultGameID != BuiltinGameID {
		t.Fatalf("default prefs = %+v", prefs)
	}
	mustDo(t, m.SetDefaultGame("test.cover"))
	inst := must(m.CreateInstance(CreateInstance{GameID: rel.Manifest.ID, ReleaseID: rel.Ref.ReleaseID, Title: "Original"}))(t)
	if renamed := must(m.RenameInstance(inst.ID, "Renamed"))(t); renamed.Title != "Renamed" {
		t.Fatalf("rename: %+v", renamed)
	}
	dev := must(m.CreateDevelopment(CreateDevelopment{Kind: Plugin, ProjectID: projectID, RelativePath: "starter-plug", ID: "test.starter", Name: LocalizedText{Chinese: "起点", English: "Starter"}}))(t)
	must(m.CheckDevelopment(dev.ID))(t)
	_, layout, _ := m.registry.Resolve(projectID, true)
	_ = os.WriteFile(filepath.Join(layout.ContentRoot, "starter-plug", "denova.plugin.json"), []byte("{invalid"), 0o600)
	foundBroken := false
	for _, s := range must(m.DevelopmentSources())(t) {
		foundBroken = foundBroken || s.ID == dev.ID && s.MessageKey == "platform.sourceInvalid"
	}
	if !foundBroken {
		t.Fatal("invalid draft hidden from DevelopmentSources")
	}
}

func TestPluginToolNamesAndBatchConflicts(t *testing.T) {
	m, projectID := testManager(t)
	if validateToolID(Plugin, "BadName") == nil || validateToolID(Plugin, strings.Repeat("a", 60)) == nil {
		t.Fatal("invalid tool id accepted")
	}
	c1, c2 := testCandidate(t, m, projectID, "tool", "test.plug-a", Plugin), testCandidate(t, m, projectID, "tool", "test.plug-b", Plugin)
	committed := false
	err := m.WithInstallBatch(context.Background(), must(m.InstallState())(t), []InstallSelection{
		{CandidateID: c1.ID, Grants: c1.Manifest.Permissions.Required},
		{CandidateID: c2.ID, Grants: c2.Manifest.Permissions.Required},
	}, func([]InstallWrite) error { committed = true; return nil })
	var pErr *Error
	if !errors.As(err, &pErr) || pErr.Code != "TOOL_NAME_CONFLICT" || committed {
		t.Fatalf("expected TOOL_NAME_CONFLICT before commit, got %v committed=%v", err, committed)
	}
	testInstall(t, m, c1)
	if _, err := m.Install(c2.ID, c2.Manifest.Permissions.Required); !errors.As(err, &pErr) || pErr.Code != "TOOL_NAME_CONFLICT" {
		t.Fatalf("second plugin conflict err = %v", err)
	}
}

func TestGitHubSourcesCachingAuthSubtreeAndImport(t *testing.T) {
	m, _ := testManager(t)
	const commit1 = "1111111111111111111111111111111111111111"
	makeRepoZIP := func(prefix, id, version string, withRootSymlink bool) []byte {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		add := func(name, content string, mode os.FileMode) {
			hdr := &zip.FileHeader{Name: prefix + "/" + name}
			hdr.SetMode(mode)
			w, _ := zw.CreateHeader(hdr)
			_, _ = w.Write([]byte(content))
		}
		if withRootSymlink {
			add("README.link", "/etc/passwd", os.ModeSymlink|0o777)
		}
		add("pkg/denova.game.json", `{"manifestVersion":1,"id":"`+id+`","version":"`+version+`","apiMajor":1,"minHostVersion":"0.6.0","name":{"zh-CN":"游","en-US":"Game"},"views":[{"id":"v","source":{"kind":"static","path":"index.html"}}],"game":{"viewId":"v","storage":{"kind":"self"}}}`, 0o644)
		add("pkg/index.html", "<p>"+version+"</p>", 0o644)
		_ = zw.Close()
		return buf.Bytes()
	}
	zip1, zipWithLink := makeRepoZIP("repo-"+commit1, "test.gh-game", "1.0.0", false), makeRepoZIP("repo-"+commit1, "test.gh-game", "1.0.0", true)
	token, apiCalls, etagHits := "tok-alpha", 0, 0
	m.ConfigureGitHubToken(func() string { return token })
	m.githubHTTP = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Hostname() {
		case "api.github.com":
			apiCalls++
			if req.Header.Get("Authorization") != "Bearer "+token {
				return httpResp(req, 401, []byte(`{"message":"bad token"}`)), nil
			}
			switch {
			case strings.HasSuffix(req.URL.Path, "/repos/acme/demo"):
				if req.Header.Get("If-None-Match") == `"e1"` {
					etagHits++
					return httpResp(req, 304, nil), nil
				}
				return httpResp(req, 200, []byte(`{"default_branch":"main"}`), "ETag", `"e1"`), nil
			case strings.HasSuffix(req.URL.Path, "/commits/main"):
				return httpResp(req, 200, []byte(commit1+"\n")), nil
			case strings.Contains(req.URL.Path, "ratelimit"):
				return httpResp(req, 429, []byte(`{"message":"API rate limit exceeded"}`), "Retry-After", "60"), nil
			default:
				return httpResp(req, 404, []byte(`{}`)), nil
			}
		case "codeload.github.com":
			if req.Header.Get("Authorization") != "" {
				t.Errorf("token forwarded to codeload")
			}
			if strings.Contains(req.URL.Path, "/symlink/") {
				return httpResp(req, 200, zipWithLink), nil
			}
			return httpResp(req, 200, zip1), nil
		}
		return httpResp(req, 502, nil), nil
	})}

	ctx := context.Background()
	pinned := must(m.PreviewGitHub(ctx, GitHubSource{URL: "https://github.com/acme/demo", Ref: commit1, Path: "pkg"}))(t)
	if apiCalls != 0 {
		t.Fatalf("pinned preview called API %d times", apiCalls)
	}
	m.DiscardCandidate(pinned.ID)
	cand := must(m.PreviewGitHub(ctx, GitHubSource{URL: "https://github.com/acme/demo", Path: "pkg"}))(t)
	if cand.Source == nil || cand.Source.Commit != commit1 {
		t.Fatalf("preview github: %+v", cand)
	}
	m.DiscardCandidate(cand.ID)
	cand2 := must(m.PreviewGitHub(ctx, GitHubSource{URL: "https://github.com/acme/demo", Path: "pkg"}))(t)
	if etagHits != 1 {
		t.Fatalf("expected ETag 304 cache hit, got %d", etagHits)
	}
	testInstall(t, m, cand2)
	if imported := must(m.ImportGitHub(ctx, GitHubSource{URL: "https://github.com/acme/demo", Ref: commit1, Path: "pkg"}))(t); imported.Manifest == nil || imported.Manifest.ID != "test.gh-game" {
		t.Fatalf("import github: %+v", imported)
	}
	if _, files, err := m.SourceFiles(ctx, GitHubSource{URL: "https://github.com/acme/symlink", Ref: commit1, Path: "pkg"}); err != nil || files["pkg/index.html"] == nil {
		t.Fatalf("source subtree failed: %v", err)
	}
	var pErr *Error
	if _, err := m.githubGet(ctx, "https://api.github.com/repos/acme/ratelimit", "application/json", 1024); !errors.As(err, &pErr) || pErr.Code != "GITHUB_RATE_LIMIT" || pErr.RetryAt == "" {
		t.Fatalf("rate limit error = %v", err)
	}
	if _, err := normalizeGitHubSource(GitHubSource{URL: "http://evil.example/a/b"}); err == nil {
		t.Fatal("non-github URL accepted")
	}
	if _, err := readGitHubSubtree(testZIP(t, map[string][]byte{"a/f": []byte("1"), "b/f": []byte("2")}), "."); err == nil {
		t.Fatal("multi-root github archive accepted")
	}
}

func TestInstanceIsolationSandboxBackendAndUpgradeLifecycle(t *testing.T) {
	ctx := context.Background()
	m, projectID := testManager(t)
	release := testInstall(t, m, testCandidate(t, m, projectID, "static", "test.storage", Game))
	opts := OpenOptions{ParentOrigin: "http://127.0.0.1:15173", Locale: "zh-CN", Theme: "light"}
	var rts []RuntimeSnapshot
	for _, title := range []string{"First", "Second"} {
		inst := must(m.CreateInstance(CreateInstance{GameID: release.Manifest.ID, ReleaseID: release.Ref.ReleaseID, ProjectID: projectID, Title: title}))(t)
		rts = append(rts, must(m.OpenInstance(ctx, inst.ID, opts))(t))
	}
	first, second := rts[0], rts[1]
	if first.Connection.Token == second.Connection.Token || first.Connection.BaseURL == second.Connection.BaseURL {
		t.Fatal("instances share credentials or origin")
	}
	expectStatus(t, first.Connection, "PUT", "/game-data/file?path=state.json", "", map[string]any{"path": "state.json", "content": `{"value":1}`, "expectedRevision": nil}, 200)
	expectStatus(t, second.Connection, "GET", "/game-data/file?path=state.json", "", nil, 404)
	expectStatus(t, Connection{BaseURL: second.Connection.BaseURL, Token: first.Connection.Token}, "GET", "/context", "", nil, 403)
	expectStatus(t, first.Connection, "GET", "/context", "http://malicious.example", nil, 403)
	expectStatus(t, first.Connection, "PUT", "/game-data/file?path=state.json", "", map[string]any{"path": "state.json", "content": "overwrite", "expectedRevision": nil}, 409)
	mustDo(t, m.SetAvailability(ctx, Game, release.Manifest.ID, PackageAvailability{Enabled: false}))
	if len(m.RuntimeSnapshots()) != 0 {
		t.Fatalf("disabled game runtime stayed active: %+v", m.RuntimeSnapshots())
	}
	mustDo(t, m.SetAvailability(ctx, Game, release.Manifest.ID, PackageAvailability{Enabled: true}))
	reopened := must(m.OpenInstance(ctx, first.ID, OpenOptions{ParentOrigin: "http://127.0.0.1:15173"}))(t)
	if data := expectStatus(t, reopened.Connection, "GET", "/game-data/file?path=state.json", "", nil, 200); !strings.Contains(string(data), "value") {
		t.Fatalf("save lost after disable/reopen: %s", data)
	}
	beRel := testInstall(t, m, testCandidate(t, m, projectID, "backend", "test.backend", Game))
	beInst := must(m.CreateInstance(CreateInstance{GameID: beRel.Manifest.ID, ReleaseID: beRel.Ref.ReleaseID, Title: "Backend"}))(t)
	beOpts := OpenOptions{ParentOrigin: "http://127.0.0.1:15173"}
	beOpen := must(m.OpenInstance(ctx, beInst.ID, beOpts))(t)
	expectStatus(t, Connection{BaseURL: beOpen.ViewURL}, "POST", "increment", strings.TrimSuffix(beOpen.Connection.BaseURL, "/api/platform/v1"), map[string]any{}, 200)
	_ = m.Stop(ctx, beInst.ID)
	beOpen = must(m.OpenInstance(ctx, beInst.ID, beOpts))(t)
	if data := expectStatus(t, Connection{BaseURL: beOpen.ViewURL}, "GET", "state", "", nil, 200); !strings.Contains(string(data), `"value":1`) {
		t.Fatalf("backend save lost: %s", data)
	}
	mustDo(t, m.SetPackagePermissions(ctx, Game, release.Manifest.ID, PackagePermissions{ReleaseID: release.Ref.ReleaseID, Grants: []string{"gameData", "tools.invoke"}}))
	if len(m.RuntimeSnapshots()) != 1 {
		t.Fatalf("reauthorized runtime not stopped: %+v", m.RuntimeSnapshots())
	}
}

func TestConfigurationSettingsUpgradeAndRuntimeSettingsCAS(t *testing.T) {
	ctx := context.Background()
	m, projectID := testManager(t)
	if _, err := parseConfiguration([]byte(`n = 9007199254740993`)); err == nil {
		t.Fatal("unsafe JS int accepted")
	}
	dev := testSource(t, m, projectID, "cfg-plug", "tool", "test.cfg-plug", Plugin)
	patchManifest(t, m, projectID, "cfg-plug", Plugin, func(mf *Manifest) { mf.Permissions.Optional = []string{"settings.write"} })
	rel := testInstall(t, m, must(m.CheckDevelopment(dev.ID))(t), "settings.write")
	doc := must(m.PackageConfiguration(rel.Ref, "en-US"))(t)
	if doc.Form == nil || doc.Values["enabled"] != false {
		t.Fatalf("initial settings: %+v", doc)
	}
	saved := must(m.SavePackageConfiguration(Plugin, rel.Manifest.ID, "en-US", ConfigurationInput{ExpectedRevision: doc.Revision, ReleaseID: rel.Ref.ReleaseID, Overrides: map[string]any{"enabled": true}}))(t)
	if saved.Values["enabled"] != true {
		t.Fatalf("save settings: %+v", saved)
	}
	if _, err := m.SavePackageConfiguration(Plugin, rel.Manifest.ID, "en-US", ConfigurationInput{ExpectedRevision: doc.Revision, ReleaseID: rel.Ref.ReleaseID, Overrides: map[string]any{"enabled": false}}); err == nil {
		t.Fatal("stale settings revision accepted")
	}
	rt := must(m.ActivatePlugin(ctx, ActivatePlugin{PluginID: rel.Manifest.ID, ReleaseID: rel.Ref.ReleaseID, Scope: Scope{Kind: "project", ProjectID: projectID}, OpenOptions: OpenOptions{ParentOrigin: "http://127.0.0.1:15173"}}))(t)
	rtDoc := testJSON[ConfigurationDocument](t, rt.Connection, "GET", "/settings", nil, 200)
	expectStatus(t, rt.Connection, "PUT", "/settings", "", ConfigurationInput{ExpectedRevision: rtDoc.Revision, ReleaseID: rel.Ref.ReleaseID, Overrides: map[string]any{"enabled": false}}, 200)
	if ctxRaw := expectStatus(t, rt.Connection, "GET", "/context", "", nil, 200); !strings.Contains(string(ctxRaw), `"enabled":true`) {
		t.Fatalf("active runtime context mutated: %s", ctxRaw)
	}
	_ = os.WriteFile(m.settingsPath(rel.Ref), []byte("invalid = ["), 0o600)
	broken := must(m.PackageConfiguration(rel.Ref, "en-US"))(t)
	if broken.Problem == nil {
		t.Fatalf("broken settings not reported: %+v", broken)
	}
	must(m.SavePackageConfiguration(Plugin, rel.Manifest.ID, "en-US", ConfigurationInput{ExpectedRevision: broken.Revision, ReleaseID: rel.Ref.ReleaseID, Overrides: map[string]any{"enabled": true}}))(t)
	setup := must(m.CandidateSetup(testCandidate(t, m, projectID, "agent", "test.agent-setup", Game).ID, "en-US"))(t)
	if len(setup.Models) != 1 || setup.Models[0].Key != "local:writer" {
		t.Fatalf("candidate setup models = %+v", setup.Models)
	}
}
