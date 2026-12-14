// Package model defines provider calls, options, capacity estimation, immutable
// request snapshots, and response retry policy.
package model

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"

	agentasync "github.com/alfredxw/denova/agent/internal/async"
	agentretry "github.com/alfredxw/denova/agent/internal/retry"
	agentstream "github.com/alfredxw/denova/agent/model/stream"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

type (
	ModelOutputState  = agentretry.ModelOutputState
	RetryAction       = agentretry.RetryAction
	RetryContext      = agentretry.RetryContext
	RetryDecision     = agentretry.RetryDecision
	RetryConfig       = agentretry.RetryConfig
	ModelOutputAction = agentretry.ModelOutputAction
)

const (
	ModelOutputNone     = agentretry.ModelOutputNone
	ModelOutputPartial  = agentretry.ModelOutputPartial
	ModelOutputComplete = agentretry.ModelOutputComplete
	RetryStop           = agentretry.RetryStop
	RetryAgain          = agentretry.RetryAgain
	ModelOutputAccept   = agentretry.ModelOutputAccept
	ModelOutputRepair   = agentretry.ModelOutputRepair
)

func TransientRetry(ctx context.Context, attempt RetryContext) RetryDecision {
	return agentretry.TransientRetry(ctx, attempt)
}

// ToolChoice controls whether a model may emit tool calls.
type ToolChoice string

const (
	ToolChoiceForbidden ToolChoice = "forbidden"
	ToolChoiceAllowed   ToolChoice = "allowed"
	ToolChoiceForced    ToolChoice = "forced"
)

// Options contains provider-neutral per-call model options.
type Options struct {
	Tools               []*agentschema.ToolInfo
	MaxTokens           *int
	ToolChoice          *ToolChoice
	AllowedToolNames    []string
	SessionKey          string
	CachePrefixMessages int
}

// ModelOption immutably describes one per-call model setting.
type ModelOption struct{ apply func(*Options) }

func WithTools(tools []*agentschema.ToolInfo) ModelOption {
	cloned := agentschema.CloneToolInfos(tools)
	if tools == nil {
		cloned = []*agentschema.ToolInfo{}
	}
	return ModelOption{apply: func(o *Options) { o.Tools = agentschema.CloneToolInfos(cloned) }}
}

func WithoutTools() ModelOption {
	return ModelOption{apply: func(o *Options) {
		o.Tools = []*agentschema.ToolInfo{}
		o.ToolChoice = nil
		o.AllowedToolNames = nil
	}}
}

func WithMaxTokens(maxTokens int) ModelOption {
	return ModelOption{apply: func(o *Options) { v := maxTokens; o.MaxTokens = &v }}
}

func WithToolChoice(choice ToolChoice, allowedToolNames ...string) ModelOption {
	allowed := append([]string(nil), allowedToolNames...)
	return ModelOption{apply: func(o *Options) {
		v := choice
		o.ToolChoice = &v
		o.AllowedToolNames = append([]string(nil), allowed...)
	}}
}

func WithSessionKey(sessionKey string) ModelOption {
	key := strings.TrimSpace(sessionKey)
	return ModelOption{apply: func(o *Options) { o.SessionKey = key }}
}

func WithCachePrefixMessages(count int) ModelOption {
	count = max(0, count)
	return ModelOption{apply: func(o *Options) { o.CachePrefixMessages = count }}
}

func GetCommonOptions(base *Options, opts ...ModelOption) *Options {
	result := cloneModelOptions(base)
	for _, option := range opts {
		if option.apply != nil {
			option.apply(result)
		}
	}
	return result
}

func cloneModelOptions(options *Options) *Options {
	if options == nil {
		return &Options{}
	}
	clone := *options
	clone.Tools = agentschema.CloneToolInfos(options.Tools)
	clone.AllowedToolNames = append([]string(nil), options.AllowedToolNames...)
	if options.MaxTokens != nil {
		v := *options.MaxTokens
		clone.MaxTokens = &v
	}
	if options.ToolChoice != nil {
		v := *options.ToolChoice
		clone.ToolChoice = &v
	}
	return &clone
}

type sessionKeyContextKey struct{}

// ContextWithSessionKey binds the stable conversation identity used for provider cache routing.
func ContextWithSessionKey(ctx context.Context, sessionKey string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if sessionKey = strings.TrimSpace(sessionKey); sessionKey == "" {
		return ctx
	}
	return context.WithValue(ctx, sessionKeyContextKey{}, sessionKey)
}

func SessionKeyFromContext(ctx context.Context) (string, bool) {
	if ctx == nil {
		return "", false
	}
	sessionKey, ok := ctx.Value(sessionKeyContextKey{}).(string)
	sessionKey = strings.TrimSpace(sessionKey)
	return sessionKey, ok && sessionKey != ""
}

func BindContextSessionKey(ctx context.Context, base *Options, opts ...ModelOption) []ModelOption {
	result := append([]ModelOption(nil), opts...)
	if GetCommonOptions(base, opts...).SessionKey != "" {
		return result
	}
	if sessionKey, ok := SessionKeyFromContext(ctx); ok {
		result = append(result, WithSessionKey(sessionKey))
	}
	return result
}

// BaseChatModel is the complete provider-neutral model seam.
type BaseChatModel interface {
	Generate(ctx context.Context, input []*agentschema.Message, opts ...ModelOption) (*agentschema.Message, error)
	Stream(ctx context.Context, input []*agentschema.Message, opts ...ModelOption) (*agentstream.StreamReader[*agentschema.Message], error)
}

// DefinitionModel is a declarative model with a stable identity after Definition initialization.
type DefinitionModel interface {
	BaseChatModel
	ModelIdentity() agentschema.CapabilityIdentity
}

// ToolCallingChatModel can derive an immutable model with bound tools.
type ToolCallingChatModel interface {
	BaseChatModel
	WithTools(tools []*agentschema.ToolInfo) (ToolCallingChatModel, error)
}

// ConcatMessageStream drains and strictly merges a message stream.
func ConcatMessageStream(stream *agentstream.StreamReader[*agentschema.Message]) (*agentschema.Message, error) {
	defer stream.Close()
	assembler := agentschema.NewMessageAssembler()
	for {
		message, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return assembler.Message()
		}
		if err != nil {
			return nil, err
		}
		if err := assembler.Append(message); err != nil {
			return nil, err
		}
	}
}

// ModelFinishReasonClass is the provider-neutral meaning of a raw finish reason.
type ModelFinishReasonClass string

const (
	ModelFinishReasonOther         ModelFinishReasonClass = "other"
	ModelFinishReasonOutputLimit   ModelFinishReasonClass = "output_limit"
	ModelFinishReasonContextLimit  ModelFinishReasonClass = "context_limit"
	ModelFinishReasonContentFilter ModelFinishReasonClass = "content_filter"
	ModelFinishReasonIncomplete    ModelFinishReasonClass = "incomplete"
)

func ClassifyModelFinishReason(reason string) ModelFinishReasonClass {
	normalized := strings.Join(strings.Fields(strings.ReplaceAll(strings.ToLower(strings.TrimSpace(reason)), "-", "_")), "_")
	switch normalized {
	case "length", "max_tokens", "max_output_tokens", "token_limit":
		return ModelFinishReasonOutputLimit
	case "model_context_window_exceeded", "context_window_exceeded", "context_length_exceeded":
		return ModelFinishReasonContextLimit
	case "content_filter", "safety", "recitation", "blocklist", "prohibited_content", "spii", "language",
		"image_safety", "image_prohibited_content", "image_recitation":
		return ModelFinishReasonContentFilter
	case "incomplete", "malformed_function_call", "unexpected_tool_call", "too_many_tool_calls", "image_other", "no_image":
		return ModelFinishReasonIncomplete
	default:
		return ModelFinishReasonOther
	}
}

func (c ModelFinishReasonClass) Incomplete() bool { return c.TerminalReason() != "" }

func (c ModelFinishReasonClass) TerminalReason() string {
	switch c {
	case ModelFinishReasonOutputLimit:
		return agentschema.ModelOutputTruncatedReason
	case ModelFinishReasonContextLimit:
		return agentschema.ModelContextWindowExceededReason
	case ModelFinishReasonContentFilter:
		return agentschema.ModelOutputFilteredReason
	case ModelFinishReasonIncomplete:
		return agentschema.ModelOutputIncompleteReason
	default:
		return ""
	}
}

func ClassifyResponseFinishReason(meta *agentschema.ResponseMeta) (string, ModelFinishReasonClass) {
	if meta == nil {
		return "", ModelFinishReasonOther
	}
	reason := strings.TrimSpace(meta.FinishReason)
	return reason, ClassifyModelFinishReason(reason)
}

func IsModelIncompleteTerminalReason(reason string) bool {
	switch strings.TrimSpace(reason) {
	case agentschema.ModelOutputTruncatedReason, agentschema.ModelContextWindowExceededReason,
		agentschema.ModelOutputFilteredReason, agentschema.ModelOutputIncompleteReason:
		return true
	default:
		return false
	}
}

// ModelCall is the final provider-neutral request before adapter invocation.
type ModelCall struct {
	Model     BaseChatModel
	Messages  []*agentschema.Message
	Options   []ModelOption
	Streaming bool
}

// ModelRequestSnapshot is an immutable side-fork handle over one final model call.
type ModelRequestSnapshot struct {
	model                BaseChatModel
	modelIdentity        agentschema.CapabilityIdentity
	inputEstimator       InputEstimator
	messages             []*agentschema.Message
	options              []ModelOption
	streaming            bool
	stablePrefixMessages int
}

// SnapshotMetadata carries runtime-verified request provenance.
type SnapshotMetadata struct {
	ModelIdentity        agentschema.CapabilityIdentity
	InputEstimator       InputEstimator
	StablePrefixMessages int
}

func (call *ModelCall) Snapshot() *ModelRequestSnapshot {
	return CaptureModelRequest(call, SnapshotMetadata{})
}

func CaptureModelRequest(call *ModelCall, metadata SnapshotMetadata) *ModelRequestSnapshot {
	if call == nil {
		return nil
	}
	identity := metadata.ModelIdentity
	if m, ok := call.Model.(DefinitionModel); ok {
		identity = m.ModelIdentity()
	}
	estimator := metadata.InputEstimator
	if m, ok := call.Model.(ModelInputEstimator); ok {
		estimator = m.InputEstimator()
	}
	return &ModelRequestSnapshot{
		model: call.Model, modelIdentity: identity, inputEstimator: estimator,
		messages:             agentschema.CloneMessages(call.Messages),
		options:              append([]ModelOption(nil), call.Options...),
		streaming:            call.Streaming,
		stablePrefixMessages: min(max(0, metadata.StablePrefixMessages), len(call.Messages)),
	}
}

func (s *ModelRequestSnapshot) EstimateInput() (InputSize, error) {
	if s == nil {
		return InputSize{}, errors.New("model request snapshot is unavailable")
	}
	return s.inputEstimator.Estimate(s.messages, s.ResolvedOptions().Tools)
}

func (s *ModelRequestSnapshot) ModelIdentity() agentschema.CapabilityIdentity {
	if s == nil {
		return agentschema.CapabilityIdentity{}
	}
	return s.modelIdentity
}

func (s *ModelRequestSnapshot) Messages() []*agentschema.Message {
	if s == nil {
		return nil
	}
	return agentschema.CloneMessages(s.messages)
}

func (s *ModelRequestSnapshot) ResolvedOptions() *Options {
	if s == nil {
		return &Options{}
	}
	return GetCommonOptions(&Options{}, s.options...)
}

func (s *ModelRequestSnapshot) StablePrefixMessages() int {
	if s == nil {
		return 0
	}
	return min(max(0, s.stablePrefixMessages), len(s.messages))
}

func (s *ModelRequestSnapshot) Streaming() bool { return s != nil && s.streaming }

func (s *ModelRequestSnapshot) clone(messages []*agentschema.Message, options []ModelOption, stablePrefix int) *ModelRequestSnapshot {
	return &ModelRequestSnapshot{
		model: s.model, modelIdentity: s.modelIdentity, inputEstimator: s.inputEstimator,
		messages: messages, options: options, streaming: s.streaming, stablePrefixMessages: stablePrefix,
	}
}

func (s *ModelRequestSnapshot) Append(messages ...*agentschema.Message) *ModelRequestSnapshot {
	if s == nil {
		return nil
	}
	appended := append(agentschema.CloneMessages(s.messages), agentschema.CloneMessages(messages)...)
	return s.clone(appended, append([]ModelOption(nil), s.options...), s.StablePrefixMessages())
}

func (s *ModelRequestSnapshot) WithMessages(messages []*agentschema.Message) *ModelRequestSnapshot {
	if s == nil {
		return nil
	}
	return s.clone(agentschema.CloneMessages(messages), append([]ModelOption(nil), s.options...), 0)
}

func (s *ModelRequestSnapshot) WithOptions(options ...ModelOption) *ModelRequestSnapshot {
	if s == nil {
		return nil
	}
	opts := append(append([]ModelOption(nil), s.options...), options...)
	return s.clone(agentschema.CloneMessages(s.messages), opts, s.StablePrefixMessages())
}

func (s *ModelRequestSnapshot) Generate(ctx context.Context) (*agentschema.Message, error) {
	if s == nil || s.model == nil {
		return nil, errors.New("model request snapshot is unavailable")
	}
	return s.model.Generate(ctx, agentschema.CloneMessages(s.messages), s.options...)
}

func (s *ModelRequestSnapshot) Stream(ctx context.Context) (*agentstream.StreamReader[*agentschema.Message], error) {
	if s == nil || s.model == nil {
		return nil, errors.New("model request snapshot is unavailable")
	}
	return s.model.Stream(ctx, agentschema.CloneMessages(s.messages), s.options...)
}

// Complete executes one buffered side call with bounded retry.
func (s *ModelRequestSnapshot) Complete(ctx context.Context, maximum int, retry *agentretry.RetryConfig) (*agentschema.Message, error) {
	if s == nil || s.model == nil {
		return nil, errors.New("model request snapshot is unavailable")
	}
	return agentretry.ExecuteModelAttempts(ctx, maximum, retry, func(int) (agentretry.ModelAttemptResult, error) {
		result := agentretry.ModelAttemptResult{OutputState: agentretry.ModelOutputNone, Review: agentretry.ModelOutputAccept}
		if !s.Streaming() {
			result.Message, result.Failure = agentasync.AwaitContextCall(ctx, func() (*agentschema.Message, error) { return s.Generate(ctx) }, nil, nil)
		} else {
			stream, err := agentasync.AwaitContextCall(ctx, func() (*agentstream.StreamReader[*agentschema.Message], error) { return s.Stream(ctx) }, nil, func(sr *agentstream.StreamReader[*agentschema.Message]) {
				if sr != nil {
					sr.Close()
				}
			})
			if err != nil {
				result.Failure = err
				return result, nil
			}
			if stream == nil {
				return result, errors.New("model side call returned a nil stream")
			}
			defer func() {
				if ctx.Err() == nil {
					stream.Close()
					return
				}
				agentasync.SafeGo(stream.Close, func(err error) { slog.Error("Close cancelled model side stream failed", "error", err) })
			}()
			assembler := agentschema.NewMessageAssembler()
			for {
				chunk, err := agentasync.AwaitContextCall(ctx, stream.Recv, stream.Close, nil)
				if errors.Is(err, io.EOF) {
					result.Message, result.Failure = assembler.Message()
					break
				}
				if err != nil {
					result.Failure = err
					break
				}
				result.OutputState = agentretry.ModelOutputPartial
				if err := assembler.Append(chunk); err != nil {
					return result, err
				}
			}
		}
		if result.Failure == nil {
			if result.Message == nil {
				return result, errors.New("model side call returned no response")
			}
			result.OutputState = agentretry.ModelOutputComplete
		}
		return result, nil
	}, nil)
}

// ModelRequestInspection is a detached, non-executable view of a request assembled by Session.Inspect.
type ModelRequestInspection struct {
	Messages             []*agentschema.Message
	Options              Options
	Streaming            bool
	StablePrefixMessages int
	inputEstimator       InputEstimator
}

func (r ModelRequestInspection) EstimateInput() (InputSize, error) {
	return r.inputEstimator.Estimate(r.Messages, r.Options.Tools)
}

func InspectModelRequest(snapshot *ModelRequestSnapshot) ModelRequestInspection {
	if snapshot == nil {
		return ModelRequestInspection{}
	}
	return ModelRequestInspection{
		Messages: snapshot.Messages(), Options: *snapshot.ResolvedOptions(),
		Streaming: snapshot.Streaming(), StablePrefixMessages: snapshot.StablePrefixMessages(),
		inputEstimator: snapshot.inputEstimator,
	}
}

// ModelOutput is a detached response and request snapshot for business review.
type ModelOutput struct {
	Attempt int
	Message *agentschema.Message
	Request *ModelRequestSnapshot
}

// ModelOutputReview permits only acceptance or bounded, attributed feedback.
type ModelOutputReview struct {
	Action   agentretry.ModelOutputAction
	Feedback []agentschema.ContextFragment
	Reason   string
}

const modelFeedbackMaxBytes = 64 * 1024

// ModelFeedbackMessages renders bounded, attributed model feedback.
func ModelFeedbackMessages(fragments []agentschema.ContextFragment) ([]*agentschema.Message, error) {
	var messages []*agentschema.Message
	total := 0
	for _, f := range fragments {
		if f.Source == "" || f.Purpose == "" || f.HardLimit <= 0 {
			return nil, errors.New("model output feedback requires source, purpose, and a positive hard limit")
		}
		total += len(f.Content)
		if len(f.Content) > f.HardLimit || total > modelFeedbackMaxBytes {
			return nil, errors.New("model output feedback exceeds its byte limit")
		}
		role := f.Role
		if role == "" {
			role = agentschema.User
		}
		if role != agentschema.User && role != agentschema.Assistant {
			return nil, errors.New("model output feedback must use user or assistant role")
		}
		messages = append(messages, &agentschema.Message{Role: role, Content: fmt.Sprintf("[source=%s; purpose=%s]\n%s", f.Source, f.Purpose, f.Content)})
	}
	return messages, nil
}

// LatestPromptUsage returns the most recent assistant message's observed prompt
// tokens, matching input estimate, and cached tokens for snap's model identity.
func LatestPromptUsage(snap *ModelRequestSnapshot) (prompt, est, cached int) {
	if snap == nil {
		return 0, 0, 0
	}
	id := snap.ModelIdentity()
	if strings.TrimSpace(id.Kind) == "" || id.Version == 0 {
		return 0, 0, 0
	}
	msgs := snap.Messages()
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if m == nil || m.Role != agentschema.Assistant || m.ResponseMeta == nil || m.ResponseMeta.Usage == nil || m.ResponseMeta.Usage.PromptTokens <= 0 {
			continue
		}
		if ie := m.ResponseMeta.InputEstimate; ie != nil && ie.Version == InputEstimateVersion && ie.Tokens > 0 && ie.Model == id {
			return m.ResponseMeta.Usage.PromptTokens, ie.Tokens, m.ResponseMeta.Usage.PromptTokenDetails.CachedTokens
		}
		return 0, 0, 0
	}
	return 0, 0, 0
}
