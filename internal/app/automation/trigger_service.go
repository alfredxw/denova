package automationapp

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"denova/internal/automation"
	"denova/internal/concurrency"
)

var triggerExecutionLocks = concurrency.NewKeyedLock(func(key string) string {
	return strings.TrimSpace(key)
})

func (s *Service) Inbox() ([]automation.TriggerInboxItem, error) {
	return s.catalogStore().ListInbox()
}

func (s *Service) InboxForProject(projectID, workspace string) ([]automation.TriggerInboxItem, error) {
	items, err := s.catalogStore().ListInbox()
	if err != nil {
		return nil, err
	}
	projectID = strings.TrimSpace(projectID)
	workspace = canonicalAutomationWorkspace(workspace)
	filtered := make([]automation.TriggerInboxItem, 0, len(items))
	for _, item := range items {
		if projectID != "" {
			if strings.TrimSpace(item.ProjectID) != projectID {
				continue
			}
		} else if canonicalAutomationWorkspace(item.Workspace) != workspace {
			continue
		}
		filtered = append(filtered, item)
	}
	return filtered, nil
}

func (s *Service) DismissInboxItem(id string) (automation.TriggerInboxItem, error) {
	return s.catalogStore().DismissInboxItem(id)
}

func (s *Service) MarkInboxItemRead(id string) (automation.TriggerInboxItem, error) {
	return s.catalogStore().MarkInboxItemRead(id)
}

func (s *Service) CheckTriggers(ctx context.Context, id string) ([]automation.TriggerInboxItem, error) {
	task, err := s.catalogStore().Get(id)
	if err != nil {
		return nil, err
	}
	snap, operation, err := s.acquireTargetRuntime(ctx, task.Target)
	if err != nil {
		return nil, err
	}
	defer operation.Release()
	items, _ := s.processTriggers(operation.Context(), snap, strings.TrimSpace(id), time.Now().UTC(), "manual_check")
	return items, nil
}

// CheckTriggersAfterProjectMutation evaluates content triggers when editor or
// version operations modify chapter files. Projects without enabled content
// triggers return immediately without initializing project runtimes.
func (s *Service) CheckTriggersAfterProjectMutation(ctx context.Context, projectID, source string, paths []string) {
	_ = ctx
	projectID = strings.TrimSpace(projectID)
	if projectID == "" {
		return
	}
	hasChapterPath := false
	for _, p := range paths {
		if isChapterContentMutationPath(p) {
			hasChapterPath = true
			break
		}
	}
	if !hasChapterPath && len(paths) > 0 {
		// Still handle absolute paths once we know the project has content triggers.
		if !s.projectHasEnabledContentTriggers(projectID) {
			return
		}
	} else if !s.projectHasEnabledContentTriggers(projectID) {
		return
	}

	snap, operation, err := s.acquireTargetRuntime(context.Background(), automation.ExecutionTarget{
		Kind:      automation.TargetKindWorkspace,
		ProjectID: projectID,
	})
	if err != nil {
		slog.WarnContext(context.Background(), "[automation-trigger] Project mutation check skipped", "source", source, "project_id", projectID, "err", err)
		return
	}
	defer operation.Release()
	targets := s.chapterContentMutationPaths(snap, paths)
	if len(targets) == 0 {
		return
	}
	if s.triggers == nil || !s.triggers.Enqueue(s, snap, source, targets) {
		slog.WarnContext(context.Background(), "[automation-trigger] mutation check skipped because lifecycle is closed", "source", source, "project_id", projectID)
	}
}

func (s *Service) processTriggers(ctx context.Context, snap *automationWorkspaceSnapshot, onlyTaskID string, now time.Time, source string) ([]automation.TriggerInboxItem, []automation.RunResult) {
	return s.processTriggersMatching(ctx, snap, onlyTaskID, now, source, nil)
}

func (s *Service) processContentTriggers(ctx context.Context, snap *automationWorkspaceSnapshot, now time.Time, source string) ([]automation.TriggerInboxItem, []automation.RunResult) {
	return s.processTriggersMatching(ctx, snap, "", now, source, func(trigger automation.TriggerDefinition) bool {
		return trigger.Type == automation.TriggerTypeChapterBatch || trigger.Type == automation.TriggerTypeSemantic
	})
}

// processTriggersMatching evaluates every matching enabled trigger in a Project.
// Errors are isolated to the failing trigger (recorded in its watermark and
// logged) so one broken trigger never starves sibling tasks in the same Project.
func (s *Service) processTriggersMatching(
	ctx context.Context,
	snap *automationWorkspaceSnapshot,
	onlyTaskID string,
	now time.Time,
	source string,
	includeTrigger func(automation.TriggerDefinition) bool,
) ([]automation.TriggerInboxItem, []automation.RunResult) {
	lockKey := strings.TrimSpace(snap.projectID)
	if lockKey == "" {
		lockKey = canonicalAutomationWorkspace(snap.workspace)
	}
	unlock := triggerExecutionLocks.Lock(lockKey)
	defer unlock()

	store := storeForSnapshot(snap)
	tasks, err := store.ListForTarget(automation.ExecutionTarget{
		Kind:      automation.TargetKindWorkspace,
		ProjectID: snap.projectID,
		Workspace: snap.workspace,
	})
	if err != nil {
		slog.ErrorContext(ctx, "[automation-trigger] list project tasks failed", "project_id", snap.projectID, "err", err)
		return nil, nil
	}

	items := []automation.TriggerInboxItem{}
	runs := []automation.RunResult{}
	for _, task := range tasks {
		if ctx.Err() != nil {
			break
		}
		if onlyTaskID != "" && !automation.TaskMatchesID(task, onlyTaskID) {
			continue
		}
		if !task.Enabled {
			continue
		}
		for _, trigger := range task.Triggers {
			if ctx.Err() != nil {
				break
			}
			if !trigger.Enabled || trigger.Type == automation.TriggerTypeManual {
				continue
			}
			if includeTrigger != nil && !includeTrigger(trigger) {
				continue
			}
			item, run, triggerErr := s.evaluateAndFireTrigger(ctx, snap, store, now, task, trigger)
			if triggerErr != nil {
				slog.WarnContext(ctx, "[automation-trigger] trigger evaluation failed; continuing sibling triggers",
					"source", source, "project_id", snap.projectID, "task_id", task.ID, "trigger_id", trigger.ID, "type", trigger.Type, "err", triggerErr)
				wm := task.TriggerWatermarks[trigger.ID]
				wm.LastCheckedAt = now
				wm.LastError = trimForTriggerSnippet(triggerErr.Error(), 500)
				_ = store.UpdateWatermark(automationTaskStoreID(task), trigger.ID, wm)
				continue
			}
			if item.ID != "" {
				items = append(items, item)
			}
			if run.Run.ID != "" {
				runs = append(runs, run)
			}
		}
	}
	return items, runs
}

func (s *Service) evaluateAndFireTrigger(
	ctx context.Context,
	snap *automationWorkspaceSnapshot,
	store *automation.Store,
	now time.Time,
	task automation.Task,
	trigger automation.TriggerDefinition,
) (automation.TriggerInboxItem, automation.RunResult, error) {
	switch trigger.Type {
	case automation.TriggerTypeSchedule:
		return s.runScheduleTrigger(ctx, snap, store, now, task, trigger)
	case automation.TriggerTypeChapterBatch:
		return s.runChapterBatchTrigger(ctx, snap, store, now, task, trigger)
	case automation.TriggerTypeSemantic:
		return s.runSemanticTrigger(ctx, snap, store, now, task, trigger)
	default:
		return automation.TriggerInboxItem{}, automation.RunResult{}, fmt.Errorf("unsupported automation trigger type %q", trigger.Type)
	}
}
