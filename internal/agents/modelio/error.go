package modelio

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"

	"github.com/alfredxw/denova/agent/model/providers"
)

type ModelErrorClass string

const (
	ModelErrorUnknown        ModelErrorClass = "unknown"
	ModelErrorCancelled      ModelErrorClass = "cancelled"
	ModelErrorTimeout        ModelErrorClass = "timeout"
	ModelErrorConflict       ModelErrorClass = "conflict"
	ModelErrorRateLimited    ModelErrorClass = "rate_limited"
	ModelErrorUnavailable    ModelErrorClass = "unavailable"
	ModelErrorAuthentication ModelErrorClass = "authentication"
	ModelErrorInvalidRequest ModelErrorClass = "invalid_request"
)

type ModelErrorClassification struct {
	Class      ModelErrorClass `json:"class"`
	StatusCode int             `json:"status_code,omitempty"`
	Retryable  bool            `json:"retryable"`
}

func ClassifyModelError(err error) ModelErrorClassification {
	if err == nil {
		return ModelErrorClassification{}
	}
	if errors.Is(err, context.Canceled) {
		return ModelErrorClassification{Class: ModelErrorCancelled}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return ModelErrorClassification{Class: ModelErrorTimeout, Retryable: true}
	}
	var providerError *providers.APIError
	if errors.As(err, &providerError) {
		c := classifyModelHTTPStatus(providerError.StatusCode)
		c.Retryable = providerError.Retryable()
		return c
	}
	var networkError net.Error
	if errors.As(err, &networkError) {
		if networkError.Timeout() {
			return ModelErrorClassification{Class: ModelErrorTimeout, Retryable: true}
		}
		if networkError.Temporary() {
			return ModelErrorClassification{Class: ModelErrorUnavailable, Retryable: true}
		}
	}
	if s := strings.ToLower(err.Error()); strings.Contains(s, "qpm limit") || strings.Contains(s, "too many requests") {
		return ModelErrorClassification{Class: ModelErrorRateLimited, StatusCode: http.StatusTooManyRequests, Retryable: true}
	}
	return ModelErrorClassification{Class: ModelErrorUnknown}
}

func IsRetryable(ctx context.Context, err error) bool {
	return err != nil && (ctx == nil || ctx.Err() == nil) && ClassifyModelError(err).Retryable
}

func classifyModelHTTPStatus(status int) ModelErrorClassification {
	c := ModelErrorClassification{StatusCode: status}
	switch {
	case status == http.StatusRequestTimeout:
		c.Class, c.Retryable = ModelErrorTimeout, true
	case status == http.StatusConflict:
		c.Class, c.Retryable = ModelErrorConflict, true
	case status == http.StatusTooManyRequests:
		c.Class, c.Retryable = ModelErrorRateLimited, true
	case status >= http.StatusInternalServerError:
		c.Class, c.Retryable = ModelErrorUnavailable, true
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		c.Class = ModelErrorAuthentication
	case status >= http.StatusBadRequest:
		c.Class = ModelErrorInvalidRequest
	default:
		c.Class = ModelErrorUnknown
	}
	return c
}

func (c ModelErrorClassification) String() string {
	if c.StatusCode == 0 {
		return string(c.Class)
	}
	return fmt.Sprintf("%s (%d)", c.Class, c.StatusCode)
}
