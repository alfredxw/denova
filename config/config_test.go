package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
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

func TestLoadDefaultsEnvPrecedenceAndWorkspaceLayering(t *testing.T) {
	t.Run("unconfigured models stay empty after reload", func(t *testing.T) {
		t.Chdir(t.TempDir())
		for _, key := range []string{"OPENAI_API_KEY", "OPENAI_BASE_URL", "OPENAI_MODEL", "OPENAI_CONTEXT_WINDOW_TOKENS"} {
			t.Setenv(key, "")
		}
		dataDir := t.TempDir()
		for range 2 {
			cfg, layered, err := LoadWithProject(dataDir, "", "")
			if err != nil || len(layered.Effective.ModelEndpoints) != 0 || len(layered.Effective.ModelProfiles) != 0 {
				t.Fatalf("unconfigured reload: err=%v profiles=%+v", err, layered.Effective.ModelProfiles)
			}
			for _, kind := range []string{AgentKindIDE, AgentKindInteractiveStory} {
				if m := ResolveAgentModel(cfg, kind); m.Model != "" || m.BaseURL != "" || m.APIKey != "" || m.Provider != "" {
					t.Fatalf("unconfigured %s resolved preset: %+v", kind, m)
				}
			}
			if err := WriteSettingsFile(layered.Paths.UserConfig, Settings{Language: "en-US"}); err != nil {
				t.Fatal(err)
			}
		}
	})

	t.Run("data dir env and path normalization", func(t *testing.T) {
		t.Chdir(t.TempDir())
		for _, k := range []string{"DENOVA_DIR", "NOVA_DIR", "DENOVA_WORKSPACE", "NOVA_WORKSPACE"} {
			t.Setenv(k, "")
		}
		cfg := Load()
		want := normalizePath("./.denova")
		if cfg.DenovaDir != want || cfg.NovaDir != want || cfg.Workspace != "" || !cfg.ResumeLastWorkspace {
			t.Fatalf("default Load = %+v", cfg)
		}
		legacyDir := filepath.Join(t.TempDir(), "nova-data")
		t.Setenv("NOVA_DIR", legacyDir)
		if cfg = Load(); cfg.DenovaDir != legacyDir || cfg.NovaDir != legacyDir {
			t.Fatalf("NOVA_DIR fallback = %s/%s", cfg.DenovaDir, cfg.NovaDir)
		}
		denovaDir := filepath.Join(t.TempDir(), "denova-data")
		t.Setenv("DENOVA_DIR", denovaDir)
		if cfg = Load(); cfg.DenovaDir != denovaDir || cfg.NovaDir != denovaDir {
			t.Fatalf("DENOVA_DIR override = %s/%s", cfg.DenovaDir, cfg.NovaDir)
		}
		if abs, err := filepath.Abs("data/nova"); err != nil || normalizePath("data/nova") != abs {
			t.Fatalf("relative path = %s, want %s", normalizePath("data/nova"), abs)
		}
		if home, err := os.UserHomeDir(); err == nil && home != "" && normalizePath("~/.nova") != filepath.Join(home, ".nova") {
			t.Fatalf("home path = %s", normalizePath("~/.nova"))
		}
	})

	t.Run("global config base layer, ports, and env overrides", func(t *testing.T) {
		root, ws := t.TempDir(), t.TempDir()
		t.Chdir(root)
		for _, k := range []string{"DENOVA_DIR", "NOVA_DIR", "OPENAI_API_KEY", "OPENAI_MODEL", "DENOVA_BACKEND_PORT", "NOVA_BACKEND_PORT", "DENOVA_FRONTEND_PORT", "NOVA_FRONTEND_PORT"} {
			t.Setenv(k, "")
		}
		_ = os.WriteFile(filepath.Join(root, "config.toml"), []byte("nova_dir = \"./global-nova\"\nopenai_model = \"global-model\"\nbackend_port = 18080\nfrontend_port = 15173\nagent_idle_timeout_seconds = 0\nagent_tool_result_limit_kb = 0\n"), 0o644)
		cfg, layered, err := LoadWithWorkspace(ws)
		if err != nil || cfg.NovaDir != normalizePath("./global-nova") || cfg.OpenAIModel != "global-model" ||
			cfg.BackendPort != 18080 || cfg.FrontendPort != 15173 || cfg.AgentIdleTimeoutSeconds != 0 ||
			cfg.AgentToolResultLimitKB != DefaultAgentToolResultLimitKB || len(layered.Global.ModelProfiles) != 1 {
			t.Fatalf("global base layer mismatch: err=%v cfg=%+v global=%+v", err, cfg, layered.Global)
		}
		t.Setenv("DENOVA_BACKEND_PORT", "19090")
		t.Setenv("NOVA_BACKEND_PORT", "18080")
		t.Setenv("DENOVA_FRONTEND_PORT", "16173")
		t.Setenv("NOVA_FRONTEND_PORT", "15173")
		t.Setenv("NOVA_AGENT_IDLE_TIMEOUT_SECONDS", "0")
		if cfg = Load(); cfg.BackendPort != 19090 || cfg.FrontendPort != 16173 || cfg.AgentIdleTimeoutSeconds != 0 {
			t.Fatalf("env overrides mismatch: %+v", cfg)
		}
	})

	t.Run("workspace layering, clamping, and model env override", func(t *testing.T) {
		novaDir, ws := t.TempDir(), t.TempDir()
		for _, k := range []string{"DENOVA_DIR", "OPENAI_API_KEY", "OPENAI_MODEL", "NOVA_AGENT_IDLE_TIMEOUT_SECONDS"} {
			t.Setenv(k, "")
		}
		t.Setenv("NOVA_DIR", novaDir)
		_ = WriteSettingsFile(filepath.Join(novaDir, "config.toml"), Settings{
			OpenAIModel: "user-model", Language: "zh-CN", WritingSkillDefault: "novel-lite",
			IDEImagePresetID: "realistic", AgentTraceDisplay: "live", LLMInputLogEnabled: boolPtr(true),
			AgentIdleTimeoutSeconds: intPtr(0), AgentToolResultLimitKB: intPtr(0),
			ProjectFileTreeEntryLimit: intPtr(MaxProjectFileTreeEntryLimit + 1),
			AgentToolParallelism:      intPtr(4), AgentSubAgentParallelism: intPtr(2),
		})
		_ = WriteSettingsFile(filepath.Join(ws, ".nova", "config.toml"), Settings{
			OpenAIModel: "ws-model", Language: "en-US", ProjectFileTreeEntryLimit: intPtr(10),
			AgentTools:           AgentToolSettings{IDE: AgentToolOverride{AgentToolShell: false}},
			AgentToolParallelism: intPtr(100), AgentSubAgentParallelism: intPtr(0),
		})
		cfg, layered, err := LoadWithWorkspace(ws)
		if err != nil || cfg.OpenAIModel != "user-model" || cfg.Language != "zh-CN" || cfg.WritingSkillDefault != "novel-lite" ||
			cfg.IDEImagePresetID != "realistic" || !cfg.LLMInputLogEnabled || cfg.AgentIdleTimeoutSeconds != 0 ||
			cfg.AgentToolResultLimitKB != DefaultAgentToolResultLimitKB || cfg.ProjectFileTreeEntryLimit != MaxProjectFileTreeEntryLimit ||
			cfg.AgentToolParallelism != MaxAgentToolParallelism || cfg.AgentSubAgentParallelism != DefaultAgentSubAgentParallelism ||
			layered.Effective.AgentTraceDisplay != "live" || layered.Workspace.AgentTraceDisplay != "" ||
			layered.Workspace.OpenAIModel != "" || layered.Workspace.ProjectFileTreeEntryLimit != nil || cfg.AgentTools.IDE[AgentToolShell] {
			t.Fatalf("layering mismatch: err=%v cfg=%+v ws=%+v", err, cfg, layered.Workspace)
		}

		t.Setenv("OPENAI_API_KEY", "env-key")
		t.Setenv("OPENAI_BASE_URL", "https://env.example/v1")
		t.Setenv("OPENAI_MODEL", "env-model")
		envCfg := &Config{
			ModelEndpoints: []ModelEndpointSettings{{ID: DefaultModelEndpointID, Provider: "openai", APIKey: "file-key", BaseURL: "https://file.example/v1"}},
			ModelProfiles:  []ModelProfileSettings{{ID: DefaultModelEndpointID, EndpointID: DefaultModelEndpointID, Model: "file-model"}},
		}
		ApplyModelEnvironment(envCfg)
		if r := ResolveAgentModel(envCfg, AgentKindIDE); r.APIKey != "env-key" || r.BaseURL != "https://env.example/v1" || r.Model != "env-model" {
			t.Fatalf("environment model = %#v", r)
		}
	})
}

func TestStartupTemplateUpdatePortAndLANAddress(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	var cfg Config
	if err := toml.NewDecoder(bytes.NewReader(data)).DisallowUnknownFields().Decode(&cfg); err != nil {
		t.Fatalf("startup template decode: %v", err)
	}
	t.Setenv("DENOVA_DIR", "")
	t.Setenv("NOVA_DIR", "")
	for _, tc := range []struct {
		name string
		dirs []string
		want string
	}{
		{"fresh", nil, ".denova"},
		{"legacy only", []string{".nova"}, ".nova"},
		{"both", []string{".nova", ".denova"}, ".denova"},
	} {
		root := t.TempDir()
		t.Chdir(root)
		_ = os.WriteFile("config.toml", data, 0o600)
		for _, d := range tc.dirs {
			_ = os.Mkdir(d, 0o700)
		}
		if got, want := startupNovaDir(), normalizePath(filepath.Join(root, tc.want)); got != want {
			t.Fatalf("%s: startup data dir = %q, want %q", tc.name, got, want)
		}
	}
	for _, tc := range []struct {
		name, fromVersion, updateID, global, user, portEnv string
		want                                               int
	}{
		{"ordinary", "", "", "", "", "", 7789},
		{"v0.5.1 handoff", "v0.5.1", "u1", "", "", "", 8080},
		{"no handoff id", "0.5.1", "", "", "", "", 7789},
		{"user wins", "0.5.1", "u1", "backend_port = 18080\n", "backend_port = 19090\n", "", 19090},
		{"env wins", "0.5.1", "u1", "", "backend_port = 19090\n", "20080", 20080},
	} {
		root := t.TempDir()
		t.Chdir(root)
		dataDir := filepath.Join(root, ".denova")
		_ = os.MkdirAll(dataDir, 0o755)
		t.Setenv("DENOVA_DIR", dataDir)
		t.Setenv("DENOVA_BACKEND_PORT", tc.portEnv)
		t.Setenv("NOVA_BACKEND_PORT", "")
		t.Setenv("DENOVA_UPDATE_FROM_VERSION", tc.fromVersion)
		t.Setenv("DENOVA_UPDATE_ID", tc.updateID)
		_ = os.WriteFile(filepath.Join(root, "config.toml"), []byte(tc.global), 0o600)
		_ = os.WriteFile(UserConfigPath(dataDir), []byte(tc.user), 0o600)
		if loaded, _, err := LoadWithWorkspace(""); err != nil || loaded.BackendPort != tc.want {
			t.Fatalf("%s: startup port = %d, err=%v, want %d", tc.name, loaded.BackendPort, err, tc.want)
		}
	}
	for _, tc := range []struct {
		ips  []string
		want string
	}{
		{[]string{"198.18.0.1", "192.168.3.22"}, "192.168.3.22"},
		{[]string{"8.8.4.4", "172.16.1.2"}, "172.16.1.2"},
		{[]string{"127.0.0.1", "0.0.0.0", "169.254.18.199", "::1", "fe80::1", "10.0.0.12"}, "10.0.0.12"},
		{[]string{"198.18.0.1", "8.8.4.4"}, "8.8.4.4"},
		{[]string{"198.18.0.1", "198.19.0.1"}, LANHTTPHost},
	} {
		var addrs []net.Addr
		for _, ip := range tc.ips {
			addrs = append(addrs, &net.IPNet{IP: net.ParseIP(ip)})
		}
		if got := selectLANAddress(addrs); got != tc.want {
			t.Fatalf("selectLANAddress(%v) = %q, want %q", tc.ips, got, tc.want)
		}
	}
}

func TestSettingsMergeSanitizeScopeRemoteAccessAndCAS(t *testing.T) {
	out := Merge(
		Settings{OpenAIBaseURL: "https://parent", OpenAIModel: "p-model", MaxIteration: intPtr(10), AutoSaveEnabled: boolPtr(true), Language: "auto", Theme: "dark", TerminalCommands: DefaultTerminalCommands()},
		Settings{OpenAIModel: "c-model", AutoSaveEnabled: boolPtr(false), Language: "en-US", Theme: "light", RemoteAccessUsername: "reader", RemoteAccessPasswordHash: "$2a$10$hash", TerminalCommands: []TerminalCommandSettings{}},
	)
	if out.OpenAIBaseURL != "https://parent" || out.OpenAIModel != "c-model" || *out.MaxIteration != 10 || *out.AutoSaveEnabled || out.Language != "en-US" || out.Theme != "light" || !out.RemoteAccessPasswordSet || out.TerminalCommands == nil || len(out.TerminalCommands) != 0 {
		t.Fatalf("unexpected Merge: %+v", out)
	}

	p := filepath.Join(t.TempDir(), "config.toml")
	if missing, err := ReadSettingsFile(p); err != nil || missing.OpenAIModel != "" {
		t.Fatalf("missing file read: %+v, %v", missing, err)
	}
	if err := WriteSettingsFile(p, Settings{
		ModelProfiles: []ModelProfileSettings{{ID: "default", EndpointID: "default", Model: "abc"}},
		NovaDir:       "/tmp/ignored", Language: "fr-FR", Theme: "neon", MotionIntensity: "chaotic",
		BackendPort: intPtr(70000), FrontendPort: intPtr(0), AgentIdleTimeoutSeconds: intPtr(-1), AgentToolResultLimitKB: intPtr(0),
		TerminalCommands: []TerminalCommandSettings{}, InteractiveStageTextMaxWidth: intPtr(1120),
	}); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(p); strings.Contains(string(raw), "nova_dir") {
		t.Fatalf("nova_dir persisted:\n%s", raw)
	}
	reloaded, err := ReadSettingsFile(p)
	if err != nil || reloaded.Language != "" || reloaded.Theme != "" || reloaded.MotionIntensity != "" ||
		reloaded.BackendPort != nil || reloaded.FrontendPort != nil || reloaded.AgentIdleTimeoutSeconds != nil ||
		*reloaded.AgentToolResultLimitKB != DefaultAgentToolResultLimitKB || reloaded.TerminalCommands == nil || len(reloaded.TerminalCommands) != 0 ||
		*Merge(DefaultSettings(), reloaded).InteractiveStageTextMaxWidth != 1120 {
		t.Fatalf("sanitized roundtrip mismatch: err=%v %+v", err, reloaded)
	}
	if _, err := PrepareUserSettingsForWrite(Settings{}, Settings{TerminalCommands: []TerminalCommandSettings{{ID: "dup", Name: "A", Command: "a"}, {ID: "dup", Name: "B", Command: "b"}}}); !errors.Is(err, ErrInvalidTerminalCommand) {
		t.Fatalf("duplicate terminal command error = %v", err)
	}

	// Layered workspace scoping, tool manifests, and context projections.
	home, ws := t.TempDir(), t.TempDir()
	lowThreshold, disableToolCtx := 0.20, false
	defaultGuidance, clearGuidance := "Keep rejected evidence.", ""
	_ = WriteSettingsFile(UserConfigPath(home), Settings{
		OpenAIModel: "user-model", BackendPort: intPtr(18080), AllowLANAccess: boolPtr(true),
		RemoteAccessUsername: "user", RemoteAccessPasswordHash: "$2a$10$user",
		AgentApprovalMode: AgentApprovalAsk, ShellEnvironmentMode: ShellEnvironmentAuto,
		ShellEnvironmentShell: "/bin/zsh", AgentBashPath: "/bin/bash", InteractiveStageCharacterLayout: "left",
		AgentModels: AgentModelSettings{InteractiveStory: AgentModelOverride{ProfileID: "user-model"}},
		AgentContexts: AgentContextSettings{
			Default: AgentContextOverride{CompactionThreshold: &lowThreshold, CheckpointGuidance: &defaultGuidance},
			IDE:     AgentContextOverride{ToolResultContextEnabled: &disableToolCtx, CheckpointGuidance: &clearGuidance},
		},
	})
	_ = os.MkdirAll(filepath.Join(ws, ".nova"), 0o755)
	_ = os.WriteFile(filepath.Join(ws, ".nova", "config.toml"), []byte("nova_dir = \"/tmp/ws\"\nopenai_model = \"ws-model\"\nbackend_port = 19090\nallow_lan_access = false\nagent_approval_mode = \"full_access\"\nshell_environment_shell = \"/tmp/evil\"\nagent_bash_path = \"/tmp/evil-bash\"\ninteractive_stage_character_layout = \"right\"\n[agent_models.interactive_story]\nprofile_id = \"ws-model\"\n[agent_tools.ide]\nshell = false\n"), 0o644)
	layered, err := LoadLayeredWithGlobalAt(home, ws, "", Settings{})
	if err != nil || layered.Workspace.BackendPort != nil || layered.Workspace.AgentApprovalMode != "" ||
		layered.Workspace.ShellEnvironmentShell != "" || layered.Workspace.InteractiveStageCharacterLayout != "" ||
		layered.Workspace.AgentModels.InteractiveStory.ProfileID != "" || *layered.Effective.BackendPort != 18080 ||
		layered.Effective.AgentApprovalMode != AgentApprovalAsk || layered.Effective.ShellEnvironmentShell != "/bin/zsh" ||
		layered.Effective.NovaDir != normalizePath(home) || layered.Inherited.User.AgentModels.InteractiveStory.ProfileID == "user-model" ||
		layered.Inherited.Workspace.AgentModels.InteractiveStory.ProfileID != "user-model" {
		t.Fatalf("layered scope mismatch: err=%v eff=%+v ws=%+v", err, layered.Effective, layered.Workspace)
	}
	var shellEntry ResolvedAgentToolCapability
	for _, e := range layered.ResolvedAgentToolManifests[AgentKindIDE] {
		if e.Capability == AgentToolShell {
			shellEntry = e
		}
		if e.Capability == AgentToolDelegation && e.ToolDescriptors["await"].Execution != agenttool.ToolExecutionInteractiveWait {
			t.Fatalf("delegation await descriptor = %#v", e.ToolDescriptors["await"])
		}
	}
	if shellEntry.Allowed || shellEntry.Availability != AgentToolAvailabilityUnavailable || shellEntry.UnavailableReasonKey != AgentToolUnavailableDisabledByPolicy ||
		len(layered.ResolvedAgentToolManifests[AgentKindVersionSummary]) != 0 || len(layered.ResolvedAgentToolManifests[AgentKindToolAgent]) != 0 {
		t.Fatalf("tool manifests mismatch: shell=%#v", shellEntry)
	}
	if ideCtx := layered.ResolvedAgentContexts[AgentKindIDE]; ideCtx.CompactionThreshold != 0.50 || ideCtx.ToolResultContextEnabled || ideCtx.CheckpointGuidance != "" || layered.ResolvedAgentContexts[AgentKindGeneral].CheckpointGuidance != defaultGuidance {
		t.Fatalf("resolved contexts = %#v", layered.ResolvedAgentContexts)
	}
	prepWS := PrepareWorkspaceAgentSettingsForWrite(
		Settings{OpenAIModel: "legacy-ws", AgentTools: AgentToolSettings{IDE: AgentToolOverride{AgentToolShell: true}}},
		Settings{OpenAIModel: "ignored", AgentApprovalMode: AgentApprovalFullAccess, AgentTools: AgentToolSettings{IDE: AgentToolOverride{AgentToolShell: false}}},
	)
	if prepWS.OpenAIModel != "legacy-ws" || prepWS.AgentApprovalMode != "" || prepWS.AgentTools.IDE[AgentToolShell] {
		t.Fatalf("workspace prepare = %+v", prepWS)
	}

	// Remote access & approval rules.
	if _, err := PrepareUserSettingsForWrite(Settings{}, Settings{AllowLANAccess: boolPtr(true)}); err == nil {
		t.Fatal("enabled LAN without credentials accepted")
	}
	prep, err := PrepareUserSettingsForWrite(Settings{}, Settings{AllowLANAccess: boolPtr(true), RemoteAccessUsername: " reader ", RemoteAccessPassword: "secret"})
	if err != nil || prep.RemoteAccessUsername != "reader" || prep.RemoteAccessPassword != "" || !prep.RemoteAccessPasswordSet || !CheckRemoteAccessPassword(prep.RemoteAccessPasswordHash, "secret") {
		t.Fatalf("prepared remote access = %+v, %v", prep, err)
	}
	if encoded, _ := json.Marshal(prep); strings.Contains(string(encoded), "remote_access_password_hash") {
		t.Fatalf("password hash leaked to JSON: %s", encoded)
	}
	if kept, err := PrepareUserSettingsForWrite(prep, Settings{AllowLANAccess: boolPtr(true), RemoteAccessUsername: "reader"}); err != nil || kept.RemoteAccessPasswordHash != prep.RemoteAccessPasswordHash {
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

	// CAS + serialized blind mutations.
	casPath := filepath.Join(t.TempDir(), "cas.toml")
	_ = WriteSettingsFile(casPath, Settings{ModelProfiles: []ModelProfileSettings{{ID: "default", EndpointID: "default", Model: "base"}}, Theme: "dark"})
	rev, _ := SettingsFileRevision(casPath)
	errs, start := make([]error, 2), make(chan struct{})
	var wg sync.WaitGroup
	for i, model := range []string{"first", "second"} {
		wg.Add(1)
		go func(i int, model string) {
			defer wg.Done()
			<-start
			_, errs[i] = MutateSettingsFile(casPath, rev, func(cur Settings) (Settings, error) { cur.ModelProfiles[0].Model = model; return cur, nil })
		}(i, model)
	}
	close(start)
	wg.Wait()
	if (errs[0] == nil) == (errs[1] == nil) || (!errors.Is(errs[0], ErrSettingsRevisionConflict) && !errors.Is(errs[1], ErrSettingsRevisionConflict)) {
		t.Fatalf("CAS results: %v", errs)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, errs[0] = MutateSettingsFile(casPath, "", func(cur Settings) (Settings, error) {
			close(entered)
			<-release
			cur.ModelProfiles[0].Model = "serialized"
			return cur, nil
		})
	}()
	<-entered
	go func() {
		defer wg.Done()
		_, errs[1] = MutateSettingsFile(casPath, "", func(cur Settings) (Settings, error) { cur.Theme = "light"; return cur, nil })
	}()
	close(release)
	wg.Wait()
	if final, _ := ReadSettingsFile(casPath); errs[0] != nil || errs[1] != nil || final.ModelProfiles[0].Model != "serialized" || final.Theme != "light" {
		t.Fatalf("serialized mutation failed: errs=%v final=%+v", errs, final)
	}
}

func TestMergePatchAndDomainRoundTrips(t *testing.T) {
	base := Settings{
		OpenAIModel: "keep", Theme: "dark",
		ModelProfiles: []ModelProfileSettings{{ID: "a", Model: "a"}, {ID: "b", Model: "b"}},
		AgentModels:   AgentModelSettings{IDE: AgentModelOverride{ProfileID: "writer", ThinkingLevel: "medium"}},
	}
	next, err := ApplySettingsMergePatch(base, json.RawMessage(`{"theme":null,"model_profiles":[{"id":"only","model":"c"}],"agent_models":{"ide":{"thinking_level":"high"}}}`))
	if err != nil || next.OpenAIModel != "keep" || next.Theme != "" || len(next.ModelProfiles) != 1 || next.AgentModels.IDE.ProfileID != "writer" || next.AgentModels.IDE.ThinkingLevel != "high" {
		t.Fatalf("merge patch = %+v, %v", next, err)
	}
	for _, bad := range []string{
		`{"agent_models":{"ide":{"thinking_lvel":"high"}}}`,
		`{"retired_setting":null}`,
		fmt.Sprintf(`{"agent_context":{"ide":{"checkpoint_guidance":%q}}}`, strings.Repeat("界", MaxCheckpointGuidanceRunes+1)),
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
	if err := toml.Unmarshal(raw, &restored); err != nil || !reflect.DeepEqual(restored.GameCreationDefaults, patched.GameCreationDefaults) ||
		restored.Speech == nil || *restored.Speech != *patched.Speech || !restored.Decision.Configured() || !*restored.AgentQuickPromptsInCommands {
		t.Fatalf("domain TOML roundtrip mismatch: err=%v %+v", err, restored)
	}
	if webCfg := ResolveWebAccessSettings(Merge(DefaultSettings(), restored).WebAccess); webCfg.SearchProvider != "deepseek" || webCfg.DeepSeek.APIKey != "ds" || webCfg.Perplexity.Mode != "fast" || !reflect.DeepEqual(ResolveWebAccessConfig(webCfg), webCfg) {
		t.Fatalf("web access resolved = %+v", webCfg)
	}
	if _, err := PrepareUserSettingsForWrite(Settings{}, restored); err == nil {
		t.Fatal("user settings accepted project-owned game_creation_defaults")
	}
	restored.GameCreationDefaults = nil
	if prep, err := PrepareUserSettingsForWrite(Settings{}, restored); err != nil || prep.AgentQuickPrompts["writing"][0].Behavior != AgentQuickPromptBehaviorFill {
		t.Fatalf("quick prompt normalize = %+v, %v", prep.AgentQuickPrompts, err)
	}
	path := filepath.Join(t.TempDir(), "domain.toml")
	_ = WriteSettingsFile(path, Settings{AgentQuickPrompts: AgentQuickPromptRegistry{"writing": {}}})
	if got, _ := ReadSettingsFile(path); got.AgentQuickPrompts["writing"] == nil || len(got.AgentQuickPrompts["writing"]) != 0 {
		t.Fatalf("empty quick prompt scope lost: %#v", got.AgentQuickPrompts)
	}
	for _, mutate := range []func(*DecisionSettings){
		func(d *DecisionSettings) { d.Enabled = false },
		func(d *DecisionSettings) { d.DefaultProfileID = "missing" },
		func(d *DecisionSettings) { d.Profiles[0].Enabled = boolPtr(false) },
		func(d *DecisionSettings) { d.Endpoints[0].Enabled = boolPtr(false) },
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
