// Package antigravity drives Antigravity CLI's native NDJSON headless protocol.
package antigravity

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"denova/config"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/runtime/external"

	"github.com/Masterminds/semver/v3"
	agentschema "github.com/alfredxw/denova/agent/schema"
	"gopkg.in/yaml.v3"
)

const (
	MinimumVersion          = "1.4.2"
	MinimumWindowsVersion   = "1.4.4"
	catalogTimeout          = 40 * time.Second
	minWindows24H2Build     = uint64(26100)
	minWindows24H2AugustUBR = uint64(9168)
	minWindows26H2Build     = uint64(26300)
)

var (
	ErrVersionUnsupported      = errors.New("unsupported Antigravity CLI version")
	ErrUnsafeCustomization     = errors.New("Antigravity runtime isolation cannot be verified")
	errAuthenticationRequired  = errors.New("Antigravity authentication required")
	verifyOSSandbox            = detectOSSandbox
	exitGrace                  = 5 * time.Second
	quotedConversationNotFound = regexp.MustCompile(`conversation "[^"\s]+" not found`)
)

type ProcessOptions struct {
	Executable string
	Args       []string
}

type Client struct {
	*external.CLIClient
	routerMu sync.Mutex
	bridges  *external.MCPRouter
}

func Connect(ctx context.Context, options ProcessOptions) (*Client, error) {
	cli, v, err := external.ConnectCLI(ctx, options.Executable, options.Args, nil, "Antigravity CLI",
		func(s string) (string, bool) { s = strings.TrimSpace(s); return s, s != "" }, MinimumVersion, ErrVersionUnsupported)
	if err != nil {
		return nil, err
	}
	if runtime.GOOS == "windows" && v.LessThan(semver.MustParse(MinimumWindowsVersion)) {
		return nil, ErrVersionUnsupported
	}
	setup, cancel := context.WithTimeout(ctx, external.InfrastructureTimeout)
	defer cancel()
	helpCmd := cli.Command(setup, "--help")
	helpCmd.Stderr = nil
	helpOut, err := helpCmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("read Antigravity CLI capabilities: %w", err)
	}
	if help := string(helpOut); !strings.Contains(help, "--settings") || !strings.Contains(help, "--sandbox") {
		return nil, fmt.Errorf("%w: CLI lacks required --settings or --sandbox isolation flags", ErrVersionUnsupported)
	}
	slog.InfoContext(ctx, "[external-runtime] detected Antigravity CLI", "version", cli.VersionStr)
	return &Client{CLIClient: cli}, nil
}

func (c *Client) Check(ctx context.Context) (external.ConnectionState, error) {
	state, _, err := c.Probe(ctx)
	return state, err
}

func (c *Client) Probe(ctx context.Context) (external.ConnectionState, external.Models, error) {
	return c.ProbeCatalog(ctx, external.ProbeOptions{
		ClosedErr: "Antigravity connection is closed",
		Precheck: func() (external.ConnectionState, error) {
			if err := checkIsolation(""); err != nil {
				return external.ConnectionState{Status: "unavailable", ReasonKey: "agentRuntime.antigravityIsolationUnsupported"}, err
			}
			return external.ConnectionState{}, nil
		},
		Fetch:   c.Models,
		AuthErr: errAuthenticationRequired,
		PreserveOnInterrupt: func(state external.ConnectionState, err error) bool {
			return !errors.Is(err, ErrUnsafeCustomization) && state.ReasonKey != "agentRuntime.antigravityIsolationUnsupported"
		},
	})
}

func (c *Client) Close() error {
	return c.CLIClient.CloseWith(func() {
		c.routerMu.Lock()
		bridges := c.bridges
		c.bridges = nil
		c.routerMu.Unlock()
		bridges.Close()
	})
}

func (c *Client) attachBridge(ctx context.Context, sessionID string, tools []external.Tool, host external.Host, runCancel context.CancelFunc) (*external.MCPRouteLease, error) {
	c.routerMu.Lock()
	if c.Status().ReasonKey == "agentRuntime.connectionLost" {
		c.routerMu.Unlock()
		return nil, errors.New("Antigravity connection is closed")
	}
	router := c.bridges
	if router == nil {
		if sessionID != "" {
			c.routerMu.Unlock()
			return nil, fmt.Errorf("%w: Antigravity MCP bridge for conversation %s is no longer available", external.ErrSessionUnavailable, sessionID)
		}
		created, err := external.StartMCPRouter("Antigravity", func(failed *external.MCPRouter) {
			c.routerMu.Lock()
			if c.bridges == failed {
				c.bridges = nil
			}
			c.routerMu.Unlock()
		})
		if err != nil {
			c.routerMu.Unlock()
			return nil, err
		}
		c.bridges, router = created, created
	}
	c.routerMu.Unlock()
	return router.Attach(ctx, sessionID, tools, host, runCancel)
}

func (c *Client) releaseBridgeSession(sessionID string) {
	if sessionID == "" {
		return
	}
	c.routerMu.Lock()
	router := c.bridges
	c.routerMu.Unlock()
	router.ReleaseSession(sessionID)
}

func (c *Client) Models(ctx context.Context) (external.Models, error) {
	ctx, cancel := context.WithTimeout(ctx, catalogTimeout)
	defer cancel()
	dir, err := os.MkdirTemp("", "denova-antigravity-models-")
	if err != nil {
		return external.Models{}, err
	}
	defer os.RemoveAll(dir)
	cmd := c.Command(ctx, "models")
	var diag bytes.Buffer
	cmd.Dir, cmd.Stdin, cmd.Stderr = dir, strings.NewReader(""), &diag
	body, err := cmd.Output()
	models, decodeErr := decodeModels(string(body))
	if errors.Is(decodeErr, errAuthenticationRequired) || strings.Contains(diag.String(), "Please sign in") || strings.Contains(diag.String(), "authentication required") {
		return external.Models{}, errAuthenticationRequired
	}
	if err != nil {
		return external.Models{}, fmt.Errorf("read Antigravity models: %w", errors.Join(err, ctx.Err()))
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return decodeModels(diag.String())
	}
	return models, decodeErr
}

func decodeModels(body string) (external.Models, error) {
	result, seen := external.Models{Items: []external.Model{}}, map[string]bool{}
	for _, line := range strings.Split(body, "\n") {
		if line = strings.TrimSpace(line); line == "" || line == "Fetching available models..." {
			continue
		}
		if strings.Contains(line, "Please sign in") || strings.Contains(line, "authentication required") {
			return result, errAuthenticationRequired
		}
		fields := strings.Fields(line)
		if len(fields) < 2 || strings.Contains(fields[0], ":") || !strings.Contains(fields[0], "-") || seen[fields[0]] {
			return result, errors.New("Antigravity returned an invalid model catalog")
		}
		seen[fields[0]] = true
		result.Items = append(result.Items, external.Model{ID: fields[0], DisplayName: strings.Join(fields[1:], " "), Efforts: []string{}})
	}
	if len(result.Items) == 0 {
		return result, errors.New("Antigravity returned an empty model catalog")
	}
	result.DefaultID = result.Items[0].ID
	return result, nil
}

func validateWindowsSandboxBuild(build, ubr uint64) error {
	if build >= minWindows26H2Build || (build >= minWindows24H2Build && ubr >= minWindows24H2AugustUBR) {
		return nil
	}
	return fmt.Errorf("Windows build %d.%d does not support Antigravity AppContainer terminal sandbox (requires 26100.9168 or later)", build, ubr)
}

func checkIsolation(dir string) error {
	if err := checkAmbientHooksInDir(dir); err != nil {
		if errors.Is(err, ErrUnsafeCustomization) {
			return err
		}
		return fmt.Errorf("%w: %w", ErrUnsafeCustomization, err)
	}
	if err := verifyOSSandbox(); err != nil {
		return fmt.Errorf("%w: %w", ErrUnsafeCustomization, err)
	}
	return nil
}

func checkAmbientHooksInDir(dir string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	type hookSrc struct {
		path     string
		settings bool
	}
	sources := []hookSrc{{filepath.Join(home, ".gemini", "config", "hooks.json"), false}, {filepath.Join(home, ".gemini", "antigravity-cli", "settings.json"), true}}
	if dir != "" {
		sources = append(sources, hookSrc{filepath.Join(dir, ".agents", "hooks.json"), false})
	}
	for _, s := range sources {
		body, err := os.ReadFile(s.path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("inspect Antigravity hook configuration: %w", err)
		}
		hooks, err := external.DecodeJSON[map[string]json.RawMessage](body)
		if err != nil {
			return fmt.Errorf("inspect Antigravity hook configuration: %w", err)
		}
		if s.settings {
			if len(hooks["hooks"]) == 0 {
				continue
			}
			if hooks, err = external.DecodeJSON[map[string]json.RawMessage](hooks["hooks"]); err != nil {
				return fmt.Errorf("inspect Antigravity settings hooks: %w", err)
			}
		}
		for _, raw := range hooks {
			def, err := external.DecodeJSON[struct {
				Enabled *bool `json:"enabled"`
			}](raw)
			if err != nil {
				return fmt.Errorf("inspect Antigravity hook definition: %w", err)
			}
			if def.Enabled == nil || *def.Enabled {
				return fmt.Errorf("%w: active hooks in %s", ErrUnsafeCustomization, s.path)
			}
		}
	}
	return nil
}

func (c *Client) Run(ctx context.Context, input external.Input, host external.Host) (result external.Result, runErr error) {
	if input.Selection.Kind != config.RuntimeAntigravity || input.Selection.Antigravity == nil || host == nil {
		return result, errors.New("Antigravity attempt requires its own settings and host")
	}
	if err := external.NormalizeTurnOrSummarize(&input, "Antigravity CLI"); err != nil {
		return result, err
	}
	operation := cmp.Or(string(input.Mode), "turn")
	if err := checkIsolation(input.Directory); err != nil {
		return result, err
	}
	defer func() {
		if runErr != nil {
			slog.WarnContext(ctx, "[external-runtime] Antigravity attempt failed", "error", runErr,
				"operation", operation, "resume_session", input.SessionID, "session_id", result.SessionID, "history", len(input.History))
		}
	}()
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	if input.Mode == external.OperationTurn {
		defer external.WatchSteeringInterrupt(ctx, runCtx, cancel, "Antigravity")()
	}
	dir, disposable, cleanupDir, err := external.EnsureWorkDir(input.Directory, "denova-antigravity-")
	if err != nil {
		return result, err
	}
	defer cleanupDir()
	references, err := stageAttachments(input, dir)
	if err != nil {
		return result, err
	}
	body, err := encodeInput(input, references)
	if err != nil {
		return result, err
	}
	var bridge *external.MCPRouteLease
	if len(input.Tools) > 0 {
		if bridge, err = c.attachBridge(runCtx, input.SessionID, input.Tools, host, cancel); err != nil {
			return result, err
		}
	}
	var cleanupAgent func() error
	defer func() {
		cancel()
		if input.SessionID != "" && errors.Is(runErr, external.ErrSessionUnavailable) {
			c.releaseBridgeSession(input.SessionID)
		}
		runErr = errors.Join(runErr, bridge.Close())
		if cleanupAgent != nil {
			runErr = errors.Join(runErr, cleanupAgent())
		}
	}()
	agentName, cleanupAgent, err := writeAgent(input, bridge)
	if err != nil {
		return result, err
	}
	settingsJSON, err := sessionSettingsJSON(len(input.Tools) > 0)
	if err != nil {
		return result, err
	}
	settings := input.Selection.Antigravity
	if settings.Model == "" {
		return result, errors.New("Antigravity model was not selected")
	}
	if settings.Effort != "" {
		slog.WarnContext(ctx, "[external-runtime] ignoring Antigravity effort; strength belongs to the model slug", "effort", settings.Effort)
	}
	args := []string{
		"--input-format", "stream-json", "--output-format", "stream-json",
		"--print-timeout", "0", "--disable-slash-commands", "--agent", agentName,
		"--sandbox", "--settings", settingsJSON, "--model", settings.Model,
	}
	if input.SessionID != "" {
		args = append(args, "--conversation", input.SessionID)
	}
	cmd := c.Command(runCtx, args...)
	cmd.Dir, cmd.Stdin = dir, bytes.NewReader(body)
	reader, err := cmd.StdoutPipe()
	if err != nil {
		return result, err
	}
	defer reader.Close()
	releaseCmd, err := c.StartCmd(cmd, cancel, "Antigravity connection is closed")
	if err != nil {
		return result, classifyAttemptError(fmt.Errorf("start Antigravity attempt: %w", err))
	}
	defer releaseCmd()
	waited := false
	defer func() {
		cancel()
		if !waited {
			_ = cmd.Wait()
		}
		if disposable && input.SessionID == "" {
			releaseTransientConversation(result.SessionID)
		}
	}()
	slog.InfoContext(ctx, "[external-runtime] Antigravity attempt started", "version", c.VersionStr, "model", settings.Model,
		"operation", operation, "agent", agentName, "resume_session", input.SessionID, "history", len(input.History))

	output := streamOutput{allowed: map[string]bool{}}
	if len(input.Tools) > 0 {
		output.allowed["call_mcp_tool"] = true
	}
	scanErr := external.ScanNDJSON(reader, 32<<20, func(line []byte) error {
		wasInit := output.initialized
		if feedErr := output.feed(line, host); feedErr != nil {
			cancel()
			return feedErr
		}
		if !wasInit && output.initialized {
			bridge.MarkReady()
			if input.SessionID != "" && output.result.SessionID != input.SessionID {
				cancel()
				return fmt.Errorf("%w: Antigravity resumed %s but started %s", external.ErrSessionUnavailable, input.SessionID, output.result.SessionID)
			}
		}
		if output.terminal {
			return external.ErrStopScan
		}
		return nil
	})
	if scanErr != nil {
		cancel()
	}
	exited := make(chan error, 1)
	waited = true
	go func() {
		defer func() {
			if v := recover(); v != nil {
				exited <- fmt.Errorf("wait Antigravity process panicked: %v", v)
			}
		}()
		exited <- cmd.Wait()
	}()
	waitErr, forced := reap(exited, cancel)
	result = output.result
	result.Usage = external.DeltaUsage(result.CumulativeUsage, input.CumulativeUsage, true)
	result.Settled = output.terminal && scanErr == nil
	if !disposable && bridge != nil && result.SessionID != "" && result.Settled {
		bridge.BindSession(result.SessionID)
	}
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	if scanErr != nil {
		if waitErr != nil {
			slog.InfoContext(ctx, "[external-runtime] Antigravity process teardown after a failed attempt", "process_error", waitErr, "forced", forced, "operation", operation)
		}
		return result, classifyAttemptError(scanErr)
	}
	if waitErr != nil && !result.Settled {
		return result, classifyAttemptError(waitErr)
	}
	if !output.initialized || !output.terminal {
		return result, errors.New("Antigravity exited without initialization and a terminal result")
	}
	slog.InfoContext(ctx, "[external-runtime] Antigravity attempt completed", "forced_exit", forced, "exit_error", waitErr,
		"operation", operation, "session_id", result.SessionID, "resumed", input.SessionID != "" && input.SessionID == result.SessionID)
	return result, nil
}

func releaseTransientConversation(sessionID string) {
	home, err := os.UserHomeDir()
	if sessionID == "" || err != nil {
		return
	}
	store := filepath.Join(home, ".gemini", "antigravity-cli", "conversations")
	for _, suffix := range []string{".db", ".db-wal", ".db-shm"} {
		path := filepath.Join(store, sessionID+suffix)
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("[external-runtime] could not remove a transient Antigravity conversation", "path", path, "error", err)
		}
	}
}

func reap(exited <-chan error, cancel context.CancelFunc) (err error, forced bool) {
	select {
	case err = <-exited:
		return err, false
	case <-time.After(exitGrace):
	}
	cancel()
	select {
	case err = <-exited:
	case <-time.After(exitGrace):
		slog.Warn("[external-runtime] Antigravity process ignored termination")
		err = errors.New("Antigravity process ignored termination after the terminal result")
	}
	return err, true
}

func sessionSettingsJSON(hasTools bool) (string, error) {
	allow, deny := []string{}, []string{"write_file(*)", "command(*)", "execute_url(*)", "read_url(*)"}
	if hasTools {
		allow = append(allow, "mcp(denova/*)")
	} else {
		deny = append(deny, "mcp(*)")
	}
	body, err := json.Marshal(map[string]any{
		"agentMode": "", "toolPermission": "request-review",
		"enableTerminalSandbox": true, "allowNonWorkspaceAccess": false,
		"permissions": map[string]any{"allow": allow, "deny": deny},
	})
	return string(body), err
}

func writeAgent(input external.Input, bridge *external.MCPRouteLease) (string, func() error, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", nil, err
	}
	root := filepath.Join(home, ".gemini", "config", "agents")
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", nil, err
	}
	agentDir := filepath.Join(root, "denova-"+rand.Text())
	if err := os.Mkdir(agentDir, 0o700); err != nil {
		return "", nil, err
	}
	cleanup := func() error { return os.RemoveAll(agentDir) }
	servers := []map[string]any{}
	if len(input.Tools) > 0 {
		servers = append(servers, map[string]any{"name": "denova", "serverUrl": bridge.URL, "headers": map[string]string{"Authorization": "Bearer " + bridge.Token}})
	}
	frontmatter, err := yaml.Marshal(map[string]any{
		"name": filepath.Base(agentDir), "description": "Execute the accepted product conversation with its scoped tools.",
		"mainAgent": true, "subagent": false, "inheritCustomizations": false, "commandExecutionPolicy": "off",
		"tools": []string{}, "mcpServers": servers,
	})
	if err != nil {
		return "", cleanup, err
	}
	var content strings.Builder
	content.WriteString("---\n" + string(frontmatter) + "---\n\n# System Prompt\n" + input.Instructions)
	if len(input.Tools) > 0 {
		catalog, err := json.Marshal(input.Tools)
		if err != nil {
			return "", cleanup, err
		}
		content.WriteString("\n\nThe process working directory is temporary scratch space, not the project. Use the provided host tools for all project reads and changes, and do not use built-in file, shell or browser tools to bypass them. The following JSON is the complete product tool catalog for this attempt; invoke these tools through call_mcp_tool on server denova. Tool outcomes are committed by the host; never reproduce their side effects independently.\n")
		content.Write(catalog)
	}
	return filepath.Base(agentDir), cleanup, os.WriteFile(filepath.Join(agentDir, "agent.md"), []byte(content.String()), 0o600)
}

type stagedMedia struct {
	Request []string
	History [][]string
}

func stageAttachments(input external.Input, dir string) (stagedMedia, error) {
	media := stagedMedia{History: make([][]string, len(input.History))}
	for i, att := range input.Attachments {
		if !agentschema.IsNativeImageMediaType(att.MediaType) {
			return media, errors.New("Antigravity reference attachments must be native images")
		}
		name, err := writeReference(dir, fmt.Sprintf("ref%d", i+1), att)
		if err != nil {
			return media, err
		}
		media.Request = append(media.Request, name)
	}
	counter := 0
	for i, m := range input.History {
		for _, att := range external.NativeImages(m.Attachments, m.ToolImages) {
			name, err := writeReference(dir, fmt.Sprintf("hist%d", counter+1), att)
			if err != nil {
				return media, external.MarkMediaUnsupported(err)
			}
			counter++
			media.History[i] = append(media.History[i], name)
		}
	}
	return media, nil
}

func writeReference(dir, prefix string, att agentschema.Attachment) (string, error) {
	data, err := agentschema.ReadAttachmentImage(att)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	name := prefix + cmp.Or(map[string]string{"image/png": ".png", "image/gif": ".gif", "image/webp": ".webp"}[att.MediaType], ".jpg")
	return name, os.WriteFile(filepath.Join(dir, name), data, 0o600)
}

func encodeInput(input external.Input, media stagedMedia) ([]byte, error) {
	prompt, err := external.EncodeHistoryPrompt(input, "", true, func(idx int, _ external.Message, out *strings.Builder) error {
		if idx < len(media.History) && len(media.History[idx]) > 0 {
			out.WriteString("Media for the record above:\n@" + strings.Join(media.History[idx], "\n@") + "\n")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(media.Request) > 0 {
		prompt += "\n\nReferenced images for this request:\n@" + strings.Join(media.Request, "\n@") + "\n"
	}
	body, err := json.Marshal(map[string]any{"event": "user", "message": map[string]string{"content": prompt}})
	return append(body, '\n'), err
}

func classifyAttemptError(err error) error {
	if err == nil {
		return nil
	}
	msg := strings.ToLower(err.Error())
	if quotedConversationNotFound.MatchString(msg) || external.ContainsAnyFold(msg, "conversation not found", "session not found", "unknown conversation", "conversation does not exist") {
		return fmt.Errorf("%w: %w", external.ErrSessionUnavailable, err)
	}
	if external.ContainsAnyFold(msg, "content safety", "prohibited use policy", "sensitive words", "blocked by content", "policy violation", "content policy") {
		return external.MarkContentPolicy(err)
	}
	if external.ContainsAnyFold(msg, "eof", "timeout", "deadline", "connection reset", "reset by peer", "broken pipe", "connection refused", "tls handshake", "bad record mac") {
		return external.RetryableError(err)
	}
	return err
}

type streamFrame struct {
	Event          string `json:"event"`
	ConversationID string `json:"conversation_id"`
	Init           struct {
		Tools          []string `json:"tools"`
		PermissionMode string   `json:"permission_mode"`
	} `json:"init"`
	Step struct {
		ConversationID string `json:"conversation_id"`
		Index          int    `json:"step_index"`
		State          string `json:"state"`
		Type           string `json:"step_type"`
		TextDelta      string `json:"text_delta"`
	} `json:"step_update"`
	Result struct {
		ConversationID string `json:"conversation_id"`
		Status         string `json:"status"`
		Response       string `json:"response"`
		Error          string `json:"error"`
		Usage          *struct {
			Input     int `json:"input_tokens"`
			Output    int `json:"output_tokens"`
			Thinking  int `json:"thinking_tokens"`
			CacheRead int `json:"cache_read_tokens"`
			Total     int `json:"total_tokens"`
		} `json:"usage"`
	} `json:"result"`
}

type streamOutput struct {
	initialized, terminal, streamed bool
	allowed                         map[string]bool
	result                          external.Result
}

func (s *streamOutput) feed(line []byte, host external.Host) error {
	frame, err := external.DecodeJSON[streamFrame](line)
	if err != nil {
		return fmt.Errorf("decode Antigravity stream: %w", err)
	}
	if s.terminal {
		return errors.New("Antigravity emitted data after its terminal result")
	}
	switch frame.Event {
	case "init":
		if s.initialized || frame.ConversationID == "" {
			return errors.New("invalid Antigravity initialization")
		}
		if frame.Init.PermissionMode != "request-review" {
			return fmt.Errorf("Antigravity permission mode %q is not isolated (want request-review)", frame.Init.PermissionMode)
		}
		var unscoped []string
		for _, tool := range frame.Init.Tools {
			if !s.allowed[tool] {
				unscoped = append(unscoped, tool)
			}
		}
		if len(unscoped) > 0 {
			slog.Warn("Antigravity advertised tools outside the scoped catalog", "tools", unscoped)
		}
		for name := range s.allowed {
			if !slices.Contains(frame.Init.Tools, name) {
				return fmt.Errorf("Antigravity did not expose scoped tool %q", name)
			}
		}
		s.initialized, s.result.SessionID = true, frame.ConversationID
	case "step_update":
		if !s.initialized || frame.Step.ConversationID != s.result.SessionID {
			return errors.New("Antigravity step lacks its initialized conversation identity")
		}
		switch frame.Step.State {
		case "ACTIVE", "DONE":
		case "ERROR", "CANCELED", "INTERRUPTED":
			return nil
		default:
			return fmt.Errorf("unknown Antigravity step state %q", frame.Step.State)
		}
		if frame.Step.Type == "agent_response" && frame.Step.TextDelta != "" {
			s.streamed = true
			s.result.Text += frame.Step.TextDelta
			return host.Emit(agentrun.Event{Type: "chunk", Data: map[string]any{"content": frame.Step.TextDelta, "display_segment_id": fmt.Sprintf("antigravity:%d", frame.Step.Index)}})
		}
	case "result":
		s.terminal = true
		if u := frame.Result.Usage; u != nil {
			s.result.CumulativeUsage = external.NewTokenUsage(u.Input, u.Output, u.Total, u.CacheRead, 0, u.Thinking)
		}
		if frame.Result.ConversationID != "" {
			if s.result.SessionID != "" && s.result.SessionID != frame.Result.ConversationID {
				return errors.New("Antigravity result changed conversation identity")
			}
			s.result.SessionID = frame.Result.ConversationID
		}
		if frame.Result.Response != "" || !s.streamed {
			s.result.Text = frame.Result.Response
		}
		switch frame.Result.Status {
		case "SUCCESS":
			if !s.initialized {
				return errors.New("Antigravity omitted initialization")
			}
			if !s.streamed && frame.Result.Response != "" {
				return host.Emit(agentrun.Event{Type: "chunk", Data: map[string]any{"content": frame.Result.Response, "display_segment_id": "antigravity:result"}})
			}
		case "ERROR", "CANCELED", "INTERRUPTED", "INVALID", "WAITING", "RUNNING":
			return fmt.Errorf("Antigravity attempt ended with status %s: %s", frame.Result.Status, frame.Result.Error)
		default:
			return fmt.Errorf("unknown Antigravity result status %q", frame.Result.Status)
		}
	default:
		return fmt.Errorf("unknown Antigravity stream event %q", frame.Event)
	}
	return nil
}
