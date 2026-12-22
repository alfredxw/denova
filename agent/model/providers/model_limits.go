package providers

import (
	"strings"
)

// ModelLimits contains documented limits for model identities whose provider
// defaults are too small or ambiguous for Denova's tool-heavy workloads.
// Unknown and custom models intentionally stay unconfigured here so their
// endpoint or explicit profile configuration remains authoritative.
type ModelLimits struct {
	ContextWindowTokens int `json:"context_window_tokens,omitempty"`
	MaxOutputTokens     int `json:"max_output_tokens,omitempty"`
}

// ModelLimitPreset is one model-ID prefix with its documented limits. The UI
// uses the ordered list to auto-fill model profile fields.
type ModelLimitPreset struct {
	ID                  string `json:"id"`
	DisplayName         string `json:"display_name"`
	ContextWindowTokens int    `json:"context_window_tokens"`
	MaxOutputTokens     int    `json:"max_output_tokens"`
}

// modelLimitCatalog is the curated catalog of common model families' latest
// official context window and maximum output limits. These values were
// manually checked against vendor documentation as of December 2026. Current
// generation models come first; earlier names are compatibility fallbacks.
// More specific prefixes must precede family prefixes, and unknown models
// remain unconfigured. Matching intentionally uses model IDs so compatible
// endpoints serving the same model reuse these limits.
var modelLimitCatalog = []ModelLimitPreset{
	{ID: "deepseek-v4", DisplayName: "DeepSeek V4", ContextWindowTokens: 1_048_576, MaxOutputTokens: 393_216},
	{ID: "deepseek-flash", DisplayName: "DeepSeek Flash", ContextWindowTokens: 1_048_576, MaxOutputTokens: 393_216},
	{ID: "deepseek-chat", DisplayName: "DeepSeek Chat", ContextWindowTokens: 1_048_576, MaxOutputTokens: 393_216},
	{ID: "deepseek-reasoner", DisplayName: "DeepSeek Reasoner", ContextWindowTokens: 1_048_576, MaxOutputTokens: 393_216},

	{ID: "gpt-6", DisplayName: "GPT-6", ContextWindowTokens: 1_050_000, MaxOutputTokens: 128_000},
	{ID: "gpt-5.6", DisplayName: "GPT-5.6", ContextWindowTokens: 1_050_000, MaxOutputTokens: 128_000},
	{ID: "gpt-5.5", DisplayName: "GPT-5.5", ContextWindowTokens: 1_050_000, MaxOutputTokens: 128_000},
	{ID: "gpt-5.4-mini", DisplayName: "GPT-5.4 Mini", ContextWindowTokens: 400_000, MaxOutputTokens: 128_000},
	{ID: "gpt-5.4-nano", DisplayName: "GPT-5.4 Nano", ContextWindowTokens: 400_000, MaxOutputTokens: 128_000},
	{ID: "gpt-5.4", DisplayName: "GPT-5.4", ContextWindowTokens: 1_050_000, MaxOutputTokens: 128_000},
	{ID: "gpt-5.3-codex", DisplayName: "GPT-5.3 Codex", ContextWindowTokens: 400_000, MaxOutputTokens: 128_000},
	{ID: "gpt-5.2", DisplayName: "GPT-5.2", ContextWindowTokens: 400_000, MaxOutputTokens: 128_000},
	{ID: "gpt-5.1", DisplayName: "GPT-5.1", ContextWindowTokens: 400_000, MaxOutputTokens: 128_000},
	{ID: "gpt-5-pro", DisplayName: "GPT-5 Pro", ContextWindowTokens: 400_000, MaxOutputTokens: 272_000},
	{ID: "gpt-5", DisplayName: "GPT-5", ContextWindowTokens: 400_000, MaxOutputTokens: 128_000},
	{ID: "gpt-4.1", DisplayName: "GPT-4.1", ContextWindowTokens: 1_047_576, MaxOutputTokens: 32_768},
	{ID: "gpt-4o", DisplayName: "GPT-4o", ContextWindowTokens: 128_000, MaxOutputTokens: 16_384},

	{ID: "claude-fable-5", DisplayName: "Claude Fable 5", ContextWindowTokens: 1_000_000, MaxOutputTokens: 128_000},
	{ID: "claude-opus-5", DisplayName: "Claude Opus 5", ContextWindowTokens: 1_000_000, MaxOutputTokens: 128_000},
	{ID: "claude-sonnet-5", DisplayName: "Claude Sonnet 5", ContextWindowTokens: 1_000_000, MaxOutputTokens: 128_000},
	{ID: "claude-haiku-5", DisplayName: "Claude Haiku 5", ContextWindowTokens: 1_000_000, MaxOutputTokens: 128_000},
	{ID: "claude-mythos-5", DisplayName: "Claude Mythos 5", ContextWindowTokens: 1_000_000, MaxOutputTokens: 128_000},
	{ID: "claude-opus-4-8", DisplayName: "Claude Opus 4.8", ContextWindowTokens: 1_000_000, MaxOutputTokens: 128_000},
	{ID: "claude-opus-4-7", DisplayName: "Claude Opus 4.7", ContextWindowTokens: 1_000_000, MaxOutputTokens: 128_000},
	{ID: "claude-opus-4-6", DisplayName: "Claude Opus 4.6", ContextWindowTokens: 1_000_000, MaxOutputTokens: 128_000},
	{ID: "claude-sonnet-4-6", DisplayName: "Claude Sonnet 4.6", ContextWindowTokens: 1_000_000, MaxOutputTokens: 128_000},
	{ID: "claude-haiku-4-5", DisplayName: "Claude Haiku 4.5", ContextWindowTokens: 200_000, MaxOutputTokens: 64_000},
	{ID: "claude-sonnet-4-5", DisplayName: "Claude Sonnet 4.5", ContextWindowTokens: 200_000, MaxOutputTokens: 64_000},
	{ID: "claude-opus-4-5", DisplayName: "Claude Opus 4.5", ContextWindowTokens: 200_000, MaxOutputTokens: 64_000},

	{ID: "gemini-4", DisplayName: "Gemini 4", ContextWindowTokens: 1_048_576, MaxOutputTokens: 1_048_576},
	{ID: "gemini-3.8-flash", DisplayName: "Gemini 3.8 Flash", ContextWindowTokens: 1_048_576, MaxOutputTokens: 65_536},
	{ID: "gemini-3.6-flash", DisplayName: "Gemini 3.6 Flash", ContextWindowTokens: 1_000_000, MaxOutputTokens: 65_536},
	{ID: "gemini-3.1-pro", DisplayName: "Gemini 3.1 Pro", ContextWindowTokens: 1_048_576, MaxOutputTokens: 65_536},
	{ID: "gemini-3", DisplayName: "Gemini 3", ContextWindowTokens: 1_048_576, MaxOutputTokens: 65_536},
	{ID: "gemini-2.5", DisplayName: "Gemini 2.5", ContextWindowTokens: 1_048_576, MaxOutputTokens: 65_536},

	{ID: "qwen4-max", DisplayName: "Qwen4 Max", ContextWindowTokens: 1_000_000, MaxOutputTokens: 262_144},
	{ID: "qwen4-35b-a3b", DisplayName: "Qwen4 35B A3B", ContextWindowTokens: 1_000_000, MaxOutputTokens: 262_144},
	{ID: "qwen3.8-max", DisplayName: "Qwen3.8 Max", ContextWindowTokens: 1_000_000, MaxOutputTokens: 131_072},
	{ID: "qwen3.7-plus", DisplayName: "Qwen3.7 Plus", ContextWindowTokens: 1_000_000, MaxOutputTokens: 131_072},

	{ID: "kimi-k3.1", DisplayName: "Kimi K3.1", ContextWindowTokens: 1_048_576, MaxOutputTokens: 1_048_576},
	{ID: "kimi-k3", DisplayName: "Kimi K3", ContextWindowTokens: 1_048_576, MaxOutputTokens: 1_048_576},
	{ID: "kimi-k2.5", DisplayName: "Kimi K2.5", ContextWindowTokens: 262_144, MaxOutputTokens: 32_768},
	{ID: "kimi-k2", DisplayName: "Kimi K2", ContextWindowTokens: 262_144, MaxOutputTokens: 32_768},

	{ID: "glm-5.4", DisplayName: "GLM-5.4", ContextWindowTokens: 1_000_000, MaxOutputTokens: 131_072},
	{ID: "glm-5.3", DisplayName: "GLM-5.3", ContextWindowTokens: 1_000_000, MaxOutputTokens: 131_072},
	{ID: "glm-5.2", DisplayName: "GLM-5.2", ContextWindowTokens: 1_000_000, MaxOutputTokens: 131_072},
	{ID: "glm-5.1", DisplayName: "GLM-5.1", ContextWindowTokens: 200_000, MaxOutputTokens: 131_072},
	{ID: "glm-5-turbo", DisplayName: "GLM-5 Turbo", ContextWindowTokens: 202_752, MaxOutputTokens: 131_072},
	{ID: "glm-4.6", DisplayName: "GLM-4.6", ContextWindowTokens: 200_000, MaxOutputTokens: 131_072},

	{ID: "minimax-m4", DisplayName: "MiniMax M4", ContextWindowTokens: 1_000_000, MaxOutputTokens: 262_144},
	{ID: "minimax-m2", DisplayName: "MiniMax M2", ContextWindowTokens: 204_800, MaxOutputTokens: 131_072},
}

// KnownModelLimits returns a detached copy of the ordered official limits
// catalog for settings UIs and configuration tools.
func KnownModelLimits() []ModelLimitPreset {
	result := make([]ModelLimitPreset, len(modelLimitCatalog))
	copy(result, modelLimitCatalog)
	return result
}

// LookupModelLimits returns limits for model IDs in the official catalog.
// Matching is case-insensitive, accepts exact IDs or prefixes followed by '-'
// or '.', and prefers the longest matching prefix. Provider identity is not
// consulted so OpenAI-compatible endpoints serving the same models receive
// identical limits.
func LookupModelLimits(_ ProviderID, model string) (ModelLimits, bool) {
	model = strings.ToLower(strings.TrimSpace(model))
	if model == "" {
		return ModelLimits{}, false
	}
	var matched *ModelLimitPreset
	for index := range modelLimitCatalog {
		entry := &modelLimitCatalog[index]
		prefix := strings.ToLower(entry.ID)
		if !matchesModelID(model, prefix) {
			continue
		}
		if matched == nil || len(prefix) > len(matched.ID) {
			matched = entry
		}
	}
	if matched == nil {
		return ModelLimits{}, false
	}
	return ModelLimits{
		ContextWindowTokens: matched.ContextWindowTokens,
		MaxOutputTokens:     matched.MaxOutputTokens,
	}, true
}

func matchesModelID(model, prefix string) bool {
	return model == prefix || strings.HasPrefix(model, prefix+"-") || strings.HasPrefix(model, prefix+".")
}

func hasModelPrefix(model string, prefixes ...string) bool {
	for _, prefix := range prefixes {
		if model == prefix || strings.HasPrefix(model, prefix+"-") {
			return true
		}
	}
	return false
}
