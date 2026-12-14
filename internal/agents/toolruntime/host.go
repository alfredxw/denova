package toolruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"denova/config"
	agentinteractive "denova/internal/agents/interactive"
	agentrun "denova/internal/agents/run"
	agenttool "denova/internal/agents/tool"
	producttools "denova/internal/agents/tools"
	"denova/internal/hostruntime"
	workspacefs "denova/internal/workspace/fs"

	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentmiddleware "github.com/alfredxw/denova/agent/engine/middleware"
	agentschema "github.com/alfredxw/denova/agent/schema"
	sdktool "github.com/alfredxw/denova/agent/tool"
)

const AgentToolMutationEffectKind = "denova.tool_mutation.v1"

type hostToolIdentityKey struct{}

// HostToolIdentity binds one non-Native tool execution to product mutation services.
type HostToolIdentity struct {
	OperationID, ExecutionID, ProviderCallID, SessionID, ReviewThreadID string
}

func ContextWithHostToolIdentity(ctx context.Context, id HostToolIdentity) (context.Context, error) {
	if ctx == nil || strings.TrimSpace(id.OperationID) == "" || strings.TrimSpace(id.ExecutionID) == "" || strings.TrimSpace(id.SessionID) == "" {
		return nil, errors.New("host tool requires an accepted operation, execution and session")
	}
	ctx = producttools.ContextWithWorkspaceChangeScope(ctx, producttools.WorkspaceChangeScope{
		RunID: id.OperationID, SessionID: id.SessionID, ReviewThreadID: id.ReviewThreadID,
	})
	return context.WithValue(ctx, hostToolIdentityKey{}, id), nil
}

type HostToolInvocation uint8

const (
	HostToolInvoked HostToolInvocation = iota
	HostToolNotInvoked
)

type HostToolResult struct {
	Result     agentschema.ToolResult
	Invocation HostToolInvocation
}

// InvokeHostTool applies product validation, workspace gating, and receipt projection to an external call.
func InvokeHostTool(ctx context.Context, policy OrchestratorConfig, identity HostToolIdentity, def sdktool.ToolDefinition, args string) (HostToolResult, error) {
	outcome := HostToolResult{Invocation: HostToolNotInvoked}
	ctx, err := ContextWithHostToolIdentity(ctx, identity)
	if err != nil {
		return outcome, err
	}
	if err := def.Validate(ctx); err != nil {
		return outcome, err
	}
	info, err := def.Tool.Info(ctx)
	if err != nil {
		return outcome, err
	}
	if info == nil {
		return outcome, errors.New("host tool has no schema")
	}
	toolCtx := &agentmiddleware.ToolContext{
		Name: info.Name, ProviderCallID: identity.ProviderCallID, ExecutionID: identity.ExecutionID,
		Definition: sdktool.ToolDefinitionSnapshot{Info: info, Descriptor: def.Descriptor},
	}
	var returned agentschema.ToolResult
	mw := NewOrchestratorMiddleware(policy)
	endpoint, err := mw.WrapToolCall(ctx, func(ctx context.Context, args string, opts ...sdktool.ToolOption) (agentschema.ToolResult, error) {
		outcome.Invocation = HostToolInvoked
		var callErr error
		returned, callErr = def.Tool.Run(ctx, args, opts...)
		return returned, callErr
	}, toolCtx)
	if err != nil {
		return outcome, err
	}
	if policy.AgentKind == "interactive_story" {
		if endpoint, err = NewInteractiveStoryMiddleware().WrapToolCall(ctx, endpoint, toolCtx); err != nil {
			return outcome, err
		}
	}
	outcome.Result, err = endpoint(ctx, args)
	if err != nil && outcome.Invocation == HostToolNotInvoked {
		slog.InfoContext(ctx, "Host tool failed before execution", "operation_id", identity.OperationID, "execution_id", identity.ExecutionID, "tool", info.Name, "error", err)
	}
	if err != nil && (len(returned.Details) > 0 || len(returned.Effects) > 0) {
		res, rec := projectToolError(mw.buildToolDecision(ctx, toolCtx, args), args, returned, err, policy.ToolResultMaxBytes)
		res, effectErr := appendAgentMutationEffect(res, rec)
		outcome.Result = res
		return outcome, errors.Join(err, effectErr)
	}
	return outcome, err
}

type ToolMutationOrigin struct {
	AgentKind        string `json:"agent_kind"`
	ProjectID        string `json:"project_id,omitempty"`
	TaskID           string `json:"task_id,omitempty"`
	AutomationTaskID string `json:"automation_task_id,omitempty"`
	SessionID        string `json:"session_id,omitempty"`
	ReviewThreadID   string `json:"review_thread_id,omitempty"`
	StoryID          string `json:"story_id,omitempty"`
	BranchID         string `json:"branch_id,omitempty"`
	TurnID           string `json:"turn_id,omitempty"`
	MaintenanceTask  string `json:"maintenance_task,omitempty"`
	Workspace        string `json:"workspace,omitempty"`
	Mode             string `json:"mode,omitempty"`
}

type CommittedToolMutation struct {
	EffectID         agentrun.HostEffectID
	Binding          agentrun.RuntimeBinding
	RuntimeOperation agentrun.OperationID
	RuntimeCycle     int
	ToolCallID       string
	Origin           ToolMutationOrigin
	Mutation         agenttool.Mutation
}

type ToolMutationApplier func(context.Context, CommittedToolMutation) error

type agentToolMutationEffect struct {
	Version  int                `json:"version"`
	Mutation agenttool.Mutation `json:"mutation"`
}

func AgentToolMutationEffect(record agenttool.ExecutionRecord) (agentschema.Effect, bool, error) {
	m, ok := agenttool.MutationFromExecutionRecord(record)
	if !ok {
		return agentschema.Effect{}, false, nil
	}
	payload, err := json.Marshal(agentToolMutationEffect{Version: 1, Mutation: m})
	if err != nil {
		return agentschema.Effect{}, false, fmt.Errorf("encode Denova Agent Tool mutation effect: %w", err)
	}
	return agentschema.Effect{Kind: AgentToolMutationEffectKind, Data: payload}, true, nil
}

func DecodeAgentToolMutationEffect(effect agentschema.Effect) (agenttool.Mutation, error) {
	if strings.TrimSpace(effect.Kind) != AgentToolMutationEffectKind {
		return agenttool.Mutation{}, fmt.Errorf("unsupported Denova Agent Tool effect %q", effect.Kind)
	}
	var payload agentToolMutationEffect
	if err := json.Unmarshal(effect.Data, &payload); err != nil {
		return agenttool.Mutation{}, fmt.Errorf("decode Denova Agent Tool mutation effect: %w", err)
	}
	if payload.Version != 1 || strings.TrimSpace(payload.Mutation.ToolName) == "" {
		return agenttool.Mutation{}, fmt.Errorf("invalid Denova Agent Tool mutation effect")
	}
	payload.Mutation.LoreItemIDs = append([]string(nil), payload.Mutation.LoreItemIDs...)
	payload.Mutation.DeletedLoreItemIDs = append([]string(nil), payload.Mutation.DeletedLoreItemIDs...)
	return payload.Mutation, nil
}

func ApplyMutationWarnings(options agentrun.Options, v agenttool.Verification, warnings []string) agenttool.Verification {
	v.Warnings = append(v.Warnings, warnings...)
	if strings.EqualFold(strings.TrimSpace(options.WriteMode), agentrun.WriteModeReadOnly) && v.Mutations > 0 {
		v.Warnings = append(v.Warnings, fmt.Sprintf("read_only run produced %d committed workspace mutation receipt(s); changes were retained", v.Mutations))
	}
	if len(v.Warnings) > 0 && v.Status != "warning" {
		v.Status = "warning"
	}
	return v
}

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
		Store: s.Store, PresentationSelectedByHost: s.PresentationSelectedByHost, StoryID: s.StoryID, BranchID: s.BranchID,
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
