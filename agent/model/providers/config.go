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
	normalized := strings.NewReplacer("_", "-", " ", "-").Replace(strings.ToLower(strings.TrimSpace(value)))
	for strings.Contains(normalized, "--") {
		normalized = strings.ReplaceAll(normalized, "--", "-")
	}
	switch normalized {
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
		return ThinkingLevel(normalized)
	}
}

func ParseThinkingLevel(value string) (ThinkingLevel, error) {
	level := NormalizeThinkingLevel(value)
	for _, candidate := range thinkingLevels {
		if level == candidate {
			return level, nil
		}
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

func (config ModelConfig) Clone() (ModelConfig, error) { return cloneModelConfig(config) }

func cloneModelConfig(config ModelConfig) (ModelConfig, error) {
	clone := config
	clone.Headers = maps.Clone(config.Headers)
	clone.ProtocolOptions = append(json.RawMessage(nil), config.ProtocolOptions...)
	var err error
	if clone.SessionKeyMapping, err = normalizeSessionKeyMapping(config.SessionKeyMapping); err != nil {
		return ModelConfig{}, err
	}
	if config.Temperature != nil {
		v := *config.Temperature
		clone.Temperature = &v
	}
	if config.MaxOutputTokens != nil {
		v := *config.MaxOutputTokens
		clone.MaxOutputTokens = &v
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
	clone.Model = strings.TrimSpace(clone.Model)
	clone.BaseURL = strings.TrimSpace(clone.BaseURL)
	if len(clone.ProtocolOptions) != 0 {
		var value any
		if !json.Valid(clone.ProtocolOptions) {
			return ModelConfig{}, fmt.Errorf("protocol options must be valid JSON")
		}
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
		if !validSessionKeyBodyFieldName(clone.Name) {
			return nil, fmt.Errorf("invalid session key body field name %q", clone.Name)
		}
	default:
		return nil, fmt.Errorf("unsupported session key mapping location %q", clone.Location)
	}
	return &clone, nil
}

func cloneSessionKeyMapping(mapping *SessionKeyMapping) *SessionKeyMapping {
	if mapping == nil {
		return nil
	}
	clone := *mapping
	return &clone
}

func validSessionKeyBodyFieldName(name string) bool {
	if name == "" || len(name) > 128 {
		return false
	}
	for _, c := range name {
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
			return false
		}
	}
	return true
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

// ModelLimits contains documented limits for first-party model identities.
type ModelLimits struct{ MaxOutputTokens int }

func LookupModelLimits(provider ProviderID, model string) (ModelLimits, bool) {
	provider = ProviderID(strings.ToLower(strings.TrimSpace(string(provider))))
	model = strings.ToLower(strings.TrimSpace(model))
	switch provider {
	case ProviderDeepSeek:
		switch model {
		case "deepseek-v4-flash", "deepseek-v4-pro", "deepseek-chat", "deepseek-reasoner":
			return ModelLimits{MaxOutputTokens: 384 * 1024}, true
		}
	case ProviderAnthropic:
		if hasModelPrefix(model, "claude-fable-5", "claude-mythos-5", "claude-mythos-preview",
			"claude-opus-5", "claude-sonnet-5", "claude-opus-4-8", "claude-opus-4-7", "claude-opus-4-6", "claude-sonnet-4-6") {
			return ModelLimits{MaxOutputTokens: 128 * 1024}, true
		}
	case ProviderMiniMax, ProviderMiniMaxCN:
		if strings.HasPrefix(model, "minimax-m2") {
			return ModelLimits{MaxOutputTokens: 128 * 1024}, true
		}
	}
	return ModelLimits{}, false
}

func hasModelPrefix(model string, prefixes ...string) bool {
	for _, prefix := range prefixes {
		if model == prefix || strings.HasPrefix(model, prefix+"-") {
			return true
		}
	}
	return false
}

// Protocol options encode/decode/merge.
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
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("decode protocol options: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("decode protocol options: %w", err)
	} else if err == nil {
		return fmt.Errorf("decode protocol options: unexpected trailing value")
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
	if err != nil {
		return Continuation{}, fmt.Errorf("encode provider continuation: %w", err)
	}
	if len(data) == 0 || !json.Valid(data) {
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
	for _, v := range []string{err.Code, err.Kind} {
		switch strings.ToLower(v) {
		case "insufficient_quota", "billing_hard_limit_reached", "credit_balance_too_low",
			"authentication_error", "permission_error", "invalid_api_key", "invalid_request_error":
			return false
		}
	}
	for _, v := range []string{err.Code, err.Kind} {
		switch strings.ToLower(v) {
		case "rate_limit_exceeded", "rate_limit_error", "server_error", "overloaded_error":
			return true
		}
	}
	return err.StatusCode == http.StatusRequestTimeout || err.StatusCode == http.StatusConflict ||
		err.StatusCode == http.StatusTooManyRequests || err.StatusCode >= http.StatusInternalServerError
}

func NewStreamAPIError(cause error, payload []byte) *APIError {
	apiError := &APIError{Cause: cause}
	if cause != nil {
		apiError.Message = strings.TrimSpace(cause.Error())
	}
	var envelope struct {
		Error struct {
			Code    json.RawMessage `json:"code"`
			Type    json.RawMessage `json:"type"`
			Message json.RawMessage `json:"message"`
		} `json:"error"`
	}
	if len(payload) != 0 && json.Unmarshal(payload, &envelope) == nil {
		apiError.Code = jsonScalarText(envelope.Error.Code)
		apiError.Kind = jsonScalarText(envelope.Error.Type)
		if message := jsonScalarText(envelope.Error.Message); message != "" {
			apiError.Message = message
		}
	}
	if status, err := strconv.Atoi(apiError.Code); err == nil && status >= 100 && status <= 599 {
		apiError.StatusCode, apiError.Code = status, ""
	}
	if apiError.Code == "" && apiError.Kind == "" && apiError.StatusCode == 0 {
		apiError.Kind = streamErrorKind
	}
	return apiError
}

func jsonScalarText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return strings.TrimSpace(text)
	}
	var scalar any
	if json.Unmarshal(raw, &scalar) != nil {
		return ""
	}
	switch v := scalar.(type) {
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

func RetryAfterDelay(response *http.Response) time.Duration {
	if response == nil {
		return 0
	}
	if ms, err := strconv.ParseFloat(response.Header.Get("retry-after-ms"), 64); err == nil && ms > 0 && ms < float64(time.Duration(1<<63-1)/time.Millisecond) {
		return time.Duration(ms * float64(time.Millisecond))
	}
	value := response.Header.Get("Retry-After")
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

// Shared adapter request helpers.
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
