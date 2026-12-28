// Package openaichatcompletions adapts OpenAI-compatible Chat Completions
// endpoints to the provider-neutral agent model contract.
package openaichatcompletions

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strings"

	agentmodel "github.com/alfredxw/denova/agent/model"
	"github.com/alfredxw/denova/agent/model/providers"
	"github.com/alfredxw/denova/agent/model/providers/protocols/internal/llmhttp"
	"github.com/alfredxw/denova/agent/model/providers/protocols/internal/openaiclient"
	agentstream "github.com/alfredxw/denova/agent/model/stream"
	agentschema "github.com/alfredxw/denova/agent/schema"
	sdk "github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
)

type (
	ThinkingToggle  string
	ReasoningReplay string
	MaxTokensField  string
)

const (
	ThinkingToggleNone           ThinkingToggle = "none"
	ThinkingToggleNested         ThinkingToggle = "nested"
	ThinkingToggleAdaptive       ThinkingToggle = "adaptive"
	ThinkingToggleEnableThinking ThinkingToggle = "enable_thinking"

	ReasoningReplayNever     ReasoningReplay = "never"
	ReasoningReplayToolCalls ReasoningReplay = "tool_calls"
	ReasoningReplayAlways    ReasoningReplay = "always"

	MaxTokensFieldMaxTokens           MaxTokensField = "max_tokens"
	MaxTokensFieldMaxCompletionTokens MaxTokensField = "max_completion_tokens"
)

// Compatibility contains endpoint-dialect traits for Chat Completions.
type Compatibility struct {
	ThinkingToggle               ThinkingToggle    `json:"thinking_toggle,omitempty"`
	SupportsReasoningEffort      *bool             `json:"supports_reasoning_effort,omitempty"`
	EffortMap                    map[string]string `json:"effort_map,omitempty"`
	ReasoningContentField        string            `json:"reasoning_content_field,omitempty"`
	ReasoningReplay              ReasoningReplay   `json:"reasoning_replay,omitempty"`
	SupportsStreamUsage          *bool             `json:"supports_stream_usage,omitempty"`
	SupportsToolChoice           *bool             `json:"supports_tool_choice,omitempty"`
	MaxTokensField               MaxTokensField    `json:"max_tokens_field,omitempty"`
	ExtraBody                    map[string]any    `json:"extra_body,omitempty"`
	RepairInlineThinking         bool              `json:"repair_inline_thinking,omitempty"`
	RequestReasoningSplit        bool              `json:"request_reasoning_split,omitempty"`
	RequiresAssistantToolContent bool              `json:"requires_assistant_tool_content,omitempty"`
}

func resolveCompatibility(config providers.ModelConfig) (Compatibility, error) {
	var c Compatibility
	if err := providers.DecodeProtocolOptions(config.ProtocolOptions, &c); err != nil {
		return Compatibility{}, fmt.Errorf("openai chat completions compatibility: %w", err)
	}
	if err := llmhttp.CheckEnum("openai chat completions compatibility", "thinking toggle", &c.ThinkingToggle, ThinkingToggleNone, ThinkingToggleNone, ThinkingToggleNested, ThinkingToggleAdaptive, ThinkingToggleEnableThinking); err != nil {
		return Compatibility{}, err
	}
	if err := llmhttp.CheckEnum("openai chat completions compatibility", "reasoning replay", &c.ReasoningReplay, ReasoningReplayNever, ReasoningReplayNever, ReasoningReplayToolCalls, ReasoningReplayAlways); err != nil {
		return Compatibility{}, err
	}
	if err := llmhttp.CheckEnum("openai chat completions compatibility", "max token field", &c.MaxTokensField, MaxTokensFieldMaxTokens, MaxTokensFieldMaxTokens, MaxTokensFieldMaxCompletionTokens); err != nil {
		return Compatibility{}, err
	}
	if c.ReasoningContentField == "" {
		c.ReasoningContentField = "reasoning_content"
	}
	c.ReasoningContentField = strings.TrimSpace(c.ReasoningContentField)
	llmhttp.DefaultBool(&c.SupportsReasoningEffort, true)
	llmhttp.DefaultBool(&c.SupportsStreamUsage, true)
	llmhttp.DefaultBool(&c.SupportsToolChoice, true)
	return c, nil
}

func (c Compatibility) mappedEffort(level providers.ThinkingLevel) (string, bool) {
	return llmhttp.MappedEffort(*c.SupportsReasoningEffort, c.EffortMap, level, "none")
}

func (c Compatibility) thinkingFields(level providers.ThinkingLevel) map[string]any {
	if level == "" || level == providers.ThinkingLevelDefault || c.ThinkingToggle == ThinkingToggleNone {
		return nil
	}
	enabled := level != providers.ThinkingLevelOff
	switch c.ThinkingToggle {
	case ThinkingToggleNested, ThinkingToggleAdaptive:
		mode := "disabled"
		if enabled {
			mode = "enabled"
			if c.ThinkingToggle == ThinkingToggleAdaptive {
				mode = "adaptive"
			}
		}
		return map[string]any{"thinking": map[string]any{"type": mode}}
	case ThinkingToggleEnableThinking:
		return map[string]any{"enable_thinking": enabled}
	}
	return nil
}

func (c Compatibility) shouldReplayReasoning(msg *agentschema.Message, level providers.ThinkingLevel) bool {
	if msg == nil || level == providers.ThinkingLevelOff {
		return false
	}
	return c.ReasoningReplay == ReasoningReplayAlways || (c.ReasoningReplay == ReasoningReplayToolCalls && len(msg.ToolCalls) > 0)
}

type Adapter struct{}

func NewAdapter() *Adapter                { return &Adapter{} }
func (*Adapter) ID() providers.ProtocolID { return providers.ProtocolOpenAIChatCompletions }

type ChatModel struct {
	client        sdk.Client
	config        providers.ModelConfig
	compatibility Compatibility
	extraFields   map[string]any
	options       *agentmodel.Options
}

func (m *ChatModel) InputEstimator() agentmodel.InputEstimator { return m.config.InputEstimator() }

var (
	_ providers.ProtocolAdapter       = (*Adapter)(nil)
	_ providers.ModelListingAdapter   = (*Adapter)(nil)
	_ agentmodel.ToolCallingChatModel = (*ChatModel)(nil)
)

func (*Adapter) New(_ context.Context, config providers.ModelConfig) (agentmodel.ToolCallingChatModel, error) {
	cloned, err := llmhttp.ValidateConfig(config, providers.ProtocolOpenAIChatCompletions, "openai chat completions")
	if err != nil {
		return nil, err
	}
	compat, err := resolveCompatibility(cloned)
	if err != nil {
		return nil, err
	}
	extraFields := maps.Clone(compat.ExtraBody)
	if extraFields == nil {
		extraFields = map[string]any{}
	}
	if compat.RequestReasoningSplit {
		extraFields["reasoning_split"] = true
	}
	// Layer SSE heartbeat filtering above llmhttp so raw provider heartbeats
	// reset stream/run idle liveness before comments and ping frames are stripped.
	httpClient := wrapSSEHeartbeatClient(llmhttp.Client(cloned.HTTPClient))
	return &ChatModel{
		client: sdk.NewClient(openaiclient.OptionsWithHTTPClient(cloned, httpClient)...), config: cloned,
		compatibility: compat, extraFields: extraFields, options: &agentmodel.Options{},
	}, nil
}

func (*Adapter) ListModels(ctx context.Context, config providers.ModelConfig) ([]providers.ModelInfo, error) {
	if config.Protocol != providers.ProtocolOpenAIChatCompletions {
		return nil, fmt.Errorf("openai chat completions model listing: protocol must be %q", providers.ProtocolOpenAIChatCompletions)
	}
	return openaiclient.ListModels(ctx, config)
}

func (m *ChatModel) Generate(ctx context.Context, input []*agentschema.Message, opts ...agentmodel.ModelOption) (*agentschema.Message, error) {
	params, reqOpts, err := m.request(input, false, agentmodel.BindContextSessionKey(ctx, m.options, opts...)...)
	if err != nil {
		return nil, err
	}
	var rawResp *http.Response
	resp, err := m.client.Chat.Completions.New(ctx, params, append(reqOpts, option.WithResponseInto(&rawResp))...)
	if err != nil {
		return nil, llmhttp.CallError(ctx, err, openaiclient.AdaptAPIError)
	}
	msg, err := responseMessage(resp, rawResp, m.config, m.compatibility.ReasoningContentField)
	if err != nil {
		return nil, err
	}
	if msg == nil {
		return nil, fmt.Errorf("openai chat completion: response has no choice with index 0")
	}
	if m.compatibility.RepairInlineThinking {
		stripInlineThink(msg)
	}
	return msg, nil
}

func (m *ChatModel) Stream(ctx context.Context, input []*agentschema.Message, opts ...agentmodel.ModelOption) (*agentstream.StreamReader[*agentschema.Message], error) {
	params, reqOpts, err := m.request(input, true, agentmodel.BindContextSessionKey(ctx, m.options, opts...)...)
	if err != nil {
		return nil, err
	}
	var rawResp *http.Response
	providerStream := m.client.Chat.Completions.NewStreaming(ctx, params, append(reqOpts, option.WithResponseInto(&rawResp))...)
	if err := providerStream.Err(); err != nil {
		_ = providerStream.Close()
		return nil, llmhttp.CallError(ctx, err, openaiclient.AdaptAPIError)
	}
	return llmhttp.RunStream(func(send func(*agentschema.Message, error) bool) {
		defer providerStream.Close()
		metadataPending := true
		var continuation continuationState
		var repair *inlineThinkStreamRepair
		if m.compatibility.RepairInlineThinking {
			repair = &inlineThinkStreamRepair{}
		}
		closed := false
		emit := func(msg *agentschema.Message) {
			if closed || msg == nil {
				return
			}
			if repair != nil && emptyMessage(msg) {
				return
			}
			closed = send(msg, nil)
		}
		for providerStream.Next() {
			chunk := providerStream.Current()
			if choice, found := streamChoice(chunk.Choices); found {
				if err := continuation.add(choice.Delta.RawJSON()); err != nil {
					send(nil, err)
					return
				}
			}
			msg, ok := streamMessage(chunk, rawResp, metadataPending, string(m.config.Provider), m.compatibility.ReasoningContentField)
			if !ok {
				continue
			}
			metadataPending = false
			if repair != nil {
				repair.push(msg, emit)
			} else {
				emit(msg)
			}
			if closed {
				return
			}
		}
		if err := providerStream.Err(); err != nil {
			send(nil, llmhttp.CallError(ctx, err, openaiclient.AdaptAPIError))
			return
		}
		if repair != nil {
			repair.flush(emit)
			if closed {
				return
			}
		}
		msg, err := continuation.message(m.config)
		if err != nil {
			send(nil, err)
			return
		}
		if msg != nil {
			send(msg, nil)
		}
	}), nil
}

func (m *ChatModel) WithTools(tools []*agentschema.ToolInfo) (agentmodel.ToolCallingChatModel, error) {
	if m == nil {
		return nil, fmt.Errorf("openai chat model: nil receiver")
	}
	clone := *m
	clone.options = agentmodel.GetCommonOptions(m.options, agentmodel.WithTools(tools))
	return &clone, nil
}

type chatContinuation struct {
	ExtraContent json.RawMessage            `json:"extra_content,omitempty"`
	ToolCalls    map[string]json.RawMessage `json:"tool_calls,omitempty"`
}

type continuationState struct {
	extraContent json.RawMessage
	toolCalls    map[int]struct {
		id           string
		extraContent json.RawMessage
	}
}

func (s *continuationState) add(raw string) error {
	// Skip JSON decoding on plain text/reasoning deltas that cannot carry
	// continuation metadata or tool call IDs.
	if raw == "" || (!strings.Contains(raw, `"extra_content"`) && !strings.Contains(raw, `"tool_calls"`)) {
		return nil
	}
	var msg struct {
		ExtraContent *json.RawMessage `json:"extra_content"`
		ToolCalls    []struct {
			Index        *int             `json:"index"`
			ID           string           `json:"id"`
			ExtraContent *json.RawMessage `json:"extra_content"`
		} `json:"tool_calls"`
	}
	if err := json.Unmarshal([]byte(raw), &msg); err != nil {
		return fmt.Errorf("openai chat completions: preserve continuation: %w", err)
	}
	if msg.ExtraContent != nil {
		s.extraContent = *msg.ExtraContent
	}
	for idx, call := range msg.ToolCalls {
		if call.Index != nil {
			idx = *call.Index
		}
		if s.toolCalls == nil {
			s.toolCalls = make(map[int]struct {
				id           string
				extraContent json.RawMessage
			})
		}
		stored := s.toolCalls[idx]
		if call.ID != "" {
			stored.id = call.ID
		}
		if call.ExtraContent != nil {
			stored.extraContent = *call.ExtraContent
		}
		s.toolCalls[idx] = stored
	}
	return nil
}

func (s *continuationState) message(config providers.ModelConfig) (*agentschema.Message, error) {
	payload := chatContinuation{ExtraContent: s.extraContent}
	for _, call := range s.toolCalls {
		if len(call.extraContent) == 0 {
			continue
		}
		if payload.ToolCalls == nil {
			payload.ToolCalls = make(map[string]json.RawMessage)
		}
		payload.ToolCalls[call.id] = call.extraContent
	}
	if len(payload.ExtraContent) == 0 && len(payload.ToolCalls) == 0 {
		return nil, nil
	}
	return llmhttp.ContinuationMessage(config, payload)
}
