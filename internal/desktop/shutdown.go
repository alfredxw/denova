package desktop

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/egoist/mygo"
)

type shutdownPhase int

const (
	shutdownIdle shutdownPhase = iota
	shutdownPreparing
	shutdownStopping
	shutdownDone
)

func (p shutdownPhase) String() string {
	switch p {
	case shutdownIdle:
		return "idle"
	case shutdownPreparing:
		return "preparing"
	case shutdownStopping:
		return "stopping"
	case shutdownDone:
		return "done"
	default:
		return fmt.Sprintf("unknown(%d)", int(p))
	}
}

type shutdownTrigger int

const (
	shutdownTriggerQuit shutdownTrigger = iota
	shutdownTriggerChangeData
	shutdownTriggerRelaunch
	shutdownTriggerRestartPID
	shutdownTriggerSignal
	shutdownTriggerImmediate
)

func (t shutdownTrigger) String() string {
	switch t {
	case shutdownTriggerQuit:
		return "quit"
	case shutdownTriggerChangeData:
		return "change_data"
	case shutdownTriggerRelaunch:
		return "relaunch"
	case shutdownTriggerRestartPID:
		return "restart_pid"
	case shutdownTriggerSignal:
		return "signal"
	case shutdownTriggerImmediate:
		return "immediate"
	default:
		return fmt.Sprintf("unknown(%d)", int(t))
	}
}

func (t shutdownTrigger) isInteractive() bool {
	return t == shutdownTriggerQuit || t == shutdownTriggerChangeData || t == shutdownTriggerRelaunch
}

func (t shutdownTrigger) wantsRelaunch() bool {
	return t == shutdownTriggerChangeData || t == shutdownTriggerRelaunch
}

type frontendQuitStatus string

const (
	frontendQuitClean         frontendQuitStatus = "clean"
	frontendQuitFlushed       frontendQuitStatus = "flushed"
	frontendQuitUnsavedManual frontendQuitStatus = "unsaved_manual"
	frontendQuitConflict      frontendQuitStatus = "conflict"
	frontendQuitFailed        frontendQuitStatus = "failed"
)

type frontendQuitResult struct {
	Status       frontendQuitStatus `json:"status"`
	DirtyCount   int                `json:"dirtyCount"`
	FlushedCount int                `json:"flushedCount"`
	Items        []string           `json:"items"`
}

const (
	defaultFrontendFlushTimeout  = 5 * time.Second
	defaultQuitInspectTimeout    = 2 * time.Second
	defaultNonInteractiveTimeout = 2 * time.Second
)

// shutdownHooks isolates native UI and process boundaries so the shutdown
// state machine can be exercised deterministically in unit tests.
type shutdownHooks struct {
	flushTimeout     time.Duration
	inspectTimeout   time.Duration
	stopGraceTimeout time.Duration
	stopTermTimeout  time.Duration

	prepareFrontend func(ctx context.Context, mode string) (frontendQuitResult, error)
	inspectBackend  func(ctx context.Context) (activity, error)
	confirmDialog   func(opts mygo.MessageOptions) (mygo.MessageResult, error)
	chooseDataDir   func() (bool, error)
	focusWindow     func()
	destroyWindow   func()
	stopBackend     func(grace, term time.Duration, force <-chan struct{})
	unsetDataDirEnv func()
	finishNative    func(relaunch bool)
	translate       func(key string) string
}

type shutdownCoordinator struct {
	mu            sync.Mutex
	phase         shutdownPhase
	escalated     bool
	prepareCancel context.CancelFunc
	forceCh       chan struct{}
	forceOnce     sync.Once
	doneCh        chan struct{}
	relaunch      bool
}

func (c *shutdownCoordinator) currentPhase() shutdownPhase {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.phase
}

func (c *shutdownCoordinator) isActive() bool {
	return c.currentPhase() != shutdownIdle
}

func (c *shutdownCoordinator) triggerForceLocked() {
	c.escalated = true
	if c.prepareCancel != nil {
		c.prepareCancel()
	}
	if c.forceCh != nil {
		c.forceOnce.Do(func() { close(c.forceCh) })
	}
}

func (c *shutdownCoordinator) isEscalated() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.escalated
}

func (s *shell) resolvedShutdownHooks() shutdownHooks {
	h := s.hooks
	if h.flushTimeout <= 0 {
		h.flushTimeout = defaultFrontendFlushTimeout
	}
	if h.inspectTimeout <= 0 {
		h.inspectTimeout = defaultQuitInspectTimeout
	}
	if h.stopGraceTimeout <= 0 {
		h.stopGraceTimeout = defaultStopGraceTimeout
	}
	if h.stopTermTimeout <= 0 {
		h.stopTermTimeout = defaultStopTermTimeout
	}
	if h.prepareFrontend == nil {
		h.prepareFrontend = s.evalPrepareFrontendQuit
	}
	if h.inspectBackend == nil {
		h.inspectBackend = s.inspectActiveBackend
	}
	if h.confirmDialog == nil {
		h.confirmDialog = mygo.Dialog.Message
	}
	if h.chooseDataDir == nil {
		h.chooseDataDir = s.chooseData
	}
	if h.focusWindow == nil {
		h.focusWindow = s.focus
	}
	if h.destroyWindow == nil {
		h.destroyWindow = func() {
			if w := s.window.Swap(nil); w != nil && !w.IsDestroyed() {
				w.Destroy()
			}
		}
	}
	if h.stopBackend == nil {
		h.stopBackend = func(grace, term time.Duration, force <-chan struct{}) {
			if b := s.backend.Swap(nil); b != nil {
				b.stopWithTimeout(grace, term, force)
			}
		}
	}
	if h.unsetDataDirEnv == nil {
		h.unsetDataDirEnv = func() { _ = os.Unsetenv("DENOVA_DIR") }
	}
	if h.finishNative == nil {
		h.finishNative = func(relaunch bool) {
			s.allowQuit.Store(true)
			if relaunch {
				mygo.App.Relaunch()
				return
			}
			mygo.App.Quit()
		}
	}
	if h.translate == nil {
		h.translate = s.t
	}
	return h
}

func (s *shell) evalPrepareFrontendQuit(ctx context.Context, mode string) (frontendQuitResult, error) {
	w := s.window.Load()
	if w == nil || w.IsDestroyed() {
		return frontendQuitResult{Status: frontendQuitClean}, nil
	}
	modeLiteral := `"auto"`
	if mode == "force" {
		modeLiteral = `"force"`
	}
	script := fmt.Sprintf(
		`typeof window.__denovaPrepareQuit === "function" ? window.__denovaPrepareQuit(%s).then(JSON.stringify) : '{"status":"clean","dirtyCount":0,"flushedCount":0,"items":[]}'`,
		modeLiteral,
	)
	raw, err := w.Page().EvalContext(ctx, script)
	if err != nil {
		return frontendQuitResult{}, err
	}
	text, ok := raw.(string)
	if !ok || text == "" {
		return frontendQuitResult{Status: frontendQuitClean}, nil
	}
	var result frontendQuitResult
	if err := json.Unmarshal([]byte(text), &result); err != nil {
		return frontendQuitResult{}, fmt.Errorf("decode frontend quit flush result: %w", err)
	}
	return result, nil
}

func (s *shell) inspectActiveBackend(ctx context.Context) (activity, error) {
	b := s.backend.Load()
	if b == nil || b.stopping.Load() {
		return activity{}, nil
	}
	var act activity
	if err := b.request(ctx, "inspect", &act); err != nil {
		return activity{}, err
	}
	return act, nil
}

// requestShutdown starts or escalates the single-flight asynchronous desktop shutdown flow.
// It never blocks the OS main thread and returns a channel closed when the attempt finishes or cancels.
func (s *shell) requestShutdown(trigger shutdownTrigger) <-chan struct{} {
	hooks := s.resolvedShutdownHooks()

	s.shutdown.mu.Lock()
	switch s.shutdown.phase {
	case shutdownIdle:
		s.shutdown.phase = shutdownPreparing
		s.shutdown.escalated = trigger == shutdownTriggerSignal || trigger == shutdownTriggerImmediate
		s.shutdown.relaunch = trigger.wantsRelaunch()
		s.shutdown.forceCh = make(chan struct{})
		s.shutdown.forceOnce = sync.Once{}
		done := make(chan struct{})
		s.shutdown.doneCh = done
		prepareCtx, prepareCancel := context.WithCancel(context.Background())
		s.shutdown.prepareCancel = prepareCancel
		forceCh := s.shutdown.forceCh
		s.shutdown.mu.Unlock()

		// Cancel any in-flight cold start so shutdown never stalls behind startup waits.
		s.cancelStartup()
		s.async("shutdown", func() error {
			defer prepareCancel()
			s.runShutdown(prepareCtx, trigger, forceCh, done, hooks)
			return nil
		})
		return done

	case shutdownPreparing:
		done := s.shutdown.doneCh
		switch trigger {
		case shutdownTriggerSignal, shutdownTriggerImmediate:
			slog.Info("Desktop shutdown escalated during prepare", "trigger", trigger.String())
			s.shutdown.triggerForceLocked()
		default:
			slog.Info("Desktop shutdown already preparing; focusing window", "trigger", trigger.String())
			s.shutdown.mu.Unlock()
			hooks.focusWindow()
			return done
		}
		s.shutdown.mu.Unlock()
		return done

	case shutdownStopping:
		done := s.shutdown.doneCh
		switch trigger {
		case shutdownTriggerQuit, shutdownTriggerSignal, shutdownTriggerImmediate:
			slog.Info("Desktop shutdown force-escalated during backend stop", "trigger", trigger.String())
			s.shutdown.triggerForceLocked()
		}
		s.shutdown.mu.Unlock()
		return done

	case shutdownDone:
		done := s.shutdown.doneCh
		relaunch := s.shutdown.relaunch
		s.shutdown.mu.Unlock()
		hooks.finishNative(relaunch)
		return done

	default:
		done := s.shutdown.doneCh
		s.shutdown.mu.Unlock()
		return done
	}
}

func (s *shell) runShutdown(prepareCtx context.Context, trigger shutdownTrigger, forceCh <-chan struct{}, done chan struct{}, hooks shutdownHooks) {
	defer close(done)

	commit := func(relaunch bool) {
		s.shutdown.mu.Lock()
		s.shutdown.phase = shutdownStopping
		s.shutdown.relaunch = relaunch
		s.shutdown.prepareCancel = nil
		s.shutdown.mu.Unlock()

		// Destroy the window before stopping the backend so the WebView cannot
		// issue new mutations, and stop the backend completely before letting
		// mygo release the single-instance lock or relaunch.
		hooks.destroyWindow()
		s.operation.Lock()
		hooks.stopBackend(hooks.stopGraceTimeout, hooks.stopTermTimeout, forceCh)
		s.operation.Unlock()

		if trigger == shutdownTriggerChangeData {
			hooks.unsetDataDirEnv()
		}

		s.shutdown.mu.Lock()
		s.shutdown.phase = shutdownDone
		s.shutdown.mu.Unlock()

		slog.Info("Desktop shutdown backend stopped; finishing native loop", "trigger", trigger.String(), "relaunch", relaunch)
		hooks.finishNative(relaunch)
	}

	cancelToIdle := func(reason string) {
		s.shutdown.mu.Lock()
		s.shutdown.phase = shutdownIdle
		s.shutdown.escalated = false
		s.shutdown.relaunch = false
		s.shutdown.prepareCancel = nil
		s.shutdown.mu.Unlock()
		slog.Info("Desktop shutdown canceled", "trigger", trigger.String(), "reason", reason)
	}

	// Immediate and OS-signal exits bypass interactive confirmation completely.
	if trigger == shutdownTriggerImmediate || trigger == shutdownTriggerSignal {
		commit(false)
		return
	}

	// Phase 1a: Flush frontend drafts while the backend proxy is still alive.
	if proceed := s.prepareDraftsForShutdown(prepareCtx, trigger, hooks); !proceed {
		if s.shutdown.isEscalated() {
			commit(false)
			return
		}
		cancelToIdle("drafts")
		return
	}

	// Phase 1b: Inspect backend tasks with a short bounded timeout (fail-open or force-quit prompt on error).
	if !s.shutdown.isEscalated() {
		if proceed := s.confirmBackendActivityForShutdown(prepareCtx, trigger, hooks); !proceed {
			if s.shutdown.isEscalated() {
				commit(false)
				return
			}
			cancelToIdle("backend_activity")
			return
		}
	}

	// Phase 1c: Pick the new data directory only after drafts & running tasks are confirmed.
	if trigger == shutdownTriggerChangeData && !s.shutdown.isEscalated() {
		ok, err := hooks.chooseDataDir()
		if err != nil {
			slog.Error("Select data directory failed", "error", err)
			cancelToIdle("choose_data_error")
			return
		}
		if !ok {
			cancelToIdle("choose_data_canceled")
			return
		}
	}

	commit(trigger.wantsRelaunch() && !s.shutdown.isEscalated())
}

func (s *shell) prepareDraftsForShutdown(parentCtx context.Context, trigger shutdownTrigger, hooks shutdownHooks) bool {
	timeout := hooks.flushTimeout
	if !trigger.isInteractive() && timeout > defaultNonInteractiveTimeout {
		timeout = defaultNonInteractiveTimeout
	}
	flushCtx, cancel := context.WithTimeout(parentCtx, timeout)
	defer cancel()

	res, err := hooks.prepareFrontend(flushCtx, "auto")
	if err != nil {
		slog.Warn("Desktop frontend quit flush failed", "trigger", trigger.String(), "error", err)
		if !trigger.isInteractive() {
			return true
		}
		return s.confirmForceQuit(hooks)
	}

	slog.Info("Desktop frontend quit flush completed", "trigger", trigger.String(), "status", res.Status, "flushed", res.FlushedCount, "dirty", res.DirtyCount)
	switch res.Status {
	case "", frontendQuitClean, frontendQuitFlushed:
		return true

	case frontendQuitUnsavedManual:
		if !trigger.isInteractive() {
			return true
		}
		hooks.focusWindow()
		msgKey, saveKey, discardKey := "unsavedMessage", "saveAndQuit", "discardAndQuit"
		if trigger.wantsRelaunch() {
			msgKey, saveKey, discardKey = "unsavedRestartMessage", "saveAndRestart", "discardAndRestart"
		}
		choice, dialogErr := hooks.confirmDialog(mygo.MessageOptions{
			Type:          mygo.MessageWarning,
			Message:       hooks.translate(msgKey),
			Detail:        hooks.translate("unsavedDetail"),
			Buttons:       []string{hooks.translate(saveKey), hooks.translate(discardKey), hooks.translate("cancel")},
			DefaultButton: 0,
			CancelButton:  2,
		})
		if dialogErr != nil {
			slog.Warn("Unsaved draft confirmation dialog failed", "error", dialogErr)
			return false
		}
		switch choice.Button {
		case 0:
			forceCtx, forceCancel := context.WithTimeout(parentCtx, hooks.flushTimeout)
			defer forceCancel()
			forced, forceErr := hooks.prepareFrontend(forceCtx, "force")
			if forceErr == nil && (forced.Status == "" || forced.Status == frontendQuitClean || forced.Status == frontendQuitFlushed) {
				return true
			}
			slog.Warn("Desktop forced draft save did not cleanly complete", "status", forced.Status, "error", forceErr)
			return s.confirmDiscardFailedDrafts(trigger, hooks)
		case 1:
			return true
		default:
			return false
		}

	case frontendQuitConflict, frontendQuitFailed:
		if !trigger.isInteractive() {
			return true
		}
		hooks.focusWindow()
		return s.confirmDiscardFailedDrafts(trigger, hooks)

	default:
		slog.Warn("Unknown frontend quit flush status", "status", res.Status)
		return true
	}
}

func (s *shell) confirmDiscardFailedDrafts(trigger shutdownTrigger, hooks shutdownHooks) bool {
	discardKey := "discardAndQuit"
	if trigger.wantsRelaunch() {
		discardKey = "discardAndRestart"
	}
	choice, err := hooks.confirmDialog(mygo.MessageOptions{
		Type:          mygo.MessageWarning,
		Message:       hooks.translate("saveFailedMessage"),
		Detail:        hooks.translate("saveFailedDetail"),
		Buttons:       []string{hooks.translate("returnToApp"), hooks.translate(discardKey)},
		DefaultButton: 0,
		CancelButton:  0,
	})
	return err == nil && choice.Button == 1
}

func (s *shell) confirmForceQuit(hooks shutdownHooks) bool {
	choice, err := hooks.confirmDialog(mygo.MessageOptions{
		Type:          mygo.MessageWarning,
		Message:       hooks.translate("unresponsiveMessage"),
		Detail:        hooks.translate("unresponsiveDetail"),
		Buttons:       []string{hooks.translate("cancel"), hooks.translate("forceQuit")},
		DefaultButton: 0,
		CancelButton:  0,
	})
	return err == nil && choice.Button == 1
}

func (s *shell) confirmBackendActivityForShutdown(parentCtx context.Context, trigger shutdownTrigger, hooks shutdownHooks) bool {
	inspectCtx, cancel := context.WithTimeout(parentCtx, hooks.inspectTimeout)
	defer cancel()

	act, err := hooks.inspectBackend(inspectCtx)
	if err != nil {
		slog.Warn("Desktop backend inspect failed during shutdown", "trigger", trigger.String(), "error", err)
		if !trigger.isInteractive() {
			return true
		}
		return s.confirmForceQuit(hooks)
	}
	slog.Info("Desktop activity inspected", "trigger", trigger.String(), "active", act.Active, "scheduled", act.Scheduled)
	if (!act.Active && !act.Scheduled) || !trigger.isInteractive() {
		return true
	}
	messageKey, actionKey := "quitMessage", "quit"
	if trigger == shutdownTriggerChangeData {
		messageKey, actionKey = "changeDataMessage", "changeDataConfirm"
	}
	choice, dialogErr := hooks.confirmDialog(mygo.MessageOptions{
		Message:      hooks.translate(messageKey),
		Detail:       hooks.translate("quitDetail"),
		Buttons:      []string{hooks.translate("cancel"), hooks.translate(actionKey)},
		CancelButton: 0,
	})
	return dialogErr == nil && choice.Button == 1
}
