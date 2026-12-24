// Package openairesponses adapts OpenAI Responses endpoints to Denova's
// provider-neutral agent model contract.
package openairesponses

import (
	"context"
	"fmt"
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
	"github.com/openai/openai-go/v3/responses"
)

type (
	StoreMode        string
	ReasoningSummary string
	ReasoningContext string
)

const (
	StoreModeOmit  StoreMode = "omit"
	StoreModeFalse StoreMode = "false"
	StoreModeTrue  StoreMode = "true"

	ReasoningSummaryOmit ReasoningSummary = "omit"
	ReasoningSummaryAuto ReasoningSummary = "auto"

	ReasoningContextOmit        ReasoningContext = "omit"
	ReasoningContextAuto        ReasoningContext = "auto"
	ReasoningContextCurrentTurn ReasoningContext = "current_turn"
	ReasoningContextAllTurns    ReasoningContext = "all_turns"
)

// Compatibility describes Responses-dialect traits.
type Compatibility struct {
	Store                     StoreMode         `json:"store,omitempty"`
	IncludeEncryptedReasoning bool              `json:"include_encrypted_reasoning,omitempty"`
	SupportsReasoningEffort   *bool             `json:"supports_reasoning_effort,omitempty"`
	EffortMap                 map[string]string `json:"effort_map,omitempty"`
	ReasoningContext          ReasoningContext  `json:"reasoning_context,omitempty"`
	ReasoningSummary          ReasoningSummary  `json:"reasoning_summary,omitempty"`
	SupportsToolChoice        *bool             `json:"supports_tool_choice,omitempty"`
	ExtraBody                 map[string]any    `json:"extra_body,omitempty"`
}

func resolveCompatibility(config providers.ModelConfig) (Compatibility, error) {
	var c Compatibility
	if err := providers.DecodeProtocolOptions(config.ProtocolOptions, &c); err != nil {
		return Compatibility{}, fmt.Errorf("openai responses compatibility: %w", err)
	}
	if err := llmhttp.CheckEnum("openai responses compatibility", "store mode", &c.Store, StoreModeOmit, StoreModeOmit, StoreModeFalse, StoreModeTrue); err != nil {
		return Compatibility{}, err
	}
	if err := llmhttp.CheckEnum("openai responses compatibility", "reasoning summary", &c.ReasoningSummary, ReasoningSummaryOmit, ReasoningSummaryOmit, ReasoningSummaryAuto); err != nil {
		return Compatibility{}, err
	}
	if err := llmhttp.CheckEnum("openai responses compatibility", "reasoning context", &c.ReasoningContext, ReasoningContextOmit, ReasoningContextOmit, ReasoningContextAuto, ReasoningContextCurrentTurn, ReasoningContextAllTurns); err != nil {
		return Compatibility{}, err
	}
	llmhttp.DefaultBool(&c.SupportsReasoningEffort, true)
	llmhttp.DefaultBool(&c.SupportsToolChoice, true)
	if err := llmhttp.ValidateEffortMap("openai responses compatibility", c.EffortMap); err != nil {
		return Compatibility{}, err
	}
	return c, nil
}

func (c Compatibility) mappedEffort(level providers.ThinkingLevel) (string, bool) {
	return llmhttp.MappedEffort(*c.SupportsReasoningEffort, c.EffortMap, level, "none")
}

type Adapter struct{}

func NewAdapter() *Adapter                { return &Adapter{} }
func (*Adapter) ID() providers.ProtocolID { return providers.ProtocolOpenAIResponses }

type ChatModel struct {
	client        sdk.Client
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
	cloned, err := llmhttp.ValidateConfig(config, providers.ProtocolOpenAIResponses, "openai responses")
	if err != nil {
		return nil, err
	}
	compat, err := resolveCompatibility(cloned)
	if err != nil {
		return nil, err
	}
	return &ChatModel{
		client: sdk.NewClient(openaiclient.Options(cloned)...),
		config: cloned, compatibility: compat, options: &agentmodel.Options{},
	}, nil
}

func (*Adapter) ListModels(ctx context.Context, config providers.ModelConfig) ([]providers.ModelInfo, error) {
	if config.Protocol != providers.ProtocolOpenAIResponses {
		return nil, fmt.Errorf("openai responses model listing: protocol must be %q", providers.ProtocolOpenAIResponses)
	}
	return openaiclient.ListModels(ctx, config)
}

func (m *ChatModel) Generate(ctx context.Context, input []*agentschema.Message, opts ...agentmodel.ModelOption) (*agentschema.Message, error) {
	params, reqOpts, err := m.request(input, agentmodel.BindContextSessionKey(ctx, m.options, opts...)...)
	if err != nil {
		return nil, err
	}
	var rawResp *http.Response
	resp, err := m.client.Responses.New(ctx, params, append(reqOpts, option.WithResponseInto(&rawResp))...)
	if err != nil {
		return nil, llmhttp.CallError(ctx, err, openaiclient.AdaptAPIError)
	}
	if err := responseFailure(resp, rawResp); err != nil {
		return nil, err
	}
	return responseMessage(resp, rawResp, m.config)
}

func (m *ChatModel) Stream(ctx context.Context, input []*agentschema.Message, opts ...agentmodel.ModelOption) (*agentstream.StreamReader[*agentschema.Message], error) {
	params, reqOpts, err := m.request(input, agentmodel.BindContextSessionKey(ctx, m.options, opts...)...)
	if err != nil {
		return nil, err
	}
	var rawResp *http.Response
	providerStream := m.client.Responses.NewStreaming(ctx, params, append(reqOpts, option.WithResponseInto(&rawResp))...)
	if err := providerStream.Err(); err != nil {
		_ = providerStream.Close()
		return nil, llmhttp.CallError(ctx, err, openaiclient.AdaptAPIError)
	}
	return llmhttp.RunStream(func(send func(*agentschema.Message, error) bool) {
		defer providerStream.Close()
		state := &streamState{rawResponse: rawResp, config: m.config, toolIndices: map[string]int{}}
		for providerStream.Next() {
			msg, eventErr := state.convert(providerStream.Current())
			if eventErr != nil {
				send(nil, eventErr)
				return
			}
			if msg != nil && send(msg, nil) {
				return
			}
		}
		if err := providerStream.Err(); err != nil {
			send(nil, llmhttp.CallError(ctx, err, openaiclient.AdaptAPIError))
		}
	}), nil
}

func (m *ChatModel) WithTools(tools []*agentschema.ToolInfo) (agentmodel.ToolCallingChatModel, error) {
	if m == nil {
		return nil, fmt.Errorf("openai responses: nil receiver")
	}
	clone := *m
	clone.options = agentmodel.GetCommonOptions(m.options, agentmodel.WithTools(tools))
	return &clone, nil
}

func responseFailure(resp *responses.Response, rawResp *http.Response) error {
	if resp == nil {
		return fmt.Errorf("openai responses: nil response")
	}
	if resp.Status != responses.ResponseStatusFailed {
		return nil
	}
	msg := strings.TrimSpace(resp.Error.Message)
	if resp.Error.Code != "" {
		if msg != "" {
			msg = string(resp.Error.Code) + ": " + msg
		} else {
			msg = string(resp.Error.Code)
		}
	}
	return &providers.APIError{
		RequestID: openaiclient.ResponseRequestID(rawResp), Code: string(resp.Error.Code),
		RetryAfter: providers.RetryAfterDelay(rawResp), Message: msg,
	}
}
