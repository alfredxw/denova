package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"denova/config"
	"denova/internal/agents/runtime/external"

	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	interaction "github.com/alfredxw/denova/agent/lifecycle/interaction"
	agentschema "github.com/alfredxw/denova/agent/schema"
	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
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
	if input.Mode == external.OperationCompact && input.SessionID == "" {
		boot := input
		boot.Mode, boot.Tools, boot.Text = external.OperationSummarize, nil, "Load this prior conversation as context. Reply only with Ready. Do not perform any task."
		loaded, err := c.Run(ctx, boot, external.MaintenanceHost{})
		defer func() { result.Usage = external.AddUsage(result.Usage, loaded.Usage) }()
		if err != nil {
			return result, err
		}
		input.SessionID, input.History = loaded.SessionID, nil
	}
	dir, _, cleanupDir, err := external.EnsureWorkDir(input.Directory, "denova-claude-")
	if err != nil {
		return result, err
	}
	defer cleanupDir()
	var bridgeTools []external.Tool
	for _, tool := range input.Tools {
		if tool.Name != "ask" {
			bridgeTools = append(bridgeTools, tool)
		}
	}
	bridge, err := external.StartMCPBridge(runCtx, external.MCPBridgeConfig{
		Label: "[external-runtime] Claude", OnError: cancel,
		CallID: func(req *mcp.CallToolRequest) string {
			id, _ := req.Params.Meta["claudecode/toolUseId"].(string)
			return id
		},
	}, bridgeTools, host)
	if err != nil {
		return result, err
	}
	defer func() { cancel(); runErr = errors.Join(runErr, bridge.Close()) }()
	mcpCfg, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{"denova": map[string]any{"type": "http", "url": bridge.URL, "headers": map[string]string{"Authorization": "Bearer " + bridge.Token}}}})
	if err = os.WriteFile(filepath.Join(dir, "mcp.json"), mcpCfg, 0o600); err != nil {
		return result, err
	}
	if err = os.WriteFile(filepath.Join(dir, "instructions.txt"), []byte(input.NativeInstructions()), 0o600); err != nil {
		return result, err
	}
	body, err := encodeInput(input, "")
	if err != nil {
		return result, err
	}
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
	model := external.ResolveRuntimeModelName(settings.Model, input.Selection.ModelProfileID(), c.apiModel)
	if model == "" {
		return result, errors.New("runtime API model was not resolved")
	}
	if model != "default" {
		args = append(args, "--model", model)
	}
	if settings.Effort != "" {
		args = append(args, "--effort", settings.Effort)
	}
	cmd := c.Command(runCtx, args...)
	diagnostics := &external.BoundedBuffer{Limit: 8192}
	cmd.Stderr, cmd.Dir, cmd.Env = diagnostics, dir, runEnvironment(cmd.Env)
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
	cmd.Cancel = func() error {
		return write([]byte("{\"type\":\"control_request\",\"request_id\":\"denova-interrupt\",\"request\":{\"subtype\":\"interrupt\"}}\n"))
	}
	reader, err := cmd.StdoutPipe()
	if err != nil {
		return result, err
	}
	defer reader.Close()
	releaseCmd, err := c.StartCmd(cmd, cancel, "Claude connection is closed")
	if err != nil {
		return result, fmt.Errorf("start Claude attempt: %w", err)
	}
	defer releaseCmd()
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
	slog.InfoContext(ctx, "[external-runtime] Claude attempt started", "version", c.VersionStr, "model", model)
	output := streamOutput{stream: external.SegmentStream{EmitKey: true}, tools: map[string]bool{}, manualCompaction: input.Mode == external.OperationCompact, ambientMCP: input.Mode == external.OperationTurn && input.AgentKind != config.AgentKindInteractiveStory}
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
	defer func() { runErr = errors.Join(runErr, observer.Close()) }()
	stream := streamRun{output: &output, input: input, host: host, steeringHost: steeringHost, controls: controls, bridge: bridge, write: write}
	if input.Mode == external.OperationTurn {
		stream.initialInput = body
	}
	if err = stream.read(runCtx, cancel, reader, writer); err != nil {
		cancel()
	}
	waitErr := cmd.Wait()
	waited = true
	result = output.result()
	result.Settled = output.terminal && (ctx.Err() != nil || (err == nil && waitErr == nil))
	if input.SessionID != "" && !output.initialized && len(output.stream.Order) == 0 && strings.Contains(diagnostics.String(), "No conversation found with session ID: "+input.SessionID) {
		return result, external.ErrSessionUnavailable
	}
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	if err != nil || waitErr != nil {
		return result, errors.Join(err, waitErr)
	}
	if !output.initialized || !output.terminal {
		return result, errors.New("Claude exited without initialization and a terminal result")
	}
	slog.InfoContext(ctx, "[external-runtime] Claude attempt completed")
	return result, nil
}

func streamArguments(nativeTools string) []string {
	return []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--restricted", "--tools", nativeTools, "--strict-mcp-config", "--settings", `{"disableAllHooks":true,"autoMemoryEnabled":false}`, "--setting-sources", "", "--permission-mode", "dontAsk"}
}

func nativeArguments(input external.Input) ([]string, []string) {
	if input.Mode != external.OperationTurn {
		return streamArguments(""), nil
	}
	names := []string{"Read", "Glob", "Grep", "WebFetch", "WebSearch", "TaskCreate", "TaskGet", "TaskList", "TaskUpdate"}
	settings := map[string]any{"disableAllHooks": true, "autoMemoryEnabled": false}
	if input.AgentKind != config.AgentKindInteractiveStory {
		names = append(names, "AskUserQuestion")
		// Native Bash is admitted only with an enforced OS sandbox. Native
		// Windows has no supported sandbox; WSL uses the Linux build/launcher.
		if runtime.GOOS != "windows" {
			names = append(names, "Bash")
			protected := []string{}
			for _, path := range []string{input.Workspace, input.StoreRoot, input.DataRoot} {
				if path != "" {
					protected = append(protected, path)
				}
			}
			settings["sandbox"] = map[string]any{"enabled": true, "failIfUnavailable": true, "autoAllowBashIfSandboxed": true, "allowUnsandboxedCommands": false, "filesystem": map[string]any{"denyWrite": protected}}
		}
	}
	body, _ := json.Marshal(settings)
	args := []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--tools", strings.Join(names, ","), "--settings", string(body), "--setting-sources", "", "--permission-mode", "default", "--permission-prompt-tool", "stdio"}
	if input.AgentKind == config.AgentKindInteractiveStory {
		args = append(args, "--strict-mcp-config")
	}
	return args, names
}

func runEnvironment(env []string) []string {
	return external.FilterEnv(env, nil, map[string]string{
		"CLAUDE_CODE_MCP_TOOL_IDLE_TIMEOUT": "0", "CLAUDE_CODE_MCP_AUTO_BACKGROUND_MS": "0",
		"CLAUDE_AUTO_BACKGROUND_TASKS": "0", "CLAUDE_CODE_DISABLE_BACKGROUND_TASKS": "1",
		"CLAUDE_CODE_DISABLE_AUTO_MEMORY": "1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1",
		"CLAUDE_CODE_ENABLE_TASKS": "1", "CLAUDE_CODE_ENABLE_TODO_TOOLS": "1",
	})
}

func encodeInput(input external.Input, steerID string) ([]byte, error) {
	content := []map[string]any{}
	add := func(text string, attachments []agentschema.Attachment) error {
		if text != "" {
			content = append(content, map[string]any{"type": "text", "text": text})
		}
		for _, att := range external.NativeImages(attachments) {
			data, err := agentschema.AttachmentBase64(att)
			if err != nil {
				return err
			}
			content = append(content, map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": att.MediaType, "data": data}})
		}
		return nil
	}
	if len(input.History) > 0 {
		content = append(content, map[string]any{"type": "text", "text": external.DefaultHistoryHeader})
		for _, m := range input.History {
			rec, err := external.MarshalHistoryRecord(m)
			if err != nil {
				return nil, err
			}
			if err := add(string(rec), m.AllAttachments()); err != nil {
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
		frame["uuid"], frame["priority"] = steerID, "now"
	}
	body, err := json.Marshal(frame)
	return append(body, '\n'), err
}

type pendingSteer struct {
	id             string
	guidance       external.Guidance
	prepared       external.PreparedSteer
	previousResult bool
}

type streamRun struct {
	input        external.Input
	initialInput []byte
	output       *streamOutput
	host         external.Host
	steeringHost external.SteeringHost
	controls     *external.Steering
	bridge       *external.MCPBridge
	write        func([]byte) error
	pending      *pendingSteer
}

func (run *streamRun) steer(ctx context.Context, waitingForUser bool) error {
	guidance, present, err := run.controls.Next(ctx)
	if err != nil || !present {
		return err
	}
	if waitingForUser || run.steeringHost == nil || !run.bridge.HoldToolsForSteer() {
		run.controls.Interrupt()
		return nil
	}
	guidance.StartsNewReply = true
	prepared, err := run.steeringHost.PrepareSteer(ctx, guidance)
	if err != nil {
		return err
	}
	id := uuid.NewString()
	body, err := encodeInput(prepared.Input, id)
	if err != nil {
		return err
	}
	run.pending = &pendingSteer{id: id, guidance: guidance, prepared: prepared}
	return run.write(body)
}

func (run *streamRun) read(ctx context.Context, cancel context.CancelFunc, reader io.Reader, stdin io.Closer) (runErr error) {
	ctrlGroup := external.NewControlGroup[[]byte](ctx, 64)
	defer ctrlGroup.Close()
	var initialization <-chan time.Time
	if run.initialInput != nil {
		timer := time.NewTimer(external.InfrastructureTimeout)
		defer timer.Stop()
		initialization = timer.C
	}
	if run.steeringHost != nil {
		run.output.toolIDs = map[string]bool{}
	}
	readCtx, stopReading := context.WithCancel(context.WithoutCancel(ctx))
	defer stopReading()
	frames := scanRunFrames(readCtx, reader)
	recheck, corrupt := false, false
	fail := func(err error) { runErr = errors.Join(runErr, err); cancel() }
	for {
		var steering <-chan struct{}
		if run.controls != nil && run.output.initialized && !run.output.terminal && run.pending == nil && ctx.Err() == nil {
			if recheck {
				recheck = false
				if err := run.steer(ctx, ctrlGroup.Pending() != 0); err != nil {
					fail(fmt.Errorf("steer Claude: %w", err))
				}
			}
			if run.pending == nil && ctx.Err() == nil {
				steering = run.controls.Changed
			}
		}
		select {
		case <-initialization:
			initialization = nil
			fail(errors.New("Claude initialization timed out"))
		case res := <-ctrlGroup.Done:
			if !ctrlGroup.Finish(res.ID) {
				continue
			}
			body := res.Value
			if res.Err != nil {
				raw, _ := json.Marshal(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "error", "request_id": res.ID, "error": res.Err.Error()}})
				body = append(raw, '\n')
			}
			if err := run.write(body); err != nil && ctx.Err() == nil {
				fail(err)
			}
		case <-steering:
			recheck = true
		case next, ok := <-frames:
			if !ok {
				if corrupt || run.pending != nil {
					run.output.terminal = false
				}
				if run.pending != nil && ctx.Err() == nil {
					runErr = errors.Join(runErr, errors.New("Claude exited before acknowledging guidance"))
				}
				return runErr
			}
			if next.err != nil {
				corrupt = true
				fail(next.err)
				continue
			}
			f := next.frame
			switch f.Type {
			case "control_response":
				if f.Response.RequestID == "denova-initialize" && run.initialInput != nil {
					initialization = nil
					if f.Response.Subtype != "success" {
						fail(errors.New("Claude rejected initialization"))
					} else if err := run.write(run.initialInput); err != nil {
						fail(err)
					}
					run.initialInput = nil
				}
				continue
			case "control_cancel_request":
				ctrlGroup.Withdraw(f.RequestID)
				continue
			case "control_request":
				if !ctrlGroup.Start(f.RequestID, nil, func(reqCtx context.Context) ([]byte, error) { return run.control(reqCtx, f) }) {
					fail(errors.New("invalid Claude control request"))
				}
				continue
			}
			if run.pending != nil && f.Parent == "" {
				p := run.pending
				if f.Type == "user" && f.IsReplay && f.UUID == p.id && ctx.Err() == nil {
					if err := p.prepared.Commit(context.WithoutCancel(ctx)); err != nil {
						fail(fmt.Errorf("commit Claude guidance: %w", err))
						continue
					}
					run.controls.Delivered(p.guidance)
					run.bridge.AcceptSteer(run.output.toolIDs)
					clear(run.output.toolIDs)
					run.pending, recheck = nil, true
				} else if f.Type == "result" {
					if p.previousResult || f.InputUUID == p.id || slices.Contains(f.InputUUIDs, p.id) {
						fail(errors.New("Claude finished guidance without acknowledging it"))
					}
					p.previousResult = true
				}
			}
			if err := run.output.feedFrame(f, run.host); err != nil {
				fail(err)
			}
			if run.output.terminal {
				if run.pending != nil && ctx.Err() == nil {
					run.output.terminal, run.output.replyStart = false, len(run.output.stream.Order)
				} else {
					_ = stdin.Close()
				}
			}
		}
	}
}

func (run *streamRun) control(ctx context.Context, frame streamFrame) ([]byte, error) {
	request, err := external.DecodeJSON[struct {
		Subtype string          `json:"subtype"`
		Tool    string          `json:"tool_name"`
		Input   json.RawMessage `json:"input"`
	}](frame.Request)
	if err != nil {
		return nil, err
	}
	response := map[string]any{"behavior": "deny", "message": "This action is unavailable. Use product tools for managed content changes."}
	switch request.Subtype {
	case "can_use_tool":
		if request.Tool == "AskUserQuestion" {
			args, err := external.DecodeJSON[struct {
				Questions []struct {
					Question string                          `json:"question"`
					Options  []interaction.InteractionOption `json:"options"`
					Multiple bool                            `json:"multiSelect"`
				} `json:"questions"`
			}](request.Input)
			if err != nil {
				return nil, err
			}
			questions := make([]external.NativeQuestion, len(args.Questions))
			for i, q := range args.Questions {
				questions[i] = external.NativeQuestion{ID: q.Question, Prompt: q.Question, Options: q.Options, Multiple: q.Multiple}
			}
			if answers, err := external.AskNative(ctx, run.host, run.input, frame.RequestID, questions); err != nil {
				return nil, err
			} else if answers != nil {
				updated, err := external.DecodeJSON[map[string]any](request.Input)
				if err != nil {
					return nil, err
				}
				values := map[string]string{}
				for key, value := range answers {
					values[key] = strings.Join(value, ", ")
				}
				updated["answers"] = values
				response = map[string]any{"behavior": "allow", "updatedInput": updated}
			}
		} else if run.output.tools[request.Tool] || (run.output.ambientMCP && strings.HasPrefix(request.Tool, "mcp__") && !strings.HasPrefix(request.Tool, "mcp__denova__")) {
			if args, _ := external.DecodeJSON[struct {
				Unsandboxed bool `json:"dangerouslyDisableSandbox"`
			}](request.Input); !args.Unsandboxed {
				if allowed, err := external.ApproveNative(ctx, run.host, run.input, frame.RequestID, request.Tool+"\n"+string(request.Input)); err != nil {
					return nil, err
				} else if allowed {
					response = map[string]any{"behavior": "allow", "updatedInput": request.Input}
				}
			}
		}
	case "elicitation":
		// Claude's control protocol uses snake_case for the schema, unlike MCP and App Server's camelCase envelope.
		elicitation, err := external.DecodeJSON[struct {
			external.NativeElicitation
			Schema json.RawMessage `json:"requested_schema"`
		}](frame.Request)
		if err != nil {
			return nil, err
		}
		elicitation.NativeElicitation.Schema = elicitation.Schema
		body, err := external.ElicitNative(ctx, run.host, run.input, frame.RequestID, elicitation.NativeElicitation)
		if err != nil {
			return nil, err
		}
		if response, err = external.DecodeJSON[map[string]any](body); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("unsupported native control request %q", request.Subtype)
	}
	body, err := json.Marshal(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": frame.RequestID, "response": response}})
	return append(body, '\n'), err
}

type runFrame struct {
	frame streamFrame
	err   error
}

func scanRunFrames(ctx context.Context, reader io.Reader) <-chan runFrame {
	frames := make(chan runFrame, 64)
	send := func(frame runFrame) bool {
		select {
		case frames <- frame:
			return true
		case <-ctx.Done():
			return false
		}
	}
	go func() {
		defer close(frames)
		defer func() {
			if v := recover(); v != nil {
				send(runFrame{err: fmt.Errorf("read Claude stream: %v", v)})
			}
		}()
		if err := external.ScanNDJSON(reader, 32<<20, func(line []byte) error {
			frame, err := external.DecodeJSON[streamFrame](line)
			if err != nil {
				err = fmt.Errorf("decode Claude stream: %w", err)
			}
			if !send(runFrame{frame: frame, err: err}) {
				return external.ErrStopScan
			}
			return nil
		}); err != nil {
			send(runFrame{err: err})
		}
	}()
	return frames
}
