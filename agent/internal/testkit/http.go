package testkit

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	agentstream "github.com/alfredxw/denova/agent/model/stream"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

// TestPNGBase64 is a minimal 1x1 transparent PNG shared by multimodal tests.
const TestPNGBase64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+aY9sAAAAASUVORK5CYII="

// WriteTestPNG writes TestPNGBase64 to t.TempDir and returns path, raw bytes, and attachment metadata.
func WriteTestPNG(t *testing.T) (string, []byte, agentschema.Attachment) {
	t.Helper()
	data, err := base64.StdEncoding.DecodeString(TestPNGBase64)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "image.png")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path, data, agentschema.Attachment{
		Name:      "image.png",
		MediaType: "image/png",
		Path:      path,
		Size:      int64(len(data)),
		SHA256:    fmt.Sprintf("%x", sha256.Sum256(data)),
	}
}

// DrainStream reads all chunks from sr, closes it, and returns chunks plus concatenated message.
func DrainStream(t *testing.T, sr *agentstream.StreamReader[*agentschema.Message]) ([]*agentschema.Message, *agentschema.Message) {
	t.Helper()
	chunks, err := DrainStreamErr(sr)
	if err != nil {
		t.Fatalf("receive stream: %v", err)
	}
	merged, err := agentschema.ConcatMessages(chunks)
	if err != nil {
		t.Fatalf("concat chunks: %v", err)
	}
	return chunks, merged
}

// DrainStreamErr reads chunks from sr until EOF or error and always closes sr.
func DrainStreamErr(sr *agentstream.StreamReader[*agentschema.Message]) ([]*agentschema.Message, error) {
	defer sr.Close()
	var chunks []*agentschema.Message
	for {
		chunk, err := sr.Recv()
		if errors.Is(err, io.EOF) {
			return chunks, nil
		}
		if err != nil {
			return chunks, err
		}
		chunks = append(chunks, chunk)
	}
}

// RoundTripFunc adapts a function to http.RoundTripper.
type RoundTripFunc func(*http.Request) (*http.Response, error)

func (f RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// CapturedRequest records an incoming HTTP request to ProtocolSSEServer.
type CapturedRequest struct {
	Method string
	Path   string
	Query  string
	Header http.Header
	Body   []byte
}

func (r CapturedRequest) DecodeJSON(t *testing.T) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(r.Body, &out); err != nil {
		t.Fatalf("decode request JSON (%s): %v", string(r.Body), err)
	}
	return out
}

// SSEEvent represents one Server-Sent Event frame.
type SSEEvent struct {
	Event string
	Data  string
}

// ProtocolSSEServer is a shared httptest.Server helper for provider wire protocol tests.
type ProtocolSSEServer struct {
	Server   *httptest.Server
	mu       sync.Mutex
	requests []CapturedRequest
}

// NewProtocolServer starts an httptest.Server that captures every request and
// dispatches to handler(callIndex, w, req, captured). Closed via t.Cleanup.
func NewProtocolServer(t *testing.T, handler func(int, http.ResponseWriter, *http.Request, CapturedRequest)) *ProtocolSSEServer {
	t.Helper()
	s := &ProtocolSSEServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		capReq := CapturedRequest{
			Method: r.Method,
			Path:   r.URL.Path,
			Query:  r.URL.RawQuery,
			Header: r.Header.Clone(),
			Body:   body,
		}
		s.mu.Lock()
		idx := len(s.requests)
		s.requests = append(s.requests, capReq)
		s.mu.Unlock()
		handler(idx, w, r, capReq)
	}))
	t.Cleanup(s.Server.Close)
	return s
}

func (s *ProtocolSSEServer) URL() string { return s.Server.URL }

func (s *ProtocolSSEServer) Requests() []CapturedRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]CapturedRequest, len(s.requests))
	copy(out, s.requests)
	return out
}

// WriteJSON writes an application/json response.
func WriteJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	if status != 0 && status != http.StatusOK {
		w.WriteHeader(status)
	}
	_, _ = io.WriteString(w, body)
}

// WriteSSE writes a text/event-stream response with one frame per SSEEvent.
func WriteSSE(w http.ResponseWriter, events ...SSEEvent) {
	w.Header().Set("Content-Type", "text/event-stream")
	flusher, _ := w.(http.Flusher)
	for _, ev := range events {
		if ev.Event != "" {
			_, _ = fmt.Fprintf(w, "event: %s\n", ev.Event)
		}
		_, _ = fmt.Fprintf(w, "data: %s\n\n", ev.Data)
		if flusher != nil {
			flusher.Flush()
		}
	}
}

// Must returns a checker that fails t if err != nil and returns v.
// Usage: v := testkit.Must(doSomething())(t)
func Must[T any](v T, err error) func(*testing.T) T {
	return func(t *testing.T) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

// MustOK fails t if err != nil.
func MustOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// WriteSSEData writes data-only SSE frames (OpenAI / Gemini format).
func WriteSSEData(w http.ResponseWriter, payloads ...string) {
	events := make([]SSEEvent, len(payloads))
	for i, p := range payloads {
		events[i] = SSEEvent{Data: p}
	}
	WriteSSE(w, events...)
}
