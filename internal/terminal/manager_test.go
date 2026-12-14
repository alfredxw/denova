package terminal

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"
)

func newTestManager(t *testing.T) *Manager {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("terminal manager tests target unix pty")
	}
	m := NewManager(Config{Enabled: true, MaxSessions: 2, ScrollbackBytes: 4096})
	t.Cleanup(m.CloseAll)
	return m
}

func mustCreate(t *testing.T, m *Manager, spec Spec) *Session {
	t.Helper()
	if spec.Cwd == "" {
		spec.Cwd = t.TempDir()
	}
	if spec.Command == "" && spec.StartupCommand == "" {
		spec.Command = "/bin/sh"
	}
	s, err := m.Create(spec)
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	return s
}

func waitExited(t *testing.T, s *Session) {
	t.Helper()
	select {
	case <-s.Exited():
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for process exit")
	}
}

func collect(t *testing.T, history []byte, out <-chan []byte, want string) string {
	t.Helper()
	deadline := time.After(2 * time.Second)
	var b strings.Builder
	b.Write(history)
	for want == "" || !strings.Contains(b.String(), want) {
		select {
		case chunk, ok := <-out:
			if !ok {
				return b.String()
			}
			b.Write(chunk)
		case <-deadline:
			t.Fatalf("timed out waiting for %q, got %q", want, b.String())
		}
	}
	return b.String()
}

func TestSessionOutputInputReplayAndExit(t *testing.T) {
	if got, want := resolveShell("denova-shell-that-does-not-exist"), platformDefaultShell(); got != want {
		t.Fatalf("resolveShell fallback = %q, want %q", got, want)
	}

	m := newTestManager(t)
	// Basic command output & exit status
	s := mustCreate(t, m, Spec{Args: []string{"-c", "echo denova-terminal-ok"}})
	hist, out, detach := s.Attach(16)
	defer detach()
	if got := collect(t, hist, out, "denova-terminal-ok"); !strings.Contains(got, "denova-terminal-ok") {
		t.Fatalf("unexpected output: %q", got)
	}
	waitExited(t, s)
	if code, msg := s.ExitStatus(); code != 0 || msg != "" {
		t.Fatalf("exit status = (%d, %q)", code, msg)
	}

	// Final bytes delivered before output channel closes & exit is observable
	s2 := mustCreate(t, m, Spec{Args: []string{"-c", "printf final-output"}})
	hist2, out2, detach2 := s2.Attach(16)
	defer detach2()
	if got := collect(t, hist2, out2, ""); !strings.Contains(got, "final-output") {
		t.Fatalf("final output lost: %q", got)
	}
	select {
	case <-s2.Exited():
	default:
		t.Fatal("output closed before process exit became observable")
	}

	// Scrollback replay after exit
	s3 := mustCreate(t, m, Spec{Args: []string{"-c", "echo replay-marker"}})
	hist3, out3, detach3 := s3.Attach(16)
	collect(t, hist3, out3, "replay-marker")
	detach3()
	waitExited(t, s3)
	replayHist, replayOut, replayDetach := s3.Attach(16)
	defer replayDetach()
	if !strings.Contains(string(replayHist), "replay-marker") {
		t.Fatalf("scrollback missing output: %q", string(replayHist))
	}
	collect(t, nil, replayOut, "")

	// Stdin forwarding
	s4 := mustCreate(t, m, Spec{Args: []string{"-c", "read line; echo got:$line"}})
	hist4, out4, detach4 := s4.Attach(16)
	defer detach4()
	if err := s4.Write([]byte("ping\n")); err != nil {
		t.Fatal(err)
	}
	if got := collect(t, hist4, out4, "got:ping"); !strings.Contains(got, "got:ping") {
		t.Fatalf("stdin echo = %q", got)
	}
}

func TestCLIStartupReturnsToWorkspaceShell(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix pty only")
	}
	m := NewManager(Config{
		Enabled: true, Shell: "/bin/sh", MaxSessions: 1, ScrollbackBytes: 4096,
		Commands: []CommandProfile{{ID: "claude", Name: "Claude Code", Command: "/bin/sh -c 'printf cli-finished'", Enabled: true}},
	})
	t.Cleanup(m.CloseAll)
	startup, err := m.ResolveStartupCommand("claude")
	if err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	s := mustCreate(t, m, Spec{ProfileID: "claude", StartupCommand: startup, Cwd: workspace})
	hist, out, detach := s.Attach(16)
	defer detach()
	collect(t, hist, out, "cli-finished")
	select {
	case <-s.Exited():
		t.Fatal("leaving startup CLI exited workspace shell")
	default:
	}
	if err := s.Write([]byte("pwd\r")); err != nil {
		t.Fatal(err)
	}
	collect(t, nil, out, workspace)
}

func TestManagerLimitsIdempotencyAndProjectClose(t *testing.T) {
	// Concurrency limit & disabling
	m := newTestManager(t)
	first := mustCreate(t, m, Spec{Args: []string{"-c", "sleep 5"}})
	mustCreate(t, m, Spec{Args: []string{"-c", "sleep 5"}})
	if _, err := m.Create(Spec{Command: "/bin/sh", Args: []string{"-c", "sleep 5"}, Cwd: t.TempDir()}); err == nil {
		t.Fatal("expected concurrency limit error")
	}
	if len(m.List()) != 2 {
		t.Fatalf("expected 2 live sessions, got %d", len(m.List()))
	}
	if err := m.Close(first.ID()); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Get(first.ID()); err == nil {
		t.Fatal("closed session still registered")
	}
	m.SetConfig(Config{Enabled: false})
	if _, err := m.Create(Spec{Command: "/bin/sh"}); err == nil || len(m.List()) != 0 {
		t.Fatal("disabled manager allowed create or kept sessions")
	}

	// OwnerTabID idempotency & cross-project conflict
	m2 := newTestManager(t)
	spec := Spec{OwnerTabID: "terminal-tab-1", Command: "/bin/sh", Args: []string{"-c", "sleep 5"}, Cwd: t.TempDir()}
	type res struct {
		s   *Session
		err error
	}
	results, start := make(chan res, 2), make(chan struct{})
	for range 2 {
		go func() {
			defer func() {
				if r := recover(); r != nil {
					results <- res{err: fmt.Errorf("panic: %v", r)}
				}
			}()
			<-start
			s, err := m2.Create(spec)
			results <- res{s, err}
		}()
	}
	close(start)
	r1, r2 := <-results, <-results
	if r1.err != nil || r2.err != nil || r1.s.ID() != r2.s.ID() || len(m2.List()) != 1 || r1.s.Info().OwnerTabID != spec.OwnerTabID {
		t.Fatalf("idempotency failed: r1=%+v r2=%+v list=%d", r1, r2, len(m2.List()))
	}
	if _, err := m2.Create(Spec{OwnerTabID: spec.OwnerTabID, ProjectID: "foreign-project", Command: "/bin/sh", Args: []string{"-c", "exit 0"}, Cwd: t.TempDir()}); !errors.Is(err, ErrOwnerConflict) {
		t.Fatalf("expected ErrOwnerConflict, got %v", err)
	}
	oldID := r1.s.ID()
	_ = m2.Close(oldID)
	if rep := mustCreate(t, m2, spec); rep.ID() == oldID {
		t.Fatal("replacement reused closed session ID")
	}

	// CloseProject rejects live & cleans exited
	m3 := newTestManager(t)
	live := mustCreate(t, m3, Spec{ProjectID: "project-live", Args: []string{"-c", "read line"}})
	exited := mustCreate(t, m3, Spec{ProjectID: "project-exited", Args: []string{"-c", "exit 0"}})
	waitExited(t, exited)
	if err := m3.CloseProject("project-live"); !errors.Is(err, ErrProjectSessionsActive) {
		t.Fatalf("expected ErrProjectSessionsActive, got %v", err)
	}
	if _, err := m3.Get(live.ID()); err != nil {
		t.Fatalf("running session removed: %v", err)
	}
	if err := m3.CloseProject("project-exited"); err != nil {
		t.Fatal(err)
	}
	if _, err := m3.Get(exited.ID()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("exited session remained: %v", err)
	}
}

func TestProfilesScrollbackAndSize(t *testing.T) {
	m := NewManager(Config{
		Enabled: true, MaxSessions: 2, ScrollbackBytes: 4096,
		Commands: []CommandProfile{
			{ID: "codex", Name: "Codex CLI", Command: `npx @openai/codex --profile "deep work"`, Enabled: true},
			{ID: "claude", Name: "Claude Code", Command: `"/Applications/Claude Code/claude" --resume`, Enabled: true},
			{ID: "aider", Name: "Aider", Command: "aider --model sonnet", Enabled: true},
			{ID: "disabled", Name: "Disabled", Command: "disabled", Enabled: false},
			{ID: "aider", Name: "Duplicate", Command: "duplicate", Enabled: true},
		},
	})
	for _, tc := range []struct {
		id, want string
		wantErr  error
	}{
		{"codex", `npx @openai/codex --profile "deep work"`, nil},
		{"claude", `"/Applications/Claude Code/claude" --resume`, nil},
		{"aider", "aider --model sonnet", nil},
		{"shell", "", nil},
		{"disabled", "", ErrInvalidProfile},
		{"unknown", "", ErrInvalidProfile},
	} {
		got, err := m.ResolveStartupCommand(tc.id)
		if !errors.Is(err, tc.wantErr) || got != tc.want {
			t.Fatalf("ResolveStartupCommand(%q) = (%q, %v), want (%q, %v)", tc.id, got, err, tc.want, tc.wantErr)
		}
	}
	cmds := m.AvailableCommands()
	if len(cmds) != 3 || cmds[0].ID != "codex" || cmds[2].ID != "aider" || cmds[0].Command != "" || cmds[0].Enabled {
		t.Fatalf("unexpected available commands: %#v", cmds)
	}
	m.SetConfig(Config{Enabled: true, Commands: []CommandProfile{{ID: "codex", Name: "Codex", Command: `"unterminated`, Enabled: true}}})
	if _, err := m.ResolveStartupCommand("codex"); !errors.Is(err, ErrInvalidLaunchCommand) {
		t.Fatalf("expected ErrInvalidLaunchCommand, got %v", err)
	}

	h := newScrollback(8)
	h.append([]byte("abcdef"))
	h.append([]byte("ghij"))
	if string(h.snapshot()) != "cdefghij" {
		t.Fatalf("scrollback = %q", string(h.snapshot()))
	}
	h.append([]byte("0123456789"))
	if string(h.snapshot()) != "23456789" {
		t.Fatalf("scrollback = %q", string(h.snapshot()))
	}

	for _, tc := range [][4]int{{0, 0, defaultCols, defaultRows}, {-5, -5, defaultCols, defaultRows}, {1, 0, minCols, defaultRows}, {5000, 5000, maxCols, maxRows}, {120, 40, 120, 40}} {
		if cols, rows := normalizeSize(tc[0], tc[1]); cols != tc[2] || rows != tc[3] {
			t.Fatalf("normalizeSize(%d,%d)=(%d,%d), want (%d,%d)", tc[0], tc[1], cols, rows, tc[2], tc[3])
		}
	}
}
