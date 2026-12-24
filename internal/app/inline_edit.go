package app

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"strings"

	"denova/config"
	"denova/internal/agents/modeltask"
	interactiveapp "denova/internal/app/interactive"
	appsettings "denova/internal/app/settings"
	booklore "denova/internal/book/lore"
	"denova/internal/interactive"
	"denova/internal/interactive/teller"
	projectdomain "denova/internal/project"
	"denova/internal/style"
)

type InlineEditInput struct {
	Mode           modeltask.InlineEditMode
	Instruction    string
	Selection      string
	Before         string
	After          string
	PreviousResult string
	LoreIDs        []string
	IncludeLore    *bool
	IncludeStyle   *bool
	StoryID        string
	Locale         string
}

type InlineEditMeta struct {
	Model     string `json:"model"`
	StyleName string `json:"style_name,omitempty"`
	LoreCount int    `json:"lore_count"`
}

// PreparedInlineEdit holds an immutable snapshot so SSE streaming can outlive the project lease.
type PreparedInlineEdit struct {
	Config    config.Config
	AgentKind string
	Request   modeltask.InlineEditRequest
	Meta      InlineEditMeta
}

func (a *App) PrepareProjectInlineEdit(ctx context.Context, layout projectdomain.Layout, input InlineEditInput) (PreparedInlineEdit, error) {
	req := modeltask.InlineEditRequest{
		Mode: input.Mode, Instruction: input.Instruction, Selection: input.Selection,
		Before: input.Before, After: input.After, PreviousResult: input.PreviousResult,
	}
	if err := modeltask.ValidateInlineEditRequest(req); err != nil {
		return PreparedInlineEdit{}, err
	}
	effectiveCfg, ok := a.configCopy()
	if !ok {
		return PreparedInlineEdit{}, modeltask.ErrInlineEditModelNotConfigured
	}
	activeInteractive := a.projectInteractiveStore(layout.ProjectID)
	effectiveCfg.ProjectID, effectiveCfg.Workspace, effectiveCfg.ProjectStoreDir = layout.ProjectID, layout.ContentRoot, layout.StoreRoot
	dataDir := effectiveCfg.DataDir()
	if layered, err := config.LoadLayeredWithStartupConfigAt(dataDir, layout.ContentRoot, layout.ConfigPath()); err == nil {
		appsettings.ApplyLayered(&effectiveCfg, layered)
		if strings.TrimSpace(layered.Effective.IDEStoryTellerID) != "" {
			effectiveCfg.IDEStoryTellerID = layered.Effective.IDEStoryTellerID
		}
	} else {
		slog.WarnContext(ctx, "[app/inline-edit] load layered settings failed, using runtime defaults", "project_id", layout.ProjectID, "error", err)
	}
	appsettings.ApplyLocale(&effectiveCfg, input.Locale)

	agentKind := config.AgentKindIDE
	if input.Mode == modeltask.InlineEditModeGameTurn {
		agentKind = config.AgentKindInteractiveStory
	}
	modelCfg, err := modeltask.ResolveInlineEditModel(&effectiveCfg, agentKind)
	if err != nil {
		return PreparedInlineEdit{}, err
	}
	includeStyle := input.Mode != modeltask.InlineEditModeLore
	if input.IncludeStyle != nil {
		includeStyle = *input.IncludeStyle
	}
	includeLore := input.IncludeLore == nil || *input.IncludeLore

	var styleName string
	if includeStyle && dataDir != "" {
		styleName, req.StyleGuidance = resolveInlineEditStyleGuidance(ctx, dataDir, layout, effectiveCfg, input, activeInteractive)
	}
	if includeLore && len(input.LoreIDs) > 0 && layout.ContentRoot != "" {
		req.LoreItems = resolveInlineEditLoreItems(ctx, layout.ContentRoot, input.LoreIDs)
	}
	return PreparedInlineEdit{
		Config: effectiveCfg, AgentKind: agentKind, Request: req,
		Meta: InlineEditMeta{Model: modelCfg.Model, StyleName: styleName, LoreCount: len(req.LoreItems)},
	}, nil
}

func (a *App) StreamPreparedInlineEdit(ctx context.Context, prepared PreparedInlineEdit, onDelta func(string) error) (string, error) {
	cfg := prepared.Config
	return modeltask.StreamInlineEdit(ctx, &cfg, prepared.AgentKind, prepared.Request, onDelta)
}

func resolveInlineEditStyleGuidance(ctx context.Context, dataDir string, layout projectdomain.Layout, cfg config.Config, input InlineEditInput, activeInteractive *interactive.Store) (string, string) {
	var def teller.Definition
	switch input.Mode {
	case modeltask.InlineEditModeGameTurn:
		def = interactiveapp.LoadGameTeller(dataDir, resolveGameStoryTellerID(ctx, layout, input.StoryID, activeInteractive))
	case modeltask.InlineEditModeWriting, modeltask.InlineEditModeLore:
		def = interactiveapp.LoadWritingTeller(dataDir, cmp.Or(strings.TrimSpace(cfg.IDEStoryTellerID), style.DefaultID))
	}
	if def.ID == "" {
		return "", ""
	}
	guidance := buildTellerStyleGuidance(dataDir, def)
	if guidance == "" {
		return "", ""
	}
	return cmp.Or(strings.TrimSpace(def.Name), def.ID), guidance
}

func resolveGameStoryTellerID(ctx context.Context, layout projectdomain.Layout, storyID string, activeInteractive *interactive.Store) string {
	storyID = strings.TrimSpace(storyID)
	if storyID == "" || layout.ContentRoot == "" {
		return ""
	}
	store := activeInteractive
	if store == nil {
		store = interactive.NewStore(layout.ContentRoot)
		defer func() {
			if err := store.Close(); err != nil {
				slog.WarnContext(ctx, "[app/inline-edit] close temporary interactive store failed", "project_id", layout.ProjectID, "error", err)
			}
		}()
	}
	index, err := store.Index()
	if err != nil {
		slog.WarnContext(ctx, "[app/inline-edit] read interactive story index failed", "project_id", layout.ProjectID, "story_id", storyID, "error", err)
		return ""
	}
	for _, story := range index.Stories {
		if story.ID == storyID {
			return strings.TrimSpace(story.StoryTellerID)
		}
	}
	return ""
}

func buildTellerStyleGuidance(dataDir string, def teller.Definition) string {
	var parts []string
	if name := strings.TrimSpace(def.Name); name != "" {
		parts = append(parts, fmt.Sprintf("Preset: %s", name))
	}
	if desc := strings.TrimSpace(def.Description); desc != "" {
		parts = append(parts, fmt.Sprintf("Summary: %s", desc))
	}
	if prompt := strings.TrimSpace(def.PromptForTargets("system", "turn_context")); prompt != "" {
		parts = append(parts, prompt)
	}
	globalPaths := append([]string(nil), def.StyleRefs...)
	var legacyContents []string
	for _, rule := range def.StyleRules {
		if scene := strings.ToLower(strings.TrimSpace(rule.Scene)); scene == "全局" || scene == "global" {
			globalPaths = append(globalPaths, rule.StyleRefs...)
			legacyContents = append(legacyContents, rule.StyleContents...)
		}
	}
	if len(globalPaths) > 0 && dataDir != "" {
		lib, seen := style.NewLibrary(dataDir), map[string]bool{}
		for _, refPath := range globalPaths {
			if normalized := style.NormalizeStoragePath(refPath); normalized != "" && !seen[normalized] {
				seen[normalized] = true
				if doc, err := lib.Read(normalized); err == nil {
					if content := strings.TrimSpace(doc.Content); content != "" {
						parts = append(parts, content)
					}
				}
			}
		}
	}
	for _, legacy := range legacyContents {
		if trimmed := strings.TrimSpace(legacy); trimmed != "" {
			parts = append(parts, trimmed)
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n\n"))
}

func resolveInlineEditLoreItems(ctx context.Context, workspace string, loreIDs []string) []modeltask.InlineEditLoreContext {
	capped, seen := make([]string, 0, min(len(loreIDs), modeltask.InlineEditMaxLoreItems)), map[string]bool{}
	for _, raw := range loreIDs {
		if id := strings.TrimSpace(raw); id != "" && !seen[id] {
			seen[id] = true
			capped = append(capped, id)
			if len(capped) >= modeltask.InlineEditMaxLoreItems {
				break
			}
		}
	}
	if len(capped) == 0 {
		return nil
	}
	readResult, err := booklore.NewStore(workspace).ReadMany(capped)
	if err != nil {
		slog.WarnContext(ctx, "[app/inline-edit] read matched lore items failed", "error", err)
		return nil
	}
	result := make([]modeltask.InlineEditLoreContext, 0, len(readResult.Items))
	for _, item := range readResult.Items {
		if !item.Enabled {
			continue
		}
		desc := cmp.Or(strings.TrimSpace(item.BriefDescription), strings.TrimSpace(item.Content))
		result = append(result, modeltask.InlineEditLoreContext{Name: item.Name, Type: item.Type, Description: desc})
	}
	return result
}
