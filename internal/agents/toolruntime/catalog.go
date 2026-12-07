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

// NewCatalog is the only bridge from Agent orchestration into concrete
// tool construction. Runtime metadata is projected into a narrow callback so
// the tools package never imports the agents package.
func NewCatalog(cfg *config.Config) *producttools.Catalog {
	return NewCatalogWithContext(context.Background(), cfg)
}

func NewCatalogWithContext(ctx context.Context, cfg *config.Config) *producttools.Catalog {
	if ctx == nil {
		ctx = context.Background()
	}
	executablePath, _ := os.Executable()
	discovered := hostruntime.DiscoverForExecutable(executablePath)
	return producttools.NewCatalog(cfg, agentWorkspaceChangeMetadata, producttools.RuntimeExecutables{
		Ripgrep: discovered.Ripgrep,
		Bash:    discovered.Bash,
		Pwsh:    discovered.Pwsh,
		ShellRuntime: func() (producttools.ShellRuntime, error) {
			environment := os.Environ()
			bashOverride := ""
			mode := config.ShellEnvironmentProcess
			shell := ""
			if cfg != nil {
				mode = cfg.ShellEnvironmentMode
				if mode == "" {
					// Hand-built Config values in focused tests predate this
					// setting. Loaded application configs always carry Auto.
					mode = config.ShellEnvironmentProcess
				}
				shell = cfg.ShellEnvironmentShell
				bashOverride = cfg.AgentBashPath
			}
			snapshot, err := hostruntime.ResolveEnvironment(ctx, hostruntime.EnvironmentOptions{Mode: mode, Shell: shell})
			if err != nil {
				return producttools.ShellRuntime{}, err
			}
			environment = snapshot.Environment
			resolved := hostruntime.DiscoverForExecutableWithEnvironment(executablePath, environment, bashOverride)
			return producttools.ShellRuntime{
				Bash: resolved.Bash, Pwsh: resolved.Pwsh,
				Environment: append([]string(nil), environment...),
			}, nil
		},
	})
}

func ProjectInteractiveContext(contexts ...agentinteractive.InteractiveStoryToolContext) producttools.InteractiveContext {
	if len(contexts) == 0 {
		return producttools.InteractiveContext{}
	}
	source := contexts[0]
	return producttools.InteractiveContext{
		Store:                      source.Store,
		PresentationSelectedByHost: source.PresentationSelectedByHost,
		StoryID:                    source.StoryID,
		BranchID:                   source.BranchID,
		SubmitStateSchemaBatch:     source.SubmitStateSchemaBatch,
		RequestTurnCompletion:      agentinteractive.RequestTurnCompletion,
		PrepareTurn:                source.PrepareTurn,
		SelectStoryProtagonist:     source.SelectProtagonist,
		SubmitTurnResult:           source.SubmitTurnResult,
	}
}

func agentWorkspaceChangeMetadata(ctx context.Context) workspacefs.Metadata {
	providerCallID := strings.TrimSpace(agentexecution.ToolCallID(ctx))
	executionID := agentexecution.ToolExecutionID(ctx, providerCallID)
	if identity, ok := ctx.Value(hostToolIdentityKey{}).(HostToolIdentity); ok {
		executionID = identity.ExecutionID
	}
	scope := producttools.WorkspaceChangeScopeFromContext(ctx)
	runID := scope.RunID
	sessionID := scope.SessionID
	if observer := agentrun.ObserverFromContext(ctx); observer != nil && runID == "" {
		runID = strings.TrimSpace(observer.RunID())
		sessionID = strings.TrimSpace(observer.SessionID())
	}
	return workspacefs.Metadata{
		RunID:      runID,
		SessionID:  sessionID,
		ToolCallID: executionID,
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
