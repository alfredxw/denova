package config

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"

	"denova/internal/revisionfile"
	"denova/internal/style"
	workspacelayout "denova/internal/workspace"

	"github.com/alfredxw/denova/agent/model/providers"
	toml "github.com/pelletier/go-toml/v2"
)

const DefaultMarketRegistryURL = "https://alfredxw.github.io/denova-index/index.json"

var ErrInvalidMarketRegistryURL = errors.New("market registry requires an absolute HTTPS URL without credentials or a fragment")

type MarketSettings struct {
	RegistryURL string `toml:"registry_url,omitempty" json:"registry_url,omitempty"`
	GitHubToken string `toml:"github_token,omitempty" json:"github_token,omitempty"`
}

func (s MarketSettings) Validate() error {
	if value := strings.TrimSpace(s.RegistryURL); value != "" {
		if parsed, err := url.Parse(value); err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil || parsed.Fragment != "" {
			return ErrInvalidMarketRegistryURL
		}
	}
	return nil
}

type LabSettings struct {
	DeveloperMode *bool `toml:"developer_mode,omitempty" json:"developer_mode,omitempty"`
}

type ResolvedLabs struct {
	DeveloperMode bool `toml:"developer_mode" json:"developer_mode"`
}

func DefaultLabSettings() LabSettings                        { return LabSettings{DeveloperMode: boolPtr(false)} }
func MergeLabSettings(parent, child LabSettings) LabSettings { return mergePtrStruct(parent, child) }
func ResolveLabs(s LabSettings) ResolvedLabs {
	return ResolvedLabs{DeveloperMode: boolValue(s.DeveloperMode, false)}
}

type SpeechSettings struct {
	Endpoint string `toml:"endpoint" json:"endpoint"`
	APIKey   string `toml:"api_key" json:"api_key"`
	Model    string `toml:"model" json:"model"`
	Voice    string `toml:"voice" json:"voice"`
}

type ExtensionSettings struct {
	DisabledPlugins []string          `toml:"disabled_plugins,omitempty" json:"disabledPlugins"`
	Models          map[string]string `toml:"models,omitempty" json:"models"`
}

type AgentPluginScope struct{ SessionID, StoryID, BranchID string }

// Settings is the persisted layered configuration model. Pointer fields
// distinguish omitted (inherit parent layer) from explicit zero values.
type Settings struct {
	Decision             *DecisionSettings        `toml:"decision,omitempty" json:"decision,omitempty"`
	Market               MarketSettings           `toml:"market,omitempty" json:"market,omitempty"`
	Extensions           *ExtensionSettings       `toml:"extensions,omitempty" json:"extensions,omitempty"`
	GameCreationDefaults *GameCreationDefaults    `toml:"game_creation_defaults,omitempty" json:"game_creation_defaults,omitempty"`
	GameLastCreation     *GameCreationPreferences `toml:"game_last_creation,omitempty" json:"game_last_creation,omitempty"`

	// Model settings.
	OpenAIAPIKey              string                       `toml:"openai_api_key,omitempty" json:"openai_api_key,omitempty"`
	OpenAIBaseURL             string                       `toml:"openai_base_url,omitempty" json:"openai_base_url,omitempty"`
	OpenAIModel               string                       `toml:"openai_model,omitempty" json:"openai_model,omitempty"`
	OpenAIContextWindowTokens *int                         `toml:"openai_context_window_tokens,omitempty" json:"openai_context_window_tokens,omitempty"`
	ModelEndpoints            []ModelEndpointSettings      `toml:"model_endpoints,omitempty" json:"model_endpoints,omitempty"`
	ModelProfiles             []ModelProfileSettings       `toml:"model_profiles,omitempty" json:"model_profiles,omitempty"`
	Speech                    *SpeechSettings              `toml:"speech,omitempty" json:"speech,omitempty"`
	LegacyImageAPIKey         *string                      `toml:"image_api_key,omitempty" json:"image_api_key,omitempty"`
	LegacyImageAPIBaseURL     *string                      `toml:"image_api_base_url,omitempty" json:"image_api_base_url,omitempty"`
	LegacyImageAPIModel       *string                      `toml:"image_api_model,omitempty" json:"image_api_model,omitempty"`
	DefaultImageAPIProfileID  string                       `toml:"default_image_api_profile_id,omitempty" json:"default_image_api_profile_id,omitempty"`
	ImageAPIEndpoints         []ImageAPIEndpointSettings   `toml:"image_api_endpoints,omitempty" json:"image_api_endpoints,omitempty"`
	ImageAPIProfiles          []ImageAPIProfileSettings    `toml:"image_api_profiles,omitempty" json:"image_api_profiles,omitempty"`
	AgentModels               AgentModelSettings           `toml:"agent_models,omitempty" json:"agent_models,omitempty"`
	AgentRuntimes             AgentRuntimeSettings         `toml:"agent_runtimes,omitempty" json:"agent_runtimes,omitzero"`
	AgentTools                AgentToolSettings            `toml:"agent_tools,omitempty" json:"agent_tools,omitempty"`
	AgentPrompts              AgentPromptSettings          `toml:"agent_prompts,omitempty" json:"agent_prompts,omitempty"`
	AgentSkills               AgentSkillSettings           `toml:"agent_skills,omitempty" json:"agent_skills,omitempty"`
	AgentContexts             AgentContextSettings         `toml:"agent_context,omitempty" json:"agent_context,omitempty"`
	GeneralSubAgents          AgentGeneralSubAgentSettings `toml:"general_sub_agents,omitempty" json:"general_sub_agents,omitempty"`
	SubAgents                 []SubAgentConfig             `toml:"sub_agents,omitempty" json:"sub_agents,omitempty"`
	CustomAgents              []CustomAgentConfig          `toml:"custom_agents,omitempty" json:"custom_agents,omitempty"`
	DefaultImageAgentID       *string                      `toml:"default_image_agent_id,omitempty" json:"default_image_agent_id,omitempty"`
	WebAccess                 WebAccessSettings            `toml:"web_access,omitempty" json:"web_access,omitempty"`
	Labs                      LabSettings                  `toml:"labs,omitempty" json:"labs,omitempty"`

	// Paths and network.
	SkillsDir                string `toml:"skills_dir,omitempty" json:"skills_dir,omitempty"`
	DenovaDir                string `toml:"denova_dir,omitempty" json:"denova_dir,omitempty"`
	NovaDir                  string `toml:"nova_dir,omitempty" json:"nova_dir,omitempty"`
	BackendPort              *int   `toml:"backend_port,omitempty" json:"backend_port,omitempty"`
	FrontendPort             *int   `toml:"frontend_port,omitempty" json:"frontend_port,omitempty"`
	AllowLANAccess           *bool  `toml:"allow_lan_access,omitempty" json:"allow_lan_access,omitempty"`
	RemoteAccessUsername     string `toml:"remote_access_username,omitempty" json:"remote_access_username,omitempty"`
	RemoteAccessPasswordHash string `toml:"remote_access_password_hash,omitempty" json:"-"`
	RemoteAccessPassword     string `toml:"-" json:"remote_access_password,omitempty"`
	RemoteAccessPasswordSet  bool   `toml:"-" json:"remote_access_password_set,omitempty"`

	// Editor and appearance.
	AutoSaveEnabled             *bool  `toml:"auto_save_enabled,omitempty" json:"auto_save_enabled,omitempty"`
	AutoSaveIntervalMs          *int   `toml:"auto_save_interval_ms,omitempty" json:"auto_save_interval_ms,omitempty"`
	ChapterFilenameFormat       string `toml:"chapter_filename_format,omitempty" json:"chapter_filename_format,omitempty"`
	VolumeDirFormat             string `toml:"volume_dir_format,omitempty" json:"volume_dir_format,omitempty"`
	MaxOpenTabs                 *int   `toml:"max_open_tabs,omitempty" json:"max_open_tabs,omitempty"`
	ProjectFileTreeEntryLimit   *int   `toml:"project_file_tree_entry_limit,omitempty" json:"project_file_tree_entry_limit,omitempty"`
	VersionTimedEnabled         *bool  `toml:"version_timed_enabled,omitempty" json:"version_timed_enabled,omitempty"`
	VersionTimedIntervalMinutes *int   `toml:"version_timed_interval_minutes,omitempty" json:"version_timed_interval_minutes,omitempty"`
	UIFontFamily                string `toml:"ui_font_family,omitempty" json:"ui_font_family,omitempty"`
	UIFontSize                  *int   `toml:"ui_font_size,omitempty" json:"ui_font_size,omitempty"`
	ReadingFontFamily           string `toml:"reading_font_family,omitempty" json:"reading_font_family,omitempty"`
	ReadingFontSize             *int   `toml:"reading_font_size,omitempty" json:"reading_font_size,omitempty"`
	SourceEditorFontFamily      string `toml:"source_editor_font_family,omitempty" json:"source_editor_font_family,omitempty"`
	Language                    string `toml:"language,omitempty" json:"language,omitempty"`
	Theme                       string `toml:"theme,omitempty" json:"theme,omitempty"`
	MotionIntensity             string `toml:"motion_intensity,omitempty" json:"motion_intensity,omitempty"`
	AgentTraceDisplay           string `toml:"agent_trace_display,omitempty" json:"agent_trace_display,omitempty"`
	StatisticsEnabled           *bool  `toml:"statistics_enabled,omitempty" json:"statistics_enabled,omitempty"`
	UpdateCheckEnabled          *bool  `toml:"update_check_enabled,omitempty" json:"update_check_enabled,omitempty"`
	UpdateDownloadEnabled       *bool  `toml:"update_download_enabled,omitempty" json:"update_download_enabled,omitempty"`

	// Agent execution, safety, diagnostics, and terminal.
	MaxIteration                *int                      `toml:"max_iteration,omitempty" json:"max_iteration,omitempty"`
	ModelMaxRetries             *int                      `toml:"model_max_retries,omitempty" json:"model_max_retries,omitempty"`
	AgentIdleTimeoutSeconds     *int                      `toml:"agent_idle_timeout_seconds,omitempty" json:"agent_idle_timeout_seconds,omitempty"`
	AgentToolResultLimitKB      *int                      `toml:"agent_tool_result_limit_kb,omitempty" json:"agent_tool_result_limit_kb,omitempty"`
	AgentToolParallelism        *int                      `toml:"agent_tool_parallelism,omitempty" json:"agent_tool_parallelism,omitempty"`
	AgentSubAgentParallelism    *int                      `toml:"agent_subagent_parallelism,omitempty" json:"agent_subagent_parallelism,omitempty"`
	AgentScriptTimeoutSeconds   *int                      `toml:"agent_script_timeout_seconds,omitempty" json:"agent_script_timeout_seconds,omitempty"`
	AgentApprovalMode           AgentApprovalMode         `toml:"agent_approval_mode,omitempty" json:"agent_approval_mode,omitempty"`
	AgentApprovalRules          []AgentApprovalRule       `toml:"agent_approval_rules,omitempty" json:"agent_approval_rules,omitempty"`
	ShellEnvironmentMode        ShellEnvironmentMode      `toml:"shell_environment_mode,omitempty" json:"shell_environment_mode,omitempty"`
	ShellEnvironmentShell       string                    `toml:"shell_environment_shell,omitempty" json:"shell_environment_shell,omitempty"`
	AgentBashPath               string                    `toml:"agent_bash_path,omitempty" json:"agent_bash_path,omitempty"`
	LLMInputLogEnabled          *bool                     `toml:"llm_input_log_enabled,omitempty" json:"llm_input_log_enabled,omitempty"`
	TraceCaptureLevel           string                    `toml:"trace_capture_level,omitempty" json:"trace_capture_level,omitempty"`
	TraceExporter               string                    `toml:"trace_exporter,omitempty" json:"trace_exporter,omitempty"`
	TraceRetentionRuns          *int                      `toml:"trace_retention_runs,omitempty" json:"trace_retention_runs,omitempty"`
	PlanModeDefault             *bool                     `toml:"plan_mode_default,omitempty" json:"plan_mode_default,omitempty"`
	IDEStoryTellerID            string                    `toml:"ide_story_teller_id,omitempty" json:"ide_story_teller_id,omitempty"`
	IDEImagePresetID            string                    `toml:"ide_image_preset_id,omitempty" json:"ide_image_preset_id,omitempty"`
	WritingSkillDefault         string                    `toml:"writing_skill_default,omitempty" json:"writing_skill_default,omitempty"`
	AgentQuickPrompts           AgentQuickPromptRegistry  `toml:"agent_quick_prompts,omitempty" json:"agent_quick_prompts,omitempty"`
	AgentQuickPromptsInCommands *bool                     `toml:"agent_quick_prompts_in_commands,omitempty" json:"agent_quick_prompts_in_commands,omitempty"`
	TerminalEnabled             *bool                     `toml:"terminal_enabled,omitempty" json:"terminal_enabled,omitempty"`
	TerminalShell               string                    `toml:"terminal_shell,omitempty" json:"terminal_shell,omitempty"`
	TerminalCommands            []TerminalCommandSettings `toml:"terminal_commands,omitempty" json:"terminal_commands,omitempty"`
	TerminalCommandsConfigured  bool                      `toml:"terminal_commands_configured,omitempty" json:"-"`
	TerminalMaxSessions         *int                      `toml:"terminal_max_sessions,omitempty" json:"terminal_max_sessions,omitempty"`
	TerminalScrollbackKB        *int                      `toml:"terminal_scrollback_kb,omitempty" json:"terminal_scrollback_kb,omitempty"`

	// Game display preferences.
	InteractiveStageTheme           string   `toml:"interactive_stage_theme,omitempty" json:"interactive_stage_theme,omitempty"`
	InteractiveStageFontSize        *int     `toml:"interactive_stage_font_size,omitempty" json:"interactive_stage_font_size,omitempty"`
	InteractiveStageScrimOpacity    *float64 `toml:"interactive_stage_scrim_opacity,omitempty" json:"interactive_stage_scrim_opacity,omitempty"`
	InteractiveStageTextOutline     *bool    `toml:"interactive_stage_text_outline,omitempty" json:"interactive_stage_text_outline,omitempty"`
	InteractiveStageLineHeight      *float64 `toml:"interactive_stage_line_height,omitempty" json:"interactive_stage_line_height,omitempty"`
	InteractiveStageCharacterLayout string   `toml:"interactive_stage_character_layout,omitempty" json:"interactive_stage_character_layout,omitempty"`
	InteractiveStageCharacterSize   *float64 `toml:"interactive_stage_character_size,omitempty" json:"interactive_stage_character_size,omitempty"`
	InteractiveStageTextMaxWidth    *int     `toml:"interactive_stage_text_max_width,omitempty" json:"interactive_stage_text_max_width,omitempty"`
}

func boolPtr(v bool) *bool        { return &v }
func intPtr(v int) *int           { return &v }
func floatPtr(v float64) *float64 { return &v }
func stringPtr(v string) *string  { return &v }

const (
	DefaultWritingSkillName          = "novel-lite"
	DefaultAgentIdleTimeoutSeconds   = 0
	DefaultAgentToolResultLimitKB    = 128
	DefaultAgentToolParallelism      = 8
	MaxAgentToolParallelism          = 64
	DefaultAgentSubAgentParallelism  = 4
	MaxAgentSubAgentParallelism      = 32
	DefaultAgentScriptTimeoutSecs    = 0
	DefaultTraceCaptureLevel         = "summary"
	DefaultTraceExporter             = "local"
	DefaultTraceRetentionRuns        = 100
	DefaultProjectFileTreeEntryLimit = 100_000
	MaxProjectFileTreeEntryLimit     = 1_000_000
	DefaultTerminalMaxSessions       = 8
	MaxTerminalSessions              = 64
	DefaultTerminalScrollbackKB      = 256
	MaxTerminalScrollbackKB          = 4096

	UserConfigFilename       = "config.toml"
	WorkspaceConfigDir       = workspacelayout.DataDirName
	LegacyWorkspaceConfigDir = workspacelayout.LegacyDataDirName
	WorkspaceConfigFilename  = "config.toml"
)

func DefaultSettings() Settings {
	backendPort := 7789
	if os.Getenv("DENOVA_UPDATE_ID") != "" && strings.TrimPrefix(os.Getenv("DENOVA_UPDATE_FROM_VERSION"), "v") == "0.5.1" {
		backendPort = 8080
	}
	return Settings{
		Market: MarketSettings{RegistryURL: DefaultMarketRegistryURL}, DefaultImageAPIProfileID: DefaultImageAPIProfileID,
		DefaultImageAgentID: stringPtr(""), ImageAPIEndpoints: []ImageAPIEndpointSettings{DefaultImageAPIEndpoint()},
		ImageAPIProfiles: []ImageAPIProfileSettings{DefaultImageAPIProfile()}, SkillsDir: "./skills",
		DenovaDir: "./" + workspacelayout.DataDirName, NovaDir: "./" + workspacelayout.DataDirName,
		BackendPort: intPtr(backendPort), FrontendPort: intPtr(7788), AllowLANAccess: boolPtr(false),
		AutoSaveEnabled: boolPtr(true), AutoSaveIntervalMs: intPtr(1500),
		ChapterFilenameFormat: "ch{order:05}-{chapter}-{title}.md", VolumeDirFormat: "v{order:05}-{volume}",
		MaxOpenTabs: intPtr(5), ProjectFileTreeEntryLimit: intPtr(DefaultProjectFileTreeEntryLimit),
		VersionTimedEnabled: boolPtr(true), VersionTimedIntervalMinutes: intPtr(10),
		UIFontFamily: "apple-system", UIFontSize: intPtr(14), ReadingFontFamily: "apple-system", ReadingFontSize: intPtr(18),
		SourceEditorFontFamily: "mono", Language: "auto", Theme: "dark", MotionIntensity: "system", AgentTraceDisplay: "compact",
		UpdateCheckEnabled: boolPtr(true), StatisticsEnabled: boolPtr(true), UpdateDownloadEnabled: boolPtr(false),
		ModelMaxRetries: intPtr(5), AgentIdleTimeoutSeconds: intPtr(DefaultAgentIdleTimeoutSeconds),
		AgentToolResultLimitKB: intPtr(DefaultAgentToolResultLimitKB), AgentToolParallelism: intPtr(DefaultAgentToolParallelism),
		AgentSubAgentParallelism: intPtr(DefaultAgentSubAgentParallelism), AgentScriptTimeoutSeconds: intPtr(DefaultAgentScriptTimeoutSecs),
		AgentApprovalMode: AgentApprovalWrite, ShellEnvironmentMode: ShellEnvironmentAuto,
		TerminalEnabled: boolPtr(true), TerminalCommands: DefaultTerminalCommands(),
		TerminalMaxSessions: intPtr(DefaultTerminalMaxSessions), TerminalScrollbackKB: intPtr(DefaultTerminalScrollbackKB),
		LLMInputLogEnabled: boolPtr(false), TraceCaptureLevel: DefaultTraceCaptureLevel, TraceExporter: DefaultTraceExporter,
		TraceRetentionRuns: intPtr(DefaultTraceRetentionRuns),
		AgentModels: AgentModelSettings{
			IDE: AgentModelOverride{ThinkingLevel: string(providers.ThinkingLevelMedium)}, InteractiveStory: AgentModelOverride{ThinkingLevel: string(providers.ThinkingLevelLow)},
			VersionSummary: AgentModelOverride{ThinkingLevel: string(providers.ThinkingLevelOff)}, ToolAgent: AgentModelOverride{ThinkingLevel: string(providers.ThinkingLevelOff)},
		},
		AgentTools: DefaultAgentToolSettings(), WebAccess: DefaultWebAccessSettings(), Labs: DefaultLabSettings(),
		AgentContexts: DefaultAgentContextSettings(), GeneralSubAgents: DefaultAgentGeneralSubAgentSettings(),
		PlanModeDefault: boolPtr(false), IDEStoryTellerID: style.DefaultID, IDEImagePresetID: "game-cg",
		WritingSkillDefault: DefaultWritingSkillName, InteractiveStageFontSize: intPtr(16),
		InteractiveStageLineHeight: floatPtr(1.78), InteractiveStageScrimOpacity: floatPtr(0.75),
		InteractiveStageTextOutline: boolPtr(false), InteractiveStageTextMaxWidth: intPtr(896),
		InteractiveStageCharacterLayout: "center", InteractiveStageCharacterSize: floatPtr(0.7),
	}
}

var mergeScalarSkip = map[string]bool{
	"DenovaDir": true, "NovaDir": true, "RemoteAccessPasswordHash": true, "RemoteAccessPassword": true,
}

// Merge overlays non-zero fields of child onto parent and returns the combined Settings.
func Merge(parent, child Settings) Settings {
	parent, child = preserveTerminalCommandRegistryPresence(parent), preserveTerminalCommandRegistryPresence(child)
	out := parent
	dv, sv := reflect.ValueOf(&out).Elem(), reflect.ValueOf(&child).Elem()
	for i := range dv.NumField() {
		f := dv.Type().Field(i)
		if mergeScalarSkip[f.Name] {
			continue
		}
		switch sf := sv.Field(i); f.Type {
		case reflect.TypeFor[string]():
			if sf.String() != "" {
				dv.Field(i).SetString(sf.String())
			}
		case reflect.TypeFor[*int](), reflect.TypeFor[*bool](), reflect.TypeFor[*float64]():
			if !sf.IsNil() {
				dv.Field(i).Set(sf)
			}
		}
	}
	mergeDomainFields(dv, child)
	if child.Market.RegistryURL != "" {
		out.Market.RegistryURL = child.Market.RegistryURL
	}
	if child.Market.GitHubToken != "" {
		out.Market.GitHubToken = child.Market.GitHubToken
	}
	if child.Decision != nil {
		out.Decision = clonePtr(child.Decision)
	}
	if child.Speech != nil {
		out.Speech = clonePtr(child.Speech)
	}
	if child.DefaultImageAgentID != nil {
		out.DefaultImageAgentID = stringPtr(NormalizeCustomAgentID(*child.DefaultImageAgentID))
	}
	out.WebAccess, out.Labs = MergeWebAccessSettings(out.WebAccess, child.WebAccess), MergeLabSettings(out.Labs, child.Labs)
	if dir := firstNonEmpty(child.DenovaDir, child.NovaDir); dir != "" {
		out.DenovaDir, out.NovaDir = dir, dir
	}
	if child.RemoteAccessPasswordHash != "" {
		out.RemoteAccessPasswordHash, out.RemoteAccessPasswordSet = child.RemoteAccessPasswordHash, true
	}
	if child.TerminalCommands != nil {
		out.TerminalCommands, out.TerminalCommandsConfigured = slices.Clone(child.TerminalCommands), child.TerminalCommandsConfigured
	}
	if child.AgentQuickPrompts != nil {
		out.AgentQuickPrompts = cloneAgentQuickPrompts(child.AgentQuickPrompts)
	}
	return out
}

type LayeredSettings struct {
	Default                    Settings                                 `json:"default"`
	Global                     Settings                                 `json:"global"`
	User                       Settings                                 `json:"user"`
	Workspace                  Settings                                 `json:"workspace"`
	Inherited                  SettingsInheritance                      `json:"inherited"`
	Effective                  Settings                                 `json:"effective"`
	Paths                      SettingsPaths                            `json:"paths"`
	Revisions                  SettingsRevisions                        `json:"revisions"`
	Access                     SettingsAccess                           `json:"access"`
	Runtime                    SettingsRuntime                          `json:"runtime"`
	BuiltinAgentPrompts        AgentPromptSettings                      `json:"builtin_agent_prompts,omitempty"`
	BuiltinAgentPromptBlocks   AgentPromptBlockSettings                 `json:"builtin_agent_prompt_blocks,omitempty"`
	BuiltinAgentPromptSources  AgentPromptSourceSettings                `json:"builtin_agent_prompt_sources,omitempty"`
	BuiltinCompactionSources   AgentPromptSourceSettings                `json:"builtin_agent_compaction_sources,omitempty"`
	AgentContracts             []AgentContractDefinition                `json:"agent_contracts"`
	AgentToolCapabilities      []AgentToolCapabilityCatalogEntry        `json:"agent_tool_capabilities"`
	ResolvedAgentToolManifests map[string][]ResolvedAgentToolCapability `json:"resolved_agent_tool_manifests"`
	ResolvedAgentContexts      map[string]ResolvedAgentContextSettings  `json:"resolved_agent_contexts"`
	ResolvedAgentDefinitions   map[string]ResolvedAgentDefinition       `json:"resolved_agent_definitions"`
}

type SettingsInheritance struct {
	User      Settings `json:"user"`
	Workspace Settings `json:"workspace"`
}

var (
	ErrSettingsRevisionConflict = errors.New("配置已被其他操作更新，请重新加载后再保存")
	errSettingsFileMissing      = errors.New("settings file is missing")
)

type SettingsPaths struct {
	DenovaDir       string `json:"denova_dir"`
	NovaDir         string `json:"nova_dir"`
	UserConfig      string `json:"user_config"`
	WorkspaceConfig string `json:"workspace_config"`
}

type SettingsRevisions struct {
	User      string `json:"user"`
	Workspace string `json:"workspace"`
}

type SettingsAccess struct {
	LocalURL string `json:"local_url"`
	LANURL   string `json:"lan_url"`
}

type SettingsRuntime struct {
	GOOS    string `json:"goos"`
	DevMode bool   `json:"dev_mode"`
}

var settingsFileOpts = revisionfile.Options{FileMode: 0o644, DirectoryMode: 0o755}

func ReadSettingsFile(path string) (Settings, error) {
	settings, _, err := readSettingsFileWithRevision(path)
	return settings, err
}

func readSettingsFileWithRevision(path string) (Settings, string, error) {
	var settings Settings
	var migratedOnDisk bool
	var fallbackRev string
	rev, backupPath, err := mutateSettingsDocument(path, "", true, func(snap revisionfile.Snapshot) (Settings, bool, error) {
		if !snap.Exists {
			return Settings{}, false, errSettingsFileMissing
		}
		fallbackRev = snap.Revision
		decoded, migrated, err := decodeSettingsFileWithMigration(path, snap.Content)
		if err == nil {
			settings, migratedOnDisk = decoded, migrated
		}
		return decoded, migrated, err
	})
	if errors.Is(err, errSettingsFileMissing) {
		return Settings{}, revisionfile.MissingRevision, nil
	}
	if err != nil {
		if migratedOnDisk {
			slog.WarnContext(context.Background(), "[config] could not persist migrated settings; using the migrated in-memory view", "path", path, "error", err)
			return settings, fallbackRev, nil
		}
		return Settings{}, "", fmt.Errorf("read %s: %w", path, err)
	}
	if backupPath != "" {
		slog.InfoContext(context.Background(), "[config] migrated legacy settings", "path", path, "backup_path", backupPath)
	}
	return settings, rev, nil
}

func decodeSettingsFileWithMigration(path string, data []byte) (Settings, bool, error) {
	var legacy struct {
		Settings
		ChapterGroupMin *int `toml:"chapter_group_min"`
		ChapterGroupMax *int `toml:"chapter_group_max"`
	}
	if err := toml.Unmarshal(data, &legacy); err != nil {
		return Settings{}, false, fmt.Errorf("parse %s: %w", path, err)
	}
	s := legacy.Settings
	migrated := legacy.ChapterGroupMin != nil || legacy.ChapterGroupMax != nil ||
		hasEmbeddedModelEndpointSettings(s) || hasEmbeddedImageAPIEndpointSettings(s)
	if err := validateSettingsRuntimes(s); err != nil {
		return Settings{}, false, fmt.Errorf("validate settings %s: %w", path, err)
	}
	return sanitizeEditableSettings(s), migrated, nil
}

func WriteSettingsFile(path string, s Settings) error {
	return WriteSettingsFileIfRevision(path, s, "")
}

func WriteSettingsFileIfRevision(path string, s Settings, expectedRevision string) error {
	if err := validateSettingsRuntimes(s); err != nil {
		return err
	}
	data, err := toml.Marshal(sanitizeEditableSettings(s))
	if err != nil {
		return fmt.Errorf("serialize settings: %w", err)
	}
	if _, err := revisionfile.ReplaceIfRevision(context.Background(), path, expectedRevision, data, settingsFileOpts); err != nil {
		if errors.Is(err, revisionfile.ErrRevisionConflict) {
			return ErrSettingsRevisionConflict
		}
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

func MutateSettingsFile(path, expectedRevision string, mutate func(Settings) (Settings, error)) (string, error) {
	if mutate == nil {
		return "", errors.New("settings mutator is nil")
	}
	rev, backupPath, err := mutateSettingsDocument(path, expectedRevision, false, func(snap revisionfile.Snapshot) (Settings, bool, error) {
		var current Settings
		var migrated bool
		if snap.Exists {
			var err error
			if current, migrated, err = decodeSettingsFileWithMigration(path, snap.Content); err != nil {
				return Settings{}, false, err
			}
		}
		next, err := mutate(current)
		if err != nil {
			return Settings{}, false, err
		}
		if err := validateSettingsRuntimes(next); err != nil {
			return Settings{}, false, err
		}
		return sanitizeEditableSettings(next), migrated, nil
	})
	if err == nil && backupPath != "" {
		slog.InfoContext(context.Background(), "[config] migrated legacy settings during mutation", "path", path, "backup_path", backupPath)
	}
	return rev, err
}

func mutateSettingsDocument(
	path, expectedRevision string, onlyWriteOnMigration bool,
	transform func(revisionfile.Snapshot) (Settings, bool, error),
) (string, string, error) {
	var backupPath string
	result, err := revisionfile.Mutate(context.Background(), path, settingsFileOpts, func(snap revisionfile.Snapshot) ([]byte, error) {
		if expectedRevision != "" && snap.Revision != expectedRevision {
			return nil, ErrSettingsRevisionConflict
		}
		next, migrated, err := transform(snap)
		if err != nil {
			return nil, err
		}
		if onlyWriteOnMigration && !migrated {
			return snap.Content, nil
		}
		if migrated {
			if backupPath, err = preserveSettingsMigrationBackup(path, snap); err != nil {
				return nil, err
			}
		}
		data, err := toml.Marshal(next)
		if err != nil {
			return nil, fmt.Errorf("serialize settings: %w", err)
		}
		return data, nil
	})
	if err != nil {
		return "", backupPath, err
	}
	return result.Revision, backupPath, nil
}

func preserveSettingsMigrationBackup(path string, snap revisionfile.Snapshot) (string, error) {
	if !snap.Exists {
		return "", errors.New("cannot back up a missing settings file")
	}
	sum := sha256.Sum256(snap.Content)
	backupPath := fmt.Sprintf("%s.pre-settings-migration-%x.bak", path, sum[:6])
	_, err := revisionfile.ReplaceIfRevision(context.Background(), backupPath, revisionfile.MissingRevision, snap.Content, revisionfile.Options{FileMode: snap.Mode.Perm(), DirectoryMode: 0o755})
	if err == nil {
		return backupPath, nil
	}
	if !errors.Is(err, revisionfile.ErrRevisionConflict) {
		return "", fmt.Errorf("back up legacy settings to %s: %w", backupPath, err)
	}
	if existing, readErr := revisionfile.Read(context.Background(), backupPath); readErr != nil {
		return "", fmt.Errorf("verify legacy settings backup %s: %w", backupPath, readErr)
	} else if !existing.Exists || !bytes.Equal(existing.Content, snap.Content) {
		return "", fmt.Errorf("legacy settings backup collision at %s", backupPath)
	}
	return backupPath, nil
}

func SettingsFileRevision(path string) (string, error) {
	snap, err := revisionfile.Read(context.Background(), path)
	if err != nil {
		return "", fmt.Errorf("read revision for %s: %w", path, err)
	}
	return snap.Revision, nil
}

func UserConfigPath(novaDir string) string {
	return filepath.Join(firstNonEmpty(novaDir, normalizePath(defaultNovaDir())), UserConfigFilename)
}
func WorkspaceConfigPath(workspace string) string {
	return workspacelayout.Path(workspace, WorkspaceConfigFilename)
}
func ProjectConfigPath(projectStoreRoot string) string {
	if projectStoreRoot = strings.TrimSpace(projectStoreRoot); projectStoreRoot == "" {
		return ""
	}
	return filepath.Join(projectStoreRoot, WorkspaceConfigFilename)
}

func LoadLayered(novaDir, workspace string) (LayeredSettings, error) {
	return LoadLayeredWithGlobalAt(novaDir, workspace, "", Settings{})
}

func LoadLayeredWithGlobalAt(novaDir, workspace, projectConfigPath string, global Settings) (LayeredSettings, error) {
	novaDir = normalizePath(firstNonEmpty(novaDir, defaultNovaDir()))
	sanitizeSettingsInts(&global)
	user, userRevision, err := loadUserSettingsWithProfilesAndRevision(novaDir)
	if err != nil {
		return LayeredSettings{}, err
	}
	var ws Settings
	var workspaceRevision string
	workspaceConfigPath := firstNonEmpty(projectConfigPath, WorkspaceConfigPath(workspace))
	if workspace != "" {
		if ws, workspaceRevision, err = readSettingsFileWithRevision(workspaceConfigPath); err != nil {
			return LayeredSettings{}, err
		}
		last := ws.GameLastCreation
		ws = PrepareWorkspaceAgentSettingsForWrite(Settings{}, ws)
		ws.GameLastCreation = last
	}
	def := DefaultSettings()
	def.DenovaDir, def.NovaDir = novaDir, novaDir
	globalDir := normalizePath(firstNonEmpty(global.DenovaDir, global.NovaDir, novaDir))
	global.DenovaDir, global.NovaDir = globalDir, globalDir

	eff := Merge(Merge(Merge(def, global), user), ws)
	eff.GameCreationDefaults, eff.GameLastCreation = ws.GameCreationDefaults, ws.GameLastCreation
	inherited := SettingsInheritance{
		User:      withResolvedLabs(Merge(Merge(def, global), ws)),
		Workspace: withResolvedLabs(Merge(Merge(def, global), user)),
	}
	catalogCfg := &Config{
		AgentModels: eff.AgentModels, AgentTools: eff.AgentTools, AgentPrompts: eff.AgentPrompts,
		AgentRuntimes: eff.AgentRuntimes, AgentSkills: eff.AgentSkills, AgentContexts: eff.AgentContexts, CustomAgents: eff.CustomAgents,
	}
	resolvedToolManifests, resolvedContexts := ResolveAgentToolManifestsForGOOS(catalogCfg, runtime.GOOS), ResolveAgentContexts(catalogCfg)
	for _, agent := range eff.CustomAgents {
		if kind := CustomAgentRuntimeKind(agent); kind != "" {
			customCfg := *catalogCfg
			if ApplyCustomAgent(&customCfg, kind, agent.ID) == nil {
				resolvedToolManifests[agent.ID] = ResolveAgentToolManifestForGOOS(ResolveAgentTools(&customCfg, kind), kind, runtime.GOOS)
				resolvedContexts[agent.ID] = ResolveAgentContext(&customCfg, kind)
			}
		}
	}
	backendPort := resolveInt(eff.BackendPort, 7789, 1, 0)
	return LayeredSettings{
		Default: def, Global: global, User: user, Workspace: ws, Inherited: inherited, Effective: eff,
		Paths:          SettingsPaths{DenovaDir: novaDir, NovaDir: novaDir, UserConfig: UserConfigPath(novaDir), WorkspaceConfig: workspaceConfigPath},
		Revisions:      SettingsRevisions{User: userRevision, Workspace: workspaceRevision},
		Access:         SettingsAccess{LocalURL: LocalHTTPURL(backendPort), LANURL: LANHTTPURL(backendPort)},
		Runtime:        SettingsRuntime{GOOS: runtime.GOOS},
		AgentContracts: AgentContractDefinitions(), AgentToolCapabilities: AgentToolCapabilityCatalogForGOOS(runtime.GOOS),
		ResolvedAgentToolManifests: resolvedToolManifests, ResolvedAgentContexts: resolvedContexts,
		ResolvedAgentDefinitions: ResolveAgentDefinitions(eff.CustomAgents),
	}, nil
}

func withResolvedLabs(s Settings) Settings {
	s.Labs = LabSettings{DeveloperMode: boolPtr(ResolveLabs(s.Labs).DeveloperMode)}
	return s
}

var workspaceAgentFieldNames = []string{
	"GameCreationDefaults", "AgentRuntimes", "AgentTools", "AgentPrompts",
	"AgentSkills", "AgentContexts", "GeneralSubAgents", "SubAgents",
	"DefaultImageAgentID", "AgentToolParallelism", "AgentSubAgentParallelism",
}

func PrepareWorkspaceAgentSettingsForWrite(existing, incoming Settings) Settings {
	ev, iv := reflect.ValueOf(&existing).Elem(), reflect.ValueOf(&incoming).Elem()
	for _, name := range workspaceAgentFieldNames {
		ev.FieldByName(name).Set(iv.FieldByName(name))
	}
	return existing
}

func sanitizeEditableSettings(s Settings) Settings {
	s = preserveTerminalCommandRegistryPresence(s)
	s, _ = migrateModelEndpointSettings(s)
	s, _ = migrateImageAPIEndpointSettings(s)
	s.DenovaDir, s.NovaDir, s.RemoteAccessPassword = "", "", ""
	s.RemoteAccessPasswordSet = s.RemoteAccessPasswordHash != ""
	for _, p := range []*string{
		&s.Market.RegistryURL, &s.Market.GitHubToken, &s.RemoteAccessUsername,
		&s.IDEStoryTellerID, &s.IDEImagePresetID, &s.WritingSkillDefault,
		&s.DefaultImageAPIProfileID, &s.ShellEnvironmentShell, &s.AgentBashPath, &s.TerminalShell,
	} {
		*p = strings.TrimSpace(*p)
	}
	s.Language = allowedString(s.Language, "auto", "zh-CN", "en-US")
	s.Theme = allowedString(s.Theme, "system", "dark", "light")
	s.InteractiveStageTheme = allowedString(s.InteractiveStageTheme, "light", "dark")
	s.MotionIntensity = allowedString(s.MotionIntensity, "system", "full", "reduced", "off")
	s.AgentTraceDisplay = allowedString(s.AgentTraceDisplay, "compact", "live")
	s.AgentQuickPrompts = normalizeAgentQuickPrompts(s.AgentQuickPrompts)
	sanitizeSettingsInts(&s)
	if s.AgentApprovalMode != "" {
		s.AgentApprovalMode = NormalizeAgentApprovalMode(s.AgentApprovalMode)
	}
	if s.ShellEnvironmentMode != "" {
		s.ShellEnvironmentMode = normalizeShellEnvironmentMode(s.ShellEnvironmentMode)
	}
	s.TerminalCommands, s.WebAccess = normalizeTerminalCommands(s.TerminalCommands), sanitizeWebAccessSettings(s.WebAccess)
	s.ModelEndpoints, s.ModelProfiles = modelCatalog.SanitizeEndpoints(s.ModelEndpoints), sanitizeModelProfiles(s.ModelProfiles)
	s.ImageAPIEndpoints, s.ImageAPIProfiles = imageAPICatalog.SanitizeEndpoints(s.ImageAPIEndpoints), sanitizeImageAPIProfiles(s.ImageAPIProfiles)
	s.AgentPrompts, s.AgentContexts = sanitizeAgentPromptSettings(s.AgentPrompts), mapAgentSlots(s.AgentContexts, sanitizeAgentContextOverride)
	s.SubAgents, s.CustomAgents = SanitizeSubAgents(s.SubAgents), SanitizeCustomAgents(s.CustomAgents)
	if s.DefaultImageAgentID != nil {
		s.DefaultImageAgentID = stringPtr(NormalizeCustomAgentID(*s.DefaultImageAgentID))
	}
	return s
}

func sanitizeSettingsInts(s *Settings) {
	sv := reflect.ValueOf(s).Elem()
	for _, spec := range configIntSpecs {
		if spec.san == sanNone {
			continue
		}
		f := sv.FieldByName(spec.name)
		p := f.Interface().(*int)
		if p == nil {
			continue
		}
		var next *int
		switch spec.san {
		case sanPosDefault:
			next = intPtr(resolveInt(p, spec.def, 1, spec.max))
		case sanPosNil:
			next = clampIntPtr(p, 1, spec.max)
		case sanNonNegNil:
			next = clampIntPtr(p, 0, 0)
		case sanToolLimit:
			if *p == 0 {
				next = intPtr(spec.def)
			} else if *p > 0 {
				next = p
			}
		case sanPort:
			if *p >= 1 && *p <= 65535 {
				next = p
			}
		}
		if next == nil {
			f.SetZero()
		} else {
			f.Set(reflect.ValueOf(next))
		}
	}
}

func clampIntPtr(v *int, minVal, maxVal int) *int {
	if v == nil || *v < minVal {
		return nil
	}
	if maxVal > 0 && *v > maxVal {
		return intPtr(maxVal)
	}
	return v
}

func resolveInt(v *int, def, minVal, maxVal int) int {
	if v == nil || *v < minVal {
		return def
	}
	if maxVal > 0 && *v > maxVal {
		return maxVal
	}
	return *v
}

func settingsOptionalString(v *string) string {
	if v == nil {
		return ""
	}
	return strings.TrimSpace(*v)
}

func allowedString(v string, valid ...string) string {
	if slices.Contains(valid, v) {
		return v
	}
	return ""
}
