package llmhttp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	agentasync "github.com/alfredxw/denova/agent/internal/async"
)

const (
	// DefaultResponseHeaderTimeout bounds waiting for upstream HTTP response
	// headers on one provider attempt while allowing long reasoning prefills.
	DefaultResponseHeaderTimeout = 300 * time.Second
	// DefaultStreamIdleTimeout bounds silence between consecutive raw wire bytes
	// on one provider attempt so stalled L7 proxies or workers trigger retries
	// instead of hanging indefinitely.
	DefaultStreamIdleTimeout = 300 * time.Second

	defaultDialTimeout           = 30 * time.Second
	defaultKeepAliveIdle         = 15 * time.Second
	defaultKeepAliveInterval     = 5 * time.Second
	defaultKeepAliveCount        = 3
	defaultTLSHandshakeTimeout   = 15 * time.Second
	defaultExpectContinueTimeout = 1 * time.Second
	defaultH2SendPingTimeout     = 30 * time.Second
	defaultH2PingTimeout         = 15 * time.Second
	defaultH2WriteByteTimeout    = 30 * time.Second
)

// StreamTimeoutError marks a per-attempt HTTP response-header or stream-read
// liveness timeout. It unwraps to context.DeadlineExceeded and implements
// net.Error so transient retry policies retry the attempt without aborting the
// parent Agent run.
type StreamTimeoutError struct {
	Phase    string
	Duration time.Duration
}

func (e *StreamTimeoutError) Error() string {
	if e == nil {
		return "model HTTP stream timeout"
	}
	return fmt.Sprintf("model HTTP %s timeout after %s", e.Phase, e.Duration)
}

func (e *StreamTimeoutError) Unwrap() error   { return context.DeadlineExceeded }
func (e *StreamTimeoutError) Timeout() bool   { return true }
func (e *StreamTimeoutError) Temporary() bool { return true }

var (
	defaultTransportOnce sync.Once
	defaultTransport     *http.Transport
)

// sharedDefaultTransport returns a hardened clone of http.DefaultTransport for
// LLM provider calls without mutating the process-wide default transport.
func sharedDefaultTransport() *http.Transport {
	defaultTransportOnce.Do(func() {
		base, ok := http.DefaultTransport.(*http.Transport)
		var t *http.Transport
		if ok && base != nil {
			t = base.Clone()
		} else {
			t = &http.Transport{Proxy: http.ProxyFromEnvironment}
		}
		dialer := &net.Dialer{
			Timeout: defaultDialTimeout,
			KeepAliveConfig: net.KeepAliveConfig{
				Enable:   true,
				Idle:     defaultKeepAliveIdle,
				Interval: defaultKeepAliveInterval,
				Count:    defaultKeepAliveCount,
			},
		}
		t.DialContext = dialer.DialContext
		t.MaxIdleConnsPerHost = 32
		t.TLSHandshakeTimeout = defaultTLSHandshakeTimeout
		t.ExpectContinueTimeout = defaultExpectContinueTimeout
		t.ResponseHeaderTimeout = 0 // Enforced per-attempt by livenessTransport.
		t.HTTP2 = &http.HTTP2Config{
			SendPingTimeout:  defaultH2SendPingTimeout,
			PingTimeout:      defaultH2PingTimeout,
			WriteByteTimeout: defaultH2WriteByteTimeout,
		}
		defaultTransport = t
	})
	return defaultTransport
}

// livenessTransport enforces per-attempt response-header and raw-byte stream
// idle timeouts without canceling the caller's parent context, and forwards raw
// upstream bytes (including SSE keepalives) to the parent run's idle activity.
type livenessTransport struct {
	next          http.RoundTripper
	headerTimeout time.Duration
	streamIdle    time.Duration
}

func newLivenessTransport(next http.RoundTripper, headerTimeout, streamIdle time.Duration) *livenessTransport {
	return &livenessTransport{next: next, headerTimeout: headerTimeout, streamIdle: streamIdle}
}

func (t *livenessTransport) effectiveTimeouts(ctx context.Context) (time.Duration, time.Duration) {
	header, stream := t.headerTimeout, t.streamIdle
	if runIdle := agentasync.IdleTimeoutFromContext(ctx); runIdle > 0 {
		// Ensure per-attempt timeouts fire before the Run-level idle guard so
		// stalled requests get a chance to retry instead of aborting the run.
		attemptCap := max(time.Millisecond, runIdle/2)
		if header <= 0 || attemptCap < header {
			header = attemptCap
		}
		if stream <= 0 || attemptCap < stream {
			stream = attemptCap
		}
	}
	return header, stream
}

func (t *livenessTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	parentCtx := req.Context()
	headerTimeout, streamIdle := t.effectiveTimeouts(parentCtx)
	host := ""
	if req.URL != nil {
		host = req.URL.Hostname()
	}

	attemptCtx, cancelAttempt := context.WithCancelCause(parentCtx)
	var (
		handoffMu      sync.Mutex
		handedOff      bool
		headerTimedOut bool
		headerTimer    *time.Timer
	)
	if headerTimeout > 0 {
		headerErr := &StreamTimeoutError{Phase: "response_header", Duration: headerTimeout}
		headerTimer = time.AfterFunc(headerTimeout, func() {
			defer func() {
				if recovered := recover(); recovered != nil {
					slog.ErrorContext(parentCtx, "Model HTTP response header timeout handler panic recovered", "host", host, "panic", recovered)
				}
			}()
			handoffMu.Lock()
			if handedOff {
				handoffMu.Unlock()
				return
			}
			headerTimedOut = true
			handoffMu.Unlock()
			slog.WarnContext(parentCtx, "Model HTTP response header timeout", "host", host, "timeout", headerTimeout)
			cancelAttempt(headerErr)
		})
	}

	resp, err := t.next.RoundTrip(req.Clone(attemptCtx))

	handoffMu.Lock()
	handedOff = true
	timedOut := headerTimedOut
	handoffMu.Unlock()
	if headerTimer != nil {
		headerTimer.Stop()
	}

	if timedOut && parentCtx.Err() == nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		cancelAttempt(nil)
		return nil, &StreamTimeoutError{Phase: "response_header", Duration: headerTimeout}
	}
	if err != nil {
		cancelAttempt(nil)
		return nil, err
	}
	agentasync.TouchIdleActivity(parentCtx)
	if resp == nil || resp.Body == nil {
		cancelAttempt(nil)
		return resp, nil
	}
	resp.Body = newIdleTimeoutReadCloser(resp.Body, parentCtx, cancelAttempt, streamIdle, host)
	return resp, nil
}

type idleTimeoutReadCloser struct {
	body      io.ReadCloser
	parentCtx context.Context
	cancel    context.CancelCauseFunc
	timeout   time.Duration
	host      string
	startTime time.Time

	// lastActivityOffsetNano stores monotonic nanoseconds since startTime so
	// Read avoids mutex locking and timer heap churn on every streamed chunk.
	lastActivityOffsetNano atomic.Int64

	mu       sync.Mutex
	timer    *time.Timer
	closed   bool
	timedOut bool

	closeOnce sync.Once
	closeErr  error
}

func newIdleTimeoutReadCloser(body io.ReadCloser, parentCtx context.Context, cancel context.CancelCauseFunc, timeout time.Duration, host string) *idleTimeoutReadCloser {
	r := &idleTimeoutReadCloser{
		body:      body,
		parentCtx: parentCtx,
		cancel:    cancel,
		timeout:   timeout,
		host:      host,
		startTime: time.Now(),
	}
	if timeout > 0 {
		r.timer = time.AfterFunc(timeout, r.onTimeout)
	}
	return r
}

func (r *idleTimeoutReadCloser) onTimeout() {
	defer func() {
		if recovered := recover(); recovered != nil {
			slog.ErrorContext(r.parentCtx, "Model HTTP stream idle timeout handler panic recovered", "host", r.host, "panic", recovered)
		}
	}()
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	idleFor := time.Since(r.startTime) - time.Duration(r.lastActivityOffsetNano.Load())
	if remaining := r.timeout - idleFor; remaining > 0 {
		if r.timer != nil {
			r.timer.Reset(remaining)
		}
		r.mu.Unlock()
		return
	}
	r.timedOut = true
	r.closed = true
	r.mu.Unlock()

	err := &StreamTimeoutError{Phase: "stream_idle", Duration: r.timeout}
	slog.WarnContext(r.parentCtx, "Model HTTP stream idle timeout", "host", r.host, "timeout", r.timeout)
	r.cancel(err)
	_ = r.closeBody()
}

func (r *idleTimeoutReadCloser) Read(p []byte) (int, error) {
	n, err := r.body.Read(p)
	if n > 0 {
		r.lastActivityOffsetNano.Store(int64(time.Since(r.startTime)))
		agentasync.TouchIdleActivity(r.parentCtx)
	}
	if err == nil {
		return n, nil
	}
	if errors.Is(err, io.EOF) {
		r.finish()
		return n, io.EOF
	}
	r.mu.Lock()
	timedOut := r.timedOut
	r.mu.Unlock()
	if timedOut && r.parentCtx.Err() == nil {
		return n, &StreamTimeoutError{Phase: "stream_idle", Duration: r.timeout}
	}
	r.finish()
	return n, err
}

func (r *idleTimeoutReadCloser) finish() {
	r.mu.Lock()
	r.closed = true
	if r.timer != nil {
		r.timer.Stop()
	}
	r.mu.Unlock()
	r.cancel(nil)
}

func (r *idleTimeoutReadCloser) closeBody() error {
	r.closeOnce.Do(func() {
		r.closeErr = r.body.Close()
	})
	return r.closeErr
}

func (r *idleTimeoutReadCloser) Close() error {
	r.finish()
	return r.closeBody()
}
