// Package agents wires Denova's Writing, General, Interactive Story, and Image
// Agent definitions on top of the public Agent lifecycle runtime.
package agents

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"denova/config"
	"denova/internal/agents/agentprofile"
	agentchat "denova/internal/agents/chat"
	agentcompaction "denova/internal/agents/context/compaction"
	agentdelegation "denova/internal/agents/delegation"
	agentinteractive "denova/internal/agents/interactive"
	agentlifecycle "denova/internal/agents/lifecycle"
	"denova/internal/agents/modelio"
	"denova/internal/agents/prompts"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/scripttools"
	"denova/internal/agents/skillassembly"
	"denova/internal/agents/toolresult"
	agenttoolruntime "denova/internal/agents/toolruntime"
	producttools "denova/internal/agents/tools"
	"denova/internal/book"

	"github.com/alfredxw/denova/agent"
	agentcontext "github.com/alfredxw/denova/agent/context"
	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentgoal "github.com/alfredxw/denova/agent/engine/goal"
	agentmiddleware "github.com/alfredxw/denova/agent/engine/middleware"
	agentmodel "github.com/alfredxw/denova/agent/model"
	"github.com/alfredxw/denova/agent/model/providers"
	agentstream "github.com/alfredxw/denova/agent/model/stream"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
	publictools "github.com/alfredxw/denova/agent/tool/builtin"
	agentpermission "github.com/alfredxw/denova/agent/tool/permission"
	agenttoolresult "github.com/alfredxw/denova/agent/tool/result"
)

type (
	Definition          = agent.Definition
	Message             = agentschema.Message
	ToolArtifactBackend = agenttool.ToolArtifactBackend
	StreamReader[T any] = agentstream.StreamReader[T]
)

const (
	RoleUser      = agentschema.User
	RoleAssistant = agentschema.Assistant
	RoleTool      = agentschema.ToolRole
)

var (
	UserMessage      = agentschema.UserMessage
	AssistantMessage = agentschema.AssistantMessage
)

func StreamReaderFromArray[T any](values []T) *StreamReader[T] {
	return agentstream.StreamReaderFromArray(values)
}

// AgentHostCapabilities are runtime surfaces supplied by the caller.
type AgentHostCapabilities struct {
	Interactive  bool
	PluginTools  agenttool.Toolset
	RootTools    []agenttool.ToolDefinition
	ReadAdapters []producttools.ReadAdapterBinding
}

func BuildDefinitionWithCompositionForHost(ctx context.Context, cfg *config.Config, state *book.State, teller prompts.IDEStoryTeller, host AgentHostCapabilities) (agent.Definition, prompts.SystemPromptComposition, error) {
	comp, err := prompts.ComposeInstruction(cfg, state, teller)
	if err != nil {
		return agent.Definition{}, prompts.SystemPromptComposition{}, err
	}
	return buildRootAgent(ctx, cfg, state, host, config.AgentKindIDE, "DenovaAgent", "AI novel-writing assistant", comp, agenttoolruntime.NewCatalog(cfg).IDE(), nil, false)
}

func BuildGeneralDefinitionWithCompositionForHost(ctx context.Context, cfg *config.Config, state *book.State, host AgentHostCapabilities) (agent.Definition, prompts.SystemPromptComposition, error) {
	comp, err := prompts.ComposeGeneralInstruction(cfg)
	if err != nil {
		return agent.Definition{}, prompts.SystemPromptComposition{}, err
	}
	return buildRootAgent(ctx, cfg, state, host, config.AgentKindGeneral, "DenovaGeneralAgent", "General-purpose project Agent", comp, agenttoolruntime.NewCatalog(cfg).Configuration(), nil, false)
}

func BuildInteractiveStoryDefinitionWithCompositionForHost(ctx context.Context, cfg *config.Config, state *book.State, teller prompts.InteractiveStorySystemInstructionInput, host AgentHostCapabilities, toolContexts ...agentinteractive.InteractiveStoryToolContext) (agent.Definition, prompts.SystemPromptComposition, error) {
	comp, err := prompts.ComposeInteractiveStoryInstruction(cfg, state, teller)
	if err != nil {
		return agent.Definition{}, prompts.SystemPromptComposition{}, err
	}
	handlers := []agentmiddleware.Middleware{agenttoolruntime.NewInteractiveStoryMiddleware()}
	if len(toolContexts) > 0 && toolContexts[0].TurnResultReady != nil {
		handlers = append(handlers, agentinteractive.NewTurnProtocolMiddleware(toolContexts[0]))
	}
	return buildRootAgent(ctx, cfg, state, host, config.AgentKindInteractiveStory, "DenovaInteractiveStoryAgent", "AI interactive-story narrator", comp, agenttoolruntime.NewCatalog(cfg).InteractiveStory(agenttoolruntime.ProjectInteractiveContext(toolContexts...)), handlers, false)
}

func BuildImageDefinitionWithComposition(ctx context.Context, cfg *config.Config, state *book.State, systemPrompt string) (agent.Definition, prompts.SystemPromptComposition, error) {
	comp, err := prompts.ComposeImageInstruction(cfg, state, systemPrompt)
	if err != nil {
		return agent.Definition{}, prompts.SystemPromptComposition{}, err
	}
	return buildRootAgent(ctx, cfg, state, AgentHostCapabilities{}, config.AgentKindImage, "DenovaImageAgent", "AI image-generation assistant", comp, agenttoolruntime.NewCatalog(cfg).Image(), nil, true)
}

func buildRootAgent(
	ctx context.Context, cfg *config.Config, state *book.State, host AgentHostCapabilities,
	kind, name, desc string, comp prompts.SystemPromptComposition,
	factory producttools.Factory, extraMW []agentmiddleware.Middleware, disableTodos bool,
) (agent.Definition, prompts.SystemPromptComposition, error) {
	if err := comp.ValidateForAgent(kind); err != nil {
		return agent.Definition{}, prompts.SystemPromptComposition{}, err
	}
	projectCtx, defCtx, err := buildProductContext(cfg, kind, state)
	if err != nil {
		return agent.Definition{}, prompts.SystemPromptComposition{}, err
	}
	modelCfg, err := modelio.ConfigForAgent(cfg, kind)
	if err != nil {
		return agent.Definition{}, prompts.SystemPromptComposition{}, fmt.Errorf("resolve model configuration: %w", err)
	}
	chatModel, err := modelio.NewChatModel(ctx, modelCfg)
	if err != nil {
		return agent.Definition{}, prompts.SystemPromptComposition{}, fmt.Errorf("create model: %w", err)
	}
	modelID, err := providers.ModelIdentity(modelCfg)
	if err != nil {
		return agent.Definition{}, prompts.SystemPromptComposition{}, fmt.Errorf("resolve model capability identity: %w", err)
	}

	toolSettings := config.ResolveAgentTools(cfg, kind)
	resolvedRootModel := config.ResolveAgentModel(cfg, kind)
	ctxWindow := resolvedRootModel.ContextWindowTokens
	maxInputBytes := config.ResolveAgentContext(cfg, kind).MaxProviderInputBytes
	prompt, tools, middlewares, err := buildChatAssembly(ctx, cfg, kind, kind, comp, modelCfg, toolSettings, true, extraMW, host.RootTools, host.ReadAdapters, factory, ctxWindow, maxInputBytes)
	if err != nil {
		return agent.Definition{}, prompts.SystemPromptComposition{}, err
	}

	var taskAgents []agentdelegation.Child
	if toolSettings.Allows(config.AgentToolDelegation) {
		var subConfigs []config.SubAgentConfig
		if cfg != nil {
			subConfigs = cfg.SubAgents
		}
		if taskAgents, err = buildConfiguredSubAgents(ctx, cfg, kind, comp, toolSettings, projectCtx, host.PluginTools, factory, agentprofile.FilterSubAgents(cfg, kind, subConfigs)); err != nil {
			return agent.Definition{}, prompts.SystemPromptComposition{}, err
		}
		if agentprofile.IncludeGeneralSubAgent(cfg, kind, config.GeneralSubAgentEnabled(cfg, kind)) {
			gp, gt, gmw, err := buildChatAssembly(ctx, cfg, producttools.GeneralSubAgentName, kind, comp, modelCfg, toolSettings, true, nil, nil, nil, factory, ctxWindow, maxInputBytes)
			if err != nil {
				return agent.Definition{}, prompts.SystemPromptComposition{}, fmt.Errorf("assemble general-purpose child Agent tools: %w", err)
			}
			general, err := buildChildDefinition(cfg, kind, producttools.GeneralSubAgentName,
				"Use for an independently scoped research, code-investigation, or multi-step execution task that returns findings to the parent Agent.",
				gp, projectCtx, chatModel, modelID, ctxWindow, modelMaxOutputTokens(resolvedRootModel.MaxTokens), host.PluginTools, gt, gmw)
			if err != nil {
				return agent.Definition{}, prompts.SystemPromptComposition{}, fmt.Errorf("create general-purpose child Agent: %w", err)
			}
			taskAgents = append([]agentdelegation.Child{general}, taskAgents...)
		}
	}

	var builtins []agentschema.CapabilityIdentity
	addBuiltin := func(bName string, ts agenttool.Toolset) error {
		prepared, err := ts.PrepareTools(ctx, agenttool.ToolRequest{})
		if err != nil {
			return fmt.Errorf("prepare %s tool: %w", bName, err)
		}
		tools, builtins = append(tools, prepared...), append(builtins, ts.Identity())
		return nil
	}
	if !disableTodos && toolSettings.Allows(config.AgentToolTodo) {
		if err := addBuiltin("todo", publictools.Todo()); err != nil {
			return agent.Definition{}, prompts.SystemPromptComposition{}, err
		}
	}
	if host.Interactive && toolSettings.Allows(config.AgentToolAsk) && (kind == config.AgentKindGeneral || kind == config.AgentKindIDE) {
		if err := addBuiltin("ask", publictools.Ask()); err != nil {
			return agent.Definition{}, prompts.SystemPromptComposition{}, err
		}
	}
	if tools, err = agentprofile.ApplyToolGuidance(ctx, cfg, kind, tools); err != nil {
		return agent.Definition{}, prompts.SystemPromptComposition{}, err
	}
	manifest := config.ResolveAgentToolManifestForGOOS(toolSettings, kind, "", toolresult.LimitBytes(cfg))
	if err := producttools.ValidateAgainstManifest(ctx, tools, manifest); err != nil {
		return agent.Definition{}, prompts.SystemPromptComposition{}, err
	}
	compaction, err := agentcompaction.NewAgentManager(cfg, kind)
	if err != nil {
		return agent.Definition{}, prompts.SystemPromptComposition{}, fmt.Errorf("create Agent Compaction manager kind=%s: %w", kind, err)
	}
	permission, err := newPermissionPolicy(cfg, kind, false)
	if err != nil {
		return agent.Definition{}, prompts.SystemPromptComposition{}, fmt.Errorf("create Agent Permission policy kind=%s: %w", kind, err)
	}
	// Game never exposes Goal authority.
	var goalManager agentgoal.GoalManager
	if kind == config.AgentKindGeneral || kind == config.AgentKindIDE {
		goalManager = agentlifecycle.NewGoalManager()
	}
	projID, ws := cfgProjectAndWorkspace(cfg)
	defTools, err := buildCombinedToolset(denovaCapabilityIdentity("denova.tools", struct {
		Kind, ProjectID, Workspace string
		Settings                   config.ResolvedAgentToolSettings
		Builtins                   []agentschema.CapabilityIdentity
	}{kind, projID, ws, toolSettings, builtins}), tools, host.PluginTools)
	if err != nil {
		return agent.Definition{}, prompts.SystemPromptComposition{}, fmt.Errorf("construct root Agent Toolset kind=%s: %w", kind, err)
	}
	if len(taskAgents) > 0 {
		valID, validateManifest, err := producttools.ManifestValidator(manifest)
		if err != nil {
			return agent.Definition{}, prompts.SystemPromptComposition{}, fmt.Errorf("identify Agent tool manifest kind=%s: %w", kind, err)
		}
		subPar := 0
		if cfg != nil {
			subPar = cfg.AgentSubAgentParallelism
		}
		if defTools, err = agentdelegation.NewCatalog(defTools, agentdelegation.Config{
			Capability: config.AgentToolDelegation, MaxResultBytes: toolresult.LimitBytes(cfg),
			Parallelism:        clampPositive(subPar, config.DefaultAgentSubAgentParallelism, config.MaxAgentSubAgentParallelism),
			ValidationIdentity: valID, Validate: validateManifest,
		}, taskAgents...); err != nil {
			return agent.Definition{}, prompts.SystemPromptComposition{}, fmt.Errorf("create durable task Toolset: %w", err)
		}
	}
	return agent.Definition{
		Key: "denova." + kind, Name: name, Description: desc,
		Model: chatModel, ModelIdentity: modelID, Instructions: prompt.Instruction(),
		Context: defCtx, Tools: defTools, Middlewares: identifyDenovaMiddlewares(kind, cfg, middlewares),
		ResultProcessor: agenttoolresult.Standard(agenttoolresult.Policy{MaxBytes: toolresult.LimitBytes(cfg), ContextWindowTokens: ctxWindow}),
		Compaction:      compaction, Elision: agentcompaction.NewElisionPolicyForModel(cfg, kind, ctxWindow),
		Goal: goalManager, Permission: permission, Execution: agentExecutionPolicy(cfg),
	}, prompt, nil
}

func buildProductContext(cfg *config.Config, kind string, state *book.State) (agentcontext.ContextSource, agentcontext.ContextSource, error) {
	project, err := agentlifecycle.NewProjectInstructionsContextSource(cfg, kind, state)
	if err != nil {
		return nil, nil, fmt.Errorf("create project instructions context for Agent %s: %w", kind, err)
	}
	combined, err := agentcontext.CombineContextSources(project, agentprofile.ContextSource(cfg, kind))
	if err != nil {
		return nil, nil, fmt.Errorf("compose ContextSource for Agent %s: %w", kind, err)
	}
	return project, combined, nil
}

func newPermissionPolicy(cfg *config.Config, agentKind string, nonInteractive bool) (agentpermission.PermissionPolicy, error) {
	mode := config.AgentApprovalAsk
	var rules []config.AgentApprovalRule
	if cfg != nil {
		mode, rules = config.NormalizeAgentApprovalMode(cfg.AgentApprovalMode), config.NormalizeAgentApprovalRules(cfg.AgentApprovalRules)
	}
	projID, ws := cfgProjectAndWorkspace(cfg)
	return agentlifecycle.NewPermissionPolicy(agentlifecycle.PermissionConfig{
		Mode: mode, AgentKind: agentKind, ProjectID: projID, Workspace: ws, NonInteractive: nonInteractive, Rules: rules,
	})
}

func buildCombinedToolset(id agentschema.CapabilityIdentity, tools []agenttool.ToolDefinition, pluginTools agenttool.Toolset) (agenttool.Toolset, error) {
	ts, err := agenttool.StaticToolsIdentified(id, tools...)
	if err != nil || pluginTools == nil {
		return ts, err
	}
	return agenttool.CombineToolsets(ts, pluginTools)
}

func buildAgentTools(
	ctx context.Context, cfg *config.Config, kind string, comp prompts.SystemPromptComposition,
	settings config.ResolvedAgentToolSettings, enableSkills bool,
	extraTools []agenttool.ToolDefinition, readAdapters []producttools.ReadAdapterBinding, factory producttools.Factory,
) (prompts.SystemPromptComposition, []agenttool.ToolDefinition, error) {
	catalog := agenttoolruntime.NewCatalogWithContext(ctx, cfg)
	skills, err := skillassembly.Build(ctx, cfg, kind, enableSkills, settings, comp)
	if err != nil {
		return prompts.SystemPromptComposition{}, nil, err
	}
	tools := append([]agenttool.ToolDefinition(nil), extraTools...)
	adapters := append(skills.ReadAdapters, readAdapters...)
	for _, build := range []func() ([]agenttool.ToolDefinition, error){
		func() ([]agenttool.ToolDefinition, error) { return catalog.Workspace(settings, adapters...) },
		func() ([]agenttool.ToolDefinition, error) { return skills.Tools, nil },
		func() ([]agenttool.ToolDefinition, error) {
			if factory == nil {
				return nil, nil
			}
			return factory(settings)
		},
		func() ([]agenttool.ToolDefinition, error) { return catalog.WebAccess(settings) },
		func() ([]agenttool.ToolDefinition, error) { return catalog.Browser(ctx, settings) },
		func() ([]agenttool.ToolDefinition, error) {
			if !settings.Allows(config.AgentToolScript) {
				return nil, nil
			}
			def, err := scripttools.Immediate(cfg)
			return []agenttool.ToolDefinition{def}, err
		},
	} {
		added, err := build()
		if err != nil {
			return prompts.SystemPromptComposition{}, nil, err
		}
		tools = append(tools, added...)
	}
	return skills.SystemPrompt, tools, producttools.Validate(ctx, tools)
}

func buildChatAssembly(
	ctx context.Context, cfg *config.Config, kind, policyKind string, comp prompts.SystemPromptComposition,
	modelCfg providers.ModelConfig, settings config.ResolvedAgentToolSettings, enableSkills bool,
	extraMW []agentmiddleware.Middleware, extraTools []agenttool.ToolDefinition, readAdapters []producttools.ReadAdapterBinding,
	factory producttools.Factory, ctxWindow, maxInputBytes int,
) (prompts.SystemPromptComposition, []agenttool.ToolDefinition, []agentmiddleware.Middleware, error) {
	_, ws := cfgProjectAndWorkspace(cfg)
	prompt, tools, err := buildAgentTools(ctx, cfg, kind, comp, settings, enableSkills, extraTools, readAdapters, factory)
	if err != nil {
		return prompts.SystemPromptComposition{}, nil, nil, err
	}
	if strings.TrimSpace(policyKind) == "" {
		policyKind = kind
	}
	mws := append([]agentmiddleware.Middleware(nil), extraMW...)
	mws = append(mws,
		agenttoolruntime.NewOrchestratorMiddleware(agenttoolruntime.OrchestratorConfig{
			AgentKind: kind, PolicyKind: policyKind, ToolSettings: settings,
			EnforceToolSettings: true, Workspace: ws, ToolResultMaxBytes: toolresult.LimitBytes(cfg),
		}),
		agentrun.NewModelInputLoggingMiddleware(kind, modelCfg, ctxWindow, maxInputBytes, prompt),
	)
	mws = append(mws, agentchat.NewModelContextMiddlewares(toolresult.ResolveContextPolicy(cfg, policyKind))...)
	if maxTok := modelCfg.MaxOutputTokens; maxTok != nil && *maxTok > 0 {
		mws = append(mws, agentchat.NewDefaultMaxTokensMiddleware(*maxTok))
	}
	return prompt, tools, mws, nil
}

func buildConfiguredSubAgents(
	ctx context.Context, cfg *config.Config, parentKind string, parentComp prompts.SystemPromptComposition,
	parentTools config.ResolvedAgentToolSettings, projectCtx agentcontext.ContextSource,
	pluginTools agenttool.Toolset, factory producttools.Factory, subConfigs []config.SubAgentConfig,
) ([]agentdelegation.Child, error) {
	if cfg == nil || !config.IsSubAgentParentKind(parentKind) {
		return nil, nil
	}
	subConfigs = config.SanitizeSubAgents(subConfigs)
	out := make([]agentdelegation.Child, 0, len(subConfigs))
	for _, sub := range subConfigs {
		if !config.SubAgentAllowedForParent(sub, parentKind) {
			continue
		}
		comp, err := prompts.ComposeSubAgentInstruction(cfg, parentComp, sub)
		if err != nil {
			return nil, fmt.Errorf("assemble sub Agent system prompt id=%s: %w", sub.ID, err)
		}
		resolvedModel := config.ResolveSubAgentModel(cfg, parentKind, sub)
		modelCfg, err := modelio.ConfigFromResolved(resolvedModel)
		if err != nil {
			return nil, fmt.Errorf("resolve sub Agent model configuration id=%s: %w", sub.ID, err)
		}
		subModel, err := modelio.NewChatModel(ctx, modelCfg)
		if err != nil {
			return nil, fmt.Errorf("create sub Agent model id=%s: %w", sub.ID, err)
		}
		prompt, tools, mws, err := buildChatAssembly(ctx, cfg, sub.ID, parentKind, comp, modelCfg, config.ResolveSubAgentTools(parentTools, sub.Tools), true, nil, nil, nil, factory, resolvedModel.ContextWindowTokens, config.ResolveAgentContext(cfg, parentKind).MaxProviderInputBytes)
		if err != nil {
			return nil, err
		}
		modelID, err := providers.ModelIdentity(modelCfg)
		if err != nil {
			return nil, fmt.Errorf("resolve sub Agent model identity id=%s: %w", sub.ID, err)
		}
		child, err := buildChildDefinition(cfg, parentKind, sub.ID, sub.Description, prompt, projectCtx, subModel, modelID, resolvedModel.ContextWindowTokens, modelMaxOutputTokens(resolvedModel.MaxTokens), pluginTools, tools, mws)
		if err != nil {
			return nil, err
		}
		out = append(out, child)
	}
	return out, nil
}

func modelMaxOutputTokens(limit *int) int {
	if limit == nil || *limit <= 0 {
		return 0
	}
	return *limit
}

func buildChildDefinition(
	cfg *config.Config, parentKind, name, desc string, comp prompts.SystemPromptComposition,
	projectCtx agentcontext.ContextSource, model agentmodel.BaseChatModel, modelID agentschema.CapabilityIdentity,
	ctxWindow, maxOutputTokens int, pluginTools agenttool.Toolset, tools []agenttool.ToolDefinition, mws []agentmiddleware.Middleware,
) (agentdelegation.Child, error) {
	compaction, err := agentcompaction.NewAgentManagerForModel(cfg, parentKind, ctxWindow, maxOutputTokens)
	if err != nil {
		return agentdelegation.Child{}, err
	}
	permission, err := newPermissionPolicy(cfg, "", true)
	if err != nil {
		return agentdelegation.Child{}, err
	}
	toolset, err := buildCombinedToolset(denovaCapabilityIdentity("denova.child.tools", struct{ Parent, Name string }{parentKind, name}), tools, pluginTools)
	if err != nil {
		return agentdelegation.Child{}, fmt.Errorf("construct delegated Agent Toolset %q: %w", name, err)
	}
	def := agent.Definition{
		Key: "denova." + parentKind + ".child." + name, Name: name, Description: desc,
		Model: model, ModelIdentity: modelID, Instructions: comp.Instruction(),
		Context: projectCtx, Tools: toolset, Middlewares: identifyDenovaMiddlewares(parentKind+".child."+name, cfg, mws),
		ResultProcessor: agenttoolresult.Standard(agenttoolresult.Policy{MaxBytes: toolresult.LimitBytes(cfg), ContextWindowTokens: ctxWindow}),
		Compaction:      compaction, Permission: permission,
		Elision:   agentcompaction.NewElisionPolicyForModel(cfg, parentKind, ctxWindow),
		Execution: agentExecutionPolicy(cfg),
	}
	behavior, err := agent.DefinitionBehaviorIdentity(def)
	if err != nil {
		return agentdelegation.Child{}, fmt.Errorf("fingerprint delegated Agent %q: %w", name, err)
	}
	return agentdelegation.Child{
		Name: name, Description: desc, Definition: def,
		Identity: agentschema.CapabilityIdentity{Kind: "denova.child", Version: 1, ConfigHash: behavior},
	}, nil
}

func identifyDenovaMiddlewares(kind string, cfg *config.Config, middlewares []agentmiddleware.Middleware) []agentmiddleware.Middleware {
	projID, _ := cfgProjectAndWorkspace(cfg)
	out := make([]agentmiddleware.Middleware, len(middlewares))
	for i, mw := range middlewares {
		if _, ok := mw.(agentmiddleware.IdentifiedMiddleware); ok {
			out[i] = mw
			continue
		}
		out[i] = agentmiddleware.IdentifyMiddleware(mw, denovaCapabilityIdentity("denova.middleware", struct {
			Kind      string
			Index     int
			Type      string
			ProjectID string
		}{kind, i, fmt.Sprintf("%T", mw), projID}))
	}
	return out
}

func denovaCapabilityIdentity(kind string, cfg any) agentschema.CapabilityIdentity {
	encoded, _ := json.Marshal(cfg)
	digest := sha256.Sum256(encoded)
	return agentschema.CapabilityIdentity{Kind: kind, Version: 1, ConfigHash: hex.EncodeToString(digest[:])}
}

func cfgProjectAndWorkspace(cfg *config.Config) (string, string) {
	if cfg == nil {
		return "", ""
	}
	return cfg.ProjectID, cfg.Workspace
}

func agentExecutionPolicy(cfg *config.Config) agentexecution.ExecutionPolicy {
	policy := modelio.ModelExecutionPolicy(cfg)
	toolPar := 0
	if cfg != nil {
		if cfg.MaxIteration > 0 {
			policy.MaxIterations = cfg.MaxIteration
		}
		if cfg.AgentIdleTimeoutSeconds > 0 {
			policy.IdleTimeout = time.Duration(cfg.AgentIdleTimeoutSeconds) * time.Second
		}
		toolPar = cfg.AgentToolParallelism
	}
	policy.ToolParallelism = clampPositive(toolPar, config.DefaultAgentToolParallelism, config.MaxAgentToolParallelism)
	policy.MaxAutomaticCompactionFailures = config.DefaultContextCompactionMaxConsecutiveFailures
	return policy
}

func clampPositive(v, def, hi int) int {
	if v <= 0 {
		return def
	}
	return min(v, hi)
}
