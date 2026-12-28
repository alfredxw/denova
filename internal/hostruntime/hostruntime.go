// Package hostruntime resolves the host environment, executables, and proxy
// defaults used by Agent processes without evaluating shell configuration in
// another shell or mutating the parent process environment.
package hostruntime

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/http/httpproxy"
)

const maxSnapshotBytes = 4 * 1024 * 1024

// EnvironmentMode controls whether Agent processes inherit the current
// process environment or a login-shell environment captured at startup.
type EnvironmentMode string

const (
	EnvironmentAuto    EnvironmentMode = "auto"
	EnvironmentProcess EnvironmentMode = "process"
)

type EnvironmentOptions struct {
	Mode  EnvironmentMode
	Shell string
}

type EnvironmentSnapshot struct {
	Environment []string
	Shell       string
}

type environmentCaptureCall struct {
	done     chan struct{}
	cancel   context.CancelFunc
	waiters  int
	snapshot EnvironmentSnapshot
	err      error
}

var snapshotCache = struct {
	sync.Mutex
	values   map[string]EnvironmentSnapshot
	inflight map[string]*environmentCaptureCall
}{
	values:   make(map[string]EnvironmentSnapshot),
	inflight: make(map[string]*environmentCaptureCall),
}

// ResolveEnvironment returns an immutable process environment snapshot. Windows
// uses the process environment; Unix Auto mode captures one login-shell snapshot
// per key and coalesces concurrent captures.
func ResolveEnvironment(ctx context.Context, options EnvironmentOptions) (EnvironmentSnapshot, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if runtime.GOOS == "windows" || options.Mode == EnvironmentProcess {
		return EnvironmentSnapshot{Environment: sanitizeEnvironment(os.Environ(), "")}, nil
	}
	shell, err := resolveConfiguredLoginShell(options.Shell)
	if err != nil {
		return EnvironmentSnapshot{}, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return EnvironmentSnapshot{}, fmt.Errorf("resolve user home for shell environment: %w", err)
	}
	if strings.TrimSpace(home) == "" {
		return EnvironmentSnapshot{}, errors.New("resolve user home for shell environment: home directory is empty")
	}
	key := string(EnvironmentAuto) + "\x00" + shell + "\x00" + home
	snapshotCache.Lock()
	if cached, ok := snapshotCache.values[key]; ok {
		snapshotCache.Unlock()
		return cloneSnapshot(cached), nil
	}
	call, running := snapshotCache.inflight[key]
	if !running {
		captureCtx, cancel := context.WithCancel(context.Background())
		call = &environmentCaptureCall{done: make(chan struct{}), cancel: cancel}
		snapshotCache.inflight[key] = call
		baseEnv := os.Environ()
		go func(current *environmentCaptureCall) {
			defer func() {
				if recovered := recover(); recovered != nil {
					slog.Error("[hostruntime] panic while capturing login-shell environment", "shell", shell, "panic", recovered)
					current.err = fmt.Errorf("capture exported environment with %s panicked: %v", shell, recovered)
				}
				current.cancel()
				snapshotCache.Lock()
				if current.err == nil {
					snapshotCache.values[key] = cloneSnapshot(current.snapshot)
				}
				if snapshotCache.inflight[key] == current {
					delete(snapshotCache.inflight, key)
				}
				snapshotCache.Unlock()
				close(current.done)
			}()
			current.snapshot, current.err = capture(captureCtx, shell, home, baseEnv)
		}(call)
	}
	call.waiters++
	snapshotCache.Unlock()

	select {
	case <-call.done:
		if call.err != nil {
			return EnvironmentSnapshot{}, call.err
		}
		return cloneSnapshot(call.snapshot), nil
	case <-ctx.Done():
		snapshotCache.Lock()
		if call.waiters--; call.waiters == 0 {
			call.cancel()
		}
		snapshotCache.Unlock()
		return EnvironmentSnapshot{}, ctx.Err()
	}
}

// resolveConfiguredLoginShell falls back to the host's login shell if a
// persisted host path is unavailable after moving the data directory.
func resolveConfiguredLoginShell(configured string) (string, error) {
	if configured = strings.TrimSpace(configured); configured != "" {
		if shell, err := resolveLoginShell(configured); err == nil {
			return shell, nil
		} else {
			slog.Warn("[hostruntime] configured login shell is unavailable; using current-host default", "configured_shell", configured, "error", err)
		}
	}
	shell, err := resolveLoginShell("")
	if err == nil {
		return shell, nil
	}
	platformShell := defaultUnixShell()
	if fallback, fallbackErr := resolveLoginShell(platformShell); fallbackErr == nil {
		slog.Warn("[hostruntime] process login shell is unavailable; using platform default",
			"configured_shell", strings.TrimSpace(os.Getenv("SHELL")), "fallback_shell", fallback, "error", err)
		return fallback, nil
	} else {
		return "", errors.Join(err, fmt.Errorf("resolve platform login shell %q: %w", platformShell, fallbackErr))
	}
}

func defaultUnixShell() string {
	if runtime.GOOS == "darwin" {
		return "/bin/zsh"
	}
	return "/bin/bash"
}

func capture(ctx context.Context, shell, home string, base []string) (EnvironmentSnapshot, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	token := rand.Text()
	begin, end := []byte("\x00DENOVA_ENV_BEGIN_"+token+"\x00"), []byte("\x00DENOVA_ENV_END_"+token+"\x00")
	script := "printf '\\0DENOVA_ENV_BEGIN_" + token + "\\0'; /usr/bin/env -0; printf '\\0DENOVA_ENV_END_" + token + "\\0'"
	flag := "-ilc"
	if strings.EqualFold(filepath.Base(shell), "fish") {
		flag = "-lic"
	}
	command := exec.CommandContext(ctx, shell, flag, script)
	command.WaitDelay, command.Dir, command.Env, command.Stdin = 250*time.Millisecond, home, sanitizeEnvironment(base, home), strings.NewReader("")
	configureCaptureCommand(command)
	var stdout, stderr bytes.Buffer
	command.Stdout = &limitedBuffer{buffer: &stdout, limit: maxSnapshotBytes}
	command.Stderr = &limitedBuffer{buffer: &stderr, limit: maxSnapshotBytes}
	if err := command.Run(); err != nil {
		if command.Process != nil && command.Cancel != nil {
			_ = command.Cancel()
		}
		return EnvironmentSnapshot{}, fmt.Errorf("capture exported environment with %s: %w%s", shell, err, boundedStderr(stderr.String()))
	}
	payload, err := markerPayload(stdout.Bytes(), begin, end)
	if err != nil {
		return EnvironmentSnapshot{}, fmt.Errorf("capture exported environment with %s: %w%s", shell, err, boundedStderr(stderr.String()))
	}
	environment, err := parseNULSnapshot(payload)
	if err != nil {
		return EnvironmentSnapshot{}, fmt.Errorf("capture exported environment with %s: %w", shell, err)
	}
	return EnvironmentSnapshot{Environment: environment, Shell: shell}, nil
}

func resolveLoginShell(configured string) (string, error) {
	candidate := cmp.Or(strings.TrimSpace(configured), strings.TrimSpace(os.Getenv("SHELL")), defaultUnixShell())
	if expanded, ok := expandHomePath(candidate); ok {
		candidate = expanded
	}
	if !filepath.IsAbs(candidate) {
		resolved, err := exec.LookPath(candidate)
		if err != nil {
			return "", fmt.Errorf("resolve login shell %q: %w", candidate, err)
		}
		candidate = resolved
	}
	info, err := os.Stat(candidate)
	if err != nil {
		return "", fmt.Errorf("inspect login shell %q: %w", candidate, err)
	}
	if !info.Mode().IsRegular() || runtime.GOOS != "windows" && info.Mode().Perm()&0o111 == 0 {
		return "", fmt.Errorf("login shell %q is not executable", candidate)
	}
	return candidate, nil
}

func expandHomePath(value string) (string, bool) {
	value = strings.TrimSpace(value)
	if value != "~" && !strings.HasPrefix(value, "~/") && !strings.HasPrefix(value, `~\`) {
		return value, false
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return value, false
	}
	if value == "~" {
		return home, true
	}
	return filepath.Join(home, filepath.FromSlash(strings.TrimLeft(value[1:], `/\`))), true
}

func markerPayload(output, begin, end []byte) ([]byte, error) {
	_, rest, ok := bytes.Cut(output, begin)
	if !ok {
		return nil, errors.New("start marker was not produced")
	}
	payload, _, ok := bytes.Cut(rest, end)
	if !ok {
		return nil, errors.New("end marker was not produced")
	}
	return bytes.Clone(payload), nil
}

func parseNULSnapshot(payload []byte) ([]string, error) {
	parts := bytes.Split(payload, []byte{0})
	env := make(map[string]string, len(parts))
	for _, part := range parts {
		if len(part) == 0 {
			continue
		}
		name, value, ok := bytes.Cut(part, []byte{'='})
		if !ok || len(name) == 0 || bytes.IndexByte(name, 0) >= 0 || bytes.IndexByte(value, 0) >= 0 {
			return nil, errors.New("login shell produced an invalid environment entry")
		}
		if key := string(name); !unsafeInheritedShellVariable(key) {
			env[key] = string(value)
		}
	}
	if strings.TrimSpace(env["PATH"]) == "" {
		return nil, errors.New("login shell produced no PATH")
	}
	for _, transient := range []string{"PWD", "OLDPWD", "SHLVL", "_"} {
		delete(env, transient)
	}
	return sortedEnvironment(env), nil
}

func sanitizeEnvironment(source []string, home string) []string {
	env := environmentMap(source)
	if home != "" {
		env["HOME"] = home
	}
	maps.DeleteFunc(env, func(key, _ string) bool { return unsafeInheritedShellVariable(key) })
	return sortedEnvironment(env)
}

func unsafeInheritedShellVariable(name string) bool {
	return name == "BASH_ENV" || name == "ENV" || name == "CDPATH" ||
		name == "BASHOPTS" || name == "SHELLOPTS" || strings.HasPrefix(name, "BASH_FUNC_")
}

func environmentMap(source []string) map[string]string {
	result := make(map[string]string, len(source))
	for _, entry := range source {
		if name, value, ok := strings.Cut(entry, "="); ok && name != "" && !strings.ContainsRune(name, 0) && !strings.ContainsRune(value, 0) {
			result[name] = value
		}
	}
	return result
}

func sortedEnvironment(env map[string]string) []string {
	names := slices.Sorted(maps.Keys(env))
	result := make([]string, len(names))
	for i, name := range names {
		result[i] = name + "=" + env[name]
	}
	return result
}

func cloneSnapshot(s EnvironmentSnapshot) EnvironmentSnapshot {
	s.Environment = slices.Clone(s.Environment)
	return s
}

func boundedStderr(value string) string {
	if value = strings.TrimSpace(value); value == "" {
		return ""
	}
	const limit = 2 * 1024
	if len(value) > limit {
		value = value[:limit] + "\n[stderr truncated]"
	}
	return ": " + value
}

type limitedBuffer struct {
	buffer *bytes.Buffer
	limit  int
}

func (w *limitedBuffer) Write(value []byte) (int, error) {
	if w == nil || w.buffer == nil {
		return 0, errors.New("shell environment buffer is unavailable")
	}
	if w.buffer.Len()+len(value) > w.limit {
		return 0, fmt.Errorf("shell environment output exceeds %d bytes", w.limit)
	}
	return w.buffer.Write(value)
}

// Executables contains host-owned executable paths; empty fields let callers
// decide whether absence is fatal or falls back locally.
type Executables struct {
	Ripgrep string
	Bash    string
	Pwsh    string
}

// ClaudeLaunch is a host-local invocation. Args holds only a resolved npm
// entrypoint when needed; neither shell shims nor portable settings are used.
type ClaudeLaunch struct {
	Executable string
	Args       []string
}

func DiscoverForExecutable(executablePath string) Executables {
	return DiscoverForExecutableWithEnvironment(executablePath, os.Environ(), "")
}

func DiscoverForExecutableWithEnvironment(executablePath string, environment []string, bashOverride string) Executables {
	bashCandidates := []string{"bash", "bash.exe"}
	if strings.TrimSpace(bashOverride) != "" {
		bashCandidates = append([]string{bashOverride}, bashCandidates...)
	}
	var ripgrep string
	if strings.TrimSpace(executablePath) != "" {
		if candidate := filepath.Join(filepath.Dir(executablePath), "tools", RipgrepExecutableName()); executableFile(candidate) {
			ripgrep = candidate
		}
	}
	return Executables{
		Ripgrep: ripgrep,
		Bash:    discoverExecutable(environment, bashCandidates...),
		Pwsh:    discoverExecutable(environment, "pwsh", "pwsh.exe", "powershell", "powershell.exe"),
	}
}

func RipgrepExecutableName() string {
	if runtime.GOOS == "windows" {
		return "rg.exe"
	}
	return "rg"
}

func CodexHome(environment []string) (string, error) {
	home := strings.TrimSpace(environmentValue(environment, "CODEX_HOME"))
	if home == "" {
		userHome, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		home = filepath.Join(userHome, ".codex")
	} else if expanded, ok := expandHomePath(home); ok {
		home = expanded
	}
	return filepath.Abs(home)
}

func DiscoverCodex(environment []string) string {
	if runtime.GOOS != "windows" {
		return discoverExecutable(environment, "codex")
	}
	if native := discoverExecutable(environment, "codex.exe"); native != "" {
		return native
	}
	shim := discoverExecutable(environment, "codex.cmd")
	if shim == "" {
		return ""
	}
	platform, target := "win32-x64", "x86_64-pc-windows-msvc"
	if runtime.GOARCH == "arm64" {
		platform, target = "win32-arm64", "aarch64-pc-windows-msvc"
	}
	pkgRoot := filepath.Join(filepath.Dir(shim), "node_modules", "@openai", "codex")
	for _, vendor := range []string{
		filepath.Join(pkgRoot, "node_modules", "@openai", "codex-"+platform, "vendor", target),
		filepath.Join(pkgRoot, "vendor", target),
	} {
		for _, dir := range []string{"bin", "codex"} {
			if candidate := filepath.Join(vendor, dir, "codex.exe"); executableFile(candidate) {
				return candidate
			}
		}
	}
	return ""
}

func DiscoverClaude(environment []string) ClaudeLaunch {
	if runtime.GOOS != "windows" {
		return ClaudeLaunch{Executable: discoverExecutable(environment, "claude", "~/.local/bin/claude")}
	}
	if native := discoverExecutable(environment, "claude.exe", "~/.local/bin/claude.exe"); native != "" {
		return ClaudeLaunch{Executable: native}
	}
	shim := discoverExecutable(environment, "claude.cmd")
	if shim == "" {
		return ClaudeLaunch{}
	}
	root := filepath.Join(filepath.Dir(shim), "node_modules", "@anthropic-ai")
	for _, candidate := range []string{
		filepath.Join(root, "claude-code-win32-"+runtime.GOARCH, "claude.exe"),
		filepath.Join(root, "claude-code", "bin", "claude.exe"),
	} {
		if candidate = strings.ReplaceAll(candidate, "win32-amd64", "win32-x64"); executableFile(candidate) {
			return ClaudeLaunch{Executable: candidate}
		}
	}
	entry := filepath.Join(root, "claude-code", "cli.js")
	if info, err := os.Stat(entry); err != nil || !info.Mode().IsRegular() {
		return ClaudeLaunch{}
	}
	if node := discoverExecutable(environment, filepath.Join(filepath.Dir(shim), "node.exe"), "node.exe"); node != "" {
		return ClaudeLaunch{Executable: node, Args: []string{entry}}
	}
	return ClaudeLaunch{}
}

func DiscoverGrok(environment []string) string {
	name := "grok"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	candidates := []string{name}
	if dir := environmentValue(environment, "GROK_BIN_DIR"); dir != "" {
		candidates = append(candidates, filepath.Join(dir, name))
	}
	return discoverExecutable(environment, append(candidates, "~/.grok/bin/"+name, "~/.local/bin/"+name)...)
}

func DiscoverAntigravity(environment []string) string {
	if runtime.GOOS != "windows" {
		return discoverExecutable(environment, "agy", "~/.local/bin/agy")
	}
	candidates := []string{"agy.exe"}
	if local := environmentValue(environment, "LOCALAPPDATA"); local != "" {
		candidates = append(candidates, filepath.Join(local, "agy", "bin", "agy.exe"))
	}
	return discoverExecutable(environment, candidates...)
}

func discoverExecutable(environment []string, candidates ...string) string {
	for _, candidate := range candidates {
		if path := executableInEnvironment(candidate, environment); path != "" {
			return path
		}
	}
	return ""
}

func executableInEnvironment(candidate string, environment []string) string {
	if candidate = strings.TrimSpace(candidate); candidate == "" {
		return ""
	}
	if expanded, ok := expandHomePath(candidate); ok {
		candidate = expanded
	}
	if filepath.IsAbs(candidate) || strings.ContainsRune(candidate, filepath.Separator) {
		if executableFile(candidate) {
			return candidate
		}
		return ""
	}
	extensions := []string{""}
	if runtime.GOOS == "windows" && filepath.Ext(candidate) == "" {
		if extensions = filepath.SplitList(environmentValue(environment, "PATHEXT")); len(extensions) == 0 {
			extensions = []string{".COM", ".EXE", ".BAT", ".CMD"}
		}
	}
	for _, dir := range filepath.SplitList(environmentValue(environment, "PATH")) {
		if dir == "" {
			continue
		}
		for _, ext := range extensions {
			if path := filepath.Join(dir, candidate+ext); executableFile(path) {
				return path
			}
		}
	}
	return ""
}

func executableFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && (runtime.GOOS == "windows" || info.Mode().Perm()&0o111 != 0)
}

func environmentValue(environment []string, name string) string {
	for i := len(environment) - 1; i >= 0; i-- {
		if key, value, ok := strings.Cut(environment[i], "="); ok && strings.EqualFold(key, name) {
			return value
		}
	}
	return ""
}

// NewHTTPProxy returns a proxy selector that snapshots the process environment
// layered over host OS system proxy defaults on first use.
func NewHTTPProxy() func(*http.Request) (*url.URL, error) {
	resolve := sync.OnceValue(func() func(*url.URL) (*url.URL, error) {
		return httpProxyFromEnvironment(WithSystemProxy(context.Background(), os.Environ()))
	})
	return func(request *http.Request) (*url.URL, error) { return resolve()(request.URL) }
}

func httpProxyFromEnvironment(environment []string) func(*url.URL) (*url.URL, error) {
	var cfg httpproxy.Config
	for _, entry := range environment {
		key, value, _ := strings.Cut(entry, "=")
		switch strings.ToUpper(key) {
		case "HTTP_PROXY":
			cfg.HTTPProxy = value
		case "HTTPS_PROXY":
			cfg.HTTPSProxy = value
		case "NO_PROXY":
			cfg.NoProxy = value
		case "REQUEST_METHOD":
			cfg.CGI = value != ""
		}
	}
	slog.Debug("[hostruntime] HTTP proxy policy initialized", "http_proxy_configured", cfg.HTTPProxy != "", "https_proxy_configured", cfg.HTTPSProxy != "")
	return cfg.ProxyFunc()
}

var (
	systemProxyCacheMu      sync.Mutex
	systemProxyCacheValues  []string
	systemProxyCacheExpires time.Time
)

const systemProxyCacheTTL = 30 * time.Second

func cachedSystemProxyEnvironment(ctx context.Context) ([]string, error) {
	now := time.Now()
	systemProxyCacheMu.Lock()
	if now.Before(systemProxyCacheExpires) {
		cached := append([]string(nil), systemProxyCacheValues...)
		systemProxyCacheMu.Unlock()
		return cached, nil
	}
	systemProxyCacheMu.Unlock()

	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	defaults, err := systemProxyEnvironment(probe)
	if err != nil {
		return nil, err
	}
	systemProxyCacheMu.Lock()
	systemProxyCacheValues = append([]string(nil), defaults...)
	systemProxyCacheExpires = time.Now().Add(systemProxyCacheTTL)
	systemProxyCacheMu.Unlock()
	return defaults, nil
}

// WithSystemProxy fills GUI-launch proxy defaults from the host OS. Explicit
// process values win, including empty values that disable a system default.
func WithSystemProxy(ctx context.Context, environment []string) []string {
	defaults, err := cachedSystemProxyEnvironment(ctx)
	if err != nil {
		slog.WarnContext(ctx, "[hostruntime] system proxy lookup failed; using inherited environment", "error", err)
	}
	if len(defaults) > 0 {
		slog.InfoContext(ctx, "[hostruntime] applying system proxy defaults; inherited proxy values take precedence")
	}
	return mergeProxyEnvironment(runtime.GOOS, defaults, environment)
}

func mergeProxyEnvironment(platform string, sources ...[]string) []string {
	merged := make(map[string]string)
	for _, source := range sources {
		proxies := make(map[string]string)
		for _, entry := range source {
			key, value, ok := strings.Cut(entry, "=")
			if !ok || key == "" {
				continue
			}
			switch canonical := strings.ToUpper(key); canonical {
			case "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY":
				if _, exists := proxies[canonical]; !exists || key == strings.ToLower(key) {
					proxies[canonical] = value
				}
			default:
				merged[key] = value
			}
		}
		for key, value := range proxies {
			merged[key] = value
			if platform != "windows" {
				merged[strings.ToLower(key)] = value
			}
		}
	}
	return sortedEnvironment(merged)
}

func windowsProxyEnvironment(enabled uint64, server, bypass string) []string {
	if enabled != 1 || strings.TrimSpace(server) == "" {
		return nil
	}
	proxies := make(map[string]string)
	if strings.Contains(server, "=") {
		for entry := range strings.SplitSeq(server, ";") {
			if kind, value, ok := strings.Cut(entry, "="); ok {
				switch strings.ToLower(strings.TrimSpace(kind)) {
				case "http":
					proxies["HTTP_PROXY"] = proxyURL(value, "http")
				case "https":
					proxies["HTTPS_PROXY"] = proxyURL(value, "http")
				case "socks":
					proxies["ALL_PROXY"] = proxyURL(value, "socks5")
				}
			}
		}
	} else {
		proxies["HTTP_PROXY"] = proxyURL(server, "http")
		proxies["HTTPS_PROXY"] = proxies["HTTP_PROXY"]
	}
	return systemProxyValues(proxies, strings.FieldsFunc(bypass, func(r rune) bool { return r == ';' || r == ',' }))
}

func macProxyEnvironment(output string) []string {
	values := make(map[string]string)
	var bypass []string
	inExceptions := false
	for line := range strings.SplitSeq(output, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "ExceptionsList :") {
			inExceptions = true
			continue
		}
		if inExceptions && line == "}" {
			inExceptions = false
			continue
		}
		if key, value, ok := strings.Cut(line, " : "); ok {
			if inExceptions {
				bypass = append(bypass, value)
			} else {
				values[key] = value
			}
		}
	}
	proxies := make(map[string]string)
	for _, entry := range []struct{ prefix, key, scheme string }{{"HTTP", "HTTP_PROXY", "http"}, {"HTTPS", "HTTPS_PROXY", "http"}, {"SOCKS", "ALL_PROXY", "socks5"}} {
		if values[entry.prefix+"Enable"] == "1" && values[entry.prefix+"Proxy"] != "" && values[entry.prefix+"Port"] != "" {
			proxies[entry.key] = proxyURL(net.JoinHostPort(strings.Trim(values[entry.prefix+"Proxy"], "[]"), values[entry.prefix+"Port"]), entry.scheme)
		}
	}
	return systemProxyValues(proxies, bypass)
}

func proxyURL(value, scheme string) string {
	if value = strings.TrimSpace(value); value == "" {
		return ""
	}
	if !strings.Contains(value, "://") {
		value = scheme + "://" + value
	}
	if parsed, err := url.Parse(value); err != nil || parsed.Hostname() == "" {
		return ""
	}
	return value
}

func systemProxyValues(proxies map[string]string, bypass []string) []string {
	maps.DeleteFunc(proxies, func(_, v string) bool { return v == "" })
	if len(proxies) == 0 {
		return nil
	}
	items := []string{"localhost", "127.0.0.1", "::1"}
	for _, item := range bypass {
		item = strings.TrimSpace(item)
		if item == "<local>" {
			item = ".local"
		}
		if strings.HasPrefix(item, "*.") {
			item = item[1:]
		}
		if item != "" && !slices.Contains(items, item) {
			items = append(items, item)
		}
	}
	proxies["NO_PROXY"] = strings.Join(items, ",")
	return sortedEnvironment(proxies)
}
