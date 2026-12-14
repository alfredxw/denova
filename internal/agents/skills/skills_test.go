package skills

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

func noErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func writeSkill(t *testing.T, root, dirName, skillName, desc, agents string) {
	t.Helper()
	dir := filepath.Join(root, dirName)
	noErr(t, os.MkdirAll(dir, 0o755))
	content := DefaultContent(skillName, desc)
	if agents != "" {
		content = DefaultContent(skillName, desc, agents)
	}
	noErr(t, os.WriteFile(filepath.Join(dir, SkillFileName), []byte(content), 0o644))
}

func nameSet(list []FrontMatter) map[string]bool {
	out := make(map[string]bool, len(list))
	for _, item := range list {
		out[item.Name] = true
	}
	return out
}

func TestBackendPrecedenceFiltersAndOverrides(t *testing.T) {
	ctx, root := context.Background(), t.TempDir()
	builtin, user, ws := filepath.Join(root, "builtin"), filepath.Join(root, "user"), filepath.Join(root, "ws")
	writeSkill(t, builtin, "outline", "outline", "builtin desc", "")
	writeSkill(t, user, "outline", "outline", "user desc", "")
	writeSkill(t, ws, "outline", "outline", "workspace desc", "")
	writeSkill(t, user, "rewrite", "rewrite", "rewrite desc", "")
	dirs := []Directory{{Scope: ScopeBuiltin, Path: builtin}, {Scope: ScopeUser, Path: user, Writable: true}, {Scope: ScopeWorkspace, Path: ws, Writable: true}}

	b := NewBackend(dirs)
	if list, err := b.List(ctx); err != nil || len(list) != 2 {
		t.Fatalf("List=%v err=%v", list, err)
	}
	if got, err := b.Get(ctx, "outline"); err != nil || got.Description != "workspace desc" {
		t.Fatalf("Get=%+v err=%v", got, err)
	}
	snap, err := SnapshotFor(ctx, dirs)
	noErr(t, err)
	active := map[Scope]bool{}
	for _, s := range snap.Skills {
		if s.Name == "outline" {
			active[s.Scope] = s.Active
		}
	}
	if !active[ScopeWorkspace] || active[ScopeUser] || active[ScopeBuiltin] {
		t.Fatalf("active=%v", active)
	}
	if u, err := ReadDocument(ctx, dirs, ScopeUser, "outline"); err != nil || u.Active {
		t.Fatalf("userDoc=%+v err=%v", u, err)
	}
	if w, err := ReadDocument(ctx, dirs, ScopeWorkspace, "outline"); err != nil || !w.Active {
		t.Fatalf("wsDoc=%+v err=%v", w, err)
	}
	if s, err := SaveDocument(ctx, dirs, ScopeUser, "outline", DefaultContent("outline", "updated user")); err != nil || s.Active {
		t.Fatalf("saved=%+v err=%v", s, err)
	}

	af := t.TempDir()
	writeSkill(t, af, "writing-only", "writing-only", "w", "ide")
	writeSkill(t, af, "story-helper", "story-helper", "s", "config_manager,interactive_story")
	writeSkill(t, af, "general", "general", "g", "")
	afDirs := []Directory{{Scope: ScopeUser, Path: af, Writable: true}}
	if list, _ := NewAgentBackend(afDirs, "interactive_story", nil).List(ctx); !reflect.DeepEqual(nameSet(list), map[string]bool{"story-helper": true, "general": true}) {
		t.Fatalf("filtered=%v", list)
	}
	if list, _ := NewAgentBackend(afDirs, "interactive_story", map[string]bool{"writing-only": true, "story-helper": false}).List(ctx); !reflect.DeepEqual(nameSet(list), map[string]bool{"writing-only": true, "general": true}) {
		t.Fatalf("overrides=%v", list)
	}
	if list, _ := NewAgentBackendWithPolicy(afDirs, "ide", map[string]bool{"story-helper": true, "general": false}, true).List(ctx); !reflect.DeepEqual(nameSet(list), map[string]bool{"story-helper": true}) {
		t.Fatalf("explicit=%v", list)
	}
}

func TestDocumentAndSupportingFileCRUDRevisionsAndSecurity(t *testing.T) {
	ctx, root := context.Background(), t.TempDir()
	builtin, user, ws := filepath.Join(root, "builtin"), filepath.Join(root, "user"), filepath.Join(root, "ws")
	dirs := []Directory{{Scope: ScopeBuiltin, Path: builtin}, {Scope: ScopeUser, Path: user, Writable: true}, {Scope: ScopeWorkspace, Path: ws, Writable: true}}

	doc, err := CreateDocumentWithMetadata(ctx, dirs, ScopeUser, "beats", CreateMetadata{Description: "Line1:\n- item\nk: v", Agents: []string{"ide", "general"}, Category: CategoryWriting, Capabilities: []string{CapabilityWritingWorkflow}})
	if err != nil || doc.Name != "beats" || doc.Category != CategoryWriting || len(doc.Capabilities) != 1 || doc.Capabilities[0] != CapabilityWritingWorkflow || doc.Description != "Line1:\n- item\nk: v" {
		t.Fatalf("created=%+v err=%v", doc, err)
	}
	if _, err := CreateDocumentWithContent(ctx, dirs, ScopeUser, "beats", DefaultContent("beats", "dup")); err == nil {
		t.Fatal("duplicate create succeeded")
	}
	if _, err := SaveDocument(ctx, dirs, ScopeBuiltin, "beats", DefaultContent("beats", "ro")); err == nil {
		t.Fatal("readonly save succeeded")
	}
	if _, err := SaveDocument(ctx, dirs, ScopeUser, "beats", DefaultContent("other", "bad")); err == nil {
		t.Fatal("mismatched name save succeeded")
	}
	_ = os.WriteFile(filepath.Join(user, "beats", SkillFileName), []byte(DefaultContent("beats", "external")), 0o644)
	if _, err := SaveDocumentIfRevision(ctx, dirs, ScopeUser, "beats", DefaultContent("beats", "stale"), doc.Revision); !errors.Is(err, ErrRevisionConflict) {
		t.Fatalf("stale save err=%v", err)
	}

	created, err := CreateSkillFile(ctx, dirs, ScopeUser, "beats", "references/style.md", "# Style\n")
	if err != nil || created.Revision == "" || created.File.Path != "references/style.md" {
		t.Fatalf("create file=%+v err=%v", created, err)
	}
	if _, err := CreateSkillFile(ctx, dirs, ScopeUser, "beats", "references/style.md", "dup"); err == nil {
		t.Fatal("duplicate file create succeeded")
	}
	updated, err := SaveSkillFileIfRevision(ctx, dirs, ScopeUser, "beats", "references/style.md", "# Updated\n", created.Revision)
	if err != nil || updated.Revision == created.Revision {
		t.Fatalf("update file=%+v err=%v", updated, err)
	}
	if _, err := SaveSkillFileIfRevision(ctx, dirs, ScopeUser, "beats", "references/style.md", "# Stale\n", created.Revision); !errors.Is(err, ErrRevisionConflict) {
		t.Fatalf("stale file save err=%v", err)
	}
	if _, err := DeleteSkillFileIfRevision(ctx, dirs, ScopeUser, "beats", "references/style.md", created.Revision); !errors.Is(err, ErrRevisionConflict) {
		t.Fatalf("stale file delete err=%v", err)
	}
	if del, err := DeleteSkillFileIfRevision(ctx, dirs, ScopeUser, "beats", "references/style.md", updated.Revision); err != nil || del.Path != "references/style.md" {
		t.Fatalf("delete file=%+v err=%v", del, err)
	}
	if _, err := ReadSkillFile(ctx, dirs, ScopeUser, "beats", "../outside.md"); err == nil {
		t.Fatal("traversal allowed")
	}
	if _, err := SaveSkillFile(ctx, dirs, ScopeUser, "beats", SkillFileName, "bad"); err == nil {
		t.Fatal("SKILL.md save via SaveSkillFile allowed")
	}

	_, _ = CreateSkillFile(ctx, dirs, ScopeUser, "beats", "references/note.md", "keep")
	moved, err := SaveDocumentAs(ctx, dirs, ScopeUser, "beats", ScopeWorkspace, "beats2", DefaultContent("beats2", "moved"))
	if err != nil || moved.Scope != ScopeWorkspace || moved.Name != "beats2" {
		t.Fatalf("moved=%+v err=%v", moved, err)
	}
	if _, err := os.Stat(filepath.Join(user, "beats", SkillFileName)); !os.IsNotExist(err) {
		t.Fatal("old editable skill remained after move")
	}
	if data, err := os.ReadFile(filepath.Join(ws, "beats2", "references", "note.md")); err != nil || string(data) != "keep" {
		t.Fatalf("moved ref=%q err=%v", data, err)
	}
	writeSkill(t, builtin, "base", "base", "builtin", "")
	_, err = SaveDocumentAs(ctx, dirs, ScopeBuiltin, "base", ScopeUser, "base", DefaultContent("base", "override"))
	noErr(t, err)
	if _, err := os.Stat(filepath.Join(builtin, "base", SkillFileName)); err != nil {
		t.Fatal("readonly source removed")
	}
	if _, err := SaveDocumentAs(ctx, dirs, ScopeUser, "base", ScopeWorkspace, "beats2", DefaultContent("beats2", "conflict")); err == nil {
		t.Fatal("SaveDocumentAs overwrote existing target")
	}

	if runtime.GOOS != "windows" {
		outside := filepath.Join(root, "outside")
		_ = os.MkdirAll(outside, 0o755)
		secret := filepath.Join(outside, "secret.md")
		_ = os.WriteFile(secret, []byte("outside"), 0o644)
		skillDir := filepath.Join(user, "base")
		_ = os.MkdirAll(filepath.Join(skillDir, "references"), 0o755)
		_ = os.Symlink(secret, filepath.Join(skillDir, "references", "link.md"))
		_ = os.Symlink(outside, filepath.Join(skillDir, "dir-link"))
		for _, p := range []string{"references/link.md", "dir-link/secret.md"} {
			if _, err := ReadSkillFile(ctx, dirs, ScopeUser, "base", p); err == nil {
				t.Fatalf("ReadSkillFile(%s) allowed symlink escape", p)
			}
			if _, err := SaveSkillFile(ctx, dirs, ScopeUser, "base", p, "x"); err == nil {
				t.Fatalf("SaveSkillFile(%s) allowed symlink escape", p)
			}
		}
		_ = os.Remove(filepath.Join(skillDir, SkillFileName))
		_ = os.Symlink(secret, filepath.Join(skillDir, SkillFileName))
		if _, err := SaveDocument(ctx, dirs, ScopeUser, "base", DefaultContent("base", "x")); err == nil {
			t.Fatal("SaveDocument allowed symlinked SKILL.md")
		}
		if b, _ := os.ReadFile(secret); string(b) != "outside" {
			t.Fatalf("outside file modified: %q", b)
		}
	}
}

func TestExplicitInvocationsSharedLibraryAndMigration(t *testing.T) {
	ctx, root := context.Background(), t.TempDir()
	writeSkill(t, root, "a", "alpha", "Alpha", "ide")
	writeSkill(t, root, "ap", "alpha-plus", "Alpha plus", "ide")
	writeSkill(t, root, "b", "beta", "Beta", "ide")
	writeSkill(t, root, "g", "game-only", "Game", "interactive_story")
	backend := NewAgentBackend([]Directory{{Scope: ScopeUser, Path: root}}, "ide", map[string]bool{"alpha-plus": false})
	got := backend.ResolveExplicitInvocations(ctx, "docs/alpha https://example.com/beta /alpha-plus /alpha_suffix 中文/alpha，/beta，重复/alpha，/missing，/beta/file")
	if len(got) != 2 || got[0].Name != "alpha" || got[1].Name != "beta" {
		t.Fatalf("explicit=%+v", got)
	}
	formatted := FormatForModel(Skill{FrontMatter: FrontMatter{Name: "alpha", Description: "Alpha"}, Content: strings.Repeat("界", 100)}, 180)
	if len(formatted) > 180 || !utf8.ValidString(formatted) || !strings.HasPrefix(formatted, "# Skill: alpha") || !strings.Contains(formatted, "instructions truncated") {
		t.Fatalf("formatted=%q", formatted)
	}

	home, data, builtin := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	shared := filepath.Join(home, ".agents", "skills")
	writeSkill(t, shared, "shared-only", "shared-only", "Shared", "")
	writeSkill(t, shared, "collision", "collision", "Shared ver", "")
	writeSkill(t, builtin, "collision", "collision", "Builtin ver", "")
	dirs := NewDirectories(builtin, data, "")
	if snap, err := SnapshotFor(ctx, dirs); err != nil || len(snap.Skills) != 3 || snap.SharedEnabled {
		t.Fatalf("snap=%+v err=%v", snap, err)
	}
	if _, err := NewAgentBackend(dirs, "ide", map[string]bool{"shared-only": true}).Get(ctx, "shared-only"); err == nil {
		t.Fatal("shared skill loaded without opt-in")
	}
	noErr(t, SetSharedEnabled(ctx, dirs, true))
	if got, err := NewAgentBackend(dirs, "ide", nil).Get(ctx, "collision"); err != nil || got.Description != "Builtin ver" {
		t.Fatalf("precedence=%+v err=%v", got, err)
	}
	noErr(t, SetLibraryEnabled(ctx, dirs, ScopeShared, "shared-only", false))
	if _, err := NewAgentBackend(NewDirectories(builtin, data, ""), "ide", map[string]bool{"shared-only": true}).Get(ctx, "shared-only"); err == nil {
		t.Fatal("override bypassed library disable")
	}
	if _, err := SaveDocument(ctx, dirs, ScopeShared, "shared-only", "x"); err == nil {
		t.Fatal("shared scope writable")
	}
	if runtime.GOOS != "windows" {
		src := t.TempDir()
		writeSkill(t, src, "linked", "different-name", "Linked", "")
		_ = os.Symlink(filepath.Join(src, "linked"), filepath.Join(shared, "linked"))
		if doc, err := ReadDocument(ctx, NewDirectories("", data, ""), ScopeShared, "different-name"); err != nil || doc.Editable {
			t.Fatalf("linked=%+v err=%v", doc, err)
		}
	}

	for _, dirName := range []string{".denova", ".nova"} {
		for _, reg := range []string{"", "projects.json", "books.json"} {
			ws := t.TempDir()
			priv := filepath.Join(ws, dirName)
			src := filepath.Join(priv, "skills", "ex", SkillFileName)
			_ = os.MkdirAll(filepath.Dir(src), 0o700)
			_ = os.WriteFile(src, []byte(DefaultContent("ex", "Ex")), 0o600)
			if reg != "" {
				_ = os.WriteFile(filepath.Join(priv, reg), []byte("{}"), 0o600)
			}
			noErr(t, MigrateWorkspaceSkills(ws))
			_, err := os.Stat(filepath.Join(ws, "skills", "ex", SkillFileName))
			if (reg != "") != os.IsNotExist(err) {
				t.Fatalf("dir=%s reg=%s stat err=%v", dirName, reg, err)
			}
		}
	}
}

func TestPreviewDirectoryAndRemoteArchiveDownload(t *testing.T) {
	ctx, root := context.Background(), t.TempDir()
	writeSkill(t, root, ".", "root-skill", "r", "")
	writeSkill(t, root, "skills/flat", "flat", "f", "")
	writeSkill(t, root, "skills/cat/nested", "nested", "n", "")
	writeSkill(t, root, ".agents/skills/ag", "ag", "a", "")
	writeSkill(t, root, "skills/dup1", "same", "d1", "")
	writeSkill(t, root, "skills/dup2", "same", "d2", "")
	_ = os.MkdirAll(filepath.Join(root, "skills", "bad"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "skills", "bad", SkillFileName), []byte("---\nname: bad\n---\n"), 0o644)

	prev, err := PreviewDirectory(ctx, nil, "", root)
	noErr(t, err)
	found, dups, bad := map[string]bool{}, 0, false
	for _, c := range prev.Candidates {
		if c.Name != "" {
			found[c.Name] = true
		}
		if c.Name == "same" && c.Conflict {
			dups++
		}
		if c.SourcePath == "skills/bad" && c.InvalidReason != "" {
			bad = true
		}
	}
	if !found["root-skill"] || !found["flat"] || !found["nested"] || !found["ag"] || dups != 2 || !bad {
		t.Fatalf("preview=%+v", prev.Candidates)
	}

	for _, raw := range []string{"", "http://example.com/a.zip"} {
		if _, err := DownloadRemoteArchive(ctx, raw); err == nil {
			t.Fatalf("expected error for %q", raw)
		}
	}
	useTLS := func(h http.HandlerFunc) (string, func()) {
		srv := httptest.NewTLSServer(h)
		prevClient := skillInstallHTTPClient
		skillInstallHTTPClient = srv.Client()
		return srv.URL, func() { skillInstallHTTPClient = prevClient; srv.Close() }
	}
	u, restore := useTLS(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", strconv.FormatInt(MaxInstallArchiveBytes+1, 10))
		w.WriteHeader(http.StatusOK)
	})
	_, err = DownloadRemoteArchive(ctx, u+"/big.zip")
	restore()
	if err == nil || !strings.Contains(err.Error(), "32MB") {
		t.Fatalf("oversized err=%v", err)
	}
	u, restore = useTLS(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>no</html>")) })
	_, err = DownloadRemoteArchive(ctx, u+"/tree")
	restore()
	if err == nil || !strings.Contains(err.Error(), "not a ZIP archive") {
		t.Fatalf("non-zip err=%v", err)
	}

	var connects atomic.Int32
	stubProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		connects.Add(1)
		http.Error(w, "unavailable", http.StatusBadGateway)
	}))
	t.Cleanup(stubProxy.Close)
	setProxyEnv(t, stubProxy.URL)
	c := newSkillInstallHTTPClient()
	c.Timeout = 2 * time.Second
	t.Cleanup(c.CloseIdleConnections)
	if resp, err := c.Get("https://archive.invalid/r.zip"); err == nil || connects.Load() != 1 {
		if resp != nil {
			resp.Body.Close()
		}
		t.Fatalf("proxy not used: connects=%d err=%v", connects.Load(), err)
	}

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("bundle/skills/proxied/SKILL.md")
	_, _ = w.Write([]byte(DefaultContent("proxied", "Proxied")))
	_ = zw.Close()
	archive := buf.Bytes()

	conns := useArchiveProxy(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Host+r.URL.Path == "archive.invalid/start" {
			http.Redirect(w, r, "https://cdn.invalid/skills.zip", http.StatusFound)
		} else {
			_, _ = w.Write(archive)
		}
	})
	if data, err := DownloadRemoteArchive(ctx, "https://archive.invalid/start"); err != nil || !bytes.Equal(data, archive) {
		t.Fatalf("proxied err=%v len=%d", err, len(data))
	}
	var gotConns []string
	for len(conns) > 0 {
		gotConns = append(gotConns, <-conns)
	}
	if !reflect.DeepEqual(gotConns, []string{"archive.invalid:443", "cdn.invalid:443"}) {
		t.Fatalf("connects=%v", gotConns)
	}
	for _, dest := range []string{"https://127.0.0.1/p.zip", "https://localhost/p.zip", "https://10.0.0.1/p.zip", "http://archive.invalid/p.zip", "https://u:p@archive.invalid/p.zip"} {
		conns := useArchiveProxy(t, func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, dest, http.StatusFound) })
		if _, err := DownloadRemoteArchive(ctx, "https://archive.invalid/start"); err == nil || len(conns) != 1 {
			t.Fatalf("unsafe redirect %s allowed: conns=%d err=%v", dest, len(conns), err)
		}
	}
}

func setProxyEnv(t *testing.T, url string) {
	t.Helper()
	for _, k := range []string{"HTTPS_PROXY", "https_proxy"} {
		t.Setenv(k, url)
	}
	for _, k := range []string{"NO_PROXY", "no_proxy"} {
		t.Setenv(k, "")
	}
}

func useArchiveProxy(t *testing.T, handler http.HandlerFunc) <-chan string {
	t.Helper()
	certSrv := httptest.NewTLSServer(handler)
	srvTLS := certSrv.TLS.Clone()
	trusted := http.DefaultTransport.(*http.Transport).Clone()
	trusted.TLSClientConfig = certSrv.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	trusted.TLSClientConfig.ServerName = "example.com"
	certSrv.Close()
	prevTransport := http.DefaultTransport
	http.DefaultTransport = trusted
	t.Cleanup(func() { http.DefaultTransport = prevTransport })
	connects := make(chan string, 20)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		connects <- r.Host
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
		_, _ = fmt.Fprint(conn, "HTTP/1.1 200 Connection Established\r\n\r\n")
		tunnel := tls.Server(conn, srvTLS)
		defer tunnel.Close()
		if req, err := http.ReadRequest(bufio.NewReader(tunnel)); err == nil {
			defer req.Body.Close()
			rec := httptest.NewRecorder()
			handler(rec, req)
			res := rec.Result()
			defer res.Body.Close()
			res.Close = true
			_ = res.Write(tunnel)
		}
	}))
	t.Cleanup(proxy.Close)
	setProxyEnv(t, proxy.URL)
	prevClient := skillInstallHTTPClient
	client := newSkillInstallHTTPClient()
	client.Timeout = 2 * time.Second
	skillInstallHTTPClient = client
	t.Cleanup(func() { client.CloseIdleConnections(); skillInstallHTTPClient = prevClient })
	return connects
}
