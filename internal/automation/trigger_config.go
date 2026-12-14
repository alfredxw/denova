package automation

import (
	"fmt"
	"strings"
	"time"
)

func NormalizeInboxItem(item TriggerInboxItem) (TriggerInboxItem, error) {
	item.ID = strings.TrimSpace(item.ID)
	if item.ID == "" {
		item.ID = newID("inbox")
	}
	item.TaskID = strings.TrimSpace(item.TaskID)
	if item.TaskID == "" {
		return TriggerInboxItem{}, fmt.Errorf("task_id is required")
	}
	item.TriggerID = strings.TrimSpace(item.TriggerID)
	if item.TriggerID == "" {
		return TriggerInboxItem{}, fmt.Errorf("trigger_id is required")
	}
	item.ProjectID = strings.TrimSpace(item.ProjectID)
	item.Workspace = strings.TrimSpace(item.Workspace)
	item.RunID = strings.TrimSpace(item.RunID)
	item.Status = normalizeInboxStatus(item.Status)
	item.NotifyPolicy = normalizeNotifyPolicy(item.NotifyPolicy, NotifyPolicyInbox)
	item.Title = strings.TrimSpace(item.Title)
	if item.Title == "" {
		item.Title = "Automation trigger"
	}
	item.Summary = strings.TrimSpace(item.Summary)
	if item.Evidence == nil {
		item.Evidence = []TriggerEvidence{}
	}
	if item.CreatedAt.IsZero() {
		item.CreatedAt = time.Now().UTC()
	}
	if item.UpdatedAt.IsZero() {
		item.UpdatedAt = item.CreatedAt
	}
	return item, nil
}

func normalizeTriggers(triggers []TriggerDefinition, fallbackSchedule Schedule) []TriggerDefinition {
	out := make([]TriggerDefinition, 0, len(triggers))
	for i, trigger := range triggers {
		normalized := normalizeTriggerDefinition(trigger, i, fallbackSchedule)
		if normalized.Type == "" {
			continue
		}
		out = append(out, normalized)
	}
	return out
}

func normalizeTriggerDefinition(trigger TriggerDefinition, index int, fallbackSchedule Schedule) TriggerDefinition {
	trigger.Type = strings.TrimSpace(trigger.Type)
	if trigger.Type == "" {
		trigger.Type = TriggerTypeManual
	}
	if !validTriggerType(trigger.Type) {
		trigger.Type = TriggerTypeManual
	}
	trigger.ID = strings.TrimSpace(trigger.ID)
	if trigger.ID == "" {
		trigger.ID = stableTriggerID(trigger.Type, index)
	}
	trigger.Name = strings.TrimSpace(trigger.Name)
	trigger.SemanticCondition = strings.TrimSpace(trigger.SemanticCondition)
	if trigger.Type == TriggerTypeChapterBatch || trigger.Type == TriggerTypeSemantic {
		if trigger.ChapterBatchSize < 1 {
			trigger.ChapterBatchSize = 5
		}
	} else {
		trigger.ChapterBatchSize = 0
	}
	trigger.NotifyPolicy = normalizeNotifyPolicy(trigger.NotifyPolicy, defaultNotifyPolicyForTrigger(trigger.Type))
	if trigger.Type == TriggerTypeSchedule {
		if trigger.Schedule.Kind == "" {
			trigger.Schedule = fallbackSchedule
		}
		if normalized, err := NormalizeSchedule(trigger.Schedule); err == nil {
			trigger.Schedule = normalized
		}
	}
	return trigger
}

func defaultScheduleTrigger(schedule Schedule) TriggerDefinition {
	return TriggerDefinition{
		ID:           TriggerTypeSchedule,
		Type:         TriggerTypeSchedule,
		Enabled:      schedule.Kind != "" && schedule.Kind != ScheduleManual,
		NotifyPolicy: NotifyPolicySilent,
		Schedule:     schedule,
	}
}

func firstScheduleTrigger(triggers []TriggerDefinition) (TriggerDefinition, bool) {
	for _, trigger := range triggers {
		if trigger.Type == TriggerTypeSchedule {
			return trigger, true
		}
	}
	return TriggerDefinition{}, false
}

func EffectiveNotifyPolicy(trigger TriggerDefinition) string {
	return normalizeNotifyPolicy(trigger.NotifyPolicy, defaultNotifyPolicyForTrigger(trigger.Type))
}

func normalizeNotifyPolicy(policy, fallback string) string {
	switch strings.TrimSpace(policy) {
	case NotifyPolicyInbox, NotifyPolicySilent:
		return strings.TrimSpace(policy)
	default:
		if fallback == "" {
			return NotifyPolicyInbox
		}
		return fallback
	}
}

func normalizeInboxStatus(status string) string {
	switch strings.TrimSpace(status) {
	case InboxStatusDismissed, InboxStatusAutoRun:
		return strings.TrimSpace(status)
	default:
		return InboxStatusPending
	}
}

func defaultNotifyPolicyForTrigger(triggerType string) string {
	if triggerType == TriggerTypeSchedule {
		return NotifyPolicySilent
	}
	return NotifyPolicyInbox
}

func stableTriggerID(triggerType string, index int) string {
	switch triggerType {
	case TriggerTypeSchedule:
		return TriggerTypeSchedule
	case TriggerTypeManual:
		return TriggerTypeManual
	default:
		return fmt.Sprintf("%s_%d", triggerType, index+1)
	}
}

func validTriggerType(triggerType string) bool {
	switch triggerType {
	case TriggerTypeManual, TriggerTypeSchedule, TriggerTypeSemantic, TriggerTypeChapterBatch:
		return true
	default:
		return false
	}
}
