package bailian

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
)

// Download fetches one result URL through the default Client.
func Download(ctx context.Context, rawURL string) ([]byte, error) {
	return defaultClient.Download(ctx, rawURL)
}

// Download fetches one temporary result URL into memory. It validates the
// initial URL and every redirect target, limits redirects and response size,
// and never sends Bailian credentials or exposes URLs in returned errors.
func (client *Client) Download(ctx context.Context, rawURL string) ([]byte, error) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return nil, ErrMissingResult
	}
	parsed, err := validateHTTPURL(rawURL)
	if err != nil {
		return nil, err
	}
	requestCtx, cancel := client.withTimeout(ctx)
	defer cancel()
	request, err := http.NewRequestWithContext(requestCtx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return nil, ErrInvalidURL
	}
	httpClient := &http.Client{
		Transport: client.transport,
		CheckRedirect: func(next *http.Request, via []*http.Request) error {
			if len(via) > client.maxRedirects {
				return ErrDownload
			}
			return validateHTTPURLObject(next.URL)
		},
	}
	response, err := httpClient.Do(request)
	if err != nil {
		if requestCtx.Err() != nil {
			return nil, newContextError(requestCtx.Err())
		}
		var classified *Error
		if errors.As(err, &classified) && classified != nil {
			return nil, copyErrorMetadata(classified)
		}
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			return nil, &Error{Key: KeyTimeout}
		}
		return nil, &Error{Key: KeyNetwork}
	}
	defer response.Body.Close()
	requestID := responseRequestID(response.Header)
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, downloadStatusError(response.StatusCode, requestID)
	}
	if response.ContentLength > client.maxDownloadBytes {
		return nil, &Error{Key: KeyDownload, StatusCode: response.StatusCode, RequestID: requestID}
	}
	data, err := readLimited(response.Body, client.maxDownloadBytes)
	if err != nil {
		if classified := contextOrTimeoutError(requestCtx, err); classified != nil {
			return nil, classified
		}
		if errors.Is(err, errResponseTooLarge) {
			return nil, &Error{Key: KeyDownload, StatusCode: response.StatusCode, RequestID: requestID}
		}
		return nil, &Error{Key: KeyNetwork, StatusCode: response.StatusCode, RequestID: requestID}
	}
	return data, nil
}

func downloadStatusError(status int, requestID string) *Error {
	key := KeyDownload
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusGone:
		key = KeyResultExpired
	}
	return &Error{Key: key, StatusCode: status, RequestID: requestID}
}
