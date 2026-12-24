package config

import (
	"cmp"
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
type CodexSandbox string
type AgentApprovalMode string
type ShellEnvironmentMode = hostruntime.EnvironmentMode

const (
	RuntimeNative      RuntimeID = "native"
	RuntimeCodex       RuntimeID = "codex"
	RuntimeClaude      RuntimeID = "claude"
	RuntimeGrok        RuntimeID = "grok"
	RuntimeAntigravity RuntimeID = "antigravity"

	CodexReadOnly       CodexSandbox = "read-only"
	CodexWorkspaceWrite CodexSandbox = "workspace-write"
	CodexFullAccess     CodexSandbox = "danger-full-access"

	AgentApprovalAsk                AgentApprovalMode = "ask"
	AgentApprovalWrite              AgentApprovalMode = "write"
	AgentApprovalFullAccess         AgentApprovalMode = "full_access"
	AgentApprovalRuleWorkspace                        = "workspace"
	AgentApprovalRuleMatcherVersion                   = 1
	AgentApprovalMatcherShell                         = "shell_command"
	AgentApprovalMatcherFilesystem                    = "filesystem_read_root"
	AgentApprovalFilesystemReadTool                   = "filesystem_read"

	ShellEnvironmentAuto    = hostruntime.EnvironmentAuto
	ShellEnvironmentProcess = hostruntime.EnvironmentProcess
)

var (
	errInvalidAgentRuntime     = errors.New("invalid Agent runtime configuration")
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
	return cmp.Or(s.Sandbox, CodexWorkspaceWrite)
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

func validateRuntimeFields(c *CodexRuntimeSettings, cl *ClaudeRuntimeSettings, g *GrokRuntimeSettings, a *AntigravityRuntimeSettings, want RuntimeID) (count int, hasWant bool, err error) {
	check := func(id RuntimeID, model, profileID, effort string, extra error) {
		count++
		hasWant = hasWant || id == want
		if err != nil || (want != "" && id != want) {
			return
		}
		switch {
		case extra != nil:
			err = extra
		case profileID != "" && (strings.TrimSpace(profileID) != profileID || model != "" || effort != ""):
			err = fmt.Errorf("%w: API profile selection cannot contain CLI model or effort", errInvalidAgentRuntime)
		case profileID == "" && (strings.TrimSpace(model) == "" || model != strings.TrimSpace(model)):
			err = fmt.Errorf("%w: runtime model must be a non-empty identifier without surrounding whitespace", errInvalidAgentRuntime)
		case profileID == "" && effort != strings.TrimSpace(effort):
			err = fmt.Errorf("%w: runtime effort contains surrounding whitespace", errInvalidAgentRuntime)
		}
	}
	if c != nil {
		var extra error
		if sb := c.EffectiveSandbox(); sb != CodexReadOnly && sb != CodexWorkspaceWrite && sb != CodexFullAccess {
			extra = fmt.Errorf("%w: unknown execution sandbox %q", errInvalidAgentRuntime, c.Sandbox)
		}
		check(RuntimeCodex, c.Model, c.ProfileID, c.Effort, extra)
	}
	if cl != nil {
		check(RuntimeClaude, cl.Model, cl.ProfileID, cl.Effort, nil)
	}
	if g != nil {
		var extra error
		if g.ContextWindow < 0 || g.ContextWindow > 10_000_000 {
			extra = fmt.Errorf("%w: Grok context window must be 0 or within 1..10000000 tokens", errInvalidAgentRuntime)
		}
		check(RuntimeGrok, g.Model, "", g.Effort, extra)
	}
	if a != nil {
		check(RuntimeAntigravity, a.Model, "", a.Effort, nil)
	}
	return count, hasWant, err
}

func (p RuntimePreferences) Validate() error {
	if p.Selected != "" && p.Selected != RuntimeNative && !p.Selected.IsExternal() {
		return fmt.Errorf("%w: unknown selected runtime %q", errInvalidAgentRuntime, p.Selected)
	}
	_, _, err := validateRuntimeFields(p.Codex, p.Claude, p.Grok, p.Antigravity, "")
	return err
}
func (s RuntimeSelection) ModelProfileID() string {
	switch {
	case s.Kind == RuntimeCodex && s.Codex != nil:
		return s.Codex.ProfileID
	case s.Kind == RuntimeClaude && s.Claude != nil:
		return s.Claude.ProfileID
	}
	return ""
}
func (s RuntimeSelection) Validate(agentKind string) error {
	count, hasWant, err := validateRuntimeFields(s.Codex, s.Claude, s.Grok, s.Antigravity, s.Kind)
	switch {
	case s.Kind == RuntimeNative && count != 0:
		return fmt.Errorf("%w: Native selection contains external settings", errInvalidAgentRuntime)
	case s.Kind == RuntimeNative:
		return nil
	case !s.Kind.IsExternal():
		return fmt.Errorf("%w: unknown runtime %q", errInvalidAgentRuntime, s.Kind)
	case count != 1:
		return fmt.Errorf("%w: external settings are required exclusively", errInvalidAgentRuntime)
	case !isExternalRuntimeAgentKind(agentKind):
		return fmt.Errorf("%w: external runtime does not support Agent kind %q", errInvalidAgentRuntime, agentKind)
	case !hasWant:
		return fmt.Errorf("%w: %s settings are required", errInvalidAgentRuntime, s.Kind)
	}
	return err
}
func (p RuntimePreferences) Selection(agentKind string) (RuntimeSelection, error) {
	sel := RuntimeSelection{Kind: cmp.Or(p.Selected, RuntimeNative)}
	switch sel.Kind {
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

func mergeAgentRuntimeSettings(parent, child AgentRuntimeSettings) (out AgentRuntimeSettings) {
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
	var m RuntimePreferences
	if parent != nil {
		m = *parent
	}
	if child != nil {
		m = mergePtrStruct(m, *child)
		m.Selected = cmp.Or(child.Selected, m.Selected)
	}
	return new(copyStruct[RuntimePreferences](m))
}
func (s *AgentRuntimeSettings) slots() [3]**RuntimePreferences {
	return [3]**RuntimePreferences{&s.IDE, &s.General, &s.InteractiveStory}
}
func (s *AgentRuntimeSettings) slotPtr(agentKind string) **RuntimePreferences {
	if idx := slices.Index([]string{AgentKindIDE, AgentKindGeneral, AgentKindInteractiveStory}, agentKind); idx >= 0 {
		return s.slots()[idx]
	}
	return nil
}
func (s AgentRuntimeSettings) ForAgent(agentKind string) RuntimePreferences {
	if p := s.slotPtr(agentKind); p != nil && *p != nil {
		return copyStruct[RuntimePreferences](**p)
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
			return fmt.Errorf("%w: custom Agent %q does not support external execution", errInvalidAgentRuntime, def.ID)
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
	out := slices.Clone(rules)
	for i := range out {
		r := &out[i]
		trimStrings(&r.ID, &r.ProjectID, &r.Workspace, &r.MatchKey, &r.DisplayPattern, &r.ApprovedInput, &r.ApprovedContext, &r.SourceRuleID)
		for _, p := range [4]*string{&r.Scope, &r.ToolName, &r.Matcher, &r.ApprovedArgsHash} {
			*p = strings.ToLower(strings.TrimSpace(*p))
		}
	}
	return out
}
func ValidateAgentApprovalRules(rules []AgentApprovalRule) error {
	seen := make(map[string]bool, len(rules))
	for i, r := range NormalizeAgentApprovalRules(rules) {
		p := fmt.Sprintf("agent_approval_rules[%d]", i)
		decoded, hexErr := hex.DecodeString(r.ApprovedArgsHash)
		switch {
		case r.ID == "" || len(r.ID) > 96 || seen[r.ID]:
			return fmt.Errorf("%s.id %q is invalid or duplicated", p, r.ID)
		case r.Scope != AgentApprovalRuleWorkspace || (r.ProjectID == "" && r.Workspace == ""):
			return fmt.Errorf("%s requires workspace scope and project_id or workspace", p)
		case r.Matcher == AgentApprovalMatcherShell && r.ToolName != "bash" && r.ToolName != "pwsh":
			return fmt.Errorf("%s.tool_name must be bash or pwsh for matcher %q", p, r.Matcher)
		case r.Matcher == AgentApprovalMatcherFilesystem && r.ToolName != AgentApprovalFilesystemReadTool:
			return fmt.Errorf("%s.tool_name must be %q for matcher %q", p, AgentApprovalFilesystemReadTool, r.Matcher)
		case r.Matcher != AgentApprovalMatcherShell && r.Matcher != AgentApprovalMatcherFilesystem:
			return fmt.Errorf("%s.matcher must be %q or %q", p, AgentApprovalMatcherShell, AgentApprovalMatcherFilesystem)
		case r.MatcherVersion != AgentApprovalRuleMatcherVersion:
			return fmt.Errorf("%s.matcher_version must be %d", p, AgentApprovalRuleMatcherVersion)
		case r.MatchKey == "" || len(r.MatchKey) > 2<<10 || r.DisplayPattern == "" || len(r.DisplayPattern) > 16<<10 || r.ApprovedInput == "" || len(r.ApprovedInput) > 16<<10:
			return fmt.Errorf("%s match_key, display_pattern, and approved_input must be non-empty and within byte limits", p)
		case hexErr != nil || len(decoded) != 32 || r.CreatedAt.IsZero():
			return fmt.Errorf("%s requires valid SHA-256 approved_args_hash and created_at", p)
		}
		seen[r.ID] = true
	}
	return nil
}
func NormalizeAgentApprovalMode(v AgentApprovalMode) AgentApprovalMode {
	m, _ := ParseAgentApprovalMode(string(v))
	return cmp.Or(m, AgentApprovalAsk)
}
func ParseAgentApprovalMode(value string) (AgentApprovalMode, error) {
	if m := AgentApprovalMode(strings.ToLower(strings.TrimSpace(value))); m == AgentApprovalAsk || m == AgentApprovalWrite || m == AgentApprovalFullAccess {
		return m, nil
	}
	return "", fmt.Errorf("agent approval mode must be %q, %q, or %q", AgentApprovalAsk, AgentApprovalWrite, AgentApprovalFullAccess)
}
func normalizeShellEnvironmentMode(v ShellEnvironmentMode) ShellEnvironmentMode {
	if ShellEnvironmentMode(strings.ToLower(strings.TrimSpace(string(v)))) == ShellEnvironmentProcess {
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
type AgentQuickPromptSettings struct {
	ID       string `toml:"id" json:"id"`
	Name     string `toml:"name" json:"name"`
	Prompt   string `toml:"prompt" json:"prompt"`
	Behavior string `toml:"behavior" json:"behavior"`
	Enabled  bool   `toml:"enabled" json:"enabled"`
}
type AgentQuickPromptRegistry map[string][]AgentQuickPromptSettings

func defaultTerminalCommands() []TerminalCommandSettings {
	return []TerminalCommandSettings{{"codex", "Codex CLI", "codex", true}, {"claude", "Claude Code", "claude", true}}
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
	out := slices.Clone(commands)
	for i := range out {
		trimStrings(&out[i].ID, &out[i].Name, &out[i].Command)
	}
	return out
}
func validateTerminalCommands(commands []TerminalCommandSettings) error {
	seen := make(map[string]bool, len(commands))
	for i, c := range normalizeTerminalCommands(commands) {
		p := fmt.Sprintf("terminal_commands[%d]", i)
		if c.ID == "shell" || c.ID == "custom" {
			return fmt.Errorf("%w: %s.id: %q is reserved", ErrInvalidTerminalCommand, p, c.ID)
		}
		if err := validateShortcutItem(ErrInvalidTerminalCommand, p, c.ID, c.Name, c.Command, "command", 32<<10, seen); err != nil {
			return err
		}
	}
	return nil
}
func normalizeAgentQuickPrompts(reg AgentQuickPromptRegistry) AgentQuickPromptRegistry {
	if reg == nil {
		return nil
	}
	out := make(AgentQuickPromptRegistry, len(reg))
	for rawScope, prompts := range reg {
		norm := slices.Clone(prompts)
		for i := range norm {
			trimStrings(&norm[i].ID, &norm[i].Name, &norm[i].Prompt)
			norm[i].Behavior = firstNonEmpty(norm[i].Behavior, "fill")
		}
		out[strings.TrimSpace(rawScope)] = norm
	}
	return out
}
func validateAgentQuickPrompts(reg AgentQuickPromptRegistry) error {
	for scope, prompts := range normalizeAgentQuickPrompts(reg) {
		if err := validateSlugIdentifier(scope); err != nil {
			return fmt.Errorf("%w: agent_quick_prompts scope %q: %v", ErrInvalidAgentQuickPrompt, scope, err)
		}
		seen := make(map[string]bool, len(prompts))
		for i, p := range prompts {
			path := fmt.Sprintf("agent_quick_prompts[%q][%d]", scope, i)
			if err := validateShortcutItem(ErrInvalidAgentQuickPrompt, path, p.ID, p.Name, p.Prompt, "prompt", 64<<10, seen); err != nil {
				return err
			}
			if p.Behavior != "fill" && p.Behavior != "send" {
				return fmt.Errorf(`%w: %s.behavior must be "fill" or "send"`, ErrInvalidAgentQuickPrompt, path)
			}
		}
	}
	return nil
}
func validateShortcutItem(errKind error, path, id, name, payload, payloadField string, maxPayloadBytes int, seen map[string]bool) error {
	if err := validateSlugIdentifier(id); err != nil {
		return fmt.Errorf("%w: %s.id: %v", errKind, path, err)
	}
	switch {
	case seen[id]:
		return fmt.Errorf("%w: %s.id %q is duplicated", errKind, path, id)
	case name == "" || utf8.RuneCountInString(name) > 128:
		return fmt.Errorf("%w: %s.name must contain 1-128 characters", errKind, path)
	case payload == "" || len(payload) > maxPayloadBytes:
		return fmt.Errorf("%w: %s.%s must contain 1-%d bytes", errKind, path, payloadField, maxPayloadBytes)
	}
	seen[id] = true
	return nil
}
func validateSlugIdentifier(value string) error {
	if value = strings.TrimSpace(value); value == "" || utf8.RuneCountInString(value) > 128 {
		return errors.New("must contain 1-128 characters")
	}
	for i, c := range value {
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || (i > 0 && (c == '-' || c == '_' || c == '.'))) {
			return errors.New("must use lowercase letters, numbers, '.', '_' or '-'")
		}
	}
	return nil
}
