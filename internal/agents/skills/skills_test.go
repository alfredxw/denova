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

func TestSkillsPrecedenceDocumentsAndSecurity(t *testing.T) {
	ctx, root := context.Background(), t.TempDir()
	builtin, user, ws := filepath.Join(root, "builtin"), filepath.Join(root, "user"), filepath.Join(root, "ws")
	writeSkill(t, builtin, "outline", "outline", "builtin", "")
	writeSkill(t, user, "outline", "outline", "user", "")
	writeSkill(t, ws, "outline", "outline", "workspace", "")
	writeSkill(t, user, "rewrite", "rewrite", "rewrite", "")
	dirs := []Directory{{Scope: ScopeBuiltin, Path: builtin}, {Scope: ScopeUser, Path: user, Writable: true}, {Scope: ScopeWorkspace, Path: ws, Writable: true}}

	if list, err := NewBackend(dirs).List(ctx); err != nil || len(list) != 2 {
		t.Fatalf("List=%v err=%v", list, err)
	}
	if got, err := NewBackend(dirs).Get(ctx, "outline"); err != nil || got.Description != "workspace" {
		t.Fatalf("Get=%+v err=%v", got, err)
	}
	if u, err := ReadDocument(ctx, dirs, ScopeUser, "outline"); err != nil || u.Active {
		t.Fatalf("userDoc=%+v err=%v", u, err)
	}
	if w, err := ReadDocument(ctx, dirs, ScopeWorkspace, "outline"); err != nil || !w.Active {
		t.Fatalf("wsDoc=%+v err=%v", w, err)
	}

	af := t.TempDir()
	writeSkill(t, af, "w", "writing-only", "w", "ide")
	writeSkill(t, af, "s", "story-helper", "s", "config_manager,interactive_story")
	writeSkill(t, af, "g", "general", "g", "")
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

	doc, err := CreateDocumentWithMetadata(ctx, dirs, ScopeUser, "beats", CreateMetadata{Description: "Line1:\n- item\nk: v", Agents: []string{"ide", "general"}, Category: CategoryWriting, Capabilities: []string{CapabilityWritingWorkflow}})
	if err != nil || doc.Category != CategoryWriting || len(doc.Capabilities) != 1 || doc.Description != "Line1:\n- item\nk: v" {
		t.Fatalf("created=%+v err=%v", doc, err)
	}
	if _, err := CreateDocumentWithContent(ctx, dirs, ScopeUser, "beats", DefaultContent("beats", "dup")); err == nil {
		t.Fatal("duplicate create")
	}
	if _, err := SaveDocument(ctx, dirs, ScopeBuiltin, "beats", DefaultContent("beats", "ro")); err == nil {
		t.Fatal("readonly save")
	}
	if _, err := SaveDocument(ctx, dirs, ScopeUser, "beats", DefaultContent("other", "bad")); err == nil {
		t.Fatal("mismatched name")
	}
	_ = os.WriteFile(filepath.Join(user, "beats", SkillFileName), []byte(DefaultContent("beats", "ext")), 0o644)
	if _, err := SaveDocumentIfRevision(ctx, dirs, ScopeUser, "beats", DefaultContent("beats", "stale"), doc.Revision); !errors.Is(err, ErrRevisionConflict) {
		t.Fatalf("stale save=%v", err)
	}

	created, err := CreateSkillFile(ctx, dirs, ScopeUser, "beats", "references/style.md", "# Style\n")
	noErr(t, err)
	updated, err := SaveSkillFileIfRevision(ctx, dirs, ScopeUser, "beats", "references/style.md", "# Upd\n", created.Revision)
	noErr(t, err)
	if _, err := SaveSkillFileIfRevision(ctx, dirs, ScopeUser, "beats", "references/style.md", "stale", created.Revision); !errors.Is(err, ErrRevisionConflict) {
		t.Fatalf("stale file=%v", err)
	}
	if del, err := DeleteSkillFileIfRevision(ctx, dirs, ScopeUser, "beats", "references/style.md", updated.Revision); err != nil || del.Path != "references/style.md" {
		t.Fatalf("delete file=%+v err=%v", del, err)
	}
	if _, err := ReadSkillFile(ctx, dirs, ScopeUser, "beats", "../outside.md"); err == nil {
		t.Fatal("traversal allowed")
	}
	if _, err := SaveSkillFile(ctx, dirs, ScopeUser, "beats", SkillFileName, "bad"); err == nil {
		t.Fatal("SKILL.md via SaveSkillFile")
	}

	_, _ = CreateSkillFile(ctx, dirs, ScopeUser, "beats", "references/note.md", "keep")
	moved, err := SaveDocumentAs(ctx, dirs, ScopeUser, "beats", ScopeWorkspace, "beats2", DefaultContent("beats2", "moved"))
	if err != nil || moved.Scope != ScopeWorkspace || moved.Name != "beats2" {
		t.Fatalf("moved=%+v err=%v", moved, err)
	}
	if b, _ := os.ReadFile(filepath.Join(ws, "beats2", "references", "note.md")); string(b) != "keep" {
		t.Fatalf("moved ref=%q", b)
	}
	writeSkill(t, builtin, "base", "base", "builtin", "")
	_, err = SaveDocumentAs(ctx, dirs, ScopeBuiltin, "base", ScopeUser, "base", DefaultContent("base", "override"))
	noErr(t, err)
	if _, err := os.Stat(filepath.Join(builtin, "base", SkillFileName)); err != nil {
		t.Fatal("readonly source removed")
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
				t.Fatalf("ReadSkillFile(%s) symlink escape", p)
			}
			if _, err := SaveSkillFile(ctx, dirs, ScopeUser, "base", p, "x"); err == nil {
				t.Fatalf("SaveSkillFile(%s) symlink escape", p)
			}
		}
		_ = os.Remove(filepath.Join(skillDir, SkillFileName))
		_ = os.Symlink(secret, filepath.Join(skillDir, SkillFileName))
		if _, err := SaveDocument(ctx, dirs, ScopeUser, "base", DefaultContent("base", "x")); err == nil {
			t.Fatal("symlink SKILL.md saved")
		}
		if b, _ := os.ReadFile(secret); string(b) != "outside" {
			t.Fatalf("outside modified: %q", b)
		}
	}
}

func TestExplicitInvocationsSharedMigrationAndRemoteInstall(t *testing.T) {
	ctx, root := context.Background(), t.TempDir()
	writeSkill(t, root, "a", "alpha", "Alpha", "ide")
	writeSkill(t, root, "ap", "alpha-plus", "Alpha+", "ide")
	writeSkill(t, root, "b", "beta", "Beta", "ide")
	got := NewAgentBackend([]Directory{{Scope: ScopeUser, Path: root}}, "ide", map[string]bool{"alpha-plus": false}).
		ResolveExplicitInvocations(ctx, "docs/alpha https://example.com/beta /alpha-plus /alpha_suffix 中文/alpha，/beta，重复/alpha，/missing，/beta/file")
	if len(got) != 2 || got[0].Name != "alpha" || got[1].Name != "beta" {
		t.Fatalf("explicit=%+v", got)
	}
	formatted := FormatForModel(Skill{FrontMatter: FrontMatter{Name: "alpha", Description: "Alpha"}, Content: strings.Repeat("界", 100)}, 180)
	if len(formatted) > 180 || !utf8.ValidString(formatted) || !strings.Contains(formatted, "instructions truncated") {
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
		t.Fatal("shared loaded without opt-in")
	}
	noErr(t, SetSharedEnabled(ctx, dirs, true))
	if s, err := NewAgentBackend(dirs, "ide", nil).Get(ctx, "collision"); err != nil || s.Description != "Builtin ver" {
		t.Fatalf("precedence=%+v err=%v", s, err)
	}
	noErr(t, SetLibraryEnabled(ctx, dirs, ScopeShared, "shared-only", false))
	if _, err := NewAgentBackend(NewDirectories(builtin, data, ""), "ide", map[string]bool{"shared-only": true}).Get(ctx, "shared-only"); err == nil {
		t.Fatal("override bypassed library disable")
	}
	for _, dirName := range []string{".denova", ".nova"} {
		for _, reg := range []string{"", "projects.json", "books.json"} {
			ws := t.TempDir()
			src := filepath.Join(ws, dirName, "skills", "ex", SkillFileName)
			_ = os.MkdirAll(filepath.Dir(src), 0o700)
			_ = os.WriteFile(src, []byte(DefaultContent("ex", "Ex")), 0o600)
			if reg != "" {
				_ = os.WriteFile(filepath.Join(ws, dirName, reg), []byte("{}"), 0o600)
			}
			noErr(t, MigrateWorkspaceSkills(ws))
			_, err := os.Stat(filepath.Join(ws, "skills", "ex", SkillFileName))
			if (reg != "") != os.IsNotExist(err) {
				t.Fatalf("dir=%s reg=%s err=%v", dirName, reg, err)
			}
		}
	}

	pRoot := t.TempDir()
	writeSkill(t, pRoot, ".", "root-skill", "r", "")
	writeSkill(t, pRoot, "skills/flat", "flat", "f", "")
	writeSkill(t, pRoot, "skills/cat/nested", "nested", "n", "")
	writeSkill(t, pRoot, "skills/dup1", "same", "d1", "")
	writeSkill(t, pRoot, "skills/dup2", "same", "d2", "")
	_ = os.MkdirAll(filepath.Join(pRoot, "skills", "bad"), 0o755)
	_ = os.WriteFile(filepath.Join(pRoot, "skills", "bad", SkillFileName), []byte("---\nname: bad\n---\n"), 0o644)
	prev, err := PreviewDirectory(ctx, nil, "", pRoot)
	noErr(t, err)
	if len(prev.Candidates) != 6 {
		t.Fatalf("preview=%+v", prev.Candidates)
	}

	if _, err := DownloadRemoteArchive(ctx, "http://example.com/a.zip"); err == nil {
		t.Fatal("http accepted")
	}
	useTLS := func(h http.HandlerFunc) (string, func()) {
		srv := httptest.NewTLSServer(h)
		prevClient := skillInstallHTTPClient
		skillInstallHTTPClient = srv.Client()
		return srv.URL, func() { skillInstallHTTPClient = prevClient; srv.Close() }
	}
	u, restore := useTLS(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", strconv.FormatInt(MaxInstallArchiveBytes+1, 10))
		w.WriteHeader(200)
	})
	_, err = DownloadRemoteArchive(ctx, u+"/big.zip")
	restore()
	if err == nil || !strings.Contains(err.Error(), "32MB") {
		t.Fatalf("oversized=%v", err)
	}
	u, restore = useTLS(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>no</html>")) })
	_, err = DownloadRemoteArchive(ctx, u+"/tree")
	restore()
	if err == nil || !strings.Contains(err.Error(), "not a ZIP archive") {
		t.Fatalf("non-zip=%v", err)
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
	if data, err := DownloadRemoteArchive(ctx, "https://archive.invalid/start"); err != nil || !bytes.Equal(data, archive) {
		t.Fatalf("proxied err=%v", err)
	}
	if len(conns) != 2 {
		t.Fatalf("connects=%d", len(conns))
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
	for _, k := range []string{"HTTPS_PROXY", "https_proxy"} {
		t.Setenv(k, u)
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
