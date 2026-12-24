package external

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

	agentschema "github.com/alfredxw/denova/agent/schema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const maxMCPRequestBytes = 5 << 20

// MCPBridgeConfig configures a loopback MCP bridge.
type MCPBridgeConfig struct {
	Label, IDPrefix string
	CallID          func(*mcp.CallToolRequest) string
	OnError         func()
}

// MCPBridge serves host tools over loopback Streamable HTTP for a single attempt.
type MCPBridge struct {
	URL, Token string
	server     *http.Server
	mcp        *mcp.Server
	handler    http.Handler
	ctx        context.Context
	cancel     context.CancelFunc
	ready      chan struct{}
	readyOnce  sync.Once
	mu         sync.Mutex
	closed     bool
	workers    sync.WaitGroup
	active     int
	steering   chan struct{}
	superseded map[string]bool
	err        error
}

func newMCPBridge(ctx context.Context, cfg MCPBridgeConfig, tools []Tool, host Host, gatedReady bool) (*MCPBridge, error) {
	if err := ValidateTools(tools); err != nil {
		return nil, err
	}
	bctx, cancel := context.WithCancel(ctx)
	b := &MCPBridge{Token: rand.Text(), ctx: bctx, cancel: cancel, mcp: mcp.NewServer(&mcp.Implementation{Name: "denova", Version: "1"}, nil)}
	if gatedReady {
		b.ready = make(chan struct{})
	}
	for _, tool := range tools {
		b.mcp.AddTool(&mcp.Tool{Name: tool.Name, Description: tool.Description, InputSchema: tool.Schema}, func(callCtx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return b.handleTool(callCtx, cfg, tool, host, req)
		})
	}
	b.handler = mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return b.mcp }, nil)
	return b, nil
}

func (b *MCPBridge) handleTool(callCtx context.Context, cfg MCPBridgeConfig, tool Tool, host Host, req *mcp.CallToolRequest) (res *mcp.CallToolResult, err error) {
	if b.ready != nil {
		select {
		case <-b.ready:
		case <-b.ctx.Done():
			return nil, b.ctx.Err()
		case <-callCtx.Done():
			return nil, callCtx.Err()
		}
	}
	var id string
	if cfg.CallID != nil {
		id = cfg.CallID(req)
		if !b.admit(callCtx, id, true) {
			return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "Tool call was superseded or cancelled."}}}, nil
		}
	} else {
		if req.Extra == nil || req.Extra.Header.Get("X-Denova-Request-ID") == "" {
			return nil, errors.New(cfg.Label + " host tool request lacks identity")
		}
		id = req.Session.ID() + ":" + req.Extra.Header.Get("X-Denova-Request-ID")
		if !b.admit(callCtx, id, false) {
			return nil, errors.New("tool bridge is closed")
		}
	}
	defer func() {
		if v := recover(); v != nil {
			slog.ErrorContext(b.ctx, cfg.Label+" host tool panicked", "tool", tool.Name, "panic", v)
			err = errors.New("host tool panicked")
		}
		b.mu.Lock()
		if cfg.CallID != nil {
			b.active--
		}
		b.err = errors.Join(b.err, err)
		b.mu.Unlock()
		if err != nil && cfg.OnError != nil {
			cfg.OnError()
		}
		b.workers.Done()
	}()
	if id == "" {
		return nil, errors.New("host tool request lacks identity")
	}
	runCtx, stop := context.WithCancel(callCtx)
	defer stop()
	defer context.AfterFunc(b.ctx, stop)()
	args := req.Params.Arguments
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	v, err := host.CallTool(runCtx, ToolCall{ID: cfg.IDPrefix + id, Name: tool.Name, Arguments: args})
	if err != nil {
		return nil, err
	}
	out := &mcp.CallToolResult{IsError: !v.Success, Content: []mcp.Content{&mcp.TextContent{Text: v.Text}}}
	for _, att := range v.Images {
		data, err := agentschema.ReadAttachmentImage(att)
		if err != nil {
			return nil, err
		}
		out.Content = append(out.Content, &mcp.ImageContent{Data: data, MIMEType: att.MediaType})
	}
	return out, nil
}

func (b *MCPBridge) admit(callCtx context.Context, id string, gated bool) bool {
	for {
		b.mu.Lock()
		if b.closed || (gated && (callCtx.Err() != nil || b.ctx.Err() != nil || b.superseded[id])) {
			b.mu.Unlock()
			return false
		}
		gate := b.steering
		if !gated || gate == nil {
			if gated {
				b.active++
			}
			b.workers.Add(1)
			b.mu.Unlock()
			return true
		}
		b.mu.Unlock()
		select {
		case <-callCtx.Done():
			return false
		case <-b.ctx.Done():
			return false
		case <-gate:
		}
	}
}

func StartMCPBridge(ctx context.Context, cfg MCPBridgeConfig, tools []Tool, host Host) (*MCPBridge, error) {
	b, err := newMCPBridge(ctx, cfg, tools, host, false)
	if err != nil {
		return nil, err
	}
	baseURL, httpSrv, err := serveLoopbackHTTP(ctx, cfg.Label, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp" || !bearerMatch(r, b.Token) {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		serveMCPHTTP(w, r, b.handler, cfg.CallID == nil)
	}), cfg.OnError)
	if err != nil {
		b.cancel()
		return nil, err
	}
	b.URL, b.server = baseURL+"/mcp", httpSrv
	return b, nil
}

func (b *MCPBridge) HoldToolsForSteer() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.active != 0 {
		return false
	}
	b.steering = make(chan struct{})
	return true
}

func (b *MCPBridge) AcceptSteer(previousCalls map[string]bool) {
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

func (b *MCPBridge) Close() error {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	b.closed = true
	b.mu.Unlock()
	b.cancel()
	if b.server != nil {
		_ = b.server.Close()
	}
	for s := range b.mcp.Sessions() {
		_ = s.Close()
	}
	b.workers.Wait()
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.err
}

// MCPRouter owns one persistent loopback server with sticky "/mcp/<routeID>" routes.
type MCPRouter struct {
	label, baseURL   string
	server           *http.Server
	onFail           func(*MCPRouter)
	mu               sync.Mutex
	closed           bool
	routes, sessions map[string]*mcpRoute
}

type mcpRoute struct {
	id, token, url, sessionID string
	active                    *MCPRouteLease
}

type MCPRouteLease struct {
	URL, Token string
	owner      *MCPRouter
	route      *mcpRoute
	runCancel  context.CancelFunc
	bridge     *MCPBridge
}

func StartMCPRouter(label string, onFail func(*MCPRouter)) (*MCPRouter, error) {
	r := &MCPRouter{label: label, onFail: onFail, routes: map[string]*mcpRoute{}, sessions: map[string]*mcpRoute{}}
	var err error
	if r.baseURL, r.server, err = serveLoopbackHTTP(nil, label, http.HandlerFunc(r.serveHTTP), r.fail); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *MCPRouter) serveHTTP(w http.ResponseWriter, req *http.Request) {
	routeID, ok := strings.CutPrefix(req.URL.Path, "/mcp/")
	if !ok || routeID == "" || strings.Contains(routeID, "/") {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	r.mu.Lock()
	route := r.routes[routeID]
	auth := route != nil && bearerMatch(req, route.token)
	var active *MCPBridge
	if auth && route.active != nil {
		active = route.active.bridge
		active.workers.Add(1)
	}
	r.mu.Unlock()
	if !auth {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	if active == nil {
		http.Error(w, "Tool bridge is inactive", http.StatusServiceUnavailable)
		return
	}
	defer active.workers.Done()
	if active.ctx.Err() != nil {
		http.Error(w, "Tool bridge is inactive", http.StatusServiceUnavailable)
		return
	}
	reqCtx, stop := context.WithCancel(req.Context())
	defer stop()
	defer context.AfterFunc(active.ctx, stop)()
	serveMCPHTTP(w, req.WithContext(reqCtx), active.handler, true)
}

func (r *MCPRouter) Attach(ctx context.Context, sessionID string, tools []Tool, host Host, runCancel context.CancelFunc) (_ *MCPRouteLease, err error) {
	bridge, err := newMCPBridge(ctx, MCPBridgeConfig{Label: r.label, OnError: runCancel}, tools, host, true)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			bridge.cancel()
		}
	}()
	lease := &MCPRouteLease{owner: r, runCancel: runCancel, bridge: bridge}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil, errors.New(r.label + " connection is closed")
	}
	var route *mcpRoute
	if sessionID != "" {
		if route = r.sessions[sessionID]; route == nil {
			return nil, fmt.Errorf("%w: %s MCP bridge for conversation %s is no longer available", ErrSessionUnavailable, r.label, sessionID)
		}
		if route.active != nil {
			return nil, fmt.Errorf("%s MCP bridge for conversation %s is already active", r.label, sessionID)
		}
		route.active = lease
	} else {
		id := rand.Text()
		route = &mcpRoute{id: id, token: rand.Text(), url: r.baseURL + "/mcp/" + id, active: lease}
		r.routes[id] = route
	}
	lease.route, lease.URL, lease.Token = route, route.url, route.token
	return lease, nil
}

func (r *MCPRouter) prune(route *mcpRoute) {
	if route.active == nil && route.sessionID == "" {
		delete(r.routes, route.id)
	}
}

func (r *MCPRouter) ReleaseSession(sessionID string) {
	if r == nil || sessionID == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if route := r.sessions[sessionID]; route != nil {
		delete(r.sessions, sessionID)
		route.sessionID = ""
		r.prune(route)
	}
}

func (r *MCPRouter) Close() { r.shutdown(false) }
func (r *MCPRouter) fail() {
	r.shutdown(true)
	if r.onFail != nil {
		r.onFail(r)
	}
}

func (r *MCPRouter) shutdown(cancelRuns bool) {
	if r == nil {
		return
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	var cancels []context.CancelFunc
	for _, route := range r.routes {
		if route.active != nil {
			cancels = append(cancels, route.active.bridge.cancel)
			if cancelRuns && route.active.runCancel != nil {
				cancels = append(cancels, route.active.runCancel)
			}
			route.active = nil
		}
	}
	clear(r.routes)
	clear(r.sessions)
	r.mu.Unlock()
	for _, stop := range cancels {
		stop()
	}
	_ = r.server.Close()
}

func (l *MCPRouteLease) MarkReady() {
	if l != nil && l.bridge.ready != nil {
		l.bridge.readyOnce.Do(func() { close(l.bridge.ready) })
	}
}

func (l *MCPRouteLease) BindSession(sessionID string) {
	if l == nil || l.owner == nil || l.route == nil || sessionID == "" {
		return
	}
	r := l.owner
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || (l.route.sessionID == sessionID && r.sessions[sessionID] == l.route) {
		return
	}
	if l.route.sessionID != "" && r.sessions[l.route.sessionID] == l.route {
		delete(r.sessions, l.route.sessionID)
	}
	if prev := r.sessions[sessionID]; prev != nil && prev != l.route {
		prev.sessionID = ""
		r.prune(prev)
	}
	l.route.sessionID, r.sessions[sessionID], r.routes[l.route.id] = sessionID, l.route, l.route
}

func (l *MCPRouteLease) Close() error {
	if l == nil {
		return nil
	}
	if l.owner != nil && l.route != nil {
		l.owner.mu.Lock()
		if l.route.active == l {
			l.route.active = nil
		}
		l.owner.prune(l.route)
		l.owner.mu.Unlock()
	}
	return l.bridge.Close()
}

func bearerMatch(r *http.Request, token string) bool {
	return subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) == 1
}

func serveMCPHTTP(w http.ResponseWriter, r *http.Request, handler http.Handler, injectID bool) {
	if injectID && r.Method == http.MethodPost {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxMCPRequestBytes))
		env, decErr := DecodeJSON[struct {
			ID json.RawMessage `json:"id"`
		}](body)
		if err != nil || decErr != nil {
			http.Error(w, "Invalid MCP request", http.StatusBadRequest)
			return
		}
		r.Header.Set("X-Denova-Request-ID", string(env.ID))
		r.Body = io.NopCloser(bytes.NewReader(body))
	} else {
		r.Body = http.MaxBytesReader(w, r.Body, maxMCPRequestBytes)
	}
	handler.ServeHTTP(w, r)
}

func serveLoopbackHTTP(baseCtx context.Context, label string, handler http.Handler, onFail func()) (string, *http.Server, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	srv := &http.Server{ReadHeaderTimeout: InfrastructureTimeout, Handler: handler}
	logCtx := context.Background()
	if baseCtx != nil {
		srv.BaseContext = func(net.Listener) context.Context { return baseCtx }
		logCtx = baseCtx
	}
	go func() {
		defer func() {
			if v := recover(); v != nil {
				slog.ErrorContext(logCtx, label+" tool server panicked", "panic", v)
				if onFail != nil {
					onFail()
				}
			}
		}()
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.ErrorContext(logCtx, label+" tool server failed", "error", err)
			if onFail != nil {
				onFail()
			}
		}
	}()
	return "http://" + ln.Addr().String(), srv, nil
}
