package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/alfredxw/denova/agent/model/providers"
	"github.com/alfredxw/denova/agent/model/providers/builtin"
)

const (
	DefaultModelEndpointID     = "default"
	DefaultContextWindowTokens = 400000
	MaxContextWindowTokens     = 2000000

	DefaultImageAPIProfileID = "default"
	ImageProviderOpenAI      = "openai"
	ImageProviderXAI         = "xai"
	ImageProviderComfyUI     = "comfyui"
	ImageProviderVolcengine  = "volcengine"
	ImageProviderGoogle      = "google"
	ImageProviderCustom      = "custom"
	ImageProtocolOpenAI      = "openai-images"
	ImageProtocolXAI         = "xai-images"
	ImageProtocolComfyUI     = "comfyui-workflow"
	ImageProtocolArk         = "ark-images"
	ImageProtocolGemini      = "gemini-images"
	DefaultImageAPIProvider  = ImageProviderOpenAI
	DefaultImageAPIProtocol  = ImageProtocolOpenAI
	DefaultImageAPIBaseURL   = "https://api.openai.com/v1"
	DefaultImageAPIModel     = "gpt-image-2"
	MaxImagePromptGuideBytes = 64 * 1024
	ComfyUIWorkflowAPI       = "api"
	ComfyUIWorkflowRemote    = "remote"
)

var (
	ErrRuntimeModelProfile     = errors.New("runtime API model profile is unavailable or incompatible")
	ErrImageAPIProfileNotFound = errors.New("image model profile not found")
	ErrImageAPIKeyMissing      = errors.New("image model API key is missing")
	ErrImageAPIModelMissing    = errors.New("image model is missing")
	ErrComfyUIWorkflowMissing  = errors.New("ComfyUI API-format workflow is missing")
	ErrImageProviderInvalid    = errors.New("image provider is invalid")
	ErrImageProtocolInvalid    = errors.New("image protocol is invalid")
	routeMetaFields            = map[string]bool{"ID": true, "Name": true, "Enabled": true}
)

type endpointProfileCatalog[E, P any] struct {
	defaultID, defaultBase string
	normalizeEndpoint      func(E) E
	sanitizeEndpoint       func(E, string) E
	mergeProfile           func(P, P) P
	normalizeProfile       func(P) P
	missingEndpoint        func(P) P
	keepDraft              func(P) bool
}

func (c endpointProfileCatalog[E, P]) endpointID(e E) string {
	return strings.TrimSpace(strField(e, "ID"))
}
func (c endpointProfileCatalog[E, P]) profileID(p P) string {
	return firstNonEmpty(strField(p, "ID"), strField(p, "Model"))
}

func profileFromEndpoint[E, P any](e E) P {
	var p P
	copyMatchingFields(reflect.ValueOf(&p).Elem(), reflect.ValueOf(&e).Elem(), nil)
	return p
}

func (c endpointProfileCatalog[E, P]) endpointFromProfile(p P, id string) E {
	var e E
	ev := reflect.ValueOf(&e).Elem()
	copyMatchingFields(ev, reflect.ValueOf(&p).Elem(), nil)
	setStrField(&e, "ID", id)
	for _, name := range [4]string{"Name", "Provider", "Protocol", "BaseURL"} {
		if f := ev.FieldByName(name); f.IsValid() && f.Kind() == reflect.String {
			f.SetString(strings.TrimSpace(f.String()))
		}
	}
	if c.normalizeEndpoint != nil {
		e = c.normalizeEndpoint(e)
	}
	return e
}

func profileHasRouting[E, P any](p P) bool {
	pv, et := reflect.ValueOf(&p).Elem(), reflect.TypeFor[E]()
	for i := range et.NumField() {
		if name := et.Field(i).Name; !routeMetaFields[name] {
			if f := pv.FieldByName(name); f.IsValid() && !f.IsZero() {
				return true
			}
		}
	}
	return false
}

func (c endpointProfileCatalog[E, P]) clearProfileRoute(p P) P {
	pv, et := reflect.ValueOf(&p).Elem(), reflect.TypeFor[E]()
	for i := range pv.NumField() {
		name := pv.Type().Field(i).Name
		if _, inEndpoint := et.FieldByName(name); (!routeMetaFields[name] && inEndpoint) || strings.HasPrefix(name, "LegacyOpenAI") {
			pv.Field(i).SetZero()
		}
	}
	return p
}

func (c endpointProfileCatalog[E, P]) sanitizeOneEndpoint(ep E, id string) E {
	if c.sanitizeEndpoint != nil {
		return c.sanitizeEndpoint(ep, id)
	}
	p := profileFromEndpoint[E, P](ep)
	if c.normalizeProfile != nil {
		p = c.normalizeProfile(p)
	}
	return c.endpointFromProfile(p, id)
}

func (c endpointProfileCatalog[E, P]) routeSignature(e E) string {
	norm := c.sanitizeOneEndpoint(e, "")
	ev := reflect.ValueOf(&norm).Elem()
	for _, name := range [4]string{"ID", "Name", "Enabled", "APIKey"} {
		if f := ev.FieldByName(name); f.IsValid() {
			f.SetZero()
		}
	}
	setStrField(&norm, "BaseURL", strings.TrimRight(strings.TrimSpace(strField(norm, "BaseURL")), "/"))
	encoded, _ := json.Marshal(norm)
	return string(encoded)
}

func (c endpointProfileCatalog[E, P]) mergeEndpoint(parent, child E) E {
	return c.endpointFromProfile(c.mergeProfile(profileFromEndpoint[E, P](parent), profileFromEndpoint[E, P](child)), firstNonEmpty(c.endpointID(child), c.endpointID(parent)))
}
func (c endpointProfileCatalog[E, P]) mergeEndpoints(parent, child []E) []E {
	return mergeNamedSlice(parent, child, c.endpointID, setEndpointID[E], c.mergeEndpoint, nil)
}
func (c endpointProfileCatalog[E, P]) mergeProfiles(parent, child []P) []P {
	return mergeNamedSlice(parent, child, c.profileID, setEndpointID[P], c.mergeProfile, c.keepDraft)
}
func (c endpointProfileCatalog[E, P]) findEndpoint(endpoints []E, id string) (E, bool) {
	return findByID(endpoints, id, c.endpointID)
}

func (c endpointProfileCatalog[E, P]) sanitizeEndpoints(endpoints []E) []E {
	out, seen := make([]E, 0, len(endpoints)), make(map[string]struct{}, len(endpoints))
	for _, ep := range endpoints {
		if id := c.endpointID(ep); id != "" && !hasKey(seen, id) {
			seen[id] = struct{}{}
			out = append(out, c.sanitizeOneEndpoint(ep, id))
		}
	}
	return out
}

func (c endpointProfileCatalog[E, P]) sanitizeProfiles(profiles []P, clean func(*P), isDraft func(P) bool, fillModel func(P) bool) []P {
	if len(profiles) == 0 {
		return profiles
	}
	out := make([]P, 0, len(profiles))
	for _, p := range profiles {
		clean(&p)
		id := c.profileID(p)
		setStrField(&p, "ID", id)
		if id == "" {
			if !isDraft(p) {
				continue
			}
			setStrField(&p, "BaseURL", strings.TrimSpace(strField(p, "BaseURL")))
		} else if strField(p, "Model") == "" && id != c.defaultID && (fillModel == nil || fillModel(p)) {
			setStrField(&p, "Model", id)
		}
		out = append(out, p)
	}
	return out
}

func (c endpointProfileCatalog[E, P]) withEndpoint(endpoints []E, defaultEp func() E, profile P) P {
	epID := strings.TrimSpace(strField(profile, "EndpointID"))
	if epID == "" {
		return profile
	}
	ep, ok := c.findEndpoint(endpoints, epID)
	if !ok && epID == c.defaultID && defaultEp != nil {
		ep, ok = defaultEp(), true
	}
	if !ok {
		if c.missingEndpoint != nil {
			return c.missingEndpoint(profile)
		}
		return profile
	}
	profile = c.clearProfileRoute(profile)
	copyMatchingFields(reflect.ValueOf(&profile).Elem(), reflect.ValueOf(&ep).Elem(), routeMetaFields)
	setStrField(&profile, "EndpointID", epID)
	return profile
}

func (c endpointProfileCatalog[E, P]) buildProfileMap(endpoints []E, profiles []P, defaultEp func() E, defaultProfile P) map[string]P {
	out := map[string]P{c.defaultID: defaultProfile}
	for _, p := range profiles {
		if id := c.profileID(p); id != "" {
			p = c.withEndpoint(endpoints, defaultEp, p)
			if c.normalizeProfile != nil {
				p = c.normalizeProfile(p)
			}
			setStrField(&p, "ID", id)
			out[id] = c.mergeProfile(out[id], p)
		}
	}
	return out
}

func (c endpointProfileCatalog[E, P]) prepareEndpointDraft(endpoints []E, endpoint E, profile *P, draftID string) []E {
	epID := firstNonEmpty(c.endpointID(endpoint), strField(*profile, "EndpointID"), draftID)
	setStrField(&endpoint, "ID", epID)
	if stored, ok := c.findEndpoint(endpoints, epID); ok {
		endpoint = c.mergeEndpoint(stored, endpoint)
	}
	setStrField(profile, "EndpointID", epID)
	return upsertByID(slices.Clone(endpoints), endpoint, c.endpointID, nil)
}

func (c endpointProfileCatalog[E, P]) applyEnvOverride(endpoints *[]E, profiles *[]P, epOverride E, applyEp bool, defaultEp E, profOverride P, applyProf bool, defaultProf P) {
	if applyEp {
		*endpoints = upsertDefault(*endpoints, c.defaultID, epOverride, defaultEp, c.endpointID, c.mergeEndpoint)
	}
	if applyProf {
		*profiles = upsertDefault(*profiles, c.defaultID, profOverride, defaultProf, c.profileID, c.mergeProfile)
	}
}

func (c endpointProfileCatalog[E, P]) migrateEmbedded(rawEndpoints []E, rawProfiles []P, defaultEp E, preMigrate func(P) P) ([]E, []P, bool) {
	endpoints, profiles, hasDefault := c.sanitizeEndpoints(rawEndpoints), make([]P, 0, len(rawProfiles)+1), false
	ensureEndpoint := func(cand E, base, fallbackName string) string {
		route, key := c.routeSignature(cand), strField(cand, "APIKey")
		for _, ep := range endpoints {
			if c.routeSignature(ep) == route && strField(ep, "APIKey") == key {
				return c.endpointID(ep)
			}
		}
		used := make(map[string]struct{}, len(endpoints))
		for _, ep := range endpoints {
			used[c.endpointID(ep)] = struct{}{}
		}
		epID := firstNonEmpty(base, c.defaultBase)
		for suffix := 2; hasKey(used, epID); suffix++ {
			epID = firstNonEmpty(base, c.defaultBase) + "-" + strconv.Itoa(suffix)
		}
		setStrField(&cand, "ID", epID)
		setStrField(&cand, "Name", firstNonEmpty(strField(cand, "Name"), fallbackName))
		endpoints = append(endpoints, cand)
		return epID
	}
	for _, p := range rawProfiles {
		if preMigrate != nil {
			p = preMigrate(p)
		}
		id, epID := c.profileID(p), strings.TrimSpace(strField(p, "EndpointID"))
		if id == "" {
			if epID == "" && profileHasRouting[E](p) {
				setStrField(&p, "EndpointID", ensureEndpoint(c.endpointFromProfile(p, ""), c.defaultBase, strField(p, "Name")))
			}
			profiles = append(profiles, c.clearProfileRoute(p))
			continue
		}
		hasDefault = hasDefault || id == c.defaultID
		if epID == "" {
			cand, base := c.endpointFromProfile(p, ""), id+"-endpoint"
			if id == c.defaultID {
				cand, base = c.mergeEndpoint(defaultEp, cand), c.defaultID
				setStrField(&cand, "ID", c.defaultID)
			}
			epID = ensureEndpoint(cand, base, strField(p, "Name"))
		}
		setStrField(&p, "ID", id)
		setStrField(&p, "EndpointID", epID)
		profiles = append(profiles, c.clearProfileRoute(p))
	}
	return c.sanitizeEndpoints(endpoints), profiles, hasDefault
}

func upsertDefault[T any](items []T, defaultID string, override, fallback T, idOf func(T) string, merge func(T, T) T) []T {
	if _, found := findByID(items, defaultID, idOf); found {
		return upsertByID(items, override, idOf, merge)
	}
	return append(items, merge(fallback, override))
}

type ModelProfileSettings struct {
	ID                  string                       `toml:"id,omitempty" json:"id,omitempty"`
	Name                string                       `toml:"name,omitempty" json:"name,omitempty"`
	Enabled             *bool                        `toml:"enabled,omitempty" json:"enabled,omitempty"`
	EndpointID          string                       `toml:"endpoint_id,omitempty" json:"endpoint_id,omitempty"`
	Model               string                       `toml:"model,omitempty" json:"model,omitempty"`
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

var modelCatalog = endpointProfileCatalog[ModelEndpointSettings, ModelProfileSettings]{
	defaultID: DefaultModelEndpointID, defaultBase: "endpoint",
	mergeProfile: mergeModelProfile, normalizeProfile: normalizeModelProfileRouting,
	missingEndpoint: func(p ModelProfileSettings) ModelProfileSettings { p.Provider = "__missing_endpoint__"; return p },
}

func MergeAgentModelSettings(parent, child AgentModelSettings) AgentModelSettings {
	return mergeAgentSlots(parent, child, mergeAgentModelOverride)
}

func ApplyModelEnvironment(cfg *Config) {
	if cfg == nil {
		return
	}
	ep, prof := ModelEndpointSettings{ID: DefaultModelEndpointID}, ModelProfileSettings{ID: DefaultModelEndpointID}
	if v := os.Getenv("OPENAI_API_KEY"); v != "" {
		cfg.OpenAIAPIKey, ep.APIKey = v, v
	}
	if v := os.Getenv("OPENAI_BASE_URL"); v != "" {
		cfg.OpenAIBaseURL, ep.BaseURL = v, v
	}
	if v := os.Getenv("OPENAI_MODEL"); v != "" {
		cfg.OpenAIModel, prof.Model = v, v
	}
	modelCatalog.applyEnvOverride(
		&cfg.ModelEndpoints, &cfg.ModelProfiles,
		ep, ep.APIKey != "" || ep.BaseURL != "", legacyModelEndpoint(cfg),
		prof, prof.Model != "", ModelProfileSettings{ID: DefaultModelEndpointID, EndpointID: DefaultModelEndpointID},
	)
	syncLegacyModelProjection(cfg)
}

func syncLegacyModelProjection(cfg *Config) {
	if cfg != nil {
		r := ResolveAgentModel(cfg, "")
		cfg.OpenAIAPIKey, cfg.OpenAIBaseURL, cfg.OpenAIModel, cfg.OpenAIContextWindowTokens = r.APIKey, r.BaseURL, r.Model, r.ContextWindowTokens
	}
}

func ResolveAgentModel(cfg *Config, agentKind string) ResolvedModelSettings {
	if cfg == nil {
		return ResolvedModelSettings{}
	}
	legacy := legacyModelProfile(cfg)
	profiles := modelCatalog.buildProfileMap(cfg.ModelEndpoints, cfg.ModelProfiles, func() ModelEndpointSettings { return legacyModelEndpoint(cfg) }, legacy)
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
		thinking = string(providers.NormalizeThinkingLevel(override.ThinkingLevel))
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
	tmp.ModelEndpoints = modelCatalog.prepareEndpointDraft(cfg.ModelEndpoints, endpoint, &profile, "__model_endpoint_draft__")
	return ResolveModelProfile(&tmp, profile)
}

func ResolveModelProfile(cfg *Config, draft ModelProfileSettings) (ResolvedModelSettings, error) {
	if cfg == nil {
		return ResolvedModelSettings{}, fmt.Errorf("config is nil")
	}
	originalID := modelCatalog.profileID(draft)
	if originalID == "" {
		return ResolvedModelSettings{}, fmt.Errorf("model profile requires an id or model")
	}
	base, _ := findByID(cfg.ModelProfiles, originalID, modelCatalog.profileID)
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
	_, ok := findByID(cfg.ModelProfiles, profileID, modelCatalog.profileID)
	return ok
}

func ResolveRuntimeModel(cfg *Config, selection RuntimeSelection) (ResolvedModelSettings, error) {
	id := selection.ModelProfileID()
	if cfg == nil || id == "" || !ModelProfileExists(cfg, id) {
		return ResolvedModelSettings{}, ErrRuntimeModelProfile
	}
	resolved, err := ResolveModelProfile(cfg, ModelProfileSettings{ID: id})
	if err != nil || len(resolved.ProtocolOptions) != 0 || (resolved.SessionKeyMapping != nil && resolved.SessionKeyMapping.Location != providers.SessionKeyLocationNone) {
		return ResolvedModelSettings{}, ErrRuntimeModelProfile
	}
	registry, err := builtin.NewRegistry()
	if err != nil {
		return ResolvedModelSettings{}, err
	}
	provider := providers.ProviderID(resolved.Provider)
	if provider == "" {
		provider = providers.ProviderOpenAICompatible
	}
	route, err := registry.Resolve(providers.ModelConfig{Provider: provider, Protocol: providers.ProtocolID(resolved.Protocol), BaseURL: resolved.BaseURL, Model: resolved.Model, APIKey: resolved.APIKey, Headers: resolved.Headers})
	want := providers.ProtocolOpenAIResponses
	if selection.Kind == RuntimeClaude {
		want = providers.ProtocolAnthropicMessages
	}
	if err != nil || route.Protocol != want {
		return ResolvedModelSettings{}, ErrRuntimeModelProfile
	}
	u, err := url.Parse(route.BaseURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(route.APIKey, "\r\n\x00") {
		return ResolvedModelSettings{}, ErrRuntimeModelProfile
	}
	for k, v := range route.Headers {
		if strings.ContainsAny(k+v, "\r\n\x00") {
			return ResolvedModelSettings{}, ErrRuntimeModelProfile
		}
	}
	resolved.Protocol, resolved.BaseURL, resolved.Headers = string(route.Protocol), strings.TrimRight(route.BaseURL, "/"), route.Headers
	if strings.TrimSpace(resolved.Model) == "" {
		return ResolvedModelSettings{}, fmt.Errorf("%w: model is empty", ErrRuntimeModelProfile)
	}
	return resolved, nil
}

func sanitizeModelProfiles(profiles []ModelProfileSettings) []ModelProfileSettings {
	return modelCatalog.sanitizeProfiles(
		profiles,
		func(p *ModelProfileSettings) {
			p.EndpointID, p.Model, p.Name = strings.TrimSpace(p.EndpointID), strings.TrimSpace(p.Model), strings.TrimSpace(p.Name)
			p.ContextWindowTokens, p.MaxTokens = clampIntPtr(p.ContextWindowTokens, 1, MaxContextWindowTokens), clampIntPtr(p.MaxTokens, 1, 0)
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
	defaultEp := modelCatalog.endpointFromProfile(legacyDefault, DefaultModelEndpointID)
	rawEndpoints := settings.ModelEndpoints
	if hasLegacy {
		rawEndpoints = upsertByID(modelCatalog.sanitizeEndpoints(rawEndpoints), defaultEp, modelCatalog.endpointID, modelCatalog.mergeEndpoint)
	}
	endpoints, profiles, hasDefaultProfile := modelCatalog.migrateEmbedded(rawEndpoints, settings.ModelProfiles, defaultEp, func(raw ModelProfileSettings) ModelProfileSettings {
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
		profiles = append([]ModelProfileSettings{modelCatalog.clearProfileRoute(legacyDefault)}, profiles...)
	}
	settings.OpenAIAPIKey, settings.OpenAIBaseURL, settings.OpenAIModel, settings.OpenAIContextWindowTokens = "", "", "", nil
	settings.ModelEndpoints, settings.ModelProfiles = endpoints, profiles
	return settings, migrated
}

func hasLegacyTopLevelModelSettings(s Settings) bool {
	return s.OpenAIAPIKey != "" || strings.TrimSpace(s.OpenAIBaseURL) != "" || strings.TrimSpace(s.OpenAIModel) != "" || s.OpenAIContextWindowTokens != nil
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
	return modelCatalog.endpointFromProfile(legacyModelProfile(cfg), DefaultModelEndpointID)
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
	prevProvider, prevProtocol, prevScope := strings.TrimSpace(out.Provider), strings.TrimSpace(out.Protocol), originCredentialScope(out.BaseURL, out.Provider)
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
		merged := maps.Clone(out.Headers)
		if merged == nil {
			merged = make(map[string]string, len(child.Headers))
		}
		maps.Copy(merged, child.Headers)
		out.Headers = merged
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
		parent.ThinkingLevel = string(providers.NormalizeThinkingLevel(child.ThinkingLevel))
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
	for _, host := range [4]struct {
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

type DecisionSettings struct {
	Enabled            bool                       `toml:"enabled" json:"enabled"`
	Endpoints          []DecisionEndpointSettings `toml:"endpoints" json:"endpoints"`
	Profiles           []DecisionProfileSettings  `toml:"profiles" json:"profiles"`
	DefaultProfileID   string                     `toml:"default_profile_id" json:"default_profile_id"`
	GamePresentation   bool                       `toml:"game_presentation" json:"game_presentation"`
	LoreClassification bool                       `toml:"lore_classification" json:"lore_classification"`
	SemanticTriggers   bool                       `toml:"semantic_triggers" json:"semantic_triggers"`
}

type DecisionEndpointSettings struct {
	ID       string `toml:"id" json:"id"`
	Name     string `toml:"name" json:"name"`
	Enabled  *bool  `toml:"enabled,omitempty" json:"enabled,omitempty"`
	Endpoint string `toml:"endpoint" json:"endpoint"`
	APIKey   string `toml:"api_key" json:"api_key"`
}

type DecisionProfileSettings struct {
	ID         string `toml:"id" json:"id"`
	Name       string `toml:"name" json:"name"`
	Enabled    *bool  `toml:"enabled,omitempty" json:"enabled,omitempty"`
	EndpointID string `toml:"endpoint_id" json:"endpoint_id"`
	Model      string `toml:"model" json:"model"`
}

type ResolvedDecisionModel struct{ Endpoint, APIKey, Model string }

func (s *DecisionSettings) Resolve() (ResolvedDecisionModel, bool) {
	if s == nil || !s.Enabled || s.DefaultProfileID == "" {
		return ResolvedDecisionModel{}, false
	}
	profile, ok := findByID(s.Profiles, s.DefaultProfileID, func(p DecisionProfileSettings) string { return p.ID })
	if !ok || !boolValue(profile.Enabled, true) || profile.EndpointID == "" || strings.TrimSpace(profile.Model) == "" {
		return ResolvedDecisionModel{}, false
	}
	ep, ok := findByID(s.Endpoints, profile.EndpointID, func(e DecisionEndpointSettings) string { return e.ID })
	if !ok || !boolValue(ep.Enabled, true) {
		return ResolvedDecisionModel{}, false
	}
	address, err := url.Parse(strings.TrimSpace(ep.Endpoint))
	if err != nil || address.Host == "" || (address.Scheme != "https" && address.Scheme != "http") || address.User != nil {
		return ResolvedDecisionModel{}, false
	}
	return ResolvedDecisionModel{Endpoint: address.String(), APIKey: strings.TrimSpace(ep.APIKey), Model: strings.TrimSpace(profile.Model)}, true
}

func (s *DecisionSettings) Configured() bool { _, ok := s.Resolve(); return ok }

type ComfyUIInputBinding struct {
	NodeID    string `toml:"node_id" json:"node_id"`
	InputName string `toml:"input_name" json:"input_name"`
}

type ComfyUIBindings struct {
	Prompt *ComfyUIInputBinding `toml:"prompt,omitempty" json:"prompt,omitempty"`
	Count  *ComfyUIInputBinding `toml:"count,omitempty" json:"count,omitempty"`
	Width  *ComfyUIInputBinding `toml:"width,omitempty" json:"width,omitempty"`
	Height *ComfyUIInputBinding `toml:"height,omitempty" json:"height,omitempty"`
}

type ComfyUIProfileSettings struct {
	WorkflowMode     string           `toml:"workflow_mode,omitempty" json:"workflow_mode,omitempty"`
	Workflow         string           `toml:"workflow,omitempty" json:"workflow,omitempty"`
	WorkflowName     string           `toml:"workflow_name,omitempty" json:"workflow_name,omitempty"`
	WorkflowID       string           `toml:"workflow_id,omitempty" json:"workflow_id,omitempty"`
	WorkflowPath     string           `toml:"workflow_path,omitempty" json:"workflow_path,omitempty"`
	WorkflowModified int64            `toml:"workflow_modified,omitempty" json:"workflow_modified,omitempty"`
	WorkflowJobID    string           `toml:"workflow_job_id,omitempty" json:"workflow_job_id,omitempty"`
	WorkflowJobTime  int64            `toml:"workflow_job_time,omitempty" json:"workflow_job_time,omitempty"`
	Bindings         *ComfyUIBindings `toml:"bindings,omitempty" json:"bindings,omitempty"`
}

type ImageAPIProfileSettings struct {
	ID                  string                  `toml:"id,omitempty" json:"id,omitempty"`
	Name                string                  `toml:"name,omitempty" json:"name,omitempty"`
	EndpointID          string                  `toml:"endpoint_id,omitempty" json:"endpoint_id,omitempty"`
	Model               string                  `toml:"model,omitempty" json:"model,omitempty"`
	Provider            string                  `toml:"provider,omitempty" json:"provider,omitempty"`
	Protocol            string                  `toml:"protocol,omitempty" json:"protocol,omitempty"`
	APIKey              string                  `toml:"api_key,omitempty" json:"api_key,omitempty"`
	BaseURL             string                  `toml:"base_url,omitempty" json:"base_url,omitempty"`
	PromptGuide         string                  `toml:"prompt_guide,omitempty" json:"prompt_guide,omitempty"`
	Headers             map[string]string       `toml:"headers,omitempty" json:"headers,omitempty"`
	DefaultSize         string                  `toml:"default_size,omitempty" json:"default_size,omitempty"`
	DefaultAspectRatio  string                  `toml:"default_aspect_ratio,omitempty" json:"default_aspect_ratio,omitempty"`
	DefaultResolution   string                  `toml:"default_resolution,omitempty" json:"default_resolution,omitempty"`
	DefaultQuality      string                  `toml:"default_quality,omitempty" json:"default_quality,omitempty"`
	DefaultOutputFormat string                  `toml:"default_output_format,omitempty" json:"default_output_format,omitempty"`
	ComfyUI             *ComfyUIProfileSettings `toml:"comfyui,omitempty" json:"comfyui,omitempty"`
}

type ImageAPIEndpointSettings struct {
	ID       string            `toml:"id,omitempty" json:"id,omitempty"`
	Name     string            `toml:"name,omitempty" json:"name,omitempty"`
	Provider string            `toml:"provider,omitempty" json:"provider,omitempty"`
	Protocol string            `toml:"protocol,omitempty" json:"protocol,omitempty"`
	APIKey   string            `toml:"api_key,omitempty" json:"api_key,omitempty"`
	BaseURL  string            `toml:"base_url,omitempty" json:"base_url,omitempty"`
	Headers  map[string]string `toml:"headers,omitempty" json:"headers,omitempty"`
}

type ResolvedImageAPIProfile struct {
	ProfileID, Name, Provider, Protocol, APIKey, BaseURL, Model, PromptGuide string
	Headers                                                                  map[string]string
	Size, AspectRatio, Resolution, Quality, OutputFormat                     string
	ComfyUI                                                                  ComfyUIProfileSettings
}

type imageProviderDefaults struct {
	Protocol, BaseURL, Model, Size, Resolution, Quality, OutputFormat string
	RequiresAPIKey                                                    bool
}

var (
	imageProviderDefaultTable = map[string]imageProviderDefaults{
		ImageProviderOpenAI:     {Protocol: ImageProtocolOpenAI, BaseURL: DefaultImageAPIBaseURL, Model: DefaultImageAPIModel, Quality: "auto", OutputFormat: "png", RequiresAPIKey: true},
		ImageProviderXAI:        {Protocol: ImageProtocolXAI, BaseURL: "https://api.x.ai/v1", Model: "grok-imagine-image-2.0", Resolution: "1k", Quality: "medium", RequiresAPIKey: true},
		ImageProviderComfyUI:    {Protocol: ImageProtocolComfyUI, BaseURL: "http://127.0.0.1:8188", Size: "1024x1024"},
		ImageProviderVolcengine: {Protocol: ImageProtocolArk, BaseURL: "https://ark.cn-beijing.volces.com/api/v3", Model: "doubao-seedream-5-0-260128", Resolution: "2K", OutputFormat: "png", RequiresAPIKey: true},
		ImageProviderGoogle:     {Protocol: ImageProtocolGemini, BaseURL: "https://generativelanguage.googleapis.com/v1", Model: "gemini-3.1-flash-image", Resolution: "1K", RequiresAPIKey: true},
		ImageProviderCustom:     {Protocol: ImageProtocolOpenAI},
	}
	imageAPICatalog = endpointProfileCatalog[ImageAPIEndpointSettings, ImageAPIProfileSettings]{
		defaultID: DefaultImageAPIProfileID, defaultBase: "image-endpoint",
		mergeProfile: mergeImageAPIProfile, keepDraft: hasImageAPIProfileDraftFields,
		normalizeEndpoint: func(e ImageAPIEndpointSettings) ImageAPIEndpointSettings {
			e.Provider, e.Protocol = normalizeImageAPIProvider(e.Provider), normalizeImageAPIProtocol(e.Protocol)
			return e
		},
		sanitizeEndpoint: func(e ImageAPIEndpointSettings, id string) ImageAPIEndpointSettings {
			e.ID, e.Name, e.BaseURL = id, strings.TrimSpace(e.Name), strings.TrimSpace(e.BaseURL)
			e.Provider, e.Protocol, e.Headers = normalizeImageAPIProvider(e.Provider), normalizeImageAPIProtocol(e.Protocol), sanitizeTrimmedStringMap(e.Headers, false)
			return e
		},
	}
)

func DefaultImageAPIEndpoint() ImageAPIEndpointSettings {
	return ImageAPIEndpointSettings{ID: DefaultImageAPIProfileID, Name: "Default image endpoint", Provider: DefaultImageAPIProvider, Protocol: DefaultImageAPIProtocol, BaseURL: DefaultImageAPIBaseURL}
}

func DefaultImageAPIProfile() ImageAPIProfileSettings {
	return ImageAPIProfileSettings{ID: DefaultImageAPIProfileID, Name: "Default image model", EndpointID: DefaultImageAPIProfileID, Model: DefaultImageAPIModel, DefaultQuality: "auto", DefaultOutputFormat: "png"}
}

func ApplyImageAPIEnvironment(cfg *Config) {
	if cfg == nil {
		return
	}
	provider, protocol := strings.TrimSpace(os.Getenv("DENOVA_IMAGE_PROVIDER")), strings.TrimSpace(os.Getenv("DENOVA_IMAGE_PROTOCOL"))
	allowLegacy := (provider == "" || normalizeImageAPIProvider(provider) == ImageProviderOpenAI) &&
		(protocol == "" || normalizeImageAPIProtocol(protocol) == ImageProtocolOpenAI)
	var usedLegacy bool
	envVal := func(cur, leg string) string {
		if v, ok := os.LookupEnv(cur); ok {
			return v
		}
		if allowLegacy {
			if v, ok := os.LookupEnv(leg); ok {
				usedLegacy = true
				return v
			}
		}
		return ""
	}
	apiKey, baseURL, model := envVal("DENOVA_IMAGE_API_KEY", "OPENAI_IMAGE_API_KEY"), strings.TrimSpace(envVal("DENOVA_IMAGE_BASE_URL", "OPENAI_IMAGE_BASE_URL")), strings.TrimSpace(envVal("DENOVA_IMAGE_MODEL", "OPENAI_IMAGE_MODEL"))
	if usedLegacy {
		provider, protocol = firstNonEmpty(provider, ImageProviderOpenAI), firstNonEmpty(protocol, ImageProtocolOpenAI)
	}
	epOverride := ImageAPIEndpointSettings{ID: DefaultImageAPIProfileID, Provider: provider, Protocol: protocol, APIKey: apiKey, BaseURL: baseURL}
	if epOverride.Provider == "" && epOverride.Protocol == "" && epOverride.APIKey == "" && epOverride.BaseURL == "" && model == "" {
		return
	}
	imageAPICatalog.applyEnvOverride(
		&cfg.ImageAPIEndpoints, &cfg.ImageAPIProfiles,
		epOverride, true, DefaultImageAPIEndpoint(),
		ImageAPIProfileSettings{ID: DefaultImageAPIProfileID, Model: model}, model != "", DefaultImageAPIProfile(),
	)
}

func ResolveImageAPIProfile(cfg *Config, requestedID string) (ResolvedImageAPIProfile, error) {
	if cfg == nil {
		return ResolvedImageAPIProfile{}, ErrImageAPIProfileNotFound
	}
	defaultProfile := imageAPICatalog.withEndpoint(cfg.ImageAPIEndpoints, DefaultImageAPIEndpoint, DefaultImageAPIProfile())
	profiles := imageAPICatalog.buildProfileMap(cfg.ImageAPIEndpoints, cfg.ImageAPIProfiles, DefaultImageAPIEndpoint, defaultProfile)
	profileID := firstNonEmpty(requestedID, cfg.DefaultImageAPIProfileID, DefaultImageAPIProfileID)
	profile, ok := profiles[profileID]
	if !ok {
		return ResolvedImageAPIProfile{}, fmt.Errorf("%w: %s", ErrImageAPIProfileNotFound, profileID)
	}
	return resolveImageAPIProfileValue(profileID, profile, true)
}

func ResolveImageAPIProfileEndpointDraft(cfg *Config, ep ImageAPIEndpointSettings, draft ImageAPIProfileSettings) (ResolvedImageAPIProfile, error) {
	return resolveImageAPIEndpointDraft(cfg, ep, draft, true)
}

func ResolveImageAPIConnectionEndpointDraft(cfg *Config, ep ImageAPIEndpointSettings, draft ImageAPIProfileSettings) (ResolvedImageAPIProfile, error) {
	return resolveImageAPIEndpointDraft(cfg, ep, draft, false)
}

func resolveImageAPIEndpointDraft(cfg *Config, ep ImageAPIEndpointSettings, draft ImageAPIProfileSettings, forGeneration bool) (ResolvedImageAPIProfile, error) {
	if cfg == nil {
		return ResolvedImageAPIProfile{}, fmt.Errorf("config is nil")
	}
	tmp := *cfg
	tmp.ImageAPIEndpoints = imageAPICatalog.prepareEndpointDraft(cfg.ImageAPIEndpoints, ep, &draft, "__image_endpoint_draft__")
	originalID := imageAPICatalog.profileID(draft)
	if originalID == "" {
		return ResolvedImageAPIProfile{}, fmt.Errorf("image model profile requires an id or model")
	}
	base, ok := findByID(tmp.ImageAPIProfiles, originalID, imageAPICatalog.profileID)
	if !ok && originalID == DefaultImageAPIProfileID {
		base = DefaultImageAPIProfile()
	}
	base = imageAPICatalog.withEndpoint(tmp.ImageAPIEndpoints, DefaultImageAPIEndpoint, base)
	draft = imageAPICatalog.withEndpoint(tmp.ImageAPIEndpoints, DefaultImageAPIEndpoint, draft)
	merged := mergeImageAPIProfile(base, draft)
	if draft.APIKey == "" {
		merged.APIKey = ""
		if strings.TrimSpace(base.APIKey) != "" && imageAPICredentialScope(base) == imageAPICredentialScope(merged) {
			merged.APIKey = base.APIKey
		}
	}
	return resolveImageAPIProfileValue(originalID, merged, forGeneration)
}

func resolveImageAPIProfileValue(profileID string, p ImageAPIProfileSettings, forGeneration bool) (ResolvedImageAPIProfile, error) {
	provider := normalizeImageAPIProvider(p.Provider)
	defaults, ok := imageProviderDefaultTable[provider]
	if provider == "" || !ok {
		return ResolvedImageAPIProfile{}, fmt.Errorf("%w: %s", ErrImageProviderInvalid, p.Provider)
	}
	protocol := firstNonEmpty(normalizeImageAPIProtocol(p.Protocol), defaults.Protocol)
	if !slices.Contains([]string{ImageProtocolOpenAI, ImageProtocolXAI, ImageProtocolComfyUI, ImageProtocolArk, ImageProtocolGemini}, protocol) {
		return ResolvedImageAPIProfile{}, fmt.Errorf("%w: %s", ErrImageProtocolInvalid, protocol)
	}
	baseURL, model, comfy := firstNonEmpty(p.BaseURL, defaults.BaseURL), firstNonEmpty(p.Model, defaults.Model), normalizeComfyUIProfile(p.ComfyUI)
	if forGeneration {
		if protocol == ImageProtocolComfyUI && comfy.Workflow == "" {
			return ResolvedImageAPIProfile{}, ErrComfyUIWorkflowMissing
		}
		if protocol != ImageProtocolComfyUI && model == "" {
			return ResolvedImageAPIProfile{}, ErrImageAPIModelMissing
		}
	}
	if defaults.RequiresAPIKey && strings.TrimSpace(p.APIKey) == "" {
		return ResolvedImageAPIProfile{}, ErrImageAPIKeyMissing
	}
	if baseURL == "" {
		return ResolvedImageAPIProfile{}, fmt.Errorf("image model base URL is missing")
	}
	promptGuide := strings.TrimSpace(p.PromptGuide)
	if len(promptGuide) > MaxImagePromptGuideBytes {
		return ResolvedImageAPIProfile{}, fmt.Errorf("image model prompt guide exceeds %d bytes", MaxImagePromptGuideBytes)
	}
	return ResolvedImageAPIProfile{
		ProfileID: profileID, Name: strings.TrimSpace(p.Name), Provider: provider, Protocol: protocol,
		APIKey: strings.TrimSpace(p.APIKey), BaseURL: baseURL, Model: model, PromptGuide: promptGuide,
		Headers:      maps.Clone(p.Headers),
		Size:         firstNonEmpty(trimNonAuto(p.DefaultSize, false), defaults.Size),
		AspectRatio:  trimNonAuto(p.DefaultAspectRatio, true),
		Resolution:   firstNonEmpty(strings.TrimSpace(p.DefaultResolution), defaults.Resolution),
		Quality:      firstNonEmpty(normalizeImageAPIQuality(p.DefaultQuality), defaults.Quality),
		OutputFormat: firstNonEmpty(normalizeImageAPIOutputFormat(p.DefaultOutputFormat), defaults.OutputFormat),
		ComfyUI:      comfy,
	}, nil
}

func normalizeImageOutputFields(p *ImageAPIProfileSettings) {
	p.DefaultSize, p.DefaultAspectRatio = trimNonAuto(p.DefaultSize, false), trimNonAuto(p.DefaultAspectRatio, true)
	p.DefaultResolution = strings.TrimSpace(p.DefaultResolution)
	p.DefaultQuality, p.DefaultOutputFormat = normalizeImageAPIQuality(p.DefaultQuality), normalizeImageAPIOutputFormat(p.DefaultOutputFormat)
	if p.ComfyUI != nil {
		n := normalizeComfyUIProfile(p.ComfyUI)
		p.ComfyUI = &n
	}
}

func sanitizeImageAPIProfiles(profiles []ImageAPIProfileSettings) []ImageAPIProfileSettings {
	return imageAPICatalog.sanitizeProfiles(
		profiles,
		func(p *ImageAPIProfileSettings) {
			p.Name, p.EndpointID = strings.TrimSpace(p.Name), strings.TrimSpace(p.EndpointID)
			if p.Provider != "" {
				p.Provider = firstNonEmpty(normalizeImageAPIProvider(p.Provider), strings.ToLower(strings.TrimSpace(p.Provider)))
			}
			p.Protocol = normalizeImageAPIProtocol(p.Protocol)
			p.BaseURL, p.Model, p.PromptGuide = strings.TrimSpace(p.BaseURL), strings.TrimSpace(p.Model), strings.TrimSpace(p.PromptGuide)
			p.Headers = sanitizeTrimmedStringMap(p.Headers, false)
			normalizeImageOutputFields(p)
		},
		hasImageAPIProfileDraftFields,
		func(p ImageAPIProfileSettings) bool { return p.Provider != ImageProviderComfyUI },
	)
}

func migrateImageAPIEndpointSettings(settings Settings) (Settings, bool) {
	migrated := hasEmbeddedImageAPIEndpointSettings(settings)
	settings.ImageAPIEndpoints, settings.ImageAPIProfiles, _ = imageAPICatalog.migrateEmbedded(settings.ImageAPIEndpoints, settings.ImageAPIProfiles, DefaultImageAPIEndpoint(), nil)
	return settings, migrated
}

func hasEmbeddedImageAPIEndpointSettings(s Settings) bool {
	return slices.ContainsFunc(s.ImageAPIProfiles, func(p ImageAPIProfileSettings) bool {
		return profileHasRouting[ImageAPIEndpointSettings](p) || (strings.TrimSpace(p.EndpointID) == "" && (firstNonEmpty(p.ID, p.Model) != "" || p.ComfyUI != nil))
	})
}

func hasImageAPIProfileDraftFields(p ImageAPIProfileSettings) bool {
	return profileHasRouting[ImageAPIEndpointSettings](p) || p.ComfyUI != nil || firstNonEmpty(
		p.Name, p.Model, p.PromptGuide, p.DefaultSize, p.DefaultAspectRatio, p.DefaultResolution, p.DefaultQuality, p.DefaultOutputFormat,
	) != ""
}

func mergeImageAPIProfile(parent, child ImageAPIProfileSettings) ImageAPIProfileSettings {
	out := parent
	prevProtocol := firstNonEmpty(normalizeImageAPIProtocol(out.Protocol), imageProviderDefaultTable[normalizeImageAPIProvider(out.Provider)].Protocol)
	prevScope := imageAPICredentialScope(out)
	if id := firstNonEmpty(child.ID, child.Model); id != "" {
		out.ID = id
	}
	out.Name = strings.TrimSpace(child.Name)
	overrideTrim(&out.EndpointID, child.EndpointID)
	resetOutput := func() {
		out.Model, out.PromptGuide, out.ComfyUI = "", "", nil
		out.DefaultSize, out.DefaultAspectRatio, out.DefaultResolution, out.DefaultQuality, out.DefaultOutputFormat = "", "", "", "", ""
	}
	if child.Provider != "" {
		provider := firstNonEmpty(normalizeImageAPIProvider(child.Provider), strings.ToLower(strings.TrimSpace(child.Provider)))
		if normalizeImageAPIProvider(out.Provider) != provider {
			out.Protocol, out.BaseURL = "", ""
			resetOutput()
		}
		out.Provider = provider
	}
	if child.Protocol != "" {
		protocol := normalizeImageAPIProtocol(child.Protocol)
		if prevProtocol != "" && protocol != prevProtocol {
			resetOutput()
		}
		out.Protocol = protocol
	}
	overrideTrim(&out.BaseURL, child.BaseURL)
	if prevScope != imageAPICredentialScope(out) {
		out.APIKey, out.Headers = "", nil
	}
	if child.APIKey != "" {
		out.APIKey = child.APIKey
	}
	overrideTrim(&out.Model, child.Model)
	overrideTrim(&out.PromptGuide, child.PromptGuide)
	if child.Headers != nil {
		out.Headers = maps.Clone(child.Headers)
	}
	for _, pair := range [5]struct {
		dst *string
		src string
	}{
		{&out.DefaultSize, child.DefaultSize}, {&out.DefaultAspectRatio, child.DefaultAspectRatio},
		{&out.DefaultResolution, child.DefaultResolution}, {&out.DefaultQuality, child.DefaultQuality},
		{&out.DefaultOutputFormat, child.DefaultOutputFormat},
	} {
		if pair.src != "" {
			*pair.dst = pair.src
		}
	}
	if child.ComfyUI != nil {
		out.ComfyUI = child.ComfyUI
	}
	normalizeImageOutputFields(&out)
	return out
}

func imageAPICredentialScope(p ImageAPIProfileSettings) string {
	return originCredentialScope(firstNonEmpty(p.BaseURL, imageProviderDefaultTable[normalizeImageAPIProvider(p.Provider)].BaseURL), "")
}

func normalizeImageAPIProvider(provider string) string {
	if p := strings.ToLower(strings.TrimSpace(provider)); p == "" {
		return ImageProviderOpenAI
	} else {
		return allowedString(p, ImageProviderOpenAI, ImageProviderXAI, ImageProviderComfyUI, ImageProviderVolcengine, ImageProviderGoogle, ImageProviderCustom)
	}
}

func normalizeImageAPIProtocol(protocol string) string {
	return strings.ToLower(strings.TrimSpace(protocol))
}

func trimNonAuto(v string, lower bool) string {
	if v = strings.TrimSpace(v); lower {
		v = strings.ToLower(v)
	}
	if strings.EqualFold(v, "auto") {
		return ""
	}
	return v
}

func normalizeImageAPIQuality(q string) string {
	return allowedString(strings.ToLower(strings.TrimSpace(q)), "standard", "hd", "low", "medium", "high")
}

func normalizeImageAPIOutputFormat(f string) string {
	if f = strings.ToLower(strings.TrimSpace(f)); f == "jpg" {
		return "jpeg"
	}
	return allowedString(f, "jpeg", "png", "webp")
}

func normalizeComfyUIProfile(s *ComfyUIProfileSettings) ComfyUIProfileSettings {
	if s == nil {
		return ComfyUIProfileSettings{WorkflowMode: ComfyUIWorkflowRemote}
	}
	out := ComfyUIProfileSettings{
		WorkflowMode: firstNonEmpty(strings.ToLower(strings.TrimSpace(s.WorkflowMode)), ComfyUIWorkflowRemote),
		Workflow:     strings.TrimSpace(s.Workflow), WorkflowName: strings.TrimSpace(s.WorkflowName),
		WorkflowID: strings.TrimSpace(s.WorkflowID), WorkflowPath: strings.TrimSpace(s.WorkflowPath),
		WorkflowModified: s.WorkflowModified, WorkflowJobID: strings.TrimSpace(s.WorkflowJobID), WorkflowJobTime: s.WorkflowJobTime,
	}
	if s.Bindings != nil {
		norm := func(in *ComfyUIInputBinding) *ComfyUIInputBinding {
			if in != nil {
				if n := (&ComfyUIInputBinding{strings.TrimSpace(in.NodeID), strings.TrimSpace(in.InputName)}); n.NodeID != "" && n.InputName != "" {
					return n
				}
			}
			return nil
		}
		if b := (&ComfyUIBindings{norm(s.Bindings.Prompt), norm(s.Bindings.Count), norm(s.Bindings.Width), norm(s.Bindings.Height)}); b.Prompt != nil || b.Count != nil || b.Width != nil || b.Height != nil {
			out.Bindings = b
		}
	}
	switch out.WorkflowMode {
	case ComfyUIWorkflowAPI:
		return ComfyUIProfileSettings{WorkflowMode: ComfyUIWorkflowAPI, Workflow: out.Workflow, WorkflowName: out.WorkflowName}
	case ComfyUIWorkflowRemote:
		return out
	default:
		return ComfyUIProfileSettings{WorkflowMode: ComfyUIWorkflowRemote}
	}
}

func originCredentialScope(baseURL, provider string) string {
	if baseURL = strings.TrimSpace(baseURL); baseURL != "" {
		if parsed, err := url.Parse(baseURL); err == nil && parsed.Scheme != "" && parsed.Host != "" {
			return "origin:" + strings.ToLower(parsed.Scheme) + "://" + strings.ToLower(parsed.Host)
		}
		return "endpoint:" + strings.ToLower(strings.TrimRight(baseURL, "/"))
	}
	return "provider:" + strings.ToLower(strings.TrimSpace(provider))
}

func setEndpointID[T any](item *T, id string) { setStrField(item, "ID", id) }

func strField(v any, name string) string {
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.Pointer {
		rv = rv.Elem()
	}
	return rv.FieldByName(name).String()
}

func setStrField(ptr any, name, val string) {
	reflect.ValueOf(ptr).Elem().FieldByName(name).SetString(val)
}

func copyMatchingFields(dst, src reflect.Value, skip map[string]bool) {
	for i := range dst.NumField() {
		name := dst.Type().Field(i).Name
		sf := src.FieldByName(name)
		if skip[name] || !sf.IsValid() || sf.Type() != dst.Field(i).Type() {
			continue
		}
		switch v := sf.Interface().(type) {
		case map[string]string:
			dst.Field(i).Set(reflect.ValueOf(maps.Clone(v)))
		case map[string]any:
			dst.Field(i).Set(reflect.ValueOf(cloneAnyMap(v)))
		default:
			if sf.Kind() == reflect.Pointer && !sf.IsNil() && sf.Type().Elem().Kind() == reflect.Struct {
				cp := reflect.New(sf.Type().Elem())
				cp.Elem().Set(sf.Elem())
				dst.Field(i).Set(cp)
			} else {
				dst.Field(i).Set(sf)
			}
		}
	}
}

func cloneAnyMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	return mergeAnyMap(nil, m)
}

func mergeAnyMap(parent, child map[string]any) map[string]any {
	out := make(map[string]any, len(parent)+len(child))
	for _, src := range [2]map[string]any{parent, child} {
		for k, v := range src {
			if nested, ok := v.(map[string]any); ok {
				base, _ := out[k].(map[string]any)
				out[k] = mergeAnyMap(base, nested)
			} else {
				out[k] = v
			}
		}
	}
	return out
}
