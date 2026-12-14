package tools

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"denova/config"
	"denova/internal/agents/configresource"
	novaskills "denova/internal/agents/skills"
	"denova/internal/interactive"
	workspacefs "denova/internal/workspace/fs"

	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentschema "github.com/alfredxw/denova/agent/schema"
	sdktool "github.com/alfredxw/denova/agent/tool"
	agenttools "github.com/alfredxw/denova/agent/tool/builtin"
)

const (
	GeneralSubAgentName       = agenttools.DefaultTaskAgentName
	defaultToolResultMaxBytes = config.DefaultAgentToolResultLimitKB * 1024
	ignoredDeleteEditsWarning = `Deletion succeeded. Ignored "edits" because operation="delete" takes precedence. Do not retry.`
)

type (
	// InteractiveContext is the concrete tools' story-scoped dependency set.
	InteractiveContext struct {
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
	ReadAdapterBinding struct {
		capability string
		adapter    agenttools.ReadAdapter
	}
	// RuntimeExecutables are host-owned dependencies discovered by the application.
	RuntimeExecutables struct {
		Ripgrep, Bash, Pwsh string
		ShellRuntime        func() (ShellRuntime, error)
	}
	// ShellRuntime is resolved lazily behind the shell capability boundary.
	ShellRuntime struct {
		Bash, Pwsh  string
		Environment []string
	}
	// Catalog is the single construction boundary for Denova's concrete tools.
	Catalog struct {
		cfg                *config.Config
		workspaceMetadata  WorkspaceMetadataProvider
		runtimeExecutables RuntimeExecutables
	}
	Factory                   func(config.ResolvedAgentToolSettings) ([]sdktool.ToolDefinition, error)
	WorkspaceMetadataProvider func(context.Context) workspacefs.Metadata
	workspaceChangeScopeKey   struct{}
	// WorkspaceChangeScope binds one product Run to tool mutation metadata.
	WorkspaceChangeScope     struct{ RunID, SessionID, ReviewThreadID string }
	workspaceMutationAdapter struct {
		fs        *workspacefs.Service
		workspace string
		metadata  WorkspaceMetadataProvider
	}
	toolBuilder struct {
		defs []sdktool.ToolDefinition
		err  error
	}
)

func (b *toolBuilder) add(d sdktool.ToolDefinition, err error) {
	b.addAll([]sdktool.ToolDefinition{d}, err)
}
func (b *toolBuilder) addAll(ds []sdktool.ToolDefinition, err error) {
	if b.err = cmp.Or(b.err, err); b.err == nil {
		b.defs = append(b.defs, ds...)
	}
}
func (b *toolBuilder) result() ([]sdktool.ToolDefinition, error) {
	if b.err != nil {
		return nil, b.err
	}
	return b.defs, nil
}

func NewReadAdapterBinding(capability string, adapter agenttools.ReadAdapter) (ReadAdapterBinding, error) {
	if capability = strings.TrimSpace(capability); capability == "" {
		return ReadAdapterBinding{}, errors.New("read adapter capability is required")
	}
	if adapter == nil {
		return ReadAdapterBinding{}, fmt.Errorf("read adapter for capability %q is nil", capability)
	}
	return ReadAdapterBinding{capability, adapter}, nil
}

func NewCatalog(cfg *config.Config, workspaceMetadata WorkspaceMetadataProvider, runtimeExecutables RuntimeExecutables) *Catalog {
	return &Catalog{cfg, workspaceMetadata, runtimeExecutables}
}

func catalogToolResultMaxBytes(cfg *config.Config) int {
	if cfg == nil || cfg.AgentToolResultLimitKB <= 0 {
		return defaultToolResultMaxBytes
	}
	return cfg.AgentToolResultLimitKB * 1024
}

func (c *Catalog) guardedFactory(build func(config.ResolvedAgentToolSettings) ([]sdktool.ToolDefinition, error), caps ...string) Factory {
	return func(s config.ResolvedAgentToolSettings) ([]sdktool.ToolDefinition, error) {
		if c.cfg == nil || !slices.ContainsFunc(caps, s.Allows) {
			return nil, nil
		}
		defs, err := build(s)
		return enabledDefinitions(s, defs), err
	}
}

func (c *Catalog) Image() Factory {
	return c.guardedFactory(func(config.ResolvedAgentToolSettings) ([]sdktool.ToolDefinition, error) {
		return newIllustrationTools(c.cfg)
	}, config.AgentToolImageGeneration)
}
func (c *Catalog) Configuration() Factory {
	return c.guardedFactory(func(config.ResolvedAgentToolSettings) ([]sdktool.ToolDefinition, error) {
		return configresource.NewTools(c.cfg, catalogToolResultMaxBytes(c.cfg))
	}, config.AgentToolConfigRead, config.AgentToolConfigApply)
}
func (c *Catalog) IDE() Factory {
	return func(s config.ResolvedAgentToolSettings) ([]sdktool.ToolDefinition, error) {
		if c.cfg == nil {
			return nil, nil
		}
		var b toolBuilder
		if s.Allows(config.AgentToolLoreRead) || s.Allows(config.AgentToolLoreWrite) {
			defs, err := newLoreTools(c.cfg.Workspace, s.Allows(config.AgentToolLoreWrite))
			b.addAll(enabledDefinitions(s, defs), err)
		}
		if b.err == nil {
			b.addAll(c.Image()(s))
		}
		if b.err == nil {
			b.addAll(c.Configuration()(s))
		}
		return b.result()
	}
}
func (c *Catalog) InteractiveStory(tc InteractiveContext) Factory {
	return func(s config.ResolvedAgentToolSettings) ([]sdktool.ToolDefinition, error) {
		var b toolBuilder
		if c.cfg != nil && s.Allows(config.AgentToolLoreRead) {
			loreDefs, err := newLoreTools(c.cfg.Workspace, false)
			b.addAll(enabledDefinitions(s, loreDefs), err)
		}
		tc.MaxResultBytes = cmp.Or(max(tc.MaxResultBytes, 0), catalogToolResultMaxBytes(c.cfg))
		b.addAll(buildInteractiveStoryTools(tc))
		return b.result()
	}
}

func (c *Catalog) Workspace(settings config.ResolvedAgentToolSettings, extraReadAdapters ...ReadAdapterBinding) ([]sdktool.ToolDefinition, error) {
	if c == nil {
		c = &Catalog{}
	}
	ws, storeDir, maxBytes := "", "", catalogToolResultMaxBytes(c.cfg)
	if c.cfg != nil {
		ws, storeDir = c.cfg.Workspace, c.cfg.ProjectStoreDir
	}
	readOn, writeOn, shellOn := settings.Allows(config.AgentToolFilesystemRead), settings.Allows(config.AgentToolWorkspaceWrite), settings.Allows(config.AgentToolShell)
	var enabled []ReadAdapterBinding
	for i, b := range extraReadAdapters {
		if strings.TrimSpace(b.capability) == "" || b.adapter == nil {
			return nil, fmt.Errorf("read adapter binding at index %d is incomplete", i)
		}
		if settings.Allows(b.capability) {
			enabled = append(enabled, b)
		}
	}
	if !readOn && !writeOn && !shellOn && len(enabled) == 0 {
		return nil, nil
	}
	var backend *agenttools.LocalWorkspace
	var err error
	if readOn || writeOn || shellOn {
		if backend, err = agenttools.OpenWorkspaceWithOptions(agenttools.WorkspaceOptions{
			Root: ws, RipgrepExecutable: c.runtimeExecutables.Ripgrep, Limits: agenttools.WorkspaceLimits{MaxResultBytes: maxBytes},
		}); err != nil {
			return nil, fmt.Errorf("create workspace backend: %w", err)
		}
	}
	var defs []sdktool.ToolDefinition
	var adapters []agenttools.ReadAdapter
	readCap := ""
	capOpts := func(cap string) []agenttools.DefinitionOption {
		return []agenttools.DefinitionOption{agenttools.WithCapability(cap), agenttools.WithMaxResultBytes(maxBytes)}
	}
	if readOn {
		opts := capOpts(config.AgentToolFilesystemRead)
		ta, e1 := agenttools.LocalFileAdapter(backend)
		da, e2 := agenttools.DirectoryAdapter(backend)
		gl, e3 := agenttools.Glob(backend, opts...)
		gr, e4 := agenttools.Grep(backend, opts...)
		if err := errors.Join(e1, e2, e3, e4); err != nil {
			return nil, fmt.Errorf("create filesystem read tools: %w", err)
		}
		adapters, readCap, defs = append(adapters, ta, da), config.AgentToolFilesystemRead, append(defs, gl, gr)
	}
	for _, b := range enabled {
		adapters, readCap = append(adapters, b.adapter), cmp.Or(readCap, b.capability)
	}
	if len(adapters) > 0 {
		opts := capOpts(readCap)
		if readCap == config.AgentToolTrajectory {
			opts = append(opts, agenttools.WithPresentation(sdktool.ToolPresentationFile))
		}
		readDef, err := agenttools.Read(adapters, opts...)
		if err != nil {
			return nil, fmt.Errorf("create read tool: %w", err)
		}
		defs = append([]sdktool.ToolDefinition{readDef}, defs...)
	}
	if writeOn {
		var fsSvc *workspacefs.Service
		if strings.TrimSpace(storeDir) != "" {
			fsSvc, err = workspacefs.ForWorkspaceAt(backend.Root(), storeDir)
		} else {
			fsSvc, err = workspacefs.ForWorkspace(backend.Root())
		}
		if err != nil {
			return nil, fmt.Errorf("create workspace fs service: %w", err)
		}
		adapter, opts := newWorkspaceMutationAdapter(fsSvc, c.workspaceMetadata), capOpts(config.AgentToolWorkspaceWrite)
		wd, e1 := agenttools.Write(adapter, opts...)
		ed, e2 := agenttools.Edit(adapter, opts...)
		if err := errors.Join(e1, e2); err != nil {
			return nil, fmt.Errorf("create workspace write tools: %w", err)
		}
		defs = append(defs, wd, ed)
	}
	if shellOn {
		sh := ShellRuntime{Bash: c.runtimeExecutables.Bash, Pwsh: c.runtimeExecutables.Pwsh}
		if c.runtimeExecutables.ShellRuntime != nil {
			if sh, err = c.runtimeExecutables.ShellRuntime(); err != nil {
				return nil, fmt.Errorf("prepare agent shell environment: %w", err)
			}
		}
		kind, exe, ctor := agenttools.ShellBash, sh.Bash, agenttools.Bash
		if runtime.GOOS == "windows" {
			kind, exe, ctor = agenttools.ShellPwsh, sh.Pwsh, agenttools.Pwsh
		}
		if backend.Root() == "" {
			return nil, errors.New("shell workspace is required")
		}
		runner, err := agenttools.NewLocalCommandRunner(agenttools.CommandRunnerOptions{Workspace: backend, Shell: kind, Executable: exe, BaseEnvironment: slices.Clone(sh.Environment)})
		if err != nil {
			return nil, fmt.Errorf("create %s runner: %w", kind, err)
		}
		d, err := ctor(runner, capOpts(config.AgentToolShell)...)
		if err != nil {
			return nil, fmt.Errorf("create %s tool: %w", kind, err)
		}
		defs = append(defs, d)
	}
	return defs, nil
}

func (c *Catalog) Skill(_ context.Context, backend *novaskills.Backend, maxBytes int) (sdktool.ToolDefinition, error) {
	if backend == nil {
		return sdktool.ToolDefinition{}, nil
	}
	type skillInput struct {
		Name string `json:"name" jsonschema:"description=Exact name of the Skill to load from the available Skills catalog"`
	}
	return defineInferredTool("skill",
		"Load the complete instructions for one Skill from the available Skills catalog. Call this tool with the exact Skill name after the user names a Skill or the current task clearly matches its catalog description. Do not call it for a Skill whose full instructions are already loaded in context.",
		boundedReadDescriptor(sdktool.ToolSourceOther, config.AgentToolSkills, agentschema.ToolResultRecoveryRerun),
		func(ctx context.Context, in skillInput) (string, error) {
			if name := strings.TrimSpace(in.Name); name == "" {
				return "", errors.New("skill name is required")
			} else if sk, err := backend.Get(ctx, name); err != nil {
				return "", err
			} else {
				return novaskills.FormatForModel(sk, maxBytes), nil
			}
		})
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
			lines := strings.Count(res.Content, "\n")
			if res.Content != "" && !strings.HasSuffix(res.Content, "\n") {
				lines++
			}
			return agenttools.ReadResult{Path: res.URI, Kind: "skill_reference", Content: res.Content, Offset: res.Offset, Limit: lines, Total: res.Total, Truncated: res.Offset-1+lines < res.Total}, nil
		})
	if err != nil {
		return ReadAdapterBinding{}, err
	}
	return NewReadAdapterBinding(config.AgentToolSkills, adapter)
}

func enabledDefinitions(settings config.ResolvedAgentToolSettings, defs []sdktool.ToolDefinition) []sdktool.ToolDefinition {
	return slices.DeleteFunc(slices.Clone(defs), func(d sdktool.ToolDefinition) bool {
		cap := strings.TrimSpace(d.Descriptor.Capability)
		return cap != "" && !settings.Allows(cap)
	})
}

// Validate checks that every tool has a unique stable name and an explicit descriptor.
func Validate(ctx context.Context, concrete []sdktool.ToolDefinition) error {
	_, err := sdktool.NewRegistry(ctx, concrete...)
	return err
}

// ValidateAgainstManifest proves every product-owned capability matches the generated catalog.
func ValidateAgainstManifest(ctx context.Context, concrete []sdktool.ToolDefinition, manifest []config.ResolvedAgentToolCapability) error {
	if err := Validate(ctx, concrete); err != nil {
		return err
	}
	known, resolved := map[string]bool{}, make(map[string]config.ResolvedAgentToolCapability, len(manifest))
	for _, e := range config.AgentToolCapabilityCatalogForGOOS("") {
		known[e.Capability] = true
	}
	for _, e := range manifest {
		resolved[e.Capability] = e
	}
	for i, def := range concrete {
		cap := strings.TrimSpace(def.Descriptor.Capability)
		if !known[cap] {
			continue
		}
		entry, ok := resolved[cap]
		if !ok {
			return fmt.Errorf("tool capability %q at index %d is outside the selected Agent manifest", cap, i)
		} else if !entry.Allowed || entry.Availability == config.AgentToolAvailabilityUnavailable {
			return fmt.Errorf("tool capability %q at index %d was assembled while disabled by the selected Agent manifest", cap, i)
		}
		info, err := def.Tool.Info(ctx)
		if err != nil {
			return fmt.Errorf("read tool capability %q at index %d: %w", cap, i, err)
		}
		name := ""
		if info != nil {
			name = info.Name
		}
		norm := normalizeToolName(name)
		if info == nil || !slices.ContainsFunc(entry.ToolNames, func(n string) bool { return normalizeToolName(n) == norm }) {
			return fmt.Errorf("tool capability %q assembled undeclared tool name %q; declared names are %v", cap, name, entry.ToolNames)
		}
		expected, found := config.AgentToolDescriptorSummary{}, false
		for cand, sum := range entry.ToolDescriptors {
			if normalizeToolName(cand) == norm {
				expected, found = sum, true
				break
			}
		}
		if !found {
			return fmt.Errorf("tool capability %q has no generated descriptor for declared tool %q", cap, name)
		} else if summary, err := config.SummarizeAgentToolDescriptor(def.Descriptor); err != nil {
			return fmt.Errorf("summarize tool %q capability %q: %w", name, cap, err)
		} else if summary != expected {
			return fmt.Errorf("tool %q capability %q descriptor drift: runtime=%+v catalog=%+v", name, cap, summary, expected)
		}
	}
	return nil
}

// ManifestValidator returns an identified validation seam for late-bound Toolsets.
func ManifestValidator(manifest []config.ResolvedAgentToolCapability) (agentschema.CapabilityIdentity, func(context.Context, []sdktool.ToolDefinition) error, error) {
	type projection struct {
		Capability      string                                       `json:"capability"`
		ToolNames       []string                                     `json:"tool_names"`
		Allowed         bool                                         `json:"allowed"`
		Availability    config.AgentToolAvailability                 `json:"availability"`
		ToolDescriptors map[string]config.AgentToolDescriptorSummary `json:"tool_descriptors"`
	}
	cloned, projected := make([]config.ResolvedAgentToolCapability, len(manifest)), make([]projection, len(manifest))
	for i, e := range manifest {
		e.ToolNames, e.ToolDescriptors = slices.Clone(e.ToolNames), maps.Clone(e.ToolDescriptors)
		cloned[i], projected[i] = e, projection{e.Capability, e.ToolNames, e.Allowed, e.Availability, e.ToolDescriptors}
	}
	encoded, err := json.Marshal(projected)
	if err != nil {
		return agentschema.CapabilityIdentity{}, nil, fmt.Errorf("encode tool manifest validator identity: %w", err)
	}
	return agentschema.CapabilityIdentity{Kind: "denova.tools.manifest_validator", Version: 1, ConfigHash: fmt.Sprintf("%x", sha256.Sum256(encoded))},
		func(ctx context.Context, defs []sdktool.ToolDefinition) error {
			return ValidateAgainstManifest(ctx, defs, cloned)
		}, nil
}

func Define(tool sdktool.Tool, d sdktool.ToolDescriptor) (sdktool.ToolDefinition, error) {
	def := sdktool.ToolDefinition{Tool: tool, Descriptor: d}
	return def, def.Validate(context.Background())
}
func defineInferredTool[I, O any](name, desc string, d sdktool.ToolDescriptor, fn func(context.Context, I) (O, error)) (sdktool.ToolDefinition, error) {
	t, err := sdktool.InferTool(name, desc, fn)
	if err != nil {
		return sdktool.ToolDefinition{}, fmt.Errorf("create %s tool: %w", name, err)
	}
	return Define(t, d)
}
func defineJSONTool[I, O any](name, desc string, d sdktool.ToolDescriptor, indent bool, fn func(context.Context, I) (O, error)) (sdktool.ToolDefinition, error) {
	return defineInferredTool(name, desc, d, func(ctx context.Context, in I) (string, error) {
		res, err := fn(ctx, in)
		if err != nil {
			return "", err
		}
		return marshalJSONString(res, indent)
	})
}

func BoundedReadDescriptor(source sdktool.ToolSource, capability string) sdktool.ToolDescriptor {
	return boundedReadDescriptor(source, capability, "")
}
func baseToolDescriptor(source sdktool.ToolSource, capability string, exec sdktool.ToolExecutionClass, mut sdktool.ToolMutationScope, post sdktool.ToolPostCheckPolicy, rec sdktool.ToolRecoveryClass, ret agentschema.ToolResultRetentionMode) sdktool.ToolDescriptor {
	return sdktool.ToolDescriptor{
		Source: source, Capability: capability, Execution: exec, MutationScope: mut, PostCheck: post, Recovery: rec,
		ResultProjection: agentschema.ToolResultBoundedModelContext, ResultRetention: ret,
		Steering: sdktool.SteeringFinishCurrent, MaxResultBytes: defaultToolResultMaxBytes,
	}
}
func boundedReadDescriptor(source sdktool.ToolSource, capability string, recovery agentschema.ToolResultRecoveryKind) sdktool.ToolDescriptor {
	d := baseToolDescriptor(source, capability, sdktool.ToolExecutionParallelRead, sdktool.ToolMutationNone, sdktool.ToolPostCheckNone, sdktool.ToolRecoveryReadOnly, agentschema.ToolResultDeferred)
	d.ResultRecoveryKind, d.Presentation = recovery, sdktool.UniformToolPresentation(sdktool.ToolPresentationGeneric)
	if source == sdktool.ToolSourceWeb {
		d.Presentation = sdktool.UniformToolPresentation(sdktool.ToolPresentationWeb)
	}
	return d
}
func WorkspaceWriteDescriptor(source sdktool.ToolSource, capability string, recovery sdktool.ToolRecoveryClass) sdktool.ToolDescriptor {
	d := baseToolDescriptor(source, capability, sdktool.ToolExecutionWorkspaceExclusive, sdktool.ToolMutationWorkspace, sdktool.ToolPostCheckWorkspaceChange, recovery, agentschema.ToolResultProtected)
	d.Presentation = sdktool.UniformToolPresentation(sdktool.ToolPresentationFile)
	if source == sdktool.ToolSourceImage {
		d.Presentation = sdktool.UniformToolPresentation(sdktool.ToolPresentationImage)
	}
	return d
}
func interactiveStoryWorkflowDescriptor() sdktool.ToolDescriptor {
	return baseToolDescriptor(sdktool.ToolSourceHistory, "", sdktool.ToolExecutionSessionExclusive, sdktool.ToolMutationSession, sdktool.ToolPostCheckSessionState, sdktool.ToolRecoveryReconcilable, agentschema.ToolResultProtected)
}

func normalizeToolName(name string) string { return strings.ToLower(strings.TrimSpace(name)) }
func marshalJSONString(v any, indent bool) (string, error) {
	if indent {
		b, err := json.MarshalIndent(v, "", "  ")
		return string(b), err
	}
	b, err := json.Marshal(v)
	return string(b), err
}
func textDetailsToolResult(text string, details any, target string) (agentschema.ToolResult, error) {
	raw, ok := details.([]byte)
	if !ok {
		var err error
		if raw, err = json.Marshal(details); err != nil {
			return agentschema.ToolResult{}, err
		}
	}
	out := agentschema.TextToolResult(text)
	out.Details, out.Metadata.Target = raw, target
	return out, nil
}
func jsonDetailsToolResult(modelValue, detailsValue any, target string) (agentschema.ToolResult, error) {
	content, err := json.Marshal(modelValue)
	if err != nil {
		return agentschema.ToolResult{}, err
	}
	return textDetailsToolResult(string(content), detailsValue, target)
}

func ContextWithWorkspaceChangeScope(ctx context.Context, scope WorkspaceChangeScope) context.Context {
	scope.RunID, scope.SessionID, scope.ReviewThreadID = strings.TrimSpace(scope.RunID), strings.TrimSpace(scope.SessionID), strings.TrimSpace(scope.ReviewThreadID)
	return context.WithValue(cmp.Or(ctx, context.Background()), workspaceChangeScopeKey{}, scope)
}
func WorkspaceChangeScopeFromContext(ctx context.Context) WorkspaceChangeScope {
	if ctx == nil {
		return WorkspaceChangeScope{}
	}
	scope, _ := ctx.Value(workspaceChangeScopeKey{}).(WorkspaceChangeScope)
	return scope
}

func newWorkspaceMutationAdapter(svc *workspacefs.Service, provider WorkspaceMetadataProvider) agenttools.MutationAdapter {
	return &workspaceMutationAdapter{svc, filepath.Clean(strings.TrimSpace(svc.Workspace())), provider}
}
func (a *workspaceMutationAdapter) Identity() agentschema.CapabilityIdentity {
	if a == nil {
		return agentschema.CapabilityIdentity{}
	}
	return agentschema.CapabilityIdentity{Kind: "denova.workspace.mutation", Version: 1, ConfigHash: fmt.Sprintf("%x", sha256.Sum256([]byte(a.workspace)))}
}

func (a *workspaceMutationAdapter) Edit(ctx context.Context, req agenttools.EditRequest) (agentschema.ToolResult, error) {
	if a == nil || a.fs == nil {
		return agentschema.ToolResult{}, errors.New("workspace mutation adapter is not configured")
	}
	meta := workspaceChangeMetadata(ctx, a.metadata)
	var res workspacefs.MutationResult
	var warnings []string
	var err error
	switch req.Operation {
	case "", agenttools.EditOperationReplace:
		if len(req.Edits) == 0 {
			return agentschema.ToolResult{}, errors.New("edit replace requires at least one edits item")
		}
		edits := make([]workspacefs.TextEdit, len(req.Edits))
		for i, e := range req.Edits {
			edits[i] = workspacefs.TextEdit{OldString: e.OldString, NewString: e.NewString, ReplaceAll: e.ReplaceAll}
		}
		res, err = a.fs.ApplyEdits(ctx, workspacefs.ApplyEditsRequest{Path: req.Path, Edits: edits, Metadata: meta})
	case agenttools.EditOperationDelete:
		if len(req.Edits) != 0 {
			return agentschema.ToolResult{}, errors.New("normalized edit delete must not include edits")
		}
		if res, err = a.fs.DeleteFile(ctx, workspacefs.DeleteFileRequest{Path: req.Path, Metadata: meta}); err == nil && req.IgnoredEditCount > 0 {
			warnings = []string{ignoredDeleteEditsWarning}
		}
	default:
		return agentschema.ToolResult{}, fmt.Errorf("unsupported edit operation %q", req.Operation)
	}
	if err != nil {
		return agentschema.ToolResult{}, err
	}
	return workspaceMutationToolResult(res, warnings...)
}

func (a *workspaceMutationAdapter) Write(ctx context.Context, req agenttools.WriteRequest) (agentschema.ToolResult, error) {
	if a == nil || a.fs == nil {
		return agentschema.ToolResult{}, errors.New("workspace mutation adapter is not configured")
	}
	res, err := a.fs.ReplaceFile(ctx, workspacefs.ReplaceFileRequest{Path: req.Path, Content: req.Content, Metadata: workspaceChangeMetadata(ctx, a.metadata)})
	if err != nil {
		var fsErr *workspacefs.Error
		if errors.As(err, &fsErr) && fsErr != nil && fsErr.Code == workspacefs.ErrorCodeNoChange {
			path, _ := fsErr.Details["path"].(string)
			payload := map[string]any{
				"schema": "workspace_change.tool_noop.v1", "status": "unchanged", "path": path,
				"message": "The file already matches the requested content. No write is needed; continue without retrying.", "workspace_mutated": false,
			}
			if out, mErr := jsonDetailsToolResult(payload, payload, ""); mErr == nil {
				return out, nil
			}
		}
		return agentschema.ToolResult{}, err
	}
	return workspaceMutationToolResult(res)
}

func workspaceChangeMetadata(ctx context.Context, provider WorkspaceMetadataProvider) workspacefs.Metadata {
	if provider != nil {
		return provider(ctx)
	}
	scope := WorkspaceChangeScopeFromContext(ctx)
	return workspacefs.Metadata{RunID: scope.RunID, SessionID: scope.SessionID, ToolCallID: agentexecution.ToolExecutionID(ctx, strings.TrimSpace(agentexecution.ToolCallID(ctx)))}
}

func workspaceMutationToolResult(res workspacefs.MutationResult, warnings ...string) (agentschema.ToolResult, error) {
	content, err := workspacefs.MarshalToolReceipt(res, warnings...)
	if err != nil {
		return agentschema.ToolResult{}, fmt.Errorf("serialize workspace mutation receipt: %w", err)
	}
	return textDetailsToolResult(content, []byte(content), "")
}

// FormatWorkspaceChangeError converts structured workspacefs failures into the stable tool error protocol.
func FormatWorkspaceChangeError(toolName string, err error) (string, bool) {
	var fsErr *workspacefs.Error
	if !errors.As(err, &fsErr) || fsErr == nil {
		return "", false
	}
	msg, details := fsErr.Message, maps.Clone(fsErr.Details)
	if fsErr.Code == workspacefs.ErrorCodeRevisionConflict {
		msg = "Workspace file changed during the tool call; retry the operation."
	}
	maps.DeleteFunc(details, func(k string, _ any) bool { return strings.Contains(strings.ToLower(k), "revision") })
	mutated, _ := fsErr.Details["workspace_mutated"].(bool)
	retryable := slices.Contains([]string{workspacefs.ErrorCodeInvalidEdit, workspacefs.ErrorCodeRevisionConflict, workspacefs.ErrorCodeNotFound, workspacefs.ErrorCodeConflict}, fsErr.Code)
	payload := map[string]any{
		"schema": "workspace_change.tool_error.v1", "status": "rejected", "tool": normalizeToolName(toolName),
		"code": fsErr.Code, "message": msg, "retryable": retryable, "workspace_mutated": mutated,
	}
	if len(details) > 0 {
		payload["details"] = details
	}
	data, mErr := json.Marshal(payload)
	return "[tool error]\n" + string(data), mErr == nil
}
