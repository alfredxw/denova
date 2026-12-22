package config

import (
	"cmp"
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
	defaultEndpointID    = "default"
	defaultContextWindow = 400000
	maxContextWindow     = 2000000

	DefaultImageAPIProfileID = "default"
	ImageProviderOpenAI      = "openai"
	ImageProviderXAI         = "xai"
	ImageProviderComfyUI     = "comfyui"
	ImageProviderVolcengine  = "volcengine"
	ImageProviderGoogle      = "google"
	ImageProviderCustom      = "custom"
	ImageProviderBailian     = "bailian"
	ImageProtocolOpenAI      = "openai-images"
	ImageProtocolXAI         = "xai-images"
	ImageProtocolComfyUI     = "comfyui-workflow"
	ImageProtocolArk         = "ark-images"
	ImageProtocolGemini      = "gemini-images"

	ImageProtocolBailianOpenAI     = "bailian-openai-images"
	ImageProtocolBailianMultimodal = "bailian-multimodal-images"

	DefaultImageAPIProvider = ImageProviderOpenAI
	DefaultImageAPIProtocol = ImageProtocolOpenAI
	DefaultImageAPIBaseURL  = "https://api.openai.com/v1"
	DefaultImageAPIModel    = "gpt-image-2"
	// MaxImagePromptGuideBytes bounds one model-authored context fragment while
	// leaving enough room for detailed examples and model-specific syntax.
	MaxImagePromptGuideBytes = 64 * 1024

	ComfyUIWorkflowAPI    = "api"
	ComfyUIWorkflowRemote = "remote"
)

var (
	ErrRuntimeModelProfile     = errors.New("runtime API model profile is unavailable or incompatible")
	ErrImageAPIProfileNotFound = errors.New("image model profile not found")
	ErrImageAPIKeyMissing      = errors.New("image model API key is missing")
	ErrImageAPIModelMissing    = errors.New("image model is missing")
	errComfyUIWorkflowMissing  = errors.New("ComfyUI API-format workflow is missing")
	routeMetaFields            = map[string]bool{"ID": true, "Name": true, "Enabled": true}
)

type endpointProfileCatalog[E, P any] struct {
	defaultID, defaultBase string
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
func (c endpointProfileCatalog[E, P]) findEndpoint(eps []E, id string) (E, bool) {
	return findByID(eps, id, c.endpointID)
}
func (c endpointProfileCatalog[E, P]) mergeEndpoints(p, ch []E) []E {
	return mergeNamedSlice(p, ch, c.endpointID, c.mergeEndpoint, nil)
}
func (c endpointProfileCatalog[E, P]) mergeProfiles(p, ch []P) []P {
	return mergeNamedSlice(p, ch, c.profileID, c.mergeProfile, c.keepDraft)
}
func (c endpointProfileCatalog[E, P]) mergeEndpoint(p, ch E) E {
	return c.sanitizeEndpoint(copyStruct[E](c.mergeProfile(copyStruct[P](p), copyStruct[P](ch))), firstNonEmpty(c.endpointID(ch), c.endpointID(p)))
}

// scanRoute inspects (clear=false) or clears (clear=true) endpoint routing fields on a profile.
func scanRoute[E, P any](p *P, clear bool) (hasRoute bool) {
	pv, et := reflect.ValueOf(p).Elem(), reflect.TypeFor[E]()
	for i := range pv.NumField() {
		name := pv.Type().Field(i).Name
		if _, inEp := et.FieldByName(name); !routeMetaFields[name] && inEp {
			hasRoute = hasRoute || !pv.Field(i).IsZero()
			if clear {
				pv.Field(i).SetZero()
			}
		} else if clear && strings.HasPrefix(name, "LegacyOpenAI") {
			pv.Field(i).SetZero()
		}
	}
	return hasRoute
}

func (c endpointProfileCatalog[E, P]) routeSignature(e E) string {
	norm := c.sanitizeEndpoint(e, "")
	ev := reflect.ValueOf(&norm).Elem()
	for _, name := range [4]string{"ID", "Name", "Enabled", "APIKey"} {
		if f := ev.FieldByName(name); f.IsValid() {
			f.SetZero()
		}
	}
	setStrField(&norm, "BaseURL", strings.TrimRight(strings.TrimSpace(strField(norm, "BaseURL")), "/"))
	b, _ := json.Marshal(norm)
	return string(b)
}

func (c endpointProfileCatalog[E, P]) sanitizeEndpoints(endpoints []E) []E {
	out, seen := make([]E, 0, len(endpoints)), make(map[string]bool, len(endpoints))
	for _, ep := range endpoints {
		if id := c.endpointID(ep); id != "" && !seen[id] {
			seen[id], out = true, append(out, c.sanitizeEndpoint(ep, id))
		}
	}
	return out
}

func (c endpointProfileCatalog[E, P]) sanitizeProfiles(profiles []P, clean func(*P), isDraft, fillModel func(P) bool) []P {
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
	scanRoute[E](&profile, true)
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

func (c endpointProfileCatalog[E, P]) prepareDraft(endpoints []E, profiles []P, ep E, draft P, draftID, label string) ([]E, P, P, string, bool, error) {
	epID := firstNonEmpty(c.endpointID(ep), strField(draft, "EndpointID"), draftID)
	setStrField(&ep, "ID", epID)
	if stored, ok := c.findEndpoint(endpoints, epID); ok {
		ep = c.mergeEndpoint(stored, ep)
	}
	setStrField(&draft, "EndpointID", epID)
	eps, id := upsertByID(slices.Clone(endpoints), ep, c.endpointID, nil), c.profileID(draft)
	if id == "" {
		return nil, draft, draft, "", false, fmt.Errorf("%s profile requires an id or model", label)
	}
	base, ok := findByID(profiles, id, c.profileID)
	return eps, base, draft, id, ok, nil
}

func upsertDefaultEnv[T any](items *[]T, idOf func(T) string, def, ovr T, merge func(T, T) T) {
	if i := slices.IndexFunc(*items, func(x T) bool { return idOf(x) == idOf(ovr) }); i >= 0 {
		(*items)[i] = merge((*items)[i], ovr)
	} else {
		*items = append(*items, merge(def, ovr))
	}
}

func (c endpointProfileCatalog[E, P]) migrateEmbedded(rawEndpoints []E, rawProfiles []P, defaultEp E, preMigrate func(P) (P, bool)) ([]E, []P, bool, bool) {
	endpoints, profiles, hasDefault, migrated := c.sanitizeEndpoints(rawEndpoints), make([]P, 0, len(rawProfiles)+1), false, false
	for _, p := range rawProfiles {
		var extra bool
		p, extra = preMigrate(p)
		migrated = migrated || extra
		id, epID, hasRoute := c.profileID(p), strings.TrimSpace(strField(p, "EndpointID")), scanRoute[E](&p, false)
		if id != "" {
			hasDefault = hasDefault || id == c.defaultID
			setStrField(&p, "ID", id)
		}
		migrated = migrated || hasRoute || (epID == "" && id != "")
		if epID == "" && (id != "" || hasRoute) {
			cand, prefix := c.sanitizeEndpoint(copyStruct[E](p), ""), c.defaultBase
			if id == c.defaultID {
				cand, prefix = c.mergeEndpoint(defaultEp, cand), c.defaultID
			} else if id != "" {
				prefix = id + "-endpoint"
			}
			route, key := c.routeSignature(cand), strField(cand, "APIKey")
			if i := slices.IndexFunc(endpoints, func(ep E) bool { return c.routeSignature(ep) == route && strField(ep, "APIKey") == key }); i >= 0 {
				epID = c.endpointID(endpoints[i])
			} else {
				epID = prefix
				for n := 2; slices.ContainsFunc(endpoints, func(e E) bool { return c.endpointID(e) == epID }); n++ {
					epID = prefix + "-" + strconv.Itoa(n)
				}
				setStrField(&cand, "ID", epID)
				setStrField(&cand, "Name", firstNonEmpty(strField(cand, "Name"), strField(p, "Name")))
				endpoints = append(endpoints, cand)
			}
		}
		if epID != "" {
			setStrField(&p, "EndpointID", epID)
		}
		scanRoute[E](&p, true)
		profiles = append(profiles, p)
	}
	return c.sanitizeEndpoints(endpoints), profiles, hasDefault, migrated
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
	defaultID: defaultEndpointID, defaultBase: "endpoint",
	mergeProfile: mergeModelProfile, normalizeProfile: normalizeModelProfileRouting,
	missingEndpoint: func(p ModelProfileSettings) ModelProfileSettings { p.Provider = "__missing_endpoint__"; return p },
	sanitizeEndpoint: func(e ModelEndpointSettings, id string) ModelEndpointSettings {
		e = copyStruct[ModelEndpointSettings](normalizeModelProfileRouting(copyStruct[ModelProfileSettings](e)))
		e.ID = id
		trimStrings(&e.Name, &e.Provider, &e.Protocol, &e.BaseURL)
		return e
	},
}

func applyModelEnvironment(cfg *Config) {
	if cfg == nil {
		return
	}
	ep, prof := ModelEndpointSettings{ID: defaultEndpointID}, ModelProfileSettings{ID: defaultEndpointID}
	envSet := func(key string, dst, ovr *string) {
		if v := os.Getenv(key); v != "" {
			*dst, *ovr = v, v
		}
	}
	envSet("OPENAI_API_KEY", &cfg.OpenAIAPIKey, &ep.APIKey)
	envSet("OPENAI_BASE_URL", &cfg.OpenAIBaseURL, &ep.BaseURL)
	envSet("OPENAI_MODEL", &cfg.OpenAIModel, &prof.Model)
	if ep.APIKey != "" || ep.BaseURL != "" {
		upsertDefaultEnv(&cfg.ModelEndpoints, modelCatalog.endpointID, legacyModelEndpoint(cfg), ep, modelCatalog.mergeEndpoint)
	}
	if prof.Model != "" {
		upsertDefaultEnv(&cfg.ModelProfiles, modelCatalog.profileID, ModelProfileSettings{ID: defaultEndpointID, EndpointID: defaultEndpointID}, prof, mergeModelProfile)
	}
	r := ResolveAgentModel(cfg, "")
	cfg.OpenAIAPIKey, cfg.OpenAIBaseURL, cfg.OpenAIModel, cfg.OpenAIContextWindowTokens = r.APIKey, r.BaseURL, r.Model, r.ContextWindowTokens
}

func ResolveAgentModel(cfg *Config, agentKind string) ResolvedModelSettings {
	if cfg == nil {
		return ResolvedModelSettings{}
	}
	inherit := func(p, base ModelProfileSettings, copyRoute bool) ModelProfileSettings {
		if copyRoute {
			p.Provider = firstNonEmpty(p.Provider, base.Provider)
		}
		if p.Provider == "" || (copyRoute && p.Provider == base.Provider) {
			if copyRoute {
				p.Protocol = firstNonEmpty(p.Protocol, base.Protocol)
			}
			p.BaseURL = firstNonEmpty(p.BaseURL, base.BaseURL)
		}
		if p.APIKey == "" && originCredentialScope(p.BaseURL, p.Provider) == originCredentialScope(base.BaseURL, base.Provider) {
			p.APIKey = base.APIKey
		}
		p.Model, p.ContextWindowTokens = firstNonEmpty(p.Model, base.Model), cmp.Or(p.ContextWindowTokens, base.ContextWindowTokens)
		return p
	}
	legacy := legacyModelProfile(cfg)
	profiles := modelCatalog.buildProfileMap(cfg.ModelEndpoints, cfg.ModelProfiles, func() ModelEndpointSettings { return legacyModelEndpoint(cfg) }, legacy)
	def := inherit(profiles[defaultEndpointID], legacy, false)
	override := mergeAgentModelOverride(cfg.AgentModels.Default, cfg.AgentModels.activeSlot(agentKind))
	profileID := firstNonEmpty(override.ProfileID, defaultEndpointID)
	p, ok := profiles[profileID]
	if !ok || profileID == defaultEndpointID {
		profileID, p = defaultEndpointID, def
	} else {
		p = inherit(p, def, true)
	}
	return ResolvedModelSettings{
		profileID, p.Provider, p.Protocol, p.APIKey, p.BaseURL, p.Model, maps.Clone(p.Headers),
		mergeAnyMap(nil, p.ProtocolOptions), clonePtr(p.SessionKeyMapping), cmp.Or(override.Temperature, p.Temperature), *p.ContextWindowTokens, p.MaxTokens, string(providers.NormalizeThinkingLevel(override.ThinkingLevel)),
	}
}

func ResolveModelProfileDraft(cfg *Config, endpoint ModelEndpointSettings, draft ModelProfileSettings) (ResolvedModelSettings, error) {
	if cfg == nil {
		return ResolvedModelSettings{}, errors.New("config is nil")
	}
	eps, base, draft, originalID, _, err := modelCatalog.prepareDraft(cfg.ModelEndpoints, cfg.ModelProfiles, endpoint, draft, "__model_endpoint_draft__", "model")
	if err != nil {
		return ResolvedModelSettings{}, err
	}
	tmp, draft := *cfg, mergeModelProfile(base, draft)
	draft.ID = "__model_validation__"
	tmp.ModelEndpoints, tmp.ModelProfiles, tmp.AgentModels = eps, append(slices.Clone(cfg.ModelProfiles), draft), AgentModelSettings{Default: AgentModelOverride{ProfileID: draft.ID}}
	resolved := ResolveAgentModel(&tmp, "")
	resolved.ProfileID = originalID
	return resolved, nil
}

func ApplyAgentModelSelection(cfg *Config, agentKind, profileID, thinkingLevel string) error {
	if cfg == nil {
		return errors.New("config is nil")
	}
	kind := strings.TrimSpace(agentKind)
	if _, ok := LookupAgentKind(kind); !ok {
		return fmt.Errorf("unsupported Agent kind %q", agentKind)
	}
	if profileID = strings.TrimSpace(profileID); !modelProfileExists(cfg, profileID) {
		return fmt.Errorf("model profile %q does not exist", profileID)
	}
	level, err := providers.ParseThinkingLevel(thinkingLevel)
	if err != nil {
		return err
	}
	o := cfg.AgentModels.activeSlot(kind)
	o.ProfileID, o.ThinkingLevel = profileID, string(level)
	cfg.AgentModels.setActiveSlot(kind, o)
	return nil
}

func modelProfileExists(cfg *Config, profileID string) bool {
	profileID = strings.TrimSpace(profileID)
	_, ok := findByID(cfg.ModelProfiles, profileID, modelCatalog.profileID)
	return profileID == defaultEndpointID || (profileID != "" && ok)
}

func ResolveRuntimeModel(cfg *Config, selection RuntimeSelection) (ResolvedModelSettings, error) {
	id := selection.ModelProfileID()
	if cfg == nil || id == "" || !modelProfileExists(cfg, id) {
		return ResolvedModelSettings{}, ErrRuntimeModelProfile
	}
	tmp := *cfg
	tmp.AgentModels = AgentModelSettings{Default: AgentModelOverride{ProfileID: id}}
	resolved := ResolveAgentModel(&tmp, "")
	if len(resolved.ProtocolOptions) != 0 || (resolved.SessionKeyMapping != nil && resolved.SessionKeyMapping.Location != providers.SessionKeyLocationNone) {
		return ResolvedModelSettings{}, ErrRuntimeModelProfile
	}
	reg, err := builtin.NewRegistry()
	if err != nil {
		return ResolvedModelSettings{}, err
	}
	route, err := reg.Resolve(providers.ModelConfig{
		Provider: providers.ProviderID(firstNonEmpty(resolved.Provider, string(providers.ProviderOpenAICompatible))),
		Protocol: providers.ProtocolID(resolved.Protocol), BaseURL: resolved.BaseURL, Model: resolved.Model, APIKey: resolved.APIKey, Headers: resolved.Headers,
	})
	want := providers.ProtocolOpenAIResponses
	if selection.Kind == RuntimeClaude {
		want = providers.ProtocolAnthropicMessages
	}
	u, parseErr := url.Parse(route.BaseURL)
	bad := err != nil || route.Protocol != want || parseErr != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(route.APIKey, "\r\n\x00")
	for k, v := range route.Headers {
		bad = bad || strings.ContainsAny(k+v, "\r\n\x00")
	}
	if bad {
		return ResolvedModelSettings{}, ErrRuntimeModelProfile
	}
	if strings.TrimSpace(resolved.Model) == "" {
		return ResolvedModelSettings{}, fmt.Errorf("%w: model is empty", ErrRuntimeModelProfile)
	}
	resolved.Protocol, resolved.BaseURL, resolved.Headers = string(route.Protocol), strings.TrimRight(route.BaseURL, "/"), route.Headers
	return resolved, nil
}

func sanitizeModelProfiles(profiles []ModelProfileSettings) []ModelProfileSettings {
	return modelCatalog.sanitizeProfiles(profiles, func(p *ModelProfileSettings) {
		trimStrings(&p.EndpointID, &p.Model, &p.Name)
		p.ContextWindowTokens, p.MaxTokens = clampIntPtr(p.ContextWindowTokens, 1, maxContextWindow), clampIntPtr(p.MaxTokens, 1, 0)
	}, func(p ModelProfileSettings) bool {
		return p.Name != "" || scanRoute[ModelEndpointSettings](&p, false) || p.Temperature != nil || p.ContextWindowTokens != nil || p.MaxTokens != nil
	}, nil)
}

func migrateModelEndpointSettings(s Settings) (Settings, bool) {
	hasLegacy := s.OpenAIAPIKey != "" || strings.TrimSpace(s.OpenAIBaseURL) != "" || strings.TrimSpace(s.OpenAIModel) != "" || s.OpenAIContextWindowTokens != nil
	legacyDefault := ModelProfileSettings{ID: defaultEndpointID, Name: "Default model", APIKey: s.OpenAIAPIKey, BaseURL: s.OpenAIBaseURL, Model: s.OpenAIModel, ContextWindowTokens: s.OpenAIContextWindowTokens}
	defaultEp, rawEndpoints := modelCatalog.sanitizeEndpoint(copyStruct[ModelEndpointSettings](legacyDefault), defaultEndpointID), s.ModelEndpoints
	if hasLegacy {
		rawEndpoints = upsertByID(modelCatalog.sanitizeEndpoints(rawEndpoints), defaultEp, modelCatalog.endpointID, modelCatalog.mergeEndpoint)
	}
	endpoints, profiles, hasDefault, migrated := modelCatalog.migrateEmbedded(rawEndpoints, s.ModelProfiles, defaultEp, func(raw ModelProfileSettings) (ModelProfileSettings, bool) {
		hadLegacy := raw.LegacyOpenAIAPIKey != "" || raw.LegacyOpenAIBaseURL != "" || raw.LegacyOpenAIModel != ""
		p := migrateLegacyModelProfile(raw)
		if hasLegacy && strings.TrimSpace(raw.EndpointID) == "" && !scanRoute[ModelEndpointSettings](&raw, false) {
			p.APIKey, p.BaseURL = firstNonEmpty(p.APIKey, legacyDefault.APIKey), firstNonEmpty(p.BaseURL, legacyDefault.BaseURL)
		}
		return p, hadLegacy
	})
	if hasLegacy && !hasDefault {
		legacyDefault.EndpointID = defaultEndpointID
		scanRoute[ModelEndpointSettings](&legacyDefault, true)
		profiles = append([]ModelProfileSettings{legacyDefault}, profiles...)
	}
	s.OpenAIAPIKey, s.OpenAIBaseURL, s.OpenAIModel, s.OpenAIContextWindowTokens, s.ModelEndpoints, s.ModelProfiles = "", "", "", nil, endpoints, profiles
	return s, hasLegacy || migrated
}

func legacyModelProfile(cfg *Config) ModelProfileSettings {
	return normalizeModelProfileRouting(ModelProfileSettings{
		ID: defaultEndpointID, Name: "默认模型", APIKey: cfg.OpenAIAPIKey, BaseURL: cfg.OpenAIBaseURL,
		Model: cfg.OpenAIModel, ContextWindowTokens: new(resolveInt(&cfg.OpenAIContextWindowTokens, defaultContextWindow, 1, 0)),
	})
}
func legacyModelEndpoint(cfg *Config) ModelEndpointSettings {
	return modelCatalog.sanitizeEndpoint(copyStruct[ModelEndpointSettings](legacyModelProfile(cfg)), defaultEndpointID)
}
func migrateLegacyModelProfile(p ModelProfileSettings) ModelProfileSettings {
	p.APIKey, p.BaseURL, p.Model = cmp.Or(p.APIKey, p.LegacyOpenAIAPIKey), firstNonEmpty(p.BaseURL, p.LegacyOpenAIBaseURL), firstNonEmpty(p.Model, p.LegacyOpenAIModel)
	p.LegacyOpenAIAPIKey, p.LegacyOpenAIBaseURL, p.LegacyOpenAIModel = "", "", ""
	return p
}

func mergeModelProfile(out, child ModelProfileSettings) ModelProfileSettings {
	prevProvider, prevProtocol, prevScope := strings.TrimSpace(out.Provider), strings.TrimSpace(out.Protocol), originCredentialScope(out.BaseURL, out.Provider)
	overrideTrim(&out.ID, firstNonEmpty(child.ID, child.Model))
	out.Name = strings.TrimSpace(child.Name)
	overrideTrimFields(&out, child, "EndpointID", "Model")
	if p := strings.TrimSpace(child.Provider); p != "" {
		inherited := strings.TrimSpace(out.Provider)
		if inherited == "" && strings.TrimSpace(out.BaseURL) != "" {
			inherited = inferModelProvider(out.BaseURL)
		}
		if inherited != "" && p != inherited {
			out.BaseURL, out.Protocol = "", ""
		}
		out.Provider = p
	}
	overrideTrim(&out.Protocol, child.Protocol)
	out.BaseURL = cmp.Or(child.BaseURL, out.BaseURL)
	if prevScope != originCredentialScope(out.BaseURL, out.Provider) {
		out.APIKey, out.Headers, out.ProtocolOptions, out.SessionKeyMapping = "", nil, nil, nil
	} else if prevProtocol != strings.TrimSpace(out.Protocol) {
		out.ProtocolOptions, out.SessionKeyMapping = nil, nil
	}
	if prevProvider != strings.TrimSpace(out.Provider) {
		out.SessionKeyMapping = nil
	}
	out.APIKey = cmp.Or(child.APIKey, out.APIKey)
	if child.Headers != nil {
		if out.Headers = maps.Clone(out.Headers); out.Headers == nil {
			out.Headers = make(map[string]string, len(child.Headers))
		}
		maps.Copy(out.Headers, child.Headers)
	}
	if child.ProtocolOptions != nil {
		out.ProtocolOptions = mergeAnyMap(out.ProtocolOptions, child.ProtocolOptions)
	}
	out = mergePtrStruct(out, child)
	out.SessionKeyMapping = clonePtr(out.SessionKeyMapping)
	return out
}

func mergeAgentModelOverride(parent, child AgentModelOverride) AgentModelOverride {
	overrideTrim(&parent.ProfileID, child.ProfileID)
	parent.Temperature = cmp.Or(child.Temperature, parent.Temperature)
	if child.ThinkingLevel != "" {
		parent.ThinkingLevel = string(providers.NormalizeThinkingLevel(child.ThinkingLevel))
	}
	return parent
}

func normalizeModelProfileRouting(p ModelProfileSettings) ModelProfileSettings {
	p = migrateLegacyModelProfile(p)
	trimStrings(&p.Provider, &p.Protocol)
	if p.SessionKeyMapping != nil {
		m := *p.SessionKeyMapping
		m.Location, m.Name = providers.SessionKeyLocation(strings.ToLower(strings.TrimSpace(string(m.Location)))), strings.TrimSpace(m.Name)
		p.SessionKeyMapping = &m
	}
	if p.Provider == "" && strings.TrimSpace(p.BaseURL) != "" {
		p.Provider, p.Protocol = inferModelProvider(p.BaseURL), firstNonEmpty(p.Protocol, string(providers.ProtocolOpenAIChatCompletions))
	}
	return p
}

func inferModelProvider(baseURL string) string {
	norm := strings.ToLower(strings.TrimSpace(baseURL))
	for _, h := range [4][2]string{
		{"api.deepseek.com", string(providers.ProviderDeepSeek)}, {"api.openai.com", string(providers.ProviderOpenAI)},
		{"ark.cn-beijing.volces.com", string(providers.ProviderVolcengine)}, {"generativelanguage.googleapis.com", string(providers.ProviderGoogle)},
	} {
		if strings.Contains(norm, h[0]) {
			return h[1]
		}
	}
	return string(providers.ProviderOpenAICompatible)
}

// DefaultDecisionModel is the model name used by the Bailian decision
// connection template and newly created decision profiles.
const DefaultDecisionModel = "decision-model"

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
	p, ok := findByID(s.Profiles, s.DefaultProfileID, func(p DecisionProfileSettings) string { return p.ID })
	ep, epOK := findByID(s.Endpoints, p.EndpointID, func(e DecisionEndpointSettings) string { return e.ID })
	if !ok || !epOK || !boolValue(p.Enabled, true) || !boolValue(ep.Enabled, true) || p.EndpointID == "" || strings.TrimSpace(p.Model) == "" {
		return ResolvedDecisionModel{}, false
	}
	if u, err := url.Parse(strings.TrimSpace(ep.Endpoint)); err == nil && u.Host != "" && (u.Scheme == "https" || u.Scheme == "http") && u.User == nil {
		return ResolvedDecisionModel{u.String(), strings.TrimSpace(ep.APIKey), strings.TrimSpace(p.Model)}, true
	}
	return ResolvedDecisionModel{}, false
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
	ID                      string                  `toml:"id,omitempty" json:"id,omitempty"`
	Name                    string                  `toml:"name,omitempty" json:"name,omitempty"`
	EndpointID              string                  `toml:"endpoint_id,omitempty" json:"endpoint_id,omitempty"`
	Model                   string                  `toml:"model,omitempty" json:"model,omitempty"`
	Provider                string                  `toml:"provider,omitempty" json:"provider,omitempty"`
	Protocol                string                  `toml:"protocol,omitempty" json:"protocol,omitempty"`
	APIKey                  string                  `toml:"api_key,omitempty" json:"api_key,omitempty"`
	BaseURL                 string                  `toml:"base_url,omitempty" json:"base_url,omitempty"`
	PromptGuide             string                  `toml:"prompt_guide,omitempty" json:"prompt_guide,omitempty"`
	Headers                 map[string]string       `toml:"headers,omitempty" json:"headers,omitempty"`
	DefaultSize             string                  `toml:"default_size,omitempty" json:"default_size,omitempty"`
	DefaultAspectRatio      string                  `toml:"default_aspect_ratio,omitempty" json:"default_aspect_ratio,omitempty"`
	DefaultResolution       string                  `toml:"default_resolution,omitempty" json:"default_resolution,omitempty"`
	DefaultQuality          string                  `toml:"default_quality,omitempty" json:"default_quality,omitempty"`
	DefaultOutputFormat     string                  `toml:"default_output_format,omitempty" json:"default_output_format,omitempty"`
	DefaultNegativePrompt   string                  `toml:"default_negative_prompt,omitempty" json:"default_negative_prompt,omitempty"`
	DefaultSeed             *int64                  `toml:"default_seed,omitempty" json:"default_seed,omitempty"`
	DefaultPromptExtend     *bool                   `toml:"default_prompt_extend,omitempty" json:"default_prompt_extend,omitempty"`
	DefaultThinkingMode     *bool                   `toml:"default_thinking_mode,omitempty" json:"default_thinking_mode,omitempty"`
	DefaultWatermark        *bool                   `toml:"default_watermark,omitempty" json:"default_watermark,omitempty"`
	DefaultEnableSequential *bool                   `toml:"default_enable_sequential,omitempty" json:"default_enable_sequential,omitempty"`
	ComfyUI                 *ComfyUIProfileSettings `toml:"comfyui,omitempty" json:"comfyui,omitempty"`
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
	ProfileID        string
	Name             string
	Provider         string
	Protocol         string
	APIKey           string
	BaseURL          string
	Model            string
	PromptGuide      string
	Headers          map[string]string
	Size             string
	AspectRatio      string
	Resolution       string
	Quality          string
	OutputFormat     string
	NegativePrompt   string
	Seed             *int64
	PromptExtend     *bool
	ThinkingMode     *bool
	Watermark        *bool
	EnableSequential *bool
	ComfyUI          ComfyUIProfileSettings
}
type imageProviderDefaults struct {
	Protocol, BaseURL, Model, Size, Resolution, Quality, OutputFormat string
	RequiresAPIKey                                                    bool
}

var (
	imageProviderDefaultTable = map[string]imageProviderDefaults{
		ImageProviderOpenAI:     {Protocol: ImageProtocolOpenAI, BaseURL: "https://api.openai.com/v1", Model: "gpt-image-2", Quality: "auto", OutputFormat: "png", RequiresAPIKey: true},
		ImageProviderXAI:        {Protocol: ImageProtocolXAI, BaseURL: "https://api.x.ai/v1", Model: "grok-imagine-image-2.0", Resolution: "1k", Quality: "medium", RequiresAPIKey: true},
		ImageProviderComfyUI:    {Protocol: ImageProtocolComfyUI, BaseURL: "http://127.0.0.1:8188", Size: "1024x1024"},
		ImageProviderVolcengine: {Protocol: ImageProtocolArk, BaseURL: "https://ark.cn-beijing.volces.com/api/v3", Model: "doubao-seedream-5-0-260128", Resolution: "2K", OutputFormat: "png", RequiresAPIKey: true},
		ImageProviderGoogle:     {Protocol: ImageProtocolGemini, BaseURL: "https://generativelanguage.googleapis.com/v1", Model: "gemini-3.1-flash-image", Resolution: "1K", RequiresAPIKey: true},
		ImageProviderBailian:    {Protocol: ImageProtocolBailianMultimodal, BaseURL: DefaultBailianBaseURL, Model: "qwen-image-3.0-pro", RequiresAPIKey: true},
		ImageProviderCustom:     {Protocol: ImageProtocolOpenAI},
	}
	imageAPICatalog = endpointProfileCatalog[ImageAPIEndpointSettings, ImageAPIProfileSettings]{
		defaultID: DefaultImageAPIProfileID, defaultBase: "image-endpoint",
		mergeProfile: mergeImageAPIProfile, keepDraft: hasImageAPIProfileDraftFields,
		sanitizeEndpoint: func(e ImageAPIEndpointSettings, id string) ImageAPIEndpointSettings {
			e.ID, e.Name, e.BaseURL = id, strings.TrimSpace(e.Name), strings.TrimSpace(e.BaseURL)
			e.Provider, e.Protocol, e.Headers = normalizeImageAPIProvider(e.Provider), strings.ToLower(strings.TrimSpace(e.Protocol)), sanitizeTrimmedStringMap(e.Headers, false)
			return e
		},
	}
)

func imageDefaultsForProvider(provider string) (imageProviderDefaults, bool) {
	defaults, ok := imageProviderDefaultTable[normalizeImageAPIProvider(provider)]
	return defaults, ok
}

func defaultImageAPIEndpoint() ImageAPIEndpointSettings {
	return ImageAPIEndpointSettings{DefaultImageAPIProfileID, "Default image endpoint", ImageProviderOpenAI, ImageProtocolOpenAI, "", "https://api.openai.com/v1", nil}
}
func defaultImageAPIProfile() ImageAPIProfileSettings {
	return ImageAPIProfileSettings{ID: DefaultImageAPIProfileID, Name: "Default image model", EndpointID: DefaultImageAPIProfileID, Model: "gpt-image-2", DefaultQuality: "auto", DefaultOutputFormat: "png"}
}

func ApplyImageAPIEnvironment(cfg *Config) {
	if cfg == nil {
		return
	}
	provider, protocol := strings.TrimSpace(os.Getenv("DENOVA_IMAGE_PROVIDER")), strings.TrimSpace(os.Getenv("DENOVA_IMAGE_PROTOCOL"))
	allowLegacy, usedLegacy := (provider == "" || normalizeImageAPIProvider(provider) == ImageProviderOpenAI) && (protocol == "" || strings.ToLower(protocol) == ImageProtocolOpenAI), false
	envVal := func(cur, leg string) string {
		if v, ok := os.LookupEnv(cur); ok {
			return v
		}
		if v, ok := os.LookupEnv(leg); ok && allowLegacy {
			usedLegacy = true
			return v
		}
		return ""
	}
	apiKey, baseURL, model := envVal("DENOVA_IMAGE_API_KEY", "OPENAI_IMAGE_API_KEY"), strings.TrimSpace(envVal("DENOVA_IMAGE_BASE_URL", "OPENAI_IMAGE_BASE_URL")), strings.TrimSpace(envVal("DENOVA_IMAGE_MODEL", "OPENAI_IMAGE_MODEL"))
	if usedLegacy {
		provider, protocol = firstNonEmpty(provider, ImageProviderOpenAI), firstNonEmpty(protocol, ImageProtocolOpenAI)
	}
	if provider == "" && protocol == "" && apiKey == "" && baseURL == "" && model == "" {
		return
	}
	upsertDefaultEnv(&cfg.ImageAPIEndpoints, imageAPICatalog.endpointID, defaultImageAPIEndpoint(),
		ImageAPIEndpointSettings{ID: DefaultImageAPIProfileID, Provider: provider, Protocol: protocol, APIKey: apiKey, BaseURL: baseURL}, imageAPICatalog.mergeEndpoint)
	if model != "" {
		upsertDefaultEnv(&cfg.ImageAPIProfiles, imageAPICatalog.profileID, defaultImageAPIProfile(),
			ImageAPIProfileSettings{ID: DefaultImageAPIProfileID, Model: model}, mergeImageAPIProfile)
	}
}

func ResolveImageAPIProfile(cfg *Config, requestedID string) (ResolvedImageAPIProfile, error) {
	if cfg == nil {
		return ResolvedImageAPIProfile{}, ErrImageAPIProfileNotFound
	}
	def := imageAPICatalog.withEndpoint(cfg.ImageAPIEndpoints, defaultImageAPIEndpoint, defaultImageAPIProfile())
	profiles := imageAPICatalog.buildProfileMap(cfg.ImageAPIEndpoints, cfg.ImageAPIProfiles, defaultImageAPIEndpoint, def)
	id := firstNonEmpty(requestedID, cfg.DefaultImageAPIProfileID, DefaultImageAPIProfileID)
	if p, ok := profiles[id]; ok {
		return resolveImageAPIProfileValue(id, p, true)
	}
	return ResolvedImageAPIProfile{}, fmt.Errorf("%w: %s", ErrImageAPIProfileNotFound, id)
}

func ResolveImageAPIProfileEndpointDraft(cfg *Config, ep ImageAPIEndpointSettings, draft ImageAPIProfileSettings) (ResolvedImageAPIProfile, error) {
	return resolveImageAPIEndpointDraft(cfg, ep, draft, true)
}
func ResolveImageAPIConnectionEndpointDraft(cfg *Config, ep ImageAPIEndpointSettings, draft ImageAPIProfileSettings) (ResolvedImageAPIProfile, error) {
	return resolveImageAPIEndpointDraft(cfg, ep, draft, false)
}

func resolveImageAPIEndpointDraft(cfg *Config, ep ImageAPIEndpointSettings, draft ImageAPIProfileSettings, forGeneration bool) (ResolvedImageAPIProfile, error) {
	if cfg == nil {
		return ResolvedImageAPIProfile{}, errors.New("config is nil")
	}
	eps, base, draft, originalID, ok, err := imageAPICatalog.prepareDraft(cfg.ImageAPIEndpoints, cfg.ImageAPIProfiles, ep, draft, "__image_endpoint_draft__", "image model")
	if err != nil {
		return ResolvedImageAPIProfile{}, err
	}
	if !ok && originalID == DefaultImageAPIProfileID {
		base = defaultImageAPIProfile()
	}
	base, draft = imageAPICatalog.withEndpoint(eps, defaultImageAPIEndpoint, base), imageAPICatalog.withEndpoint(eps, defaultImageAPIEndpoint, draft)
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
		return ResolvedImageAPIProfile{}, fmt.Errorf("image provider is invalid: %s", p.Provider)
	}
	protocol := firstNonEmpty(strings.ToLower(strings.TrimSpace(p.Protocol)), defaults.Protocol)
	if !isSupportedImageAPIProtocol(protocol) {
		return ResolvedImageAPIProfile{}, fmt.Errorf("image protocol is invalid: %s", protocol)
	}
	baseURL := firstNonEmpty(p.BaseURL, defaults.BaseURL)
	model := firstNonEmpty(p.Model, imageDefaultModelForProtocol(provider, protocol, defaults.Model))
	comfy, promptGuide := normalizeComfyUIProfile(p.ComfyUI), strings.TrimSpace(p.PromptGuide)
	switch {
	case forGeneration && protocol == ImageProtocolComfyUI && comfy.Workflow == "":
		return ResolvedImageAPIProfile{}, errComfyUIWorkflowMissing
	case forGeneration && protocol != ImageProtocolComfyUI && model == "":
		return ResolvedImageAPIProfile{}, ErrImageAPIModelMissing
	case defaults.RequiresAPIKey && strings.TrimSpace(p.APIKey) == "":
		return ResolvedImageAPIProfile{}, ErrImageAPIKeyMissing
	case baseURL == "":
		return ResolvedImageAPIProfile{}, errors.New("image model base URL is missing")
	case len(promptGuide) > MaxImagePromptGuideBytes:
		return ResolvedImageAPIProfile{}, fmt.Errorf("image model prompt guide exceeds %d bytes", MaxImagePromptGuideBytes)
	}
	if provider == ImageProviderBailian || isBailianImageProtocol(protocol) {
		normalized, err := NormalizeHost(baseURL)
		if err != nil {
			return ResolvedImageAPIProfile{}, err
		}
		baseURL = normalized
	}
	normalizeImageOutputFields(&p)
	return ResolvedImageAPIProfile{
		ProfileID:        profileID,
		Name:             strings.TrimSpace(p.Name),
		Provider:         provider,
		Protocol:         protocol,
		APIKey:           strings.TrimSpace(p.APIKey),
		BaseURL:          baseURL,
		Model:            model,
		PromptGuide:      promptGuide,
		Headers:          maps.Clone(p.Headers),
		Size:             firstNonEmpty(p.DefaultSize, defaults.Size),
		AspectRatio:      p.DefaultAspectRatio,
		Resolution:       firstNonEmpty(p.DefaultResolution, defaults.Resolution),
		Quality:          firstNonEmpty(p.DefaultQuality, defaults.Quality),
		OutputFormat:     firstNonEmpty(p.DefaultOutputFormat, defaults.OutputFormat),
		NegativePrompt:   strings.TrimSpace(p.DefaultNegativePrompt),
		Seed:             p.DefaultSeed,
		PromptExtend:     p.DefaultPromptExtend,
		ThinkingMode:     p.DefaultThinkingMode,
		Watermark:        p.DefaultWatermark,
		EnableSequential: p.DefaultEnableSequential,
		ComfyUI:          comfy,
	}, nil
}

func normalizeImageOutputFields(p *ImageAPIProfileSettings) {
	p.DefaultSize, p.DefaultAspectRatio, p.DefaultResolution = trimNonAuto(p.DefaultSize), trimNonAuto(strings.ToLower(p.DefaultAspectRatio)), strings.TrimSpace(p.DefaultResolution)
	p.DefaultQuality = allowedString(strings.ToLower(strings.TrimSpace(p.DefaultQuality)), "standard", "hd", "low", "medium", "high")
	f := strings.ToLower(strings.TrimSpace(p.DefaultOutputFormat))
	if f == "jpg" {
		f = "jpeg"
	}
	p.DefaultOutputFormat = allowedString(f, "jpeg", "png", "webp")
	if p.ComfyUI != nil {
		p.ComfyUI = new(normalizeComfyUIProfile(p.ComfyUI))
	}
}

func sanitizeImageAPIProfiles(profiles []ImageAPIProfileSettings) []ImageAPIProfileSettings {
	return imageAPICatalog.sanitizeProfiles(profiles, func(p *ImageAPIProfileSettings) {
		trimStrings(&p.Name, &p.EndpointID, &p.BaseURL, &p.Model, &p.PromptGuide, &p.DefaultNegativePrompt)
		if p.Provider != "" {
			p.Provider = firstNonEmpty(normalizeImageAPIProvider(p.Provider), strings.ToLower(strings.TrimSpace(p.Provider)))
		}
		p.Protocol, p.Headers = strings.ToLower(strings.TrimSpace(p.Protocol)), sanitizeTrimmedStringMap(p.Headers, false)
		normalizeImageOutputFields(p)
	}, hasImageAPIProfileDraftFields, func(p ImageAPIProfileSettings) bool { return p.Provider != ImageProviderComfyUI })
}

func migrateImageAPIEndpointSettings(s Settings) (Settings, bool) {
	var migrated bool
	s.ImageAPIEndpoints, s.ImageAPIProfiles, _, migrated = imageAPICatalog.migrateEmbedded(s.ImageAPIEndpoints, s.ImageAPIProfiles, defaultImageAPIEndpoint(), func(p ImageAPIProfileSettings) (ImageAPIProfileSettings, bool) {
		return p, strings.TrimSpace(p.EndpointID) == "" && p.ComfyUI != nil
	})
	return s, migrated
}
func hasImageAPIProfileDraftFields(p ImageAPIProfileSettings) bool {
	return scanRoute[ImageAPIEndpointSettings](&p, false) || p.ComfyUI != nil || p.DefaultSeed != nil || p.DefaultPromptExtend != nil ||
		p.DefaultThinkingMode != nil || p.DefaultWatermark != nil || p.DefaultEnableSequential != nil || firstNonEmpty(
		p.Name, p.Model, p.PromptGuide, p.DefaultSize, p.DefaultAspectRatio, p.DefaultResolution, p.DefaultQuality, p.DefaultOutputFormat, p.DefaultNegativePrompt,
	) != ""
}

func mergeImageAPIProfile(out, child ImageAPIProfileSettings) ImageAPIProfileSettings {
	prevProtocol, prevScope := firstNonEmpty(strings.ToLower(strings.TrimSpace(out.Protocol)), imageProviderDefaultTable[normalizeImageAPIProvider(out.Provider)].Protocol), imageAPICredentialScope(out)
	overrideTrim(&out.ID, firstNonEmpty(child.ID, child.Model))
	out.Name = strings.TrimSpace(child.Name)
	resetOutput := func() {
		out.Model, out.PromptGuide, out.ComfyUI = "", "", nil
		out.DefaultSize, out.DefaultAspectRatio, out.DefaultResolution, out.DefaultQuality, out.DefaultOutputFormat = "", "", "", "", ""
		out.DefaultNegativePrompt = ""
		out.DefaultSeed, out.DefaultPromptExtend, out.DefaultThinkingMode, out.DefaultWatermark, out.DefaultEnableSequential = nil, nil, nil, nil, nil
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
		protocol := strings.ToLower(strings.TrimSpace(child.Protocol))
		if prevProtocol != "" && protocol != prevProtocol {
			resetOutput()
		}
		out.Protocol = protocol
	}
	overrideTrimFields(&out, child, "EndpointID", "BaseURL")
	if prevScope != imageAPICredentialScope(out) {
		out.APIKey, out.Headers = "", nil
	}
	out.APIKey = cmp.Or(child.APIKey, out.APIKey)
	if child.Headers != nil {
		out.Headers = maps.Clone(child.Headers)
	}
	overrideTrimFields(&out, child, "Model", "PromptGuide", "DefaultSize", "DefaultAspectRatio", "DefaultResolution", "DefaultQuality", "DefaultOutputFormat", "DefaultNegativePrompt")
	out.DefaultSeed = cmp.Or(child.DefaultSeed, out.DefaultSeed)
	out.DefaultPromptExtend = cmp.Or(child.DefaultPromptExtend, out.DefaultPromptExtend)
	out.DefaultThinkingMode = cmp.Or(child.DefaultThinkingMode, out.DefaultThinkingMode)
	out.DefaultWatermark = cmp.Or(child.DefaultWatermark, out.DefaultWatermark)
	out.DefaultEnableSequential = cmp.Or(child.DefaultEnableSequential, out.DefaultEnableSequential)
	out.ComfyUI = cmp.Or(child.ComfyUI, out.ComfyUI)
	normalizeImageOutputFields(&out)
	return out
}

func imageAPICredentialScope(p ImageAPIProfileSettings) string {
	return originCredentialScope(firstNonEmpty(p.BaseURL, imageProviderDefaultTable[normalizeImageAPIProvider(p.Provider)].BaseURL), "")
}
func normalizeImageAPIProvider(provider string) string {
	return allowedString(cmp.Or(strings.ToLower(strings.TrimSpace(provider)), ImageProviderOpenAI),
		ImageProviderOpenAI, ImageProviderXAI, ImageProviderComfyUI, ImageProviderVolcengine, ImageProviderGoogle, ImageProviderCustom, ImageProviderBailian)
}

func normalizeImageAPIProtocol(protocol string) string {
	return strings.ToLower(strings.TrimSpace(protocol))
}

func isSupportedImageAPIProtocol(protocol string) bool {
	switch normalizeImageAPIProtocol(protocol) {
	case ImageProtocolOpenAI, ImageProtocolXAI, ImageProtocolComfyUI, ImageProtocolArk, ImageProtocolGemini,
		ImageProtocolBailianOpenAI, ImageProtocolBailianMultimodal:
		return true
	default:
		return false
	}
}

func isBailianImageProtocol(protocol string) bool {
	switch normalizeImageAPIProtocol(protocol) {
	case ImageProtocolBailianOpenAI, ImageProtocolBailianMultimodal:
		return true
	default:
		return false
	}
}

// imageDefaultModelForProtocol selects protocol-specific default models that
// differ from the provider's primary template.
func imageDefaultModelForProtocol(provider, protocol, fallback string) string {
	if normalizeImageAPIProvider(provider) == ImageProviderBailian &&
		normalizeImageAPIProtocol(protocol) == ImageProtocolBailianMultimodal {
		return "wan2.7-image-pro"
	}
	return fallback
}
func trimNonAuto(v string) string {
	if v = strings.TrimSpace(v); strings.EqualFold(v, "auto") {
		return ""
	}
	return v
}

func normalizeComfyUIProfile(s *ComfyUIProfileSettings) ComfyUIProfileSettings {
	if s == nil {
		return ComfyUIProfileSettings{WorkflowMode: ComfyUIWorkflowRemote}
	}
	switch firstNonEmpty(strings.ToLower(strings.TrimSpace(s.WorkflowMode)), ComfyUIWorkflowRemote) {
	case ComfyUIWorkflowAPI:
		return ComfyUIProfileSettings{WorkflowMode: ComfyUIWorkflowAPI, Workflow: strings.TrimSpace(s.Workflow), WorkflowName: strings.TrimSpace(s.WorkflowName)}
	case ComfyUIWorkflowRemote:
	default:
		return ComfyUIProfileSettings{WorkflowMode: ComfyUIWorkflowRemote}
	}
	out := *s
	out.WorkflowMode, out.Bindings = ComfyUIWorkflowRemote, nil
	trimStrings(&out.Workflow, &out.WorkflowName, &out.WorkflowID, &out.WorkflowPath, &out.WorkflowJobID)
	if s.Bindings != nil {
		b := *s.Bindings
		for _, p := range [4]**ComfyUIInputBinding{&b.Prompt, &b.Count, &b.Width, &b.Height} {
			if *p != nil {
				if n := (ComfyUIInputBinding{strings.TrimSpace((*p).NodeID), strings.TrimSpace((*p).InputName)}); n.NodeID != "" && n.InputName != "" {
					*p = &n
				} else {
					*p = nil
				}
			}
		}
		if b != (ComfyUIBindings{}) {
			out.Bindings = &b
		}
	}
	return out
}

func originCredentialScope(baseURL, provider string) string {
	if baseURL = strings.TrimSpace(baseURL); baseURL != "" {
		if u, err := url.Parse(baseURL); err == nil && u.Scheme != "" && u.Host != "" {
			return "origin:" + strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
		}
		return "endpoint:" + strings.ToLower(strings.TrimRight(baseURL, "/"))
	}
	return "provider:" + strings.ToLower(strings.TrimSpace(provider))
}

func setStrField(ptr any, name, val string) {
	reflect.ValueOf(ptr).Elem().FieldByName(name).SetString(val)
}
func copyStruct[Dst, Src any](src Src) (d Dst) {
	copyMatchingFields(reflect.ValueOf(&d).Elem(), reflect.ValueOf(&src).Elem(), nil)
	return d
}
func strField(v any, name string) string { return reflect.ValueOf(v).FieldByName(name).String() }
func copyMatchingFields(dst, src reflect.Value, skip map[string]bool) {
	for i := range dst.NumField() {
		name := dst.Type().Field(i).Name
		if sf := src.FieldByName(name); skip[name] || !sf.IsValid() || sf.Type() != dst.Field(i).Type() {
			continue
		} else if m, ok := sf.Interface().(map[string]string); ok {
			dst.Field(i).Set(reflect.ValueOf(maps.Clone(m)))
		} else if m, ok := sf.Interface().(map[string]any); ok {
			dst.Field(i).Set(reflect.ValueOf(mergeAnyMap(nil, m)))
		} else if sf.Kind() == reflect.Pointer && !sf.IsNil() && sf.Type().Elem().Kind() == reflect.Struct {
			cp := reflect.New(sf.Type().Elem())
			cp.Elem().Set(sf.Elem())
			dst.Field(i).Set(cp)
		} else {
			dst.Field(i).Set(sf)
		}
	}
}
func mergeAnyMap(parent, child map[string]any) map[string]any {
	if parent == nil && child == nil {
		return nil
	}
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
