package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alfredxw/denova/agent/model/providers"
)

func TestLegacyModelProfileMigrationAndDeduplication(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	legacy := "[[model_profiles]]\nid = \"doubao\"\nname = \"Doubao\"\nopenai_api_key = \"legacy-key\"\nopenai_base_url = \"https://ark.cn-beijing.volces.com/api/v3\"\nopenai_model = \"doubao-seed\"\n"
	if err := os.WriteFile(path, []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := ReadSettingsFile(path)
	if err != nil {
		t.Fatal(err)
	}
	ep, ok := modelCatalog.FindEndpoint(s.ModelEndpoints, s.ModelProfiles[0].EndpointID)
	if !ok || ep.APIKey != "legacy-key" || ep.Provider != string(providers.ProviderVolcengine) || ep.Protocol != string(providers.ProtocolOpenAIChatCompletions) || s.ModelProfiles[0].Model != "doubao-seed" {
		t.Fatalf("legacy migration failed: profile=%#v ep=%#v", s.ModelProfiles[0], ep)
	}
	if err := WriteSettingsFile(path, s); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), "openai_api_key") || !strings.Contains(string(raw), `api_key = 'legacy-key'`) {
		t.Fatalf("rewritten TOML unexpected:\n%s", raw)
	}

	// Same route deduplicates to one endpoint; different inherited vs explicit credentials split.
	dedup, migrated := migrateModelEndpointSettings(Settings{ModelProfiles: []ModelProfileSettings{
		{ID: "first", Provider: string(providers.ProviderOpenAI), APIKey: "k", BaseURL: "https://models.example/v1", Model: "m1"},
		{ID: "second", Provider: string(providers.ProviderOpenAI), APIKey: "k", BaseURL: "https://models.example/v1", Model: "m2"},
	}})
	if !migrated || len(dedup.ModelEndpoints) != 1 || dedup.ModelProfiles[0].EndpointID != dedup.ModelProfiles[1].EndpointID {
		t.Fatalf("same-route dedup failed: %#v", dedup)
	}

	split, _ := migrateModelEndpointSettings(Settings{
		OpenAIAPIKey: "def-key", OpenAIBaseURL: "https://def.example/v1", OpenAIModel: "def-model",
		ModelProfiles: []ModelProfileSettings{
			{ID: "inherited", LegacyOpenAIBaseURL: "https://shared.example/v1", LegacyOpenAIModel: "m1"},
			{ID: "explicit", LegacyOpenAIAPIKey: "exp-key", LegacyOpenAIBaseURL: "https://shared.example/v1", LegacyOpenAIModel: "m2"},
		},
	})
	byID := map[string]ModelProfileSettings{}
	for _, p := range split.ModelProfiles {
		byID[modelCatalog.ProfileID(p)] = p
	}
	epInh, _ := modelCatalog.FindEndpoint(split.ModelEndpoints, byID["inherited"].EndpointID)
	epExp, _ := modelCatalog.FindEndpoint(split.ModelEndpoints, byID["explicit"].EndpointID)
	if epInh.APIKey != "def-key" || epExp.APIKey != "exp-key" || byID["inherited"].EndpointID == byID["explicit"].EndpointID {
		t.Fatalf("credential split failed: inh=%#v exp=%#v", epInh, epExp)
	}
}

func TestResolveAgentModelRoutingInheritanceAndDrafts(t *testing.T) {
	// Shared endpoint reuse + draft override.
	cfg := &Config{
		ModelEndpoints: []ModelEndpointSettings{{ID: "shared", Provider: string(providers.ProviderOpenAI), Protocol: string(providers.ProtocolOpenAIChatCompletions), APIKey: "k", BaseURL: "https://models.example/v1"}},
		ModelProfiles: []ModelProfileSettings{
			{ID: "writer", EndpointID: "shared", Model: "writer-m", ContextWindowTokens: intPtr(1000000), MaxTokens: intPtr(32768)},
			{ID: "game", EndpointID: "shared", Model: "game-m"},
		},
		AgentModels: AgentModelSettings{
			Default:          AgentModelOverride{ThinkingLevel: "xhigh"},
			IDE:              AgentModelOverride{ProfileID: "writer", ThinkingLevel: "none"},
			InteractiveStory: AgentModelOverride{ProfileID: "game"},
		},
	}
	w, g := ResolveAgentModel(cfg, AgentKindIDE), ResolveAgentModel(cfg, AgentKindInteractiveStory)
	if w.APIKey != "k" || w.Model != "writer-m" || w.ContextWindowTokens != 1000000 || *w.MaxTokens != 32768 || w.ThinkingLevel != string(providers.ThinkingLevelOff) ||
		g.Model != "game-m" || g.ThinkingLevel != string(providers.ThinkingLevelXHigh) || g.MaxTokens != nil {
		t.Fatalf("resolved writer=%#v game=%#v", w, g)
	}
	draft, err := ResolveModelProfileDraft(cfg,
		ModelEndpointSettings{ID: "shared", Provider: string(providers.ProviderOpenAI), BaseURL: "https://new.example/v1", APIKey: "new-k"},
		ModelProfileSettings{ID: "writer", EndpointID: "shared", Model: "writer-m"},
	)
	if err != nil || draft.BaseURL != "https://new.example/v1" || draft.APIKey != "new-k" {
		t.Fatalf("draft = %#v, %v", draft, err)
	}

	// Legacy OpenAI defaults to Chat Completions; explicit OpenAI delegates protocol.
	if r := ResolveAgentModel(&Config{OpenAIBaseURL: "https://api.openai.com/v1", OpenAIModel: "gpt-4.1"}, AgentKindIDE); r.Provider != string(providers.ProviderOpenAI) || r.Protocol != string(providers.ProtocolOpenAIChatCompletions) {
		t.Fatalf("legacy OpenAI routing = %#v", r)
	}
	if r := ResolveAgentModel(&Config{ModelProfiles: []ModelProfileSettings{{ID: "default", Provider: string(providers.ProviderOpenAI), Model: "gpt-5"}}}, AgentKindIDE); r.Provider != string(providers.ProviderOpenAI) || r.Protocol != "" {
		t.Fatalf("explicit OpenAI routing = %#v", r)
	}
	// Compatible explicit provider must not inherit legacy DeepSeek endpoint/key.
	if r := ResolveAgentModel(&Config{
		OpenAIAPIKey: "legacy", OpenAIBaseURL: "https://api.deepseek.com",
		ModelProfiles: []ModelProfileSettings{{ID: "default", Provider: string(providers.ProviderOpenAICompatible), Model: "m"}},
	}, AgentKindIDE); r.BaseURL != "" || r.APIKey != "" {
		t.Fatalf("compatible provider leaked legacy credentials: %#v", r)
	}
}

func TestModelCredentialOriginAndRouteChangeIsolation(t *testing.T) {
	cfg := &Config{
		ModelProfiles: []ModelProfileSettings{
			{ID: "default", Provider: string(providers.ProviderDeepSeek), APIKey: "secret", BaseURL: "https://api.deepseek.com", Model: "m"},
			{ID: "same-origin", Provider: string(providers.ProviderDeepSeek), Protocol: string(providers.ProtocolAnthropicMessages), BaseURL: "https://api.deepseek.com/anthropic", Model: "m"},
			{ID: "other-origin", Provider: string(providers.ProviderDeepSeek), BaseURL: "https://gateway.example/v1", Model: "m"},
			{ID: "other-provider", Provider: "google", Model: "gemini"},
		},
	}
	for id, wantKey := range map[string]string{"same-origin": "secret", "other-origin": "", "other-provider": ""} {
		cfg.AgentModels.IDE.ProfileID = id
		if got := ResolveAgentModel(cfg, AgentKindIDE).APIKey; got != wantKey {
			t.Fatalf("%s APIKey = %q, want %q", id, got, wantKey)
		}
	}

	parent := ModelProfileSettings{
		ID: "default", Name: "Alias", Provider: string(providers.ProviderDeepSeek),
		Protocol: string(providers.ProtocolOpenAIChatCompletions), APIKey: "secret", BaseURL: "https://api.deepseek.com",
		Headers: map[string]string{"X-T": "t"}, ProtocolOptions: map[string]any{"k": "v"},
		SessionKeyMapping: &providers.SessionKeyMapping{Location: providers.SessionKeyLocationHeader, Name: "X-S"},
	}
	otherOrigin := modelCatalog.MergeProfiles([]ModelProfileSettings{parent}, []ModelProfileSettings{{ID: "default", BaseURL: "https://other.example/v1"}})[0]
	if otherOrigin.APIKey != "" || otherOrigin.Headers != nil || otherOrigin.ProtocolOptions != nil || otherOrigin.SessionKeyMapping != nil || otherOrigin.Name != "" {
		t.Fatalf("other-origin retained route settings: %#v", otherOrigin)
	}
	sameOriginNewProto := modelCatalog.MergeProfiles([]ModelProfileSettings{parent}, []ModelProfileSettings{{ID: "default", Protocol: string(providers.ProtocolAnthropicMessages), BaseURL: "https://api.deepseek.com/anthropic"}})[0]
	if sameOriginNewProto.APIKey != "secret" || sameOriginNewProto.Headers["X-T"] != "t" || sameOriginNewProto.ProtocolOptions != nil || sameOriginNewProto.SessionKeyMapping != nil {
		t.Fatalf("same-origin protocol change = %#v", sameOriginNewProto)
	}
	changedProvider := modelCatalog.MergeProfiles([]ModelProfileSettings{parent}, []ModelProfileSettings{{ID: "default", Provider: string(providers.ProviderOpenAI), Model: "gpt-5"}})[0]
	if changedProvider.BaseURL != "" || changedProvider.Protocol != "" {
		t.Fatalf("provider change retained endpoint/protocol: %#v", changedProvider)
	}
}

func TestSanitizeModelProfilesAndIncompleteDraftRoundTrip(t *testing.T) {
	s := sanitizeEditableSettings(Settings{
		OpenAIAPIKey: "legacy-key", OpenAIBaseURL: "https://legacy.example/v1",
		ModelProfiles: []ModelProfileSettings{
			{ID: "default", Name: "Main"},
			{Model: " gpt-4.1 ", Name: " Fast ", ContextWindowTokens: intPtr(3000000), MaxTokens: intPtr(0)},
			{Name: " Draft ", APIKey: "dk", BaseURL: " https://draft.example/v1 ", ContextWindowTokens: intPtr(DefaultContextWindowTokens)},
			{ID: "  "},
		},
	})
	if s.OpenAIAPIKey != "" || len(s.ModelProfiles) != 3 ||
		s.ModelProfiles[0].Model != "" ||
		s.ModelProfiles[1].ID != "gpt-4.1" || *s.ModelProfiles[1].ContextWindowTokens != MaxContextWindowTokens || s.ModelProfiles[1].MaxTokens != nil ||
		s.ModelProfiles[2].ID != "" || s.ModelProfiles[2].Name != "Draft" {
		t.Fatalf("sanitized profiles = %#v", s.ModelProfiles)
	}
	path := filepath.Join(t.TempDir(), "draft.toml")
	if err := WriteSettingsFile(path, s); err != nil {
		t.Fatal(err)
	}
	reloaded, err := ReadSettingsFile(path)
	if err != nil || len(reloaded.ModelProfiles) != 3 || reloaded.ModelProfiles[2].Name != "Draft" {
		t.Fatalf("draft lost on roundtrip: %#v, %v", reloaded.ModelProfiles, err)
	}
}

func TestResolveRuntimeModelAndSourceExclusivity(t *testing.T) {
	for _, kind := range []RuntimeID{RuntimeCodex, RuntimeClaude} {
		provider := "openai"
		sel := RuntimeSelection{Kind: kind, Codex: &CodexRuntimeSettings{ProfileID: "custom"}}
		if kind == RuntimeClaude {
			provider, sel.Codex, sel.Claude = "anthropic", nil, &ClaudeRuntimeSettings{ProfileID: "custom"}
		}
		cfg := Config{
			ModelProfiles:  []ModelProfileSettings{{ID: "custom", EndpointID: "route", Model: "m"}},
			ModelEndpoints: []ModelEndpointSettings{{ID: "route", Provider: provider, APIKey: "secret", Headers: map[string]string{"X-R": "1"}}},
		}
		got, err := ResolveRuntimeModel(&cfg, sel)
		if err != nil || got.Model != "m" || got.APIKey != "secret" || got.Headers["X-R"] != "1" {
			t.Fatalf("%s resolve failed: %+v, %v", kind, got, err)
		}
		encoded, _ := json.Marshal(sel)
		if strings.Contains(string(encoded), "secret") {
			t.Fatal("selection serialized credentials")
		}
		got.Headers["X-R"] = "mutated"
		if cfg.ModelEndpoints[0].Headers["X-R"] != "1" {
			t.Fatal("resolved headers alias config")
		}
		cfg.ModelEndpoints[0].Protocol = "openai-chat-completions"
		if _, err := ResolveRuntimeModel(&cfg, sel); !errors.Is(err, ErrRuntimeModelProfile) {
			t.Fatalf("%s accepted incompatible protocol", kind)
		}
		cfg.ModelEndpoints[0].Protocol, cfg.ModelEndpoints[0].ProtocolOptions = "", map[string]any{"x": 1}
		if _, err := ResolveRuntimeModel(&cfg, sel); !errors.Is(err, ErrRuntimeModelProfile) {
			t.Fatalf("%s accepted protocol options", kind)
		}
	}
	for _, bad := range []CodexRuntimeSettings{{ProfileID: " "}, {ProfileID: "p", Model: "m"}, {ProfileID: "p", Effort: "high"}} {
		if (RuntimePreferences{Codex: &bad}).Validate() == nil {
			t.Fatalf("accepted conflicting runtime source: %#v", bad)
		}
	}
}
