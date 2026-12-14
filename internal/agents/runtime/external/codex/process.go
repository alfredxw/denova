package codex

import (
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

	"denova/config"
	"denova/internal/agents/runtime/external"
	"denova/internal/hostruntime"

	agentmodel "github.com/alfredxw/denova/agent/model"
)

const MinimumVersion = "0.130.0"

var ErrVersionUnsupported = errors.New("unsupported App Server version")

type ProcessOptions struct {
	Executable, Home string
	API              *config.ResolvedModelSettings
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
		_ = os.RemoveAll(cwd)
		return nil, err
	}
	writer, err := cmd.StdinPipe()
	if err != nil {
		_ = reader.Close()
		_ = os.RemoveAll(cwd)
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = reader.Close()
		_ = writer.Close()
		_ = os.RemoveAll(cwd)
		return nil, fmt.Errorf("start App Server: %w", err)
	}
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
	var initialized struct {
		CodexHome string `json:"codexHome"`
	}
	if err := c.call(setup, "initialize", map[string]any{"clientInfo": map[string]string{"name": "denova", "version": "1"}, "capabilities": map[string]bool{"experimentalApi": true}}, &initialized); err != nil {
		_ = c.Close()
		return nil, err
	}
	var reported os.FileInfo
	if filepath.IsAbs(initialized.CodexHome) {
		reported, _ = os.Stat(initialized.CodexHome)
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
	set := map[string]string{}
	provider := map[string]string{"name": "Denova", "base_url": model.BaseURL, "wire_api": "responses"}
	if model.APIKey != "" {
		provider["env_key"], set["DENOVA_RUNTIME_API_KEY"] = "DENOVA_RUNTIME_API_KEY", model.APIKey
	}
	quote := func(v string) string { encoded, _ := json.Marshal(v); return string(encoded) }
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
	var fields []string
	for _, k := range []string{"name", "base_url", "wire_api", "env_key"} {
		if v, ok := provider[k]; ok {
			fields = append(fields, k+"="+quote(v))
		}
	}
	fields = append(fields, "requires_openai_auth=false", "env_http_headers={"+strings.Join(headerFields, ",")+"}")
	return append(args, "-c", "model_provider="+quote(pid), "-c", "model_providers."+pid+"={"+strings.Join(fields, ",")+"}"), env
}

func (c *Client) InputEstimator(input external.Input) agentmodel.InputEstimator {
	model := ""
	if input.Selection.Codex != nil {
		model = input.Selection.Codex.Model
	}
	if input.Selection.ModelProfileID() != "" {
		model = c.apiModel
	}
	return external.ModelInputEstimator(model)
}

func (c *Client) Status() external.ConnectionState {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return external.ConnectionState{Status: "unavailable", ReasonKey: "agentRuntime.connectionLost"}
	}
	if c.accountStatus == "" {
		return external.ConnectionState{Status: "unchecked"}
	}
	return external.ConnectionState{Status: c.accountStatus}
}

func (c *Client) Check(ctx context.Context) (external.ConnectionState, error) {
	ctx, cancel := context.WithTimeout(ctx, external.InfrastructureTimeout)
	defer cancel()
	var resp struct {
		Account *struct {
			Type string `json:"type"`
		} `json:"account"`
		RequiresAuth bool `json:"requiresOpenaiAuth"`
	}
	if err := c.call(ctx, "account/read", map[string]bool{"refreshToken": false}, &resp); err != nil {
		c.mu.Lock()
		c.accountStatus = "unavailable"
		c.mu.Unlock()
		return external.ConnectionState{}, err
	}
	status := "ready"
	if resp.RequiresAuth && resp.Account == nil {
		status = "auth_required"
	} else if resp.Account != nil && resp.Account.Type != "apiKey" && resp.Account.Type != "chatgpt" {
		status = "incompatible"
	}
	c.mu.Lock()
	c.accountStatus = status
	c.mu.Unlock()
	return c.Status(), nil
}

func (c *Client) Models(ctx context.Context) (external.Models, error) {
	ctx, cancel := context.WithTimeout(ctx, external.InfrastructureTimeout)
	defer cancel()
	result := external.Models{Items: []external.Model{}}
	cursor, seen := "", map[string]bool{}
	for {
		var page struct {
			Data []struct {
				Model       string `json:"model"`
				DisplayName string `json:"displayName"`
				Default     bool   `json:"isDefault"`
				Hidden      bool   `json:"hidden"`
				Efforts     []struct {
					Effort string `json:"reasoningEffort"`
				} `json:"supportedReasoningEfforts"`
				DefaultEffort string `json:"defaultReasoningEffort"`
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
	var update struct {
		Mode *string `json:"authMode"`
	}
	if json.Unmarshal(msg.Params, &update) != nil {
		c.fail(errors.New("invalid account update"))
		return true
	}
	status := "auth_required"
	if update.Mode != nil {
		if *update.Mode == "apikey" || *update.Mode == "chatgpt" {
			status = "ready"
		} else {
			status = "incompatible"
		}
	}
	c.mu.Lock()
	c.accountStatus = status
	c.mu.Unlock()
	return true
}
