package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	hertzapp "github.com/cloudwego/hertz/pkg/app"
	hertzserver "github.com/cloudwego/hertz/pkg/app/server"
	"github.com/cloudwego/hertz/pkg/common/ut"
	hertzgzip "github.com/hertz-contrib/gzip"

	"denova/internal/analytics"
	"denova/internal/api/sse"
	apptask "denova/internal/app/task"
	"denova/internal/observability"
)

func TestServerShutdownDrainsSubscriptionsAndFinishesRequests(t *testing.T) {
	application := newTestApplication(t)
	listener := must(net.Listen("tcp", "127.0.0.1:0"))(t)
	t.Cleanup(func() { _ = listener.Close() })
	server := NewServerWithListener(application, "0", listener)
	task := must(apptask.NewDeferred(nil))(t)
	t.Cleanup(task.Finish)
	server.engine.GET("/api/shutdown/game/stream", func(ctx context.Context, c *hertzapp.RequestContext) { sse.StreamTask(ctx, c, task) })
	server.engine.GET("/api/shutdown/writing/stream", func(ctx context.Context, c *hertzapp.RequestContext) { sse.StreamTaskTimeline(ctx, c, task) })
	reqStarted := make(chan struct{})
	server.engine.GET("/api/shutdown/save", func(ctx context.Context, c *hertzapp.RequestContext) {
		close(reqStarted)
		select {
		case <-time.After(150 * time.Millisecond):
			c.String(200, "saved")
		case <-ctx.Done():
			c.String(500, "request canceled")
		}
	})
	stop, done := make(chan struct{}), make(chan struct{})
	server.engine.SetCustomSignalWaiter(func(errs chan error) error {
		select {
		case <-stop:
			return nil
		case err := <-errs:
			return err
		}
	})
	go func() {
		defer close(done)
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("server panic: %v", r)
			}
		}()
		server.Run()
	}()
	t.Cleanup(func() {
		select {
		case <-stop:
		default:
			close(stop)
		}
		select {
		case <-done:
		case <-time.After(6 * time.Second):
			t.Error("server did not stop")
		}
	})
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	client, baseURL := &http.Client{Transport: transport, Timeout: 8 * time.Second}, "http://"+listener.Addr().String()
	var streams []*http.Response
	for _, p := range []string{"/api/projects/" + application.ProjectID() + "/events", "/api/shutdown/game/stream", "/api/shutdown/writing/stream"} {
		resp, err := client.Get(baseURL + p)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("stream %s: err=%v resp=%v", p, err, resp)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })
		streams = append(streams, resp)
	}
	reqDone := make(chan error, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				reqDone <- fmt.Errorf("request panic: %v", r)
			}
		}()
		resp, err := client.Get(baseURL + "/api/shutdown/save")
		if err != nil {
			reqDone <- err
			return
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err == nil && (resp.StatusCode != 200 || string(body) != "saved") {
			err = fmt.Errorf("incomplete response: status=%d body=%q", resp.StatusCode, body)
		}
		reqDone <- err
	}()
	select {
	case <-reqStarted:
	case <-time.After(time.Second):
		t.Fatal("request did not start")
	}
	started := time.Now()
	close(stop)
	<-done
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Errorf("HTTP shutdown waited for subscriptions: %s", elapsed)
	}
	mustNoErr(t, <-reqDone)
	for _, stream := range streams {
		if body, err := io.ReadAll(stream.Body); err != nil || strings.Contains(string(body), `"type":"finish"`) {
			t.Fatalf("stream %s error=%v body=%s", stream.Request.URL.Path, err, body)
		}
	}
	if snap := task.Snapshot(); snap.Finished || snap.CancelRequested {
		t.Fatalf("disconnect changed task execution: %+v", snap)
	}
	application.Close()
}

func TestErrorEnvelopeDiagnosticsAndCompression(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	observability.ConfigureStructuredLogging(&logs)
	defer slog.SetDefault(prev)

	h := hertzserver.New()
	h.Use(requestObservabilityMiddleware, hertzgzip.Gzip(gzip.BestSpeed), errorEnvelopeMiddleware)
	h.PATCH("/image-presets/:id", func(_ context.Context, c *hertzapp.RequestContext) {
		c.JSON(400, map[string]string{"error": "图像方案至少需要一个启用且非空的注入规则"})
	})
	h.POST("/files/:id", func(_ context.Context, c *hertzapp.RequestContext) {
		c.JSON(500, map[string]any{
			"error": "Save failed", "code": "file.save_failed",
			"details": map[string]any{"detail": "write /Users/alice/Novel/chapter.md: disk full; api_key=private-key"},
		})
	})

	gzResp := mustStatus(t, ut.PerformRequest(h.Engine, "PATCH", "/image-presets/demo", nil, ut.Header{Key: "Accept-Encoding", Value: "gzip"}), 400)
	if gzResp.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected gzip, got %q", gzResp.Header().Get("Content-Encoding"))
	}
	zr := must(gzip.NewReader(bytes.NewReader(gzResp.Body.Bytes())))(t)
	decoded, err := io.ReadAll(zr)
	_ = zr.Close()
	if err != nil || !strings.Contains(string(decoded), "request_id") || !strings.Contains(string(decoded), "图像方案至少需要一个启用且非空的注入规则") ||
		!strings.Contains(logs.String(), "error=") || !strings.Contains(logs.String(), "图像方案至少需要一个启用且非空的注入规则") {
		t.Fatalf("compressed diagnostics/log mismatch: err=%v body=%s logs=%s", err, decoded, logs.String())
	}

	errResp := mustStatus(t, ut.PerformRequest(h.Engine, "POST", "/files/private-title", nil), 500)
	body := mustDecode[map[string]any](t, errResp, 500)
	details := body["details"].(map[string]any)
	if body["error"] != "Save failed" || body["code"] != "file.save_failed" || body["request_id"] == "" ||
		body["request_id"] != errResp.Header().Get(observability.RequestIDHeader) ||
		details["operation"] != "POST /files/:id" || details["backend_version"] == "" || details["platform"] == "" ||
		!strings.Contains(details["detail"].(string), "disk full") {
		t.Fatalf("incomplete HTTP diagnostics: %s", errResp.Body.String())
	}
	for _, secret := range []string{"alice", "private-key", "private-title"} {
		if strings.Contains(errResp.Body.String(), secret) {
			t.Fatalf("diagnostic exposed %q: %s", secret, errResp.Body.String())
		}
	}
}

func TestAnalyticsAPIRejectsContentAndKeepsHostPreferencesIndependentOfProjects(t *testing.T) {
	application := newTestApplication(t)
	application.StartAnalytics("dev")
	server := NewServer(application, "0")
	prefs := mustDecode[analytics.Preferences](t, performJSONRequest(t, server, "GET", "/api/analytics", nil), 200)
	if !prefs.Enabled || !prefs.NoticeSeen || prefs.Available {
		t.Fatalf("development preferences=%+v", prefs)
	}
	for _, body := range []any{
		map[string]string{"feature": "writing", "content": "private manuscript"},
		map[string]string{"feature": "private manuscript"},
		map[string]string{"feature": "game", "url": "/private/project"},
	} {
		mustStatus(t, performJSONRequest(t, server, "POST", "/api/analytics/activity", body), 400)
	}
	for _, f := range []string{"writing", "game"} {
		mustStatus(t, performJSONRequest(t, server, "POST", "/api/analytics/activity", map[string]string{"feature": f}), 200)
	}
	for _, p := range []string{"/api/analytics/open", "/api/analytics/error"} {
		body := map[string]string{}
		if p == "/api/analytics/error" {
			body["error_code"] = "react_error"
		}
		mustStatus(t, performJSONRequest(t, server, "POST", p, body), 200)
		body["content"] = "private manuscript"
		mustStatus(t, performJSONRequest(t, server, "POST", p, body), 400)
	}
	for _, code := range []string{"unknown", "authentication", "private manuscript"} {
		mustStatus(t, performJSONRequest(t, server, "POST", "/api/analytics/error", map[string]string{"error_code": code}), 400)
	}
	for _, enabled := range []bool{false, true} {
		mustStatus(t, performJSONRequest(t, server, "PATCH", "/api/analytics", map[string]bool{"enabled": enabled}), 200)
		if got := mustDecode[analytics.Preferences](t, performJSONRequest(t, server, "GET", "/api/analytics", nil), 200); got.Enabled != enabled {
			t.Fatal("preference update was not visible")
		}
	}
	for _, body := range []any{map[string]bool{}, map[string]any{"enabled": nil}, map[string]any{"enabled": true, "website": "private"}} {
		mustStatus(t, performJSONRequest(t, server, "PATCH", "/api/analytics", body), 400)
	}
}
