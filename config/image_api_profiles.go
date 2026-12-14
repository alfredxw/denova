package config

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
)

const (
	DefaultImageAPIProfileID = "default"

	ImageProviderOpenAI     = "openai"
	ImageProviderXAI        = "xai"
	ImageProviderComfyUI    = "comfyui"
	ImageProviderVolcengine = "volcengine"
	ImageProviderGoogle     = "google"
	ImageProviderCustom     = "custom"

	ImageProtocolOpenAI  = "openai-images"
	ImageProtocolXAI     = "xai-images"
	ImageProtocolComfyUI = "comfyui-workflow"
	ImageProtocolArk     = "ark-images"
	ImageProtocolGemini  = "gemini-images"

	DefaultImageAPIProvider  = ImageProviderOpenAI
	DefaultImageAPIProtocol  = ImageProtocolOpenAI
	DefaultImageAPIBaseURL   = "https://api.openai.com/v1"
	DefaultImageAPIModel     = "gpt-image-2"
	MaxImagePromptGuideBytes = 64 * 1024

	ComfyUIWorkflowAPI    = "api"
	ComfyUIWorkflowRemote = "remote"
)

var (
	ErrImageAPIProfileNotFound = errors.New("image model profile not found")
	ErrImageAPIKeyMissing      = errors.New("image model API key is missing")
	ErrImageAPIModelMissing    = errors.New("image model is missing")
	ErrComfyUIWorkflowMissing  = errors.New("ComfyUI API-format workflow is missing")
	ErrImageProviderInvalid    = errors.New("image provider is invalid")
	ErrImageProtocolInvalid    = errors.New("image protocol is invalid")
)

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
	ID         string `toml:"id,omitempty" json:"id,omitempty"`
	Name       string `toml:"name,omitempty" json:"name,omitempty"`
	EndpointID string `toml:"endpoint_id,omitempty" json:"endpoint_id,omitempty"`
	Model      string `toml:"model,omitempty" json:"model,omitempty"`
	// Decode-only embedded route fields migrated to ImageAPIEndpointSettings.
	Provider            string                  `toml:"provider,omitempty" json:"provider,omitempty"`
	Protocol            string                  `toml:"protocol,omitempty" json:"protocol,omitempty"`
	APIKey              string                  `toml:"api_key,omitempty" json:"api_key,omitempty"`
	BaseURL             string                  `toml:"base_url,omitempty" json:"base_url,omitempty"`
	PromptGuide         string                  `toml:"prompt_guide,omitempty" json:"prompt_guide,omitempty"`
	LegacyOpenAIAPIKey  *string                 `toml:"openai_api_key,omitempty" json:"openai_api_key,omitempty"`
	LegacyOpenAIBaseURL *string                 `toml:"openai_base_url,omitempty" json:"openai_base_url,omitempty"`
	LegacyOpenAIModel   *string                 `toml:"openai_model,omitempty" json:"openai_model,omitempty"`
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

var imageProviderDefaultTable = map[string]imageProviderDefaults{
	ImageProviderOpenAI:     {Protocol: ImageProtocolOpenAI, BaseURL: DefaultImageAPIBaseURL, Model: DefaultImageAPIModel, Quality: "auto", OutputFormat: "png", RequiresAPIKey: true},
	ImageProviderXAI:        {Protocol: ImageProtocolXAI, BaseURL: "https://api.x.ai/v1", Model: "grok-imagine-image-2.0", Resolution: "1k", Quality: "medium", RequiresAPIKey: true},
	ImageProviderComfyUI:    {Protocol: ImageProtocolComfyUI, BaseURL: "http://127.0.0.1:8188", Size: "1024x1024"},
	ImageProviderVolcengine: {Protocol: ImageProtocolArk, BaseURL: "https://ark.cn-beijing.volces.com/api/v3", Model: "doubao-seedream-5-0-260128", Resolution: "2K", OutputFormat: "png", RequiresAPIKey: true},
	ImageProviderGoogle:     {Protocol: ImageProtocolGemini, BaseURL: "https://generativelanguage.googleapis.com/v1", Model: "gemini-3.1-flash-image", Resolution: "1K", RequiresAPIKey: true},
	ImageProviderCustom:     {Protocol: ImageProtocolOpenAI},
}

type imageProfileResolutionPurpose int

const (
	imageProfileForGeneration imageProfileResolutionPurpose = iota
	imageProfileForConnection
)

var imageAPICatalog = EndpointProfileCatalog[ImageAPIEndpointSettings, ImageAPIProfileSettings]{
	DefaultID: DefaultImageAPIProfileID, DefaultEndpointBase: "image-endpoint",
	MergeProfile: mergeImageAPIProfile, KeepDraft: hasImageAPIProfileDraftFields,
	NormalizeEndpoint: func(e ImageAPIEndpointSettings) ImageAPIEndpointSettings {
		e.Provider, e.Protocol = normalizeImageAPIProvider(e.Provider), normalizeImageAPIProtocol(e.Protocol)
		return e
	},
	SanitizeEndpoint: func(e ImageAPIEndpointSettings, id string) ImageAPIEndpointSettings {
		e.ID, e.Name, e.BaseURL = id, strings.TrimSpace(e.Name), strings.TrimSpace(e.BaseURL)
		e.Provider, e.Protocol, e.Headers = normalizeImageAPIProvider(e.Provider), normalizeImageAPIProtocol(e.Protocol), sanitizeTrimmedStringMap(e.Headers, false)
		return e
	},
}

func DefaultImageAPIEndpoint() ImageAPIEndpointSettings {
	return ImageAPIEndpointSettings{
		ID: DefaultImageAPIProfileID, Name: "Default image endpoint",
		Provider: DefaultImageAPIProvider, Protocol: DefaultImageAPIProtocol, BaseURL: DefaultImageAPIBaseURL,
	}
}

func DefaultImageAPIProfile() ImageAPIProfileSettings {
	return ImageAPIProfileSettings{
		ID: DefaultImageAPIProfileID, Name: "Default image model", EndpointID: DefaultImageAPIProfileID,
		Model: DefaultImageAPIModel, DefaultQuality: "auto", DefaultOutputFormat: "png",
	}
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
	imageAPICatalog.ApplyEnvOverride(
		&cfg.ImageAPIEndpoints, &cfg.ImageAPIProfiles,
		epOverride, true, DefaultImageAPIEndpoint(),
		ImageAPIProfileSettings{ID: DefaultImageAPIProfileID, Model: model}, model != "", DefaultImageAPIProfile(),
	)
}

func ResolveImageAPIProfile(cfg *Config, requestedID string) (ResolvedImageAPIProfile, error) {
	if cfg == nil {
		return ResolvedImageAPIProfile{}, ErrImageAPIProfileNotFound
	}
	defaultProfile := imageAPICatalog.WithEndpoint(cfg.ImageAPIEndpoints, DefaultImageAPIEndpoint, DefaultImageAPIProfile())
	profiles := imageAPICatalog.BuildProfileMap(cfg.ImageAPIEndpoints, cfg.ImageAPIProfiles, DefaultImageAPIEndpoint, defaultProfile)
	profileID := firstNonEmpty(requestedID, cfg.DefaultImageAPIProfileID, DefaultImageAPIProfileID)
	profile, ok := profiles[profileID]
	if !ok {
		return ResolvedImageAPIProfile{}, fmt.Errorf("%w: %s", ErrImageAPIProfileNotFound, profileID)
	}
	return resolveImageAPIProfileForPurpose(profileID, profile, imageProfileForGeneration)
}

func ResolveImageAPIProfileDraft(cfg *Config, draft ImageAPIProfileSettings) (ResolvedImageAPIProfile, error) {
	return resolveImageAPIProfileDraft(cfg, draft, imageProfileForGeneration)
}
func ResolveImageAPIProfileEndpointDraft(cfg *Config, ep ImageAPIEndpointSettings, draft ImageAPIProfileSettings) (ResolvedImageAPIProfile, error) {
	return resolveImageAPIEndpointDraft(cfg, ep, draft, imageProfileForGeneration)
}
func ResolveImageAPIProfileConnectionDraft(cfg *Config, draft ImageAPIProfileSettings) (ResolvedImageAPIProfile, error) {
	return resolveImageAPIProfileDraft(cfg, draft, imageProfileForConnection)
}
func ResolveImageAPIConnectionEndpointDraft(cfg *Config, ep ImageAPIEndpointSettings, draft ImageAPIProfileSettings) (ResolvedImageAPIProfile, error) {
	return resolveImageAPIEndpointDraft(cfg, ep, draft, imageProfileForConnection)
}

func resolveImageAPIEndpointDraft(cfg *Config, ep ImageAPIEndpointSettings, draft ImageAPIProfileSettings, purpose imageProfileResolutionPurpose) (ResolvedImageAPIProfile, error) {
	if cfg == nil {
		return ResolvedImageAPIProfile{}, fmt.Errorf("config is nil")
	}
	tmp := *cfg
	tmp.ImageAPIEndpoints = imageAPICatalog.PrepareEndpointDraft(cfg.ImageAPIEndpoints, ep, &draft, "__image_endpoint_draft__")
	return resolveImageAPIProfileDraft(&tmp, draft, purpose)
}

func resolveImageAPIProfileDraft(cfg *Config, draft ImageAPIProfileSettings, purpose imageProfileResolutionPurpose) (ResolvedImageAPIProfile, error) {
	if cfg == nil {
		return ResolvedImageAPIProfile{}, fmt.Errorf("config is nil")
	}
	originalID := imageAPICatalog.ProfileID(draft)
	if originalID == "" {
		return ResolvedImageAPIProfile{}, fmt.Errorf("image model profile requires an id or model")
	}
	base, ok := findByID(cfg.ImageAPIProfiles, originalID, imageAPICatalog.ProfileID)
	if !ok && originalID == DefaultImageAPIProfileID {
		base = DefaultImageAPIProfile()
	}
	base = imageAPICatalog.WithEndpoint(cfg.ImageAPIEndpoints, DefaultImageAPIEndpoint, base)
	draft = imageAPICatalog.WithEndpoint(cfg.ImageAPIEndpoints, DefaultImageAPIEndpoint, draft)
	merged := mergeImageAPIProfile(base, draft)
	if draft.APIKey == "" {
		merged.APIKey = ""
		if strings.TrimSpace(base.APIKey) != "" && imageAPICredentialScope(base) == imageAPICredentialScope(merged) {
			merged.APIKey = base.APIKey
		}
	}
	return resolveImageAPIProfileForPurpose(originalID, merged, purpose)
}

func resolveImageAPIProfileForPurpose(profileID string, p ImageAPIProfileSettings, purpose imageProfileResolutionPurpose) (ResolvedImageAPIProfile, error) {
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
	if purpose == imageProfileForGeneration {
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
	return imageAPICatalog.SanitizeProfiles(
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
	settings.ImageAPIEndpoints, settings.ImageAPIProfiles, _ = imageAPICatalog.MigrateEmbedded(settings.ImageAPIEndpoints, settings.ImageAPIProfiles, DefaultImageAPIEndpoint(), nil)
	return settings, migrated
}

func hasEmbeddedImageAPIEndpointSettings(s Settings) bool {
	return slices.ContainsFunc(s.ImageAPIProfiles, func(p ImageAPIProfileSettings) bool {
		return profileHasRouting[ImageAPIEndpointSettings](p) ||
			(strings.TrimSpace(p.EndpointID) == "" && (firstNonEmpty(p.ID, p.Model) != "" || p.ComfyUI != nil))
	})
}

func hasImageAPIProfileDraftFields(p ImageAPIProfileSettings) bool {
	return profileHasRouting[ImageAPIEndpointSettings](p) || p.ComfyUI != nil || firstNonEmpty(
		p.Name, p.Model, p.PromptGuide, p.DefaultSize, p.DefaultAspectRatio,
		p.DefaultResolution, p.DefaultQuality, p.DefaultOutputFormat,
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
		if protocol := normalizeImageAPIProtocol(child.Protocol); prevProtocol != "" && protocol != prevProtocol {
			resetOutput()
		}
		out.Protocol = normalizeImageAPIProtocol(child.Protocol)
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
			if in == nil {
				return nil
			}
			if n := (&ComfyUIInputBinding{strings.TrimSpace(in.NodeID), strings.TrimSpace(in.InputName)}); n.NodeID != "" && n.InputName != "" {
				return n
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
