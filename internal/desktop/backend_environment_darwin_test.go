package desktop

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"denova/internal/hostruntime"
)

func TestDesktopLoginPathLaunchesCodexInterpreter(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", "/usr/bin:/bin:/usr/sbin:/sbin")
	t.Setenv("SHELL", filepath.Join(home, "shell"))
	t.Setenv("DENOVA_TEST_INHERITED", "parent")
	for name, body := range map[string]string{
		"shell": "#!/bin/sh\nexport DENOVA_TEST_INHERITED=shell DENOVA_TEST_SHELL_ONLY=private\nexport PATH=\"$HOME:$PATH\"\nexec /bin/sh -c \"$2\"\n",
		"codex": "#!/usr/bin/env node\n",
		"node":  "#!/bin/sh\nprintf launched\n",
	} {
		if err := os.WriteFile(filepath.Join(home, name), []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	env := backendEnvironment()
	if !slices.Contains(env, "DENOVA_TEST_INHERITED=parent") || slices.Contains(env, "DENOVA_TEST_SHELL_ONLY=private") {
		t.Fatal("login shell modified unrelated backend environment")
	}
	executable := hostruntime.DiscoverCodex(env)
	if executable != filepath.Join(home, "codex") {
		t.Fatalf("discovered %q", executable)
	}
	cmd := exec.Command(executable)
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err != nil || string(out) != "launched" {
		t.Fatalf("launch: %q, %v", out, err)
	}
}

func TestDesktopLoginPathFallbackAndTerminalLaunch(t *testing.T) {
	for _, tc := range []struct {
		name, path string
		shouldRun  bool
	}{
		{"failed shell", "/usr/bin:/bin:/usr/sbin:/sbin", true},
		{"terminal", "/custom/bin:/usr/bin:/bin", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			shell := filepath.Join(dir, "shell")
			marker := filepath.Join(dir, "invoked")
			if err := os.WriteFile(shell, []byte("#!/bin/sh\n: > \"$HOME/invoked\"\nexit 1\n"), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", dir)
			t.Setenv("SHELL", shell)
			t.Setenv("PATH", tc.path)
			if !slices.Equal(backendEnvironment(), os.Environ()) {
				t.Fatal("inherited environment changed")
			}
			_, err := os.Stat(marker)
			if tc.shouldRun && err != nil || !tc.shouldRun && !os.IsNotExist(err) {
				t.Fatalf("unexpected shell invocation: %v", err)
			}
		})
	}
}
