// Package openaiclient builds shared OpenAI SDK client options, model listing,
// and error/request-ID adaptation for Chat Completions and Responses adapters.
package openaiclient

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/alfredxw/denova/agent/model/providers"
	"github.com/alfredxw/denova/agent/model/providers/protocols/internal/llmhttp"
	sdk "github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/packages/ssestream"
)

// Options returns deterministic client options with explicit headers applied last.
func Options(config providers.ModelConfig) []option.RequestOption {
	return OptionsWithHTTPClient(config, llmhttp.Client(config.HTTPClient))
}

// OptionsWithHTTPClient builds OpenAI SDK options using a pre-wrapped HTTP
// client (for example, layering SSE heartbeat filtering above llmhttp).
func OptionsWithHTTPClient(config providers.ModelConfig, client *http.Client) []option.RequestOption {
	result := []option.RequestOption{option.WithAPIKey(config.APIKey), option.WithMaxRetries(0)}
	if config.BaseURL != "" {
		result = append(result, option.WithBaseURL(config.BaseURL))
	}
	result = append(result, option.WithHTTPClient(client))
	for _, name := range llmhttp.SortedKeys(config.Headers) {
		result = append(result, option.WithHeader(name, config.Headers[name]))
	}
	return result
}

func AppendExtraBodyOptions(result []option.RequestOption, extraFields map[string]any, mapping *providers.SessionKeyMapping, sessionKey string) []option.RequestOption {
	for _, key := range llmhttp.SortedKeys(extraFields) {
		result = append(result, option.WithJSONSet(providers.EscapeJSONPathKey(key), extraFields[key]))
	}
	if mapping != nil && sessionKey != "" {
		switch mapping.Location {
		case providers.SessionKeyLocationHeader:
			result = append(result, option.WithHeader(mapping.Name, sessionKey))
		case providers.SessionKeyLocationBody:
			result = append(result, option.WithJSONSet(providers.EscapeJSONPathKey(mapping.Name), sessionKey))
		}
	}
	return result
}

func ListModels(ctx context.Context, config providers.ModelConfig) ([]providers.ModelInfo, error) {
	client := sdk.NewClient(Options(config)...)
	page, err := client.Models.List(ctx)
	if err != nil {
		return nil, AdaptAPIError(err)
	}
	models := make([]providers.ModelInfo, 0, len(page.Data))
	for _, m := range page.Data {
		models = append(models, providers.ModelInfo{ID: m.ID, OwnedBy: m.OwnedBy})
	}
	return llmhttp.DedupeAndSortModels(models), nil
}

func AdaptAPIError(err error) error {
	if err == nil {
		return nil
	}
	var providerErr *providers.APIError
	if errors.As(err, &providerErr) {
		return err
	}
	var streamErr *ssestream.StreamError
	if errors.As(err, &streamErr) {
		return providers.NewStreamAPIError(streamErr, streamErr.Event.Data)
	}
	var sdkErr *sdk.Error
	if !errors.As(err, &sdkErr) {
		return err
	}
	return &providers.APIError{
		StatusCode: sdkErr.StatusCode, Code: sdkErr.Code, Kind: sdkErr.Type,
		RetryAfter: providers.RetryAfterDelay(sdkErr.Response),
		RequestID:  ResponseRequestID(sdkErr.Response),
		Message:    strings.TrimSpace(err.Error()), Cause: err,
	}
}

func ResponseRequestID(resp *http.Response) string {
	if resp == nil {
		return ""
	}
	return llmhttp.FirstHeader(resp.Header, "x-request-id", "openai-request-id", "request-id", "x-ms-request-id")
}
