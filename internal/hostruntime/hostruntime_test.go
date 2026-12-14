package hostruntime

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func writeFixture(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func exeName(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

func TestAgentCLIsDiscoverNativeExecutablesAndRejectIDELauncher(t *testing.T) {
	dir := t.TempDir()
	if runtime.GOOS == "windows" {
		writeFixture(t, filepath.Join(dir, "antigravity.exe"), "IDE launcher")
		if found := DiscoverAntigravity([]string{"PATH=" + dir}); found != "" {
			t.Fatalf("IDE launcher selected as CLI: %q", found)
		}
	}
	for _, name := range []string{"grok", "agy"} {
		writeFixture(t, filepath.Join(dir, exeName(name)), "native fixture")
	}
	env := []string{"PATH=" + dir}
	for name, found := range map[string]string{"grok": DiscoverGrok(env), "agy": DiscoverAntigravity(env)} {
		if want := filepath.Join(dir, exeName(name)); found != want {
			t.Fatalf("%s discovery = %q, want %q", name, found, want)
		}
	}
	if runtime.GOOS == "windows" {
		installed := writeFixture(t, filepath.Join(dir, "agy", "bin", "agy.exe"), "native fixture")
		if found := DiscoverAntigravity([]string{"LOCALAPPDATA=" + dir}); found != installed {
			t.Fatalf("installer layout = %q", found)
		}
	}
}

func TestDiscoverClaudeWindowsInstallations(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows launcher discovery")
	}
	for _, layout := range []string{"native", "npm-native", "npm-node"} {
		t.Run(layout, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "工具 with spaces")
			t.Setenv("USERPROFILE", t.TempDir())
			w := func(rel string) string { return writeFixture(t, filepath.Join(dir, rel), "not executable code") }
			var want ClaudeLaunch
			switch layout {
			case "native":
				want.Executable = w("claude.exe")
			case "npm-native":
				w("claude.cmd")
				arch := strings.ReplaceAll(runtime.GOARCH, "amd64", "x64")
				want.Executable = w("node_modules/@anthropic-ai/claude-code-win32-" + arch + "/claude.exe")
			case "npm-node":
				w("claude.cmd")
				want.Executable = w("node.exe")
				want.Args = []string{w("node_modules/@anthropic-ai/claude-code/cli.js")}
			}
			if got := DiscoverClaude([]string{"PATH=" + dir}); !reflect.DeepEqual(got, want) {
				t.Fatalf("discovery = %#v, want %#v", got, want)
			}
		})
	}
}

func TestCodexDiscoveryAndHome(t *testing.T) {
	userHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	custom := filepath.Join(t.TempDir(), "shared codex")
	for _, tc := range []struct {
		name string
		env  []string
		want string
	}{
		{"default", nil, filepath.Join(userHome, ".codex")},
		{"explicit", []string{"CODEX_HOME=" + custom}, custom},
		{"home expansion", []string{"CODEX_HOME=~/.codex-team"}, filepath.Join(userHome, ".codex-team")},
		{"empty", []string{"CODEX_HOME= "}, filepath.Join(userHome, ".codex")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := CodexHome(tc.env); err != nil || got != tc.want {
				t.Fatalf("CodexHome = %q, %v; want %q", got, err, tc.want)
			}
		})
	}

	dir := filepath.Join(t.TempDir(), "工具 with spaces")
	exe := writeFixture(t, filepath.Join(dir, exeName("codex")), "not executable code")
	if got := DiscoverCodex([]string{"PATH=" + dir}); got != exe {
		t.Fatalf("DiscoverCodex = %q, want %q", got, exe)
	}
	if got := DiscoverCodex([]string{"PATH=" + filepath.Join(dir, "missing")}); got != "" {
		t.Fatalf("missing executable resolved to %q", got)
	}
	if installed := os.Getenv("DENOVA_TEST_CODEX_EXE"); installed != "" {
		got := DiscoverCodex([]string{"PATH=" + filepath.Dir(installed)})
		gi, ge := os.Stat(got)
		wi, we := os.Stat(installed)
		if ge != nil || we != nil || !os.SameFile(gi, wi) {
			t.Fatalf("DiscoverCodex = %q, want installed %q", got, installed)
		}
	}
}

func TestDiscoverCodexResolvesWindowsNPMShimToNativeBinary(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows npm layout")
	}
	platform, target := "win32-x64", "x86_64-pc-windows-msvc"
	if runtime.GOARCH == "arm64" {
		platform, target = "win32-arm64", "aarch64-pc-windows-msvc"
	}
	for _, binDir := range []string{"bin", "codex"} {
		t.Run(binDir, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "npm 用户")
			writeFixture(t, filepath.Join(dir, "codex.cmd"), "invalid shell wrapper")
			env := []string{"PATH=" + dir}
			if got := DiscoverCodex(env); got != "" {
				t.Fatalf("shell wrapper without native binary resolved to %q", got)
			}
			exe := writeFixture(t, filepath.Join(dir, "node_modules", "@openai", "codex", "node_modules", "@openai", "codex-"+platform, "vendor", target, binDir, "codex.exe"), "not executable code")
			if got := DiscoverCodex(env); got != exe {
				t.Fatalf("DiscoverCodex = %q, want %q", got, exe)
			}
		})
	}
}

func TestEnvironmentAndExecutablesFallbacks(t *testing.T) {
	fallback, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHELL", fallback)
	if got, err := resolveConfiguredLoginShell(filepath.Join(t.TempDir(), "missing-shell")); err != nil || got != fallback {
		t.Fatalf("shell = %q, %v; want %q", got, err, fallback)
	}

	dir := t.TempDir()
	bashPath := writeFixture(t, filepath.Join(dir, exeName("bash")), "test executable")
	discovered := DiscoverForExecutableWithEnvironment("", []string{"PATH=" + dir, "PATHEXT=.EXE"}, filepath.Join(dir, "missing-bash"))
	di, de := os.Stat(discovered.Bash)
	wi, we := os.Stat(bashPath)
	if de != nil || we != nil || !os.SameFile(di, wi) {
		t.Fatalf("Bash = %q, want fallback %q", discovered.Bash, bashPath)
	}
}

func TestResolveEnvironmentCoalescesConcurrentCaptures(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix login-shell capture only")
	}
	dir := t.TempDir()
	countFile := filepath.Join(dir, "invocations")
	fakeShell := writeFixture(t, filepath.Join(dir, "fake-sh"), "#!/bin/sh\necho x >> \""+countFile+"\"\nsleep 0.15\nexec /bin/sh -c \"$2\"\n")

	const callers = 4
	var wg sync.WaitGroup
	errs := make(chan error, callers)
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			snap, err := ResolveEnvironment(ctx, EnvironmentOptions{Mode: EnvironmentAuto, Shell: fakeShell})
			if err != nil {
				errs <- err
			} else if snap.Shell != fakeShell || len(snap.Environment) == 0 {
				errs <- os.ErrInvalid
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("ResolveEnvironment failed: %v", err)
	}
	raw, err := os.ReadFile(countFile)
	if err != nil || len(strings.Fields(string(raw))) != 1 {
		t.Fatalf("expected 1 coalesced capture, got %q (err=%v)", string(raw), err)
	}
}

func TestProxySelectionAndParsing(t *testing.T) {
	system := []string{"HTTP_PROXY=http://system:7890", "HTTPS_PROXY=http://system:7890", "NO_PROXY=localhost,.bypass.test"}
	for _, tc := range []struct {
		name, address, want string
		env                 []string
	}{
		{"system HTTPS", "https://api.github.com", "http://system:7890", nil},
		{"system HTTP", "http://example.com", "http://system:7890", nil},
		{"environment wins", "https://api.github.com", "http://explicit:9000", []string{"HTTPS_PROXY=http://explicit:9000"}},
		{"lowercase wins", "https://api.github.com", "http://lower:9001", []string{"HTTPS_PROXY=http://upper:9000", "https_proxy=http://lower:9001"}},
		{"explicit direct", "https://api.github.com", "", []string{"HTTPS_PROXY="}},
		{"system bypass", "https://assets.bypass.test", "", nil},
		{"environment bypass", "https://api.github.com", "", []string{"NO_PROXY=api.github.com"}},
		{"clear bypass", "https://assets.bypass.test", "http://system:7890", []string{"NO_PROXY="}},
		{"HTTPS ignores HTTP proxy", "https://api.github.com", "", []string{"HTTP_PROXY=http://explicit:9000", "HTTPS_PROXY="}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			addr, _ := url.Parse(tc.address)
			for _, platform := range []string{"windows", "darwin", "linux"} {
				got, err := httpProxyFromEnvironment(mergeProxyEnvironment(platform, system, tc.env))(addr)
				if err != nil {
					t.Fatal(err)
				}
				actual := ""
				if got != nil {
					actual = got.String()
				}
				if actual != tc.want {
					t.Fatalf("%s proxy=%q, want %q", platform, actual, tc.want)
				}
			}
		})
	}

	// Precedence, case handling, and immutability
	sys := []string{"HTTP_PROXY=http://system:7890", "HTTPS_PROXY=http://system:7890", "NO_PROXY=localhost"}
	inherited := []string{"PATH=tools", "CODEX_HOME=shared", "OPENAI_API_KEY=fixture", "HTTPS_PROXY=http://upper:9000", "https_proxy=http://lower:9001", "no_proxy="}
	before := slices.Clone(inherited)
	for _, platform := range []string{"windows", "darwin", "linux"} {
		want := map[string]string{"PATH": "tools", "CODEX_HOME": "shared", "OPENAI_API_KEY": "fixture", "HTTP_PROXY": "http://system:7890", "HTTPS_PROXY": "http://lower:9001", "NO_PROXY": ""}
		if platform != "windows" {
			want["http_proxy"], want["https_proxy"], want["no_proxy"] = want["HTTP_PROXY"], want["HTTPS_PROXY"], ""
		}
		if got := mergeProxyEnvironment(platform, sys, inherited); !reflect.DeepEqual(got, sortedEnvironment(want)) {
			t.Fatalf("%s merged = %v, want %v", platform, got, sortedEnvironment(want))
		}
		got := mergeProxyEnvironment(platform, sys, inherited, []string{"https_proxy=http://explicit:9002", "HTTP_PROXY="})
		if environmentValue(got, "HTTPS_PROXY") != "http://explicit:9002" || environmentValue(got, "HTTP_PROXY") != "" {
			t.Fatalf("explicit overrides failed: %v", got)
		}
	}
	if !reflect.DeepEqual(inherited, before) {
		t.Fatal("proxy merge mutated inherited slice")
	}

	// Windows & macOS parser tests
	for _, tc := range []struct {
		enabled        uint64
		server, bypass string
		want           map[string]string
	}{
		{0, "127.0.0.1:7890", "", nil},
		{1, "", "", nil},
		{1, "127.0.0.1:7890", "<local>;*.example.com;localhost", map[string]string{
			"HTTP_PROXY": "http://127.0.0.1:7890", "HTTPS_PROXY": "http://127.0.0.1:7890", "NO_PROXY": "localhost,127.0.0.1,::1,.local,.example.com",
		}},
		{1, "http=proxy:80;https=[::1]:7890;socks=localhost:1080", "*", map[string]string{
			"HTTP_PROXY": "http://proxy:80", "HTTPS_PROXY": "http://[::1]:7890", "ALL_PROXY": "socks5://localhost:1080", "NO_PROXY": "localhost,127.0.0.1,::1,*",
		}},
	} {
		got := environmentMap(windowsProxyEnvironment(tc.enabled, tc.server, tc.bypass))
		if (len(got) != 0 || len(tc.want) != 0) && !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("windows proxy = %v, want %v", got, tc.want)
		}
	}

	macOut := "<dictionary> {\n  ExceptionsList : <array> {\n    0 : *.example.com\n    1 : localhost\n  }\n  HTTPEnable : 1\n  HTTPProxy : 127.0.0.1\n  HTTPPort : 7890\n  HTTPSEnable : 0\n  HTTPSProxy : ignored\n  HTTPSPort : 9000\n  SOCKSEnable : 1\n  SOCKSProxy : ::1\n  SOCKSPort : 1080\n}"
	wantMac := map[string]string{"HTTP_PROXY": "http://127.0.0.1:7890", "ALL_PROXY": "socks5://[::1]:1080", "NO_PROXY": "localhost,127.0.0.1,::1,.example.com"}
	if got := environmentMap(macProxyEnvironment(macOut)); !reflect.DeepEqual(got, wantMac) {
		t.Fatalf("mac proxy = %v, want %v", got, wantMac)
	}
	if got := macProxyEnvironment("<dictionary> {\n}\n"); len(got) != 0 {
		t.Fatalf("empty mac config produced %v", got)
	}
}

func TestNewHTTPProxySnapshotsAndHostDefaults(t *testing.T) {
	for _, key := range []string{"NO_PROXY", "no_proxy"} {
		t.Setenv(key, "")
	}
	first := NewHTTPProxy()
	for _, key := range []string{"HTTPS_PROXY", "https_proxy"} {
		t.Setenv(key, "http://first:7890")
	}
	req, _ := http.NewRequest(http.MethodGet, "https://api.github.com", nil)
	if got, err := first(req); err != nil || got == nil || got.Host != "first:7890" {
		t.Fatalf("initial proxy=%v err=%v", got, err)
	}
	for _, key := range []string{"HTTPS_PROXY", "https_proxy"} {
		t.Setenv(key, "http://second:7890")
	}
	if got, err := first(req); err != nil || got == nil || got.Host != "first:7890" {
		t.Fatalf("existing client lost snapshot: %v %v", got, err)
	}
	if got, err := NewHTTPProxy()(req); err != nil || got == nil || got.Host != "second:7890" {
		t.Fatalf("new client reused cache: %v %v", got, err)
	}

	for _, key := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "NO_PROXY", "no_proxy"} {
		t.Setenv(key, "")
		_ = os.Unsetenv(key)
	}
	defaults, err := systemProxyEnvironment(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want, err := httpProxyFromEnvironment(defaults)(req.URL)
	if err != nil {
		t.Fatal(err)
	}
	got, err := NewHTTPProxy()(req)
	if err != nil || (got == nil) != (want == nil) || (got != nil && got.String() != want.String()) {
		t.Fatalf("host proxy mismatch: got=%v want=%v err=%v", got, want, err)
	}
}
