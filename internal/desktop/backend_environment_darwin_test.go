package desktop

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"denova/internal/hostruntime"
)

func TestDesktopLoginPathLaunchesCodexInterpreter(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", "/usr/bin:/bin:/usr/sbin:/sbin")
	t.Setenv("SHELL", filepath.Join(home, "shell"))
	for name, body := range map[string]string{
		"shell": "#!/bin/sh\nexport PATH=\"$HOME:$PATH\"\nexec /bin/sh -c \"$2\"\n",
		"codex": "#!/usr/bin/env node\n",
		"node":  "#!/bin/sh\nprintf launched\n",
	} {
		if err := os.WriteFile(filepath.Join(home, name), []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	env := backendEnvironment()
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
