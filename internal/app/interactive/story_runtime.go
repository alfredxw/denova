package interactiveapp

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"denova/internal/agents/prompts"
	"denova/internal/book/lore"
	"denova/internal/interactive"
	"denova/internal/interactive/teller"
	"denova/internal/style"
)

const ResolvedLoreContextMaxBytes = interactive.StoryContextMaxBytes

func (c *Conversation) StoryRuntimeForMeta(meta interactive.StoryMeta) interactive.StoryDirector {
	return LoadStoryRuntimeForMeta(c.novaDir, meta)
}

func LoadStoryRuntimeForMeta(novaDir string, meta interactive.StoryMeta) interactive.StoryDirector {
	rt, tpl := interactive.DefaultStoryDirector(), LoadGamePlanningTemplateForMeta(novaDir, meta)
	rt.ID, rt.Name, rt.Description = tpl.ID, tpl.Name, tpl.Description
	rt.Strategy.PromptMarkdown = interactive.RenderGamePlanningTemplateMarkdown(tpl)
	rt.Strategy.RuleStateConsumptionMode, rt.Strategy.RuleVisibilityMode = meta.CheckSettings.RuleStateConsumptionMode, meta.CheckSettings.RuleVisibilityMode
	rt.ModuleRefs = interactive.DefaultStoryDirectorModuleRefs()
	if meta.ModuleRefs != nil {
		rt.ModuleRefs = interactive.NormalizeStoryDirectorModuleRefs(*meta.ModuleRefs)
	}
	rt.ResolvedSnapshot = interactive.StoryDirectorResolvedSnapshot{}
	return interactive.ResolveStoryDirectorModules(novaDir, rt)
}

func loadPresetWithFallback[T any](novaDir, id, fallbackID, label string, get func(string) (T, error), def T) T {
	if novaDir == "" {
		return def
	}
	if item, err := get(id); err == nil {
		return item
	} else {
		slog.ErrorContext(context.Background(), fmt.Sprintf("[interactive-agent] load %s failed id=%s err=%v", label, id, err))
	}
	if fb, err := get(fallbackID); err == nil {
		return fb
	} else {
		slog.ErrorContext(context.Background(), fmt.Sprintf("[interactive-agent] load fallback %s failed err=%v", label, err))
	}
	return def
}

func LoadGamePlanningTemplateForMeta(novaDir string, meta interactive.StoryMeta) interactive.GamePlanningTemplate {
	return loadPresetWithFallback(novaDir, meta.PlanningTemplateID, interactive.DefaultGamePlanningTemplateID, "planning template",
		interactive.NewGamePlanningTemplateLibrary(novaDir).Get, interactive.DefaultGamePlanningTemplate())
}

func storyDirectorForSnapshot(preset interactive.StoryDirector, snap *interactive.ActorStateSchemaSnapshot) interactive.StoryDirector {
	if snap == nil || len(snap.System.Templates) == 0 {
		return preset
	}
	preset.ActorState = snap.System
	if !preset.ModuleRefs.RuleSystemDisabled && len(snap.TRPGSystem.RuleTemplates) > 0 {
		preset.TRPGSystem = snap.TRPGSystem
	}
	return preset
}

func LoadWritingTeller(novaDir, tellerID string) teller.Definition {
	return loadPresetWithFallback(novaDir, tellerID, style.DefaultID, "narrative style", teller.NewLibrary(novaDir).Get, teller.Definition{})
}

func LoadGameTeller(novaDir, tellerID string) teller.Definition {
	return LoadWritingTeller(novaDir, tellerID)
}

func LoadStoryTeller(novaDir string, meta interactive.StoryMeta) teller.Definition {
	sel, ov := LoadGameTeller(novaDir, meta.StoryTellerID), meta.NarrativeStyleOverrides
	if ov == nil || ov.StyleID != sel.ID {
		return sel
	}
	for i := range sel.Slots {
		if patch, ok := ov.Slots[sel.Slots[i].ID]; ok {
			if patch.Enabled != nil {
				sel.Slots[i].Enabled = *patch.Enabled
			}
			if patch.Content != nil {
				sel.Slots[i].Content = *patch.Content
			}
		}
	}
	return sel
}

func StoryTellerSystemInput(t teller.Definition, styleRules ...[]prompts.StyleRule) prompts.InteractiveStorySystemInstructionInput {
	var rules []prompts.StyleRule
	if len(styleRules) > 0 {
		rules = styleRules[0]
	}
	return prompts.InteractiveStorySystemInstructionInput{
		StoryTellerID: t.ID, StoryTellerName: t.Name, StoryTellerDescription: t.Description,
		StoryTellerSystemPrompt: t.PromptForTargets("system"), StyleRules: rules,
	}
}

func buildInteractiveStoryLoreContext(workspace string, plan *interactive.BranchPlan, userAction string) (string, error) {
	store := lore.NewStore(workspace)
	items, err := store.List()
	if err != nil {
		return "", fmt.Errorf("read interactive-story lore: %w", err)
	}
	index, err := store.IndexGuide()
	if err != nil {
		return "", fmt.Errorf("read interactive-story lore guide: %w", err)
	}
	byName := make(map[string]lore.Item, len(items))
	for _, item := range items {
		byName[strings.ToLower(strings.TrimSpace(item.Name))] = item
	}
	var selected []lore.Item
	seen := map[string]bool{}
	add := func(item lore.Item) {
		if !seen[item.ID] && !index.Guide.IncludesFullBody(item) {
			selected, seen[item.ID] = append(selected, item), true
		}
	}
	if plan != nil {
		for _, name := range interactive.ParseLoreReferences(plan.Markdown) {
			if item, ok := byName[strings.ToLower(strings.TrimSpace(name))]; ok {
				add(item)
			}
		}
	}
	userLower := strings.ToLower(userAction)
	for _, item := range items {
		if name := strings.ToLower(strings.TrimSpace(item.Name)); name != "" && strings.Contains(userLower, name) {
			add(item)
		}
	}
	if len(selected) == 0 {
		return "", nil
	}
	const title = "Current Branch Lore Working Set (source: branch-plan references and current user action, complete)"
	var sb strings.Builder
	fmt.Fprintf(&sb, "## %s\n\n", title)
	for _, item := range selected {
		var blk strings.Builder
		fmt.Fprintf(&blk, "### [[%s]] (%s)\n", strings.TrimSpace(item.Name), strings.TrimSpace(item.Type))
		if brief := strings.TrimSpace(item.BriefDescription); brief != "" {
			fmt.Fprintf(&blk, "Brief: %s\n", brief)
		}
		if content := strings.TrimSpace(item.Content); content != "" {
			blk.WriteString("\n" + content)
		}
		block := strings.TrimSpace(blk.String())
		if sb.Len()+len(block)+2 > ResolvedLoreContextMaxBytes {
			return "", fmt.Errorf("%s exceeds %d bytes in total; the system will not truncate it silently, so shorten lore content, reduce active references, or adjust lore types", title, ResolvedLoreContextMaxBytes)
		}
		sb.WriteString(block + "\n\n")
	}
	return strings.TrimSpace(sb.String()), nil
}
