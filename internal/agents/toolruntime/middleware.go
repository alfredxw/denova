package toolruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"unicode/utf8"

	"denova/config"
	agentcontext "denova/internal/agents/context"
	agentinteractive "denova/internal/agents/interactive"
	agentrun "denova/internal/agents/run"
	agenttool "denova/internal/agents/tool"
	"denova/internal/agents/toolresult"
	producttools "denova/internal/agents/tools"
	workspacefs "denova/internal/workspace/fs"

	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentmiddleware "github.com/alfredxw/denova/agent/engine/middleware"
	agentmodel "github.com/alfredxw/denova/agent/model"
	agentschema "github.com/alfredxw/denova/agent/schema"
	sdktool "github.com/alfredxw/denova/agent/tool"
	"golang.org/x/sync/semaphore"
)

const (
	maxToolErrorDiagnosticBytes       = 4 * 1024
	toolExecutionGateCapacity   int64 = 1<<63 - 1
)

// ToolAccessMode is a turn-scoped restriction layered over the Agent's capabilities.
type ToolAccessMode string

const (
	ToolAccessModeDefault      ToolAccessMode = ""
	ToolAccessModePlanReadOnly ToolAccessMode = "plan_read_only"
)

type toolAccessModeContextKey struct{}

// ContextWithToolAccessMode binds an access policy inherited by child invocations.
func ContextWithToolAccessMode(ctx context.Context, mode ToolAccessMode) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if mode == ToolAccessModeDefault {
		return ctx
	}
	return context.WithValue(ctx, toolAccessModeContextKey{}, mode)
}

func toolAccessModeFromContext(ctx context.Context) ToolAccessMode {
	if ctx == nil {
		return ToolAccessModeDefault
	}
	mode, _ := ctx.Value(toolAccessModeContextKey{}).(ToolAccessMode)
	return mode
}

func toolAllowedByAccessMode(mode ToolAccessMode, d sdktool.ToolDescriptor) bool {
	return mode == ToolAccessModeDefault || (mode == ToolAccessModePlanReadOnly && (d.MutationScope == sdktool.ToolMutationNone ||
		(d.MutationScope == sdktool.ToolMutationSession && (d.Capability == config.AgentToolAsk || d.Capability == config.AgentToolTodo))))
}

// OrchestratorConfig declares the product policy applied around every tool call.
type OrchestratorConfig struct {
	AgentKind, PolicyKind string
	ToolSettings          config.ResolvedAgentToolSettings
	EnforceToolSettings   bool
	Workspace             string
	ToolResultMaxBytes    int
}

// OrchestratorMiddleware is Denova's product-level tool seam for tool settings,
// workspace execution coordination, lifecycle receipts, and result projection.
type OrchestratorMiddleware struct {
	*agentmiddleware.BaseMiddleware
	cfg           OrchestratorConfig
	executionGate *toolExecutionGate
}

func NewOrchestratorMiddleware(cfg OrchestratorConfig) *OrchestratorMiddleware {
	return &OrchestratorMiddleware{&agentmiddleware.BaseMiddleware{}, cfg, sharedToolExecutionGate(cfg.Workspace)}
}

func (m *OrchestratorMiddleware) Configuration() OrchestratorConfig {
	if m == nil {
		return OrchestratorConfig{}
	}
	out := m.cfg
	out.PolicyKind, out.ToolResultMaxBytes = m.effectivePolicyKind(), m.toolResultLimitBytes()
	return out
}

// BeforeAgent removes disallowed tool definitions before the provider sees schemas.
func (m *OrchestratorMiddleware) BeforeAgent(ctx context.Context, run *agentmiddleware.RunContext) (context.Context, *agentmiddleware.RunContext, error) {
	mode := toolAccessModeFromContext(ctx)
	if run == nil || mode == ToolAccessModeDefault {
		return ctx, run, nil
	}
	filtered := make([]sdktool.ToolDefinition, 0, len(run.Tools))
	for _, def := range run.Tools {
		if toolAllowedByAccessMode(mode, def.Descriptor) {
			filtered = append(filtered, def)
		}
	}
	next := *run
	next.Tools = filtered
	return ctx, &next, nil
}

type interactiveStoryToolMiddleware struct{ *agentmiddleware.BaseMiddleware }

func NewInteractiveStoryMiddleware() agentmiddleware.Middleware {
	return &interactiveStoryToolMiddleware{&agentmiddleware.BaseMiddleware{}}
}

func (m *interactiveStoryToolMiddleware) WrapToolCall(_ context.Context, endpoint agentmiddleware.ToolCallEndpoint, toolCtx *agentmiddleware.ToolContext) (agentmiddleware.ToolCallEndpoint, error) {
	return func(ctx context.Context, args string, opts ...sdktool.ToolOption) (agentschema.ToolResult, error) {
		if isInteractiveStoryForbiddenMutation(toolCtx) {
			return sdktool.SyntheticToolResult(agentschema.ToolResultBlocked, agentschema.ToolSyntheticPolicyBlocked, interactiveStoryWriteToolBlockedMessage(toolName(toolCtx))), nil
		}
		return endpoint(ctx, args, opts...)
	}, nil
}

func toolName(toolCtx *agentmiddleware.ToolContext) string {
	if toolCtx == nil {
		return ""
	}
	return toolCtx.Name
}

func isInteractiveStoryForbiddenMutation(toolCtx *agentmiddleware.ToolContext) bool {
	if toolCtx != nil && (toolCtx.Definition.Descriptor.Capability == config.AgentToolShell || toolCtx.Definition.Descriptor.MutationScope == sdktool.ToolMutationWorkspace) {
		return true
	}
	name := strings.ToLower(strings.TrimSpace(toolName(toolCtx)))
	switch name {
	case "write", "edit", "bash", "pwsh", "delete_file", "create_file", "move_file", "copy_file", "rename_file", "mkdir", "remove_file":
		return true
	}
	for _, p := range []string{"write_", "edit_", "delete_", "create_", "move_", "copy_", "rename_"} {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

func interactiveStoryWriteToolBlockedMessage(name string) string {
	return fmt.Sprintf("[tool error] Interactive story mode blocks tool %q because it may mutate the workspace or host. Output the complete story first, then submit the matching hidden turn result.", name)
}

func (m *OrchestratorMiddleware) WrapToolCall(_ context.Context, endpoint agentmiddleware.ToolCallEndpoint, toolCtx *agentmiddleware.ToolContext) (agentmiddleware.ToolCallEndpoint, error) {
	return func(ctx context.Context, args string, opts ...sdktool.ToolOption) (agentschema.ToolResult, error) {
		decision, observer := m.buildToolDecision(ctx, toolCtx, args), agentrun.ObserverFromContext(ctx)
		var outcome agentrun.LLMOutcome
		if observer != nil {
			outcome = observer.LastLLMOutcome()
		}
		decision = applyToolCallSafety(decision, args, outcome)
		if observer != nil {
			observer.RecordToolDecision(decision)
		}
		if decision.Action == "blocked" {
			msg := decision.Reason
			if msg == "" {
				msg = fmt.Sprintf("[tool error] Tool %q was blocked by the current Agent policy.", decision.ToolName)
			}
			recordToolExecution(ctx, agenttool.ExecutionRecord{
				ToolName: decision.ToolName, ProviderCallID: decision.ProviderCallID, ExecutionID: decision.ExecutionID,
				ParentCallID: decision.ParentCallID, Status: "blocked", Capability: decision.Capability, Target: decision.Target,
				Error: msg, ArgsBytes: decision.ArgsBytes, ArgsComplete: decision.ArgsComplete,
				ModelFinishReason: decision.ModelFinishReason, Descriptor: decision.Descriptor,
			})
			reason := agentschema.ToolSyntheticPolicyBlocked
			if decision.ArgsComplete != nil && !*decision.ArgsComplete && decision.ModelFinishReason != "" {
				reason = agentschema.ToolSyntheticModelIncomplete
			}
			return toolresult.PrepareStructured(decision.ToolName, decision.Descriptor, args, sdktool.SyntheticToolResult(agentschema.ToolResultBlocked, reason, msg)).Result, nil
		}

		release, err := m.acquireToolExecution(ctx, decision)
		if err != nil {
			return agentschema.ToolResult{}, err
		}
		defer release()
		if err := ctx.Err(); err != nil {
			return agentschema.ToolResult{}, err
		}
		result, err := endpoint(ctx, args, opts...)
		if err != nil {
			if decision.Descriptor.Steering == sdktool.SteeringInterruptibleWait && sdktool.ToolSteeringPending(ctx) {
				result = sdktool.SyntheticToolResult(agentschema.ToolResultSkipped, agentschema.ToolSyntheticSteeringInterrupted,
					fmt.Sprintf("tool %q was interrupted to apply pending user steering", decision.ToolName))
			} else if ctx.Err() != nil {
				return agentschema.ToolResult{}, err
			} else {
				res, rec := projectToolError(decision, args, result, err, m.toolResultLimitBytes())
				if res, effectErr := appendAgentMutationEffect(res, rec); effectErr != nil {
					return res, effectErr
				} else {
					recordToolExecution(ctx, rec)
					if sdktool.IsToolControlError(err) {
						return res, err
					}
					return res, nil
				}
			}
		}

		prepared := toolresult.PrepareStructured(toolName(toolCtx), decision.Descriptor, args, result)
		filtered := toolresult.ProjectAudit(toolName(toolCtx), decision.Descriptor, args, prepared.Result, m.toolResultLimitBytes())
		rec := toolExecutionRecordFromFiltered(decision, filtered, string(filtered.Result.Status))
		applyToolMutationReceiptToExecutionRecord(&rec, prepared.Result)
		applyInteractiveTurnReceiptToExecutionRecord(&rec, prepared.Result)
		if prepared.Result, err = appendAgentMutationEffect(prepared.Result, rec); err != nil {
			return prepared.Result, err
		}
		recordToolExecution(ctx, rec)
		return prepared.Result, nil
	}, nil
}

func recordToolExecution(ctx context.Context, rec agenttool.ExecutionRecord) {
	if obs := agentrun.ObserverFromContext(ctx); obs != nil {
		obs.RecordToolExecution(rec)
	}
}

func appendAgentMutationEffect(res agentschema.ToolResult, rec agenttool.ExecutionRecord) (agentschema.ToolResult, error) {
	if eff, ok, err := AgentToolMutationEffect(rec); err != nil || !ok {
		return res, err
	} else {
		res.Effects = append(res.Effects, eff)
		return res, nil
	}
}

func projectToolError(decision agenttool.Decision, args string, returned agentschema.ToolResult, err error, maxBytes int) (agentschema.ToolResult, agenttool.ExecutionRecord) {
	msg, structured := producttools.FormatWorkspaceChangeError(decision.ToolName, err)
	display := boundedToolErrorDiagnostic(err)
	if structured {
		display = msg
	} else {
		msg = fmt.Sprintf("[tool error] %v", err)
	}
	errRes := sdktool.ToolErrorResult(strings.ToValidUTF8(msg, "\uFFFD"), display)
	errRes.Details = append([]byte(nil), returned.Details...)
	errRes.Artifacts = append([]agentschema.ToolArtifactRef(nil), returned.Artifacts...)
	errRes.ContextHints = returned.ContextHints
	errRes.Metadata.OriginalModelBytes, errRes.Metadata.OriginalDisplayBytes = returned.Metadata.OriginalModelBytes, returned.Metadata.OriginalDisplayBytes
	errRes.Metadata.ModelTruncated, errRes.Metadata.DisplayTruncated = returned.Metadata.ModelTruncated, returned.Metadata.DisplayTruncated
	errRes.Metadata.ArtifactPersistence = returned.Metadata.ArtifactPersistence
	prepared := toolresult.PrepareStructured(decision.ToolName, decision.Descriptor, args, errRes)
	filtered := toolresult.ProjectAudit(decision.ToolName, decision.Descriptor, args, prepared.Result, maxBytes)
	rec := toolExecutionRecordFromFiltered(decision, filtered, "error")
	rec.Error = boundedToolErrorDiagnostic(err)
	applyToolMutationReceiptToExecutionRecord(&rec, returned)
	return prepared.Result, rec
}

func toolExecutionRecordFromFiltered(d agenttool.Decision, f toolresult.Filtered, status string) agenttool.ExecutionRecord {
	return agenttool.ExecutionRecord{
		ToolName: f.Manifest.Name, ProviderCallID: d.ProviderCallID, ExecutionID: d.ExecutionID, ParentCallID: d.ParentCallID,
		Status: status, SyntheticReason: string(f.Result.SyntheticReason), Capability: f.Manifest.Capability,
		OriginalBytes: f.Result.Metadata.OriginalModelBytes, ReturnedBytes: f.Result.Metadata.ReturnedModelBytes,
		Truncated: f.Result.Metadata.ModelTruncated, Target: f.Result.Metadata.Target,
		IdempotencyKey: f.Result.Metadata.IdempotencyKey, Result: f.Result.ModelContent, Descriptor: d.Descriptor,
	}
}

func boundedToolErrorDiagnostic(err error) string {
	diag := "tool execution failed"
	if err != nil {
		if v := strings.TrimSpace(strings.ToValidUTF8(err.Error(), "\uFFFD")); v != "" {
			diag = v
		}
	}
	if len(diag) <= maxToolErrorDiagnosticBytes {
		return diag
	}
	const suffix = "\n[tool error diagnostic truncated]"
	end := maxToolErrorDiagnosticBytes - len(suffix)
	for end > 0 && !utf8.RuneStart(diag[end]) {
		end--
	}
	return strings.TrimSpace(diag[:end]) + suffix
}

func (m *OrchestratorMiddleware) acquireToolExecution(ctx context.Context, d agenttool.Decision) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if m == nil || m.executionGate == nil {
		return func() {}, nil
	}
	return m.executionGate.acquire(ctx, executionModeForTool(toolresult.ManifestForDefinition(d.ToolName, d.Descriptor)))
}

func (m *OrchestratorMiddleware) toolResultLimitBytes() int {
	if m == nil {
		return 0
	}
	return toolresult.NormalizeLimitBytes(m.cfg.ToolResultMaxBytes)
}

func (m *OrchestratorMiddleware) effectivePolicyKind() string {
	if m == nil {
		return ""
	}
	if strings.TrimSpace(m.cfg.PolicyKind) != "" {
		return m.cfg.PolicyKind
	}
	return m.cfg.AgentKind
}

func (m *OrchestratorMiddleware) buildToolDecision(ctx context.Context, toolCtx *agentmiddleware.ToolContext, args string) agenttool.Decision {
	name, declared := toolName(toolCtx), toolCtx != nil && toolCtx.Definition.Info != nil
	manifest := toolresult.UnknownManifest(name)
	if declared {
		manifest = toolresult.ManifestForDefinition(name, toolCtx.Definition.Descriptor)
	}
	var providerCallID, executionID, parentCallID string
	if toolCtx != nil {
		providerCallID, executionID, parentCallID = strings.TrimSpace(toolCtx.ProviderCallID), strings.TrimSpace(toolCtx.ExecutionID), strings.TrimSpace(toolCtx.ParentCallID)
	}
	if executionID == "" {
		executionID = agentexecution.ToolExecutionID(ctx, providerCallID)
	}
	d := agenttool.Decision{
		ToolName: manifest.Name, ProviderCallID: providerCallID, ExecutionID: executionID, ParentCallID: parentCallID,
		Source: manifest.Source, Capability: manifest.Capability, Action: "allowed",
		MutationScope: manifest.MutationScope, PostCheck: manifest.PostCheck,
		Target: toolresult.TargetFromArguments(args), ArgsBytes: len(args), Descriptor: manifest.ToolDescriptor,
	}
	switch {
	case m != nil && m.effectivePolicyKind() == agentrun.AgentKindInteractiveStory && isInteractiveStoryForbiddenMutation(toolCtx):
		d.Action, d.Reason = "blocked", interactiveStoryWriteToolBlockedMessage(name)
	case m != nil && m.cfg.EnforceToolSettings && !declared:
		d.Action, d.Reason = "blocked", fmt.Sprintf("[tool error] Tool %q has no explicit ToolDescriptor and was rejected before execution.", manifest.Name)
	case !toolAllowedByAccessMode(toolAccessModeFromContext(ctx), manifest.ToolDescriptor):
		mode := toolAccessModeFromContext(ctx)
		d.Action = "blocked"
		if mode == ToolAccessModePlanReadOnly {
			d.Reason = fmt.Sprintf("[tool error] Plan Mode is read-only and blocked tool %q (capability %q, mutation scope %s). Approve the plan or switch to Chat Mode before using it.", manifest.Name, manifest.Capability, manifest.MutationScope)
		} else {
			d.Reason = fmt.Sprintf("[tool error] Runtime access mode %q blocked tool %q (capability %q, mutation scope %s).", mode, manifest.Name, manifest.Capability, manifest.MutationScope)
		}
	case m != nil && m.cfg.EnforceToolSettings && manifest.Capability != "" && !config.AgentToolAllowed(m.cfg.ToolSettings, manifest.Capability):
		d.Action, d.Reason = "blocked", fmt.Sprintf("[tool error] Tool %q requires capability %s, which is disabled for this Agent. Use an authorized tool or ask the user to enable the capability in Agent Tools.", manifest.Name, manifest.Capability)
	}
	return d
}

// --- Model output & JSON argument safety ---

var incompleteFinishDescriptions = map[agentmodel.ModelFinishReasonClass]struct {
	reason, explanation string
	retryable           bool
}{
	agentmodel.ModelFinishReasonOutputLimit: {
		"model_output_token_limit",
		"The model reached its output-token limit, so the tool arguments are incomplete. Denova blocked execution with no side effects; retry with shorter arguments or split the task.",
		true,
	},
	agentmodel.ModelFinishReasonContextLimit: {
		"model_context_window_exceeded",
		"The model reached its context-window limit, so the tool arguments are incomplete. Denova blocked execution with no side effects; reduce the request or output limit before retrying.",
		true,
	},
	agentmodel.ModelFinishReasonContentFilter: {
		"model_output_interrupted_by_content_filter",
		"Content filtering interrupted the model response, so the tool arguments are incomplete. Denova blocked execution with no side effects.",
		false,
	},
}

func applyToolCallSafety(d agenttool.Decision, args string, outcome agentrun.LLMOutcome) agenttool.Decision {
	finish := strings.TrimSpace(outcome.FinishReason)
	if class := agentmodel.ClassifyModelFinishReason(finish); class.Incomplete() {
		incomplete := false
		d.ArgsComplete, d.ModelFinishReason = &incomplete, finish
		if d.Action != "blocked" {
			target := strings.TrimSpace(d.Target)
			if target == "" {
				target = "(unknown)"
			}
			info, ok := incompleteFinishDescriptions[class]
			if !ok {
				info.reason, info.retryable = "model_output_incomplete", true
				info.explanation = "The provider returned an incomplete model response, so the tool arguments may be incomplete. Denova blocked execution with no side effects; retry the model step."
			}
			d.Action = "blocked"
			d.Reason = fmt.Sprintf("[tool error]\ntype: incomplete_tool_arguments\ntool: %s\nreason: %s\nretryable: %t\nworkspace_mutated: false\nargs_complete: false\nargs_bytes: %d\nmodel_finish_reason: %s\ntarget: %s\n\n%s",
				d.ToolName, info.reason, info.retryable, d.ArgsBytes, finish, target, info.explanation)
		}
		return d
	}
	if d.Action != "blocked" {
		if err := agentcontext.ValidateToolArgumentsJSON(args); err != nil {
			incomplete := false
			d.ArgsComplete, d.ModelFinishReason, d.Action = &incomplete, finish, "blocked"
			eof := errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) || strings.Contains(strings.ToLower(err.Error()), "unexpected eof")
			if eof && strings.EqualFold(finish, "content_filter") && (d.MutationScope != agenttool.ToolMutationNone || d.Source == agenttool.ToolSourceWrite) {
				d.Reason = fmt.Sprintf("[tool error] Tool %q arguments were interrupted by content filtering and were not executed: %v", d.ToolName, err)
			} else {
				d.Reason = fmt.Sprintf("[tool error] Tool %q arguments are not a complete JSON object: %v. Fix the arguments and retry. (bytes=%d)", d.ToolName, err, len(args))
			}
		}
	}
	return d
}

// --- Workspace execution gate ---

type toolExecutionGate struct {
	init      sync.Once
	admission *semaphore.Weighted
}

type toolExecutionMode uint8

const (
	toolExecutionExclusive toolExecutionMode = iota
	toolExecutionParallelRead
	toolExecutionUncoordinated
)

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

func (g *toolExecutionGate) acquire(ctx context.Context, mode toolExecutionMode) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if g == nil || mode == toolExecutionUncoordinated {
		return func() {}, nil
	}
	weight := toolExecutionGateCapacity
	if mode == toolExecutionParallelRead {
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

func executionModeForTool(m toolresult.Manifest) toolExecutionMode {
	switch m.Execution {
	case agenttool.ToolExecutionChild, agenttool.ToolExecutionInteractiveWait:
		return toolExecutionUncoordinated
	case agenttool.ToolExecutionParallelRead:
		return toolExecutionParallelRead
	default:
		return toolExecutionExclusive
	}
}

// --- Receipt projection ---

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
	if err := json.Unmarshal(toolResultDomainPayload(res), &receipt); err != nil || receipt.ModuleStatus == nil {
		return
	}
	rec.DomainDiagnosticCount, rec.RetryModules = len(receipt.Diagnostics), append([]string(nil), receipt.RetryModules...)
	if receipt.Ready {
		rec.DomainStatus = "accepted"
		return
	}
	for _, s := range receipt.ModuleStatus {
		if s == "rejected" {
			rec.DomainStatus = "rejected"
			return
		}
	}
	rec.DomainStatus = "pending"
}

func applyToolMutationReceiptToExecutionRecord(rec *agenttool.ExecutionRecord, res agentschema.ToolResult) {
	if rec == nil {
		return
	}
	payload := string(toolResultDomainPayload(res))
	if r, ok := workspacefs.ParseToolReceipt(rec.ToolName, payload); ok {
		rec.Workspace, rec.ChangeGroupID, rec.ReviewThreadID, rec.ChangeSetID = r.Workspace, r.ChangeGroupID, r.ReviewThreadID, r.ChangeSetID
		rec.BaseRevision, rec.Revision, rec.ReviewStatus, rec.ApplyState = r.BaseRevision, r.Revision, r.ReviewStatus, r.ApplyState
		if rec.ApplyState == "" {
			rec.ApplyState = "applied"
		}
		rec.MutationReceiptSchema = agenttool.MutationReceiptWorkspaceChange
		if strings.TrimSpace(r.Path) != "" {
			rec.Target = r.Path
		}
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
	imgTarget := ""
	if ill, err := producttools.ParseChapterIllustrationResult(rec.ToolName, payload); err == nil && ill != nil {
		imgTarget = strings.TrimSpace(ill.ImagePath)
	} else if inter, err := producttools.ParseInteractiveImageResult(rec.ToolName, payload); err == nil && inter != nil {
		imgTarget = strings.TrimSpace(inter.ImagePath)
	} else {
		imgTarget = strings.TrimSpace(producttools.ParseGeneratedImageTarget(rec.ToolName, payload))
	}
	if imgTarget != "" {
		rec.Target, rec.MutationReceiptSchema = imgTarget, agenttool.MutationReceiptGeneratedImage
	}
}
