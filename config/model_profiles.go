package config

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/alfredxw/denova/agent/model/providers"
)

const (
	DefaultModelEndpointID     = "default"
	DefaultContextWindowTokens = 400000
	MaxContextWindowTokens     = 2000000
)

type ModelProfileSettings struct {
	ID         string `toml:"id,omitempty" json:"id,omitempty"`
	Name       string `toml:"name,omitempty" json:"name,omitempty"`
	Enabled    *bool  `toml:"enabled,omitempty" json:"enabled,omitempty"`
	EndpointID string `toml:"endpoint_id,omitempty" json:"endpoint_id,omitempty"`
	Model      string `toml:"model,omitempty" json:"model,omitempty"`
	// Decode-only embedded route fields migrated to ModelEndpointSettings.
	Provider            string                       `toml:"provider,omitempty" json:"provider,omitempty"`
	Protocol            string                       `toml:"protocol,omitempty" json:"protocol,omitempty"`
	APIKey              string                       `toml:"api_key,omitempty" json:"api_key,omitempty"`
	BaseURL             string                       `toml:"base_url,omitempty" json:"base_url,omitempty"`
	LegacyOpenAIAPIKey  string                       `toml:"openai_api_key,omitempty" json:"openai_api_key,omitempty"`
	LegacyOpenAIBaseURL string                       `toml:"openai_base_url,omitempty" json:"openai_base_url,omitempty"`
	LegacyOpenAIModel   string                       `toml:"openai_model,omitempty" json:"openai_model,omitempty"`
	Headers             map[string]string            `toml:"headers,omitempty" json:"headers,omitempty"`
	ProtocolOptions     map[string]any               `toml:"protocol_options,omitempty" json:"protocol_options,omitempty"`
	SessionKeyMapping   *providers.SessionKeyMapping `toml:"session_key_mapping,omitempty" json:"session_key_mapping,omitempty"`
	Temperature         *float64                     `toml:"temperature,omitempty" json:"temperature,omitempty"`
	ContextWindowTokens *int                         `toml:"context_window_tokens,omitempty" json:"context_window_tokens,omitempty"`
	MaxTokens           *int                         `toml:"max_tokens,omitempty" json:"max_tokens,omitempty"`
}

type ModelEndpointSettings struct {
	ID                string                       `toml:"id,omitempty" json:"id,omitempty"`
	Name              string                       `toml:"name,omitempty" json:"name,omitempty"`
	Enabled           *bool                        `toml:"enabled,omitempty" json:"enabled,omitempty"`
	Provider          string                       `toml:"provider,omitempty" json:"provider,omitempty"`
	Protocol          string                       `toml:"protocol,omitempty" json:"protocol,omitempty"`
	APIKey            string                       `toml:"api_key,omitempty" json:"api_key,omitempty"`
	BaseURL           string                       `toml:"base_url,omitempty" json:"base_url,omitempty"`
	Headers           map[string]string            `toml:"headers,omitempty" json:"headers,omitempty"`
	ProtocolOptions   map[string]any               `toml:"protocol_options,omitempty" json:"protocol_options,omitempty"`
	SessionKeyMapping *providers.SessionKeyMapping `toml:"session_key_mapping,omitempty" json:"session_key_mapping,omitempty"`
}

type AgentModelSettings = AgentKindSlots[AgentModelOverride]

type AgentModelOverride struct {
	ProfileID     string   `toml:"profile_id,omitempty" json:"profile_id,omitempty"`
	Temperature   *float64 `toml:"temperature,omitempty" json:"temperature,omitempty"`
	ThinkingLevel string   `toml:"thinking_level,omitempty" json:"thinking_level,omitempty"`
}

type ResolvedModelSettings struct {
	ProfileID, Provider, Protocol, APIKey, BaseURL, Model string
	Headers                                               map[string]string
	ProtocolOptions                                       map[string]any
	SessionKeyMapping                                     *providers.SessionKeyMapping
	Temperature                                           *float64
	ContextWindowTokens                                   int
	MaxTokens                                             *int
	ThinkingLevel                                         string
}

var modelCatalog = EndpointProfileCatalog[ModelEndpointSettings, ModelProfileSettings]{
	DefaultID: DefaultModelEndpointID, DefaultEndpointBase: "endpoint",
	MergeProfile: mergeModelProfile, NormalizeProfile: normalizeModelProfileRouting,
	MissingEndpoint: func(p ModelProfileSettings) ModelProfileSettings { p.Provider = "__missing_endpoint__"; return p },
}

func MergeAgentModelSettings(parent, child AgentModelSettings) AgentModelSettings {
	return mergeAgentSlots(parent, child, mergeAgentModelOverride)
}

func ResolveAgentModel(cfg *Config, agentKind string) ResolvedModelSettings {
	if cfg == nil {
		return ResolvedModelSettings{}
	}
	legacy := legacyModelProfile(cfg)
	profiles := modelCatalog.BuildProfileMap(cfg.ModelEndpoints, cfg.ModelProfiles, func() ModelEndpointSettings { return legacyModelEndpoint(cfg) }, legacy)
	def := profiles[DefaultModelEndpointID]
	if def.BaseURL == "" && def.Provider == "" {
		def.BaseURL = cfg.OpenAIBaseURL
	}
	if def.APIKey == "" && originCredentialScope(def.BaseURL, def.Provider) == originCredentialScope(legacy.BaseURL, legacy.Provider) {
		def.APIKey = legacy.APIKey
	}
	def.Model = firstNonEmpty(def.Model, cfg.OpenAIModel)
	if def.ContextWindowTokens == nil {
		def.ContextWindowTokens = intPtr(resolveInt(&cfg.OpenAIContextWindowTokens, DefaultContextWindowTokens, 1, 0))
	}
	profiles[DefaultModelEndpointID] = def

	override := mergeAgentModelOverride(cfg.AgentModels.Default, cfg.AgentModels.activeSlot(agentKind))
	profileID := firstNonEmpty(override.ProfileID, DefaultModelEndpointID)
	profile, ok := profiles[profileID]
	if !ok {
		profileID, profile = DefaultModelEndpointID, def
	}
	profile.Provider = firstNonEmpty(profile.Provider, def.Provider)
	if profile.Provider == "" || profile.Provider == def.Provider {
		profile.Protocol, profile.BaseURL = firstNonEmpty(profile.Protocol, def.Protocol), firstNonEmpty(profile.BaseURL, def.BaseURL)
	}
	if profile.APIKey == "" && originCredentialScope(profile.BaseURL, profile.Provider) == originCredentialScope(def.BaseURL, def.Provider) {
		profile.APIKey = def.APIKey
	}
	profile.Model = firstNonEmpty(profile.Model, def.Model)
	if profile.ContextWindowTokens == nil {
		profile.ContextWindowTokens = def.ContextWindowTokens
	}
	temp := profile.Temperature
	coalescePtr(&temp, override.Temperature)
	thinking := string(providers.ThinkingLevelDefault)
	if strings.TrimSpace(override.ThinkingLevel) != "" {
		thinking = normalizeThinkingLevel(override.ThinkingLevel)
	}
	return ResolvedModelSettings{
		ProfileID: profileID, Provider: profile.Provider, Protocol: profile.Protocol, APIKey: profile.APIKey,
		BaseURL: profile.BaseURL, Model: profile.Model, Headers: maps.Clone(profile.Headers),
		ProtocolOptions: cloneAnyMap(profile.ProtocolOptions), SessionKeyMapping: clonePtr(profile.SessionKeyMapping),
		Temperature: temp, ContextWindowTokens: *profile.ContextWindowTokens, MaxTokens: profile.MaxTokens, ThinkingLevel: thinking,
	}
}

func ResolveModelProfileDraft(cfg *Config, endpoint ModelEndpointSettings, profile ModelProfileSettings) (ResolvedModelSettings, error) {
	if cfg == nil {
		return ResolvedModelSettings{}, fmt.Errorf("config is nil")
	}
	tmp := *cfg
	tmp.ModelEndpoints = modelCatalog.PrepareEndpointDraft(cfg.ModelEndpoints, endpoint, &profile, "__model_endpoint_draft__")
	return ResolveModelProfile(&tmp, profile)
}

func ResolveModelProfile(cfg *Config, draft ModelProfileSettings) (ResolvedModelSettings, error) {
	if cfg == nil {
		return ResolvedModelSettings{}, fmt.Errorf("config is nil")
	}
	originalID := modelCatalog.ProfileID(draft)
	if originalID == "" {
		return ResolvedModelSettings{}, fmt.Errorf("model profile requires an id or model")
	}
	base, _ := findByID(cfg.ModelProfiles, originalID, modelCatalog.ProfileID)
	draft = mergeModelProfile(base, draft)
	const validationID = "__model_validation__"
	draft.ID = validationID
	tmp := *cfg
	tmp.ModelProfiles = append(slices.Clone(cfg.ModelProfiles), draft)
	tmp.AgentModels = AgentModelSettings{Default: AgentModelOverride{ProfileID: validationID}}
	resolved := ResolveAgentModel(&tmp, "")
	resolved.ProfileID = originalID
	return resolved, nil
}

func ApplyAgentModelSelection(cfg *Config, agentKind, profileID, thinkingLevel string) error {
	if cfg == nil {
		return fmt.Errorf("config is nil")
	}
	kind := strings.TrimSpace(agentKind)
	if _, ok := LookupAgentKind(kind); !ok {
		return fmt.Errorf("unsupported Agent kind %q", agentKind)
	}
	if profileID = strings.TrimSpace(profileID); !ModelProfileExists(cfg, profileID) {
		return fmt.Errorf("model profile %q does not exist", profileID)
	}
	level, err := providers.ParseThinkingLevel(thinkingLevel)
	if err != nil {
		return err
	}
	override := cfg.AgentModels.activeSlot(kind)
	override.ProfileID, override.ThinkingLevel = profileID, string(level)
	cfg.AgentModels.setActiveSlot(kind, override)
	return nil
}

func ModelProfileExists(cfg *Config, profileID string) bool {
	if profileID = strings.TrimSpace(profileID); profileID == DefaultModelEndpointID {
		return true
	}
	if cfg == nil || profileID == "" {
		return false
	}
	_, ok := findByID(cfg.ModelProfiles, profileID, modelCatalog.ProfileID)
	return ok
}

func sanitizeModelProfiles(profiles []ModelProfileSettings) []ModelProfileSettings {
	return modelCatalog.SanitizeProfiles(
		profiles,
		func(p *ModelProfileSettings) {
			p.EndpointID, p.Model, p.Name = strings.TrimSpace(p.EndpointID), strings.TrimSpace(p.Model), strings.TrimSpace(p.Name)
			p.ContextWindowTokens = clampIntPtr(p.ContextWindowTokens, 1, MaxContextWindowTokens)
			p.MaxTokens = clampIntPtr(p.MaxTokens, 1, 0)
		},
		func(p ModelProfileSettings) bool {
			return p.Name != "" || profileHasRouting[ModelEndpointSettings](p) || p.Temperature != nil || p.ContextWindowTokens != nil || p.MaxTokens != nil
		},
		nil,
	)
}

func migrateModelEndpointSettings(settings Settings) (Settings, bool) {
	migrated, hasLegacy := hasEmbeddedModelEndpointSettings(settings), hasLegacyTopLevelModelSettings(settings)
	legacyDefault := migrateLegacyModelProfile(ModelProfileSettings{
		ID: DefaultModelEndpointID, Name: "Default model", APIKey: settings.OpenAIAPIKey,
		BaseURL: settings.OpenAIBaseURL, Model: settings.OpenAIModel, ContextWindowTokens: settings.OpenAIContextWindowTokens,
	})
	defaultEp := modelCatalog.EndpointFromProfile(legacyDefault, DefaultModelEndpointID)
	rawEndpoints := settings.ModelEndpoints
	if hasLegacy {
		rawEndpoints = upsertByID(modelCatalog.SanitizeEndpoints(rawEndpoints), defaultEp, modelCatalog.EndpointID, modelCatalog.MergeEndpoint)
	}
	endpoints, profiles, hasDefaultProfile := modelCatalog.MigrateEmbedded(rawEndpoints, settings.ModelProfiles, defaultEp, func(raw ModelProfileSettings) ModelProfileSettings {
		p := migrateLegacyModelProfile(raw)
		if hasLegacy && strings.TrimSpace(raw.EndpointID) == "" && !profileHasRouting[ModelEndpointSettings](raw) {
			if p.APIKey == "" {
				p.APIKey = legacyDefault.APIKey
			}
			p.BaseURL = firstNonEmpty(p.BaseURL, legacyDefault.BaseURL)
		}
		return p
	})
	if hasLegacy && !hasDefaultProfile {
		legacyDefault.EndpointID = DefaultModelEndpointID
		profiles = append([]ModelProfileSettings{modelCatalog.ClearProfileRoute(legacyDefault)}, profiles...)
	}
	settings.OpenAIAPIKey, settings.OpenAIBaseURL, settings.OpenAIModel, settings.OpenAIContextWindowTokens = "", "", "", nil
	settings.ModelEndpoints, settings.ModelProfiles = endpoints, profiles
	return settings, migrated
}

func hasLegacyTopLevelModelSettings(s Settings) bool {
	return s.OpenAIAPIKey != "" || strings.TrimSpace(s.OpenAIBaseURL) != "" ||
		strings.TrimSpace(s.OpenAIModel) != "" || s.OpenAIContextWindowTokens != nil
}

func hasEmbeddedModelEndpointSettings(s Settings) bool {
	return hasLegacyTopLevelModelSettings(s) || slices.ContainsFunc(s.ModelProfiles, func(p ModelProfileSettings) bool {
		return profileHasRouting[ModelEndpointSettings](p) || p.LegacyOpenAIAPIKey != "" || p.LegacyOpenAIBaseURL != "" || p.LegacyOpenAIModel != "" ||
			(strings.TrimSpace(p.EndpointID) == "" && firstNonEmpty(p.ID, p.Model) != "")
	})
}

func legacyModelProfile(cfg *Config) ModelProfileSettings {
	return normalizeModelProfileRouting(ModelProfileSettings{
		ID: DefaultModelEndpointID, Name: "默认模型", APIKey: cfg.OpenAIAPIKey, BaseURL: cfg.OpenAIBaseURL,
		Model: cfg.OpenAIModel, ContextWindowTokens: intPtr(resolveInt(&cfg.OpenAIContextWindowTokens, DefaultContextWindowTokens, 1, 0)),
	})
}

func legacyModelEndpoint(cfg *Config) ModelEndpointSettings {
	if cfg == nil {
		return ModelEndpointSettings{ID: DefaultModelEndpointID}
	}
	return modelCatalog.EndpointFromProfile(legacyModelProfile(cfg), DefaultModelEndpointID)
}

func migrateLegacyModelProfile(p ModelProfileSettings) ModelProfileSettings {
	if p.APIKey == "" {
		p.APIKey = p.LegacyOpenAIAPIKey
	}
	p.BaseURL, p.Model = firstNonEmpty(p.BaseURL, p.LegacyOpenAIBaseURL), firstNonEmpty(p.Model, p.LegacyOpenAIModel)
	p.LegacyOpenAIAPIKey, p.LegacyOpenAIBaseURL, p.LegacyOpenAIModel = "", "", ""
	return p
}

func mergeModelProfile(parent, child ModelProfileSettings) ModelProfileSettings {
	out := parent
	prevProvider, prevProtocol := strings.TrimSpace(out.Provider), strings.TrimSpace(out.Protocol)
	prevScope := originCredentialScope(out.BaseURL, out.Provider)
	if id := firstNonEmpty(child.ID, child.Model); id != "" {
		out.ID = id
	}
	out.Name = strings.TrimSpace(child.Name)
	coalescePtr(&out.Enabled, child.Enabled)
	overrideTrim(&out.EndpointID, child.EndpointID)
	if child.Provider != "" {
		inherited := strings.TrimSpace(out.Provider)
		if inherited == "" && strings.TrimSpace(out.BaseURL) != "" {
			inherited = inferModelProvider(out.BaseURL)
		}
		if inherited != "" && strings.TrimSpace(child.Provider) != inherited {
			if child.BaseURL == "" {
				out.BaseURL = ""
			}
			if child.Protocol == "" {
				out.Protocol = ""
			}
		}
		out.Provider = strings.TrimSpace(child.Provider)
	}
	overrideTrim(&out.Protocol, child.Protocol)
	if child.BaseURL != "" {
		out.BaseURL = child.BaseURL
	}
	if prevScope != originCredentialScope(out.BaseURL, out.Provider) {
		out.APIKey, out.Headers, out.ProtocolOptions, out.SessionKeyMapping = "", nil, nil, nil
	} else if prevProtocol != strings.TrimSpace(out.Protocol) {
		out.ProtocolOptions, out.SessionKeyMapping = nil, nil
	}
	if prevProvider != strings.TrimSpace(out.Provider) {
		out.SessionKeyMapping = nil
	}
	if child.APIKey != "" {
		out.APIKey = child.APIKey
	}
	overrideTrim(&out.Model, child.Model)
	if child.Headers != nil {
		if out.Headers == nil {
			out.Headers = maps.Clone(child.Headers)
		} else {
			out.Headers = maps.Clone(out.Headers)
			maps.Copy(out.Headers, child.Headers)
		}
	}
	if child.ProtocolOptions != nil {
		out.ProtocolOptions = mergeAnyMap(out.ProtocolOptions, child.ProtocolOptions)
	}
	if child.SessionKeyMapping != nil {
		out.SessionKeyMapping = clonePtr(child.SessionKeyMapping)
	}
	coalescePtr(&out.Temperature, child.Temperature)
	coalescePtr(&out.ContextWindowTokens, child.ContextWindowTokens)
	coalescePtr(&out.MaxTokens, child.MaxTokens)
	return out
}

func mergeAgentModelOverride(parent, child AgentModelOverride) AgentModelOverride {
	overrideTrim(&parent.ProfileID, child.ProfileID)
	coalescePtr(&parent.Temperature, child.Temperature)
	if child.ThinkingLevel != "" {
		parent.ThinkingLevel = normalizeThinkingLevel(child.ThinkingLevel)
	}
	return parent
}

func normalizeModelProfileRouting(p ModelProfileSettings) ModelProfileSettings {
	p = migrateLegacyModelProfile(p)
	p.Provider, p.Protocol = strings.TrimSpace(p.Provider), strings.TrimSpace(p.Protocol)
	if p.SessionKeyMapping != nil {
		m := *p.SessionKeyMapping
		m.Location, m.Name = providers.SessionKeyLocation(strings.ToLower(strings.TrimSpace(string(m.Location)))), strings.TrimSpace(m.Name)
		p.SessionKeyMapping = &m
	}
	explicitProvider := p.Provider != ""
	if !explicitProvider && strings.TrimSpace(p.BaseURL) != "" {
		p.Provider = inferModelProvider(p.BaseURL)
	}
	if p.Protocol == "" && p.Provider != "" && !explicitProvider {
		p.Protocol = string(providers.ProtocolOpenAIChatCompletions)
	}
	return p
}

func inferModelProvider(baseURL string) string {
	normalized := strings.ToLower(strings.TrimSpace(baseURL))
	for _, host := range []struct {
		match string
		id    providers.ProviderID
	}{
		{"api.deepseek.com", providers.ProviderDeepSeek},
		{"api.openai.com", providers.ProviderOpenAI},
		{"ark.cn-beijing.volces.com", providers.ProviderVolcengine},
		{"generativelanguage.googleapis.com", providers.ProviderGoogle},
	} {
		if strings.Contains(normalized, host.match) {
			return string(host.id)
		}
	}
	return string(providers.ProviderOpenAICompatible)
}

func normalizeThinkingLevel(v string) string { return string(providers.NormalizeThinkingLevel(v)) }
