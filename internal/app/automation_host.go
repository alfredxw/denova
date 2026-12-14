package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"denova/config"
	agentrun "denova/internal/agents/run"
	agentruntime "denova/internal/agents/runtime"
	agenttool "denova/internal/agents/tool"
	agentchatapp "denova/internal/app/agentchat"
	automationapp "denova/internal/app/automation"
	"denova/internal/automation"
	"denova/internal/book"
	projectdomain "denova/internal/project"
)

// automationHost is composition glue: it exposes immutable runtime snapshots,
// lifecycle admission, and canonical run projection to the automation module.
type automationHost struct {
	app *App
}

func (host automationHost) CurrentWorkspace() string {
	if host.app == nil {
		return ""
	}
	host.app.mu.RLock()
	defer host.app.mu.RUnlock()
	return host.app.workspace
}

func (host automationHost) CurrentRuntime() (automationapp.Runtime, error) {
	if host.app == nil {
		return automationapp.Runtime{}, automationapp.ErrNoWorkspace
	}
	host.app.mu.RLock()
	if strings.TrimSpace(host.app.workspace) == "" {
		host.app.mu.RUnlock()
		return automationapp.Runtime{}, automationapp.ErrNoWorkspace
	}
	if host.app.cfg == nil {
		host.app.mu.RUnlock()
		return automationapp.Runtime{}, fmt.Errorf("application runtime configuration is unavailable")
	}
	cfg := *host.app.cfg
	runtime := automationapp.Runtime{
		ProjectID:   cfg.ProjectID,
		ProjectType: projectdomain.TypeBook,
		StateRoot:   cfg.ProjectStoreDir,
		Workspace:   host.app.workspace,
		DataDir:     cfg.DataDir(),
		Config:      cfg,
		BookState:   host.app.bookState,
		BookService: host.app.bookService,
	}
	host.app.mu.RUnlock()
	fresh, err := refreshConversationRuntimeConfig(runtime.Config, runtime.Workspace, runtime.StateRoot)
	if err != nil {
		return automationapp.Runtime{}, fmt.Errorf("refresh automation runtime configuration: %w", err)
	}
	runtime.Config = fresh
	return runtime, nil
}

func (host automationHost) BaseRuntime() automationapp.Runtime {
	if host.app == nil {
		return automationapp.Runtime{}
	}
	host.app.mu.RLock()
	defer host.app.mu.RUnlock()
	var cfg config.Config
	if host.app.cfg != nil {
		cfg = *host.app.cfg
	}
	return automationapp.Runtime{
		DataDir: cfg.DataDir(),
		Config:  cfg,
	}
}

func (host automationHost) ResolveTarget(target automation.ExecutionTarget) (automation.ExecutionTarget, error) {
	if host.app == nil {
		return automation.ExecutionTarget{}, fmt.Errorf("project registry is unavailable")
	}
	if projectID := strings.TrimSpace(target.ProjectID); projectID != "" {
		record, _, err := host.app.resolveProject(projectID, true)
		if err == nil {
			return automation.ExecutionTarget{Kind: automation.TargetKindWorkspace, ProjectID: record.ID, Workspace: record.WorkspacePath}, nil
		}
		if !strings.HasPrefix(projectID, "workspace-") || strings.TrimSpace(target.Workspace) == "" {
			return automation.ExecutionTarget{}, err
		}
	}
	record, _, err := host.app.resolveProjectByWorkspace(target.Workspace)
	if err != nil {
		return automation.ExecutionTarget{}, err
	}
	return automation.ExecutionTarget{
		Kind: automation.TargetKindWorkspace, ProjectID: record.ID, Workspace: record.WorkspacePath,
	}, nil
}

func (host automationHost) RuntimeForTarget(ctx context.Context, target automation.ExecutionTarget) (automationapp.Runtime, error) {
	if host.app == nil {
		return automationapp.Runtime{}, fmt.Errorf("application runtime is unavailable")
	}
	resolved, err := host.ResolveTarget(target)
	if err != nil {
		return automationapp.Runtime{}, err
	}
	if current, currentErr := host.CurrentRuntime(); currentErr == nil &&
		(current.ProjectID == resolved.ProjectID || lifecycleWorkspaceKey(current.Workspace) == lifecycleWorkspaceKey(resolved.Workspace)) {
		return current, nil
	}
	project, err := host.app.AgentChat().ProjectRuntime(ctx, resolved.ProjectID)
	if err != nil {
		return automationapp.Runtime{}, fmt.Errorf("build automation project runtime: %w", err)
	}
	runtime := project.Conversation
	return automationapp.Runtime{
		ProjectID:   runtime.ProjectID,
		ProjectType: runtime.ProjectType,
		StateRoot:   runtime.ProjectStore,
		Workspace:   runtime.Workspace,
		DataDir:     runtime.Config.DataDir(),
		Config:      runtime.Config,
		BookState:   runtime.State,
		BookService: runtime.BookService,
	}, nil
}

func (host automationHost) ProjectConversationRun(
	ctx context.Context,
	runtime automationapp.Runtime,
	task automation.Task,
	run automation.RunRecord,
) (automationapp.ConversationRunProjection, bool, error) {
	if host.app == nil || host.app.executionRuntime == nil {
		return automationapp.ConversationRunProjection{}, false, nil
	}
	agentKind := agentrun.AgentKindGeneral
	if runtime.ProjectType == projectdomain.TypeBook {
		agentKind = agentrun.AgentKindIDE
	}
	if project, err := host.app.AgentChat().ProjectRuntime(ctx, runtime.ProjectID); err == nil && project.SessionStore != nil {
		if !project.SessionStore.Exists(run.SessionID) {
			return automationapp.ConversationRunProjection{}, false, nil
		}
	}
	view, found, err := host.app.executionRuntime.CommandProjection(ctx, agentrun.Options{
		AgentKind:        agentKind,
		ProjectID:        runtime.ProjectID,
		StateRoot:        runtime.StateRoot,
		TaskID:           run.ID,
		AutomationTaskID: task.ID,
		SessionID:        run.SessionID,
		Workspace:        runtime.Workspace,
		Mode:             agentrun.ModeAgentChat,
	}, run.TurnID)
	if err != nil || !found {
		return automationapp.ConversationRunProjection{}, found, err
	}
	projected := automationapp.ConversationRunProjection{
		Status:     string(view.Phase),
		Summary:    view.Content,
		FinishedAt: view.FinishedAt,
	}
	if view.Queued {
		projected.Status = automation.RunStatusQueued
	}
	if view.Outcome != nil {
		switch view.Outcome.Status {
		case agentrun.OutcomeCompleted:
			projected.Status = automation.RunStatusSuccess
		case agentrun.OutcomeAborted, agentrun.OutcomePreempted:
			projected.Status = automation.RunStatusAborted
		case agentrun.OutcomeFailed:
			projected.Status = automation.RunStatusFailed
			projected.Error = view.Outcome.Reason
		case agentrun.OutcomeSuspended:
			projected.Status = automation.RunStatusSuspended
		}
	}
	return projected, true, nil
}

func (host automationHost) Catalog() (automationapp.Catalog, error) {
	base := host.BaseRuntime()
	catalog := automationapp.Catalog{DataDir: base.DataDir, CurrentWorkspace: host.CurrentWorkspace()}
	if host.app == nil || host.app.projectRegistry == nil {
		return catalog, nil
	}
	records, err := host.app.projectRegistry.List(false)
	if err != nil {
		return catalog, err
	}
	catalog.Projects = make([]automation.ProjectLocation, 0, len(records))
	for _, record := range records {
		layout, layoutErr := host.app.projectRegistry.Layout(record)
		if layoutErr != nil {
			slog.WarnContext(context.Background(), "[automation] skip Project with unavailable state", "project_id", record.ID, "err", layoutErr)
			continue
		}
		catalog.Projects = append(catalog.Projects, automation.ProjectLocation{
			ProjectID: record.ID,
			Workspace: record.WorkspacePath,
			StateRoot: layout.StoreRoot,
		})
	}
	return catalog, nil
}

func (host automationHost) AcquireRootOperation(ctx context.Context) (automationapp.Operation, error) {
	return host.app.acquireRootOperation(ctx)
}

func (host automationHost) AcquireProjectOperation(ctx context.Context, projectID string) (automationapp.Operation, error) {
	return host.app.AcquireProjectOperation(ctx, projectID)
}

func (host automationHost) AcquireWorkspaceOperation(ctx context.Context, workspace string) (automationapp.Operation, error) {
	return host.app.acquireWorkspaceOperation(ctx, workspace, false)
}

func (host automationHost) AcceptProjectConversationTurn(
	ctx context.Context,
	turn automationapp.ProjectConversationTurn,
) (automationapp.ProjectConversationExecution, error) {
	if host.app == nil {
		return nil, fmt.Errorf("application runtime is unavailable")
	}
	projectID := strings.TrimSpace(turn.ProjectID)
	if projectID == "" {
		return nil, fmt.Errorf("automation execution requires a target Project")
	}
	accepted, err := host.app.AgentChat().AcceptTurn(ctx, agentchatapp.TurnRequest{
		Binding: agentchatapp.Binding{ProjectID: projectID, SessionID: turn.SessionID},
		ChatRequest: agentchatapp.ChatRequest{
			CommandID: turn.CommandID,
			Message:   turn.Message,
		},
		Policy: agentchatapp.TurnPolicy{
			Origin:         agentchatapp.TurnOriginAutomation,
			OriginID:       turn.AutomationTaskID,
			TraceID:        turn.RunID,
			SessionTitle:   turn.SessionTitle,
			ModelProfileID: turn.ModelProfileID,
		},
	})
	if err != nil {
		switch {
		case errors.Is(err, agentruntime.ErrOperationActive):
			return nil, fmt.Errorf("%w: %w", automationapp.ErrOperationActive, err)
		case errors.Is(err, agentruntime.ErrOperationPaused):
			return nil, fmt.Errorf("%w: %w", automationapp.ErrOperationPaused, err)
		default:
			return nil, err
		}
	}
	return accepted, nil
}

func (a *App) automationMutationCallback(_ string) func(context.Context, []agenttool.Mutation, agenttool.Verification) {
	return func(context.Context, []agenttool.Mutation, agenttool.Verification) {
		a.Automation().NotifyWorkspaceIdle()
	}
}

func (a *App) verifiedWorkspaceMutationCallback(
	source string,
	versionService *book.VersionService,
	settings book.VersionAutoSettings,
) func(context.Context, []agenttool.Mutation, agenttool.Verification) {
	automationCallback := a.automationMutationCallback(source)
	return func(ctx context.Context, mutations []agenttool.Mutation, verification agenttool.Verification) {
		automationCallback(ctx, mutations, verification)
		if len(mutations) > 0 && versionService != nil {
			versionService.ScheduleAutoVersion(settings)
		}
	}
}
