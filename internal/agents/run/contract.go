// Package agentrun defines the stable execution contract shared by Agent
// composition, durable coordination, conversations, and application services.
package agentrun

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"denova/internal/agents/prompts"
	agenttool "denova/internal/agents/tool"
	"denova/internal/observability"

	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

const (
	AgentKindUnknown          = "unknown"
	AgentKindGeneral          = "general"
	AgentKindIDE              = "ide"
	AgentKindInteractiveStory = "interactive_story"
	AgentKindImage            = "image"

	WriteModeReadOnly = "read_only"

	HostEffectToolMutationCommitted = "tool_mutation_committed"
	AbortReasonUserRequested        = "user_requested"

	defaultRunLedgerPreviewChars = 200
	defaultRunLedgerDirectory    = ".denova/runs"
)

type (
	CommandID         string
	OperationID       string
	Cursor            uint64
	HostEffectID      string
	RunPhase          string
	OperationStatus   string
	DeliveryKind      string
	DomainCommitStage string
	ControlKind       string
	OutcomeStatus     string
	InputVisibility   string
)

const (
	RunPhaseIdle       RunPhase = "idle"
	RunPhaseRunning    RunPhase = "running"
	RunPhaseCompacting RunPhase = "compacting"
	RunPhaseSuspended  RunPhase = "suspended"

	PhaseIdle       = RunPhaseIdle
	PhaseRunning    = RunPhaseRunning
	PhaseCompacting = RunPhaseCompacting
	PhaseSuspended  = RunPhaseSuspended

	OperationSucceeded   OperationStatus = "succeeded"
	OperationFailed      OperationStatus = "failed"
	OperationAborted     OperationStatus = "aborted"
	OperationInterrupted OperationStatus = "interrupted"
	OperationIncomplete  OperationStatus = "incomplete"

	DeliverySteer    DeliveryKind = "steer"
	DeliveryFollowUp DeliveryKind = "follow_up"
	DeliveryNextTurn DeliveryKind = "next_turn"

	DomainCommitInput  DomainCommitStage = "input"
	DomainCommitOutput DomainCommitStage = "output"

	ControlPreempt ControlKind = "preempt"
	ControlAbort   ControlKind = "abort"

	OutcomeCompleted OutcomeStatus = "completed"
	OutcomePreempted OutcomeStatus = "preempted"
	OutcomeAborted   OutcomeStatus = "aborted"
	OutcomeFailed    OutcomeStatus = "failed"
	OutcomeSuspended OutcomeStatus = "suspended"

	InputVisible   InputVisibility = "visible"
	InputModelOnly InputVisibility = "model_only"
)

var (
	ErrInvalidCommand       = agentschema.ErrInvalidInput
	ErrInvalidBinding       = errors.New("invalid Denova Agent binding")
	ErrStaleOperation       = agentschema.ErrRunSettled
	ErrQueueConflict        = errors.New("Denova Agent queue conflict")
	ErrBusy                 = agentschema.ErrSessionBusy
	ErrDomainCommitRejected = agentschema.ErrCanonicalCommitRejected
)

type RestoreData struct {
	Type    string
	Version uint16
	Data    json.RawMessage
}

type InputCommitEffectRequest struct {
	CommandID   string
	OperationID string
	Cycle       int
	Hash        string
}

func (request InputCommitEffectRequest) ID() (string, error) {
	request.CommandID = strings.TrimSpace(request.CommandID)
	request.OperationID = strings.TrimSpace(request.OperationID)
	request.Hash = strings.TrimSpace(request.Hash)
	if request.CommandID == "" || request.OperationID == "" || request.Cycle <= 0 || request.Hash == "" {
		return "", fmt.Errorf("input commit effect requires command, operation, cycle, and hash")
	}
	digest := sha256.Sum256([]byte(request.CommandID + "\x00" + request.OperationID + "\x00" + fmt.Sprint(request.Cycle) + "\x00" + request.Hash))
	return fmt.Sprintf("agent-input-%x", digest[:16]), nil
}

type InputCommitEffect interface {
	Apply(context.Context, InputCommitEffectRequest) error
}

type InputCommitEffectFuncs struct {
	ApplyFunc func(context.Context, InputCommitEffectRequest) error
}

func (effect InputCommitEffectFuncs) Apply(ctx context.Context, request InputCommitEffectRequest) error {
	if effect.ApplyFunc == nil {
		return nil
	}
	return effect.ApplyFunc(ctx, request)
}

type Options struct {
	AgentKind           string
	ProjectID           string
	StateRoot           string
	RootAgentName       string
	TaskID              string
	AutomationTaskID    string
	SessionID           string
	ReviewThreadID      string
	StoryID             string
	BranchID            string
	TurnID              string
	MaintenanceTask     string
	Workspace           string
	Mode                string
	WriteMode           string
	WriteScope          string
	IdleTimeout         time.Duration
	ToolResultMaxBytes  int
	Controls            <-chan Control
	SystemPromptLog     prompts.SystemPromptComposition
	OnMutationsVerified func(context.Context, []agenttool.Mutation, agenttool.Verification)
	InputCommitEffect   InputCommitEffect
	RestoreData         *RestoreData
}

func (o Options) Normalize(defaultWorkspace string) Options {
	o.AgentKind = strings.TrimSpace(o.AgentKind)
	if o.AgentKind == "" {
		o.AgentKind = AgentKindUnknown
	}
	o.RootAgentName = strings.TrimSpace(o.RootAgentName)
	if o.RootAgentName == "" {
		o.RootAgentName = RootAgentName(o.AgentKind)
	}
	for _, field := range []*string{
		&o.ProjectID, &o.StateRoot, &o.TaskID, &o.AutomationTaskID, &o.SessionID,
		&o.ReviewThreadID, &o.StoryID, &o.BranchID, &o.TurnID, &o.MaintenanceTask,
		&o.Workspace, &o.Mode,
	} {
		*field = strings.TrimSpace(*field)
	}
	if o.Workspace == "" {
		o.Workspace = strings.TrimSpace(defaultWorkspace)
	}
	o.WriteMode = strings.ToLower(strings.TrimSpace(o.WriteMode))
	o.WriteScope = strings.ToLower(strings.TrimSpace(o.WriteScope))
	o.IdleTimeout = max(0, o.IdleTimeout)
	o.ToolResultMaxBytes = max(0, o.ToolResultMaxBytes)
	if o.RestoreData != nil {
		cloned := *o.RestoreData
		cloned.Type = strings.TrimSpace(cloned.Type)
		cloned.Data = append(json.RawMessage(nil), cloned.Data...)
		o.RestoreData = &cloned
	}
	return o
}

func RootAgentName(kind string) string {
	switch strings.TrimSpace(kind) {
	case AgentKindGeneral:
		return "DenovaGeneralAgent"
	case AgentKindIDE:
		return "DenovaAgent"
	case AgentKindInteractiveStory:
		return "DenovaInteractiveStoryAgent"
	case AgentKindImage:
		return "DenovaImageAgent"
	default:
		return ""
	}
}

type CommandReceipt struct {
	CommandID   CommandID
	OperationID OperationID
	Cursor      Cursor
}

type Receipt = CommandReceipt

type ContextCompactionRef struct {
	SpecRef          string
	Source           string
	Purpose          string
	Resource         string
	ExpectedRevision string
	CompactionID     string
	Force            bool
	Descriptor       json.RawMessage
}

type QueuedCommand struct {
	CommandID        CommandID
	OperationID      OperationID
	Delivery         DeliveryKind
	Message          string
	MessageTruncated bool
	SteerRequested   bool
}

type OpenToolCall struct {
	CallID      string
	Name        string
	OperationID OperationID
	Cycle       int
}

type ActiveOutput struct {
	OperationID       OperationID
	Cycle             int
	Content           string
	Thinking          string
	ContentTruncated  bool
	ThinkingTruncated bool
	RehydrateRequired bool
}

type OperationSummary struct {
	OperationID        OperationID
	CommandID          CommandID
	CommandFingerprint string
	ReceiptCursor      Cursor
	Status             OperationStatus
	Reason             string
	ReasonTruncated    bool
}

type DomainCommitIdentity struct {
	CommandID   CommandID
	OperationID OperationID
	Cycle       int
	Stage       DomainCommitStage
}

type RuntimeStatus struct {
	Binding                  RuntimeBinding
	Cursor                   Cursor
	Phase                    RunPhase
	ActiveCommandID          CommandID
	ActiveCommandFingerprint string
	ActiveReceiptCursor      Cursor
	ActiveOperation          OperationID
	ActiveCycle              int
	ActiveOutput             ActiveOutput
	Queue                    []QueuedCommand
	OpenToolCalls            []OpenToolCall
	LastOperation            *OperationSummary
	RecentOperations         []OperationSummary
	Compaction               *AgentCompactionState
	PendingInteractions      []agentinteraction.InteractionRequest
}

type AgentCompactionState struct {
	ID                 string
	Revision           uint64
	Summary            string
	TokensBefore       int
	TokensAfter        int
	SourceMessageCount int
	ContextData        *RestoreData
}

type StatusSnapshot = RuntimeStatus

type InputMaterializationPlan struct {
	Required bool
	Hash     string
}

type InputMaterializationReceipt struct {
	Revision string
}

func ValidateCommandID(commandID string) error {
	return agentexecution.ValidateIdempotencyKey(commandID)
}

func ValidateRecoveryIdentity(commandID, operationID string) error {
	if err := ValidateCommandID(commandID); err != nil {
		return err
	}
	return agentexecution.ValidateIdempotencyKey(operationID)
}

type CycleIdentity struct {
	CommandID   CommandID
	OperationID OperationID
	Cycle       int
}

func ValidCycleIdentity(identity CycleIdentity) bool {
	return strings.TrimSpace(string(identity.CommandID)) != "" &&
		strings.TrimSpace(string(identity.OperationID)) != "" && identity.Cycle > 0
}

func OutcomeMayCommitDomain(outcome Outcome) bool {
	return outcome.Status == OutcomeCompleted || outcome.Status == OutcomePreempted
}

type CycleIdentityBinder interface{ BindAgentCycleIdentity(CycleIdentity) }
type AgentKindBinder interface{ BindAgentKind(string) }
type CyclePreparer interface{ PrepareAgentCycle(context.Context) error }
type CycleCommitter interface {
	CommitAgentCycle(context.Context, Outcome) error
}
type InputDomainCommitBinder interface{ BindAgentCycleInputCommit(func() error) }

type DomainCommitIntent struct {
	Identity CycleIdentity
	Stage    DomainCommitStage
	Hash     string
}

type DomainCommitReceipt struct {
	Identity CycleIdentity
	Stage    DomainCommitStage
	Hash     string
	Revision string
}

type DomainCommitParticipant interface {
	PendingAgentCycleCommit(DomainCommitStage) (DomainCommitIntent, bool, error)
	CommitAgentCycleStage(context.Context, DomainCommitStage, Outcome) error
	LastAgentCycleCommitReceipt(DomainCommitStage) (DomainCommitReceipt, bool)
}

type Control struct {
	Kind   ControlKind
	Reason string
}

type Outcome struct {
	Status          OutcomeStatus
	Error           error
	Reason          string
	Content         string
	Thinking        string
	MaintenanceOnly bool
}

func NewOutcome(status OutcomeStatus, err error, reason, content, thinking string) Outcome {
	return Outcome{Status: status, Error: err, Reason: reason, Content: content, Thinking: thinking}
}

type TraceMetadata struct {
	StoryID         string `json:"story_id,omitempty"`
	BranchID        string `json:"branch_id,omitempty"`
	TurnID          string `json:"turn_id,omitempty"`
	MaintenanceTask string `json:"maintenance_task,omitempty"`
}

type TraceMetadataReporter interface {
	RunTraceMetadata() TraceMetadata
}

type LoopPolicy struct {
	RunLedger LedgerPolicy
}

type LedgerPolicy struct {
	Enabled      bool
	Directory    string
	PreviewChars int
}

func DefaultLoopPolicy() LoopPolicy {
	return LoopPolicy{
		RunLedger: LedgerPolicy{
			Enabled: true, Directory: defaultRunLedgerDirectory, PreviewChars: defaultRunLedgerPreviewChars,
		},
	}
}

func (policy LoopPolicy) Normalize() LoopPolicy {
	defaults := DefaultLoopPolicy()
	if policy == (LoopPolicy{}) {
		return defaults
	}
	if policy.RunLedger.Directory == "" {
		policy.RunLedger.Directory = defaults.RunLedger.Directory
	}
	if policy.RunLedger.PreviewChars <= 0 {
		policy.RunLedger.PreviewChars = defaults.RunLedger.PreviewChars
	}
	return policy
}

type Event struct {
	Type string
	Data any
}

func (e Event) WithErrorDiagnostics(requestID, taskID string) Event {
	if e.Type != "error" {
		return e
	}
	payload := map[string]any{}
	if raw, err := json.Marshal(e.Data); err == nil {
		_ = json.Unmarshal(raw, &payload)
	}
	if payload == nil {
		payload = map[string]any{}
	}
	if payload["request_id"] == nil && requestID != "" {
		payload["request_id"] = requestID
	}
	if payload["task_id"] == nil && taskID != "" {
		payload["task_id"] = taskID
	}
	if payload["code"] == nil {
		if key, ok := payload["error_key"].(string); ok {
			payload["code"] = key
		} else {
			payload["code"] = "agent_runtime.failed"
		}
	}
	observability.EnrichError(payload, "agent.run")
	e.Data = payload
	return e
}

func NewAbortedEvent(reason string) Event {
	return Event{Type: "aborted", Data: map[string]string{"reason": reason}}
}

func (e Event) DataString(key string) string {
	switch data := e.Data.(type) {
	case map[string]string:
		return data[key]
	case map[string]any:
		if value, ok := data[key]; ok {
			return fmt.Sprint(value)
		}
	}
	return ""
}

func NewID(prefix string) string {
	prefix = strings.Trim(strings.TrimSpace(prefix), "-")
	if prefix == "" {
		prefix = "id"
	}
	var entropy [6]byte
	if _, err := rand.Read(entropy[:]); err == nil {
		return prefix + "-" + time.Now().UTC().Format("20060102T150405.000000000") + "-" + hex.EncodeToString(entropy[:])
	}
	return fmt.Sprintf("%s-%d", prefix, time.Now().UTC().UnixNano())
}
