package config

import (
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"denova/internal/hostruntime"
)

type RuntimeID string

const (
	RuntimeNative      RuntimeID = "native"
	RuntimeCodex       RuntimeID = "codex"
	RuntimeClaude      RuntimeID = "claude"
	RuntimeGrok        RuntimeID = "grok"
	RuntimeAntigravity RuntimeID = "antigravity"

	GrokContextWindowLimit = 10_000_000
)

type CodexSandbox string

const (
	CodexReadOnly       CodexSandbox = "read-only"
	CodexWorkspaceWrite CodexSandbox = "workspace-write"
	CodexFullAccess     CodexSandbox = "danger-full-access"
)

type AgentApprovalMode string

const (
	AgentApprovalAsk                AgentApprovalMode = "ask"
	AgentApprovalWrite              AgentApprovalMode = "write"
	AgentApprovalFullAccess         AgentApprovalMode = "full_access"
	AgentApprovalRuleWorkspace                        = "workspace"
	AgentApprovalRuleMatcherVersion                   = 1
	AgentApprovalMatcherShell                         = "shell_command"
	AgentApprovalMatcherFilesystem                    = "filesystem_read_root"
	AgentApprovalFilesystemReadTool                   = "filesystem_read"
	MaxAgentApprovalCommandBytes                      = 16 * 1024
	MaxAgentApprovalRuleKeyBytes                      = 2 * 1024

	TerminalCommandCodexID       = "codex"
	TerminalCommandClaudeID      = "claude"
	DefaultTerminalCodexCommand  = "codex"
	DefaultTerminalClaudeCommand = "claude"
	AgentQuickPromptBehaviorFill = "fill"
	AgentQuickPromptBehaviorSend = "send"
	maxShortcutIDRunes           = 128
	maxShortcutNameRunes         = 128
	maxTerminalCommandLineBytes  = 32 * 1024
	maxAgentQuickPromptBytes     = 64 * 1024
)

type ShellEnvironmentMode = hostruntime.EnvironmentMode

const (
	ShellEnvironmentAuto    = hostruntime.EnvironmentAuto
	ShellEnvironmentProcess = hostruntime.EnvironmentProcess
)

var (
	ErrInvalidAgentRuntime     = errors.New("invalid Agent runtime configuration")
	ErrInvalidTerminalCommand  = errors.New("invalid terminal command configuration")
	ErrInvalidAgentQuickPrompt = errors.New("invalid Agent quick prompt configuration")
)

func (id RuntimeID) IsExternal() bool {
	return id == RuntimeCodex || id == RuntimeClaude || id == RuntimeGrok || id == RuntimeAntigravity
}

func isExternalRuntimeAgentKind(kind string) bool {
	return kind == AgentKindIDE || kind == AgentKindGeneral || kind == AgentKindInteractiveStory
}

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

type GrokRuntimeSettings struct {
	Model         string `toml:"model,omitempty" json:"model,omitempty"`
	Effort        string `toml:"effort,omitempty" json:"effort,omitempty"`
	ContextWindow int    `toml:"context_window,omitempty" json:"context_window,omitempty"`
}

type AntigravityRuntimeSettings struct {
	Model  string `toml:"model,omitempty" json:"model,omitempty"`
	Effort string `toml:"effort,omitempty" json:"effort,omitempty"`
}

type RuntimePreferences struct {
	Selected    RuntimeID                   `toml:"selected,omitempty" json:"selected,omitempty"`
	Codex       *CodexRuntimeSettings       `toml:"codex,omitempty" json:"codex,omitempty"`
	Claude      *ClaudeRuntimeSettings      `toml:"claude,omitempty" json:"claude,omitempty"`
	Grok        *GrokRuntimeSettings        `toml:"grok,omitempty" json:"grok,omitempty"`
	Antigravity *AntigravityRuntimeSettings `toml:"antigravity,omitempty" json:"antigravity,omitempty"`
}

type AgentRuntimeSettings struct {
	IDE              *RuntimePreferences `toml:"ide,omitempty" json:"ide,omitempty"`
	General          *RuntimePreferences `toml:"general,omitempty" json:"general,omitempty"`
	InteractiveStory *RuntimePreferences `toml:"interactive_story,omitempty" json:"interactive_story,omitempty"`
}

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
			if !slices.Contains([]CodexSandbox{CodexReadOnly, CodexWorkspaceWrite, CodexFullAccess}, c.EffectiveSandbox()) {
				return fmt.Errorf("%w: unknown execution sandbox %q", ErrInvalidAgentRuntime, c.Sandbox)
			}
			return validateRuntimeModel(c.Model, c.ProfileID, c.Effort)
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
	if s.Kind == RuntimeCodex && s.Codex != nil {
		return s.Codex.ProfileID
	}
	if s.Kind == RuntimeClaude && s.Claude != nil {
		return s.Claude.ProfileID
	}
	return ""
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
	}
	return nil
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

type AgentApprovalRule struct {
	ID               string    `toml:"id" json:"id"`
	Scope            string    `toml:"scope" json:"scope"`
	ProjectID        string    `toml:"project_id,omitempty" json:"project_id,omitempty"`
	Workspace        string    `toml:"workspace,omitempty" json:"workspace,omitempty"`
	ToolName         string    `toml:"tool_name" json:"tool_name"`
	Matcher          string    `toml:"matcher" json:"matcher"`
	MatcherVersion   int       `toml:"matcher_version" json:"matcher_version"`
	MatchKey         string    `toml:"match_key" json:"match_key"`
	DisplayPattern   string    `toml:"display_pattern" json:"display_pattern"`
	ApprovedArgsHash string    `toml:"approved_args_hash" json:"approved_args_hash"`
	ApprovedInput    string    `toml:"approved_input" json:"approved_input"`
	ApprovedContext  string    `toml:"approved_context,omitempty" json:"approved_context,omitempty"`
	SourceRuleID     string    `toml:"source_rule_id,omitempty" json:"source_rule_id,omitempty"`
	CreatedAt        time.Time `toml:"created_at" json:"created_at"`
}

func NormalizeAgentApprovalRules(rules []AgentApprovalRule) []AgentApprovalRule {
	if rules == nil {
		return nil
	}
	out := make([]AgentApprovalRule, len(rules))
	for i, r := range rules {
		for _, p := range []*string{&r.ID, &r.ProjectID, &r.Workspace, &r.MatchKey, &r.DisplayPattern, &r.ApprovedInput, &r.ApprovedContext, &r.SourceRuleID} {
			*p = strings.TrimSpace(*p)
		}
		for _, p := range []*string{&r.Scope, &r.ToolName, &r.Matcher, &r.ApprovedArgsHash} {
			*p = strings.ToLower(strings.TrimSpace(*p))
		}
		out[i] = r
	}
	return out
}

func ValidateAgentApprovalRules(rules []AgentApprovalRule) error {
	seen := make(map[string]struct{}, len(rules))
	for i, r := range NormalizeAgentApprovalRules(rules) {
		p := fmt.Sprintf("agent_approval_rules[%d]", i)
		if r.ID == "" || len(r.ID) > 96 || hasKey(seen, r.ID) {
			return fmt.Errorf("%s.id %q is invalid or duplicated", p, r.ID)
		}
		seen[r.ID] = struct{}{}
		if r.Scope != AgentApprovalRuleWorkspace || (r.ProjectID == "" && r.Workspace == "") {
			return fmt.Errorf("%s requires workspace scope and project_id or workspace", p)
		}
		switch r.Matcher {
		case AgentApprovalMatcherShell:
			if r.ToolName != "bash" && r.ToolName != "pwsh" {
				return fmt.Errorf("%s.tool_name must be bash or pwsh for matcher %q", p, r.Matcher)
			}
		case AgentApprovalMatcherFilesystem:
			if r.ToolName != AgentApprovalFilesystemReadTool {
				return fmt.Errorf("%s.tool_name must be %q for matcher %q", p, AgentApprovalFilesystemReadTool, r.Matcher)
			}
		default:
			return fmt.Errorf("%s.matcher must be %q or %q", p, AgentApprovalMatcherShell, AgentApprovalMatcherFilesystem)
		}
		if r.MatcherVersion != AgentApprovalRuleMatcherVersion {
			return fmt.Errorf("%s.matcher_version must be %d", p, AgentApprovalRuleMatcherVersion)
		}
		for _, f := range [3]struct {
			name, val string
			max       int
		}{
			{"match_key", r.MatchKey, MaxAgentApprovalRuleKeyBytes},
			{"display_pattern", r.DisplayPattern, MaxAgentApprovalCommandBytes},
			{"approved_input", r.ApprovedInput, MaxAgentApprovalCommandBytes},
		} {
			if f.val == "" || len(f.val) > f.max {
				return fmt.Errorf("%s.%s must contain 1-%d bytes", p, f.name, f.max)
			}
		}
		if decoded, err := hex.DecodeString(r.ApprovedArgsHash); err != nil || len(decoded) != 32 || r.CreatedAt.IsZero() {
			return fmt.Errorf("%s requires valid SHA-256 approved_args_hash and created_at", p)
		}
	}
	return nil
}

func NormalizeAgentApprovalMode(value AgentApprovalMode) AgentApprovalMode {
	if mode, err := ParseAgentApprovalMode(string(value)); err == nil {
		return mode
	}
	return AgentApprovalAsk
}

func ParseAgentApprovalMode(value string) (AgentApprovalMode, error) {
	if mode := AgentApprovalMode(strings.ToLower(strings.TrimSpace(value))); mode == AgentApprovalAsk || mode == AgentApprovalWrite || mode == AgentApprovalFullAccess {
		return mode, nil
	}
	return "", fmt.Errorf("agent approval mode must be %q, %q, or %q", AgentApprovalAsk, AgentApprovalWrite, AgentApprovalFullAccess)
}

func normalizeShellEnvironmentMode(value ShellEnvironmentMode) ShellEnvironmentMode {
	if ShellEnvironmentMode(strings.ToLower(strings.TrimSpace(string(value)))) == ShellEnvironmentProcess {
		return ShellEnvironmentProcess
	}
	return ShellEnvironmentAuto
}

type TerminalCommandSettings struct {
	ID      string `toml:"id" json:"id"`
	Name    string `toml:"name" json:"name"`
	Command string `toml:"command" json:"command"`
	Enabled bool   `toml:"enabled" json:"enabled"`
}

func DefaultTerminalCommands() []TerminalCommandSettings {
	return []TerminalCommandSettings{
		{ID: TerminalCommandCodexID, Name: "Codex CLI", Command: DefaultTerminalCodexCommand, Enabled: true},
		{ID: TerminalCommandClaudeID, Name: "Claude Code", Command: DefaultTerminalClaudeCommand, Enabled: true},
	}
}

func preserveTerminalCommandRegistryPresence(s Settings) Settings {
	if s.TerminalCommands != nil {
		s.TerminalCommandsConfigured = true
	} else if s.TerminalCommandsConfigured {
		s.TerminalCommands = []TerminalCommandSettings{}
	}
	return s
}

func normalizeTerminalCommands(commands []TerminalCommandSettings) []TerminalCommandSettings {
	if commands == nil {
		return nil
	}
	out := make([]TerminalCommandSettings, len(commands))
	for i, c := range commands {
		c.ID, c.Name, c.Command = strings.TrimSpace(c.ID), strings.TrimSpace(c.Name), strings.TrimSpace(c.Command)
		out[i] = c
	}
	return out
}

func validateTerminalCommands(commands []TerminalCommandSettings) error {
	seen := make(map[string]struct{}, len(commands))
	for i, c := range normalizeTerminalCommands(commands) {
		p := fmt.Sprintf("terminal_commands[%d]", i)
		if c.ID == "shell" || c.ID == "custom" {
			return fmt.Errorf("%w: %s.id: %q is reserved", ErrInvalidTerminalCommand, p, c.ID)
		}
		if err := validateShortcutItem(ErrInvalidTerminalCommand, p, c.ID, c.Name, c.Command, "command", maxTerminalCommandLineBytes, seen); err != nil {
			return err
		}
	}
	return nil
}

type AgentQuickPromptSettings struct {
	ID       string `toml:"id" json:"id"`
	Name     string `toml:"name" json:"name"`
	Prompt   string `toml:"prompt" json:"prompt"`
	Behavior string `toml:"behavior" json:"behavior"`
	Enabled  bool   `toml:"enabled" json:"enabled"`
}

type AgentQuickPromptRegistry map[string][]AgentQuickPromptSettings

func cloneAgentQuickPrompts(reg AgentQuickPromptRegistry) AgentQuickPromptRegistry {
	if reg == nil {
		return nil
	}
	out := make(AgentQuickPromptRegistry, len(reg))
	for scope, prompts := range reg {
		out[scope] = slices.Clone(prompts)
	}
	return out
}

func normalizeAgentQuickPrompts(reg AgentQuickPromptRegistry) AgentQuickPromptRegistry {
	if reg == nil {
		return nil
	}
	out := make(AgentQuickPromptRegistry, len(reg))
	for rawScope, prompts := range reg {
		norm := make([]AgentQuickPromptSettings, len(prompts))
		for i, p := range prompts {
			p.ID, p.Name, p.Prompt = strings.TrimSpace(p.ID), strings.TrimSpace(p.Name), strings.TrimSpace(p.Prompt)
			p.Behavior = firstNonEmpty(p.Behavior, AgentQuickPromptBehaviorFill)
			norm[i] = p
		}
		out[strings.TrimSpace(rawScope)] = norm
	}
	return out
}

func validateAgentQuickPrompts(reg AgentQuickPromptRegistry) error {
	for scope, prompts := range normalizeAgentQuickPrompts(reg) {
		if err := validateSlugIdentifier(scope, maxShortcutIDRunes); err != nil {
			return fmt.Errorf("%w: agent_quick_prompts scope %q: %v", ErrInvalidAgentQuickPrompt, scope, err)
		}
		seen := make(map[string]struct{}, len(prompts))
		for i, p := range prompts {
			path := fmt.Sprintf("agent_quick_prompts[%q][%d]", scope, i)
			if err := validateShortcutItem(ErrInvalidAgentQuickPrompt, path, p.ID, p.Name, p.Prompt, "prompt", maxAgentQuickPromptBytes, seen); err != nil {
				return err
			}
			if p.Behavior != AgentQuickPromptBehaviorFill && p.Behavior != AgentQuickPromptBehaviorSend {
				return fmt.Errorf("%w: %s.behavior must be %q or %q", ErrInvalidAgentQuickPrompt, path, AgentQuickPromptBehaviorFill, AgentQuickPromptBehaviorSend)
			}
		}
	}
	return nil
}

func validateShortcutItem(errKind error, path, id, name, payload, payloadField string, maxPayloadBytes int, seen map[string]struct{}) error {
	if err := validateSlugIdentifier(id, maxShortcutIDRunes); err != nil {
		return fmt.Errorf("%w: %s.id: %v", errKind, path, err)
	}
	if hasKey(seen, id) {
		return fmt.Errorf("%w: %s.id %q is duplicated", errKind, path, id)
	}
	seen[id] = struct{}{}
	if name == "" || utf8.RuneCountInString(name) > maxShortcutNameRunes {
		return fmt.Errorf("%w: %s.name must contain 1-%d characters", errKind, path, maxShortcutNameRunes)
	}
	if payload == "" || len(payload) > maxPayloadBytes {
		return fmt.Errorf("%w: %s.%s must contain 1-%d bytes", errKind, path, payloadField, maxPayloadBytes)
	}
	return nil
}

func validateSlugIdentifier(value string, maxRunes int) error {
	if value = strings.TrimSpace(value); value == "" || utf8.RuneCountInString(value) > maxRunes {
		return fmt.Errorf("must contain 1-%d characters", maxRunes)
	}
	for i, c := range value {
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || (i > 0 && (c == '-' || c == '_' || c == '.'))) {
			return errors.New("must use lowercase letters, numbers, '.', '_' or '-'")
		}
	}
	return nil
}
