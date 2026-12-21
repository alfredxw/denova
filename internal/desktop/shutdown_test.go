package desktop

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/egoist/mygo"
)

func newTestShell(hooks shutdownHooks) *shell {
	if hooks.flushTimeout == 0 {
		hooks.flushTimeout = 200 * time.Millisecond
	}
	if hooks.inspectTimeout == 0 {
		hooks.inspectTimeout = 100 * time.Millisecond
	}
	if hooks.stopGraceTimeout == 0 {
		hooks.stopGraceTimeout = 100 * time.Millisecond
	}
	if hooks.stopTermTimeout == 0 {
		hooks.stopTermTimeout = 50 * time.Millisecond
	}
	if hooks.translate == nil {
		hooks.translate = func(key string) string { return key }
	}
	if hooks.focusWindow == nil {
		hooks.focusWindow = func() {}
	}
	if hooks.unsetDataDirEnv == nil {
		hooks.unsetDataDirEnv = func() {}
	}
	return &shell{hooks: hooks}
}

func waitShutdown(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown did not finish in time")
	}
}

func TestShutdownOrderingFlushesBeforeStoppingBackendAndReleasingNativeLoop(t *testing.T) {
	var events []string
	var mu sync.Mutex
	record := func(step string) {
		mu.Lock()
		events = append(events, step)
		mu.Unlock()
	}

	var backendStopped atomic.Bool
	var relaunched atomic.Bool

	s := newTestShell(shutdownHooks{
		prepareFrontend: func(_ context.Context, mode string) (frontendQuitResult, error) {
			if backendStopped.Load() {
				t.Error("backend was stopped before frontend drafts flushed")
			}
			record("flush:" + mode)
			return frontendQuitResult{Status: frontendQuitFlushed, FlushedCount: 2}, nil
		},
		inspectBackend: func(context.Context) (activity, error) {
			if backendStopped.Load() {
				t.Error("backend was stopped before inspect")
			}
			record("inspect")
			return activity{}, nil
		},
		destroyWindow: func() { record("destroy_window") },
		stopBackend: func(_, _ time.Duration, _ <-chan struct{}) {
			backendStopped.Store(true)
			record("stop_backend")
		},
		finishNative: func(relaunch bool) {
			if !backendStopped.Load() {
				t.Error("native quit ran before backend exited and released instance lock")
			}
			relaunched.Store(relaunch)
			record("finish_native")
		},
	})

	waitShutdown(t, s.requestShutdown(shutdownTriggerQuit))

	want := []string{"flush:auto", "inspect", "destroy_window", "stop_backend", "finish_native"}
	if !slices.Equal(events, want) {
		t.Fatalf("unexpected shutdown order:\n got: %v\nwant: %v", events, want)
	}
	if relaunched.Load() {
		t.Fatal("normal quit should not request relaunch")
	}
	if s.shutdown.currentPhase() != shutdownDone {
		t.Fatalf("expected shutdownDone, got %s", s.shutdown.currentPhase())
	}
}

func TestShutdownManualDraftsSaveDiscardAndCancelFlows(t *testing.T) {
	t.Run("save and quit flushes manual drafts", func(t *testing.T) {
		var modes []string
		var focused, finished bool
		s := newTestShell(shutdownHooks{
			prepareFrontend: func(_ context.Context, mode string) (frontendQuitResult, error) {
				modes = append(modes, mode)
				if mode == "auto" {
					return frontendQuitResult{Status: frontendQuitUnsavedManual, DirtyCount: 1, Items: []string{"ch1.md"}}, nil
				}
				return frontendQuitResult{Status: frontendQuitFlushed, FlushedCount: 1}, nil
			},
			inspectBackend: func(context.Context) (activity, error) { return activity{}, nil },
			focusWindow:    func() { focused = true },
			confirmDialog: func(opts mygo.MessageOptions) (mygo.MessageResult, error) {
				if opts.Message != "unsavedMessage" {
					t.Fatalf("unexpected dialog message %q", opts.Message)
				}
				return mygo.MessageResult{Button: 0}, nil // Save and quit
			},
			destroyWindow: func() {},
			stopBackend:   func(_, _ time.Duration, _ <-chan struct{}) {},
			finishNative:  func(bool) { finished = true },
		})

		waitShutdown(t, s.requestShutdown(shutdownTriggerQuit))
		if !focused || !finished || !slices.Equal(modes, []string{"auto", "force"}) {
			t.Fatalf("focused=%v finished=%v modes=%v", focused, finished, modes)
		}
	})

	t.Run("cancel keeps window and backend alive and resets to idle", func(t *testing.T) {
		var stopped, destroyed, finished bool
		s := newTestShell(shutdownHooks{
			prepareFrontend: func(context.Context, string) (frontendQuitResult, error) {
				return frontendQuitResult{Status: frontendQuitUnsavedManual, DirtyCount: 1}, nil
			},
			inspectBackend: func(context.Context) (activity, error) {
				t.Error("inspect should not run after user canceled on unsaved drafts")
				return activity{}, nil
			},
			confirmDialog: func(mygo.MessageOptions) (mygo.MessageResult, error) {
				return mygo.MessageResult{Button: 2}, nil // Cancel
			},
			destroyWindow: func() { destroyed = true },
			stopBackend:   func(_, _ time.Duration, _ <-chan struct{}) { stopped = true },
			finishNative:  func(bool) { finished = true },
		})

		waitShutdown(t, s.requestShutdown(shutdownTriggerQuit))
		if stopped || destroyed || finished {
			t.Fatalf("cancel should not tear down app: stopped=%v destroyed=%v finished=%v", stopped, destroyed, finished)
		}
		if s.shutdown.currentPhase() != shutdownIdle {
			t.Fatalf("expected idle after cancel, got %s", s.shutdown.currentPhase())
		}
	})

	t.Run("forced save conflict lets user return to app without losing edits", func(t *testing.T) {
		dialogCalls := 0
		var finished bool
		s := newTestShell(shutdownHooks{
			prepareFrontend: func(_ context.Context, mode string) (frontendQuitResult, error) {
				if mode == "auto" {
					return frontendQuitResult{Status: frontendQuitUnsavedManual, DirtyCount: 1}, nil
				}
				return frontendQuitResult{Status: frontendQuitConflict, DirtyCount: 1}, nil
			},
			inspectBackend: func(context.Context) (activity, error) { return activity{}, nil },
			confirmDialog: func(opts mygo.MessageOptions) (mygo.MessageResult, error) {
				dialogCalls++
				if dialogCalls == 1 {
					return mygo.MessageResult{Button: 0}, nil // Save and quit
				}
				if opts.Message != "saveFailedMessage" {
					t.Fatalf("expected saveFailedMessage, got %q", opts.Message)
				}
				return mygo.MessageResult{Button: 0}, nil // Return to Denova
			},
			destroyWindow: func() { t.Error("window should not be destroyed") },
			stopBackend:   func(_, _ time.Duration, _ <-chan struct{}) { t.Error("backend should not stop") },
			finishNative:  func(bool) { finished = true },
		})

		waitShutdown(t, s.requestShutdown(shutdownTriggerQuit))
		if dialogCalls != 2 || finished || s.shutdown.currentPhase() != shutdownIdle {
			t.Fatalf("dialogCalls=%d finished=%v phase=%s", dialogCalls, finished, s.shutdown.currentPhase())
		}
	})

	t.Run("discard on conflict proceeds to quit", func(t *testing.T) {
		var finished bool
		s := newTestShell(shutdownHooks{
			prepareFrontend: func(context.Context, string) (frontendQuitResult, error) {
				return frontendQuitResult{Status: frontendQuitConflict, DirtyCount: 1}, nil
			},
			inspectBackend: func(context.Context) (activity, error) { return activity{}, nil },
			confirmDialog: func(opts mygo.MessageOptions) (mygo.MessageResult, error) {
				if opts.Message != "saveFailedMessage" {
					t.Fatalf("expected saveFailedMessage, got %q", opts.Message)
				}
				return mygo.MessageResult{Button: 1}, nil // Discard and quit
			},
			destroyWindow: func() {},
			stopBackend:   func(_, _ time.Duration, _ <-chan struct{}) {},
			finishNative:  func(bool) { finished = true },
		})

		waitShutdown(t, s.requestShutdown(shutdownTriggerQuit))
		if !finished {
			t.Fatal("discarding conflicted draft should complete quit")
		}
	})
}

func TestShutdownInspectTimeoutAndErrorsNeverTrapQuit(t *testing.T) {
	t.Run("interactive inspect timeout offers force quit", func(t *testing.T) {
		var prompted, finished bool
		s := newTestShell(shutdownHooks{
			inspectTimeout: 30 * time.Millisecond,
			prepareFrontend: func(context.Context, string) (frontendQuitResult, error) {
				return frontendQuitResult{Status: frontendQuitClean}, nil
			},
			inspectBackend: func(ctx context.Context) (activity, error) {
				<-ctx.Done()
				return activity{}, ctx.Err()
			},
			confirmDialog: func(opts mygo.MessageOptions) (mygo.MessageResult, error) {
				prompted = true
				if opts.Message != "unresponsiveMessage" {
					t.Fatalf("expected unresponsiveMessage, got %q", opts.Message)
				}
				return mygo.MessageResult{Button: 1}, nil // Force quit
			},
			destroyWindow: func() {},
			stopBackend:   func(_, _ time.Duration, _ <-chan struct{}) {},
			finishNative:  func(bool) { finished = true },
		})

		waitShutdown(t, s.requestShutdown(shutdownTriggerQuit))
		if !prompted || !finished {
			t.Fatalf("prompted=%v finished=%v", prompted, finished)
		}
	})

	t.Run("restart pid fails open without blocking on modal dialogs", func(t *testing.T) {
		var finished bool
		s := newTestShell(shutdownHooks{
			prepareFrontend: func(context.Context, string) (frontendQuitResult, error) {
				return frontendQuitResult{}, errors.New("renderer wedged")
			},
			inspectBackend: func(context.Context) (activity, error) {
				return activity{}, errors.New("broken pipe")
			},
			confirmDialog: func(mygo.MessageOptions) (mygo.MessageResult, error) {
				t.Error("non-interactive restart quit must not open a dialog")
				return mygo.MessageResult{}, nil
			},
			destroyWindow: func() {},
			stopBackend:   func(_, _ time.Duration, _ <-chan struct{}) {},
			finishNative:  func(bool) { finished = true },
		})

		waitShutdown(t, s.requestShutdown(shutdownTriggerRestartPID))
		if !finished {
			t.Fatal("restart pid quit should fail open and finish")
		}
	})
}

func TestShutdownChangeDataFlushesChoosesDirectoryStopsBackendAndRelaunches(t *testing.T) {
	var events []string
	var relaunched bool
	s := newTestShell(shutdownHooks{
		prepareFrontend: func(_ context.Context, mode string) (frontendQuitResult, error) {
			events = append(events, "flush:"+mode)
			return frontendQuitResult{Status: frontendQuitFlushed, FlushedCount: 1}, nil
		},
		inspectBackend: func(context.Context) (activity, error) {
			events = append(events, "inspect")
			return activity{Active: true}, nil
		},
		confirmDialog: func(opts mygo.MessageOptions) (mygo.MessageResult, error) {
			events = append(events, "confirm:"+opts.Message)
			return mygo.MessageResult{Button: 1}, nil
		},
		chooseDataDir: func() (bool, error) {
			events = append(events, "choose_dir")
			return true, nil
		},
		destroyWindow:   func() { events = append(events, "destroy_window") },
		stopBackend:     func(_, _ time.Duration, _ <-chan struct{}) { events = append(events, "stop_backend") },
		unsetDataDirEnv: func() { events = append(events, "unset_env") },
		finishNative: func(relaunch bool) {
			relaunched = relaunch
			events = append(events, "finish_native")
		},
	})

	waitShutdown(t, s.requestShutdown(shutdownTriggerChangeData))
	want := []string{"flush:auto", "inspect", "confirm:changeDataMessage", "choose_dir", "destroy_window", "stop_backend", "unset_env", "finish_native"}
	if !slices.Equal(events, want) {
		t.Fatalf("unexpected changeData sequence:\n got: %v\nwant: %v", events, want)
	}
	if !relaunched {
		t.Fatal("changeData should finish with relaunch=true")
	}
}

func TestShutdownCancelsInFlightStartupAndEscalatesForceStop(t *testing.T) {
	stopEntered := make(chan struct{})
	forceObserved := make(chan struct{})
	var finished atomic.Bool

	s := newTestShell(shutdownHooks{
		prepareFrontend: func(context.Context, string) (frontendQuitResult, error) {
			return frontendQuitResult{Status: frontendQuitClean}, nil
		},
		inspectBackend: func(context.Context) (activity, error) { return activity{}, nil },
		destroyWindow:  func() {},
		stopBackend: func(_, _ time.Duration, force <-chan struct{}) {
			close(stopEntered)
			<-force
			close(forceObserved)
		},
		finishNative: func(bool) { finished.Store(true) },
	})

	startupCtx, finishStartup := s.beginStartup()
	defer finishStartup()

	done := s.requestShutdown(shutdownTriggerQuit)
	select {
	case <-startupCtx.Done():
	case <-time.After(time.Second):
		t.Fatal("requestShutdown did not cancel in-flight startup context")
	}
	select {
	case <-stopEntered:
	case <-time.After(time.Second):
		t.Fatal("shutdown did not enter stopping phase")
	}

	// Second quit request while stopping escalates force channel immediately.
	s.requestShutdown(shutdownTriggerQuit)
	select {
	case <-forceObserved:
	case <-time.After(time.Second):
		t.Fatal("second quit request did not escalate force channel")
	}
	waitShutdown(t, done)
	if !finished.Load() {
		t.Fatal("shutdown did not finish after escalation")
	}
}

func TestHelperStubbornBackend(t *testing.T) {
	if os.Getenv("DENOVA_TEST_STUBBORN_BACKEND") != "1" {
		return
	}
	// Ignore stdin EOF and SIGTERM so only Kill() terminates this helper.
	sig := make(chan os.Signal, 2)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	_, _ = io.Copy(io.Discard, os.Stdin)
	time.Sleep(30 * time.Second)
}

func TestBackendStopWithTimeoutKillsStubbornSubprocess(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperStubbornBackend$")
	cmd.Env = append(os.Environ(), "DENOVA_TEST_STUBBORN_BACKEND=1")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = cmd.Wait()
	}()
	b := &backend{cmd: cmd, in: stdin, done: done}

	started := time.Now()
	b.stopWithTimeout(40*time.Millisecond, 40*time.Millisecond, nil)
	elapsed := time.Since(started)

	if elapsed > 2*time.Second {
		t.Fatalf("stopWithTimeout took too long: %v", elapsed)
	}
	select {
	case <-done:
	default:
		t.Fatal("stubborn backend process did not exit after stopWithTimeout")
	}
}
