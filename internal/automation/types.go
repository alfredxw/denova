package automation

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	ErrTaskNotFound      = errors.New("automation task not found")
	ErrRunNotFound       = errors.New("automation run not found")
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

	TriggerTypeManual       = "manual"
	TriggerTypeSchedule     = "schedule"
	TriggerTypeSemantic     = "semantic"
	TriggerTypeChapterBatch = "chapter_batch"

	NotifyPolicyInbox  = "inbox"
	NotifyPolicySilent = "silent"

	InboxStatusPending   = "pending"
	InboxStatusDismissed = "dismissed"
	InboxStatusAutoRun   = "auto_run"

	MaxRecentRuns      = 20
	MaxPersistedRuns   = 400
	MaxInboxItems      = 100
	StoreFormatVersion = 2

	DefaultContinueWritingPrompt        = "续写下一章。请先读取 CREATOR.md、长期大纲、章节组细纲、setting/progress.md、角色状态、资料库和最近章节，以实际章节路径和非空正文判断下一章所属分卷、章节标题和目标路径；再按现有故事节奏创作正文。完成正文自检与本轮最后修订后，在同一轮同步 setting/progress.md 和 setting/character-states.md；章节是否标记成章不影响同步。"
	DefaultReviewPrompt                 = "对本次触发范围中的新增章节做自动 Review。若触发范围包含章节路径，只评审这些新增章节，不要把全书当作被评审正文；可读取必要前文、CREATOR.md、大纲、进度、角色状态和资料库作为对照依据。重点检查新增章节是否符合任务要求/用户 Prompt、CREATOR.md、长期大纲、角色设定与状态、世界观和已有连续性；评估剧情推进、人物行为动机、设定一致性、节奏、语言质量和可读性。按严重程度输出问题、证据位置、影响和可执行改进建议。"
	DefaultContinueWritingPromptEnglish = "Write the next chapter. First read CREATOR.md, the long-term outline, chapter-group plans, setting/progress.md, character states, lore, and recent chapters. Use the actual chapter paths and non-empty chapter content to determine the correct volume, chapter title, and target path before drafting in the story's established rhythm. After self-review and the final revision for this run, update setting/progress.md and setting/character-states.md in the same run; chapter-status labels do not gate synchronization."
	DefaultReviewPromptEnglish          = "Review the new chapters in this trigger scope. When chapter paths are provided, review only those chapters as the new work; use necessary preceding chapters, CREATOR.md, outlines, progress, character states, and lore only as reference. Check alignment with the task and user prompt, CREATOR.md, the long-term outline, character continuity, world rules, plot progression, motivation, pacing, prose quality, and readability. Report issues by severity with evidence, impact, and actionable improvements."
	GenericTaskPrompt                   = "Complete this automation from its task configuration. Locate and read the necessary information before acting. If the objective is unclear, output only the configuration details the user must provide."
)

// ExecutionTarget identifies the Project that owns and runs an automation.
// Only Kind and ProjectID are persisted; Workspace is projected at runtime.
type ExecutionTarget struct {
	Kind      string `json:"kind"`
	ProjectID string `json:"project_id,omitempty"`
	Workspace string `json:"workspace,omitempty"`
}

// ProjectLocation binds one registered Project to its Store root and runtime workspace.
type ProjectLocation struct {
	ProjectID, Workspace, StateRoot string
}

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
type RunResult struct {
	Task Task      `json:"task"`
	Run  RunRecord `json:"run"`
}
type ActiveRun struct {
	Run    RunRecord `json:"run"`
	TaskID string    `json:"task_id"`
}

// TaskMatchesID checks whether id matches a task's local ID or project-scoped CatalogID.
func TaskMatchesID(task Task, id string) bool {
	if id = strings.TrimSpace(id); id == "" {
		return false
	}
	return strings.TrimSpace(task.ID) == id ||
		(strings.TrimSpace(task.CatalogID) != "" && strings.TrimSpace(task.CatalogID) == id) ||
		CatalogTaskID(task.Target.ProjectID, task.ID) == id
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
	continueName, continueDesc, continuePrompt := "续写章节", "读取大纲、进度与最近章节，并根据 Prompt 续写下一章。", DefaultContinueWritingPrompt
	reviewName, reviewDesc, reviewPrompt := "自动 Review", "每 5 个新章节检查连续性、设定、节奏与语言质量。", DefaultReviewPrompt
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(locale)), "en") {
		continueName, continueDesc, continuePrompt = "Continue Writing", "Read the outline, progress, and recent chapters, then continue the next chapter according to the prompt.", DefaultContinueWritingPromptEnglish
		reviewName, reviewDesc, reviewPrompt = "Automatic Review", "Review continuity, lore, pacing, and prose quality every five new chapters.", DefaultReviewPromptEnglish
	}
	sched := Schedule{Kind: ScheduleManual, Hour: 9, Minute: 0, Weekday: 1, DayOfMonth: 1, EveryHours: 6}
	return []TaskTemplate{
		{
			ID: TemplateContinueWriting, Version: 1, Description: continueDesc, TargetKinds: []string{TargetKindWorkspace},
			Defaults: TaskTemplateDefaults{
				Name: continueName, Template: TemplateContinueWriting, Prompt: continuePrompt, Schedule: sched,
				Triggers: []TriggerDefinition{defaultScheduleTrigger(sched)}, SessionStrategy: SessionStrategyPerRun,
			},
		},
		{
			ID: TemplateReview, Version: 1, Description: reviewDesc, TargetKinds: []string{TargetKindWorkspace},
			Defaults: TaskTemplateDefaults{
				Name: reviewName, Template: TemplateReview, Prompt: reviewPrompt, Schedule: sched,
				Triggers:        []TriggerDefinition{{ID: "chapter_batch_review", Type: TriggerTypeChapterBatch, Enabled: true, NotifyPolicy: NotifyPolicyInbox, ChapterBatchSize: 5}},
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
			sb.WriteString(FormatTriggerEvidenceLine(item))
		}
	}
	prompt := task.Prompt
	if prompt == "" {
		prompt = GenericTaskPrompt
	}
	fmt.Fprintf(&sb, "\nUser prompt:\n%s\n\nUse available tools to read the workspace files, lore, and state required by the task. Locate the relevant scope before reading or writing.", prompt)
	return sb.String()
}

func FormatTriggerEvidenceLine(item TriggerEvidence) string {
	src, title := firstNonEmpty(item.Source, "unknown"), firstNonEmpty(item.Title, "(untitled)")
	var sb strings.Builder
	fmt.Fprintf(&sb, "- [%s] %s", src, title)
	if ref := strings.TrimSpace(item.Ref); ref != "" {
		fmt.Fprintf(&sb, " — %s", ref)
	}
	sb.WriteByte('\n')
	if snip := strings.TrimSpace(item.Snippet); snip != "" {
		fmt.Fprintf(&sb, "  %s\n", snip)
	}
	return sb.String()
}
