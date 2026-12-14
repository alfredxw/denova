package toolruntime

import (
	"context"
	"os"
	"strings"

	"denova/config"
	agentinteractive "denova/internal/agents/interactive"
	agentrun "denova/internal/agents/run"
	producttools "denova/internal/agents/tools"
	"denova/internal/hostruntime"
	workspacefs "denova/internal/workspace/fs"

	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
)

// NewCatalog bridges Agent orchestration into concrete tool construction.
func NewCatalog(cfg *config.Config) *producttools.Catalog {
	return NewCatalogWithContext(context.Background(), cfg)
}

func NewCatalogWithContext(ctx context.Context, cfg *config.Config) *producttools.Catalog {
	if ctx == nil {
		ctx = context.Background()
	}
	exe, _ := os.Executable()
	discovered := hostruntime.DiscoverForExecutable(exe)
	return producttools.NewCatalog(cfg, agentWorkspaceChangeMetadata, producttools.RuntimeExecutables{
		Ripgrep: discovered.Ripgrep, Bash: discovered.Bash, Pwsh: discovered.Pwsh,
		ShellRuntime: func() (producttools.ShellRuntime, error) {
			mode, shell, bashOverride := config.ShellEnvironmentProcess, "", ""
			if cfg != nil {
				if cfg.ShellEnvironmentMode != "" {
					mode = cfg.ShellEnvironmentMode
				}
				shell, bashOverride = cfg.ShellEnvironmentShell, cfg.AgentBashPath
			}
			snap, err := hostruntime.ResolveEnvironment(ctx, hostruntime.EnvironmentOptions{Mode: mode, Shell: shell})
			if err != nil {
				return producttools.ShellRuntime{}, err
			}
			resolved := hostruntime.DiscoverForExecutableWithEnvironment(exe, snap.Environment, bashOverride)
			return producttools.ShellRuntime{Bash: resolved.Bash, Pwsh: resolved.Pwsh, Environment: append([]string(nil), snap.Environment...)}, nil
		},
	})
}

func ProjectInteractiveContext(contexts ...agentinteractive.InteractiveStoryToolContext) producttools.InteractiveContext {
	if len(contexts) == 0 {
		return producttools.InteractiveContext{}
	}
	s := contexts[0]
	return producttools.InteractiveContext{
		Store: s.Store, PresentationSelectedByHost: s.PresentationSelectedByHost,
		StoryID: s.StoryID, BranchID: s.BranchID,
		SubmitStateSchemaBatch: s.SubmitStateSchemaBatch, RequestTurnCompletion: agentinteractive.RequestTurnCompletion,
		PrepareTurn: s.PrepareTurn, SelectStoryProtagonist: s.SelectProtagonist, SubmitTurnResult: s.SubmitTurnResult,
	}
}

func agentWorkspaceChangeMetadata(ctx context.Context) workspacefs.Metadata {
	executionID := agentexecution.ToolExecutionID(ctx, strings.TrimSpace(agentexecution.ToolCallID(ctx)))
	if id, ok := ctx.Value(hostToolIdentityKey{}).(HostToolIdentity); ok {
		executionID = id.ExecutionID
	}
	scope := producttools.WorkspaceChangeScopeFromContext(ctx)
	runID, sessionID := scope.RunID, scope.SessionID
	if obs := agentrun.ObserverFromContext(ctx); obs != nil && runID == "" {
		runID, sessionID = strings.TrimSpace(obs.RunID()), strings.TrimSpace(obs.SessionID())
	}
	return workspacefs.Metadata{RunID: runID, SessionID: sessionID, ToolCallID: executionID}
}
