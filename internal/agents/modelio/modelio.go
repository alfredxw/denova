package modelio

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"denova/config"

	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentmodel "github.com/alfredxw/denova/agent/model"
	"github.com/alfredxw/denova/agent/model/providers"
	"github.com/alfredxw/denova/agent/model/providers/builtin"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

type Catalog struct {
	Providers []ProviderPreset   `json:"providers"`
	Protocols []string           `json:"protocols"`
	Models    []ModelLimitPreset `json:"models"`
}

// ModelLimitPreset is the settings-visible projection of one official model
// limits catalog entry.
type ModelLimitPreset struct {
	ID                  string `json:"id"`
	DisplayName         string `json:"display_name"`
	ContextWindowTokens int    `json:"context_window_tokens"`
	MaxOutputTokens     int    `json:"max_output_tokens"`
}

type ProviderPreset struct {
	ID              string                    `json:"id"`
	Name            string                    `json:"name"`
	DefaultProtocol string                    `json:"default_protocol"`
	Endpoints       map[string]EndpointPreset `json:"endpoints"`
}

type EndpointPreset struct {
	BaseURL string `json:"base_url,omitempty"`
}

type ProbeResult struct {
	Latency                            time.Duration
	Provider, Protocol, BaseURL, Model string
}

type ModelListResult struct {
	Models                      []providers.ModelInfo
	Provider, Protocol, BaseURL string
}

type ProbeRequestError struct{ cause error }

func (e *ProbeRequestError) Error() string {
	return requestErrMsg(e == nil, e.Unwrap(), "model probe request failed")
}
func (e *ProbeRequestError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}
func IsProbeRequestError(err error) bool {
	var t *ProbeRequestError
	return errors.As(err, &t)
}

type ModelListRequestError struct{ cause error }

func (e *ModelListRequestError) Error() string {
	return requestErrMsg(e == nil, e.Unwrap(), "model listing request failed")
}
func (e *ModelListRequestError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}
func IsModelListRequestError(err error) bool {
	var t *ModelListRequestError
	return errors.As(err, &t)
}

func requestErrMsg(isNil bool, cause error, fallback string) string {
	if isNil || cause == nil {
		return fallback
	}
	return cause.Error()
}

type Runtime struct {
	once     sync.Once
	registry *providers.Registry
	err      error
}

var defaultRuntime = NewRuntime()

func NewRuntime() *Runtime { return &Runtime{} }

func (r *Runtime) providerRegistry() (*providers.Registry, error) {
	if r == nil {
		return nil, fmt.Errorf("model provider runtime is nil")
	}
	r.once.Do(func() { r.registry, r.err = builtin.NewRegistry() })
	if r.err != nil {
		return nil, fmt.Errorf("create model provider registry: %w", r.err)
	}
	return r.registry, nil
}

func (r *Runtime) Catalog() (Catalog, error) {
	registry, err := r.providerRegistry()
	if err != nil {
		return Catalog{}, err
	}
	src := registry.Catalog()
	out := Catalog{
		Providers: make([]ProviderPreset, 0, len(src.Providers)),
		Protocols: make([]string, 0, len(src.Protocols)),
		Models:    make([]ModelLimitPreset, 0, len(src.Models)),
	}
	for _, p := range src.Protocols {
		out.Protocols = append(out.Protocols, string(p))
	}
	for _, model := range src.Models {
		out.Models = append(out.Models, ModelLimitPreset{
			ID:                  model.ID,
			DisplayName:         model.DisplayName,
			ContextWindowTokens: model.ContextWindowTokens,
			MaxOutputTokens:     model.MaxOutputTokens,
		})
	}
	for _, preset := range src.Providers {
		endpoints := make(map[string]EndpointPreset, len(preset.Endpoints))
		for proto, ep := range preset.Endpoints {
			endpoints[string(proto)] = EndpointPreset{BaseURL: ep.BaseURL}
		}
		out.Providers = append(out.Providers, ProviderPreset{
			ID: string(preset.ID), Name: preset.Name, DefaultProtocol: string(preset.DefaultProtocol), Endpoints: endpoints,
		})
	}
	return out, nil
}

func (r *Runtime) Probe(ctx context.Context, resolved config.ResolvedModelSettings) (ProbeResult, error) {
	registry, err := r.providerRegistry()
	if err != nil {
		return ProbeResult{}, err
	}
	cfg, err := ConfigFromResolved(resolved)
	if err != nil {
		return ProbeResult{}, err
	}
	model, effective, err := registry.NewChatModelWithResolvedConfig(ctx, cfg)
	if err != nil {
		return ProbeResult{}, err
	}
	logURL := loggableModelBaseURL(effective.BaseURL)
	slog.InfoContext(ctx, fmt.Sprintf("[agents/modelio] model probe begin provider=%s protocol=%s model=%q base_url=%q", effective.Provider, effective.Protocol, effective.Model, logURL))
	started := time.Now()
	resp, err := model.Generate(ctx, []*agentschema.Message{agentschema.UserMessage("Reply with exactly OK.")}, agentmodel.WithMaxTokens(16))
	latency := time.Since(started)
	if err != nil || resp == nil {
		cause := fmt.Errorf("provider returned no response")
		if err != nil {
			cause = fmt.Errorf("provider request: %w", err)
		}
		slog.WarnContext(ctx, fmt.Sprintf("[agents/modelio] model probe failed provider=%s protocol=%s model=%q base_url=%q latency_ms=%d err=%v",
			effective.Provider, effective.Protocol, effective.Model, logURL, latency.Milliseconds(), cause))
		return ProbeResult{}, &ProbeRequestError{cause: cause}
	}
	slog.InfoContext(ctx, fmt.Sprintf("[agents/modelio] model probe succeeded provider=%s protocol=%s model=%q base_url=%q latency_ms=%d",
		effective.Provider, effective.Protocol, effective.Model, logURL, latency.Milliseconds()))
	return ProbeResult{Latency: latency, Provider: string(effective.Provider), Protocol: string(effective.Protocol), BaseURL: effective.BaseURL, Model: effective.Model}, nil
}

func (r *Runtime) ListModels(ctx context.Context, resolved config.ResolvedModelSettings) (ModelListResult, error) {
	registry, err := r.providerRegistry()
	if err != nil {
		return ModelListResult{}, err
	}
	cfg, err := ConfigFromResolved(resolved)
	if err != nil {
		return ModelListResult{}, err
	}
	models, effective, err := registry.ListModelsWithResolvedConfig(ctx, cfg)
	if err != nil {
		if errors.Is(err, providers.ErrModelListingUnsupported) {
			return ModelListResult{}, err
		}
		slog.WarnContext(ctx, fmt.Sprintf("[agents/modelio] model listing failed provider=%s protocol=%s base_url=%q err=%v", effective.Provider, effective.Protocol, loggableModelBaseURL(effective.BaseURL), err))
		return ModelListResult{}, &ModelListRequestError{cause: err}
	}
	slog.InfoContext(ctx, fmt.Sprintf("[agents/modelio] model listing succeeded provider=%s protocol=%s base_url=%q count=%d", effective.Provider, effective.Protocol, loggableModelBaseURL(effective.BaseURL), len(models)))
	return ModelListResult{Models: models, Provider: string(effective.Provider), Protocol: string(effective.Protocol), BaseURL: effective.BaseURL}, nil
}

func (r *Runtime) NewChatModel(ctx context.Context, cfg providers.ModelConfig) (agentmodel.ToolCallingChatModel, error) {
	registry, err := r.providerRegistry()
	if err != nil {
		return nil, err
	}
	return registry.NewChatModel(ctx, cfg)
}

func ConfigForAgent(cfg *config.Config, agentKind string) (providers.ModelConfig, error) {
	return ConfigFromResolved(config.ResolveAgentModel(cfg, agentKind))
}

func ConfigFromResolved(resolved config.ResolvedModelSettings) (providers.ModelConfig, error) {
	provider := providers.ProviderID(resolved.Provider)
	if provider == "" {
		provider = providers.ProviderOpenAICompatible
	}
	mc := providers.ModelConfig{
		Provider: provider, Protocol: providers.ProtocolID(resolved.Protocol), APIKey: resolved.APIKey,
		Model: resolved.Model, BaseURL: resolved.BaseURL, Headers: resolved.Headers,
		SessionKeyMapping: resolved.SessionKeyMapping, MaxOutputTokens: resolved.MaxTokens,
		ThinkingLevel: providers.ThinkingLevel(resolved.ThinkingLevel),
	}
	if len(resolved.ProtocolOptions) != 0 {
		opts, err := providers.EncodeProtocolOptions(resolved.ProtocolOptions)
		if err != nil {
			return providers.ModelConfig{}, fmt.Errorf("convert model protocol options: %w", err)
		}
		mc.ProtocolOptions = opts
	}
	if resolved.Temperature != nil {
		t := float32(*resolved.Temperature)
		mc.Temperature = &t
	}
	return mc, nil
}

func NewChatModel(ctx context.Context, cfg providers.ModelConfig) (agentmodel.ToolCallingChatModel, error) {
	return defaultRuntime.NewChatModel(ctx, cfg)
}

func WithJSONObjectOutput(cfg providers.ModelConfig) providers.ModelConfig {
	cfg.OutputFormat = &providers.OutputFormat{Type: providers.OutputFormatJSONObject}
	return cfg
}

// ProviderInputLimitError is returned before a provider sees input exceeding the hard safety limit.
type ProviderInputLimitError struct {
	AgentKind                          string
	Bytes, MaxBytes, Tokens, MaxTokens int
}

func (e *ProviderInputLimitError) Error() string {
	return fmt.Sprintf("provider input exceeds hard context limit: agent=%s bytes=%d/%d estimated_tokens=%d/%d", e.AgentKind, e.Bytes, e.MaxBytes, e.Tokens, e.MaxTokens)
}

func ValidateInput(agentKind string, model providers.ModelConfig, messages []*agentschema.Message, tools []*agentschema.ToolInfo, maxBytes, maxTokens int) error {
	if maxBytes <= 0 {
		maxBytes = config.DefaultAgentContextMaxProviderInputBytes
	}
	size, err := model.InputEstimator().Estimate(messages, tools)
	if err != nil || (size.Bytes <= maxBytes && (maxTokens <= 0 || size.Tokens <= maxTokens)) {
		return err
	}
	return &ProviderInputLimitError{AgentKind: agentKind, Bytes: size.Bytes, MaxBytes: maxBytes, Tokens: size.Tokens, MaxTokens: maxTokens}
}

func ValidateConfiguredInput(cfg *config.Config, agentKind string, messages []*agentschema.Message, tools []*agentschema.ToolInfo) error {
	ctxSettings, modelSettings := config.ResolveAgentContext(cfg, agentKind), config.ResolveAgentModel(cfg, agentKind)
	model, err := ConfigFromResolved(modelSettings)
	if err != nil {
		return err
	}
	return ValidateInput(agentKind, model, messages, tools, ctxSettings.MaxProviderInputBytes, modelSettings.ContextWindowTokens)
}

func ModelExecutionPolicy(cfg *config.Config) agentexecution.ExecutionPolicy {
	retries := 5
	if cfg != nil && cfg.ModelMaxRetries >= 0 {
		retries = cfg.ModelMaxRetries
	}
	return agentexecution.ExecutionPolicy{
		Retry:            &agentmodel.RetryConfig{Decide: agentmodel.TransientRetry},
		RetryIdentity:    agentschema.CapabilityIdentity{Kind: "denova.retry.transient", Version: 1},
		ModelMaxAttempts: retries + 1,
	}
}

func LogPreview(content string, limit int) string {
	content = strings.NewReplacer("\n", "\\n", "\r", "\\r").Replace(content)
	if limit <= 0 {
		return ""
	}
	if len(content) <= limit {
		return content
	}
	for limit > 0 && !utf8.RuneStart(content[limit]) {
		limit--
	}
	return content[:limit] + "..."
}

type traceSourceKey struct{}

func WithTraceSource(ctx context.Context, source string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if source = strings.TrimSpace(source); source == "" {
		return ctx
	}
	return context.WithValue(ctx, traceSourceKey{}, source)
}

func TraceSource(ctx context.Context) string {
	if ctx != nil {
		if source, _ := ctx.Value(traceSourceKey{}).(string); strings.TrimSpace(source) != "" {
			return strings.TrimSpace(source)
		}
	}
	return "agent"
}

func loggableModelBaseURL(value string) string {
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "<invalid>"
	}
	parsed.User, parsed.RawQuery, parsed.ForceQuery, parsed.Fragment = nil, "", false, ""
	return parsed.String()
}
