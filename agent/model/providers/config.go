// Package providers defines Denova's provider-neutral model catalog and the
// registry seam used to select a wire protocol adapter.
package providers

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	agentmodel "github.com/alfredxw/denova/agent/model"
	agentschema "github.com/alfredxw/denova/agent/schema"
	"golang.org/x/net/http/httpguts"
)

type (
	ProviderID         string
	ProtocolID         string
	SessionKeyLocation string
	OutputFormatType   string
	ThinkingLevel      string
)

const (
	ProviderOpenAI           ProviderID = "openai"
	ProviderDeepSeek         ProviderID = "deepseek"
	ProviderAnthropic        ProviderID = "anthropic"
	ProviderGoogle           ProviderID = "google"
	ProviderVolcengine       ProviderID = "volcengine"
	ProviderMiniMax          ProviderID = "minimax"
	ProviderMiniMaxCN        ProviderID = "minimax-cn"
	ProviderOpenAICompatible ProviderID = "openai-compatible"

	ProtocolOpenAIChatCompletions ProtocolID = "openai-chat-completions"
	ProtocolOpenAIResponses       ProtocolID = "openai-responses"
	ProtocolAnthropicMessages     ProtocolID = "anthropic-messages"
	ProtocolGoogleGenerativeAI    ProtocolID = "google-generative-ai"

	SessionKeyLocationNone   SessionKeyLocation = "none"
	SessionKeyLocationHeader SessionKeyLocation = "header"
	SessionKeyLocationBody   SessionKeyLocation = "body"

	OutputFormatText       OutputFormatType = "text"
	OutputFormatJSONObject OutputFormatType = "json_object"
	OutputFormatJSONSchema OutputFormatType = "json_schema"

	ThinkingLevelDefault ThinkingLevel = "default"
	ThinkingLevelOff     ThinkingLevel = "off"
	ThinkingLevelLow     ThinkingLevel = "low"
	ThinkingLevelMedium  ThinkingLevel = "medium"
	ThinkingLevelHigh    ThinkingLevel = "high"
	ThinkingLevelXHigh   ThinkingLevel = "xhigh"
	ThinkingLevelMax     ThinkingLevel = "max"
)

var thinkingLevels = [...]ThinkingLevel{
	ThinkingLevelDefault, ThinkingLevelOff, ThinkingLevelLow, ThinkingLevelMedium,
	ThinkingLevelHigh, ThinkingLevelXHigh, ThinkingLevelMax,
}

func ThinkingLevels() []ThinkingLevel { return append([]ThinkingLevel(nil), thinkingLevels[:]...) }

func NormalizeThinkingLevel(value string) ThinkingLevel {
	s := strings.NewReplacer("_", "-", " ", "-").Replace(strings.ToLower(strings.TrimSpace(value)))
	for strings.Contains(s, "--") {
		s = strings.ReplaceAll(s, "--", "-")
	}
	switch s {
	case "", "auto", "model-default", "provider-default":
		return ThinkingLevelDefault
	case "none", "disabled":
		return ThinkingLevelOff
	case "minimal", "light":
		return ThinkingLevelLow
	case "extra-high", "extra-high-effort":
		return ThinkingLevelXHigh
	case "maximum":
		return ThinkingLevelMax
	default:
		return ThinkingLevel(s)
	}
}

func ParseThinkingLevel(value string) (ThinkingLevel, error) {
	if level := NormalizeThinkingLevel(value); slices.Contains(thinkingLevels[:], level) {
		return level, nil
	}
	return "", fmt.Errorf("unsupported thinking level %q", value)
}

type SessionKeyMapping struct {
	Location SessionKeyLocation `toml:"location" json:"location"`
	Name     string             `toml:"name,omitempty" json:"name,omitempty"`
}

type OutputFormat struct {
	Type        OutputFormatType `json:"type"`
	Name        string           `json:"name,omitempty"`
	Description string           `json:"description,omitempty"`
	Schema      any              `json:"schema,omitempty"`
	Strict      bool             `json:"strict,omitempty"`
}

// ModelConfig is the configuration accepted at the provider registry seam.
type ModelConfig struct {
	Provider          ProviderID
	Protocol          ProtocolID
	Model             string
	BaseURL           string
	APIKey            string
	Headers           map[string]string
	ProtocolOptions   json.RawMessage
	SessionKeyMapping *SessionKeyMapping
	HTTPClient        *http.Client
	Temperature       *float32
	MaxOutputTokens   *int
	ThinkingLevel     ThinkingLevel
	OutputFormat      *OutputFormat
}

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func (config ModelConfig) Clone() (ModelConfig, error) {
	clone := config
	clone.Headers = maps.Clone(config.Headers)
	clone.ProtocolOptions = append(json.RawMessage(nil), config.ProtocolOptions...)
	clone.Temperature = clonePtr(config.Temperature)
	clone.MaxOutputTokens = clonePtr(config.MaxOutputTokens)
	clone.Model = strings.TrimSpace(clone.Model)
	clone.BaseURL = strings.TrimSpace(clone.BaseURL)
	var err error
	if clone.SessionKeyMapping, err = normalizeSessionKeyMapping(config.SessionKeyMapping); err != nil {
		return ModelConfig{}, err
	}
	if config.OutputFormat != nil {
		of := *config.OutputFormat
		of.Schema = nil
		if config.OutputFormat.Schema != nil {
			data, err := json.Marshal(config.OutputFormat.Schema)
			if err != nil {
				return ModelConfig{}, fmt.Errorf("marshal output JSON Schema: %w", err)
			}
			if err := json.Unmarshal(data, &of.Schema); err != nil {
				return ModelConfig{}, fmt.Errorf("clone output JSON Schema: %w", err)
			}
		}
		clone.OutputFormat = &of
	}
	if len(clone.ProtocolOptions) != 0 {
		if !json.Valid(clone.ProtocolOptions) {
			return ModelConfig{}, fmt.Errorf("protocol options must be valid JSON")
		}
		var value any
		if err := json.Unmarshal(clone.ProtocolOptions, &value); err != nil {
			return ModelConfig{}, fmt.Errorf("decode protocol options: %w", err)
		}
		if _, ok := value.(map[string]any); !ok {
			return ModelConfig{}, fmt.Errorf("protocol options must be a JSON object")
		}
	}
	if clone.ThinkingLevel, err = ParseThinkingLevel(string(clone.ThinkingLevel)); err != nil {
		return ModelConfig{}, err
	}
	return clone, nil
}

func normalizeSessionKeyMapping(mapping *SessionKeyMapping) (*SessionKeyMapping, error) {
	if mapping == nil {
		return nil, nil
	}
	clone := SessionKeyMapping{
		Location: SessionKeyLocation(strings.ToLower(strings.TrimSpace(string(mapping.Location)))),
		Name:     strings.TrimSpace(mapping.Name),
	}
	switch clone.Location {
	case SessionKeyLocationNone:
		clone.Name = ""
	case SessionKeyLocationHeader:
		if clone.Name == "" {
			return nil, fmt.Errorf("session key header name is required")
		}
		if len(clone.Name) > 128 || !httpguts.ValidHeaderFieldName(clone.Name) {
			return nil, fmt.Errorf("invalid session key header name %q", clone.Name)
		}
		clone.Name = http.CanonicalHeaderKey(clone.Name)
	case SessionKeyLocationBody:
		if clone.Name == "" || len(clone.Name) > 128 || strings.IndexFunc(clone.Name, func(c rune) bool {
			return !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-')
		}) >= 0 {
			return nil, fmt.Errorf("invalid session key body field name %q", clone.Name)
		}
	default:
		return nil, fmt.Errorf("unsupported session key mapping location %q", clone.Location)
	}
	return &clone, nil
}

// ModelIdentity returns the stable, credential-free identity used by durable Sessions.
func ModelIdentity(config ModelConfig) (agentschema.CapabilityIdentity, error) {
	clone, err := config.Clone()
	if err != nil {
		return agentschema.CapabilityIdentity{}, err
	}
	baseURL := ""
	if clone.BaseURL != "" {
		parsed, err := url.Parse(clone.BaseURL)
		if err != nil {
			return agentschema.CapabilityIdentity{}, fmt.Errorf("parse model base URL for identity: %w", err)
		}
		parsed.User, parsed.RawQuery, parsed.ForceQuery, parsed.Fragment = nil, "", false, ""
		baseURL = parsed.String()
	}
	encoded, err := json.Marshal(struct {
		Provider          ProviderID
		Protocol          ProtocolID
		Model             string
		BaseURL           string
		Headers           map[string]string
		ProtocolOptions   json.RawMessage
		SessionKeyMapping *SessionKeyMapping
		Temperature       *float32
		MaxOutputTokens   *int
		ThinkingLevel     ThinkingLevel
		OutputFormat      *OutputFormat
	}{
		clone.Provider, clone.Protocol, clone.Model, baseURL, identityHeaders(clone.Headers),
		clone.ProtocolOptions, clone.SessionKeyMapping, clone.Temperature, clone.MaxOutputTokens,
		clone.ThinkingLevel, clone.OutputFormat,
	})
	if err != nil {
		return agentschema.CapabilityIdentity{}, fmt.Errorf("marshal model capability identity: %w", err)
	}
	digest := sha256.Sum256(encoded)
	return agentschema.CapabilityIdentity{Kind: "model.provider", Version: 1, ConfigHash: hex.EncodeToString(digest[:])}, nil
}

func identityHeaders(headers map[string]string) map[string]string {
	if len(headers) == 0 {
		return nil
	}
	result := make(map[string]string, len(headers))
	for name, value := range headers {
		canonical := http.CanonicalHeaderKey(strings.TrimSpace(name))
		if canonical == "" {
			continue
		}
		switch strings.ToLower(canonical) {
		case "authorization", "proxy-authorization", "cookie", "set-cookie", "api-key", "x-api-key", "x-auth-token", "x-access-token":
			result[canonical] = "<credential>"
		default:
			result[canonical] = value
		}
	}
	return result
}

// ModelLimits contains documented limits for model identities whose provider
// defaults are too small or ambiguous for Denova's tool-heavy workloads.
// Unknown and custom models intentionally stay unconfigured here so their
// endpoint or explicit profile configuration remains authoritative.
type ModelLimits struct {
	ContextWindowTokens int `json:"context_window_tokens,omitempty"`
	MaxOutputTokens     int `json:"max_output_tokens,omitempty"`
}

// ModelLimitPreset is one model-ID prefix with its documented limits. The UI
// uses the ordered list to auto-fill model profile fields.
type ModelLimitPreset struct {
	ID                  string `json:"id"`
	DisplayName         string `json:"display_name"`
	ContextWindowTokens int    `json:"context_window_tokens"`
	MaxOutputTokens     int    `json:"max_output_tokens"`
}

// modelLimitCatalog is the curated catalog of common model families' latest
// official context window and maximum output limits. These values were
// manually checked against vendor documentation as of December 2026. Current
// generation models come first; earlier names are compatibility fallbacks.
// More specific prefixes must precede family prefixes, and unknown models
// remain unconfigured. Matching intentionally uses model IDs so compatible
// endpoints serving the same model reuse these limits.
var modelLimitCatalog = []ModelLimitPreset{
	{ID: "deepseek-v4", DisplayName: "DeepSeek V4", ContextWindowTokens: 1_048_576, MaxOutputTokens: 393_216},
	{ID: "deepseek-flash", DisplayName: "DeepSeek Flash", ContextWindowTokens: 1_048_576, MaxOutputTokens: 393_216},
	{ID: "deepseek-chat", DisplayName: "DeepSeek Chat", ContextWindowTokens: 1_048_576, MaxOutputTokens: 393_216},
	{ID: "deepseek-reasoner", DisplayName: "DeepSeek Reasoner", ContextWindowTokens: 1_048_576, MaxOutputTokens: 393_216},

	{ID: "gpt-6", DisplayName: "GPT-6", ContextWindowTokens: 1_050_000, MaxOutputTokens: 128_000},
	{ID: "gpt-5.6", DisplayName: "GPT-5.6", ContextWindowTokens: 1_050_000, MaxOutputTokens: 128_000},
	{ID: "gpt-5.5", DisplayName: "GPT-5.5", ContextWindowTokens: 1_050_000, MaxOutputTokens: 128_000},
	{ID: "gpt-5.4-mini", DisplayName: "GPT-5.4 Mini", ContextWindowTokens: 400_000, MaxOutputTokens: 128_000},
	{ID: "gpt-5.4-nano", DisplayName: "GPT-5.4 Nano", ContextWindowTokens: 400_000, MaxOutputTokens: 128_000},
	{ID: "gpt-5.4", DisplayName: "GPT-5.4", ContextWindowTokens: 1_050_000, MaxOutputTokens: 128_000},
	{ID: "gpt-5.3-codex", DisplayName: "GPT-5.3 Codex", ContextWindowTokens: 400_000, MaxOutputTokens: 128_000},
	{ID: "gpt-5.2", DisplayName: "GPT-5.2", ContextWindowTokens: 400_000, MaxOutputTokens: 128_000},
	{ID: "gpt-5.1", DisplayName: "GPT-5.1", ContextWindowTokens: 400_000, MaxOutputTokens: 128_000},
	{ID: "gpt-5-pro", DisplayName: "GPT-5 Pro", ContextWindowTokens: 400_000, MaxOutputTokens: 272_000},
	{ID: "gpt-5", DisplayName: "GPT-5", ContextWindowTokens: 400_000, MaxOutputTokens: 128_000},
	{ID: "gpt-4.1", DisplayName: "GPT-4.1", ContextWindowTokens: 1_047_576, MaxOutputTokens: 32_768},
	{ID: "gpt-4o", DisplayName: "GPT-4o", ContextWindowTokens: 128_000, MaxOutputTokens: 16_384},

	{ID: "claude-fable-5", DisplayName: "Claude Fable 5", ContextWindowTokens: 1_000_000, MaxOutputTokens: 128_000},
	{ID: "claude-opus-5", DisplayName: "Claude Opus 5", ContextWindowTokens: 1_000_000, MaxOutputTokens: 128_000},
	{ID: "claude-sonnet-5", DisplayName: "Claude Sonnet 5", ContextWindowTokens: 1_000_000, MaxOutputTokens: 128_000},
	{ID: "claude-haiku-5", DisplayName: "Claude Haiku 5", ContextWindowTokens: 1_000_000, MaxOutputTokens: 128_000},
	{ID: "claude-mythos-5", DisplayName: "Claude Mythos 5", ContextWindowTokens: 1_000_000, MaxOutputTokens: 128_000},
	{ID: "claude-opus-4-8", DisplayName: "Claude Opus 4.8", ContextWindowTokens: 1_000_000, MaxOutputTokens: 128_000},
	{ID: "claude-opus-4-7", DisplayName: "Claude Opus 4.7", ContextWindowTokens: 1_000_000, MaxOutputTokens: 128_000},
	{ID: "claude-opus-4-6", DisplayName: "Claude Opus 4.6", ContextWindowTokens: 1_000_000, MaxOutputTokens: 128_000},
	{ID: "claude-sonnet-4-6", DisplayName: "Claude Sonnet 4.6", ContextWindowTokens: 1_000_000, MaxOutputTokens: 128_000},
	{ID: "claude-haiku-4-5", DisplayName: "Claude Haiku 4.5", ContextWindowTokens: 200_000, MaxOutputTokens: 64_000},
	{ID: "claude-sonnet-4-5", DisplayName: "Claude Sonnet 4.5", ContextWindowTokens: 200_000, MaxOutputTokens: 64_000},
	{ID: "claude-opus-4-5", DisplayName: "Claude Opus 4.5", ContextWindowTokens: 200_000, MaxOutputTokens: 64_000},

	{ID: "gemini-4", DisplayName: "Gemini 4", ContextWindowTokens: 1_048_576, MaxOutputTokens: 1_048_576},
	{ID: "gemini-3.8-flash", DisplayName: "Gemini 3.8 Flash", ContextWindowTokens: 1_048_576, MaxOutputTokens: 65_536},
	{ID: "gemini-3.6-flash", DisplayName: "Gemini 3.6 Flash", ContextWindowTokens: 1_000_000, MaxOutputTokens: 65_536},
	{ID: "gemini-3.1-pro", DisplayName: "Gemini 3.1 Pro", ContextWindowTokens: 1_048_576, MaxOutputTokens: 65_536},
	{ID: "gemini-3", DisplayName: "Gemini 3", ContextWindowTokens: 1_048_576, MaxOutputTokens: 65_536},
	{ID: "gemini-2.5", DisplayName: "Gemini 2.5", ContextWindowTokens: 1_048_576, MaxOutputTokens: 65_536},

	{ID: "qwen4-max", DisplayName: "Qwen4 Max", ContextWindowTokens: 1_000_000, MaxOutputTokens: 262_144},
	{ID: "qwen4-35b-a3b", DisplayName: "Qwen4 35B A3B", ContextWindowTokens: 1_000_000, MaxOutputTokens: 262_144},
	{ID: "qwen3.8-max", DisplayName: "Qwen3.8 Max", ContextWindowTokens: 1_000_000, MaxOutputTokens: 131_072},
	{ID: "qwen3.7-plus", DisplayName: "Qwen3.7 Plus", ContextWindowTokens: 1_000_000, MaxOutputTokens: 131_072},

	{ID: "kimi-k3.1", DisplayName: "Kimi K3.1", ContextWindowTokens: 1_048_576, MaxOutputTokens: 1_048_576},
	{ID: "kimi-k3", DisplayName: "Kimi K3", ContextWindowTokens: 1_048_576, MaxOutputTokens: 1_048_576},
	{ID: "kimi-k2.5", DisplayName: "Kimi K2.5", ContextWindowTokens: 262_144, MaxOutputTokens: 32_768},
	{ID: "kimi-k2", DisplayName: "Kimi K2", ContextWindowTokens: 262_144, MaxOutputTokens: 32_768},

	{ID: "glm-5.4", DisplayName: "GLM-5.4", ContextWindowTokens: 1_000_000, MaxOutputTokens: 131_072},
	{ID: "glm-5.3", DisplayName: "GLM-5.3", ContextWindowTokens: 1_000_000, MaxOutputTokens: 131_072},
	{ID: "glm-5.2", DisplayName: "GLM-5.2", ContextWindowTokens: 1_000_000, MaxOutputTokens: 131_072},
	{ID: "glm-5.1", DisplayName: "GLM-5.1", ContextWindowTokens: 200_000, MaxOutputTokens: 131_072},
	{ID: "glm-5-turbo", DisplayName: "GLM-5 Turbo", ContextWindowTokens: 202_752, MaxOutputTokens: 131_072},
	{ID: "glm-4.6", DisplayName: "GLM-4.6", ContextWindowTokens: 200_000, MaxOutputTokens: 131_072},

	{ID: "minimax-m4", DisplayName: "MiniMax M4", ContextWindowTokens: 1_000_000, MaxOutputTokens: 262_144},
	{ID: "minimax-m2", DisplayName: "MiniMax M2", ContextWindowTokens: 204_800, MaxOutputTokens: 131_072},
}

// KnownModelLimits returns a detached copy of the ordered official limits
// catalog for settings UIs and configuration tools.
func KnownModelLimits() []ModelLimitPreset {
	result := make([]ModelLimitPreset, len(modelLimitCatalog))
	copy(result, modelLimitCatalog)
	return result
}

// LookupModelLimits returns limits for model IDs in the official catalog.
// Matching is case-insensitive, accepts exact IDs or prefixes followed by '-'
// or '.', and prefers the longest matching prefix. Provider identity is not
// consulted so OpenAI-compatible endpoints serving the same models receive
// identical limits.
func LookupModelLimits(_ ProviderID, model string) (ModelLimits, bool) {
	model = strings.ToLower(strings.TrimSpace(model))
	if model == "" {
		return ModelLimits{}, false
	}
	var matched *ModelLimitPreset
	for index := range modelLimitCatalog {
		entry := &modelLimitCatalog[index]
		prefix := strings.ToLower(entry.ID)
		if !matchesModelID(model, prefix) {
			continue
		}
		if matched == nil || len(prefix) > len(matched.ID) {
			matched = entry
		}
	}
	if matched == nil {
		return ModelLimits{}, false
	}
	return ModelLimits{
		ContextWindowTokens: matched.ContextWindowTokens,
		MaxOutputTokens:     matched.MaxOutputTokens,
	}, true
}

func matchesModelID(model, prefix string) bool {
	return model == prefix || strings.HasPrefix(model, prefix+"-") || strings.HasPrefix(model, prefix+".")
}

func hasModelPrefix(model string, prefixes ...string) bool {
	for _, prefix := range prefixes {
		if model == prefix || strings.HasPrefix(model, prefix+"-") {
			return true
		}
	}
	return false
}

func EncodeProtocolOptions(value any) (json.RawMessage, error) {
	if value == nil {
		return nil, nil
	}
	data, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("encode protocol options: %w", err)
	}
	return data, nil
}

func DecodeProtocolOptions(data json.RawMessage, target any) error {
	if target == nil {
		return fmt.Errorf("decode protocol options: target is required")
	}
	if len(data) == 0 {
		data = json.RawMessage(`{}`)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(target); err != nil {
		return fmt.Errorf("decode protocol options: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err == nil {
		return fmt.Errorf("decode protocol options: unexpected trailing value")
	} else if !errors.Is(err, io.EOF) {
		return fmt.Errorf("decode protocol options: %w", err)
	}
	return nil
}

func mergeProtocolOptions(defaults, overrides json.RawMessage) (json.RawMessage, error) {
	left, err := decodeJSONObject(defaults)
	if err != nil {
		return nil, fmt.Errorf("decode preset protocol options: %w", err)
	}
	right, err := decodeJSONObject(overrides)
	if err != nil {
		return nil, fmt.Errorf("decode model protocol options: %w", err)
	}
	if len(left) == 0 && len(right) == 0 {
		return nil, nil
	}
	data, err := json.Marshal(mergeJSONObjects(left, right))
	if err != nil {
		return nil, fmt.Errorf("encode merged protocol options: %w", err)
	}
	return data, nil
}

func decodeJSONObject(data json.RawMessage) (map[string]any, error) {
	if len(data) == 0 {
		return map[string]any{}, nil
	}
	var value map[string]any
	if err := json.Unmarshal(data, &value); err != nil {
		return nil, err
	}
	if value == nil {
		return map[string]any{}, nil
	}
	return value, nil
}

func mergeJSONObjects(base, override map[string]any) map[string]any {
	result := maps.Clone(base)
	if result == nil {
		result = make(map[string]any, len(override))
	}
	for k, v := range override {
		if childOverride, ok := v.(map[string]any); ok {
			if childBase, ok := result[k].(map[string]any); ok {
				result[k] = mergeJSONObjects(childBase, childOverride)
				continue
			}
		}
		result[k] = v
	}
	return result
}

// Continuation carries SDK-free opaque protocol state bound to a model routing identity.
const (
	ExtraKeyContinuation = agentschema.ExtraKeyProviderContinuation
	continuationVersion  = 1
)

type Continuation struct {
	Version  int             `json:"version"`
	Provider ProviderID      `json:"provider"`
	Protocol ProtocolID      `json:"protocol"`
	Model    string          `json:"model"`
	BaseURL  string          `json:"base_url,omitempty"`
	Payload  json.RawMessage `json:"payload"`
}

func NewContinuation(config ModelConfig, payload any) (Continuation, error) {
	if config.Provider == "" || config.Protocol == "" || strings.TrimSpace(config.Model) == "" {
		return Continuation{}, fmt.Errorf("encode provider continuation: provider, protocol, and model are required")
	}
	data, err := json.Marshal(payload)
	if err != nil || len(data) == 0 || !json.Valid(data) {
		if err != nil {
			return Continuation{}, fmt.Errorf("encode provider continuation: %w", err)
		}
		return Continuation{}, fmt.Errorf("encode provider continuation: invalid JSON payload")
	}
	return Continuation{
		Version: continuationVersion, Provider: config.Provider, Protocol: config.Protocol,
		Model: strings.TrimSpace(config.Model), BaseURL: strings.TrimSpace(config.BaseURL),
		Payload: append(json.RawMessage(nil), data...),
	}, nil
}

func DecodeContinuation(extra map[string]any, config ModelConfig, target any) (bool, error) {
	stored, ok := extra[ExtraKeyContinuation]
	if !ok {
		return false, nil
	}
	data, err := json.Marshal(stored)
	if err != nil {
		return true, fmt.Errorf("encode stored provider continuation: %w", err)
	}
	var c Continuation
	if err := json.Unmarshal(data, &c); err != nil {
		return true, fmt.Errorf("decode stored provider continuation: %w", err)
	}
	if c.Provider != config.Provider || c.Protocol != config.Protocol ||
		strings.TrimSpace(c.Model) != strings.TrimSpace(config.Model) ||
		strings.TrimSpace(c.BaseURL) != strings.TrimSpace(config.BaseURL) {
		return false, nil
	}
	if c.Version != continuationVersion {
		return true, fmt.Errorf("decode stored provider continuation: unsupported version %d", c.Version)
	}
	if target == nil {
		return true, fmt.Errorf("decode stored provider continuation: target is required")
	}
	if err := json.Unmarshal(c.Payload, target); err != nil {
		return true, fmt.Errorf("decode stored provider continuation payload: %w", err)
	}
	return true, nil
}

func ContinuationExtra(extra map[string]any) map[string]any {
	if value, ok := extra[ExtraKeyContinuation]; ok {
		return map[string]any{ExtraKeyContinuation: value}
	}
	return nil
}

// APIError is the protocol-neutral HTTP error exposed by adapters.
type APIError struct {
	StatusCode int
	Code       string
	Kind       string
	RetryAfter time.Duration
	RequestID  string
	Message    string
	Cause      error
}

const streamErrorKind = "server_error"

func (err *APIError) Retryable() bool {
	if err == nil {
		return false
	}
	retryable := false
	for _, v := range []string{err.Code, err.Kind} {
		switch strings.ToLower(v) {
		case "insufficient_quota", "billing_hard_limit_reached", "credit_balance_too_low",
			"authentication_error", "permission_error", "invalid_api_key", "invalid_request_error":
			return false
		case "rate_limit_exceeded", "rate_limit_error", "server_error", "overloaded_error":
			retryable = true
		}
	}
	return retryable || err.StatusCode == http.StatusRequestTimeout || err.StatusCode == http.StatusConflict ||
		err.StatusCode == http.StatusTooManyRequests || err.StatusCode >= http.StatusInternalServerError
}

func NewStreamAPIError(cause error, payload []byte) *APIError {
	apiErr := &APIError{Cause: cause}
	if cause != nil {
		apiErr.Message = strings.TrimSpace(cause.Error())
	}
	var env struct {
		Error struct {
			Code    json.RawMessage `json:"code"`
			Type    json.RawMessage `json:"type"`
			Message json.RawMessage `json:"message"`
		} `json:"error"`
	}
	if len(payload) != 0 && json.Unmarshal(payload, &env) == nil {
		apiErr.Code = jsonScalarText(env.Error.Code)
		apiErr.Kind = jsonScalarText(env.Error.Type)
		if msg := jsonScalarText(env.Error.Message); msg != "" {
			apiErr.Message = msg
		}
	}
	if status, err := strconv.Atoi(apiErr.Code); err == nil && status >= 100 && status <= 599 {
		apiErr.StatusCode, apiErr.Code = status, ""
	}
	if apiErr.Code == "" && apiErr.Kind == "" && apiErr.StatusCode == 0 {
		apiErr.Kind = streamErrorKind
	}
	return apiErr
}

func jsonScalarText(raw json.RawMessage) string {
	var scalar any
	if len(raw) == 0 || json.Unmarshal(raw, &scalar) != nil {
		return ""
	}
	switch v := scalar.(type) {
	case string:
		return strings.TrimSpace(v)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(v)
	default:
		return ""
	}
}

func (err *APIError) RetryDelay() time.Duration {
	if err == nil {
		return 0
	}
	return max(0, err.RetryAfter)
}

func RetryAfterDelay(resp *http.Response) time.Duration {
	if resp == nil {
		return 0
	}
	if ms, err := strconv.ParseFloat(resp.Header.Get("retry-after-ms"), 64); err == nil && ms > 0 && ms < float64(time.Duration(1<<63-1)/time.Millisecond) {
		return time.Duration(ms * float64(time.Millisecond))
	}
	value := resp.Header.Get("Retry-After")
	if sec, err := strconv.ParseFloat(value, 64); err == nil && sec > 0 && sec < float64(time.Duration(1<<63-1)/time.Second) {
		return time.Duration(sec * float64(time.Second))
	}
	if until, err := http.ParseTime(value); err == nil {
		return max(0, time.Until(until))
	}
	return 0
}

func (err *APIError) Error() string {
	if err == nil {
		return "provider API error"
	}
	detail := err.Message
	if detail == "" && err.Cause != nil {
		detail = err.Cause.Error()
	}
	if detail == "" {
		detail = "request failed"
	}
	var meta []string
	if err.StatusCode != 0 {
		meta = append(meta, fmt.Sprintf("status %d", err.StatusCode))
	}
	if err.RequestID != "" {
		meta = append(meta, "request "+err.RequestID)
	}
	if len(meta) != 0 {
		return fmt.Sprintf("provider API error (%s): %s", strings.Join(meta, ", "), detail)
	}
	return "provider API error: " + detail
}

func (err *APIError) Unwrap() error {
	if err == nil {
		return nil
	}
	return err.Cause
}

func (err *APIError) ModelErrorReason() string {
	if err == nil {
		return ""
	}
	if err.Kind == "image_input_error" {
		return agentschema.ModelImageInputRejectedReason
	}
	if err.StatusCode == http.StatusRequestEntityTooLarge {
		return agentschema.ModelRequestTooLargeReason
	}
	return ""
}

var jsonPathKeyEscaper = strings.NewReplacer(`\`, `\\`, `.`, `\.`, `:`, `\:`, `#`, `\#`, `@`, `\@`)

func EscapeJSONPathKey(key string) string { return jsonPathKeyEscaper.Replace(key) }

func SelectTools(common *agentmodel.Options) []*agentschema.ToolInfo {
	if common == nil {
		return nil
	}
	if common.ToolChoice != nil && len(common.AllowedToolNames) != 0 {
		return FilterTools(common.Tools, common.AllowedToolNames)
	}
	return common.Tools
}

func FilterTools(tools []*agentschema.ToolInfo, names []string) []*agentschema.ToolInfo {
	allowed := make(map[string]struct{}, len(names))
	for _, name := range names {
		allowed[name] = struct{}{}
	}
	result := make([]*agentschema.ToolInfo, 0, len(tools))
	for _, tool := range tools {
		if tool != nil {
			if _, ok := allowed[tool.Name]; ok {
				result = append(result, tool)
			}
		}
	}
	return result
}

func EffectiveMaxOutputTokens(configMax, callMax *int) *int {
	if callMax != nil {
		return callMax
	}
	return configMax
}
