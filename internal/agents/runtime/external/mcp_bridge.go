package external

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os/exec"
	"sync"
	"time"

	agentschema "github.com/alfredxw/denova/agent/schema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// MaxMCPRequestBytes allows 4 MiB host tool arguments plus JSON-RPC framing.
const MaxMCPRequestBytes = 5 << 20

// NewCLICommand constructs an external runtime CLI invocation with isolated
// base arguments/environment slices, discarded stderr, WaitDelay, and platform
// process configuration.
func NewCLICommand(ctx context.Context, executable string, baseArgs, env []string, waitDelay time.Duration, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, executable, append(append([]string{}, baseArgs...), args...)...)
	cmd.Env = append([]string{}, env...)
	cmd.Stderr = io.Discard
	cmd.WaitDelay = waitDelay
	ConfigureProcess(cmd)
	return cmd
}

// AuthorizeBearer checks an HTTP Authorization header against token in constant time.
func AuthorizeBearer(r *http.Request, token string) bool {
	return subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) == 1
}

// NewMCPToolServer validates unique tool names and JSON schemas and registers
// each tool on a new Denova MCP server instance.
func NewMCPToolServer(tools []Tool, handlerFor func(Tool) mcp.ToolHandler) (*mcp.Server, error) {
	server := mcp.NewServer(&mcp.Implementation{Name: "denova", Version: "1"}, nil)
	names := make(map[string]bool, len(tools))
	for _, tool := range tools {
		if tool.Name == "" || names[tool.Name] || !json.Valid(tool.Schema) {
			return nil, errors.New("invalid or duplicate host tool definition")
		}
		names[tool.Name] = true
		server.AddTool(&mcp.Tool{Name: tool.Name, Description: tool.Description, InputSchema: tool.Schema}, handlerFor(tool))
	}
	return server, nil
}

// MCPCallToolResult converts a Host tool outcome and its image attachments into
// an MCP CallToolResult.
func MCPCallToolResult(value ToolResult) (*mcp.CallToolResult, error) {
	result := &mcp.CallToolResult{
		IsError: !value.Success,
		Content: []mcp.Content{&mcp.TextContent{Text: value.Text}},
	}
	for _, attachment := range value.Images {
		data, err := agentschema.ReadAttachmentImage(attachment)
		if err != nil {
			return nil, err
		}
		result.Content = append(result.Content, &mcp.ImageContent{Data: data, MIMEType: attachment.MediaType})
	}
	return result, nil
}

// InjectMCPRequestIDHeader reads a bounded POST JSON-RPC body, copies its id
// field into X-Denova-Request-ID, and restores r.Body for the MCP handler.
// It writes HTTP 400 and returns false when the payload cannot be read or decoded.
func InjectMCPRequestIDHeader(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodPost {
		return true
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxMCPRequestBytes))
	if err != nil {
		http.Error(w, "Invalid MCP request", http.StatusBadRequest)
		return false
	}
	var envelope struct {
		ID json.RawMessage `json:"id"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		http.Error(w, "Invalid MCP request", http.StatusBadRequest)
		return false
	}
	r.Header.Set("X-Denova-Request-ID", string(envelope.ID))
	r.Body = io.NopCloser(bytes.NewReader(body))
	return true
}

// ServeLoopbackHTTP listens on 127.0.0.1:0 and serves handler in a recovered
// goroutine. If baseCtx is non-nil it is attached via http.Server.BaseContext.
func ServeLoopbackHTTP(baseCtx context.Context, label string, readHeaderTimeout time.Duration, handler http.Handler, onFail func()) (string, *http.Server, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	server := &http.Server{ReadHeaderTimeout: readHeaderTimeout, Handler: handler}
	if baseCtx != nil {
		server.BaseContext = func(net.Listener) context.Context { return baseCtx }
	}
	logCtx := baseCtx
	if logCtx == nil {
		logCtx = context.Background()
	}
	go func() {
		defer func() {
			if value := recover(); value != nil {
				slog.ErrorContext(logCtx, label+" tool server panicked", "panic", value)
				if onFail != nil {
					onFail()
				}
			}
		}()
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.ErrorContext(logCtx, label+" tool server failed", "error", err)
			if onFail != nil {
				onFail()
			}
		}
	}()
	return "http://" + listener.Addr().String(), server, nil
}

// CloseMCPSessions closes every active session registered on server.
func CloseMCPSessions(server *mcp.Server) {
	for session := range server.Sessions() {
		_ = session.Close()
	}
}

type settledMCPCall struct {
	done   chan struct{}
	result *mcp.CallToolResult
	err    error
	name   string
	args   json.RawMessage
}

// MCPCallTracker deduplicates repeated HTTP deliveries identified by MCP
// session + X-Denova-Request-ID and recovers panics during Host invocation.
type MCPCallTracker struct {
	mu      sync.Mutex
	closed  bool
	workers sync.WaitGroup
	results map[string]*settledMCPCall
	err     error
}

// NewMCPCallTracker initializes an empty call tracker.
func NewMCPCallTracker() *MCPCallTracker {
	return &MCPCallTracker{results: map[string]*settledMCPCall{}}
}

// Do runs invoke once per unique session/request ID pair or returns the settled
// result for an identical retry.
func (t *MCPCallTracker) Do(
	logCtx, callCtx context.Context,
	label, toolName string,
	req *mcp.CallToolRequest,
	onErr func(),
	invoke func(id string) (*mcp.CallToolResult, error),
) (result *mcp.CallToolResult, err error) {
	if req.Extra == nil || req.Extra.Header.Get("X-Denova-Request-ID") == "" {
		return nil, errors.New(label + " host tool request lacks identity")
	}
	id := req.Session.ID() + ":" + req.Extra.Header.Get("X-Denova-Request-ID")
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return nil, errors.New("tool bridge is closed")
	}
	if prior := t.results[id]; prior != nil {
		t.mu.Unlock()
		if prior.name != toolName || !bytes.Equal(prior.args, req.Params.Arguments) {
			return nil, errors.New(label + " reused a tool request identity with a different payload")
		}
		select {
		case <-prior.done:
			return prior.result, prior.err
		case <-callCtx.Done():
			return nil, callCtx.Err()
		}
	}
	settled := &settledMCPCall{done: make(chan struct{}), name: toolName, args: bytes.Clone(req.Params.Arguments)}
	t.results[id] = settled
	t.workers.Add(1)
	t.mu.Unlock()
	defer t.workers.Done()
	defer func() {
		if value := recover(); value != nil {
			slog.ErrorContext(logCtx, label+" host tool panicked", "tool", toolName, "panic", value)
			err = errors.New("host tool panicked")
		}
		t.mu.Lock()
		settled.result, settled.err = result, err
		close(settled.done)
		t.err = errors.Join(t.err, err)
		t.mu.Unlock()
		if err != nil && onErr != nil {
			onErr()
		}
	}()
	return invoke(id)
}

// MarkClosed rejects new calls. Callers close transports/sessions before Wait.
func (t *MCPCallTracker) MarkClosed() {
	t.mu.Lock()
	t.closed = true
	t.mu.Unlock()
}

// Wait drains in-flight calls and returns the joined terminal error.
func (t *MCPCallTracker) Wait() error {
	t.workers.Wait()
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.err
}
