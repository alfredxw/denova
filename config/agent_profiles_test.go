package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestAgentProfilesMigrationIsolationRevisionsAndMutationGuard(t *testing.T) {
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
	plain, err := ReadSettingsFile(userPath)
	if err != nil || plain.Theme != "light" || !reflect.DeepEqual(extractAgentProfileSettings(plain), Settings{}) ||
		!reflect.DeepEqual(plain.AgentModels.ConfigManager, legacy.AgentModels.ConfigManager) {
		t.Fatalf("cleaned plain settings = %+v, %v", plain, err)
	}

	// Malformed profile file is isolated without invalidating valid catalog.
	_ = os.WriteFile(filepath.Join(AgentProfilesRoot(dataDir), "custom", "broken.toml"), []byte("schema_version = ["), 0o644)
	profiles, ready, err := LoadAgentProfileSettings(dataDir)
	if err != nil || !ready || profiles.AgentModels.IDE.ProfileID != "writing-model" ||
		*profiles.AgentToolParallelism != 6 || len(profiles.CustomAgents) != 1 || len(profiles.SubAgents) != 1 {
		t.Fatalf("loaded profiles = %+v, ready=%v, err=%v", profiles, ready, err)
	}

	// Aggregate revision tracks profile edits and rejects stale mutations.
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

	// Ordinary mutator refuses mixed profile edits without partially committing config.toml.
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
}

func TestCustomAgentsLifecycleAndSanitization(t *testing.T) {
	if def := DefaultSettings(); len(def.CustomAgents) != 0 || def.DefaultImageAgentID == nil || *def.DefaultImageAgentID != "" {
		t.Fatalf("default custom agents = %+v", def.CustomAgents)
	}
	// Complete replacement merge by ID.
	merged := MergeCustomAgents(
		[]CustomAgentConfig{{ID: "ed", Name: "Old", Contract: AgentContractWritingPrimary, Model: AgentModelOverride{ProfileID: "w"}, Tools: AgentToolOverride{AgentToolFilesystemRead: true}}},
		[]CustomAgentConfig{{ID: "ed", Name: "New", Contract: AgentContractWritingPrimary, Enabled: boolPtr(false)}},
	)
	if len(merged) != 1 || merged[0].Name != "New" || CustomAgentEnabled(merged[0]) || merged[0].Model.ProfileID != "" || merged[0].Tools[AgentToolFilesystemRead] {
		t.Fatalf("merged custom agents = %#v", merged)
	}
	// ApplyCustomAgent projects independent definition, enforces contract, and separates active vs persisted disabled agents.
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
}

func TestAgentRuntimesPatchMergeSelectionAndProfileRoundTrip(t *testing.T) {
	orig := Settings{AgentRuntimes: AgentRuntimeSettings{
		IDE: &RuntimePreferences{
			Selected: RuntimeCodex,
			Codex:    &CodexRuntimeSettings{Model: "first", Effort: "high"},
			Claude:   &ClaudeRuntimeSettings{Model: "opus", Effort: "max"},
		},
		General: &RuntimePreferences{
			Selected:    RuntimeGrok,
			Grok:        &GrokRuntimeSettings{Model: "g1", Effort: "high"},
			Antigravity: &AntigravityRuntimeSettings{Model: "a1", Effort: "low"},
		},
		InteractiveStory: &RuntimePreferences{
			Selected: RuntimeClaude,
			Claude:   &ClaudeRuntimeSettings{Model: "story"},
		},
	}}

	// MergePatch preserves inactive branches, replaces whole engine model objects, and supports null clears.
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
		got, err := ApplySettingsMergePatch(orig, json.RawMessage(tc.patch))
		if err != nil || !tc.check(got) {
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

	// Selection isolates active branch, clones immutably, rejects unsupported AgentKind and mixed branches.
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

	// Round-trip through Agent Profile TOML documents.
	var restored Settings
	for _, kind := range []string{AgentKindIDE, AgentKindGeneral, AgentKindInteractiveStory} {
		p := fixedAgentProfile{Kind: kind, FileKind: kind}
		raw, err := encodeMainAgentProfile(orig, p)
		if err != nil {
			t.Fatal(err)
		}
		doc, err := decodeMainAgentProfile(kind+".toml", raw, p)
		if err != nil {
			t.Fatal(err)
		}
		if err := applyMainAgentProfile(&restored, doc, p); err != nil {
			t.Fatal(err)
		}
	}
	if !reflect.DeepEqual(orig.AgentRuntimes, restored.AgentRuntimes) {
		t.Fatalf("profile roundtrip lost runtimes: %#v", restored.AgentRuntimes)
	}
}
