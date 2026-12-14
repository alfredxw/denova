package automation

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	ScheduleManual     = "manual"
	ScheduleDaily      = "daily"
	ScheduleWeekly     = "weekly"
	ScheduleMonthly    = "monthly"
	ScheduleEveryHours = "every_hours"

	MaxTriggerContextChars             = 256 * 1024
	MaxTriggerContextSourceChars       = 120
	MaxTriggerContextSummaryChars      = 1000
	MaxTriggerEvidenceItems            = 128
	MaxTriggerEvidenceSourceChars      = 80
	MaxTriggerEvidenceTitleChars       = 160
	MaxTriggerEvidenceRefChars         = 240
	MaxTriggerEvidenceSnippetChars     = 1200
	MaxSemanticEvaluationResponseChars = 64 * 1024
	MaxSemanticEvaluationReasonChars   = 8 * 1024
	MaxSemanticEvaluationTitleChars    = 512
	MaxSemanticEvaluationEvidenceRefs  = 128
	MaxSemanticEvaluationRefChars      = 512
)

type TriggerContext struct {
	Source   string            `json:"source"`
	Summary  string            `json:"summary"`
	Evidence []TriggerEvidence `json:"evidence"`
}

type SemanticEvaluation struct {
	Matched      bool     `json:"matched"`
	Confidence   float64  `json:"confidence"`
	Reason       string   `json:"reason"`
	Title        string   `json:"title"`
	EvidenceRefs []string `json:"evidence_refs"`
}

func NormalizeSchedule(s Schedule) (Schedule, error) {
	if s.Kind = firstNonEmpty(s.Kind, ScheduleManual); s.Hour < 0 || s.Hour > 23 {
		return Schedule{}, fmt.Errorf("hour must be between 0 and 23")
	}
	if s.Minute < 0 || s.Minute > 59 {
		return Schedule{}, fmt.Errorf("minute must be between 0 and 59")
	}
	switch s.Kind {
	case ScheduleManual:
		s.Cron = ""
	case ScheduleDaily:
		s.Cron = fmt.Sprintf("%d %d * * *", s.Minute, s.Hour)
	case ScheduleWeekly:
		if s.Weekday < 0 || s.Weekday > 6 {
			return Schedule{}, fmt.Errorf("weekday must be between 0 and 6")
		}
		s.Cron = fmt.Sprintf("%d %d * * %d", s.Minute, s.Hour, s.Weekday)
	case ScheduleMonthly:
		if s.DayOfMonth < 1 || s.DayOfMonth > 31 {
			return Schedule{}, fmt.Errorf("day_of_month must be between 1 and 31")
		}
		s.Cron = fmt.Sprintf("%d %d %d * *", s.Minute, s.Hour, s.DayOfMonth)
	case ScheduleEveryHours:
		if s.EveryHours < 1 || s.EveryHours > 168 {
			return Schedule{}, fmt.Errorf("every_hours must be between 1 and 168")
		}
		s.Cron = fmt.Sprintf("%d */%d * * *", s.Minute, s.EveryHours)
	default:
		return Schedule{}, fmt.Errorf("unknown schedule kind %q", s.Kind)
	}
	return s, nil
}

// ScheduleDue reports whether schedule has a fire time strictly after last and not after now.
func ScheduleDue(now, last time.Time, s Schedule) bool {
	if s.Kind == "" || s.Kind == ScheduleManual || (!last.IsZero() && !last.Before(now)) {
		return false
	}
	candidate := last
	if candidate.IsZero() {
		candidate = now.Add(-366 * 24 * time.Hour)
	}
	switch s.Kind {
	case ScheduleDaily, ScheduleWeekly:
		for day := time.Date(candidate.Year(), candidate.Month(), candidate.Day(), 0, 0, 0, 0, candidate.Location()); !day.After(now); day = day.AddDate(0, 0, 1) {
			if s.Kind == ScheduleWeekly && int(day.Weekday()) != s.Weekday {
				continue
			}
			due := time.Date(day.Year(), day.Month(), day.Day(), s.Hour, s.Minute, 0, 0, now.Location())
			if due.After(candidate) && !due.After(now) {
				return true
			}
		}
		return false
	case ScheduleMonthly:
		for cur := time.Date(candidate.Year(), candidate.Month(), 1, 0, 0, 0, 0, candidate.Location()); !cur.After(now); cur = cur.AddDate(0, 1, 0) {
			due := time.Date(cur.Year(), cur.Month(), s.DayOfMonth, s.Hour, s.Minute, 0, 0, now.Location())
			if due.Month() == cur.Month() && due.After(candidate) && !due.After(now) {
				return true
			}
		}
		return false
	case ScheduleEveryHours:
		interval := time.Duration(s.EveryHours) * time.Hour
		return interval > 0 && (last.IsZero() || now.Sub(last) >= interval)
	default:
		return false
	}
}

func ScheduleSlot(now time.Time, s Schedule) string {
	return s.Kind + ":" + now.UTC().Truncate(time.Minute).Format(time.RFC3339)
}

func NormalizeInboxItem(item TriggerInboxItem) (TriggerInboxItem, error) {
	item.ID = firstNonEmpty(item.ID, newID("inbox"))
	item.TaskID, item.TriggerID = strings.TrimSpace(item.TaskID), strings.TrimSpace(item.TriggerID)
	if item.TaskID == "" {
		return TriggerInboxItem{}, fmt.Errorf("task_id is required")
	}
	if item.TriggerID == "" {
		return TriggerInboxItem{}, fmt.Errorf("trigger_id is required")
	}
	item.ProjectID, item.Workspace, item.RunID = strings.TrimSpace(item.ProjectID), strings.TrimSpace(item.Workspace), strings.TrimSpace(item.RunID)
	if st := strings.TrimSpace(item.Status); st == InboxStatusDismissed || st == InboxStatusAutoRun {
		item.Status = st
	} else {
		item.Status = InboxStatusPending
	}
	item.NotifyPolicy = normalizeNotifyPolicy(item.NotifyPolicy, NotifyPolicyInbox)
	item.Title, item.Summary = firstNonEmpty(item.Title, "Automation trigger"), strings.TrimSpace(item.Summary)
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

func normalizeTriggers(triggers []TriggerDefinition, fallback Schedule) []TriggerDefinition {
	out := make([]TriggerDefinition, 0, len(triggers))
	for i, t := range triggers {
		t.Type = strings.TrimSpace(t.Type)
		switch t.Type {
		case TriggerTypeManual, TriggerTypeSchedule, TriggerTypeSemantic, TriggerTypeChapterBatch:
		default:
			t.Type = TriggerTypeManual
		}
		if t.ID = strings.TrimSpace(t.ID); t.ID == "" {
			if t.Type == TriggerTypeSchedule || t.Type == TriggerTypeManual {
				t.ID = t.Type
			} else {
				t.ID = fmt.Sprintf("%s_%d", t.Type, i+1)
			}
		}
		t.Name, t.SemanticCondition = strings.TrimSpace(t.Name), strings.TrimSpace(t.SemanticCondition)
		if t.Type == TriggerTypeChapterBatch || t.Type == TriggerTypeSemantic {
			if t.ChapterBatchSize < 1 {
				t.ChapterBatchSize = 5
			}
		} else {
			t.ChapterBatchSize = 0
		}
		t.NotifyPolicy = EffectiveNotifyPolicy(t)
		if t.Type == TriggerTypeSchedule {
			if t.Schedule.Kind == "" {
				t.Schedule = fallback
			}
			if norm, err := NormalizeSchedule(t.Schedule); err == nil {
				t.Schedule = norm
			}
		}
		out = append(out, t)
	}
	return out
}

func defaultScheduleTrigger(s Schedule) TriggerDefinition {
	return TriggerDefinition{
		ID: TriggerTypeSchedule, Type: TriggerTypeSchedule,
		Enabled: s.Kind != "" && s.Kind != ScheduleManual, NotifyPolicy: NotifyPolicySilent, Schedule: s,
	}
}

func EffectiveNotifyPolicy(t TriggerDefinition) string {
	fb := NotifyPolicyInbox
	if t.Type == TriggerTypeSchedule {
		fb = NotifyPolicySilent
	}
	return normalizeNotifyPolicy(t.NotifyPolicy, fb)
}

func normalizeNotifyPolicy(policy, fallback string) string {
	if p := strings.TrimSpace(policy); p == NotifyPolicyInbox || p == NotifyPolicySilent {
		return p
	}
	return firstNonEmpty(fallback, NotifyPolicyInbox)
}

func BoundedTriggerContext(ctx TriggerContext) TriggerContext {
	ctx.Source = trimRunes(strings.TrimSpace(ctx.Source), MaxTriggerContextSourceChars)
	ctx.Summary = trimRunes(strings.TrimSpace(ctx.Summary), MaxTriggerContextSummaryChars)
	total := len([]rune(ctx.Source)) + len([]rune(ctx.Summary))
	evidence := make([]TriggerEvidence, 0, min(len(ctx.Evidence), MaxTriggerEvidenceItems))
	for _, it := range ctx.Evidence {
		if len(evidence) >= MaxTriggerEvidenceItems {
			break
		}
		next := TriggerEvidence{
			Source:  trimRunes(strings.TrimSpace(it.Source), MaxTriggerEvidenceSourceChars),
			Title:   trimRunes(strings.TrimSpace(it.Title), MaxTriggerEvidenceTitleChars),
			Ref:     trimRunes(strings.TrimSpace(it.Ref), MaxTriggerEvidenceRefChars),
			Snippet: trimRunes(strings.TrimSpace(it.Snippet), MaxTriggerEvidenceSnippetChars),
		}
		size := len([]rune(next.Source)) + len([]rune(next.Title)) + len([]rune(next.Ref)) + len([]rune(next.Snippet))
		if total+size > MaxTriggerContextChars {
			break
		}
		total += size
		evidence = append(evidence, next)
	}
	ctx.Evidence = evidence
	return ctx
}

func ParseSemanticEvaluation(raw string) (SemanticEvaluation, error) {
	if raw = strings.TrimSpace(raw); raw == "" {
		return SemanticEvaluation{}, fmt.Errorf("semantic evaluation is empty")
	}
	if len(raw) > MaxSemanticEvaluationResponseChars*utf8.UTFMax || utf8.RuneCountInString(raw) > MaxSemanticEvaluationResponseChars {
		return SemanticEvaluation{}, fmt.Errorf("semantic evaluation exceeds %d characters", MaxSemanticEvaluationResponseChars)
	}
	var eval SemanticEvaluation
	if err := json.Unmarshal([]byte(raw), &eval); err != nil {
		return SemanticEvaluation{}, fmt.Errorf("parse semantic evaluation failed: %w", err)
	}
	return ValidateSemanticEvaluation(eval)
}

func ValidateSemanticEvaluation(eval SemanticEvaluation) (SemanticEvaluation, error) {
	eval.Reason, eval.Title = strings.TrimSpace(eval.Reason), strings.TrimSpace(eval.Title)
	if utf8.RuneCountInString(eval.Reason) > MaxSemanticEvaluationReasonChars {
		return SemanticEvaluation{}, fmt.Errorf("semantic evaluation reason exceeds %d characters", MaxSemanticEvaluationReasonChars)
	}
	if utf8.RuneCountInString(eval.Title) > MaxSemanticEvaluationTitleChars {
		return SemanticEvaluation{}, fmt.Errorf("semantic evaluation title exceeds %d characters", MaxSemanticEvaluationTitleChars)
	}
	if math.IsNaN(eval.Confidence) || math.IsInf(eval.Confidence, 0) || eval.Confidence < 0 || eval.Confidence > 1 {
		return SemanticEvaluation{}, fmt.Errorf("semantic evaluation confidence must be between 0 and 1")
	}
	refs, seen := eval.EvidenceRefs[:0], make(map[string]bool, len(eval.EvidenceRefs))
	for _, ref := range eval.EvidenceRefs {
		if ref = strings.TrimSpace(ref); ref == "" || seen[ref] {
			continue
		}
		if utf8.RuneCountInString(ref) > MaxSemanticEvaluationRefChars {
			return SemanticEvaluation{}, fmt.Errorf("semantic evaluation evidence ref exceeds %d characters", MaxSemanticEvaluationRefChars)
		}
		if len(refs) >= MaxSemanticEvaluationEvidenceRefs {
			return SemanticEvaluation{}, fmt.Errorf("semantic evaluation exceeds %d evidence refs", MaxSemanticEvaluationEvidenceRefs)
		}
		seen[ref] = true
		refs = append(refs, ref)
	}
	eval.EvidenceRefs = refs
	return eval, nil
}

func ValidateSemanticEvaluationEvidence(eval SemanticEvaluation, ctx TriggerContext) (SemanticEvaluation, error) {
	eval, err := ValidateSemanticEvaluation(eval)
	if err != nil {
		return SemanticEvaluation{}, err
	}
	allowed := make(map[string]bool, len(ctx.Evidence)*2)
	for _, ev := range ctx.Evidence {
		if s := strings.TrimSpace(ev.Ref); s != "" {
			allowed[s] = true
		}
		if s := strings.TrimSpace(ev.Title); s != "" {
			allowed[s] = true
		}
	}
	for _, ref := range eval.EvidenceRefs {
		if !allowed[ref] {
			return SemanticEvaluation{}, fmt.Errorf("semantic evaluation evidence ref %q is outside bounded context", ref)
		}
	}
	return eval, nil
}

func trimRunes(value string, limit int) string {
	if limit <= 0 {
		return ""
	}
	count := 0
	for i := range value {
		if count == limit {
			return value[:i]
		}
		count++
	}
	return value
}
