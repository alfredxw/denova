package skills

import (
	"context"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"denova/config"
)

type Invocation struct {
	Name          string
	Instructions  string
	BaseDirectory string
}

type ExplicitResolver interface {
	ResolveExplicitSkills(context.Context, string) ([]Invocation, error)
}

func (inv Invocation) ModelContent() string {
	return runtimeNotice(strings.TrimSpace(inv.Name)) + "\n\n" + strings.TrimSpace(inv.Instructions)
}

func runtimeNotice(name string) string {
	return "[Denova runtime] The user explicitly selected /" + name + ", so the runtime loaded this Skill before the first model request. " +
		"Do not call the `skill` tool only to load the same Skill again; follow the instructions below and continue."
}

// ResolveConfiguredInvocations resolves explicit /<skill-name> mentions against
// one Agent's effective configuration.
func ResolveConfiguredInvocations(ctx context.Context, cfg *config.Config, agentKind, message string) ([]Invocation, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if cfg == nil || !config.ResolveAgentTools(cfg, agentKind).Allows(config.AgentToolSkills) {
		return nil, nil
	}
	mode, overrides, _ := config.ResolveActiveAgentSkillPolicy(cfg, agentKind)
	backend := NewAgentBackendWithPolicy(NewDirectories(cfg.SkillsDir, cfg.DataDir(), cfg.Workspace), agentKind, overrides, mode == config.AgentSkillPolicyExplicit)
	maxBytes := config.ResolveAgentContext(cfg, agentKind).MaxFragmentBytes
	resolved := backend.ResolveExplicitInvocations(ctx, message)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := make([]Invocation, 0, len(resolved))
	for _, skill := range resolved {
		limit := maxBytes - len(runtimeNotice(skill.Name)) - 2
		instr := FormatForModel(skill, limit)
		if limit <= 0 || !strings.HasPrefix(instr, "# Skill: "+skill.Name) {
			return nil, fmt.Errorf("explicit Skill %q cannot fit the configured context fragment limit", skill.Name)
		}
		out = append(out, Invocation{Name: skill.Name, Instructions: instr, BaseDirectory: skill.BaseDirectory})
	}
	return out, nil
}

// ResolveExplicitInvocations returns active Skills explicitly referenced as
// /<skill-name> anywhere in message in first-occurrence order without duplicates.
func (b *Backend) ResolveExplicitInvocations(ctx context.Context, message string) []Skill {
	if b == nil || strings.TrimSpace(message) == "" {
		return nil
	}
	available := map[string]Skill{}
	for _, r := range b.activeRecords(ctx) {
		available[r.skill.Name] = r.skill
	}
	if len(available) == 0 {
		return nil
	}
	isBoundaryByte := func(c byte) bool {
		return !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' || c == '/' || c == '\\')
	}
	seen := map[string]bool{}
	var resolved []Skill
	for i := 0; i < len(message); i++ {
		if message[i] != '/' || (i > 0 && !isBoundaryByte(message[i-1])) {
			continue
		}
		start, end := i+1, i+1
		for end < len(message) {
			r, sz := utf8.DecodeRuneInString(message[end:])
			if !unicode.IsLetter(r) && !unicode.IsNumber(r) && !unicode.IsMark(r) && r != '\u200c' && r != '\u200d' && r != '_' && r != '-' {
				break
			}
			end += sz
		}
		if end == start || (end < len(message) && !isBoundaryByte(message[end])) {
			continue
		}
		name := message[start:end]
		if skill, ok := available[name]; ok && !seen[name] {
			seen[name] = true
			resolved = append(resolved, skill)
		}
		i = end - 1
	}
	return resolved
}

// FormatForModel formats one Skill within maxBytes (complete formatted output).
func FormatForModel(skill Skill, maxBytes int) string {
	content := strings.TrimSpace(skill.Content)
	prefix := fmt.Sprintf("# Skill: %s\n\nDescription: %s\nContext mode: %s\nReference root: skill://%s/references/\n\n",
		skill.Name, skill.Description, skill.Context, skill.Name)
	full := prefix + content
	if maxBytes <= 0 || len(full) <= maxBytes {
		return full
	}
	const marker = "\n\n[Skill instructions truncated at configured context fragment limit]"
	bodyLimit := maxBytes - len(prefix) - len(marker)
	if bodyLimit <= 0 {
		return truncateUTF8Bytes(full, maxBytes)
	}
	return prefix + strings.TrimSpace(truncateUTF8Bytes(content, bodyLimit)) + marker
}

func truncateUTF8Bytes(s string, limit int) string {
	if limit <= 0 || len(s) <= limit {
		return s
	}
	s = s[:limit]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}
