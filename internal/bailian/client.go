package bailian

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	// DefaultTimeout bounds one infrastructure request independently of the
	// longer-running story or Agent operation that requested it.
	DefaultTimeout = 90 * time.Second
	// DefaultMaxResponseBytes accommodates base64 image batches while bounding
	// untrusted upstream bodies.
	DefaultMaxResponseBytes int64 = 64 << 20
	// DefaultMaxDownloadBytes bounds remote result files.
	DefaultMaxDownloadBytes int64 = 64 << 20
	// DefaultMaxRedirects limits redirects followed while downloading a result.
	DefaultMaxRedirects = 5
)

var errResponseTooLarge = errors.New("bailian response exceeds size limit")

// Options configures a Client. Zero values use the package defaults.
type Options struct {
	// HTTPClient supplies the transport used by requests. Its transport is
	// reused, while redirect, timeout and size policies stay owned by Client.
	HTTPClient       *http.Client
	Timeout          time.Duration
	MaxResponseBytes int64
	MaxDownloadBytes int64
	MaxRedirects     int
}

// Client is the shared Bailian HTTP client. It is safe for concurrent use.
type Client struct {
	transport        http.RoundTripper
	timeout          time.Duration
	maxResponseBytes int64
	maxDownloadBytes int64
	maxRedirects     int
}

// NewClient returns a Client with bounded timeouts, sizes and redirects.
func NewClient(options Options) *Client {
	client := &Client{
		timeout:          options.Timeout,
		maxResponseBytes: options.MaxResponseBytes,
		maxDownloadBytes: options.MaxDownloadBytes,
		maxRedirects:     options.MaxRedirects,
	}
	if options.HTTPClient != nil {
		client.transport = options.HTTPClient.Transport
	}
	if client.timeout <= 0 {
		client.timeout = DefaultTimeout
	}
	if client.maxResponseBytes <= 0 {
		client.maxResponseBytes = DefaultMaxResponseBytes
	}
	if client.maxDownloadBytes <= 0 {
		client.maxDownloadBytes = DefaultMaxDownloadBytes
	}
	if client.maxRedirects <= 0 {
		client.maxRedirects = DefaultMaxRedirects
	}
	return client
}

var defaultClient = NewClient(Options{})

// Headers returns the JSON request headers for one Bailian API key.
func Headers(apiKey string) http.Header {
	headers := make(http.Header, 2)
	headers.Set("Content-Type", "application/json")
	if key := strings.TrimSpace(apiKey); key != "" {
		headers.Set("Authorization", "Bearer "+key)
	}
	return headers
}

// DoJSON sends one JSON POST through the default Client.
func DoJSON(ctx context.Context, endpointURL, apiKey string, body, target any) error {
	return defaultClient.DoJSON(ctx, endpointURL, apiKey, body, target)
}

// DoJSON sends one JSON POST with bearer authentication. Redirects are never
// followed, response bodies are size-limited, and errors only expose safe
// localization keys and metadata.
func (client *Client) DoJSON(ctx context.Context, endpointURL, apiKey string, body, target any) error {
	endpointURL = strings.TrimSpace(endpointURL)
	apiKey = strings.TrimSpace(apiKey)
	if endpointURL == "" || apiKey == "" {
		return ErrUnconfigured
	}
	if _, err := validateHTTPURL(endpointURL); err != nil {
		return err
	}
	var payload []byte
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return &Error{Key: KeyModel}
		}
		payload = encoded
	}
	requestCtx, cancel := client.withTimeout(ctx)
	defer cancel()
	request, err := http.NewRequestWithContext(requestCtx, http.MethodPost, endpointURL, bytes.NewReader(payload))
	if err != nil {
		return ErrInvalidURL
	}
	request.Header = Headers(apiKey)
	httpClient := &http.Client{
		Transport: client.transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	response, err := httpClient.Do(request)
	if err != nil {
		return client.classifyTransportError(requestCtx, err)
	}
	defer response.Body.Close()
	requestID := responseRequestID(response.Header)
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return statusError(response.StatusCode, requestID)
	}
	if response.ContentLength > client.maxResponseBytes {
		return &Error{Key: KeyService, StatusCode: response.StatusCode, RequestID: requestID}
	}
	data, err := readLimited(response.Body, client.maxResponseBytes)
	if err != nil {
		if classified := contextOrTimeoutError(requestCtx, err); classified != nil {
			return classified
		}
		key := KeyNetwork
		if errors.Is(err, errResponseTooLarge) {
			key = KeyService
		}
		return &Error{Key: key, StatusCode: response.StatusCode, RequestID: requestID}
	}
	if target == nil {
		return nil
	}
	if len(data) == 0 {
		return &Error{Key: KeyService, StatusCode: response.StatusCode, RequestID: requestID}
	}
	if err := json.Unmarshal(data, target); err != nil {
		return &Error{Key: KeyService, StatusCode: response.StatusCode, RequestID: requestID}
	}
	return nil
}

func (client *Client) withTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithTimeout(ctx, client.timeout)
}

func (client *Client) classifyTransportError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ctx != nil && ctx.Err() != nil {
		return newContextError(ctx.Err())
	}
	var classified *Error
	if errors.As(err, &classified) && classified != nil {
		return copyErrorMetadata(classified)
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return &Error{Key: KeyTimeout}
	}
	return &Error{Key: KeyNetwork}
}

func contextOrTimeoutError(ctx context.Context, err error) *Error {
	if ctx != nil && ctx.Err() != nil {
		return newContextError(ctx.Err())
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return &Error{Key: KeyTimeout}
	}
	return nil
}

func statusError(status int, requestID string) *Error {
	key := KeyService
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		key = KeyAuth
	case http.StatusBadRequest, http.StatusNotFound, http.StatusUnprocessableEntity:
		key = KeyModel
	case http.StatusTooManyRequests:
		key = KeyRateLimit
	}
	return &Error{Key: key, StatusCode: status, RequestID: requestID}
}

func responseRequestID(header http.Header) string {
	for _, name := range []string{"X-Request-Id", "X-Dashscope-Request-Id", "X-Acs-Request-Id"} {
		if value := strings.TrimSpace(header.Get(name)); value != "" {
			if len(value) > 256 {
				value = value[:256]
			}
			return value
		}
	}
	return ""
}

func readLimited(reader io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errResponseTooLarge
	}
	return data, nil
}

func copyErrorMetadata(err *Error) *Error {
	return &Error{
		Key:        err.Key,
		StatusCode: err.StatusCode,
		RequestID:  err.RequestID,
	}
}

func validateHTTPURL(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.Contains(raw, "#") {
		return nil, ErrInvalidURL
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return nil, ErrInvalidURL
	}
	if err := validateHTTPURLObject(parsed); err != nil {
		return nil, err
	}
	return parsed, nil
}

func validateHTTPURLObject(parsed *url.URL) error {
	if parsed == nil {
		return ErrInvalidURL
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return ErrInvalidURL
	}
	if parsed.Opaque != "" || parsed.Host == "" || parsed.Hostname() == "" {
		return ErrInvalidURL
	}
	if parsed.User != nil || parsed.Fragment != "" || strings.Contains(parsed.String(), "#") {
		return ErrInvalidURL
	}
	return nil
}
