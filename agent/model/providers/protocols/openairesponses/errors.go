package openairesponses

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/alfredxw/denova/agent/model/providers"
	"github.com/alfredxw/denova/agent/model/providers/protocols/internal/openaiclient"
	"github.com/openai/openai-go/v3/responses"
)

func responseFailure(response *responses.Response, rawResponse *http.Response) error {
	if response == nil {
		return fmt.Errorf("openai responses: nil response")
	}
	if response.Status != responses.ResponseStatusFailed {
		return nil
	}
	message := strings.TrimSpace(response.Error.Message)
	if response.Error.Code != "" {
		if message != "" {
			message = string(response.Error.Code) + ": " + message
		} else {
			message = string(response.Error.Code)
		}
	}
	return &providers.APIError{
		RequestID: openaiclient.ResponseRequestID(rawResponse),
		Code:      string(response.Error.Code), RetryAfter: providers.RetryAfterDelay(rawResponse),
		Message: message,
	}
}
