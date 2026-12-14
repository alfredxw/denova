package external

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"denova/config"
	agentchat "denova/internal/agents/chat"
	agentrun "denova/internal/agents/run"
	externaljournal "denova/internal/agents/runtime/external/journal"
	"denova/internal/agents/session"
	"denova/internal/agents/toolapproval"
	"denova/internal/agents/toolruntime"
	"denova/internal/i18n"

	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
	publicresult "github.com/alfredxw/denova/agent/tool/result"
)

type preparedTool struct {
	definition agenttool.ToolDefinition
	snapshot   agenttool.ToolDefinitionSnapshot
}

type toolAttempt struct {
	call   ToolCall
	done   chan struct{}
	result ToolResult
	err    error
}

func prepareTools(ctx context.Context, definitions []agenttool.ToolDefinition) (map[string]preparedTool, []Tool, error) {
	prepared := make(map[string]preparedTool, len(definitions))
	wire := make([]Tool, 0, len(definitions))
	for _, def := range definitions {
		if err := def.Validate(ctx); err != nil {
			return nil, nil, err
		}
		info, err := def.Tool.Info(ctx)
		if err != nil {
			return nil, nil, err
		}
		if _, exists := prepared[info.Name]; exists {
			return nil, nil, fmt.Errorf("duplicate external host tool %q", info.Name)
		}
		schema, err := info.ToJSONSchema()
		if err != nil {
			return nil, nil, err
		}
		body, err := json.Marshal(schema)
		if err != nil {
			return nil, nil, err
		}
		prepared[info.Name] = preparedTool{definition: def, snapshot: agenttool.ToolDefinitionSnapshot{Info: info, Descriptor: def.Descriptor}}
		wire = append(wire, Tool{Name: info.Name, Description: info.Desc, Schema: body})
	}
	if _, exists := prepared["ask"]; !exists {
		return nil, nil, errors.New("external product contract requires the ask tool")
	}
	return prepared, wire, nil
}

func (op *Operation) CallTool(ctx context.Context, call ToolCall) (ToolResult, error) {
	if call.ID == "" || len(call.ID) > 4096 || len(call.Arguments) > 4<<20 || !json.Valid(call.Arguments) {
		return ToolResult{Text: "Invalid host tool call."}, nil
	}
	def, found := op.definitions[call.Name]
	if !found {
		return ToolResult{Text: "Unknown host tool."}, nil
	}
	op.mu.Lock()
	if op.closed {
		op.mu.Unlock()
		return ToolResult{}, errors.New("external operation is closed")
	}
	if prior := op.calls[call.ID]; prior != nil {
		op.mu.Unlock()
		if prior.call.Name != call.Name || !bytes.Equal(prior.call.Arguments, call.Arguments) {
			return ToolResult{}, errors.New("provider call ID was reused with different arguments")
		}
		select {
		case <-ctx.Done():
			return ToolResult{}, ctx.Err()
		case <-prior.done:
			return prior.result, prior.err
		}
	}
	if op.calls == nil {
		op.calls = map[string]*toolAttempt{}
	}
	attempt := &toolAttempt{call: call, done: make(chan struct{})}
	op.calls[call.ID] = attempt
	op.workers.Add(1)
	runContext := op.runContext
	op.mu.Unlock()
	defer op.workers.Done()
	if runContext == nil {
		attempt.err = errors.New("external operation has not started")
		close(attempt.done)
		return ToolResult{}, attempt.err
	}
	callCtx, cancel := context.WithCancel(ctx)
	defer context.AfterFunc(runContext, cancel)()
	defer cancel()
	func() {
		defer close(attempt.done)
		defer func() {
			if v := recover(); v != nil {
				attempt.err = fmt.Errorf("host tool panic: %v", v)
			}
		}()
		attempt.result, attempt.err = op.invoke(callCtx, call, def)
	}()
	return attempt.result, attempt.err
}

func (op *Operation) invoke(ctx context.Context, call ToolCall, tool preparedTool) (ToolResult, error) {
	digest := sha256.Sum256([]byte(call.ID))
	execID := op.id + "-" + hex.EncodeToString(digest[:])
	var question agentinteraction.InteractionRequest
	if call.Name == "ask" {
		var err error
		if question, err = QuestionRequest(execID, call.Arguments); err != nil {
			return ToolResult{Text: "Invalid question: " + err.Error()}, nil
		}
	}
	recovery := map[agenttool.ToolRecoveryClass]externaljournal.Recovery{
		agenttool.ToolRecoveryReadOnly:     externaljournal.ReadOnly,
		agenttool.ToolRecoveryReconcilable: externaljournal.ReceiptVerifiable,
	}[tool.definition.Descriptor.Recovery]
	if recovery == "" {
		recovery = externaljournal.NonReplayable
	}
	if err := op.transition(ctx, externaljournal.ToolStarted, externaljournal.StartedTool{
		ExecutionID: execID, AgentKind: op.request.ToolPolicy.AgentKind, Tool: call.Name, Arguments: call.Arguments, Recovery: recovery,
	}); err != nil {
		return ToolResult{}, err
	}
	if call.Name == "ask" {
		pending := agentchat.ProjectPendingInteraction(question, agentrun.RuntimeStatus{ActiveCommandID: agentrun.CommandID(op.request.CommandID), ActiveOperation: agentrun.OperationID(op.id)})
		pending.ToolCallID, pending.AgentKind = execID, op.request.ToolPolicy.AgentKind
		op.send(agentrun.Event{Type: "ask_pending", Data: pending})
		answer, err := op.service.Interactions.Wait(ctx, op.request.ProjectID, op.request.Session, op.id, execID)
		if err != nil && errors.Is(context.Cause(ctx), ErrInteractionWithdrawn) {
			reason := "runtime_withdrawn"
			if answer, err = op.service.Interactions.Resolve(context.WithoutCancel(ctx), op.request.ProjectID, op.request.Session, question.ID, nil, &reason); errors.Is(err, ErrAskConflict) {
				answer, err = op.service.Interactions.Wait(context.WithoutCancel(ctx), op.request.ProjectID, op.request.Session, op.id, execID)
			}
		}
		if err != nil {
			return ToolResult{}, err
		}
		body, err := json.Marshal(answer)
		if err != nil {
			return ToolResult{}, err
		}
		op.send(agentrun.Event{Type: "ask_resolved", Data: answer})
		return ToolResult{Text: string(body), Success: true}, nil
	}
	op.send(agentrun.Event{Type: "tool_call", Data: map[string]any{"id": execID, "name": call.Name, "args": string(call.Arguments), "run_id": op.id, "tool_presentation": tool.definition.Descriptor.Presentation}})
	ctx = agenttool.ContextWithToolArtifactBackend(ctx, op.request.Session.ToolArtifactStore())
	identity := toolruntime.HostToolIdentity{OperationID: op.id, ExecutionID: execID, ProviderCallID: call.ID, SessionID: op.request.Session.ID, ReviewThreadID: op.request.ReviewThreadID}

	var result agentschema.ToolResult
	var callErr error
	var invocation toolruntime.HostToolInvocation
	executionCall, artifactPath := op.projectArtifactRead(ctx, call)
	if reason := op.hostPermissionError(executionCall, tool, artifactPath); reason != "" {
		result = agenttool.ToolErrorResult(reason, i18n.New(op.request.Locale).T("agentRuntime.toolPermissionDenied", "tool", call.Name))
	} else {
		outcome, err := toolruntime.InvokeHostTool(ctx, op.request.ToolPolicy, identity, tool.definition, string(executionCall.Arguments))
		result, invocation, callErr = outcome.Result, outcome.Invocation, err
	}
	if callErr != nil {
		if invocation == toolruntime.HostToolNotInvoked {
			result = agenttool.ToolErrorResult("Tool execution did not start. No tool side effects occurred.", i18n.New(op.request.Locale).T("agentRuntime.toolNotExecuted"))
		} else if tool.definition.Descriptor.MutationScope != agenttool.ToolMutationNone && len(result.Details) == 0 && len(result.Effects) == 0 {
			return ToolResult{}, callErr
		}
		if result.ModelContent == "" {
			result = agenttool.ToolErrorResult("Tool execution was interrupted.", "Tool execution was interrupted.")
		}
	}
	settleCtx := context.WithoutCancel(ctx)
	processed, err := publicresult.Standard(publicresult.Policy{MaxBytes: op.request.ToolPolicy.ToolResultMaxBytes}).Process(settleCtx, publicresult.ToolResultProcessRequest{
		ToolName: call.Name, Arguments: string(call.Arguments), ExecutionID: execID, ProviderCallID: call.ID, Definition: tool.snapshot, Result: result,
	})
	if err != nil {
		return ToolResult{}, err
	}
	if processed, err = agenttool.NormalizeToolResult(processed, tool.definition.Descriptor); err != nil {
		return ToolResult{}, err
	}
	finished := externaljournal.FinishedTool{
		ExecutionID: execID, Success: !processed.IsError(), Result: processed.ModelContent,
		Receipt: &externaljournal.ToolReceipt{Details: processed.Details, Effects: processed.Effects, Artifacts: processed.Artifacts, Attachments: processed.Attachments},
	}
	if err := op.transition(settleCtx, externaljournal.ToolFinished, finished); err != nil {
		return ToolResult{}, err
	}
	for _, effect := range processed.Effects {
		if effect.Kind != toolruntime.AgentToolMutationEffectKind {
			continue
		}
		mutation, err := toolruntime.DecodeAgentToolMutationEffect(effect)
		if err != nil {
			return ToolResult{}, err
		}
		op.mu.Lock()
		op.mutations = append(op.mutations, mutation)
		op.mu.Unlock()
	}
	data := map[string]any{"id": execID, "name": call.Name, "content": processed.DisplayContent, "status": string(processed.Status), "run_id": op.id, "tool_presentation": tool.definition.Descriptor.Presentation}
	domainPayload := processed.ModelContent
	if len(processed.Details) != 0 && json.Valid(processed.Details) {
		domainPayload = string(processed.Details)
	}
	for _, warning := range agentchat.ProjectToolResult(op.request.ProjectID, call.Name, domainPayload, data, op.send) {
		slog.WarnContext(ctx, "[external-runtime] project ToolResult display data failed", "tool", call.Name, "error", warning)
	}
	op.send(agentrun.Event{Type: "tool_result", Data: data})
	images, err := projectToolImages(settleCtx, op.request.Session, processed.Attachments)
	if err != nil {
		return ToolResult{}, err
	}
	return ToolResult{Text: finished.Result, Success: finished.Success, Images: images}, callErr
}

func (op *Operation) projectArtifactRead(ctx context.Context, call ToolCall) (ToolCall, string) {
	resolver, ok := op.request.Session.ToolArtifactStore().(agenttool.ToolArtifactPathResolver)
	if call.Name != "read" || !ok {
		return call, ""
	}
	var args map[string]json.RawMessage
	var path string
	if json.Unmarshal(call.Arguments, &args) != nil || json.Unmarshal(args["path"], &path) != nil {
		return call, ""
	}
	resolved, err := resolver.ResolveToolArtifactPath(ctx, path)
	if err != nil {
		return call, ""
	}
	args["path"], _ = json.Marshal(resolved)
	call.Arguments, _ = json.Marshal(args)
	return call, resolved
}

func (op *Operation) transition(ctx context.Context, kind externaljournal.Kind, data any) error {
	rec, err := externaljournal.NewRecord(kind, op.id, op.request.Revision, data)
	if err != nil {
		return err
	}
	return op.request.Session.UpdateExternal(ctx, op.request.Revision, func(state session.ExternalState) (session.ExternalTransaction, error) {
		_, err := op.owned(state)
		return session.ExternalTransaction{Records: []externaljournal.Record{rec}}, err
	})
}

func (op *Operation) hostPermissionError(call ToolCall, tool preparedTool, artifactPath string) string {
	op.mu.Lock()
	files := append([]agentschema.Attachment(nil), op.request.Input.Attachments...)
	op.mu.Unlock()
	if artifactPath != "" {
		files = append(files, agentschema.Attachment{RuntimePath: artifactPath})
	}
	return HostPermissionError(op.request.Input.Selection, op.request.ProjectID, op.request.ToolPolicy.Workspace, call, tool.definition.Descriptor, files)
}

func HostPermissionError(selection config.RuntimeSelection, projectID, workspace string, call ToolCall, descriptor agenttool.ToolDescriptor, files []agentschema.Attachment) string {
	if selection.Kind != config.RuntimeCodex || selection.Codex == nil || (descriptor.Capability == "todo" && descriptor.MutationScope == agenttool.ToolMutationSession) {
		return ""
	}
	sandbox := selection.Codex.EffectiveSandbox()
	mode := map[config.CodexSandbox]config.AgentApprovalMode{config.CodexFullAccess: config.AgentApprovalFullAccess, config.CodexReadOnly: config.AgentApprovalAsk}[sandbox]
	if mode == "" {
		mode = config.AgentApprovalWrite
	}
	attachments := make([]string, 0, len(files))
	for _, f := range files {
		if f.RuntimePath != "" {
			attachments = append(attachments, f.RuntimePath)
		} else {
			attachments = append(attachments, f.Path)
		}
	}
	decision := toolapproval.Evaluate(toolapproval.Request{
		Mode: mode, ProjectID: projectID, Workspace: workspace,
		ToolName: call.Name, Arguments: string(call.Arguments), Descriptor: descriptor, AttachmentPaths: attachments,
	})
	denied := decision.Action != toolapproval.ActionAllow
	if sandbox == config.CodexReadOnly {
		if descriptor.Source == agenttool.ToolSourceShell {
			denied = denied || decision.Risk != toolapproval.RiskLow
		} else {
			denied = denied || descriptor.MutationScope != agenttool.ToolMutationNone
		}
	}
	if !denied {
		return ""
	}
	slog.Info("External host tool blocked by execution permissions", "project_id", projectID, "tool", call.Name, "sandbox", sandbox, "rule", decision.RuleID)
	return fmt.Sprintf("Tool %s is blocked by the selected %s execution permissions (rule: %s). The user can change permissions in the conversation before retrying.", call.Name, sandbox, decision.RuleID)
}
