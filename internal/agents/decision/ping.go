package decision

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"denova/config"
)

// ErrPingConfiguration reports an inline connection-test configuration that
// failed local validation before any provider request was attempted.
var ErrPingConfiguration = errors.New("decision ping configuration is invalid")

// PingResult is the safe connection-test response returned to settings.
type PingResult struct {
	OK        bool   `json:"ok"`
	LatencyMS int64  `json:"latency_ms"`
	Model     string `json:"model"`
}

// Ping validates one inline decision endpoint/profile and sends a minimal
// System One choice question through the same Evaluate path used by scenes.
// Provider failures stay limited to Evaluate's safe diagnostics and never
// include the API key or raw provider response body.
func Ping(ctx context.Context, endpoint config.DecisionEndpointSettings, profile config.DecisionProfileSettings) (PingResult, error) {
	model := strings.TrimSpace(profile.Model)
	if model == "" {
		return PingResult{}, fmt.Errorf("%w: model is required", ErrPingConfiguration)
	}
	address := strings.TrimSpace(endpoint.Endpoint)
	parsed, err := url.Parse(address)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.User != nil {
		return PingResult{}, fmt.Errorf("%w: endpoint must be a valid HTTP or HTTPS URL without credentials", ErrPingConfiguration)
	}
	const (
		endpointID = "__decision_ping_endpoint__"
		profileID  = "__decision_ping_profile__"
	)
	settings := &config.DecisionSettings{
		Enabled:          true,
		DefaultProfileID: profileID,
		Endpoints: []config.DecisionEndpointSettings{{
			ID:       endpointID,
			Endpoint: parsed.String(),
			APIKey:   strings.TrimSpace(endpoint.APIKey),
		}},
		Profiles: []config.DecisionProfileSettings{{
			ID:         profileID,
			EndpointID: endpointID,
			Model:      model,
		}},
	}
	questions := map[string]Question{
		"connection": Choice(
			"This is a connection test. Select the ready option.",
			map[string]string{
				"ready":     "The connection is ready.",
				"not_ready": "The connection is not ready.",
			},
		),
	}
	started := time.Now()
	if _, err := Evaluate(ctx, settings, "connection_test", map[string]any{"test": "connection"}, questions); err != nil {
		return PingResult{}, fmt.Errorf("decision ping: %w", err)
	}
	return PingResult{
		OK:        true,
		LatencyMS: time.Since(started).Milliseconds(),
		Model:     model,
	}, nil
}
