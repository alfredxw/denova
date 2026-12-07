// Package openaiclient builds the shared OpenAI SDK transport options,
// extra-body request options, and error/request-ID adaptation used by both
// Chat Completions and Responses adapters.
package openaiclient

import (
	"errors"
	"net/http"
	"sort"
	"strings"

	"github.com/alfredxw/denova/agent/model/providers"
	"github.com/alfredxw/denova/agent/model/providers/protocols/internal/llmhttp"
	agentschema "github.com/alfredxw/denova/agent/schema"
	sdk "github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/packages/ssestream"
)

var jsonPathKeyEscaper = strings.NewReplacer(
	`\`, `\\`,
	`.`, `\.`,
	`:`, `\:`,
	`#`, `\#`,
	`@`, `\@`,
)

// Options returns deterministic client options. Explicit headers are applied
// last so custom endpoints can replace the SDK's default Authorization header.
func Options(config providers.ModelConfig) []option.RequestOption {
	result := []option.RequestOption{option.WithAPIKey(config.APIKey), option.WithMaxRetries(0)}
	if config.BaseURL != "" {
		result = append(result, option.WithBaseURL(config.BaseURL))
	}
	result = append(result, option.WithHTTPClient(llmhttp.Client(config.HTTPClient)))
	headerNames := make([]string, 0, len(config.Headers))
	for name := range config.Headers {
		headerNames = append(headerNames, name)
	}
	sort.Strings(headerNames)
	for _, name := range headerNames {
		result = append(result, option.WithHeader(name, config.Headers[name]))
	}
	return result
}

// AppendExtraBodyOptions appends sorted extra JSON body fields and any optional
// session-key header/body mapping to result.
func AppendExtraBodyOptions(result []option.RequestOption, extraFields map[string]any, mapping *providers.SessionKeyMapping, sessionKey string) []option.RequestOption {
	keys := make([]string, 0, len(extraFields))
	for key := range extraFields {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		result = append(result, option.WithJSONSet(jsonPathKeyEscaper.Replace(key), extraFields[key]))
	}
	if mapping != nil && sessionKey != "" {
		switch mapping.Location {
		case providers.SessionKeyLocationHeader:
			result = append(result, option.WithHeader(mapping.Name, sessionKey))
		case providers.SessionKeyLocationBody:
			result = append(result, option.WithJSONSet(jsonPathKeyEscaper.Replace(mapping.Name), sessionKey))
		}
	}
	return result
}

// FilterTools preserves the subset of non-nil tools whose names appear in names.
func FilterTools(tools []*agentschema.ToolInfo, names []string) []*agentschema.ToolInfo {
	allowed := make(map[string]struct{}, len(names))
	for _, name := range names {
		allowed[name] = struct{}{}
	}
	result := make([]*agentschema.ToolInfo, 0, len(tools))
	for _, tool := range tools {
		if tool == nil {
			continue
		}
		if _, ok := allowed[tool.Name]; ok {
			result = append(result, tool)
		}
	}
	return result
}

// AdaptAPIError normalizes OpenAI SDK HTTP and stream errors into providers.APIError.
func AdaptAPIError(err error) error {
	if err == nil {
		return nil
	}
	var adapterError *providers.APIError
	if errors.As(err, &adapterError) {
		return err
	}
	// The SDK reports an in-stream error event as its own type after a 200
	// response, so the status needed for retry classification must come from
	// the event payload instead of the vendor error.
	var streamError *ssestream.StreamError
	if errors.As(err, &streamError) {
		return providers.NewStreamAPIError(streamError, streamError.Event.Data)
	}
	var sdkError *sdk.Error
	if !errors.As(err, &sdkError) {
		return err
	}
	requestID := ""
	if sdkError.Response != nil {
		requestID = ResponseRequestID(sdkError.Response)
	}
	return &providers.APIError{
		StatusCode: sdkError.StatusCode,
		Code:       sdkError.Code, Kind: sdkError.Type, RetryAfter: providers.RetryAfterDelay(sdkError.Response),
		RequestID: requestID,
		Message:   strings.TrimSpace(err.Error()),
		Cause:     err,
	}
}

// ResponseRequestID extracts the first standard OpenAI/Azure request ID header.
func ResponseRequestID(response *http.Response) string {
	if response == nil {
		return ""
	}
	for _, name := range []string{"x-request-id", "openai-request-id", "request-id", "x-ms-request-id"} {
		if value := strings.TrimSpace(response.Header.Get(name)); value != "" {
			return value
		}
	}
	return ""
}
