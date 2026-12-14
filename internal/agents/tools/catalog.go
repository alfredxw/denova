package tools

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"

	"denova/config"
	"denova/internal/agents/configresource"
	novaskills "denova/internal/agents/skills"
	"denova/internal/interactive"
	"denova/internal/webaccess"
	workspacefs "denova/internal/workspace/fs"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
	agenttools "github.com/alfredxw/denova/agent/tool/builtin"
)

const GeneralSubAgentName = agenttools.DefaultTaskAgentName

// InteractiveContext is the concrete tools' story-scoped dependency set.
type InteractiveContext struct {
	PresentationSelectedByHost bool
	Store                      *interactive.Store
	StoryID, BranchID          string
	MaxResultBytes             int
	SubmitStateSchemaBatch     func(context.Context, interactive.ActorStateSchemaBatch) (interactive.ActorStateSchemaBatchResult, error)
	RequestTurnCompletion      func(context.Context) bool
	PrepareTurn                func(context.Context, interactive.TurnCheckRequest) (interactive.RuleResolution, error)
	SelectStoryProtagonist     func(context.Context, string) (interactive.StoryProtagonist, error)
	SubmitTurnResult           func(context.Context, interactive.TurnSubmissionInput) (interactive.TurnSubmissionReceipt, error)
}

// ReadAdapterBinding pairs a URI read adapter with its authorizing capability.
type ReadAdapterBinding struct {
	capability string
	adapter    agenttools.ReadAdapter
}

type ReadAdapterFactory func(config.ResolvedAgentToolSettings) ([]ReadAdapterBinding, error)

func NewReadAdapterBinding(capability string, adapter agenttools.ReadAdapter) (ReadAdapterBinding, error) {
	if capability = strings.TrimSpace(capability); capability == "" {
		return ReadAdapterBinding{}, errors.New("read adapter capability is required")
	}
	if adapter == nil {
		return ReadAdapterBinding{}, fmt.Errorf("read adapter for capability %q is nil", capability)
	}
	return ReadAdapterBinding{capability, adapter}, nil
}

// RuntimeExecutables are host-owned dependencies discovered by the application.
type RuntimeExecutables struct {
	Ripgrep, Bash, Pwsh string
	ShellRuntime        func() (ShellRuntime, error)
}

// ShellRuntime is resolved lazily behind the shell capability boundary.
type ShellRuntime struct {
	Bash, Pwsh  string
	Environment []string
}

// Catalog is the single construction boundary for Denova's concrete tools.
type Catalog struct {
	cfg                *config.Config
	workspaceMetadata  WorkspaceMetadataProvider
	runtimeExecutables RuntimeExecutables
}

func NewCatalog(cfg *config.Config, workspaceMetadata WorkspaceMetadataProvider, runtimeExecutables RuntimeExecutables) *Catalog {
	return &Catalog{cfg, workspaceMetadata, runtimeExecutables}
}

type Factory func(config.ResolvedAgentToolSettings) ([]agenttool.ToolDefinition, error)

func catalogToolResultMaxBytes(cfg *config.Config) int {
	if cfg == nil || cfg.AgentToolResultLimitKB <= 0 {
		return defaultToolResultMaxBytes
	}
	return cfg.AgentToolResultLimitKB * 1024
}

func (c *Catalog) Lore(forceReadOnly bool) Factory {
	return func(s config.ResolvedAgentToolSettings) ([]agenttool.ToolDefinition, error) {
		if c.cfg == nil || (!s.Allows(config.AgentToolLoreRead) && !s.Allows(config.AgentToolLoreWrite)) {
			return nil, nil
		}
		defs, err := newLoreTools(c.cfg.Workspace, !forceReadOnly && s.Allows(config.AgentToolLoreWrite))
		return enabledDefinitions(s, defs), err
	}
}

func (c *Catalog) Image() Factory {
	return func(s config.ResolvedAgentToolSettings) ([]agenttool.ToolDefinition, error) {
		if c.cfg == nil || !s.Allows(config.AgentToolImageGeneration) {
			return nil, nil
		}
		defs, err := newIllustrationTools(c.cfg)
		return enabledDefinitions(s, defs), err
	}
}

func (c *Catalog) Configuration() Factory {
	return func(s config.ResolvedAgentToolSettings) ([]agenttool.ToolDefinition, error) {
		if c.cfg == nil || (!s.Allows(config.AgentToolConfigRead) && !s.Allows(config.AgentToolConfigApply)) {
			return nil, nil
		}
		defs, err := configresource.NewTools(c.cfg, catalogToolResultMaxBytes(c.cfg))
		return enabledDefinitions(s, defs), err
	}
}

func (c *Catalog) IDE() Factory {
	return func(s config.ResolvedAgentToolSettings) ([]agenttool.ToolDefinition, error) {
		if c.cfg == nil {
			return nil, nil
		}
		var defs []agenttool.ToolDefinition
		for _, build := range []Factory{c.Lore(false), c.Image(), c.Configuration()} {
			part, err := build(s)
			if err != nil {
				return nil, err
			}
			defs = append(defs, part...)
		}
		return defs, nil
	}
}

func (c *Catalog) InteractiveStory(tc InteractiveContext) Factory {
	return func(s config.ResolvedAgentToolSettings) ([]agenttool.ToolDefinition, error) {
		var defs []agenttool.ToolDefinition
		if c.cfg != nil && s.Allows(config.AgentToolLoreRead) {
			loreDefs, err := newLoreTools(c.cfg.Workspace, false)
			if err != nil {
				return nil, err
			}
			defs = append(defs, enabledDefinitions(s, loreDefs)...)
		}
		if tc.MaxResultBytes <= 0 {
			tc.MaxResultBytes = catalogToolResultMaxBytes(c.cfg)
		}
		for _, fn := range []func(InteractiveContext) ([]agenttool.ToolDefinition, error){
			newInteractiveHistoryTools, newInteractiveOpeningStateSchemaTools,
			newInteractiveProtagonistTools, newInteractiveTurnTools,
		} {
			part, err := fn(tc)
			if err != nil {
				return nil, err
			}
			defs = append(defs, part...)
		}
		return defs, nil
	}
}

func (c *Catalog) Workspace(settings config.ResolvedAgentToolSettings, extraReadAdapters ...ReadAdapterBinding) ([]agenttool.ToolDefinition, error) {
	var cfg *config.Config
	var metadata WorkspaceMetadataProvider
	var executables RuntimeExecutables
	if c != nil {
		cfg, metadata, executables = c.cfg, c.workspaceMetadata, c.runtimeExecutables
	}
	var workspace, projectStoreRoot string
	if cfg != nil {
		workspace, projectStoreRoot = cfg.Workspace, cfg.ProjectStoreDir
	}
	maxBytes := catalogToolResultMaxBytes(cfg)
	readOn, writeOn, shellOn := settings.Allows(config.AgentToolFilesystemRead), settings.Allows(config.AgentToolWorkspaceWrite), settings.Allows(config.AgentToolShell)
	enabledAdapters := make([]ReadAdapterBinding, 0, len(extraReadAdapters))
	for i, b := range extraReadAdapters {
		if strings.TrimSpace(b.capability) == "" || b.adapter == nil {
			return nil, fmt.Errorf("read adapter binding at index %d is incomplete", i)
		}
		if settings.Allows(b.capability) {
			enabledAdapters = append(enabledAdapters, b)
		}
	}
	if !readOn && !writeOn && !shellOn && len(enabledAdapters) == 0 {
		return nil, nil
	}
	var backend *agenttools.LocalWorkspace
	var err error
	if readOn || writeOn || shellOn {
		if backend, err = agenttools.OpenWorkspaceWithOptions(agenttools.WorkspaceOptions{
			Root: workspace, RipgrepExecutable: executables.Ripgrep, Limits: agenttools.WorkspaceLimits{MaxResultBytes: maxBytes},
		}); err != nil {
			return nil, fmt.Errorf("create workspace backend: %w", err)
		}
	}
	defs, readAdapters, readCap := make([]agenttool.ToolDefinition, 0, 7), make([]agenttools.ReadAdapter, 0, len(enabledAdapters)+2), ""
	if readOn {
		textA, err := agenttools.LocalFileAdapter(backend)
		if err != nil {
			return nil, fmt.Errorf("create local text read adapter: %w", err)
		}
		dirA, err := agenttools.DirectoryAdapter(backend)
		if err != nil {
			return nil, fmt.Errorf("create directory read adapter: %w", err)
		}
		readAdapters, readCap = append(readAdapters, textA, dirA), config.AgentToolFilesystemRead
		opts := []agenttools.DefinitionOption{agenttools.WithCapability(config.AgentToolFilesystemRead), agenttools.WithMaxResultBytes(maxBytes)}
		globDef, err := agenttools.Glob(backend, opts...)
		if err != nil {
			return nil, fmt.Errorf("create glob tool: %w", err)
		}
		grepDef, err := agenttools.Grep(backend, opts...)
		if err != nil {
			return nil, fmt.Errorf("create grep tool: %w", err)
		}
		defs = append(defs, globDef, grepDef)
	}
	for _, b := range enabledAdapters {
		readAdapters = append(readAdapters, b.adapter)
		if readCap == "" {
			readCap = b.capability
		}
	}
	if len(readAdapters) > 0 {
		opts := []agenttools.DefinitionOption{agenttools.WithCapability(readCap), agenttools.WithMaxResultBytes(maxBytes)}
		if readCap == config.AgentToolTrajectory {
			opts = append(opts, agenttools.WithPresentation(agenttool.ToolPresentationFile))
		}
		readDef, err := agenttools.Read(readAdapters, opts...)
		if err != nil {
			return nil, fmt.Errorf("create read tool: %w", err)
		}
		defs = append([]agenttool.ToolDefinition{readDef}, defs...)
	}
	if writeOn {
		var fsSvc *workspacefs.Service
		if strings.TrimSpace(projectStoreRoot) != "" {
			fsSvc, err = workspacefs.ForWorkspaceAt(backend.Root(), projectStoreRoot)
		} else {
			fsSvc, err = workspacefs.ForWorkspace(backend.Root())
		}
		if err != nil {
			return nil, fmt.Errorf("create workspace fs service: %w", err)
		}
		adapter, err := newWorkspaceMutationAdapter(fsSvc, metadata)
		if err != nil {
			return nil, fmt.Errorf("create workspace mutation adapter: %w", err)
		}
		opts := []agenttools.DefinitionOption{agenttools.WithCapability(config.AgentToolWorkspaceWrite), agenttools.WithMaxResultBytes(maxBytes)}
		writeDef, err := agenttools.Write(adapter, opts...)
		if err != nil {
			return nil, fmt.Errorf("create write tool: %w", err)
		}
		editDef, err := agenttools.Edit(adapter, opts...)
		if err != nil {
			return nil, fmt.Errorf("create edit tool: %w", err)
		}
		defs = append(defs, writeDef, editDef)
	}
	if shellOn {
		sh := ShellRuntime{Bash: executables.Bash, Pwsh: executables.Pwsh}
		if executables.ShellRuntime != nil {
			if sh, err = executables.ShellRuntime(); err != nil {
				return nil, fmt.Errorf("prepare agent shell environment: %w", err)
			}
		}
		kind, exe, ctor := agenttools.ShellBash, sh.Bash, agenttools.Bash
		if runtime.GOOS == "windows" {
			kind, exe, ctor = agenttools.ShellPwsh, sh.Pwsh, agenttools.Pwsh
		}
		if backend == nil || backend.Root() == "" {
			return nil, errors.New("shell workspace is required")
		}
		runner, err := agenttools.NewLocalCommandRunner(agenttools.CommandRunnerOptions{Workspace: backend, Shell: kind, Executable: exe, BaseEnvironment: append([]string(nil), sh.Environment...)})
		if err != nil {
			return nil, fmt.Errorf("create %s runner: %w", kind, err)
		}
		d, err := ctor(runner, agenttools.WithCapability(config.AgentToolShell), agenttools.WithMaxResultBytes(maxBytes))
		if err != nil {
			return nil, fmt.Errorf("create %s tool: %w", kind, err)
		}
		defs = append(defs, d)
	}
	return defs, nil
}

func (c *Catalog) WebAccess(settings config.ResolvedAgentToolSettings) ([]agenttool.ToolDefinition, error) {
	searchOn, fetchOn := settings.Allows(config.AgentToolWebSearch), settings.Allows(config.AgentToolWebFetch)
	if !searchOn && !fetchOn {
		return nil, nil
	}
	clientCfg := resolveWebAccessClientConfig(c.cfg)
	probe, err := webaccess.New(clientCfg)
	if err != nil {
		return nil, err
	}
	if err := probe.Close(context.Background()); err != nil {
		return nil, fmt.Errorf("close web access validation client: %w", err)
	}
	client := &invocationWebAccessClient{factory: func() (managedWebAccessClient, error) { return webaccess.New(clientCfg) }}
	var defs []agenttool.ToolDefinition
	if searchOn {
		d, err := newWebSearchTool(client, config.AgentToolWebSearch)
		if err != nil {
			return nil, err
		}
		defs = append(defs, d)
	}
	if fetchOn {
		d, err := newWebFetchTool(client, config.AgentToolWebFetch)
		if err != nil {
			return nil, err
		}
		defs = append(defs, d)
	}
	return defs, nil
}

func (c *Catalog) Browser(ctx context.Context, settings config.ResolvedAgentToolSettings) ([]agenttool.ToolDefinition, error) {
	if !settings.Allows(config.AgentToolBrowser) {
		return nil, nil
	}
	def, available, err := newRuntimeBrowserTool(ctx)
	if err != nil || !available {
		return nil, err
	}
	if c != nil {
		def.Descriptor.MaxResultBytes = catalogToolResultMaxBytes(c.cfg)
	}
	if err := def.Validate(ctx); err != nil {
		return nil, fmt.Errorf("validate browser definition: %w", err)
	}
	return []agenttool.ToolDefinition{def}, nil
}

func (c *Catalog) Skill(ctx context.Context, backend *novaskills.Backend, maxBytes int) (agenttool.ToolDefinition, error) {
	return NewSkill(ctx, backend, maxBytes)
}

func (c *Catalog) SkillReference(backend *novaskills.Backend) (ReadAdapterBinding, error) {
	if backend == nil {
		return ReadAdapterBinding{}, errors.New("skill reference backend is nil")
	}
	type refInput struct {
		Path   string `json:"path" jsonschema_description:"Canonical skill://<name>/references/<file> URI advertised by a loaded Skill."`
		Offset int    `json:"offset,omitempty" jsonschema:"minimum=1" jsonschema_description:"One-based first line; defaults to 1."`
		Limit  int    `json:"limit,omitempty" jsonschema:"minimum=1" jsonschema_description:"Maximum selected lines; defaults to the configured bounded reference window."`
	}
	adapter, err := agenttools.NewReadAdapter(
		agentschema.CapabilityIdentity{Kind: "denova.read.skill_reference", Version: 1}, "skill_reference",
		func(_ context.Context, p string) (bool, error) {
			return strings.HasPrefix(strings.ToLower(strings.TrimSpace(p)), "skill://"), nil
		},
		func(ctx context.Context, in refInput) (agenttools.ReadResult, error) {
			res, err := backend.ReadReference(ctx, in.Path, in.Offset, in.Limit)
			if err != nil {
				return agenttools.ReadResult{}, err
			}
			lines := 0
			if res.Content != "" {
				lines = strings.Count(res.Content, "\n")
				if !strings.HasSuffix(res.Content, "\n") {
					lines++
				}
			}
			return agenttools.ReadResult{
				Path: res.URI, Kind: "skill_reference", Content: res.Content,
				Offset: res.Offset, Limit: lines, Total: res.Total, Truncated: res.Offset-1+lines < res.Total,
			}, nil
		},
	)
	if err != nil {
		return ReadAdapterBinding{}, err
	}
	return NewReadAdapterBinding(config.AgentToolSkills, adapter)
}

// NewSkill builds the progressive-disclosure Skill tool.
func NewSkill(_ context.Context, backend *novaskills.Backend, maxBytes int) (agenttool.ToolDefinition, error) {
	if backend == nil {
		return agenttool.ToolDefinition{}, nil
	}
	type skillInput struct {
		Name string `json:"name" jsonschema:"description=Exact name of the Skill to load from the available Skills catalog"`
	}
	const desc = "Load the complete instructions for one Skill from the available Skills catalog. Call this tool with the exact Skill name after the user names a Skill or the current task clearly matches its catalog description. Do not call it for a Skill whose full instructions are already loaded in context."
	t, err := agenttool.InferTool("skill", desc, func(ctx context.Context, in skillInput) (string, error) {
		if name := strings.TrimSpace(in.Name); name == "" {
			return "", errors.New("skill name is required")
		} else if sk, err := backend.Get(ctx, name); err != nil {
			return "", err
		} else {
			return novaskills.FormatForModel(sk, maxBytes), nil
		}
	})
	if err != nil {
		return agenttool.ToolDefinition{}, err
	}
	return Define(t, BoundedRecoverableReadDescriptor(agenttool.ToolSourceOther, config.AgentToolSkills, agentschema.ToolResultRecoveryRerun))
}

func enabledDefinitions(settings config.ResolvedAgentToolSettings, defs []agenttool.ToolDefinition) []agenttool.ToolDefinition {
	out := make([]agenttool.ToolDefinition, 0, len(defs))
	for _, d := range defs {
		if cap := strings.TrimSpace(d.Descriptor.Capability); cap == "" || settings.Allows(cap) {
			out = append(out, d)
		}
	}
	return out
}
