package external_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"denova/internal/agents/runtime/external"
	"denova/internal/agents/runtime/external/externaltest"

	agentschema "github.com/alfredxw/denova/agent/schema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMCPBridgeAuthSteerGateAndImageResult(t *testing.T) {
	img := externaltest.WriteImage(t, t.TempDir(), "out.png", 8, 8)
	host := &externaltest.RecordingHost{
		OnCall: func(_ context.Context, c external.ToolCall) (external.ToolResult, error) {
			if c.Name == "panic_tool" {
				panic("boom")
			}
			return external.ToolResult{Text: "done:" + c.ID, Success: true, Images: []agentschema.Attachment{img}}, nil
		},
	}
	tools := []external.Tool{
		{Name: "echo", Description: "Echo", Schema: json.RawMessage(`{"type":"object"}`)},
		{Name: "panic_tool", Description: "Panic", Schema: json.RawMessage(`{"type":"object"}`)},
	}
	bridge, err := external.StartMCPBridge(t.Context(), external.MCPBridgeConfig{
		Label: "test",
		CallID: func(req *mcp.CallToolRequest) string {
			id, _ := req.Params.Meta["claudecode/toolUseId"].(string)
			return id
		},
	}, tools, host)
	if err != nil {
		t.Fatal(err)
	}
	defer bridge.Close()

	resp, err := http.Post(bridge.URL, "application/json", strings.NewReader(`{}`))
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauth POST = %v, %v; want 401", resp, err)
	}
	_ = resp.Body.Close()

	res, err := externaltest.CallMCPTool(t.Context(), bridge.URL, bridge.Token, "echo", map[string]any{"x": 1}, mcp.Meta{"claudecode/toolUseId": "id-1"})
	if err != nil || res.IsError || len(res.Content) != 2 {
		t.Fatalf("CallMCPTool = %+v, %v; want text+image", res, err)
	}
	if !bridge.HoldToolsForSteer() {
		t.Fatal("HoldToolsForSteer failed while idle")
	}
	bridge.AcceptSteer(map[string]bool{"old-id": true})
	if sup, err := externaltest.CallMCPTool(t.Context(), bridge.URL, bridge.Token, "echo", map[string]any{}, mcp.Meta{"claudecode/toolUseId": "old-id"}); err != nil || !sup.IsError {
		t.Fatalf("superseded call = %+v, %v; want IsError", sup, err)
	}
	if _, err := externaltest.CallMCPTool(t.Context(), bridge.URL, bridge.Token, "panic_tool", map[string]any{}, mcp.Meta{"claudecode/toolUseId": "p-1"}); err == nil {
		t.Fatal("expected error from panicked tool")
	}
}

func TestMCPRouterStickyRoutesAndFailClosed(t *testing.T) {
	router, err := external.StartMCPRouter("test", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer router.Close()

	host := &externaltest.RecordingHost{}
	tools := []external.Tool{{Name: "ping", Description: "Ping", Schema: json.RawMessage(`{"type":"object"}`)}}
	lease1, err := router.Attach(t.Context(), "", tools, host, func() {})
	if err != nil {
		t.Fatal(err)
	}
	lease1.MarkReady()
	if res, err := externaltest.CallMCPTool(t.Context(), lease1.URL, lease1.Token, "ping", map[string]any{}, nil); err != nil || res.IsError {
		t.Fatalf("lease1 call = %+v, %v", res, err)
	}
	lease1.BindSession("sess-1")
	routeURL, routeToken := lease1.URL, lease1.Token
	_ = lease1.Close()

	req, _ := http.NewRequest(http.MethodPost, routeURL, strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+routeToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("inactive route status = %v, %v; want 503", resp, err)
	}
	_ = resp.Body.Close()

	lease2, err := router.Attach(t.Context(), "sess-1", tools, host, func() {})
	if err != nil || lease2.URL != routeURL || lease2.Token != routeToken {
		t.Fatalf("resumed lease = %+v, %v; want same URL/token", lease2, err)
	}
	lease2.MarkReady()
	if res, err := externaltest.CallMCPTool(t.Context(), lease2.URL, lease2.Token, "ping", map[string]any{}, nil); err != nil || res.IsError {
		t.Fatalf("lease2 call = %+v, %v", res, err)
	}
	_ = lease2.Close()

	router.ReleaseSession("sess-1")
	if _, err := router.Attach(t.Context(), "sess-1", tools, host, func() {}); !errors.Is(err, external.ErrSessionUnavailable) {
		t.Fatalf("released session attach err = %v; want ErrSessionUnavailable", err)
	}
}
