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
func must[T any](v T, err error) func(*testing.T) T {
	return func(t *testing.T) T { t.Helper(); noErr(t, err); return v }
}
func wantErr[T any](_ T, err error) func(*testing.T, error, string) {
	return func(t *testing.T, target error, label string) {
		t.Helper()
		if err == nil || (target != nil && !errors.Is(err, target)) {
			t.Fatalf("%s: err=%v want=%v", label, err, target)
		}
	}
}

func writeSkill(t *testing.T, root, dirName, skillName, desc, agents string) {
	t.Helper()
	dir := filepath.Join(root, dirName)
	noErr(t, os.MkdirAll(dir, 0o755))
	noErr(t, os.WriteFile(filepath.Join(dir, SkillFileName), []byte(DefaultContent(skillName, desc, agents)), 0o644))
}

func listNames(t *testing.T, b *Backend, ctx context.Context) map[string]bool {
	t.Helper()
	list := must(b.List(ctx))(t)
	out := make(map[string]bool, len(list))
	for _, it := range list {
		out[it.Name] = true
	}
	return out
}

func TestSkillsPrecedenceDocumentsAndSecurity(t *testing.T) {
	ctx, root := context.Background(), t.TempDir()
	builtin, user, ws := filepath.Join(root, "builtin"), filepath.Join(root, "user"), filepath.Join(root, "ws")
	for _, s := range [][4]string{{builtin, "outline", "outline", "builtin"}, {user, "outline", "outline", "user"}, {ws, "outline", "outline", "workspace"}, {user, "rewrite", "rewrite", "rewrite"}} {
		writeSkill(t, s[0], s[1], s[2], s[3], "")
	}
	dirs := []Directory{{Scope: ScopeBuiltin, Path: builtin}, {Scope: ScopeUser, Path: user, Writable: true}, {Scope: ScopeWorkspace, Path: ws, Writable: true}}
	if got := listNames(t, NewBackend(dirs), ctx); len(got) != 2 {
		t.Fatalf("List=%v", got)
	}
	if got := must(NewBackend(dirs).Get(ctx, "outline"))(t); got.Description != "workspace" {
		t.Fatalf("Get=%+v", got)
	}
	if must(ReadDocument(ctx, dirs, ScopeUser, "outline"))(t).Active || !must(ReadDocument(ctx, dirs, ScopeWorkspace, "outline"))(t).Active {
		t.Fatal("active precedence mismatch")
	}

	af := t.TempDir()
	for _, s := range [][4]string{{"w", "writing-only", "w", "ide"}, {"s", "story-helper", "s", "config_manager,interactive_story"}, {"g", "general", "g", ""}} {
		writeSkill(t, af, s[0], s[1], s[2], s[3])
	}
	afDirs := []Directory{{Scope: ScopeUser, Path: af, Writable: true}}
	for _, tc := range []struct {
		b    *Backend
		want map[string]bool
	}{
		{NewAgentBackend(afDirs, "interactive_story", nil), map[string]bool{"story-helper": true, "general": true}},
		{NewAgentBackend(afDirs, "interactive_story", map[string]bool{"writing-only": true, "story-helper": false}), map[string]bool{"writing-only": true, "general": true}},
		{NewAgentBackendWithPolicy(afDirs, "ide", map[string]bool{"story-helper": true, "general": false}, true), map[string]bool{"story-helper": true}},
	} {
		if got := listNames(t, tc.b, ctx); !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("got=%v want=%v", got, tc.want)
		}
	}

	doc := must(CreateDocumentWithMetadata(ctx, dirs, ScopeUser, "beats", CreateMetadata{Description: "Line1:\n- item\nk: v", Agents: []string{"ide", "general"}, Category: "writing", Capabilities: []string{CapabilityWritingWorkflow}}))(t)
	if doc.Category != "writing" || len(doc.Capabilities) != 1 || doc.Description != "Line1:\n- item\nk: v" {
		t.Fatalf("created=%+v", doc)
	}
	_ = os.WriteFile(filepath.Join(user, "beats", SkillFileName), []byte(DefaultContent("beats", "ext")), 0o644)
	wantErr(CreateDocumentWithContent(ctx, dirs, ScopeUser, "beats", DefaultContent("beats", "dup")))(t, nil, "duplicate create")
	wantErr(SaveDocumentIfRevision(ctx, dirs, ScopeBuiltin, "beats", DefaultContent("beats", "ro"), ""))(t, nil, "readonly save")
	wantErr(SaveDocumentIfRevision(ctx, dirs, ScopeUser, "beats", DefaultContent("other", "bad"), ""))(t, nil, "mismatched name")
	wantErr(SaveDocumentIfRevision(ctx, dirs, ScopeUser, "beats", DefaultContent("beats", "stale"), doc.Revision))(t, ErrRevisionConflict, "stale save")

	created := must(CreateSkillFile(ctx, dirs, ScopeUser, "beats", "references/style.md", "# Style\n"))(t)
	updated := must(SaveSkillFileIfRevision(ctx, dirs, ScopeUser, "beats", "references/style.md", "# Upd\n", created.Revision))(t)
	wantErr(SaveSkillFileIfRevision(ctx, dirs, ScopeUser, "beats", "references/style.md", "stale", created.Revision))(t, ErrRevisionConflict, "stale file")
	if del := must(DeleteSkillFileIfRevision(ctx, dirs, ScopeUser, "beats", "references/style.md", updated.Revision))(t); del.Path != "references/style.md" {
		t.Fatalf("delete file=%+v", del)
	}
	wantErr(ReadSkillFile(ctx, dirs, ScopeUser, "beats", "../outside.md"))(t, nil, "traversal")
	wantErr(SaveSkillFileIfRevision(ctx, dirs, ScopeUser, "beats", SkillFileName, "bad", ""))(t, nil, "entry via file API")

	must(CreateSkillFile(ctx, dirs, ScopeUser, "beats", "references/note.md", "keep"))(t)
	if moved := must(SaveDocumentAsIfRevision(ctx, dirs, ScopeUser, "beats", ScopeWorkspace, "beats2", DefaultContent("beats2", "moved"), ""))(t); moved.Scope != ScopeWorkspace || moved.Name != "beats2" {
		t.Fatalf("moved=%+v", moved)
	}
	if b, _ := os.ReadFile(filepath.Join(ws, "beats2", "references", "note.md")); string(b) != "keep" {
		t.Fatalf("moved ref=%q", b)
	}
	writeSkill(t, builtin, "base", "base", "builtin", "")
	must(SaveDocumentAsIfRevision(ctx, dirs, ScopeBuiltin, "base", ScopeUser, "base", DefaultContent("base", "override"), ""))(t)
	must(os.Stat(filepath.Join(builtin, "base", SkillFileName)))(t)

	if runtime.GOOS != "windows" {
		outside, skillDir := filepath.Join(root, "outside"), filepath.Join(user, "base")
		secret := filepath.Join(outside, "secret.md")
		_ = os.MkdirAll(outside, 0o755)
		_ = os.WriteFile(secret, []byte("outside"), 0o644)
		_ = os.MkdirAll(filepath.Join(skillDir, "references"), 0o755)
		_ = os.Symlink(secret, filepath.Join(skillDir, "references", "link.md"))
		_ = os.Symlink(outside, filepath.Join(skillDir, "dir-link"))
		for _, p := range []string{"references/link.md", "dir-link/secret.md"} {
			wantErr(ReadSkillFile(ctx, dirs, ScopeUser, "base", p))(t, nil, "read symlink "+p)
			wantErr(SaveSkillFileIfRevision(ctx, dirs, ScopeUser, "base", p, "x", ""))(t, nil, "save symlink "+p)
		}
		_ = os.Remove(filepath.Join(skillDir, SkillFileName))
		_ = os.Symlink(secret, filepath.Join(skillDir, SkillFileName))
		wantErr(SaveDocumentIfRevision(ctx, dirs, ScopeUser, "base", DefaultContent("base", "x"), ""))(t, nil, "symlink SKILL.md")
		if b, _ := os.ReadFile(secret); string(b) != "outside" {
			t.Fatalf("outside modified: %q", b)
		}
	}
}

func TestExplicitInvocationsSharedMigrationAndRemoteInstall(t *testing.T) {
	ctx, root := context.Background(), t.TempDir()
	for _, s := range [][3]string{{"a", "alpha", "Alpha"}, {"ap", "alpha-plus", "Alpha+"}, {"b", "beta", "Beta"}} {
		writeSkill(t, root, s[0], s[1], s[2], "ide")
	}
	got := NewAgentBackend([]Directory{{Scope: ScopeUser, Path: root}}, "ide", map[string]bool{"alpha-plus": false}).
		resolveExplicitInvocations(ctx, "docs/alpha https://example.com/beta /alpha-plus /alpha_suffix 中文/alpha，/beta，重复/alpha，/missing，/beta/file")
	if len(got) != 2 || got[0].Name != "alpha" || got[1].Name != "beta" {
		t.Fatalf("explicit=%+v", got)
	}
	if formatted := FormatForModel(Skill{FrontMatter: FrontMatter{Name: "alpha", Description: "Alpha"}, Content: strings.Repeat("界", 100)}, 180); len(formatted) > 180 || !utf8.ValidString(formatted) || !strings.Contains(formatted, "instructions truncated") {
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
	if snap := must(SnapshotFor(ctx, dirs))(t); len(snap.Skills) != 3 || snap.SharedEnabled {
		t.Fatalf("snap=%+v", snap)
	}
	wantErr(NewAgentBackend(dirs, "ide", map[string]bool{"shared-only": true}).Get(ctx, "shared-only"))(t, nil, "shared without opt-in")
	noErr(t, SetSharedEnabled(ctx, dirs, true))
	if s := must(NewAgentBackend(dirs, "ide", nil).Get(ctx, "collision"))(t); s.Description != "Builtin ver" {
		t.Fatalf("precedence=%+v", s)
	}
	noErr(t, SetLibraryEnabled(ctx, dirs, ScopeShared, "shared-only", false))
	wantErr(NewAgentBackend(NewDirectories(builtin, data, ""), "ide", map[string]bool{"shared-only": true}).Get(ctx, "shared-only"))(t, nil, "override bypassed library disable")
	for _, dirName := range [2]string{".denova", ".nova"} {
		for _, reg := range [3]string{"", "projects.json", "books.json"} {
			ws := t.TempDir()
			src := filepath.Join(ws, dirName, "skills", "ex", SkillFileName)
			_ = os.MkdirAll(filepath.Dir(src), 0o700)
			_ = os.WriteFile(src, []byte(DefaultContent("ex", "Ex")), 0o600)
			if reg != "" {
				_ = os.WriteFile(filepath.Join(ws, dirName, reg), []byte("{}"), 0o600)
			}
			noErr(t, migrateWorkspaceSkills(ws))
			if _, err := os.Stat(filepath.Join(ws, "skills", "ex", SkillFileName)); (reg != "") != os.IsNotExist(err) {
				t.Fatalf("dir=%s reg=%s err=%v", dirName, reg, err)
			}
		}
	}

	pRoot := t.TempDir()
	for _, s := range [][3]string{{".", "root-skill", "r"}, {"skills/flat", "flat", "f"}, {"skills/cat/nested", "nested", "n"}, {"skills/dup1", "same", "d1"}, {"skills/dup2", "same", "d2"}} {
		writeSkill(t, pRoot, s[0], s[1], s[2], "")
	}
	_ = os.MkdirAll(filepath.Join(pRoot, "skills", "bad"), 0o755)
	_ = os.WriteFile(filepath.Join(pRoot, "skills", "bad", SkillFileName), []byte("---\nname: bad\n---\n"), 0o644)
	if prev := must(PreviewDirectory(ctx, nil, "", pRoot))(t); len(prev.Candidates) != 6 {
		t.Fatalf("preview=%+v", prev.Candidates)
	}

	wantErr(DownloadRemoteArchive(ctx, "http://example.com/a.zip"))(t, nil, "http accepted")
	for _, tc := range []struct {
		path, want string
		h          http.HandlerFunc
	}{
		{"/big.zip", "32MB", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", strconv.FormatInt(maxInstallArchiveBytes+1, 10))
			w.WriteHeader(200)
		}},
		{"/tree", "not a ZIP archive", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>no</html>")) }},
	} {
		srv, prev := httptest.NewTLSServer(tc.h), skillInstallHTTPClient
		skillInstallHTTPClient = srv.Client()
		_, err := DownloadRemoteArchive(ctx, srv.URL+tc.path)
		skillInstallHTTPClient = prev
		srv.Close()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s err=%v want %q", tc.path, err, tc.want)
		}
	}

	var connects atomic.Int32
	stubProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { connects.Add(1); http.Error(w, "no", 502) }))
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
	if data := must(DownloadRemoteArchive(ctx, "https://archive.invalid/start"))(t); !bytes.Equal(data, archive) || len(conns) != 2 {
		t.Fatalf("proxied conns=%d", len(conns))
	}
	for _, dest := range []string{"https://127.0.0.1/p.zip", "https://localhost/p.zip", "https://10.0.0.1/p.zip", "http://archive.invalid/p.zip", "https://u:p@archive.invalid/p.zip"} {
		cs := useArchiveProxy(t, func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, dest, http.StatusFound) })
		if _, err := DownloadRemoteArchive(ctx, "https://archive.invalid/start"); err == nil || len(cs) != 1 {
			t.Fatalf("unsafe redirect %s: conns=%d err=%v", dest, len(cs), err)
		}
	}
}

func setProxyEnv(t *testing.T, u string) {
	t.Helper()
	for k, v := range map[string]string{"HTTPS_PROXY": u, "https_proxy": u, "NO_PROXY": "", "no_proxy": ""} {
		t.Setenv(k, v)
	}
}

func useArchiveProxy(t *testing.T, handler http.HandlerFunc) <-chan string {
	t.Helper()
	certSrv := httptest.NewTLSServer(handler)
	srvTLS, trusted := certSrv.TLS.Clone(), http.DefaultTransport.(*http.Transport).Clone()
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
	prevClient, client := skillInstallHTTPClient, newSkillInstallHTTPClient()
	client.Timeout = 2 * time.Second
	skillInstallHTTPClient = client
	t.Cleanup(func() { client.CloseIdleConnections(); skillInstallHTTPClient = prevClient })
	return connects
}
