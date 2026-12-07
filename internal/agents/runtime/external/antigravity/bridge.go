package antigravity

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"denova/internal/agents/runtime/external"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// bridgeServer owns one loopback HTTP listener for the lifetime of a Client.
// Antigravity CLI snapshots the first turn's mcpServers serverUrl and
// Authorization header inside its saved conversation store and reconnects to
// that endpoint on "--conversation" resumes instead of reading the new agent
// definition, while still re-running MCP initialize and tools/list per turn.
// Keeping one stable "/mcp/<routeID>" path and bearer token per conversation
// preserves host tools across resumed turns without retaining idle hosts.
type bridgeServer struct {
	baseURL string
	server  *http.Server
	onFail  func(*bridgeServer)

	mu       sync.Mutex
	closed   bool
	routes   map[string]*bridgeRoute
	sessions map[string]*bridgeRoute
}

type bridgeRoute struct {
	id        string
	token     string
	url       string
	sessionID string
	active    *toolBridge
}

// toolBridge belongs to one process attempt attached to a bridgeRoute.
// Antigravity does not publish a provider tool-use ID in MCP metadata.
// Session + JSON-RPC request ID identify a delivery here; repeated HTTP
// deliveries return the already settled outcome.
type toolBridge struct {
	owner         *bridgeServer
	route         *bridgeRoute
	url, token    string
	ctx           context.Context
	attemptCancel context.CancelFunc
	runCancel     context.CancelFunc
	mcp           *mcp.Server
	handler       http.Handler
	ready         chan struct{}
	readyOnce     sync.Once
	inFlight      sync.WaitGroup
	calls         *external.MCPCallTracker
}

func startBridgeServer(onFail func(*bridgeServer)) (*bridgeServer, error) {
	s := &bridgeServer{
		onFail:   onFail,
		routes:   map[string]*bridgeRoute{},
		sessions: map[string]*bridgeRoute{},
	}
	baseURL, server, err := external.ServeLoopbackHTTP(nil, "Antigravity", infrastructureTimeout, http.HandlerFunc(s.serveHTTP), s.fail)
	if err != nil {
		return nil, err
	}
	s.baseURL, s.server = baseURL, server
	return s, nil
}

func (s *bridgeServer) serveHTTP(w http.ResponseWriter, r *http.Request) {
	routeID, ok := strings.CutPrefix(r.URL.Path, "/mcp/")
	if !ok || routeID == "" || strings.Contains(routeID, "/") {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	s.mu.Lock()
	route := s.routes[routeID]
	var token string
	var active *toolBridge
	if route != nil {
		token = route.token
		active = route.active
	}
	authorized := route != nil && external.AuthorizeBearer(r, token)
	if authorized && active != nil {
		active.inFlight.Add(1)
	}
	s.mu.Unlock()
	if !authorized {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	if active == nil {
		// Fail closed between turns so stale deliveries can never reach a finished Host.
		http.Error(w, "Tool bridge is inactive", http.StatusServiceUnavailable)
		return
	}
	defer active.inFlight.Done()
	if active.ctx.Err() != nil {
		http.Error(w, "Tool bridge is inactive", http.StatusServiceUnavailable)
		return
	}
	reqCtx, stop := context.WithCancel(r.Context())
	defer stop()
	unlink := context.AfterFunc(active.ctx, stop)
	defer unlink()
	r = r.WithContext(reqCtx)
	if !external.InjectMCPRequestIDHeader(w, r) {
		return
	}
	active.handler.ServeHTTP(w, r)
}

func newToolBridge(ctx context.Context, tools []external.Tool, host external.Host, runCancel context.CancelFunc) (*toolBridge, error) {
	attemptCtx, attemptCancel := context.WithCancel(ctx)
	b := &toolBridge{
		ctx:           attemptCtx,
		attemptCancel: attemptCancel,
		runCancel:     runCancel,
		ready:         make(chan struct{}),
		calls:         external.NewMCPCallTracker(),
	}
	server, err := external.NewMCPToolServer(tools, func(tool external.Tool) mcp.ToolHandler {
		return func(callCtx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			select {
			case <-b.ready:
			case <-b.ctx.Done():
				return nil, b.ctx.Err()
			case <-callCtx.Done():
				return nil, callCtx.Err()
			}
			return b.calls.Do(b.ctx, callCtx, "Antigravity", tool.Name, req, b.runCancel, func(id string) (*mcp.CallToolResult, error) {
				callCtx, stop := context.WithCancel(callCtx)
				defer stop()
				unlink := context.AfterFunc(b.ctx, stop)
				defer unlink()
				value, err := host.CallTool(callCtx, external.ToolCall{ID: id, Name: tool.Name, Arguments: req.Params.Arguments})
				if err != nil {
					return nil, err
				}
				return external.MCPCallToolResult(value)
			})
		}
	})
	if err != nil {
		attemptCancel()
		return nil, err
	}
	b.mcp = server
	b.handler = mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return b.mcp }, nil)
	return b, nil
}

func (s *bridgeServer) attach(ctx context.Context, sessionID string, tools []external.Tool, host external.Host, runCancel context.CancelFunc) (*toolBridge, error) {
	b, err := newToolBridge(ctx, tools, host, runCancel)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		b.attemptCancel()
		return nil, errors.New("Antigravity connection is closed")
	}
	var route *bridgeRoute
	if sessionID != "" {
		route = s.sessions[sessionID]
		if route == nil {
			s.mu.Unlock()
			b.attemptCancel()
			return nil, fmt.Errorf("%w: Antigravity MCP bridge for conversation %s is no longer available", external.ErrSessionUnavailable, sessionID)
		}
		if route.active != nil {
			s.mu.Unlock()
			b.attemptCancel()
			return nil, fmt.Errorf("Antigravity MCP bridge for conversation %s is already active", sessionID)
		}
		route.active = b
	} else {
		id := rand.Text()
		route = &bridgeRoute{
			id:     id,
			token:  rand.Text(),
			url:    s.baseURL + "/mcp/" + id,
			active: b,
		}
		s.routes[id] = route
	}
	b.owner, b.route, b.url, b.token = s, route, route.url, route.token
	s.mu.Unlock()
	return b, nil
}

func (s *bridgeServer) releaseSession(sessionID string) {
	if sessionID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	route := s.sessions[sessionID]
	if route == nil {
		return
	}
	delete(s.sessions, sessionID)
	route.sessionID = ""
	if route.active == nil {
		delete(s.routes, route.id)
	}
}

func (s *bridgeServer) close() {
	s.shutdown(false)
}

func (s *bridgeServer) fail() {
	s.shutdown(true)
	if s.onFail != nil {
		s.onFail(s)
	}
}

func (s *bridgeServer) shutdown(cancelRuns bool) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	cancels := make([]context.CancelFunc, 0, len(s.routes))
	for _, route := range s.routes {
		if route.active != nil {
			cancels = append(cancels, route.active.attemptCancel)
			if cancelRuns && route.active.runCancel != nil {
				cancels = append(cancels, route.active.runCancel)
			}
			route.active = nil
		}
	}
	clear(s.routes)
	clear(s.sessions)
	s.mu.Unlock()
	for _, stop := range cancels {
		stop()
	}
	_ = s.server.Close()
}

func (b *toolBridge) markReady() {
	if b == nil {
		return
	}
	b.readyOnce.Do(func() { close(b.ready) })
}

func (b *toolBridge) bindSession(sessionID string) {
	if b == nil || b.owner == nil || b.route == nil || sessionID == "" {
		return
	}
	s := b.owner
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	if b.route.sessionID == sessionID && s.sessions[sessionID] == b.route {
		return
	}
	if b.route.sessionID != "" && s.sessions[b.route.sessionID] == b.route {
		delete(s.sessions, b.route.sessionID)
	}
	if prev := s.sessions[sessionID]; prev != nil && prev != b.route {
		prev.sessionID = ""
		if prev.active == nil {
			delete(s.routes, prev.id)
		}
	}
	b.route.sessionID = sessionID
	s.sessions[sessionID] = b.route
	s.routes[b.route.id] = b.route
}

func (b *toolBridge) close() error {
	if b == nil {
		return nil
	}
	if b.owner != nil && b.route != nil {
		b.owner.mu.Lock()
		if b.route.active == b {
			b.route.active = nil
		}
		if b.route.active == nil && b.route.sessionID == "" {
			delete(b.owner.routes, b.route.id)
		}
		b.owner.mu.Unlock()
	}
	b.calls.MarkClosed()
	b.attemptCancel()
	external.CloseMCPSessions(b.mcp)
	b.inFlight.Wait()
	return b.calls.Wait()
}

func (b *toolBridge) config() map[string]any {
	return map[string]any{"name": "denova", "serverUrl": b.url, "headers": map[string]string{"Authorization": "Bearer " + b.token}}
}
