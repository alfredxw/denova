package config

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"denova/internal/revisionfile"
	"denova/internal/style"
	workspacelayout "denova/internal/workspace"

	"github.com/alfredxw/denova/agent/model/providers"
	jsonpatch "github.com/evanphx/json-patch/v5"
	toml "github.com/pelletier/go-toml/v2"
)

const (
	DefaultWritingSkillName          = "novel-lite"
	DefaultAgentToolResultLimitKB    = 128
	DefaultAgentToolParallelism      = 8
	MaxAgentToolParallelism          = 64
	DefaultAgentSubAgentParallelism  = 4
	MaxAgentSubAgentParallelism      = 32
	defaultProjectFileTreeEntryLimit = 100_000
	maxProjectFileTreeEntryLimit     = 1_000_000
	configFilename                   = "config.toml"
)

type SettingsLayer string

const (
	SettingsLayerUser      SettingsLayer = "user"
	SettingsLayerWorkspace SettingsLayer = "workspace"
)

var (
	ErrSettingsRevisionConflict = errors.New("配置已被其他操作更新，请重新加载后再保存")
	ErrInvalidSettingsPatch     = errors.New("invalid settings patch")
	ErrUnsupportedSettingsLayer = errors.New("unsupported settings layer")
	settingsFileOpts            = revisionfile.Options{FileMode: 0o644, DirectoryMode: 0o755}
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

// Settings is the persisted layered configuration model. Pointer fields
// distinguish omitted (inherit parent layer) from explicit zero values.
type Settings struct {
	Decision                        *DecisionSettings            `toml:"decision,omitempty" json:"decision,omitempty"`
	Market                          MarketSettings               `toml:"market,omitempty" json:"market,omitempty"`
	Extensions                      *ExtensionSettings           `toml:"extensions,omitempty" json:"extensions,omitempty"`
	GameCreationDefaults            *GameCreationDefaults        `toml:"game_creation_defaults,omitempty" json:"game_creation_defaults,omitempty"`
	GameLastCreation                *GameCreationPreferences     `toml:"game_last_creation,omitempty" json:"game_last_creation,omitempty"`
	OpenAIAPIKey                    string                       `toml:"openai_api_key,omitempty" json:"openai_api_key,omitempty"`
	OpenAIBaseURL                   string                       `toml:"openai_base_url,omitempty" json:"openai_base_url,omitempty"`
	OpenAIModel                     string                       `toml:"openai_model,omitempty" json:"openai_model,omitempty"`
	OpenAIContextWindowTokens       *int                         `toml:"openai_context_window_tokens,omitempty" json:"openai_context_window_tokens,omitempty"`
	ModelEndpoints                  []ModelEndpointSettings      `toml:"model_endpoints,omitempty" json:"model_endpoints,omitempty"`
	ModelProfiles                   []ModelProfileSettings       `toml:"model_profiles,omitempty" json:"model_profiles,omitempty"`
	Speech                          *SpeechSettings              `toml:"speech,omitempty" json:"speech,omitempty"`
	DefaultImageAPIProfileID        string                       `toml:"default_image_api_profile_id,omitempty" json:"default_image_api_profile_id,omitempty"`
	ImageAPIEndpoints               []ImageAPIEndpointSettings   `toml:"image_api_endpoints,omitempty" json:"image_api_endpoints,omitempty"`
	ImageAPIProfiles                []ImageAPIProfileSettings    `toml:"image_api_profiles,omitempty" json:"image_api_profiles,omitempty"`
	AgentModels                     AgentModelSettings           `toml:"agent_models,omitempty" json:"agent_models,omitempty"`
	AgentRuntimes                   AgentRuntimeSettings         `toml:"agent_runtimes,omitempty" json:"agent_runtimes,omitzero"`
	AgentTools                      AgentToolSettings            `toml:"agent_tools,omitempty" json:"agent_tools,omitempty"`
	AgentPrompts                    AgentPromptSettings          `toml:"agent_prompts,omitempty" json:"agent_prompts,omitempty"`
	AgentSkills                     AgentSkillSettings           `toml:"agent_skills,omitempty" json:"agent_skills,omitempty"`
	AgentContexts                   AgentContextSettings         `toml:"agent_context,omitempty" json:"agent_context,omitempty"`
	GeneralSubAgents                AgentGeneralSubAgentSettings `toml:"general_sub_agents,omitempty" json:"general_sub_agents,omitempty"`
	SubAgents                       []SubAgentConfig             `toml:"sub_agents,omitempty" json:"sub_agents,omitempty"`
	CustomAgents                    []CustomAgentConfig          `toml:"custom_agents,omitempty" json:"custom_agents,omitempty"`
	DefaultImageAgentID             *string                      `toml:"default_image_agent_id,omitempty" json:"default_image_agent_id,omitempty"`
	WebAccess                       WebAccessSettings            `toml:"web_access,omitempty" json:"web_access,omitempty"`
	Labs                            LabSettings                  `toml:"labs,omitempty" json:"labs,omitempty"`
	SkillsDir                       string                       `toml:"skills_dir,omitempty" json:"skills_dir,omitempty"`
	DenovaDir                       string                       `toml:"denova_dir,omitempty" json:"denova_dir,omitempty"`
	NovaDir                         string                       `toml:"nova_dir,omitempty" json:"nova_dir,omitempty"`
	BackendPort                     *int                         `toml:"backend_port,omitempty" json:"backend_port,omitempty"`
	FrontendPort                    *int                         `toml:"frontend_port,omitempty" json:"frontend_port,omitempty"`
	AllowLANAccess                  *bool                        `toml:"allow_lan_access,omitempty" json:"allow_lan_access,omitempty"`
	RemoteAccessUsername            string                       `toml:"remote_access_username,omitempty" json:"remote_access_username,omitempty"`
	RemoteAccessPasswordHash        string                       `toml:"remote_access_password_hash,omitempty" json:"-"`
	RemoteAccessPassword            string                       `toml:"-" json:"remote_access_password,omitempty"`
	RemoteAccessPasswordSet         bool                         `toml:"-" json:"remote_access_password_set,omitempty"`
	AutoSaveEnabled                 *bool                        `toml:"auto_save_enabled,omitempty" json:"auto_save_enabled,omitempty"`
	AutoSaveIntervalMs              *int                         `toml:"auto_save_interval_ms,omitempty" json:"auto_save_interval_ms,omitempty"`
	ChapterFilenameFormat           string                       `toml:"chapter_filename_format,omitempty" json:"chapter_filename_format,omitempty"`
	VolumeDirFormat                 string                       `toml:"volume_dir_format,omitempty" json:"volume_dir_format,omitempty"`
	MaxOpenTabs                     *int                         `toml:"max_open_tabs,omitempty" json:"max_open_tabs,omitempty"`
	ProjectFileTreeEntryLimit       *int                         `toml:"project_file_tree_entry_limit,omitempty" json:"project_file_tree_entry_limit,omitempty"`
	VersionTimedEnabled             *bool                        `toml:"version_timed_enabled,omitempty" json:"version_timed_enabled,omitempty"`
	VersionTimedIntervalMinutes     *int                         `toml:"version_timed_interval_minutes,omitempty" json:"version_timed_interval_minutes,omitempty"`
	UIFontFamily                    string                       `toml:"ui_font_family,omitempty" json:"ui_font_family,omitempty"`
	UIFontSize                      *int                         `toml:"ui_font_size,omitempty" json:"ui_font_size,omitempty"`
	ReadingFontFamily               string                       `toml:"reading_font_family,omitempty" json:"reading_font_family,omitempty"`
	ReadingFontSize                 *int                         `toml:"reading_font_size,omitempty" json:"reading_font_size,omitempty"`
	SourceEditorFontFamily          string                       `toml:"source_editor_font_family,omitempty" json:"source_editor_font_family,omitempty"`
	Language                        string                       `toml:"language,omitempty" json:"language,omitempty"`
	Theme                           string                       `toml:"theme,omitempty" json:"theme,omitempty"`
	MotionIntensity                 string                       `toml:"motion_intensity,omitempty" json:"motion_intensity,omitempty"`
	AgentTraceDisplay               string                       `toml:"agent_trace_display,omitempty" json:"agent_trace_display,omitempty"`
	StatisticsEnabled               *bool                        `toml:"statistics_enabled,omitempty" json:"statistics_enabled,omitempty"`
	UpdateCheckEnabled              *bool                        `toml:"update_check_enabled,omitempty" json:"update_check_enabled,omitempty"`
	UpdateDownloadEnabled           *bool                        `toml:"update_download_enabled,omitempty" json:"update_download_enabled,omitempty"`
	MaxIteration                    *int                         `toml:"max_iteration,omitempty" json:"max_iteration,omitempty"`
	ModelMaxRetries                 *int                         `toml:"model_max_retries,omitempty" json:"model_max_retries,omitempty"`
	AgentIdleTimeoutSeconds         *int                         `toml:"agent_idle_timeout_seconds,omitempty" json:"agent_idle_timeout_seconds,omitempty"`
	AgentToolResultLimitKB          *int                         `toml:"agent_tool_result_limit_kb,omitempty" json:"agent_tool_result_limit_kb,omitempty"`
	AgentToolParallelism            *int                         `toml:"agent_tool_parallelism,omitempty" json:"agent_tool_parallelism,omitempty"`
	AgentSubAgentParallelism        *int                         `toml:"agent_subagent_parallelism,omitempty" json:"agent_subagent_parallelism,omitempty"`
	AgentScriptTimeoutSeconds       *int                         `toml:"agent_script_timeout_seconds,omitempty" json:"agent_script_timeout_seconds,omitempty"`
	AgentApprovalMode               AgentApprovalMode            `toml:"agent_approval_mode,omitempty" json:"agent_approval_mode,omitempty"`
	AgentApprovalRules              []AgentApprovalRule          `toml:"agent_approval_rules,omitempty" json:"agent_approval_rules,omitempty"`
	ShellEnvironmentMode            ShellEnvironmentMode         `toml:"shell_environment_mode,omitempty" json:"shell_environment_mode,omitempty"`
	ShellEnvironmentShell           string                       `toml:"shell_environment_shell,omitempty" json:"shell_environment_shell,omitempty"`
	AgentBashPath                   string                       `toml:"agent_bash_path,omitempty" json:"agent_bash_path,omitempty"`
	LLMInputLogEnabled              *bool                        `toml:"llm_input_log_enabled,omitempty" json:"llm_input_log_enabled,omitempty"`
	TraceCaptureLevel               string                       `toml:"trace_capture_level,omitempty" json:"trace_capture_level,omitempty"`
	TraceExporter                   string                       `toml:"trace_exporter,omitempty" json:"trace_exporter,omitempty"`
	TraceRetentionRuns              *int                         `toml:"trace_retention_runs,omitempty" json:"trace_retention_runs,omitempty"`
	PlanModeDefault                 *bool                        `toml:"plan_mode_default,omitempty" json:"plan_mode_default,omitempty"`
	IDEStoryTellerID                string                       `toml:"ide_story_teller_id,omitempty" json:"ide_story_teller_id,omitempty"`
	IDEImagePresetID                string                       `toml:"ide_image_preset_id,omitempty" json:"ide_image_preset_id,omitempty"`
	WritingSkillDefault             string                       `toml:"writing_skill_default,omitempty" json:"writing_skill_default,omitempty"`
	AgentQuickPrompts               AgentQuickPromptRegistry     `toml:"agent_quick_prompts,omitempty" json:"agent_quick_prompts,omitempty"`
	AgentQuickPromptsInCommands     *bool                        `toml:"agent_quick_prompts_in_commands,omitempty" json:"agent_quick_prompts_in_commands,omitempty"`
	TerminalEnabled                 *bool                        `toml:"terminal_enabled,omitempty" json:"terminal_enabled,omitempty"`
	TerminalShell                   string                       `toml:"terminal_shell,omitempty" json:"terminal_shell,omitempty"`
	TerminalCommands                []TerminalCommandSettings    `toml:"terminal_commands,omitempty" json:"terminal_commands,omitempty"`
	TerminalCommandsConfigured      bool                         `toml:"terminal_commands_configured,omitempty" json:"-"`
	TerminalMaxSessions             *int                         `toml:"terminal_max_sessions,omitempty" json:"terminal_max_sessions,omitempty"`
	TerminalScrollbackKB            *int                         `toml:"terminal_scrollback_kb,omitempty" json:"terminal_scrollback_kb,omitempty"`
	InteractiveStageTheme           string                       `toml:"interactive_stage_theme,omitempty" json:"interactive_stage_theme,omitempty"`
	InteractiveStageFontSize        *int                         `toml:"interactive_stage_font_size,omitempty" json:"interactive_stage_font_size,omitempty"`
	InteractiveStageScrimOpacity    *float64                     `toml:"interactive_stage_scrim_opacity,omitempty" json:"interactive_stage_scrim_opacity,omitempty"`
	InteractiveStageTextOutline     *bool                        `toml:"interactive_stage_text_outline,omitempty" json:"interactive_stage_text_outline,omitempty"`
	InteractiveStageLineHeight      *float64                     `toml:"interactive_stage_line_height,omitempty" json:"interactive_stage_line_height,omitempty"`
	InteractiveStageCharacterLayout string                       `toml:"interactive_stage_character_layout,omitempty" json:"interactive_stage_character_layout,omitempty"`
	InteractiveStageCharacterSize   *float64                     `toml:"interactive_stage_character_size,omitempty" json:"interactive_stage_character_size,omitempty"`
	InteractiveStageTextMaxWidth    *int                         `toml:"interactive_stage_text_max_width,omitempty" json:"interactive_stage_text_max_width,omitempty"`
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

var (
	// san codes: 0=none, 'd'=pos->def/clamp, 'p'=pos->nil/clamp, 'z'=nonNeg->nil, 't'=zero->def/neg->nil, 'P'=port 1..65535
	configIntSpecs = [15]struct {
		name                             string
		def, min, max                    int
		san                              byte
		inDef, inLayer, resetZero, sentl bool
	}{
		{"OpenAIContextWindowTokens", defaultContextWindow, 1, maxContextWindow, 'p', false, false, false, false},
		{"BackendPort", 7789, 1, 0, 'P', true, false, false, false},
		{"FrontendPort", 7788, 1, 0, 'P', true, false, false, false},
		{"MaxIteration", 0, 1, 0, 0, false, true, true, false},
		{"ModelMaxRetries", 5, 1, 0, 0, true, true, false, false},
		{"AgentIdleTimeoutSeconds", 0, 0, 0, 'z', true, true, false, true},
		{"AgentToolResultLimitKB", DefaultAgentToolResultLimitKB, 1, 0, 't', true, true, false, true},
		{"AgentToolParallelism", DefaultAgentToolParallelism, 1, MaxAgentToolParallelism, 'd', true, true, false, true},
		{"AgentSubAgentParallelism", DefaultAgentSubAgentParallelism, 1, MaxAgentSubAgentParallelism, 'd', true, true, false, true},
		{"AgentScriptTimeoutSeconds", 0, 0, 0, 'z', true, false, false, true},
		{"TerminalMaxSessions", 8, 1, 64, 'd', true, false, false, false},
		{"TerminalScrollbackKB", 256, 1, 4096, 'd', true, false, false, false},
		{"ProjectFileTreeEntryLimit", defaultProjectFileTreeEntryLimit, 1, maxProjectFileTreeEntryLimit, 'd', true, false, false, false},
		{"TraceRetentionRuns", 100, 1, 0, 0, true, true, false, false},
		{"VersionTimedIntervalMinutes", 10, 1, 0, 0, true, true, false, false},
	}
	configBoolSpecs = [6]struct {
		name         string
		def, inLayer bool
	}{
		{"AllowLANAccess", false, true}, {"TerminalEnabled", true, false}, {"LLMInputLogEnabled", false, true},
		{"VersionTimedEnabled", true, true}, {"UpdateCheckEnabled", true, false}, {"StatisticsEnabled", true, false},
	}
	workspaceAgentFieldNames = []string{
		"GameCreationDefaults", "AgentRuntimes", "AgentTools", "AgentPrompts", "AgentSkills", "AgentContexts",
		"GeneralSubAgents", "SubAgents", "DefaultImageAgentID", "AgentToolParallelism", "AgentSubAgentParallelism",
	}
	// 's'=skip on refresh, 'e'=fill empty on refresh, 'n'=non-empty only on refresh
	effectiveFieldMode = map[string]byte{
		"OpenAIAPIKey": 's', "Decision": 's', "Market": 's', "ModelProfiles": 's', "ModelEndpoints": 's',
		"OpenAIBaseURL": 'e', "OpenAIModel": 'e', "SkillsDir": 'e', "IDEStoryTellerID": 'e',
		"DefaultImageAPIProfileID": 'n', "Language": 'n', "IDEImagePresetID": 'n', "TraceCaptureLevel": 'n',
		"TraceExporter": 'n', "ChapterFilenameFormat": 'n', "VolumeDirFormat": 'n',
	}
)

func trimStrings(ptrs ...*string) {
	for _, p := range ptrs {
		*p = strings.TrimSpace(*p)
	}
}
func intPtrField(sv reflect.Value, name string) **int {
	return sv.FieldByName(name).Addr().Interface().(**int)
}

func DefaultSettings() Settings {
	s := Settings{
		Market: MarketSettings{RegistryURL: DefaultMarketRegistryURL}, DefaultImageAPIProfileID: DefaultImageAPIProfileID,
		DefaultImageAgentID: new(""), ImageAPIEndpoints: []ImageAPIEndpointSettings{defaultImageAPIEndpoint()},
		ImageAPIProfiles: []ImageAPIProfileSettings{defaultImageAPIProfile()}, SkillsDir: "./skills",
		DenovaDir: "./" + workspacelayout.DataDirName, NovaDir: "./" + workspacelayout.DataDirName,
		AutoSaveEnabled: new(true), AutoSaveIntervalMs: new(1500), MaxOpenTabs: new(5),
		ChapterFilenameFormat: "ch{order:05}-{chapter}-{title}.md", VolumeDirFormat: "v{order:05}-{volume}",
		UIFontFamily: "apple-system", UIFontSize: new(14), ReadingFontFamily: "apple-system", ReadingFontSize: new(18),
		SourceEditorFontFamily: "mono", Language: "auto", Theme: "dark", MotionIntensity: "system", AgentTraceDisplay: "compact",
		UpdateDownloadEnabled: new(false), AgentApprovalMode: AgentApprovalWrite, ShellEnvironmentMode: ShellEnvironmentAuto,
		TerminalCommands: defaultTerminalCommands(), TraceCaptureLevel: "summary", TraceExporter: "local",
		AgentModels: AgentModelSettings{
			IDE: AgentModelOverride{ThinkingLevel: string(providers.ThinkingLevelMedium)}, InteractiveStory: AgentModelOverride{ThinkingLevel: string(providers.ThinkingLevelLow)},
			VersionSummary: AgentModelOverride{ThinkingLevel: string(providers.ThinkingLevelOff)}, ToolAgent: AgentModelOverride{ThinkingLevel: string(providers.ThinkingLevelOff)},
		},
		AgentTools: DefaultAgentToolSettings(), WebAccess: settingsFromWebAccessConfig(DefaultWebAccessConfig()), Labs: LabSettings{DeveloperMode: new(false)},
		AgentContexts: defaultAgentContextSettings(), GeneralSubAgents: AgentGeneralSubAgentSettings{Default: new(false), General: new(true), IDE: new(true)},
		PlanModeDefault: new(false), IDEStoryTellerID: style.DefaultID, IDEImagePresetID: "game-cg", WritingSkillDefault: DefaultWritingSkillName,
		InteractiveStageFontSize: new(16), InteractiveStageLineHeight: new(1.78), InteractiveStageScrimOpacity: new(0.75),
		InteractiveStageTextOutline: new(false), InteractiveStageTextMaxWidth: new(896),
		InteractiveStageCharacterLayout: "center", InteractiveStageCharacterSize: new(0.7),
	}
	sv := reflect.ValueOf(&s).Elem()
	for _, spec := range configIntSpecs {
		if spec.inDef {
			*intPtrField(sv, spec.name) = new(spec.def)
		}
	}
	for _, spec := range configBoolSpecs {
		*sv.FieldByName(spec.name).Addr().Interface().(**bool) = new(spec.def)
	}
	if os.Getenv("DENOVA_UPDATE_ID") != "" && strings.TrimPrefix(os.Getenv("DENOVA_UPDATE_FROM_VERSION"), "v") == "0.5.1" {
		s.BackendPort = new(8080)
	}
	return s
}

func Load() *Config {
	if cfg, _, err := LoadWithProject(startupNovaDir(), "", ""); err == nil && cfg != nil {
		return cfg
	} else {
		slog.ErrorContext(context.Background(), fmt.Sprintf("[config] LoadWithWorkspace failed, falling back to defaults: %v", err))
		d := DefaultSettings()
		return configFromLayered(normalizePath(d.DenovaDir), "", LayeredSettings{Effective: d})
	}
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
	if cfg.Workspace != "" {
		if abs, err := filepath.Abs(cfg.Workspace); err == nil {
			cfg.Workspace = abs
		}
	}
	if cfg.SkillsDir != "" {
		cfg.SkillsDir = normalizePath(cfg.SkillsDir)
	}
	cfg.setDataDir(normalizePath(firstNonEmpty(cfg.DenovaDir, cfg.NovaDir, defaultNovaDir())))
	return cfg
}
func ApplyLayered(cfg *Config, layered LayeredSettings) {
	if cfg == nil {
		return
	}
	ApplyLayer(cfg, layered.User)
	ApplyLayer(cfg, layered.Workspace)
	applyEffectiveToConfig(cfg, layered.Effective, false)
	if cfg.DataDir() == "" && layered.Paths.DenovaDir != "" {
		cfg.setDataDir(layered.Paths.DenovaDir)
	}
	applyModelEnvironment(cfg)
	ApplyImageAPIEnvironment(cfg)
}

func applyEffectiveToConfig(cfg *Config, s Settings, initial bool) {
	cv, sv := reflect.ValueOf(cfg).Elem(), reflect.ValueOf(&s).Elem()
	for i := range cv.NumField() {
		name := cv.Type().Field(i).Name
		sf, mode := sv.FieldByName(name), effectiveFieldMode[name]
		if !sf.IsValid() || sf.Type() != cv.Field(i).Type() || name == "DenovaDir" || name == "NovaDir" || (!initial && mode == 's') ||
			(!initial && ((mode == 'e' && (cv.Field(i).String() != "" || sf.String() == "")) || (mode == 'n' && sf.String() == ""))) {
			continue
		}
		cv.Field(i).Set(sf)
	}
	if len(s.ModelProfiles) > 0 {
		cfg.ModelProfiles = s.ModelProfiles
	}
	if len(s.ModelEndpoints) > 0 {
		cfg.ModelEndpoints = s.ModelEndpoints
	}
	if s.DefaultImageAgentID != nil {
		cfg.DefaultImageAgentID = NormalizeCustomAgentID(*s.DefaultImageAgentID)
	}
	if initial {
		cfg.ShellEnvironmentMode = normalizeShellEnvironmentMode(s.ShellEnvironmentMode)
		cfg.TraceCaptureLevel, cfg.TraceExporter = firstNonEmpty(s.TraceCaptureLevel, "summary"), firstNonEmpty(s.TraceExporter, "local")
	}
	cfg.ImageAPIEndpoints, cfg.ImageAPIProfiles, cfg.TerminalCommands = slices.Clone(s.ImageAPIEndpoints), slices.Clone(s.ImageAPIProfiles), slices.Clone(s.TerminalCommands)
	cfg.WebAccess, cfg.Labs = ResolveWebAccessSettings(s.WebAccess), ResolvedLabs{boolValue(s.Labs.DeveloperMode, false)}
	cfg.AgentApprovalMode, cfg.AgentApprovalRules = NormalizeAgentApprovalMode(s.AgentApprovalMode), NormalizeAgentApprovalRules(s.AgentApprovalRules)
	applyConfigSpecs(cv, sv, initial, false)
}

func ApplyLayer(cfg *Config, s Settings) {
	if cfg == nil {
		return
	}
	for _, e := range [4]struct {
		dst      *string
		src, env string
	}{
		{&cfg.OpenAIAPIKey, s.OpenAIAPIKey, os.Getenv("OPENAI_API_KEY")}, {&cfg.OpenAIBaseURL, s.OpenAIBaseURL, os.Getenv("OPENAI_BASE_URL")},
		{&cfg.OpenAIModel, s.OpenAIModel, os.Getenv("OPENAI_MODEL")}, {&cfg.SkillsDir, s.SkillsDir, envCompat("DENOVA_SKILLS_DIR", "NOVA_SKILLS_DIR")},
	} {
		if e.src != "" && e.env == "" {
			*e.dst = e.src
		}
	}
	cv, sv := reflect.ValueOf(cfg).Elem(), reflect.ValueOf(&s).Elem()
	mergeDomainFields(cv, s)
	ApplyImageAPIEnvironment(cfg)
	if s.DefaultImageAgentID != nil {
		cfg.DefaultImageAgentID = NormalizeCustomAgentID(*s.DefaultImageAgentID)
	}
	for _, name := range [13]string{
		"DefaultImageAPIProfileID", "RemoteAccessUsername", "RemoteAccessPasswordHash", "Language", "IDEStoryTellerID",
		"IDEImagePresetID", "WritingSkillDefault", "ShellEnvironmentShell", "AgentBashPath", "TraceCaptureLevel", "TraceExporter", "ChapterFilenameFormat", "VolumeDirFormat",
	} {
		if v := sv.FieldByName(name).String(); v != "" {
			cv.FieldByName(name).SetString(v)
		}
	}
	applyConfigSpecs(cv, sv, false, true)
}

func Merge(parent, child Settings) Settings {
	parent, child = preserveTerminalCommandRegistryPresence(parent), preserveTerminalCommandRegistryPresence(child)
	out := parent
	dv, sv := reflect.ValueOf(&out).Elem(), reflect.ValueOf(&child).Elem()
	for i := range dv.NumField() {
		f, sf := dv.Type().Field(i), sv.Field(i)
		if f.Name == "DenovaDir" || f.Name == "NovaDir" || f.Name == "RemoteAccessPasswordHash" || f.Name == "RemoteAccessPassword" {
			continue
		}
		if (f.Type == reflect.TypeFor[string]() && sf.String() != "") || ((f.Type == reflect.TypeFor[*int]() || f.Type == reflect.TypeFor[*bool]() || f.Type == reflect.TypeFor[*float64]()) && !sf.IsNil()) {
			dv.Field(i).Set(sf)
		}
	}
	mergeDomainFields(dv, child)
	out.Market.RegistryURL, out.Market.GitHubToken = cmp.Or(child.Market.RegistryURL, out.Market.RegistryURL), cmp.Or(child.Market.GitHubToken, out.Market.GitHubToken)
	out.Decision, out.Speech = cmp.Or(clonePtr(child.Decision), out.Decision), cmp.Or(clonePtr(child.Speech), out.Speech)
	if child.DefaultImageAgentID != nil {
		out.DefaultImageAgentID = new(NormalizeCustomAgentID(*child.DefaultImageAgentID))
	}
	out.WebAccess, out.Labs = mergeWebAccessSettings(out.WebAccess, child.WebAccess), mergePtrStruct(out.Labs, child.Labs)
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
		out.AgentQuickPrompts = make(AgentQuickPromptRegistry, len(child.AgentQuickPrompts))
		for k, v := range child.AgentQuickPrompts {
			out.AgentQuickPrompts[k] = slices.Clone(v)
		}
	}
	return out
}

func mergeDomainFields(dst reflect.Value, s Settings) {
	mergeField(dst, "ModelEndpoints", s.ModelEndpoints, modelCatalog.mergeEndpoints)
	mergeField(dst, "ModelProfiles", s.ModelProfiles, modelCatalog.mergeProfiles)
	mergeField(dst, "ImageAPIEndpoints", s.ImageAPIEndpoints, imageAPICatalog.mergeEndpoints)
	mergeField(dst, "ImageAPIProfiles", s.ImageAPIProfiles, imageAPICatalog.mergeProfiles)
	mergeSlotsField(dst, "AgentModels", s.AgentModels, mergeAgentModelOverride)
	mergeField(dst, "AgentRuntimes", s.AgentRuntimes, mergeAgentRuntimeSettings)
	mergeSlotsField(dst, "AgentTools", s.AgentTools, func(a, b AgentToolOverride) AgentToolOverride { return mergeBoolMap(a, b, nil) })
	mergeSlotsField(dst, "AgentPrompts", s.AgentPrompts, mergeAgentPromptOverride)
	mergeSlotsField(dst, "AgentSkills", s.AgentSkills, func(a, b AgentSkillOverride) AgentSkillOverride { return mergeBoolMap(a, b, strings.TrimSpace) })
	mergeSlotsField(dst, "AgentContexts", s.AgentContexts, mergePtrStruct[AgentContextOverride])
	mergeField(dst, "GeneralSubAgents", s.GeneralSubAgents, mergePtrStruct[AgentGeneralSubAgentSettings])
	mergeField(dst, "SubAgents", s.SubAgents, mergeSubAgents)
	mergeField(dst, "CustomAgents", s.CustomAgents, mergeCustomAgents)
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
func mergeSlotsField[T any](dst reflect.Value, name string, src AgentKindSlots[T], fn func(T, T) T) {
	mergeField(dst, name, src, func(p, c AgentKindSlots[T]) AgentKindSlots[T] { return mergeAgentSlots(p, c, fn) })
}

func applyConfigSpecs(cv, sv reflect.Value, initial, layerOnly bool) {
	for _, spec := range configIntSpecs {
		if !layerOnly || spec.inLayer {
			if p := *intPtrField(sv, spec.name); initial || p != nil || (!layerOnly && spec.resetZero) {
				cv.FieldByName(spec.name).SetInt(int64(resolveInt(p, spec.def, spec.min, spec.max)))
			}
		}
	}
	for _, spec := range configBoolSpecs {
		if !layerOnly || spec.inLayer {
			if p := *sv.FieldByName(spec.name).Addr().Interface().(**bool); initial || p != nil {
				cv.FieldByName(spec.name).SetBool(boolValue(p, spec.def))
			}
		}
	}
}

func LoadLayeredWithStartupConfigAt(novaDir, workspace, projectConfigPath string) (LayeredSettings, error) {
	novaDir = normalizePath(firstNonEmpty(novaDir, startupNovaDir()))
	global := settingsFromConfig(loadGlobalConfig())
	global.DenovaDir, global.NovaDir = novaDir, novaDir
	return LoadLayeredWithGlobalAt(novaDir, workspace, projectConfigPath, global)
}

func LoadLayeredWithGlobalAt(novaDir, workspace, projectConfigPath string, global Settings) (LayeredSettings, error) {
	novaDir = normalizePath(firstNonEmpty(novaDir, defaultNovaDir()))
	sanitizeSettingsInts(&global)
	user, userRevision, err := loadUserSettingsWithProfilesAndRevision(novaDir)
	if err != nil {
		return LayeredSettings{}, err
	}
	ws, workspaceRevision, workspaceConfigPath := Settings{}, "", firstNonEmpty(projectConfigPath, WorkspaceConfigPath(workspace))
	if workspace != "" {
		if ws, workspaceRevision, err = readSettingsFileWithRevision(workspaceConfigPath); err != nil {
			return LayeredSettings{}, err
		}
		last := ws.GameLastCreation
		ws = PrepareWorkspaceAgentSettingsForWrite(Settings{}, ws)
		ws.GameLastCreation = last
	}
	def, globalDir := DefaultSettings(), normalizePath(firstNonEmpty(global.DenovaDir, global.NovaDir, novaDir))
	def.DenovaDir, def.NovaDir, global.DenovaDir, global.NovaDir = novaDir, novaDir, globalDir, globalDir
	eff := Merge(Merge(Merge(def, global), user), ws)
	eff.GameCreationDefaults, eff.GameLastCreation = ws.GameCreationDefaults, ws.GameLastCreation
	withLabs := func(s Settings) Settings { s.Labs = LabSettings{new(boolValue(s.Labs.DeveloperMode, false))}; return s }

	catalogCfg := copyStruct[Config](eff)
	limit, manifests, contexts := resolveInt(eff.AgentToolResultLimitKB, DefaultAgentToolResultLimitKB, 1, 0)*1024, make(map[string][]ResolvedAgentToolCapability, len(agentKindRegistry)), make(map[string]ResolvedAgentContextSettings, len(agentKindRegistry))
	for _, d := range agentKindRegistry {
		manifests[d.Kind], contexts[d.Kind] = ResolveAgentToolManifestForGOOS(ResolveAgentTools(&catalogCfg, d.Kind), d.Kind, runtime.GOOS, limit), ResolveAgentContext(&catalogCfg, d.Kind)
	}
	for _, agent := range eff.CustomAgents {
		if kind, customCfg := CustomAgentRuntimeKind(agent), catalogCfg; kind != "" && ApplyCustomAgent(&customCfg, kind, agent.ID) == nil {
			manifests[agent.ID], contexts[agent.ID] = ResolveAgentToolManifestForGOOS(ResolveAgentTools(&customCfg, kind), kind, runtime.GOOS), ResolveAgentContext(&customCfg, kind)
		}
	}
	port := resolveInt(eff.BackendPort, 7789, 1, 0)
	return LayeredSettings{
		Default: def, Global: global, User: user, Workspace: ws, Effective: eff,
		Inherited:      SettingsInheritance{withLabs(Merge(Merge(def, global), ws)), withLabs(Merge(Merge(def, global), user))},
		Paths:          SettingsPaths{novaDir, novaDir, UserConfigPath(novaDir), workspaceConfigPath},
		Revisions:      SettingsRevisions{userRevision, workspaceRevision},
		Access:         SettingsAccess{LocalHTTPURL(port), LANHTTPURL(port)},
		Runtime:        SettingsRuntime{GOOS: runtime.GOOS},
		AgentContracts: AgentContractDefinitions(), AgentToolCapabilities: AgentToolCapabilityCatalogForGOOS(runtime.GOOS),
		ResolvedAgentToolManifests: manifests, ResolvedAgentContexts: contexts, ResolvedAgentDefinitions: resolveAgentDefinitions(eff.CustomAgents),
	}, nil
}

func startupNovaDir() string {
	g := loadGlobalConfig()
	return normalizePath(firstNonEmpty(envCompat("DENOVA_DIR", "NOVA_DIR"), g.DenovaDir, g.NovaDir, defaultNovaDir()))
}
func loadGlobalConfig() *Config {
	cfg := &Config{}
	cv := reflect.ValueOf(cfg).Elem()
	for _, spec := range configIntSpecs {
		if spec.sentl {
			cv.FieldByName(spec.name).SetInt(-1)
		}
	}
	candidates := []string{configFilename}
	if exe, err := os.Executable(); err == nil {
		candidates = append(candidates, filepath.Join(filepath.Dir(exe), configFilename))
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
	s, dir := copyStruct[Settings](*cfg), firstNonEmpty(cfg.DenovaDir, cfg.NovaDir)
	s.DenovaDir, s.NovaDir, s.DefaultImageAgentID = dir, dir, new(cfg.DefaultImageAgentID)
	s.WebAccess, s.Labs = settingsFromWebAccessConfig(cfg.WebAccess), LabSettings{new(cfg.Labs.DeveloperMode)}
	s.AllowLANAccess, s.TerminalCommands, s.AgentApprovalRules = &cfg.AllowLANAccess, slices.Clone(cfg.TerminalCommands), NormalizeAgentApprovalRules(cfg.AgentApprovalRules)
	if cfg.LLMInputLogEnabled {
		s.LLMInputLogEnabled = &cfg.LLMInputLogEnabled
	}
	sv, cv := reflect.ValueOf(&s).Elem(), reflect.ValueOf(cfg).Elem()
	for _, spec := range configIntSpecs {
		if v := int(cv.FieldByName(spec.name).Int()); (spec.sentl && v >= 0) || (!spec.sentl && v > 0) {
			*intPtrField(sv, spec.name) = new(v)
		}
	}
	s, _ = migrateAndSanitizeCatalogs(s)
	return preserveTerminalCommandRegistryPresence(s)
}

func overrideFromEnv(cfg *Config) {
	applyModelEnvironment(cfg)
	ApplyImageAPIEnvironment(cfg)
	cfg.SkillsDir, cfg.Workspace = cmp.Or(envCompat("DENOVA_SKILLS_DIR", "NOVA_SKILLS_DIR"), cfg.SkillsDir), cmp.Or(envCompat("DENOVA_WORKSPACE", "NOVA_WORKSPACE"), cfg.Workspace)
	if v := envCompat("DENOVA_DIR", "NOVA_DIR"); v != "" {
		cfg.setDataDir(v)
	}
	if port, err := strconv.Atoi(envCompat("DENOVA_BACKEND_PORT", "NOVA_BACKEND_PORT")); err == nil && port >= 1 && port <= 65535 {
		cfg.BackendPort = port
	}
	if port, err := strconv.Atoi(envCompat("DENOVA_FRONTEND_PORT", "NOVA_FRONTEND_PORT")); err == nil && port >= 1 && port <= 65535 {
		cfg.FrontendPort = port
	}
	if limit, err := strconv.Atoi(strings.TrimSpace(os.Getenv("DENOVA_PROJECT_FILE_TREE_ENTRY_LIMIT"))); err == nil {
		cfg.ProjectFileTreeEntryLimit = resolveInt(&limit, defaultProjectFileTreeEntryLimit, 1, maxProjectFileTreeEntryLimit)
	}
	if seconds, err := strconv.Atoi(envCompat("DENOVA_AGENT_IDLE_TIMEOUT_SECONDS", "NOVA_AGENT_IDLE_TIMEOUT_SECONDS")); err == nil && seconds >= 0 {
		cfg.AgentIdleTimeoutSeconds = seconds
	}
	cfg.WebAccess.SearXNGBaseURL = cmp.Or(strings.TrimRight(strings.TrimSpace(os.Getenv("DENOVA_SEARXNG_BASE_URL")), "/"), cfg.WebAccess.SearXNGBaseURL)
}

func (cfg *Config) RemoteAccessConfig() RemoteAccessConfig {
	if cfg == nil {
		return RemoteAccessConfig{}
	}
	return RemoteAccessConfig{cfg.DataDir(), cfg.AllowLANAccess, cfg.RemoteAccessUsername, cfg.RemoteAccessPasswordHash}
}
func (cfg *Config) DataDir() string {
	if cfg == nil {
		return ""
	}
	return firstNonEmpty(cfg.DenovaDir, cfg.NovaDir)
}
func (cfg *Config) setDataDir(dir string) {
	if cfg != nil {
		dir = strings.TrimSpace(dir)
		cfg.DenovaDir, cfg.NovaDir = dir, dir
	}
}

func ReadSettingsFile(path string) (Settings, error) {
	s, _, err := readSettingsFileWithRevision(path)
	return s, err
}
func WriteSettingsFile(path string, s Settings) error {
	return WriteSettingsFileIfRevision(path, s, "")
}

func readSettingsFileWithRevision(path string) (Settings, string, error) {
	snap, err := revisionfile.Read(context.Background(), path)
	if err != nil {
		return Settings{}, "", fmt.Errorf("read %s: %w", path, err)
	}
	if !snap.Exists {
		return Settings{}, revisionfile.MissingRevision, nil
	}
	settings, migrated, err := decodeSettingsFile(path, snap.Content)
	if err != nil {
		return Settings{}, "", fmt.Errorf("read %s: %w", path, err)
	}
	if migrated {
		if rev, err := mutateSettingsDocument(path, "", nil, "[config] migrated legacy settings"); err == nil {
			return settings, rev, nil
		} else {
			slog.WarnContext(context.Background(), "[config] could not persist migrated settings; using in-memory view", "path", path, "error", err)
		}
	}
	return settings, snap.Revision, nil
}
func decodeSettingsFile(path string, data []byte) (s Settings, migrated bool, err error) {
	if err = toml.Unmarshal(data, &s); err != nil {
		return s, false, fmt.Errorf("parse %s: %w", path, err)
	}
	if err = validateSettingsRuntimes(s); err != nil {
		return s, false, fmt.Errorf("validate settings %s: %w", path, err)
	}
	s, migrated = sanitizeAndMigrateSettings(s)
	return s, migrated, nil
}
func encodeSettings(s Settings) ([]byte, error) {
	if err := validateSettingsRuntimes(s); err != nil {
		return nil, err
	}
	clean, _ := sanitizeAndMigrateSettings(s)
	return toml.Marshal(clean)
}
func WriteSettingsFileIfRevision(path string, s Settings, expectedRevision string) error {
	data, err := encodeSettings(s)
	if err != nil {
		return err
	}
	if _, err = revisionfile.ReplaceIfRevision(context.Background(), path, expectedRevision, data, settingsFileOpts); errors.Is(err, revisionfile.ErrRevisionConflict) {
		return ErrSettingsRevisionConflict
	} else if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}
func MutateSettingsFile(path, expectedRevision string, mutate func(Settings) (Settings, error)) (string, error) {
	if mutate == nil {
		return "", errors.New("settings mutator is nil")
	}
	return mutateSettingsDocument(path, expectedRevision, mutate, "[config] migrated legacy settings during mutation")
}
func mutateSettingsDocument(path, expectedRevision string, mutate func(Settings) (Settings, error), logMsg string) (string, error) {
	var backupPath string
	result, err := revisionfile.Mutate(context.Background(), path, settingsFileOpts, func(snap revisionfile.Snapshot) ([]byte, error) {
		if expectedRevision != "" && snap.Revision != expectedRevision {
			return nil, ErrSettingsRevisionConflict
		}
		current, migrated, err := Settings{}, false, error(nil)
		if snap.Exists {
			if current, migrated, err = decodeSettingsFile(path, snap.Content); err != nil {
				return nil, err
			}
		}
		if mutate == nil && !migrated {
			return snap.Content, nil
		}
		if mutate != nil {
			if current, err = mutate(current); err != nil {
				return nil, err
			}
		}
		if migrated {
			sum := sha256.Sum256(snap.Content)
			bp := fmt.Sprintf("%s.pre-settings-migration-%x.bak", path, sum[:6])
			if _, bErr := revisionfile.ReplaceIfRevision(context.Background(), bp, revisionfile.MissingRevision, snap.Content, revisionfile.Options{FileMode: snap.Mode.Perm(), DirectoryMode: 0o755}); bErr != nil {
				if !errors.Is(bErr, revisionfile.ErrRevisionConflict) {
					return nil, fmt.Errorf("back up legacy settings to %s: %w", bp, bErr)
				}
				if existing, rErr := revisionfile.Read(context.Background(), bp); rErr != nil || !existing.Exists || !bytes.Equal(existing.Content, snap.Content) {
					return nil, fmt.Errorf("verify legacy settings backup %s: %v", bp, rErr)
				}
			}
			backupPath = bp
		}
		return encodeSettings(current)
	})
	if err == nil && backupPath != "" {
		slog.InfoContext(context.Background(), logMsg, "path", path, "backup_path", backupPath)
	}
	return result.Revision, err
}

func UserConfigPath(novaDir string) string {
	return filepath.Join(firstNonEmpty(novaDir, normalizePath(defaultNovaDir())), configFilename)
}
func WorkspaceConfigPath(workspace string) string {
	return workspacelayout.Path(workspace, configFilename)
}
func ProjectConfigPath(projectStoreRoot string) string {
	if projectStoreRoot = strings.TrimSpace(projectStoreRoot); projectStoreRoot == "" {
		return ""
	}
	return filepath.Join(projectStoreRoot, configFilename)
}

func PrepareWorkspaceAgentSettingsForWrite(existing, incoming Settings) Settings {
	ev, iv := reflect.ValueOf(&existing).Elem(), reflect.ValueOf(&incoming).Elem()
	for _, name := range workspaceAgentFieldNames {
		ev.FieldByName(name).Set(iv.FieldByName(name))
	}
	return existing
}
func PrepareUserSettingsForWrite(existing, incoming Settings) (Settings, error) {
	if incoming.GameCreationDefaults != nil || incoming.GameLastCreation != nil {
		return Settings{}, errors.New("game creation defaults belong to a Project")
	}
	out := preserveTerminalCommandRegistryPresence(incoming)
	out.AgentQuickPrompts, out.AgentApprovalRules, out.RemoteAccessUsername = normalizeAgentQuickPrompts(out.AgentQuickPrompts), NormalizeAgentApprovalRules(out.AgentApprovalRules), strings.TrimSpace(out.RemoteAccessUsername)
	if err := cmp.Or(validateSettingsCheckpointGuidance(out), ValidateAgentApprovalRules(out.AgentApprovalRules), validateTerminalCommands(out.TerminalCommands), validateAgentQuickPrompts(out.AgentQuickPrompts)); err != nil {
		return Settings{}, err
	}
	if out.RemoteAccessPassword != "" {
		hash, err := HashRemoteAccessPassword(out.RemoteAccessPassword)
		if err != nil {
			return Settings{}, err
		}
		out.RemoteAccessPasswordHash = hash
	} else {
		out.RemoteAccessPasswordHash = cmp.Or(out.RemoteAccessPasswordHash, existing.RemoteAccessPasswordHash)
	}
	out.RemoteAccessPassword, out.RemoteAccessPasswordSet = "", out.RemoteAccessPasswordHash != ""
	if boolValue(out.AllowLANAccess, false) {
		switch {
		case out.RemoteAccessUsername == "":
			return Settings{}, ErrRemoteAccessUsernameRequired
		case out.RemoteAccessPasswordHash == "":
			return Settings{}, ErrRemoteAccessPasswordRequired
		}
	}
	return out, nil
}
func ParseSettingsLayer(value string) (SettingsLayer, error) {
	if layer := SettingsLayer(strings.ToLower(strings.TrimSpace(value))); layer == SettingsLayerUser || layer == SettingsLayerWorkspace {
		return layer, nil
	}
	return "", fmt.Errorf("%w: %q", ErrUnsupportedSettingsLayer, value)
}

func ApplySettingsMergePatch(existing Settings, changes json.RawMessage) (next Settings, err error) {
	patch, err := decodeStrictSettingsJSON(changes, true)
	if err != nil {
		return next, err
	}
	document, err := json.Marshal(existing)
	if err != nil {
		return next, fmt.Errorf("encode current settings: %w", err)
	}
	merged, err := jsonpatch.MergePatch(document, changes)
	if err != nil {
		return next, fmt.Errorf("%w: %v", ErrInvalidSettingsPatch, err)
	}
	if next, err = decodeStrictSettingsJSON(merged, false); err != nil {
		return next, err
	}
	if patch.GameCreationDefaults != nil && patch.GameCreationDefaults.DefaultBackground != nil {
		next.GameCreationDefaults.DefaultBackground = clonePtr(patch.GameCreationDefaults.DefaultBackground)
	}
	for i, ps := range patch.AgentRuntimes.slots() {
		if ns := next.AgentRuntimes.slots()[i]; *ps != nil && *ns != nil {
			p := **ps
			p.Selected = ""
			**ns = *mergeRuntimePreferences(*ns, &p)
		}
	}
	if err = cmp.Or(validateSettingsRuntimes(next), validateSettingsCheckpointGuidance(next), next.GameCreationDefaults.Validate(), next.WebAccess.Validate()); err != nil {
		return Settings{}, fmt.Errorf("%w: %v", ErrInvalidSettingsPatch, err)
	}
	if err = next.Market.Validate(); err != nil {
		return Settings{}, err
	}
	if patch.Speech != nil && !ValidSpeechProvider(patch.Speech.Provider) {
		return Settings{}, fmt.Errorf("%w: invalid speech provider", ErrInvalidSettingsPatch)
	}
	switch {
	case !slices.Contains([]string{"", "light", "dark"}, next.InteractiveStageTheme):
		return Settings{}, fmt.Errorf("%w: invalid stage theme %q", ErrInvalidSettingsPatch, next.InteractiveStageTheme)
	case !slices.Contains([]string{"", "center", "left", "right", "sides"}, next.InteractiveStageCharacterLayout):
		return Settings{}, fmt.Errorf("%w: invalid stage character layout %q", ErrInvalidSettingsPatch, next.InteractiveStageCharacterLayout)
	case next.InteractiveStageCharacterSize != nil && (*next.InteractiveStageCharacterSize < 0.4 || *next.InteractiveStageCharacterSize > 1):
		return Settings{}, fmt.Errorf("%w: stage character size must be between 0.4 and 1", ErrInvalidSettingsPatch)
	}
	return next, nil
}
func ValidateWorkspaceSettingsPatch(changes json.RawMessage) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(changes, &fields); err != nil || fields == nil {
		return fmt.Errorf("%w: changes must be a JSON object", ErrInvalidSettingsPatch)
	}
	st, allowed := reflect.TypeFor[Settings](), make([]string, len(workspaceAgentFieldNames))
	for i, name := range workspaceAgentFieldNames {
		f, _ := st.FieldByName(name)
		allowed[i], _, _ = strings.Cut(f.Tag.Get("json"), ",")
	}
	for field := range fields {
		if !slices.Contains(allowed, field) {
			return fmt.Errorf("%w: field %q is not workspace-scoped", ErrInvalidSettingsPatch, field)
		}
	}
	return nil
}
func decodeStrictSettingsJSON(data []byte, requireObject bool) (out Settings, err error) {
	if requireObject {
		if data = bytes.TrimSpace(data); len(data) == 0 || data[0] != '{' {
			return out, fmt.Errorf("%w: changes must be a JSON object", ErrInvalidSettingsPatch)
		}
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err = dec.Decode(&out); err != nil {
		return Settings{}, fmt.Errorf("%w: %v", ErrInvalidSettingsPatch, err)
	}
	var extra any
	if err = dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return Settings{}, fmt.Errorf("%w: unexpected trailing JSON value", ErrInvalidSettingsPatch)
	}
	return out, nil
}

func sanitizeEditableSettings(s Settings) Settings {
	clean, _ := sanitizeAndMigrateSettings(s)
	return clean
}
func migrateAndSanitizeCatalogs(s Settings) (Settings, bool) {
	var m1, m2 bool
	s, m1 = migrateModelEndpointSettings(s)
	s, m2 = migrateImageAPIEndpointSettings(s)
	s.ModelEndpoints, s.ModelProfiles = modelCatalog.sanitizeEndpoints(s.ModelEndpoints), sanitizeModelProfiles(s.ModelProfiles)
	s.ImageAPIEndpoints, s.ImageAPIProfiles = imageAPICatalog.sanitizeEndpoints(s.ImageAPIEndpoints), sanitizeImageAPIProfiles(s.ImageAPIProfiles)
	return s, m1 || m2
}
func sanitizeAndMigrateSettings(s Settings) (Settings, bool) {
	s, migrated := migrateAndSanitizeCatalogs(preserveTerminalCommandRegistryPresence(s))
	s.DenovaDir, s.NovaDir, s.RemoteAccessPassword, s.RemoteAccessPasswordSet = "", "", "", s.RemoteAccessPasswordHash != ""
	trimStrings(&s.Market.RegistryURL, &s.Market.GitHubToken, &s.RemoteAccessUsername, &s.IDEStoryTellerID, &s.IDEImagePresetID,
		&s.WritingSkillDefault, &s.DefaultImageAPIProfileID, &s.ShellEnvironmentShell, &s.AgentBashPath, &s.TerminalShell)
	s.Language, s.Theme = allowedString(s.Language, "auto", "zh-CN", "en-US"), allowedString(s.Theme, "system", "dark", "light")
	s.InteractiveStageTheme, s.MotionIntensity, s.AgentTraceDisplay =
		allowedString(s.InteractiveStageTheme, "light", "dark"), allowedString(s.MotionIntensity, "system", "full", "reduced", "off"), allowedString(s.AgentTraceDisplay, "compact", "live")
	s.AgentQuickPrompts, s.TerminalCommands, s.WebAccess = normalizeAgentQuickPrompts(s.AgentQuickPrompts), normalizeTerminalCommands(s.TerminalCommands), sanitizeWebAccessSettings(s.WebAccess)
	sanitizeSettingsInts(&s)
	if s.AgentApprovalMode != "" {
		s.AgentApprovalMode = NormalizeAgentApprovalMode(s.AgentApprovalMode)
	}
	if s.ShellEnvironmentMode != "" {
		s.ShellEnvironmentMode = normalizeShellEnvironmentMode(s.ShellEnvironmentMode)
	}
	for _, p := range s.AgentPrompts.allPtrs() {
		if strings.TrimSpace(p.FlowPrompt) == "" {
			p.FlowPrompt = ""
		}
		if strings.TrimSpace(p.SystemPrompt) == "" {
			p.SystemPrompt = ""
		}
	}
	for _, p := range s.AgentContexts.allPtrs() {
		*p = sanitizeAgentContextOverride(*p)
	}
	s.SubAgents, s.CustomAgents = SanitizeSubAgents(s.SubAgents), SanitizeCustomAgents(s.CustomAgents)
	if s.DefaultImageAgentID != nil {
		s.DefaultImageAgentID = new(NormalizeCustomAgentID(*s.DefaultImageAgentID))
	}
	if s.Speech != nil {
		speech := NormalizeSpeechSettings(*s.Speech)
		s.Speech = &speech
	}
	return s, migrated
}
func sanitizeSettingsInts(s *Settings) {
	sv := reflect.ValueOf(s).Elem()
	for _, spec := range configIntSpecs {
		fp := intPtrField(sv, spec.name)
		p := *fp
		if spec.san == 0 || p == nil {
			continue
		}
		switch spec.san {
		case 'd':
			*fp = new(resolveInt(p, spec.def, 1, spec.max))
		case 'p', 'z':
			*fp = clampIntPtr(p, spec.min, spec.max)
		case 't':
			if *p == 0 {
				*fp = new(spec.def)
			} else {
				*fp = clampIntPtr(p, 1, 0)
			}
		case 'P':
			if *p < 1 || *p > 65535 {
				*fp = nil
			}
		}
	}
}

func clampIntPtr(v *int, minVal, maxVal int) *int {
	if v == nil || *v < minVal {
		return nil
	}
	if maxVal > 0 && *v > maxVal {
		return new(maxVal)
	}
	return v
}
func resolveInt(v *int, def, minVal, maxVal int) int {
	if c := clampIntPtr(v, minVal, maxVal); c != nil {
		return *c
	}
	return def
}
func allowedString(v string, valid ...string) string {
	if slices.Contains(valid, v) {
		return v
	}
	return ""
}
func defaultNovaDir() string {
	if info, err := os.Stat(workspacelayout.LegacyDataDirName); err == nil && info.IsDir() {
		if cur, err := os.Stat(workspacelayout.DataDirName); err != nil || !cur.IsDir() {
			return "./" + workspacelayout.LegacyDataDirName
		}
	}
	return "./" + workspacelayout.DataDirName
}
func envCompat(current, legacy string) string { return cmp.Or(os.Getenv(current), os.Getenv(legacy)) }
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}
func normalizePath(path string) string {
	if path == "~" || strings.HasPrefix(path, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			path = filepath.Join(home, strings.TrimPrefix(strings.TrimPrefix(path, "~"), "/"))
		}
	}
	if abs, err := filepath.Abs(path); err == nil {
		return abs
	}
	return path
}
