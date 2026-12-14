package update

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"denova/internal/hostruntime"
)

func TestVersionsAndAssetSelection(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want int
	}{
		{"v0.1.10", "0.1.10", 0}, {"0.1.9", "0.1.10", -1}, {"0.2.0", "0.1.99", 1}, {"1.0", "1.0.0", 0},
	} {
		got := compareVersions(tc.a, tc.b)
		if (tc.want == 0 && got != 0) || (tc.want < 0 && got >= 0) || (tc.want > 0 && got <= 0) {
			t.Fatalf("compareVersions(%q,%q)=%d want %d", tc.a, tc.b, got, tc.want)
		}
	}
	for _, v := range []string{"", "dev", "development", "0.1.10-dirty"} {
		if !isDevVersion(v) {
			t.Fatalf("%q should be dev", v)
		}
	}
	if isDevVersion("0.1.10") || platformKey("darwin", "amd64") != "darwin-x64" || platformKey("linux", "arm64") != "linux-arm64" {
		t.Fatal("version/platform helper mismatch")
	}
	svc := NewService()
	svc.githubAPIBase = "https://api.example.test/repos"
	if got := svc.githubLatestReleaseURL(); got != "https://api.example.test/repos/alfredxw/denova/releases/latest" {
		t.Fatalf("latest URL = %s", got)
	}
	assets := []githubAsset{
		{Name: "checksums.txt"}, {Name: "denovadesktop-0.7.1-darwin-arm64.tar.gz"},
		{Name: "denova-desktop-v0.7.1-macos-arm64.tar.gz"}, {Name: "denova-desktop-v0.7.1-windows-x64.zip"},
		{Name: "denova-v0.7.1-darwin-arm64.tar.gz"}, {Name: "denova-webui-v0.7.1-macos-arm64.tar.gz"},
		{Name: "denova-webui-v0.7.1-macos-x64.tar.gz"}, {Name: "denova-webui-v0.7.1-linux-x64.tar.gz"},
		{Name: "denova-webui-v0.7.1-windows-x64.zip"},
	}
	for _, tc := range []struct{ platform, want string }{
		{"darwin-arm64", "denova-webui-v0.7.1-macos-arm64.tar.gz"}, {"darwin-x64", "denova-webui-v0.7.1-macos-x64.tar.gz"},
		{"linux-x64", "denova-webui-v0.7.1-linux-x64.tar.gz"}, {"windows-x64", "denova-webui-v0.7.1-windows-x64.zip"}, {"linux-arm64", ""},
	} {
		got := selectAsset(assets, tc.platform)
		if (tc.want == "" && got != nil) || (tc.want != "" && (got == nil || got.Name != tc.want)) {
			t.Fatalf("selectAsset(%s) = %#v want %q", tc.platform, got, tc.want)
		}
	}
	if legacy := selectAsset(assets[:5], "darwin-arm64"); legacy == nil || legacy.Name != "denova-v0.7.1-darwin-arm64.tar.gz" {
		t.Fatalf("legacy asset = %#v", legacy)
	}
	if selectAsset(assets[:4], "windows-x64") != nil {
		t.Fatal("desktop archive selected as WebUI")
	}
	if _, err := (&Service{}).releaseChecksum(context.Background(), githubRelease{}, "x.tar.gz"); err == nil || !strings.Contains(err.Error(), "checksums.txt") {
		t.Fatalf("missing checksums error: %v", err)
	}
}

func TestValidateReleasePackageAndUnsafeArchives(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "denova"), []byte("exe"), 0o755)
	_ = os.MkdirAll(filepath.Join(dir, "skills"), 0o755)
	if err := validateReleasePackage(dir, "denova", updaterExecutableName()); err == nil {
		t.Fatal("expected missing updater error")
	}
	_ = os.WriteFile(filepath.Join(dir, updaterExecutableName()), []byte("u"), 0o755)
	if err := validateReleasePackage(dir, "denova", updaterExecutableName()); err == nil || !strings.Contains(err.Error(), "ripgrep") {
		t.Fatalf("expected ripgrep error, got %v", err)
	}
	_ = os.MkdirAll(filepath.Join(dir, "tools"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "tools", hostruntime.RipgrepExecutableName()), []byte("rg"), 0o755)
	if err := validateReleasePackage(dir, "denova", updaterExecutableName()); err == nil || !strings.Contains(err.Error(), "license") {
		t.Fatalf("expected license error, got %v", err)
	}
	for _, tc := range []struct {
		name string
		mode os.FileMode
		size uint64
	}{
		{"../outside", 0o644, 0}, {"/absolute", 0o644, 0}, {`denova\..\outside`, 0o644, 0},
		{"denova/file:stream", 0o644, 0}, {"denova/link", os.ModeSymlink | 0o777, 0}, {"denova/huge", 0o644, 2<<30 + 1},
	} {
		var buf bytes.Buffer
		w := zip.NewWriter(&buf)
		h := &zip.FileHeader{Name: tc.name, UncompressedSize64: tc.size}
		h.SetMode(tc.mode)
		_, _ = w.CreateRaw(h)
		_ = w.Close()
		p := filepath.Join(t.TempDir(), "u.zip")
		_ = os.WriteFile(p, buf.Bytes(), 0o644)
		if extractArchive(p, filepath.Join(filepath.Dir(p), "out")) == nil {
			t.Fatalf("accepted unsafe zip entry %s", tc.name)
		}
	}
	for _, h := range []*tar.Header{
		{Name: "denova/link", Typeflag: tar.TypeSymlink, Linkname: "../outside"},
		{Name: "denova/huge", Typeflag: tar.TypeReg, Size: 2<<30 + 1},
	} {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		_ = tar.NewWriter(gz).WriteHeader(h)
		_ = gz.Close()
		p := filepath.Join(t.TempDir(), "u.tar.gz")
		_ = os.WriteFile(p, buf.Bytes(), 0o644)
		if extractArchive(p, filepath.Join(filepath.Dir(p), "out")) == nil {
			t.Fatalf("accepted unsafe tar entry %s", h.Name)
		}
	}
}

func TestProxyAndDownloadResume(t *testing.T) {
	var connects atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			t.Errorf("proxy method: %s", r.Method)
		}
		connects.Add(1)
		http.Error(w, "unavailable", http.StatusBadGateway)
	}))
	t.Cleanup(proxy.Close)
	for _, k := range []string{"HTTPS_PROXY", "https_proxy"} {
		t.Setenv(k, proxy.URL)
	}
	for _, k := range []string{"NO_PROXY", "no_proxy"} {
		t.Setenv(k, "")
	}
	svc := NewService()
	client := svc.downloadHTTPClient()
	client.Timeout = time.Second
	t.Cleanup(client.CloseIdleConnections)
	if resp, err := client.Get("https://archive.invalid/update.zip"); err == nil || connects.Load() != 1 {
		if resp != nil {
			resp.Body.Close()
		}
		t.Fatalf("download bypassed proxy: connects=%d err=%v", connects.Load(), err)
	}
	svc.httpClient.Timeout = time.Second
	if _, err := svc.Check(context.Background()); err == nil || connects.Load() != 2 {
		t.Fatalf("check bypassed proxy: connects=%d err=%v", connects.Load(), err)
	}

	payload := bytes.Repeat([]byte("update contents"), 1000)
	sum := sha256.Sum256(payload)
	for _, corrupt := range []bool{false, true} {
		var ranges atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet && r.Header.Get("Range") != "" {
				ranges.Add(1)
			}
			http.ServeContent(w, r, "release.zip", time.Time{}, bytes.NewReader(payload))
		}))
		p := filepath.Join(t.TempDir(), "release.zip")
		partial := append([]byte(nil), payload[:500]...)
		if corrupt {
			partial[0] ^= 0xff
		}
		_ = os.WriteFile(p+".download", partial, 0o600)
		err := (&Service{httpClient: srv.Client()}).downloadAsset(context.Background(), srv.URL, p, int64(len(payload)), hex.EncodeToString(sum[:]), nil)
		srv.Close()
		if got, rerr := os.ReadFile(p); err != nil || rerr != nil || !bytes.Equal(got, payload) || ranges.Load() == 0 {
			t.Fatalf("resume(corrupt=%v) failed: err=%v rerr=%v ranges=%d", corrupt, err, rerr, ranges.Load())
		}
	}
}

func TestInstallDownloadPinningAndAutomaticPolicy(t *testing.T) {
	assetName := "denova-v0.2.0-" + platformKey(runtime.GOOS, runtime.GOARCH) + ".tar.gz"
	archive := testReleaseArchive(t, "denova", defaultPackageFiles("denova"))
	sum := sha256.Sum256(archive)
	checksums := hex.EncodeToString(sum[:]) + "  " + assetName + "\n"
	var apiHits, checks, downloads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/owner/repo/releases/latest":
			checks.Add(1)
			_ = json.NewEncoder(w).Encode(githubRelease{TagName: "v0.2.0", PublishedAt: time.Now(), Assets: []githubAsset{
				{Name: assetName, Size: int64(len(archive)), DownloadURL: serverURL(r, "/api"), BrowserDownloadURL: serverURL(r, "/dl")},
				{Name: "checksums.txt", DownloadURL: serverURL(r, "/api"), BrowserDownloadURL: serverURL(r, "/sums")},
			}})
		case "/api":
			apiHits.Add(1)
			http.Error(w, "api forbidden", 500)
		case "/dl":
			downloads.Add(1)
			_, _ = w.Write(archive)
		case "/sums":
			_, _ = w.Write([]byte(checksums))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// 1. InstallWithProgress stages without overwriting running exe and emits progress phases.
	installDir := t.TempDir()
	exe := filepath.Join(installDir, "denova")
	_ = os.WriteFile(exe, []byte("old executable"), 0o755)
	svc := &Service{repository: "owner/repo", currentVersion: "0.1.0", httpClient: srv.Client(), executablePath: exe, githubAPIBase: srv.URL + "/repos"}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	var events []InstallProgress
	res, err := svc.InstallWithProgress(context.WithoutCancel(canceled), func(p InstallProgress) { events = append(events, p) })
	if err != nil || !res.Staged || !res.ApplyReady || res.Installed || res.InstalledVersion != "0.2.0" || apiHits.Load() != 0 {
		t.Fatalf("install: %#v err=%v apiHits=%d", res, err, apiHits.Load())
	}
	assertFileContent(t, exe, "old executable")
	assertFileContent(t, filepath.Join(res.StagedPath, "denova"), "new executable")
	if len(events) == 0 || events[len(events)-1].Phase != "staged" || events[len(events)-1].Percent != 100 {
		t.Fatalf("progress events: %#v", events)
	}

	// 2. Automatic policy honors consent, avoids re-downloading staged, and bounds retries.
	checks.Store(0)
	downloads.Store(0)
	auto := &Service{repository: "owner/repo", currentVersion: "0.1.0", httpClient: srv.Client(), executablePath: filepath.Join(t.TempDir(), "denova"), githubAPIBase: srv.URL + "/repos"}
	ctx := context.Background()
	if err := auto.updateDue(ctx, Policy{Download: true}, time.Now()); err != nil || checks.Load() != 0 {
		t.Fatalf("disabled check hit feed: err=%v checks=%d", err, checks.Load())
	}
	if err := auto.updateDue(ctx, Policy{Check: true}, time.Now()); err != nil || checks.Load() != 1 || downloads.Load() != 0 {
		t.Fatalf("check-only downloaded: err=%v checks=%d dl=%d", err, checks.Load(), downloads.Load())
	}
	if err := auto.updateDue(ctx, Policy{Check: true, Download: true}, time.Now()); err != nil || downloads.Load() != 1 {
		t.Fatalf("auto download: err=%v dl=%d", err, downloads.Load())
	}
	st, _ := auto.Status()
	if st.Phase != PhaseStaged || st.Version != "0.2.0" {
		t.Fatalf("auto status: %+v", st)
	}
	if _, err := auto.Install(ctx); !errors.Is(err, ErrUpdateBusy) {
		t.Fatalf("install overwrote staged: %v", err)
	}
	if _, err := auto.Apply(ctx, func() { t.Error("unexpected shutdown") }, 0, "stale-id"); err == nil {
		t.Fatal("applied stale id")
	}

	var errChecks atomic.Int32
	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		errChecks.Add(1)
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	defer failSrv.Close()
	failing := &Service{repository: "owner/repo", currentVersion: "0.1.0", httpClient: failSrv.Client(), executablePath: filepath.Join(t.TempDir(), "denova"), githubAPIBase: failSrv.URL}
	if failing.updateDue(ctx, Policy{Check: true, Download: true}, time.Now()) == nil {
		t.Fatal("expected check error")
	}
	for range 3 {
		_ = failing.updateDue(ctx, Policy{Check: true, Download: true}, time.Now())
	}
	if errChecks.Load() != 1 {
		t.Fatalf("unbounded retries: %d", errChecks.Load())
	}
	if _, err := failing.Install(canceled); err == nil {
		t.Fatal("ignored canceled ctx")
	}
}

func TestInstallLocalAndConcurrencyAndChangelog(t *testing.T) {
	exeName, ext := "denova", ".tar.gz"
	if runtime.GOOS == "windows" {
		exeName, ext = "denova.exe", ".zip"
	}
	files := defaultPackageFiles(exeName)
	archive := localTestArchive(t, files, ext)
	plat := platformKey(runtime.GOOS, runtime.GOARCH)
	for _, name := range []string{"denova-v0.5.0-" + plat + ext, "denova-webui-v0.5.0-" + strings.Replace(plat, "darwin-", "macos-", 1) + ext} {
		installDir := t.TempDir()
		svc := &Service{currentVersion: "0.4.5", executablePath: filepath.Join(installDir, exeName)}
		_ = os.WriteFile(svc.executablePath, []byte("current"), 0o755)
		res, err := svc.InstallLocal(context.Background(), name, bytes.NewReader(archive))
		if err != nil || !res.Staged || res.InstalledVersion != "0.5.0" {
			t.Fatalf("InstallLocal(%s): %#v err=%v", name, res, err)
		}
		for _, tc := range []struct {
			cur, arch string
			data      []byte
			want      error
		}{
			{"0.5.0", name, archive, ErrPackageVersion}, {"dev", name, archive, ErrPackageVersion},
			{"0.4.5", "denova-desktop-v0.5.0-" + plat + ext, archive, ErrInvalidPackage},
			{"0.4.5", "../" + name, archive, ErrInvalidPackage}, {"0.4.5", name, []byte("bad"), ErrInvalidPackage},
		} {
			svc.currentVersion = tc.cur
			if _, err := svc.InstallLocal(context.Background(), tc.arch, bytes.NewReader(tc.data)); !errors.Is(err, tc.want) {
				t.Fatalf("InstallLocal(%s,%s)=%v want %v", tc.cur, tc.arch, err, tc.want)
			}
		}
		svc.currentVersion = "0.4.5"
		wrongPlat := "windows-x64"
		if runtime.GOOS == "windows" {
			wrongPlat = "linux-x64"
		}
		if _, err := svc.InstallLocal(context.Background(), "denova-v0.5.0-"+wrongPlat+ext, bytes.NewReader(archive)); !errors.Is(err, ErrPackagePlatform) {
			t.Fatalf("wrong platform: %v", err)
		}
	}

	// Concurrent lock rejection.
	updateOperation.Lock()
	svc := NewService()
	if _, err := svc.InstallLocal(context.Background(), "p.zip", strings.NewReader("")); !errors.Is(err, ErrUpdateBusy) {
		t.Fatal(err)
	}
	if _, err := svc.Install(context.Background()); !errors.Is(err, ErrUpdateBusy) {
		t.Fatal(err)
	}
	if _, err := svc.Apply(context.Background(), nil, 0, ""); !errors.Is(err, ErrUpdateBusy) {
		t.Fatal(err)
	}
	updateOperation.Unlock()

	// Completed update & offline/remote changelog survive move.
	root := t.TempDir()
	install := filepath.Join(root, "orig")
	s := &Service{currentVersion: "0.5.1", executablePath: filepath.Join(install, "nova")}
	writeUpdateTestPackage(t, install, updateTestPackageContents{Executable: "old"})
	src1 := filepath.Join(root, "first")
	writeUpdateTestPackage(t, src1, updateTestPackageContents{Executable: "new"})
	_, _ = s.stageUpdate(src1, "0.6.3")
	mp, _ := readPendingManifestRef(updateDataDir(install))
	m, _ := readManifest(mp)
	_ = setPhase(mp, &m, PhaseSucceeded, nil)
	s.currentVersion = "0.6.3"
	src2 := filepath.Join(root, "next")
	writeUpdateTestPackage(t, src2, updateTestPackageContents{Executable: "next"})
	const notes = "## [v0.6.4]\n- Next\n"
	_ = os.WriteFile(filepath.Join(src2, "CHANGELOG.md"), []byte(notes), 0o600)
	_, _ = s.stageUpdate(src2, "0.6.4")
	moved := filepath.Join(root, "moved")
	_ = os.Rename(install, moved)
	s.executablePath = filepath.Join(moved, "nova")
	st, err := s.Status()
	if err != nil || st.Phase != PhaseStaged || st.CompletedUpdate == nil || st.CompletedUpdate.ID != m.ID || st.CompletedUpdate.PreviousVersion != "0.5.1" {
		t.Fatalf("moved status: %+v err=%v", st, err)
	}
	if got, err := s.Changelog(context.Background(), "0.6.4"); err != nil || got != notes {
		t.Fatalf("offline changelog: %q err=%v", got, err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/alfredxw/denova/v0.6.10/CHANGELOG.md" {
			t.Errorf("unexpected changelog path: %s", r.URL.Path)
		}
		_, _ = fmt.Fprint(w, "## [v0.6.10]\n")
	}))
	defer srv.Close()
	s.repository, s.githubRawBase, s.httpClient = "alfredxw/denova", srv.URL, srv.Client()
	if got, err := s.Changelog(context.Background(), "v0.6.10"); err != nil || got != "## [v0.6.10]\n" {
		t.Fatalf("remote changelog: %q err=%v", got, err)
	}
}

func defaultPackageFiles(exeName string) map[string]string {
	return map[string]string{
		exeName: "new executable", updaterExecutableName(): "new updater",
		"web/index.html": "<html>new</html>", "skills/demo/SKILL.md": "skill",
		filepath.ToSlash(filepath.Join("tools", hostruntime.RipgrepExecutableName())): "ripgrep",
		"licenses/ripgrep/LICENSE-MIT": "MIT", "licenses/ripgrep/UNLICENSE": "Unlicense",
	}
}

func testReleaseArchive(t *testing.T, exeName string, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		mode := int64(0o644)
		if name == exeName || filepath.Base(name) == hostruntime.RipgrepExecutableName() {
			mode = 0o755
		}
		_ = tw.WriteHeader(&tar.Header{Name: filepath.ToSlash(filepath.Join("denova", name)), Mode: mode, Size: int64(len(content))})
		_, _ = tw.Write([]byte(content))
	}
	_ = tw.Close()
	_ = gz.Close()
	return buf.Bytes()
}

func localTestArchive(t *testing.T, files map[string]string, ext string) []byte {
	t.Helper()
	if ext == ".tar.gz" {
		return testReleaseArchive(t, "denova", files)
	}
	var out bytes.Buffer
	w := zip.NewWriter(&out)
	for name, content := range files {
		h := &zip.FileHeader{Name: "denova/" + name, Method: zip.Deflate}
		h.SetMode(0o755)
		e, _ := w.CreateHeader(h)
		_, _ = e.Write([]byte(content))
	}
	_ = w.Close()
	return out.Bytes()
}

func serverURL(r *http.Request, path string) string { return "http://" + r.Host + path }
