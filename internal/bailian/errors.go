// Package bailian provides Denova's shared Aliyun Bailian HTTP transport and
// safe, localizable error classification. Protocol adapters own request and
// response shapes; this package owns headers, URL checks, limits and errors.
package bailian

import (
	"context"
	"errors"
	"net"
	"strings"
)

const (
	KeyUnconfigured  = "bailian.error.unconfigured"
	KeyInvalidURL    = "bailian.error.url"
	KeyAuth          = "bailian.error.auth"
	KeyModel         = "bailian.error.model"
	KeyRateLimit     = "bailian.error.rateLimit"
	KeyService       = "bailian.error.service"
	KeyNetwork       = "bailian.error.network"
	KeyTimeout       = "bailian.error.timeout"
	KeyCanceled      = "bailian.error.canceled"
	KeyMissingResult = "bailian.error.missingResult"
	KeyResultExpired = "bailian.error.resultExpired"
	KeyDownload      = "bailian.error.download"
	KeyInvalidMedia  = "bailian.error.media"
)

// Error is a safe, localizable error. Upstream response bodies, result URLs
// with query strings, and API keys are intentionally excluded from it.
type Error struct {
	Key        string
	StatusCode int
	RequestID  string
	cause      error
}

func (err *Error) Error() string {
	if err == nil {
		return ""
	}
	return err.Key
}

func (err *Error) ErrorKey() string {
	if err == nil {
		return ""
	}
	return err.Key
}

func (err *Error) Unwrap() error {
	if err == nil {
		return nil
	}
	return err.cause
}

func (err *Error) Is(target error) bool {
	other, ok := target.(*Error)
	return ok && err != nil && other != nil && err.Key == other.Key
}

var (
	ErrUnconfigured  = &Error{Key: KeyUnconfigured}
	ErrInvalidURL    = &Error{Key: KeyInvalidURL}
	ErrAuth          = &Error{Key: KeyAuth}
	ErrModel         = &Error{Key: KeyModel}
	ErrRateLimit     = &Error{Key: KeyRateLimit}
	ErrService       = &Error{Key: KeyService}
	ErrNetwork       = &Error{Key: KeyNetwork}
	ErrTimeout       = &Error{Key: KeyTimeout}
	ErrCanceled      = &Error{Key: KeyCanceled}
	ErrMissingResult = &Error{Key: KeyMissingResult}
	ErrResultExpired = &Error{Key: KeyResultExpired}
	ErrDownload      = &Error{Key: KeyDownload}
	ErrInvalidMedia  = &Error{Key: KeyInvalidMedia}
)

// ErrorKey returns a safe localization key for err. Unknown errors map to the
// generic upstream service key so callers never display raw transport text.
func ErrorKey(err error) string {
	if err == nil {
		return ""
	}
	var classified *Error
	if errors.As(err, &classified) && classified != nil && strings.TrimSpace(classified.Key) != "" {
		return classified.Key
	}
	var keyed interface{ ErrorKey() string }
	if errors.As(err, &keyed) {
		if key := strings.TrimSpace(keyed.ErrorKey()); key != "" {
			return key
		}
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return KeyTimeout
	case errors.Is(err, context.Canceled):
		return KeyCanceled
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return KeyTimeout
	}
	return KeyService
}

func newContextError(err error) *Error {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return &Error{Key: KeyTimeout, cause: context.DeadlineExceeded}
	case errors.Is(err, context.Canceled):
		return &Error{Key: KeyCanceled, cause: context.Canceled}
	default:
		return &Error{Key: KeyService}
	}
}
