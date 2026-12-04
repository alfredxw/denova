package antigravity

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"denova/internal/agents/runtime/external"

	agentschema "github.com/alfredxw/denova/agent/schema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestBridgeReplayIdentityBindsPayload(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	server, err := startBridgeServer(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer server.close()
	host := &testHost{}
	bridge, err := server.attach(ctx, "", []external.Tool{
		{Name: "record", Schema: json.RawMessage(`{"type":"object"}`)},
		{Name: "other", Schema: json.RawMessage(`{"type":"object"}`)},
	}, host, cancel)
	if err != nil {
		t.Fatal(err)
	}
	defer bridge.close()
	bridge.markReady()
	client := &http.Client{Timeout: 2 * time.Second}
	sessionID := ""
	post := func(body string, authorized bool) (string, int) {
		t.Helper()
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, bridge.url, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Accept", "application/json, text/event-stream")
		request.Header.Set("MCP-Protocol-Version", "2025-03-26")
		if sessionID != "" {
			request.Header.Set("Mcp-Session-Id", sessionID)
		}
		if authorized {
			request.Header.Set("Authorization", "Bearer "+bridge.token)
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if id := response.Header.Get("Mcp-Session-Id"); id != "" {
			sessionID = id
		}
		data, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		return string(data), response.StatusCode
	}
	if _, status := post(`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"fixture","version":"1"}}}`, false); status != http.StatusUnauthorized {
		t.Fatal("unauthorized client reached the host bridge")
	}
	if body, status := post(`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"fixture","version":"1"}}}`, true); status != http.StatusOK || sessionID == "" {
		t.Fatalf("initialize: %d %s", status, body)
	}
	post(`{"jsonrpc":"2.0","method":"notifications/initialized"}`, true)
	request := `{"jsonrpc":"2.0","id":"same","method":"tools/call","params":{"name":"record","arguments":{"value":"one"}}}`
	for range 2 {
		body, status := post(request, true)
		if status != http.StatusOK || !strings.Contains(body, "Committed product outcome") {
			t.Fatalf("tool result: %d %s", status, body)
		}
	}
	for _, changed := range []string{
		`{"jsonrpc":"2.0","id":"same","method":"tools/call","params":{"name":"record","arguments":{"value":"two"}}}`,
		`{"jsonrpc":"2.0","id":"same","method":"tools/call","params":{"name":"other","arguments":{"value":"one"}}}`,
	} {
		body, _ := post(changed, true)
		if !strings.Contains(body, "different payload") {
			t.Fatalf("request identity collision accepted: %s", body)
		}
	}
	if len(host.calls) != 1 {
		t.Fatalf("replayed deliveries repeated effects: %#v", host.calls)
	}
}

// A product tool that returns an image must reach the CLI as MCP image content
// rather than failing the whole turn.
func TestBridgeReturnsImageToolResults(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	attachment := referenceAttachment(t)
	host := &testHost{onCall: func(context.Context, external.ToolCall) (external.ToolResult, error) {
		return external.ToolResult{Text: "Generated", Success: true, Images: []agentschema.Attachment{attachment}}, nil
	}}
	server, err := startBridgeServer(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer server.close()
	bridge, err := server.attach(ctx, "", []external.Tool{{Name: "record", Schema: json.RawMessage(`{"type":"object"}`)}}, host, cancel)
	if err != nil {
		t.Fatal(err)
	}
	defer bridge.close()
	bridge.markReady()
	client := &http.Client{Timeout: 2 * time.Second}
	sessionID := ""
	post := func(body string) string {
		t.Helper()
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, bridge.url, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Accept", "application/json, text/event-stream")
		request.Header.Set("MCP-Protocol-Version", "2025-03-26")
		request.Header.Set("Authorization", "Bearer "+bridge.token)
		if sessionID != "" {
			request.Header.Set("Mcp-Session-Id", sessionID)
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if id := response.Header.Get("Mcp-Session-Id"); id != "" {
			sessionID = id
		}
		data, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	if body := post(`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"fixture","version":"1"}}}`); sessionID == "" {
		t.Fatalf("initialize did not establish a session: %s", body)
	}
	post(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	body := post(`{"jsonrpc":"2.0","id":"img","method":"tools/call","params":{"name":"record","arguments":{}}}`)
	if !strings.Contains(body, `"type":"image"`) || !strings.Contains(body, `"mimeType":"image/png"`) {
		t.Fatalf("image tool result was not mirrored: %s", body)
	}
}

// Antigravity snapshots the first turn's MCP serverUrl and Authorization header
// inside its saved conversation store. A resumed turn must keep serving that
// exact route and bearer token with the new turn's tools and host, fail closed
// while idle between turns, and return ErrSessionUnavailable once released.
func TestBridgeReusesRouteAcrossResumedTurnsAndFailsClosedBetweenTurns(t *testing.T) {
	server, err := startBridgeServer(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer server.close()

	ctx := t.Context()
	if _, err := server.attach(ctx, "missing-session", []external.Tool{{Name: "record", Schema: json.RawMessage(`{"type":"object"}`)}}, &testHost{}, nil); !errors.Is(err, external.ErrSessionUnavailable) {
		t.Fatalf("missing session attach: %v", err)
	}

	host1 := &testHost{}
	turn1, err := server.attach(ctx, "", []external.Tool{{Name: "record", Schema: json.RawMessage(`{"type":"object"}`)}}, host1, nil)
	if err != nil {
		t.Fatal(err)
	}
	turn1.markReady()
	savedURL, savedToken := turn1.url, turn1.token

	callCtx, callCancel := context.WithTimeout(ctx, 2*time.Second)
	defer callCancel()
	client1 := mcp.NewClient(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
	session1, err := client1.Connect(callCtx, &mcp.StreamableClientTransport{
		Endpoint:   savedURL,
		HTTPClient: &http.Client{Transport: bearerTransport{"Bearer " + savedToken}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session1.Close()
	if _, err := session1.CallTool(callCtx, &mcp.CallToolParams{Name: "record", Arguments: map[string]any{"turn": 1}}); err != nil {
		t.Fatal(err)
	}
	turn1.bindSession("conv-1")
	// Closing turn1 must terminate active SSE streams promptly without closing server.
	if err := turn1.close(); err != nil {
		t.Fatal(err)
	}

	httpClient := &http.Client{Timeout: 2 * time.Second}
	probe := func(auth string) int {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, savedURL, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
		if err != nil {
			t.Fatal(err)
		}
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}
	if status := probe("Bearer wrong"); status != http.StatusUnauthorized {
		t.Fatalf("wrong token while idle: got %d want %d", status, http.StatusUnauthorized)
	}
	if status := probe("Bearer " + savedToken); status != http.StatusServiceUnavailable {
		t.Fatalf("valid token while idle: got %d want %d", status, http.StatusServiceUnavailable)
	}

	host2 := &testHost{}
	turn2, err := server.attach(ctx, "conv-1", []external.Tool{{Name: "edit", Schema: json.RawMessage(`{"type":"object"}`)}}, host2, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer turn2.close()
	if turn2.url != savedURL || turn2.token != savedToken {
		t.Fatalf("resumed route changed: got (%s, %s) want (%s, %s)", turn2.url, turn2.token, savedURL, savedToken)
	}
	if _, err := server.attach(ctx, "conv-1", []external.Tool{{Name: "edit", Schema: json.RawMessage(`{"type":"object"}`)}}, &testHost{}, nil); err == nil {
		t.Fatal("concurrent attach to an active conversation route was accepted")
	}
	turn2.markReady()

	client2 := mcp.NewClient(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
	session2, err := client2.Connect(callCtx, &mcp.StreamableClientTransport{
		Endpoint:   savedURL,
		HTTPClient: &http.Client{Transport: bearerTransport{"Bearer " + savedToken}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session2.Close()
	listed, err := session2.ListTools(callCtx, nil)
	if err != nil || len(listed.Tools) != 1 || listed.Tools[0].Name != "edit" {
		t.Fatalf("resumed tool catalog: %#v %v", listed, err)
	}
	if _, err := session2.CallTool(callCtx, &mcp.CallToolParams{Name: "edit", Arguments: map[string]any{"turn": 2}}); err != nil {
		t.Fatal(err)
	}
	if len(host1.calls) != 1 || len(host2.calls) != 1 || host2.calls[0].Name != "edit" {
		t.Fatalf("host call routing: host1=%#v host2=%#v", host1.calls, host2.calls)
	}
	if err := turn2.close(); err != nil {
		t.Fatal(err)
	}

	server.releaseSession("conv-1")
	if status := probe("Bearer " + savedToken); status != http.StatusUnauthorized {
		t.Fatalf("released route status: got %d want %d", status, http.StatusUnauthorized)
	}
	if _, err := server.attach(ctx, "conv-1", []external.Tool{{Name: "edit", Schema: json.RawMessage(`{"type":"object"}`)}}, &testHost{}, nil); !errors.Is(err, external.ErrSessionUnavailable) {
		t.Fatalf("released session attach: %v", err)
	}
}

func TestBridgeRemovesUnboundRouteOnClose(t *testing.T) {
	server, err := startBridgeServer(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer server.close()
	turn, err := server.attach(t.Context(), "", []external.Tool{{Name: "record", Schema: json.RawMessage(`{"type":"object"}`)}}, &testHost{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := turn.close(); err != nil {
		t.Fatal(err)
	}
	server.mu.Lock()
	routes, sessions := len(server.routes), len(server.sessions)
	server.mu.Unlock()
	if routes != 0 || sessions != 0 {
		t.Fatalf("unbound route leaked: routes=%d sessions=%d", routes, sessions)
	}
}
