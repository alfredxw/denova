package automationapp

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"denova/internal/automation"
)

// deliverRun hands an automation prompt off to Project Agent.
//   - If the target conversation is busy and deferIfBusy is true, the delivery
//     is kept in process memory (never blocking task deletion) and retried when
//     the conversation becomes idle.
//   - Any non-busy error immediately records a terminal failed run in runs.jsonl.
//   - On acceptance, the run index is persisted and AgentChat owns execution.
func (s *Service) deliverRun(
	ctx context.Context,
	snap *automationWorkspaceSnapshot,
	task automation.Task,
	run automation.RunRecord,
	deferIfBusy bool,
) (automation.RunRecord, error) {
	delivered, _, err := s.deliverRunWithDisposition(ctx, snap, task, run, deferIfBusy)
	return delivered, err
}

func (s *Service) deliverRunWithDisposition(
	ctx context.Context,
	snap *automationWorkspaceSnapshot,
	task automation.Task,
	run automation.RunRecord,
	deferIfBusy bool,
) (automation.RunRecord, bool, error) {
	store := storeForSnapshot(snap)
	taskKey := automationTaskStoreID(task)
	message := automation.BuildRunUserMessage(task, run)

	accepted, err := s.host.AcceptProjectConversationTurn(ctx, ProjectConversationTurn{
		ProjectID:        snap.projectID,
		SessionID:        run.SessionID,
		CommandID:        run.TurnID,
		Message:          message,
		ModelProfileID:   task.ModelProfileID,
		SessionTitle:     task.Name,
		AutomationTaskID: task.ID,
		RunID:            run.ID,
	})
	if err != nil {
		if deferIfBusy && (errors.Is(err, ErrOperationActive) || errors.Is(err, ErrOperationPaused)) {
			run.Status = automation.RunStatusQueued
			s.deferredMu.Lock()
			queuedAt := time.Now().UTC()
			if existing, ok := s.deferred[taskKey]; ok && existing.run.ID == run.ID {
				queuedAt = existing.queuedAt
			}
			s.deferred[taskKey] = deferredDelivery{
				taskID:    taskKey,
				projectID: snap.projectID,
				run:       run,
				queuedAt:  queuedAt,
			}
			s.deferredMu.Unlock()
			slog.InfoContext(ctx, "[automation] conversation busy; deferred run in memory", "task_id", task.ID, "run_id", run.ID)
			return run, true, nil
		}
		run.Status = automation.RunStatusFailed
		run.Error = err.Error()
		run.FinishedAt = time.Now().UTC()
		if appendErr := store.AppendRun(taskKey, run); appendErr != nil {
			slog.WarnContext(ctx, "[automation] record failed run error", "task_id", task.ID, "run_id", run.ID, "err", appendErr)
		}
		slog.WarnContext(ctx, "[automation] delivery failed; marked terminal failed", "task_id", task.ID, "run_id", run.ID, "err", err)
		return run, false, err
	}

	run.Status = automation.RunStatusAccepted
	run.Error = ""
	if appendErr := store.AppendRun(taskKey, run); appendErr != nil {
		slog.WarnContext(ctx, "[automation] persist accepted run index failed", "task_id", task.ID, "run_id", run.ID, "err", appendErr)
	}
	if startErr := accepted.Start(); startErr != nil {
		slog.WarnContext(ctx, "[automation] start accepted worker failed", "task_id", task.ID, "run_id", run.ID, "err", startErr)
		return run, false, startErr
	}
	slog.InfoContext(ctx, "[automation] delivered run to Project Agent", "task_id", task.ID, "run_id", run.ID, "session_id", run.SessionID)
	return s.projectRun(ctx, snap, task, run), false, nil
}

func (s *Service) flushDeferredDeliveries(ctx context.Context) {
	s.deferredMu.Lock()
	if len(s.deferred) == 0 {
		s.deferredMu.Unlock()
		return
	}
	pending := make([]deferredDelivery, 0, len(s.deferred))
	for _, entry := range s.deferred {
		pending = append(pending, entry)
	}
	s.deferredMu.Unlock()

	now := time.Now().UTC()
	for _, entry := range pending {
		if ctx.Err() != nil {
			return
		}
		task, err := s.catalogStore().Get(entry.taskID)
		if err != nil {
			s.clearDeferred(entry.taskID, entry.run.ID)
			continue
		}
		snap, operation, err := s.acquireTargetRuntime(ctx, task.Target)
		if err != nil {
			s.clearDeferred(entry.taskID, entry.run.ID)
			continue
		}
		if now.Sub(entry.queuedAt) > deferredDeliveryTTL {
			expired := entry.run
			expired.Status = automation.RunStatusFailed
			expired.Error = "Timed out waiting for busy conversation"
			expired.FinishedAt = now
			_ = storeForSnapshot(snap).AppendRun(entry.taskID, expired)
			s.clearDeferred(entry.taskID, entry.run.ID)
			operation.Release()
			continue
		}
		_, stillDeferred, _ := s.deliverRunWithDisposition(operation.Context(), snap, task, entry.run, true)
		operation.Release()
		if !stillDeferred {
			s.clearDeferred(entry.taskID, entry.run.ID)
		}
	}
}

func (s *Service) clearDeferred(taskKey, runID string) {
	s.deferredMu.Lock()
	if cur, ok := s.deferred[taskKey]; ok && cur.run.ID == runID {
		delete(s.deferred, taskKey)
	}
	s.deferredMu.Unlock()
}
