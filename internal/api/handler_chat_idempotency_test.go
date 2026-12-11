package api

import (
	"net/http"
	"strings"
	"testing"
)

func TestLegacyForegroundChatEndpointsAreRemoved(t *testing.T) {
	application := newTestApplication(t)
	server := NewServer(application, "0")

	for _, test := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/chat"},
		{http.MethodGet, "/api/chat/stream"},
		{http.MethodGet, "/api/chat/active"},
		{http.MethodPost, "/api/chat/commands"},
		{http.MethodPost, "/api/chat/recovery"},
		{http.MethodPost, "/api/chat/context-analysis"},
		{http.MethodPost, "/api/chat/context-compaction"},
		{http.MethodDelete, "/api/chat/context-compaction/active"},
		{http.MethodGet, "/api/sessions"},
		{http.MethodGet, "/api/session/messages"},
		{http.MethodPost, "/api/command"},
	} {
		resp := performJSONRequest(t, server, test.method, test.path, nil)
		if resp.Code != http.StatusNotFound {
			t.Fatalf("legacy route %s %s status=%d, want 404 body=%s", test.method, test.path, resp.Code, resp.Body.String())
		}
	}
}

func TestChatRequiresCallerCommandIDBeforeStartingTask(t *testing.T) {
	application := newTestApplication(t)
	server := NewServer(application, "0")

	response := performJSONRequest(t, server, http.MethodPost, agentChatBasePath(application)+"/chat", map[string]any{
		"session_id": activeWritingSessionID(t, application), "message": "write",
	})
	if response.Code != http.StatusBadRequest {
		t.Fatalf("missing command_id status=%d body=%s", response.Code, response.Body.String())
	}
	body := response.Body.String()
	if !strings.Contains(body, "command_id") || !strings.Contains(body, "无法安全重试") || !strings.Contains(body, "safe request retries") {
		t.Fatalf("missing command_id response is not bilingual: %s", body)
	}
}

func TestContextCompactionEndpointsRequireRetryIdentity(t *testing.T) {
	application := newTestApplication(t)
	server := NewServer(application, "0")
	base := agentChatBasePath(application)
	sessionID := activeWritingSessionID(t, application)

	tests := []struct {
		name   string
		method string
		path   string
		body   any
	}{
		{name: "agent chat compact", method: http.MethodPost, path: base + "/chat/context-compaction", body: map[string]any{"session_id": sessionID}},
		{name: "agent chat remove", method: http.MethodDelete, path: base + "/chat/context-compaction/active?session_id=" + sessionID, body: nil},
		{name: "game compact", method: http.MethodPost, path: "/api/interactive/stories/story-1/context-compaction", body: map[string]any{"branch_id": "main"}},
		{name: "game remove", method: http.MethodDelete, path: "/api/interactive/stories/story-1/context-compaction/active?branch=main", body: nil},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			response := performJSONRequest(t, server, test.method, test.path, test.body)
			if response.Code != http.StatusBadRequest {
				t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
			}
			assertAgentRuntimeErrorCode(t, response.Body.Bytes(), "agent_runtime.invalid_command")
			body := response.Body.String()
			if !strings.Contains(body, "无法安全重试") || !strings.Contains(body, "safe retries") {
				t.Fatalf("retry identity error is not bilingual: %s", body)
			}
		})
	}

	removeResp := performJSONRequest(t, server, http.MethodDelete, base+"/chat/context-compaction/active?session_id="+sessionID+"&command_id=remove-empty-checkpoint", nil)
	if removeResp.Code != http.StatusOK {
		t.Fatalf("agent chat remove compaction status=%d body=%s", removeResp.Code, removeResp.Body.String())
	}
	var payload struct {
		Removed bool `json:"removed"`
	}
	decodeResponse(t, removeResp.Body.Bytes(), &payload)
	if payload.Removed {
		t.Fatalf("expected removed=false on fresh session, got %+v", payload)
	}
}
