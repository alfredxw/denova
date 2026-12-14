// Package skillassembly projects one effective Skill catalog into prompt, tool, and reference-read surfaces.
package skillassembly

import (
	"context"
	"fmt"

	"denova/config"
	"denova/internal/agents/prompts"
	novaskills "denova/internal/agents/skills"
	agenttoolruntime "denova/internal/agents/toolruntime"
	producttools "denova/internal/agents/tools"

	agenttool "github.com/alfredxw/denova/agent/tool"
)

type Assembly struct {
	SystemPrompt prompts.SystemPromptComposition
	Tools        []agenttool.ToolDefinition
	ReadAdapters []producttools.ReadAdapterBinding
}

func Build(ctx context.Context, cfg *config.Config, agentKind string, enabled bool, settings config.ResolvedAgentToolSettings, systemPrompt prompts.SystemPromptComposition) (Assembly, error) {
	asm := Assembly{SystemPrompt: systemPrompt}
	if !enabled || !settings.Allows(config.AgentToolSkills) || cfg == nil {
		return asm, nil
	}
	mode, overrides, _ := config.ResolveActiveAgentSkillPolicy(cfg, agentKind)
	backend := novaskills.NewAgentBackendWithPolicy(novaskills.NewDirectories(cfg.SkillsDir, cfg.DataDir(), cfg.Workspace), agentKind, overrides, mode == config.AgentSkillPolicyExplicit)
	available, err := backend.List(ctx)
	if err != nil {
		return Assembly{}, fmt.Errorf("list available Skills for Agent %s: %w", agentKind, err)
	}
	if len(available) == 0 {
		return asm, nil
	}
	entries := make([]prompts.SkillCatalogEntry, len(available))
	for i, item := range available {
		entries[i] = prompts.SkillCatalogEntry{Name: item.Name, Description: item.Description}
	}
	if asm.SystemPrompt, err = prompts.AppendSkillsCatalogPrompt(cfg, systemPrompt, entries); err != nil {
		return Assembly{}, fmt.Errorf("append Skill catalog for Agent %s: %w", agentKind, err)
	}
	catalog := agenttoolruntime.NewCatalog(cfg)
	canonical, err := catalog.Skill(ctx, backend, config.ResolveAgentContext(cfg, agentKind).MaxFragmentBytes)
	if err != nil {
		return Assembly{}, fmt.Errorf("create canonical Skill descriptor for Agent %s: %w", agentKind, err)
	}
	if canonical.Tool == nil {
		return Assembly{}, fmt.Errorf("create Skill tool for Agent %s: expected one canonical tool", agentKind)
	}
	if err := canonical.Validate(ctx); err != nil {
		return Assembly{}, fmt.Errorf("validate Skill tool for Agent %s: %w", agentKind, err)
	}
	refAdapter, err := catalog.SkillReference(backend)
	if err != nil {
		return Assembly{}, fmt.Errorf("create Skill reference adapter for Agent %s: %w", agentKind, err)
	}
	asm.Tools, asm.ReadAdapters = []agenttool.ToolDefinition{canonical}, []producttools.ReadAdapterBinding{refAdapter}
	return asm, nil
}
