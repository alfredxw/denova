package providers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"sort"
	"strings"

	agentmodel "github.com/alfredxw/denova/agent/model"
)

type EndpointPreset struct {
	BaseURL           string             `json:"base_url,omitempty"`
	Headers           map[string]string  `json:"-"`
	ProtocolOptions   json.RawMessage    `json:"-"`
	SessionKeyMapping *SessionKeyMapping `json:"-"`
}

type ProviderPreset struct {
	ID              ProviderID                    `json:"id"`
	Name            string                        `json:"name"`
	DefaultProtocol ProtocolID                    `json:"default_protocol"`
	Endpoints       map[ProtocolID]EndpointPreset `json:"endpoints"`
}

type ProtocolAdapter interface {
	ID() ProtocolID
	New(context.Context, ModelConfig) (agentmodel.ToolCallingChatModel, error)
}

type ModelInfo struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name,omitempty"`
	OwnedBy     string `json:"owned_by,omitempty"`
}

type ModelListingAdapter interface {
	ListModels(context.Context, ModelConfig) ([]ModelInfo, error)
}

var ErrModelListingUnsupported = errors.New("model listing is not supported by this protocol")

type Catalog struct {
	Providers []ProviderPreset `json:"providers"`
	Protocols []ProtocolID     `json:"protocols"`
}

type Registry struct {
	presets   map[ProviderID]ProviderPreset
	protocols map[ProtocolID]ProtocolAdapter
}

func NewRegistry() *Registry {
	return &Registry{
		presets:   make(map[ProviderID]ProviderPreset),
		protocols: make(map[ProtocolID]ProtocolAdapter),
	}
}

func (r *Registry) RegisterProviderPreset(preset ProviderPreset) error {
	if r == nil {
		return fmt.Errorf("register provider preset: nil registry")
	}
	preset.ID = ProviderID(strings.TrimSpace(string(preset.ID)))
	preset.Name = strings.TrimSpace(preset.Name)
	preset.DefaultProtocol = ProtocolID(strings.TrimSpace(string(preset.DefaultProtocol)))
	if preset.ID == "" {
		return fmt.Errorf("register provider preset: id is required")
	}
	if preset.Name == "" {
		return fmt.Errorf("register provider preset %q: name is required", preset.ID)
	}
	if preset.DefaultProtocol == "" {
		return fmt.Errorf("register provider preset %q: default protocol is required", preset.ID)
	}
	if _, exists := r.presets[preset.ID]; exists {
		return fmt.Errorf("register provider preset %q: duplicate id", preset.ID)
	}
	endpoints := make(map[ProtocolID]EndpointPreset, len(preset.Endpoints))
	for proto, ep := range preset.Endpoints {
		if proto = ProtocolID(strings.TrimSpace(string(proto))); proto == "" {
			return fmt.Errorf("register provider preset %q: empty endpoint protocol", preset.ID)
		}
		ep.BaseURL = strings.TrimSpace(ep.BaseURL)
		ep.Headers = maps.Clone(ep.Headers)
		ep.ProtocolOptions = append(json.RawMessage(nil), ep.ProtocolOptions...)
		var err error
		if ep.SessionKeyMapping, err = normalizeSessionKeyMapping(ep.SessionKeyMapping); err != nil {
			return fmt.Errorf("register provider preset %q protocol %q: %w", preset.ID, proto, err)
		}
		if _, err := mergeProtocolOptions(ep.ProtocolOptions, nil); err != nil {
			return fmt.Errorf("register provider preset %q protocol %q: %w", preset.ID, proto, err)
		}
		endpoints[proto] = ep
	}
	if _, ok := endpoints[preset.DefaultProtocol]; !ok {
		return fmt.Errorf("register provider preset %q: default protocol %q has no endpoint preset", preset.ID, preset.DefaultProtocol)
	}
	preset.Endpoints = endpoints
	r.presets[preset.ID] = preset
	return nil
}

func (r *Registry) RegisterProtocol(adapter ProtocolAdapter) error {
	if r == nil {
		return fmt.Errorf("register protocol: nil registry")
	}
	if adapter == nil {
		return fmt.Errorf("register protocol: adapter is required")
	}
	id := ProtocolID(strings.TrimSpace(string(adapter.ID())))
	if id == "" {
		return fmt.Errorf("register protocol: adapter id is required")
	}
	if _, exists := r.protocols[id]; exists {
		return fmt.Errorf("register protocol %q: duplicate id", id)
	}
	r.protocols[id] = adapter
	return nil
}

func (r *Registry) Catalog() Catalog {
	if r == nil {
		return Catalog{}
	}
	result := Catalog{
		Providers: make([]ProviderPreset, 0, len(r.presets)),
		Protocols: make([]ProtocolID, 0, len(r.protocols)),
	}
	for _, preset := range r.presets {
		clone := preset
		clone.Endpoints = make(map[ProtocolID]EndpointPreset, len(preset.Endpoints))
		for proto, ep := range preset.Endpoints {
			ep.Headers = maps.Clone(ep.Headers)
			ep.ProtocolOptions = append(json.RawMessage(nil), ep.ProtocolOptions...)
			ep.SessionKeyMapping = cloneSessionKeyMapping(ep.SessionKeyMapping)
			clone.Endpoints[proto] = ep
		}
		result.Providers = append(result.Providers, clone)
	}
	for proto := range r.protocols {
		result.Protocols = append(result.Protocols, proto)
	}
	sort.Slice(result.Providers, func(i, j int) bool { return result.Providers[i].Name < result.Providers[j].Name })
	sort.Slice(result.Protocols, func(i, j int) bool { return result.Protocols[i] < result.Protocols[j] })
	return result
}

func (r *Registry) Resolve(config ModelConfig) (ModelConfig, error) { return r.resolve(config, true) }

func (r *Registry) resolve(config ModelConfig, requireModel bool) (ModelConfig, error) {
	if r == nil {
		return ModelConfig{}, fmt.Errorf("resolve model: nil registry")
	}
	resolved, err := cloneModelConfig(config)
	if err != nil {
		return ModelConfig{}, fmt.Errorf("resolve model: %w", err)
	}
	resolved.Provider = ProviderID(strings.TrimSpace(string(resolved.Provider)))
	resolved.Protocol = ProtocolID(strings.TrimSpace(string(resolved.Protocol)))
	if resolved.Provider == "" {
		return ModelConfig{}, fmt.Errorf("resolve model: provider is required")
	}
	preset, known := r.presets[resolved.Provider]
	if !known {
		return ModelConfig{}, fmt.Errorf("resolve model: provider %q has no registered preset", resolved.Provider)
	}
	if resolved.Protocol == "" {
		resolved.Protocol = preset.DefaultProtocol
	}
	if _, ok := r.protocols[resolved.Protocol]; !ok {
		return ModelConfig{}, fmt.Errorf("resolve model: protocol %q has no registered adapter", resolved.Protocol)
	}
	if ep, ok := preset.Endpoints[resolved.Protocol]; ok {
		if resolved.BaseURL == "" {
			resolved.BaseURL = ep.BaseURL
		}
		resolved.Headers = mergeHeaders(ep.Headers, resolved.Headers)
		if resolved.SessionKeyMapping == nil {
			resolved.SessionKeyMapping = cloneSessionKeyMapping(ep.SessionKeyMapping)
		}
		if resolved.ProtocolOptions, err = mergeProtocolOptions(ep.ProtocolOptions, resolved.ProtocolOptions); err != nil {
			return ModelConfig{}, fmt.Errorf("resolve model: %w", err)
		}
	}
	if resolved.BaseURL == "" {
		return ModelConfig{}, fmt.Errorf("resolve model: provider %q protocol %q requires a base URL", resolved.Provider, resolved.Protocol)
	}
	if requireModel && resolved.Model == "" {
		return ModelConfig{}, fmt.Errorf("resolve model: model is required")
	}
	if resolved.MaxOutputTokens == nil {
		if limits, ok := LookupModelLimits(resolved.Provider, resolved.Model); ok && limits.MaxOutputTokens > 0 {
			v := limits.MaxOutputTokens
			resolved.MaxOutputTokens = &v
		}
	}
	if resolved.MaxOutputTokens != nil && *resolved.MaxOutputTokens <= 0 {
		return ModelConfig{}, fmt.Errorf("resolve model: max output tokens must be positive")
	}
	if err := validateOutputFormat(resolved.OutputFormat); err != nil {
		return ModelConfig{}, fmt.Errorf("resolve model: %w", err)
	}
	return resolved, nil
}

func (r *Registry) ListModelsWithResolvedConfig(ctx context.Context, config ModelConfig) ([]ModelInfo, ModelConfig, error) {
	resolved, err := r.resolve(config, false)
	if err != nil {
		return nil, ModelConfig{}, err
	}
	adapter, ok := r.protocols[resolved.Protocol].(ModelListingAdapter)
	if !ok {
		return nil, resolved, fmt.Errorf("list models for protocol %q: %w", resolved.Protocol, ErrModelListingUnsupported)
	}
	models, err := adapter.ListModels(ctx, resolved)
	if err != nil {
		return nil, resolved, fmt.Errorf("list models for provider %s protocol %s: %w", resolved.Provider, resolved.Protocol, err)
	}
	return models, resolved, nil
}

func (r *Registry) NewChatModel(ctx context.Context, config ModelConfig) (agentmodel.ToolCallingChatModel, error) {
	model, _, err := r.NewChatModelWithResolvedConfig(ctx, config)
	return model, err
}

func (r *Registry) NewChatModelWithResolvedConfig(ctx context.Context, config ModelConfig) (agentmodel.ToolCallingChatModel, ModelConfig, error) {
	resolved, err := r.Resolve(config)
	if err != nil {
		return nil, ModelConfig{}, err
	}
	model, err := r.protocols[resolved.Protocol].New(ctx, resolved)
	if err != nil {
		return nil, ModelConfig{}, fmt.Errorf("create %s model for provider %s: %w", resolved.Protocol, resolved.Provider, err)
	}
	return model, resolved, nil
}

func mergeHeaders(defaults, overrides map[string]string) map[string]string {
	if len(defaults) == 0 && len(overrides) == 0 {
		return nil
	}
	result := make(map[string]string, len(defaults)+len(overrides))
	for _, src := range []map[string]string{defaults, overrides} {
		for name, value := range src {
			if trimmed := strings.TrimSpace(name); trimmed != "" {
				result[http.CanonicalHeaderKey(trimmed)] = value
			}
		}
	}
	return result
}

func validateOutputFormat(format *OutputFormat) error {
	if format == nil {
		return nil
	}
	switch format.Type {
	case "", OutputFormatText, OutputFormatJSONObject:
		return nil
	case OutputFormatJSONSchema:
		if strings.TrimSpace(format.Name) == "" {
			return fmt.Errorf("JSON Schema output name is required")
		}
		if format.Schema == nil {
			return fmt.Errorf("JSON Schema output schema is required")
		}
		return nil
	default:
		return fmt.Errorf("unsupported output format %q", format.Type)
	}
}
