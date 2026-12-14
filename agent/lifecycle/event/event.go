// Package event defines lifecycle protocol values and typed live event payloads.
// Event consumption does not own or persist Agent execution state.
package event

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	agenthistory "github.com/alfredxw/denova/agent/context/history"
	agentgoal "github.com/alfredxw/denova/agent/engine/goal"
	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentmodel "github.com/alfredxw/denova/agent/model"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

type Cursor uint64

type CommandReceipt struct {
	CommandID string `json:"command_id"`
	RunID     string `json:"run_id,omitempty"`
	Cursor    Cursor `json:"cursor"`
}

type AbortRequest struct{ Reason, IdempotencyKey string }
type QueueControlRequest struct{ IdempotencyKey, Reason string }

type Event struct {
	Cursor  Cursor
	RunID   string
	Payload EventPayload
}

type EventPayload interface{ eventPayload() string }

func PayloadType(p EventPayload) string {
	if p == nil {
		return "unknown"
	}
	return p.eventPayload()
}

// PayloadSource extracts the EventSource carried by a live event payload, if any.
func PayloadSource(p EventPayload) EventSource {
	switch v := p.(type) {
	case AssistantDelta:
		return v.Source
	case ThinkingDelta:
		return v.Source
	case ToolStarted:
		return v.Source
	case ToolProgress:
		return v.Source
	case ToolFinished:
		return v.Source
	case ToolInputStarted:
		return v.Source
	case ToolInputDelta:
		return v.Source
	case ModelCompleted:
		return v.Source
	case ModelRetry:
		return v.Source
	case ArtifactProduced:
		return v.Source
	case NestedEvent:
		return v.Source
	default:
		return EventSource{}
	}
}

type EventSource struct {
	Name, InvocationID, InvocationType string
	Path                               []string
}

type RunAccepted struct{ CommandID string }

type RunStarted struct {
	Cycle               int
	CommandID, Delivery string
	StartedAt           time.Time
}

type AssistantDelta struct {
	ResponseOrdinal int
	Source          EventSource
	Delta           string
	DisplayOnly     bool
}

type ThinkingDelta struct {
	ResponseOrdinal int
	Source          EventSource
	Delta           string
	DisplayOnly     bool
}

type ModelCompleted struct {
	Usage          agentschema.TokenUsage
	FinishReason   string
	RequestedTools []string
	Source         EventSource
}

type ModelRetry struct {
	Source                                 EventSource
	Attempt, MaxAttempts, ResponseOrdinal  int
	OutputState                            agentmodel.ModelOutputState
	Delay                                  time.Duration
	Reason                                 string
}

type ContextNormalized struct {
	RepairCount, MessagesBefore, MessagesAfter int
}

type AssistantFinal struct{ Content, Thinking string }

type ToolInputStarted struct {
	CallID, ProviderCallID, ParentCallID, Name string
	Index                                      int
	Descriptor                                 *agenttool.ToolDescriptor
	Source                                     EventSource
}

type ToolInputDelta struct {
	CallID, ProviderCallID, Name, Delta string
	Source                              EventSource
}

type ToolStarted struct {
	CallID, ProviderCallID, Name string
	Index                        int
	Arguments                    json.RawMessage
	Descriptor                   *agenttool.ToolDescriptor
	Source                       EventSource
}

type ToolProgress struct {
	CallID, ProviderCallID, Name, Delta string
	Index                               int
	Descriptor                          *agenttool.ToolDescriptor
	Source                              EventSource
}

type ToolFinished struct {
	CallID, ProviderCallID, Name, Result string
	Index                                int
	IsError                              bool
	Descriptor                           *agenttool.ToolDescriptor
	Projection                           *agentschema.ToolResult
	Source                               EventSource
}

type ArtifactProduced struct {
	CallID   string
	Artifact agentschema.ToolArtifactRef
	Source   EventSource
}

type EventStreamGap struct {
	Dropped     int
	ResumeAfter Cursor
}

type InputDelivery string

const (
	DeliverySteer    InputDelivery = "steer"
	DeliveryFollowUp InputDelivery = "follow_up"
	DeliveryNextTurn InputDelivery = "next_turn"
)

type GoalUpdated struct {
	State   agentgoal.GoalState
	Present bool
}

const GoalEvaluationFailedCode = "agent_runtime.goal_evaluation_failed"

type GoalEvaluationFailed struct {
	GoalID, Code, Detail string
	GoalRevision         uint64
}

type TodoStatus string

const (
	TodoPending    TodoStatus = "pending"
	TodoInProgress TodoStatus = "in_progress"
	TodoCompleted  TodoStatus = "completed"
)

type TodoItem struct {
	ID     string     `json:"id"`
	Text   string     `json:"text"`
	Status TodoStatus `json:"status"`
}

type TodoState struct {
	Revision uint64     `json:"revision"`
	Items    []TodoItem `json:"items"`
}

type TodoUpdated struct{ State TodoState }
type InteractionRequested struct{ Request agentinteraction.InteractionRequest }
type InteractionResolved struct {
	ID         string
	Resolution agentinteraction.InteractionResolution
}

type CompactionStarted struct {
	ID                string
	Remove, Automatic bool
	Metrics           agenthistory.CompactionMetrics
}

type CompactionCommitted struct {
	Metrics   agenthistory.CompactionMetrics
	State     agenthistory.CompactionState
	Automatic bool
}

type CompactionRemoved struct {
	ID       string
	Revision uint64
}

type CompactionFailed struct {
	ID, Reason                  string
	Automatic, FailureFuseOpen  bool
	ConsecutiveFailures         int
	Metrics                     agenthistory.CompactionMetrics
}

type CompactionSkipped struct {
	ID, Reason                  string
	Automatic, FailureFuseOpen  bool
	ConsecutiveFailures         int
	Metrics                     agenthistory.CompactionMetrics
}

type SessionCleared struct{ Revision uint64 }
type ContextLimitReached struct {
	Scope string
	Limit int64
}
type RunSettled struct {
	Status agentschema.ResultStatus
	Reason string
}
type NestedEvent struct {
	Source                  EventSource
	ParentCallID, SessionID string
	Child                   Event
}

func (RunAccepted) eventPayload() string          { return "run_accepted" }
func (RunStarted) eventPayload() string           { return "run_started" }
func (AssistantDelta) eventPayload() string       { return "assistant_delta" }
func (ThinkingDelta) eventPayload() string        { return "thinking_delta" }
func (ModelCompleted) eventPayload() string       { return "model_completed" }
func (ModelRetry) eventPayload() string           { return "model_retry" }
func (ContextNormalized) eventPayload() string    { return "context_normalized" }
func (AssistantFinal) eventPayload() string       { return "assistant_final" }
func (ToolInputStarted) eventPayload() string     { return "tool_input_started" }
func (ToolInputDelta) eventPayload() string       { return "tool_input_delta" }
func (ToolStarted) eventPayload() string          { return "tool_started" }
func (ToolProgress) eventPayload() string         { return "tool_progress" }
func (ToolFinished) eventPayload() string         { return "tool_finished" }
func (ArtifactProduced) eventPayload() string     { return "artifact_produced" }
func (EventStreamGap) eventPayload() string       { return "event_stream_gap" }
func (GoalUpdated) eventPayload() string          { return "goal_updated" }
func (GoalEvaluationFailed) eventPayload() string { return "goal_evaluation_failed" }
func (TodoUpdated) eventPayload() string          { return "todo_updated" }
func (InteractionRequested) eventPayload() string { return "interaction_requested" }
func (InteractionResolved) eventPayload() string  { return "interaction_resolved" }
func (CompactionStarted) eventPayload() string    { return "compaction_started" }
func (CompactionCommitted) eventPayload() string  { return "compaction_committed" }
func (CompactionRemoved) eventPayload() string    { return "compaction_removed" }
func (CompactionFailed) eventPayload() string     { return "compaction_failed" }
func (CompactionSkipped) eventPayload() string    { return "compaction_skipped" }
func (SessionCleared) eventPayload() string       { return "session_cleared" }
func (ContextLimitReached) eventPayload() string  { return "context_limit_reached" }
func (RunSettled) eventPayload() string           { return "run_settled" }
func (NestedEvent) eventPayload() string          { return "nested" }

type nestedEventForwarder func(NestedEvent) error
type nestedEventForwarderContextKey struct{}

func ContextWithNestedEventForwarder(ctx context.Context, forward nestedEventForwarder) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, nestedEventForwarderContextKey{}, forward)
}

func ForwardNestedEvent(ctx context.Context, event NestedEvent) error {
	if ctx == nil {
		return errors.New("nested Agent event has no execution context")
	}
	forward, _ := ctx.Value(nestedEventForwarderContextKey{}).(nestedEventForwarder)
	if forward == nil {
		return nil
	}
	event.SessionID = strings.TrimSpace(event.SessionID)
	if event.SessionID == "" || strings.TrimSpace(event.Child.RunID) == "" || event.Child.Payload == nil {
		return errors.New("nested Agent event requires child session, run, and payload")
	}
	return forward(CloneNestedEvent(event))
}

func CloneNestedEvent(event NestedEvent) NestedEvent {
	event.Source.Path = append([]string(nil), event.Source.Path...)
	event.ParentCallID, event.SessionID = strings.TrimSpace(event.ParentCallID), strings.TrimSpace(event.SessionID)
	if nested, ok := event.Child.Payload.(NestedEvent); ok {
		event.Child.Payload = CloneNestedEvent(nested)
	}
	return event
}

type ActiveOutputSnapshot struct {
	Content, Thinking                                     string
	ContentTruncated, ThinkingTruncated, RehydrateRequired bool
}

type ChildTaskSnapshot struct{ Key agentsession.Key }

type SessionSnapshot struct {
	ChildTasksInitialized, ActiveAbortPending, MessagesTruncated bool
	ChildTasks                                                   []ChildTaskSnapshot
	Key                                                          agentsession.Key
	Cursor, RetentionStart, ActiveReceiptCursor                  Cursor
	ActiveRunID, ActiveCommandID                                 string
	ActiveStatus                                                 agentschema.ResultStatus
	ActiveCycle                                                  int
	ActiveOutput                                                 ActiveOutputSnapshot
	QueuedRuns                                                   []QueuedRunSnapshot
	OpenTools                                                    []OpenToolSnapshot
	RecentRuns                                                   []RunSummary
	Goal                                                         *agentgoal.GoalState
	Todo                                                         *TodoState
	Compaction                                                   *agenthistory.CompactionState
	ClearRevision                                                uint64
	PendingInteractions                                          []agentinteraction.InteractionRequest
}

type RunSummary struct {
	ID, CommandID, Reason, Output string
	ReceiptCursor                 Cursor
	Status                        agentschema.ResultStatus
	ReasonTruncated               bool
}

type QueuedRunSnapshot struct {
	ID, CommandID, Text               string
	ReceiptCursor                     Cursor
	Delivery                          InputDelivery
	TextTruncated, InterruptRequested bool
}

type OpenToolSnapshot struct {
	CallID, Name, RunID string
	Cycle               int
	Source              EventSource
}

type Observation struct {
	Snapshot SessionSnapshot
	Events   <-chan Event
	Errors   <-chan error
}

type RunError struct {
	Result agentschema.Result
	Cause  error `json:"-"`
}

func (err *RunError) Unwrap() error {
	if err == nil {
		return nil
	}
	return err.Cause
}

func (err *RunError) Error() string {
	if err == nil {
		return "agent run failed"
	}
	return fmt.Sprintf("agent run %s: %s", err.Result.Status, err.Result.Reason)
}
