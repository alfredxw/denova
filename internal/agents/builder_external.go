package agents

import (
	"context"
	"fmt"
	"strings"

	"denova/config"
	"denova/internal/agents/agentprofile"
	"denova/internal/agents/conversationconfig"
	agentinteractive "denova/internal/agents/interactive"
	"denova/internal/agents/lifecycle"
	"denova/internal/agents/prompts"
	"denova/internal/agents/runtime/external"
	"denova/internal/agents/toolruntime"
	producttools "denova/internal/agents/tools"
	"denova/internal/book"

	agentcontext "github.com/alfredxw/denova/agent/context"
	agenthistory "github.com/alfredxw/denova/agent/context/history"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
	publictools "github.com/alfredxw/denova/agent/tool/builtin"
)

// ExternalAssembly prepares product context and tools for an external turn.
type ExternalAssembly struct {
	Composition  prompts.SystemPromptComposition
	Tools        []agenttool.ToolDefinition
	Context      agentcontext.ContextSource
	ToolSettings config.ResolvedAgentToolSettings
	pluginTools  agenttool.Toolset
}

func (a ExternalAssembly) PrepareContext(ctx context.Context, result agentcontext.Result, selection *config.RuntimeSelection) (string, string, error) {
	fragments, err := agentcontext.ExportLifecycleFragments(result)
	if err != nil {
		return "", "", err
	}
	if a.Context != nil {
		shared, err := a.Context.Materialize(ctx, agentcontext.ContextRequest{})
		if err != nil {
			return "", "", err
		}
		fragments = append(fragments, shared...)
	}
	var standing, workspace, prefixes strings.Builder
	standingRules := selection != nil && external.StandingInstructionsSupported(selection.Kind)
	for _, f := range fragments {
		if f.Placement == agentschema.ContextAuditOnly {
			continue
		}
		content := f.Content
		if len(content) > f.HardLimit {
			return "", "", fmt.Errorf("external context exceeds source limit: %s", f.Source)
		}
		target := &workspace
		switch f.Placement {
		case agentschema.ContextLeadingMessage, agentschema.ContextStateMessage:
			if standingRules && lifecycle.StandingProjectInstructions(f) {
				target = &standing
			}
		case agentschema.ContextFinalUserPrefix:
			target, content = &prefixes, agenthistory.RenderContextFragment(f)
		case agentschema.ContextFinalUserMessage, agentschema.ContextCompactionCheckpoint:
			return "", "", fmt.Errorf("unsupported external shared context placement %q", f.Placement)
		default:
			return "", "", fmt.Errorf("unknown external context placement %q", f.Placement)
		}
		target.WriteString("\n\n" + content)
	}
	return a.Composition.Instruction() + standing.String(), workspace.String() + prefixes.String() + "\n\n", nil
}

func (a ExternalAssembly) PrepareTools(ctx context.Context) ([]agenttool.ToolDefinition, error) {
	defs := append([]agenttool.ToolDefinition(nil), a.Tools...)
	if a.pluginTools != nil {
		plugins, err := a.pluginTools.PrepareTools(ctx, agenttool.ToolRequest{})
		if err != nil {
			return nil, fmt.Errorf("prepare external plugin tools: %w", err)
		}
		defs = append(defs, plugins...)
	}
	return defs, producttools.Validate(ctx, defs)
}

func BuildExternalConversationAssembly(ctx context.Context, cfg *config.Config, state *book.State, teller prompts.IDEStoryTeller, kind string, host AgentHostCapabilities) (ExternalAssembly, error) {
	if cfg == nil || !host.Interactive {
		return ExternalAssembly{}, conversationconfig.ErrRuntimeCapabilityUnsupported
	}
	catalog := toolruntime.NewCatalogWithContext(ctx, cfg)
	var comp prompts.SystemPromptComposition
	var factory producttools.Factory
	var err error
	switch kind {
	case config.AgentKindIDE:
		comp, err = prompts.ComposeInstruction(cfg, state, teller)
		factory = catalog.IDE()
	case config.AgentKindGeneral:
		comp, err = prompts.ComposeGeneralInstruction(cfg)
		factory = catalog.Configuration()
	default:
		return ExternalAssembly{}, conversationconfig.ErrRuntimeCapabilityUnsupported
	}
	if err != nil {
		return ExternalAssembly{}, err
	}
	return buildExternalAssembly(ctx, cfg, state, kind, comp, factory, host)
}

func BuildExternalGameAssembly(ctx context.Context, cfg *config.Config, state *book.State, teller prompts.InteractiveStorySystemInstructionInput, host AgentHostCapabilities, tools agentinteractive.InteractiveStoryToolContext) (ExternalAssembly, error) {
	comp, err := prompts.ComposeInteractiveStoryInstruction(cfg, state, teller)
	if err != nil {
		return ExternalAssembly{}, err
	}
	return buildExternalAssembly(ctx, cfg, state, config.AgentKindInteractiveStory, comp,
		toolruntime.NewCatalogWithContext(ctx, cfg).InteractiveStory(toolruntime.ProjectInteractiveContext(tools)), host)
}

func buildExternalAssembly(ctx context.Context, cfg *config.Config, state *book.State, kind string, comp prompts.SystemPromptComposition, factory producttools.Factory, host AgentHostCapabilities) (ExternalAssembly, error) {
	if err := comp.ValidateForAgent(kind); err != nil {
		return ExternalAssembly{}, err
	}
	settings := ExternalConversationToolSettings(kind)
	prompt, rawTools, err := buildAgentTools(ctx, cfg, kind, comp, settings, true, host.RootTools, host.ReadAdapters, factory)
	if err != nil {
		return ExternalAssembly{}, err
	}
	var asks []agenttool.ToolDefinition
	if kind != config.AgentKindInteractiveStory {
		if asks, err = publictools.Ask().PrepareTools(ctx, agenttool.ToolRequest{}); err != nil {
			return ExternalAssembly{}, err
		}
	}
	defs := make([]agenttool.ToolDefinition, 0, len(rawTools)+len(asks))
	for _, d := range rawTools {
		info, err := d.Tool.Info(ctx)
		if err != nil {
			return ExternalAssembly{}, err
		}
		if info.Name != "glob" && info.Name != "grep" {
			defs = append(defs, d)
		}
	}
	if defs, err = agentprofile.ApplyToolGuidance(ctx, cfg, kind, append(defs, asks...)); err != nil {
		return ExternalAssembly{}, err
	}
	if err := producttools.Validate(ctx, defs); err != nil {
		return ExternalAssembly{}, err
	}
	_, source, err := buildProductContext(cfg, kind, state)
	if err != nil {
		return ExternalAssembly{}, err
	}
	return ExternalAssembly{Composition: prompt, Tools: defs, Context: source, ToolSettings: settings, pluginTools: host.PluginTools}, nil
}

func ExternalConversationToolSettings(kind string) config.ResolvedAgentToolSettings {
	settings := config.ResolveAgentTools(&config.Config{AgentTools: config.DefaultAgentToolSettings()}, kind)
	settings[config.AgentToolTodo] = true
	for _, cap := range []string{config.AgentToolDelegation, config.AgentToolScript, config.AgentToolShell, config.AgentToolWebSearch, config.AgentToolWebFetch, config.AgentToolBrowser} {
		settings[cap] = false
	}
	return settings
}
