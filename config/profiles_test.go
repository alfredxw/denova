package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/alfredxw/denova/agent/model/providers"
)

func TestAgentProfilesCustomAgentsAndRuntimes(t *testing.T) {
	t.Run("migration, isolation, revision, and mutation guard", func(t *testing.T) {
		dataDir := t.TempDir()
		legacy := Settings{
			Theme: "light",
			AgentModels: AgentModelSettings{
				IDE:           AgentModelOverride{ProfileID: "writing-model"},
				ConfigManager: AgentModelOverride{ThinkingLevel: "low"},
			},
			AgentPrompts: AgentPromptSettings{
				Default:       AgentPromptOverride{FlowPrompt: "shared"},
				IDE:           AgentPromptOverride{SystemPrompt: "writing"},
				ConfigManager: AgentPromptOverride{FlowPrompt: "retired"},
			},
			AgentToolParallelism: intPtr(6),
			CustomAgents:         []CustomAgentConfig{{ID: "editor", Name: "Editor", Contract: AgentContractWritingPrimary, Enabled: boolPtr(true)}},
			SubAgents:            []SubAgentConfig{{ID: "researcher", Name: "Researcher", Description: "Research", SystemPrompt: "Concise.", Parents: []string{AgentKindIDE}, Enabled: boolPtr(true)}},
		}
		userPath := UserConfigPath(dataDir)
		if err := WriteSettingsFile(userPath, legacy); err != nil {
			t.Fatal(err)
		}
		original, _ := os.ReadFile(userPath)
		if err := EnsureAgentProfiles(dataDir); err != nil {
			t.Fatal(err)
		}
		if backup, err := os.ReadFile(userPath + agentProfilesBackupSuffix); err != nil || !bytes.Equal(backup, original) {
			t.Fatalf("migration backup mismatch: %v", err)
		}
		if plain, err := ReadSettingsFile(userPath); err != nil || plain.Theme != "light" || !reflect.DeepEqual(extractAgentProfileSettings(plain), Settings{}) || !reflect.DeepEqual(plain.AgentModels.ConfigManager, legacy.AgentModels.ConfigManager) {
			t.Fatalf("cleaned plain settings = %+v, %v", plain, err)
		}
		_ = os.WriteFile(filepath.Join(AgentProfilesRoot(dataDir), "custom", "broken.toml"), []byte("schema_version = ["), 0o644)
		if profiles, ready, err := LoadAgentProfileSettings(dataDir); err != nil || !ready || profiles.AgentModels.IDE.ProfileID != "writing-model" || *profiles.AgentToolParallelism != 6 || len(profiles.CustomAgents) != 1 || len(profiles.SubAgents) != 1 {
			t.Fatalf("loaded profiles = %+v, ready=%v, err=%v", profiles, ready, err)
		}
		rev1, _ := UserSettingsRevision(dataDir)
		genPath := filepath.Join(AgentProfilesRoot(dataDir), "main", "general.toml")
		genBytes, _ := os.ReadFile(genPath)
		_ = os.WriteFile(genPath, append(genBytes, '\n'), 0o644)
		if rev2, _ := UserSettingsRevision(dataDir); rev2 == rev1 {
			t.Fatal("aggregate revision did not change after profile edit")
		}
		if _, err := MutateUserSettings(dataDir, rev1, func(s Settings) (Settings, error) { s.Theme = "dark"; return s, nil }); !errors.Is(err, ErrSettingsRevisionConflict) {
			t.Fatalf("stale mutation error = %v", err)
		}
		if _, err := MutateUserSettings(dataDir, "", func(cur Settings) (Settings, error) {
			cur.Theme = "dark"
			cur.AgentModels.IDE.ThinkingLevel = "high"
			return cur, nil
		}); err == nil {
			t.Fatal("ordinary mutator bypassed profile history")
		}
		if afterPlain, _ := ReadSettingsFile(userPath); afterPlain.Theme != "light" {
			t.Fatalf("plain config mutated on rejected mixed edit: %q", afterPlain.Theme)
		}
	})

	t.Run("custom agents lifecycle and sanitization", func(t *testing.T) {
		if def := DefaultSettings(); len(def.CustomAgents) != 0 || def.DefaultImageAgentID == nil || *def.DefaultImageAgentID != "" {
			t.Fatalf("default custom agents = %+v", def.CustomAgents)
		}
		merged := MergeCustomAgents(
			[]CustomAgentConfig{{ID: "ed", Name: "Old", Contract: AgentContractWritingPrimary, Model: AgentModelOverride{ProfileID: "w"}, Tools: AgentToolOverride{AgentToolFilesystemRead: true}}},
			[]CustomAgentConfig{{ID: "ed", Name: "New", Contract: AgentContractWritingPrimary, Enabled: boolPtr(false)}},
		)
		if len(merged) != 1 || merged[0].Name != "New" || CustomAgentEnabled(merged[0]) || merged[0].Model.ProfileID != "" || merged[0].Tools[AgentToolFilesystemRead] {
			t.Fatalf("merged custom agents = %#v", merged)
		}
		cfg := &Config{
			AgentModels: AgentModelSettings{IDE: AgentModelOverride{ProfileID: "base"}},
			CustomAgents: []CustomAgentConfig{
				{ID: "ed", Name: "Ed", Contract: AgentContractWritingPrimary, Instructions: "Voice.", Model: AgentModelOverride{ProfileID: "custom", ThinkingLevel: "high"}, Tools: AgentToolOverride{AgentToolShell: false}},
				{ID: "old", Name: "Old", Contract: AgentContractWritingPrimary, Enabled: boolPtr(false), Instructions: "Archived."},
			},
		}
		if err := ApplyCustomAgent(cfg, AgentKindIDE, "ed"); err != nil || cfg.ActiveCustomAgentID != "ed" || cfg.AgentModels.IDE.ProfileID != "custom" || cfg.AgentPrompts.IDE.FlowPrompt != "Voice." {
			t.Fatalf("ApplyCustomAgent = %+v, %v", cfg, err)
		}
		if ApplyCustomAgent(cfg, AgentKindGeneral, "ed") == nil || ApplyCustomAgent(cfg, AgentKindIDE, "old") == nil {
			t.Fatal("contract mismatch or disabled agent was accepted")
		}
		if err := ApplyPersistedCustomAgent(cfg, AgentKindIDE, "old"); err != nil || cfg.AgentPrompts.IDE.FlowPrompt != "Archived." {
			t.Fatalf("persisted archived agent restore failed: %v", err)
		}
		if ValidateWorkspaceSettingsPatch(json.RawMessage(`{"custom_agents":[{"id":"ed"}]}`)) == nil {
			t.Fatal("workspace accepted user-scoped custom_agents")
		}
		san := SanitizeCustomAgents([]CustomAgentConfig{{
			ID: " Writer ", Name: " Writer ", Contract: AgentContractWritingPrimary,
			SkillPolicy:     AgentSkillPolicy{Mode: AgentSkillPolicyExplicit, Pinned: []string{"a", "a", "b"}, Blocked: []string{"b"}},
			ContextBindings: []AgentContextBinding{{ID: " house style ", Content: ""}},
		}})
		if len(san) != 1 || len(san[0].SkillPolicy.Pinned) != 1 || san[0].SkillPolicy.Pinned[0] != "a" || san[0].ContextBindings[0].ID != "house-style" {
			t.Fatalf("sanitized custom agent = %#v", san)
		}
	})

	t.Run("runtimes merge patch, selection, and profile roundtrip", func(t *testing.T) {
		orig := Settings{AgentRuntimes: AgentRuntimeSettings{
			IDE:              &RuntimePreferences{Selected: RuntimeCodex, Codex: &CodexRuntimeSettings{Model: "first", Effort: "high"}, Claude: &ClaudeRuntimeSettings{Model: "opus", Effort: "max"}},
			General:          &RuntimePreferences{Selected: RuntimeGrok, Grok: &GrokRuntimeSettings{Model: "g1", Effort: "high"}, Antigravity: &AntigravityRuntimeSettings{Model: "a1", Effort: "low"}},
			InteractiveStory: &RuntimePreferences{Selected: RuntimeClaude, Claude: &ClaudeRuntimeSettings{Model: "story"}},
		}}
		for _, tc := range []struct {
			patch string
			check func(Settings) bool
		}{
			{`{"agent_runtimes":{"ide":{"selected":"claude","claude":{"model":"sonnet"}}}}`, func(s Settings) bool {
				return s.AgentRuntimes.IDE.Selected == RuntimeClaude && s.AgentRuntimes.IDE.Codex.Effort == "high" && *s.AgentRuntimes.IDE.Claude == (ClaudeRuntimeSettings{Model: "sonnet"})
			}},
			{`{"agent_runtimes":{"general":{"grok":{"model":"g2"}}}}`, func(s Settings) bool {
				return *s.AgentRuntimes.General.Grok == (GrokRuntimeSettings{Model: "g2"}) && s.AgentRuntimes.General.Antigravity.Model == "a1"
			}},
			{`{"agent_runtimes":{"ide":{"codex":null}}}`, func(s Settings) bool { return s.AgentRuntimes.IDE.Codex == nil }},
			{`{"agent_runtimes":{"ide":null}}`, func(s Settings) bool { return s.AgentRuntimes.IDE == nil }},
		} {
			if err := ValidateWorkspaceSettingsPatch(json.RawMessage(tc.patch)); err != nil {
				t.Fatal(err)
			}
			if got, err := ApplySettingsMergePatch(orig, json.RawMessage(tc.patch)); err != nil || !tc.check(got) {
				t.Fatalf("patch %s failed: %#v, %v", tc.patch, got.AgentRuntimes, err)
			}
		}
		for _, bad := range []string{
			`{"agent_runtimes":{"ide":{"codex":{"effort":"low"}}}}`,
			`{"agent_runtimes":{"ide":{"selected":"missing"}}}`,
			`{"agent_runtimes":{"image":{"selected":"codex"}}}`,
			`{"agent_runtimes":{"ide":{"codex":{"unknown":null}}}}`,
		} {
			if _, err := ApplySettingsMergePatch(orig, json.RawMessage(bad)); !errors.Is(err, ErrInvalidSettingsPatch) {
				t.Fatalf("invalid runtime patch accepted: %s", bad)
			}
		}
		sel, err := orig.AgentRuntimes.General.Selection(AgentKindGeneral)
		if err != nil || sel.Kind != RuntimeGrok || sel.Grok.Model != "g1" || sel.Antigravity != nil {
			t.Fatalf("selection = %#v, %v", sel, err)
		}
		sel.Grok.Model = "mutated"
		if orig.AgentRuntimes.General.Grok.Model != "g1" {
			t.Fatal("selection aliased preferences")
		}
		if _, err := orig.AgentRuntimes.IDE.Selection(AgentKindImage); err == nil {
			t.Fatal("image kind accepted external runtime")
		}
		if err := (RuntimeSelection{Kind: RuntimeNative, Codex: orig.AgentRuntimes.IDE.Codex}).Validate(AgentKindIDE); !errors.Is(err, ErrInvalidAgentRuntime) {
			t.Fatal("mixed native+codex selection accepted")
		}
		if def, err := (AgentRuntimeSettings{}).ForAgent(AgentKindIDE).Selection(AgentKindIDE); err != nil || def.Kind != RuntimeNative {
			t.Fatalf("missing runtime fallback = %#v, %v", def, err)
		}
		var restored Settings
		for _, kind := range []string{AgentKindIDE, AgentKindGeneral, AgentKindInteractiveStory} {
			p := fixedAgentProfile{Kind: kind, FileKind: kind}
			raw, err := encodeMainAgentProfile(orig, p)
			if err != nil {
				t.Fatal(err)
			}
			doc, err := decodeMainAgentProfile(kind+".toml", raw, p)
			if err != nil || applyMainAgentProfile(&restored, doc, p) != nil {
				t.Fatalf("profile roundtrip %s failed: %v", kind, err)
			}
		}
		if !reflect.DeepEqual(orig.AgentRuntimes, restored.AgentRuntimes) {
			t.Fatalf("profile roundtrip lost runtimes: %#v", restored.AgentRuntimes)
		}
	})
}

func TestModelAndImageAPIProfiles(t *testing.T) {
	t.Run("legacy model migration, dedup, and credential split", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.toml")
		_ = os.WriteFile(path, []byte("[[model_profiles]]\nid = \"doubao\"\nname = \"Doubao\"\nopenai_api_key = \"legacy-key\"\nopenai_base_url = \"https://ark.cn-beijing.volces.com/api/v3\"\nopenai_model = \"doubao-seed\"\n"), 0o644)
		s, err := ReadSettingsFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if ep, ok := modelCatalog.findEndpoint(s.ModelEndpoints, s.ModelProfiles[0].EndpointID); !ok || ep.APIKey != "legacy-key" || ep.Provider != string(providers.ProviderVolcengine) || ep.Protocol != string(providers.ProtocolOpenAIChatCompletions) || s.ModelProfiles[0].Model != "doubao-seed" {
			t.Fatalf("legacy migration failed: profile=%#v ep=%#v", s.ModelProfiles[0], ep)
		}
		_ = WriteSettingsFile(path, s)
		if raw, _ := os.ReadFile(path); strings.Contains(string(raw), "openai_api_key") || !strings.Contains(string(raw), `api_key = 'legacy-key'`) {
			t.Fatalf("rewritten TOML unexpected:\n%s", raw)
		}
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
			byID[modelCatalog.profileID(p)] = p
		}
		epInh, _ := modelCatalog.findEndpoint(split.ModelEndpoints, byID["inherited"].EndpointID)
		epExp, _ := modelCatalog.findEndpoint(split.ModelEndpoints, byID["explicit"].EndpointID)
		if epInh.APIKey != "def-key" || epExp.APIKey != "exp-key" || byID["inherited"].EndpointID == byID["explicit"].EndpointID {
			t.Fatalf("credential split failed: inh=%#v exp=%#v", epInh, epExp)
		}
	})

	t.Run("routing, drafts, origin isolation, and incomplete draft roundtrip", func(t *testing.T) {
		cfg := &Config{
			ModelEndpoints: []ModelEndpointSettings{{ID: "shared", Provider: string(providers.ProviderOpenAI), Protocol: string(providers.ProtocolOpenAIChatCompletions), APIKey: "k", BaseURL: "https://models.example/v1"}},
			ModelProfiles: []ModelProfileSettings{
				{ID: "writer", EndpointID: "shared", Model: "writer-m", ContextWindowTokens: intPtr(1000000), MaxTokens: intPtr(32768)},
				{ID: "game", EndpointID: "shared", Model: "game-m"},
			},
			AgentModels: AgentModelSettings{
				Default: AgentModelOverride{ThinkingLevel: "xhigh"}, IDE: AgentModelOverride{ProfileID: "writer", ThinkingLevel: "none"},
				InteractiveStory: AgentModelOverride{ProfileID: "game"},
			},
		}
		w, g := ResolveAgentModel(cfg, AgentKindIDE), ResolveAgentModel(cfg, AgentKindInteractiveStory)
		if w.APIKey != "k" || w.Model != "writer-m" || w.ContextWindowTokens != 1000000 || *w.MaxTokens != 32768 || w.ThinkingLevel != string(providers.ThinkingLevelOff) || g.Model != "game-m" || g.ThinkingLevel != string(providers.ThinkingLevelXHigh) || g.MaxTokens != nil {
			t.Fatalf("resolved writer=%#v game=%#v", w, g)
		}
		if draft, err := ResolveModelProfileDraft(cfg, ModelEndpointSettings{ID: "shared", Provider: string(providers.ProviderOpenAI), BaseURL: "https://new.example/v1", APIKey: "new-k"}, ModelProfileSettings{ID: "writer", EndpointID: "shared", Model: "writer-m"}); err != nil || draft.BaseURL != "https://new.example/v1" || draft.APIKey != "new-k" {
			t.Fatalf("draft = %#v, %v", draft, err)
		}
		if r := ResolveAgentModel(&Config{OpenAIBaseURL: "https://api.openai.com/v1", OpenAIModel: "gpt-4.1"}, AgentKindIDE); r.Provider != string(providers.ProviderOpenAI) || r.Protocol != string(providers.ProtocolOpenAIChatCompletions) {
			t.Fatalf("legacy OpenAI routing = %#v", r)
		}
		if r := ResolveAgentModel(&Config{ModelProfiles: []ModelProfileSettings{{ID: "default", Provider: string(providers.ProviderOpenAI), Model: "gpt-5"}}}, AgentKindIDE); r.Provider != string(providers.ProviderOpenAI) || r.Protocol != "" {
			t.Fatalf("explicit OpenAI routing = %#v", r)
		}
		if r := ResolveAgentModel(&Config{OpenAIAPIKey: "legacy", OpenAIBaseURL: "https://api.deepseek.com", ModelProfiles: []ModelProfileSettings{{ID: "default", Provider: string(providers.ProviderOpenAICompatible), Model: "m"}}}, AgentKindIDE); r.BaseURL != "" || r.APIKey != "" {
			t.Fatalf("compatible provider leaked credentials: %#v", r)
		}
		isoCfg := &Config{ModelProfiles: []ModelProfileSettings{
			{ID: "default", Provider: string(providers.ProviderDeepSeek), APIKey: "secret", BaseURL: "https://api.deepseek.com", Model: "m"},
			{ID: "same-origin", Provider: string(providers.ProviderDeepSeek), Protocol: string(providers.ProtocolAnthropicMessages), BaseURL: "https://api.deepseek.com/anthropic", Model: "m"},
			{ID: "other-origin", Provider: string(providers.ProviderDeepSeek), BaseURL: "https://gateway.example/v1", Model: "m"},
			{ID: "other-provider", Provider: "google", Model: "gemini"},
		}}
		for id, wantKey := range map[string]string{"same-origin": "secret", "other-origin": "", "other-provider": ""} {
			isoCfg.AgentModels.IDE.ProfileID = id
			if got := ResolveAgentModel(isoCfg, AgentKindIDE).APIKey; got != wantKey {
				t.Fatalf("%s APIKey = %q, want %q", id, got, wantKey)
			}
		}
		parent := ModelProfileSettings{
			ID: "default", Name: "Alias", Provider: string(providers.ProviderDeepSeek), Protocol: string(providers.ProtocolOpenAIChatCompletions),
			APIKey: "secret", BaseURL: "https://api.deepseek.com", Headers: map[string]string{"X-T": "t"}, ProtocolOptions: map[string]any{"k": "v"},
			SessionKeyMapping: &providers.SessionKeyMapping{Location: providers.SessionKeyLocationHeader, Name: "X-S"},
		}
		if m := modelCatalog.mergeProfiles([]ModelProfileSettings{parent}, []ModelProfileSettings{{ID: "default", BaseURL: "https://other.example/v1"}})[0]; m.APIKey != "" || m.Headers != nil || m.ProtocolOptions != nil || m.SessionKeyMapping != nil || m.Name != "" {
			t.Fatalf("other-origin retained route settings: %#v", m)
		}
		if m := modelCatalog.mergeProfiles([]ModelProfileSettings{parent}, []ModelProfileSettings{{ID: "default", Protocol: string(providers.ProtocolAnthropicMessages), BaseURL: "https://api.deepseek.com/anthropic"}})[0]; m.APIKey != "secret" || m.Headers["X-T"] != "t" || m.ProtocolOptions != nil || m.SessionKeyMapping != nil {
			t.Fatalf("same-origin protocol change = %#v", m)
		}
		if m := modelCatalog.mergeProfiles([]ModelProfileSettings{parent}, []ModelProfileSettings{{ID: "default", Provider: string(providers.ProviderOpenAI), Model: "gpt-5"}})[0]; m.BaseURL != "" || m.Protocol != "" {
			t.Fatalf("provider change retained endpoint/protocol: %#v", m)
		}

		s := sanitizeEditableSettings(Settings{
			OpenAIAPIKey: "legacy-key", OpenAIBaseURL: "https://legacy.example/v1",
			ModelProfiles: []ModelProfileSettings{
				{ID: "default", Name: "Main"},
				{Model: " gpt-4.1 ", Name: " Fast ", ContextWindowTokens: intPtr(3000000), MaxTokens: intPtr(0)},
				{Name: " Draft ", APIKey: "dk", BaseURL: " https://draft.example/v1 ", ContextWindowTokens: intPtr(DefaultContextWindowTokens)},
				{ID: "  "},
			},
		})
		if s.OpenAIAPIKey != "" || len(s.ModelProfiles) != 3 || s.ModelProfiles[0].Model != "" || s.ModelProfiles[1].ID != "gpt-4.1" || *s.ModelProfiles[1].ContextWindowTokens != MaxContextWindowTokens || s.ModelProfiles[1].MaxTokens != nil || s.ModelProfiles[2].ID != "" || s.ModelProfiles[2].Name != "Draft" {
			t.Fatalf("sanitized profiles = %#v", s.ModelProfiles)
		}
		draftPath := filepath.Join(t.TempDir(), "draft.toml")
		_ = WriteSettingsFile(draftPath, s)
		if reloaded, err := ReadSettingsFile(draftPath); err != nil || len(reloaded.ModelProfiles) != 3 || reloaded.ModelProfiles[2].Name != "Draft" {
			t.Fatalf("draft lost on roundtrip: %#v, %v", reloaded.ModelProfiles, err)
		}
	})

	t.Run("runtime model resolution and image API profiles", func(t *testing.T) {
		for _, kind := range []RuntimeID{RuntimeCodex, RuntimeClaude} {
			provider, sel := "openai", RuntimeSelection{Kind: kind, Codex: &CodexRuntimeSettings{ProfileID: "custom"}}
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
			if encoded, _ := json.Marshal(sel); strings.Contains(string(encoded), "secret") {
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

		imgCfg := &Config{
			ImageAPIEndpoints: []ImageAPIEndpointSettings{{ID: "shared", Provider: ImageProviderOpenAI, Protocol: ImageProtocolOpenAI, APIKey: "shared-key", BaseURL: "https://images.example/v1"}},
			ImageAPIProfiles:  []ImageAPIProfileSettings{{ID: "cover", EndpointID: "shared", Model: "cover-m"}, {ID: "comfy", Provider: ImageProviderComfyUI, BaseURL: "http://127.0.0.1:8188"}},
		}
		if cover, err := ResolveImageAPIProfile(imgCfg, "cover"); err != nil || cover.APIKey != "shared-key" || cover.BaseURL != "https://images.example/v1" || cover.Model != "cover-m" {
			t.Fatalf("resolved cover = %#v, %v", cover, err)
		}
		if draft, err := ResolveImageAPIProfileEndpointDraft(imgCfg, ImageAPIEndpointSettings{ID: "shared", Provider: ImageProviderOpenAI, Protocol: ImageProtocolOpenAI, BaseURL: "https://new.example/v1", APIKey: "new-key"}, ImageAPIProfileSettings{ID: "cover", EndpointID: "shared", Model: "cover-m"}); err != nil || draft.BaseURL != "https://new.example/v1" || draft.APIKey != "new-key" {
			t.Fatalf("endpoint draft = %#v, %v", draft, err)
		}
		comfyDraft := ImageAPIProfileSettings{ID: "comfy", Provider: ImageProviderComfyUI}
		comfyEP := ImageAPIEndpointSettings{Provider: ImageProviderComfyUI}
		if conn, err := ResolveImageAPIConnectionEndpointDraft(imgCfg, comfyEP, comfyDraft); err != nil || conn.Protocol != ImageProtocolComfyUI || conn.ComfyUI.WorkflowMode != ComfyUIWorkflowRemote {
			t.Fatalf("connection draft = %#v, %v", conn, err)
		}
		if _, err := ResolveImageAPIProfileEndpointDraft(imgCfg, comfyEP, comfyDraft); !errors.Is(err, ErrComfyUIWorkflowMissing) {
			t.Fatalf("generation draft without workflow = %v", err)
		}
		workflow := `{"1":{"class_type":"Example","inputs":{"seed":9007199254740993}}}`
		comfyProf := ImageAPIProfileSettings{
			ID: "comfy", Provider: ImageProviderComfyUI,
			ComfyUI: &ComfyUIProfileSettings{
				WorkflowMode: ComfyUIWorkflowRemote, Workflow: workflow, WorkflowName: "Saved", WorkflowID: "wf-1", WorkflowPath: "folder/saved.json",
				Bindings: &ComfyUIBindings{Prompt: &ComfyUIInputBinding{NodeID: " 2 ", InputName: " text "}, Count: &ComfyUIInputBinding{NodeID: "4", InputName: "batch_size"}},
			},
		}
		if resolved, err := ResolveImageAPIProfile(&Config{DefaultImageAPIProfileID: "comfy", ImageAPIProfiles: []ImageAPIProfileSettings{comfyProf}}, ""); err != nil || resolved.ComfyUI.Bindings.Prompt.NodeID != "2" || resolved.ComfyUI.Bindings.Prompt.InputName != "text" {
			t.Fatalf("resolved ComfyUI = %#v, %v", resolved.ComfyUI, err)
		}
		comfyPath := filepath.Join(t.TempDir(), "comfy.toml")
		_ = WriteSettingsFile(comfyPath, Settings{ImageAPIProfiles: []ImageAPIProfileSettings{comfyProf}})
		if loaded, err := ReadSettingsFile(comfyPath); err != nil || len(loaded.ImageAPIProfiles) != 1 || loaded.ImageAPIProfiles[0].ComfyUI.Workflow != workflow || loaded.ImageAPIProfiles[0].ComfyUI.Bindings.Count.InputName != "batch_size" {
			t.Fatalf("reloaded ComfyUI = %#v, %v", loaded.ImageAPIProfiles, err)
		}
	})
}
