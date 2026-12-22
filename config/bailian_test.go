package config

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	toml "github.com/pelletier/go-toml/v2"
)

func TestBailianNormalizeHostTokenPlanAndSuffixes(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  string
	}{
		{"token plan", DefaultBailianBaseURL, DefaultBailianBaseURL},
		{"trailing slash", DefaultBailianBaseURL + "/", DefaultBailianBaseURL},
		{"compatible suffix", DefaultBailianBaseURL + "/compatible-mode/v1", DefaultBailianBaseURL},
		{"compatible suffix trailing slash", DefaultBailianBaseURL + "/compatible-mode/v1/", DefaultBailianBaseURL},
		{"explicit billing workspace", "https://ws-123.cn-beijing.maas.aliyuncs.com", "https://ws-123.cn-beijing.maas.aliyuncs.com"},
		{"case and whitespace", "  https://TOKEN-PLAN.CN-BEIJING.MAAS.ALIYUNCS.COM/compatible-mode/v1/  ", DefaultBailianBaseURL},
		{"loopback localhost", "http://localhost:8080/compatible-mode/v1/", "http://localhost:8080"},
		{"loopback ipv4", "http://127.0.0.1:9999", "http://127.0.0.1:9999"},
		{"loopback ipv6", "http://[::1]:8080", "http://[::1]:8080"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NormalizeHost(tc.input)
			if err != nil {
				t.Fatalf("NormalizeHost(%q) returned error: %v", tc.input, err)
			}
			if got != tc.want {
				t.Fatalf("NormalizeHost(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

func TestBailianNormalizeHostErrorsAreSafeAndClassified(t *testing.T) {
	cases := []struct {
		name   string
		input  string
		target error
		secret string
	}{
		{"empty", "", ErrBailianUnconfigured, ""},
		{"whitespace", "   ", ErrBailianUnconfigured, ""},
		{"http external", "http://token-plan.cn-beijing.maas.aliyuncs.com", ErrBailianInvalidURL, ""},
		{"invalid scheme", "ftp://example.com", ErrBailianInvalidURL, ""},
		{"missing scheme", "token-plan.cn-beijing.maas.aliyuncs.com", ErrBailianInvalidURL, ""},
		{"credentials", "https://user:top-secret@example.com", ErrBailianInvalidURL, "top-secret"},
		{"fragment", "https://example.com/#fragment", ErrBailianInvalidURL, "fragment"},
		{"empty fragment", "https://example.com/#", ErrBailianInvalidURL, ""},
		{"query", "https://example.com/?token=query-secret", ErrBailianInvalidURL, "query-secret"},
		{"empty query", "https://example.com/?", ErrBailianInvalidURL, ""},
		{"unknown path", "https://example.com/api/v1", ErrBailianInvalidURL, ""},
		{"duplicate suffix", DefaultBailianBaseURL + "/compatible-mode/v1/compatible-mode/v1", ErrBailianInvalidURL, ""},
		{"missing host", "https://", ErrBailianInvalidURL, ""},
		{"empty port", "https://example.com:/", ErrBailianInvalidURL, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NormalizeHost(tc.input)
			if err == nil {
				t.Fatalf("NormalizeHost(%q) = %q, want error", tc.input, got)
			}
			if got != "" {
				t.Fatalf("NormalizeHost(%q) returned origin %q with error", tc.input, got)
			}
			if !errors.Is(err, tc.target) {
				t.Fatalf("NormalizeHost(%q) error = %v, want %v", tc.input, err, tc.target)
			}
			var configErr *BailianConfigError
			if !errors.As(err, &configErr) {
				t.Fatalf("NormalizeHost(%q) error type = %T, want *BailianConfigError", tc.input, err)
			}
			if configErr.ErrorKey() != tc.target.Error() {
				t.Fatalf("ErrorKey() = %q, want %q", configErr.ErrorKey(), tc.target.Error())
			}
			if err.Error() != tc.target.Error() {
				t.Fatalf("error text = %q, want key %q", err.Error(), tc.target.Error())
			}
			if tc.secret != "" && strings.Contains(err.Error(), tc.secret) {
				t.Fatalf("error leaked input secret: %q", err.Error())
			}
		})
	}
}

func TestBailianAddressHelpersNormalizeBaseURL(t *testing.T) {
	const origin = DefaultBailianBaseURL
	baseInputs := []string{
		origin,
		origin + "/",
		origin + "/compatible-mode/v1",
		origin + "/compatible-mode/v1/",
	}
	for _, base := range baseInputs {
		t.Run(base, func(t *testing.T) {
			native, err := NativeURL(base, "/services/audio/tts/SpeechSynthesizer")
			if err != nil {
				t.Fatalf("NativeURL() error: %v", err)
			}
			if want := origin + "/api/v1/services/audio/tts/SpeechSynthesizer"; native != want {
				t.Fatalf("NativeURL() = %q, want %q", native, want)
			}
			openAI, err := OpenAIBaseURL(base)
			if err != nil {
				t.Fatalf("OpenAIBaseURL() error: %v", err)
			}
			if want := origin + "/compatible-mode/v1"; openAI != want {
				t.Fatalf("OpenAIBaseURL() = %q, want %q", openAI, want)
			}
			systemOne, err := SystemOneURL(base)
			if err != nil {
				t.Fatalf("SystemOneURL() error: %v", err)
			}
			if want := origin + "/compatible-mode/v1/systemone"; systemOne != want {
				t.Fatalf("SystemOneURL() = %q, want %q", systemOne, want)
			}
			template, err := BailianSystemOneURL(base)
			if err != nil {
				t.Fatalf("BailianSystemOneURL() error: %v", err)
			}
			if template != systemOne {
				t.Fatalf("BailianSystemOneURL() = %q, want %q", template, systemOne)
			}
		})
	}
}

func TestBailianAddressHelpersCoverModelProtocols(t *testing.T) {
	const origin = DefaultBailianBaseURL
	wanURL, err := NativeURL(origin, "/services/aigc/multimodal-generation/generation")
	if err != nil {
		t.Fatal(err)
	}
	if want := origin + "/api/v1/services/aigc/multimodal-generation/generation"; wanURL != want {
		t.Fatalf("wan URL = %q, want %q", wanURL, want)
	}
	openAI, err := OpenAIBaseURL(origin)
	if err != nil {
		t.Fatal(err)
	}
	if want := origin + "/compatible-mode/v1"; openAI != want {
		t.Fatalf("OpenAI base = %q, want %q", openAI, want)
	}
	if got := openAI + "/images/generations"; got != origin+"/compatible-mode/v1/images/generations" {
		t.Fatalf("qwen image URL = %q", got)
	}
	systemOne, err := SystemOneURL(origin)
	if err != nil {
		t.Fatal(err)
	}
	if want := origin + "/compatible-mode/v1/systemone"; systemOne != want {
		t.Fatalf("system one URL = %q, want %q", systemOne, want)
	}
}

func TestBailianAddressHelpersRejectInvalidInputs(t *testing.T) {
	const origin = DefaultBailianBaseURL
	invalidBase := "https://user:secret@example.com"
	if _, err := NativeURL(invalidBase, "/services/audio/tts/SpeechSynthesizer"); !errors.Is(err, ErrBailianInvalidURL) || strings.Contains(err.Error(), "secret") {
		t.Fatalf("NativeURL invalid base error = %v", err)
	}
	if _, err := OpenAIBaseURL(""); !errors.Is(err, ErrBailianUnconfigured) {
		t.Fatalf("OpenAIBaseURL empty base error = %v", err)
	}
	if _, err := SystemOneURL("http://example.com"); !errors.Is(err, ErrBailianInvalidURL) {
		t.Fatalf("SystemOneURL non-loopback http error = %v", err)
	}
	for _, path := range []string{"", "services/audio/tts/SpeechSynthesizer", "/services?x=1", "/services#fragment", "/services//tts", "/services tts", "/services\n"} {
		if got, err := NativeURL(origin, path); err == nil || got != "" {
			t.Fatalf("NativeURL(%q) = %q, %v; want error", path, got, err)
		}
	}
}

func TestBailianEndpointSettingsRoundTrip(t *testing.T) {
	settings := BailianEndpointSettings{
		ID:      "bailian",
		Name:    "Aliyun Bailian",
		BaseURL: DefaultBailianBaseURL,
		APIKey:  "sk-test-key",
	}
	encodedJSON, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"id":"bailian"`, `"name":"Aliyun Bailian"`, `"base_url":"` + DefaultBailianBaseURL + `"`, `"api_key":"sk-test-key"`} {
		if !strings.Contains(string(encodedJSON), field) {
			t.Fatalf("JSON %s missing %s", encodedJSON, field)
		}
	}
	var fromJSON BailianEndpointSettings
	if err := json.Unmarshal(encodedJSON, &fromJSON); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(fromJSON, settings) {
		t.Fatalf("JSON round trip = %#v, want %#v", fromJSON, settings)
	}
	encodedTOML, err := toml.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	var fromTOML BailianEndpointSettings
	if err := toml.Unmarshal(encodedTOML, &fromTOML); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(fromTOML, settings) {
		t.Fatalf("TOML round trip = %#v, want %#v", fromTOML, settings)
	}
}
