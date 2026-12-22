package config

import (
	"errors"
	"testing"
)

func TestBailianImageProviderDefaultsAndBothProtocols(t *testing.T) {
	defaults, ok := imageDefaultsForProvider(ImageProviderBailian)
	if !ok || defaults.Protocol != ImageProtocolBailianMultimodal {
		t.Fatalf("Bailian provider defaults = %#v, ok = %v", defaults, ok)
	}
	t.Run("qwen route accepts compatible suffix", func(t *testing.T) {
		cfg := &Config{
			ImageAPIEndpoints: []ImageAPIEndpointSettings{{
				ID: "bailian", Provider: ImageProviderBailian, Protocol: ImageProtocolBailianOpenAI,
				BaseURL: "https://token-plan.cn-beijing.maas.aliyuncs.com/compatible-mode/v1/", APIKey: "sk-sp-test",
			}},
			ImageAPIProfiles: []ImageAPIProfileSettings{{ID: "qwen", EndpointID: "bailian", Model: "qwen-image-3.0-pro"}},
		}
		resolved, err := ResolveImageAPIProfile(cfg, "qwen")
		if err != nil {
			t.Fatal(err)
		}
		if resolved.Provider != ImageProviderBailian || resolved.Protocol != ImageProtocolBailianOpenAI ||
			resolved.BaseURL != DefaultBailianBaseURL || resolved.Model != "qwen-image-3.0-pro" {
			t.Fatalf("resolved qwen profile = %#v", resolved)
		}
	})
	t.Run("wan route supports multimodal protocol", func(t *testing.T) {
		cfg := &Config{
			ImageAPIEndpoints: []ImageAPIEndpointSettings{{
				ID: "bailian", Provider: ImageProviderBailian, Protocol: ImageProtocolBailianMultimodal,
				BaseURL: DefaultBailianBaseURL, APIKey: "sk-sp-test",
			}},
			ImageAPIProfiles: []ImageAPIProfileSettings{{ID: "wan", EndpointID: "bailian", Model: "wan2.7-image-pro"}},
		}
		resolved, err := ResolveImageAPIProfile(cfg, "wan")
		if err != nil {
			t.Fatal(err)
		}
		if resolved.Protocol != ImageProtocolBailianMultimodal || resolved.Model != "wan2.7-image-pro" || resolved.BaseURL != DefaultBailianBaseURL {
			t.Fatalf("resolved wan profile = %#v", resolved)
		}
	})
}

func TestBailianImageProviderUsesProviderDefaults(t *testing.T) {
	cfg := &Config{
		ImageAPIEndpoints: []ImageAPIEndpointSettings{{
			ID: "bailian", Provider: ImageProviderBailian, APIKey: "sk-sp-test",
		}},
		DefaultImageAPIProfileID: "qwen",
		ImageAPIProfiles:         []ImageAPIProfileSettings{{ID: "qwen", EndpointID: "bailian"}},
	}
	resolved, err := ResolveImageAPIProfile(cfg, "qwen")
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Protocol != ImageProtocolBailianMultimodal || resolved.BaseURL != DefaultBailianBaseURL ||
		resolved.Model != "wan2.7-image-pro" {
		t.Fatalf("resolved default profile = %#v", resolved)
	}
}

func TestBailianImageProviderRequiresAPIKeyAndValidBaseURL(t *testing.T) {
	base := &Config{
		ImageAPIEndpoints: []ImageAPIEndpointSettings{{
			ID: "bailian", Provider: ImageProviderBailian,
		}},
		DefaultImageAPIProfileID: "qwen",
		ImageAPIProfiles:         []ImageAPIProfileSettings{{ID: "qwen", EndpointID: "bailian"}},
	}
	if _, err := ResolveImageAPIProfile(base, "qwen"); !errors.Is(err, ErrImageAPIKeyMissing) {
		t.Fatalf("missing key error = %v, want %v", err, ErrImageAPIKeyMissing)
	}
	base.ImageAPIEndpoints[0].APIKey = "sk-sp-test"
	base.ImageAPIEndpoints[0].BaseURL = "http://example.com"
	if _, err := ResolveImageAPIProfile(base, "qwen"); !errors.Is(err, ErrBailianInvalidURL) {
		t.Fatalf("invalid base URL error = %v, want %v", err, ErrBailianInvalidURL)
	}
}

func TestBailianImageProfileDefaultsRoundTrip(t *testing.T) {
	seed := int64(42)
	extend := false
	thinking := true
	watermark := false
	sequential := true
	cfg := &Config{
		ImageAPIEndpoints: []ImageAPIEndpointSettings{{
			ID: "bailian", Provider: ImageProviderBailian, Protocol: ImageProtocolBailianMultimodal, APIKey: "sk-sp-test",
		}},
		DefaultImageAPIProfileID: "wan",
		ImageAPIProfiles: []ImageAPIProfileSettings{{
			ID: "wan", EndpointID: "bailian", Model: "wan2.7-image-pro",
			DefaultNegativePrompt: "blurry", DefaultSeed: &seed, DefaultPromptExtend: &extend,
			DefaultThinkingMode: &thinking, DefaultWatermark: &watermark, DefaultEnableSequential: &sequential,
		}},
	}
	resolved, err := ResolveImageAPIProfile(cfg, "wan")
	if err != nil {
		t.Fatal(err)
	}
	if resolved.NegativePrompt != "blurry" || resolved.Seed == nil || *resolved.Seed != 42 ||
		resolved.PromptExtend == nil || *resolved.PromptExtend || resolved.ThinkingMode == nil || !*resolved.ThinkingMode ||
		resolved.Watermark == nil || *resolved.Watermark || resolved.EnableSequential == nil || !*resolved.EnableSequential {
		t.Fatalf("resolved optional defaults = %#v", resolved)
	}
}

func TestBailianImageProtocolDefaults(t *testing.T) {
	cfg := &Config{
		ImageAPIEndpoints: []ImageAPIEndpointSettings{{
			ID: "bailian", Provider: ImageProviderBailian, Protocol: ImageProtocolBailianMultimodal,
			BaseURL: DefaultBailianBaseURL + "/compatible-mode/v1/", APIKey: "sk-sp-test",
		}},
		ImageAPIProfiles: []ImageAPIProfileSettings{{
			ID: "wan", EndpointID: "bailian", DefaultSize: "2048x2048",
		}},
	}
	resolved, err := ResolveImageAPIProfile(cfg, "wan")
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Model != "wan2.7-image-pro" || resolved.Size != "2048x2048" || resolved.BaseURL != DefaultBailianBaseURL {
		t.Fatalf("resolved Bailian multimodal defaults = %#v", resolved)
	}
}
