package config

import (
	"slices"
	"strings"
)

// SubAgentConfig describes one user-defined delegated subagent.
type SubAgentConfig struct {
	ID           string             `toml:"id,omitempty" json:"id,omitempty"`
	Name         string             `toml:"name,omitempty" json:"name,omitempty"`
	Description  string             `toml:"description,omitempty" json:"description,omitempty"`
	SystemPrompt string             `toml:"system_prompt,omitempty" json:"system_prompt,omitempty"`
	Enabled      *bool              `toml:"enabled,omitempty" json:"enabled,omitempty"`
	Parents      []string           `toml:"parents,omitempty" json:"parents,omitempty"`
	Model        AgentModelOverride `toml:"model,omitempty" json:"model,omitempty"`
	Tools        AgentToolOverride  `toml:"tools,omitempty" json:"tools,omitempty"`
}

// AgentGeneralSubAgentSettings stores the built-in General SubAgent switch per parent agent.
type AgentGeneralSubAgentSettings struct {
	Default          *bool `toml:"default,omitempty" json:"default,omitempty"`
	General          *bool `toml:"general,omitempty" json:"general,omitempty"`
	IDE              *bool `toml:"ide,omitempty" json:"ide,omitempty"`
	InteractiveStory *bool `toml:"interactive_story,omitempty" json:"interactive_story,omitempty"`
	// ConfigManager preserves retired v0.3.3 settings during unrelated writes.
	ConfigManager *bool `toml:"config_manager,omitempty" json:"config_manager,omitempty"`
}

var subAgentParentKinds = []string{AgentKindGeneral, AgentKindIDE, AgentKindInteractiveStory}

func SubAgentParentKinds() []string { return slices.Clone(subAgentParentKinds) }
func IsSubAgentParentKind(kind string) bool {
	return slices.Contains(subAgentParentKinds, strings.TrimSpace(kind))
}
func SubAgentEnabled(sub SubAgentConfig) bool { return boolValue(sub.Enabled, true) }

func DefaultAgentGeneralSubAgentSettings() AgentGeneralSubAgentSettings {
	return AgentGeneralSubAgentSettings{Default: boolPtr(false), General: boolPtr(true), IDE: boolPtr(true)}
}

func MergeAgentGeneralSubAgentSettings(parent, child AgentGeneralSubAgentSettings) AgentGeneralSubAgentSettings {
	return mergePtrStruct(parent, child)
}

func (s *AgentGeneralSubAgentSettings) slotPtr(parentKind string) **bool {
	switch parentKind {
	case "default":
		return &s.Default
	case AgentKindGeneral:
		return &s.General
	case AgentKindIDE:
		return &s.IDE
	case AgentKindInteractiveStory:
		return &s.InteractiveStory
	default:
		return nil
	}
}

func GeneralSubAgentEnabled(cfg *Config, parentKind string) bool {
	settings := DefaultAgentGeneralSubAgentSettings()
	if cfg != nil {
		settings = MergeAgentGeneralSubAgentSettings(settings, cfg.GeneralSubAgents)
	}
	if ptr := settings.slotPtr(parentKind); ptr != nil && *ptr != nil {
		return **ptr
	}
	return boolValue(settings.Default, false)
}

func MergeSubAgents(parent, child []SubAgentConfig) []SubAgentConfig {
	if len(child) == 0 {
		return parent
	}
	return mergeNamedSlice(
		SanitizeSubAgents(parent), SanitizeSubAgents(child),
		func(s SubAgentConfig) string { return s.ID }, nil,
		func(p, c SubAgentConfig) SubAgentConfig {
			overrideTrim(&p.ID, c.ID)
			overrideTrim(&p.Name, c.Name)
			overrideTrim(&p.Description, c.Description)
			overrideTrim(&p.SystemPrompt, c.SystemPrompt)
			coalescePtr(&p.Enabled, c.Enabled)
			if c.Parents != nil {
				p.Parents = c.Parents
			}
			p.Model = mergeAgentModelOverride(p.Model, c.Model)
			p.Tools = mergeBoolMap(p.Tools, c.Tools, nil)
			return p
		}, nil,
	)
}

func SanitizeSubAgents(subAgents []SubAgentConfig) []SubAgentConfig {
	if len(subAgents) == 0 {
		return subAgents
	}
	out, seen := make([]SubAgentConfig, 0, len(subAgents)), make(map[string]bool, len(subAgents))
	for _, sub := range subAgents {
		sub.ID = NormalizeSubAgentID(sub.ID)
		sub.Name, sub.Description, sub.SystemPrompt = strings.TrimSpace(sub.Name), strings.TrimSpace(sub.Description), strings.TrimSpace(sub.SystemPrompt)
		if sub.ID == "" || seen[sub.ID] || sub.Description == "" || sub.SystemPrompt == "" {
			continue
		}
		sub.Parents = normalizedUniqueStrings(sub.Parents, func(p string) string {
			if p = strings.TrimSpace(p); IsSubAgentParentKind(p) || p == AgentKindConfigManager {
				return p
			}
			return ""
		})
		if len(sub.Parents) == 0 {
			sub.Parents = nil
		}
		sub.Model = mergeAgentModelOverride(AgentModelOverride{}, sub.Model)
		sub.Name = firstNonEmpty(sub.Name, sub.ID)
		seen[sub.ID] = true
		out = append(out, sub)
	}
	return out
}

func NormalizeSubAgentID(id string) string {
	var b strings.Builder
	lastSep := false
	for _, r := range strings.ToLower(strings.TrimSpace(id)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastSep = false
		} else if !lastSep && b.Len() > 0 {
			if r == '_' {
				b.WriteRune('_')
			} else {
				b.WriteByte('-')
			}
			lastSep = true
		}
	}
	return strings.Trim(b.String(), "-_")
}

func SubAgentAllowedForParent(sub SubAgentConfig, parentKind string) bool {
	return SubAgentEnabled(sub) && IsSubAgentParentKind(parentKind) && slices.Contains(sub.Parents, parentKind)
}

func ResolveSubAgentModel(cfg *Config, parentKind string, sub SubAgentConfig) ResolvedModelSettings {
	resolved := ResolveAgentModel(cfg, parentKind)
	if cfg == nil {
		return resolved
	}
	tmp := *cfg
	tmp.AgentModels = MergeAgentModelSettings(
		AgentModelSettings{Default: AgentModelOverride{ProfileID: resolved.ProfileID, Temperature: resolved.Temperature, ThinkingLevel: resolved.ThinkingLevel}},
		AgentModelSettings{Default: sub.Model},
	)
	return ResolveAgentModel(&tmp, "")
}

func ResolveSubAgentTools(parent ResolvedAgentToolSettings, override AgentToolOverride) ResolvedAgentToolSettings {
	resolved := make(ResolvedAgentToolSettings, len(agentToolCapabilities))
	for _, cap := range agentToolCapabilities {
		allowed := parent.Allows(cap.Source)
		if explicit, ok := override[cap.Source]; ok {
			allowed = allowed && explicit
		}
		resolved[cap.Source] = allowed
	}
	return resolved
}
