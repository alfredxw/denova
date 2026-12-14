package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	agentconversation "denova/internal/agents/conversation"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/session"
	"denova/internal/agents/trajectory"

	agentschema "github.com/alfredxw/denova/agent/schema"
)

type (
	AgentAskAnswer     = agentconversation.HostAskAnswer
	AgentAskResolution = agentconversation.HostAskResolution
)

var (
	ErrAgentAskNotFound      = agentschema.ErrInteractionStale
	ErrDeveloperModeDisabled = errors.New("Developer Mode is disabled")
)

const defaultGlobalAgentRunTraceLimit = 100

// GlobalAgentRunTraceSummary identifies a Run without relying on the foreground Project.
type GlobalAgentRunTraceSummary struct {
	agentrun.RunTraceSummary
	ProjectID     string `json:"project_id"`
	ProjectName   string `json:"project_name"`
	SessionTitle  string `json:"session_title,omitempty"`
	TrajectoryURI string `json:"trajectory_uri"`
}

type GlobalAgentRunTraceIssue struct {
	ProjectID   string `json:"project_id"`
	ProjectName string `json:"project_name"`
	Message     string `json:"message"`
}

type GlobalAgentRunTraceCatalog struct {
	Runs   []GlobalAgentRunTraceSummary `json:"runs"`
	Issues []GlobalAgentRunTraceIssue   `json:"issues"`
}

type GlobalAgentRunTraceTarget struct {
	ProjectID string
	RunID     string
}

func (a *App) persistAgentCall(agentKind, instruction, response string) {
	a.mu.RLock()
	store := a.sessionStore
	a.mu.RUnlock()
	persistAgentCallWithStore(store, agentKind, instruction, response)
}

func persistAgentCallWithStore(store *session.Store, agentKind, instruction, response string) {
	if store == nil {
		slog.WarnContext(context.Background(), fmt.Sprintf("[agent-session] skip persist agent=%s reason=no_session_store", agentKind))
		return
	}
	if err := session.PersistAgentCall(store, agentKind, instruction, response); err != nil {
		slog.ErrorContext(context.Background(), fmt.Sprintf("[agent-session] persist failed agent=%s err=%v", agentKind, err))
	}
}

func (a *App) agentSessionForKind(agentKind string) (*session.Session, error) {
	a.mu.RLock()
	store := a.sessionStore
	a.mu.RUnlock()
	if store == nil {
		return nil, ErrNoWorkspace
	}
	return session.AgentSession(store, agentKind)
}

func (a *App) AgentSessionMessages(agentKind string) ([]session.HistoryEntry, error) {
	sess, err := a.agentSessionForKind(agentKind)
	if err != nil {
		return nil, err
	}
	return sess.History(), nil
}

func (a *App) AgentSessionMessagesPage(ctx context.Context, agentKind string, before, limit int) (session.HistoryPage, error) {
	sess, err := a.agentSessionForKind(agentKind)
	if err != nil {
		return session.HistoryPage{}, err
	}
	return sess.ReadHistoryPage(ctx, before, limit)
}

// GlobalAgentRunTraces merges recent Runs from every registered Project.
func (a *App) GlobalAgentRunTraces(ctx context.Context, limit int, target GlobalAgentRunTraceTarget) (GlobalAgentRunTraceCatalog, error) {
	if !a.DeveloperModeEnabled() {
		return GlobalAgentRunTraceCatalog{}, ErrDeveloperModeDisabled
	}
	if limit <= 0 || limit > defaultGlobalAgentRunTraceLimit {
		limit = defaultGlobalAgentRunTraceLimit
	}
	target.ProjectID, target.RunID = strings.TrimSpace(target.ProjectID), strings.TrimSpace(target.RunID)
	sources, issues, err := a.globalTrajectorySources(ctx)
	if err != nil {
		return GlobalAgentRunTraceCatalog{}, err
	}
	result := GlobalAgentRunTraceCatalog{Runs: []GlobalAgentRunTraceSummary{}, Issues: slices.Clone(issues)}
	for _, source := range sources {
		if err := ctx.Err(); err != nil {
			return GlobalAgentRunTraceCatalog{}, err
		}
		loc := agentrun.TraceLocation{Workspace: source.Workspace, StateRoot: source.StateRoot}
		runs, listErr := agentrun.ListRunTraces(loc, limit)
		if listErr != nil {
			slog.WarnContext(ctx, "[trajectory] Project Run catalog read failed", "project_id", source.ProjectID, "error", listErr)
			result.Issues = append(result.Issues, GlobalAgentRunTraceIssue{
				ProjectID: source.ProjectID, ProjectName: source.Name, Message: "Run trajectories are unavailable for this Project",
			})
			continue
		}
		if source.ProjectID == target.ProjectID && target.RunID != "" && !slices.ContainsFunc(runs, func(r agentrun.RunTraceSummary) bool { return r.ID == target.RunID }) {
			if trace, targetErr := agentrun.ReadRunTrace(loc, target.RunID); targetErr == nil {
				runs = append(runs, trace.Summary)
			} else if !os.IsNotExist(targetErr) {
				slog.WarnContext(ctx, "[trajectory] targeted Run read failed", "project_id", source.ProjectID, "run_id", target.RunID, "error", targetErr)
			}
		}
		sessionTitles, titleErr := projectSessionTitles(source.StateRoot, runs)
		if titleErr != nil {
			slog.WarnContext(ctx, "[trajectory] Project Session titles are unavailable", "project_id", source.ProjectID, "error", titleErr)
		}
		for _, run := range runs {
			run.Path = ""
			result.Runs = append(result.Runs, GlobalAgentRunTraceSummary{
				RunTraceSummary: run, ProjectID: source.ProjectID, ProjectName: source.Name,
				SessionTitle: sessionTitles[run.SessionID], TrajectoryURI: trajectory.RunURI(source.ProjectID, run.ID),
			})
		}
	}
	slices.SortStableFunc(result.Runs, func(l, r GlobalAgentRunTraceSummary) int {
		return cmp.Or(r.CreatedAt.Compare(l.CreatedAt), cmp.Compare(l.ProjectID, r.ProjectID), cmp.Compare(l.ID, r.ID))
	})
	if len(result.Runs) > limit {
		idx := slices.IndexFunc(result.Runs, func(r GlobalAgentRunTraceSummary) bool {
			return r.ProjectID == target.ProjectID && r.ID == target.RunID
		})
		if idx >= limit {
			result.Runs[limit-1] = result.Runs[idx]
		}
		result.Runs = result.Runs[:limit]
	}
	return result, nil
}

func projectSessionTitles(stateRoot string, runs []agentrun.RunTraceSummary) (map[string]string, error) {
	wanted := make(map[string]struct{})
	for _, run := range runs {
		if id := strings.TrimSpace(run.SessionID); id != "" {
			wanted[id] = struct{}{}
		}
	}
	stateRoot = strings.TrimSpace(stateRoot)
	if len(wanted) == 0 || stateRoot == "" {
		return nil, nil
	}
	directory := filepath.Join(stateRoot, "sessions")
	info, err := os.Stat(directory)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("Session state path is not a directory")
	}
	store, err := session.NewStore(directory)
	if err != nil {
		return nil, err
	}
	defer func() { _ = store.Close() }()
	metas, err := store.List("")
	if err != nil {
		return nil, err
	}
	titles := make(map[string]string, len(wanted))
	for _, meta := range metas {
		if _, ok := wanted[meta.ID]; ok {
			if title := strings.TrimSpace(meta.Title); title != "" {
				titles[meta.ID] = title
			}
		}
	}
	return titles, nil
}

func (a *App) DeveloperModeEnabled() bool {
	cfg, ok := a.configCopy()
	return ok && cfg.Labs.DeveloperMode
}

func (a *App) globalTrajectorySources(ctx context.Context) ([]trajectory.Source, []GlobalAgentRunTraceIssue, error) {
	if a == nil || a.projectRegistry == nil {
		return nil, nil, fmt.Errorf("Project registry is unavailable")
	}
	records, err := a.projectRegistry.List(true)
	if err != nil {
		return nil, nil, err
	}
	sources, issues := make([]trajectory.Source, 0, len(records)), make([]GlobalAgentRunTraceIssue, 0)
	for _, record := range records {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		name := cmp.Or(strings.TrimSpace(record.Name), record.ID)
		layout, layoutErr := a.projectRegistry.Layout(record)
		if layoutErr != nil {
			issues = append(issues, GlobalAgentRunTraceIssue{ProjectID: record.ID, ProjectName: name, Message: "Project trajectory state is unavailable"})
			continue
		}
		sources = append(sources, trajectory.Source{ProjectID: record.ID, Name: name, Workspace: layout.ContentRoot, StateRoot: layout.StoreRoot})
	}
	return sources, issues, nil
}

func withProjectRunTrace[T any](a *App, projectID string, fn func(agentrun.TraceLocation) (T, error)) (T, error) {
	var zero T
	if a == nil || a.projectRegistry == nil {
		return zero, fmt.Errorf("Project registry is unavailable")
	}
	record, err := a.projectRegistry.Get(strings.TrimSpace(projectID))
	if err != nil {
		return zero, err
	}
	layout, err := a.projectRegistry.Layout(record)
	if err != nil {
		return zero, err
	}
	return fn(agentrun.TraceLocation{Workspace: layout.ContentRoot, StateRoot: layout.StoreRoot})
}

// ProjectAgentRunTraces reads trace summaries from one stable Project without consulting the foreground Book.
func (a *App) ProjectAgentRunTraces(projectID string, limit int) ([]agentrun.RunTraceSummary, error) {
	return withProjectRunTrace(a, projectID, func(loc agentrun.TraceLocation) ([]agentrun.RunTraceSummary, error) {
		return agentrun.ListRunTraces(loc, limit)
	})
}

func (a *App) ProjectAgentRunTrace(projectID, id string) (agentrun.RunTrace, error) {
	return withProjectRunTrace(a, projectID, func(loc agentrun.TraceLocation) (agentrun.RunTrace, error) {
		return agentrun.ReadRunTrace(loc, id)
	})
}

func (a *App) ExportProjectAgentRunTrace(projectID, id string) (agentrun.RunTraceExport, error) {
	return withProjectRunTrace(a, projectID, func(loc agentrun.TraceLocation) (agentrun.RunTraceExport, error) {
		return agentrun.ExportRunTrace(loc, id)
	})
}
