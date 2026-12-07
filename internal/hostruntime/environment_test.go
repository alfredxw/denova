package hostruntime

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestResolveConfiguredLoginShellFallsBackFromForeignHostPath(t *testing.T) {
	fallback, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHELL", fallback)
	configured := filepath.Join(t.TempDir(), "missing-shell")
	got, err := resolveConfiguredLoginShell(configured)
	if err != nil {
		t.Fatal(err)
	}
	if got != fallback {
		t.Fatalf("shell = %q, want current-host fallback %q", got, fallback)
	}
}

func TestResolveEnvironmentCoalescesConcurrentCaptures(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix login-shell capture only")
	}
	dir := t.TempDir()
	countFile := filepath.Join(dir, "invocations")
	fakeShell := filepath.Join(dir, "fake-sh")
	script := "#!/bin/sh\n" +
		"echo x >> \"" + countFile + "\"\n" +
		"sleep 0.15\n" +
		"exec /bin/sh -c \"$2\"\n"
	if err := os.WriteFile(fakeShell, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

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
				return
			}
			if snap.Shell != fakeShell || len(snap.Environment) == 0 {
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
	if err != nil {
		t.Fatal(err)
	}
	if got := len(strings.Fields(string(raw))); got != 1 {
		t.Fatalf("expected 1 coalesced shell capture, got %d", got)
	}
}
