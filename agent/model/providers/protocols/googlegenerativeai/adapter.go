// Package googlegenerativeai adapts Google Generative AI endpoints to
// Denova's provider-neutral agent model contract.
package googlegenerativeai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	agentmodel "github.com/alfredxw/denova/agent/model"
	"github.com/alfredxw/denova/agent/model/providers"
	"github.com/alfredxw/denova/agent/model/providers/protocols/internal/llmhttp"
	agentstream "github.com/alfredxw/denova/agent/model/stream"
	agentschema "github.com/alfredxw/denova/agent/schema"
	"google.golang.org/genai"
)

type ThinkingMode string

const (
	ThinkingModeNone   ThinkingMode = "none"
	ThinkingModeLevel  ThinkingMode = "level"
	ThinkingModeBudget ThinkingMode = "budget"
)

type Compatibility struct {
	APIVersion      string            `json:"api_version,omitempty"`
	ThinkingMode    ThinkingMode      `json:"thinking_mode,omitempty"`
	ThinkingLevels  map[string]string `json:"thinking_levels,omitempty"`
	ThinkingBudgets map[string]int32  `json:"thinking_budgets,omitempty"`
	ExtraBody       map[string]any    `json:"extra_body,omitempty"`
}

func resolveCompatibility(config providers.ModelConfig) (Compatibility, error) {
	var c Compatibility
	if err := providers.DecodeProtocolOptions(config.ProtocolOptions, &c); err != nil {
		return Compatibility{}, fmt.Errorf("google generative AI compatibility: %w", err)
	}
	c.APIVersion = strings.Trim(strings.TrimSpace(c.APIVersion), "/")
	defMode := ThinkingModeLevel
	if strings.HasPrefix(strings.TrimPrefix(config.Model, "models/"), "gemini-2.5") {
		defMode = ThinkingModeBudget
	}
	if err := llmhttp.CheckEnum("google generative AI compatibility", "thinking mode", &c.ThinkingMode, defMode, ThinkingModeNone, ThinkingModeLevel, ThinkingModeBudget); err != nil {
		return Compatibility{}, err
	}
	for src, dst := range c.ThinkingLevels {
		if strings.TrimSpace(src) == "" || strings.TrimSpace(dst) == "" {
			return Compatibility{}, fmt.Errorf("google generative AI compatibility: invalid thinking level mapping for %q", src)
		}
		c.ThinkingLevels[src] = strings.ToUpper(strings.TrimSpace(dst))
	}
	if c.APIVersion == "" {
		c.APIVersion = "v1beta"
	}
	return c, nil
}

type Adapter struct{}

func NewAdapter() *Adapter                { return &Adapter{} }
func (*Adapter) ID() providers.ProtocolID { return providers.ProtocolGoogleGenerativeAI }

type ChatModel struct {
	client        *genai.Client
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

func (*Adapter) New(ctx context.Context, config providers.ModelConfig) (agentmodel.ToolCallingChatModel, error) {
	cloned, err := llmhttp.ValidateConfig(config, providers.ProtocolGoogleGenerativeAI, "google generative AI")
	if err != nil {
		return nil, err
	}
	compat, err := resolveCompatibility(cloned)
	if err != nil {
		return nil, err
	}
	client, err := googleClient(ctx, cloned, compat)
	if err != nil {
		return nil, fmt.Errorf("google generative AI client: %w", err)
	}
	return &ChatModel{client: client, config: cloned, compatibility: compat, options: &agentmodel.Options{}}, nil
}

func (*Adapter) ListModels(ctx context.Context, config providers.ModelConfig) ([]providers.ModelInfo, error) {
	compat, err := resolveCompatibility(config)
	if err != nil {
		return nil, err
	}
	client, err := googleClient(ctx, config, compat)
	if err != nil {
		return nil, err
	}
	var models []providers.ModelInfo
	for model, err := range client.Models.All(ctx) {
		if err != nil {
			return nil, llmhttp.CallError(ctx, err, adaptAPIError)
		}
		id := strings.TrimPrefix(strings.TrimSpace(model.Name), "models/")
		models = append(models, providers.ModelInfo{ID: id, DisplayName: model.DisplayName, OwnedBy: "google"})
	}
	return llmhttp.DedupeAndSortModels(models), nil
}

func googleClient(ctx context.Context, config providers.ModelConfig, compat Compatibility) (*genai.Client, error) {
	headers := make(http.Header, len(config.Headers))
	for k, v := range config.Headers {
		headers.Set(k, v)
	}
	httpClient := llmhttp.Client(config.HTTPClient)
	httpClient.Transport = errorTransport{next: httpClient.Transport}
	return genai.NewClient(ctx, &genai.ClientConfig{
		APIKey: config.APIKey, Backend: genai.BackendGeminiAPI, HTTPClient: httpClient,
		HTTPOptions: genai.HTTPOptions{
			BaseURL: config.BaseURL, APIVersion: compat.APIVersion, Headers: headers,
			RetryOptions: &genai.HTTPRetryOptions{Attempts: genai.Ptr(int32(1))},
		},
	})
}

func (m *ChatModel) Generate(ctx context.Context, input []*agentschema.Message, opts ...agentmodel.ModelOption) (*agentschema.Message, error) {
	contents, cfg, err := m.request(input, agentmodel.BindContextSessionKey(ctx, m.options, opts...)...)
	if err != nil {
		return nil, err
	}
	resp, err := m.client.Models.GenerateContent(ctx, m.config.Model, contents, cfg)
	if err != nil {
		return nil, llmhttp.CallError(ctx, err, adaptAPIError)
	}
	return responseMessage(resp, m.config)
}

func (m *ChatModel) Stream(ctx context.Context, input []*agentschema.Message, opts ...agentmodel.ModelOption) (*agentstream.StreamReader[*agentschema.Message], error) {
	ctx, cancel := context.WithCancel(ctx)
	contents, cfg, err := m.request(input, agentmodel.BindContextSessionKey(ctx, m.options, opts...)...)
	if err != nil {
		cancel()
		return nil, err
	}
	seq := m.client.Models.GenerateContentStream(ctx, m.config.Model, contents, cfg)
	return llmhttp.RunStream(func(send func(*agentschema.Message, error) bool) {
		defer cancel()
		state := &streamState{}
		for resp, streamErr := range seq {
			if streamErr != nil {
				send(nil, llmhttp.CallError(ctx, streamErr, adaptAPIError))
				return
			}
			msgs, err := state.convert(resp, m.config)
			if err != nil {
				send(nil, err)
				return
			}
			for _, msg := range msgs {
				if send(msg, nil) {
					return
				}
			}
		}
		msg, err := state.finish(m.config)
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
		return nil, fmt.Errorf("google generative AI: nil receiver")
	}
	clone := *m
	clone.options = agentmodel.GetCommonOptions(m.options, agentmodel.WithTools(tools))
	return &clone, nil
}

// errorTransport retains HTTP headers discarded by the genai SDK so Native owns retry policy.
type errorTransport struct{ next http.RoundTripper }

func (t errorTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.next.RoundTrip(req)
	if err != nil {
		return resp, err
	}
	if resp.StatusCode < 400 {
		ignoreSSEComments(resp)
		return resp, nil
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	var env struct{ Error genai.APIError }
	_ = json.Unmarshal(data, &env)
	msg := strings.TrimSpace(env.Error.Message)
	if msg == "" {
		msg = http.StatusText(resp.StatusCode)
	}
	return nil, &providers.APIError{
		StatusCode: resp.StatusCode, Kind: env.Error.Status, Message: msg,
		RequestID:  llmhttp.FirstHeader(resp.Header, "x-goog-request-id", "x-request-id"),
		RetryAfter: providers.RetryAfterDelay(resp), Cause: env.Error,
	}
}

func adaptAPIError(err error) error {
	if err == nil {
		return nil
	}
	var providerErr *providers.APIError
	if errors.As(err, &providerErr) {
		return err
	}
	var sdkErr genai.APIError
	if !errors.As(err, &sdkErr) {
		return err
	}
	return &providers.APIError{StatusCode: sdkErr.Code, Message: strings.TrimSpace(sdkErr.Message), Cause: err}
}
