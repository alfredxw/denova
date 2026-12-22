package config

import (
	"net/url"
	"strings"
)

const (
	// DefaultBailianBaseURL is the single Token Plan Base URL. Billing-based
	// Bailian accounts use their console-provided workspace URL instead.
	DefaultBailianBaseURL = "https://token-plan.cn-beijing.maas.aliyuncs.com"

	// BailianNativePrefix is the DashScope-native API prefix.
	BailianNativePrefix = "/api/v1"
	// BailianCompatiblePath is the OpenAI-compatible API base path.
	BailianCompatiblePath = "/compatible-mode/v1"
	// BailianSystemOnePath is the System One endpoint path.
	BailianSystemOnePath = "/compatible-mode/v1/systemone"

	// BailianErrorUnconfigured is the localization key for missing Bailian
	// connection settings.
	BailianErrorUnconfigured = "bailian.error.unconfigured"
	// BailianErrorInvalidURL is the localization key for invalid Bailian URLs.
	BailianErrorInvalidURL = "bailian.error.url"
)

// BailianEndpointSettings is the shared Base URL and credential used by every
// Bailian capability. Every protocol address is derived from BaseURL.
type BailianEndpointSettings struct {
	ID      string `toml:"id,omitempty" json:"id,omitempty"`
	Name    string `toml:"name,omitempty" json:"name,omitempty"`
	BaseURL string `toml:"base_url,omitempty" json:"base_url,omitempty"`
	APIKey  string `toml:"api_key,omitempty" json:"api_key,omitempty"`
}

// BailianConfigError is a safe, localizable configuration error. It never
// carries the raw URL or API key in its message.
type BailianConfigError struct {
	Key string
}

func (err *BailianConfigError) Error() string {
	if err == nil {
		return ""
	}
	return err.Key
}

func (err *BailianConfigError) ErrorKey() string {
	if err == nil {
		return ""
	}
	return err.Key
}

func (err *BailianConfigError) Is(target error) bool {
	other, ok := target.(*BailianConfigError)
	return ok && err != nil && other != nil && err.Key == other.Key
}

var (
	// ErrBailianUnconfigured reports missing Bailian Base URL configuration.
	ErrBailianUnconfigured = &BailianConfigError{Key: BailianErrorUnconfigured}
	// ErrBailianInvalidURL reports an unsupported or unsafe Bailian URL.
	ErrBailianInvalidURL = &BailianConfigError{Key: BailianErrorInvalidURL}
)

// NormalizeHost converts a Bailian Base URL into its canonical origin. It
// accepts an origin, a trailing slash, or the known /compatible-mode/v1 suffix.
// HTTPS is required; plain HTTP is allowed only for loopback hosts used by
// local tests and proxies.
func NormalizeHost(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", ErrBailianUnconfigured
	}
	if strings.ContainsAny(raw, " \t\r\n") || strings.Contains(raw, "#") {
		return "", ErrBailianInvalidURL
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Opaque != "" || parsed.Host == "" || parsed.Hostname() == "" {
		return "", ErrBailianInvalidURL
	}
	scheme := strings.ToLower(parsed.Scheme)
	switch scheme {
	case "https":
	case "http":
		if !isBailianLoopbackHost(parsed.Hostname()) {
			return "", ErrBailianInvalidURL
		}
	default:
		return "", ErrBailianInvalidURL
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return "", ErrBailianInvalidURL
	}
	if strings.HasSuffix(parsed.Host, ":") {
		return "", ErrBailianInvalidURL
	}
	path := strings.TrimRight(parsed.EscapedPath(), "/")
	if path != "" && path != BailianCompatiblePath {
		return "", ErrBailianInvalidURL
	}
	return scheme + "://" + strings.ToLower(parsed.Host), nil
}

// NativeURL builds a DashScope-native API address from a Bailian Base URL.
// apiPath must start with "/" and must not contain a query or fragment.
func NativeURL(baseURL, apiPath string) (string, error) {
	origin, err := NormalizeHost(baseURL)
	if err != nil {
		return "", err
	}
	if apiPath == "" || !strings.HasPrefix(apiPath, "/") || strings.ContainsAny(apiPath, "?#") || strings.Contains(apiPath, "//") {
		return "", ErrBailianInvalidURL
	}
	for _, r := range apiPath {
		if r <= ' ' || r == 0x7f {
			return "", ErrBailianInvalidURL
		}
	}
	return origin + BailianNativePrefix + apiPath, nil
}

// OpenAIBaseURL builds the OpenAI-compatible API base URL from a Bailian Base
// URL.
func OpenAIBaseURL(baseURL string) (string, error) {
	origin, err := NormalizeHost(baseURL)
	if err != nil {
		return "", err
	}
	return origin + BailianCompatiblePath, nil
}

// SystemOneURL builds the System One request URL from a Bailian Base URL.
func SystemOneURL(baseURL string) (string, error) {
	origin, err := NormalizeHost(baseURL)
	if err != nil {
		return "", err
	}
	return origin + BailianSystemOnePath, nil
}

// BailianSystemOneURL is the named connection-template helper for the Bailian
// System One endpoint.
func BailianSystemOneURL(baseURL string) (string, error) {
	return SystemOneURL(baseURL)
}

func isBailianLoopbackHost(host string) bool {
	switch strings.ToLower(strings.TrimSuffix(host, ".")) {
	case "localhost", "127.0.0.1", "::1":
		return true
	default:
		return false
	}
}
