package config

import (
	"bytes"
	"net"
	"os"
	"path/filepath"
	"testing"

	toml "github.com/pelletier/go-toml/v2"
)

func TestUnconfiguredModelSettingsStayEmptyAfterReload(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, key := range []string{"OPENAI_API_KEY", "OPENAI_BASE_URL", "OPENAI_MODEL", "OPENAI_CONTEXT_WINDOW_TOKENS"} {
		t.Setenv(key, "")
	}
	dataDir := t.TempDir()
	for range 2 {
		cfg, layered, err := LoadWithProject(dataDir, "", "")
		if err != nil {
			t.Fatal(err)
		}
		if len(layered.Effective.ModelEndpoints) != 0 || len(layered.Effective.ModelProfiles) != 0 {
			t.Fatalf("unconfigured settings created models: %+v", layered.Effective.ModelProfiles)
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
}

func TestLoadDataDirWorkspaceAndEnvPrecedence(t *testing.T) {
	t.Run("defaults and env", func(t *testing.T) {
		root := t.TempDir()
		t.Chdir(root)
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
	})

	t.Run("normalizePath expands relative and home", func(t *testing.T) {
		abs, err := filepath.Abs("data/nova")
		if err != nil || normalizePath("data/nova") != abs {
			t.Fatalf("relative path = %s, want %s", normalizePath("data/nova"), abs)
		}
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if got, want := normalizePath("~/.nova"), filepath.Join(home, ".nova"); got != want {
				t.Fatalf("home path = %s, want %s", got, want)
			}
		}
	})

	t.Run("global config base layer, ports, and env overrides", func(t *testing.T) {
		root := t.TempDir()
		t.Chdir(root)
		ws := t.TempDir()
		for _, k := range []string{"DENOVA_DIR", "NOVA_DIR", "OPENAI_API_KEY", "OPENAI_MODEL", "DENOVA_BACKEND_PORT", "NOVA_BACKEND_PORT", "DENOVA_FRONTEND_PORT", "NOVA_FRONTEND_PORT"} {
			t.Setenv(k, "")
		}
		globalTOML := "nova_dir = \"./global-nova\"\nopenai_model = \"global-model\"\nbackend_port = 18080\nfrontend_port = 15173\nagent_idle_timeout_seconds = 0\nagent_tool_result_limit_kb = 0\n"
		if err := os.WriteFile(filepath.Join(root, "config.toml"), []byte(globalTOML), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, layered, err := LoadWithWorkspace(ws)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.NovaDir != normalizePath("./global-nova") || cfg.OpenAIModel != "global-model" ||
			cfg.BackendPort != 18080 || cfg.FrontendPort != 15173 ||
			cfg.AgentIdleTimeoutSeconds != 0 || cfg.AgentToolResultLimitKB != DefaultAgentToolResultLimitKB ||
			len(layered.Global.ModelProfiles) != 1 {
			t.Fatalf("global base layer mismatch: cfg=%+v global=%+v", cfg, layered.Global)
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
}

func TestLoadWithWorkspaceLayeringAndParallelismClamping(t *testing.T) {
	novaDir, ws := t.TempDir(), t.TempDir()
	for _, k := range []string{"DENOVA_DIR", "OPENAI_API_KEY", "OPENAI_MODEL", "NOVA_AGENT_IDLE_TIMEOUT_SECONDS"} {
		t.Setenv(k, "")
	}
	t.Setenv("NOVA_DIR", novaDir)
	if err := WriteSettingsFile(filepath.Join(novaDir, "config.toml"), Settings{
		OpenAIModel: "user-model", Language: "zh-CN", WritingSkillDefault: "novel-lite",
		IDEImagePresetID: "realistic", AgentTraceDisplay: "live", LLMInputLogEnabled: boolPtr(true),
		AgentIdleTimeoutSeconds: intPtr(0), AgentToolResultLimitKB: intPtr(0),
		ProjectFileTreeEntryLimit: intPtr(MaxProjectFileTreeEntryLimit + 1),
		AgentToolParallelism:      intPtr(4), AgentSubAgentParallelism: intPtr(2),
	}); err != nil {
		t.Fatal(err)
	}
	if err := WriteSettingsFile(filepath.Join(ws, ".nova", "config.toml"), Settings{
		OpenAIModel: "ws-model", Language: "en-US", ProjectFileTreeEntryLimit: intPtr(10),
		AgentTools:               AgentToolSettings{IDE: AgentToolOverride{AgentToolShell: false}},
		AgentToolParallelism:     intPtr(100),
		AgentSubAgentParallelism: intPtr(0),
	}); err != nil {
		t.Fatal(err)
	}
	cfg, layered, err := LoadWithWorkspace(ws)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.OpenAIModel != "user-model" || cfg.Language != "zh-CN" || cfg.WritingSkillDefault != "novel-lite" ||
		cfg.IDEImagePresetID != "realistic" || !cfg.LLMInputLogEnabled ||
		cfg.AgentIdleTimeoutSeconds != 0 || cfg.AgentToolResultLimitKB != DefaultAgentToolResultLimitKB ||
		cfg.ProjectFileTreeEntryLimit != MaxProjectFileTreeEntryLimit ||
		cfg.AgentToolParallelism != MaxAgentToolParallelism || cfg.AgentSubAgentParallelism != DefaultAgentSubAgentParallelism {
		t.Fatalf("unexpected resolved cfg: %+v", cfg)
	}
	if layered.Effective.AgentTraceDisplay != "live" || layered.Workspace.AgentTraceDisplay != "" ||
		layered.Workspace.OpenAIModel != "" || layered.Workspace.ProjectFileTreeEntryLimit != nil {
		t.Fatalf("workspace leaked user-scoped fields: %+v", layered.Workspace)
	}
	if enabled, ok := cfg.AgentTools.IDE[AgentToolShell]; !ok || enabled {
		t.Fatalf("workspace tool override lost: %#v", cfg.AgentTools.IDE)
	}
}

func TestApplyModelEnvironmentOverridesSharedDefaultEndpoint(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "env-key")
	t.Setenv("OPENAI_BASE_URL", "https://env.example/v1")
	t.Setenv("OPENAI_MODEL", "env-model")
	cfg := &Config{
		ModelEndpoints: []ModelEndpointSettings{{ID: DefaultModelEndpointID, Provider: "openai", APIKey: "file-key", BaseURL: "https://file.example/v1"}},
		ModelProfiles:  []ModelProfileSettings{{ID: DefaultModelEndpointID, EndpointID: DefaultModelEndpointID, Model: "file-model"}},
	}
	ApplyModelEnvironment(cfg)
	if r := ResolveAgentModel(cfg, AgentKindIDE); r.APIKey != "env-key" || r.BaseURL != "https://env.example/v1" || r.Model != "env-model" {
		t.Fatalf("environment model = %#v", r)
	}
}

func TestStartupTemplateAndUpdatePortPrecedence(t *testing.T) {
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
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			t.Chdir(root)
			_ = os.WriteFile("config.toml", data, 0o600)
			for _, d := range tc.dirs {
				_ = os.Mkdir(d, 0o700)
			}
			if got, want := startupNovaDir(), normalizePath(filepath.Join(root, tc.want)); got != want {
				t.Fatalf("startup data dir = %q, want %q", got, want)
			}
		})
	}

	for _, tc := range []struct {
		name, fromVersion, updateID, global, user, portEnv string
		want                                               int
	}{
		{"ordinary", "", "", "", "", "", 7789},
		{"v0.5.1 handoff", "v0.5.1", "u1", "", "", "", 8080},
		{"no handoff id", "0.5.1", "", "", "", "", 7789},
		{"user wins over handoff", "0.5.1", "u1", "backend_port = 18080\n", "backend_port = 19090\n", "", 19090},
		{"env wins over user", "0.5.1", "u1", "", "backend_port = 19090\n", "20080", 20080},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
				t.Fatalf("startup port = %d, err=%v, want %d", loaded.BackendPort, err, tc.want)
			}
		})
	}
}

func TestSelectLANAddress(t *testing.T) {
	for _, tc := range []struct {
		name string
		ips  []string
		want string
	}{
		{"skip proxy range", []string{"198.18.0.1", "192.168.3.22"}, "192.168.3.22"},
		{"private before public", []string{"8.8.4.4", "172.16.1.2"}, "172.16.1.2"},
		{"skip unusable", []string{"127.0.0.1", "0.0.0.0", "169.254.18.199", "::1", "fe80::1", "10.0.0.12"}, "10.0.0.12"},
		{"public fallback", []string{"198.18.0.1", "8.8.4.4"}, "8.8.4.4"},
		{"none usable", []string{"198.18.0.1", "198.19.0.1"}, LANHTTPHost},
	} {
		var addrs []net.Addr
		for _, ip := range tc.ips {
			addrs = append(addrs, &net.IPNet{IP: net.ParseIP(ip)})
		}
		if got := selectLANAddress(addrs); got != tc.want {
			t.Fatalf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}
