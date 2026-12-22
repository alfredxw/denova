package providers

import (
	"strings"
	"testing"
)

func TestLookupModelLimitsMatchesCatalogEntriesByModelID(t *testing.T) {
	for _, test := range []struct {
		provider ProviderID
		model    string
		context  int
		maxOut   int
	}{
		{ProviderDeepSeek, "deepseek-v4-flash", 1_048_576, 393_216},
		{ProviderDeepSeek, "deepseek-v4-pro", 1_048_576, 393_216},
		{ProviderOpenAICompatible, "deepseek-v4-pro", 1_048_576, 393_216},
		{ProviderDeepSeek, "deepseek-flash", 1_048_576, 393_216},
		{ProviderDeepSeek, "deepseek-chat", 1_048_576, 393_216},
		{ProviderDeepSeek, "deepseek-reasoner", 1_048_576, 393_216},
		{ProviderOpenAI, "gpt-6.3-astra", 1_050_000, 128_000},
		{ProviderOpenAI, "GPT-5.6-Sol", 1_050_000, 128_000},
		{ProviderOpenAICompatible, "gpt-5.4", 1_050_000, 128_000},
		{ProviderOpenAICompatible, "gpt-5", 400_000, 128_000},
		{ProviderOpenAI, "gpt-4.1", 1_047_576, 32_768},
		{ProviderOpenAI, "gpt-4o-mini", 128_000, 16_384},
		{ProviderAnthropic, "claude-fable-5", 1_000_000, 128_000},
		{ProviderAnthropic, "claude-opus-5", 1_000_000, 128_000},
		{ProviderAnthropic, "claude-sonnet-5-20270101", 1_000_000, 128_000},
		{ProviderAnthropic, "claude-haiku-5", 1_000_000, 128_000},
		{ProviderAnthropic, "claude-mythos-5", 1_000_000, 128_000},
		{ProviderAnthropic, "claude-opus-4-8", 1_000_000, 128_000},
		{ProviderAnthropic, "claude-sonnet-4-6", 1_000_000, 128_000},
		{ProviderAnthropic, "claude-haiku-4-5", 200_000, 64_000},
		{ProviderAnthropic, "claude-sonnet-4-5", 200_000, 64_000},
		{ProviderAnthropic, "claude-opus-4-5", 200_000, 64_000},
		{ProviderGoogle, "gemini-4-carbon", 1_048_576, 1_048_576},
		{ProviderGoogle, "gemini-3.8-flash", 1_048_576, 65_536},
		{ProviderGoogle, "gemini-3.6-flash", 1_000_000, 65_536},
		{ProviderGoogle, "gemini-3.1-pro-preview", 1_048_576, 65_536},
		{ProviderGoogle, "gemini-2.5-pro", 1_048_576, 65_536},
		{ProviderOpenAICompatible, "qwen4-max", 1_000_000, 262_144},
		{ProviderOpenAICompatible, "qwen4-35b-a3b", 1_000_000, 262_144},
		{ProviderOpenAICompatible, "qwen3.8-max", 1_000_000, 131_072},
		{ProviderOpenAICompatible, "qwen3.7-plus", 1_000_000, 131_072},
		{ProviderOpenAICompatible, "kimi-k3.1-pro", 1_048_576, 1_048_576},
		{ProviderOpenAICompatible, "kimi-k3", 1_048_576, 1_048_576},
		{ProviderOpenAICompatible, "kimi-k2.5", 262_144, 32_768},
		{ProviderOpenAICompatible, "glm-5.4", 1_000_000, 131_072},
		{ProviderOpenAICompatible, "glm-5-turbo", 202_752, 131_072},
		{ProviderMiniMax, "MiniMax-M2.7-highspeed", 204_800, 131_072},
		{ProviderMiniMaxCN, "minimax-m4", 1_000_000, 262_144},
	} {
		t.Run(test.model, func(t *testing.T) {
			limits, ok := LookupModelLimits(test.provider, test.model)
			if !ok {
				t.Fatalf("limits for %s/%s were not found", test.provider, test.model)
			}
			if limits.ContextWindowTokens != test.context || limits.MaxOutputTokens != test.maxOut {
				t.Fatalf("limits for %s/%s = %+v, want context=%d max=%d", test.provider, test.model, limits, test.context, test.maxOut)
			}
		})
	}
}

func TestLookupModelLimitsPrefersLongestPrefix(t *testing.T) {
	for _, test := range []struct {
		model   string
		context int
		maxOut  int
	}{
		// gpt-5.4-mini must not inherit gpt-5.4's 1.05M context window.
		{model: "gpt-5.4-mini-2026", context: 400_000, maxOut: 128_000},
		// gpt-5-pro must not inherit gpt-5's 128K max output.
		{model: "gpt-5-pro", context: 400_000, maxOut: 272_000},
		// gpt-5.6 overrides the gpt-5 family prefix via the '.' separator.
		{model: "gpt-5.6", context: 1_050_000, maxOut: 128_000},
		// gemini-3.8-flash has 1M context while gemini-2.5 does not apply.
		{model: "gemini-3.8-flash-preview", context: 1_048_576, maxOut: 65_536},
		// gemini-3.6-flash must beat gemini-3's context window.
		{model: "gemini-3.6-flash", context: 1_000_000, maxOut: 65_536},
		// minimax-m2 family matching uses the '.' separator.
		{model: "MiniMax-M2.1", context: 204_800, maxOut: 131_072},
		// kimi-k3.1 must beat kimi-k3.
		{model: "kimi-k3.1", context: 1_048_576, maxOut: 1_048_576},
	} {
		t.Run(test.model, func(t *testing.T) {
			limits, ok := LookupModelLimits(ProviderOpenAICompatible, test.model)
			if !ok || limits.ContextWindowTokens != test.context || limits.MaxOutputTokens != test.maxOut {
				t.Fatalf("limits for %q = %+v, %t; want context=%d max=%d", test.model, limits, ok, test.context, test.maxOut)
			}
		})
	}
}

func TestKnownModelLimitsCatalogShapeAndOrder(t *testing.T) {
	catalog := KnownModelLimits()
	if len(catalog) == 0 {
		t.Fatal("official model limits catalog must not be empty")
	}
	seen := make(map[string]struct{}, len(catalog))
	for _, entry := range catalog {
		if entry.ID == "" || strings.TrimSpace(entry.ID) != entry.ID || strings.ToLower(entry.ID) != entry.ID {
			t.Fatalf("catalog entry id %q must be a trimmed lowercase prefix", entry.ID)
		}
		if entry.DisplayName == "" {
			t.Fatalf("catalog entry %q requires a display name", entry.ID)
		}
		if entry.ContextWindowTokens <= 0 || entry.MaxOutputTokens <= 0 {
			t.Fatalf("catalog entry %q requires positive limits: %+v", entry.ID, entry)
		}
		if _, duplicate := seen[entry.ID]; duplicate {
			t.Fatalf("duplicate catalog entry %q", entry.ID)
		}
		seen[entry.ID] = struct{}{}
		limits, ok := LookupModelLimits(ProviderOpenAICompatible, entry.ID)
		if !ok || limits.ContextWindowTokens != entry.ContextWindowTokens || limits.MaxOutputTokens != entry.MaxOutputTokens {
			t.Fatalf("lookup for catalog entry %q = %+v, %t; want %+v", entry.ID, limits, ok, entry)
		}
	}
	for index, earlier := range catalog {
		for _, later := range catalog[index+1:] {
			if matchesModelID(strings.ToLower(later.ID), strings.ToLower(earlier.ID)) {
				t.Fatalf("catalog order puts family prefix %q before more specific %q", earlier.ID, later.ID)
			}
		}
	}
	indexByID := make(map[string]int, len(catalog))
	for index, entry := range catalog {
		indexByID[entry.ID] = index
	}
	for _, pair := range [][2]string{
		{"gpt-6", "gpt-5.6"},
		{"gpt-5.4-mini", "gpt-5.4"},
		{"gpt-5-pro", "gpt-5"},
		{"claude-fable-5", "claude-opus-4-8"},
		{"gemini-4", "gemini-3.8-flash"},
		{"gemini-3.8-flash", "gemini-3.6-flash"},
		{"gemini-3.1-pro", "gemini-3"},
		{"qwen4-max", "qwen3.8-max"},
		{"kimi-k3.1", "kimi-k2.5"},
		{"glm-5.4", "glm-5.1"},
		{"minimax-m4", "minimax-m2"},
	} {
		if indexByID[pair[0]] >= indexByID[pair[1]] {
			t.Fatalf("catalog must order current/specific %q before %q", pair[0], pair[1])
		}
	}
	if catalog[0].ID != "deepseek-v4" {
		t.Fatalf("first catalog entry = %q, want current DeepSeek V4 family", catalog[0].ID)
	}

	// Results are detached from the package catalog.
	catalog[0].ContextWindowTokens = 1
	again := KnownModelLimits()
	if again[0].ContextWindowTokens == 1 {
		t.Fatal("KnownModelLimits must return a detached copy")
	}
}

func TestLookupModelLimitsLeavesUnknownAndCustomModelsUnconfigured(t *testing.T) {
	for _, test := range []struct {
		provider ProviderID
		model    string
	}{
		{provider: ProviderDeepSeek, model: "future-model"},
		{provider: ProviderOpenAICompatible, model: "deepseek-v40"},
		{provider: ProviderOpenAI, model: "gpt-50"},
		{provider: ProviderMiniMax, model: "MiniMax-Text-01"},
		{provider: ProviderOpenAICompatible, model: "custom-model"},
		{provider: ProviderAnthropic, model: ""},
	} {
		if limits, ok := LookupModelLimits(test.provider, test.model); ok {
			t.Fatalf("unexpected limits for %s/%s: %+v", test.provider, test.model, limits)
		}
	}
}
