package agentruntime

import (
	"denova/config"
	"denova/internal/agents"
	"runtime"
)

type EngineCapabilities struct {
	AskUser             bool `json:"ask_user"`
	Cancel              bool `json:"cancel"`
	InteractiveApproval bool `json:"interactive_approval"`
	Delegation          bool `json:"delegation"`
	Goal                bool `json:"goal"`
	Queue               bool `json:"queue"`
	Steer               bool `json:"steer"`
	Pause               bool `json:"pause"`
}

type EngineDescriptor struct {
	ID                    config.RuntimeID       `json:"id"`
	NameKey               string                 `json:"name_key"`
	Status                string                 `json:"status"`
	ReasonKey             string                 `json:"reason_key,omitempty"`
	Capabilities          EngineCapabilities     `json:"capabilities"`
	ConfigurationSections []ConfigurationSection `json:"configuration_sections"`
}

func (item EngineDescriptor) ForAgent(kind string) EngineCapabilities {
	caps := item.Capabilities
	caps.Goal = caps.Goal && supportsGoal(kind)
	if kind == config.AgentKindInteractiveStory {
		caps.AskUser = false
	}
	return caps
}

func supportsGoal(kind string) bool {
	return kind == config.AgentKindIDE || kind == config.AgentKindGeneral
}

func engineDescriptor(id config.RuntimeID) EngineDescriptor {
	item := EngineDescriptor{ID: id, NameKey: "agentRuntime." + string(id), Status: "unchecked", ConfigurationSections: EngineConfigurationSections(id)}
	switch id {
	case config.RuntimeNative:
		item.Status = "ready"
		item.Capabilities = EngineCapabilities{AskUser: true, Cancel: true, InteractiveApproval: true, Delegation: true, Goal: true, Queue: true, Steer: true, Pause: true}
	case config.RuntimeCodex, config.RuntimeClaude:
		item.Capabilities = EngineCapabilities{AskUser: true, Cancel: true, Goal: true, Queue: true, Steer: true, Pause: true}
	case config.RuntimeGrok:
		item.Capabilities = EngineCapabilities{AskUser: true, Cancel: true, Queue: true}
	case config.RuntimeAntigravity:
		item.Capabilities = EngineCapabilities{AskUser: true, Cancel: true, Queue: true, Steer: true, Pause: true}
	}
	return item
}

type ConfigurationSection struct {
	ID        ConfigurationSectionID `json:"id"`
	Owner     string                 `json:"owner"`
	State     string                 `json:"state"`
	ReasonKey string                 `json:"reason_key,omitempty"`
}

type ConfigurationSectionID string

const (
	SectionInstructions      ConfigurationSectionID = "shared.instructions"
	SectionSkills            ConfigurationSectionID = "shared.skills"
	SectionContextSources    ConfigurationSectionID = "shared.context_sources"
	SectionInputBudget       ConfigurationSectionID = "shared.input_budget"
	SectionNativeModel       ConfigurationSectionID = "native.model"
	SectionNativePermissions ConfigurationSectionID = "native.permissions"
	SectionNativeContext     ConfigurationSectionID = "native.context_policy"
	SectionNativeCheckpoint  ConfigurationSectionID = "native.checkpoint"
	SectionNativeSubagents   ConfigurationSectionID = "native.subagents"
	SectionClaudeModel       ConfigurationSectionID = "claude.model"
	SectionClaudePolicy      ConfigurationSectionID = "claude.execution_policy"
	SectionCodexModel        ConfigurationSectionID = "codex.model"
	SectionCodexPolicy       ConfigurationSectionID = "codex.execution_policy"
	SectionGrokModel         ConfigurationSectionID = "grok.model"
	SectionGrokPolicy        ConfigurationSectionID = "grok.execution_policy"
	SectionAntigravityModel  ConfigurationSectionID = "antigravity.model"
	SectionAntigravityPolicy ConfigurationSectionID = "antigravity.execution_policy"
)

type AgentConfiguration struct {
	Selected     config.RuntimeID                     `json:"selected"`
	Sections     []ConfigurationSection               `json:"sections"`
	ToolManifest []config.ResolvedAgentToolCapability `json:"tool_manifest,omitempty"`
}

func ProjectAgentConfiguration(settings config.Settings) map[string]AgentConfiguration {
	result := map[string]AgentConfiguration{}
	add := func(id, kind string, prefs config.RuntimePreferences) {
		selected := prefs.Selected
		if selected == "" {
			selected = config.RuntimeNative
		}
		item := AgentConfiguration{Selected: selected, Sections: EngineConfigurationSections(selected)}
		if selected != config.RuntimeNative {
			item.ToolManifest = config.ResolveAgentToolManifestForGOOS(agents.ExternalConversationToolSettings(kind), kind, runtime.GOOS)
		}
		result[id] = item
	}
	for _, kind := range []string{config.AgentKindIDE, config.AgentKindGeneral, config.AgentKindInteractiveStory} {
		add(kind, kind, settings.AgentRuntimes.ForAgent(kind))
	}
	for _, def := range settings.CustomAgents {
		kind := config.CustomAgentRuntimeKind(def)
		if kind != config.AgentKindIDE && kind != config.AgentKindGeneral && kind != config.AgentKindInteractiveStory {
			continue
		}
		var prefs config.RuntimePreferences
		if def.Runtime != nil {
			prefs = *def.Runtime
		}
		add(def.ID, kind, prefs)
	}
	return result
}

func EngineConfigurationSections(selected config.RuntimeID) []ConfigurationSection {
	sections := []ConfigurationSection{
		{ID: SectionInstructions, Owner: "shared", State: "editable"},
		{ID: SectionSkills, Owner: "shared", State: "editable"},
		{ID: SectionContextSources, Owner: "shared", State: "editable"},
		{ID: SectionInputBudget, Owner: "shared", State: "editable"},
	}
	for _, id := range []ConfigurationSectionID{SectionNativeModel, SectionNativePermissions, SectionNativeContext, SectionNativeCheckpoint, SectionNativeSubagents} {
		s := ConfigurationSection{ID: id, Owner: "native", State: "editable"}
		if selected != config.RuntimeNative {
			s.State, s.ReasonKey = "inactive", "agentRuntime.configuration.otherRuntime"
		}
		sections = append(sections, s)
	}
	for _, engine := range externalRuntimeOrder {
		for _, suffix := range []string{"model", "execution_policy"} {
			s := ConfigurationSection{ID: ConfigurationSectionID(string(engine) + "." + suffix), Owner: string(engine), State: "editable"}
			if suffix == "execution_policy" && engine != config.RuntimeCodex {
				s.State, s.ReasonKey = "read_only", "agentRuntime.configuration.managedPolicy"
			}
			if selected != engine {
				s.State, s.ReasonKey = "inactive", "agentRuntime.configuration.otherRuntime"
			}
			sections = append(sections, s)
		}
	}
	return sections
}
