package toolruntime

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"denova/config"
	agentcontext "denova/internal/agents/context"
	agentinteractive "denova/internal/agents/interactive"
	agentrun "denova/internal/agents/run"
	agenttool "denova/internal/agents/tool"
	"denova/internal/agents/toolresult"
	producttools "denova/internal/agents/tools"
	"denova/internal/hostruntime"
	workspacefs "denova/internal/workspace/fs"

	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentmiddleware "github.com/alfredxw/denova/agent/engine/middleware"
	agentmodel "github.com/alfredxw/denova/agent/model"
	agentschema "github.com/alfredxw/denova/agent/schema"
	sdktool "github.com/alfredxw/denova/agent/tool"
	"golang.org/x/sync/semaphore"
)

const (
	AgentToolMutationEffectKind                    = "denova.tool_mutation.v1"
	maxToolErrorDiagnosticBytes                    = 4 * 1024
	toolExecutionGateCapacity   int64              = 1<<63 - 1
	ToolAccessModeDefault       ToolAccessMode     = ""
	ToolAccessModePlanReadOnly  ToolAccessMode     = "plan_read_only"
	HostToolInvoked             HostToolInvocation = iota
	HostToolNotInvoked
)

type (
	hostToolIdentityKey      struct{}
	toolAccessModeContextKey struct{}
	ToolAccessMode           string
	HostToolInvocation       uint8
	// HostToolIdentity binds one non-Native tool execution to product mutation services.
	HostToolIdentity struct {
		OperationID, ExecutionID, ProviderCallID, SessionID, ReviewThreadID string
	}
	HostToolResult struct {
		Result     agentschema.ToolResult
		Invocation HostToolInvocation
	}
	ToolMutationOrigin struct {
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
	CommittedToolMutation struct {
		EffectID         agentrun.HostEffectID
		Binding          agentrun.RuntimeBinding
		RuntimeOperation agentrun.OperationID
		RuntimeCycle     int
		ToolCallID       string
		Origin           ToolMutationOrigin
		Mutation         agenttool.Mutation
	}
	ToolMutationApplier     func(context.Context, CommittedToolMutation) error
	agentToolMutationEffect struct {
		Version  int                `json:"version"`
		Mutation agenttool.Mutation `json:"mutation"`
	}
	OrchestratorConfig struct {
		AgentKind, PolicyKind string
		ToolSettings          config.ResolvedAgentToolSettings
		EnforceToolSettings   bool
		Workspace             string
		ToolResultMaxBytes    int
	}
	OrchestratorMiddleware struct {
		*agentmiddleware.BaseMiddleware
		cfg           OrchestratorConfig
		executionGate *toolExecutionGate
	}
	interactiveStoryToolMiddleware struct {
		*agentmiddleware.BaseMiddleware
	}
	toolExecutionGate struct {
		init      sync.Once
		admission *semaphore.Weighted
	}
)

// InvokeHostTool applies product validation, workspace gating, and receipt projection to an external call.
func InvokeHostTool(ctx context.Context, policy OrchestratorConfig, id HostToolIdentity, def sdktool.ToolDefinition, args string) (HostToolResult, error) {
	outcome := HostToolResult{Invocation: HostToolNotInvoked}
	if ctx == nil || strings.TrimSpace(id.OperationID) == "" || strings.TrimSpace(id.ExecutionID) == "" || strings.TrimSpace(id.SessionID) == "" {
		return outcome, errors.New("host tool requires an accepted operation, execution and session")
	}
	ctx = context.WithValue(producttools.ContextWithWorkspaceChangeScope(ctx, producttools.WorkspaceChangeScope{
		RunID: id.OperationID, SessionID: id.SessionID, ReviewThreadID: id.ReviewThreadID,
	}), hostToolIdentityKey{}, id)
	if err := def.Validate(ctx); err != nil {
		return outcome, err
	}
	info, err := def.Tool.Info(ctx)
	if err != nil || info == nil {
		return outcome, cmp.Or(err, errors.New("host tool has no schema"))
	}
	tc := &agentmiddleware.ToolContext{
		Name: info.Name, ProviderCallID: id.ProviderCallID, ExecutionID: id.ExecutionID,
		Definition: sdktool.ToolDefinitionSnapshot{Info: info, Descriptor: def.Descriptor},
	}
	var returned agentschema.ToolResult
	mw := NewOrchestratorMiddleware(policy)
	endpoint, err := mw.WrapToolCall(ctx, func(ctx context.Context, args string, opts ...sdktool.ToolOption) (agentschema.ToolResult, error) {
		outcome.Invocation = HostToolInvoked
		var callErr error
		returned, callErr = def.Tool.Run(ctx, args, opts...)
		return returned, callErr
	}, tc)
	if err != nil {
		return outcome, err
	}
	if outcome.Result, err = endpoint(ctx, args); err != nil {
		if outcome.Invocation == HostToolNotInvoked {
			slog.InfoContext(ctx, "Host tool failed before execution", "operation_id", id.OperationID, "execution_id", id.ExecutionID, "tool", info.Name, "error", err)
		}
		if len(returned.Details) > 0 || len(returned.Effects) > 0 {
			res, rec := projectToolError(mw.buildToolDecision(ctx, tc, args), args, returned, err, policy.ToolResultMaxBytes)
			var effErr error
			outcome.Result, effErr = appendAgentMutationEffect(res, rec)
			return outcome, errors.Join(err, effErr)
		}
	}
	return outcome, err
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
		return agenttool.Mutation{}, errors.New("invalid Denova Agent Tool mutation effect")
	}
	payload.Mutation.LoreItemIDs, payload.Mutation.DeletedLoreItemIDs = slices.Clone(payload.Mutation.LoreItemIDs), slices.Clone(payload.Mutation.DeletedLoreItemIDs)
	return payload.Mutation, nil
}

func ApplyMutationWarnings(options agentrun.Options, v agenttool.Verification, warnings []string) agenttool.Verification {
	v.Warnings = append(v.Warnings, warnings...)
	if strings.EqualFold(strings.TrimSpace(options.WriteMode), agentrun.WriteModeReadOnly) && v.Mutations > 0 {
		v.Warnings = append(v.Warnings, fmt.Sprintf("read_only run produced %d committed workspace mutation receipt(s); changes were retained", v.Mutations))
	}
	if len(v.Warnings) > 0 {
		v.Status = "warning"
	}
	return v
}

func NewCatalog(cfg *config.Config) *producttools.Catalog {
	return NewCatalogWithContext(context.Background(), cfg)
}

func NewCatalogWithContext(ctx context.Context, cfg *config.Config) *producttools.Catalog {
	ctx = cmp.Or(ctx, context.Background())
	exe, _ := os.Executable()
	discovered := hostruntime.DiscoverForExecutable(exe)
	return producttools.NewCatalog(cfg, agentWorkspaceChangeMetadata, producttools.RuntimeExecutables{
		Ripgrep: discovered.Ripgrep, Bash: discovered.Bash, Pwsh: discovered.Pwsh,
		ShellRuntime: func() (producttools.ShellRuntime, error) {
			mode, shell, bashOverride := config.ShellEnvironmentProcess, "", ""
			if cfg != nil {
				mode, shell, bashOverride = cmp.Or(cfg.ShellEnvironmentMode, mode), cfg.ShellEnvironmentShell, cfg.AgentBashPath
			}
			snap, err := hostruntime.ResolveEnvironment(ctx, hostruntime.EnvironmentOptions{Mode: mode, Shell: shell})
			if err != nil {
				return producttools.ShellRuntime{}, err
			}
			resolved := hostruntime.DiscoverForExecutableWithEnvironment(exe, snap.Environment, bashOverride)
			return producttools.ShellRuntime{Bash: resolved.Bash, Pwsh: resolved.Pwsh, Environment: slices.Clone(snap.Environment)}, nil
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
	execID := agentexecution.ToolExecutionID(ctx, strings.TrimSpace(agentexecution.ToolCallID(ctx)))
	if id, ok := ctx.Value(hostToolIdentityKey{}).(HostToolIdentity); ok {
		execID = id.ExecutionID
	}
	scope := producttools.WorkspaceChangeScopeFromContext(ctx)
	runID, sessionID := scope.RunID, scope.SessionID
	if obs := agentrun.ObserverFromContext(ctx); obs != nil && runID == "" {
		runID, sessionID = strings.TrimSpace(obs.RunID()), strings.TrimSpace(obs.SessionID())
	}
	return workspacefs.Metadata{RunID: runID, SessionID: sessionID, ToolCallID: execID}
}

func ContextWithToolAccessMode(ctx context.Context, mode ToolAccessMode) context.Context {
	if ctx = cmp.Or(ctx, context.Background()); mode == ToolAccessModeDefault {
		return ctx
	}
	return context.WithValue(ctx, toolAccessModeContextKey{}, mode)
}
func toolAccessModeFromContext(ctx context.Context) (mode ToolAccessMode) {
	if ctx != nil {
		mode, _ = ctx.Value(toolAccessModeContextKey{}).(ToolAccessMode)
	}
	return mode
}
func toolAllowedByAccessMode(mode ToolAccessMode, d sdktool.ToolDescriptor) bool {
	return mode == ToolAccessModeDefault || (mode == ToolAccessModePlanReadOnly && (d.MutationScope == sdktool.ToolMutationNone ||
		(d.MutationScope == sdktool.ToolMutationSession && (d.Capability == config.AgentToolAsk || d.Capability == config.AgentToolTodo))))
}

func NewOrchestratorMiddleware(cfg OrchestratorConfig) *OrchestratorMiddleware {
	return &OrchestratorMiddleware{&agentmiddleware.BaseMiddleware{}, cfg, sharedToolExecutionGate(cfg.Workspace)}
}
func (m *OrchestratorMiddleware) Configuration() OrchestratorConfig {
	if m == nil {
		return OrchestratorConfig{}
	}
	out := m.cfg
	out.PolicyKind, out.ToolResultMaxBytes = cmp.Or(strings.TrimSpace(m.cfg.PolicyKind), m.cfg.AgentKind), toolresult.NormalizeLimitBytes(m.cfg.ToolResultMaxBytes)
	return out
}
func (m *OrchestratorMiddleware) BeforeAgent(ctx context.Context, run *agentmiddleware.RunContext) (context.Context, *agentmiddleware.RunContext, error) {
	mode := toolAccessModeFromContext(ctx)
	if run == nil || mode == ToolAccessModeDefault {
		return ctx, run, nil
	}
	next := *run
	next.Tools = slices.DeleteFunc(slices.Clone(run.Tools), func(d sdktool.ToolDefinition) bool { return !toolAllowedByAccessMode(mode, d.Descriptor) })
	return ctx, &next, nil
}

func NewInteractiveStoryMiddleware() agentmiddleware.Middleware {
	return &interactiveStoryToolMiddleware{&agentmiddleware.BaseMiddleware{}}
}
func (*interactiveStoryToolMiddleware) WrapToolCall(_ context.Context, endpoint agentmiddleware.ToolCallEndpoint, tc *agentmiddleware.ToolContext) (agentmiddleware.ToolCallEndpoint, error) {
	return func(ctx context.Context, args string, opts ...sdktool.ToolOption) (agentschema.ToolResult, error) {
		if isInteractiveStoryForbiddenMutation(tc) {
			return sdktool.SyntheticToolResult(agentschema.ToolResultBlocked, agentschema.ToolSyntheticPolicyBlocked, interactiveStoryWriteToolBlockedMessage(toolName(tc))), nil
		}
		return endpoint(ctx, args, opts...)
	}, nil
}

func toolName(tc *agentmiddleware.ToolContext) string {
	if tc == nil {
		return ""
	}
	return tc.Name
}

var (
	forbiddenInteractiveTools    = strings.Fields("write edit bash pwsh delete_file create_file move_file copy_file rename_file mkdir remove_file")
	forbiddenInteractivePrefixes = strings.Fields("write_ edit_ delete_ create_ move_ copy_ rename_")
)

func isInteractiveStoryForbiddenMutation(tc *agentmiddleware.ToolContext) bool {
	if tc != nil && (tc.Definition.Descriptor.Capability == config.AgentToolShell || tc.Definition.Descriptor.MutationScope == sdktool.ToolMutationWorkspace) {
		return true
	}
	name := strings.ToLower(strings.TrimSpace(toolName(tc)))
	return slices.Contains(forbiddenInteractiveTools, name) || slices.ContainsFunc(forbiddenInteractivePrefixes, func(p string) bool { return strings.HasPrefix(name, p) })
}
func interactiveStoryWriteToolBlockedMessage(name string) string {
	return fmt.Sprintf("[tool error] Interactive story mode blocks tool %q because it may mutate the workspace or host. Output the complete story first, then submit the matching hidden turn result.", name)
}

func (m *OrchestratorMiddleware) WrapToolCall(_ context.Context, endpoint agentmiddleware.ToolCallEndpoint, tc *agentmiddleware.ToolContext) (agentmiddleware.ToolCallEndpoint, error) {
	return func(ctx context.Context, args string, opts ...sdktool.ToolOption) (agentschema.ToolResult, error) {
		decision, observer := m.buildToolDecision(ctx, tc, args), agentrun.ObserverFromContext(ctx)
		var outcome agentrun.LLMOutcome
		if observer != nil {
			outcome = observer.LastLLMOutcome()
		}
		decision = applyToolCallSafety(decision, args, outcome)
		if observer != nil {
			observer.RecordToolDecision(decision)
		}
		if decision.Action == "blocked" {
			msg := cmp.Or(decision.Reason, fmt.Sprintf("[tool error] Tool %q was blocked by the current Agent policy.", decision.ToolName))
			if observer != nil {
				observer.RecordToolExecution(agenttool.ExecutionRecord{
					ToolName: decision.ToolName, ProviderCallID: decision.ProviderCallID, ExecutionID: decision.ExecutionID,
					ParentCallID: decision.ParentCallID, Status: "blocked", Capability: decision.Capability, Target: decision.Target,
					Error: msg, ArgsBytes: decision.ArgsBytes, ArgsComplete: decision.ArgsComplete,
					ModelFinishReason: decision.ModelFinishReason, Descriptor: decision.Descriptor,
				})
			}
			reason := agentschema.ToolSyntheticPolicyBlocked
			if decision.ArgsComplete != nil && !*decision.ArgsComplete && decision.ModelFinishReason != "" {
				reason = agentschema.ToolSyntheticModelIncomplete
			}
			return toolresult.PrepareStructured(decision.ToolName, decision.Descriptor, args, sdktool.SyntheticToolResult(agentschema.ToolResultBlocked, reason, msg)).Result, nil
		}
		release, err := m.executionGate.acquireForDescriptor(ctx, decision.Descriptor.Execution)
		if err != nil {
			return agentschema.ToolResult{}, err
		}
		defer release()
		if err := ctx.Err(); err != nil {
			return agentschema.ToolResult{}, err
		}
		maxBytes := m.Configuration().ToolResultMaxBytes
		result, callErr := endpoint(ctx, args, opts...)
		if callErr != nil && decision.Descriptor.Steering == sdktool.SteeringInterruptibleWait && sdktool.ToolSteeringPending(ctx) {
			result, callErr = sdktool.SyntheticToolResult(agentschema.ToolResultSkipped, agentschema.ToolSyntheticSteeringInterrupted,
				fmt.Sprintf("tool %q was interrupted to apply pending user steering", decision.ToolName)), nil
		}
		if callErr != nil && ctx.Err() != nil {
			return agentschema.ToolResult{}, callErr
		}
		var res agentschema.ToolResult
		var rec agenttool.ExecutionRecord
		var retErr error
		if callErr != nil {
			res, rec = projectToolError(decision, args, result, callErr, maxBytes)
			if sdktool.IsToolControlError(callErr) {
				retErr = callErr
			}
		} else {
			res, rec = finalizeToolResult(toolName(tc), decision, args, result, result, "", maxBytes)
			applyInteractiveTurnReceiptToExecutionRecord(&rec, res)
		}
		if res, err = appendAgentMutationEffect(res, rec); err != nil {
			return res, err
		}
		if observer != nil {
			observer.RecordToolExecution(rec)
		}
		return res, retErr
	}, nil
}

func appendAgentMutationEffect(res agentschema.ToolResult, rec agenttool.ExecutionRecord) (agentschema.ToolResult, error) {
	if eff, ok, err := AgentToolMutationEffect(rec); err != nil {
		return res, err
	} else if ok {
		res.Effects = append(res.Effects, eff)
	}
	return res, nil
}

func finalizeToolResult(name string, d agenttool.Decision, args string, res, receiptSrc agentschema.ToolResult, status string, maxBytes int) (agentschema.ToolResult, agenttool.ExecutionRecord) {
	prepared := toolresult.PrepareStructured(name, d.Descriptor, args, res)
	f := toolresult.ProjectAudit(name, d.Descriptor, args, prepared.Result, maxBytes)
	rec := agenttool.ExecutionRecord{
		ToolName: f.Manifest.Name, ProviderCallID: d.ProviderCallID, ExecutionID: d.ExecutionID, ParentCallID: d.ParentCallID,
		Status: cmp.Or(status, string(f.Result.Status)), SyntheticReason: string(f.Result.SyntheticReason), Capability: f.Manifest.Capability,
		OriginalBytes: f.Result.Metadata.OriginalModelBytes, ReturnedBytes: f.Result.Metadata.ReturnedModelBytes,
		Truncated: f.Result.Metadata.ModelTruncated, Target: f.Result.Metadata.Target,
		IdempotencyKey: f.Result.Metadata.IdempotencyKey, Result: f.Result.ModelContent, Descriptor: d.Descriptor,
	}
	applyToolMutationReceiptToExecutionRecord(&rec, receiptSrc)
	return prepared.Result, rec
}

func projectToolError(d agenttool.Decision, args string, returned agentschema.ToolResult, err error, maxBytes int) (agentschema.ToolResult, agenttool.ExecutionRecord) {
	msg, structured := producttools.FormatWorkspaceChangeError(d.ToolName, err)
	diag := boundedToolErrorDiagnostic(err)
	display := msg
	if !structured {
		msg, display = fmt.Sprintf("[tool error] %v", err), diag
	}
	errRes := sdktool.ToolErrorResult(strings.ToValidUTF8(msg, "\uFFFD"), display)
	errRes.Details, errRes.Artifacts, errRes.ContextHints = slices.Clone(returned.Details), slices.Clone(returned.Artifacts), returned.ContextHints
	errRes.Metadata.OriginalModelBytes, errRes.Metadata.OriginalDisplayBytes = returned.Metadata.OriginalModelBytes, returned.Metadata.OriginalDisplayBytes
	errRes.Metadata.ModelTruncated, errRes.Metadata.DisplayTruncated = returned.Metadata.ModelTruncated, returned.Metadata.DisplayTruncated
	errRes.Metadata.ArtifactPersistence = returned.Metadata.ArtifactPersistence
	res, rec := finalizeToolResult(d.ToolName, d, args, errRes, returned, "error", maxBytes)
	rec.Error = diag
	return res, rec
}

func boundedToolErrorDiagnostic(err error) string {
	diag := "tool execution failed"
	if err != nil {
		diag = cmp.Or(strings.TrimSpace(strings.ToValidUTF8(err.Error(), "\uFFFD")), diag)
	}
	const suffix = "\n[tool error diagnostic truncated]"
	if len(diag) <= maxToolErrorDiagnosticBytes {
		return diag
	}
	trimmed, _ := agentcontext.TrimUTF8Bytes(diag, maxToolErrorDiagnosticBytes-len(suffix))
	return trimmed + suffix
}

func (m *OrchestratorMiddleware) buildToolDecision(ctx context.Context, tc *agentmiddleware.ToolContext, args string) agenttool.Decision {
	name, declared := toolName(tc), tc != nil && tc.Definition.Info != nil
	manifest := toolresult.UnknownManifest(name)
	var providerCallID, executionID, parentCallID string
	if tc != nil {
		providerCallID, executionID, parentCallID = strings.TrimSpace(tc.ProviderCallID), strings.TrimSpace(tc.ExecutionID), strings.TrimSpace(tc.ParentCallID)
		if declared {
			manifest = toolresult.ManifestForDefinition(name, tc.Definition.Descriptor)
		}
	}
	d := agenttool.Decision{
		ToolName: manifest.Name, ProviderCallID: providerCallID, ExecutionID: cmp.Or(executionID, agentexecution.ToolExecutionID(ctx, providerCallID)),
		ParentCallID: parentCallID, Source: manifest.Source, Capability: manifest.Capability, Action: "allowed",
		MutationScope: manifest.MutationScope, PostCheck: manifest.PostCheck,
		Target: toolresult.TargetFromArguments(args), ArgsBytes: len(args), Descriptor: manifest.ToolDescriptor,
	}
	mode := toolAccessModeFromContext(ctx)
	switch {
	case m != nil && (m.Configuration().PolicyKind == agentrun.AgentKindInteractiveStory || m.cfg.AgentKind == agentrun.AgentKindInteractiveStory) && isInteractiveStoryForbiddenMutation(tc):
		d.Action, d.Reason = "blocked", interactiveStoryWriteToolBlockedMessage(name)
	case m != nil && m.cfg.EnforceToolSettings && !declared:
		d.Action, d.Reason = "blocked", fmt.Sprintf("[tool error] Tool %q has no explicit ToolDescriptor and was rejected before execution.", manifest.Name)
	case !toolAllowedByAccessMode(mode, manifest.ToolDescriptor):
		d.Action = "blocked"
		if mode == ToolAccessModePlanReadOnly {
			d.Reason = fmt.Sprintf("[tool error] Plan Mode is read-only and blocked tool %q (capability %q, mutation scope %s). Approve the plan or switch to Chat Mode before using it.", manifest.Name, manifest.Capability, manifest.MutationScope)
		} else {
			d.Reason = fmt.Sprintf("[tool error] Runtime access mode %q blocked tool %q (capability %q, mutation scope %s).", mode, manifest.Name, manifest.Capability, manifest.MutationScope)
		}
	case m != nil && m.cfg.EnforceToolSettings && manifest.Capability != "" && !m.cfg.ToolSettings.Allows(manifest.Capability):
		d.Action, d.Reason = "blocked", fmt.Sprintf("[tool error] Tool %q requires capability %s, which is disabled for this Agent. Use an authorized tool or ask the user to enable the capability in Agent Tools.", manifest.Name, manifest.Capability)
	}
	return d
}

var incompleteFinishDescriptions = map[agentmodel.ModelFinishReasonClass]struct {
	reason, explanation string
	retryable           bool
}{
	agentmodel.ModelFinishReasonOutputLimit:   {"model_output_token_limit", "The model reached its output-token limit, so the tool arguments are incomplete. Denova blocked execution with no side effects; retry with shorter arguments or split the task.", true},
	agentmodel.ModelFinishReasonContextLimit:  {"model_context_window_exceeded", "The model reached its context-window limit, so the tool arguments are incomplete. Denova blocked execution with no side effects; reduce the request or output limit before retrying.", true},
	agentmodel.ModelFinishReasonContentFilter: {"model_output_interrupted_by_content_filter", "Content filtering interrupted the model response, so the tool arguments are incomplete. Denova blocked execution with no side effects.", false},
}

func applyToolCallSafety(d agenttool.Decision, args string, outcome agentrun.LLMOutcome) agenttool.Decision {
	finish, incomplete := strings.TrimSpace(outcome.FinishReason), false
	if class := agentmodel.ClassifyModelFinishReason(finish); class.Incomplete() {
		d.ArgsComplete, d.ModelFinishReason = &incomplete, finish
		if d.Action != "blocked" {
			info, ok := incompleteFinishDescriptions[class]
			if !ok {
				info.reason, info.retryable, info.explanation = "model_output_incomplete", true,
					"The provider returned an incomplete model response, so the tool arguments may be incomplete. Denova blocked execution with no side effects; retry the model step."
			}
			d.Action = "blocked"
			d.Reason = fmt.Sprintf("[tool error]\ntype: incomplete_tool_arguments\ntool: %s\nreason: %s\nretryable: %t\nworkspace_mutated: false\nargs_complete: false\nargs_bytes: %d\nmodel_finish_reason: %s\ntarget: %s\n\n%s",
				d.ToolName, info.reason, info.retryable, d.ArgsBytes, finish, cmp.Or(strings.TrimSpace(d.Target), "(unknown)"), info.explanation)
		}
		return d
	}
	if d.Action == "blocked" {
		return d
	}
	if err := agentcontext.ValidateToolArgumentsJSON(args); err != nil {
		d.ArgsComplete, d.ModelFinishReason, d.Action = &incomplete, finish, "blocked"
		eof := errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) || strings.Contains(strings.ToLower(err.Error()), "unexpected eof")
		if eof && strings.EqualFold(finish, "content_filter") && (d.MutationScope != agenttool.ToolMutationNone || d.Source == agenttool.ToolSourceWrite) {
			d.Reason = fmt.Sprintf("[tool error] Tool %q arguments were interrupted by content filtering and were not executed: %v", d.ToolName, err)
		} else {
			d.Reason = fmt.Sprintf("[tool error] Tool %q arguments are not a complete JSON object: %v. Fix the arguments and retry. (bytes=%d)", d.ToolName, err, len(args))
		}
	}
	return d
}

var sharedToolExecutionGates sync.Map

func sharedToolExecutionGate(workspace string) *toolExecutionGate {
	key := strings.TrimSpace(workspace)
	if key == "" {
		return &toolExecutionGate{}
	}
	if abs, err := filepath.Abs(key); err == nil {
		key = abs
	}
	if canon, err := filepath.EvalSymlinks(key); err == nil {
		key = canon
	}
	gate, _ := sharedToolExecutionGates.LoadOrStore(filepath.Clean(key), &toolExecutionGate{})
	return gate.(*toolExecutionGate)
}

func (g *toolExecutionGate) acquireForDescriptor(ctx context.Context, exec sdktool.ToolExecutionClass) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if g == nil || exec == agenttool.ToolExecutionChild || exec == agenttool.ToolExecutionInteractiveWait {
		return func() {}, nil
	}
	weight := toolExecutionGateCapacity
	if exec == agenttool.ToolExecutionParallelRead {
		weight = 1
	}
	g.init.Do(func() { g.admission = semaphore.NewWeighted(toolExecutionGateCapacity) })
	if err := g.admission.Acquire(ctx, weight); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		g.admission.Release(weight)
		return nil, err
	}
	var once sync.Once
	return func() { once.Do(func() { g.admission.Release(weight) }) }, nil
}

func toolResultDomainPayload(res agentschema.ToolResult) []byte {
	if len(res.Details) != 0 && json.Valid(res.Details) {
		return res.Details
	}
	return []byte(res.ModelContent)
}

func applyInteractiveTurnReceiptToExecutionRecord(rec *agenttool.ExecutionRecord, res agentschema.ToolResult) {
	if rec == nil || !agentinteractive.IsInteractiveTurnSubmissionTool(rec.ToolName) {
		return
	}
	var receipt struct {
		Ready        bool              `json:"ready"`
		ModuleStatus map[string]string `json:"module_status"`
		Diagnostics  []json.RawMessage `json:"diagnostics"`
		RetryModules []string          `json:"retry_modules"`
	}
	if json.Unmarshal(toolResultDomainPayload(res), &receipt) != nil || receipt.ModuleStatus == nil {
		return
	}
	rec.DomainDiagnosticCount, rec.RetryModules, rec.DomainStatus = len(receipt.Diagnostics), slices.Clone(receipt.RetryModules), "pending"
	if receipt.Ready {
		rec.DomainStatus = "accepted"
	} else if slices.Contains(slices.Collect(maps.Values(receipt.ModuleStatus)), "rejected") {
		rec.DomainStatus = "rejected"
	}
}

func applyToolMutationReceiptToExecutionRecord(rec *agenttool.ExecutionRecord, res agentschema.ToolResult) {
	if rec == nil {
		return
	}
	payload := string(toolResultDomainPayload(res))
	if r, ok := workspacefs.ParseToolReceipt(rec.ToolName, payload); ok {
		rec.Workspace, rec.ChangeGroupID, rec.ReviewThreadID, rec.ChangeSetID = r.Workspace, r.ChangeGroupID, r.ReviewThreadID, r.ChangeSetID
		rec.BaseRevision, rec.Revision, rec.ReviewStatus, rec.ApplyState = r.BaseRevision, r.Revision, r.ReviewStatus, cmp.Or(r.ApplyState, "applied")
		rec.MutationReceiptSchema, rec.Target = agenttool.MutationReceiptWorkspaceChange, cmp.Or(strings.TrimSpace(r.Path), rec.Target)
	}
	if agenttool.NormalizeName(rec.ToolName) == "write_lore_items" {
		var loreRec struct {
			Schema     string   `json:"schema"`
			ItemIDs    []string `json:"item_ids"`
			DeletedIDs []string `json:"deleted_ids"`
		}
		if json.Unmarshal([]byte(payload), &loreRec) == nil && loreRec.Schema == agenttool.MutationReceiptLoreWrite {
			rec.LoreItemIDs, rec.DeletedLoreItemIDs, rec.MutationReceiptSchema = agenttool.NormalizeIDs(loreRec.ItemIDs), agenttool.NormalizeIDs(loreRec.DeletedIDs), agenttool.MutationReceiptLoreWrite
			return
		}
	}
	if imgTarget := producttools.ParseGeneratedImageTarget(rec.ToolName, payload); imgTarget != "" {
		rec.Target, rec.MutationReceiptSchema = imgTarget, agenttool.MutationReceiptGeneratedImage
	}
}
