package llmhttp

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	agentasync "github.com/alfredxw/denova/agent/internal/async"
	"github.com/alfredxw/denova/agent/model/providers"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestClientChecksWireBytesWithoutChangingCaller(t *testing.T) {
	calls := 0
	configured := &http.Client{Timeout: 5 * time.Second, Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		body, err := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if err != nil || len(body) != 6 {
			t.Fatalf("transport body changed: %q, %v", body, err)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("ok")), Request: r}, nil
	})}
	client := Client(configured)
	if client == configured || client.Timeout != configured.Timeout {
		t.Fatal("caller client was replaced or mutated")
	}
	for _, tc := range []struct {
		host     string
		size     int64
		rejected bool
	}{
		{"api.anthropic.com", 6, false}, {"api.anthropic.com", -1, false},
		{"api.anthropic.com", (32 << 20) + 1, true}, {"api.openai.com", (512 << 20) + 1, true},
		{"gateway.example", (32 << 20) + 1, false},
	} {
		request, _ := http.NewRequest(http.MethodPost, "https://"+tc.host+"/v1/messages", strings.NewReader("images"))
		request.ContentLength = tc.size
		before := calls
		response, err := client.Do(request)
		if tc.rejected {
			var apiError *providers.APIError
			if !errors.As(err, &apiError) || apiError.StatusCode != 413 || calls != before {
				t.Fatalf("wire limit did not reject before I/O: %v", err)
			}
		} else {
			if err != nil || calls != before+1 {
				t.Fatalf("valid request rejected: %v", err)
			}
			_ = response.Body.Close()
		}
	}
}

func TestClientUsesHardenedDefaultTransportWithoutMutatingStdlib(t *testing.T) {
	stdlibDefault := http.DefaultTransport.(*http.Transport)
	if stdlibDefault.HTTP2 != nil && stdlibDefault.HTTP2.SendPingTimeout != 0 {
		t.Fatalf("unexpected stdlib default HTTP2 config before Client(nil): %+v", stdlibDefault.HTTP2)
	}
	client := Client(nil)
	limitRT, ok := client.Transport.(requestLimitTransport)
	if !ok {
		t.Fatalf("unexpected outer transport: %T", client.Transport)
	}
	liveRT, ok := limitRT.next.(*livenessTransport)
	if !ok {
		t.Fatalf("unexpected liveness transport: %T", limitRT.next)
	}
	base, ok := liveRT.next.(*http.Transport)
	if !ok || base == stdlibDefault {
		t.Fatalf("expected cloned hardened default transport, got %T (same=%v)", liveRT.next, base == stdlibDefault)
	}
	if base.HTTP2 == nil || base.HTTP2.SendPingTimeout <= 0 || base.HTTP2.PingTimeout <= 0 || base.HTTP2.WriteByteTimeout <= 0 {
		t.Fatalf("expected HTTP/2 keepalive config, got %+v", base.HTTP2)
	}
	if stdlibDefault.HTTP2 != nil && stdlibDefault.HTTP2.SendPingTimeout != 0 {
		t.Fatal("Client(nil) mutated process-wide http.DefaultTransport")
	}
}

func TestLivenessTransportHeaderTimeoutLeavesParentAlive(t *testing.T) {
	parentCtx := context.Background()
	rt := newLivenessTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	}), 40*time.Millisecond, 40*time.Millisecond)

	req, _ := http.NewRequestWithContext(parentCtx, http.MethodPost, "https://api.example/v1/chat", nil)
	resp, err := rt.RoundTrip(req)
	if resp != nil {
		_ = resp.Body.Close()
		t.Fatal("expected nil response on header timeout")
	}
	var timeoutErr *StreamTimeoutError
	var netErr net.Error
	if !errors.As(err, &timeoutErr) || timeoutErr.Phase != "response_header" || !errors.Is(err, context.DeadlineExceeded) || !errors.As(err, &netErr) || !netErr.Timeout() {
		t.Fatalf("expected retryable response_header StreamTimeoutError, got %v", err)
	}
	if parentCtx.Err() != nil {
		t.Fatalf("parent context should remain alive, got %v", parentCtx.Err())
	}
}

func TestLivenessTransportStreamIdleTimeoutAndHeartbeatTouch(t *testing.T) {
	t.Run("stalled body times out without canceling parent", func(t *testing.T) {
		pr, pw := io.Pipe()
		defer pw.Close()
		go func() {
			_, _ = pw.Write([]byte("chunk-1"))
		}()

		parentCtx := context.Background()
		rt := newLivenessTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: pr, Request: r}, nil
		}), time.Second, 50*time.Millisecond)

		req, _ := http.NewRequestWithContext(parentCtx, http.MethodPost, "https://api.example/v1/chat", nil)
		resp, err := rt.RoundTrip(req)
		if err != nil {
			t.Fatalf("unexpected RoundTrip error: %v", err)
		}
		defer resp.Body.Close()

		buf := make([]byte, 32)
		n, err := resp.Body.Read(buf)
		if err != nil || string(buf[:n]) != "chunk-1" {
			t.Fatalf("first read = %q, %v", string(buf[:n]), err)
		}
		_, err = resp.Body.Read(buf)
		var timeoutErr *StreamTimeoutError
		if !errors.As(err, &timeoutErr) || timeoutErr.Phase != "stream_idle" || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected stream_idle StreamTimeoutError, got %v", err)
		}
		if parentCtx.Err() != nil {
			t.Fatalf("parent context canceled on attempt stream timeout: %v", parentCtx.Err())
		}
	})

	t.Run("raw bytes refresh both stream and run idle timers", func(t *testing.T) {
		pr, pw := io.Pipe()
		go func() {
			defer pw.Close()
			for range 6 {
				time.Sleep(20 * time.Millisecond)
				if _, err := pw.Write([]byte(": keep-alive\n\n")); err != nil {
					return
				}
			}
		}()

		runCtx, _, stopIdle := agentasync.StartIdleTimeout(context.Background(), 90*time.Millisecond)
		defer stopIdle()
		rt := newLivenessTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: pr, Request: r}, nil
		}), DefaultResponseHeaderTimeout, DefaultStreamIdleTimeout)

		req, _ := http.NewRequestWithContext(runCtx, http.MethodPost, "https://api.example/v1/chat", nil)
		resp, err := rt.RoundTrip(req)
		if err != nil {
			t.Fatalf("unexpected RoundTrip error: %v", err)
		}
		defer resp.Body.Close()

		data, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("expected heartbeat stream to complete cleanly, got %v", err)
		}
		if strings.Count(string(data), ": keep-alive") != 6 {
			t.Fatalf("unexpected heartbeat payload: %q", string(data))
		}
		if runCtx.Err() != nil {
			t.Fatalf("run idle context should stay alive during heartbeats, got %v", runCtx.Err())
		}
	})

	t.Run("parent cancellation preserves context.Canceled", func(t *testing.T) {
		parentCtx, cancel := context.WithCancel(context.Background())
		rt := newLivenessTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			<-r.Context().Done()
			return nil, r.Context().Err()
		}), time.Second, time.Second)
		go func() {
			time.Sleep(20 * time.Millisecond)
			cancel()
		}()
		req, _ := http.NewRequestWithContext(parentCtx, http.MethodPost, "https://api.example/v1/chat", nil)
		_, err := rt.RoundTrip(req)
		var timeoutErr *StreamTimeoutError
		if errors.As(err, &timeoutErr) || !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	})
}
