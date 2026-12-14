// Package activity owns the unified user notification feed, header badge counts,
// and release update notes projection.
package activity

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"

	"denova/internal/automation"
	"denova/internal/messages"
	"denova/internal/update"
)

const maxAutomationNotificationMessages = 200

var ErrUpdateNotesRange = errors.New("invalid update notes version range")

type AutomationSource interface {
	List() ([]automation.Task, error)
	Inbox() ([]automation.TriggerInboxItem, error)
	ActiveAutomationRuns() []automation.ActiveRun
}

type Service struct {
	dataDir    string
	automation AutomationSource
	updates    *update.Service
}

func NewService(dataDir string, source AutomationSource, updates *update.Service) *Service {
	return &Service{dataDir: strings.TrimSpace(dataDir), automation: source, updates: updates}
}

type ActivitySummary struct {
	MessageUnreadCount         int `json:"message_unread_count"`
	AutomationInboxUnreadCount int `json:"automation_inbox_unread_count"`
	AutomationRunningCount     int `json:"automation_running_count"`
}

type UpdateNotes struct {
	FromVersion string                  `json:"from_version,omitempty"`
	ToVersion   string                  `json:"to_version"`
	Releases    []messages.ReleaseNotes `json:"releases"`
	Complete    bool                    `json:"complete"`
}

type messageSourceSnapshot struct {
	merged          []messages.Message
	automationTasks []automation.Task
	automationInbox []automation.TriggerInboxItem
}

func (s *Service) Messages(locale string) (messages.ListResult, error) {
	snap, err := s.loadMessageSources(locale)
	if err != nil {
		return messages.ListResult{}, err
	}
	state, err := messages.NewService(s.dataDir).ReadState()
	if err != nil {
		return messages.ListResult{}, err
	}
	return messages.ListResult{Items: snap.merged, UnreadCount: applyMessageReadState(snap.merged, state)}, nil
}

func (s *Service) ActivitySummary(locale string) (ActivitySummary, error) {
	snap, err := s.loadMessageSources(locale)
	if err != nil {
		return ActivitySummary{}, err
	}
	state, err := messages.NewService(s.dataDir).ReadState()
	if err != nil {
		return ActivitySummary{}, err
	}
	summary := ActivitySummary{MessageUnreadCount: applyMessageReadState(snap.merged, state)}
	for _, task := range snap.automationTasks {
		for _, run := range task.RecentRuns {
			if run.Status == automation.RunStatusRunning {
				summary.AutomationRunningCount++
			}
		}
	}
	for _, item := range snap.automationInbox {
		if item.Status != automation.InboxStatusDismissed && item.ReadAt == nil {
			summary.AutomationInboxUnreadCount++
		}
	}
	return summary, nil
}

func (s *Service) MarkMessageRead(id, locale string) (messages.Message, error) {
	if id = strings.TrimSpace(id); id == "" {
		return messages.Message{}, fmt.Errorf("message id is required")
	}
	snap, err := s.loadMessageSources(locale)
	if err != nil {
		return messages.Message{}, err
	}
	idx := slices.IndexFunc(snap.merged, func(m messages.Message) bool { return m.ID == id })
	if idx < 0 {
		return messages.Message{}, fmt.Errorf("message %s not found", id)
	}
	found := snap.merged[idx]
	svc := messages.NewService(s.dataDir)
	state, err := svc.ReadState()
	if err != nil {
		return messages.Message{}, err
	}
	if t, ok := state[id]; ok {
		found.ReadAt = &t
		return found, nil
	}
	readAt, err := svc.MarkRead(id)
	if err != nil {
		return messages.Message{}, err
	}
	found.ReadAt = &readAt
	return found, nil
}

func (s *Service) MarkAllMessagesRead(locale string) (messages.ListResult, error) {
	snap, err := s.loadMessageSources(locale)
	if err != nil {
		return messages.ListResult{}, err
	}
	ids := make([]string, 0, len(snap.merged))
	for _, item := range snap.merged {
		if id := strings.TrimSpace(item.ID); id != "" {
			ids = append(ids, id)
		}
	}
	svc := messages.NewService(s.dataDir)
	if err := svc.MarkAllRead(ids); err != nil {
		return messages.ListResult{}, err
	}
	state, err := svc.ReadState()
	if err != nil {
		return messages.ListResult{}, err
	}
	applyMessageReadState(snap.merged, state)
	return messages.ListResult{Items: snap.merged, UnreadCount: 0}, nil
}

func (s *Service) UpdateNotes(ctx context.Context, fromVersion, toVersion, locale string) (UpdateNotes, error) {
	target, err := semver.StrictNewVersion(strings.TrimPrefix(toVersion, "v"))
	if err != nil || target.Prerelease() != "" {
		return UpdateNotes{}, ErrUpdateNotesRange
	}
	var from *semver.Version
	if fromVersion != "" {
		from, err = semver.StrictNewVersion(strings.TrimPrefix(fromVersion, "v"))
		if err != nil || from.Prerelease() != "" || !from.LessThan(target) {
			return UpdateNotes{}, ErrUpdateNotesRange
		}
	}
	status, err := s.updates.Status()
	if err != nil {
		return UpdateNotes{}, err
	}
	var content string
	if strings.TrimPrefix(status.CurrentVersion, "v") == target.String() {
		content, err = messages.NewService(s.dataDir).ReadChangelog()
	} else {
		content, err = s.updates.Changelog(ctx, target.String())
	}
	if err != nil {
		return UpdateNotes{}, err
	}
	if len(content) > update.MaxChangelogBytes {
		return UpdateNotes{}, fmt.Errorf("changelog exceeds %d bytes", update.MaxChangelogBytes)
	}
	result := UpdateNotes{FromVersion: fromVersion, ToVersion: toVersion, Releases: []messages.ReleaseNotes{}}
	seenFrom, seenTarget := from == nil, false
	for _, rel := range messages.ParseReleaseNotes(content, locale) {
		ver, err := semver.StrictNewVersion(strings.TrimPrefix(rel.Version, "v"))
		if err != nil || ver.Prerelease() != "" {
			continue
		}
		if from != nil && ver.Equal(from) {
			seenFrom = true
		}
		if ver.Equal(target) {
			seenTarget = true
		}
		if ver.GreaterThan(target) || (from != nil && !ver.GreaterThan(from)) {
			continue
		}
		result.Releases = append(result.Releases, rel)
	}
	slices.SortStableFunc(result.Releases, func(a, b messages.ReleaseNotes) int {
		va, _ := semver.NewVersion(a.Version)
		vb, _ := semver.NewVersion(b.Version)
		return vb.Compare(va)
	})
	result.Complete = seenFrom && seenTarget
	slog.InfoContext(ctx, "update_notes_loaded", "from_version", fromVersion, "to_version", toVersion, "releases", len(result.Releases), "complete", result.Complete)
	return result, nil
}

func (s *Service) loadMessageSources(locale string) (messageSourceSnapshot, error) {
	if s == nil || s.automation == nil {
		return messageSourceSnapshot{}, fmt.Errorf("activity automation source is unavailable")
	}
	changelog, err := messages.NewService(s.dataDir).ChangelogForLocale(locale)
	if err != nil {
		return messageSourceSnapshot{}, err
	}
	if completed, err := s.updates.CompletedUpdate(); err != nil {
		slog.Warn("completed_update_notice_unavailable", "error", err)
	} else if completed != nil {
		changelog = []messages.Message{{
			ID: "update:" + completed.ID, Type: messages.MessageTypeUpdate,
			Title: completed.Version, Version: completed.Version, PreviousVersion: completed.PreviousVersion,
			PublishedAt: completed.CompletedAt.Format(time.RFC3339),
		}}
	}
	tasks, err := s.automation.List()
	if err != nil {
		return messageSourceSnapshot{}, fmt.Errorf("list automations for messages: %w", err)
	}
	inbox, err := s.automation.Inbox()
	if err != nil {
		return messageSourceSnapshot{}, fmt.Errorf("list automation inbox for messages: %w", err)
	}
	return messageSourceSnapshot{
		merged:          mergeMessages(changelog, automationMessagesForLocale(tasks, inbox, locale)),
		automationTasks: tasks,
		automationInbox: inbox,
	}, nil
}

func mergeMessages(changelog, dynamic []messages.Message) []messages.Message {
	merged := make([]messages.Message, 0, len(changelog)+len(dynamic))
	seen := make(map[string]struct{}, len(changelog)+len(dynamic))
	for _, item := range append(slices.Clone(changelog), dynamic...) {
		if item.ID = strings.TrimSpace(item.ID); item.ID == "" {
			continue
		}
		if _, dup := seen[item.ID]; dup {
			continue
		}
		seen[item.ID], item.ReadAt = struct{}{}, nil
		merged = append(merged, item)
	}
	slices.SortStableFunc(merged, func(a, b messages.Message) int {
		return messagePublishedTime(b.PublishedAt).Compare(messagePublishedTime(a.PublishedAt))
	})
	return merged
}

func messagePublishedTime(value string) time.Time {
	for _, layout := range []string{time.RFC3339, time.RFC3339Nano, time.DateOnly} {
		if parsed, err := time.Parse(layout, strings.TrimSpace(value)); err == nil {
			return parsed
		}
	}
	return time.Time{}
}

func applyMessageReadState(items []messages.Message, state map[string]time.Time) int {
	unread := 0
	for i := range items {
		if t, ok := state[items[i].ID]; ok {
			items[i].ReadAt = &t
		} else {
			unread++
		}
	}
	return unread
}

func automationMessagesForLocale(tasks []automation.Task, inbox []automation.TriggerInboxItem, locale string) []messages.Message {
	zh := strings.HasPrefix(strings.ToLower(strings.TrimSpace(locale)), "zh")
	items := make([]messages.Message, 0, len(tasks)+len(inbox))
	for _, task := range tasks {
		for _, run := range task.RecentRuns {
			if (run.Status != automation.RunStatusSuccess && run.Status != automation.RunStatusFailed && run.Status != automation.RunStatusAborted) || strings.TrimSpace(run.ID) == "" {
				continue
			}
			items = append(items, automationRunMessage(task, run, zh))
		}
	}
	for _, item := range inbox {
		if item.Status != automation.InboxStatusDismissed && strings.TrimSpace(item.ID) != "" {
			items = append(items, automationInboxMessage(automationTaskForInbox(tasks, item), item, zh))
		}
	}
	slices.SortStableFunc(items, func(a, b messages.Message) int {
		ta, _ := time.Parse(time.RFC3339, a.PublishedAt)
		tb, _ := time.Parse(time.RFC3339, b.PublishedAt)
		return tb.Compare(ta)
	})
	if len(items) > maxAutomationNotificationMessages {
		items = items[:maxAutomationNotificationMessages]
	}
	return items
}

var runStatusLabels = map[string][2]string{
	automation.RunStatusSuccess: {"Automation completed", "自动化任务已完成"},
	automation.RunStatusFailed:  {"Automation failed", "自动化任务执行失败"},
	automation.RunStatusAborted: {"Automation aborted", "自动化任务已中止"},
}

func automationRunMessage(task automation.Task, run automation.RunRecord, zh bool) messages.Message {
	pub := run.FinishedAt
	if pub.IsZero() {
		pub = run.StartedAt
	}
	title := cmp.Or(strings.TrimSpace(task.Name), strings.TrimSpace(run.TaskID))
	pair, ok := runStatusLabels[run.Status]
	if !ok {
		pair = [2]string{"Automation status updated", "自动化任务状态已更新"}
	}
	summary := pair[0]
	body := fmt.Sprintf("Task \"%s\": %s.", title, strings.TrimSuffix(summary, "."))
	if zh {
		summary = pair[1]
		body = fmt.Sprintf("任务\"%s\"%s。", title, strings.TrimPrefix(summary, "自动化任务"))
	}
	detail := strings.TrimSpace(run.Summary)
	if run.Status == automation.RunStatusFailed && strings.TrimSpace(run.Error) != "" {
		detail = strings.TrimSpace(run.Error)
	}
	if detail != "" {
		body += "\n\n" + boundedText(detail, 4000)
	}
	return messages.Message{
		ID: "automation-run:" + run.ID, Type: messages.MessageTypeAutomation,
		Title: title, Summary: summary, Body: body, PublishedAt: formatRFC3339(pub),
		TaskID: cmp.Or(strings.TrimSpace(task.CatalogID), strings.TrimSpace(task.ID)),
		RunID:  run.ID, ProjectID: cmp.Or(strings.TrimSpace(run.ProjectID), strings.TrimSpace(task.Target.ProjectID)),
		Workspace: cmp.Or(strings.TrimSpace(run.Workspace), strings.TrimSpace(task.Target.Workspace)), Status: run.Status,
	}
}

func automationInboxMessage(task automation.Task, item automation.TriggerInboxItem, zh bool) messages.Message {
	defTitle, prefix := "Automation triggered", "Task: "
	if zh {
		defTitle, prefix = "自动化触发通知", "任务："
	}
	title := cmp.Or(strings.TrimSpace(item.Title), defTitle)
	body := prefix + cmp.Or(strings.TrimSpace(task.Name), strings.TrimSpace(item.TaskID))
	if detail := boundedText(item.Summary, 4000); detail != "" {
		body += "\n\n" + detail
	}
	return messages.Message{
		ID: "automation-inbox:" + item.ID, Type: messages.MessageTypeAutomation,
		Title: title, Summary: cmp.Or(boundedText(item.Summary, 240), title), Body: body,
		PublishedAt: formatRFC3339(item.CreatedAt),
		TaskID:      cmp.Or(strings.TrimSpace(task.CatalogID), strings.TrimSpace(task.ID)),
		RunID:       item.RunID, InboxID: item.ID,
		ProjectID: cmp.Or(strings.TrimSpace(item.ProjectID), strings.TrimSpace(task.Target.ProjectID)),
		Workspace: cmp.Or(strings.TrimSpace(item.Workspace), strings.TrimSpace(task.Target.Workspace)), Status: item.Status,
	}
}

func automationTaskForInbox(tasks []automation.Task, item automation.TriggerInboxItem) automation.Task {
	projectID, ws := strings.TrimSpace(item.ProjectID), lifecycleWorkspaceKey(item.Workspace)
	for _, task := range tasks {
		if task.ID != item.TaskID {
			continue
		}
		if projectID != "" {
			if strings.TrimSpace(task.Target.ProjectID) == projectID {
				return task
			}
			continue
		}
		if lifecycleWorkspaceKey(task.Target.Workspace) == ws {
			return task
		}
	}
	return automation.Task{ID: item.TaskID, CatalogID: item.TaskID, Name: item.TaskID}
}

func boundedText(value string, limit int) string {
	value = strings.TrimSpace(value)
	if runes := []rune(value); len(runes) > limit {
		return strings.TrimSpace(string(runes[:limit])) + "…"
	}
	return value
}

func formatRFC3339(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func lifecycleWorkspaceKey(ws string) string {
	if ws = strings.TrimSpace(ws); ws == "" {
		return ""
	}
	if abs, err := filepath.Abs(ws); err == nil {
		ws = abs
	}
	if canonical, err := filepath.EvalSymlinks(ws); err == nil {
		ws = canonical
	}
	return filepath.Clean(ws)
}
