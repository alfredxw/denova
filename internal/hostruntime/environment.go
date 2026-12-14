// Package hostruntime resolves the host environment, executables, and proxy
// defaults used by Agent processes without evaluating shell configuration in
// another shell or mutating the parent process environment.
package hostruntime

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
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
	mode := EnvironmentAuto
	if options.Mode == EnvironmentProcess {
		mode = EnvironmentProcess
	}
	if runtime.GOOS == "windows" || mode == EnvironmentProcess {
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
	key := string(mode) + "\x00" + shell + "\x00" + home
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
		call.waiters--
		if call.waiters == 0 {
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
	platformShell := "/bin/bash"
	if runtime.GOOS == "darwin" {
		platformShell = "/bin/zsh"
	}
	if fallback, fallbackErr := resolveLoginShell(platformShell); fallbackErr == nil {
		slog.Warn("[hostruntime] process login shell is unavailable; using platform default",
			"configured_shell", strings.TrimSpace(os.Getenv("SHELL")), "fallback_shell", fallback, "error", err)
		return fallback, nil
	} else {
		return "", errors.Join(err, fmt.Errorf("resolve platform login shell %q: %w", platformShell, fallbackErr))
	}
}

func capture(ctx context.Context, shell, home string, base []string) (EnvironmentSnapshot, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	tokenBytes := make([]byte, 16)
	if _, err := rand.Read(tokenBytes); err != nil {
		return EnvironmentSnapshot{}, fmt.Errorf("create shell environment marker: %w", err)
	}
	token := hex.EncodeToString(tokenBytes)
	begin := []byte("\x00DENOVA_ENV_BEGIN_" + token + "\x00")
	end := []byte("\x00DENOVA_ENV_END_" + token + "\x00")
	script := "printf '\\0DENOVA_ENV_BEGIN_" + token + "\\0'; /usr/bin/env -0; printf '\\0DENOVA_ENV_END_" + token + "\\0'"
	flag := "-ilc"
	if strings.EqualFold(filepath.Base(shell), "fish") {
		flag = "-lic"
	}
	command := exec.CommandContext(ctx, shell, flag, script)
	command.WaitDelay = 250 * time.Millisecond
	configureCaptureCommand(command)
	command.Dir = home
	command.Env = sanitizeEnvironment(base, home)
	command.Stdin = strings.NewReader("")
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
	candidate := strings.TrimSpace(configured)
	if candidate == "" {
		candidate = strings.TrimSpace(os.Getenv("SHELL"))
	}
	if candidate == "" {
		if runtime.GOOS == "darwin" {
			candidate = "/bin/zsh"
		} else {
			candidate = "/bin/bash"
		}
	}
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
	value = strings.TrimSpace(value)
	if value == "" {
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
