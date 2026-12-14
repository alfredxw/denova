package app

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"time"

	"denova/config"
	agentrun "denova/internal/agents/run"
	apptask "denova/internal/app/task"
	"denova/internal/buildinfo"
	"denova/internal/i18n"
	"denova/internal/observability"
	"denova/internal/update"
)

func (a *App) CheckUpdate(ctx context.Context) (update.CheckResult, error) {
	return a.updateService().Check(ctx)
}

func (a *App) InstallUpdate(ctx context.Context) (update.InstallResult, error) {
	return a.installUpdate(ctx, nil)
}

func (a *App) InstallLocalUpdate(ctx context.Context, name string, archive io.Reader) (update.InstallResult, error) {
	return a.updateService().InstallLocal(ctx, name, archive)
}

func (a *App) updateService() *update.Service {
	if a == nil {
		return update.NewService()
	}
	a.ensureServices()
	return a.updates
}

func (a *App) installUpdate(ctx context.Context, progress func(update.InstallProgress)) (update.InstallResult, error) {
	if a == nil {
		return a.updateService().InstallWithProgress(ctx, progress)
	}
	operation, err := a.acquireRootOperation(context.WithoutCancel(ctx))
	if err != nil {
		return update.InstallResult{}, err
	}
	defer operation.Release()
	return a.updateService().InstallWithProgress(operation.Context(), progress)
}

func (a *App) StartInstallUpdateTask(locale string) *apptask.Task {
	return apptask.New(func(ctx context.Context, _ *apptask.Task, emit func(agentrun.Event)) {
		result, err := a.installUpdate(ctx, func(progress update.InstallProgress) {
			emit(agentrun.Event{Type: "update_progress", Data: progress})
		})
		if err != nil {
			slog.ErrorContext(ctx, "[app/updates.go] update installation failed", "error", err)
			emit(agentrun.Event{Type: "error", Data: map[string]any{
				"message": i18n.New(locale).T("api.update.installFailed"), "code": "api.update.installFailed",
				"details": map[string]any{"operation": "update.install", "detail": observability.ErrorCause(err)},
			}})
			return
		}
		emit(agentrun.Event{Type: "update_result", Data: result})
	})
}

func (a *App) startRootWorker(ctx context.Context, label string, work func(context.Context)) {
	workerCtx, lease, err := a.rootScope.AcquireContext(ctx)
	if err != nil {
		slog.ErrorContext(ctx, label+"_start_failed", "error", err)
		return
	}
	go func() {
		defer lease.Release()
		defer func() {
			if recovered := recover(); recovered != nil {
				slog.ErrorContext(workerCtx, label+"_panic", "error", recovered)
			}
		}()
		work(workerCtx)
	}()
}

func (a *App) startSoftwareUpdates(ctx context.Context) {
	if buildinfo.Distribution == "desktop" {
		return
	}
	a.startRootWorker(ctx, "update_worker", func(ctx context.Context) { a.updates.RunAutomatic(ctx, a.updatePolicy) })
	a.startRootWorker(ctx, "update_worker", a.waitForUpdateRestart)
}

func (a *App) startResourceUpdates(ctx context.Context) {
	a.startRootWorker(ctx, "resource_update_worker", func(workerCtx context.Context) {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		a.ResourceExchange().UpdateDue(workerCtx, time.Now().UTC(), a.ApplyResourcePlan)
		for {
			select {
			case <-workerCtx.Done():
				return
			case now := <-ticker.C:
				a.ResourceExchange().UpdateDue(workerCtx, now.UTC(), a.ApplyResourcePlan)
			}
		}
	})
}

func (a *App) updatePolicy() (update.Policy, error) {
	a.mu.RLock()
	dataDir := a.cfg.DataDir()
	a.mu.RUnlock()
	layers, err := config.LoadLayeredWithStartupConfigAt(dataDir, "", "")
	if err != nil {
		return update.Policy{}, err
	}
	s := layers.Effective
	return update.Policy{Check: s.UpdateCheckEnabled != nil && *s.UpdateCheckEnabled, Download: s.UpdateDownloadEnabled != nil && *s.UpdateDownloadEnabled}, nil
}

func (a *App) UpdateStatus() (update.Status, error) {
	status, err := a.updateService().Status()
	if err != nil || a == nil {
		return status, err
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	status.RestartWaiting = a.updateWaitID != ""
	if a.updateRestartError != "" && a.updateRestartErrorID == status.ID {
		status.OperationError = a.updateRestartError
	}
	status.Busy, err = a.updateWorkActiveLocked(context.Background())
	return status, err
}

// DesktopActivity is a live projection for the owning desktop process.
type DesktopActivity struct {
	ActiveTasks    bool          `json:"active_tasks"`
	ScheduledTasks bool          `json:"scheduled_tasks"`
	Policy         update.Policy `json:"policy"`
}

func (a *App) DesktopActivity(ctx context.Context) (DesktopActivity, error) {
	a.mu.Lock()
	active, err := a.updateWorkActiveLocked(ctx)
	a.mu.Unlock()
	if err != nil {
		return DesktopActivity{}, err
	}
	policy, err := a.updatePolicy()
	if err != nil {
		return DesktopActivity{}, err
	}
	tasks, err := a.Automation().List()
	if err != nil {
		return DesktopActivity{}, err
	}
	result := DesktopActivity{ActiveTasks: active, Policy: policy}
	for _, task := range tasks {
		result.ScheduledTasks = result.ScheduledTasks || task.Enabled
	}
	return result, nil
}

func (a *App) updateWorkActiveLocked(ctx context.Context) (bool, error) {
	if a.workspaceTransition || len(a.projectTransitions) != 0 {
		return true, nil
	}
	for _, scope := range a.workspaceScopes {
		if scope.ActiveLeases() != 0 {
			return true, nil
		}
	}
	for _, scope := range a.projectScopes {
		if scope.ActiveLeases() != 0 {
			return true, nil
		}
	}
	for task := range a.workspaceTasks {
		if !task.Finished() {
			return true, nil
		}
	}
	active, err := a.executionRuntime.ActiveSessions(ctx)
	return active != 0, err
}

func (a *App) ScheduleUpdateRestart(ctx context.Context, when string) (update.ApplyResult, error) {
	if a == nil {
		return a.updateService().Apply(ctx, nil, 0, "")
	}
	a.updateRestartMu.Lock()
	defer a.updateRestartMu.Unlock()
	status, err := a.updateService().Status()
	if err != nil {
		return update.ApplyResult{}, err
	}
	result := update.ApplyResult{ID: status.ID, Version: status.Version, LogPath: status.LogPath}
	switch when {
	case "cancel":
		a.mu.Lock()
		if a.closed || a.updateRestarting {
			a.mu.Unlock()
			return result, update.ErrUpdateBusy
		}
		a.updateWaitID, a.updateRestartError = "", ""
		a.mu.Unlock()
		result.Status = "canceled"
		slog.Info("update_restart_wait_canceled", "id", status.ID)
		return result, nil
	case "when_idle", "now":
	default:
		return result, fmt.Errorf("unsupported update restart mode %q", when)
	}
	if status.Phase != update.PhaseStaged || status.Operation != "" {
		return result, update.ErrUpdateBusy
	}
	if when == "when_idle" {
		a.mu.Lock()
		if a.closed || a.updateRestarting {
			a.mu.Unlock()
			return result, update.ErrUpdateBusy
		}
		a.updateWaitID, a.updateRestartError = status.ID, ""
		a.mu.Unlock()
		result.Status = "waiting_for_idle"
		slog.Info("update_restart_wait_started", "id", status.ID)
		return result, nil
	}
	return a.applyUpdateNow(ctx, status.ID)
}

func (a *App) applyUpdateNow(ctx context.Context, id string) (update.ApplyResult, error) {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return update.ApplyResult{}, update.ErrUpdateBusy
	}
	a.updateRestarting, a.updateWaitID, a.updateRestartError = true, "", ""
	port := a.cfg.RuntimeWebPort
	a.mu.Unlock()
	result, err := a.updateService().Apply(ctx, a.Close, port, id)
	if err != nil {
		a.mu.Lock()
		a.updateRestarting, a.updateRestartError, a.updateRestartErrorID = false, err.Error(), id
		a.mu.Unlock()
		slog.ErrorContext(ctx, "update_restart_failed", "error", err)
	}
	return result, err
}

func (a *App) waitForUpdateRestart(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.tryUpdateRestart(ctx)
		}
	}
}

func (a *App) tryUpdateRestart(ctx context.Context) {
	a.updateRestartMu.Lock()
	defer a.updateRestartMu.Unlock()
	a.mu.Lock()
	if a.updateWaitID == "" || a.closed {
		a.mu.Unlock()
		return
	}
	status, err := a.updates.Status()
	if err == nil && (status.ID != a.updateWaitID || status.Phase != update.PhaseStaged) {
		err = fmt.Errorf("the staged update changed while waiting to restart")
	}
	if err != nil {
		a.updateWaitID, a.updateRestartError, a.updateRestartErrorID = "", err.Error(), status.ID
		a.mu.Unlock()
		slog.ErrorContext(ctx, "update_restart_wait_failed", "error", err)
		return
	}
	if status.Operation != "" {
		a.mu.Unlock()
		return
	}
	ready, err := a.fenceIdleUpdateLocked(ctx)
	if err != nil || !ready {
		a.mu.Unlock()
		if err != nil {
			slog.ErrorContext(ctx, "update_idle_check_failed", "error", err)
		}
		return
	}
	a.mu.Unlock()
	_, _ = a.applyUpdateNow(ctx, status.ID)
}

func (a *App) fenceIdleUpdateLocked(ctx context.Context) (bool, error) {
	busy, err := a.updateWorkActiveLocked(ctx)
	if err != nil || busy {
		return false, err
	}
	a.updateRestarting = true
	return true, nil
}
