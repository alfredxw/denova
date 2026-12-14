// Package antigravity drives Antigravity CLI's native NDJSON headless protocol.
package antigravity

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"denova/internal/agents/runtime/external"
	"denova/internal/hostruntime"
	"github.com/Masterminds/semver/v3"
)

const (
	MinimumVersion        = "1.4.2"
	MinimumWindowsVersion = "1.4.4"
	catalogTimeout        = 40 * time.Second
)

var (
	ErrVersionUnsupported     = errors.New("unsupported Antigravity CLI version")
	errAuthenticationRequired = errors.New("Antigravity authentication required")
)

type ProcessOptions struct {
	Executable string
	Args       []string
}

type Client struct {
	external.CLIClient
	routerMu sync.Mutex
	bridges  *external.MCPRouter
}

func Connect(ctx context.Context, options ProcessOptions) (*Client, error) {
	if !filepath.IsAbs(options.Executable) {
		return nil, errors.New("Antigravity executable must be absolute")
	}
	c := &Client{CLIClient: external.NewCLIClient(options.Executable, options.Args, hostruntime.WithSystemProxy(ctx, os.Environ()))}
	setup, cancel := context.WithTimeout(ctx, external.InfrastructureTimeout)
	defer cancel()
	v, err := external.CheckVersion(setup, c.Command(setup, "--version"), "Antigravity CLI",
		func(s string) (string, bool) { s = strings.TrimSpace(s); return s, s != "" }, MinimumVersion, ErrVersionUnsupported)
	if err != nil {
		return nil, err
	}
	if runtime.GOOS == "windows" && v.LessThan(semver.MustParse(MinimumWindowsVersion)) {
		return nil, ErrVersionUnsupported
	}
	helpCmd := c.Command(setup, "--help")
	helpCmd.Stderr = nil
	helpOut, err := helpCmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("read Antigravity CLI capabilities: %w", err)
	}
	if help := string(helpOut); !strings.Contains(help, "--settings") || !strings.Contains(help, "--sandbox") {
		return nil, fmt.Errorf("%w: CLI lacks required --settings or --sandbox isolation flags", ErrVersionUnsupported)
	}
	c.VersionStr = v.String()
	slog.InfoContext(ctx, "[external-runtime] detected Antigravity CLI", "version", c.VersionStr)
	return c, nil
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
	return c.CLIClient.Close(func() {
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
