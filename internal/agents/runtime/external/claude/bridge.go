package claude

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"

	"denova/internal/agents/runtime/external"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// toolBridge is private to one accepted attempt. Its bearer credential and URL
// exist only in the disposable launch directory, never in a Project journal.
type toolBridge struct {
	url, token string
	server     *http.Server
	mcp        *mcp.Server
	mu         sync.Mutex
	closed     bool
	workers    sync.WaitGroup
	active     int
	steering   chan struct{}
	superseded map[string]bool
	err        error
}

// Hold new callbacks until the accepted guidance is in the product journal.
// A running tool can own a pending question or a mutation and uses the product
// interrupt path so its cancellation and recovery stay paired.
func (b *toolBridge) holdToolsForSteer() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.active != 0 {
		return false
	}
	b.steering = make(chan struct{})
	return true
}

func (b *toolBridge) acceptSteer(previousCalls map[string]bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.superseded == nil {
		b.superseded = make(map[string]bool, len(previousCalls))
	}
	for id := range previousCalls {
		b.superseded[id] = true
	}
	close(b.steering)
	b.steering = nil
}

func (b *toolBridge) admitTool(ctx context.Context, id string) bool {
	for {
		b.mu.Lock()
		if b.closed || ctx.Err() != nil || b.superseded[id] {
			b.mu.Unlock()
			return false
		}
		gate := b.steering
		if gate == nil {
			b.active++
			b.workers.Add(1)
			b.mu.Unlock()
			return true
		}
		b.mu.Unlock()
		select {
		case <-ctx.Done():
			return false
		case <-gate:
		}
	}
}

func startBridge(ctx context.Context, tools []external.Tool, host external.Host, cancel context.CancelFunc) (*toolBridge, error) {
	b := &toolBridge{token: rand.Text()}
	server, err := external.NewMCPToolServer(tools, func(tool external.Tool) mcp.ToolHandler {
		return func(callCtx context.Context, req *mcp.CallToolRequest) (result *mcp.CallToolResult, err error) {
			// Claude supplies the model's tool-use ID in MCP metadata. Unlike
			// transport request IDs it survives an MCP reconnect, so a retried
			// delivery cannot repeat an already committed business effect.
			id, _ := req.Params.Meta["claudecode/toolUseId"].(string)
			callCtx, stop := context.WithCancel(callCtx)
			defer stop()
			unlink := context.AfterFunc(ctx, stop)
			defer unlink()
			if !b.admitTool(callCtx, id) {
				return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "Tool call was superseded or cancelled."}}}, nil
			}
			defer func() {
				b.mu.Lock()
				b.active--
				if value := recover(); value != nil {
					slog.ErrorContext(ctx, "[external-runtime] Claude host tool panicked", "tool", tool.Name, "panic", value)
					err = errors.New("host tool panicked")
				}
				if err != nil {
					b.err = errors.Join(b.err, err)
					cancel()
				}
				b.mu.Unlock()
				b.workers.Done()
			}()
			if id == "" {
				return nil, errors.New("host tool request lacks identity")
			}
			value, err := host.CallTool(callCtx, external.ToolCall{ID: id, Name: tool.Name, Arguments: req.Params.Arguments})
			if err != nil {
				return nil, err
			}
			return external.MCPCallToolResult(value)
		}
	})
	if err != nil {
		return nil, err
	}
	b.mcp = server
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return b.mcp }, nil)
	baseURL, httpServer, err := external.ServeLoopbackHTTP(ctx, "[external-runtime] Claude", infrastructureTimeout, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp" || !external.AuthorizeBearer(r, b.token) {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, external.MaxMCPRequestBytes)
		handler.ServeHTTP(w, r)
	}), cancel)
	if err != nil {
		return nil, err
	}
	b.url, b.server = baseURL+"/mcp", httpServer
	return b, nil
}

func (b *toolBridge) close() error {
	b.mu.Lock()
	b.closed = true
	b.mu.Unlock()
	_ = b.server.Close()
	external.CloseMCPSessions(b.mcp)
	b.workers.Wait()
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.err
}

func (b *toolBridge) config() []byte {
	body, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{"denova": map[string]any{"type": "http", "url": b.url, "headers": map[string]string{"Authorization": fmt.Sprintf("Bearer %s", b.token)}}}})
	return body
}
