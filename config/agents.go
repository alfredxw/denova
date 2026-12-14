package config

import (
	"cmp"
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

	DefaultContextCompactionRecoveryBand           = 0.80
	DefaultContextCompactionMaxConsecutiveFailures = 3
	MaxCheckpointGuidanceRunes                     = 1000
	DefaultAgentContextMaxProviderInputBytes       = 4 << 20
	MaxAgentContextFragmentBytes                   = 16 << 20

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
	if i := slices.Index(agentSlotNames[:], kind); i >= 0 && kind != AgentKindConfigManager {
		return s.allPtrs()[i]
	}
	return nil
}
func (s AgentKindSlots[T]) activeSlot(kind string) (zero T) {
	if p := s.slotPtr(kind); kind != "default" && p != nil {
		return *p
	}
	return zero
}
func (s *AgentKindSlots[T]) setActiveSlot(kind string, value T) {
	if p := s.slotPtr(kind); kind != "default" && p != nil {
		*p = value
	}
}
func mergeAgentSlots[T any](parent, child AgentKindSlots[T], merge func(T, T) T) (out AgentKindSlots[T]) {
	for i, p := range out.allPtrs() {
		*p = merge(*parent.allPtrs()[i], *child.allPtrs()[i])
	}
	return out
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
	out := slices.Clone(agentKindRegistry)
	for i := range out {
		out[i].ToolCapabilities = slices.Clone(out[i].ToolCapabilities)
	}
	return out
}
func LookupAgentKind(kind string) (AgentKindDefinition, bool) {
	def, ok := findByID(agentKindRegistry, kind, func(d AgentKindDefinition) string { return d.Kind })
	def.ToolCapabilities = slices.Clone(def.ToolCapabilities)
	return def, ok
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
type AgentToolCapability struct {
	Source, TitleKey, DescriptionKey string
	Descriptor                       AgentToolDescriptorSummary
	tools, winTools, limitOnly       []string
	overrides                        map[string]AgentToolDescriptorSummary
	flags                            uint8 // 1=runtimeAvailability, 2=noSubAgent, 4=limitAll
}

const (
	capRuntime uint8 = 1 << iota
	capNoSub
	capLimitAll
)

var agentToolCapabilities = func() []AgentToolCapability {
	mk := func(src agenttool.ToolSource, exec agenttool.ToolExecutionClass, mut agenttool.ToolMutationScope, post agenttool.ToolPostCheckPolicy, rec agenttool.ToolRecoveryClass, steer agenttool.SteeringPolicy, pres agenttool.ToolPresentationKind, ret agentschema.ToolResultRetentionMode, rk agentschema.ToolResultRecoveryKind, maxB int) AgentToolDescriptorSummary {
		return AgentToolDescriptorSummary{src, exec, mut, post, rec, rk, agentschema.ToolResultBoundedModelContext, ret, steer, maxB, pres, pres}
	}
	rd := func(src agenttool.ToolSource, pres agenttool.ToolPresentationKind, rk agentschema.ToolResultRecoveryKind) AgentToolDescriptorSummary {
		return mk(src, agenttool.ToolExecutionParallelRead, agenttool.ToolMutationNone, agenttool.ToolPostCheckNone, agenttool.ToolRecoveryReadOnly, agenttool.SteeringFinishCurrent, pres, agentschema.ToolResultDeferred, rk, 128<<10)
	}
	wr := func(src agenttool.ToolSource, rec agenttool.ToolRecoveryClass, pres agenttool.ToolPresentationKind) AgentToolDescriptorSummary {
		return mk(src, agenttool.ToolExecutionWorkspaceExclusive, agenttool.ToolMutationWorkspace, agenttool.ToolPostCheckWorkspaceChange, rec, agenttool.SteeringFinishCurrent, pres, agentschema.ToolResultProtected, "", 128<<10)
	}
	prot := func(exec agenttool.ToolExecutionClass, rec agenttool.ToolRecoveryClass, steer agenttool.SteeringPolicy, pres agenttool.ToolPresentationKind, maxB int) AgentToolDescriptorSummary {
		return mk(agenttool.ToolSourceOther, exec, agenttool.ToolMutationNone, agenttool.ToolPostCheckNone, rec, steer, pres, agentschema.ToolResultProtected, "", maxB)
	}
	cap := func(source, key string, tools, winTools, limitOnly []string, flags uint8, desc AgentToolDescriptorSummary, ov map[string]AgentToolDescriptorSummary) AgentToolCapability {
		return AgentToolCapability{source, "agents.tool." + key + ".title", "agents.tool." + key + ".subtitle", desc, tools, winTools, limitOnly, ov, flags}
	}
	return []AgentToolCapability{
		cap(AgentToolFilesystemRead, "filesystemRead", []string{"read", "glob", "grep"}, nil, nil, capLimitAll,
			rd(agenttool.ToolSourceRead, agenttool.ToolPresentationGeneric, agentschema.ToolResultRecoveryRead),
			map[string]AgentToolDescriptorSummary{
				"glob": rd(agenttool.ToolSourceRead, agenttool.ToolPresentationGeneric, agentschema.ToolResultRecoveryRerun),
				"grep": rd(agenttool.ToolSourceRead, agenttool.ToolPresentationSearch, agentschema.ToolResultRecoveryRerun),
			}),
		cap(AgentToolWorkspaceWrite, "workspaceWrite", []string{"write", "edit"}, nil, nil, capLimitAll, wr(agenttool.ToolSourceWrite, agenttool.ToolRecoveryReconcilable, agenttool.ToolPresentationFile), nil),
		cap(AgentToolShell, "shell", []string{"bash"}, []string{"pwsh"}, nil, capRuntime|capLimitAll, mk(agenttool.ToolSourceShell, agenttool.ToolExecutionWorkspaceExclusive, agenttool.ToolMutationExternal, agenttool.ToolPostCheckExternalReceipt, agenttool.ToolRecoveryNonIdempotent, agenttool.SteeringFinishCurrent, agenttool.ToolPresentationTerminal, agentschema.ToolResultProtected, "", 128<<10), nil),
		cap(AgentToolWebSearch, "webSearch", []string{"web_search"}, nil, nil, 0, mk(agenttool.ToolSourceWeb, agenttool.ToolExecutionParallelRead, agenttool.ToolMutationNone, agenttool.ToolPostCheckNone, agenttool.ToolRecoveryReadOnly, agenttool.SteeringInterruptibleWait, agenttool.ToolPresentationSearch, agentschema.ToolResultDeferred, agentschema.ToolResultRecoveryRerun, 128<<10), nil),
		cap(AgentToolWebFetch, "webFetch", []string{"web_fetch"}, nil, nil, 0, mk(agenttool.ToolSourceWeb, agenttool.ToolExecutionParallelRead, agenttool.ToolMutationNone, agenttool.ToolPostCheckNone, agenttool.ToolRecoveryReadOnly, agenttool.SteeringInterruptibleWait, agenttool.ToolPresentationWeb, agentschema.ToolResultEagerCandidate, agentschema.ToolResultRecoveryRefetch, 128<<10), nil),
		cap(AgentToolBrowser, "browser", []string{"browser"}, nil, nil, capRuntime|capLimitAll, mk(agenttool.ToolSourceWeb, agenttool.ToolExecutionSessionExclusive, agenttool.ToolMutationExternal, agenttool.ToolPostCheckExternalReceipt, agenttool.ToolRecoveryNonIdempotent, agenttool.SteeringFinishCurrent, agenttool.ToolPresentationBrowser, agentschema.ToolResultProtected, "", 128<<10), nil),
		cap(AgentToolAsk, "ask", []string{"ask"}, nil, nil, capRuntime|capNoSub, prot(agenttool.ToolExecutionInteractiveWait, agenttool.ToolRecoveryReadOnly, agenttool.SteeringInterruptibleWait, agenttool.ToolPresentationInteraction, 256<<10), nil),
		cap(AgentToolTodo, "todo", []string{"todo"}, nil, nil, capNoSub, mk(agenttool.ToolSourceWrite, agenttool.ToolExecutionSessionExclusive, agenttool.ToolMutationSession, agenttool.ToolPostCheckSessionState, agenttool.ToolRecoveryIdempotent, agenttool.SteeringFinishCurrent, agenttool.ToolPresentationTodo, agentschema.ToolResultProtected, "", 128<<10), nil),
		cap(AgentToolSkills, "skills", []string{"skill", "read"}, nil, []string{"read"}, capRuntime,
			rd(agenttool.ToolSourceOther, agenttool.ToolPresentationGeneric, agentschema.ToolResultRecoveryRerun),
			map[string]AgentToolDescriptorSummary{"read": rd(agenttool.ToolSourceRead, agenttool.ToolPresentationGeneric, agentschema.ToolResultRecoveryRead)}),
		cap(AgentToolDelegation, "delegation", []string{"send", "await", "list_agents"}, nil, nil, capRuntime|capNoSub|capLimitAll,
			prot(agenttool.ToolExecutionChild, agenttool.ToolRecoveryReconcilable, agenttool.SteeringFinishCurrent, agenttool.ToolPresentationDelegation, 128<<10),
			map[string]AgentToolDescriptorSummary{
				"await":       prot(agenttool.ToolExecutionInteractiveWait, agenttool.ToolRecoveryReadOnly, agenttool.SteeringInterruptibleWait, agenttool.ToolPresentationDelegation, 128<<10),
				"list_agents": rd(agenttool.ToolSourceOther, agenttool.ToolPresentationDelegation, agentschema.ToolResultRecoveryRerun),
			}),
		cap(AgentToolScript, "script", []string{"script"}, nil, nil, capLimitAll, prot(agenttool.ToolExecutionChild, agenttool.ToolRecoveryNonIdempotent, agenttool.SteeringFinishCurrent, agenttool.ToolPresentationScript, 128<<10), nil),
		cap(AgentToolTrajectory, "trajectory", []string{"read"}, nil, nil, capRuntime|capNoSub|capLimitAll, rd(agenttool.ToolSourceRead, agenttool.ToolPresentationFile, agentschema.ToolResultRecoveryRead), nil),
		cap(AgentToolConfigRead, "configRead", []string{"config_read"}, nil, nil, capLimitAll, rd(agenttool.ToolSourceRead, agenttool.ToolPresentationGeneric, agentschema.ToolResultRecoveryRerun), nil),
		cap(AgentToolConfigApply, "configApply", []string{"config_apply"}, nil, nil, capLimitAll, mk(agenttool.ToolSourceWrite, agenttool.ToolExecutionConfigExclusive, agenttool.ToolMutationConfig, agenttool.ToolPostCheckConfigRevision, agenttool.ToolRecoveryReconcilable, agenttool.SteeringFinishCurrent, agenttool.ToolPresentationGeneric, agentschema.ToolResultProtected, "", 128<<10), nil),
		cap(AgentToolEventRead, "eventRead", []string{"read"}, nil, nil, capRuntime|capNoSub|capLimitAll, rd(agenttool.ToolSourceRead, agenttool.ToolPresentationGeneric, agentschema.ToolResultRecoveryRead), nil),
		cap(AgentToolLoreRead, "loreRead", []string{"query_lore_items", "list_lore_materials"}, nil, nil, 0, rd(agenttool.ToolSource("denova.lore"), agenttool.ToolPresentationGeneric, agentschema.ToolResultRecoveryRerun), nil),
		cap(AgentToolLoreWrite, "loreWrite", []string{"write_lore_items"}, nil, nil, 0, wr(agenttool.ToolSource("denova.lore"), agenttool.ToolRecoveryReconcilable, agenttool.ToolPresentationFile), nil),
		cap(AgentToolImageGeneration, "imageGeneration", []string{"generate_image"}, nil, nil, 0, wr(agenttool.ToolSourceImage, agenttool.ToolRecoveryNonIdempotent, agenttool.ToolPresentationImage), nil),
	}
}()

func AgentToolCapabilities() []AgentToolCapability { return slices.Clone(agentToolCapabilities) }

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
	agentToolUnavailableDisabledByPolicy                       = "agents.tool.unavailable.disabledByPolicy"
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
	if i := slices.IndexFunc(maxResultBytes, func(v int) bool { return v > 0 }); i >= 0 {
		limit = maxResultBytes[i]
	}
	out := make([]ResolvedAgentToolCapability, 0, len(def.ToolCapabilities))
	for _, src := range def.ToolCapabilities {
		if c, ok := findByID(agentToolCapabilities, src, func(c AgentToolCapability) string { return c.Source }); ok {
			allowed, avail, reason := settings[c.Source], AgentToolAvailabilityAvailable, ""
			if !allowed {
				avail, reason = AgentToolAvailabilityUnavailable, agentToolUnavailableDisabledByPolicy
			} else if c.flags&capRuntime != 0 {
				avail = AgentToolAvailabilityRuntimeCheck
			}
			out = append(out, ResolvedAgentToolCapability{catalogEntryForCapability(c, goos, limit), allowed, avail, reason})
		}
	}
	return out
}

func catalogEntryForCapability(c AgentToolCapability, goos string, maxResultBytes int) AgentToolCapabilityCatalogEntry {
	names, desc := c.tools, c.Descriptor
	if firstNonEmpty(goos, runtime.GOOS) == "windows" && len(c.winTools) != 0 {
		names = c.winTools
	}
	toolDescs := make(map[string]AgentToolDescriptorSummary, len(names))
	for _, name := range names {
		s := cmp.Or(c.overrides[name], c.Descriptor)
		if maxResultBytes > 0 && (c.flags&capLimitAll != 0 || slices.Contains(c.limitOnly, name)) {
			s.MaxResultBytes = maxResultBytes
		}
		toolDescs[name] = s
	}
	if maxResultBytes > 0 && c.flags&capLimitAll != 0 {
		desc.MaxResultBytes = maxResultBytes
	}
	return AgentToolCapabilityCatalogEntry{c.Source, c.TitleKey, c.DescriptionKey, slices.Clone(names), desc, toolDescs, c.flags&capNoSub == 0}
}

func SummarizeAgentToolDescriptor(d agenttool.ToolDescriptor) (AgentToolDescriptorSummary, error) {
	if err := d.Validate(); err != nil {
		return AgentToolDescriptorSummary{}, err
	}
	pres, err := d.Presentation.Normalize()
	return AgentToolDescriptorSummary{
		d.Source, d.Execution, d.MutationScope, d.PostCheck, d.Recovery, d.ResultRecoveryKind,
		d.ResultProjection, d.ResultRetention, d.Steering, d.MaxResultBytes, pres.Call, pres.Result,
	}, err
}

type AgentToolSettings = AgentKindSlots[AgentToolOverride]
type AgentToolOverride map[string]bool
type ResolvedAgentToolSettings map[string]bool

func (settings ResolvedAgentToolSettings) Allows(capability string) bool {
	_, ok := findByID(agentToolCapabilities, capability, func(c AgentToolCapability) string { return c.Source })
	return ok && settings[capability]
}

func DefaultAgentToolSettings() AgentToolSettings {
	set := func(val bool, caps ...string) AgentToolOverride {
		m := make(AgentToolOverride, len(caps))
		for _, c := range caps {
			m[c] = val
		}
		return m
	}
	defaultOff := []string{AgentToolConfigRead, AgentToolTodo, AgentToolConfigApply, AgentToolEventRead, AgentToolImageGeneration}
	defaults, noTools := make(AgentToolOverride, len(agentToolCapabilities)), make(AgentToolOverride, len(agentToolCapabilities))
	for _, c := range agentToolCapabilities {
		noTools[c.Source] = false
		if c.Source != AgentToolTrajectory {
			defaults[c.Source] = !slices.Contains(defaultOff, c.Source)
		}
	}
	return AgentToolSettings{
		Default: defaults, General: set(true, AgentToolConfigRead, AgentToolConfigApply, AgentToolTrajectory),
		IDE: set(true, AgentToolConfigRead, AgentToolConfigApply, AgentToolImageGeneration),
		InteractiveStory: set(false, AgentToolWorkspaceWrite, AgentToolShell, AgentToolWebSearch, AgentToolWebFetch, AgentToolBrowser, AgentToolAsk,
			AgentToolDelegation, AgentToolScript, AgentToolTrajectory, AgentToolLoreWrite, AgentToolImageGeneration, AgentToolConfigRead, AgentToolConfigApply),
		VersionSummary: maps.Clone(noTools), ToolAgent: maps.Clone(noTools),
		Image: mergeBoolMap(noTools, set(true, AgentToolSkills, AgentToolImageGeneration), nil),
	}
}

func ResolveAgentTools(cfg *Config, agentKind string) ResolvedAgentToolSettings {
	settings := DefaultAgentToolSettings()
	if cfg != nil {
		settings = mergeAgentSlots(settings, cfg.AgentTools, func(p, c AgentToolOverride) AgentToolOverride { return mergeBoolMap(p, c, nil) })
	}
	override, resolved := mergeBoolMap(settings.Default, settings.activeSlot(agentKind), nil), make(ResolvedAgentToolSettings, len(agentToolCapabilities))
	def, registered := LookupAgentKind(agentKind)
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

func ResolveAgentPrompt(cfg *Config, agentKind string) ResolvedAgentPromptSettings {
	if cfg == nil {
		return ResolvedAgentPromptSettings{}
	}
	o := mergeAgentPromptOverride(cfg.AgentPrompts.Default, cfg.AgentPrompts.activeSlot(agentKind))
	return ResolvedAgentPromptSettings{strings.TrimSpace(o.FlowPrompt), strings.TrimSpace(o.SystemPrompt)}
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

type AgentSkillSettings = AgentKindSlots[AgentSkillOverride]
type AgentSkillOverride map[string]bool

func ResolveAgentSkillOverrides(cfg *Config, agentKind string) map[string]bool {
	if cfg != nil {
		if out := mergeBoolMap(cfg.AgentSkills.Default, cfg.AgentSkills.activeSlot(agentKind), strings.TrimSpace); out != nil {
			return out
		}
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

var agentContextLimits = [5][2]int{
	{256 << 10, MaxAgentContextFragmentBytes}, {4 << 20, 64 << 20}, {256, 4096}, {4 << 10, 64 << 10}, {DefaultAgentContextMaxProviderInputBytes, 64 << 20},
}

func (o *AgentContextOverride) limitPtrs() [5]**int {
	return [5]**int{&o.MaxFragmentBytes, &o.MaxTotalInjectedBytes, &o.MaxFragments, &o.MaxMetadataFieldBytes, &o.MaxProviderInputBytes}
}
func defaultAgentContextSettings() AgentContextSettings {
	def := AgentContextOverride{CompactionEnabled: new(true), CompactionThreshold: new(0.85)}
	for i, p := range def.limitPtrs() {
		*p = new(agentContextLimits[i][0])
	}
	return AgentContextSettings{Default: def}
}
func ResolveAgentContext(cfg *Config, agentKind string) ResolvedAgentContextSettings {
	settings := defaultAgentContextSettings()
	if cfg != nil {
		settings = mergeAgentSlots(settings, cfg.AgentContexts, mergePtrStruct[AgentContextOverride])
	}
	o := mergePtrStruct(settings.Default, settings.activeSlot(agentKind))
	guidance := ""
	if o.CheckpointGuidance != nil {
		guidance = strings.TrimSpace(*o.CheckpointGuidance)
	}
	res := ResolvedAgentContextSettings{
		CompactionEnabled: boolValue(o.CompactionEnabled, true), CompactionThreshold: normalizedCompactionThreshold(o.CompactionThreshold),
		CheckpointGuidance: guidance, ToolResultContextEnabled: boolValue(o.ToolResultContextEnabled, isExternalRuntimeAgentKind(agentKind)),
	}
	for i, dst := range [5]*int{&res.MaxFragmentBytes, &res.MaxTotalInjectedBytes, &res.MaxFragments, &res.MaxMetadataFieldBytes, &res.MaxProviderInputBytes} {
		*dst = resolveInt(*o.limitPtrs()[i], agentContextLimits[i][0], 1, agentContextLimits[i][1])
	}
	return res
}
func sanitizeAgentContextOverride(o AgentContextOverride) AgentContextOverride {
	if o.CompactionThreshold != nil {
		o.CompactionThreshold = new(normalizedCompactionThreshold(o.CompactionThreshold))
	}
	if o.CheckpointGuidance != nil {
		o.CheckpointGuidance = new(strings.TrimSpace(*o.CheckpointGuidance))
	}
	for i, p := range o.limitPtrs() {
		if *p != nil {
			*p = new(resolveInt(*p, agentContextLimits[i][0], 1, agentContextLimits[i][1]))
		}
	}
	return o
}
func validateSettingsCheckpointGuidance(settings Settings) error {
	for i, p := range settings.AgentContexts.allPtrs() {
		if p.CheckpointGuidance != nil && utf8.RuneCountInString(strings.TrimSpace(*p.CheckpointGuidance)) > MaxCheckpointGuidanceRunes {
			return fmt.Errorf("Agent context %s checkpoint_guidance exceeds %d characters", agentSlotNames[i], MaxCheckpointGuidanceRunes)
		}
	}
	for _, a := range settings.CustomAgents {
		if a.RuntimeContext.CheckpointGuidance != nil && utf8.RuneCountInString(strings.TrimSpace(*a.RuntimeContext.CheckpointGuidance)) > MaxCheckpointGuidanceRunes {
			return fmt.Errorf("Agent context custom Agent %s checkpoint_guidance exceeds %d characters", a.ID, MaxCheckpointGuidanceRunes)
		}
	}
	return nil
}
func normalizedCompactionThreshold(v *float64) float64 {
	if v == nil {
		return 0.85
	}
	return min(max(*v, 0.50), 0.98)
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

func SubAgentParentKinds() []string { return slices.Clone(agentSlotNames[1:4]) }
func IsSubAgentParentKind(kind string) bool {
	return slices.Contains(agentSlotNames[1:4], strings.TrimSpace(kind))
}
func SubAgentEnabled(s SubAgentConfig) bool { return boolValue(s.Enabled, true) }
func SubAgentAllowedForParent(sub SubAgentConfig, parentKind string) bool {
	return SubAgentEnabled(sub) && IsSubAgentParentKind(parentKind) && slices.Contains(sub.Parents, parentKind)
}
func (s *AgentGeneralSubAgentSettings) slotPtr(parentKind string) **bool {
	if i := slices.Index(agentSlotNames[:4], parentKind); i >= 0 {
		return [4]**bool{&s.Default, &s.General, &s.IDE, &s.InteractiveStory}[i]
	}
	return nil
}
func GeneralSubAgentEnabled(cfg *Config, parentKind string) bool {
	s := AgentGeneralSubAgentSettings{Default: new(false), General: new(true), IDE: new(true)}
	if cfg != nil {
		s = mergePtrStruct(s, cfg.GeneralSubAgents)
	}
	if p := s.slotPtr(parentKind); p != nil && *p != nil {
		return **p
	}
	return boolValue(s.Default, false)
}

func mergeSubAgents(parent, child []SubAgentConfig) []SubAgentConfig {
	return mergeNamedSlice(SanitizeSubAgents(parent), SanitizeSubAgents(child), func(s SubAgentConfig) string { return s.ID }, func(p, c SubAgentConfig) SubAgentConfig {
		overrideTrimFields(&p, c, "ID", "Name", "Description", "SystemPrompt")
		p.Enabled = cmp.Or(c.Enabled, p.Enabled)
		if c.Parents != nil {
			p.Parents = c.Parents
		}
		p.Model, p.Tools = mergeAgentModelOverride(p.Model, c.Model), mergeBoolMap(p.Tools, c.Tools, nil)
		return p
	}, nil)
}

func SanitizeSubAgents(subAgents []SubAgentConfig) []SubAgentConfig {
	if len(subAgents) == 0 {
		return subAgents
	}
	out, seen := make([]SubAgentConfig, 0, len(subAgents)), make(map[string]bool, len(subAgents))
	for _, sub := range subAgents {
		sub.ID = NormalizeSubAgentID(sub.ID)
		trimStrings(&sub.Name, &sub.Description, &sub.SystemPrompt)
		if sub.ID == "" || seen[sub.ID] || sub.Description == "" || sub.SystemPrompt == "" {
			continue
		}
		sub.Parents = normalizedUniqueStrings(sub.Parents, func(p string) string {
			if p = strings.TrimSpace(p); IsSubAgentParentKind(p) || p == AgentKindConfigManager {
				return p
			}
			return ""
		})
		sub.Model, sub.Name, seen[sub.ID] = mergeAgentModelOverride(AgentModelOverride{}, sub.Model), firstNonEmpty(sub.Name, sub.ID), true
		out = append(out, sub)
	}
	return out
}

func NormalizeSubAgentID(id string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(id)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else if s := b.String(); len(s) > 0 && s[len(s)-1] != '-' && s[len(s)-1] != '_' {
			if r == '_' {
				b.WriteByte('_')
			} else {
				b.WriteByte('-')
			}
		}
	}
	return strings.Trim(b.String(), "-_")
}

func ResolveSubAgentModel(cfg *Config, parentKind string, sub SubAgentConfig) ResolvedModelSettings {
	r := ResolveAgentModel(cfg, parentKind)
	if cfg == nil {
		return r
	}
	tmp := *cfg
	tmp.AgentModels = AgentModelSettings{Default: mergeAgentModelOverride(AgentModelOverride{r.ProfileID, r.Temperature, r.ThinkingLevel}, sub.Model)}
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

func NormalizeCustomAgentID(id string) string { return NormalizeSubAgentID(id) }
func CustomAgentRuntimeKind(a CustomAgentConfig) string {
	d, _ := LookupAgentContract(a.Contract)
	return d.RuntimeKind
}
func mergeCustomAgents(parent, child []CustomAgentConfig) []CustomAgentConfig {
	return mergeNamedSlice(SanitizeCustomAgents(parent), SanitizeCustomAgents(child), func(a CustomAgentConfig) string { return a.ID }, func(_, next CustomAgentConfig) CustomAgentConfig { return next }, nil)
}

func SanitizeCustomAgents(agents []CustomAgentConfig) []CustomAgentConfig {
	if len(agents) == 0 {
		return agents
	}
	out, seen := make([]CustomAgentConfig, 0, len(agents)), make(map[string]bool, len(agents))
	for _, item := range agents {
		if item.ID = NormalizeCustomAgentID(item.ID); item.ID == "" || slices.Contains(agentSlotNames[1:], item.ID) || seen[item.ID] {
			continue
		}
		trimStrings(&item.Name, &item.Description, &item.Contract, &item.Instructions, &item.ImageAPIProfileID)
		if item.Contract != "" && CustomAgentRuntimeKind(item) == "" {
			continue
		}
		item.Runtime, item.Model = mergeRuntimePreferences(nil, item.Runtime), mergeAgentModelOverride(AgentModelOverride{}, item.Model)
		item.Tools, item.ToolGuidance = maps.Clone(item.Tools), sanitizeTrimmedStringMap(item.ToolGuidance, true)
		item.SkillPolicy, item.RuntimeContext = sanitizeAgentSkillPolicy(item.SkillPolicy), sanitizeAgentContextOverride(item.RuntimeContext)
		bindings, seenB := make([]AgentContextBinding, 0, len(item.ContextBindings)), make(map[string]bool, len(item.ContextBindings))
		for _, b := range item.ContextBindings {
			if b.ID = NormalizeSubAgentID(b.ID); b.ID == "" || seenB[b.ID] {
				continue
			}
			b.Name, b.Purpose, b.Content = firstNonEmpty(b.Name, b.ID), firstNonEmpty(b.Purpose, "apply user-authored Agent context"), strings.TrimSpace(b.Content)
			b.Slot = firstNonEmpty(allowedString(strings.TrimSpace(b.Slot), AgentContextSlotSession, AgentContextSlotTurn), AgentContextSlotStable)
			b.HardLimitBytes = resolveInt(&b.HardLimitBytes, 256<<10, 1, MaxAgentContextFragmentBytes)
			if len(b.Content) > b.HardLimitBytes && len(b.Content) <= MaxAgentContextFragmentBytes {
				b.HardLimitBytes = len(b.Content)
			}
			seenB[b.ID], bindings = true, append(bindings, b)
		}
		item.ContextBindings, seen[item.ID] = bindings, true
		item.Delegation = AgentDelegationPolicy{
			firstNonEmpty(allowedString(strings.TrimSpace(item.Delegation.Mode), AgentDelegationSelected, AgentDelegationDisabled), AgentDelegationCompatible),
			normalizedUniqueStrings(item.Delegation.AgentIDs, NormalizeSubAgentID),
		}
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
	if id = NormalizeCustomAgentID(id); cfg != nil && id != "" {
		if item, ok := findByID(cfg.CustomAgents, id, func(a CustomAgentConfig) string { return a.ID }); ok && (includeDisabled || boolValue(item.Enabled, true)) && strings.TrimSpace(item.Name) != "" && CustomAgentRuntimeKind(item) != "" {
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
func applyCustomAgent(cfg *Config, runtimeKind, id string, includeDisabled bool) error {
	if id = NormalizeCustomAgentID(id); id == "" {
		if cfg != nil {
			cfg.ActiveCustomAgentID = ""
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

func ApplyCustomAgentDefinition(cfg *Config, runtimeKind string, item CustomAgentConfig, includeDisabled bool) error {
	if cfg == nil {
		return errors.New("runtime config is nil")
	}
	sanitized := SanitizeCustomAgents([]CustomAgentConfig{item})
	if len(sanitized) != 1 || sanitized[0].Name == "" || (!includeDisabled && !boolValue(sanitized[0].Enabled, true)) {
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
		tools = mergeBoolMap(tools, AgentToolOverride{AgentToolDelegation: false}, nil)
	}
	cfg.AgentTools.setActiveSlot(runtimeKind, tools)
	cfg.AgentPrompts.setActiveSlot(runtimeKind, AgentPromptOverride{FlowPrompt: item.Instructions})
	cfg.AgentContexts.setActiveSlot(runtimeKind, item.RuntimeContext)
	if runtimeKind == AgentKindImage && item.ImageAPIProfileID != "" {
		cfg.DefaultImageAPIProfileID = item.ImageAPIProfileID
	}
	cfg.CustomAgents, cfg.ActiveCustomAgentID = upsertByID(slices.Clone(cfg.CustomAgents), item, func(a CustomAgentConfig) string { return a.ID }, nil), item.ID
	return nil
}

func resolveAgentDefinitions(agents []CustomAgentConfig) map[string]ResolvedAgentDefinition {
	resolved := make(map[string]ResolvedAgentDefinition, len(agents)+len(agentContractRegistry))
	for _, c := range agentContractRegistry {
		resolved[c.RuntimeKind] = ResolvedAgentDefinition{
			ID: c.RuntimeKind, Contract: c.ID, RuntimeKind: c.RuntimeKind,
			SkillPolicy: AgentSkillPolicy{Mode: AgentSkillPolicyManaged}, Delegation: AgentDelegationPolicy{Mode: AgentDelegationCompatible},
		}
	}
	for _, item := range SanitizeCustomAgents(agents) {
		if item.Name == "" || !boolValue(item.Enabled, true) {
			continue
		}
		encoded, _ := json.Marshal(item)
		digest := sha256.Sum256(encoded)
		resolved[item.ID] = ResolvedAgentDefinition{
			item.ID, item.Name, item.Contract, CustomAgentRuntimeKind(item), hex.EncodeToString(digest[:]),
			item.Instructions, maps.Clone(item.ToolGuidance), item.SkillPolicy, slices.Clone(item.ContextBindings), item.Delegation,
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

func overrideTrim(dst *string, src string) {
	if src != "" {
		*dst = strings.TrimSpace(src)
	}
}
func overrideTrimFields(dst, src any, fields ...string) {
	dv, sv := reflect.ValueOf(dst).Elem(), reflect.ValueOf(src)
	for _, name := range fields {
		if v := sv.FieldByName(name).String(); v != "" {
			dv.FieldByName(name).SetString(strings.TrimSpace(v))
		}
	}
}
func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	return new(*p)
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
				k = normalize(k)
			}
			if k != "" || normalize == nil {
				out[k] = v
			}
		}
	}
	return out
}
func mergeNamedSlice[T any](parent, child []T, idOf func(T) string, merge func(T, T) T, keepEmpty func(T) bool) []T {
	if len(child) == 0 {
		return parent
	}
	out, index := make([]T, 0, len(parent)+len(child)), make(map[string]int, len(parent)+len(child))
	for step, list := range [2][]T{parent, child} {
		for _, item := range list {
			id := idOf(item)
			if id == "" {
				if step == 1 && keepEmpty != nil && keepEmpty(item) {
					out = append(out, item)
				}
				continue
			}
			setStrField(&item, "ID", id)
			if i, ok := index[id]; ok && step == 1 {
				out[i] = merge(out[i], item)
				continue
			}
			index[id], out = len(out), append(out, item)
		}
	}
	return out
}
func findByID[T any](items []T, id string, idOf func(T) string) (zero T, ok bool) {
	if i := slices.IndexFunc(items, func(item T) bool { return idOf(item) == id }); i >= 0 {
		return items[i], true
	}
	return zero, false
}
func upsertByID[T any](items []T, next T, idOf func(T) string, merge func(T, T) T) []T {
	if i := slices.IndexFunc(items, func(cur T) bool { return idOf(cur) == idOf(next) }); i >= 0 {
		if merge != nil {
			next = merge(items[i], next)
		}
		items[i] = next
		return items
	}
	return append(items, next)
}
func sanitizeTrimmedStringMap(values map[string]string, dropEmptyValue bool) (out map[string]string) {
	for k, v := range values {
		if k, v = strings.TrimSpace(k), strings.TrimSpace(v); k != "" && (!dropEmptyValue || v != "") {
			if out == nil {
				out = make(map[string]string, len(values))
			}
			out[k] = v
		}
	}
	return out
}
func normalizedUniqueStrings(values []string, normalize func(string) string) (out []string) {
	for _, v := range values {
		if v = normalize(v); v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}
