// Package grok drives Grok Build's headless single-turn channel.
package grok

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"denova/internal/agents/runtime/external"
	"denova/internal/hostruntime"
)

const MinimumVersion = "1.0.62"

var (
	ErrVersionUnsupported     = errors.New("unsupported Grok Build version")
	errAuthenticationRequired = errors.New("Grok authentication required")
)

type ProcessOptions struct {
	Executable string
	Args       []string
}

type Client struct {
	external.CLIClient
}

// PayloadBudget reports the headless channel's whole prompt payload budget and media reserve.
func (*Client) PayloadBudget() (payload, mediaReserve int, ok bool) {
	return maxPromptPayloadBytes, promptEnvelopeBytes + promptMediaFloorBytes, true
}

func Connect(ctx context.Context, options ProcessOptions) (*Client, error) {
	if !filepath.IsAbs(options.Executable) {
		return nil, errors.New("Grok executable must be absolute")
	}
	c := &Client{CLIClient: external.NewCLIClient(options.Executable, options.Args, hostruntime.WithSystemProxy(ctx, os.Environ()))}
	setup, cancel := context.WithTimeout(ctx, external.InfrastructureTimeout)
	defer cancel()
	v, err := external.CheckVersion(setup, c.Command(setup, "--version"), "Grok Build",
		func(s string) (string, bool) {
			fields := strings.Fields(s)
			if len(fields) < 2 || fields[0] != "grok" {
				return "", false
			}
			return fields[1], true
		}, MinimumVersion, ErrVersionUnsupported)
	if err != nil {
		return nil, err
	}
	c.VersionStr = v.String()
	return c, nil
}

func (c *Client) Version() string { return "headless-v1/" + c.VersionStr }
func (c *Client) Close() error    { return c.CLIClient.Close(nil) }

func (c *Client) Check(ctx context.Context) (external.ConnectionState, error) {
	state, _, err := c.Probe(ctx)
	return state, err
}

func (c *Client) Probe(ctx context.Context) (external.ConnectionState, external.Models, error) {
	return c.ProbeCatalog(ctx, external.ProbeOptions{
		ClosedErr: "Grok connection is closed",
		Fetch:     c.Models,
		AuthErr:   errAuthenticationRequired,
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
	if decodeErr != nil {
		return external.Models{}, decodeErr
	}
	return models, nil
}

func unauthenticated(diagnostics string) bool {
	for _, marker := range []string{"not authenticated", "not logged in", "Please sign in", "sign in to"} {
		if strings.Contains(diagnostics, marker) {
			return true
		}
	}
	return false
}

func decodeModels(body string) (external.Models, error) {
	result := external.Models{Items: []external.Model{}}
	seen := map[string]bool{}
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
		fields := strings.Fields(name)
		if len(fields) == 0 || seen[fields[0]] {
			continue
		}
		seen[fields[0]] = true
		result.Items = append(result.Items, external.Model{ID: fields[0], DisplayName: fields[0], Efforts: []string{}})
	}
	if len(result.Items) == 0 {
		return result, errors.New("Grok returned an empty model catalog")
	}
	if result.DefaultID == "" || !seen[result.DefaultID] {
		result.DefaultID = result.Items[0].ID
	}
	return result, nil
}
