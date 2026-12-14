package antigravity

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"denova/config"
	"denova/internal/agents/runtime/external"

	agentschema "github.com/alfredxw/denova/agent/schema"
	"gopkg.in/yaml.v3"
)

// exitGrace bounds waiting for the CLI to exit after its authoritative terminal frame.
var exitGrace = 5 * time.Second

var quotedConversationNotFound = regexp.MustCompile(`conversation "[^"\s]+" not found`)

func (c *Client) Run(ctx context.Context, input external.Input, host external.Host) (result external.Result, runErr error) {
	if input.Selection.Kind != config.RuntimeAntigravity || input.Selection.Antigravity == nil || host == nil {
		return result, errors.New("Antigravity attempt requires its own settings and host")
	}
	if err := external.NormalizeTurnOrSummarize(&input, "Antigravity CLI"); err != nil {
		return result, err
	}
	operation := string(input.Mode)
	if operation == "" {
		operation = "turn"
	}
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
	result = output.complete(input.CumulativeUsage)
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
	content.WriteString("---\n")
	content.Write(frontmatter)
	content.WriteString("---\n\n# System Prompt\n")
	content.WriteString(input.Instructions)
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
	ext := map[string]string{"image/png": ".png", "image/gif": ".gif", "image/webp": ".webp"}[att.MediaType]
	if ext == "" {
		ext = ".jpg"
	}
	name := prefix + ext
	return name, os.WriteFile(filepath.Join(dir, name), data, 0o600)
}

func encodeInput(input external.Input, media stagedMedia) ([]byte, error) {
	prompt, err := external.EncodeHistoryPrompt(input, "", true, func(idx int, _ external.Message, out *strings.Builder) error {
		if idx < len(media.History) && len(media.History[idx]) > 0 {
			out.WriteString("Media for the record above:\n")
			for _, name := range media.History[idx] {
				out.WriteString("@" + name + "\n")
			}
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
	containsAny := func(markers ...string) bool {
		for _, m := range markers {
			if strings.Contains(msg, m) {
				return true
			}
		}
		return false
	}
	if quotedConversationNotFound.MatchString(msg) || containsAny("conversation not found", "session not found", "unknown conversation", "conversation does not exist") {
		return fmt.Errorf("%w: %w", external.ErrSessionUnavailable, err)
	}
	if containsAny("content safety", "prohibited use policy", "sensitive words", "blocked by content", "policy violation", "content policy") {
		return external.MarkContentPolicy(err)
	}
	if containsAny("eof", "timeout", "deadline", "connection reset", "reset by peer", "broken pipe", "connection refused", "tls handshake", "bad record mac") {
		return external.RetryableError(err)
	}
	return err
}
