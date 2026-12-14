package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"unicode/utf8"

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

	AgentToolFilesystemRead  = "filesystem_read"
	AgentToolWorkspaceWrite  = "workspace_write"
	AgentToolShell           = "shell"
	AgentToolWebSearch       = "web_search"
	AgentToolWebFetch        = "web_fetch"
	AgentToolBrowser         = "browser"
	AgentToolAsk             = "ask"
	AgentToolTodo            = "todo"
	AgentToolSkills          = "skills"
	AgentToolDelegation      = "delegation"
	AgentToolScript          = "script"
	AgentToolTrajectory      = "trajectory"
	AgentToolConfigRead      = "config_read"
	AgentToolConfigApply     = "config_apply"
	AgentToolEventRead       = "event_read"
	AgentToolLoreRead        = "lore_read"
	AgentToolLoreWrite       = "lore_write"
	AgentToolImageGeneration = "image_generation"

	DefaultContextCompactionRetainedTurns          = 1
	MaxContextCompactionRetainedTurns              = 30
	DefaultContextCompactionTargetMinRatio         = 0.05
	DefaultContextCompactionTargetMaxRatio         = 0.20
	AgentContextCompactionStrategyCheckpointFork   = "checkpoint_fork"
	DefaultContextCompactionThreshold              = 0.85
	DefaultContextCompactionRecoveryBand           = 0.80
	DefaultContextCompactionMaxConsecutiveFailures = 3
	MaxCheckpointGuidanceRunes                     = 1000

	DefaultAgentContextMaxFragmentBytes      = 256 * 1024
	DefaultAgentContextMaxTotalInjectedBytes = 4 * 1024 * 1024
	DefaultAgentContextMaxFragments          = 256
	DefaultAgentContextMaxMetadataFieldBytes = 4 * 1024
	DefaultAgentContextMaxProviderInputBytes = 4 * 1024 * 1024
	MaxAgentContextFragmentBytes             = 16 * 1024 * 1024
	MaxAgentContextTotalInjectedBytes        = 64 * 1024 * 1024
	MaxAgentContextFragments                 = 4096
	MaxAgentContextMetadataFieldBytes        = 64 * 1024
	MaxAgentContextProviderInputBytes        = 64 * 1024 * 1024

	AgentSkillPolicyManaged   = "managed"
	AgentSkillPolicyExplicit  = "explicit"
	AgentContextSlotStable    = "stable"
	AgentContextSlotSession   = "session"
	AgentContextSlotTurn      = "turn"
	AgentDelegationCompatible = "compatible"
	AgentDelegationSelected   = "selected"
	AgentDelegationDisabled   = "disabled"
)

var (
	ErrCustomAgentNotFound = errors.New("custom Agent is unavailable")
	agentSlotNames         = [8]string{
		"default", AgentKindGeneral, AgentKindIDE, AgentKindInteractiveStory,
		AgentKindConfigManager, AgentKindVersionSummary, AgentKindToolAgent, AgentKindImage,
	}
)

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

var (
	commonPrimaryToolCaps = []string{
		AgentToolFilesystemRead, AgentToolWorkspaceWrite, AgentToolShell, AgentToolWebSearch, AgentToolWebFetch,
		AgentToolBrowser, AgentToolAsk, AgentToolTodo, AgentToolSkills, AgentToolDelegation, AgentToolScript,
		AgentToolConfigRead, AgentToolConfigApply,
	}
	agentKindRegistry = []AgentKindDefinition{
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
)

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
		{AgentToolFilesystemRead, "filesystemRead", []string{"read", "glob", "grep"}, nil, capLimitAll, nil,
			rd(agenttool.ToolSourceRead, agenttool.ToolPresentationGeneric, agentschema.ToolResultRecoveryRead),
			map[string]agenttool.ToolDescriptor{
				"glob": rd(agenttool.ToolSourceRead, agenttool.ToolPresentationGeneric, agentschema.ToolResultRecoveryRerun),
				"grep": rd(agenttool.ToolSourceRead, agenttool.ToolPresentationSearch, agentschema.ToolResultRecoveryRerun),
			}},
		{AgentToolWorkspaceWrite, "workspaceWrite", []string{"write", "edit"}, nil, capLimitAll, nil,
			wr(agenttool.ToolSourceWrite, agenttool.ToolRecoveryReconcilable, agenttool.ToolPresentationFile), nil},
		{AgentToolShell, "shell", []string{"bash"}, []string{"pwsh"}, capRuntime | capLimitAll, nil,
			mk(agenttool.ToolSourceShell, agenttool.ToolExecutionWorkspaceExclusive, agenttool.ToolMutationExternal, agenttool.ToolPostCheckExternalReceipt, agenttool.ToolRecoveryNonIdempotent, agenttool.SteeringFinishCurrent, agenttool.ToolPresentationTerminal), nil},
		{AgentToolWebSearch, "webSearch", []string{"web_search"}, nil, 0, nil,
			webRd(agenttool.ToolPresentationSearch, agentschema.ToolResultRecoveryRerun, agentschema.ToolResultDeferred), nil},
		{AgentToolWebFetch, "webFetch", []string{"web_fetch"}, nil, 0, nil,
			webRd(agenttool.ToolPresentationWeb, agentschema.ToolResultRecoveryRefetch, agentschema.ToolResultEagerCandidate), nil},
		{AgentToolBrowser, "browser", []string{"browser"}, nil, capRuntime | capLimitAll, nil,
			mk(agenttool.ToolSourceWeb, agenttool.ToolExecutionSessionExclusive, agenttool.ToolMutationExternal, agenttool.ToolPostCheckExternalReceipt, agenttool.ToolRecoveryNonIdempotent, agenttool.SteeringFinishCurrent, agenttool.ToolPresentationBrowser), nil},
		{AgentToolAsk, "ask", []string{"ask"}, nil, capRuntime | capNoSub, nil,
			prot(agenttool.ToolExecutionInteractiveWait, agenttool.ToolRecoveryReadOnly, agenttool.SteeringInterruptibleWait, agenttool.ToolPresentationInteraction, 256<<10), nil},
		{AgentToolTodo, "todo", []string{"todo"}, nil, capNoSub, nil,
			mk(agenttool.ToolSourceWrite, agenttool.ToolExecutionSessionExclusive, agenttool.ToolMutationSession, agenttool.ToolPostCheckSessionState, agenttool.ToolRecoveryIdempotent, agenttool.SteeringFinishCurrent, agenttool.ToolPresentationTodo), nil},
		{AgentToolSkills, "skills", []string{"skill", "read"}, nil, capRuntime, []string{"read"},
			rd(agenttool.ToolSourceOther, agenttool.ToolPresentationGeneric, agentschema.ToolResultRecoveryRerun),
			map[string]agenttool.ToolDescriptor{"read": rd(agenttool.ToolSourceRead, agenttool.ToolPresentationGeneric, agentschema.ToolResultRecoveryRead)}},
		{AgentToolDelegation, "delegation", []string{"send", "await", "list_agents"}, nil, capRuntime | capNoSub | capLimitAll, nil,
			prot(agenttool.ToolExecutionChild, agenttool.ToolRecoveryReconcilable, agenttool.SteeringFinishCurrent, agenttool.ToolPresentationDelegation, 128<<10),
			map[string]agenttool.ToolDescriptor{
				"await":       prot(agenttool.ToolExecutionInteractiveWait, agenttool.ToolRecoveryReadOnly, agenttool.SteeringInterruptibleWait, agenttool.ToolPresentationDelegation, 128<<10),
				"list_agents": rd(agenttool.ToolSourceOther, agenttool.ToolPresentationDelegation, agentschema.ToolResultRecoveryRerun),
			}},
		{AgentToolScript, "script", []string{"script"}, nil, capLimitAll, nil,
			prot(agenttool.ToolExecutionChild, agenttool.ToolRecoveryNonIdempotent, agenttool.SteeringFinishCurrent, agenttool.ToolPresentationScript, 128<<10), nil},
		{AgentToolTrajectory, "trajectory", []string{"read"}, nil, capRuntime | capNoSub | capLimitAll, nil,
			rd(agenttool.ToolSourceRead, agenttool.ToolPresentationFile, agentschema.ToolResultRecoveryRead), nil},
		{AgentToolConfigRead, "configRead", []string{"config_read"}, nil, capLimitAll, nil,
			rd(agenttool.ToolSourceRead, agenttool.ToolPresentationGeneric, agentschema.ToolResultRecoveryRerun), nil},
		{AgentToolConfigApply, "configApply", []string{"config_apply"}, nil, capLimitAll, nil,
			mk(agenttool.ToolSourceWrite, agenttool.ToolExecutionConfigExclusive, agenttool.ToolMutationConfig, agenttool.ToolPostCheckConfigRevision, agenttool.ToolRecoveryReconcilable, agenttool.SteeringFinishCurrent, agenttool.ToolPresentationGeneric), nil},
		{AgentToolEventRead, "eventRead", []string{"read"}, nil, capRuntime | capNoSub | capLimitAll, nil,
			rd(agenttool.ToolSourceRead, agenttool.ToolPresentationGeneric, agentschema.ToolResultRecoveryRead), nil},
		{AgentToolLoreRead, "loreRead", []string{"query_lore_items", "list_lore_materials"}, nil, 0, nil,
			rd(agenttool.ToolSource("denova.lore"), agenttool.ToolPresentationGeneric, agentschema.ToolResultRecoveryRerun), nil},
		{AgentToolLoreWrite, "loreWrite", []string{"write_lore_items"}, nil, 0, nil,
			wr(agenttool.ToolSource("denova.lore"), agenttool.ToolRecoveryReconcilable, agenttool.ToolPresentationFile), nil},
		{AgentToolImageGeneration, "imageGeneration", []string{"generate_image"}, nil, 0, nil,
			wr(agenttool.ToolSourceImage, agenttool.ToolRecoveryNonIdempotent, agenttool.ToolPresentationImage), nil},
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

type AgentToolSettings = AgentKindSlots[AgentToolOverride]
type AgentToolOverride map[string]bool
type ResolvedAgentToolSettings map[string]bool

func (settings ResolvedAgentToolSettings) Allows(capability string) bool {
	return AgentToolAllowed(settings, capability)
}

func DefaultAgentToolSettings() AgentToolSettings {
	set := func(val bool, caps ...string) AgentToolOverride {
		m := make(AgentToolOverride, len(caps))
		for _, c := range caps {
			m[c] = val
		}
		return m
	}
	defaults := set(true, AgentToolFilesystemRead, AgentToolWorkspaceWrite, AgentToolShell, AgentToolWebSearch, AgentToolWebFetch,
		AgentToolBrowser, AgentToolAsk, AgentToolSkills, AgentToolDelegation, AgentToolScript, AgentToolLoreRead, AgentToolLoreWrite)
	for _, off := range []string{AgentToolConfigRead, AgentToolTodo, AgentToolConfigApply, AgentToolEventRead, AgentToolImageGeneration} {
		defaults[off] = false
	}
	noTools := func() AgentToolOverride {
		m := make(AgentToolOverride, len(agentToolCapabilities))
		for _, c := range agentToolCapabilities {
			m[c.Source] = false
		}
		return m
	}
	return AgentToolSettings{
		Default: defaults, General: set(true, AgentToolConfigRead, AgentToolConfigApply, AgentToolTrajectory),
		IDE: set(true, AgentToolConfigRead, AgentToolConfigApply, AgentToolImageGeneration),
		InteractiveStory: set(false, AgentToolWorkspaceWrite, AgentToolShell, AgentToolWebSearch, AgentToolWebFetch, AgentToolBrowser, AgentToolAsk,
			AgentToolDelegation, AgentToolScript, AgentToolTrajectory, AgentToolLoreWrite, AgentToolImageGeneration, AgentToolConfigRead, AgentToolConfigApply),
		VersionSummary: noTools(), ToolAgent: noTools(),
		Image: mergeBoolMap(noTools(), set(true, AgentToolSkills, AgentToolImageGeneration), nil),
	}
}

func MergeAgentToolSettings(parent, child AgentToolSettings) AgentToolSettings {
	return mergeAgentSlots(parent, child, func(p, c AgentToolOverride) AgentToolOverride { return mergeBoolMap(p, c, nil) })
}

func ResolveAgentTools(cfg *Config, agentKind string) ResolvedAgentToolSettings {
	settings := DefaultAgentToolSettings()
	if cfg != nil {
		settings = MergeAgentToolSettings(settings, cfg.AgentTools)
	}
	override := mergeBoolMap(settings.Default, settings.activeSlot(agentKind), nil)
	def, registered := LookupAgentKind(agentKind)
	resolved := make(ResolvedAgentToolSettings, len(agentToolCapabilities))
	for _, c := range agentToolCapabilities {
		resolved[c.Source] = registered && slices.Contains(def.ToolCapabilities, c.Source) && override[c.Source]
	}
	return resolved
}

type AgentPromptSettings = AgentKindSlots[AgentPromptOverride]
type AgentPromptOverride struct {
	FlowPrompt   string `toml:"flow_prompt,omitempty" json:"flow_prompt,omitempty"`
	SystemPrompt string `toml:"system_prompt,omitempty" json:"system_prompt,omitempty"`
}
type AgentPromptSourceSettings = AgentKindSlots[AgentPromptSourceList]
type AgentPromptSourceList struct {
	Sources []AgentPromptSource `json:"sources,omitempty"`
}
type AgentPromptSource struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Source   string `json:"source"`
	Content  string `json:"content"`
	Editable bool   `json:"editable,omitempty"`
	Field    string `json:"field,omitempty"`
}
type AgentPromptBlockSettings = AgentKindSlots[AgentPromptBlocks]
type AgentPromptBlocks struct {
	RuntimeContract      string `json:"runtime_contract,omitempty"`
	OutputProtocol       string `json:"output_protocol,omitempty"`
	EditableSystemPrompt string `json:"editable_system_prompt,omitempty"`
}
type ResolvedAgentPromptSettings struct {
	FlowPrompt   string `json:"flow_prompt"`
	SystemPrompt string `json:"system_prompt"`
}

func MergeAgentPromptSettings(parent, child AgentPromptSettings) AgentPromptSettings {
	return mergeAgentSlots(parent, child, mergeAgentPromptOverride)
}

func ResolveAgentPrompt(cfg *Config, agentKind string) ResolvedAgentPromptSettings {
	if cfg == nil {
		return ResolvedAgentPromptSettings{}
	}
	o := mergeAgentPromptOverride(cfg.AgentPrompts.Default, cfg.AgentPrompts.activeSlot(agentKind))
	return ResolvedAgentPromptSettings{FlowPrompt: strings.TrimSpace(o.FlowPrompt), SystemPrompt: strings.TrimSpace(o.SystemPrompt)}
}

func mergeAgentPromptOverride(parent, child AgentPromptOverride) AgentPromptOverride {
	if strings.TrimSpace(child.FlowPrompt) != "" {
		parent.FlowPrompt = child.FlowPrompt
	}
	if strings.TrimSpace(child.SystemPrompt) != "" {
		parent.SystemPrompt = child.SystemPrompt
	}
	return parent
}

func sanitizeAgentPromptSettings(settings AgentPromptSettings) AgentPromptSettings {
	return mapAgentSlots(settings, func(o AgentPromptOverride) AgentPromptOverride {
		if strings.TrimSpace(o.FlowPrompt) == "" {
			o.FlowPrompt = ""
		}
		if strings.TrimSpace(o.SystemPrompt) == "" {
			o.SystemPrompt = ""
		}
		return o
	})
}

type AgentSkillSettings = AgentKindSlots[AgentSkillOverride]
type AgentSkillOverride map[string]bool

func MergeAgentSkillSettings(parent, child AgentSkillSettings) AgentSkillSettings {
	return mergeAgentSlots(parent, child, func(p, c AgentSkillOverride) AgentSkillOverride { return mergeBoolMap(p, c, strings.TrimSpace) })
}

func ResolveAgentSkillOverrides(cfg *Config, agentKind string) map[string]bool {
	var s AgentSkillSettings
	if cfg != nil {
		s = cfg.AgentSkills
	}
	if out := mergeBoolMap(s.Default, s.activeSlot(agentKind), strings.TrimSpace); out != nil {
		return out
	}
	return map[string]bool{}
}

type AgentContextSettings = AgentKindSlots[AgentContextOverride]

type AgentContextOverride struct {
	CompactionEnabled        *bool    `toml:"compaction_enabled,omitempty" json:"compaction_enabled,omitempty"`
	CompactionThreshold      *float64 `toml:"compaction_threshold,omitempty" json:"compaction_threshold,omitempty"`
	CheckpointGuidance       *string  `toml:"checkpoint_guidance,omitempty" json:"checkpoint_guidance,omitempty"`
	ToolResultContextEnabled *bool    `toml:"tool_result_context_enabled,omitempty" json:"tool_result_context_enabled,omitempty"`
	MaxFragmentBytes         *int     `toml:"max_fragment_bytes,omitempty" json:"max_fragment_bytes,omitempty"`
	MaxTotalInjectedBytes    *int     `toml:"max_total_injected_bytes,omitempty" json:"max_total_injected_bytes,omitempty"`
	MaxFragments             *int     `toml:"max_fragments,omitempty" json:"max_fragments,omitempty"`
	MaxMetadataFieldBytes    *int     `toml:"max_metadata_field_bytes,omitempty" json:"max_metadata_field_bytes,omitempty"`
	MaxProviderInputBytes    *int     `toml:"max_provider_input_bytes,omitempty" json:"max_provider_input_bytes,omitempty"`
}

type ResolvedAgentContextSettings struct {
	CompactionEnabled        bool    `json:"compaction_enabled"`
	CompactionThreshold      float64 `json:"compaction_threshold"`
	CheckpointGuidance       string  `json:"checkpoint_guidance"`
	ToolResultContextEnabled bool    `json:"tool_result_context_enabled"`
	MaxFragmentBytes         int     `json:"max_fragment_bytes"`
	MaxTotalInjectedBytes    int     `json:"max_total_injected_bytes"`
	MaxFragments             int     `json:"max_fragments"`
	MaxMetadataFieldBytes    int     `json:"max_metadata_field_bytes"`
	MaxProviderInputBytes    int     `json:"max_provider_input_bytes"`
}

var agentContextLimits = [5]struct {
	name     string
	def, max int
}{
	{"MaxFragmentBytes", DefaultAgentContextMaxFragmentBytes, MaxAgentContextFragmentBytes},
	{"MaxTotalInjectedBytes", DefaultAgentContextMaxTotalInjectedBytes, MaxAgentContextTotalInjectedBytes},
	{"MaxFragments", DefaultAgentContextMaxFragments, MaxAgentContextFragments},
	{"MaxMetadataFieldBytes", DefaultAgentContextMaxMetadataFieldBytes, MaxAgentContextMetadataFieldBytes},
	{"MaxProviderInputBytes", DefaultAgentContextMaxProviderInputBytes, MaxAgentContextProviderInputBytes},
}

func DefaultAgentContextSettings() AgentContextSettings {
	def := AgentContextOverride{CompactionEnabled: boolPtr(true), CompactionThreshold: floatPtr(DefaultContextCompactionThreshold)}
	dv := reflect.ValueOf(&def).Elem()
	for _, spec := range agentContextLimits {
		dv.FieldByName(spec.name).Set(reflect.ValueOf(intPtr(spec.def)))
	}
	return AgentContextSettings{Default: def}
}

func MergeAgentContextSettings(parent, child AgentContextSettings) AgentContextSettings {
	return mergeAgentSlots(parent, child, mergePtrStruct[AgentContextOverride])
}

func ResolveAgentContext(cfg *Config, agentKind string) ResolvedAgentContextSettings {
	settings := DefaultAgentContextSettings()
	if cfg != nil {
		settings = MergeAgentContextSettings(settings, cfg.AgentContexts)
	}
	o := mergePtrStruct(settings.Default, settings.activeSlot(agentKind))
	res := ResolvedAgentContextSettings{
		CompactionEnabled:        boolValue(o.CompactionEnabled, true),
		CompactionThreshold:      normalizedCompactionThreshold(o.CompactionThreshold),
		CheckpointGuidance:       settingsOptionalString(o.CheckpointGuidance),
		ToolResultContextEnabled: boolValue(o.ToolResultContextEnabled, isExternalRuntimeAgentKind(agentKind)),
	}
	ov, rv := reflect.ValueOf(&o).Elem(), reflect.ValueOf(&res).Elem()
	for _, spec := range agentContextLimits {
		rv.FieldByName(spec.name).SetInt(int64(resolveInt(ov.FieldByName(spec.name).Interface().(*int), spec.def, 1, spec.max)))
	}
	return res
}

func ResolveAgentContexts(cfg *Config) map[string]ResolvedAgentContextSettings {
	resolved := make(map[string]ResolvedAgentContextSettings, len(agentKindRegistry))
	for _, def := range agentKindRegistry {
		resolved[def.Kind] = ResolveAgentContext(cfg, def.Kind)
	}
	return resolved
}

func sanitizeAgentContextOverride(o AgentContextOverride) AgentContextOverride {
	if o.CompactionThreshold != nil {
		o.CompactionThreshold = floatPtr(normalizedCompactionThreshold(o.CompactionThreshold))
	}
	if o.CheckpointGuidance != nil {
		o.CheckpointGuidance = stringPtr(strings.TrimSpace(*o.CheckpointGuidance))
	}
	ov := reflect.ValueOf(&o).Elem()
	for _, spec := range agentContextLimits {
		if f := ov.FieldByName(spec.name); f.Interface().(*int) != nil {
			f.Set(reflect.ValueOf(intPtr(resolveInt(f.Interface().(*int), spec.def, 1, spec.max))))
		}
	}
	return o
}

func validateSettingsCheckpointGuidance(settings Settings) error {
	check := func(scope string, value *string) error {
		if value != nil {
			if count := utf8.RuneCountInString(strings.TrimSpace(*value)); count > MaxCheckpointGuidanceRunes {
				return fmt.Errorf("Agent context %s checkpoint_guidance has %d characters; maximum is %d", scope, count, MaxCheckpointGuidanceRunes)
			}
		}
		return nil
	}
	for i, p := range settings.AgentContexts.allPtrs() {
		if err := check(agentSlotNames[i], p.CheckpointGuidance); err != nil {
			return err
		}
	}
	for _, agent := range settings.CustomAgents {
		if err := check("custom Agent "+agent.ID, agent.RuntimeContext.CheckpointGuidance); err != nil {
			return err
		}
	}
	return nil
}

func normalizedCompactionThreshold(value *float64) float64 {
	if value == nil {
		return DefaultContextCompactionThreshold
	}
	return min(max(*value, 0.50), 0.98)
}

type SubAgentConfig struct {
	ID           string             `toml:"id,omitempty" json:"id,omitempty"`
	Name         string             `toml:"name,omitempty" json:"name,omitempty"`
	Description  string             `toml:"description,omitempty" json:"description,omitempty"`
	SystemPrompt string             `toml:"system_prompt,omitempty" json:"system_prompt,omitempty"`
	Enabled      *bool              `toml:"enabled,omitempty" json:"enabled,omitempty"`
	Parents      []string           `toml:"parents,omitempty" json:"parents,omitempty"`
	Model        AgentModelOverride `toml:"model,omitempty" json:"model,omitempty"`
	Tools        AgentToolOverride  `toml:"tools,omitempty" json:"tools,omitempty"`
}

type AgentGeneralSubAgentSettings struct {
	Default          *bool `toml:"default,omitempty" json:"default,omitempty"`
	General          *bool `toml:"general,omitempty" json:"general,omitempty"`
	IDE              *bool `toml:"ide,omitempty" json:"ide,omitempty"`
	InteractiveStory *bool `toml:"interactive_story,omitempty" json:"interactive_story,omitempty"`
	ConfigManager    *bool `toml:"config_manager,omitempty" json:"config_manager,omitempty"`
}

var subAgentParentKinds = []string{AgentKindGeneral, AgentKindIDE, AgentKindInteractiveStory}

func SubAgentParentKinds() []string { return slices.Clone(subAgentParentKinds) }
func IsSubAgentParentKind(kind string) bool {
	return slices.Contains(subAgentParentKinds, strings.TrimSpace(kind))
}
func SubAgentEnabled(sub SubAgentConfig) bool { return boolValue(sub.Enabled, true) }
func DefaultAgentGeneralSubAgentSettings() AgentGeneralSubAgentSettings {
	return AgentGeneralSubAgentSettings{Default: boolPtr(false), General: boolPtr(true), IDE: boolPtr(true)}
}
func MergeAgentGeneralSubAgentSettings(parent, child AgentGeneralSubAgentSettings) AgentGeneralSubAgentSettings {
	return mergePtrStruct(parent, child)
}

func (s *AgentGeneralSubAgentSettings) slotPtr(parentKind string) **bool {
	switch parentKind {
	case "default":
		return &s.Default
	case AgentKindGeneral:
		return &s.General
	case AgentKindIDE:
		return &s.IDE
	case AgentKindInteractiveStory:
		return &s.InteractiveStory
	}
	return nil
}

func GeneralSubAgentEnabled(cfg *Config, parentKind string) bool {
	settings := DefaultAgentGeneralSubAgentSettings()
	if cfg != nil {
		settings = MergeAgentGeneralSubAgentSettings(settings, cfg.GeneralSubAgents)
	}
	if ptr := settings.slotPtr(parentKind); ptr != nil && *ptr != nil {
		return **ptr
	}
	return boolValue(settings.Default, false)
}

func MergeSubAgents(parent, child []SubAgentConfig) []SubAgentConfig {
	if len(child) == 0 {
		return parent
	}
	return mergeNamedSlice(
		SanitizeSubAgents(parent), SanitizeSubAgents(child),
		func(s SubAgentConfig) string { return s.ID }, nil,
		func(p, c SubAgentConfig) SubAgentConfig {
			overrideTrim(&p.ID, c.ID)
			overrideTrim(&p.Name, c.Name)
			overrideTrim(&p.Description, c.Description)
			overrideTrim(&p.SystemPrompt, c.SystemPrompt)
			coalescePtr(&p.Enabled, c.Enabled)
			if c.Parents != nil {
				p.Parents = c.Parents
			}
			p.Model, p.Tools = mergeAgentModelOverride(p.Model, c.Model), mergeBoolMap(p.Tools, c.Tools, nil)
			return p
		}, nil,
	)
}

func SanitizeSubAgents(subAgents []SubAgentConfig) []SubAgentConfig {
	if len(subAgents) == 0 {
		return subAgents
	}
	out, seen := make([]SubAgentConfig, 0, len(subAgents)), make(map[string]bool, len(subAgents))
	for _, sub := range subAgents {
		sub.ID = NormalizeSubAgentID(sub.ID)
		sub.Name, sub.Description, sub.SystemPrompt = strings.TrimSpace(sub.Name), strings.TrimSpace(sub.Description), strings.TrimSpace(sub.SystemPrompt)
		if sub.ID == "" || seen[sub.ID] || sub.Description == "" || sub.SystemPrompt == "" {
			continue
		}
		sub.Parents = normalizedUniqueStrings(sub.Parents, func(p string) string {
			if p = strings.TrimSpace(p); IsSubAgentParentKind(p) || p == AgentKindConfigManager {
				return p
			}
			return ""
		})
		if len(sub.Parents) == 0 {
			sub.Parents = nil
		}
		sub.Model, sub.Name = mergeAgentModelOverride(AgentModelOverride{}, sub.Model), firstNonEmpty(sub.Name, sub.ID)
		seen[sub.ID] = true
		out = append(out, sub)
	}
	return out
}

func NormalizeSubAgentID(id string) string {
	var b strings.Builder
	lastSep := false
	for _, r := range strings.ToLower(strings.TrimSpace(id)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastSep = false
		} else if !lastSep && b.Len() > 0 {
			if r == '_' {
				b.WriteRune('_')
			} else {
				b.WriteByte('-')
			}
			lastSep = true
		}
	}
	return strings.Trim(b.String(), "-_")
}

func SubAgentAllowedForParent(sub SubAgentConfig, parentKind string) bool {
	return SubAgentEnabled(sub) && IsSubAgentParentKind(parentKind) && slices.Contains(sub.Parents, parentKind)
}

func ResolveSubAgentModel(cfg *Config, parentKind string, sub SubAgentConfig) ResolvedModelSettings {
	resolved := ResolveAgentModel(cfg, parentKind)
	if cfg == nil {
		return resolved
	}
	tmp := *cfg
	tmp.AgentModels = MergeAgentModelSettings(
		AgentModelSettings{Default: AgentModelOverride{ProfileID: resolved.ProfileID, Temperature: resolved.Temperature, ThinkingLevel: resolved.ThinkingLevel}},
		AgentModelSettings{Default: sub.Model},
	)
	return ResolveAgentModel(&tmp, "")
}

func ResolveSubAgentTools(parent ResolvedAgentToolSettings, override AgentToolOverride) ResolvedAgentToolSettings {
	resolved := make(ResolvedAgentToolSettings, len(agentToolCapabilities))
	for _, c := range agentToolCapabilities {
		explicit, ok := override[c.Source]
		resolved[c.Source] = parent.Allows(c.Source) && (!ok || explicit)
	}
	return resolved
}

type AgentSkillPolicy struct {
	Mode    string   `toml:"mode,omitempty" json:"mode,omitempty"`
	Pinned  []string `toml:"pinned,omitempty" json:"pinned,omitempty"`
	Blocked []string `toml:"blocked,omitempty" json:"blocked,omitempty"`
}

type AgentContextBinding struct {
	ID             string `toml:"id,omitempty" json:"id,omitempty"`
	Name           string `toml:"name,omitempty" json:"name,omitempty"`
	Purpose        string `toml:"purpose,omitempty" json:"purpose,omitempty"`
	Slot           string `toml:"slot,omitempty" json:"slot,omitempty"`
	Content        string `toml:"content,omitempty" json:"content,omitempty"`
	HardLimitBytes int    `toml:"hard_limit_bytes,omitempty" json:"hard_limit_bytes,omitempty"`
}

type AgentDelegationPolicy struct {
	Mode     string   `toml:"mode,omitempty" json:"mode,omitempty"`
	AgentIDs []string `toml:"agent_ids,omitempty" json:"agent_ids,omitempty"`
}

type CustomAgentConfig struct {
	ID                string                `toml:"id,omitempty" json:"id,omitempty"`
	Name              string                `toml:"name,omitempty" json:"name,omitempty"`
	Description       string                `toml:"description,omitempty" json:"description,omitempty"`
	Contract          string                `toml:"contract,omitempty" json:"contract,omitempty"`
	Enabled           *bool                 `toml:"enabled,omitempty" json:"enabled,omitempty"`
	Instructions      string                `toml:"instructions,omitempty" json:"instructions,omitempty"`
	Model             AgentModelOverride    `toml:"model,omitempty" json:"model,omitempty"`
	Runtime           *RuntimePreferences   `toml:"runtime,omitempty" json:"runtime,omitempty"`
	Tools             AgentToolOverride     `toml:"tools,omitempty" json:"tools,omitempty"`
	ToolGuidance      map[string]string     `toml:"tool_guidance,omitempty" json:"tool_guidance,omitempty"`
	SkillPolicy       AgentSkillPolicy      `toml:"skill_policy,omitempty" json:"skill_policy,omitempty"`
	RuntimeContext    AgentContextOverride  `toml:"runtime_context,omitempty" json:"runtime_context,omitempty"`
	ContextBindings   []AgentContextBinding `toml:"context_bindings,omitempty" json:"context_bindings,omitempty"`
	Delegation        AgentDelegationPolicy `toml:"delegation,omitempty" json:"delegation,omitempty"`
	ImageAPIProfileID string                `toml:"image_api_profile_id,omitempty" json:"image_api_profile_id,omitempty"`
}

type ResolvedAgentDefinition struct {
	ID              string                `json:"id"`
	Name            string                `json:"name"`
	Contract        string                `json:"contract"`
	RuntimeKind     string                `json:"runtime_kind"`
	Revision        string                `json:"revision,omitempty"`
	Instructions    string                `json:"instructions,omitempty"`
	ToolGuidance    map[string]string     `json:"tool_guidance,omitempty"`
	SkillPolicy     AgentSkillPolicy      `json:"skill_policy"`
	ContextBindings []AgentContextBinding `json:"context_bindings,omitempty"`
	Delegation      AgentDelegationPolicy `json:"delegation"`
}

func NormalizeCustomAgentID(id string) string     { return NormalizeSubAgentID(id) }
func CustomAgentEnabled(a CustomAgentConfig) bool { return boolValue(a.Enabled, true) }
func CustomAgentRuntimeKind(a CustomAgentConfig) string {
	d, _ := LookupAgentContract(a.Contract)
	return d.RuntimeKind
}

func MergeCustomAgents(parent, child []CustomAgentConfig) []CustomAgentConfig {
	if len(child) == 0 {
		return parent
	}
	return mergeNamedSlice(
		SanitizeCustomAgents(parent), SanitizeCustomAgents(child),
		func(a CustomAgentConfig) string { return a.ID }, nil,
		func(_, next CustomAgentConfig) CustomAgentConfig { return next }, nil,
	)
}

func SanitizeCustomAgents(agents []CustomAgentConfig) []CustomAgentConfig {
	if len(agents) == 0 {
		return agents
	}
	out, seen := make([]CustomAgentConfig, 0, len(agents)), make(map[string]bool, len(agents))
	for _, item := range agents {
		if item.ID = NormalizeCustomAgentID(item.ID); item.ID == "" || IsReservedAgentID(item.ID) || seen[item.ID] {
			continue
		}
		item.Name, item.Description, item.Contract = strings.TrimSpace(item.Name), strings.TrimSpace(item.Description), strings.TrimSpace(item.Contract)
		if item.Contract != "" && CustomAgentRuntimeKind(item) == "" {
			continue
		}
		item.Instructions, item.ImageAPIProfileID = strings.TrimSpace(item.Instructions), strings.TrimSpace(item.ImageAPIProfileID)
		item.Runtime, item.Model = mergeRuntimePreferences(nil, item.Runtime), mergeAgentModelOverride(AgentModelOverride{}, item.Model)
		item.Tools, item.ToolGuidance = maps.Clone(item.Tools), sanitizeTrimmedStringMap(item.ToolGuidance, true)
		item.SkillPolicy, item.RuntimeContext = sanitizeAgentSkillPolicy(item.SkillPolicy), sanitizeAgentContextOverride(item.RuntimeContext)
		item.ContextBindings = sanitizeAgentContextBindings(item.ContextBindings)
		item.Delegation = AgentDelegationPolicy{
			Mode:     firstNonEmpty(allowedString(strings.TrimSpace(item.Delegation.Mode), AgentDelegationSelected, AgentDelegationDisabled), AgentDelegationCompatible),
			AgentIDs: normalizedUniqueStrings(item.Delegation.AgentIDs, NormalizeSubAgentID),
		}
		seen[item.ID] = true
		out = append(out, item)
	}
	return out
}

func FindCustomAgent(cfg *Config, id string) (CustomAgentConfig, bool) {
	return findCustomAgent(cfg, id, false)
}
func FindActiveCustomAgent(cfg *Config) (CustomAgentConfig, bool) {
	if cfg == nil {
		return CustomAgentConfig{}, false
	}
	return findCustomAgent(cfg, cfg.ActiveCustomAgentID, true)
}

func findCustomAgent(cfg *Config, id string, includeDisabled bool) (CustomAgentConfig, bool) {
	if id = NormalizeCustomAgentID(id); cfg == nil || id == "" {
		return CustomAgentConfig{}, false
	}
	for _, item := range cfg.CustomAgents {
		if item.ID == id && (includeDisabled || CustomAgentEnabled(item)) {
			if strings.TrimSpace(item.Name) == "" || CustomAgentRuntimeKind(item) == "" {
				return CustomAgentConfig{}, false
			}
			return item, true
		}
	}
	return CustomAgentConfig{}, false
}

func ApplyCustomAgent(cfg *Config, runtimeKind, id string) error {
	return applyCustomAgent(cfg, runtimeKind, id, false)
}
func ApplyPersistedCustomAgent(cfg *Config, runtimeKind, id string) error {
	return applyCustomAgent(cfg, runtimeKind, id, true)
}

func ApplyCustomAgentDefinition(cfg *Config, runtimeKind string, item CustomAgentConfig, includeDisabled bool) error {
	if cfg == nil {
		return errors.New("runtime config is nil")
	}
	sanitized := SanitizeCustomAgents([]CustomAgentConfig{item})
	if len(sanitized) != 1 || sanitized[0].Name == "" || (!includeDisabled && !CustomAgentEnabled(sanitized[0])) {
		return fmt.Errorf("%w: %s", ErrCustomAgentNotFound, item.ID)
	}
	item = sanitized[0]
	if CustomAgentRuntimeKind(item) != strings.TrimSpace(runtimeKind) {
		return fmt.Errorf("custom Agent %q uses contract %q for %q, not %q", item.ID, item.Contract, CustomAgentRuntimeKind(item), runtimeKind)
	}
	if def, ok := LookupAgentKind(runtimeKind); !ok || len(def.ToolCapabilities) == 0 {
		return fmt.Errorf("custom Agent contract runtime %q is unsupported", runtimeKind)
	}
	cfg.AgentModels, cfg.AgentTools, cfg.AgentPrompts, cfg.AgentSkills, cfg.AgentContexts =
		AgentModelSettings{}, AgentToolSettings{}, AgentPromptSettings{}, AgentSkillSettings{}, AgentContextSettings{}
	cfg.AgentModels.setActiveSlot(runtimeKind, item.Model)
	tools := maps.Clone(item.Tools)
	if item.Delegation.Mode == AgentDelegationDisabled {
		if tools == nil {
			tools = AgentToolOverride{}
		}
		tools[AgentToolDelegation] = false
	}
	cfg.AgentTools.setActiveSlot(runtimeKind, tools)
	cfg.AgentPrompts.setActiveSlot(runtimeKind, AgentPromptOverride{FlowPrompt: item.Instructions})
	cfg.AgentContexts.setActiveSlot(runtimeKind, item.RuntimeContext)
	if runtimeKind == AgentKindImage && item.ImageAPIProfileID != "" {
		cfg.DefaultImageAPIProfileID = item.ImageAPIProfileID
	}
	cfg.CustomAgents = upsertByID(slices.Clone(cfg.CustomAgents), item, func(a CustomAgentConfig) string { return a.ID }, nil)
	cfg.ActiveCustomAgentID, cfg.ActiveCustomAgentName, cfg.ActiveCustomAgentRevision = item.ID, item.Name, CustomAgentRevision(item)
	return nil
}

func applyCustomAgent(cfg *Config, runtimeKind, id string, includeDisabled bool) error {
	if id = NormalizeCustomAgentID(id); id == "" {
		if cfg != nil {
			cfg.ActiveCustomAgentID, cfg.ActiveCustomAgentName, cfg.ActiveCustomAgentRevision = "", "", ""
		}
		return nil
	}
	if cfg == nil {
		return errors.New("runtime config is nil")
	}
	if item, ok := findCustomAgent(cfg, id, includeDisabled); ok {
		return ApplyCustomAgentDefinition(cfg, runtimeKind, item, includeDisabled)
	}
	return fmt.Errorf("%w: %s", ErrCustomAgentNotFound, id)
}

func CustomAgentRevision(item CustomAgentConfig) string {
	if sanitized := SanitizeCustomAgents([]CustomAgentConfig{item}); len(sanitized) == 1 {
		item = sanitized[0]
	}
	encoded, _ := json.Marshal(item)
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:])
}

func ResolveAgentDefinitions(agents []CustomAgentConfig) map[string]ResolvedAgentDefinition {
	resolved := make(map[string]ResolvedAgentDefinition, len(agents)+len(agentContractRegistry))
	for _, c := range agentContractRegistry {
		resolved[c.RuntimeKind] = ResolvedAgentDefinition{
			ID: c.RuntimeKind, Contract: c.ID, RuntimeKind: c.RuntimeKind,
			SkillPolicy: AgentSkillPolicy{Mode: AgentSkillPolicyManaged}, Delegation: AgentDelegationPolicy{Mode: AgentDelegationCompatible},
		}
	}
	for _, item := range SanitizeCustomAgents(agents) {
		if item.Name == "" || !CustomAgentEnabled(item) {
			continue
		}
		guidance := maps.Clone(item.ToolGuidance)
		if guidance == nil {
			guidance = map[string]string{}
		}
		resolved[item.ID] = ResolvedAgentDefinition{
			ID: item.ID, Name: item.Name, Contract: item.Contract, RuntimeKind: CustomAgentRuntimeKind(item),
			Revision: CustomAgentRevision(item), Instructions: item.Instructions, ToolGuidance: guidance,
			SkillPolicy: item.SkillPolicy, ContextBindings: slices.Clone(item.ContextBindings), Delegation: item.Delegation,
		}
	}
	return resolved
}

func ResolveActiveAgentSkillPolicy(cfg *Config, runtimeKind string) (string, map[string]bool, []string) {
	if item, ok := FindActiveCustomAgent(cfg); ok {
		policy := sanitizeAgentSkillPolicy(item.SkillPolicy)
		overrides := make(map[string]bool, len(policy.Pinned)+len(policy.Blocked))
		for _, n := range policy.Pinned {
			overrides[n] = true
		}
		for _, n := range policy.Blocked {
			overrides[n] = false
		}
		return policy.Mode, overrides, slices.Clone(policy.Pinned)
	}
	overrides := ResolveAgentSkillOverrides(cfg, runtimeKind)
	var pinned []string
	for n, enabled := range overrides {
		if enabled {
			pinned = append(pinned, n)
		}
	}
	return AgentSkillPolicyManaged, overrides, normalizedUniqueStrings(pinned, strings.TrimSpace)
}

func sanitizeAgentSkillPolicy(p AgentSkillPolicy) AgentSkillPolicy {
	p.Mode = firstNonEmpty(allowedString(strings.TrimSpace(p.Mode), AgentSkillPolicyExplicit), AgentSkillPolicyManaged)
	p.Pinned, p.Blocked = normalizedUniqueStrings(p.Pinned, strings.TrimSpace), normalizedUniqueStrings(p.Blocked, strings.TrimSpace)
	p.Pinned = slices.DeleteFunc(p.Pinned, func(name string) bool { return slices.Contains(p.Blocked, name) })
	return p
}

func sanitizeAgentContextBindings(bindings []AgentContextBinding) []AgentContextBinding {
	out, seen := make([]AgentContextBinding, 0, len(bindings)), make(map[string]bool, len(bindings))
	for _, b := range bindings {
		if b.ID = NormalizeSubAgentID(b.ID); b.ID == "" || seen[b.ID] {
			continue
		}
		b.Name, b.Purpose, b.Content = firstNonEmpty(b.Name, b.ID), firstNonEmpty(b.Purpose, "apply user-authored Agent context"), strings.TrimSpace(b.Content)
		b.Slot = firstNonEmpty(allowedString(strings.TrimSpace(b.Slot), AgentContextSlotSession, AgentContextSlotTurn), AgentContextSlotStable)
		b.HardLimitBytes = resolveInt(&b.HardLimitBytes, DefaultAgentContextMaxFragmentBytes, 1, MaxAgentContextFragmentBytes)
		if len(b.Content) > b.HardLimitBytes && len(b.Content) <= MaxAgentContextFragmentBytes {
			b.HardLimitBytes = len(b.Content)
		}
		seen[b.ID] = true
		out = append(out, b)
	}
	return out
}

func hasKey[K comparable, V any](m map[K]V, k K) bool { _, ok := m[k]; return ok }
func overrideTrim(dst *string, src string) {
	if src != "" {
		*dst = strings.TrimSpace(src)
	}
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
func boolValue(value *bool, fallback bool) bool {
	if value == nil {
		return fallback
	}
	return *value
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

func mergeBoolMap(parent, child map[string]bool, normalize func(string) string) map[string]bool {
	if len(parent) == 0 && len(child) == 0 {
		return nil
	}
	out := make(map[string]bool, len(parent)+len(child))
	for _, m := range [2]map[string]bool{parent, child} {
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

func sanitizeTrimmedStringMap(values map[string]string, dropEmptyValue bool) map[string]string {
	out := make(map[string]string, len(values))
	for k, v := range values {
		if k, v = strings.TrimSpace(k), strings.TrimSpace(v); k != "" && (!dropEmptyValue || v != "") {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func normalizedUniqueStrings(values []string, normalize func(string) string) []string {
	out, seen := make([]string, 0, len(values)), make(map[string]bool, len(values))
	for _, v := range values {
		if v = normalize(v); v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}
