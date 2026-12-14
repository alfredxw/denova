package platform

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

func TestFrozenPackageSafetyBundleCoverExportAndWorkflows(t *testing.T) {
	m, projectID := testManager(t)
	// Roundtrip frozen packages for all 4 fixture templates
	for template, kind := range map[string]Kind{"tool": Plugin, "agent": Game, "static": Game, "backend": Game} {
		cand := testCandidate(t, m, projectID, template, "test."+template, kind)
		rel := testInstall(t, m, cand)
		var buf bytes.Buffer
		if err := m.ExportCandidate(cand.ID, &buf); err != nil {
			t.Fatal(err)
		}
		if imported, err := m.PreviewExtensionZIP(buf.Bytes()); err != nil || imported.Digest != rel.Digest {
			t.Fatalf("export/import %s: %v", template, err)
		}
		var instBuf bytes.Buffer
		if err := m.ExportInstalled(rel.Ref, &instBuf); err != nil {
			t.Fatal(err)
		}
		if imported, err := m.PreviewZIP(kind, instBuf.Bytes()); err != nil || imported.Digest != rel.Digest {
			t.Fatalf("export installed %s: %v", template, err)
		}
	}
	// Unsafe ZIP paths rejected
	for _, name := range []string{"../outside", "CON.txt", "foo\\bar", "/absolute", "foo:bar"} {
		if _, err := m.PreviewZIP(Game, testZIP(t, map[string][]byte{name: []byte("bad")})); err == nil {
			t.Fatalf("accepted unsafe ZIP path %q", name)
		}
	}
	// PreviewBundled supplies client.mjs & validates cover
	coverPNG := resourcePNG(t)
	bundledFS := fstest.MapFS{
		"denova.game.json": {Data: []byte(`{"manifestVersion":1,"id":"test.bundled","version":"1.0.0","apiMajor":1,"minHostVersion":"0.6.0","name":{"zh-CN":"内置","en-US":"Bundled"},"views":[{"id":"stage","source":{"kind":"static","path":"index.html"}}],"game":{"viewId":"stage","cover":"cover.png","storage":{"kind":"self"}}}`)},
		"index.html":       {Data: []byte("<p>hi</p>")},
		"cover.png":        {Data: coverPNG},
	}
	cand, err := m.PreviewBundled(Game, bundledFS)
	if err != nil {
		t.Fatal(err)
	}
	prevRel, err := m.PreparePreview(cand.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.GameCover("test.bundled", prevRel.Ref.ReleaseID); err == nil {
		t.Fatal("preview release exposed game cover")
	}
	rel := testInstall(t, m, cand)
	gotCover, ct, err := m.GameCover("test.bundled", rel.Ref.ReleaseID)
	if err != nil || ct != "image/png" || !bytes.Equal(gotCover, coverPNG) {
		t.Fatalf("game cover = %q %v", ct, err)
	}
	// GamePreferences, default game, rename instance, and development starter/invalid drafts
	if prefs, err := m.GamePreferences(); err != nil || prefs.DefaultGameID != BuiltinGameID {
		t.Fatalf("default prefs = %+v %v", prefs, err)
	}
	if err := m.SetDefaultGame("test.bundled"); err != nil {
		t.Fatal(err)
	}
	inst, err := m.CreateInstance(CreateInstance{GameID: rel.Manifest.ID, ReleaseID: rel.Ref.ReleaseID, Title: "Original"})
	if err != nil {
		t.Fatal(err)
	}
	if renamed, err := m.RenameInstance(inst.ID, "Renamed"); err != nil || renamed.Title != "Renamed" {
		t.Fatalf("rename: %+v %v", renamed, err)
	}
	dev, err := m.CreateDevelopment(CreateDevelopment{Kind: Plugin, ProjectID: projectID, RelativePath: "starter-plug", ID: "test.starter", Name: LocalizedText{Chinese: "起点", English: "Starter"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.CheckDevelopment(dev.ID); err != nil {
		t.Fatal(err)
	}
	// Invalid draft stays visible in DevelopmentSources
	_, layout, _ := m.registry.Resolve(projectID, true)
	_ = os.WriteFile(filepath.Join(layout.ContentRoot, "starter-plug", "denova.plugin.json"), []byte("{invalid"), 0o600)
	sources, err := m.DevelopmentSources()
	if err != nil {
		t.Fatal(err)
	}
	foundBroken := false
	for _, s := range sources {
		if s.ID == dev.ID && s.MessageKey == "platform.sourceInvalid" {
			foundBroken = true
		}
	}
	if !foundBroken {
		t.Fatal("invalid draft hidden from DevelopmentSources")
	}
}

func TestPluginToolNamesAndBatchConflicts(t *testing.T) {
	m, projectID := testManager(t)
	if err := validateToolID(Plugin, "BadName"); err == nil {
		t.Fatal("uppercase tool id accepted")
	}
	if err := validateToolID(Plugin, strings.Repeat("a", 60)); err == nil {
		t.Fatal("overlong tool id accepted")
	}
	c1 := testCandidate(t, m, projectID, "tool", "test.plug-a", Plugin)
	c2 := testCandidate(t, m, projectID, "tool", "test.plug-b", Plugin)
	// Batch install of two plugins declaring same tool "probe" fails before commit
	state, err := m.InstallState()
	if err != nil {
		t.Fatal(err)
	}
	committed := false
	err = m.WithInstallBatch(context.Background(), state, []InstallSelection{
		{CandidateID: c1.ID, Grants: c1.Manifest.Permissions.Required},
		{CandidateID: c2.ID, Grants: c2.Manifest.Permissions.Required},
	}, func([]InstallWrite) error { committed = true; return nil })
	var pErr *Error
	if !errors.As(err, &pErr) || pErr.Code != "TOOL_NAME_CONFLICT" || committed {
		t.Fatalf("expected TOOL_NAME_CONFLICT before commit, got %v committed=%v", err, committed)
	}
	// Single install succeeds, second conflicting install fails
	testInstall(t, m, c1)
	if _, err := m.Install(c2.ID, c2.Manifest.Permissions.Required); !errors.As(err, &pErr) || pErr.Code != "TOOL_NAME_CONFLICT" {
		t.Fatalf("second plugin conflict err = %v", err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestGitHubSourcesCachingAuthUpdatesAndSubtree(t *testing.T) {
	m, _ := testManager(t)
	const commit1 = "1111111111111111111111111111111111111111"
	const commit2 = "2222222222222222222222222222222222222222"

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

	zip1 := makeRepoZIP("repo-"+commit1, "test.gh-game", "1.0.0", false)
	zip2 := makeRepoZIP("repo-"+commit2, "test.gh-game", "1.1.0", false)
	zipRenamed := makeRepoZIP("repo-"+commit2, "test.other", "1.1.0", false)
	zipWithLink := makeRepoZIP("repo-"+commit1, "test.gh-game", "1.0.0", true)

	token := "tok-alpha"
	m.ConfigureGitHubToken(func() string { return token })
	apiCalls, currentCommit := 0, commit1
	serveRenamed := false
	m.githubHTTP = &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			resp := &http.Response{Request: req, Header: http.Header{}, StatusCode: 200}
			switch req.URL.Hostname() {
			case "api.github.com":
				apiCalls++
				if req.Header.Get("Authorization") != "Bearer "+token {
					resp.StatusCode = 401
					resp.Body = io.NopCloser(strings.NewReader(`{"message":"bad token"}`))
					return resp, nil
				}
				if strings.HasSuffix(req.URL.Path, "/repos/acme/demo") {
					if req.Header.Get("If-None-Match") == `"e1"` {
						resp.StatusCode = 304
						resp.Body = io.NopCloser(bytes.NewReader(nil))
						return resp, nil
					}
					resp.Header.Set("ETag", `"e1"`)
					resp.Body = io.NopCloser(strings.NewReader(`{"default_branch":"main"}`))
					return resp, nil
				}
				if strings.HasSuffix(req.URL.Path, "/commits/main") {
					resp.Body = io.NopCloser(strings.NewReader(currentCommit + "\n"))
					return resp, nil
				}
				if strings.Contains(req.URL.Path, "ratelimit") {
					resp.StatusCode = 429
					resp.Header.Set("Retry-After", "60")
					resp.Body = io.NopCloser(strings.NewReader(`{"message":"API rate limit exceeded"}`))
					return resp, nil
				}
				resp.StatusCode = 404
				resp.Body = io.NopCloser(strings.NewReader(`{}`))
				return resp, nil
			case "codeload.github.com":
				if req.Header.Get("Authorization") != "" {
					t.Errorf("token forwarded to codeload")
				}
				switch {
				case strings.Contains(req.URL.Path, "/symlink/"):
					resp.Body = io.NopCloser(bytes.NewReader(zipWithLink))
				case strings.HasSuffix(req.URL.Path, commit2):
					if serveRenamed {
						resp.Body = io.NopCloser(bytes.NewReader(zipRenamed))
					} else {
						resp.Body = io.NopCloser(bytes.NewReader(zip2))
					}
				default:
					resp.Body = io.NopCloser(bytes.NewReader(zip1))
				}
				return resp, nil
			}
			resp.StatusCode = 502
			resp.Body = io.NopCloser(bytes.NewReader(nil))
			return resp, nil
		}),
	}

	// Pinned commit skips GitHub API completely
	pinned, err := m.PreviewGitHub(context.Background(), GitHubSource{URL: "https://github.com/acme/demo", Ref: commit1, Path: "pkg"})
	if err != nil || apiCalls != 0 {
		t.Fatalf("pinned preview: err=%v apiCalls=%d", err, apiCalls)
	}
	m.DiscardCandidate(pinned.ID)

	// Unpinned preview resolves default branch + commit, caches ETag, installs & checks updates
	cand, err := m.PreviewGitHub(context.Background(), GitHubSource{URL: "https://github.com/acme/demo", Path: "pkg"})
	if err != nil || cand.Source == nil || cand.Source.Commit != commit1 {
		t.Fatalf("preview github: %+v %v", cand, err)
	}
	rel := testInstall(t, m, cand)
	if upd, err := m.CheckGitHubUpdate(context.Background(), rel.Ref.Package); err != nil || upd.Status != "current" {
		t.Fatalf("check current update: %+v %v", upd, err)
	}
	// New commit available; identity change rejected; valid update succeeds
	currentCommit = commit2
	upd, err := m.CheckGitHubUpdate(context.Background(), rel.Ref.Package)
	if err != nil || upd.Status != "available" || upd.Source.Commit != commit2 {
		t.Fatalf("check available update: %+v %v", upd, err)
	}
	serveRenamed = true
	if _, err := m.PreviewGitHubUpdate(context.Background(), rel.Ref.Package, commit2); err == nil {
		t.Fatal("identity-changing GitHub update accepted")
	}
	serveRenamed = false
	updCand, err := m.PreviewGitHubUpdate(context.Background(), rel.Ref.Package, commit2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Install(updCand.ID, nil); err != nil {
		t.Fatal(err)
	}
	// ImportGitHub creates managed source project
	imported, err := m.ImportGitHub(context.Background(), GitHubSource{URL: "https://github.com/acme/demo", Ref: commit1, Path: "pkg"})
	if err != nil || imported.Manifest == nil || imported.Manifest.ID != "test.gh-game" {
		t.Fatalf("import github: %+v %v", imported, err)
	}
	// SourceFiles admits selected subtree while ignoring unrelated root symlink
	if _, files, err := m.SourceFiles(context.Background(), GitHubSource{URL: "https://github.com/acme/symlink", Ref: commit1, Path: "pkg"}); err != nil || files["pkg/index.html"] == nil {
		t.Fatalf("source subtree failed: %v", err)
	}
	// Rate-limit classification + invalid URL rejection
	var pErr *Error
	if _, err := m.githubGet(context.Background(), "https://api.github.com/repos/acme/ratelimit", "application/json", 1024); !errors.As(err, &pErr) || pErr.Code != "GITHUB_RATE_LIMIT" || pErr.RetryAt == "" {
		t.Fatalf("rate limit error = %v", err)
	}
	if _, err := normalizeGitHubSource(GitHubSource{URL: "http://evil.example/a/b"}); err == nil {
		t.Fatal("non-github URL accepted")
	}
	// Archive without single enclosing dir rejected
	if _, err := readGitHubArchive(testZIP(t, map[string][]byte{"a/f": []byte("1"), "b/f": []byte("2")})); err == nil {
		t.Fatal("multi-root github archive accepted")
	}
}
