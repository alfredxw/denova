package builtin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/alfredxw/denova/agent"
	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

var (
	ErrTaskCapacityExceeded = errors.New("task capacity exceeded")
	ErrTaskInvalidInput     = errors.New("invalid task input")
	ErrTaskNotFound         = errors.New("task target was not found")
	ErrTaskInvalidState     = errors.New("task target is not in a valid state for this action")
	ErrAgentResultTooLarge  = errors.New("agent result exceeds the configured context budget; request fewer targets or use a file artifact")
)

const (
	DefaultTaskAgentName = "general-purpose"
	maxAgentErrorBytes   = 512
)

type TaskRef struct {
	Agent   string `json:"agent,omitempty" jsonschema_description:"Delegated Agent name returned by send delegate."`
	Session string `json:"session,omitempty" jsonschema_description:"Child Session ID returned by send delegate."`
	Run     string `json:"run,omitempty" jsonschema_description:"Child Run ID returned by send delegate."`
}

type TaskRequest struct {
	Agent          string `json:"agent,omitempty" jsonschema_description:"Optional stable delegated Agent name from list_agents definitions. Omit it to use the built-in general-purpose Agent."`
	Prompt         string `json:"prompt,omitempty" jsonschema_description:"Self-contained goal, constraints, relevant references, expected output, and write scope."`
	IdempotencyKey string `json:"idempotency_key,omitempty" jsonschema_description:"Stable retry identity; omit to derive it from this tool execution."`
}

type Task struct {
	Ref     TaskRef                    `json:"ref"`
	Status  string                     `json:"status"`
	Reason  string                     `json:"reason,omitempty"`
	Output  string                     `json:"output,omitempty"`
	Receipt *agentevent.CommandReceipt `json:"receipt,omitempty"`
}

type TaskObservation struct {
	Task       Task        `json:"task"`
	Cursor     string      `json:"cursor,omitempty"`
	Output     string      `json:"output,omitempty"`
	Events     []TaskEvent `json:"events,omitempty"`
	Incomplete bool        `json:"incomplete,omitempty"`
}

type TaskWaitOutcome struct {
	Task  *Task
	Ready bool
	Err   error
}

type TaskEvent struct {
	Cursor string           `json:"cursor,omitempty"`
	Type   string           `json:"type"`
	Run    string           `json:"run,omitempty"`
	Text   string           `json:"text,omitempty"`
	Tool   string           `json:"tool,omitempty"`
	Event  agentevent.Event `json:"event"`
}

type TaskAgentInfo struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

type ListAgentsInput struct {
	Kind   string `json:"kind,omitempty" jsonschema:"enum=instances,enum=definitions" jsonschema_description:"Default instances: existing children in the caller's delegation scope. definitions lists types available for delegation."`
	Cursor string `json:"cursor,omitempty" jsonschema:"maxLength=8192" jsonschema_description:"Opaque next_cursor from the same kind and caller scope."`
	Limit  int    `json:"limit,omitempty" jsonschema:"minimum=1,maximum=100" jsonschema_description:"Default 20, maximum 100."`
}

type AgentSummary struct {
	Ref            TaskRef           `json:"ref"`
	ActiveRun      *agentRunSnapshot `json:"active_run,omitempty"`
	LastSettledRun *agentRunSnapshot `json:"last_settled_run,omitempty"`
	QueuedCount    int               `json:"queued_count"`
}

type AgentDefinition struct {
	Agent                string `json:"agent"`
	Description          string `json:"description"`
	DescriptionTruncated bool   `json:"description_truncated"`
}

type ListAgentsOutput struct {
	Kind        string            `json:"kind"`
	Self        TaskRef           `json:"self,omitempty"`
	Agents      []AgentSummary    `json:"agents,omitempty"`
	Definitions []AgentDefinition `json:"definitions,omitempty"`
	NextCursor  string            `json:"next_cursor,omitempty"`
}

func (o ListAgentsOutput) MarshalJSON() ([]byte, error) {
	if o.Kind == "definitions" {
		return json.Marshal(struct {
			Kind        string            `json:"kind"`
			Definitions []AgentDefinition `json:"definitions"`
			NextCursor  string            `json:"next_cursor,omitempty"`
		}{o.Kind, o.Definitions, o.NextCursor})
	}
	return json.Marshal(struct {
		Kind       string         `json:"kind"`
		Self       TaskRef        `json:"self"`
		Agents     []AgentSummary `json:"agents"`
		NextCursor string         `json:"next_cursor,omitempty"`
	}{o.Kind, o.Self, o.Agents, o.NextCursor})
}

type TaskExecutor interface {
	Identity() agentschema.CapabilityIdentity
	Start(context.Context, TaskRequest) (Task, error)
	FollowUp(context.Context, TaskRef, agent.Input) (Task, error)
	SendMessage(context.Context, TaskRef, agent.Input) (agentevent.CommandReceipt, error)
	Resume(context.Context, TaskRef, agent.ResumeRequest) (Task, error)
	Observe(context.Context, TaskRef, string) (TaskObservation, error)
	Wait(context.Context, []TaskRef) ([]TaskWaitOutcome, error)
	Steer(context.Context, TaskRef, agent.Input) (agentevent.CommandReceipt, error)
	Respond(context.Context, TaskRef, string, agentinteraction.InteractionResponse) error
	Abort(context.Context, TaskRef, agentevent.AbortRequest) (agentevent.CommandReceipt, error)
	Interrupt(context.Context, TaskRef, agent.SuspendRequest) (agentevent.CommandReceipt, error)
	ListAgents(context.Context, ListAgentsInput) (ListAgentsOutput, error)
}

type (
	agentReceipt struct {
		CommandID string `json:"command_id"`
		Cursor    string `json:"cursor"`
	}
	agentToolError struct {
		Code      string `json:"code"`
		Message   string `json:"message"`
		Retryable bool   `json:"retryable"`
	}
	agentRunSnapshot struct {
		Ref    TaskRef `json:"ref"`
		Status string  `json:"status"`
		Reason string  `json:"reason,omitempty"`
	}
	boundedAgentOutput struct {
		Text       string `json:"text"`
		Incomplete bool   `json:"incomplete"`
	}
	sendItem struct {
		invalid        error
		Action         string   `json:"action" jsonschema:"enum=delegate,enum=message,enum=followup,enum=steer,enum=interrupt,enum=resume,enum=abort" jsonschema_description:"delegate, message, followup, steer, interrupt, resume, or abort. Each item is validated independently."`
		Agent          *string  `json:"agent,omitempty" jsonschema_description:"delegate only. Omit for general-purpose; use list_agents definitions for available types."`
		To             *TaskRef `json:"to,omitempty" jsonschema_description:"Existing target. message/followup require agent and session only. Run controls require agent, session and run."`
		Message        *string  `json:"message,omitempty" jsonschema_description:"Required for delegate, message, followup and steer. Self-contained instructions, at most 1 MiB UTF-8."`
		Reason         *string  `json:"reason,omitempty" jsonschema_description:"Required for interrupt and abort, at most 64 KiB UTF-8."`
		IdempotencyKey string   `json:"idempotency_key,omitempty" jsonschema_description:"Optional stable retry identity, at most 256 bytes. Normally derived from the tool execution and item index."`
	}
	sendInput  struct{ Items []sendItem `json:"items" jsonschema:"minItems=1,maxItems=32"` }
	sendResult struct {
		Index   int             `json:"index"`
		Outcome string          `json:"outcome"`
		Ref     *TaskRef        `json:"ref,omitempty"`
		Receipt *agentReceipt   `json:"receipt,omitempty"`
		Status  string          `json:"status,omitempty"`
		Error   *agentToolError `json:"error,omitempty"`
	}
	taskWaitTarget struct {
		invalid error
		Ref     TaskRef `json:"ref,omitempty"`
	}
	taskWaitInput struct {
		Targets   []taskWaitTarget `json:"targets" jsonschema:"minItems=1,maxItems=32"`
		Until     string           `json:"until,omitempty" jsonschema:"enum=any,enum=all" jsonschema_description:"Default any. Suspended work or unresolved interaction returns attention immediately even with all."`
		TimeoutMS *int             `json:"timeout_ms,omitempty" jsonschema:"minimum=0,maximum=60000" jsonschema_description:"Default 30000. Zero reads current status and bounded output without waiting. Positive waits return status only; results arrive separately."`
	}
	awaitResult struct {
		Index   int                 `json:"index"`
		Outcome string              `json:"outcome"`
		Run     *agentRunSnapshot   `json:"run,omitempty"`
		Ready   *bool               `json:"ready,omitempty"`
		Output  *boundedAgentOutput `json:"output,omitempty"`
		Error   *agentToolError     `json:"error,omitempty"`
	}
	awaitReport struct {
		Reason  string        `json:"reason"`
		Results []awaitResult `json:"results"`
	}
)

// Tasks exposes the complete delegation surface: send, await, and list_agents.
func Tasks(executor TaskExecutor) agenttool.Toolset {
	return defineToolset(func(context.Context) (agenttool.Toolset, error) {
		if executor == nil || executor.Identity().Kind == "" || executor.Identity().Version == 0 {
			return nil, errors.New("delegation requires an identified TaskExecutor")
		}
		sendSchema, err := batchToolSchema[sendInput]("items")
		if err != nil {
			return nil, err
		}
		sendTool, err := newSchemaTool("send", "Delegate independent work or communicate with existing child Agents. Use delegation only when explicitly requested. delegate creates a new isolated Session and Run and returns immediately; keep doing independent work. message adds context without waking idle or suspended work. followup creates a new Run queued behind existing work. steer adds priority instructions to the exact active or suspended Run without resuming it. interrupt pauses at a safe boundary; resume continues that same Run; abort terminates only the referenced Run. Never use a stale Run ref to control newer work. Accepted receipts acknowledge commands, not completion. Items succeed or fail independently. Discover types and existing instances with list_agents. Wait at real dependencies with await; completed results also arrive automatically.",
			sendSchema, func(ctx context.Context, input sendInput) (agentschema.ToolResult, error) {
				if len(input.Items) < 1 || len(input.Items) > 32 {
					return agentFailure(fmt.Errorf("%w: send requires 1..32 items", ErrTaskInvalidInput))
				}
				if !sendReceiptsFit(ctx, input.Items, agentResultLimit(executor)) {
					return agentFailure(ErrAgentResultTooLarge)
				}
				results := make([]sendResult, len(input.Items))
				for i, item := range input.Items {
					results[i] = executeSend(ctx, executor, i, item)
				}
				return JSONResult(struct {
					Results []sendResult `json:"results"`
				}{results})
			})
		if err != nil {
			return nil, err
		}
		sendDesc := writeDescriptor()
		sendDesc.Source, sendDesc.Capability = agenttool.ToolSourceOther, "delegation"
		sendDesc.Execution, sendDesc.MutationScope = agenttool.ToolExecutionChild, agenttool.ToolMutationNone
		sendDesc.PostCheck, sendDesc.Recovery = agenttool.ToolPostCheckNone, agenttool.ToolRecoveryReconcilable
		sendDesc.Presentation = agenttool.UniformToolPresentation(agenttool.ToolPresentationDelegation)

		waitSchema, err := batchToolSchema[taskWaitInput]("targets")
		if err != nil {
			return nil, err
		}
		waitTool, err := newSchemaTool("await", "Wait for any or all existing child Runs at a real dependency. Readiness means completion, suspension, or an interaction boundary, not success. Use timeout_ms=0 to inspect bounded output. Positive waits return status only; completed results arrive through the existing mailbox. User steering interrupts waiting without aborting children.",
			waitSchema, func(ctx context.Context, input taskWaitInput) (agentschema.ToolResult, error) {
				return awaitAgents(ctx, executor, input)
			})
		if err != nil {
			return nil, err
		}
		waitDef := agenttool.ToolDefinition{Tool: waitTool, Descriptor: agenttool.ToolDescriptor{
			Source: agenttool.ToolSourceOther, Capability: "delegation", Execution: agenttool.ToolExecutionInteractiveWait,
			MutationScope: agenttool.ToolMutationNone, PostCheck: agenttool.ToolPostCheckNone, Recovery: agenttool.ToolRecoveryReadOnly,
			ResultProjection: agentschema.ToolResultBoundedModelContext, ResultRetention: agentschema.ToolResultProtected,
			Steering: agenttool.SteeringInterruptibleWait, MaxResultBytes: defaultResultBytes,
			Presentation: agenttool.UniformToolPresentation(agenttool.ToolPresentationDelegation),
		}}

		listTool, err := agenttool.InferTool("list_agents", "Discover existing child Agent instances or available delegation definitions in this caller's authorized scope. Listing never starts or resumes work. Instances expose active and latest settled Run refs plus queue counts, not transcripts. Follow next_cursor with the same kind to continue.",
			func(ctx context.Context, input ListAgentsInput) (agentschema.ToolResult, error) {
				output, err := executor.ListAgents(ctx, input)
				if err != nil {
					return agentFailure(err)
				}
				return JSONResult(output)
			})
		if err != nil {
			return nil, err
		}
		listDesc := readDescriptor()
		listDesc.Source, listDesc.Capability = agenttool.ToolSourceOther, "delegation"
		listDesc.ResultRecoveryKind = agentschema.ToolResultRecoveryRerun
		listDesc.Presentation = agenttool.UniformToolPresentation(agenttool.ToolPresentationDelegation)

		return agenttool.StaticToolsIdentified(toolsetIdentity("tools.tasks", executor.Identity()),
			agenttool.ToolDefinition{Tool: sendTool, Descriptor: sendDesc}, waitDef,
			agenttool.ToolDefinition{Tool: listTool, Descriptor: listDesc})
	})
}

func (item *sendItem) UnmarshalJSON(data []byte) error {
	type plain sendItem
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	item.invalid = dec.Decode((*plain)(item))
	return nil
}

func (target *taskWaitTarget) UnmarshalJSON(data []byte) error {
	type plain taskWaitTarget
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	target.invalid = dec.Decode((*plain)(target))
	return nil
}

func (item sendItem) validate() error {
	if item.invalid != nil {
		return fmt.Errorf("%w: %v", ErrTaskInvalidInput, item.invalid)
	}
	invalid := func(msg string) error { return fmt.Errorf("%w: %s", ErrTaskInvalidInput, msg) }
	if len(item.IdempotencyKey) > 256 {
		return invalid("idempotency_key exceeds 256 bytes")
	}
	switch item.Action {
	case "delegate":
		if item.To != nil || item.Reason != nil {
			return invalid("delegate accepts agent and message only")
		}
		if item.Agent != nil && validateTaskString("agent", *item.Agent, 256) != nil {
			return invalid("agent is invalid")
		}
	case "message", "followup", "steer", "interrupt", "resume", "abort":
		if item.Agent != nil || item.To == nil {
			return invalid("existing targets require to and do not accept agent")
		}
		if item.Action == "message" || item.Action == "followup" {
			if item.To.Run != "" {
				return invalid("message and followup target a Session, not a Run")
			}
			if err := validateTaskSessionRef(*item.To); err != nil {
				return err
			}
		} else if err := validateTaskRef(*item.To); err != nil {
			return err
		}
	default:
		return invalid("unsupported send action")
	}
	switch item.Action {
	case "delegate", "message", "followup", "steer":
		if item.Message == nil || item.Reason != nil {
			return invalid("this action requires message and does not accept reason")
		}
		return validateTaskString("message", *item.Message, 1<<20)
	case "interrupt", "abort":
		if item.Message != nil || item.Reason == nil {
			return invalid("this action requires reason and does not accept message")
		}
		return validateTaskString("reason", *item.Reason, 65536)
	case "resume":
		if item.Message != nil || item.Reason != nil {
			return invalid("resume accepts no message or reason")
		}
	}
	return nil
}

func executeSend(ctx context.Context, executor TaskExecutor, index int, item sendItem) sendResult {
	res := sendResult{Index: index, Outcome: "error"}
	if err := item.validate(); err != nil {
		res.Error = agentError(err)
		return res
	}
	id := strings.TrimSpace(item.IdempotencyKey)
	if id == "" {
		id = taskActionCommandID(ctx, item.Action, index)
	}
	var (
		task    Task
		receipt agentevent.CommandReceipt
		err     error
	)
	if item.To != nil {
		task.Ref = *item.To
	}
	switch item.Action {
	case "delegate":
		name := ""
		if item.Agent != nil {
			name = *item.Agent
		}
		task, err = executor.Start(ctx, TaskRequest{Agent: name, Prompt: *item.Message, IdempotencyKey: id})
	case "followup":
		task, err = executor.FollowUp(ctx, *item.To, agent.Input{Text: *item.Message, IdempotencyKey: id})
	case "message":
		receipt, err = executor.SendMessage(ctx, *item.To, agent.Input{Text: *item.Message, IdempotencyKey: id})
	case "steer":
		receipt, err = executor.Steer(ctx, *item.To, agent.Input{Text: *item.Message, IdempotencyKey: id})
	case "interrupt":
		receipt, err = executor.Interrupt(ctx, *item.To, agent.SuspendRequest{RunID: item.To.Run, Reason: *item.Reason, IdempotencyKey: id})
	case "resume":
		task, err = executor.Resume(ctx, *item.To, agent.ResumeRequest{RunID: item.To.Run, IdempotencyKey: id})
	case "abort":
		receipt, err = executor.Abort(ctx, *item.To, agentevent.AbortRequest{Reason: *item.Reason, IdempotencyKey: id})
	}
	if task.Receipt != nil {
		receipt = *task.Receipt
	}
	if receipt.CommandID != "" {
		res.Outcome, res.Ref, res.Status = "accepted", &task.Ref, task.Status
		res.Receipt = &agentReceipt{CommandID: receipt.CommandID, Cursor: strconv.FormatUint(uint64(receipt.Cursor), 10)}
	} else if err == nil {
		err = errors.New("executor did not return a command receipt")
	}
	res.Error = agentError(err)
	return res
}

func sendReceiptsFit(ctx context.Context, items []sendItem, limit int) bool {
	reserved := len(`{"results":[]}`)
	for index, item := range items {
		ref := TaskRef{Agent: DefaultTaskAgentName, Session: strings.Repeat("x", 128), Run: strings.Repeat("x", 128)}
		if item.Agent != nil {
			ref.Agent = *item.Agent
		}
		if item.To != nil {
			ref = *item.To
			if item.Action == "followup" {
				ref.Run = strings.Repeat("x", 128)
			}
		}
		id := strings.TrimSpace(item.IdempotencyKey)
		if id == "" {
			id = taskActionCommandID(ctx, item.Action, index)
		}
		if id == "" {
			id = strings.Repeat("x", 128)
		}
		res := sendResult{Index: index, Outcome: "accepted", Ref: &ref, Status: "waiting_input",
			Receipt: &agentReceipt{CommandID: id, Cursor: "18446744073709551615"},
			Error:   &agentToolError{Code: "idempotency_conflict", Message: strings.Repeat("\x00", maxAgentErrorBytes)},
		}
		if item.validate() != nil {
			res.Ref, res.Receipt, res.Status, res.Outcome = nil, nil, "", "error"
		}
		encoded, _ := json.Marshal(res)
		if reserved += len(encoded) + 1; reserved > limit {
			return false
		}
	}
	return true
}

func awaitAgents(ctx context.Context, executor TaskExecutor, input taskWaitInput) (agentschema.ToolResult, error) {
	timeout := 30000
	if input.TimeoutMS != nil {
		timeout = *input.TimeoutMS
	}
	if len(input.Targets) < 1 || len(input.Targets) > 32 || timeout < 0 || timeout > 60000 || input.Until != "" && input.Until != "any" && input.Until != "all" {
		return agentFailure(fmt.Errorf("%w: await requires 1..32 targets, any/all, and timeout_ms in 0..60000", ErrTaskInvalidInput))
	}
	report := awaitReport{Reason: "error", Results: make([]awaitResult, len(input.Targets))}
	var pending []TaskRef
	var indices []int
	for i, t := range input.Targets {
		report.Results[i] = awaitResult{Index: i, Outcome: "error"}
		if t.invalid != nil {
			report.Results[i].Error = agentError(fmt.Errorf("%w: %v", ErrTaskInvalidInput, t.invalid))
		} else if err := validateTaskRef(t.Ref); err != nil {
			report.Results[i].Error = agentError(err)
		} else {
			pending, indices = append(pending, t.Ref), append(indices, i)
		}
	}
	if len(pending) == 0 {
		return awaitReportResult(report, executor)
	}
	if timeout == 0 {
		for offset, ref := range pending {
			obs, err := executor.Observe(ctx, ref, "")
			i := indices[offset]
			if err != nil {
				report.Results[i].Error = agentError(err)
				continue
			}
			ready := isTaskTerminal(obs.Task.Status) || obs.Task.Status == "suspended" || obs.Task.Status == "waiting_input"
			report.Results[i] = awaitObserved(i, obs.Task, ready)
			text, truncated := boundAgentText(obs.Output, defaultResultBytes/len(pending))
			report.Results[i].Output = &boundedAgentOutput{Text: text, Incomplete: obs.Incomplete || truncated}
		}
		report.Reason = awaitReason(report.Results, input.Until)
		return awaitReportResult(report, executor)
	}
	waitCtx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Millisecond)
	defer cancel()
	for len(pending) > 0 {
		outcomes, err := executor.Wait(waitCtx, pending)
		if len(outcomes) != len(pending) && err == nil {
			err = errors.New("executor returned an incomplete wait result")
		}
		nextRefs, nextIndices := []TaskRef{}, []int{}
		for offset, ref := range pending {
			i := indices[offset]
			if offset >= len(outcomes) {
				report.Results[i] = awaitResult{Index: i, Outcome: "error", Error: agentError(err)}
				continue
			}
			out := outcomes[offset]
			if out.Err != nil {
				report.Results[i] = awaitResult{Index: i, Outcome: "error", Error: agentError(out.Err)}
				continue
			}
			if out.Task == nil {
				report.Results[i] = awaitResult{Index: i, Outcome: "error", Error: agentError(errors.New("executor returned no Run snapshot"))}
				continue
			}
			report.Results[i] = awaitObserved(i, *out.Task, out.Ready)
			if !out.Ready {
				nextRefs, nextIndices = append(nextRefs, ref), append(nextIndices, i)
			}
		}
		report.Reason = awaitReason(report.Results, input.Until)
		if err != nil {
			switch {
			case ctx.Err() != nil:
				report.Reason = "interrupted"
			case errors.Is(err, context.DeadlineExceeded):
				report.Reason = "timeout"
			default:
				report.Reason = "error"
			}
			break
		}
		if report.Reason != "timeout" {
			break
		}
		pending, indices = nextRefs, nextIndices
	}
	return awaitReportResult(report, executor)
}

func awaitObserved(index int, task Task, ready bool) awaitResult {
	return awaitResult{Index: index, Outcome: "observed", Run: &agentRunSnapshot{Ref: task.Ref, Status: task.Status, Reason: task.Reason}, Ready: &ready}
}

func awaitReportResult(report awaitReport, executor TaskExecutor) (agentschema.ToolResult, error) {
	limit := agentResultLimit(executor)
	for {
		encoded, err := json.Marshal(report)
		if err != nil {
			return agentschema.ToolResult{}, err
		}
		if len(encoded) <= limit {
			return JSONResult(report)
		}
		changed := false
		for i := range report.Results {
			if out := report.Results[i].Output; out != nil && out.Text != "" {
				out.Text, _ = boundAgentText(out.Text, len(out.Text)/2)
				out.Incomplete, changed = true, true
			}
		}
		if !changed {
			return agentFailure(ErrAgentResultTooLarge)
		}
	}
}

func awaitReason(results []awaitResult, until string) string {
	valid, ready := 0, 0
	for _, r := range results {
		if r.Run == nil {
			continue
		}
		valid++
		if r.Run.Status == "suspended" || r.Run.Status == "waiting_input" {
			return "attention"
		}
		if r.Ready != nil && *r.Ready {
			ready++
		}
	}
	if valid == 0 {
		return "error"
	}
	if ready > 0 && (until != "all" || ready == valid) {
		return "ready"
	}
	return "timeout"
}

func agentResultLimit(executor TaskExecutor) int {
	if bounded, ok := executor.(interface{ ResultLimit() int }); ok && bounded.ResultLimit() > 0 {
		return min(defaultResultBytes, bounded.ResultLimit())
	}
	return defaultResultBytes
}

func agentError(err error) *agentToolError {
	if err == nil {
		return nil
	}
	code, retryable := "execution_error", false
	switch {
	case errors.Is(err, ErrTaskInvalidInput), errors.Is(err, agentschema.ErrInvalidInput):
		code = "invalid_input"
	case errors.Is(err, ErrTaskCapacityExceeded), errors.Is(err, agent.ErrInputQueueFull):
		code, retryable = "capacity_exceeded", true
	case errors.Is(err, ErrTaskNotFound):
		code = "not_found"
	case errors.Is(err, agentschema.ErrPermissionDenied):
		code = "permission_denied"
	case errors.Is(err, agent.ErrIdempotencyConflict):
		code = "idempotency_conflict"
	case errors.Is(err, agentschema.ErrNoActiveRun):
		code = "target_changed"
	case errors.Is(err, agentschema.ErrRunSettled), errors.Is(err, agentschema.ErrSessionBusy), errors.Is(err, ErrTaskInvalidState):
		code = "invalid_state"
	case errors.Is(err, agentschema.ErrCursorExpired):
		code = "cursor_expired"
	case errors.Is(err, ErrAgentResultTooLarge):
		code = "result_too_large"
	case errors.Is(err, agentschema.ErrSessionClosed), errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		retryable = true
	}
	msg, truncated := boundAgentText(err.Error(), maxAgentErrorBytes-3)
	if truncated {
		msg += "..."
	}
	return &agentToolError{Code: code, Message: msg, Retryable: retryable}
}

func agentFailure(err error) (agentschema.ToolResult, error) {
	return JSONResult(struct {
		Error *agentToolError `json:"error"`
	}{agentError(err)})
}

func boundAgentText(text string, limit int) (string, bool) {
	if len(text) <= limit {
		return text, false
	}
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit], true
}

func validateTaskRef(ref TaskRef) error {
	if err := validateTaskSessionRef(ref); err != nil {
		return err
	}
	return validateTaskString("ref.run", ref.Run, 1024)
}

func validateTaskSessionRef(ref TaskRef) error {
	if err := validateTaskString("ref.agent", ref.Agent, 256); err != nil {
		return err
	}
	if err := validateTaskString("ref.session", ref.Session, 1024); err != nil {
		return err
	}
	if strings.TrimSpace(ref.Run) != "" && len(ref.Run) > 1024 {
		return fmt.Errorf("%w: ref.run exceeds 1024 bytes", ErrTaskInvalidInput)
	}
	return nil
}

func validateTaskString(name, value string, maxBytes int) error {
	if strings.TrimSpace(value) == "" {
		return fmt.Errorf("%w: %s is required", ErrTaskInvalidInput, name)
	}
	if len(value) > maxBytes {
		return fmt.Errorf("%w: %s exceeds %d bytes", ErrTaskInvalidInput, name, maxBytes)
	}
	return nil
}

func taskActionCommandID(ctx context.Context, action string, index int) string {
	executionID := agentexecution.CurrentToolExecutionID(ctx)
	if executionID == "" {
		return ""
	}
	return fmt.Sprintf("%s:%s:%d", executionID, strings.TrimSpace(action), index)
}
