package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

var ErrCustomAgentNotFound = errors.New("custom Agent is unavailable")

const (
	AgentSkillPolicyManaged   = "managed"
	AgentSkillPolicyExplicit  = "explicit"
	AgentContextSlotStable    = "stable"
	AgentContextSlotSession   = "session"
	AgentContextSlotTurn      = "turn"
	AgentDelegationCompatible = "compatible"
	AgentDelegationSelected   = "selected"
	AgentDelegationDisabled   = "disabled"
)

type AgentSkillPolicy struct {
	Mode    string   `toml:"mode,omitempty" json:"mode,omitempty"`
	Pinned  []string `toml:"pinned,omitempty" json:"pinned,omitempty"`
	Blocked []string `toml:"blocked,omitempty" json:"blocked,omitempty"`
}

type AgentContextBinding struct {
	ID             string `toml:"id,omitempty" json:"id,omitempty"`
	Name           string `toml:"name,omitempty" json:"name,omitempty"`
	Purpose        string `toml:"purpose,omitempty" json:"purpose,omitempty"`
	Slot           string `toml:"slot,omitempty" json:"slot,omitempty"`
	Content        string `toml:"content,omitempty" json:"content,omitempty"`
	HardLimitBytes int    `toml:"hard_limit_bytes,omitempty" json:"hard_limit_bytes,omitempty"`
}

type AgentDelegationPolicy struct {
	Mode     string   `toml:"mode,omitempty" json:"mode,omitempty"`
	AgentIDs []string `toml:"agent_ids,omitempty" json:"agent_ids,omitempty"`
}

// CustomAgentConfig is a complete user-owned Agent definition bound to a stable contract.
type CustomAgentConfig struct {
	ID                string                `toml:"id,omitempty" json:"id,omitempty"`
	Name              string                `toml:"name,omitempty" json:"name,omitempty"`
	Description       string                `toml:"description,omitempty" json:"description,omitempty"`
	Contract          string                `toml:"contract,omitempty" json:"contract,omitempty"`
	Enabled           *bool                 `toml:"enabled,omitempty" json:"enabled,omitempty"`
	Instructions      string                `toml:"instructions,omitempty" json:"instructions,omitempty"`
	Model             AgentModelOverride    `toml:"model,omitempty" json:"model,omitempty"`
	Runtime           *RuntimePreferences   `toml:"runtime,omitempty" json:"runtime,omitempty"`
	Tools             AgentToolOverride     `toml:"tools,omitempty" json:"tools,omitempty"`
	ToolGuidance      map[string]string     `toml:"tool_guidance,omitempty" json:"tool_guidance,omitempty"`
	SkillPolicy       AgentSkillPolicy      `toml:"skill_policy,omitempty" json:"skill_policy,omitempty"`
	RuntimeContext    AgentContextOverride  `toml:"runtime_context,omitempty" json:"runtime_context,omitempty"`
	ContextBindings   []AgentContextBinding `toml:"context_bindings,omitempty" json:"context_bindings,omitempty"`
	Delegation        AgentDelegationPolicy `toml:"delegation,omitempty" json:"delegation,omitempty"`
	ImageAPIProfileID string                `toml:"image_api_profile_id,omitempty" json:"image_api_profile_id,omitempty"`
}

type ResolvedAgentDefinition struct {
	ID              string                `json:"id"`
	Name            string                `json:"name"`
	Contract        string                `json:"contract"`
	RuntimeKind     string                `json:"runtime_kind"`
	Revision        string                `json:"revision,omitempty"`
	Instructions    string                `json:"instructions,omitempty"`
	ToolGuidance    map[string]string     `json:"tool_guidance,omitempty"`
	SkillPolicy     AgentSkillPolicy      `json:"skill_policy"`
	ContextBindings []AgentContextBinding `json:"context_bindings,omitempty"`
	Delegation      AgentDelegationPolicy `json:"delegation"`
}

func NormalizeCustomAgentID(id string) string     { return NormalizeSubAgentID(id) }
func CustomAgentEnabled(a CustomAgentConfig) bool { return boolValue(a.Enabled, true) }
func CustomAgentRuntimeKind(a CustomAgentConfig) string {
	d, _ := LookupAgentContract(a.Contract)
	return d.RuntimeKind
}

// MergeCustomAgents replaces complete definitions by stable identity.
func MergeCustomAgents(parent, child []CustomAgentConfig) []CustomAgentConfig {
	if len(child) == 0 {
		return parent
	}
	return mergeNamedSlice(
		SanitizeCustomAgents(parent), SanitizeCustomAgents(child),
		func(a CustomAgentConfig) string { return a.ID }, nil,
		func(_, next CustomAgentConfig) CustomAgentConfig { return next }, nil,
	)
}

func SanitizeCustomAgents(agents []CustomAgentConfig) []CustomAgentConfig {
	if len(agents) == 0 {
		return agents
	}
	out, seen := make([]CustomAgentConfig, 0, len(agents)), make(map[string]bool, len(agents))
	for _, item := range agents {
		if item.ID = NormalizeCustomAgentID(item.ID); item.ID == "" || IsReservedAgentID(item.ID) || seen[item.ID] {
			continue
		}
		item.Name, item.Description, item.Contract = strings.TrimSpace(item.Name), strings.TrimSpace(item.Description), strings.TrimSpace(item.Contract)
		if item.Contract != "" && CustomAgentRuntimeKind(item) == "" {
			continue
		}
		item.Instructions, item.ImageAPIProfileID = strings.TrimSpace(item.Instructions), strings.TrimSpace(item.ImageAPIProfileID)
		item.Runtime, item.Model = mergeRuntimePreferences(nil, item.Runtime), mergeAgentModelOverride(AgentModelOverride{}, item.Model)
		item.Tools, item.ToolGuidance = maps.Clone(item.Tools), sanitizeTrimmedStringMap(item.ToolGuidance, true)
		item.SkillPolicy, item.RuntimeContext = sanitizeAgentSkillPolicy(item.SkillPolicy), sanitizeAgentContextOverride(item.RuntimeContext)
		item.ContextBindings = sanitizeAgentContextBindings(item.ContextBindings)
		item.Delegation = AgentDelegationPolicy{
			Mode:     firstNonEmpty(allowedString(strings.TrimSpace(item.Delegation.Mode), AgentDelegationSelected, AgentDelegationDisabled), AgentDelegationCompatible),
			AgentIDs: normalizedUniqueStrings(item.Delegation.AgentIDs, NormalizeSubAgentID),
		}
		seen[item.ID] = true
		out = append(out, item)
	}
	return out
}

func FindCustomAgent(cfg *Config, id string) (CustomAgentConfig, bool) {
	return findCustomAgent(cfg, id, false)
}
func FindActiveCustomAgent(cfg *Config) (CustomAgentConfig, bool) {
	if cfg == nil {
		return CustomAgentConfig{}, false
	}
	return findCustomAgent(cfg, cfg.ActiveCustomAgentID, true)
}

func findCustomAgent(cfg *Config, id string, includeDisabled bool) (CustomAgentConfig, bool) {
	if id = NormalizeCustomAgentID(id); cfg == nil || id == "" {
		return CustomAgentConfig{}, false
	}
	for _, item := range cfg.CustomAgents {
		if item.ID == id && (includeDisabled || CustomAgentEnabled(item)) {
			if strings.TrimSpace(item.Name) == "" || CustomAgentRuntimeKind(item) == "" {
				return CustomAgentConfig{}, false
			}
			return item, true
		}
	}
	return CustomAgentConfig{}, false
}

func ApplyCustomAgent(cfg *Config, runtimeKind, id string) error {
	return applyCustomAgent(cfg, runtimeKind, id, false)
}
func ApplyPersistedCustomAgent(cfg *Config, runtimeKind, id string) error {
	return applyCustomAgent(cfg, runtimeKind, id, true)
}

// ApplyCustomAgentDefinition projects a complete definition onto one request-local Config.
func ApplyCustomAgentDefinition(cfg *Config, runtimeKind string, item CustomAgentConfig, includeDisabled bool) error {
	if cfg == nil {
		return errors.New("runtime config is nil")
	}
	sanitized := SanitizeCustomAgents([]CustomAgentConfig{item})
	if len(sanitized) != 1 || sanitized[0].Name == "" || (!includeDisabled && !CustomAgentEnabled(sanitized[0])) {
		return fmt.Errorf("%w: %s", ErrCustomAgentNotFound, item.ID)
	}
	item = sanitized[0]
	if CustomAgentRuntimeKind(item) != strings.TrimSpace(runtimeKind) {
		return fmt.Errorf("custom Agent %q uses contract %q for %q, not %q", item.ID, item.Contract, CustomAgentRuntimeKind(item), runtimeKind)
	}
	if def, ok := LookupAgentKind(runtimeKind); !ok || len(def.ToolCapabilities) == 0 {
		return fmt.Errorf("custom Agent contract runtime %q is unsupported", runtimeKind)
	}
	cfg.AgentModels, cfg.AgentTools, cfg.AgentPrompts, cfg.AgentSkills, cfg.AgentContexts =
		AgentModelSettings{}, AgentToolSettings{}, AgentPromptSettings{}, AgentSkillSettings{}, AgentContextSettings{}
	cfg.AgentModels.setActiveSlot(runtimeKind, item.Model)
	tools := maps.Clone(item.Tools)
	if item.Delegation.Mode == AgentDelegationDisabled {
		if tools == nil {
			tools = AgentToolOverride{}
		}
		tools[AgentToolDelegation] = false
	}
	cfg.AgentTools.setActiveSlot(runtimeKind, tools)
	cfg.AgentPrompts.setActiveSlot(runtimeKind, AgentPromptOverride{FlowPrompt: item.Instructions})
	cfg.AgentContexts.setActiveSlot(runtimeKind, item.RuntimeContext)
	if runtimeKind == AgentKindImage && item.ImageAPIProfileID != "" {
		cfg.DefaultImageAPIProfileID = item.ImageAPIProfileID
	}
	cfg.CustomAgents = upsertByID(slices.Clone(cfg.CustomAgents), item, func(a CustomAgentConfig) string { return a.ID }, nil)
	cfg.ActiveCustomAgentID, cfg.ActiveCustomAgentName, cfg.ActiveCustomAgentRevision = item.ID, item.Name, CustomAgentRevision(item)
	return nil
}

func applyCustomAgent(cfg *Config, runtimeKind, id string, includeDisabled bool) error {
	if id = NormalizeCustomAgentID(id); id == "" {
		if cfg != nil {
			cfg.ActiveCustomAgentID, cfg.ActiveCustomAgentName, cfg.ActiveCustomAgentRevision = "", "", ""
		}
		return nil
	}
	if cfg == nil {
		return errors.New("runtime config is nil")
	}
	if item, ok := findCustomAgent(cfg, id, includeDisabled); ok {
		return ApplyCustomAgentDefinition(cfg, runtimeKind, item, includeDisabled)
	}
	return fmt.Errorf("%w: %s", ErrCustomAgentNotFound, id)
}

func CustomAgentRevision(item CustomAgentConfig) string {
	if sanitized := SanitizeCustomAgents([]CustomAgentConfig{item}); len(sanitized) == 1 {
		item = sanitized[0]
	}
	encoded, _ := json.Marshal(item)
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:])
}

func ResolveAgentDefinitions(agents []CustomAgentConfig) map[string]ResolvedAgentDefinition {
	resolved := make(map[string]ResolvedAgentDefinition, len(agents)+len(agentContractRegistry))
	for _, c := range agentContractRegistry {
		resolved[c.RuntimeKind] = ResolvedAgentDefinition{
			ID: c.RuntimeKind, Contract: c.ID, RuntimeKind: c.RuntimeKind,
			SkillPolicy: AgentSkillPolicy{Mode: AgentSkillPolicyManaged}, Delegation: AgentDelegationPolicy{Mode: AgentDelegationCompatible},
		}
	}
	for _, item := range SanitizeCustomAgents(agents) {
		if item.Name == "" || !CustomAgentEnabled(item) {
			continue
		}
		guidance := maps.Clone(item.ToolGuidance)
		if guidance == nil {
			guidance = map[string]string{}
		}
		resolved[item.ID] = ResolvedAgentDefinition{
			ID: item.ID, Name: item.Name, Contract: item.Contract, RuntimeKind: CustomAgentRuntimeKind(item),
			Revision: CustomAgentRevision(item), Instructions: item.Instructions, ToolGuidance: guidance,
			SkillPolicy: item.SkillPolicy, ContextBindings: slices.Clone(item.ContextBindings), Delegation: item.Delegation,
		}
	}
	return resolved
}

func ResolveActiveAgentSkillPolicy(cfg *Config, runtimeKind string) (string, map[string]bool, []string) {
	if item, ok := FindActiveCustomAgent(cfg); ok {
		policy := sanitizeAgentSkillPolicy(item.SkillPolicy)
		overrides := make(map[string]bool, len(policy.Pinned)+len(policy.Blocked))
		for _, n := range policy.Pinned {
			overrides[n] = true
		}
		for _, n := range policy.Blocked {
			overrides[n] = false
		}
		return policy.Mode, overrides, slices.Clone(policy.Pinned)
	}
	overrides := ResolveAgentSkillOverrides(cfg, runtimeKind)
	var pinned []string
	for n, enabled := range overrides {
		if enabled {
			pinned = append(pinned, n)
		}
	}
	return AgentSkillPolicyManaged, overrides, normalizedUniqueStrings(pinned, strings.TrimSpace)
}

func sanitizeAgentSkillPolicy(p AgentSkillPolicy) AgentSkillPolicy {
	p.Mode = firstNonEmpty(allowedString(strings.TrimSpace(p.Mode), AgentSkillPolicyExplicit), AgentSkillPolicyManaged)
	p.Pinned, p.Blocked = normalizedUniqueStrings(p.Pinned, strings.TrimSpace), normalizedUniqueStrings(p.Blocked, strings.TrimSpace)
	p.Pinned = slices.DeleteFunc(p.Pinned, func(name string) bool { return slices.Contains(p.Blocked, name) })
	return p
}

func sanitizeAgentContextBindings(bindings []AgentContextBinding) []AgentContextBinding {
	out, seen := make([]AgentContextBinding, 0, len(bindings)), make(map[string]bool, len(bindings))
	for _, b := range bindings {
		if b.ID = NormalizeSubAgentID(b.ID); b.ID == "" || seen[b.ID] {
			continue
		}
		b.Name, b.Purpose, b.Content = firstNonEmpty(b.Name, b.ID), firstNonEmpty(b.Purpose, "apply user-authored Agent context"), strings.TrimSpace(b.Content)
		b.Slot = firstNonEmpty(allowedString(strings.TrimSpace(b.Slot), AgentContextSlotSession, AgentContextSlotTurn), AgentContextSlotStable)
		b.HardLimitBytes = resolveInt(&b.HardLimitBytes, DefaultAgentContextMaxFragmentBytes, 1, MaxAgentContextFragmentBytes)
		if len(b.Content) > b.HardLimitBytes && len(b.Content) <= MaxAgentContextFragmentBytes {
			b.HardLimitBytes = len(b.Content)
		}
		seen[b.ID] = true
		out = append(out, b)
	}
	return out
}

func sanitizeTrimmedStringMap(values map[string]string, dropEmptyValue bool) map[string]string {
	out := make(map[string]string, len(values))
	for k, v := range values {
		if k, v = strings.TrimSpace(k), strings.TrimSpace(v); k != "" && (!dropEmptyValue || v != "") {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func normalizedUniqueStrings(values []string, normalize func(string) string) []string {
	out, seen := make([]string, 0, len(values)), make(map[string]bool, len(values))
	for _, v := range values {
		if v = normalize(v); v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}
