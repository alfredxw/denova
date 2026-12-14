package external

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"sync"
	"time"

	agentattachment "denova/internal/agents/attachment"
	agentrun "denova/internal/agents/run"
	externaljournal "denova/internal/agents/runtime/external/journal"
	"denova/internal/agents/session"
	agenttool "denova/internal/agents/tool"
	"denova/internal/i18n"
	"denova/internal/observability"

	agentschema "github.com/alfredxw/denova/agent/schema"
)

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
			} else if input, err := op.prepareHistory(runCtx); err != nil {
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
	if event.Type == "native_tool" {
		return op.observeNative(event)
	}
	if event.Type != "chunk" && event.Type != "thinking" && event.Type != "context_compaction" && event.Type != "todo_updated" {
		return fmt.Errorf("unsupported external adapter event %q", event.Type)
	}
	if event.Type == "chunk" {
		op.output.WriteString(event.DataString("content"))
	}
	if event.Type == "todo_updated" {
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
	}
	if display, ok := CompactionDisplay(event); ok {
		display.RunID = op.id
		if err := op.request.Session.AppendDisplayEvent(display); err != nil {
			return err
		}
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
	input, err := op.projectMedia(ctx, Input{Text: prepared.Input.Text, Attachments: prepared.Input.Attachments})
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
			msg := prepared.Metadata.DisplayContent
			if msg == "" {
				msg = prepared.Message.Content
			}
			op.send(agentrun.Event{Type: "agent_guidance_delivered", Data: map[string]any{
				"id": prepared.Metadata.MessageID, "message": msg,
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
	var data map[string]any
	_ = json.Unmarshal(body, &data)
	op.send(agentrun.Event{Type: eventType, Data: data})
}

func (op *Operation) close(ctx context.Context, target externaljournal.Status, result Result) (externaljournal.Status, error) {
	status := target
	var wake []string
	var usageEvent *session.DisplayEvent
	committedMessageID := ""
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
		messageID := ""
		tx := session.ExternalTransaction{}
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

func (op *Operation) addUsage(usage *agentschema.TokenUsage) { op.usage = AddUsage(op.usage, usage) }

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
		current, err := op.owned(state)
		if err == nil {
			status = current.Status
		}
		return err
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
	}
	return agentrun.NewOutcome(agentrun.OutcomeFailed, fmt.Errorf("invalid external outcome %q", status), "agentRuntime.operationFailed", "", "")
}
