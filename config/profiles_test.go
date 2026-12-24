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
			Theme: "light", AgentToolParallelism: new(6),
			AgentModels:  AgentModelSettings{IDE: AgentModelOverride{ProfileID: "writing-model"}, ConfigManager: AgentModelOverride{ThinkingLevel: "low"}},
			AgentPrompts: AgentPromptSettings{Default: AgentPromptOverride{FlowPrompt: "shared"}, IDE: AgentPromptOverride{SystemPrompt: "writing"}, ConfigManager: AgentPromptOverride{FlowPrompt: "retired"}},
			CustomAgents: []CustomAgentConfig{{ID: "editor", Name: "Editor", Contract: AgentContractWritingPrimary, Enabled: new(true)}},
			SubAgents:    []SubAgentConfig{{ID: "researcher", Name: "Researcher", Description: "Research", SystemPrompt: "Concise.", Parents: []string{AgentKindIDE}, Enabled: new(true)}},
		}
		userPath := UserConfigPath(dataDir)
		check(t, WriteSettingsFile(userPath, legacy) == nil, "write legacy")
		original, _ := os.ReadFile(userPath)
		check(t, EnsureAgentProfiles(dataDir) == nil, "ensure profiles")
		backup, err := os.ReadFile(userPath + agentProfilesBackupSuffix)
		plain, pErr := ReadSettingsFile(userPath)
		check(t, err == nil && bytes.Equal(backup, original) && pErr == nil && plain.Theme == "light" && reflect.DeepEqual(extractAgentProfileSettings(plain), Settings{}) && reflect.DeepEqual(plain.AgentModels.ConfigManager, legacy.AgentModels.ConfigManager), "migration mismatch: err=%v pErr=%v plain=%+v", err, pErr, plain)
		_ = os.WriteFile(filepath.Join(AgentProfilesRoot(dataDir), "custom", "broken.toml"), []byte("schema_version = ["), 0o644)
		profiles, ready, err := LoadAgentProfileSettings(dataDir)
		check(t, err == nil && ready && profiles.AgentModels.IDE.ProfileID == "writing-model" && *profiles.AgentToolParallelism == 6 && len(profiles.CustomAgents) == 1 && len(profiles.SubAgents) == 1, "loaded profiles = %+v, ready=%v, err=%v", profiles, ready, err)
		rev1, _ := UserSettingsRevision(dataDir)
		genPath := filepath.Join(AgentProfilesRoot(dataDir), "main", "general.toml")
		genBytes, _ := os.ReadFile(genPath)
		_ = os.WriteFile(genPath, append(genBytes, '\n'), 0o644)
		rev2, _ := UserSettingsRevision(dataDir)
		_, staleErr := MutateUserSettings(dataDir, rev1, func(s Settings) (Settings, error) { s.Theme = "dark"; return s, nil })
		_, mixedErr := MutateUserSettings(dataDir, "", func(cur Settings) (Settings, error) {
			cur.Theme, cur.AgentModels.IDE.ThinkingLevel = "dark", "high"
			return cur, nil
		})
		afterPlain, _ := ReadSettingsFile(userPath)
		check(t, rev2 != rev1 && errors.Is(staleErr, ErrSettingsRevisionConflict) && mixedErr != nil && afterPlain.Theme == "light", "revision/guard mismatch: rev1=%s rev2=%s stale=%v mixed=%v theme=%q", rev1, rev2, staleErr, mixedErr, afterPlain.Theme)
	})

	t.Run("custom agents lifecycle and sanitization", func(t *testing.T) {
		def := DefaultSettings()
		merged := mergeCustomAgents(
			[]CustomAgentConfig{{ID: "ed", Name: "Old", Contract: AgentContractWritingPrimary, Model: AgentModelOverride{ProfileID: "w"}, Tools: AgentToolOverride{AgentToolFilesystemRead: true}}},
			[]CustomAgentConfig{{ID: "ed", Name: "New", Contract: AgentContractWritingPrimary, Enabled: new(false)}},
		)
		check(t, len(def.CustomAgents) == 0 && def.DefaultImageAgentID != nil && *def.DefaultImageAgentID == "" &&
			len(merged) == 1 && merged[0].Name == "New" && !boolValue(merged[0].Enabled, true) && merged[0].Model.ProfileID == "" && !merged[0].Tools[AgentToolFilesystemRead], "default/merged custom agents = %#v", merged)
		cfg := &Config{
			AgentModels: AgentModelSettings{IDE: AgentModelOverride{ProfileID: "base"}},
			CustomAgents: []CustomAgentConfig{
				{ID: "ed", Name: "Ed", Contract: AgentContractWritingPrimary, Instructions: "Voice.", Model: AgentModelOverride{ProfileID: "custom", ThinkingLevel: "high"}, Tools: AgentToolOverride{AgentToolShell: false}},
				{ID: "old", Name: "Old", Contract: AgentContractWritingPrimary, Enabled: new(false), Instructions: "Archived."},
			},
		}
		check(t, ApplyCustomAgent(cfg, AgentKindIDE, "ed") == nil && cfg.ActiveCustomAgentID == "ed" && cfg.AgentModels.IDE.ProfileID == "custom" && cfg.AgentPrompts.IDE.FlowPrompt == "Voice." &&
			ApplyCustomAgent(cfg, AgentKindGeneral, "ed") != nil && ApplyCustomAgent(cfg, AgentKindIDE, "old") != nil &&
			ApplyPersistedCustomAgent(cfg, AgentKindIDE, "old") == nil && cfg.AgentPrompts.IDE.FlowPrompt == "Archived." &&
			ValidateWorkspaceSettingsPatch(json.RawMessage(`{"custom_agents":[{"id":"ed"}]}`)) != nil, "custom agent lifecycle failed: %+v", cfg)
		san := SanitizeCustomAgents([]CustomAgentConfig{{
			ID: " Writer ", Name: " Writer ", Contract: AgentContractWritingPrimary,
			SkillPolicy:     AgentSkillPolicy{Mode: AgentSkillPolicyExplicit, Pinned: []string{"a", "a", "b"}, Blocked: []string{"b"}},
			ContextBindings: []AgentContextBinding{{ID: " house style ", Content: ""}},
		}})
		check(t, len(san) == 1 && len(san[0].SkillPolicy.Pinned) == 1 && san[0].SkillPolicy.Pinned[0] == "a" && san[0].ContextBindings[0].ID == "house-style", "sanitized custom agent = %#v", san)
	})

	t.Run("runtimes merge patch, selection, and profile roundtrip", func(t *testing.T) {
		orig := Settings{AgentRuntimes: AgentRuntimeSettings{
			IDE:              &RuntimePreferences{Selected: RuntimeCodex, Codex: &CodexRuntimeSettings{Model: "first", Effort: "high"}, Claude: &ClaudeRuntimeSettings{Model: "opus", Effort: "max"}},
			General:          &RuntimePreferences{Selected: RuntimeGrok, Grok: &GrokRuntimeSettings{Model: "g1", Effort: "high"}, Antigravity: &AntigravityRuntimeSettings{Model: "a1", Effort: "low"}},
			InteractiveStory: &RuntimePreferences{Selected: RuntimeClaude, Claude: &ClaudeRuntimeSettings{Model: "story"}},
		}}
		for _, tc := range []struct {
			patch string
			ok    func(Settings) bool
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
			got, err := ApplySettingsMergePatch(orig, json.RawMessage(tc.patch))
			check(t, ValidateWorkspaceSettingsPatch(json.RawMessage(tc.patch)) == nil && err == nil && tc.ok(got), "patch %s failed: %#v, %v", tc.patch, got.AgentRuntimes, err)
		}
		for _, bad := range []string{
			`{"agent_runtimes":{"ide":{"codex":{"effort":"low"}}}}`, `{"agent_runtimes":{"ide":{"selected":"missing"}}}`,
			`{"agent_runtimes":{"image":{"selected":"codex"}}}`, `{"agent_runtimes":{"ide":{"codex":{"unknown":null}}}}`,
		} {
			_, err := ApplySettingsMergePatch(orig, json.RawMessage(bad))
			check(t, errors.Is(err, ErrInvalidSettingsPatch), "invalid runtime patch accepted: %s", bad)
		}
		sel, err := orig.AgentRuntimes.General.Selection(AgentKindGeneral)
		check(t, err == nil && sel.Kind == RuntimeGrok && sel.Grok.Model == "g1" && sel.Antigravity == nil, "selection = %#v, %v", sel, err)
		sel.Grok.Model = "mutated"
		_, imgErr := orig.AgentRuntimes.IDE.Selection(AgentKindImage)
		def, defErr := (AgentRuntimeSettings{}).ForAgent(AgentKindIDE).Selection(AgentKindIDE)
		check(t, orig.AgentRuntimes.General.Grok.Model == "g1" && imgErr != nil &&
			errors.Is((RuntimeSelection{Kind: RuntimeNative, Codex: orig.AgentRuntimes.IDE.Codex}).Validate(AgentKindIDE), errInvalidAgentRuntime) &&
			defErr == nil && def.Kind == RuntimeNative, "runtime selection guards failed")
		var restored Settings
		for _, kind := range []string{AgentKindIDE, AgentKindGeneral, AgentKindInteractiveStory} {
			p := fixedAgentProfile{Kind: kind, FileKind: kind}
			raw, err := encodeMainAgentProfile(orig, p)
			check(t, err == nil && decodeMainAgentProfile(kind+".toml", raw, p, &restored) == nil, "profile roundtrip %s failed: %v", kind, err)
		}
		check(t, reflect.DeepEqual(orig.AgentRuntimes, restored.AgentRuntimes), "profile roundtrip lost runtimes: %#v", restored.AgentRuntimes)
	})
}

func TestModelAndImageAPIProfiles(t *testing.T) {
	t.Run("legacy model migration, dedup, and credential split", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.toml")
		_ = os.WriteFile(path, []byte("[[model_profiles]]\nid = \"doubao\"\nname = \"Doubao\"\nopenai_api_key = \"legacy-key\"\nopenai_base_url = \"https://ark.cn-beijing.volces.com/api/v3\"\nopenai_model = \"doubao-seed\"\n"), 0o644)
		s, err := ReadSettingsFile(path)
		ep, ok := modelCatalog.findEndpoint(s.ModelEndpoints, s.ModelProfiles[0].EndpointID)
		_ = WriteSettingsFile(path, s)
		raw, _ := os.ReadFile(path)
		check(t, err == nil && ok && ep.APIKey == "legacy-key" && ep.Provider == string(providers.ProviderVolcengine) && ep.Protocol == string(providers.ProtocolOpenAIChatCompletions) && s.ModelProfiles[0].Model == "doubao-seed" &&
			!strings.Contains(string(raw), "openai_api_key") && strings.Contains(string(raw), `api_key = 'legacy-key'`), "legacy migration: err=%v profile=%#v ep=%#v", err, s.ModelProfiles[0], ep)
		dedup, migrated := migrateModelEndpointSettings(Settings{ModelProfiles: []ModelProfileSettings{
			{ID: "first", Provider: string(providers.ProviderOpenAI), APIKey: "k", BaseURL: "https://models.example/v1", Model: "m1"},
			{ID: "second", Provider: string(providers.ProviderOpenAI), APIKey: "k", BaseURL: "https://models.example/v1", Model: "m2"},
		}})
		check(t, migrated && len(dedup.ModelEndpoints) == 1 && dedup.ModelProfiles[0].EndpointID == dedup.ModelProfiles[1].EndpointID, "same-route dedup: %#v", dedup)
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
		check(t, epInh.APIKey == "def-key" && epExp.APIKey == "exp-key" && byID["inherited"].EndpointID != byID["explicit"].EndpointID, "credential split: inh=%#v exp=%#v", epInh, epExp)
	})

	t.Run("routing, drafts, origin isolation, and incomplete draft roundtrip", func(t *testing.T) {
		cfg := &Config{
			ModelEndpoints: []ModelEndpointSettings{{ID: "shared", Provider: string(providers.ProviderOpenAI), Protocol: string(providers.ProtocolOpenAIChatCompletions), APIKey: "k", BaseURL: "https://models.example/v1"}},
			ModelProfiles:  []ModelProfileSettings{{ID: "writer", EndpointID: "shared", Model: "writer-m", ContextWindowTokens: new(1000000), MaxTokens: new(32768)}, {ID: "game", EndpointID: "shared", Model: "game-m"}},
			AgentModels:    AgentModelSettings{Default: AgentModelOverride{ThinkingLevel: "xhigh"}, IDE: AgentModelOverride{ProfileID: "writer", ThinkingLevel: "none"}, InteractiveStory: AgentModelOverride{ProfileID: "game"}},
		}
		w, g := ResolveAgentModel(cfg, AgentKindIDE), ResolveAgentModel(cfg, AgentKindInteractiveStory)
		draft, err := ResolveModelProfileDraft(cfg, ModelEndpointSettings{ID: "shared", Provider: string(providers.ProviderOpenAI), BaseURL: "https://new.example/v1", APIKey: "new-k"}, ModelProfileSettings{ID: "writer", EndpointID: "shared", Model: "writer-m"})
		r1 := ResolveAgentModel(&Config{OpenAIBaseURL: "https://api.openai.com/v1", OpenAIModel: "gpt-4.1"}, AgentKindIDE)
		r2 := ResolveAgentModel(&Config{ModelProfiles: []ModelProfileSettings{{ID: "default", Provider: string(providers.ProviderOpenAI), Model: "gpt-5"}}}, AgentKindIDE)
		r3 := ResolveAgentModel(&Config{OpenAIAPIKey: "legacy", OpenAIBaseURL: "https://api.deepseek.com", ModelProfiles: []ModelProfileSettings{{ID: "default", Provider: string(providers.ProviderOpenAICompatible), Model: "m"}}}, AgentKindIDE)
		check(t, w.APIKey == "k" && w.Model == "writer-m" && w.ContextWindowTokens == 1000000 && *w.MaxTokens == 32768 && w.ThinkingLevel == string(providers.ThinkingLevelOff) &&
			g.Model == "game-m" && g.ThinkingLevel == string(providers.ThinkingLevelXHigh) && g.MaxTokens == nil &&
			err == nil && draft.BaseURL == "https://new.example/v1" && draft.APIKey == "new-k" &&
			r1.Provider == string(providers.ProviderOpenAI) && r1.Protocol == string(providers.ProtocolOpenAIChatCompletions) &&
			r2.Provider == string(providers.ProviderOpenAI) && r2.Protocol == "" && r3.BaseURL == "" && r3.APIKey == "", "routing/draft mismatch")
		isoCfg := &Config{ModelProfiles: []ModelProfileSettings{
			{ID: "default", Provider: string(providers.ProviderDeepSeek), APIKey: "secret", BaseURL: "https://api.deepseek.com", Model: "m"},
			{ID: "same-origin", Provider: string(providers.ProviderDeepSeek), Protocol: string(providers.ProtocolAnthropicMessages), BaseURL: "https://api.deepseek.com/anthropic", Model: "m"},
			{ID: "other-origin", Provider: string(providers.ProviderDeepSeek), BaseURL: "https://gateway.example/v1", Model: "m"},
			{ID: "other-provider", Provider: "google", Model: "gemini"},
		}}
		for id, wantKey := range map[string]string{"same-origin": "secret", "other-origin": "", "other-provider": ""} {
			isoCfg.AgentModels.IDE.ProfileID = id
			check(t, ResolveAgentModel(isoCfg, AgentKindIDE).APIKey == wantKey, "%s APIKey mismatch", id)
		}
		parent := ModelProfileSettings{
			ID: "default", Name: "Alias", Provider: string(providers.ProviderDeepSeek), Protocol: string(providers.ProtocolOpenAIChatCompletions),
			APIKey: "secret", BaseURL: "https://api.deepseek.com", Headers: map[string]string{"X-T": "t"}, ProtocolOptions: map[string]any{"k": "v"},
			SessionKeyMapping: &providers.SessionKeyMapping{Location: providers.SessionKeyLocationHeader, Name: "X-S"},
		}
		m1 := modelCatalog.mergeProfiles([]ModelProfileSettings{parent}, []ModelProfileSettings{{ID: "default", BaseURL: "https://other.example/v1"}})[0]
		m2 := modelCatalog.mergeProfiles([]ModelProfileSettings{parent}, []ModelProfileSettings{{ID: "default", Protocol: string(providers.ProtocolAnthropicMessages), BaseURL: "https://api.deepseek.com/anthropic"}})[0]
		m3 := modelCatalog.mergeProfiles([]ModelProfileSettings{parent}, []ModelProfileSettings{{ID: "default", Provider: string(providers.ProviderOpenAI), Model: "gpt-5"}})[0]
		check(t, m1.APIKey == "" && m1.Headers == nil && m1.ProtocolOptions == nil && m1.SessionKeyMapping == nil && m1.Name == "" &&
			m2.APIKey == "secret" && m2.Headers["X-T"] == "t" && m2.ProtocolOptions == nil && m2.SessionKeyMapping == nil &&
			m3.BaseURL == "" && m3.Protocol == "", "merge profiles mismatch: m1=%#v m2=%#v m3=%#v", m1, m2, m3)

		s := sanitizeEditableSettings(Settings{
			OpenAIAPIKey: "legacy-key", OpenAIBaseURL: "https://legacy.example/v1",
			ModelProfiles: []ModelProfileSettings{
				{ID: "default", Name: "Main"},
				{Model: " gpt-4.1 ", Name: " Fast ", ContextWindowTokens: new(3000000), MaxTokens: new(0)},
				{Name: " Draft ", APIKey: "dk", BaseURL: " https://draft.example/v1 ", ContextWindowTokens: new(defaultContextWindow)},
				{ID: "  "},
			},
		})
		draftPath := filepath.Join(t.TempDir(), "draft.toml")
		_ = WriteSettingsFile(draftPath, s)
		reloaded, err := ReadSettingsFile(draftPath)
		check(t, s.OpenAIAPIKey == "" && len(s.ModelProfiles) == 3 && s.ModelProfiles[0].Model == "" && s.ModelProfiles[1].ID == "gpt-4.1" && *s.ModelProfiles[1].ContextWindowTokens == maxContextWindow && s.ModelProfiles[1].MaxTokens == nil && s.ModelProfiles[2].ID == "" && s.ModelProfiles[2].Name == "Draft" &&
			err == nil && len(reloaded.ModelProfiles) == 3 && reloaded.ModelProfiles[2].Name == "Draft", "draft sanitize/reload: %#v err=%v", reloaded.ModelProfiles, err)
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
			encoded, _ := json.Marshal(sel)
			check(t, err == nil && got.Model == "m" && got.APIKey == "secret" && got.Headers["X-R"] == "1" && !strings.Contains(string(encoded), "secret"), "%s resolve: %+v, %v", kind, got, err)
			got.Headers["X-R"] = "mutated"
			cfg.ModelEndpoints[0].Protocol = "openai-chat-completions"
			_, protoErr := ResolveRuntimeModel(&cfg, sel)
			cfg.ModelEndpoints[0].Protocol, cfg.ModelEndpoints[0].ProtocolOptions = "", map[string]any{"x": 1}
			_, optErr := ResolveRuntimeModel(&cfg, sel)
			check(t, cfg.ModelEndpoints[0].Headers["X-R"] == "1" && errors.Is(protoErr, ErrRuntimeModelProfile) && errors.Is(optErr, ErrRuntimeModelProfile), "%s guards failed", kind)
		}
		for _, bad := range []CodexRuntimeSettings{{ProfileID: " "}, {ProfileID: "p", Model: "m"}, {ProfileID: "p", Effort: "high"}} {
			check(t, (RuntimePreferences{Codex: &bad}).Validate() != nil, "accepted conflicting runtime source: %#v", bad)
		}

		imgCfg := &Config{
			ImageAPIEndpoints: []ImageAPIEndpointSettings{{ID: "shared", Provider: ImageProviderOpenAI, Protocol: ImageProtocolOpenAI, APIKey: "shared-key", BaseURL: "https://images.example/v1"}},
			ImageAPIProfiles:  []ImageAPIProfileSettings{{ID: "cover", EndpointID: "shared", Model: "cover-m"}, {ID: "comfy", Provider: ImageProviderComfyUI, BaseURL: "http://127.0.0.1:8188"}},
		}
		cover, err := ResolveImageAPIProfile(imgCfg, "cover")
		draft, dErr := ResolveImageAPIProfileEndpointDraft(imgCfg, ImageAPIEndpointSettings{ID: "shared", Provider: ImageProviderOpenAI, Protocol: ImageProtocolOpenAI, BaseURL: "https://new.example/v1", APIKey: "new-key"}, ImageAPIProfileSettings{ID: "cover", EndpointID: "shared", Model: "cover-m"})
		comfyDraft, comfyEP := ImageAPIProfileSettings{ID: "comfy", Provider: ImageProviderComfyUI}, ImageAPIEndpointSettings{Provider: ImageProviderComfyUI}
		conn, cErr := ResolveImageAPIConnectionEndpointDraft(imgCfg, comfyEP, comfyDraft)
		_, gErr := ResolveImageAPIProfileEndpointDraft(imgCfg, comfyEP, comfyDraft)
		check(t, err == nil && cover.APIKey == "shared-key" && cover.BaseURL == "https://images.example/v1" && cover.Model == "cover-m" &&
			dErr == nil && draft.BaseURL == "https://new.example/v1" && draft.APIKey == "new-key" &&
			cErr == nil && conn.Protocol == ImageProtocolComfyUI && conn.ComfyUI.WorkflowMode == ComfyUIWorkflowRemote &&
			errors.Is(gErr, errComfyUIWorkflowMissing), "image API draft/connection mismatch")
		workflow := `{"1":{"class_type":"Example","inputs":{"seed":9007199254740993}}}`
		comfyProf := ImageAPIProfileSettings{
			ID: "comfy", Provider: ImageProviderComfyUI,
			ComfyUI: &ComfyUIProfileSettings{
				WorkflowMode: ComfyUIWorkflowRemote, Workflow: workflow, WorkflowName: "Saved", WorkflowID: "wf-1", WorkflowPath: "folder/saved.json",
				Bindings: &ComfyUIBindings{Prompt: &ComfyUIInputBinding{NodeID: " 2 ", InputName: " text "}, Count: &ComfyUIInputBinding{NodeID: "4", InputName: "batch_size"}},
			},
		}
		resolved, rErr := ResolveImageAPIProfile(&Config{DefaultImageAPIProfileID: "comfy", ImageAPIProfiles: []ImageAPIProfileSettings{comfyProf}}, "")
		comfyPath := filepath.Join(t.TempDir(), "comfy.toml")
		_ = WriteSettingsFile(comfyPath, Settings{ImageAPIProfiles: []ImageAPIProfileSettings{comfyProf}})
		loaded, lErr := ReadSettingsFile(comfyPath)
		check(t, rErr == nil && resolved.ComfyUI.Bindings.Prompt.NodeID == "2" && resolved.ComfyUI.Bindings.Prompt.InputName == "text" &&
			lErr == nil && len(loaded.ImageAPIProfiles) == 1 && loaded.ImageAPIProfiles[0].ComfyUI.Workflow == workflow && loaded.ImageAPIProfiles[0].ComfyUI.Bindings.Count.InputName == "batch_size", "ComfyUI roundtrip failed")
	})
}
