package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	agenttool "github.com/alfredxw/denova/agent/tool"
	toml "github.com/pelletier/go-toml/v2"
)

func TestMergeAndSanitizeSettings(t *testing.T) {
	parent := Settings{
		OpenAIBaseURL: "https://parent", OpenAIModel: "p-model", MaxIteration: intPtr(10),
		AutoSaveEnabled: boolPtr(true), Language: "auto", Theme: "dark",
		TerminalCommands: DefaultTerminalCommands(),
	}
	child := Settings{
		OpenAIModel: "c-model", AutoSaveEnabled: boolPtr(false), Language: "en-US", Theme: "light",
		RemoteAccessUsername: "reader", RemoteAccessPasswordHash: "$2a$10$hash",
		TerminalCommands: []TerminalCommandSettings{},
	}
	out := Merge(parent, child)
	if out.OpenAIBaseURL != "https://parent" || out.OpenAIModel != "c-model" ||
		*out.MaxIteration != 10 || *out.AutoSaveEnabled || out.Language != "en-US" || out.Theme != "light" ||
		!out.RemoteAccessPasswordSet || out.TerminalCommands == nil || len(out.TerminalCommands) != 0 {
		t.Fatalf("unexpected Merge result: %+v", out)
	}

	p := filepath.Join(t.TempDir(), "config.toml")
	if missing, err := ReadSettingsFile(p); err != nil || missing.OpenAIModel != "" {
		t.Fatalf("missing file read: %+v, %v", missing, err)
	}
	in := Settings{
		ModelProfiles: []ModelProfileSettings{{ID: "default", EndpointID: "default", Model: "abc"}},
		NovaDir:       "/tmp/ignored", Language: "fr-FR", Theme: "neon", MotionIntensity: "chaotic",
		BackendPort: intPtr(70000), FrontendPort: intPtr(0),
		AgentIdleTimeoutSeconds: intPtr(-1), AgentToolResultLimitKB: intPtr(0),
		TerminalCommands: []TerminalCommandSettings{}, InteractiveStageTextMaxWidth: intPtr(1120),
	}
	if err := WriteSettingsFile(p, in); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(p)
	if strings.Contains(string(raw), "nova_dir") {
		t.Fatalf("nova_dir persisted:\n%s", raw)
	}
	reloaded, err := ReadSettingsFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Language != "" || reloaded.Theme != "" || reloaded.MotionIntensity != "" ||
		reloaded.BackendPort != nil || reloaded.FrontendPort != nil || reloaded.AgentIdleTimeoutSeconds != nil ||
		*reloaded.AgentToolResultLimitKB != DefaultAgentToolResultLimitKB ||
		reloaded.TerminalCommands == nil || len(reloaded.TerminalCommands) != 0 ||
		*Merge(DefaultSettings(), reloaded).InteractiveStageTextMaxWidth != 1120 {
		t.Fatalf("sanitized roundtrip mismatch: %+v", reloaded)
	}
	if _, err := PrepareUserSettingsForWrite(Settings{}, Settings{TerminalCommands: []TerminalCommandSettings{
		{ID: "dup", Name: "A", Command: "a"}, {ID: "dup", Name: "B", Command: "b"},
	}}); !errors.Is(err, ErrInvalidTerminalCommand) {
		t.Fatalf("duplicate terminal command error = %v", err)
	}
}

func TestLayeredWorkspaceScopeAndCatalogProjections(t *testing.T) {
	home, ws := t.TempDir(), t.TempDir()
	lowThreshold, disableToolCtx := 0.20, false
	defaultGuidance, clearGuidance := "Keep rejected evidence.", ""
	if err := WriteSettingsFile(UserConfigPath(home), Settings{
		OpenAIModel: "user-model", BackendPort: intPtr(18080), AllowLANAccess: boolPtr(true),
		RemoteAccessUsername: "user", RemoteAccessPasswordHash: "$2a$10$user",
		AgentApprovalMode: AgentApprovalAsk, ShellEnvironmentMode: ShellEnvironmentAuto,
		ShellEnvironmentShell: "/bin/zsh", AgentBashPath: "/bin/bash",
		InteractiveStageCharacterLayout: "left",
		AgentModels:                     AgentModelSettings{InteractiveStory: AgentModelOverride{ProfileID: "user-model"}},
		AgentContexts: AgentContextSettings{
			Default: AgentContextOverride{CompactionThreshold: &lowThreshold, CheckpointGuidance: &defaultGuidance},
			IDE:     AgentContextOverride{ToolResultContextEnabled: &disableToolCtx, CheckpointGuidance: &clearGuidance},
		},
	}); err != nil {
		t.Fatal(err)
	}
	wsTOML := strings.Join([]string{
		`nova_dir = "/tmp/ws"`, `openai_model = "ws-model"`, `backend_port = 19090`,
		`allow_lan_access = false`, `agent_approval_mode = "full_access"`,
		`shell_environment_shell = "/tmp/evil"`, `agent_bash_path = "/tmp/evil-bash"`,
		`interactive_stage_character_layout = "right"`,
		`[agent_models.interactive_story]`, `profile_id = "ws-model"`,
		`[agent_tools.ide]`, `shell = false`,
	}, "\n") + "\n"
	_ = os.MkdirAll(filepath.Join(ws, ".nova"), 0o755)
	_ = os.WriteFile(filepath.Join(ws, ".nova", "config.toml"), []byte(wsTOML), 0o644)

	layered, err := LoadLayered(home, ws)
	if err != nil {
		t.Fatal(err)
	}
	if layered.Workspace.BackendPort != nil || layered.Workspace.AgentApprovalMode != "" ||
		layered.Workspace.ShellEnvironmentShell != "" || layered.Workspace.InteractiveStageCharacterLayout != "" ||
		layered.Workspace.AgentModels.InteractiveStory.ProfileID != "" {
		t.Fatalf("workspace leaked user/host settings: %+v", layered.Workspace)
	}
	if *layered.Effective.BackendPort != 18080 || layered.Effective.AgentApprovalMode != AgentApprovalAsk ||
		layered.Effective.ShellEnvironmentShell != "/bin/zsh" || layered.Effective.NovaDir != normalizePath(home) ||
		layered.Inherited.User.AgentModels.InteractiveStory.ProfileID == "user-model" ||
		layered.Inherited.Workspace.AgentModels.InteractiveStory.ProfileID != "user-model" {
		t.Fatalf("layered precedence broken: effective=%+v inherited=%+v", layered.Effective, layered.Inherited)
	}
	// Check tool manifest & context projections.
	ideManifest := layered.ResolvedAgentToolManifests[AgentKindIDE]
	var shellEntry ResolvedAgentToolCapability
	for _, e := range ideManifest {
		if e.Capability == AgentToolShell {
			shellEntry = e
		}
		if e.Capability == AgentToolDelegation && e.ToolDescriptors["await"].Execution != agenttool.ToolExecutionInteractiveWait {
			t.Fatalf("delegation await descriptor = %#v", e.ToolDescriptors["await"])
		}
	}
	if shellEntry.Allowed || shellEntry.Availability != AgentToolAvailabilityUnavailable || shellEntry.UnavailableReasonKey != AgentToolUnavailableDisabledByPolicy {
		t.Fatalf("IDE shell manifest = %#v", shellEntry)
	}
	if len(layered.ResolvedAgentToolManifests[AgentKindVersionSummary]) != 0 || len(layered.ResolvedAgentToolManifests[AgentKindToolAgent]) != 0 {
		t.Fatal("model-only agents must have empty tool manifests")
	}
	ideCtx := layered.ResolvedAgentContexts[AgentKindIDE]
	if ideCtx.CompactionThreshold != 0.50 || ideCtx.ToolResultContextEnabled || ideCtx.CheckpointGuidance != "" ||
		layered.ResolvedAgentContexts[AgentKindGeneral].CheckpointGuidance != defaultGuidance {
		t.Fatalf("resolved contexts = %#v", layered.ResolvedAgentContexts)
	}

	// PrepareWorkspaceAgentSettingsForWrite preserves reversible legacy general fields while updating workspace-scoped overrides.
	prep := PrepareWorkspaceAgentSettingsForWrite(
		Settings{OpenAIModel: "legacy-ws", AgentTools: AgentToolSettings{IDE: AgentToolOverride{AgentToolShell: true}}},
		Settings{OpenAIModel: "ignored", AgentApprovalMode: AgentApprovalFullAccess, AgentTools: AgentToolSettings{IDE: AgentToolOverride{AgentToolShell: false}}},
	)
	if prep.OpenAIModel != "legacy-ws" || prep.AgentApprovalMode != "" || prep.AgentTools.IDE[AgentToolShell] {
		t.Fatalf("workspace prepare = %+v", prep)
	}
}

func TestRemoteAccessAndApprovalRules(t *testing.T) {
	enabled := true
	if _, err := PrepareUserSettingsForWrite(Settings{}, Settings{AllowLANAccess: &enabled}); err == nil {
		t.Fatal("enabled LAN without credentials accepted")
	}
	prep, err := PrepareUserSettingsForWrite(Settings{}, Settings{AllowLANAccess: &enabled, RemoteAccessUsername: " reader ", RemoteAccessPassword: "secret"})
	if err != nil || prep.RemoteAccessUsername != "reader" || prep.RemoteAccessPassword != "" || !prep.RemoteAccessPasswordSet || !CheckRemoteAccessPassword(prep.RemoteAccessPasswordHash, "secret") {
		t.Fatalf("prepared remote access = %+v, %v", prep, err)
	}
	encoded, _ := json.Marshal(prep)
	if strings.Contains(string(encoded), "remote_access_password_hash") {
		t.Fatalf("password hash leaked to JSON: %s", encoded)
	}
	kept, err := PrepareUserSettingsForWrite(prep, Settings{AllowLANAccess: &enabled, RemoteAccessUsername: "reader"})
	if err != nil || kept.RemoteAccessPasswordHash != prep.RemoteAccessPasswordHash {
		t.Fatal("existing password hash was not preserved")
	}

	if NormalizeAgentApprovalMode("unknown") != AgentApprovalAsk {
		t.Fatal("unknown approval mode must fail closed to ask")
	}
	rule := AgentApprovalRule{
		ID: "r1", Scope: AgentApprovalRuleWorkspace, ProjectID: "p1", ToolName: "bash",
		Matcher: AgentApprovalMatcherShell, MatcherVersion: AgentApprovalRuleMatcherVersion,
		MatchKey: `["go","test"]`, DisplayPattern: "go test", ApprovedArgsHash: strings.Repeat("a", 64),
		ApprovedInput: "go test ./...", CreatedAt: time.Now(),
	}
	if err := ValidateAgentApprovalRules([]AgentApprovalRule{rule}); err != nil {
		t.Fatal(err)
	}
	bad := rule
	bad.ProjectID = ""
	if ValidateAgentApprovalRules([]AgentApprovalRule{bad}) == nil {
		t.Fatal("rule without project/workspace accepted")
	}
}

func TestMutateSettingsFileCASAndSerialization(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := WriteSettingsFile(path, Settings{ModelProfiles: []ModelProfileSettings{{ID: "default", EndpointID: "default", Model: "base"}}, Theme: "dark"}); err != nil {
		t.Fatal(err)
	}
	rev, err := SettingsFileRevision(path)
	if err != nil {
		t.Fatal(err)
	}
	errs := make([]error, 2)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, model := range []string{"first", "second"} {
		wg.Add(1)
		go func(i int, model string) {
			defer wg.Done()
			<-start
			_, errs[i] = MutateSettingsFile(path, rev, func(cur Settings) (Settings, error) {
				cur.ModelProfiles[0].Model = model
				return cur, nil
			})
		}(i, model)
	}
	close(start)
	wg.Wait()
	if (errs[0] == nil) == (errs[1] == nil) || (!errors.Is(errs[0], ErrSettingsRevisionConflict) && !errors.Is(errs[1], ErrSettingsRevisionConflict)) {
		t.Fatalf("CAS results: %v", errs)
	}

	// Blind concurrent mutations serialize without losing either update.
	entered, release := make(chan struct{}), make(chan struct{})
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, errs[0] = MutateSettingsFile(path, "", func(cur Settings) (Settings, error) {
			close(entered)
			<-release
			cur.ModelProfiles[0].Model = "serialized"
			return cur, nil
		})
	}()
	<-entered
	go func() {
		defer wg.Done()
		_, errs[1] = MutateSettingsFile(path, "", func(cur Settings) (Settings, error) {
			cur.Theme = "light"
			return cur, nil
		})
	}()
	close(release)
	wg.Wait()
	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("serialized errors: %v", errs)
	}
	final, _ := ReadSettingsFile(path)
	if final.ModelProfiles[0].Model != "serialized" || final.Theme != "light" {
		t.Fatalf("serialized mutation lost update: %+v", final)
	}
}

func TestMergePatchAndDomainRoundTrips(t *testing.T) {
	// Nested object merge, null clear, array replace, strict unknown/limit rejection.
	base := Settings{
		OpenAIModel: "keep", Theme: "dark",
		ModelProfiles: []ModelProfileSettings{{ID: "a", Model: "a"}, {ID: "b", Model: "b"}},
		AgentModels:   AgentModelSettings{IDE: AgentModelOverride{ProfileID: "writer", ThinkingLevel: "medium"}},
	}
	next, err := ApplySettingsMergePatch(base, json.RawMessage(`{"theme":null,"model_profiles":[{"id":"only","model":"c"}],"agent_models":{"ide":{"thinking_level":"high"}}}`))
	if err != nil || next.OpenAIModel != "keep" || next.Theme != "" || len(next.ModelProfiles) != 1 || next.AgentModels.IDE.ProfileID != "writer" || next.AgentModels.IDE.ThinkingLevel != "high" {
		t.Fatalf("merge patch = %+v, %v", next, err)
	}
	tooLong := strings.Repeat("界", MaxCheckpointGuidanceRunes+1)
	for _, bad := range []string{
		`{"agent_models":{"ide":{"thinking_lvel":"high"}}}`,
		`{"retired_setting":null}`,
		fmt.Sprintf(`{"agent_context":{"ide":{"checkpoint_guidance":%q}}}`, tooLong),
		`{"web_access":{"search_provider":"unknown"}}`,
		`{"web_access":{"tavily":{"mode":"web"}}}`,
	} {
		if _, err := ApplySettingsMergePatch(Settings{}, json.RawMessage(bad)); !errors.Is(err, ErrInvalidSettingsPatch) {
			t.Fatalf("invalid patch accepted: %s (%v)", bad, err)
		}
	}
	for _, wsBad := range []string{`{"theme":"light"}`, `{"web_access":{"search_provider":"deepseek"}}`, `{"speech":{"api_key":"k"}}`, `{"decision":{"enabled":true}}`, `{"agent_quick_prompts":{"writing":[]}}`} {
		if !errors.Is(ValidateWorkspaceSettingsPatch(json.RawMessage(wsBad)), ErrInvalidSettingsPatch) {
			t.Fatalf("workspace accepted user-only patch: %s", wsBad)
		}
	}

	// Domain roundtrips: Market, WebAccess, Speech, Decision, GameCreationDefaults, QuickPrompts.
	path := filepath.Join(t.TempDir(), "domain.toml")
	patched, err := ApplySettingsMergePatch(Settings{Market: MarketSettings{RegistryURL: "https://example.com/index.json"}}, json.RawMessage(`{
		"market":{"github_token":"tok"},
		"web_access":{"search_provider":"deepseek","search_fallback":"none","deepseek":{"api_key":" ds "},"perplexity":{"api_key":"px","mode":"fast"},"tavily":{}},
		"speech":{"endpoint":"http://localhost:8000/v1/audio/speech","api_key":"sk","model":"m","voice":"v"},
		"decision":{"enabled":true,"default_profile_id":"p1","endpoints":[{"id":"e1","endpoint":"http://localhost/dec","api_key":"dk"}],"profiles":[{"id":"p1","endpoint_id":"e1","model":"dm"}]},
		"game_creation_defaults":{"narrative_style_id":"","event_package_ids":[],"default_background":{"mode":"none"}},
		"agent_quick_prompts":{"writing":[{"id":"next","name":"Next","prompt":"Go","behavior":" ","enabled":true}]},
		"agent_quick_prompts_in_commands":true
	}`))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := toml.Marshal(patched)
	if err != nil {
		t.Fatal(err)
	}
	var restored Settings
	if err := toml.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(restored.GameCreationDefaults, patched.GameCreationDefaults) ||
		restored.Speech == nil || *restored.Speech != *patched.Speech ||
		!restored.Decision.Configured() || !*restored.AgentQuickPromptsInCommands {
		t.Fatalf("domain TOML roundtrip mismatch: %+v", restored)
	}
	webCfg := ResolveWebAccessSettings(Merge(DefaultSettings(), restored).WebAccess)
	if webCfg.SearchProvider != "deepseek" || webCfg.DeepSeek.APIKey != "ds" || webCfg.Perplexity.Mode != "fast" || !reflect.DeepEqual(ResolveWebAccessConfig(webCfg), webCfg) {
		t.Fatalf("web access resolved = %+v", webCfg)
	}
	if _, err := PrepareUserSettingsForWrite(Settings{}, restored); err == nil {
		t.Fatal("user settings accepted project-owned game_creation_defaults")
	}
	restored.GameCreationDefaults = nil
	prep, err := PrepareUserSettingsForWrite(Settings{}, restored)
	if err != nil || prep.AgentQuickPrompts["writing"][0].Behavior != AgentQuickPromptBehaviorFill {
		t.Fatalf("quick prompt normalize = %+v, %v", prep.AgentQuickPrompts, err)
	}
	if err := WriteSettingsFile(path, Settings{AgentQuickPrompts: AgentQuickPromptRegistry{"writing": {}}}); err != nil {
		t.Fatal(err)
	}
	if got, _ := ReadSettingsFile(path); got.AgentQuickPrompts["writing"] == nil || len(got.AgentQuickPrompts["writing"]) != 0 {
		t.Fatalf("empty quick prompt scope lost: %#v", got.AgentQuickPrompts)
	}

	// Decision resolution fails closed for unavailable or unsafe defaults.
	disabled := false
	for _, mutate := range []func(*DecisionSettings){
		func(d *DecisionSettings) { d.Enabled = false },
		func(d *DecisionSettings) { d.DefaultProfileID = "missing" },
		func(d *DecisionSettings) { d.Profiles[0].Enabled = &disabled },
		func(d *DecisionSettings) { d.Endpoints[0].Enabled = &disabled },
		func(d *DecisionSettings) { d.Endpoints[0].Endpoint = "file:///tmp/x" },
		func(d *DecisionSettings) { d.Endpoints[0].Endpoint = "https://u:p@example.com/d" },
	} {
		d := &DecisionSettings{
			Enabled: true, DefaultProfileID: "p1",
			Endpoints: []DecisionEndpointSettings{{ID: "e1", Endpoint: "https://a.example/d", APIKey: "k"}},
			Profiles:  []DecisionProfileSettings{{ID: "p1", EndpointID: "e1", Model: "m"}},
		}
		mutate(d)
		if d.Configured() {
			t.Fatal("unavailable decision config unexpectedly resolved")
		}
	}
}
