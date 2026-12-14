// Package engine defines the Native Agent execution engine, Definition
// preparation, synchronous model/tool loop, and checkpoint projection.
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

var (
	ErrDomainCommitRejected          = errors.New("Agent domain commit rejected")
	ErrTaskCompletionWaitInterrupted = errors.New("task completion wait interrupted")
)

type UserInput struct {
	Text     string          `json:"text"`
	Envelope json.RawMessage `json:"envelope,omitempty"`
}

type DomainCommitIdentity struct {
	CommandID   string                     `json:"command_id"`
	OperationID string                     `json:"operation_id"`
	Cycle       int                        `json:"cycle"`
	Stage       agentcanonical.CommitStage `json:"stage"`
}

type DomainCommitState struct {
	Identity DomainCommitIdentity `json:"identity"`
	Hash     string               `json:"hash"`
	Revision string               `json:"revision,omitempty"`
}

type TurnSnapshot struct {
	CommandID     string
	OperationID   string
	Cycle         int
	StartedAt     time.Time
	Delivery      agentschema.TurnDelivery
	Autonomous    bool
	Input         UserInput
	ContextCursor uint64
	State         json.RawMessage
	Capabilities  map[string]json.RawMessage
	InputCommit   *DomainCommitState
	OutputCommit  *DomainCommitState
}

type ControlKind string

const (
	ControlPreempt             ControlKind = "preempt"
	ControlAbort               ControlKind = "abort"
	ControlSuspend             ControlKind = "suspend"
	ControlInteractionResolved ControlKind = "interaction_resolved"
)

type Control struct {
	Kind          ControlKind
	InteractionID string
	Resolution    agentinteraction.InteractionResolution
}

type InteractionSnapshot struct {
	ID          string
	OperationID string
	Cycle       int
	ToolCallID  string
	Request     json.RawMessage
}

type Request struct {
	Journal  CanonicalHost
	Snapshot TurnSnapshot
	Controls <-chan Control
}

// PersistedTool confirms individual tool effects for recovery without keeping a second message history.
type PersistedTool struct {
	RunID          string                    `json:"run_id"`
	Cycle          int                       `json:"cycle"`
	CallID         string                    `json:"call_id"`
	ProviderCallID string                    `json:"provider_call_id"`
	Name           string                    `json:"name"`
	Index          int                       `json:"index"`
	Arguments      json.RawMessage           `json:"arguments"`
	Descriptor     *agenttool.ToolDescriptor `json:"descriptor,omitempty"`
	Started        bool                      `json:"started"`
	Result         *agentschema.ToolResult   `json:"result,omitempty"`
	Source         string                    `json:"source,omitempty"`
}

type CanonicalUpdate struct {
	Stage            agentcanonical.CommitStage
	Snapshot         TurnSnapshot
	State            json.RawMessage
	Hash             string
	Tool             *PersistedTool
	CapabilityStates map[string]json.RawMessage
}

// CanonicalHost is the execution-scoped journal port owned by lifecycle.
type CanonicalHost interface {
	CommitCanonical(context.Context, CanonicalUpdate, func(agentcanonical.CanonicalCheckpoint) error) error
	ToolFacts() map[string]PersistedTool
}

func commitCheckpoint(ctx context.Context, host CanonicalHost, update CanonicalUpdate, commit func(agentcanonical.CanonicalCheckpoint) error) error {
	if host == nil {
		return commit(nil)
	}
	return host.CommitCanonical(ctx, update, commit)
}

// CompletionReader is the model loop's read-only view of the parent's completion mailbox.
type CompletionReader interface {
	PendingCompletions() []agentschema.TaskCompletion
	HasCompletions() bool
	WaitCompletions(context.Context, <-chan struct{}) (bool, error)
}

type taskCompletionSessionContextKey struct{}

func ContextWithTaskCompletionSession(ctx context.Context, reader CompletionReader) context.Context {
	return context.WithValue(ctx, taskCompletionSessionContextKey{}, reader)
}

func completionReaderFromContext(ctx context.Context) CompletionReader {
	reader, _ := ctx.Value(taskCompletionSessionContextKey{}).(CompletionReader)
	return reader
}

// Event is the closed set of execution updates consumed by the lifecycle owner.
type Event interface{ engineEvent() }

type LiveEvent struct{ Payload agentevent.EventPayload }
type ToolStarted struct {
	Event               agentevent.ToolStarted
	ExecutionAuthorized bool
}
type ToolFinished struct{ Event agentevent.ToolFinished }
type InteractionRequested struct {
	ID         string
	ToolCallID string
	Request    agentinteraction.InteractionRequest
}
type TranscriptUpdated struct {
	State             json.RawMessage
	TaskCompletionIDs []string
	CapabilityStates  map[string]json.RawMessage
}
type CapabilityState struct {
	Capability      string
	State           json.RawMessage
	Delete          bool
	CompareCurrent  bool
	ExpectedPresent bool
	ExpectedState   json.RawMessage
	CheckOnly       bool
}
type AssistantFinal struct {
	Content           string
	Thinking          string
	State             json.RawMessage
	CapabilityUpdates []CapabilityState
	Continuation      *Continuation
}

func (LiveEvent) engineEvent()            {}
func (ToolStarted) engineEvent()          {}
func (ToolFinished) engineEvent()         {}
func (InteractionRequested) engineEvent() {}
func (TranscriptUpdated) engineEvent()    {}
func (CapabilityState) engineEvent()      {}
func (AssistantFinal) engineEvent()       {}

type Continuation struct {
	CommandID  string
	Input      UserInput
	Autonomous bool
}

type Status string

const (
	Completed  Status = "completed"
	Incomplete Status = "incomplete"
	Preempted  Status = "preempted"
	Suspended  Status = "suspended"
	Aborted    Status = "aborted"
)

type Result struct {
	Status Status
	Reason string
}

type EventSink func(Event) error
