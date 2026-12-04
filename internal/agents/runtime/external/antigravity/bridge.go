package antigravity

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"

	"denova/internal/agents/runtime/external"

	agentschema "github.com/alfredxw/denova/agent/schema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type toolResult struct {
	done   chan struct{}
	result *mcp.CallToolResult
	err    error
	name   string
	args   json.RawMessage
}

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

	mu      sync.Mutex
	closed  bool
	workers sync.WaitGroup
	results map[string]*toolResult
	err     error
}

func startBridgeServer(onFail func(*bridgeServer)) (*bridgeServer, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	s := &bridgeServer{
		baseURL:  "http://" + listener.Addr().String(),
		onFail:   onFail,
		routes:   map[string]*bridgeRoute{},
		sessions: map[string]*bridgeRoute{},
	}
	s.server = &http.Server{
		ReadHeaderTimeout: infrastructureTimeout,
		Handler:           http.HandlerFunc(s.serveHTTP),
	}
	go func() {
		defer func() {
			if value := recover(); value != nil {
				slog.Error("Antigravity tool server panicked", "panic", value)
				s.fail()
			}
		}()
		if err := s.server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("Antigravity tool server failed", "error", err)
			s.fail()
		}
	}()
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
	authorized := route != nil && subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) == 1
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
	if r.Method == http.MethodPost {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 5<<20))
		if err != nil {
			http.Error(w, "Invalid MCP request", http.StatusBadRequest)
			return
		}
		var envelope struct {
			ID json.RawMessage `json:"id"`
		}
		if err := json.Unmarshal(body, &envelope); err != nil {
			http.Error(w, "Invalid MCP request", http.StatusBadRequest)
			return
		}
		r.Header.Set("X-Denova-Request-ID", string(envelope.ID))
		r.Body = io.NopCloser(bytes.NewReader(body))
	}
	active.handler.ServeHTTP(w, r)
}

func newToolBridge(ctx context.Context, tools []external.Tool, host external.Host, runCancel context.CancelFunc) (*toolBridge, error) {
	attemptCtx, attemptCancel := context.WithCancel(ctx)
	b := &toolBridge{
		ctx:           attemptCtx,
		attemptCancel: attemptCancel,
		runCancel:     runCancel,
		mcp:           mcp.NewServer(&mcp.Implementation{Name: "denova", Version: "1"}, nil),
		ready:         make(chan struct{}),
		results:       map[string]*toolResult{},
	}
	names := map[string]bool{}
	for _, tool := range tools {
		if tool.Name == "" || names[tool.Name] || !json.Valid(tool.Schema) {
			attemptCancel()
			return nil, errors.New("invalid or duplicate host tool definition")
		}
		names[tool.Name] = true
		b.mcp.AddTool(&mcp.Tool{Name: tool.Name, Description: tool.Description, InputSchema: tool.Schema}, func(callCtx context.Context, req *mcp.CallToolRequest) (result *mcp.CallToolResult, err error) {
			select {
			case <-b.ready:
			case <-b.ctx.Done():
				return nil, b.ctx.Err()
			case <-callCtx.Done():
				return nil, callCtx.Err()
			}
			if req.Extra == nil || req.Extra.Header.Get("X-Denova-Request-ID") == "" {
				return nil, errors.New("Antigravity host tool request lacks identity")
			}
			id := req.Session.ID() + ":" + req.Extra.Header.Get("X-Denova-Request-ID")
			b.mu.Lock()
			if b.closed {
				b.mu.Unlock()
				return nil, errors.New("tool bridge is closed")
			}
			if prior := b.results[id]; prior != nil {
				b.mu.Unlock()
				if prior.name != tool.Name || !bytes.Equal(prior.args, req.Params.Arguments) {
					return nil, errors.New("Antigravity reused a tool request identity with a different payload")
				}
				select {
				case <-prior.done:
					return prior.result, prior.err
				case <-callCtx.Done():
					return nil, callCtx.Err()
				}
			}
			settled := &toolResult{done: make(chan struct{}), name: tool.Name, args: bytes.Clone(req.Params.Arguments)}
			b.results[id] = settled
			b.workers.Add(1)
			b.mu.Unlock()
			defer b.workers.Done()
			defer func() {
				if value := recover(); value != nil {
					slog.ErrorContext(b.ctx, "Antigravity host tool panicked", "tool", tool.Name, "panic", value)
					err = errors.New("host tool panicked")
				}
				b.mu.Lock()
				settled.result, settled.err = result, err
				close(settled.done)
				b.err = errors.Join(b.err, err)
				b.mu.Unlock()
				if err != nil && b.runCancel != nil {
					b.runCancel()
				}
			}()
			callCtx, stop := context.WithCancel(callCtx)
			defer stop()
			unlink := context.AfterFunc(b.ctx, stop)
			defer unlink()
			value, err := host.CallTool(callCtx, external.ToolCall{ID: id, Name: tool.Name, Arguments: req.Params.Arguments})
			if err != nil {
				return nil, err
			}
			result = &mcp.CallToolResult{IsError: !value.Success, Content: []mcp.Content{&mcp.TextContent{Text: value.Text}}}
			for _, attachment := range value.Images {
				data, err := agentschema.ReadAttachmentImage(attachment)
				if err != nil {
					return nil, err
				}
				result.Content = append(result.Content, &mcp.ImageContent{Data: data, MIMEType: attachment.MediaType})
			}
			return result, nil
		})
	}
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
	b.mu.Lock()
	b.closed = true
	b.mu.Unlock()
	b.attemptCancel()
	for session := range b.mcp.Sessions() {
		_ = session.Close()
	}
	b.inFlight.Wait()
	b.workers.Wait()
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.err
}

func (b *toolBridge) config() map[string]any {
	return map[string]any{"name": "denova", "serverUrl": b.url, "headers": map[string]string{"Authorization": "Bearer " + b.token}}
}
