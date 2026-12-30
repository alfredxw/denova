package speech

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"

	"denova/config"
)

// synthesizeOpenAI preserves the legacy OpenAI-compatible wire shape: a single
// JSON body with model, voice, input and response_format posted to Endpoint.
func synthesizeOpenAI(ctx context.Context, settings config.SpeechSettings, input string) ([]byte, error) {
	endpoint := strings.TrimSpace(settings.Endpoint)
	if endpoint == "" || strings.TrimSpace(settings.Model) == "" || strings.TrimSpace(settings.Voice) == "" {
		return nil, Unconfigured
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Fragment != "" {
		return nil, InvalidURL
	}
	if err := validateInput(input); err != nil {
		return nil, err
	}
	body, err := json.Marshal(struct {
		Model  string `json:"model"`
		Voice  string `json:"voice"`
		Input  string `json:"input"`
		Format string `json:"response_format"`
	}{strings.TrimSpace(settings.Model), strings.TrimSpace(settings.Voice), input, legacyAudioType})
	if err != nil {
		return nil, InvalidInput
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, InvalidURL
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "audio/mpeg")
	if key := strings.TrimSpace(settings.APIKey); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	client := &http.Client{Timeout: requestTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, Network
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == 401 || res.StatusCode == 403:
		return nil, Auth
	case res.StatusCode == 400 || res.StatusCode == 404 || res.StatusCode == 422:
		return nil, ModelVoice
	case res.StatusCode == 429:
		return nil, RateLimit
	case res.StatusCode != http.StatusOK:
		return nil, Service
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxAudioBytes+1))
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, Network
	}
	if err := validateAudio(data, legacyAudioType); err != nil {
		return nil, err
	}
	return data, nil
}
