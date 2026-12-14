package config

import (
	"maps"
	"reflect"
	"runtime"
	"slices"
	"strings"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

const (
	AgentKindIDE              = "ide"
	AgentKindGeneral          = "general"
	AgentKindInteractiveStory = "interactive_story"
	// AgentKindConfigManager is retained only to decode Beta settings and journals.
	AgentKindConfigManager  = "config_manager"
	AgentKindVersionSummary = "version_summary"
	AgentKindToolAgent      = "tool_agent"
	AgentKindImage          = "image"

	AgentContractGeneralProject = "project.general.v1"
	AgentContractWritingPrimary = "writing.primary.v1"
	AgentContractGameNarrator   = "game.narrator.v1"
	AgentContractImageCreator   = "image.creator.v1"
)

var agentSlotNames = [8]string{
	"default", AgentKindGeneral, AgentKindIDE, AgentKindInteractiveStory,
	AgentKindConfigManager, AgentKindVersionSummary, AgentKindToolAgent, AgentKindImage,
}

// AgentKindSlots holds one slot per built-in Agent kind plus Default and the
// retired ConfigManager tombstone, preserving the exact persisted TOML/JSON shape.
type AgentKindSlots[T any] struct {
	Default          T `toml:"default,omitempty" json:"default,omitempty"`
	General          T `toml:"general,omitempty" json:"general,omitempty"`
	IDE              T `toml:"ide,omitempty" json:"ide,omitempty"`
	InteractiveStory T `toml:"interactive_story,omitempty" json:"interactive_story,omitempty"`
	ConfigManager    T `toml:"config_manager,omitempty" json:"config_manager,omitempty"`
	VersionSummary   T `toml:"version_summary,omitempty" json:"version_summary,omitempty"`
	ToolAgent        T `toml:"tool_agent,omitempty" json:"tool_agent,omitempty"`
	Image            T `toml:"image,omitempty" json:"image,omitempty"`
}

func (s *AgentKindSlots[T]) allPtrs() [8]*T {
	return [8]*T{&s.Default, &s.General, &s.IDE, &s.InteractiveStory, &s.ConfigManager, &s.VersionSummary, &s.ToolAgent, &s.Image}
}

func (s *AgentKindSlots[T]) slotPtr(kind string) *T {
	ptrs := s.allPtrs()
	for i, name := range agentSlotNames {
		if name != AgentKindConfigManager && name == kind {
			return ptrs[i]
		}
	}
	return nil
}

func (s AgentKindSlots[T]) activeSlot(kind string) T {
	if kind != "default" {
		if ptr := s.slotPtr(kind); ptr != nil {
			return *ptr
		}
	}
	var zero T
	return zero
}

func (s *AgentKindSlots[T]) setActiveSlot(kind string, value T) {
	if kind != "default" {
		if ptr := s.slotPtr(kind); ptr != nil {
			*ptr = value
		}
	}
}

func mergeAgentSlots[T any](parent, child AgentKindSlots[T], merge func(T, T) T) AgentKindSlots[T] {
	var out AgentKindSlots[T]
	dp, pp, cp := out.allPtrs(), parent.allPtrs(), child.allPtrs()
	for i := range dp {
		*dp[i] = merge(*pp[i], *cp[i])
	}
	return out
}

func mapAgentSlots[T any](s AgentKindSlots[T], fn func(T) T) AgentKindSlots[T] {
	for _, p := range s.allPtrs() {
		*p = fn(*p)
	}
	return s
}

func replaceActiveAgentSlots[T any](dst *AgentKindSlots[T], src AgentKindSlots[T]) {
	cm := dst.ConfigManager
	*dst = src
	dst.ConfigManager = cm
}

type AgentKindDefinition struct {
	Kind, SessionID  string
	ToolCapabilities []string
}

var commonPrimaryToolCaps = []string{
	AgentToolFilesystemRead, AgentToolWorkspaceWrite, AgentToolShell, AgentToolWebSearch, AgentToolWebFetch,
	AgentToolBrowser, AgentToolAsk, AgentToolTodo, AgentToolSkills, AgentToolDelegation, AgentToolScript,
	AgentToolConfigRead, AgentToolConfigApply,
}

var agentKindRegistry = []AgentKindDefinition{
	{Kind: AgentKindGeneral, ToolCapabilities: append(slices.Clone(commonPrimaryToolCaps[:11]), AgentToolTrajectory, AgentToolConfigRead, AgentToolConfigApply)},
	{Kind: AgentKindIDE, ToolCapabilities: append(slices.Clone(commonPrimaryToolCaps), AgentToolLoreRead, AgentToolLoreWrite, AgentToolImageGeneration)},
	{Kind: AgentKindInteractiveStory, ToolCapabilities: []string{
		AgentToolFilesystemRead, AgentToolWebSearch, AgentToolWebFetch, AgentToolBrowser,
		AgentToolSkills, AgentToolDelegation, AgentToolLoreRead, AgentToolScript, AgentToolTodo,
	}},
	{Kind: AgentKindVersionSummary, SessionID: "version-summary-agent"},
	{Kind: AgentKindToolAgent, SessionID: "tool-agent"},
	{Kind: AgentKindImage, SessionID: "image-agent", ToolCapabilities: []string{
		AgentToolFilesystemRead, AgentToolWorkspaceWrite, AgentToolShell, AgentToolWebSearch,
		AgentToolWebFetch, AgentToolBrowser, AgentToolSkills, AgentToolImageGeneration,
	}},
}

func AgentKindDefinitions() []AgentKindDefinition {
	out := make([]AgentKindDefinition, len(agentKindRegistry))
	for i, d := range agentKindRegistry {
		d.ToolCapabilities = slices.Clone(d.ToolCapabilities)
		out[i] = d
	}
	return out
}

func LookupAgentKind(kind string) (AgentKindDefinition, bool) {
	if def, ok := findByID(agentKindRegistry, kind, func(d AgentKindDefinition) string { return d.Kind }); ok {
		def.ToolCapabilities = slices.Clone(def.ToolCapabilities)
		return def, true
	}
	return AgentKindDefinition{}, false
}

type AgentContractDefinition struct {
	ID             string `json:"id"`
	RuntimeKind    string `json:"runtime_kind"`
	TitleKey       string `json:"title_key"`
	DescriptionKey string `json:"description_key"`
}

var agentContractRegistry = []AgentContractDefinition{
	{AgentContractGeneralProject, AgentKindGeneral, "agents.general.title", "agents.contract.general"},
	{AgentContractWritingPrimary, AgentKindIDE, "agents.ide.title", "agents.contract.writing"},
	{AgentContractGameNarrator, AgentKindInteractiveStory, "agents.interactiveStory.title", "agents.contract.game"},
	{AgentContractImageCreator, AgentKindImage, "agents.image.title", "agents.contract.image"},
}

func AgentContractDefinitions() []AgentContractDefinition { return slices.Clone(agentContractRegistry) }
func LookupAgentContract(id string) (AgentContractDefinition, bool) {
	return findByID(agentContractRegistry, strings.TrimSpace(id), func(d AgentContractDefinition) string { return d.ID })
}
func AgentContractForRuntimeKind(kind string) (AgentContractDefinition, bool) {
	return findByID(agentContractRegistry, strings.TrimSpace(kind), func(d AgentContractDefinition) string { return d.RuntimeKind })
}
func IsReservedAgentID(id string) bool {
	return slices.Contains(agentSlotNames[1:], strings.TrimSpace(id))
}

type AgentToolCapability struct {
	Source, TitleKey, DescriptionKey string
	Descriptor                       AgentToolDescriptorSummary
	toolNames, windowsToolNames      []string
	toolDescriptors                  map[string]AgentToolDescriptorSummary
	runtimeAvailability, noSubAgent  bool
	runtimeResultLimits              map[string]struct{}
}

type toolCapFlag uint8

const (
	capRuntime toolCapFlag = 1 << iota
	capNoSub
	capLimitAll
)

var agentToolCapabilities = func() []AgentToolCapability {
	type spec struct {
		source, key     string
		tools, winTools []string
		flags           toolCapFlag
		limitOnly       []string
		desc            agenttool.ToolDescriptor
		overrides       map[string]agenttool.ToolDescriptor
	}
	mk := func(src agenttool.ToolSource, exec agenttool.ToolExecutionClass, mut agenttool.ToolMutationScope, post agenttool.ToolPostCheckPolicy, rec agenttool.ToolRecoveryClass, steer agenttool.SteeringPolicy, pres agenttool.ToolPresentationKind) agenttool.ToolDescriptor {
		ret := agentschema.ToolResultDeferred
		if mut != agenttool.ToolMutationNone || rec == agenttool.ToolRecoveryNonIdempotent {
			ret = agentschema.ToolResultProtected
		}
		return agenttool.ToolDescriptor{
			Source: src, Execution: exec, MutationScope: mut, PostCheck: post, Recovery: rec,
			ResultProjection: agentschema.ToolResultBoundedModelContext, ResultRetention: ret,
			Steering: steer, MaxResultBytes: 128 << 10, Presentation: agenttool.UniformToolPresentation(pres),
		}
	}
	rd := func(src agenttool.ToolSource, pres agenttool.ToolPresentationKind, rk agentschema.ToolResultRecoveryKind) agenttool.ToolDescriptor {
		d := mk(src, agenttool.ToolExecutionParallelRead, agenttool.ToolMutationNone, agenttool.ToolPostCheckNone, agenttool.ToolRecoveryReadOnly, agenttool.SteeringFinishCurrent, pres)
		d.ResultRecoveryKind = rk
		return d
	}
	webRd := func(pres agenttool.ToolPresentationKind, rk agentschema.ToolResultRecoveryKind, ret agentschema.ToolResultRetentionMode) agenttool.ToolDescriptor {
		d := rd(agenttool.ToolSourceWeb, pres, rk)
		d.Steering, d.ResultRetention = agenttool.SteeringInterruptibleWait, ret
		return d
	}
	wr := func(src agenttool.ToolSource, rec agenttool.ToolRecoveryClass, pres agenttool.ToolPresentationKind) agenttool.ToolDescriptor {
		return mk(src, agenttool.ToolExecutionWorkspaceExclusive, agenttool.ToolMutationWorkspace, agenttool.ToolPostCheckWorkspaceChange, rec, agenttool.SteeringFinishCurrent, pres)
	}
	prot := func(exec agenttool.ToolExecutionClass, rec agenttool.ToolRecoveryClass, steer agenttool.SteeringPolicy, pres agenttool.ToolPresentationKind, maxBytes int) agenttool.ToolDescriptor {
		d := mk(agenttool.ToolSourceOther, exec, agenttool.ToolMutationNone, agenttool.ToolPostCheckNone, rec, steer, pres)
		d.ResultRetention, d.MaxResultBytes = agentschema.ToolResultProtected, maxBytes
		return d
	}
	mustSum := func(d agenttool.ToolDescriptor) AgentToolDescriptorSummary {
		s, err := SummarizeAgentToolDescriptor(d)
		if err != nil {
			panic(err)
		}
		return s
	}
	specs := []spec{
		{source: AgentToolFilesystemRead, key: "filesystemRead", tools: []string{"read", "glob", "grep"}, flags: capLimitAll,
			desc: rd(agenttool.ToolSourceRead, agenttool.ToolPresentationGeneric, agentschema.ToolResultRecoveryRead),
			overrides: map[string]agenttool.ToolDescriptor{
				"glob": rd(agenttool.ToolSourceRead, agenttool.ToolPresentationGeneric, agentschema.ToolResultRecoveryRerun),
				"grep": rd(agenttool.ToolSourceRead, agenttool.ToolPresentationSearch, agentschema.ToolResultRecoveryRerun),
			}},
		{source: AgentToolWorkspaceWrite, key: "workspaceWrite", tools: []string{"write", "edit"}, flags: capLimitAll,
			desc: wr(agenttool.ToolSourceWrite, agenttool.ToolRecoveryReconcilable, agenttool.ToolPresentationFile)},
		{source: AgentToolShell, key: "shell", tools: []string{"bash"}, winTools: []string{"pwsh"}, flags: capRuntime | capLimitAll,
			desc: mk(agenttool.ToolSourceShell, agenttool.ToolExecutionWorkspaceExclusive, agenttool.ToolMutationExternal, agenttool.ToolPostCheckExternalReceipt, agenttool.ToolRecoveryNonIdempotent, agenttool.SteeringFinishCurrent, agenttool.ToolPresentationTerminal)},
		{source: AgentToolWebSearch, key: "webSearch", tools: []string{"web_search"},
			desc: webRd(agenttool.ToolPresentationSearch, agentschema.ToolResultRecoveryRerun, agentschema.ToolResultDeferred)},
		{source: AgentToolWebFetch, key: "webFetch", tools: []string{"web_fetch"},
			desc: webRd(agenttool.ToolPresentationWeb, agentschema.ToolResultRecoveryRefetch, agentschema.ToolResultEagerCandidate)},
		{source: AgentToolBrowser, key: "browser", tools: []string{"browser"}, flags: capRuntime | capLimitAll,
			desc: mk(agenttool.ToolSourceWeb, agenttool.ToolExecutionSessionExclusive, agenttool.ToolMutationExternal, agenttool.ToolPostCheckExternalReceipt, agenttool.ToolRecoveryNonIdempotent, agenttool.SteeringFinishCurrent, agenttool.ToolPresentationBrowser)},
		{source: AgentToolAsk, key: "ask", tools: []string{"ask"}, flags: capRuntime | capNoSub,
			desc: prot(agenttool.ToolExecutionInteractiveWait, agenttool.ToolRecoveryReadOnly, agenttool.SteeringInterruptibleWait, agenttool.ToolPresentationInteraction, 256<<10)},
		{source: AgentToolTodo, key: "todo", tools: []string{"todo"}, flags: capNoSub,
			desc: mk(agenttool.ToolSourceWrite, agenttool.ToolExecutionSessionExclusive, agenttool.ToolMutationSession, agenttool.ToolPostCheckSessionState, agenttool.ToolRecoveryIdempotent, agenttool.SteeringFinishCurrent, agenttool.ToolPresentationTodo)},
		{source: AgentToolSkills, key: "skills", tools: []string{"skill", "read"}, flags: capRuntime, limitOnly: []string{"read"},
			desc:      rd(agenttool.ToolSourceOther, agenttool.ToolPresentationGeneric, agentschema.ToolResultRecoveryRerun),
			overrides: map[string]agenttool.ToolDescriptor{"read": rd(agenttool.ToolSourceRead, agenttool.ToolPresentationGeneric, agentschema.ToolResultRecoveryRead)}},
		{source: AgentToolDelegation, key: "delegation", tools: []string{"send", "await", "list_agents"}, flags: capRuntime | capNoSub | capLimitAll,
			desc: prot(agenttool.ToolExecutionChild, agenttool.ToolRecoveryReconcilable, agenttool.SteeringFinishCurrent, agenttool.ToolPresentationDelegation, 128<<10),
			overrides: map[string]agenttool.ToolDescriptor{
				"await":       prot(agenttool.ToolExecutionInteractiveWait, agenttool.ToolRecoveryReadOnly, agenttool.SteeringInterruptibleWait, agenttool.ToolPresentationDelegation, 128<<10),
				"list_agents": rd(agenttool.ToolSourceOther, agenttool.ToolPresentationDelegation, agentschema.ToolResultRecoveryRerun),
			}},
		{source: AgentToolScript, key: "script", tools: []string{"script"}, flags: capLimitAll,
			desc: prot(agenttool.ToolExecutionChild, agenttool.ToolRecoveryNonIdempotent, agenttool.SteeringFinishCurrent, agenttool.ToolPresentationScript, 128<<10)},
		{source: AgentToolTrajectory, key: "trajectory", tools: []string{"read"}, flags: capRuntime | capNoSub | capLimitAll,
			desc: rd(agenttool.ToolSourceRead, agenttool.ToolPresentationFile, agentschema.ToolResultRecoveryRead)},
		{source: AgentToolConfigRead, key: "configRead", tools: []string{"config_read"}, flags: capLimitAll,
			desc: rd(agenttool.ToolSourceRead, agenttool.ToolPresentationGeneric, agentschema.ToolResultRecoveryRerun)},
		{source: AgentToolConfigApply, key: "configApply", tools: []string{"config_apply"}, flags: capLimitAll,
			desc: mk(agenttool.ToolSourceWrite, agenttool.ToolExecutionConfigExclusive, agenttool.ToolMutationConfig, agenttool.ToolPostCheckConfigRevision, agenttool.ToolRecoveryReconcilable, agenttool.SteeringFinishCurrent, agenttool.ToolPresentationGeneric)},
		{source: AgentToolEventRead, key: "eventRead", tools: []string{"read"}, flags: capRuntime | capNoSub | capLimitAll,
			desc: rd(agenttool.ToolSourceRead, agenttool.ToolPresentationGeneric, agentschema.ToolResultRecoveryRead)},
		{source: AgentToolLoreRead, key: "loreRead", tools: []string{"query_lore_items", "list_lore_materials"},
			desc: rd(agenttool.ToolSource("denova.lore"), agenttool.ToolPresentationGeneric, agentschema.ToolResultRecoveryRerun)},
		{source: AgentToolLoreWrite, key: "loreWrite", tools: []string{"write_lore_items"},
			desc: wr(agenttool.ToolSource("denova.lore"), agenttool.ToolRecoveryReconcilable, agenttool.ToolPresentationFile)},
		{source: AgentToolImageGeneration, key: "imageGeneration", tools: []string{"generate_image"},
			desc: wr(agenttool.ToolSourceImage, agenttool.ToolRecoveryNonIdempotent, agenttool.ToolPresentationImage)},
	}
	out := make([]AgentToolCapability, 0, len(specs))
	for _, s := range specs {
		allNames, sum := append(slices.Clone(s.tools), s.winTools...), mustSum(s.desc)
		descs := make(map[string]AgentToolDescriptorSummary, len(allNames))
		for _, n := range allNames {
			descs[n] = sum
		}
		for n, d := range s.overrides {
			descs[n] = mustSum(d)
		}
		limitNames := s.limitOnly
		if s.flags&capLimitAll != 0 {
			limitNames = allNames
		}
		var limits map[string]struct{}
		if len(limitNames) > 0 {
			limits = make(map[string]struct{}, len(limitNames))
			for _, n := range limitNames {
				limits[n] = struct{}{}
			}
		}
		out = append(out, AgentToolCapability{
			Source: s.source, TitleKey: "agents.tool." + s.key + ".title", DescriptionKey: "agents.tool." + s.key + ".subtitle",
			Descriptor: sum, toolNames: slices.Clone(s.tools), windowsToolNames: slices.Clone(s.winTools),
			toolDescriptors: descs, runtimeAvailability: s.flags&capRuntime != 0, noSubAgent: s.flags&capNoSub != 0, runtimeResultLimits: limits,
		})
	}
	return out
}()

func AgentToolCapabilities() []AgentToolCapability {
	out := make([]AgentToolCapability, len(agentToolCapabilities))
	for i, c := range agentToolCapabilities {
		c.toolNames, c.windowsToolNames = slices.Clone(c.toolNames), slices.Clone(c.windowsToolNames)
		c.toolDescriptors, c.runtimeResultLimits = maps.Clone(c.toolDescriptors), maps.Clone(c.runtimeResultLimits)
		out[i] = c
	}
	return out
}

type AgentToolDescriptorSummary struct {
	Source             agenttool.ToolSource                `json:"source"`
	Execution          agenttool.ToolExecutionClass        `json:"execution"`
	MutationScope      agenttool.ToolMutationScope         `json:"mutation_scope"`
	PostCheck          agenttool.ToolPostCheckPolicy       `json:"post_check"`
	Recovery           agenttool.ToolRecoveryClass         `json:"recovery"`
	ResultRecoveryKind agentschema.ToolResultRecoveryKind  `json:"result_recovery_kind,omitempty"`
	ResultProjection   agentschema.ToolResultProjection    `json:"result_projection"`
	ResultRetention    agentschema.ToolResultRetentionMode `json:"result_retention"`
	Steering           agenttool.SteeringPolicy            `json:"steering"`
	MaxResultBytes     int                                 `json:"max_result_bytes"`
	CallPresentation   agenttool.ToolPresentationKind      `json:"call_presentation"`
	ResultPresentation agenttool.ToolPresentationKind      `json:"result_presentation"`
}

type AgentToolCapabilityCatalogEntry struct {
	Capability           string                                `json:"capability"`
	TitleKey             string                                `json:"title_key"`
	DescriptionKey       string                                `json:"description_key"`
	ToolNames            []string                              `json:"tool_names"`
	Descriptor           AgentToolDescriptorSummary            `json:"descriptor"`
	ToolDescriptors      map[string]AgentToolDescriptorSummary `json:"tool_descriptors"`
	AvailableToSubAgents bool                                  `json:"available_to_subagents"`
}

type AgentToolAvailability string

const (
	AgentToolAvailabilityAvailable       AgentToolAvailability = "available"
	AgentToolAvailabilityRuntimeCheck    AgentToolAvailability = "runtime_check"
	AgentToolAvailabilityUnavailable     AgentToolAvailability = "unavailable"
	AgentToolUnavailableDisabledByPolicy                       = "agents.tool.unavailable.disabledByPolicy"
)

type ResolvedAgentToolCapability struct {
	AgentToolCapabilityCatalogEntry
	Allowed              bool                  `json:"allowed"`
	Availability         AgentToolAvailability `json:"availability"`
	UnavailableReasonKey string                `json:"unavailable_reason_key,omitempty"`
}

func AgentToolCapabilityCatalogForGOOS(goos string) []AgentToolCapabilityCatalogEntry {
	out := make([]AgentToolCapabilityCatalogEntry, len(agentToolCapabilities))
	for i, c := range agentToolCapabilities {
		out[i] = catalogEntryForCapability(c, goos, 0)
	}
	return out
}

func ResolveAgentToolManifestForGOOS(settings ResolvedAgentToolSettings, agentKind, goos string, maxResultBytes ...int) []ResolvedAgentToolCapability {
	def, ok := LookupAgentKind(agentKind)
	if !ok {
		return []ResolvedAgentToolCapability{}
	}
	limit := 0
	for _, v := range maxResultBytes {
		if v > 0 {
			limit = v
			break
		}
	}
	out := make([]ResolvedAgentToolCapability, 0, len(def.ToolCapabilities))
	for _, src := range def.ToolCapabilities {
		if c, found := findByID(agentToolCapabilities, src, func(c AgentToolCapability) string { return c.Source }); found {
			allowed, avail, reason := AgentToolAllowed(settings, c.Source), AgentToolAvailabilityAvailable, ""
			if !allowed {
				avail, reason = AgentToolAvailabilityUnavailable, AgentToolUnavailableDisabledByPolicy
			} else if c.runtimeAvailability {
				avail = AgentToolAvailabilityRuntimeCheck
			}
			out = append(out, ResolvedAgentToolCapability{
				AgentToolCapabilityCatalogEntry: catalogEntryForCapability(c, goos, limit),
				Allowed:                         allowed, Availability: avail, UnavailableReasonKey: reason,
			})
		}
	}
	return out
}

func ResolveAgentToolManifestsForGOOS(cfg *Config, goos string) map[string][]ResolvedAgentToolCapability {
	limit := DefaultAgentToolResultLimitKB * 1024
	if cfg != nil && cfg.AgentToolResultLimitKB > 0 {
		limit = cfg.AgentToolResultLimitKB * 1024
	}
	result := make(map[string][]ResolvedAgentToolCapability, len(agentKindRegistry))
	for _, def := range agentKindRegistry {
		result[def.Kind] = ResolveAgentToolManifestForGOOS(ResolveAgentTools(cfg, def.Kind), def.Kind, goos, limit)
	}
	return result
}

func AgentToolAllowed(settings ResolvedAgentToolSettings, source string) bool {
	_, ok := findByID(agentToolCapabilities, source, func(c AgentToolCapability) string { return c.Source })
	return ok && settings[source]
}

func catalogEntryForCapability(c AgentToolCapability, goos string, maxResultBytes int) AgentToolCapabilityCatalogEntry {
	if goos == "" {
		goos = runtime.GOOS
	}
	names := c.toolNames
	if goos == "windows" && len(c.windowsToolNames) != 0 {
		names = c.windowsToolNames
	}
	desc, toolDescs := c.Descriptor, make(map[string]AgentToolDescriptorSummary, len(names))
	for _, name := range names {
		s := c.toolDescriptors[name]
		if maxResultBytes > 0 && hasKey(c.runtimeResultLimits, name) {
			s.MaxResultBytes = maxResultBytes
		}
		toolDescs[name] = s
	}
	if maxResultBytes > 0 && len(c.runtimeResultLimits) == len(c.toolDescriptors) {
		desc.MaxResultBytes = maxResultBytes
	}
	return AgentToolCapabilityCatalogEntry{
		Capability: c.Source, TitleKey: c.TitleKey, DescriptionKey: c.DescriptionKey,
		ToolNames: slices.Clone(names), Descriptor: desc, ToolDescriptors: toolDescs, AvailableToSubAgents: !c.noSubAgent,
	}
}

func SummarizeAgentToolDescriptor(d agenttool.ToolDescriptor) (AgentToolDescriptorSummary, error) {
	if err := d.Validate(); err != nil {
		return AgentToolDescriptorSummary{}, err
	}
	pres, err := d.Presentation.Normalize()
	if err != nil {
		return AgentToolDescriptorSummary{}, err
	}
	var out AgentToolDescriptorSummary
	copyMatchingFields(reflect.ValueOf(&out).Elem(), reflect.ValueOf(&d).Elem(), nil)
	out.CallPresentation, out.ResultPresentation = pres.Call, pres.Result
	return out, nil
}

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func coalescePtr[T any](dst **T, src *T) {
	if src != nil {
		*dst = src
	}
}

func mergePtrStruct[T any](parent, child T) T {
	pv, cv := reflect.ValueOf(&parent).Elem(), reflect.ValueOf(&child).Elem()
	for i := range pv.NumField() {
		if f := cv.Field(i); f.Kind() == reflect.Pointer && !f.IsNil() {
			pv.Field(i).Set(f)
		}
	}
	return parent
}

func boolValue(value *bool, fallback bool) bool {
	if value == nil {
		return fallback
	}
	return *value
}

func mergeBoolMap(parent, child map[string]bool, normalize func(string) string) map[string]bool {
	if len(parent) == 0 && len(child) == 0 {
		return nil
	}
	out := make(map[string]bool, len(parent)+len(child))
	for _, m := range []map[string]bool{parent, child} {
		for k, v := range m {
			if normalize != nil {
				if k = normalize(k); k == "" {
					continue
				}
			}
			out[k] = v
		}
	}
	return out
}

func mergeNamedSlice[T any](parent, child []T, idOf func(T) string, setID func(*T, string), merge func(T, T) T, keepEmpty func(T) bool) []T {
	if len(child) == 0 {
		return parent
	}
	out, index := make([]T, 0, len(parent)+len(child)), make(map[string]int, len(parent)+len(child))
	put := func(item T, allowEmpty, allowMerge bool) {
		id := idOf(item)
		if id == "" {
			if allowEmpty && keepEmpty != nil && keepEmpty(item) {
				out = append(out, item)
			}
			return
		}
		if setID != nil {
			setID(&item, id)
		}
		if i, ok := index[id]; ok && allowMerge {
			out[i] = merge(out[i], item)
			return
		}
		index[id] = len(out)
		out = append(out, item)
	}
	for _, item := range parent {
		put(item, false, false)
	}
	for _, item := range child {
		put(item, true, true)
	}
	return out
}

func findByID[T any](items []T, id string, idOf func(T) string) (T, bool) {
	for _, item := range items {
		if idOf(item) == id {
			return item, true
		}
	}
	var zero T
	return zero, false
}

func upsertByID[T any](items []T, next T, idOf func(T) string, merge func(T, T) T) []T {
	for i, cur := range items {
		if idOf(cur) == idOf(next) {
			if merge != nil {
				items[i] = merge(cur, next)
			} else {
				items[i] = next
			}
			return items
		}
	}
	return append(items, next)
}
