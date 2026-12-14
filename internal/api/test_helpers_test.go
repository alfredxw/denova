package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"github.com/cloudwego/hertz/pkg/app"
	hertzserver "github.com/cloudwego/hertz/pkg/app/server"
	"github.com/cloudwego/hertz/pkg/common/ut"

	"denova/config"
	runtimeapp "denova/internal/app"
)

func mustNoErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func must[T any](v T, err error) func(*testing.T) T {
	return func(t *testing.T) T { t.Helper(); mustNoErr(t, err); return v }
}

func newTestAppWithConfig(t *testing.T, mutate func(cfg *config.Config)) *runtimeapp.App {
	t.Helper()
	root := t.TempDir()
	cfg := &config.Config{OpenAIModel: "test-model", NovaDir: root, Workspace: root, OpenAIBaseURL: "http://127.0.0.1:1/v1"}
	if mutate != nil {
		mutate(cfg)
	}
	application := must(runtimeapp.New(context.Background(), cfg))(t)
	t.Cleanup(application.Close)
	return application
}

func newTestApplication(t *testing.T) *runtimeapp.App { return newTestAppWithConfig(t, nil) }

func newLANTestApplication(t *testing.T) *runtimeapp.App {
	t.Helper()
	hash := must(config.HashRemoteAccessPassword("secret"))(t)
	return newTestAppWithConfig(t, func(cfg *config.Config) {
		cfg.AllowLANAccess, cfg.RemoteAccessUsername, cfg.RemoteAccessPasswordHash = true, "reader", hash
	})
}

func activeWritingSessionID(t *testing.T, application *runtimeapp.App) string {
	t.Helper()
	pid := application.ProjectID()
	if ps := application.AgentChat().Projects(pid); len(ps) > 0 && len(ps[0].Sessions) > 0 {
		return ps[0].Sessions[0].ID
	}
	return must(application.AgentChat().CreateSession(pid, "test-session", nil))(t).ID
}

func agentChatBasePath(application *runtimeapp.App) string {
	return "/api/projects/" + application.ProjectID() + "/agent-chat"
}

func performJSONRequest(t *testing.T, server *Server, method, path string, body any, extra ...ut.Header) *ut.ResponseRecorder {
	t.Helper()
	var reqBody *ut.Body
	if body != nil {
		data := must(json.Marshal(body))(t)
		reqBody = &ut.Body{Body: bytes.NewReader(data), Len: len(data)}
	}
	return ut.PerformRequest(server.engine.Engine, method, path, reqBody, append([]ut.Header{{Key: "Content-Type", Value: "application/json"}}, extra...)...)
}

func performProjectRequest(t *testing.T, server *Server, method, projectID, suffix string, body any) *ut.ResponseRecorder {
	t.Helper()
	return performJSONRequest(t, server, method, "/api/projects/"+url.PathEscape(projectID)+suffix, body)
}

func mustStatus(t *testing.T, r *ut.ResponseRecorder, want int) *ut.ResponseRecorder {
	t.Helper()
	if r.Code != want {
		t.Fatalf("status = %d, want %d; body=%s", r.Code, want, r.Body.String())
	}
	return r
}

func assertContains(t *testing.T, haystack string, needles ...string) {
	t.Helper()
	for _, n := range needles {
		if !strings.Contains(haystack, n) {
			t.Fatalf("missing %q in %q", n, haystack)
		}
	}
}

func assertNotContains(t *testing.T, haystack string, needles ...string) {
	t.Helper()
	for _, n := range needles {
		if strings.Contains(haystack, n) {
			t.Fatalf("unexpected %q in %q", n, haystack)
		}
	}
}

func decodeResponse(t *testing.T, data []byte, target any) {
	t.Helper()
	if err := json.Unmarshal(data, target); err != nil {
		t.Fatalf("decode response: %v body=%s", err, string(data))
	}
}

func mustDecode[T any](t *testing.T, r *ut.ResponseRecorder, want int) T {
	t.Helper()
	mustStatus(t, r, want)
	var out T
	decodeResponse(t, r.Body.Bytes(), &out)
	return out
}

func assertAgentRuntimeErrorCode(t *testing.T, body []byte, want string) {
	t.Helper()
	var resp struct{ Error, Code string }
	decodeResponse(t, body, &resp)
	if resp.Code != want || resp.Error == "" {
		t.Fatalf("runtime error = %#v, want code %q body=%s", resp, want, body)
	}
}

func testRemoteAccess(t *testing.T) (*remoteAccessGate, *hertzserver.Hertz, *config.RemoteAccessConfig) {
	t.Helper()
	access := &config.RemoteAccessConfig{DataDir: t.TempDir(), AllowLANAccess: true, Username: "reader", PasswordHash: must(config.HashRemoteAccessPassword("secret"))(t)}
	gate := newRemoteAccessGate(func() config.RemoteAccessConfig { return *access }, "7789")
	h := hertzserver.Default()
	h.Use(gate.middleware)
	gate.registerRoutes(h)
	for _, p := range []string{"/", "/assets/app.js", "/api/private", "/api/terminal/sessions/one/attach"} {
		h.GET(p, func(_ context.Context, c *app.RequestContext) { c.String(200, "loaded") })
	}
	h.POST("/api/private", func(_ context.Context, c *app.RequestContext) { c.Status(204) })
	return gate, h, access
}

func remoteRequest(h *hertzserver.Hertz, method, path, body, cookie string, headers ...ut.Header) *ut.ResponseRecorder {
	headers = append(headers, ut.Header{Key: "X-Forwarded-For", Value: "192.168.1.8"}, ut.Header{Key: "Content-Type", Value: "application/json"}, ut.Header{Key: "Cookie", Value: cookie})
	return ut.PerformRequest(h.Engine, method, path, &ut.Body{Body: strings.NewReader(body), Len: len(body)}, headers...)
}
