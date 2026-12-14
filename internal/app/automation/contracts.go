package automationapp

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"time"

	"denova/config"
	agentrun "denova/internal/agents/run"
	apptask "denova/internal/app/task"
	"denova/internal/automation"
	"denova/internal/book"
	projectdomain "denova/internal/project"
)

var (
	ErrNoWorkspace     = errors.New("no workspace selected")
	ErrOperationActive = errors.New("project conversation is active")
	ErrOperationPaused = errors.New("project conversation is paused")
)

// Operation keeps a root or Project runtime generation alive while a
// synchronous action is running. Callers must always release it.
type Operation interface {
	Context() context.Context
	Release()
}

// ConversationRunProjection is the read-only execution state projected from a
// Project Agent conversation turn.
type ConversationRunProjection struct {
	Status     string
	Summary    string
	Error      string
	FinishedAt time.Time
}

// Runtime is an immutable view used for trigger evaluation and delivery.
type Runtime struct {
	ProjectID   string
	ProjectType projectdomain.Type
	StateRoot   string
	Workspace   string
	DataDir     string
	Config      config.Config
	BookState   *book.State
	BookService *book.Service
}

// Catalog describes every registered Project Store visible to the current user.
type Catalog struct {
	DataDir          string
	CurrentWorkspace string
	Projects         []automation.ProjectLocation
}

// ProjectConversationTurn is the automation prompt handed off to AgentChat.
type ProjectConversationTurn struct {
	ProjectID        string
	SessionID        string
	CommandID        string
	Message          string
	AutomationTaskID string
	RunID            string
	SessionTitle     string
	ModelProfileID   string
}

// ProjectConversationExecution is returned when AgentChat accepts a turn.
type ProjectConversationExecution interface {
	Receipt() agentrun.CommandReceipt
	Start() error
	Task() *apptask.Task
}

// Host is the narrow process boundary used by the automation service.
type Host interface {
	CurrentWorkspace() string
	CurrentRuntime() (Runtime, error)
	BaseRuntime() Runtime
	ResolveTarget(automation.ExecutionTarget) (automation.ExecutionTarget, error)
	RuntimeForTarget(context.Context, automation.ExecutionTarget) (Runtime, error)
	Catalog() (Catalog, error)
	AcquireRootOperation(context.Context) (Operation, error)
	AcquireProjectOperation(context.Context, string) (Operation, error)
	AcquireWorkspaceOperation(context.Context, string) (Operation, error)
	AcceptProjectConversationTurn(context.Context, ProjectConversationTurn) (ProjectConversationExecution, error)
	ProjectConversationRun(context.Context, Runtime, automation.Task, automation.RunRecord) (ConversationRunProjection, bool, error)
}

type automationWorkspaceSnapshot struct {
	projectID   string
	projectType projectdomain.Type
	stateRoot   string
	workspace   string
	novaDir     string
	cfg         config.Config
	bookState   *book.State
	bookService *book.Service
	runtime     Runtime
}

func snapshotFromRuntime(runtime Runtime) *automationWorkspaceSnapshot {
	return &automationWorkspaceSnapshot{
		projectID:   runtime.ProjectID,
		projectType: runtime.ProjectType,
		stateRoot:   runtime.StateRoot,
		workspace:   runtime.Workspace,
		novaDir:     runtime.DataDir,
		cfg:         runtime.Config,
		bookState:   runtime.BookState,
		bookService: runtime.BookService,
		runtime:     runtime,
	}
}

func canonicalAutomationWorkspace(workspace string) string {
	workspace = strings.TrimSpace(workspace)
	if workspace == "" {
		return ""
	}
	if abs, err := filepath.Abs(workspace); err == nil {
		workspace = abs
	}
	if resolved, err := filepath.EvalSymlinks(workspace); err == nil {
		workspace = resolved
	}
	return filepath.Clean(workspace)
}
