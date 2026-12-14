package hostruntime

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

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

// DiscoverForExecutable resolves bundled tools beside executablePath and host shells.
func DiscoverForExecutable(executablePath string) Executables {
	return DiscoverForExecutableWithEnvironment(executablePath, os.Environ(), "")
}

// DiscoverForExecutableWithEnvironment resolves host tools against the immutable
// environment that Agent processes receive.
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

// RipgrepExecutableName returns the platform-specific bundled filename.
func RipgrepExecutableName() string {
	if runtime.GOOS == "windows" {
		return "rg.exe"
	}
	return "rg"
}

// CodexHome resolves the user's host-local Codex configuration directory.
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

// DiscoverCodex resolves a native Codex executable without launching a shell wrapper.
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

// DiscoverClaude resolves a host-local Claude CLI invocation without shell shims.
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

// DiscoverGrok resolves Grok Build's native binary without executing a shell.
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

// DiscoverAntigravity resolves the standalone agy CLI, not the IDE launcher.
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
