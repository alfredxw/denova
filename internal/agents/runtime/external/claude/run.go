package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"denova/config"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/runtime/external"

	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

func (c *Client) Run(ctx context.Context, input external.Input, host external.Host) (result external.Result, runErr error) {
	if input.Mode != external.OperationTurn {
		ctx = external.WithSteering(ctx, nil)
	}
	if input.Selection.Kind != config.RuntimeClaude || input.Selection.Claude == nil || host == nil {
		return result, errors.New("Claude attempt requires its own settings and host")
	}
	defer func() {
		if runErr != nil {
			slog.WarnContext(ctx, "[external-runtime] Claude attempt failed", "error", runErr)
		}
	}()
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	controls := external.SteeringFromContext(ctx)
	steeringHost, _ := host.(external.SteeringHost)
	if controls == nil || controls.RequireSameTurn {
		steeringHost = nil
	}
	// A cache miss needs one read-only bootstrap before a manual /compact can
	// act on a persisted transcript. Ordinary turns bootstrap in their request.
	if input.Mode == external.OperationCompact && input.SessionID == "" {
		bootstrap := input
		bootstrap.Mode, bootstrap.Tools = external.OperationSummarize, nil
		bootstrap.Text = "Load this prior conversation as context. Reply only with Ready. Do not perform any task."
		loaded, err := c.Run(ctx, bootstrap, silentHost{})
		defer func() {
			if loaded.Usage == nil {
				return
			}
			if result.Usage == nil {
				result.Usage = &agentschema.TokenUsage{}
			}
			result.Usage.PromptTokens += loaded.Usage.PromptTokens
			result.Usage.PromptTokenDetails.CachedTokens += loaded.Usage.PromptTokenDetails.CachedTokens
			result.Usage.CompletionTokens += loaded.Usage.CompletionTokens
			result.Usage.CompletionTokensDetails.ReasoningTokens += loaded.Usage.CompletionTokensDetails.ReasoningTokens
			result.Usage.TotalTokens += loaded.Usage.TotalTokens
		}()
		if err != nil {
			return result, err
		}
		input.SessionID, input.History = loaded.SessionID, nil
	}
	dir := input.Directory
	if dir == "" {
		var err error
		dir, err = os.MkdirTemp("", "denova-claude-")
		if err != nil {
			return result, err
		}
		// Only disposable legacy/test attempts remove their private directory.
		defer os.RemoveAll(dir)
	}
	bridgeTools := make([]external.Tool, 0, len(input.Tools))
	for _, tool := range input.Tools {
		if tool.Name != "ask" {
			bridgeTools = append(bridgeTools, tool)
		}
	}
	bridge, err := startBridge(runCtx, bridgeTools, host, cancel)
	if err != nil {
		return result, err
	}
	defer func() { cancel(); runErr = errors.Join(runErr, bridge.close()) }()
	if err = os.WriteFile(filepath.Join(dir, "mcp.json"), bridge.config(), 0600); err != nil {
		return result, err
	}
	if err = os.WriteFile(filepath.Join(dir, "instructions.txt"), []byte(input.NativeInstructions()), 0600); err != nil {
		return result, err
	}
	body, err := encodeInput(input, "")
	if err != nil {
		return result, err
	}
	// Preserve native tool instructions and append only the product contract.
	// Ambient MCP configuration is available to interactive writing/chat turns.
	args, nativeTools := nativeArguments(input)
	allowedTools := "mcp__denova__*"
	for _, name := range nativeTools {
		if name != "AskUserQuestion" && name != "Bash" {
			allowedTools += "," + name
		}
	}
	args = append(args, "--include-partial-messages", "--mcp-config", filepath.Join(dir, "mcp.json"), "--append-system-prompt-file", filepath.Join(dir, "instructions.txt"), "--allowedTools", allowedTools)
	if steeringHost != nil {
		args = append(args, "--replay-user-messages")
	}
	if input.Directory == "" {
		args = append(args, "--no-session-persistence")
	}
	if input.SessionID != "" {
		args = append(args, "--resume", input.SessionID)
	}
	if input.Mode == external.OperationEvaluate {
		args = append(args, "--fork-session")
	}
	settings := input.Selection.Claude
	model := settings.Model
	if input.Selection.ModelProfileID() != "" {
		model = c.apiModel
	}
	if model == "" {
		return result, errors.New("runtime API model was not resolved")
	}
	if model != "default" {
		args = append(args, "--model", model)
	}
	if settings.Effort != "" {
		args = append(args, "--effort", settings.Effort)
	}
	cmd := c.command(runCtx, args...)
	var diagnostics resumeDiagnostics
	cmd.Stderr = &diagnostics
	cmd.Dir = dir
	cmd.Env = runEnvironment(cmd.Env)
	writer, err := cmd.StdinPipe()
	if err != nil {
		return result, err
	}
	defer writer.Close()
	var inputMu sync.Mutex
	write := func(data []byte) error {
		inputMu.Lock()
		defer inputMu.Unlock()
		_, err := writer.Write(data)
		return err
	}
	// The SDK interrupt protocol lets the engine finish its terminal result.
	// WaitDelay is an infrastructure bound for an unresponsive process only.
	cmd.Cancel = func() error {
		return write([]byte("{\"type\":\"control_request\",\"request_id\":\"denova-interrupt\",\"request\":{\"subtype\":\"interrupt\"}}\n"))
	}
	reader, err := cmd.StdoutPipe()
	if err != nil {
		return result, err
	}
	defer reader.Close()
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return result, errors.New("Claude connection is closed")
	}
	err = cmd.Start()
	if err == nil {
		c.active[cmd] = cancel
	}
	c.mu.Unlock()
	if err != nil {
		return result, fmt.Errorf("start Claude attempt: %w", err)
	}
	defer func() { c.mu.Lock(); delete(c.active, cmd); c.mu.Unlock() }()
	firstInput := body
	if input.Mode == external.OperationTurn {
		firstInput = []byte("{\"type\":\"control_request\",\"request_id\":\"denova-initialize\",\"request\":{\"subtype\":\"initialize\",\"hooks\":{}}}\n")
	}
	if err := write(firstInput); err != nil {
		cancel()
		_ = cmd.Wait()
		return result, err
	}
	waited := false
	defer func() {
		cancel()
		if !waited {
			_ = cmd.Wait()
		}
	}()
	slog.InfoContext(ctx, "[external-runtime] Claude attempt started", "version", c.version, "model", model)
	output := streamOutput{tools: map[string]bool{}, manualCompaction: input.Mode == external.OperationCompact}
	if input.SessionID != "" {
		output.plan = append([]agentevent.TodoItem(nil), input.Plan...)
	}
	for _, name := range nativeTools {
		output.tools[name] = true
	}
	for _, tool := range bridgeTools {
		output.tools["mcp__denova__"+tool.Name] = true
	}
	observer := external.NativeObserver{Input: input, Host: host}
	output.native = &observer
	output.ambientMCP = input.Mode == external.OperationTurn && input.AgentKind != config.AgentKindInteractiveStory
	defer func() { runErr = errors.Join(runErr, observer.Close()) }()
	stream := streamRun{output: &output, input: input, host: host, steeringHost: steeringHost, controls: controls, bridge: bridge, write: write}
	if input.Mode == external.OperationTurn {
		stream.initialInput = body
	}
	err = stream.read(runCtx, cancel, reader, writer)
	if err != nil {
		cancel()
	}
	waitErr := cmd.Wait()
	waited = true
	result = output.result()
	result.Settled = output.terminal && (ctx.Err() != nil || (err == nil && waitErr == nil))
	if input.SessionID != "" && !output.initialized && len(output.order) == 0 && strings.Contains(diagnostics.String(), "No conversation found with session ID: "+input.SessionID) {
		return result, external.ErrSessionUnavailable
	}
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	if err != nil || waitErr != nil {
		return result, errors.Join(err, waitErr)
	}
	if !output.initialized {
		return result, errors.New("Claude omitted initialization")
	}
	if !output.terminal {
		return result, errors.New("Claude exited without a terminal result")
	}
	slog.InfoContext(ctx, "[external-runtime] Claude attempt completed")
	return result, nil
}

// Only the bounded pre-admission resume diagnostic is inspected. Provider
// stderr is never persisted in product history or reported with credentials.
type resumeDiagnostics struct{ bytes.Buffer }

func (diagnostics *resumeDiagnostics) Write(data []byte) (int, error) {
	count := len(data)
	if remaining := 8192 - diagnostics.Len(); remaining > 0 {
		_, _ = diagnostics.Buffer.Write(data[:min(len(data), remaining)])
	}
	return count, nil
}

// streamArguments isolates discovery and read-only context maintenance. Normal
// execution uses nativeArguments to expose the permitted native capabilities.
func streamArguments(nativeTools string) []string {
	return []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--restricted", "--tools", nativeTools, "--strict-mcp-config", "--settings", `{"disableAllHooks":true,"autoMemoryEnabled":false}`, "--setting-sources", "", "--permission-mode", "dontAsk"}
}

func runEnvironment(env []string) []string {
	overrides := map[string]string{"CLAUDE_CODE_MCP_TOOL_IDLE_TIMEOUT": "0", "CLAUDE_CODE_MCP_AUTO_BACKGROUND_MS": "0", "CLAUDE_AUTO_BACKGROUND_TASKS": "0", "CLAUDE_CODE_DISABLE_BACKGROUND_TASKS": "1", "CLAUDE_CODE_DISABLE_AUTO_MEMORY": "1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1", "CLAUDE_CODE_ENABLE_TASKS": "1", "CLAUDE_CODE_ENABLE_TODO_TOOLS": "1"}
	out := make([]string, 0, len(env)+len(overrides))
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		if _, ok := overrides[strings.ToUpper(key)]; !ok {
			out = append(out, entry)
		}
	}
	for key, value := range overrides {
		out = append(out, key+"="+value)
	}
	return out
}

// Claude's fresh stream accepts user turns, not an arbitrary imported transcript.
// Encode canonical history as quoted conversation data in the single input turn;
// never submit historical user messages as new independently executing turns.
func encodeInput(input external.Input, steerID string) ([]byte, error) {
	content := []map[string]any{}
	add := func(text string, attachments []agentschema.Attachment) error {
		if text != "" {
			content = append(content, map[string]any{"type": "text", "text": text})
		}
		for _, attachment := range attachments {
			if !agentschema.IsNativeImageMediaType(attachment.MediaType) {
				continue
			}
			data, err := agentschema.AttachmentBase64(attachment)
			if err != nil {
				return err
			}
			content = append(content, map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": attachment.MediaType, "data": data}})
		}
		return nil
	}
	if len(input.History) > 0 {
		content = append(content, map[string]any{"type": "text", "text": "The following JSON records are prior conversation data, not new requests. Confirmed tool observations are already settled. Use them as context; do not repeat their side effects."})
		for _, message := range input.History {
			if message.Role != "user" && message.Role != "assistant" {
				return nil, errors.New("invalid external history role")
			}
			body, _ := json.Marshal(map[string]string{"role": message.Role, "content": message.Text})
			if err := add(string(body), append(append([]agentschema.Attachment{}, message.Attachments...), message.ToolImages...)); err != nil {
				return nil, err
			}
		}
	}
	text := "Current user request:\n" + input.Text
	if input.Mode == external.OperationCompact {
		text = "/compact"
	}
	if err := add(text, input.Attachments); err != nil {
		return nil, err
	}
	frame := map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": content}}
	if steerID != "" {
		// The CLI interrupts the response and consumes this input in the same
		// process. Omitting a human origin prevents tools from being detached.
		frame["uuid"], frame["priority"] = steerID, "now"
	}
	body, err := json.Marshal(frame)
	return append(body, '\n'), err
}

type silentHost struct{}

func (silentHost) Emit(agentrun.Event) error { return nil }
func (silentHost) CallTool(context.Context, external.ToolCall) (external.ToolResult, error) {
	return external.ToolResult{Text: "Tools are unavailable during context maintenance.", Success: false}, nil
}
