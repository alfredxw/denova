package config

import (
	"fmt"
	"reflect"
	"strings"
	"unicode/utf8"
)

const (
	AgentToolFilesystemRead  = "filesystem_read"
	AgentToolWorkspaceWrite  = "workspace_write"
	AgentToolShell           = "shell"
	AgentToolWebSearch       = "web_search"
	AgentToolWebFetch        = "web_fetch"
	AgentToolBrowser         = "browser"
	AgentToolAsk             = "ask"
	AgentToolTodo            = "todo"
	AgentToolSkills          = "skills"
	AgentToolDelegation      = "delegation"
	AgentToolScript          = "script"
	AgentToolTrajectory      = "trajectory"
	AgentToolConfigRead      = "config_read"
	AgentToolConfigApply     = "config_apply"
	AgentToolEventRead       = "event_read"
	AgentToolLoreRead        = "lore_read"
	AgentToolLoreWrite       = "lore_write"
	AgentToolImageGeneration = "image_generation"
)

type AgentToolSettings = AgentKindSlots[AgentToolOverride]
type AgentToolOverride map[string]bool
type ResolvedAgentToolSettings map[string]bool

func (settings ResolvedAgentToolSettings) Allows(capability string) bool {
	return AgentToolAllowed(settings, capability)
}

func DefaultAgentToolSettings() AgentToolSettings {
	set := func(val bool, caps ...string) AgentToolOverride {
		m := make(AgentToolOverride, len(caps))
		for _, c := range caps {
			m[c] = val
		}
		return m
	}
	defaults := set(true, AgentToolFilesystemRead, AgentToolWorkspaceWrite, AgentToolShell, AgentToolWebSearch, AgentToolWebFetch,
		AgentToolBrowser, AgentToolAsk, AgentToolSkills, AgentToolDelegation, AgentToolScript, AgentToolLoreRead, AgentToolLoreWrite)
	for _, off := range []string{AgentToolConfigRead, AgentToolTodo, AgentToolConfigApply, AgentToolEventRead, AgentToolImageGeneration} {
		defaults[off] = false
	}
	noTools := func() AgentToolOverride {
		m := make(AgentToolOverride, len(agentToolCapabilities))
		for _, cap := range agentToolCapabilities {
			m[cap.Source] = false
		}
		return m
	}
	return AgentToolSettings{
		Default: defaults, General: set(true, AgentToolConfigRead, AgentToolConfigApply, AgentToolTrajectory),
		IDE: set(true, AgentToolConfigRead, AgentToolConfigApply, AgentToolImageGeneration),
		InteractiveStory: set(false, AgentToolWorkspaceWrite, AgentToolShell, AgentToolWebSearch, AgentToolWebFetch, AgentToolBrowser, AgentToolAsk,
			AgentToolDelegation, AgentToolScript, AgentToolTrajectory, AgentToolLoreWrite, AgentToolImageGeneration, AgentToolConfigRead, AgentToolConfigApply),
		VersionSummary: noTools(), ToolAgent: noTools(),
		Image: mergeBoolMap(noTools(), set(true, AgentToolSkills, AgentToolImageGeneration), nil),
	}
}

func MergeAgentToolSettings(parent, child AgentToolSettings) AgentToolSettings {
	return mergeAgentSlots(parent, child, func(p, c AgentToolOverride) AgentToolOverride { return mergeBoolMap(p, c, nil) })
}

func ResolveAgentTools(cfg *Config, agentKind string) ResolvedAgentToolSettings {
	settings := DefaultAgentToolSettings()
	if cfg != nil {
		settings = MergeAgentToolSettings(settings, cfg.AgentTools)
	}
	override := mergeBoolMap(settings.Default, settings.activeSlot(agentKind), nil)
	def, registered := LookupAgentKind(agentKind)
	ceiling := make(map[string]struct{}, len(def.ToolCapabilities))
	if registered {
		for _, c := range def.ToolCapabilities {
			ceiling[c] = struct{}{}
		}
	}
	resolved := make(ResolvedAgentToolSettings, len(agentToolCapabilities))
	for _, cap := range agentToolCapabilities {
		resolved[cap.Source] = hasKey(ceiling, cap.Source) && override[cap.Source]
	}
	return resolved
}

type AgentPromptSettings = AgentKindSlots[AgentPromptOverride]

type AgentPromptOverride struct {
	FlowPrompt   string `toml:"flow_prompt,omitempty" json:"flow_prompt,omitempty"`
	SystemPrompt string `toml:"system_prompt,omitempty" json:"system_prompt,omitempty"`
}

type AgentPromptSourceSettings = AgentKindSlots[AgentPromptSourceList]

type AgentPromptSourceList struct {
	Sources []AgentPromptSource `json:"sources,omitempty"`
}

type AgentPromptSource struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Source   string `json:"source"`
	Content  string `json:"content"`
	Editable bool   `json:"editable,omitempty"`
	Field    string `json:"field,omitempty"`
}

type AgentPromptBlockSettings = AgentKindSlots[AgentPromptBlocks]

type AgentPromptBlocks struct {
	RuntimeContract      string `json:"runtime_contract,omitempty"`
	OutputProtocol       string `json:"output_protocol,omitempty"`
	EditableSystemPrompt string `json:"editable_system_prompt,omitempty"`
}

type ResolvedAgentPromptSettings struct {
	FlowPrompt   string `json:"flow_prompt"`
	SystemPrompt string `json:"system_prompt"`
}

func MergeAgentPromptSettings(parent, child AgentPromptSettings) AgentPromptSettings {
	return mergeAgentSlots(parent, child, mergeAgentPromptOverride)
}

func ResolveAgentPrompt(cfg *Config, agentKind string) ResolvedAgentPromptSettings {
	if cfg == nil {
		return ResolvedAgentPromptSettings{}
	}
	o := mergeAgentPromptOverride(cfg.AgentPrompts.Default, cfg.AgentPrompts.activeSlot(agentKind))
	return ResolvedAgentPromptSettings{FlowPrompt: strings.TrimSpace(o.FlowPrompt), SystemPrompt: strings.TrimSpace(o.SystemPrompt)}
}

func mergeAgentPromptOverride(parent, child AgentPromptOverride) AgentPromptOverride {
	if strings.TrimSpace(child.FlowPrompt) != "" {
		parent.FlowPrompt = child.FlowPrompt
	}
	if strings.TrimSpace(child.SystemPrompt) != "" {
		parent.SystemPrompt = child.SystemPrompt
	}
	return parent
}

func sanitizeAgentPromptSettings(settings AgentPromptSettings) AgentPromptSettings {
	return mapAgentSlots(settings, func(o AgentPromptOverride) AgentPromptOverride {
		if strings.TrimSpace(o.FlowPrompt) == "" {
			o.FlowPrompt = ""
		}
		if strings.TrimSpace(o.SystemPrompt) == "" {
			o.SystemPrompt = ""
		}
		return o
	})
}

type AgentSkillSettings = AgentKindSlots[AgentSkillOverride]
type AgentSkillOverride map[string]bool

func MergeAgentSkillSettings(parent, child AgentSkillSettings) AgentSkillSettings {
	return mergeAgentSlots(parent, child, func(p, c AgentSkillOverride) AgentSkillOverride { return mergeBoolMap(p, c, strings.TrimSpace) })
}

func ResolveAgentSkillOverrides(cfg *Config, agentKind string) map[string]bool {
	var s AgentSkillSettings
	if cfg != nil {
		s = cfg.AgentSkills
	}
	if out := mergeBoolMap(s.Default, s.activeSlot(agentKind), strings.TrimSpace); out != nil {
		return out
	}
	return map[string]bool{}
}

const (
	DefaultContextCompactionRetainedTurns          = 1
	MaxContextCompactionRetainedTurns              = 30
	DefaultContextCompactionTargetMinRatio         = 0.05
	DefaultContextCompactionTargetMaxRatio         = 0.20
	AgentContextCompactionStrategyCheckpointFork   = "checkpoint_fork"
	DefaultContextCompactionThreshold              = 0.85
	DefaultContextCompactionRecoveryBand           = 0.80
	DefaultContextCompactionMaxConsecutiveFailures = 3
	MaxCheckpointGuidanceRunes                     = 1000

	DefaultAgentContextMaxFragmentBytes      = 256 * 1024
	DefaultAgentContextMaxTotalInjectedBytes = 4 * 1024 * 1024
	DefaultAgentContextMaxFragments          = 256
	DefaultAgentContextMaxMetadataFieldBytes = 4 * 1024
	DefaultAgentContextMaxProviderInputBytes = 4 * 1024 * 1024

	MaxAgentContextFragmentBytes      = 16 * 1024 * 1024
	MaxAgentContextTotalInjectedBytes = 64 * 1024 * 1024
	MaxAgentContextFragments          = 4096
	MaxAgentContextMetadataFieldBytes = 64 * 1024
	MaxAgentContextProviderInputBytes = 64 * 1024 * 1024
)

type AgentContextSettings = AgentKindSlots[AgentContextOverride]

type AgentContextOverride struct {
	CompactionEnabled        *bool    `toml:"compaction_enabled,omitempty" json:"compaction_enabled,omitempty"`
	CompactionThreshold      *float64 `toml:"compaction_threshold,omitempty" json:"compaction_threshold,omitempty"`
	CheckpointGuidance       *string  `toml:"checkpoint_guidance,omitempty" json:"checkpoint_guidance,omitempty"`
	ToolResultContextEnabled *bool    `toml:"tool_result_context_enabled,omitempty" json:"tool_result_context_enabled,omitempty"`
	MaxFragmentBytes         *int     `toml:"max_fragment_bytes,omitempty" json:"max_fragment_bytes,omitempty"`
	MaxTotalInjectedBytes    *int     `toml:"max_total_injected_bytes,omitempty" json:"max_total_injected_bytes,omitempty"`
	MaxFragments             *int     `toml:"max_fragments,omitempty" json:"max_fragments,omitempty"`
	MaxMetadataFieldBytes    *int     `toml:"max_metadata_field_bytes,omitempty" json:"max_metadata_field_bytes,omitempty"`
	MaxProviderInputBytes    *int     `toml:"max_provider_input_bytes,omitempty" json:"max_provider_input_bytes,omitempty"`
}

type ResolvedAgentContextSettings struct {
	CompactionEnabled        bool    `json:"compaction_enabled"`
	CompactionThreshold      float64 `json:"compaction_threshold"`
	CheckpointGuidance       string  `json:"checkpoint_guidance"`
	ToolResultContextEnabled bool    `json:"tool_result_context_enabled"`
	MaxFragmentBytes         int     `json:"max_fragment_bytes"`
	MaxTotalInjectedBytes    int     `json:"max_total_injected_bytes"`
	MaxFragments             int     `json:"max_fragments"`
	MaxMetadataFieldBytes    int     `json:"max_metadata_field_bytes"`
	MaxProviderInputBytes    int     `json:"max_provider_input_bytes"`
}

var agentContextLimits = []struct {
	name     string
	def, max int
}{
	{"MaxFragmentBytes", DefaultAgentContextMaxFragmentBytes, MaxAgentContextFragmentBytes},
	{"MaxTotalInjectedBytes", DefaultAgentContextMaxTotalInjectedBytes, MaxAgentContextTotalInjectedBytes},
	{"MaxFragments", DefaultAgentContextMaxFragments, MaxAgentContextFragments},
	{"MaxMetadataFieldBytes", DefaultAgentContextMaxMetadataFieldBytes, MaxAgentContextMetadataFieldBytes},
	{"MaxProviderInputBytes", DefaultAgentContextMaxProviderInputBytes, MaxAgentContextProviderInputBytes},
}

func DefaultAgentContextSettings() AgentContextSettings {
	def := AgentContextOverride{CompactionEnabled: boolPtr(true), CompactionThreshold: floatPtr(DefaultContextCompactionThreshold)}
	dv := reflect.ValueOf(&def).Elem()
	for _, spec := range agentContextLimits {
		dv.FieldByName(spec.name).Set(reflect.ValueOf(intPtr(spec.def)))
	}
	return AgentContextSettings{Default: def}
}

func MergeAgentContextSettings(parent, child AgentContextSettings) AgentContextSettings {
	return mergeAgentSlots(parent, child, mergePtrStruct[AgentContextOverride])
}

func ResolveAgentContext(cfg *Config, agentKind string) ResolvedAgentContextSettings {
	settings := DefaultAgentContextSettings()
	if cfg != nil {
		settings = MergeAgentContextSettings(settings, cfg.AgentContexts)
	}
	o := mergePtrStruct(settings.Default, settings.activeSlot(agentKind))
	res := ResolvedAgentContextSettings{
		CompactionEnabled:        boolValue(o.CompactionEnabled, true),
		CompactionThreshold:      normalizedCompactionThreshold(o.CompactionThreshold),
		CheckpointGuidance:       settingsOptionalString(o.CheckpointGuidance),
		ToolResultContextEnabled: boolValue(o.ToolResultContextEnabled, isExternalRuntimeAgentKind(agentKind)),
	}
	ov, rv := reflect.ValueOf(&o).Elem(), reflect.ValueOf(&res).Elem()
	for _, spec := range agentContextLimits {
		rv.FieldByName(spec.name).SetInt(int64(resolveInt(ov.FieldByName(spec.name).Interface().(*int), spec.def, 1, spec.max)))
	}
	return res
}

func ResolveAgentContexts(cfg *Config) map[string]ResolvedAgentContextSettings {
	resolved := make(map[string]ResolvedAgentContextSettings, len(agentKindRegistry))
	for _, def := range agentKindRegistry {
		resolved[def.Kind] = ResolveAgentContext(cfg, def.Kind)
	}
	return resolved
}

func sanitizeAgentContextOverride(o AgentContextOverride) AgentContextOverride {
	if o.CompactionThreshold != nil {
		o.CompactionThreshold = floatPtr(normalizedCompactionThreshold(o.CompactionThreshold))
	}
	if o.CheckpointGuidance != nil {
		o.CheckpointGuidance = stringPtr(strings.TrimSpace(*o.CheckpointGuidance))
	}
	ov := reflect.ValueOf(&o).Elem()
	for _, spec := range agentContextLimits {
		if f := ov.FieldByName(spec.name); f.Interface().(*int) != nil {
			f.Set(reflect.ValueOf(intPtr(resolveInt(f.Interface().(*int), spec.def, 1, spec.max))))
		}
	}
	return o
}

func validateSettingsCheckpointGuidance(settings Settings) error {
	for i, p := range settings.AgentContexts.allPtrs() {
		if err := validateCheckpointGuidance(agentSlotNames[i], p.CheckpointGuidance); err != nil {
			return err
		}
	}
	for _, agent := range settings.CustomAgents {
		if err := validateCheckpointGuidance("custom Agent "+agent.ID, agent.RuntimeContext.CheckpointGuidance); err != nil {
			return err
		}
	}
	return nil
}

func validateCheckpointGuidance(scope string, value *string) error {
	if value != nil {
		if count := utf8.RuneCountInString(strings.TrimSpace(*value)); count > MaxCheckpointGuidanceRunes {
			return fmt.Errorf("Agent context %s checkpoint_guidance has %d characters; maximum is %d", scope, count, MaxCheckpointGuidanceRunes)
		}
	}
	return nil
}

func normalizedCompactionThreshold(value *float64) float64 {
	if value == nil {
		return DefaultContextCompactionThreshold
	}
	return min(max(*value, 0.50), 0.98)
}
