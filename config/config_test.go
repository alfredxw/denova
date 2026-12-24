package config

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"denova/internal/revisionfile"

	agenttool "github.com/alfredxw/denova/agent/tool"
	toml "github.com/pelletier/go-toml/v2"
)

func check(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}
func setEnvs(t *testing.T, kv ...string) {
	t.Helper()
	for i := 0; i < len(kv); i += 2 {
		t.Setenv(kv[i], kv[i+1])
	}
}
func clearEnvs(t *testing.T, keys ...string) {
	t.Helper()
	for _, k := range keys {
		t.Setenv(k, "")
	}
}
func loadWithWorkspace(ws string) (*Config, LayeredSettings, error) {
	return LoadWithProject(startupNovaDir(), ws, "")
}

func TestLoadDefaultsEnvPrecedenceAndWorkspaceLayering(t *testing.T) {
	t.Run("unconfigured models stay empty after reload", func(t *testing.T) {
		t.Chdir(t.TempDir())
		clearEnvs(t, "OPENAI_API_KEY", "OPENAI_BASE_URL", "OPENAI_MODEL", "OPENAI_CONTEXT_WINDOW_TOKENS")
		dataDir := t.TempDir()
		for range 2 {
			cfg, layered, err := LoadWithProject(dataDir, "", "")
			check(t, err == nil && len(layered.Effective.ModelEndpoints) == 0 && len(layered.Effective.ModelProfiles) == 0, "unconfigured reload: err=%v profiles=%+v", err, layered.Effective.ModelProfiles)
			for _, kind := range []string{AgentKindIDE, AgentKindInteractiveStory} {
				m := ResolveAgentModel(cfg, kind)
				check(t, m.Model == "" && m.BaseURL == "" && m.APIKey == "" && m.Provider == "", "unconfigured %s resolved preset: %+v", kind, m)
			}
			check(t, WriteSettingsFile(layered.Paths.UserConfig, Settings{Language: "en-US"}) == nil, "write user config")
		}
	})

	t.Run("data dir env and path normalization", func(t *testing.T) {
		t.Chdir(t.TempDir())
		clearEnvs(t, "DENOVA_DIR", "NOVA_DIR", "DENOVA_WORKSPACE", "NOVA_WORKSPACE")
		cfg, want := Load(), normalizePath("./.denova")
		check(t, cfg.DenovaDir == want && cfg.NovaDir == want && cfg.Workspace == "" && cfg.ResumeLastWorkspace, "default Load = %+v", cfg)
		legacyDir, denovaDir := filepath.Join(t.TempDir(), "nova-data"), filepath.Join(t.TempDir(), "denova-data")
		t.Setenv("NOVA_DIR", legacyDir)
		cfg = Load()
		check(t, cfg.DenovaDir == legacyDir && cfg.NovaDir == legacyDir, "NOVA_DIR fallback = %s/%s", cfg.DenovaDir, cfg.NovaDir)
		t.Setenv("DENOVA_DIR", denovaDir)
		cfg = Load()
		check(t, cfg.DenovaDir == denovaDir && cfg.NovaDir == denovaDir, "DENOVA_DIR override = %s/%s", cfg.DenovaDir, cfg.NovaDir)
		abs, err := filepath.Abs("data/nova")
		check(t, err == nil && normalizePath("data/nova") == abs, "relative path = %s, want %s", normalizePath("data/nova"), abs)
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			check(t, normalizePath("~/.nova") == filepath.Join(home, ".nova"), "home path = %s", normalizePath("~/.nova"))
		}
	})

	t.Run("global config base layer, ports, and env overrides", func(t *testing.T) {
		root, ws := t.TempDir(), t.TempDir()
		t.Chdir(root)
		clearEnvs(t, "DENOVA_DIR", "NOVA_DIR", "OPENAI_API_KEY", "OPENAI_MODEL", "DENOVA_BACKEND_PORT", "NOVA_BACKEND_PORT", "DENOVA_FRONTEND_PORT", "NOVA_FRONTEND_PORT")
		_ = os.WriteFile(filepath.Join(root, "config.toml"), []byte("nova_dir = \"./global-nova\"\nopenai_model = \"global-model\"\nbackend_port = 18080\nfrontend_port = 15173\nagent_idle_timeout_seconds = 0\nagent_tool_result_limit_kb = 0\n"), 0o644)
		cfg, layered, err := loadWithWorkspace(ws)
		check(t, err == nil && cfg.NovaDir == normalizePath("./global-nova") && cfg.OpenAIModel == "global-model" &&
			cfg.BackendPort == 18080 && cfg.FrontendPort == 15173 && cfg.AgentIdleTimeoutSeconds == 0 &&
			cfg.AgentToolResultLimitKB == DefaultAgentToolResultLimitKB && len(layered.Global.ModelProfiles) == 1,
			"global base layer mismatch: err=%v cfg=%+v global=%+v", err, cfg, layered.Global)
		setEnvs(t, "DENOVA_BACKEND_PORT", "19090", "NOVA_BACKEND_PORT", "18080", "DENOVA_FRONTEND_PORT", "16173", "NOVA_FRONTEND_PORT", "15173", "NOVA_AGENT_IDLE_TIMEOUT_SECONDS", "0")
		cfg = Load()
		check(t, cfg.BackendPort == 19090 && cfg.FrontendPort == 16173 && cfg.AgentIdleTimeoutSeconds == 0, "env overrides mismatch: %+v", cfg)
	})

	t.Run("workspace layering, clamping, and model env override", func(t *testing.T) {
		novaDir, ws := t.TempDir(), t.TempDir()
		clearEnvs(t, "DENOVA_DIR", "OPENAI_API_KEY", "OPENAI_MODEL", "NOVA_AGENT_IDLE_TIMEOUT_SECONDS")
		t.Setenv("NOVA_DIR", novaDir)
		_ = WriteSettingsFile(filepath.Join(novaDir, "config.toml"), Settings{
			OpenAIModel: "user-model", Language: "zh-CN", WritingSkillDefault: "novel-lite", IDEImagePresetID: "realistic",
			AgentTraceDisplay: "live", LLMInputLogEnabled: new(true), AgentIdleTimeoutSeconds: new(0), AgentToolResultLimitKB: new(0),
			ProjectFileTreeEntryLimit: new(maxProjectFileTreeEntryLimit + 1), AgentToolParallelism: new(4), AgentSubAgentParallelism: new(2),
		})
		_ = WriteSettingsFile(filepath.Join(ws, ".nova", "config.toml"), Settings{
			OpenAIModel: "ws-model", Language: "en-US", ProjectFileTreeEntryLimit: new(10),
			AgentTools: AgentToolSettings{IDE: AgentToolOverride{AgentToolShell: false}}, AgentToolParallelism: new(100), AgentSubAgentParallelism: new(0),
		})
		cfg, layered, err := loadWithWorkspace(ws)
		check(t, err == nil && cfg.OpenAIModel == "user-model" && cfg.Language == "zh-CN" && cfg.WritingSkillDefault == "novel-lite" &&
			cfg.IDEImagePresetID == "realistic" && cfg.LLMInputLogEnabled && cfg.AgentIdleTimeoutSeconds == 0 &&
			cfg.AgentToolResultLimitKB == DefaultAgentToolResultLimitKB && cfg.ProjectFileTreeEntryLimit == maxProjectFileTreeEntryLimit &&
			cfg.AgentToolParallelism == MaxAgentToolParallelism && cfg.AgentSubAgentParallelism == DefaultAgentSubAgentParallelism &&
			layered.Effective.AgentTraceDisplay == "live" && layered.Workspace.AgentTraceDisplay == "" &&
			layered.Workspace.OpenAIModel == "" && layered.Workspace.ProjectFileTreeEntryLimit == nil && !cfg.AgentTools.IDE[AgentToolShell],
			"layering mismatch: err=%v cfg=%+v ws=%+v", err, cfg, layered.Workspace)
		setEnvs(t, "OPENAI_API_KEY", "env-key", "OPENAI_BASE_URL", "https://env.example/v1", "OPENAI_MODEL", "env-model")
		envCfg := &Config{
			ModelEndpoints: []ModelEndpointSettings{{ID: defaultEndpointID, Provider: "openai", APIKey: "file-key", BaseURL: "https://file.example/v1"}},
			ModelProfiles:  []ModelProfileSettings{{ID: defaultEndpointID, EndpointID: defaultEndpointID, Model: "file-model"}},
		}
		applyModelEnvironment(envCfg)
		r := ResolveAgentModel(envCfg, AgentKindIDE)
		check(t, r.APIKey == "env-key" && r.BaseURL == "https://env.example/v1" && r.Model == "env-model", "environment model = %#v", r)
	})
}

func TestStartupTemplateUpdatePortAndLANAddress(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "config.toml"))
	check(t, err == nil, "read template: %v", err)
	var cfg Config
	check(t, toml.NewDecoder(bytes.NewReader(data)).DisallowUnknownFields().Decode(&cfg) == nil, "startup template decode")
	clearEnvs(t, "DENOVA_DIR", "NOVA_DIR")
	for _, tc := range []struct {
		name string
		dirs []string
		want string
	}{{"fresh", nil, ".denova"}, {"legacy only", []string{".nova"}, ".nova"}, {"both", []string{".nova", ".denova"}, ".denova"}} {
		root := t.TempDir()
		t.Chdir(root)
		_ = os.WriteFile("config.toml", data, 0o600)
		for _, d := range tc.dirs {
			_ = os.Mkdir(d, 0o700)
		}
		check(t, startupNovaDir() == normalizePath(filepath.Join(root, tc.want)), "%s: startup data dir = %q", tc.name, startupNovaDir())
	}
	for _, tc := range []struct {
		name, fromVersion, updateID, global, user, portEnv string
		want                                               int
	}{
		{"ordinary", "", "", "", "", "", 7789}, {"v0.5.1 handoff", "v0.5.1", "u1", "", "", "", 8080},
		{"no handoff id", "0.5.1", "", "", "", "", 7789}, {"user wins", "0.5.1", "u1", "backend_port = 18080\n", "backend_port = 19090\n", "", 19090},
		{"env wins", "0.5.1", "u1", "", "backend_port = 19090\n", "20080", 20080},
	} {
		root := t.TempDir()
		t.Chdir(root)
		dataDir := filepath.Join(root, ".denova")
		_ = os.MkdirAll(dataDir, 0o755)
		setEnvs(t, "DENOVA_DIR", dataDir, "DENOVA_BACKEND_PORT", tc.portEnv, "NOVA_BACKEND_PORT", "", "DENOVA_UPDATE_FROM_VERSION", tc.fromVersion, "DENOVA_UPDATE_ID", tc.updateID)
		_ = os.WriteFile(filepath.Join(root, "config.toml"), []byte(tc.global), 0o600)
		_ = os.WriteFile(UserConfigPath(dataDir), []byte(tc.user), 0o600)
		loaded, _, err := loadWithWorkspace("")
		check(t, err == nil && loaded.BackendPort == tc.want, "%s: startup port = %d, err=%v, want %d", tc.name, loaded.BackendPort, err, tc.want)
	}
	for _, tc := range []struct {
		ips  []string
		want string
	}{
		{[]string{"198.18.0.1", "192.168.3.22"}, "192.168.3.22"}, {[]string{"8.8.4.4", "172.16.1.2"}, "172.16.1.2"},
		{[]string{"127.0.0.1", "0.0.0.0", "169.254.18.199", "::1", "fe80::1", "10.0.0.12"}, "10.0.0.12"},
		{[]string{"198.18.0.1", "8.8.4.4"}, "8.8.4.4"}, {[]string{"198.18.0.1", "198.19.0.1"}, LANHTTPHost},
	} {
		var addrs []net.Addr
		for _, ip := range tc.ips {
			addrs = append(addrs, &net.IPNet{IP: net.ParseIP(ip)})
		}
		check(t, selectLANAddress(addrs) == tc.want, "selectLANAddress(%v) = %q, want %q", tc.ips, selectLANAddress(addrs), tc.want)
	}
}

func TestSettingsMergeSanitizeScopeRemoteAccessAndCAS(t *testing.T) {
	out := Merge(
		Settings{OpenAIBaseURL: "https://parent", OpenAIModel: "p-model", MaxIteration: new(10), AutoSaveEnabled: new(true), Language: "auto", Theme: "dark", TerminalCommands: defaultTerminalCommands()},
		Settings{OpenAIModel: "c-model", AutoSaveEnabled: new(false), Language: "en-US", Theme: "light", RemoteAccessUsername: "reader", RemoteAccessPasswordHash: "$2a$10$hash", TerminalCommands: []TerminalCommandSettings{}},
	)
	check(t, out.OpenAIBaseURL == "https://parent" && out.OpenAIModel == "c-model" && *out.MaxIteration == 10 && !*out.AutoSaveEnabled && out.Language == "en-US" && out.Theme == "light" && out.RemoteAccessPasswordSet && out.TerminalCommands != nil && len(out.TerminalCommands) == 0, "unexpected Merge: %+v", out)

	p := filepath.Join(t.TempDir(), "config.toml")
	missing, err := ReadSettingsFile(p)
	check(t, err == nil && missing.OpenAIModel == "", "missing file read: %+v, %v", missing, err)
	check(t, WriteSettingsFile(p, Settings{
		ModelProfiles: []ModelProfileSettings{{ID: "default", EndpointID: "default", Model: "abc"}},
		NovaDir:       "/tmp/ignored", Language: "fr-FR", Theme: "neon", MotionIntensity: "chaotic",
		BackendPort: new(70000), FrontendPort: new(0), AgentIdleTimeoutSeconds: new(-1), AgentToolResultLimitKB: new(0),
		TerminalCommands: []TerminalCommandSettings{}, InteractiveStageTextMaxWidth: new(1120),
	}) == nil, "write sanitized")
	raw, _ := os.ReadFile(p)
	reloaded, err := ReadSettingsFile(p)
	check(t, !strings.Contains(string(raw), "nova_dir") && err == nil && reloaded.Language == "" && reloaded.Theme == "" && reloaded.MotionIntensity == "" &&
		reloaded.BackendPort == nil && reloaded.FrontendPort == nil && reloaded.AgentIdleTimeoutSeconds == nil &&
		*reloaded.AgentToolResultLimitKB == DefaultAgentToolResultLimitKB && reloaded.TerminalCommands != nil && len(reloaded.TerminalCommands) == 0 &&
		*Merge(DefaultSettings(), reloaded).InteractiveStageTextMaxWidth == 1120, "sanitized roundtrip mismatch: err=%v %+v", err, reloaded)
	_, err = PrepareUserSettingsForWrite(Settings{}, Settings{TerminalCommands: []TerminalCommandSettings{{ID: "dup", Name: "A", Command: "a"}, {ID: "dup", Name: "B", Command: "b"}}})
	check(t, errors.Is(err, ErrInvalidTerminalCommand), "duplicate terminal command error = %v", err)

	home, ws, defaultGuidance, clearGuidance := t.TempDir(), t.TempDir(), "Keep rejected evidence.", ""
	_ = WriteSettingsFile(UserConfigPath(home), Settings{
		OpenAIModel: "user-model", BackendPort: new(18080), AllowLANAccess: new(true),
		RemoteAccessUsername: "user", RemoteAccessPasswordHash: "$2a$10$user",
		AgentApprovalMode: AgentApprovalAsk, ShellEnvironmentMode: ShellEnvironmentAuto,
		ShellEnvironmentShell: "/bin/zsh", AgentBashPath: "/bin/bash", InteractiveStageCharacterLayout: "left",
		AgentModels: AgentModelSettings{InteractiveStory: AgentModelOverride{ProfileID: "user-model"}},
		AgentContexts: AgentContextSettings{
			Default: AgentContextOverride{CompactionThreshold: new(0.20), CheckpointGuidance: &defaultGuidance},
			IDE:     AgentContextOverride{ToolResultContextEnabled: new(false), CheckpointGuidance: &clearGuidance},
		},
	})
	_ = os.MkdirAll(filepath.Join(ws, ".nova"), 0o755)
	_ = os.WriteFile(filepath.Join(ws, ".nova", "config.toml"), []byte("nova_dir = \"/tmp/ws\"\nopenai_model = \"ws-model\"\nbackend_port = 19090\nallow_lan_access = false\nagent_approval_mode = \"full_access\"\nshell_environment_shell = \"/tmp/evil\"\nagent_bash_path = \"/tmp/evil-bash\"\ninteractive_stage_character_layout = \"right\"\n[agent_models.interactive_story]\nprofile_id = \"ws-model\"\n[agent_tools.ide]\nshell = false\n"), 0o644)
	layered, err := LoadLayeredWithGlobalAt(home, ws, "", Settings{})
	check(t, err == nil && layered.Workspace.BackendPort == nil && layered.Workspace.AgentApprovalMode == "" &&
		layered.Workspace.ShellEnvironmentShell == "" && layered.Workspace.InteractiveStageCharacterLayout == "" &&
		layered.Workspace.AgentModels.InteractiveStory.ProfileID == "" && *layered.Effective.BackendPort == 18080 &&
		layered.Effective.AgentApprovalMode == AgentApprovalAsk && layered.Effective.ShellEnvironmentShell == "/bin/zsh" &&
		layered.Effective.NovaDir == normalizePath(home) && layered.Inherited.User.AgentModels.InteractiveStory.ProfileID != "user-model" &&
		layered.Inherited.Workspace.AgentModels.InteractiveStory.ProfileID == "user-model", "layered scope mismatch: err=%v eff=%+v ws=%+v", err, layered.Effective, layered.Workspace)
	ideManifest := layered.ResolvedAgentToolManifests[AgentKindIDE]
	shellEntry := ideManifest[slices.IndexFunc(ideManifest, func(e ResolvedAgentToolCapability) bool { return e.Capability == AgentToolShell })]
	delegEntry := ideManifest[slices.IndexFunc(ideManifest, func(e ResolvedAgentToolCapability) bool { return e.Capability == AgentToolDelegation })]
	ideCtx := layered.ResolvedAgentContexts[AgentKindIDE]
	check(t, !shellEntry.Allowed && shellEntry.Availability == AgentToolAvailabilityUnavailable && shellEntry.UnavailableReasonKey == agentToolUnavailableDisabledByPolicy &&
		delegEntry.ToolDescriptors["await"].Execution == agenttool.ToolExecutionInteractiveWait &&
		len(layered.ResolvedAgentToolManifests[AgentKindVersionSummary]) == 0 && len(layered.ResolvedAgentToolManifests[AgentKindToolAgent]) == 0 &&
		ideCtx.CompactionThreshold == 0.50 && !ideCtx.ToolResultContextEnabled && ideCtx.CheckpointGuidance == "" && layered.ResolvedAgentContexts[AgentKindGeneral].CheckpointGuidance == defaultGuidance,
		"manifests/contexts mismatch: shell=%#v ctx=%#v", shellEntry, layered.ResolvedAgentContexts)
	prepWS := PrepareWorkspaceAgentSettingsForWrite(
		Settings{OpenAIModel: "legacy-ws", AgentTools: AgentToolSettings{IDE: AgentToolOverride{AgentToolShell: true}}},
		Settings{OpenAIModel: "ignored", AgentApprovalMode: AgentApprovalFullAccess, AgentTools: AgentToolSettings{IDE: AgentToolOverride{AgentToolShell: false}}},
	)
	check(t, prepWS.OpenAIModel == "legacy-ws" && prepWS.AgentApprovalMode == "" && !prepWS.AgentTools.IDE[AgentToolShell], "workspace prepare = %+v", prepWS)

	_, err = PrepareUserSettingsForWrite(Settings{}, Settings{AllowLANAccess: new(true)})
	check(t, err != nil, "enabled LAN without credentials accepted")
	prep, err := PrepareUserSettingsForWrite(Settings{}, Settings{AllowLANAccess: new(true), RemoteAccessUsername: " reader ", RemoteAccessPassword: "secret"})
	encoded, _ := json.Marshal(prep)
	kept, keptErr := PrepareUserSettingsForWrite(prep, Settings{AllowLANAccess: new(true), RemoteAccessUsername: "reader"})
	check(t, err == nil && prep.RemoteAccessUsername == "reader" && prep.RemoteAccessPassword == "" && prep.RemoteAccessPasswordSet && CheckRemoteAccessPassword(prep.RemoteAccessPasswordHash, "secret") &&
		!strings.Contains(string(encoded), "remote_access_password_hash") && keptErr == nil && kept.RemoteAccessPasswordHash == prep.RemoteAccessPasswordHash && NormalizeAgentApprovalMode("unknown") == AgentApprovalAsk,
		"remote access/approval mismatch: prep=%+v err=%v keptErr=%v", prep, err, keptErr)
	rule := AgentApprovalRule{
		ID: "r1", Scope: AgentApprovalRuleWorkspace, ProjectID: "p1", ToolName: "bash", Matcher: AgentApprovalMatcherShell,
		MatcherVersion: AgentApprovalRuleMatcherVersion, MatchKey: `["go","test"]`, DisplayPattern: "go test",
		ApprovedArgsHash: strings.Repeat("a", 64), ApprovedInput: "go test ./...", CreatedAt: time.Now(),
	}
	bad := rule
	bad.ProjectID = ""
	check(t, ValidateAgentApprovalRules([]AgentApprovalRule{rule}) == nil && ValidateAgentApprovalRules([]AgentApprovalRule{bad}) != nil, "approval rule validation mismatch")

	casPath := filepath.Join(t.TempDir(), "cas.toml")
	_ = WriteSettingsFile(casPath, Settings{ModelProfiles: []ModelProfileSettings{{ID: "default", EndpointID: "default", Model: "base"}}, Theme: "dark"})
	snap, _ := revisionfile.Read(context.Background(), casPath)
	errs, start := make([]error, 2), make(chan struct{})
	var wg sync.WaitGroup
	for i, model := range []string{"first", "second"} {
		wg.Go(func() {
			<-start
			_, errs[i] = MutateSettingsFile(casPath, snap.Revision, func(cur Settings) (Settings, error) { cur.ModelProfiles[0].Model = model; return cur, nil })
		})
	}
	close(start)
	wg.Wait()
	check(t, (errs[0] == nil) != (errs[1] == nil) && (errors.Is(errs[0], ErrSettingsRevisionConflict) || errors.Is(errs[1], ErrSettingsRevisionConflict)), "CAS results: %v", errs)
	entered, release := make(chan struct{}), make(chan struct{})
	wg.Go(func() {
		_, errs[0] = MutateSettingsFile(casPath, "", func(cur Settings) (Settings, error) {
			close(entered)
			<-release
			cur.ModelProfiles[0].Model = "serialized"
			return cur, nil
		})
	})
	<-entered
	wg.Go(func() {
		_, errs[1] = MutateSettingsFile(casPath, "", func(cur Settings) (Settings, error) { cur.Theme = "light"; return cur, nil })
	})
	close(release)
	wg.Wait()
	final, _ := ReadSettingsFile(casPath)
	check(t, errs[0] == nil && errs[1] == nil && final.ModelProfiles[0].Model == "serialized" && final.Theme == "light", "serialized mutation: errs=%v final=%+v", errs, final)
}

func TestMergePatchAndDomainRoundTrips(t *testing.T) {
	base := Settings{
		OpenAIModel: "keep", Theme: "dark", ModelProfiles: []ModelProfileSettings{{ID: "a", Model: "a"}, {ID: "b", Model: "b"}},
		AgentModels: AgentModelSettings{IDE: AgentModelOverride{ProfileID: "writer", ThinkingLevel: "medium"}},
	}
	next, err := ApplySettingsMergePatch(base, json.RawMessage(`{"theme":null,"model_profiles":[{"id":"only","model":"c"}],"agent_models":{"ide":{"thinking_level":"high"}}}`))
	check(t, err == nil && next.OpenAIModel == "keep" && next.Theme == "" && len(next.ModelProfiles) == 1 && next.AgentModels.IDE.ProfileID == "writer" && next.AgentModels.IDE.ThinkingLevel == "high", "merge patch = %+v, %v", next, err)
	for _, bad := range []string{
		`{"agent_models":{"ide":{"thinking_lvel":"high"}}}`, `{"retired_setting":null}`,
		fmt.Sprintf(`{"agent_context":{"ide":{"checkpoint_guidance":%q}}}`, strings.Repeat("界", MaxCheckpointGuidanceRunes+1)),
		`{"web_access":{"search_provider":"unknown"}}`, `{"web_access":{"tavily":{"mode":"web"}}}`,
	} {
		_, err := ApplySettingsMergePatch(Settings{}, json.RawMessage(bad))
		check(t, errors.Is(err, ErrInvalidSettingsPatch), "invalid patch accepted: %s (%v)", bad, err)
	}
	for _, wsBad := range []string{`{"theme":"light"}`, `{"web_access":{"search_provider":"deepseek"}}`, `{"speech":{"api_key":"k"}}`, `{"decision":{"enabled":true}}`, `{"agent_quick_prompts":{"writing":[]}}`} {
		check(t, errors.Is(ValidateWorkspaceSettingsPatch(json.RawMessage(wsBad)), ErrInvalidSettingsPatch), "workspace accepted user-only patch: %s", wsBad)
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
	raw, mErr := toml.Marshal(patched)
	var restored Settings
	check(t, err == nil && mErr == nil && toml.Unmarshal(raw, &restored) == nil && reflect.DeepEqual(restored.GameCreationDefaults, patched.GameCreationDefaults) &&
		restored.Speech != nil && *restored.Speech == *patched.Speech && restored.Decision.Configured() && *restored.AgentQuickPromptsInCommands, "domain TOML roundtrip: err=%v mErr=%v %+v", err, mErr, restored)
	webCfg := ResolveWebAccessSettings(Merge(DefaultSettings(), restored).WebAccess)
	check(t, webCfg.SearchProvider == "deepseek" && webCfg.DeepSeek.APIKey == "ds" && webCfg.Perplexity.Mode == "fast" && reflect.DeepEqual(ResolveWebAccessConfig(webCfg), webCfg), "web access = %+v", webCfg)
	_, err = PrepareUserSettingsForWrite(Settings{}, restored)
	check(t, err != nil, "user settings accepted project-owned game_creation_defaults")
	restored.GameCreationDefaults = nil
	prep, err := PrepareUserSettingsForWrite(Settings{}, restored)
	path := filepath.Join(t.TempDir(), "domain.toml")
	_ = WriteSettingsFile(path, Settings{AgentQuickPrompts: AgentQuickPromptRegistry{"writing": {}}})
	got, _ := ReadSettingsFile(path)
	check(t, err == nil && prep.AgentQuickPrompts["writing"][0].Behavior == "fill" && got.AgentQuickPrompts["writing"] != nil && len(got.AgentQuickPrompts["writing"]) == 0, "quick prompts: prep=%+v err=%v got=%#v", prep.AgentQuickPrompts, err, got.AgentQuickPrompts)
	for _, mutate := range []func(*DecisionSettings){
		func(d *DecisionSettings) { d.Enabled = false }, func(d *DecisionSettings) { d.DefaultProfileID = "missing" },
		func(d *DecisionSettings) { d.Profiles[0].Enabled = new(false) }, func(d *DecisionSettings) { d.Endpoints[0].Enabled = new(false) },
		func(d *DecisionSettings) { d.Endpoints[0].Endpoint = "file:///tmp/x" }, func(d *DecisionSettings) { d.Endpoints[0].Endpoint = "https://u:p@example.com/d" },
	} {
		d := &DecisionSettings{
			Enabled: true, DefaultProfileID: "p1",
			Endpoints: []DecisionEndpointSettings{{ID: "e1", Endpoint: "https://a.example/d", APIKey: "k"}},
			Profiles:  []DecisionProfileSettings{{ID: "p1", EndpointID: "e1", Model: "m"}},
		}
		mutate(d)
		check(t, !d.Configured(), "unavailable decision config unexpectedly resolved")
	}
}

func TestSelectLANAddressCandidatesPrefersRouteAndSkipsVirtualInterfaces(t *testing.T) {
	candidates := []lanAddressCandidate{
		{name: "docker0", ip: net.ParseIP("172.17.0.1")},
		{name: "vEthernet (WSL)", ip: net.ParseIP("172.24.16.1")},
		{name: "utun4", ip: net.ParseIP("10.8.0.2"), pointToPoint: true},
		{name: "bridge100", ip: net.ParseIP("10.211.55.2")},
		{name: "en0", ip: net.ParseIP("192.168.1.50")},
		{name: "en1", ip: net.ParseIP("10.0.1.20")},
	}
	// Skips Docker/WSL/VPN/bridge virtual adapters and picks physical LAN.
	check(t, selectLANAddressCandidates(nil, candidates) == "192.168.1.50", "got %s", selectLANAddressCandidates(nil, candidates))
	// Respects default-route physical interface over subnet tie-break.
	check(t, selectLANAddressCandidates(net.ParseIP("10.0.1.20"), candidates) == "10.0.1.20", "got %s", selectLANAddressCandidates(net.ParseIP("10.0.1.20"), candidates))
	// Ignores Clash/Surge TUN fake-IP (198.18.x.x) or P2P VPN default routes in favor of physical LAN.
	check(t, selectLANAddressCandidates(net.ParseIP("198.18.0.1"), candidates) == "192.168.1.50", "fake-ip override got %s", selectLANAddressCandidates(net.ParseIP("198.18.0.1"), candidates))
	check(t, selectLANAddressCandidates(net.ParseIP("10.8.0.2"), candidates) == "192.168.1.50", "vpn override got %s", selectLANAddressCandidates(net.ParseIP("10.8.0.2"), candidates))
	// Falls back cleanly when only virtual interfaces exist.
	onlyVirtual := []lanAddressCandidate{{name: "tailscale0", ip: net.ParseIP("100.64.0.5"), pointToPoint: true}}
	check(t, selectLANAddressCandidates(nil, onlyVirtual) == "100.64.0.5", "virtual fallback got %s", selectLANAddressCandidates(nil, onlyVirtual))
}
