package config

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"

	toml "github.com/pelletier/go-toml/v2"

	workspacelayout "denova/internal/workspace"
)

// Config holds the resolved runtime configuration for Denova.
type Config struct {
	Decision                    *DecisionSettings            `toml:"decision,omitempty"`
	OpenAIAPIKey                string                       `toml:"openai_api_key"`
	OpenAIBaseURL               string                       `toml:"openai_base_url"`
	OpenAIModel                 string                       `toml:"openai_model"`
	OpenAIContextWindowTokens   int                          `toml:"openai_context_window_tokens"`
	ModelEndpoints              []ModelEndpointSettings      `toml:"model_endpoints"`
	ModelProfiles               []ModelProfileSettings       `toml:"model_profiles"`
	LegacyImageAPIKey           *string                      `toml:"image_api_key"`
	LegacyImageAPIBaseURL       *string                      `toml:"image_api_base_url"`
	LegacyImageAPIModel         *string                      `toml:"image_api_model"`
	DefaultImageAPIProfileID    string                       `toml:"default_image_api_profile_id"`
	ImageAPIEndpoints           []ImageAPIEndpointSettings   `toml:"image_api_endpoints"`
	ImageAPIProfiles            []ImageAPIProfileSettings    `toml:"image_api_profiles"`
	AgentModels                 AgentModelSettings           `toml:"agent_models"`
	AgentRuntimes               AgentRuntimeSettings         `toml:"agent_runtimes"`
	AgentTools                  AgentToolSettings            `toml:"agent_tools"`
	AgentPrompts                AgentPromptSettings          `toml:"agent_prompts"`
	AgentSkills                 AgentSkillSettings           `toml:"agent_skills"`
	AgentContexts               AgentContextSettings         `toml:"agent_context"`
	GeneralSubAgents            AgentGeneralSubAgentSettings `toml:"general_sub_agents"`
	SubAgents                   []SubAgentConfig             `toml:"sub_agents"`
	CustomAgents                []CustomAgentConfig          `toml:"custom_agents"`
	DefaultImageAgentID         string                       `toml:"default_image_agent_id"`
	WebAccess                   WebAccessConfig              `toml:"web_access"`
	Market                      MarketSettings               `toml:"market"`
	Labs                        ResolvedLabs                 `toml:"labs"`
	SkillsDir                   string                       `toml:"skills_dir"`
	BackendPort                 int                          `toml:"backend_port"`
	FrontendPort                int                          `toml:"frontend_port"`
	AllowLANAccess              bool                         `toml:"allow_lan_access"`
	RemoteAccessUsername        string                       `toml:"remote_access_username"`
	RemoteAccessPasswordHash    string                       `toml:"remote_access_password_hash"`
	Language                    string                       `toml:"language"`
	DenovaDir                   string                       `toml:"denova_dir"`
	NovaDir                     string                       `toml:"nova_dir"`
	Workspace                   string                       `toml:"workspace"`
	ProjectID                   string                       `toml:"-"`
	ProjectStoreDir             string                       `toml:"-"`
	ActiveCustomAgentID         string                       `toml:"-"`
	AgentPluginScope            AgentPluginScope             `toml:"-" json:"-"`
	ActiveAgentRuntime          *RuntimeSelection            `toml:"-" json:"-"`
	ActiveCustomAgentName       string                       `toml:"-"`
	ActiveCustomAgentRevision   string                       `toml:"-"`
	RuntimeWebPort              int                          `toml:"-"`
	DevMode                     bool                         `toml:"-"`
	LLMInputLogEnabled          bool                         `toml:"llm_input_log_enabled"`
	TraceCaptureLevel           string                       `toml:"trace_capture_level"`
	TraceExporter               string                       `toml:"trace_exporter"`
	TraceRetentionRuns          int                          `toml:"trace_retention_runs"`
	IDEStoryTellerID            string                       `toml:"-"`
	IDEImagePresetID            string                       `toml:"-"`
	ImagePresetToolPrompt       string                       `toml:"-"`
	WritingSkillDefault         string                       `toml:"writing_skill_default"`
	MaxIteration                int                          `toml:"max_iteration"`
	ModelMaxRetries             int                          `toml:"model_max_retries"`
	AgentIdleTimeoutSeconds     int                          `toml:"agent_idle_timeout_seconds"`
	AgentToolResultLimitKB      int                          `toml:"agent_tool_result_limit_kb"`
	AgentToolParallelism        int                          `toml:"agent_tool_parallelism"`
	AgentSubAgentParallelism    int                          `toml:"agent_subagent_parallelism"`
	AgentScriptTimeoutSeconds   int                          `toml:"agent_script_timeout_seconds"`
	AgentApprovalMode           AgentApprovalMode            `toml:"agent_approval_mode"`
	AgentApprovalRules          []AgentApprovalRule          `toml:"agent_approval_rules"`
	ShellEnvironmentMode        ShellEnvironmentMode         `toml:"shell_environment_mode"`
	ShellEnvironmentShell       string                       `toml:"shell_environment_shell"`
	AgentBashPath               string                       `toml:"agent_bash_path"`
	TerminalEnabled             bool                         `toml:"terminal_enabled"`
	TerminalShell               string                       `toml:"terminal_shell"`
	TerminalCommands            []TerminalCommandSettings    `toml:"terminal_commands"`
	TerminalMaxSessions         int                          `toml:"terminal_max_sessions"`
	TerminalScrollbackKB        int                          `toml:"terminal_scrollback_kb"`
	ProjectFileTreeEntryLimit   int                          `toml:"project_file_tree_entry_limit"`
	ChapterFilenameFormat       string                       `toml:"-"`
	VolumeDirFormat             string                       `toml:"-"`
	VersionTimedEnabled         bool                         `toml:"-"`
	VersionTimedIntervalMinutes int                          `toml:"-"`
	InteractiveReplyTargetChars int                          `toml:"-"`
	ResumeLastWorkspace         bool                         `toml:"-"`
	UpdateCheckEnabled          bool                         `toml:"-"`
	StatisticsEnabled           bool                         `toml:"-"`
}

type intSanitizeKind uint8

const (
	sanNone intSanitizeKind = iota
	sanPosDefault
	sanPosNil
	sanNonNegNil
	sanToolLimit
	sanPort
)

var configIntSpecs = []struct {
	name                            string
	def, min, max                   int
	san                             intSanitizeKind
	inLayer, resetZero, hasSentinel bool
}{
	{"OpenAIContextWindowTokens", DefaultContextWindowTokens, 1, MaxContextWindowTokens, sanPosNil, false, false, false},
	{"BackendPort", 7789, 1, 0, sanPort, false, false, false},
	{"FrontendPort", 7788, 1, 0, sanPort, false, false, false},
	{"MaxIteration", 0, 1, 0, sanNone, true, true, false},
	{"ModelMaxRetries", 5, 1, 0, sanNone, true, false, false},
	{"AgentIdleTimeoutSeconds", DefaultAgentIdleTimeoutSeconds, 0, 0, sanNonNegNil, true, false, true},
	{"AgentToolResultLimitKB", DefaultAgentToolResultLimitKB, 1, 0, sanToolLimit, true, false, true},
	{"AgentToolParallelism", DefaultAgentToolParallelism, 1, MaxAgentToolParallelism, sanPosDefault, true, false, true},
	{"AgentSubAgentParallelism", DefaultAgentSubAgentParallelism, 1, MaxAgentSubAgentParallelism, sanPosDefault, true, false, true},
	{"AgentScriptTimeoutSeconds", DefaultAgentScriptTimeoutSecs, 0, 0, sanNonNegNil, false, false, true},
	{"TerminalMaxSessions", DefaultTerminalMaxSessions, 1, MaxTerminalSessions, sanPosDefault, false, false, false},
	{"TerminalScrollbackKB", DefaultTerminalScrollbackKB, 1, MaxTerminalScrollbackKB, sanPosDefault, false, false, false},
	{"ProjectFileTreeEntryLimit", DefaultProjectFileTreeEntryLimit, 1, MaxProjectFileTreeEntryLimit, sanPosDefault, false, false, false},
	{"TraceRetentionRuns", DefaultTraceRetentionRuns, 1, 0, sanNone, true, false, false},
	{"VersionTimedIntervalMinutes", 10, 1, 0, sanNone, true, false, false},
}

var configBoolSpecs = []struct {
	name         string
	def, inLayer bool
}{
	{"AllowLANAccess", false, true},
	{"TerminalEnabled", true, false},
	{"LLMInputLogEnabled", false, true},
	{"VersionTimedEnabled", true, true},
	{"UpdateCheckEnabled", true, false},
	{"StatisticsEnabled", true, false},
}

func Load() *Config {
	cfg, _, err := LoadWithWorkspace("")
	if err != nil || cfg == nil {
		slog.ErrorContext(context.Background(), fmt.Sprintf("[config] LoadWithWorkspace failed, falling back to defaults: %v", err))
		d := DefaultSettings()
		return configFromLayered(normalizePath(d.DenovaDir), "", LayeredSettings{Effective: d})
	}
	return cfg
}

func LoadWithWorkspace(workspace string) (*Config, LayeredSettings, error) {
	return LoadWithProject(startupNovaDir(), workspace, "")
}

func LoadWithProject(novaDir, workspace, projectConfigPath string) (*Config, LayeredSettings, error) {
	layered, err := LoadLayeredWithStartupConfigAt(novaDir, workspace, projectConfigPath)
	if err != nil {
		return nil, LayeredSettings{}, err
	}
	return configFromLayered(layered.Paths.DenovaDir, workspace, layered), layered, nil
}

func configFromLayered(novaDir, workspace string, layered LayeredSettings) *Config {
	cfg := &Config{DenovaDir: novaDir, NovaDir: novaDir, Workspace: workspace, InteractiveReplyTargetChars: 2000, ResumeLastWorkspace: true}
	applyEffectiveToConfig(cfg, layered.Effective, true)
	overrideFromEnv(cfg)
	syncLegacyModelProjection(cfg)
	if cfg.Workspace != "" {
		if abs, err := filepath.Abs(cfg.Workspace); err == nil {
			cfg.Workspace = abs
		}
	}
	if cfg.SkillsDir != "" {
		cfg.SkillsDir = normalizePath(cfg.SkillsDir)
	}
	cfg.SetDataDir(normalizePath(firstNonEmpty(cfg.DenovaDir, cfg.NovaDir, defaultNovaDir())))
	return cfg
}

// ApplyLayered refreshes a runtime Config from a layered snapshot while
// preserving process-local bindings and environment-variable precedence.
func ApplyLayered(cfg *Config, layered LayeredSettings) {
	if cfg == nil {
		return
	}
	ApplyLayer(cfg, layered.User)
	ApplyLayer(cfg, layered.Workspace)
	applyEffectiveToConfig(cfg, layered.Effective, false)
	if cfg.DataDir() == "" && layered.Paths.DenovaDir != "" {
		cfg.SetDataDir(layered.Paths.DenovaDir)
	}
	ApplyModelEnvironment(cfg)
	ApplyImageAPIEnvironment(cfg)
}

var (
	effectiveSkipInitial = map[string]bool{"DenovaDir": true, "NovaDir": true, "LegacyImageAPIKey": true, "LegacyImageAPIBaseURL": true, "LegacyImageAPIModel": true}
	effectiveSkipRefresh = map[string]bool{"DenovaDir": true, "NovaDir": true, "OpenAIAPIKey": true, "Decision": true, "Market": true, "ModelProfiles": true, "ModelEndpoints": true, "LegacyImageAPIKey": true, "LegacyImageAPIBaseURL": true, "LegacyImageAPIModel": true}
	effectivePreserveSet = map[string]bool{"OpenAIBaseURL": true, "OpenAIModel": true, "SkillsDir": true, "IDEStoryTellerID": true}
	effectiveNonEmpty    = map[string]bool{"DefaultImageAPIProfileID": true, "Language": true, "IDEImagePresetID": true, "TraceCaptureLevel": true, "TraceExporter": true, "ChapterFilenameFormat": true, "VolumeDirFormat": true}
	applyLayerStrings    = []string{
		"DefaultImageAPIProfileID", "RemoteAccessUsername", "RemoteAccessPasswordHash", "Language",
		"IDEStoryTellerID", "IDEImagePresetID", "WritingSkillDefault", "ShellEnvironmentShell",
		"AgentBashPath", "TraceCaptureLevel", "TraceExporter", "ChapterFilenameFormat", "VolumeDirFormat",
	}
)

func applyEffectiveToConfig(cfg *Config, s Settings, initial bool) {
	cv, sv := reflect.ValueOf(cfg).Elem(), reflect.ValueOf(&s).Elem()
	skip := effectiveSkipRefresh
	if initial {
		skip = effectiveSkipInitial
	}
	for i := range cv.NumField() {
		name := cv.Type().Field(i).Name
		if sf := sv.FieldByName(name); !sf.IsValid() || sf.Type() != cv.Field(i).Type() || skip[name] {
			continue
		} else if !initial && effectivePreserveSet[name] {
			if cv.Field(i).String() == "" && sf.String() != "" {
				cv.Field(i).Set(sf)
			}
		} else if initial || !effectiveNonEmpty[name] || sf.String() != "" {
			cv.Field(i).Set(sf)
		}
	}
	if initial {
		cfg.DefaultImageAgentID = settingsOptionalString(s.DefaultImageAgentID)
		cfg.ShellEnvironmentMode = normalizeShellEnvironmentMode(s.ShellEnvironmentMode)
		cfg.TraceCaptureLevel, cfg.TraceExporter = firstNonEmpty(s.TraceCaptureLevel, DefaultTraceCaptureLevel), firstNonEmpty(s.TraceExporter, DefaultTraceExporter)
	} else {
		if len(s.ModelProfiles) > 0 {
			cfg.ModelProfiles = s.ModelProfiles
		}
		if len(s.ModelEndpoints) > 0 {
			cfg.ModelEndpoints = s.ModelEndpoints
		}
		if s.DefaultImageAgentID != nil {
			cfg.DefaultImageAgentID = NormalizeCustomAgentID(*s.DefaultImageAgentID)
		}
	}
	cfg.ImageAPIEndpoints, cfg.ImageAPIProfiles, cfg.TerminalCommands = slices.Clone(s.ImageAPIEndpoints), slices.Clone(s.ImageAPIProfiles), slices.Clone(s.TerminalCommands)
	cfg.WebAccess, cfg.Labs = ResolveWebAccessSettings(s.WebAccess), ResolveLabs(s.Labs)
	cfg.AgentApprovalMode, cfg.AgentApprovalRules = NormalizeAgentApprovalMode(s.AgentApprovalMode), NormalizeAgentApprovalRules(s.AgentApprovalRules)
	applyConfigSpecs(cv, sv, initial, false)
}

// ApplyLayer merges one persisted layer while preserving environment precedence.
func ApplyLayer(cfg *Config, s Settings) {
	if cfg == nil {
		return
	}
	if s.OpenAIAPIKey != "" && os.Getenv("OPENAI_API_KEY") == "" {
		cfg.OpenAIAPIKey = s.OpenAIAPIKey
	}
	if s.OpenAIBaseURL != "" && os.Getenv("OPENAI_BASE_URL") == "" {
		cfg.OpenAIBaseURL = s.OpenAIBaseURL
	}
	if s.OpenAIModel != "" && os.Getenv("OPENAI_MODEL") == "" {
		cfg.OpenAIModel = s.OpenAIModel
	}
	if s.SkillsDir != "" && envCompat("DENOVA_SKILLS_DIR", "NOVA_SKILLS_DIR") == "" {
		cfg.SkillsDir = s.SkillsDir
	}
	cv, sv := reflect.ValueOf(cfg).Elem(), reflect.ValueOf(&s).Elem()
	mergeDomainFields(cv, s)
	ApplyImageAPIEnvironment(cfg)
	if s.DefaultImageAgentID != nil {
		cfg.DefaultImageAgentID = NormalizeCustomAgentID(*s.DefaultImageAgentID)
	}
	for _, name := range applyLayerStrings {
		if v := sv.FieldByName(name).String(); v != "" {
			cv.FieldByName(name).SetString(v)
		}
	}
	applyConfigSpecs(cv, sv, false, true)
}

func mergeDomainFields(dst reflect.Value, s Settings) {
	mergeField(dst, "ModelEndpoints", s.ModelEndpoints, modelCatalog.MergeEndpoints)
	mergeField(dst, "ModelProfiles", s.ModelProfiles, modelCatalog.MergeProfiles)
	mergeField(dst, "ImageAPIEndpoints", s.ImageAPIEndpoints, imageAPICatalog.MergeEndpoints)
	mergeField(dst, "ImageAPIProfiles", s.ImageAPIProfiles, imageAPICatalog.MergeProfiles)
	mergeField(dst, "AgentModels", s.AgentModels, MergeAgentModelSettings)
	mergeField(dst, "AgentRuntimes", s.AgentRuntimes, MergeAgentRuntimeSettings)
	mergeField(dst, "AgentTools", s.AgentTools, MergeAgentToolSettings)
	mergeField(dst, "AgentPrompts", s.AgentPrompts, MergeAgentPromptSettings)
	mergeField(dst, "AgentSkills", s.AgentSkills, MergeAgentSkillSettings)
	mergeField(dst, "AgentContexts", s.AgentContexts, MergeAgentContextSettings)
	mergeField(dst, "GeneralSubAgents", s.GeneralSubAgents, MergeAgentGeneralSubAgentSettings)
	mergeField(dst, "SubAgents", s.SubAgents, MergeSubAgents)
	mergeField(dst, "CustomAgents", s.CustomAgents, MergeCustomAgents)
	if s.AgentApprovalMode != "" {
		dst.FieldByName("AgentApprovalMode").Set(reflect.ValueOf(NormalizeAgentApprovalMode(s.AgentApprovalMode)))
	}
	if s.AgentApprovalRules != nil {
		dst.FieldByName("AgentApprovalRules").Set(reflect.ValueOf(NormalizeAgentApprovalRules(s.AgentApprovalRules)))
	}
	if s.ShellEnvironmentMode != "" {
		dst.FieldByName("ShellEnvironmentMode").Set(reflect.ValueOf(normalizeShellEnvironmentMode(s.ShellEnvironmentMode)))
	}
}

func mergeField[T any](dst reflect.Value, name string, src T, fn func(T, T) T) {
	f := dst.FieldByName(name)
	f.Set(reflect.ValueOf(fn(f.Interface().(T), src)))
}

func applyConfigSpecs(cv, sv reflect.Value, initial, layerOnly bool) {
	for _, spec := range configIntSpecs {
		if layerOnly && !spec.inLayer {
			continue
		}
		if ptr := sv.FieldByName(spec.name).Interface().(*int); initial || ptr != nil || (!layerOnly && spec.resetZero) {
			cv.FieldByName(spec.name).SetInt(int64(resolveInt(ptr, spec.def, spec.min, spec.max)))
		}
	}
	for _, spec := range configBoolSpecs {
		if layerOnly && !spec.inLayer {
			continue
		}
		if ptr := sv.FieldByName(spec.name).Interface().(*bool); initial {
			cv.FieldByName(spec.name).SetBool(boolValue(ptr, spec.def))
		} else if ptr != nil {
			cv.FieldByName(spec.name).SetBool(*ptr)
		}
	}
}

func LoadLayeredWithStartupConfigAt(novaDir, workspace, projectConfigPath string) (LayeredSettings, error) {
	novaDir = normalizePath(firstNonEmpty(novaDir, startupNovaDir()))
	global := settingsFromConfig(loadGlobalConfig())
	global.DenovaDir, global.NovaDir = novaDir, novaDir
	return LoadLayeredWithGlobalAt(novaDir, workspace, projectConfigPath, global)
}

func startupNovaDir() string {
	g := loadGlobalConfig()
	return normalizePath(firstNonEmpty(envCompat("DENOVA_DIR", "NOVA_DIR"), g.DenovaDir, g.NovaDir, defaultNovaDir()))
}

func loadGlobalConfig() *Config {
	cfg := &Config{}
	cv := reflect.ValueOf(cfg).Elem()
	for _, spec := range configIntSpecs {
		if spec.hasSentinel {
			cv.FieldByName(spec.name).SetInt(-1)
		}
	}
	candidates := []string{"config.toml"}
	if exe, err := os.Executable(); err == nil {
		candidates = append(candidates, filepath.Join(filepath.Dir(exe), "config.toml"))
	}
	for _, path := range candidates {
		if data, err := os.ReadFile(path); err == nil && toml.Unmarshal(data, cfg) == nil {
			return cfg
		}
	}
	return cfg
}

func settingsFromConfig(cfg *Config) Settings {
	if cfg == nil {
		return Settings{}
	}
	var s Settings
	sv, cv := reflect.ValueOf(&s).Elem(), reflect.ValueOf(cfg).Elem()
	copyMatchingFields(sv, cv, nil)
	dir := firstNonEmpty(cfg.DenovaDir, cfg.NovaDir)
	s.DenovaDir, s.NovaDir, s.DefaultImageAgentID = dir, dir, stringPtr(cfg.DefaultImageAgentID)
	s.ModelEndpoints, s.ModelProfiles = modelCatalog.SanitizeEndpoints(cfg.ModelEndpoints), sanitizeModelProfiles(cfg.ModelProfiles)
	s.WebAccess, s.Labs = settingsFromWebAccessConfig(cfg.WebAccess), LabSettings{DeveloperMode: boolPtr(cfg.Labs.DeveloperMode)}
	s.AllowLANAccess, s.TerminalCommands, s.AgentApprovalRules = &cfg.AllowLANAccess, slices.Clone(cfg.TerminalCommands), NormalizeAgentApprovalRules(cfg.AgentApprovalRules)
	if cfg.LLMInputLogEnabled {
		s.LLMInputLogEnabled = &cfg.LLMInputLogEnabled
	}
	for _, spec := range configIntSpecs {
		if v := int(cv.FieldByName(spec.name).Int()); (spec.hasSentinel && v >= 0) || (!spec.hasSentinel && v > 0) {
			sv.FieldByName(spec.name).Set(reflect.ValueOf(intPtr(v)))
		}
	}
	s, _ = migrateModelEndpointSettings(s)
	s, _ = migrateImageAPIEndpointSettings(s)
	s.ModelEndpoints, s.ImageAPIProfiles, s.ImageAPIEndpoints = modelCatalog.SanitizeEndpoints(s.ModelEndpoints), sanitizeImageAPIProfiles(s.ImageAPIProfiles), imageAPICatalog.SanitizeEndpoints(s.ImageAPIEndpoints)
	return preserveTerminalCommandRegistryPresence(s)
}

func overrideFromEnv(cfg *Config) {
	ApplyModelEnvironment(cfg)
	ApplyImageAPIEnvironment(cfg)
	for _, e := range []struct {
		cur, leg string
		set      func(string)
	}{
		{"DENOVA_SKILLS_DIR", "NOVA_SKILLS_DIR", func(v string) { cfg.SkillsDir = v }},
		{"DENOVA_DIR", "NOVA_DIR", cfg.SetDataDir},
		{"DENOVA_WORKSPACE", "NOVA_WORKSPACE", func(v string) { cfg.Workspace = v }},
	} {
		if v := envCompat(e.cur, e.leg); v != "" {
			e.set(v)
		}
	}
	for _, p := range []struct {
		cur, leg string
		dst      *int
	}{
		{"DENOVA_BACKEND_PORT", "NOVA_BACKEND_PORT", &cfg.BackendPort},
		{"DENOVA_FRONTEND_PORT", "NOVA_FRONTEND_PORT", &cfg.FrontendPort},
	} {
		if port, err := strconv.Atoi(envCompat(p.cur, p.leg)); err == nil && port >= 1 && port <= 65535 {
			*p.dst = port
		}
	}
	if limit, err := strconv.Atoi(strings.TrimSpace(os.Getenv("DENOVA_PROJECT_FILE_TREE_ENTRY_LIMIT"))); err == nil {
		cfg.ProjectFileTreeEntryLimit = resolveInt(&limit, DefaultProjectFileTreeEntryLimit, 1, MaxProjectFileTreeEntryLimit)
	}
	if seconds, err := strconv.Atoi(envCompat("DENOVA_AGENT_IDLE_TIMEOUT_SECONDS", "NOVA_AGENT_IDLE_TIMEOUT_SECONDS")); err == nil && seconds >= 0 {
		cfg.AgentIdleTimeoutSeconds = seconds
	}
	if v := strings.TrimSpace(os.Getenv("DENOVA_SEARXNG_BASE_URL")); v != "" {
		cfg.WebAccess.SearXNGBaseURL = strings.TrimRight(v, "/")
	}
}

func ApplyModelEnvironment(cfg *Config) {
	if cfg == nil {
		return
	}
	ep, prof := ModelEndpointSettings{ID: DefaultModelEndpointID}, ModelProfileSettings{ID: DefaultModelEndpointID}
	if v := os.Getenv("OPENAI_API_KEY"); v != "" {
		cfg.OpenAIAPIKey, ep.APIKey = v, v
	}
	if v := os.Getenv("OPENAI_BASE_URL"); v != "" {
		cfg.OpenAIBaseURL, ep.BaseURL = v, v
	}
	if v := os.Getenv("OPENAI_MODEL"); v != "" {
		cfg.OpenAIModel, prof.Model = v, v
	}
	modelCatalog.ApplyEnvOverride(
		&cfg.ModelEndpoints, &cfg.ModelProfiles,
		ep, ep.APIKey != "" || ep.BaseURL != "", legacyModelEndpoint(cfg),
		prof, prof.Model != "", ModelProfileSettings{ID: DefaultModelEndpointID, EndpointID: DefaultModelEndpointID},
	)
	syncLegacyModelProjection(cfg)
}

func syncLegacyModelProjection(cfg *Config) {
	if cfg != nil {
		r := ResolveAgentModel(cfg, "")
		cfg.OpenAIAPIKey, cfg.OpenAIBaseURL, cfg.OpenAIModel, cfg.OpenAIContextWindowTokens = r.APIKey, r.BaseURL, r.Model, r.ContextWindowTokens
	}
}

func (cfg *Config) RemoteAccessConfig() RemoteAccessConfig {
	if cfg == nil {
		return RemoteAccessConfig{}
	}
	return RemoteAccessConfig{DataDir: cfg.DataDir(), AllowLANAccess: cfg.AllowLANAccess, Username: cfg.RemoteAccessUsername, PasswordHash: cfg.RemoteAccessPasswordHash}
}

func (cfg *Config) DataDir() string {
	if cfg == nil {
		return ""
	}
	return firstNonEmpty(cfg.DenovaDir, cfg.NovaDir)
}

func (cfg *Config) SetDataDir(dir string) {
	if cfg != nil {
		dir = strings.TrimSpace(dir)
		cfg.DenovaDir, cfg.NovaDir = dir, dir
	}
}

func defaultNovaDir() string {
	if info, err := os.Stat(workspacelayout.LegacyDataDirName); err == nil && info.IsDir() {
		if cur, err := os.Stat(workspacelayout.DataDirName); err != nil || !cur.IsDir() {
			return "./" + workspacelayout.LegacyDataDirName
		}
	}
	return "./" + workspacelayout.DataDirName
}

func envCompat(current, legacy string) string {
	if v := os.Getenv(current); v != "" {
		return v
	}
	return os.Getenv(legacy)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func normalizePath(path string) string {
	if path == "~" || (len(path) > 2 && path[:2] == "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			path = filepath.Join(home, strings.TrimPrefix(strings.TrimPrefix(path, "~"), "/"))
		}
	}
	if abs, err := filepath.Abs(path); err == nil {
		return abs
	}
	return path
}
