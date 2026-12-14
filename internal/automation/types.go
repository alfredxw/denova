package automation

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	ErrTaskNotFound      = errors.New("automation task not found")
	ErrInboxItemNotFound = errors.New("automation inbox item not found")
	ErrRevisionConflict  = errors.New("automation revision conflict")
)

const (
	ScopeWorkspace      = "workspace"
	TargetKindWorkspace = "workspace"

	TemplateMemoryConsolidation = "memory_consolidation"
	TemplateReview              = "review"
	TemplateContinueWriting     = "continue_writing"
	TemplateCustomPrompt        = "custom_prompt"

	SessionStrategyPerRun  = "per_run"
	SessionStrategyPerTask = "per_task"

	RunStatusAccepted  = "accepted"
	RunStatusQueued    = "queued"
	RunStatusRunning   = "running"
	RunStatusSuspended = "suspended"
	RunStatusSuccess   = "success"
	RunStatusFailed    = "failed"
	RunStatusAborted   = "aborted"

	TriggerManual       = "manual"
	TriggerSchedule     = "schedule"
	TriggerChapterBatch = "chapter_batch"
	TriggerSemantic     = "semantic"

	NotifyPolicyInbox  = "inbox"
	NotifyPolicySilent = "silent"

	InboxStatusPending   = "pending"
	InboxStatusDismissed = "dismissed"
	InboxStatusAutoRun   = "auto_run"

	MaxRecentRuns      = 20
	maxInboxItems      = 100
	storeFormatVersion = 2

	scheduleManual     = "manual"
	scheduleDaily      = "daily"
	scheduleWeekly     = "weekly"
	scheduleMonthly    = "monthly"
	scheduleEveryHours = "every_hours"

	defaultContinueWritingPrompt        = "续写下一章。请先读取 CREATOR.md、长期大纲、章节组细纲、setting/progress.md、角色状态、资料库和最近章节，以实际章节路径和非空正文判断下一章所属分卷、章节标题和目标路径；再按现有故事节奏创作正文。完成正文自检与本轮最后修订后，在同一轮同步 setting/progress.md 和 setting/character-states.md；章节是否标记成章不影响同步。"
	defaultReviewPrompt                 = "对本次触发范围中的新增章节做自动 Review。若触发范围包含章节路径，只评审这些新增章节，不要把全书当作被评审正文；可读取必要前文、CREATOR.md、大纲、进度、角色状态和资料库作为对照依据。重点检查新增章节是否符合任务要求/用户 Prompt、CREATOR.md、长期大纲、角色设定与状态、世界观和已有连续性；评估剧情推进、人物行为动机、设定一致性、节奏、语言质量和可读性。按严重程度输出问题、证据位置、影响和可执行改进建议。"
	defaultContinueWritingPromptEnglish = "Write the next chapter. First read CREATOR.md, the long-term outline, chapter-group plans, setting/progress.md, character states, lore, and recent chapters. Use the actual chapter paths and non-empty chapter content to determine the correct volume, chapter title, and target path before drafting in the story's established rhythm. After self-review and the final revision for this run, update setting/progress.md and setting/character-states.md in the same run; chapter-status labels do not gate synchronization."
	defaultReviewPromptEnglish          = "Review the new chapters in this trigger scope. When chapter paths are provided, review only those chapters as the new work; use necessary preceding chapters, CREATOR.md, outlines, progress, character states, and lore only as reference. Check alignment with the task and user prompt, CREATOR.md, the long-term outline, character continuity, world rules, plot progression, motivation, pacing, prose quality, and readability. Report issues by severity with evidence, impact, and actionable improvements."
	genericTaskPrompt                   = "Complete this automation from its task configuration. Locate and read the necessary information before acting. If the objective is unclear, output only the configuration details the user must provide."
)

// ExecutionTarget identifies the Project that owns and runs an automation.
// Only Kind and ProjectID are persisted; Workspace is projected at runtime.
type ExecutionTarget struct {
	Kind      string `json:"kind"`
	ProjectID string `json:"project_id,omitempty"`
	Workspace string `json:"workspace,omitempty"`
}

// ProjectLocation binds one registered Project to its Store root and runtime workspace.
type ProjectLocation struct{ ProjectID, Workspace, StateRoot string }

type Task struct {
	ID                string                      `json:"id"`
	CatalogID         string                      `json:"catalog_id,omitempty"`
	Scope             string                      `json:"scope"`
	Target            ExecutionTarget             `json:"target"`
	Enabled           bool                        `json:"enabled"`
	Name              string                      `json:"name"`
	Template          string                      `json:"template"`
	Prompt            string                      `json:"prompt"`
	ModelProfileID    string                      `json:"model_profile_id,omitempty"`
	Schedule          Schedule                    `json:"schedule"`
	Triggers          []TriggerDefinition         `json:"triggers"`
	TriggerWatermarks map[string]TriggerWatermark `json:"trigger_watermarks,omitempty"`
	SessionStrategy   string                      `json:"session_strategy"`
	LastRun           *RunRecord                  `json:"last_run,omitempty"`
	RecentRuns        []RunRecord                 `json:"recent_runs"`
	CreatedAt         time.Time                   `json:"created_at"`
	UpdatedAt         time.Time                   `json:"updated_at"`
}

type TaskDefinition struct {
	Scope           string              `json:"scope"`
	Target          ExecutionTarget     `json:"target"`
	Enabled         bool                `json:"enabled"`
	Name            string              `json:"name"`
	Template        string              `json:"template"`
	Prompt          string              `json:"prompt"`
	ModelProfileID  string              `json:"model_profile_id,omitempty"`
	Schedule        Schedule            `json:"schedule"`
	Triggers        []TriggerDefinition `json:"triggers"`
	SessionStrategy string              `json:"session_strategy"`
}

func (t Task) Definition() TaskDefinition {
	return TaskDefinition{
		Scope: t.Scope, Target: t.Target, Enabled: t.Enabled, Name: t.Name, Template: t.Template,
		Prompt: t.Prompt, ModelProfileID: t.ModelProfileID, Schedule: t.Schedule,
		Triggers: append([]TriggerDefinition(nil), t.Triggers...), SessionStrategy: t.SessionStrategy,
	}
}

type TaskTemplate struct {
	ID          string               `json:"id"`
	Version     int                  `json:"version"`
	Description string               `json:"description"`
	TargetKinds []string             `json:"target_kinds"`
	Defaults    TaskTemplateDefaults `json:"defaults"`
}

type TaskTemplateDefaults struct {
	Enabled         bool                `json:"enabled"`
	Name            string              `json:"name"`
	Template        string              `json:"template"`
	Prompt          string              `json:"prompt"`
	ModelProfileID  string              `json:"model_profile_id,omitempty"`
	Schedule        Schedule            `json:"schedule"`
	Triggers        []TriggerDefinition `json:"triggers"`
	SessionStrategy string              `json:"session_strategy"`
}

type TriggerDefinition struct {
	ID                string   `json:"id"`
	Type              string   `json:"type"`
	Enabled           bool     `json:"enabled"`
	Name              string   `json:"name,omitempty"`
	NotifyPolicy      string   `json:"notify_policy,omitempty"`
	Schedule          Schedule `json:"schedule,omitempty"`
	SemanticCondition string   `json:"semantic_condition,omitempty"`
	ChapterBatchSize  int      `json:"chapter_batch_size,omitempty"`
}

type TriggerWatermark struct {
	LastCheckedAt    time.Time `json:"last_checked_at,omitempty"`
	LastFiredAt      time.Time `json:"last_fired_at,omitempty"`
	LastScheduleSlot string    `json:"last_schedule_slot,omitempty"`
	LastChapterBatch int       `json:"last_chapter_batch,omitempty"`
	LastBatchPaths   []string  `json:"last_batch_paths,omitempty"`
	LastCondition    string    `json:"last_condition,omitempty"`
	LastError        string    `json:"last_error,omitempty"`
}

type Schedule struct {
	Kind       string `json:"kind"`
	EveryHours int    `json:"every_hours,omitempty"`
	Weekday    int    `json:"weekday,omitempty"`
	DayOfMonth int    `json:"day_of_month,omitempty"`
	Hour       int    `json:"hour"`
	Minute     int    `json:"minute"`
	Cron       string `json:"cron"`
}

type RunRecord struct {
	ID              string            `json:"id"`
	TaskID          string            `json:"task_id"`
	TriggerID       string            `json:"trigger_id,omitempty"`
	Trigger         string            `json:"trigger"`
	SessionID       string            `json:"session_id,omitempty"`
	SessionStrategy string            `json:"session_strategy,omitempty"`
	TurnID          string            `json:"turn_id,omitempty"`
	ProjectID       string            `json:"project_id,omitempty"`
	Workspace       string            `json:"workspace,omitempty"`
	Status          string            `json:"status"`
	Summary         string            `json:"summary,omitempty"`
	Error           string            `json:"error,omitempty"`
	TriggerEvidence []TriggerEvidence `json:"trigger_evidence,omitempty"`
	StartedAt       time.Time         `json:"started_at"`
	FinishedAt      time.Time         `json:"finished_at,omitzero"`
}

type TriggerEvidence struct {
	Source  string `json:"source"`
	Title   string `json:"title"`
	Ref     string `json:"ref,omitempty"`
	Snippet string `json:"snippet,omitempty"`
}

type TriggerInboxItem struct {
	ID           string            `json:"id"`
	TaskID       string            `json:"task_id"`
	TriggerID    string            `json:"trigger_id"`
	ProjectID    string            `json:"project_id,omitempty"`
	Workspace    string            `json:"workspace,omitempty"`
	Status       string            `json:"status"`
	NotifyPolicy string            `json:"notify_policy"`
	Title        string            `json:"title"`
	Summary      string            `json:"summary"`
	Evidence     []TriggerEvidence `json:"evidence"`
	RunID        string            `json:"run_id,omitempty"`
	CreatedAt    time.Time         `json:"created_at"`
	UpdatedAt    time.Time         `json:"updated_at"`
	ReadAt       *time.Time        `json:"read_at,omitempty"`
}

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

type SemanticTriggerRequest struct {
	Condition, Instruction string
	Context                TriggerContext
}

type ListResult struct {
	Tasks []Task `json:"tasks"`
}
type TemplateListResult struct {
	Templates []TaskTemplate `json:"templates"`
}
type InboxListResult struct {
	Items []TriggerInboxItem `json:"items"`
}
type ActiveRun struct {
	Run    RunRecord `json:"run"`
	TaskID string    `json:"task_id"`
}

// TaskMatchesID checks whether id matches a task's local ID or project-scoped CatalogID.
func TaskMatchesID(task Task, id string) bool {
	id = strings.TrimSpace(id)
	return id != "" && (strings.TrimSpace(task.ID) == id ||
		(strings.TrimSpace(task.CatalogID) != "" && strings.TrimSpace(task.CatalogID) == id) ||
		CatalogTaskID(task.Target.ProjectID, task.ID) == id)
}

// CatalogTaskID returns "<projectID>:<taskID>" when both are present.
func CatalogTaskID(projectID, taskID string) string {
	projectID, taskID = strings.TrimSpace(projectID), strings.TrimSpace(taskID)
	if projectID == "" || taskID == "" {
		return taskID
	}
	return projectID + ":" + taskID
}

// BuiltinTaskTemplates returns the application-level creation recipes.
func BuiltinTaskTemplates(locale string) []TaskTemplate {
	cName, cDesc, cPrompt := "续写章节", "读取大纲、进度与最近章节，并根据 Prompt 续写下一章。", defaultContinueWritingPrompt
	rName, rDesc, rPrompt := "自动 Review", "每 5 个新章节检查连续性、设定、节奏与语言质量。", defaultReviewPrompt
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(locale)), "en") {
		cName, cDesc, cPrompt = "Continue Writing", "Read the outline, progress, and recent chapters, then continue the next chapter according to the prompt.", defaultContinueWritingPromptEnglish
		rName, rDesc, rPrompt = "Automatic Review", "Review continuity, lore, pacing, and prose quality every five new chapters.", defaultReviewPromptEnglish
	}
	sched := Schedule{Kind: scheduleManual, Hour: 9, Minute: 0, Weekday: 1, DayOfMonth: 1, EveryHours: 6}
	return []TaskTemplate{
		{
			ID: TemplateContinueWriting, Version: 1, Description: cDesc, TargetKinds: []string{TargetKindWorkspace},
			Defaults: TaskTemplateDefaults{
				Name: cName, Template: TemplateContinueWriting, Prompt: cPrompt, Schedule: sched,
				Triggers: []TriggerDefinition{defaultScheduleTrigger(sched)}, SessionStrategy: SessionStrategyPerRun,
			},
		},
		{
			ID: TemplateReview, Version: 1, Description: rDesc, TargetKinds: []string{TargetKindWorkspace},
			Defaults: TaskTemplateDefaults{
				Name: rName, Template: TemplateReview, Prompt: rPrompt, Schedule: sched,
				Triggers:        []TriggerDefinition{{ID: "chapter_batch_review", Type: TriggerChapterBatch, Enabled: true, NotifyPolicy: NotifyPolicyInbox, ChapterBatchSize: 5}},
				SessionStrategy: SessionStrategyPerRun,
			},
		},
	}
}

// BuildRunUserMessage assembles the user prompt injected into an automation run.
func BuildRunUserMessage(task Task, run RunRecord) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "Execute this Denova automation task.\n\nTask name: %s\nTrigger source: %s\n", task.Name, run.Trigger)
	if len(run.TriggerEvidence) > 0 {
		sb.WriteString("\nTrigger scope (bounded evidence; prioritize this new material):\n")
		for _, item := range run.TriggerEvidence {
			fmt.Fprintf(&sb, "- [%s] %s", firstNonEmpty(item.Source, "unknown"), firstNonEmpty(item.Title, "(untitled)"))
			if ref := strings.TrimSpace(item.Ref); ref != "" {
				fmt.Fprintf(&sb, " — %s", ref)
			}
			sb.WriteByte('\n')
			if snip := strings.TrimSpace(item.Snippet); snip != "" {
				fmt.Fprintf(&sb, "  %s\n", snip)
			}
		}
	}
	fmt.Fprintf(&sb, "\nUser prompt:\n%s\n\nUse available tools to read the workspace files, lore, and state required by the task. Locate the relevant scope before reading or writing.", cmp.Or(task.Prompt, genericTaskPrompt))
	return sb.String()
}

func normalizeSchedule(s Schedule) (Schedule, error) {
	s.Kind = firstNonEmpty(s.Kind, scheduleManual)
	if s.Hour < 0 || s.Hour > 23 || s.Minute < 0 || s.Minute > 59 {
		return Schedule{}, errors.New("hour must be 0..23 and minute must be 0..59")
	}
	switch s.Kind {
	case scheduleManual:
		s.Cron = ""
	case scheduleDaily:
		s.Cron = fmt.Sprintf("%d %d * * *", s.Minute, s.Hour)
	case scheduleWeekly:
		if s.Weekday < 0 || s.Weekday > 6 {
			return Schedule{}, errors.New("weekday must be between 0 and 6")
		}
		s.Cron = fmt.Sprintf("%d %d * * %d", s.Minute, s.Hour, s.Weekday)
	case scheduleMonthly:
		if s.DayOfMonth < 1 || s.DayOfMonth > 31 {
			return Schedule{}, errors.New("day_of_month must be between 1 and 31")
		}
		s.Cron = fmt.Sprintf("%d %d %d * *", s.Minute, s.Hour, s.DayOfMonth)
	case scheduleEveryHours:
		if s.EveryHours < 1 || s.EveryHours > 168 {
			return Schedule{}, errors.New("every_hours must be between 1 and 168")
		}
		s.Cron = fmt.Sprintf("%d */%d * * *", s.Minute, s.EveryHours)
	default:
		return Schedule{}, fmt.Errorf("unknown schedule kind %q", s.Kind)
	}
	return s, nil
}

// ScheduleDue reports whether schedule has a fire time strictly after last and not after now.
func ScheduleDue(now, last time.Time, s Schedule) bool {
	if s.Kind == "" || s.Kind == scheduleManual || (!last.IsZero() && !last.Before(now)) {
		return false
	}
	cand := last
	if cand.IsZero() {
		cand = now.Add(-366 * 24 * time.Hour)
	}
	switch s.Kind {
	case scheduleDaily, scheduleWeekly:
		for d := time.Date(cand.Year(), cand.Month(), cand.Day(), 0, 0, 0, 0, cand.Location()); !d.After(now); d = d.AddDate(0, 0, 1) {
			if s.Kind == scheduleWeekly && int(d.Weekday()) != s.Weekday {
				continue
			}
			if due := time.Date(d.Year(), d.Month(), d.Day(), s.Hour, s.Minute, 0, 0, now.Location()); due.After(cand) && !due.After(now) {
				return true
			}
		}
	case scheduleMonthly:
		for d := time.Date(cand.Year(), cand.Month(), 1, 0, 0, 0, 0, cand.Location()); !d.After(now); d = d.AddDate(0, 1, 0) {
			if due := time.Date(d.Year(), d.Month(), s.DayOfMonth, s.Hour, s.Minute, 0, 0, now.Location()); due.Month() == d.Month() && due.After(cand) && !due.After(now) {
				return true
			}
		}
	case scheduleEveryHours:
		return s.EveryHours > 0 && (last.IsZero() || now.Sub(last) >= time.Duration(s.EveryHours)*time.Hour)
	}
	return false
}

func ScheduleSlot(now time.Time, s Schedule) string {
	return s.Kind + ":" + now.UTC().Truncate(time.Minute).Format(time.RFC3339)
}

func EffectiveNotifyPolicy(t TriggerDefinition) string {
	if p := strings.TrimSpace(t.NotifyPolicy); p == NotifyPolicyInbox || p == NotifyPolicySilent {
		return p
	}
	if t.Type == TriggerSchedule {
		return NotifyPolicySilent
	}
	return NotifyPolicyInbox
}

func defaultScheduleTrigger(s Schedule) TriggerDefinition {
	return TriggerDefinition{
		ID: TriggerSchedule, Type: TriggerSchedule,
		Enabled: s.Kind != "" && s.Kind != scheduleManual, NotifyPolicy: NotifyPolicySilent, Schedule: s,
	}
}

func normalizeTriggers(triggers []TriggerDefinition, fallback Schedule) []TriggerDefinition {
	out := make([]TriggerDefinition, 0, len(triggers))
	for i, t := range triggers {
		switch t.Type = strings.TrimSpace(t.Type); t.Type {
		case TriggerManual, TriggerSchedule, TriggerSemantic, TriggerChapterBatch:
		default:
			t.Type = TriggerManual
		}
		if t.ID = strings.TrimSpace(t.ID); t.ID == "" {
			t.ID = t.Type
			if t.Type != TriggerSchedule && t.Type != TriggerManual {
				t.ID = fmt.Sprintf("%s_%d", t.Type, i+1)
			}
		}
		t.Name, t.SemanticCondition, t.NotifyPolicy = strings.TrimSpace(t.Name), strings.TrimSpace(t.SemanticCondition), EffectiveNotifyPolicy(t)
		if t.Type == TriggerChapterBatch || t.Type == TriggerSemantic {
			if t.ChapterBatchSize < 1 {
				t.ChapterBatchSize = 5
			}
		} else {
			t.ChapterBatchSize = 0
		}
		if t.Type == TriggerSchedule {
			if t.Schedule.Kind == "" {
				t.Schedule = fallback
			}
			if norm, err := normalizeSchedule(t.Schedule); err == nil {
				t.Schedule = norm
			}
		}
		out = append(out, t)
	}
	return out
}

func normalizeInboxItem(item TriggerInboxItem) (TriggerInboxItem, error) {
	item.ID = firstNonEmpty(item.ID, newID("inbox"))
	item.TaskID, item.TriggerID = strings.TrimSpace(item.TaskID), strings.TrimSpace(item.TriggerID)
	if item.TaskID == "" || item.TriggerID == "" {
		return TriggerInboxItem{}, errors.New("task_id and trigger_id are required")
	}
	item.ProjectID, item.Workspace, item.RunID = strings.TrimSpace(item.ProjectID), strings.TrimSpace(item.Workspace), strings.TrimSpace(item.RunID)
	if item.Status = strings.TrimSpace(item.Status); item.Status != InboxStatusDismissed && item.Status != InboxStatusAutoRun {
		item.Status = InboxStatusPending
	}
	if item.NotifyPolicy = strings.TrimSpace(item.NotifyPolicy); item.NotifyPolicy != NotifyPolicyInbox && item.NotifyPolicy != NotifyPolicySilent {
		item.NotifyPolicy = NotifyPolicyInbox
	}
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

func BoundedTriggerContext(ctx TriggerContext) TriggerContext {
	ctx.Source, ctx.Summary = trimRunes(ctx.Source, 120), trimRunes(ctx.Summary, 1000)
	total := utf8.RuneCountInString(ctx.Source) + utf8.RuneCountInString(ctx.Summary)
	evidence := make([]TriggerEvidence, 0, min(len(ctx.Evidence), 128))
	for _, it := range ctx.Evidence {
		if len(evidence) >= 128 {
			break
		}
		next := TriggerEvidence{
			Source: trimRunes(it.Source, 80), Title: trimRunes(it.Title, 160),
			Ref: trimRunes(it.Ref, 240), Snippet: trimRunes(it.Snippet, 1200),
		}
		size := utf8.RuneCountInString(next.Source) + utf8.RuneCountInString(next.Title) + utf8.RuneCountInString(next.Ref) + utf8.RuneCountInString(next.Snippet)
		if total+size > 256*1024 {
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
		return SemanticEvaluation{}, errors.New("semantic evaluation is empty")
	}
	if len(raw) > 64*1024*utf8.UTFMax || utf8.RuneCountInString(raw) > 64*1024 {
		return SemanticEvaluation{}, errors.New("semantic evaluation exceeds 65536 characters")
	}
	var eval SemanticEvaluation
	if err := json.Unmarshal([]byte(raw), &eval); err != nil {
		return SemanticEvaluation{}, fmt.Errorf("parse semantic evaluation failed: %w", err)
	}
	return validateSemanticEvaluation(eval)
}

func validateSemanticEvaluation(eval SemanticEvaluation) (SemanticEvaluation, error) {
	eval.Reason, eval.Title = strings.TrimSpace(eval.Reason), strings.TrimSpace(eval.Title)
	if utf8.RuneCountInString(eval.Reason) > 8*1024 || utf8.RuneCountInString(eval.Title) > 512 {
		return SemanticEvaluation{}, errors.New("semantic evaluation reason or title exceeds safety limit")
	}
	if math.IsNaN(eval.Confidence) || math.IsInf(eval.Confidence, 0) || eval.Confidence < 0 || eval.Confidence > 1 {
		return SemanticEvaluation{}, errors.New("semantic evaluation confidence must be between 0 and 1")
	}
	refs, seen := eval.EvidenceRefs[:0], make(map[string]bool, len(eval.EvidenceRefs))
	for _, ref := range eval.EvidenceRefs {
		if ref = strings.TrimSpace(ref); ref == "" || seen[ref] {
			continue
		}
		if utf8.RuneCountInString(ref) > 512 || len(refs) >= 128 {
			return SemanticEvaluation{}, errors.New("semantic evaluation evidence refs exceed safety limit")
		}
		seen[ref] = true
		refs = append(refs, ref)
	}
	eval.EvidenceRefs = refs
	return eval, nil
}

func ValidateSemanticEvaluationEvidence(eval SemanticEvaluation, ctx TriggerContext) (SemanticEvaluation, error) {
	eval, err := validateSemanticEvaluation(eval)
	if err != nil {
		return SemanticEvaluation{}, err
	}
	allowed := make(map[string]bool, len(ctx.Evidence)*2)
	for _, ev := range ctx.Evidence {
		allowed[strings.TrimSpace(ev.Ref)], allowed[strings.TrimSpace(ev.Title)] = true, true
	}
	delete(allowed, "")
	for _, ref := range eval.EvidenceRefs {
		if !allowed[ref] {
			return SemanticEvaluation{}, fmt.Errorf("semantic evaluation evidence ref %q is outside bounded context", ref)
		}
	}
	return eval, nil
}

func trimRunes(value string, limit int) string {
	value = strings.TrimSpace(value)
	if r := []rune(value); len(r) > limit {
		return string(r[:max(limit, 0)])
	}
	return value
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
