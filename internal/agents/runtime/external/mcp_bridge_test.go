package external_test

import (
	"context"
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
	bridge := externaltest.MustV(external.StartMCPBridge(t.Context(), external.MCPBridgeConfig{
		Label: "test", CallID: func(req *mcp.CallToolRequest) string {
			id, _ := req.Params.Meta["claudecode/toolUseId"].(string)
			return id
		},
	}, externaltest.StdTools("echo", "panic_tool"), host))(t)
	defer bridge.Close()

	resp := externaltest.MustV(http.Post(bridge.URL, "application/json", strings.NewReader(`{}`)))(t)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauth POST = %d; want 401", resp.StatusCode)
	}
	if res := externaltest.MustV(externaltest.CallMCPTool(t.Context(), bridge.URL, bridge.Token, "echo", map[string]any{"x": 1}, mcp.Meta{"claudecode/toolUseId": "id-1"}))(t); res.IsError || len(res.Content) != 2 {
		t.Fatalf("CallMCPTool = %+v; want text+image", res)
	}
	if !bridge.HoldToolsForSteer() {
		t.Fatal("HoldToolsForSteer failed while idle")
	}
	bridge.AcceptSteer(map[string]bool{"old-id": true})
	if sup := externaltest.MustV(externaltest.CallMCPTool(t.Context(), bridge.URL, bridge.Token, "echo", map[string]any{}, mcp.Meta{"claudecode/toolUseId": "old-id"}))(t); !sup.IsError {
		t.Fatalf("superseded call = %+v; want IsError", sup)
	}
	if _, err := externaltest.CallMCPTool(t.Context(), bridge.URL, bridge.Token, "panic_tool", map[string]any{}, mcp.Meta{"claudecode/toolUseId": "p-1"}); err == nil {
		t.Fatal("expected error from panicked tool")
	}
}

func TestMCPRouterStickyRoutesAndFailClosed(t *testing.T) {
	router := externaltest.MustV(external.StartMCPRouter("test", nil))(t)
	defer router.Close()
	host, tools := &externaltest.RecordingHost{}, externaltest.StdTools("ping")
	lease1 := externaltest.MustV(router.Attach(t.Context(), "", tools, host, func() {}))(t)
	lease1.MarkReady()
	if res := externaltest.MustV(externaltest.CallMCPTool(t.Context(), lease1.URL, lease1.Token, "ping", map[string]any{}, nil))(t); res.IsError {
		t.Fatalf("lease1 call = %+v", res)
	}
	lease1.BindSession("sess-1")
	routeURL, routeToken := lease1.URL, lease1.Token
	_ = lease1.Close()

	req, _ := http.NewRequest(http.MethodPost, routeURL, strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+routeToken)
	resp := externaltest.MustV(http.DefaultClient.Do(req))(t)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("inactive route status = %d; want 503", resp.StatusCode)
	}
	lease2 := externaltest.MustV(router.Attach(t.Context(), "sess-1", tools, host, func() {}))(t)
	if lease2.URL != routeURL || lease2.Token != routeToken {
		t.Fatalf("resumed lease = %+v; want same URL/token", lease2)
	}
	lease2.MarkReady()
	if res := externaltest.MustV(externaltest.CallMCPTool(t.Context(), lease2.URL, lease2.Token, "ping", map[string]any{}, nil))(t); res.IsError {
		t.Fatalf("lease2 call = %+v", res)
	}
	_ = lease2.Close()

	router.ReleaseSession("sess-1")
	if _, err := router.Attach(t.Context(), "sess-1", tools, host, func() {}); !errors.Is(err, external.ErrSessionUnavailable) {
		t.Fatalf("released session attach err = %v", err)
	}
}
