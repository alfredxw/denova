package config

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	TerminalCommandCodexID       = "codex"
	TerminalCommandClaudeID      = "claude"
	DefaultTerminalCodexCommand  = "codex"
	DefaultTerminalClaudeCommand = "claude"

	AgentQuickPromptBehaviorFill = "fill"
	AgentQuickPromptBehaviorSend = "send"

	maxShortcutIDRunes          = 128
	maxShortcutNameRunes        = 128
	maxTerminalCommandLineBytes = 32 * 1024
	maxAgentQuickPromptBytes    = 64 * 1024
)

var (
	ErrInvalidTerminalCommand  = errors.New("invalid terminal command configuration")
	ErrInvalidAgentQuickPrompt = errors.New("invalid Agent quick prompt configuration")
)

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
	if value = strings.TrimSpace(value); value == "" {
		return errors.New("is required")
	}
	if utf8.RuneCountInString(value) > maxRunes {
		return fmt.Errorf("exceeds %d characters", maxRunes)
	}
	for i, c := range value {
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || (i > 0 && (c == '-' || c == '_' || c == '.')) {
			continue
		}
		return errors.New("must use lowercase letters, numbers, '.', '_' or '-'")
	}
	return nil
}
