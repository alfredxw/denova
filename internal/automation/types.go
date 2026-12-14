package automation

import (
	"errors"
	"strings"
	"time"
)

var (
	// ErrTaskNotFound reports that no automation task matches the requested ID.
	ErrTaskNotFound = errors.New("automation task not found")
	// ErrRunNotFound reports that no automation run matches the requested ID.
	ErrRunNotFound = errors.New("automation run not found")
	// ErrInboxItemNotFound reports that no inbox item matches the requested ID.
	ErrInboxItemNotFound = errors.New("automation inbox item not found")
	// ErrRevisionConflict reports a stale config_apply update or delete.
	ErrRevisionConflict = errors.New("automation revision conflict")
)

const (
	ScopeWorkspace      = "workspace"
	TargetKindWorkspace = "workspace"

	TemplateMemoryConsolidation = "memory_consolidation"
	TemplateReview              = "review"
	TemplateContinueWriting     = "continue_writing"
	TemplateCustomPrompt        = "custom_prompt"

	// SessionStrategyPerRun isolates every trigger occurrence in its own
	// Project conversation. SessionStrategyPerTask keeps one task-owned
	// conversation so later runs reuse prior context.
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
)

// ExecutionTarget identifies the Project that owns and runs an automation.
// Only Kind and ProjectID are persisted; Workspace is projected at runtime.
type ExecutionTarget struct {
	Kind      string `json:"kind"`
	ProjectID string `json:"project_id,omitempty"`
	Workspace string `json:"workspace,omitempty"`
}

// ProjectLocation binds one registered Project to its central Store root and
// runtime content directory.
type ProjectLocation struct {
	ProjectID string
	Workspace string
	StateRoot string
}

// Task describes one Project-owned automation definition together with its
// scheduler watermarks and bounded recent run projection.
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

// TaskDefinition is the caller-owned input for creating an automation.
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

// Definition returns only user-editable fields.
func (task Task) Definition() TaskDefinition {
	return TaskDefinition{
		Scope:           task.Scope,
		Target:          task.Target,
		Enabled:         task.Enabled,
		Name:            task.Name,
		Template:        task.Template,
		Prompt:          task.Prompt,
		ModelProfileID:  task.ModelProfileID,
		Schedule:        task.Schedule,
		Triggers:        append([]TriggerDefinition(nil), task.Triggers...),
		SessionStrategy: task.SessionStrategy,
	}
}

// TaskTemplate is an immutable creation recipe copied into a new task.
type TaskTemplate struct {
	ID          string               `json:"id"`
	Version     int                  `json:"version"`
	Description string               `json:"description"`
	TargetKinds []string             `json:"target_kinds"`
	Defaults    TaskTemplateDefaults `json:"defaults"`
}

// TaskTemplateDefaults holds editable defaults for a creation template.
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

// TriggerDefinition describes one condition that can trigger an automation.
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

// TriggerWatermark stores level-triggered dedupe state for one trigger.
type TriggerWatermark struct {
	LastCheckedAt    time.Time `json:"last_checked_at,omitempty"`
	LastFiredAt      time.Time `json:"last_fired_at,omitempty"`
	LastScheduleSlot string    `json:"last_schedule_slot,omitempty"`
	LastChapterBatch int       `json:"last_chapter_batch,omitempty"`
	LastBatchPaths   []string  `json:"last_batch_paths,omitempty"`
	LastCondition    string    `json:"last_condition,omitempty"`
	LastError        string    `json:"last_error,omitempty"`
}

// Schedule stores a user-editable cadence without requiring raw cron syntax.
type Schedule struct {
	Kind       string `json:"kind"`
	EveryHours int    `json:"every_hours,omitempty"`
	Weekday    int    `json:"weekday,omitempty"`
	DayOfMonth int    `json:"day_of_month,omitempty"`
	Hour       int    `json:"hour"`
	Minute     int    `json:"minute"`
	Cron       string `json:"cron"`
}

// RunRecord is the lightweight delivery and navigation record stored in
// runs.jsonl. Execution details and final output remain in the Project Agent's
// canonical session journal and are projected on read.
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

// TriggerInboxItem is a notification record linking a fired trigger to its run.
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

// SemanticTriggerRequest carries the bounded input evaluated by decision/LLM models.
type SemanticTriggerRequest struct {
	Condition   string
	Instruction string
	Context     TriggerContext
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
	id = strings.TrimSpace(id)
	if id == "" {
		return false
	}
	if strings.TrimSpace(task.ID) == id {
		return true
	}
	if catalogID := strings.TrimSpace(task.CatalogID); catalogID != "" && catalogID == id {
		return true
	}
	return CatalogTaskID(task.Target.ProjectID, task.ID) == id
}

// CatalogTaskID returns the stable cross-project identifier "<projectID>:<taskID>".
func CatalogTaskID(projectID, taskID string) string {
	projectID = strings.TrimSpace(projectID)
	taskID = strings.TrimSpace(taskID)
	if projectID == "" {
		return taskID
	}
	if taskID == "" {
		return ""
	}
	return projectID + ":" + taskID
}
