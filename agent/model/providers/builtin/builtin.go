// Package builtin assembles Denova's built-in protocol adapters and provider presets.
package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/alfredxw/denova/agent"
	agentmodel "github.com/alfredxw/denova/agent/model"
	"github.com/alfredxw/denova/agent/model/providers"
	"github.com/alfredxw/denova/agent/model/providers/protocols/anthropicmessages"
	"github.com/alfredxw/denova/agent/model/providers/protocols/googlegenerativeai"
	"github.com/alfredxw/denova/agent/model/providers/protocols/openaichatcompletions"
	"github.com/alfredxw/denova/agent/model/providers/protocols/openairesponses"
	agentstream "github.com/alfredxw/denova/agent/model/stream"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

type modelDefinition struct {
	config    providers.ModelConfig
	configErr error
	once      sync.Once
	model     agentmodel.ToolCallingChatModel
	identity  agentschema.CapabilityIdentity
	err       error
}

// Model declares a model from the built-in provider catalog.
func Model(config providers.ModelConfig) agentmodel.BaseChatModel {
	cloned, err := config.Clone()
	return &modelDefinition{config: cloned, configErr: err}
}

func (d *modelDefinition) InitializeDefinition(ctx context.Context) error {
	if d == nil {
		return errors.New("built-in Model Definition is nil")
	}
	d.once.Do(func() {
		if d.configErr != nil {
			d.err = d.configErr
			return
		}
		registry, err := NewRegistry()
		if err != nil {
			d.err = err
			return
		}
		if d.model, d.config, d.err = registry.NewChatModelWithResolvedConfig(ctx, d.config); d.err != nil {
			return
		}
		d.identity, d.err = providers.ModelIdentity(d.config)
	})
	return d.err
}

func (d *modelDefinition) ModelIdentity() agentschema.CapabilityIdentity {
	if d.InitializeDefinition(context.Background()) != nil {
		return agentschema.CapabilityIdentity{}
	}
	return d.identity
}

func (d *modelDefinition) InputEstimator() agentmodel.InputEstimator {
	if d.InitializeDefinition(context.Background()) != nil {
		return agentmodel.InputEstimator{}
	}
	return d.config.InputEstimator()
}

func (d *modelDefinition) Generate(ctx context.Context, input []*agentschema.Message, opts ...agentmodel.ModelOption) (*agentschema.Message, error) {
	if err := d.InitializeDefinition(ctx); err != nil {
		return nil, err
	}
	return d.model.Generate(ctx, input, opts...)
}

func (d *modelDefinition) Stream(ctx context.Context, input []*agentschema.Message, opts ...agentmodel.ModelOption) (*agentstream.StreamReader[*agentschema.Message], error) {
	if err := d.InitializeDefinition(ctx); err != nil {
		return nil, err
	}
	return d.model.Stream(ctx, input, opts...)
}

func (d *modelDefinition) WithTools(tools []*agentschema.ToolInfo) (agentmodel.ToolCallingChatModel, error) {
	if err := d.InitializeDefinition(context.Background()); err != nil {
		return nil, err
	}
	return d.model.WithTools(tools)
}

var (
	_ agent.DefinitionInitializer   = (*modelDefinition)(nil)
	_ agentmodel.DefinitionModel    = (*modelDefinition)(nil)
	_ agentmodel.ToolCallingChatModel = (*modelDefinition)(nil)
)

// NewRegistry returns a fully validated, independent built-in registry.
func NewRegistry() (*providers.Registry, error) {
	registry := providers.NewRegistry()
	for _, adapter := range []providers.ProtocolAdapter{
		openaichatcompletions.NewAdapter(),
		openairesponses.NewAdapter(),
		anthropicmessages.NewAdapter(),
		googlegenerativeai.NewAdapter(),
	} {
		if err := registry.RegisterProtocol(adapter); err != nil {
			return nil, fmt.Errorf("build provider registry: %w", err)
		}
	}
	presets, err := providerPresets()
	if err != nil {
		return nil, fmt.Errorf("build provider presets: %w", err)
	}
	for _, preset := range presets {
		if err := registry.RegisterProviderPreset(preset); err != nil {
			return nil, fmt.Errorf("build provider registry: %w", err)
		}
	}
	return registry, nil
}

func providerPresets() ([]providers.ProviderPreset, error) {
	var encErr error
	encode := func(v any) json.RawMessage {
		if encErr != nil {
			return nil
		}
		raw, err := providers.EncodeProtocolOptions(v)
		if err != nil {
			encErr = err
		}
		return raw
	}
	falseVal := false
	openAIChat := encode(openaichatcompletions.Compatibility{})
	openAIResponses := encode(openairesponses.Compatibility{
		Store: openairesponses.StoreModeFalse, IncludeEncryptedReasoning: true,
		ReasoningContext: openairesponses.ReasoningContextAllTurns, ReasoningSummary: openairesponses.ReasoningSummaryAuto,
	})
	deepSeekChat := encode(openaichatcompletions.Compatibility{
		ThinkingToggle: openaichatcompletions.ThinkingToggleNested, ReasoningReplay: openaichatcompletions.ReasoningReplayAlways,
		ReasoningContentField: "reasoning_content", EffortMap: map[string]string{"off": "", "medium": "high"},
	})
	deepSeekResponses := encode(openairesponses.Compatibility{
		Store: openairesponses.StoreModeOmit, ReasoningSummary: openairesponses.ReasoningSummaryOmit,
		EffortMap: map[string]string{"medium": "high"},
	})
	minimaxChat := encode(openaichatcompletions.Compatibility{
		ThinkingToggle: openaichatcompletions.ThinkingToggleAdaptive, SupportsReasoningEffort: &falseVal,
		ReasoningContentField: "reasoning_content", ReasoningReplay: openaichatcompletions.ReasoningReplayToolCalls,
		MaxTokensField: openaichatcompletions.MaxTokensFieldMaxCompletionTokens, RepairInlineThinking: true, RequestReasoningSplit: true,
	})
	minimaxAnthropic := encode(anthropicmessages.Compatibility{
		ThinkingMode: anthropicmessages.ThinkingModeAdaptive, SupportsEffort: &falseVal, DefaultMaxOutputTokens: 65536,
	})
	anthropicNative := encode(anthropicmessages.Compatibility{
		ThinkingMode: anthropicmessages.ThinkingModeAdaptive, DefaultMaxOutputTokens: 65536,
	})
	deepSeekAnthropic := encode(anthropicmessages.Compatibility{
		ThinkingMode: anthropicmessages.ThinkingModeBudget, DefaultThinkingBudget: 8192,
		DefaultMaxOutputTokens: 65536, EffortMap: map[string]string{"medium": "high"},
	})
	anthropicCompatible := encode(anthropicmessages.Compatibility{
		ThinkingMode: anthropicmessages.ThinkingModeNone, DefaultMaxOutputTokens: 65536,
	})
	veniceChat := encode(openaichatcompletions.Compatibility{SupportsStreamUsage: &falseVal})
	if encErr != nil {
		return nil, encErr
	}
	chatEP := func(baseURL string, mapping *providers.SessionKeyMapping) map[providers.ProtocolID]providers.EndpointPreset {
		return map[providers.ProtocolID]providers.EndpointPreset{
			providers.ProtocolOpenAIChatCompletions: {BaseURL: baseURL, ProtocolOptions: openAIChat, SessionKeyMapping: mapping},
		}
	}
	openAISessionKey := &providers.SessionKeyMapping{Location: providers.SessionKeyLocationBody, Name: "prompt_cache_key"}
	presets := []providers.ProviderPreset{
		{ID: providers.ProviderOpenAI, Name: "OpenAI", DefaultProtocol: providers.ProtocolOpenAIResponses, Endpoints: map[providers.ProtocolID]providers.EndpointPreset{
			providers.ProtocolOpenAIResponses:       {BaseURL: "https://api.openai.com/v1", ProtocolOptions: openAIResponses, SessionKeyMapping: openAISessionKey},
			providers.ProtocolOpenAIChatCompletions: {BaseURL: "https://api.openai.com/v1", ProtocolOptions: openAIChat, SessionKeyMapping: openAISessionKey},
		}},
		{ID: providers.ProviderDeepSeek, Name: "DeepSeek", DefaultProtocol: providers.ProtocolOpenAIChatCompletions, Endpoints: map[providers.ProtocolID]providers.EndpointPreset{
			providers.ProtocolOpenAIChatCompletions: {BaseURL: "https://api.deepseek.com", ProtocolOptions: deepSeekChat},
			providers.ProtocolOpenAIResponses:       {BaseURL: "https://api.deepseek.com", ProtocolOptions: deepSeekResponses},
			providers.ProtocolAnthropicMessages:     {BaseURL: "https://api.deepseek.com/anthropic", ProtocolOptions: deepSeekAnthropic},
		}},
		{ID: providers.ProviderAnthropic, Name: "Anthropic", DefaultProtocol: providers.ProtocolAnthropicMessages, Endpoints: map[providers.ProtocolID]providers.EndpointPreset{
			providers.ProtocolAnthropicMessages: {BaseURL: "https://api.anthropic.com", ProtocolOptions: anthropicNative},
		}},
		{ID: providers.ProviderGoogle, Name: "Google Gemini", DefaultProtocol: providers.ProtocolOpenAIChatCompletions, Endpoints: map[providers.ProtocolID]providers.EndpointPreset{
			providers.ProtocolOpenAIChatCompletions: {BaseURL: "https://generativelanguage.googleapis.com/v1beta/openai", ProtocolOptions: openAIChat},
			providers.ProtocolGoogleGenerativeAI:    {BaseURL: "https://generativelanguage.googleapis.com"},
		}},
		{ID: providers.ProviderOpenAICompatible, Name: "Compatible / Custom Endpoint", DefaultProtocol: providers.ProtocolOpenAIChatCompletions, Endpoints: map[providers.ProtocolID]providers.EndpointPreset{
			providers.ProtocolOpenAIChatCompletions: {ProtocolOptions: openAIChat},
			providers.ProtocolOpenAIResponses:       {},
			providers.ProtocolAnthropicMessages:     {ProtocolOptions: anthropicCompatible},
		}},
		{ID: "fireworks", Name: "Fireworks AI", DefaultProtocol: providers.ProtocolOpenAIChatCompletions, Endpoints: chatEP("https://api.fireworks.ai/inference/v1", &providers.SessionKeyMapping{Location: providers.SessionKeyLocationHeader, Name: "X-Session-Affinity"})},
		{ID: "openrouter", Name: "OpenRouter", DefaultProtocol: providers.ProtocolOpenAIChatCompletions, Endpoints: chatEP("https://openrouter.ai/api/v1", &providers.SessionKeyMapping{Location: providers.SessionKeyLocationHeader, Name: "X-Session-Id"})},
		{ID: "venice", Name: "Venice AI", DefaultProtocol: providers.ProtocolOpenAIChatCompletions, Endpoints: map[providers.ProtocolID]providers.EndpointPreset{
			providers.ProtocolOpenAIChatCompletions: {BaseURL: "https://api.venice.ai/api/v1", ProtocolOptions: veniceChat},
		}},
		{ID: providers.ProviderMiniMax, Name: "MiniMax", DefaultProtocol: providers.ProtocolAnthropicMessages, Endpoints: map[providers.ProtocolID]providers.EndpointPreset{
			providers.ProtocolOpenAIChatCompletions: {BaseURL: "https://api.minimax.io/v1", ProtocolOptions: minimaxChat},
			providers.ProtocolAnthropicMessages:     {BaseURL: "https://api.minimax.io/anthropic", ProtocolOptions: minimaxAnthropic},
		}},
		{ID: providers.ProviderMiniMaxCN, Name: "MiniMax China", DefaultProtocol: providers.ProtocolAnthropicMessages, Endpoints: map[providers.ProtocolID]providers.EndpointPreset{
			providers.ProtocolOpenAIChatCompletions: {BaseURL: "https://api.minimaxi.com/v1", ProtocolOptions: minimaxChat},
			providers.ProtocolAnthropicMessages:     {BaseURL: "https://api.minimaxi.com/anthropic", ProtocolOptions: minimaxAnthropic},
		}},
		{ID: "zai", Name: "Z.AI", DefaultProtocol: providers.ProtocolAnthropicMessages, Endpoints: map[providers.ProtocolID]providers.EndpointPreset{
			providers.ProtocolAnthropicMessages: {BaseURL: "https://api.z.ai/api/anthropic", ProtocolOptions: anthropicCompatible},
		}},
	}
	for _, spec := range []struct {
		id      providers.ProviderID
		name    string
		baseURL string
	}{
		{"groq", "Groq", "https://api.groq.com/openai/v1"},
		{"cerebras", "Cerebras", "https://api.cerebras.ai/v1"},
		{"huggingface", "Hugging Face", "https://router.huggingface.co/v1"},
		{"together", "Together AI", "https://api.together.xyz/v1"},
		{"nvidia", "NVIDIA NIM", "https://integrate.api.nvidia.com/v1"},
		{"novita", "Novita AI", "https://api.novita.ai/openai/v1"},
		{"xai", "xAI", "https://api.x.ai/v1"},
		{"mistral", "Mistral AI", "https://api.mistral.ai/v1"},
		{"moonshot", "Moonshot AI", "https://api.moonshot.ai/v1"},
		{"alibaba", "Alibaba Cloud Model Studio", "https://coding-intl.dashscope.aliyuncs.com/v1"},
		{"zhipu", "Zhipu AI", "https://open.bigmodel.cn/api/coding/paas/v4"},
		{"siliconflow", "SiliconFlow", "https://api.siliconflow.cn/v1"},
		{providers.ProviderVolcengine, "Volcengine Ark", "https://ark.cn-beijing.volces.com/api/v3"},
		{"synthetic", "Synthetic", "https://api.synthetic.new/openai/v1"},
		{"baseten", "Baseten", "https://inference.baseten.co/v1"},
		{"nanogpt", "NanoGPT", "https://nano-gpt.com/api/v1"},
		{"ollama", "Ollama", "http://127.0.0.1:11434/v1"},
		{"lm-studio", "LM Studio", "http://127.0.0.1:1234/v1"},
		{"litellm", "LiteLLM", "http://127.0.0.1:4000/v1"},
		{"vllm", "vLLM", "http://127.0.0.1:8000/v1"},
	} {
		presets = append(presets, providers.ProviderPreset{
			ID: spec.id, Name: spec.name, DefaultProtocol: providers.ProtocolOpenAIChatCompletions,
			Endpoints: chatEP(spec.baseURL, nil),
		})
	}
	return presets, nil
}
