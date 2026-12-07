package grok

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"

	"denova/internal/agents/runtime/external"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// toolBridge belongs to one headless attempt. Product tools are reached over
// streamable HTTP because the headless channel owns its built-in toolset; the
// model dispatches through use_tool to this server, which executes on Host.
// A repeated transport delivery returns the already settled outcome.
type toolBridge struct {
	url, token string
	server     *http.Server
	mcp        *mcp.Server
	calls      *external.MCPCallTracker
}

func startBridge(ctx context.Context, tools []external.Tool, host external.Host) (*toolBridge, error) {
	b := &toolBridge{token: rand.Text(), calls: external.NewMCPCallTracker()}
	server, err := external.NewMCPToolServer(tools, func(tool external.Tool) mcp.ToolHandler {
		return func(callCtx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return b.calls.Do(ctx, callCtx, "Grok", tool.Name, req, nil, func(id string) (*mcp.CallToolResult, error) {
				arguments := req.Params.Arguments
				if len(arguments) == 0 {
					arguments = json.RawMessage(`{}`)
				}
				value, err := host.CallTool(callCtx, external.ToolCall{ID: "grok-mcp:" + id, Name: tool.Name, Arguments: arguments})
				if err != nil {
					return nil, err
				}
				return external.MCPCallToolResult(value)
			})
		}
	})
	if err != nil {
		return nil, err
	}
	b.mcp = server
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return b.mcp }, nil)
	baseURL, httpServer, err := external.ServeLoopbackHTTP(ctx, "Grok", infrastructureTimeout, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp" || !external.AuthorizeBearer(r, b.token) {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		if !external.InjectMCPRequestIDHeader(w, r) {
			return
		}
		handler.ServeHTTP(w, r)
	}), nil)
	if err != nil {
		return nil, err
	}
	b.url, b.server = baseURL+"/mcp", httpServer
	return b, nil
}

func (b *toolBridge) close() error {
	b.calls.MarkClosed()
	_ = b.server.Close()
	external.CloseMCPSessions(b.mcp)
	return b.calls.Wait()
}

func (b *toolBridge) config() map[string]any {
	return map[string]any{"url": b.url, "headers": map[string]string{"Authorization": "Bearer " + b.token}}
}
