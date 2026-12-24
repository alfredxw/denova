// Package codex translates the App Server protocol to internal external runtime
// contracts. It owns disposable threads; none of its state is recovery truth.
package codex

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"denova/config"
	"denova/internal/agents/runtime/external"
	"denova/internal/hostruntime"

	agentmodel "github.com/alfredxw/denova/agent/model"
)

const (
	MinimumVersion          = "0.130.0"
	maxProtocolMessageBytes = 16 << 20
)

var (
	ErrDisconnected       = errors.New("App Server connection closed")
	ErrVersionUnsupported = errors.New("unsupported App Server version")
)

type ProcessOptions struct {
	Executable, Home string
	API              *config.ResolvedModelSettings
}

type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (err *rpcError) Error() string {
	raw := bytes.TrimSpace(err.Data)
	if len(raw) == 0 || string(raw) == "null" {
		return fmt.Sprintf("App Server RPC error %d: %s", err.Code, err.Message)
	}
	if text, decErr := external.DecodeJSON[string](raw); decErr == nil {
		return fmt.Sprintf("App Server RPC error %d: %s: %s", err.Code, err.Message, text)
	}
	return fmt.Sprintf("App Server RPC error %d: %s: %s", err.Code, err.Message, string(raw))
}

type packet struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *rpcError       `json:"error,omitempty"`
}

type subscription struct {
	events chan packet
	done   chan struct{}
	once   sync.Once
	err    error
}

func (sub *subscription) fail(err error) { sub.once.Do(func() { sub.err = err; close(sub.done) }) }

// Client multiplexes a Denova-owned process. Close interrupts all attempts;
// cancelling an individual Run interrupts only its disposable thread.
type Client struct {
	mu                                    sync.Mutex
	pending                               map[string]chan packet
	threads                               map[string]*subscription
	out                                   chan packet
	done                                  chan struct{}
	err                                   error
	once                                  sync.Once
	next                                  atomic.Uint64
	stop                                  func()
	workers                               sync.WaitGroup
	cwd, version, apiModel, accountStatus string
}

func Connect(ctx context.Context, options ProcessOptions) (*Client, error) {
	if !filepath.IsAbs(options.Executable) || !filepath.IsAbs(options.Home) {
		return nil, errors.New("App Server executable and shared home must be absolute paths")
	}
	setup, cancel := context.WithTimeout(ctx, external.InfrastructureTimeout)
	defer cancel()
	vCmd := exec.CommandContext(setup, options.Executable, "--version")
	external.ConfigureProcess(vCmd)
	v, err := external.CheckVersion(setup, vCmd, "App Server",
		func(s string) (string, bool) { return strings.CutPrefix(strings.TrimSpace(s), "codex-cli ") }, MinimumVersion, ErrVersionUnsupported)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(options.Home, 0o700); err != nil {
		return nil, err
	}
	selectedHome, err := os.Stat(options.Home)
	if err != nil {
		return nil, fmt.Errorf("read selected Codex home: %w", err)
	}
	cwd, err := os.MkdirTemp("", "denova-engine-")
	if err != nil {
		return nil, err
	}
	started := false
	defer func() {
		if !started {
			_ = os.RemoveAll(cwd)
		}
	}()
	args := []string{"app-server", "-c", "project_doc_max_bytes=0", "-c", "skills.include_instructions=false"}
	for _, f := range []string{"unified_exec", "apply_patch_freeform", "multi_agent", "hooks", "goals", "memories", "image_generation"} {
		args = append(args, "-c", "features."+f+"=false")
	}
	env := external.FilterEnv(os.Environ(), func(u string) bool { return u == "CODEX_HOME" }, map[string]string{"CODEX_HOME": options.Home})
	if options.API != nil {
		args, env = apiLaunch(args, env, *options.API)
	}
	cmd := exec.Command(options.Executable, args...)
	cmd.Dir, cmd.Env, cmd.Stderr = cwd, hostruntime.WithSystemProxy(setup, env), io.Discard
	external.ConfigureProcess(cmd)
	reader, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	writer, err := cmd.StdinPipe()
	if err != nil {
		_ = reader.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = reader.Close()
		_ = writer.Close()
		return nil, fmt.Errorf("start App Server: %w", err)
	}
	started = true
	c := newClient(reader, writer, func() { _ = writer.Close(); _ = cmd.Process.Kill() })
	c.cwd, c.version = cwd, v.String()
	if options.API != nil {
		c.apiModel = options.API.Model
	}
	c.workers.Add(1)
	go c.worker("wait for process", func() {
		if err := cmd.Wait(); err != nil {
			c.fail(fmt.Errorf("App Server exited: %w", err))
		} else {
			c.fail(ErrDisconnected)
		}
		_ = os.RemoveAll(cwd)
	})
	var init struct {
		CodexHome string `json:"codexHome"`
	}
	if err := c.call(setup, "initialize", map[string]any{"clientInfo": map[string]string{"name": "denova", "version": "1"}, "capabilities": map[string]bool{"experimentalApi": true}}, &init); err != nil {
		_ = c.Close()
		return nil, err
	}
	var reported os.FileInfo
	if filepath.IsAbs(init.CodexHome) {
		reported, _ = os.Stat(init.CodexHome)
	}
	if reported == nil || !os.SameFile(selectedHome, reported) {
		_ = c.Close()
		return nil, errors.New("App Server did not use the selected Codex home")
	}
	if err := c.send(setup, packet{Method: "initialized", Params: json.RawMessage(`{}`)}); err != nil {
		_ = c.Close()
		return nil, err
	}
	slog.InfoContext(ctx, "[external-runtime] connected to shared Codex configuration", "home", options.Home, "version", c.version)
	return c, nil
}

func apiLaunch(args, environment []string, model config.ResolvedModelSettings) ([]string, []string) {
	quote := func(v string) string { encoded, _ := json.Marshal(v); return string(encoded) }
	set := map[string]string{}
	fields := []string{"name=" + quote("Denova"), "base_url=" + quote(model.BaseURL), "wire_api=" + quote("responses")}
	if model.APIKey != "" {
		set["DENOVA_RUNTIME_API_KEY"] = model.APIKey
		fields = append(fields, "env_key="+quote("DENOVA_RUNTIME_API_KEY"))
	}
	var headerFields []string
	for i, name := range slices.Sorted(maps.Keys(model.Headers)) {
		v := fmt.Sprintf("DENOVA_RUNTIME_HEADER_%d", i)
		set[v] = model.Headers[name]
		headerFields = append(headerFields, quote(name)+"="+quote(v))
	}
	env := external.FilterEnv(environment, func(u string) bool {
		return strings.HasPrefix(u, "DENOVA_RUNTIME_") || u == "OPENAI_BASE_URL" || u == "OPENAI_API_KEY" || u == "CODEX_API_KEY"
	}, set)
	h := sha256.Sum256(fmt.Appendf(nil, "%q %q", model.ProfileID, model.BaseURL))
	pid := fmt.Sprintf("denova-%x", h[:16])
	fields = append(fields, "requires_openai_auth=false", "env_http_headers={"+strings.Join(headerFields, ",")+"}")
	return append(args, "-c", "model_provider="+quote(pid), "-c", "model_providers."+pid+"={"+strings.Join(fields, ",")+"}"), env
}

func newClient(reader io.Reader, writer io.Writer, stop func()) *Client {
	c := &Client{pending: map[string]chan packet{}, threads: map[string]*subscription{}, out: make(chan packet, 64), done: make(chan struct{}), stop: stop}
	c.workers.Add(2)
	go c.worker("read protocol", func() {
		if err := external.ScanNDJSON(reader, maxProtocolMessageBytes, func(line []byte) error {
			msg, err := external.DecodeJSON[packet](line)
			if err != nil {
				return fmt.Errorf("decode App Server packet: %w", err)
			}
			c.dispatch(msg)
			return nil
		}); err != nil {
			c.fail(fmt.Errorf("read App Server protocol: %w", err))
			return
		}
		c.fail(ErrDisconnected)
	})
	go c.worker("write protocol", func() {
		for enc := json.NewEncoder(writer); ; {
			select {
			case <-c.done:
				return
			case msg := <-c.out:
				if err := enc.Encode(msg); err != nil {
					c.fail(fmt.Errorf("write App Server protocol: %w", err))
					return
				}
			}
		}
	})
	return c
}

func (c *Client) worker(operation string, work func()) {
	defer c.workers.Done()
	defer func() {
		if r := recover(); r != nil {
			slog.Error("[external-runtime] protocol worker panicked", "operation", operation, "panic", r)
			c.fail(fmt.Errorf("App Server %s panicked", operation))
		}
	}()
	work()
}

func (c *Client) fail(err error) {
	c.once.Do(func() { c.mu.Lock(); c.err = err; close(c.done); c.mu.Unlock(); c.stop() })
}

func (c *Client) Version() string { return c.version }
func (c *Client) Close() error    { c.fail(ErrDisconnected); c.workers.Wait(); return nil }

func (c *Client) InputEstimator(input external.Input) agentmodel.InputEstimator {
	explicit := ""
	if input.Selection.Codex != nil {
		explicit = input.Selection.Codex.Model
	}
	return external.ModelInputEstimator(external.ResolveRuntimeModelName(explicit, input.Selection.ModelProfileID(), c.apiModel))
}

func (c *Client) Status() external.ConnectionState {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return external.ConnectionState{Status: "unavailable", ReasonKey: "agentRuntime.connectionLost"}
	}
	return external.ConnectionState{Status: cmp.Or(c.accountStatus, "unchecked")}
}

func (c *Client) setAccountStatus(status string) {
	c.mu.Lock()
	c.accountStatus = status
	c.mu.Unlock()
}

func accountModeStatus(mode string) string {
	if strings.EqualFold(mode, "apikey") || mode == "chatgpt" {
		return "ready"
	}
	return "incompatible"
}

func (c *Client) Check(ctx context.Context) (external.ConnectionState, error) {
	ctx, cancel := context.WithTimeout(ctx, external.InfrastructureTimeout)
	defer cancel()
	var resp struct {
		Account      *struct{ Type string } `json:"account"`
		RequiresAuth bool                   `json:"requiresOpenaiAuth"`
	}
	if err := c.call(ctx, "account/read", map[string]bool{"refreshToken": false}, &resp); err != nil {
		c.setAccountStatus("unavailable")
		return external.ConnectionState{}, err
	}
	status := "ready"
	if resp.RequiresAuth && resp.Account == nil {
		status = "auth_required"
	} else if resp.Account != nil {
		status = accountModeStatus(resp.Account.Type)
	}
	c.setAccountStatus(status)
	return c.Status(), nil
}

func (c *Client) Models(ctx context.Context) (external.Models, error) {
	ctx, cancel := context.WithTimeout(ctx, external.InfrastructureTimeout)
	defer cancel()
	result, cursor, seen := external.Models{Items: []external.Model{}}, "", map[string]bool{}
	for {
		var page struct {
			Data []struct {
				Model, DisplayName, DefaultEffort string
				Default                           bool `json:"isDefault"`
				Hidden                            bool `json:"hidden"`
				Efforts                           []struct {
					Effort string `json:"reasoningEffort"`
				} `json:"supportedReasoningEfforts"`
			} `json:"data"`
			Next string `json:"nextCursor"`
		}
		params := map[string]any{"limit": 100, "includeHidden": false}
		if cursor != "" {
			params["cursor"] = cursor
		}
		if err := c.call(ctx, "model/list", params, &page); err != nil {
			return external.Models{}, err
		}
		for _, item := range page.Data {
			if item.Hidden {
				continue
			}
			if strings.TrimSpace(item.Model) == "" {
				return external.Models{}, errors.New("App Server model has no executable ID")
			}
			m := external.Model{ID: item.Model, DisplayName: item.DisplayName, DefaultEffort: item.DefaultEffort, Efforts: []string{}}
			for _, e := range item.Efforts {
				m.Efforts = append(m.Efforts, e.Effort)
			}
			result.Items = append(result.Items, m)
			if item.Default {
				result.DefaultID = m.ID
			}
		}
		if page.Next == "" {
			return result, nil
		}
		if seen[page.Next] || len(result.Items) > 10000 {
			return external.Models{}, errors.New("App Server model catalog pagination is invalid")
		}
		seen[page.Next], cursor = true, page.Next
	}
}

func (c *Client) accountNotification(msg packet) bool {
	if msg.Method != "account/updated" {
		return false
	}
	update, err := external.DecodeJSON[struct {
		Mode *string `json:"authMode"`
	}](msg.Params)
	if err != nil {
		c.fail(errors.New("invalid account update"))
		return true
	}
	status := "auth_required"
	if update.Mode != nil {
		status = accountModeStatus(*update.Mode)
	}
	c.setAccountStatus(status)
	return true
}

func (c *Client) send(ctx context.Context, msg packet) error {
	select {
	case <-c.done:
		return c.err
	case <-ctx.Done():
		return ctx.Err()
	case c.out <- msg:
		return nil
	}
}

func (c *Client) call(ctx context.Context, method string, params, result any) error {
	body, err := json.Marshal(params)
	if err != nil {
		return err
	}
	id := json.RawMessage(fmt.Sprintf(`"denova-%d"`, c.next.Add(1)))
	response := make(chan packet, 1)
	c.mu.Lock()
	c.pending[string(id)] = response
	c.mu.Unlock()
	defer func() { c.mu.Lock(); delete(c.pending, string(id)); c.mu.Unlock() }()
	if err := c.send(ctx, packet{ID: id, Method: method, Params: body}); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-c.done:
		return c.err
	case reply := <-response:
		if reply.Error != nil {
			return fmt.Errorf("App Server %s: %w", method, reply.Error)
		}
		if result != nil {
			if err := json.Unmarshal(reply.Result, result); err != nil {
				return fmt.Errorf("decode App Server %s response: %w", method, err)
			}
		}
		return nil
	}
}

func (c *Client) dispatch(msg packet) {
	if msg.Method == "" {
		c.mu.Lock()
		resp := c.pending[string(msg.ID)]
		c.mu.Unlock()
		if resp != nil {
			select {
			case resp <- msg:
			default:
			}
		}
		return
	}
	if len(msg.ID) == 0 && c.accountNotification(msg) {
		return
	}
	routing, err := external.DecodeJSON[struct {
		ThreadID string `json:"threadId"`
	}](msg.Params)
	if err != nil {
		c.fail(fmt.Errorf("decode App Server notification routing: %w", err))
		return
	}
	c.mu.Lock()
	sub := c.threads[routing.ThreadID]
	c.mu.Unlock()
	if sub != nil {
		select {
		case <-sub.done:
		case sub.events <- msg:
			return
		default:
			sub.fail(errors.New("App Server notification backlog exceeds capacity"))
		}
	}
	if len(msg.ID) != 0 {
		select {
		case c.out <- packet{ID: msg.ID, Error: &rpcError{Code: -32601, Message: "No active host for this request"}}:
		default:
			c.fail(errors.New("App Server response backlog exceeds capacity"))
		}
	}
}

func (c *Client) subscribe(threadID string) (*subscription, func(), error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.threads[threadID]; exists {
		return nil, nil, errors.New("App Server thread already bound")
	}
	sub := &subscription{events: make(chan packet, 256), done: make(chan struct{})}
	c.threads[threadID] = sub
	return sub, func() { c.mu.Lock(); delete(c.threads, threadID); c.mu.Unlock(); sub.fail(ErrDisconnected) }, nil
}
