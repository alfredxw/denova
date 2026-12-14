// Package anthropicmessages adapts Anthropic Messages-compatible endpoints to
// Denova's provider-neutral agent model contract.
package anthropicmessages

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	agentmodel "github.com/alfredxw/denova/agent/model"
	"github.com/alfredxw/denova/agent/model/providers"
	"github.com/alfredxw/denova/agent/model/providers/protocols/internal/llmhttp"
	agentstream "github.com/alfredxw/denova/agent/model/stream"
	agentschema "github.com/alfredxw/denova/agent/schema"
	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
	"github.com/anthropics/anthropic-sdk-go/packages/param"
)

const defaultMaxOutputTokens int64 = 65536

type (
	ThinkingMode    string
	PromptCacheMode string
)

const (
	ThinkingModeNone     ThinkingMode = "none"
	ThinkingModeAdaptive ThinkingMode = "adaptive"
	ThinkingModeBudget   ThinkingMode = "budget"

	PromptCacheModeEphemeral PromptCacheMode = "ephemeral"
	PromptCacheModeDisabled  PromptCacheMode = "disabled"
)

// Compatibility describes Anthropic-dialect endpoint traits.
type Compatibility struct {
	ThinkingMode                ThinkingMode      `json:"thinking_mode,omitempty"`
	SupportsEffort              *bool             `json:"supports_effort,omitempty"`
	EffortMap                   map[string]string `json:"effort_map,omitempty"`
	ThinkingBudgets             map[string]int64  `json:"thinking_budgets,omitempty"`
	DefaultThinkingBudget       int64             `json:"default_thinking_budget,omitempty"`
	DefaultMaxOutputTokens      int64             `json:"default_max_output_tokens,omitempty"`
	SupportsToolChoice          *bool             `json:"supports_tool_choice,omitempty"`
	PromptCacheMode             PromptCacheMode   `json:"prompt_cache_mode,omitempty"`
	SupportsCacheControlOnTools *bool             `json:"supports_cache_control_on_tools,omitempty"`
	ExtraBody                   map[string]any    `json:"extra_body,omitempty"`
}

func resolveCompatibility(config providers.ModelConfig) (Compatibility, error) {
	var c Compatibility
	if err := providers.DecodeProtocolOptions(config.ProtocolOptions, &c); err != nil {
		return Compatibility{}, fmt.Errorf("anthropic messages compatibility: %w", err)
	}
	if err := llmhttp.CheckEnum("anthropic messages compatibility", "thinking mode", &c.ThinkingMode, ThinkingModeNone, ThinkingModeNone, ThinkingModeAdaptive, ThinkingModeBudget); err != nil {
		return Compatibility{}, err
	}
	if err := llmhttp.CheckEnum("anthropic messages compatibility", "prompt cache mode", &c.PromptCacheMode, PromptCacheModeEphemeral, PromptCacheModeEphemeral, PromptCacheModeDisabled); err != nil {
		return Compatibility{}, err
	}
	llmhttp.DefaultBool(&c.SupportsEffort, true)
	llmhttp.DefaultBool(&c.SupportsToolChoice, true)
	llmhttp.DefaultBool(&c.SupportsCacheControlOnTools, true)
	if c.DefaultMaxOutputTokens == 0 {
		c.DefaultMaxOutputTokens = defaultMaxOutputTokens
	}
	if c.DefaultMaxOutputTokens < 0 {
		return Compatibility{}, fmt.Errorf("anthropic messages compatibility: default max output tokens must be positive")
	}
	if c.ThinkingMode == ThinkingModeBudget && c.DefaultThinkingBudget < 1024 {
		return Compatibility{}, fmt.Errorf("anthropic messages compatibility: default thinking budget must be at least 1024")
	}
	if err := llmhttp.ValidateEffortMap("anthropic messages compatibility", c.EffortMap); err != nil {
		return Compatibility{}, err
	}
	for level, budget := range c.ThinkingBudgets {
		if strings.TrimSpace(level) == "" || budget < 1024 {
			return Compatibility{}, fmt.Errorf("anthropic messages compatibility: invalid thinking budget for %q", level)
		}
	}
	return c, nil
}

func (c Compatibility) mappedEffort(level providers.ThinkingLevel) (string, bool) {
	return llmhttp.MappedEffort(*c.SupportsEffort, c.EffortMap, level, "")
}

func (c Compatibility) thinkingBudget(level providers.ThinkingLevel) int64 {
	if budget := c.ThinkingBudgets[string(level)]; budget > 0 {
		return budget
	}
	return c.DefaultThinkingBudget
}

type Adapter struct{}

func NewAdapter() *Adapter                                 { return &Adapter{} }
func (*Adapter) ID() providers.ProtocolID                  { return providers.ProtocolAnthropicMessages }

type ChatModel struct {
	client        anthropic.Client
	config        providers.ModelConfig
	compatibility Compatibility
	options       *agentmodel.Options
}

func (m *ChatModel) InputEstimator() agentmodel.InputEstimator { return m.config.InputEstimator() }

var (
	_ providers.ProtocolAdapter       = (*Adapter)(nil)
	_ providers.ModelListingAdapter   = (*Adapter)(nil)
	_ agentmodel.ToolCallingChatModel = (*ChatModel)(nil)
)

func (*Adapter) New(_ context.Context, config providers.ModelConfig) (agentmodel.ToolCallingChatModel, error) {
	cloned, err := llmhttp.ValidateConfig(config, providers.ProtocolAnthropicMessages, "anthropic messages")
	if err != nil {
		return nil, err
	}
	compat, err := resolveCompatibility(cloned)
	if err != nil {
		return nil, err
	}
	return &ChatModel{
		client: anthropic.NewClient(anthropicClientOptions(cloned)...),
		config: cloned, compatibility: compat, options: &agentmodel.Options{},
	}, nil
}

func (*Adapter) ListModels(ctx context.Context, config providers.ModelConfig) ([]providers.ModelInfo, error) {
	if config.Protocol != providers.ProtocolAnthropicMessages {
		return nil, fmt.Errorf("anthropic messages model listing: protocol must be %q", providers.ProtocolAnthropicMessages)
	}
	client := anthropic.NewClient(anthropicClientOptions(config)...)
	pager := client.Models.ListAutoPaging(ctx, anthropic.ModelListParams{Limit: param.NewOpt(int64(1000))})
	var models []providers.ModelInfo
	for pager.Next() {
		c := pager.Current()
		models = append(models, providers.ModelInfo{ID: c.ID, DisplayName: c.DisplayName})
	}
	if err := pager.Err(); err != nil {
		return nil, adaptAPIError(err)
	}
	return llmhttp.DedupeAndSortModels(models), nil
}

func anthropicClientOptions(config providers.ModelConfig) []option.RequestOption {
	result := []option.RequestOption{
		option.WithMaxRetries(0), option.WithAPIKey(config.APIKey),
		option.WithBaseURL(config.BaseURL), option.WithHTTPClient(llmhttp.Client(config.HTTPClient)),
	}
	for _, name := range llmhttp.SortedKeys(config.Headers) {
		result = append(result, option.WithHeader(name, config.Headers[name]))
	}
	return result
}

// Generate consumes the streaming endpoint so Denova does not inherit the SDK's
// non-streaming timeout heuristic.
func (m *ChatModel) Generate(ctx context.Context, input []*agentschema.Message, opts ...agentmodel.ModelOption) (*agentschema.Message, error) {
	params, reqOpts, err := m.request(input, agentmodel.BindContextSessionKey(ctx, m.options, opts...)...)
	if err != nil {
		return nil, err
	}
	var rawResp *http.Response
	stream := m.client.Messages.NewStreaming(ctx, params, append(reqOpts, option.WithResponseInto(&rawResp))...)
	defer stream.Close()
	acc := &anthropic.Message{}
	for stream.Next() {
		if err := acc.Accumulate(stream.Current()); err != nil {
			return nil, fmt.Errorf("anthropic messages stream accumulation: %w", err)
		}
	}
	if err := stream.Err(); err != nil {
		return nil, llmhttp.CallError(ctx, err, adaptAPIError)
	}
	return responseMessage(acc, rawResp, m.config)
}

func (m *ChatModel) Stream(ctx context.Context, input []*agentschema.Message, opts ...agentmodel.ModelOption) (*agentstream.StreamReader[*agentschema.Message], error) {
	params, reqOpts, err := m.request(input, agentmodel.BindContextSessionKey(ctx, m.options, opts...)...)
	if err != nil {
		return nil, err
	}
	var rawResp *http.Response
	providerStream := m.client.Messages.NewStreaming(ctx, params, append(reqOpts, option.WithResponseInto(&rawResp))...)
	if err := providerStream.Err(); err != nil {
		_ = providerStream.Close()
		return nil, llmhttp.CallError(ctx, err, adaptAPIError)
	}
	return llmhttp.RunStream(func(send func(*agentschema.Message, error) bool) {
		defer providerStream.Close()
		acc := &anthropic.Message{}
		for providerStream.Next() {
			event := providerStream.Current()
			if err := acc.Accumulate(event); err != nil {
				send(nil, fmt.Errorf("anthropic messages stream accumulation: %w", err))
				return
			}
			msg, err := streamMessage(event, acc, rawResp, m.config)
			if err != nil {
				send(nil, err)
				return
			}
			if msg != nil && send(msg, nil) {
				return
			}
		}
		if err := providerStream.Err(); err != nil {
			send(nil, llmhttp.CallError(ctx, err, adaptAPIError))
		}
	}), nil
}

func (m *ChatModel) WithTools(tools []*agentschema.ToolInfo) (agentmodel.ToolCallingChatModel, error) {
	if m == nil {
		return nil, fmt.Errorf("anthropic messages: nil receiver")
	}
	clone := *m
	clone.options = agentmodel.GetCommonOptions(m.options, agentmodel.WithTools(tools))
	return &clone, nil
}

func adaptAPIError(err error) error {
	if err == nil {
		return nil
	}
	var providerErr *providers.APIError
	if errors.As(err, &providerErr) {
		return err
	}
	var sdkErr *anthropic.Error
	if !errors.As(err, &sdkErr) {
		return err
	}
	return &providers.APIError{
		StatusCode: sdkErr.StatusCode, Kind: string(sdkErr.Type()),
		RetryAfter: providers.RetryAfterDelay(sdkErr.Response),
		RequestID:  sdkErr.RequestID, Message: strings.TrimSpace(err.Error()), Cause: err,
	}
}
