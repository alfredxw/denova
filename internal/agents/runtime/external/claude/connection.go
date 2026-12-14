package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"denova/config"
	"denova/internal/agents/runtime/external"
	"denova/internal/hostruntime"

	agentmodel "github.com/alfredxw/denova/agent/model"
)

const MinimumVersion = "2.1.314"

var ErrVersionUnsupported = errors.New("unsupported Claude Code version")

type ProcessOptions struct {
	Launch hostruntime.ClaudeLaunch
	API    *config.ResolvedModelSettings
}

type Client struct {
	external.CLIClient
	apiModel string
}

func Connect(ctx context.Context, options ProcessOptions) (*Client, error) {
	launch := options.Launch
	if !filepath.IsAbs(launch.Executable) {
		return nil, errors.New("Claude executable must be absolute")
	}
	env, apiModel := hostruntime.WithSystemProxy(ctx, os.Environ()), ""
	if options.API != nil {
		env, apiModel = apiEnvironment(env, *options.API), options.API.Model
	}
	c := &Client{CLIClient: external.NewCLIClient(launch.Executable, launch.Args, env), apiModel: apiModel}
	setup, cancel := context.WithTimeout(ctx, external.InfrastructureTimeout)
	defer cancel()
	v, err := external.CheckVersion(setup, c.Command(setup, "--version"), "Claude Code",
		func(s string) (string, bool) {
			if f := strings.Fields(s); len(f) > 0 {
				return f[0], true
			}
			return "", false
		}, MinimumVersion, ErrVersionUnsupported)
	if err != nil {
		return nil, err
	}
	c.VersionStr = v.String()
	slog.InfoContext(ctx, "[external-runtime] detected Claude Code", "version", c.VersionStr)
	return c, nil
}

func (c *Client) Close() error { return c.CLIClient.Close(nil) }

func (c *Client) InputEstimator(input external.Input) agentmodel.InputEstimator {
	model := ""
	if input.Selection.Claude != nil {
		model = input.Selection.Claude.Model
	}
	if input.Selection.ModelProfileID() != "" {
		model = c.apiModel
	}
	return external.ModelInputEstimator(model)
}

func (c *Client) Check(ctx context.Context) (state external.ConnectionState, err error) {
	state = external.ConnectionState{Status: "unavailable", ReasonKey: "agentRuntime.connectionFailed"}
	defer func() {
		if s, setErr := c.SetState(state, "Claude connection is closed"); setErr != nil {
			state, err = s, setErr
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, external.InfrastructureTimeout)
	defer cancel()
	if c.apiModel != "" {
		return external.ConnectionState{Status: "ready"}, nil
	}
	body, probeErr := c.Command(ctx, "auth", "status").Output()
	var auth struct {
		LoggedIn bool `json:"loggedIn"`
	}
	if decodeErr := json.Unmarshal(body, &auth); decodeErr != nil {
		return state, fmt.Errorf("read Claude authentication status: %w", errors.Join(probeErr, decodeErr))
	}
	if !auth.LoggedIn {
		return external.ConnectionState{Status: "auth_required"}, nil
	}
	if probeErr != nil {
		return state, probeErr
	}
	return external.ConnectionState{Status: "ready"}, nil
}

func (c *Client) Models(ctx context.Context) (external.Models, error) {
	ctx, cancel := context.WithTimeout(ctx, external.InfrastructureTimeout)
	defer cancel()
	dir, err := os.MkdirTemp("", "denova-claude-models-")
	if err != nil {
		return external.Models{}, err
	}
	defer os.RemoveAll(dir)
	cmd := c.Command(ctx, append(streamArguments(""), "--mcp-config", `{"mcpServers":{}}`, "--no-session-persistence")...)
	cmd.Dir, cmd.Env = dir, runEnvironment(cmd.Env)
	input, err := cmd.StdinPipe()
	if err != nil {
		return external.Models{}, err
	}
	defer input.Close()
	output, err := cmd.StdoutPipe()
	if err != nil {
		return external.Models{}, err
	}
	defer output.Close()
	if err := cmd.Start(); err != nil {
		return external.Models{}, err
	}
	defer func() { cancel(); _ = cmd.Wait() }()
	if err := json.NewEncoder(input).Encode(map[string]any{
		"type": "control_request", "request_id": "models", "request": map[string]any{"subtype": "initialize", "hooks": map[string]any{}},
	}); err != nil {
		return external.Models{}, err
	}
	var models external.Models
	found := false
	err = external.ScanNDJSON(output, 4<<20, func(line []byte) error {
		var frame struct {
			Type     string `json:"type"`
			Response struct {
				RequestID string          `json:"request_id"`
				Subtype   string          `json:"subtype"`
				Response  json.RawMessage `json:"response"`
			} `json:"response"`
		}
		if err := json.Unmarshal(line, &frame); err != nil {
			return err
		}
		if frame.Type != "control_response" || frame.Response.RequestID != "models" {
			return nil
		}
		if frame.Response.Subtype != "success" {
			return errors.New("Claude model discovery was rejected")
		}
		if models, err = decodeModels(frame.Response.Response); err != nil {
			return err
		}
		found = true
		return external.ErrStopScan
	})
	if err != nil {
		return external.Models{}, err
	}
	if !found {
		return external.Models{}, fmt.Errorf("Claude omitted its model catalog: %w", errors.Join(ctx.Err(), errors.New("initialization did not complete")))
	}
	return models, nil
}

func decodeModels(raw json.RawMessage) (external.Models, error) {
	var init struct {
		Models []struct {
			Value         string   `json:"value"`
			DisplayName   string   `json:"displayName"`
			Efforts       []string `json:"supportedEffortLevels"`
			DefaultEffort string   `json:"defaultEffort"`
		} `json:"models"`
	}
	if err := json.Unmarshal(raw, &init); err != nil {
		return external.Models{}, err
	}
	result := external.Models{Items: []external.Model{}}
	for _, m := range init.Models {
		if m.Value == "" || m.DisplayName == "" {
			return external.Models{}, errors.New("Claude returned an invalid model identity")
		}
		result.Items = append(result.Items, external.Model{ID: m.Value, DisplayName: m.DisplayName, Efforts: append([]string{}, m.Efforts...), DefaultEffort: m.DefaultEffort})
	}
	if len(result.Items) == 0 {
		return result, errors.New("Claude returned an empty model catalog")
	}
	result.DefaultID = result.Items[0].ID
	return result, nil
}

func apiEnvironment(base []string, model config.ResolvedModelSettings) []string {
	set := map[string]string{"ANTHROPIC_BASE_URL": strings.TrimSuffix(model.BaseURL, "/v1"), "ANTHROPIC_MODEL": model.Model}
	for _, family := range []string{"OPUS", "SONNET", "HAIKU", "FABLE"} {
		set["ANTHROPIC_DEFAULT_"+family+"_MODEL"] = model.Model
	}
	if model.APIKey != "" {
		set["ANTHROPIC_API_KEY"] = model.APIKey
	} else {
		set["ANTHROPIC_AUTH_TOKEN"] = "denova-local"
	}
	if len(model.Headers) > 0 {
		headers := make([]string, 0, len(model.Headers))
		for _, name := range slices.Sorted(maps.Keys(model.Headers)) {
			headers = append(headers, name+": "+model.Headers[name])
		}
		set["ANTHROPIC_CUSTOM_HEADERS"] = strings.Join(headers, "\n")
	}
	return external.FilterEnv(base, func(u string) bool {
		return strings.HasPrefix(u, "ANTHROPIC_") || strings.HasPrefix(u, "CLAUDE_CODE_USE_") ||
			strings.HasPrefix(u, "CLAUDE_CODE_SKIP_") || strings.HasPrefix(u, "CLAUDE_CODE_OAUTH_") ||
			u == "CLAUDE_CODE_API_KEY_HELPER_TTL_MS" || u == "CLAUDE_CODE_SUBAGENT_MODEL"
	}, set)
}
