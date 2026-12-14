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
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"denova/config"
	"denova/internal/agents/runtime/external"

	agentschema "github.com/alfredxw/denova/agent/schema"
	"github.com/pelletier/go-toml/v2"
	"golang.org/x/image/draw"

	_ "image/gif"
	_ "image/png"
)

const (
	maxPromptPayloadBytes = 120 << 10
	promptEnvelopeBytes   = 1024
	promptMediaFloorBytes = 8 << 10
)

var hostTools = []string{"todo_write", "search_tool", "use_tool"}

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
	allowed := map[string]bool{
		"model": true, "name": true, "base_url": true, "api_base_url": true, "api_backend": true,
		"api_key": true, "env_key": true, "extra_headers": true, "temperature": true, "top_p": true,
		"context_window": true, "max_completion_tokens": true, "supports_reasoning_effort": true,
		"reasoning_effort": true, "reasoning_efforts": true, "model_provider": true,
	}
	result, custom := map[string]any{}, false
	for _, section := range []string{"model", "model_providers"} {
		entries, _ := source[section].(map[string]any)
		filtered := map[string]any{}
		for name, raw := range entries {
			entry, _ := raw.(map[string]any)
			kept := map[string]any{}
			for k, v := range entry {
				if allowed[k] {
					kept[k] = v
				}
			}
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
		selected := map[string]any{}
		for _, name := range []string{"default", "default_reasoning_effort", "allowed_models"} {
			if v, ok := models[name]; ok {
				selected[name] = v
			}
		}
		if len(selected) > 0 {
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
		w, h := b.Dx(), b.Dy()
		scaled := src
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
