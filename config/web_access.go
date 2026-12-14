package config

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
)

const (
	DefaultWebSearchMaxResults             = 10
	MaxWebSearchMaxResults                 = 20
	DefaultWebSearchProviderTimeoutSeconds = 10
	DefaultWebFetchMaxResponseKB           = 8 * 1024
	MaxWebFetchMaxResponseKB               = 64 * 1024
	DefaultWebFetchMaxContentChars         = 256 * 1024
	MaxWebFetchMaxContentChars             = 256 * 1024
)

type WebAccessSettings struct {
	SearchProvider               string                 `toml:"search_provider,omitempty" json:"search_provider,omitempty"`
	SearchFallback               string                 `toml:"search_fallback,omitempty" json:"search_fallback,omitempty"`
	DeepSeek                     *SearchServiceSettings `toml:"deepseek,omitempty" json:"deepseek,omitempty"`
	Perplexity                   *SearchServiceSettings `toml:"perplexity,omitempty" json:"perplexity,omitempty"`
	Tavily                       *SearchServiceSettings `toml:"tavily,omitempty" json:"tavily,omitempty"`
	SearXNGBaseURL               string                 `toml:"searxng_base_url,omitempty" json:"searxng_base_url,omitempty"`
	SearchMaxResults             *int                   `toml:"search_max_results,omitempty" json:"search_max_results,omitempty"`
	SearchProviderTimeoutSeconds *int                   `toml:"search_provider_timeout_seconds,omitempty" json:"search_provider_timeout_seconds,omitempty"`
	FetchMaxResponseKB           *int                   `toml:"fetch_max_response_kb,omitempty" json:"fetch_max_response_kb,omitempty"`
	FetchMaxContentChars         *int                   `toml:"fetch_max_content_chars,omitempty" json:"fetch_max_content_chars,omitempty"`
}

type WebAccessConfig struct {
	SearchProvider               string                 `toml:"search_provider,omitempty" json:"search_provider,omitempty"`
	SearchFallback               string                 `toml:"search_fallback,omitempty" json:"search_fallback,omitempty"`
	DeepSeek                     *SearchServiceSettings `toml:"deepseek,omitempty" json:"deepseek,omitempty"`
	Perplexity                   *SearchServiceSettings `toml:"perplexity,omitempty" json:"perplexity,omitempty"`
	Tavily                       *SearchServiceSettings `toml:"tavily,omitempty" json:"tavily,omitempty"`
	SearXNGBaseURL               string                 `toml:"searxng_base_url" json:"searxng_base_url"`
	SearchMaxResults             int                    `toml:"search_max_results" json:"search_max_results"`
	SearchProviderTimeoutSeconds int                    `toml:"search_provider_timeout_seconds" json:"search_provider_timeout_seconds"`
	FetchMaxResponseKB           int                    `toml:"fetch_max_response_kb" json:"fetch_max_response_kb"`
	FetchMaxContentChars         int                    `toml:"fetch_max_content_chars" json:"fetch_max_content_chars"`
}

type SearchServiceSettings struct {
	APIKey string `toml:"api_key,omitempty" json:"api_key,omitempty"`
	Mode   string `toml:"mode,omitempty" json:"mode,omitempty"`
}

var webAccessIntSpecs = []struct {
	name          string
	def, min, max int
}{
	{"SearchMaxResults", DefaultWebSearchMaxResults, 1, MaxWebSearchMaxResults},
	{"SearchProviderTimeoutSeconds", DefaultWebSearchProviderTimeoutSeconds, 0, 0},
	{"FetchMaxResponseKB", DefaultWebFetchMaxResponseKB, 1, MaxWebFetchMaxResponseKB},
	{"FetchMaxContentChars", DefaultWebFetchMaxContentChars, 1, MaxWebFetchMaxContentChars},
}

func (s WebAccessSettings) Validate() error {
	if !slices.Contains([]string{"", "builtin", "searxng", "deepseek", "perplexity", "tavily"}, s.SearchProvider) {
		return fmt.Errorf("unsupported search provider %q", s.SearchProvider)
	}
	if !slices.Contains([]string{"", "none", "builtin"}, s.SearchFallback) {
		return fmt.Errorf("unsupported search fallback %q", s.SearchFallback)
	}
	for _, svc := range []struct {
		name  string
		cfg   *SearchServiceSettings
		modes []string
	}{
		{"deepseek", s.DeepSeek, []string{""}},
		{"perplexity", s.Perplexity, []string{"", "web", "fast"}},
		{"tavily", s.Tavily, []string{"", "basic", "advanced"}},
	} {
		if svc.cfg != nil && !slices.Contains(svc.modes, svc.cfg.Mode) {
			return fmt.Errorf("unsupported %s search mode %q", svc.name, svc.cfg.Mode)
		}
	}
	return nil
}

func DefaultWebAccessConfig() WebAccessConfig {
	return WebAccessConfig{
		SearchMaxResults: DefaultWebSearchMaxResults, SearchProviderTimeoutSeconds: DefaultWebSearchProviderTimeoutSeconds,
		FetchMaxResponseKB: DefaultWebFetchMaxResponseKB, FetchMaxContentChars: DefaultWebFetchMaxContentChars,
	}
}

func DefaultWebAccessSettings() WebAccessSettings {
	return settingsFromWebAccessConfig(DefaultWebAccessConfig())
}

func MergeWebAccessSettings(parent, child WebAccessSettings) WebAccessSettings {
	out := mergePtrStruct(parent, child)
	if child.SearchProvider != "" {
		out.SearchProvider = child.SearchProvider
	}
	if child.SearchFallback != "" {
		out.SearchFallback = child.SearchFallback
	}
	if strings.TrimSpace(child.SearXNGBaseURL) != "" {
		out.SearXNGBaseURL = child.SearXNGBaseURL
	}
	return out
}

func ResolveWebAccessSettings(s WebAccessSettings) WebAccessConfig {
	s = sanitizeWebAccessSettings(s)
	var out WebAccessConfig
	ov, sv := reflect.ValueOf(&out).Elem(), reflect.ValueOf(&s).Elem()
	copyMatchingFields(ov, sv, nil)
	for _, spec := range webAccessIntSpecs {
		ov.FieldByName(spec.name).SetInt(int64(resolveInt(sv.FieldByName(spec.name).Interface().(*int), spec.def, spec.min, spec.max)))
	}
	return out
}

func ResolveWebAccessConfig(rt WebAccessConfig) WebAccessConfig {
	return ResolveWebAccessSettings(settingsFromWebAccessConfig(rt))
}

func settingsFromWebAccessConfig(rt WebAccessConfig) WebAccessSettings {
	var s WebAccessSettings
	sv, rv := reflect.ValueOf(&s).Elem(), reflect.ValueOf(&rt).Elem()
	copyMatchingFields(sv, rv, nil)
	s.SearXNGBaseURL = strings.TrimSpace(rt.SearXNGBaseURL)
	for _, spec := range webAccessIntSpecs {
		if v := int(rv.FieldByName(spec.name).Int()); v >= spec.min {
			sv.FieldByName(spec.name).Set(reflect.ValueOf(intPtr(v)))
		}
	}
	return sanitizeWebAccessSettings(s)
}

func sanitizeWebAccessSettings(s WebAccessSettings) WebAccessSettings {
	s.SearchProvider, s.SearchFallback = strings.TrimSpace(s.SearchProvider), strings.TrimSpace(s.SearchFallback)
	for _, svc := range []**SearchServiceSettings{&s.DeepSeek, &s.Perplexity, &s.Tavily} {
		if *svc != nil {
			cp := **svc
			cp.APIKey, cp.Mode = strings.TrimSpace(cp.APIKey), strings.TrimSpace(cp.Mode)
			*svc = &cp
		}
	}
	if v := strings.TrimRight(strings.TrimSpace(s.SearXNGBaseURL), "/"); v == "" || strings.Contains(v, "://") {
		s.SearXNGBaseURL = v
	} else if strings.HasPrefix(v, "//") {
		s.SearXNGBaseURL = "https:" + v
	} else {
		s.SearXNGBaseURL = "https://" + v
	}
	sv := reflect.ValueOf(&s).Elem()
	for _, spec := range webAccessIntSpecs {
		f := sv.FieldByName(spec.name)
		if next := clampIntPtr(f.Interface().(*int), spec.min, spec.max); next == nil {
			f.SetZero()
		} else {
			f.Set(reflect.ValueOf(next))
		}
	}
	return s
}
