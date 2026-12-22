package bailian

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestDoJSONSuccessAndHeaders(t *testing.T) {
	var gotMethod, gotAuthorization, gotContentType string
	var gotBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotAuthorization = r.Header.Get("Authorization")
		gotContentType = r.Header.Get("Content-Type")
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Errorf("decode request body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Request-Id", "req-success")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer server.Close()

	var target struct {
		OK bool `json:"ok"`
	}
	err := DoJSON(context.Background(), server.URL+"/api/v1/test", "  test-secret-key  ", map[string]any{"input": "hello"}, &target)
	if err != nil {
		t.Fatalf("DoJSON returned error: %v", err)
	}
	if !target.OK {
		t.Fatal("DoJSON did not decode response")
	}
	if gotMethod != http.MethodPost || gotAuthorization != "Bearer test-secret-key" || gotContentType != "application/json" {
		t.Fatalf("request = method %q auth %q content-type %q", gotMethod, gotAuthorization, gotContentType)
	}
	if gotBody["input"] != "hello" {
		t.Fatalf("request body = %#v", gotBody)
	}
	if headers := Headers("  key  "); headers.Get("Authorization") != "Bearer key" || headers.Get("Content-Type") != "application/json" {
		t.Fatalf("Headers(key) = %#v", headers)
	}
	if headers := Headers("   "); headers.Get("Authorization") != "" || headers.Get("Content-Type") != "application/json" {
		t.Fatalf("Headers(blank) = %#v", headers)
	}
	if headers := Headers("key"); len(headers) != 2 {
		t.Fatalf("Headers(key) contains unexpected headers: %#v", headers)
	}
}

func TestDoJSONStatusErrorsAreSafeAndClassified(t *testing.T) {
	const secret = "sk-upstream-secret-key"
	cases := []struct {
		status  int
		wantKey string
		target  error
	}{
		{http.StatusBadRequest, KeyModel, ErrModel},
		{http.StatusNotFound, KeyModel, ErrModel},
		{http.StatusUnprocessableEntity, KeyModel, ErrModel},
		{http.StatusUnauthorized, KeyAuth, ErrAuth},
		{http.StatusForbidden, KeyAuth, ErrAuth},
		{http.StatusTooManyRequests, KeyRateLimit, ErrRateLimit},
		{http.StatusInternalServerError, KeyService, ErrService},
		{http.StatusBadGateway, KeyService, ErrService},
		{http.StatusTeapot, KeyService, ErrService},
	}
	for _, tc := range cases {
		t.Run(strconv.Itoa(tc.status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer "+secret {
					t.Errorf("Authorization header did not carry the configured key")
				}
				w.Header().Set("X-Request-Id", "req-"+strconv.Itoa(tc.status))
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, `{"error":{"message":"echo `+secret+` from https://signed.example/path?sig=query-secret"}}`)
			}))
			defer server.Close()

			var target map[string]any
			err := DoJSON(context.Background(), server.URL+"/api/v1/test?sig=endpoint-secret", secret, map[string]string{"a": "b"}, &target)
			if err == nil {
				t.Fatal("DoJSON succeeded on error status")
			}
			if ErrorKey(err) != tc.wantKey {
				t.Fatalf("ErrorKey(%v) = %q, want %q", err, ErrorKey(err), tc.wantKey)
			}
			if !errors.Is(err, tc.target) {
				t.Fatalf("errors.Is(%v, %v) = false", err, tc.target)
			}
			if err.Error() != tc.wantKey {
				t.Fatalf("error text = %q, want %q", err.Error(), tc.wantKey)
			}
			for _, forbidden := range []string{secret, "query-secret", "endpoint-secret", server.URL, "echo"} {
				if strings.Contains(fmt.Sprintf("%v %+v", err, err), forbidden) {
					t.Fatalf("error leaked %q: %q", forbidden, err.Error())
				}
			}
			var classified *Error
			if !errors.As(err, &classified) {
				t.Fatalf("error type = %T, want *Error", err)
			}
			if classified.StatusCode != tc.status {
				t.Fatalf("StatusCode = %d, want %d", classified.StatusCode, tc.status)
			}
			if classified.RequestID != "req-"+strconv.Itoa(tc.status) {
				t.Fatalf("RequestID = %q", classified.RequestID)
			}
		})
	}
}

func TestDoJSONRejectsInvalidConfigurationAndURL(t *testing.T) {
	cases := []struct {
		name     string
		endpoint string
		apiKey   string
		wantKey  string
	}{
		{"empty endpoint", "", "key", KeyUnconfigured},
		{"empty key", "https://example.com/api/v1/test", "   ", KeyUnconfigured},
		{"invalid scheme", "ftp://example.com/api/v1/test", "key", KeyInvalidURL},
		{"missing host", "https:///api/v1/test", "key", KeyInvalidURL},
		{"credentials", "https://user:secret@example.com/api/v1/test", "key", KeyInvalidURL},
		{"fragment", "https://example.com/api/v1/test#fragment", "key", KeyInvalidURL},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var target map[string]any
			err := DoJSON(context.Background(), tc.endpoint, tc.apiKey, map[string]string{"a": "b"}, &target)
			if err == nil {
				t.Fatal("DoJSON succeeded with invalid inputs")
			}
			if ErrorKey(err) != tc.wantKey {
				t.Fatalf("ErrorKey = %q, want %q", ErrorKey(err), tc.wantKey)
			}
			if strings.Contains(err.Error(), "secret") {
				t.Fatalf("error leaked credentials: %q", err.Error())
			}
		})
	}
}

func TestDoJSONRefusesRedirects(t *testing.T) {
	var targetHits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/target" {
			targetHits.Add(1)
			_, _ = io.WriteString(w, `{"ok":true}`)
			return
		}
		http.Redirect(w, r, "/target", http.StatusFound)
	}))
	defer server.Close()

	var target map[string]any
	err := DoJSON(context.Background(), server.URL+"/start", "key", map[string]string{"a": "b"}, &target)
	if err == nil {
		t.Fatal("DoJSON followed a redirect")
	}
	if ErrorKey(err) != KeyService {
		t.Fatalf("ErrorKey = %q, want %q", ErrorKey(err), KeyService)
	}
	if targetHits.Load() != 0 {
		t.Fatalf("redirect target was requested %d times", targetHits.Load())
	}
}

func TestDoJSONResponseSizeAndDecodeFailures(t *testing.T) {
	client := NewClient(Options{MaxResponseBytes: 32})
	t.Run("content length limit", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"value":"`+strings.Repeat("x", 64)+`"}`)
		}))
		defer server.Close()
		var target map[string]any
		err := client.DoJSON(context.Background(), server.URL, "key", map[string]string{"a": "b"}, &target)
		if ErrorKey(err) != KeyService {
			t.Fatalf("ErrorKey = %q, want %q", ErrorKey(err), KeyService)
		}
	})
	t.Run("chunked stream limit", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			flusher, _ := w.(http.Flusher)
			_, _ = io.WriteString(w, `{"value":"`)
			if flusher != nil {
				flusher.Flush()
			}
			_, _ = io.WriteString(w, strings.Repeat("secret", 16)+`"}`)
		}))
		defer server.Close()
		var target map[string]any
		err := client.DoJSON(context.Background(), server.URL, "key", map[string]string{"a": "b"}, &target)
		if ErrorKey(err) != KeyService || strings.Contains(err.Error(), "secret") {
			t.Fatalf("oversized response error = %v", err)
		}
	})
	t.Run("invalid JSON", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"secret":"`+"top-secret"+`"`)
		}))
		defer server.Close()
		var target map[string]any
		err := client.DoJSON(context.Background(), server.URL, "key", map[string]string{"a": "b"}, &target)
		if ErrorKey(err) != KeyService || strings.Contains(err.Error(), "top-secret") {
			t.Fatalf("invalid JSON error = %v", err)
		}
	})
	t.Run("empty body", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		defer server.Close()
		var target map[string]any
		err := client.DoJSON(context.Background(), server.URL, "key", map[string]string{"a": "b"}, &target)
		if ErrorKey(err) != KeyService {
			t.Fatalf("empty body error = %v", err)
		}
	})
}

func TestDoJSONTimeoutAndCancellation(t *testing.T) {
	t.Run("timeout", func(t *testing.T) {
		server, _, cleanup := newBlockingServer()
		defer cleanup()
		client := NewClient(Options{Timeout: 40 * time.Millisecond})
		start := time.Now()
		var target map[string]any
		err := client.DoJSON(context.Background(), server.URL, "key", map[string]string{"a": "b"}, &target)
		if ErrorKey(err) != KeyTimeout {
			t.Fatalf("ErrorKey = %q, want %q (err=%v)", ErrorKey(err), KeyTimeout, err)
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("timeout error does not wrap DeadlineExceeded: %v", err)
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("timeout took too long: %v", elapsed)
		}
	})
	t.Run("canceled", func(t *testing.T) {
		server, started, cleanup := newBlockingServer()
		defer cleanup()
		client := NewClient(Options{Timeout: 5 * time.Second})
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			var target map[string]any
			done <- client.DoJSON(ctx, server.URL, "key", map[string]string{"a": "b"}, &target)
		}()
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("server did not receive request")
		}
		cancel()
		err := <-done
		if ErrorKey(err) != KeyCanceled {
			t.Fatalf("ErrorKey = %q, want %q (err=%v)", ErrorKey(err), KeyCanceled, err)
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled error does not wrap context.Canceled: %v", err)
		}
	})
}

func TestDownloadSuccess(t *testing.T) {
	payload := []byte("\x89PNG\r\n\x1a\npayload")
	var gotMethod, gotAuthorization string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotAuthorization = r.Header.Get("Authorization")
		_, _ = w.Write(payload)
	}))
	defer server.Close()

	got, err := Download(context.Background(), server.URL+"/result.png?Signature=query-secret")
	if err != nil {
		t.Fatalf("Download returned error: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("Download payload = %q, want %q", got, payload)
	}
	if gotMethod != http.MethodGet {
		t.Fatalf("method = %q, want GET", gotMethod)
	}
	if gotAuthorization != "" {
		t.Fatalf("Download sent Authorization header %q", gotAuthorization)
	}
}

func TestDownloadRejectsInvalidURLs(t *testing.T) {
	cases := []struct {
		name    string
		rawURL  string
		wantKey string
	}{
		{"empty", "", KeyMissingResult},
		{"whitespace", "   ", KeyMissingResult},
		{"ftp", "ftp://example.com/result.png", KeyInvalidURL},
		{"file", "file:///tmp/result.png", KeyInvalidURL},
		{"missing host", "https:///result.png", KeyInvalidURL},
		{"credentials", "https://user:secret@example.com/result.png?sig=query-secret", KeyInvalidURL},
		{"fragment", "https://example.com/result.png#fragment", KeyInvalidURL},
		{"empty fragment", "https://example.com/result.png#", KeyInvalidURL},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Download(context.Background(), tc.rawURL)
			if err == nil {
				t.Fatal("Download succeeded with invalid URL")
			}
			if ErrorKey(err) != tc.wantKey {
				t.Fatalf("ErrorKey = %q, want %q", ErrorKey(err), tc.wantKey)
			}
			if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "fragment") {
				t.Fatalf("error leaked URL details: %q", err.Error())
			}
		})
	}
}

func TestDownloadRedirects(t *testing.T) {
	t.Run("follows limited redirect", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/start" {
				http.Redirect(w, r, "/final?Signature=query-secret", http.StatusFound)
				return
			}
			if r.URL.Path == "/final" {
				_, _ = io.WriteString(w, "payload")
				return
			}
			http.NotFound(w, r)
		}))
		defer server.Close()
		got, err := Download(context.Background(), server.URL+"/start")
		if err != nil {
			t.Fatalf("Download returned error: %v", err)
		}
		if string(got) != "payload" {
			t.Fatalf("payload = %q", got)
		}
	})

	t.Run("enforces redirect limit", func(t *testing.T) {
		var hits atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next := hits.Add(1)
			http.Redirect(w, r, "/hop/"+strconv.FormatInt(int64(next), 10)+"?Signature=query-secret", http.StatusFound)
		}))
		defer server.Close()
		client := NewClient(Options{MaxRedirects: 2})
		_, err := client.Download(context.Background(), server.URL+"/start?Signature=query-secret")
		if err == nil {
			t.Fatal("Download followed unlimited redirects")
		}
		if ErrorKey(err) != KeyDownload {
			t.Fatalf("ErrorKey = %q, want %q", ErrorKey(err), KeyDownload)
		}
		if hits.Load() > 3 {
			t.Fatalf("Download followed %d hops with MaxRedirects=2", hits.Load())
		}
		for _, forbidden := range []string{"query-secret", server.URL, "Signature"} {
			if strings.Contains(fmt.Sprintf("%v", err), forbidden) {
				t.Fatalf("error leaked %q: %q", forbidden, err.Error())
			}
		}
	})

	t.Run("rejects invalid redirect target", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "ftp://example.com/result.png", http.StatusFound)
		}))
		defer server.Close()
		_, err := Download(context.Background(), server.URL+"/start")
		if ErrorKey(err) != KeyInvalidURL {
			t.Fatalf("ErrorKey = %q, want %q (err=%v)", ErrorKey(err), KeyInvalidURL, err)
		}
	})
}

func TestDownloadStatusAndSizeFailures(t *testing.T) {
	statusCases := []struct {
		status  int
		wantKey string
	}{
		{http.StatusUnauthorized, KeyResultExpired},
		{http.StatusForbidden, KeyResultExpired},
		{http.StatusNotFound, KeyResultExpired},
		{http.StatusGone, KeyResultExpired},
		{http.StatusTooManyRequests, KeyDownload},
		{http.StatusInternalServerError, KeyDownload},
	}
	for _, tc := range statusCases {
		t.Run(strconv.Itoa(tc.status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Request-Id", "download-"+strconv.Itoa(tc.status))
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, "upstream-secret-body")
			}))
			defer server.Close()
			_, err := Download(context.Background(), server.URL+"/file?Signature=query-secret")
			if err == nil {
				t.Fatal("Download succeeded on error status")
			}
			if ErrorKey(err) != tc.wantKey {
				t.Fatalf("ErrorKey = %q, want %q", ErrorKey(err), tc.wantKey)
			}
			var classified *Error
			if !errors.As(err, &classified) || classified.StatusCode != tc.status || classified.RequestID != "download-"+strconv.Itoa(tc.status) {
				t.Fatalf("classified error = %#v", classified)
			}
			for _, forbidden := range []string{"query-secret", "upstream-secret-body", server.URL} {
				if strings.Contains(fmt.Sprintf("%v", err), forbidden) {
					t.Fatalf("error leaked %q: %q", forbidden, err.Error())
				}
			}
		})
	}

	t.Run("oversized stream", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			flusher, _ := w.(http.Flusher)
			_, _ = io.WriteString(w, "1234")
			if flusher != nil {
				flusher.Flush()
			}
			_, _ = io.WriteString(w, "secret-oversized-payload")
		}))
		defer server.Close()
		client := NewClient(Options{MaxDownloadBytes: 8})
		_, err := client.Download(context.Background(), server.URL+"/file?Signature=query-secret")
		if ErrorKey(err) != KeyDownload {
			t.Fatalf("ErrorKey = %q, want %q", ErrorKey(err), KeyDownload)
		}
		for _, forbidden := range []string{"query-secret", "secret-oversized-payload", server.URL} {
			if strings.Contains(fmt.Sprintf("%v", err), forbidden) {
				t.Fatalf("error leaked %q: %q", forbidden, err.Error())
			}
		}
	})
}

func TestDownloadTimeoutAndCancellation(t *testing.T) {
	t.Run("timeout", func(t *testing.T) {
		server, _, cleanup := newBlockingServer()
		defer cleanup()
		client := NewClient(Options{Timeout: 40 * time.Millisecond})
		_, err := client.Download(context.Background(), server.URL+"/file?Signature=query-secret")
		if ErrorKey(err) != KeyTimeout {
			t.Fatalf("ErrorKey = %q, want %q (err=%v)", ErrorKey(err), KeyTimeout, err)
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("timeout error does not wrap DeadlineExceeded: %v", err)
		}
		if strings.Contains(fmt.Sprintf("%v", err), "query-secret") {
			t.Fatalf("timeout error leaked query: %q", err.Error())
		}
	})
	t.Run("canceled", func(t *testing.T) {
		server, started, cleanup := newBlockingServer()
		defer cleanup()
		client := NewClient(Options{Timeout: 5 * time.Second})
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			_, err := client.Download(ctx, server.URL+"/file?Signature=query-secret")
			done <- err
		}()
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("server did not receive request")
		}
		cancel()
		err := <-done
		if ErrorKey(err) != KeyCanceled {
			t.Fatalf("ErrorKey = %q, want %q (err=%v)", ErrorKey(err), KeyCanceled, err)
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled error does not wrap context.Canceled: %v", err)
		}
	})
}

func TestErrorKeyFallbacks(t *testing.T) {
	if got := ErrorKey(nil); got != "" {
		t.Fatalf("ErrorKey(nil) = %q", got)
	}
	if got := ErrorKey(fmt.Errorf("wrapped: %w", ErrRateLimit)); got != KeyRateLimit {
		t.Fatalf("ErrorKey(wrapped sentinel) = %q", got)
	}
	if got := ErrorKey(context.DeadlineExceeded); got != KeyTimeout {
		t.Fatalf("ErrorKey(deadline) = %q", got)
	}
	if got := ErrorKey(context.Canceled); got != KeyCanceled {
		t.Fatalf("ErrorKey(canceled) = %q", got)
	}
	if got := ErrorKey(errors.New("unknown upstream failure")); got != KeyService {
		t.Fatalf("ErrorKey(unknown) = %q", got)
	}
	if got := ErrorKey(keyedTestError{key: "custom.error.key"}); got != "custom.error.key" {
		t.Fatalf("ErrorKey(ErrorKey interface) = %q", got)
	}
	if got := ErrorKey(&Error{Key: KeyInvalidMedia}); got != KeyInvalidMedia {
		t.Fatalf("ErrorKey(media) = %q", got)
	}
}

type keyedTestError struct {
	key string
}

func (err keyedTestError) Error() string    { return err.key }
func (err keyedTestError) ErrorKey() string { return err.key }

func newBlockingServer() (*httptest.Server, <-chan struct{}, func()) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	var once atomic.Bool
	cleanup := func() {
		if once.CompareAndSwap(false, true) {
			close(release)
		}
		server.Close()
	}
	return server, started, cleanup
}
