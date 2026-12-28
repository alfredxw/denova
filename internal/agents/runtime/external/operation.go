package external

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"sync"
	"time"

	"denova/config"
	agentattachment "denova/internal/agents/attachment"
	agentchat "denova/internal/agents/chat"
	agentrun "denova/internal/agents/run"
	externaljournal "denova/internal/agents/runtime/external/journal"
	"denova/internal/agents/session"
	agenttool "denova/internal/agents/tool"
	"denova/internal/agents/toolapproval"
	"denova/internal/agents/toolruntime"
	"denova/internal/i18n"
	"denova/internal/observability"

	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentschema "github.com/alfredxw/denova/agent/schema"
	sdktool "github.com/alfredxw/denova/agent/tool"
	publicresult "github.com/alfredxw/denova/agent/tool/result"
)

type preparedTool struct {
	definition sdktool.ToolDefinition
	snapshot   sdktool.ToolDefinitionSnapshot
}

type toolAttempt struct {
	call   ToolCall
	done   chan struct{}
	result ToolResult
	err    error
}

// Operation is one accepted external attempt. Wait runs at most once under the
// product task context, never an HTTP/SSE connection context.
type Operation struct {
	service         *Service
	request         StartRequest
	id, incarnation string
	receipt         agentrun.CommandReceipt
	replayed        bool
	definitions     map[string]preparedTool
	once            sync.Once
	outcome         agentrun.Outcome
	mu              sync.Mutex
	calls           map[string]*toolAttempt
	closed          bool
	workers         sync.WaitGroup
	runContext      context.Context
	mutations       []agenttool.Mutation
	usage           *agentschema.TokenUsage
	output          strings.Builder
	committedOutput int
}

func (op *Operation) key() string {
	return op.request.ProjectID + "\x00" + op.incarnation + "\x00" + op.id
}
func (op *Operation) Receipt() agentrun.CommandReceipt { return op.receipt }
func (op *Operation) Replayed() bool                   { return op.replayed }
func (op *Operation) ConsumedGuidance() int {
	op.mu.Lock()
	defer op.mu.Unlock()
	return op.request.GuidanceCount
}
func (op *Operation) addUsage(u *agentschema.TokenUsage) { op.usage = AddUsage(op.usage, u) }

func (op *Operation) Wait(ctx context.Context) agentrun.Outcome {
	op.once.Do(func() {
		if op.replayed {
			op.outcome = op.savedOutcome(ctx)
			return
		}
		defer func() {
			op.service.mu.Lock()
			delete(op.service.active, op.key())
			op.service.mu.Unlock()
		}()
		var result Result
		var runErr error
		var runtimeSession *RuntimeSession
		runCtx, cancel := context.WithCancel(ctx)
		op.mu.Lock()
		op.runContext = runCtx
		op.mu.Unlock()
		func() {
			defer func() {
				if v := recover(); v != nil {
					runErr = fmt.Errorf("external adapter panic: %v", v)
					slog.ErrorContext(ctx, "External adapter panicked", "operation_id", op.id, "error", runErr)
				}
			}()
			op.send(agentrun.Event{Type: "agent_cycle_started", Data: map[string]any{
				"id": op.id + "-output", "command_id": op.request.CommandID,
				"run_started_at": time.Now().UTC().Format(time.RFC3339Nano),
				"attachments":    agentattachment.Descriptors(op.request.Message.Attachments),
			}})
			if effect := op.request.InputCommitEffect; effect != nil {
				if runErr = effect.Apply(runCtx, agentrun.InputCommitEffectRequest{
					CommandID: op.request.CommandID, OperationID: op.id, Cycle: 1, Hash: op.request.Fingerprint,
				}); runErr != nil {
					return
				}
			}
			if rt := op.request.Runtime; rt != nil {
				var resp SessionResult
				resp, runErr = rt.Run(runCtx, SessionRequest{
					Key:      op.request.ProjectID + "/" + op.request.Session.ID + "/" + op.incarnation,
					Boundary: op.request.SourceBoundary, Input: op.request.Input, Prepare: op.prepareRuntimeInput,
				}, op)
				result, runtimeSession = resp.Result, resp.Session
			} else if input, err := op.prepareRuntimeInput(runCtx, op.request.Input, op.request.Adapter); err != nil {
				runErr = err
			} else {
				result, runErr = op.request.Adapter.Run(runCtx, input, op)
			}
			op.addUsage(result.Usage)
		}()
		if runtimeSession != nil {
			defer runtimeSession.Close()
		}
		op.mu.Lock()
		op.closed = true
		if (runErr != nil || ctx.Err() != nil) && op.output.Len() > 0 {
			result.Text = op.output.String()
		}
		if op.committedOutput > 0 {
			result.Text = op.output.String()[op.committedOutput:]
		}
		op.mu.Unlock()
		cancel()
		op.workers.Wait()

		status := externaljournal.Completed
		if runErr != nil {
			status = externaljournal.Failed
		}
		if ctx.Err() != nil {
			status, runErr = externaljournal.Cancelled, ctx.Err()
			if errors.Is(context.Cause(ctx), ErrSuspended) || errors.Is(context.Cause(ctx), ErrSteered) {
				status = externaljournal.Interrupted
			}
		}
		settled, err := op.close(context.WithoutCancel(ctx), status, result)
		if err != nil {
			runErr, settled = errors.Join(runErr, err), externaljournal.Interrupted
			slog.ErrorContext(ctx, "External operation settlement failed", "operation_id", op.id, "error", err)
		}
		op.outcome = projectOutcome(settled, result.Text, runErr)
		if settled == externaljournal.Completed && runtimeSession != nil && op.request.AfterCommit != nil {
			runtimeSession.EvaluationUsage = func(_ context.Context, usage *agentschema.TokenUsage) error {
				display := UsageDisplay(usage)
				display.RunID, display.AgentKind = op.id, op.request.ToolPolicy.AgentKind
				if err := op.request.Session.AppendDisplayEvent(display); err != nil {
					return err
				}
				op.emitDisplayEvent("token_usage", display)
				return nil
			}
			if err := op.request.AfterCommit(ctx, runtimeSession); err != nil {
				slog.ErrorContext(ctx, "External post-commit control failed", "operation_id", op.id, "error", err)
			}
		}
		if cb := op.request.OnMutationsVerified; cb != nil && len(op.mutations) > 0 {
			mutations := append([]agenttool.Mutation(nil), op.mutations...)
			cb(context.WithoutCancel(ctx), mutations, agenttool.VerifyPostRunMutations(op.request.BookService, mutations))
		}
		switch op.outcome.Status {
		case agentrun.OutcomeCompleted:
			op.send(agentrun.Event{Type: "done", Data: map[string]any{"content": result.Text}})
		case agentrun.OutcomeAborted:
			op.send(agentrun.NewAbortedEvent(agentrun.AbortReasonUserRequested))
		case agentrun.OutcomeFailed:
			op.emitError(FailureKey(op.outcome.Error), op.outcome.Error)
		case agentrun.OutcomeSuspended:
			op.emitError("agentRuntime.interrupted", op.outcome.Error)
		}
		if runtimeSession != nil && settled == externaljournal.Completed {
			if err := op.request.Session.ReadExternal(context.WithoutCancel(ctx), func(state session.ExternalState) error {
				return runtimeSession.Accept(ctx, fmt.Sprint(state.ContextCursor))
			}); err != nil {
				slog.WarnContext(ctx, "Runtime cache binding could not be saved", "operation_id", op.id, "error", err)
			}
		}
	})
	return op.outcome
}

func (op *Operation) Emit(event agentrun.Event) error {
	op.mu.Lock()
	defer op.mu.Unlock()
	if op.closed {
		return errors.New("external operation is closed")
	}
	switch event.Type {
	case "native_tool":
		return op.observeNative(event)
	case "chunk":
		op.output.WriteString(event.DataString("content"))
	case "thinking":
	case "todo_updated":
		if observe := op.request.ObservePlan; observe != nil {
			if err := observe(op.runContext, event); err != nil {
				return err
			}
		}
		display, err := PlanDisplay(event)
		if err != nil {
			return err
		}
		display.RunID = op.id
		if err := op.request.Session.AppendDisplayEvent(display); err != nil {
			return err
		}
	case "context_compaction":
		if display, ok := CompactionDisplay(event); ok {
			display.RunID = op.id
			if err := op.request.Session.AppendDisplayEvent(display); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("unsupported external adapter event %q", event.Type)
	}
	op.send(event)
	return nil
}

func (op *Operation) PrepareSteer(ctx context.Context, guidance Guidance) (PreparedSteer, error) {
	if op.request.PrepareGuidance == nil {
		return PreparedSteer{}, errors.New("external operation has no product input preparer")
	}
	prepared, err := op.request.PrepareGuidance(ctx, guidance.Request)
	if err != nil {
		return PreparedSteer{}, err
	}
	input, err := op.media().Prepare(ctx, Input{Text: prepared.Input.Text, Attachments: prepared.Input.Attachments}, op.request.ProviderInputMaxBytes)
	if err != nil {
		return PreparedSteer{}, err
	}
	return PreparedSteer{Input: input, Commit: func(ctx context.Context) error {
		var output string
		var outputEnd int
		if guidance.StartsNewReply {
			op.mu.Lock()
			outputEnd = op.output.Len()
			output = op.output.String()[op.committedOutput:outputEnd]
			op.mu.Unlock()
		}
		priorMessageID := ""
		err := op.request.Session.UpdateExternal(ctx, op.request.Revision, func(state session.ExternalState) (session.ExternalTransaction, error) {
			priorMessageID = ""
			if _, err := op.owned(state); err != nil {
				return session.ExternalTransaction{}, err
			}
			rec, err := externaljournal.NewRecord(externaljournal.GuidanceDelivered, op.id, op.request.Revision,
				externaljournal.DeliveredGuidance{CommandID: guidance.Request.CommandID, MessageID: prepared.Metadata.MessageID, Count: guidance.Count})
			change := session.ExternalTransaction{Records: []externaljournal.Record{rec}, Message: &prepared.Message, Metadata: prepared.Metadata}
			if output != "" {
				priorMessageID = fmt.Sprintf("%s-output-before-%d", op.id, guidance.Count)
				change.PriorOutput = &session.ExternalPriorOutput{
					Text: output, Metadata: session.MessageMetadata{
						MessageID: priorMessageID, RunID: op.id, AgentOperationID: op.id,
						AgentCommandID: op.request.CommandID, AgentCycle: 1, AgentKind: state.Config.AgentKind,
					},
				}
			}
			return change, err
		})
		if err != nil {
			return err
		}
		op.mu.Lock()
		op.request.GuidanceCount = guidance.Count
		if guidance.StartsNewReply {
			op.committedOutput = outputEnd
		}
		op.request.Input.Attachments = append(op.request.Input.Attachments, prepared.Input.Attachments...)
		op.mu.Unlock()
		if priorMessageID != "" {
			op.send(agentrun.Event{Type: "agent_output_committed", Data: map[string]any{"message_id": priorMessageID, "agent_cycle": 1}})
		}
		if guidance.StartsNewReply && !prepared.Metadata.ContextOnly {
			op.send(agentrun.Event{Type: "agent_guidance_delivered", Data: map[string]any{
				"id": prepared.Metadata.MessageID, "message": cmp.Or(prepared.Metadata.DisplayContent, prepared.Message.Content),
				"attachments": agentattachment.Descriptors(prepared.Message.Attachments), "user_references": prepared.Metadata.UserReferences,
			}})
		}
		return nil
	}}, nil
}

func (op *Operation) send(event agentrun.Event) {
	if op.request.Emit == nil {
		return
	}
	if src, ok := event.Data.(map[string]any); ok {
		data := maps.Clone(src)
		data["run_id"], data["operation_id"], data["cycle"] = op.id, op.id, 1
		event.Data = data
	}
	op.request.Emit(event)
}

func (op *Operation) emitError(key string, err error) {
	op.send(agentrun.Event{Type: "error", Data: map[string]any{
		"error_key": key, "message": i18n.New(op.request.Locale).T(key),
		"details": map[string]any{"detail": observability.ErrorCause(err)}, "run_id": op.id,
	}})
}

func (op *Operation) emitDisplayEvent(eventType string, display session.DisplayEvent) {
	body, _ := json.Marshal(display)
	data, _ := DecodeJSON[map[string]any](body)
	op.send(agentrun.Event{Type: eventType, Data: data})
}

func (op *Operation) close(ctx context.Context, target externaljournal.Status, result Result) (externaljournal.Status, error) {
	status, committedMessageID := target, ""
	var wake []string
	var usageEvent *session.DisplayEvent
	err := op.request.Session.UpdateExternal(ctx, op.request.Revision, func(state session.ExternalState) (session.ExternalTransaction, error) {
		wake, committedMessageID, status = nil, "", target
		current, err := op.owned(state)
		if err != nil {
			return session.ExternalTransaction{}, err
		}
		if current.Status != externaljournal.Running {
			return session.ExternalTransaction{}, errors.New("external operation was already settled")
		}
		var records []externaljournal.Record
		for execID, tool := range current.Tools {
			if tool.Finished != nil {
				continue
			}
			if tool.Name == "ask" && target == externaljournal.Cancelled {
				reason := agentrun.AbortReasonUserRequested
				_, body, err := buildAskResolution(ctx, state, execID, tool.Started, nil, &reason)
				if err != nil {
					return session.ExternalTransaction{}, err
				}
				rec, err := externaljournal.NewRecord(externaljournal.ToolFinished, op.id, op.request.Revision, externaljournal.FinishedTool{ExecutionID: execID, Success: true, Result: string(body)})
				if err != nil {
					return session.ExternalTransaction{}, err
				}
				records = append(records, rec)
				wake = append(wake, askWaitKey(op.request.ProjectID, op.incarnation, op.id, execID))
			} else {
				status = externaljournal.Interrupted
			}
		}
		messageID, tx := "", session.ExternalTransaction{}
		if status == externaljournal.Completed || result.Text != "" {
			messageID = op.id + "-output"
			tx.Message = &agentschema.Message{Role: agentschema.Assistant, Content: result.Text}
			tx.Metadata = session.MessageMetadata{MessageID: messageID, RunID: op.id, AgentOperationID: op.id, AgentCommandID: op.request.CommandID, AgentCycle: 1, AgentKind: state.Config.AgentKind}
			if status == externaljournal.Completed && result.Text != "" {
				committedMessageID = messageID
			}
		}
		code := map[externaljournal.Status]string{externaljournal.Failed: "agentRuntime.operationFailed", externaljournal.Interrupted: "agentRuntime.interrupted"}[status]
		rec, err := externaljournal.NewRecord(externaljournal.OperationClosed, op.id, op.request.Revision, externaljournal.Closed{
			Status: status, MessageID: messageID, ErrorCode: code, AgentKind: state.Config.AgentKind, Usage: op.usage,
		})
		if err == nil {
			usageEvent, err = session.ExternalUsageDisplay(rec)
		}
		tx.Records = append(records, rec)
		return tx, err
	})
	if err == nil {
		if committedMessageID != "" {
			op.send(agentrun.Event{Type: "agent_output_committed", Data: map[string]any{"message_id": committedMessageID, "agent_cycle": 1}})
		}
		if usageEvent != nil {
			op.emitDisplayEvent("token_usage", *usageEvent)
		}
		for _, key := range wake {
			op.service.Interactions.notify(key)
		}
	}
	return status, err
}

func (op *Operation) owned(state session.ExternalState) (*externaljournal.Operation, error) {
	current := state.Projection.Operations[op.id]
	if state.Incarnation != op.incarnation || current == nil || current.ConfigRevision != op.request.Revision {
		return nil, errors.New("external operation source is no longer current")
	}
	return current, nil
}

func (op *Operation) savedOutcome(ctx context.Context) agentrun.Outcome {
	status := externaljournal.Interrupted
	err := op.request.Session.ReadExternal(ctx, func(state session.ExternalState) error {
		if current, err := op.owned(state); err != nil {
			return err
		} else {
			status = current.Status
			return nil
		}
	})
	return projectOutcome(status, "", err)
}

func projectOutcome(status externaljournal.Status, content string, err error) agentrun.Outcome {
	switch status {
	case externaljournal.Completed:
		return agentrun.NewOutcome(agentrun.OutcomeCompleted, err, "", content, "")
	case externaljournal.Cancelled:
		return agentrun.NewOutcome(agentrun.OutcomeAborted, err, agentrun.AbortReasonUserRequested, "", "")
	case externaljournal.Failed:
		return agentrun.NewOutcome(agentrun.OutcomeFailed, err, "agentRuntime.operationFailed", "", "")
	case externaljournal.Running, externaljournal.Interrupted:
		return agentrun.NewOutcome(agentrun.OutcomeSuspended, err, "agentRuntime.interrupted", "", "")
	default:
		return agentrun.NewOutcome(agentrun.OutcomeFailed, fmt.Errorf("invalid external outcome %q", status), "agentRuntime.operationFailed", "", "")
	}
}

func prepareTools(ctx context.Context, definitions []sdktool.ToolDefinition) (map[string]preparedTool, []Tool, error) {
	prepared, wire := make(map[string]preparedTool, len(definitions)), make([]Tool, 0, len(definitions))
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
		prepared[info.Name] = preparedTool{definition: def, snapshot: sdktool.ToolDefinitionSnapshot{Info: info, Descriptor: def.Descriptor}}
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
		if question, err = externaljournal.QuestionRequest(execID, call.Arguments); err != nil {
			return ToolResult{Text: "Invalid question: " + err.Error()}, nil
		}
	}
	recovery := map[sdktool.ToolRecoveryClass]externaljournal.Recovery{
		sdktool.ToolRecoveryReadOnly: externaljournal.ReadOnly, sdktool.ToolRecoveryReconcilable: externaljournal.ReceiptVerifiable,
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
	ctx = sdktool.ContextWithToolArtifactBackend(ctx, op.request.Session.ToolArtifactStore())
	identity := toolruntime.HostToolIdentity{OperationID: op.id, ExecutionID: execID, ProviderCallID: call.ID, SessionID: op.request.Session.ID, ReviewThreadID: op.request.ReviewThreadID}

	var result agentschema.ToolResult
	var callErr error
	var invocation toolruntime.HostToolInvocation
	normalizedCall, normErr := NormalizeHostToolCall(tool.snapshot.Info, call)
	if normErr != nil {
		result = sdktool.ToolErrorResult("Invalid tool arguments: "+normErr.Error(), i18n.New(op.request.Locale).T("agentRuntime.toolNotExecuted"))
	} else {
		executionCall, artifactPath := ProjectArtifactRead(ctx, op.request.Session.ToolArtifactStore(), normalizedCall)
		if reason := op.hostPermissionError(executionCall, tool, artifactPath); reason != "" {
			result = sdktool.ToolErrorResult(reason, i18n.New(op.request.Locale).T("agentRuntime.toolPermissionDenied", "tool", call.Name))
		} else {
			outcome, err := toolruntime.InvokeHostTool(ctx, op.request.ToolPolicy, identity, tool.definition, string(executionCall.Arguments))
			result, invocation, callErr = outcome.Result, outcome.Invocation, err
		}
	}
	if callErr != nil {
		if invocation == toolruntime.HostToolNotInvoked {
			result = sdktool.ToolErrorResult("Tool execution did not start. No tool side effects occurred.", i18n.New(op.request.Locale).T("agentRuntime.toolNotExecuted"))
		} else if tool.definition.Descriptor.MutationScope != sdktool.ToolMutationNone && len(result.Details) == 0 && len(result.Effects) == 0 {
			return ToolResult{}, callErr
		}
		if result.ModelContent == "" {
			result = sdktool.ToolErrorResult("Tool execution was interrupted.", "Tool execution was interrupted.")
		}
	}
	settleCtx := context.WithoutCancel(ctx)
	processed, err := publicresult.Standard(publicresult.Policy{MaxBytes: op.request.ToolPolicy.ToolResultMaxBytes}).Process(settleCtx, publicresult.ToolResultProcessRequest{
		ToolName: call.Name, Arguments: string(call.Arguments), ExecutionID: execID, ProviderCallID: call.ID, Definition: tool.snapshot, Result: result,
	})
	if err != nil {
		return ToolResult{}, err
	}
	if processed, err = sdktool.NormalizeToolResult(processed, tool.definition.Descriptor); err != nil {
		return ToolResult{}, err
	}
	finished := externaljournal.FinishedTool{
		ExecutionID: execID, Success: !processed.IsError(), Result: processed.ModelContent,
		Receipt: &externaljournal.ToolReceipt{Details: processed.Details, Effects: processed.Effects, Artifacts: processed.Artifacts, Attachments: processed.Attachments},
	}
	if err := op.transition(settleCtx, externaljournal.ToolFinished, finished); err != nil {
		return ToolResult{}, err
	}
	if mutations, err := decodeMutations(processed.Effects); err != nil {
		return ToolResult{}, err
	} else if len(mutations) > 0 {
		op.mu.Lock()
		op.mutations = append(op.mutations, mutations...)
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
	images, err := op.media().ResolveToolImages(settleCtx, processed.Attachments)
	if err != nil {
		return ToolResult{}, err
	}
	return ToolResult{Text: finished.Result, Success: finished.Success, Images: images}, callErr
}

// NormalizeHostToolCall validates and canonicalizes external tool arguments once
// so permission checks and tool execution observe the exact same JSON payload.
func NormalizeHostToolCall(info *agentschema.ToolInfo, call ToolCall) (ToolCall, error) {
	raw := strings.TrimSpace(string(call.Arguments))
	if raw == "" {
		raw = "{}"
	}
	normalized, err := sdktool.NormalizeToolArguments(info, raw)
	if err != nil {
		return ToolCall{}, err
	}
	call.Arguments = json.RawMessage(normalized)
	return call, nil
}

// ProjectArtifactRead rewrites a canonical read call targeting a session tool
// artifact URI into its resolved runtime path so both authorization and
// execution treat it as an explicit session artifact read.
func ProjectArtifactRead(ctx context.Context, store sdktool.ToolArtifactStore, call ToolCall) (ToolCall, string) {
	resolver, ok := store.(sdktool.ToolArtifactPathResolver)
	if call.Name != "read" || !ok {
		return call, ""
	}
	args, err := DecodeJSON[map[string]json.RawMessage](call.Arguments)
	if err != nil {
		return call, ""
	}
	path, err := DecodeJSON[string](args["path"])
	if err != nil {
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

// HostPermissionError enforces host-side execution boundaries for external
// runtimes: Codex enforces its configured sandbox mode across all host tools,
// while all other external runtimes keep host filesystem reads confined to the
// current Project, explicit attachments, session tool artifacts, and read-only
// resource URIs.
func HostPermissionError(selection config.RuntimeSelection, projectID, workspace string, call ToolCall, descriptor sdktool.ToolDescriptor, files []agentschema.Attachment) string {
	if descriptor.Capability == "todo" && descriptor.MutationScope == sdktool.ToolMutationSession {
		return ""
	}
	attachments := make([]string, len(files))
	for i, f := range files {
		attachments[i] = cmp.Or(f.RuntimePath, f.Path)
	}
	if selection.Kind == config.RuntimeCodex {
		sandbox := config.CodexWorkspaceWrite
		if selection.Codex != nil {
			sandbox = selection.Codex.EffectiveSandbox()
		}
		mode := cmp.Or(map[config.CodexSandbox]config.AgentApprovalMode{
			config.CodexFullAccess: config.AgentApprovalFullAccess,
			config.CodexReadOnly:   config.AgentApprovalAsk,
		}[sandbox], config.AgentApprovalWrite)
		decision := toolapproval.Evaluate(toolapproval.Request{
			Mode: mode, ProjectID: projectID, Workspace: workspace,
			ToolName: call.Name, Arguments: string(call.Arguments), Descriptor: descriptor, AttachmentPaths: attachments,
		})
		denied := decision.Action != toolapproval.ActionAllow
		if sandbox == config.CodexReadOnly {
			if descriptor.Source == sdktool.ToolSourceShell {
				denied = denied || decision.Risk != toolapproval.RiskLow
			} else {
				denied = denied || descriptor.MutationScope != sdktool.ToolMutationNone
			}
		}
		if !denied {
			return ""
		}
		slog.Info("External host tool blocked by execution permissions", "project_id", projectID, "tool", call.Name, "sandbox", sandbox, "rule", decision.RuleID)
		return fmt.Sprintf("Tool %s is blocked by the selected %s execution permissions (rule: %s). The user can change permissions in the conversation before retrying.", call.Name, sandbox, decision.RuleID)
	}
	if descriptor.Capability != config.AgentToolFilesystemRead {
		return ""
	}
	decision := toolapproval.Evaluate(toolapproval.Request{
		Mode: config.AgentApprovalWrite, ProjectID: projectID, Workspace: workspace,
		ToolName: call.Name, Arguments: string(call.Arguments), Descriptor: descriptor, AttachmentPaths: attachments,
	})
	if decision.Action == toolapproval.ActionAllow {
		return ""
	}
	runtimeLabel := cmp.Or(string(selection.Kind), "external runtime")
	slog.Info("External host tool blocked by workspace read boundary", "project_id", projectID, "runtime", runtimeLabel, "tool", call.Name, "rule", decision.RuleID)
	return fmt.Sprintf("Tool %s is blocked outside the current Project boundary for %s (rule: %s). Only Project files, explicitly attached files, session tool artifacts, and read-only resource URIs are accessible via the host read tool.", call.Name, runtimeLabel, decision.RuleID)
}
