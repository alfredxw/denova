package automationapp

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"denova/internal/automation"
	"denova/internal/book"
)

type chapterBatchScope struct {
	Number   int
	End      int
	Paths    []string
	Evidence []automation.TriggerEvidence
}

func (s *Service) runScheduleTrigger(
	ctx context.Context,
	snap *automationWorkspaceSnapshot,
	store *automation.Store,
	now time.Time,
	task automation.Task,
	trigger automation.TriggerDefinition,
) (automation.TriggerInboxItem, automation.RunResult, error) {
	wm := task.TriggerWatermarks[trigger.ID]
	last := wm.LastFiredAt
	if last.IsZero() && task.LastRun != nil {
		last = task.LastRun.StartedAt
	}
	slot := automation.ScheduleSlot(now, trigger.Schedule)
	if slot == wm.LastScheduleSlot || !automation.ScheduleDue(now, last, trigger.Schedule) {
		return automation.TriggerInboxItem{}, automation.RunResult{}, nil
	}

	evidence := []automation.TriggerEvidence{{
		Source:  automation.TriggerSchedule,
		Title:   trigger.Schedule.Kind,
		Snippet: trigger.Schedule.Cron,
	}}
	title := fmt.Sprintf("%s scheduled trigger", task.Name)
	summary := fmt.Sprintf("Schedule %s is due at %s.", trigger.Schedule.Kind, now.Local().Format(book.DisplayTimeFormat))

	wm.LastCheckedAt = now
	wm.LastFiredAt = now
	wm.LastScheduleSlot = slot
	wm.LastError = ""
	if err := store.UpdateWatermark(automationTaskStoreID(task), trigger.ID, wm); err != nil {
		return automation.TriggerInboxItem{}, automation.RunResult{}, err
	}

	return s.fireMatchedTrigger(ctx, snap, store, task, trigger, automation.TriggerSchedule, title, summary, evidence)
}

func (s *Service) runChapterBatchTrigger(
	ctx context.Context,
	snap *automationWorkspaceSnapshot,
	store *automation.Store,
	now time.Time,
	task automation.Task,
	trigger automation.TriggerDefinition,
) (automation.TriggerInboxItem, automation.RunResult, error) {
	wm := task.TriggerWatermarks[trigger.ID]
	batch, ready, err := s.currentChapterBatch(snap, trigger, false)
	if err != nil || !ready {
		return automation.TriggerInboxItem{}, automation.RunResult{}, err
	}
	if batch.Number < wm.LastChapterBatch {
		return automation.TriggerInboxItem{}, automation.RunResult{}, nil
	}
	if batch.Number == wm.LastChapterBatch && slices.Equal(batch.Paths, wm.LastBatchPaths) {
		return automation.TriggerInboxItem{}, automation.RunResult{}, nil
	}

	title := fmt.Sprintf("%s reached chapter batch %d", task.Name, batch.Number)
	summary := fmt.Sprintf("Chapter batch %d is ready: %d non-empty chapters reached at %s.", batch.Number, batch.End, now.Local().Format(book.DisplayTimeFormat))

	wm.LastCheckedAt = now
	wm.LastFiredAt = now
	wm.LastChapterBatch = batch.Number
	wm.LastBatchPaths = batch.Paths
	wm.LastError = ""
	if err := store.UpdateWatermark(automationTaskStoreID(task), trigger.ID, wm); err != nil {
		return automation.TriggerInboxItem{}, automation.RunResult{}, err
	}

	return s.fireMatchedTrigger(ctx, snap, store, task, trigger, automation.TriggerChapterBatch, title, summary, batch.Evidence)
}

func (s *Service) fireMatchedTrigger(
	ctx context.Context,
	snap *automationWorkspaceSnapshot,
	store *automation.Store,
	task automation.Task,
	trigger automation.TriggerDefinition,
	triggerSource string,
	title string,
	summary string,
	evidence []automation.TriggerEvidence,
) (automation.TriggerInboxItem, automation.RunResult, error) {
	run := s.newRunRecord(snap, task, trigger.ID, triggerSource, evidence)
	delivered, deliverErr := s.deliverRun(ctx, snap, task, run, true)

	var item automation.TriggerInboxItem
	if automation.EffectiveNotifyPolicy(trigger) == automation.NotifyPolicyInbox {
		notifySummary := summary
		if deliverErr != nil {
			notifySummary = fmt.Sprintf("%s\nError: %v", summary, deliverErr)
		}
		created, inboxErr := store.CreateInboxItem(automation.TriggerInboxItem{
			TaskID:       task.ID,
			TriggerID:    trigger.ID,
			ProjectID:    snap.projectID,
			Workspace:    snap.workspace,
			Status:       automation.InboxStatusAutoRun,
			NotifyPolicy: automation.NotifyPolicyInbox,
			Title:        title,
			Summary:      notifySummary,
			Evidence:     evidence,
			RunID:        delivered.ID,
		})
		if inboxErr != nil {
			slog.WarnContext(ctx, "[automation-trigger] create inbox notice failed", "task_id", task.ID, "err", inboxErr)
		} else {
			item = created
		}
	}
	return item, automation.RunResult{Task: task, Run: delivered}, deliverErr
}

func (s *Service) currentChapterBatch(snap *automationWorkspaceSnapshot, trigger automation.TriggerDefinition, includeContent bool) (chapterBatchScope, bool, error) {
	batchSize := trigger.ChapterBatchSize
	if batchSize < 1 {
		batchSize = 5
	}
	if snap == nil || snap.bookService == nil {
		return chapterBatchScope{}, false, nil
	}
	summary, err := snap.bookService.Summary()
	if err != nil {
		return chapterBatchScope{}, false, err
	}
	chapters := make([]book.ChapterSummary, 0, len(summary.Chapters))
	for _, chapter := range summary.Chapters {
		if chapter.Words > 0 {
			chapters = append(chapters, chapter)
		}
	}
	if len(chapters) < batchSize {
		return chapterBatchScope{}, false, nil
	}
	batchNumber := len(chapters) / batchSize
	batchEnd := batchNumber * batchSize
	batchStart := batchEnd - batchSize
	batch := chapters[batchStart:batchEnd]

	source := automation.TriggerChapterBatch
	if trigger.Type == automation.TriggerTypeSemantic {
		source = "semantic_chapter_batch"
	}
	paths := make([]string, 0, len(batch))
	evidence := make([]automation.TriggerEvidence, 0, len(batch))
	for _, chapter := range batch {
		paths = append(paths, chapter.Path)
		snippet := fmt.Sprintf("batch=%d words=%d status=%s updated=%s", batchNumber, chapter.Words, chapter.Status, chapter.UpdatedAt)
		if includeContent {
			if content, readErr := snap.bookService.ReadFile(chapter.Path); readErr == nil {
				snippet = fmt.Sprintf("%s\ncontent_excerpt=%s", snippet, trimForTriggerSnippet(content, 1400))
			} else {
				slog.WarnContext(context.Background(), "[automation-trigger] read chapter batch excerpt failed", "path", chapter.Path, "err", readErr)
			}
		}
		evidence = append(evidence, automation.TriggerEvidence{
			Source:  source,
			Title:   chapter.DisplayTitle,
			Ref:     chapter.Path,
			Snippet: snippet,
		})
	}
	return chapterBatchScope{
		Number:   batchNumber,
		End:      batchEnd,
		Paths:    paths,
		Evidence: evidence,
	}, true, nil
}

func trimForTriggerSnippet(value string, limit int) string {
	runes := []rune(strings.TrimSpace(value))
	if len(runes) <= limit {
		return string(runes)
	}
	return string(runes[:limit])
}
