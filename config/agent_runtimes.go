package config

import (
	"errors"
	"fmt"
	"strings"
)

// RuntimeID identifies an execution engine independently of business Agent kind.
type RuntimeID string

const (
	RuntimeNative      RuntimeID = "native"
	RuntimeCodex       RuntimeID = "codex"
	RuntimeClaude      RuntimeID = "claude"
	RuntimeGrok        RuntimeID = "grok"
	RuntimeAntigravity RuntimeID = "antigravity"
)

func (id RuntimeID) IsExternal() bool {
	return id == RuntimeCodex || id == RuntimeClaude || id == RuntimeGrok || id == RuntimeAntigravity
}

func isExternalRuntimeAgentKind(kind string) bool {
	return kind == AgentKindIDE || kind == AgentKindGeneral || kind == AgentKindInteractiveStory
}

var ErrInvalidAgentRuntime = errors.New("invalid Agent runtime configuration")

type CodexSandbox string

const (
	CodexReadOnly       CodexSandbox = "read-only"
	CodexWorkspaceWrite CodexSandbox = "workspace-write"
	CodexFullAccess     CodexSandbox = "danger-full-access"
)

type CodexRuntimeSettings struct {
	ProfileID string       `toml:"profile_id,omitempty" json:"profile_id,omitempty"`
	Model     string       `toml:"model,omitempty" json:"model,omitempty"`
	Effort    string       `toml:"effort,omitempty" json:"effort,omitempty"`
	Sandbox   CodexSandbox `toml:"sandbox,omitempty" json:"sandbox,omitempty"`
}

func (s CodexRuntimeSettings) EffectiveSandbox() CodexSandbox {
	if s.Sandbox == "" {
		return CodexWorkspaceWrite
	}
	return s.Sandbox
}

type ClaudeRuntimeSettings struct {
	ProfileID string `toml:"profile_id,omitempty" json:"profile_id,omitempty"`
	Model     string `toml:"model,omitempty" json:"model,omitempty"`
	Effort    string `toml:"effort,omitempty" json:"effort,omitempty"`
}

const GrokContextWindowLimit = 10_000_000

type GrokRuntimeSettings struct {
	Model         string `toml:"model,omitempty" json:"model,omitempty"`
	Effort        string `toml:"effort,omitempty" json:"effort,omitempty"`
	ContextWindow int    `toml:"context_window,omitempty" json:"context_window,omitempty"`
}

type AntigravityRuntimeSettings struct {
	Model  string `toml:"model,omitempty" json:"model,omitempty"`
	Effort string `toml:"effort,omitempty" json:"effort,omitempty"`
}

// RuntimePreferences retains inactive engine settings across selection changes.
type RuntimePreferences struct {
	Selected    RuntimeID                   `toml:"selected,omitempty" json:"selected,omitempty"`
	Codex       *CodexRuntimeSettings       `toml:"codex,omitempty" json:"codex,omitempty"`
	Claude      *ClaudeRuntimeSettings      `toml:"claude,omitempty" json:"claude,omitempty"`
	Grok        *GrokRuntimeSettings        `toml:"grok,omitempty" json:"grok,omitempty"`
	Antigravity *AntigravityRuntimeSettings `toml:"antigravity,omitempty" json:"antigravity,omitempty"`
}

// AgentRuntimeSettings selects defaults for creator-facing conversations only.
type AgentRuntimeSettings struct {
	IDE              *RuntimePreferences `toml:"ide,omitempty" json:"ide,omitempty"`
	General          *RuntimePreferences `toml:"general,omitempty" json:"general,omitempty"`
	InteractiveStory *RuntimePreferences `toml:"interactive_story,omitempty" json:"interactive_story,omitempty"`
}

// RuntimeSelection is the resolved, immutable engine branch of a conversation.
type RuntimeSelection struct {
	Kind        RuntimeID                   `json:"kind"`
	Codex       *CodexRuntimeSettings       `json:"codex,omitempty"`
	Claude      *ClaudeRuntimeSettings      `json:"claude,omitempty"`
	Grok        *GrokRuntimeSettings        `json:"grok,omitempty"`
	Antigravity *AntigravityRuntimeSettings `json:"antigravity,omitempty"`
}

type runtimeBranch struct {
	id       RuntimeID
	name     string
	present  bool
	validate func() error
}

func runtimeBranches(c *CodexRuntimeSettings, cl *ClaudeRuntimeSettings, g *GrokRuntimeSettings, a *AntigravityRuntimeSettings) [4]runtimeBranch {
	return [4]runtimeBranch{
		{RuntimeCodex, "Codex", c != nil, func() error {
			switch c.EffectiveSandbox() {
			case CodexReadOnly, CodexWorkspaceWrite, CodexFullAccess:
				return validateRuntimeModel(c.Model, c.ProfileID, c.Effort)
			default:
				return fmt.Errorf("%w: unknown execution sandbox %q", ErrInvalidAgentRuntime, c.Sandbox)
			}
		}},
		{RuntimeClaude, "Claude", cl != nil, func() error { return validateRuntimeModel(cl.Model, cl.ProfileID, cl.Effort) }},
		{RuntimeGrok, "Grok", g != nil, func() error {
			if err := validateRuntimeModel(g.Model, "", g.Effort); err != nil {
				return err
			}
			if g.ContextWindow < 0 || g.ContextWindow > GrokContextWindowLimit {
				return fmt.Errorf("%w: Grok context window must be 0 or within 1..%d tokens", ErrInvalidAgentRuntime, GrokContextWindowLimit)
			}
			return nil
		}},
		{RuntimeAntigravity, "Antigravity", a != nil, func() error { return validateRuntimeModel(a.Model, "", a.Effort) }},
	}
}

func validateRuntimeModel(model, profileID, effort string) error {
	if profileID != "" {
		if strings.TrimSpace(profileID) != profileID || model != "" || effort != "" {
			return fmt.Errorf("%w: API profile selection cannot contain CLI model or effort", ErrInvalidAgentRuntime)
		}
		return nil
	}
	if strings.TrimSpace(model) == "" || model != strings.TrimSpace(model) {
		return fmt.Errorf("%w: runtime model must be a non-empty identifier without surrounding whitespace", ErrInvalidAgentRuntime)
	}
	if effort != strings.TrimSpace(effort) {
		return fmt.Errorf("%w: runtime effort contains surrounding whitespace", ErrInvalidAgentRuntime)
	}
	return nil
}

func (p RuntimePreferences) Validate() error {
	if p.Selected != "" && p.Selected != RuntimeNative && !p.Selected.IsExternal() {
		return fmt.Errorf("%w: unknown selected runtime %q", ErrInvalidAgentRuntime, p.Selected)
	}
	for _, b := range runtimeBranches(p.Codex, p.Claude, p.Grok, p.Antigravity) {
		if b.present {
			if err := b.validate(); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s RuntimeSelection) ModelProfileID() string {
	switch {
	case s.Kind == RuntimeCodex && s.Codex != nil:
		return s.Codex.ProfileID
	case s.Kind == RuntimeClaude && s.Claude != nil:
		return s.Claude.ProfileID
	default:
		return ""
	}
}

func (s RuntimeSelection) Validate(agentKind string) error {
	branches, count := runtimeBranches(s.Codex, s.Claude, s.Grok, s.Antigravity), 0
	for _, b := range branches {
		if b.present {
			count++
		}
	}
	if s.Kind == RuntimeNative {
		if count != 0 {
			return fmt.Errorf("%w: Native selection contains external settings", ErrInvalidAgentRuntime)
		}
		return nil
	}
	if !s.Kind.IsExternal() {
		return fmt.Errorf("%w: unknown runtime %q", ErrInvalidAgentRuntime, s.Kind)
	}
	if count != 1 {
		return fmt.Errorf("%w: external settings are required exclusively", ErrInvalidAgentRuntime)
	}
	if !isExternalRuntimeAgentKind(agentKind) {
		return fmt.Errorf("%w: external runtime does not support Agent kind %q", ErrInvalidAgentRuntime, agentKind)
	}
	for _, b := range branches {
		if b.id == s.Kind {
			if !b.present {
				return fmt.Errorf("%w: %s settings are required", ErrInvalidAgentRuntime, b.name)
			}
			return b.validate()
		}
	}
	return nil
}

func (p RuntimePreferences) Selection(agentKind string) (RuntimeSelection, error) {
	kind := p.Selected
	if kind == "" {
		kind = RuntimeNative
	}
	sel := RuntimeSelection{Kind: kind}
	switch kind {
	case RuntimeCodex:
		sel.Codex = clonePtr(p.Codex)
	case RuntimeClaude:
		sel.Claude = clonePtr(p.Claude)
	case RuntimeGrok:
		sel.Grok = clonePtr(p.Grok)
	case RuntimeAntigravity:
		sel.Antigravity = clonePtr(p.Antigravity)
	}
	return sel, sel.Validate(agentKind)
}

func MergeAgentRuntimeSettings(parent, child AgentRuntimeSettings) AgentRuntimeSettings {
	var out AgentRuntimeSettings
	dp, pp, cp := out.slots(), parent.slots(), child.slots()
	for i := range dp {
		*dp[i] = mergeRuntimePreferences(*pp[i], *cp[i])
	}
	return out
}

func mergeRuntimePreferences(parent, child *RuntimePreferences) *RuntimePreferences {
	if parent == nil && child == nil {
		return nil
	}
	var merged RuntimePreferences
	if parent != nil {
		merged = *parent
	}
	if child != nil {
		if child.Selected != "" {
			merged.Selected = child.Selected
		}
		merged = mergePtrStruct(merged, *child)
	}
	merged.Codex, merged.Claude = clonePtr(merged.Codex), clonePtr(merged.Claude)
	merged.Grok, merged.Antigravity = clonePtr(merged.Grok), clonePtr(merged.Antigravity)
	return &merged
}

func (s *AgentRuntimeSettings) slots() [3]**RuntimePreferences {
	return [3]**RuntimePreferences{&s.IDE, &s.General, &s.InteractiveStory}
}

func (s *AgentRuntimeSettings) slotPtr(agentKind string) **RuntimePreferences {
	switch agentKind {
	case AgentKindIDE:
		return &s.IDE
	case AgentKindGeneral:
		return &s.General
	case AgentKindInteractiveStory:
		return &s.InteractiveStory
	default:
		return nil
	}
}

func (s AgentRuntimeSettings) ForAgent(agentKind string) RuntimePreferences {
	if ptr := s.slotPtr(agentKind); ptr != nil && *ptr != nil {
		return *mergeRuntimePreferences(nil, *ptr)
	}
	return RuntimePreferences{}
}

func (s AgentRuntimeSettings) Validate() error {
	for _, p := range s.slots() {
		if *p != nil {
			if err := (*p).Validate(); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateSettingsRuntimes(settings Settings) error {
	if err := settings.AgentRuntimes.Validate(); err != nil {
		return err
	}
	for _, def := range settings.CustomAgents {
		if def.Runtime == nil {
			continue
		}
		if err := def.Runtime.Validate(); err != nil {
			return fmt.Errorf("custom Agent %q: %w", def.ID, err)
		}
		if def.Runtime.Selected.IsExternal() && !isExternalRuntimeAgentKind(CustomAgentRuntimeKind(def)) {
			return fmt.Errorf("%w: custom Agent %q does not support external execution", ErrInvalidAgentRuntime, def.ID)
		}
	}
	return nil
}
