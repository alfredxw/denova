package schema

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	agentsession "github.com/alfredxw/denova/agent/session"
)

type Effect struct {
	Kind string          `json:"kind"`
	Data json.RawMessage `json:"data"`
}

type CacheKeyGenerator func(agentsession.Key) (string, error)

type CapabilityIdentity struct {
	Kind       string `json:"kind"`
	Version    uint16 `json:"version"`
	ConfigHash string `json:"config_hash,omitempty"`
}

func (id CapabilityIdentity) Validate(name string) error {
	if strings.TrimSpace(id.Kind) == "" || id.Version == 0 {
		return fmt.Errorf("%s capability identity is incomplete", name)
	}
	return nil
}

type ContextPlacement string

const (
	ContextLeadingMessage       ContextPlacement = "leading_message"
	ContextStateMessage         ContextPlacement = "state_message"
	ContextCompactionCheckpoint ContextPlacement = "compaction_checkpoint"
	ContextFinalUserPrefix      ContextPlacement = "final_user_prefix"
	ContextFinalUserMessage     ContextPlacement = "final_user_message"
	ContextAuditOnly            ContextPlacement = "audit_only"
)

type ContextStability string

const (
	ContextStablePrefix ContextStability = "stable_prefix"
	ContextSessionState ContextStability = "session_state"
	ContextTurn         ContextStability = "turn"
	ContextCheckpoint   ContextStability = "checkpoint"
	ContextAudit        ContextStability = "audit"
)

type ContextRendering string

const (
	ContextRenderAttributed ContextRendering = "attributed"
	ContextRenderVerbatim   ContextRendering = "verbatim"
)

type ContextFragment struct {
	Source    string
	Purpose   string
	Resource  string
	Revision  string
	StateID   string
	Stability ContextStability
	Placement ContextPlacement
	Rendering ContextRendering
	Role      RoleType
	Content   string
	HardLimit int
}

type TurnDelivery string

const (
	TurnDeliveryStart    TurnDelivery = "start"
	TurnDeliverySteer    TurnDelivery = "steer"
	TurnDeliveryFollowUp TurnDelivery = "follow_up"
	TurnDeliveryNextTurn TurnDelivery = "next_turn"
)

type SessionView struct {
	Key      agentsession.Key
	Revision uint64
}

type RunView struct {
	ID         string
	CommandID  string
	Cycle      int
	StartedAt  time.Time
	Delivery   TurnDelivery
	Autonomous bool
}

type GoalMutationKind string

const (
	GoalSet      GoalMutationKind = "set"
	GoalPause    GoalMutationKind = "pause"
	GoalResume   GoalMutationKind = "resume"
	GoalComplete GoalMutationKind = "complete"
	GoalBlock    GoalMutationKind = "block"
	GoalClear    GoalMutationKind = "clear"
)

type GoalMutation struct {
	Kind             GoalMutationKind `json:"kind"`
	Objective        string           `json:"objective,omitempty"`
	ExpectedID       string           `json:"expected_id,omitempty"`
	ExpectedRevision uint64           `json:"expected_revision,omitempty"`
	Report           string           `json:"report,omitempty"`
	MutationID       string           `json:"mutation_id,omitempty"`
	Data             json.RawMessage  `json:"data,omitempty"`
}

type HostData struct {
	Type    string          `json:"type"`
	Version uint16          `json:"version"`
	Data    json.RawMessage `json:"data"`
}

type Input struct {
	Text           string
	Attachments    []Attachment
	IdempotencyKey string
	Context        []ContextFragment
	Goal           *GoalMutation
	HostData       *HostData
}

func Text(value string) Input { return Input{Text: value} }

type ResultStatus string

const (
	ModelImageInputRejectedReason    = "agent_runtime.model_image_input_rejected"
	ModelRequestTooLargeReason       = "agent_runtime.model_request_too_large"
	ModelOutputTruncatedReason       = "agent_runtime.model_output_truncated"
	ModelContextWindowExceededReason = "agent_runtime.model_context_window_exceeded"
	ModelOutputFilteredReason        = "agent_runtime.model_output_filtered"
	ModelOutputIncompleteReason      = "agent_runtime.model_output_incomplete"

	ResultCompleted  ResultStatus = "completed"
	ResultFailed     ResultStatus = "failed"
	ResultAborted    ResultStatus = "aborted"
	ResultIncomplete ResultStatus = "incomplete"
	ResultBlocked    ResultStatus = "blocked"
	ResultSuspended  ResultStatus = "suspended"
)

type Result struct {
	Status ResultStatus
	Reason string
}

var (
	ErrAgentClosed                = errors.New("agent is closed")
	ErrInvalidInput               = errors.New("agent input is invalid")
	ErrSessionBusy                = errors.New("agent session is busy")
	ErrSessionClosed              = errors.New("agent session is closed")
	ErrRunSettled                 = errors.New("agent run is settled")
	ErrNoActiveRun                = errors.New("agent session has no active run")
	ErrDefinitionUnavailable      = errors.New("agent Definition is unavailable")
	ErrDefinitionMismatch         = errors.New("agent Definition does not match the active transcript")
	ErrCursorExpired              = errors.New("agent event cursor expired")
	ErrCapabilityUnsupported      = errors.New("agent capability is unsupported")
	ErrInvalidInteractionResponse = errors.New("invalid agent interaction response")
	ErrInteractionStale           = errors.New("agent interaction is stale")
	ErrPermissionDenied           = errors.New("agent permission denied")
	ErrPermissionArgumentsChanged = errors.New("agent tool arguments changed after authorization")
	ErrContextLimit               = errors.New("agent context limit reached")
	ErrIdleTimeout                = errors.New("agent execution idle timeout")
	ErrCanonicalCommitRejected    = errors.New("agent canonical commit was rejected")
)

type TaskCompletion struct {
	ID      string
	Message *Message
}

type TaskCompletionWatch struct {
	PendingIDs []string
	Activity   <-chan struct{}
}

func TaskCompletionID(author, session, run string) string {
	id, _ := HashCanonical(struct {
		Agent   string `json:"agent,omitempty"`
		Session string `json:"session,omitempty"`
		Run     string `json:"run,omitempty"`
	}{author, session, run})
	return id
}

func HashCanonical(value any) (string, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", fmt.Errorf("encode agent identity: %w", err)
	}
	hash := sha256.Sum256(encoded)
	return hex.EncodeToString(hash[:]), nil
}

func CloneRawStateMap(states map[string]json.RawMessage) map[string]json.RawMessage {
	cloned := make(map[string]json.RawMessage, len(states))
	for name, state := range states {
		cloned[name] = append(json.RawMessage(nil), state...)
	}
	return cloned
}

func CloneGoalMutation(m *GoalMutation) *GoalMutation {
	if m == nil {
		return nil
	}
	cp := *m
	cp.Data = append(json.RawMessage(nil), m.Data...)
	return &cp
}

func CloneHostData(d *HostData) *HostData {
	if d == nil {
		return nil
	}
	cp := *d
	cp.Data = append(json.RawMessage(nil), d.Data...)
	return &cp
}

func CloneStringMap(input map[string]string) map[string]string { return maps.Clone(input) }
