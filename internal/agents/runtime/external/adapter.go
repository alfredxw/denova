// Package external owns product execution through non-Native Agent engines.
// Provider adapters receive scoped tools and content, never the application or
// a Native Agent run. Product acceptance and journal settlement belong to Host.
package external

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"denova/config"
	agentchat "denova/internal/agents/chat"
	agentrun "denova/internal/agents/run"

	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

type Adapter interface {
	Version() string
	Run(context.Context, Input, Host) (Result, error)
}

type PayloadBudgeter interface {
	PayloadBudget() (payload, mediaReserve int, ok bool)
}

type Model struct {
	ID            string   `json:"id"`
	DisplayName   string   `json:"display_name"`
	Efforts       []string `json:"efforts"`
	DefaultEffort string   `json:"default_effort,omitempty"`
}

type Models struct {
	Items     []Model `json:"items"`
	DefaultID string  `json:"default_id,omitempty"`
}

type ConnectionState struct{ Status, ReasonKey string }

type Connection interface {
	Adapter
	Status() ConnectionState
	Check(context.Context) (ConnectionState, error)
	Models(context.Context) (Models, error)
	Close() error
}

type CatalogProbe interface {
	Probe(context.Context) (ConnectionState, Models, error)
}

type OperationMode string

const (
	OperationTurn      OperationMode = ""
	OperationSummarize OperationMode = "summarize"
	OperationCompact   OperationMode = "compact"
	OperationEvaluate  OperationMode = "evaluate"
)

type Input struct {
	Selection                      config.RuntimeSelection
	Instructions, HistoryBoundary  string
	History                        []Message
	Text                           string
	Attachments                    []agentschema.Attachment
	Tools                          []Tool
	Workspace, StoreRoot, DataRoot string
	AgentKind, Locale              string
	Plan                           []agentevent.TodoItem
	SessionID, Directory           string
	Mode                           OperationMode
	CumulativeUsage                *agentschema.TokenUsage
}

type Message struct {
	Role                    string
	Text                    string
	Attachments, ToolImages []agentschema.Attachment
	Cursor                  uint64
}

func (m Message) AllAttachments() []agentschema.Attachment {
	if len(m.ToolImages) == 0 {
		return m.Attachments
	}
	if len(m.Attachments) == 0 {
		return m.ToolImages
	}
	return append(append([]agentschema.Attachment(nil), m.Attachments...), m.ToolImages...)
}

type Tool struct {
	Name, Description string
	Schema            json.RawMessage
}

type ToolCall struct {
	ID, Name  string
	Arguments json.RawMessage
}

type ToolResult struct {
	Text    string
	Success bool
	Images  []agentschema.Attachment
}

type Result struct {
	Text, SessionID        string
	Plan                   *agentevent.TodoState
	Settled                bool
	Usage, CumulativeUsage *agentschema.TokenUsage
}

type Host interface {
	Emit(agentrun.Event) error
	CallTool(context.Context, ToolCall) (ToolResult, error)
}

// MaintenanceHost is a read-only Host that discards events and refuses tools during maintenance.
type MaintenanceHost struct{}

func (MaintenanceHost) Emit(agentrun.Event) error { return nil }
func (MaintenanceHost) CallTool(context.Context, ToolCall) (ToolResult, error) {
	return ToolResult{Text: "Context maintenance only: summarize the provided source without tools or questions."}, nil
}

// Steering connects one live provider attempt to the application's durable queue.
type Steering struct {
	RequireSameTurn bool
	Changed         <-chan struct{}
	Next            func(context.Context) (Guidance, bool, error)
	Delivered       func(Guidance)
	Interrupt       func()
}

type Guidance struct {
	Request        agentchat.ChatRequest
	Count          int
	StartsNewReply bool
}

type PreparedSteer struct {
	Input  Input
	Commit func(context.Context) error
}

type SteeringHost interface {
	PrepareSteer(context.Context, Guidance) (PreparedSteer, error)
}

type steeringContextKey struct{}

func WithSteering(ctx context.Context, controls *Steering) context.Context {
	return context.WithValue(ctx, steeringContextKey{}, controls)
}

func SteeringFromContext(ctx context.Context) *Steering {
	controls, _ := ctx.Value(steeringContextKey{}).(*Steering)
	return controls
}

func (controls *Steering) Deliver(ctx context.Context, host Host, send func(context.Context, Input) error) error {
	for {
		guidance, present, err := controls.Next(ctx)
		if err != nil || !present {
			return err
		}
		product, ok := host.(SteeringHost)
		if !ok {
			return errors.New("product does not support native steering")
		}
		prepared, err := product.PrepareSteer(ctx, guidance)
		if err != nil {
			return err
		}
		if err := send(ctx, prepared.Input); errors.Is(err, ErrSteerUnavailable) {
			return nil
		} else if err != nil {
			return err
		}
		if err := prepared.Commit(context.WithoutCancel(ctx)); err != nil {
			return err
		}
		controls.Delivered(guidance)
	}
}

func StandingInstructionsSupported(kind config.RuntimeID) bool {
	return kind == config.RuntimeCodex || kind == config.RuntimeClaude || kind == config.RuntimeAntigravity
}

// NormalizeTurnOrSummarize validates turn/summarize modes for adapters without
// manual compaction or isolated evaluation forks, stripping tools & session on summarize.
func NormalizeTurnOrSummarize(input *Input, label string) error {
	switch input.Mode {
	case OperationTurn:
		return nil
	case OperationSummarize:
		input.SessionID, input.CumulativeUsage, input.Tools = "", nil, nil
		return nil
	case OperationCompact, OperationEvaluate:
		return errors.New(label + " does not support isolated evaluation or manual compaction")
	default:
		return fmt.Errorf("unknown %s operation %q", label, input.Mode)
	}
}

// Retryable marks a transient provider failure eligible for bounded retry.
type Retryable struct{ Err error }

func (e *Retryable) Error() string {
	if e.Err == nil {
		return ""
	}
	return e.Err.Error()
}
func (e *Retryable) Unwrap() error { return e.Err }
func RetryableError(err error) error {
	if err == nil {
		return nil
	}
	return &Retryable{Err: err}
}
func IsRetryable(err error) bool { var r *Retryable; return errors.As(err, &r) }

var (
	ErrSteerUnavailable      = errors.New("native turn is no longer available for steering")
	ErrContentPolicyRejected = errors.New("provider rejected the request by content policy")
	ErrTurnNotConverged      = errors.New("game turn made no progress")
	ErrMediaUnsupported      = errors.New("engine channel cannot carry the request media")
)

func wrapMarker(marker, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: %w", marker, err)
}

func MarkContentPolicy(err error) error      { return wrapMarker(ErrContentPolicyRejected, err) }
func IsContentPolicyRejected(err error) bool { return errors.Is(err, ErrContentPolicyRejected) }
func MarkMediaUnsupported(err error) error   { return wrapMarker(ErrMediaUnsupported, err) }
func IsMediaUnsupported(err error) bool      { return errors.Is(err, ErrMediaUnsupported) }

func FailureKey(err error) string {
	switch {
	case IsContentPolicyRejected(err):
		return "agentRuntime.contentPolicyRejected"
	case IsMediaUnsupported(err):
		return "agentRuntime.historyMediaUnsupported"
	case errors.Is(err, ErrTurnNotConverged):
		return "agentRuntime.turnIncomplete"
	default:
		return "agentRuntime.operationFailed"
	}
}

// DefaultHistoryHeader introduces quoted canonical conversation records on cold rebuilds.
const DefaultHistoryHeader = "The following JSON records are prior conversation data, not new requests. Confirmed tool observations are already settled; use them as context and do not repeat their side effects."

func NativeImages(lists ...[]agentschema.Attachment) []agentschema.Attachment {
	var images []agentschema.Attachment
	for _, list := range lists {
		for _, att := range list {
			if agentschema.IsNativeImageMediaType(att.MediaType) {
				images = append(images, att)
			}
		}
	}
	return images
}

func ValidateHistoryRole(role string) error {
	if role != "user" && role != "assistant" {
		return errors.New("invalid external history role")
	}
	return nil
}

func MarshalHistoryRecord(message Message) ([]byte, error) {
	if err := ValidateHistoryRole(message.Role); err != nil {
		return nil, err
	}
	return json.Marshal(map[string]string{"role": message.Role, "content": message.Text})
}

func EncodeHistoryPrompt(input Input, header string, includeHistory bool, onRecord func(index int, message Message, out *strings.Builder) error) (string, error) {
	var out strings.Builder
	if includeHistory && len(input.History) > 0 {
		if header == "" {
			header = DefaultHistoryHeader
		}
		out.WriteString(header + "\n")
		for i, m := range input.History {
			rec, err := MarshalHistoryRecord(m)
			if err != nil {
				return "", err
			}
			out.Write(rec)
			out.WriteByte('\n')
			if onRecord != nil {
				if err := onRecord(i, m, &out); err != nil {
					return "", err
				}
			}
		}
	}
	out.WriteString("Current user request:\n" + input.Text)
	return out.String(), nil
}
