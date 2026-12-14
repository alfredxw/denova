package automationapp

import (
	"context"
	"log/slog"
	"strings"

	"denova/internal/automation"
)

func (s *Service) projectRun(ctx context.Context, snap *automationWorkspaceSnapshot, task automation.Task, run automation.RunRecord) automation.RunRecord {
	if run.Status == automation.RunStatusFailed && run.Error != "" && !run.FinishedAt.IsZero() {
		return run
	}
	if s.host == nil || snap == nil || strings.TrimSpace(run.TurnID) == "" {
		return run
	}
	view, found, err := s.host.ProjectConversationRun(ctx, snap.runtime, task, run)
	if err == nil && found {
		run.Status = view.Status
		run.Summary = trimForTriggerSnippet(view.Summary, 8*1024)
		run.Error = view.Error
		run.FinishedAt = view.FinishedAt
		return run
	}
	if err != nil {
		slog.WarnContext(ctx, "[automation] Project Agent result unavailable", "run_id", run.ID, "err", err)
	}
	return run
}

func (s *Service) projectTasks(tasks []automation.Task, err error) ([]automation.Task, error) {
	if err != nil {
		return nil, err
	}
	type runtimeResult struct {
		snapshot *automationWorkspaceSnapshot
		err      error
	}
	runtimes := make(map[string]runtimeResult)
	for i := range tasks {
		task := &tasks[i]
		taskKey := automationTaskStoreID(*task)

		s.deferredMu.Lock()
		deferred, hasDeferred := s.deferred[taskKey]
		s.deferredMu.Unlock()
		if hasDeferred {
			queued := deferred.run
			queued.Status = automation.RunStatusQueued
			queued.Workspace = task.Target.Workspace
			task.RecentRuns = prependUniqueRun(task.RecentRuns, queued)
			latest := queued
			task.LastRun = &latest
		}

		if len(task.RecentRuns) == 0 && task.LastRun == nil {
			continue
		}
		pid := task.Target.ProjectID
		result, found := runtimes[pid]
		if !found {
			runtime, runtimeErr := s.host.RuntimeForTarget(context.Background(), task.Target)
			result = runtimeResult{snapshot: snapshotFromRuntime(runtime), err: runtimeErr}
			runtimes[pid] = result
			if runtimeErr != nil {
				slog.Warn("[automation] Project Agent runtime unavailable", "project_id", pid, "err", runtimeErr)
			}
		}
		if result.err != nil {
			continue
		}
		snap := result.snapshot
		for j := range task.RecentRuns {
			if task.RecentRuns[j].Status == automation.RunStatusQueued && hasDeferred && task.RecentRuns[j].ID == deferred.run.ID {
				continue
			}
			task.RecentRuns[j] = s.projectRun(context.Background(), snap, *task, task.RecentRuns[j])
		}
		if len(task.RecentRuns) > 0 {
			latest := task.RecentRuns[0]
			task.LastRun = &latest
		}
	}
	return tasks, nil
}

func prependUniqueRun(runs []automation.RunRecord, head automation.RunRecord) []automation.RunRecord {
	out := make([]automation.RunRecord, 0, len(runs)+1)
	out = append(out, head)
	for _, item := range runs {
		if item.ID == head.ID {
			continue
		}
		out = append(out, item)
	}
	if len(out) > automation.MaxRecentRuns {
		out = out[:automation.MaxRecentRuns]
	}
	return out
}

func (s *Service) ActiveAutomationRuns() []automation.ActiveRun {
	tasks, err := s.List()
	if err != nil {
		return nil
	}
	var active []automation.ActiveRun
	for _, task := range tasks {
		for _, run := range task.RecentRuns {
			if run.Status == automation.RunStatusRunning {
				active = append(active, automation.ActiveRun{Run: run, TaskID: automationTaskStoreID(task)})
			}
		}
	}
	return active
}
