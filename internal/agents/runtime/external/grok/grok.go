// Package grok drives Grok Build's headless single-turn channel.
package grok

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"denova/config"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/runtime/external"

	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentschema "github.com/alfredxw/denova/agent/schema"
	"github.com/pelletier/go-toml/v2"
	"golang.org/x/image/draw"

	_ "image/gif"
	_ "image/png"
)

const (
	MinimumVersion        = "1.0.62"
	maxPromptPayloadBytes = 120 << 10
	promptEnvelopeBytes   = 1024
	promptMediaFloorBytes = 8 << 10
)

var (
	ErrVersionUnsupported     = errors.New("unsupported Grok Build version")
	errAuthenticationRequired = errors.New("Grok authentication required")
	hostTools                 = []string{"todo_write", "search_tool", "use_tool"}
)

type ProcessOptions struct {
	Executable string
	Args       []string
}

type Client struct{ *external.CLIClient }

// PayloadBudget reports the headless channel's whole prompt payload budget and media reserve.
func (*Client) PayloadBudget() (payload, mediaReserve int, ok bool) {
	return maxPromptPayloadBytes, promptEnvelopeBytes + promptMediaFloorBytes, true
}

func Connect(ctx context.Context, options ProcessOptions) (*Client, error) {
	cli, _, err := external.ConnectCLI(ctx, options.Executable, options.Args, nil, "Grok Build",
		func(s string) (string, bool) {
			if f := strings.Fields(s); len(f) >= 2 && f[0] == "grok" {
				return f[1], true
			}
			return "", false
		}, MinimumVersion, ErrVersionUnsupported)
	if err != nil {
		return nil, err
	}
	return &Client{CLIClient: cli}, nil
}

func (c *Client) Version() string {
	if c.CLIClient == nil {
		return "headless-v1/"
	}
	return "headless-v1/" + c.VersionStr
}

func (c *Client) Check(ctx context.Context) (external.ConnectionState, error) {
	state, _, err := c.Probe(ctx)
	return state, err
}

func (c *Client) Probe(ctx context.Context) (external.ConnectionState, external.Models, error) {
	return c.ProbeCatalog(ctx, external.ProbeOptions{
		ClosedErr: "Grok connection is closed", Fetch: c.Models, AuthErr: errAuthenticationRequired,
		MapErr: func(err error) (external.ConnectionState, bool) {
			if errors.Is(err, ErrVersionUnsupported) {
				return external.ConnectionState{Status: "incompatible", ReasonKey: "agentRuntime.grokIncompatibleVersion"}, true
			}
			return external.ConnectionState{}, false
		},
	})
}

func (c *Client) Models(ctx context.Context) (external.Models, error) {
	ctx, cancel := context.WithTimeout(ctx, external.InfrastructureTimeout)
	defer cancel()
	cmd := c.Command(ctx, "models")
	var diagnostics bytes.Buffer
	cmd.Stderr = &diagnostics
	body, err := cmd.Output()
	models, decodeErr := decodeModels(string(body))
	if decodeErr != nil && (unauthenticated(string(body)) || unauthenticated(diagnostics.String())) {
		return external.Models{}, errAuthenticationRequired
	}
	if err != nil && len(bytes.TrimSpace(body)) == 0 {
		return external.Models{}, fmt.Errorf("read Grok model catalog: %w", errors.Join(err, ctx.Err()))
	}
	return models, decodeErr
}

func unauthenticated(diagnostics string) bool {
	return external.ContainsAnyFold(diagnostics, "not authenticated", "not logged in", "please sign in", "sign in to")
}

func decodeModels(body string) (external.Models, error) {
	result, seen := external.Models{Items: []external.Model{}}, map[string]bool{}
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line == "Available models:" || unauthenticated(line) {
			continue
		}
		if value, ok := strings.CutPrefix(line, "Default model:"); ok {
			result.DefaultID = strings.TrimSpace(value)
			continue
		}
		name := strings.TrimSpace(strings.TrimLeft(line, "*-\u2022"))
		if name == "" || strings.Contains(name, ":") {
			continue
		}
		if fields := strings.Fields(name); len(fields) > 0 && !seen[fields[0]] {
			seen[fields[0]] = true
			result.Items = append(result.Items, external.Model{ID: fields[0], DisplayName: fields[0], Efforts: []string{}})
		}
	}
	if len(result.Items) == 0 {
		return result, errors.New("Grok returned an empty model catalog")
	}
	if result.DefaultID == "" || !seen[result.DefaultID] {
		result.DefaultID = result.Items[0].ID
	}
	return result, nil
}

func (c *Client) Run(ctx context.Context, input external.Input, host external.Host) (result external.Result, runErr error) {
	if input.Selection.Kind != config.RuntimeGrok || input.Selection.Grok == nil || host == nil {
		return result, errors.New("Grok attempt requires its own settings and host")
	}
	if err := external.NormalizeTurnOrSummarize(&input, "Grok headless attempts"); err != nil {
		return result, err
	}
	settings := input.Selection.Grok
	if settings.Model == "" {
		return result, errors.New("Grok model was not selected")
	}
	if err := external.ValidateTools(input.Tools); err != nil {
		return result, err
	}
	prompt, historyImages, err := renderPrompt(input)
	if err != nil {
		return result, err
	}
	instructions := input.Instructions
	if input.Mode == external.OperationSummarize {
		instructions = ""
	}
	attempt, err := c.startHeadless(ctx, input, host, *settings, instructions, prompt, historyImages)
	if err != nil {
		return result, err
	}
	defer func() {
		if runErr != nil {
			slog.WarnContext(ctx, "[external-runtime] Grok attempt failed", "error", runErr)
		}
		runErr = errors.Join(runErr, attempt.close())
	}()
	state := &headlessTurn{host: host, session: input.SessionID}
	if err := external.ScanNDJSON(attempt.out, 4<<20, state.feed); err != nil {
		return result, err
	}
	waitErr := attempt.cmd.Wait()
	result.Text, result.Plan, result.SessionID = state.text.String(), state.plan, state.session
	if state.usage != nil {
		result.Usage = state.usage
		result.CumulativeUsage = external.AddUsage(external.AddUsage(nil, input.CumulativeUsage), state.usage)
	}
	if !state.ended {
		if waitErr != nil {
			return result, fmt.Errorf("Grok headless attempt exited: %w: %s", waitErr, attempt.diagnostic.String())
		}
		return result, errors.New("Grok headless attempt ended without a terminal event")
	}
	if state.stopReason != "end_turn" {
		return result, fmt.Errorf("Grok stopped with reason %q", state.stopReason)
	}
	result.Settled = true
	return result, nil
}

func renderPrompt(input external.Input) (string, []agentschema.Attachment, error) {
	var historyImages []agentschema.Attachment
	prompt, err := external.EncodeHistoryPrompt(input, external.DefaultHistoryHeader+" Historical images are attached as media blocks in record order.", input.SessionID == "", func(_ int, m external.Message, _ *strings.Builder) error {
		historyImages = append(historyImages, external.NativeImages(m.Attachments, m.ToolImages)...)
		return nil
	})
	return prompt, historyImages, err
}

type headlessUsage struct {
	Input     int `json:"input_tokens"`
	Output    int `json:"output_tokens"`
	CacheRead int `json:"cache_read_input_tokens"`
	Reasoning int `json:"reasoning_tokens"`
	Total     int `json:"total_tokens"`
}

type headlessTurn struct {
	host                external.Host
	session, stopReason string
	text                strings.Builder
	plan                *agentevent.TodoState
	usage               *agentschema.TokenUsage
	ended, warnedTools  bool
}

func (t *headlessTurn) feed(line []byte) error {
	event, err := external.DecodeJSON[struct {
		Type       string                             `json:"type"`
		Data       string                             `json:"data"`
		StopReason string                             `json:"stopReason"`
		Message    string                             `json:"message"`
		SessionID  string                             `json:"sessionId"`
		Usage      *headlessUsage                     `json:"usage"`
		Entries    []struct{ Content, Status string } `json:"entries"`
		Tools      []string                           `json:"tools"`
	}](line)
	if err != nil {
		return fmt.Errorf("decode Grok headless event: %w", err)
	}
	if event.Type == "" {
		return errors.New("Grok headless event without a type")
	}
	if event.Usage != nil && (event.Type == "usage" || event.Type == "end") {
		u := event.Usage
		t.usage = external.NewTokenUsage(u.Input, u.Output, u.Total, u.CacheRead, 0, u.Reasoning)
	}
	switch event.Type {
	case "text":
		if event.Data != "" {
			t.text.WriteString(event.Data)
			return t.host.Emit(agentrun.Event{Type: "chunk", Data: map[string]any{"content": event.Data, "display_segment_id": "grok-response"}})
		}
	case "plan":
		items := make([]agentevent.TodoItem, 0, len(event.Entries))
		for i, e := range event.Entries {
			st := agentevent.TodoStatus(e.Status)
			if st != agentevent.TodoPending && st != agentevent.TodoInProgress && st != agentevent.TodoCompleted {
				return fmt.Errorf("unknown Grok plan status %q", e.Status)
			}
			items = append(items, agentevent.TodoItem{ID: fmt.Sprint(i + 1), Text: e.Content, Status: st})
		}
		t.plan = &agentevent.TodoState{Items: items}
		return t.host.Emit(external.PlanEvent(items))
	case "available_commands":
		var extra []string
		for _, name := range event.Tools {
			if !slices.Contains(hostTools, name) && !strings.HasPrefix(name, "denova__") {
				extra = append(extra, name)
			}
		}
		if len(extra) > 0 && !t.warnedTools {
			t.warnedTools = true
			slog.Warn("Grok advertised tools outside the restricted toolset", "tools", extra)
		}
	case "usage", "thought", "tool_call", "tool_call_update":
	case "error":
		return fmt.Errorf("Grok reported: %s", event.Message)
	case "end":
		t.ended, t.stopReason = true, event.StopReason
		if event.SessionID != "" {
			t.session = event.SessionID
		}
	default:
		slog.Debug("Ignored unknown Grok headless event", "type", event.Type)
	}
	return nil
}

type headlessAttempt struct {
	cmd              *exec.Cmd
	out              io.ReadCloser
	home, promptPath string
	cleanupDir       func()
	bridge           *external.MCPBridge
	diagnostic       *external.BoundedBuffer
}

func (a *headlessAttempt) close() error {
	if a.out != nil {
		_ = a.out.Close()
	}
	if a.cmd != nil && a.cmd.Process != nil {
		_ = a.cmd.Process.Kill()
		_ = a.cmd.Wait()
	}
	err := a.bridge.Close()
	_ = os.Remove(a.promptPath)
	if a.cleanupDir != nil {
		a.cleanupDir()
	}
	return err
}

func (c *Client) startHeadless(ctx context.Context, input external.Input, host external.Host, settings config.GrokRuntimeSettings, instructions, prompt string, historyImages []agentschema.Attachment) (_ *headlessAttempt, err error) {
	dir, _, cleanupDir, err := external.EnsureWorkDir(input.Directory, "denova-grok-headless-")
	if err != nil {
		return nil, err
	}
	attempt := &headlessAttempt{home: filepath.Join(dir, "grok-headless-home"), cleanupDir: cleanupDir}
	defer func() {
		if err != nil {
			_ = attempt.close()
		}
	}()
	if err := os.MkdirAll(attempt.home, 0o700); err != nil {
		return nil, err
	}
	var server map[string]any
	if len(input.Tools) > 0 {
		bridge, err := external.StartMCPBridge(ctx, external.MCPBridgeConfig{Label: "Grok", IDPrefix: "grok-mcp:"}, input.Tools, host)
		if err != nil {
			return nil, err
		}
		attempt.bridge = bridge
		server = map[string]any{"url": bridge.URL, "headers": map[string]string{"Authorization": "Bearer " + bridge.Token}}
	}
	models, _, err := modelConfiguration(c.Env)
	if err != nil {
		return nil, fmt.Errorf("read Grok model configuration: %w", err)
	}
	body, err := attemptConfig(models, settings.Model, settings.ContextWindow, server)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(attempt.home, "config.toml"), body, 0o600); err != nil {
		return nil, err
	}
	attachments := append(append([]agentschema.Attachment(nil), historyImages...), input.Attachments...)
	attempt.promptPath = filepath.Join(attempt.home, "prompt.txt")
	promptBody := prompt
	if len(attachments) > 0 {
		attempt.promptPath = filepath.Join(attempt.home, "prompt.json")
		if promptBody, err = promptContent(prompt, attachments); err != nil {
			return nil, err
		}
	}
	if err := os.WriteFile(attempt.promptPath, []byte(promptBody), 0o600); err != nil {
		return nil, err
	}
	args := append(append([]string{}, c.BaseArgs...),
		"--prompt-file", attempt.promptPath, "--output-format", "streaming-json",
		"--model", settings.Model, "--always-approve", "--tools", strings.Join(hostTools, ","),
	)
	if instructions != "" {
		args = append(args, "--system-prompt-override", instructions)
	}
	if input.SessionID != "" {
		args = append(args, "-r", input.SessionID)
	}
	cmd := exec.CommandContext(ctx, c.Executable, args...)
	cmd.Dir = filepath.Join(dir, "cwd")
	if err := os.MkdirAll(cmd.Dir, 0o700); err != nil {
		return nil, err
	}
	auth := external.EnvValue(c.Env, "GROK_AUTH_PATH")
	if auth == "" {
		auth = filepath.Join(originalHome(c.Env), "auth.json")
	}
	overrides := map[string]string{"GROK_HOME": attempt.home, "GROK_CONFIG": ""}
	if auth != "" {
		overrides["GROK_AUTH_PATH"] = auth
	}
	cmd.Env = external.FilterEnv(c.Env, func(u string) bool { return u == "GROK_HOME" || u == "GROK_CONFIG" }, overrides)
	attempt.diagnostic = &external.BoundedBuffer{Limit: 8 << 10, Tail: true}
	cmd.Stderr = attempt.diagnostic
	external.ConfigureProcess(cmd)
	if attempt.out, err = cmd.StdoutPipe(); err != nil {
		return nil, err
	}
	attempt.cmd = cmd
	if err := verifyCommandLine(c.Executable, args); err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start Grok headless attempt: %w", err)
	}
	return attempt, nil
}

func attemptConfig(models []byte, model string, contextWindow int, server map[string]any) ([]byte, error) {
	compat := map[string]any{"agents": false, "hooks": false, "mcps": false, "rules": false, "skills": false}
	source := map[string]any{
		"cli": map[string]any{"auto_update": false}, "session": map[string]any{"load_envrc": false},
		"managed_mcps": map[string]any{"enabled": false, "gateway_tools_enabled": false},
		"compat":       map[string]any{"claude": compat, "cursor": compat, "codex": map[string]any{"hooks": false, "skills": false}},
		"permission":   map[string]any{"deny": []any{"Read(**)"}},
	}
	if len(models) > 0 {
		var user map[string]any
		if err := toml.Unmarshal(models, &user); err != nil {
			return nil, err
		}
		for k, v := range user {
			source[k] = v
		}
	}
	if server != nil {
		source["mcp_servers"] = map[string]any{"denova": server}
	}
	if contextWindow > 0 {
		section, _ := source["model"].(map[string]any)
		if section == nil {
			section = map[string]any{}
		}
		entry, _ := section[model].(map[string]any)
		if entry == nil {
			entry = map[string]any{}
		}
		entry["context_window"] = contextWindow
		section[model], source["model"] = entry, section
	}
	return toml.Marshal(source)
}

func originalHome(env []string) string {
	if home := external.EnvValue(env, "GROK_HOME"); home != "" {
		return home
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".grok")
}

func modelConfiguration(env []string) ([]byte, bool, error) {
	path := strings.TrimSpace(external.EnvValue(env, "GROK_CONFIG_PATH"))
	explicit := path != ""
	if !explicit {
		path = filepath.Join(originalHome(env), "config.toml")
	}
	body, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) && !explicit {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var source map[string]any
	if err := toml.Unmarshal(body, &source); err != nil {
		return nil, false, err
	}
	allowed := strings.Fields("model name base_url api_base_url api_backend api_key env_key extra_headers temperature top_p context_window max_completion_tokens supports_reasoning_effort reasoning_effort reasoning_efforts model_provider")
	pick := func(src map[string]any, keys []string) map[string]any {
		out := map[string]any{}
		for k, v := range src {
			if slices.Contains(keys, k) {
				out[k] = v
			}
		}
		return out
	}
	result, custom := map[string]any{}, false
	for _, section := range []string{"model", "model_providers"} {
		entries, _ := source[section].(map[string]any)
		filtered := map[string]any{}
		for name, raw := range entries {
			entry, _ := raw.(map[string]any)
			kept := pick(entry, allowed)
			if len(kept) == 0 {
				continue
			}
			filtered[name] = kept
			for _, k := range []string{"base_url", "api_base_url", "api_key"} {
				if v, ok := kept[k].(string); ok && v != "" {
					custom = true
				}
			}
			if k, ok := kept["env_key"].(string); ok && external.EnvValue(env, k) != "" {
				custom = true
			}
		}
		if len(filtered) > 0 {
			result[section] = filtered
		}
	}
	if models, ok := source["models"].(map[string]any); ok {
		if selected := pick(models, []string{"default", "default_reasoning_effort", "allowed_models"}); len(selected) > 0 {
			result["models"] = selected
		}
	}
	encoded, err := toml.Marshal(result)
	return encoded, custom, err
}

func promptContent(prompt string, attachments []agentschema.Attachment) (string, error) {
	available := maxPromptPayloadBytes - len(prompt) - promptEnvelopeBytes
	if available < promptMediaFloorBytes {
		return "", external.MarkMediaUnsupported(errors.New("Grok headless prompt is too long to carry images"))
	}
	budget := available / len(attachments)
	blocks := make([]map[string]any, 0, len(attachments)+1)
	blocks = append(blocks, map[string]any{"type": "text", "text": prompt})
	for _, att := range attachments {
		if !agentschema.IsNativeImageMediaType(att.MediaType) {
			return "", errors.New("Grok headless prompt accepts image attachments only")
		}
		data, err := encodeAttachment(att, budget)
		if err != nil {
			return "", external.MarkMediaUnsupported(err)
		}
		blocks = append(blocks, map[string]any{"type": "image", "data": data, "mimeType": "image/jpeg"})
	}
	body, err := json.Marshal(blocks)
	if err != nil {
		return "", err
	}
	if len(body) > maxPromptPayloadBytes {
		return "", external.MarkMediaUnsupported(errors.New("Grok headless prompt exceeded its payload limit"))
	}
	return string(body), nil
}

func encodeAttachment(att agentschema.Attachment, budget int) (string, error) {
	raw, err := agentschema.ReadAttachmentImage(att)
	if err != nil {
		return "", err
	}
	src, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return "", errors.New("attachment is not a decodable image")
	}
	for _, limit := range []int{1024, 768, 512, 384, 256} {
		b := src.Bounds()
		w, h, scaled := b.Dx(), b.Dy(), src
		if w > limit || h > limit {
			if w >= h {
				h, w = h*limit/w, limit
			} else {
				w, h = w*limit/h, limit
			}
			dst := image.NewRGBA(image.Rect(0, 0, max(w, 1), max(h, 1)))
			draw.CatmullRom.Scale(dst, dst.Bounds(), src, b, draw.Over, nil)
			scaled = dst
		}
		sb := scaled.Bounds()
		flat := image.NewRGBA(image.Rect(0, 0, sb.Dx(), sb.Dy()))
		draw.Draw(flat, flat.Bounds(), image.White, image.Point{}, draw.Src)
		draw.Draw(flat, flat.Bounds(), scaled, sb.Min, draw.Over)
		for _, quality := range []int{80, 70, 60, 50, 40} {
			var out bytes.Buffer
			if err := jpeg.Encode(&out, flat, &jpeg.Options{Quality: quality}); err != nil {
				return "", err
			}
			if data := base64.StdEncoding.EncodeToString(out.Bytes()); len(data) <= budget {
				return data, nil
			}
		}
	}
	return "", errors.New("attachment cannot be compressed into the Grok headless prompt")
}
