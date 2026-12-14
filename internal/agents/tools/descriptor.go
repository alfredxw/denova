package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"denova/config"
	agenttool "denova/internal/agents/tool"

	agentschema "github.com/alfredxw/denova/agent/schema"
	sdktool "github.com/alfredxw/denova/agent/tool"
)

const (
	defaultToolResultMaxBytes = config.DefaultAgentToolResultLimitKB * 1024
	ToolSourceLore            = agenttool.ToolSourceLore
	ToolSourceHistory         = sdktool.ToolSourceHistory
	ToolSourceWeb             = sdktool.ToolSourceWeb
	ToolSourceImage           = sdktool.ToolSourceImage
)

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
		}
		if !entry.Allowed || entry.Availability == config.AgentToolAvailabilityUnavailable {
			return fmt.Errorf("tool capability %q at index %d was assembled while disabled by the selected Agent manifest", cap, i)
		}
		info, err := def.Tool.Info(ctx)
		if err != nil {
			return fmt.Errorf("read tool capability %q at index %d: %w", cap, i, err)
		}
		if info == nil || !slices.ContainsFunc(entry.ToolNames, func(n string) bool { return normalizeToolName(n) == normalizeToolName(info.Name) }) {
			name := ""
			if info != nil {
				name = info.Name
			}
			return fmt.Errorf("tool capability %q assembled undeclared tool name %q; declared names are %v", cap, name, entry.ToolNames)
		}
		norm := normalizeToolName(info.Name)
		var expected config.AgentToolDescriptorSummary
		declared := false
		for cand, sum := range entry.ToolDescriptors {
			if normalizeToolName(cand) == norm {
				expected, declared = sum, true
				break
			}
		}
		if !declared {
			return fmt.Errorf("tool capability %q has no generated descriptor for declared tool %q", cap, info.Name)
		}
		if summary, err := config.SummarizeAgentToolDescriptor(def.Descriptor); err != nil {
			return fmt.Errorf("summarize tool %q capability %q: %w", info.Name, cap, err)
		} else if summary != expected {
			return fmt.Errorf("tool %q capability %q descriptor drift: runtime=%+v catalog=%+v", info.Name, cap, summary, expected)
		}
	}
	return nil
}

// ManifestValidator returns an identified validation seam for late-bound Toolsets.
func ManifestValidator(manifest []config.ResolvedAgentToolCapability) (agentschema.CapabilityIdentity, func(context.Context, []sdktool.ToolDefinition) error, error) {
	type idEntry struct {
		Capability      string                                       `json:"capability"`
		ToolNames       []string                                     `json:"tool_names"`
		Allowed         bool                                         `json:"allowed"`
		Availability    config.AgentToolAvailability                 `json:"availability"`
		ToolDescriptors map[string]config.AgentToolDescriptorSummary `json:"tool_descriptors"`
	}
	cloned, projected := make([]config.ResolvedAgentToolCapability, len(manifest)), make([]idEntry, len(manifest))
	for i, e := range manifest {
		e.ToolNames, e.ToolDescriptors = append([]string(nil), e.ToolNames...), maps.Clone(e.ToolDescriptors)
		cloned[i] = e
		projected[i] = idEntry{e.Capability, e.ToolNames, e.Allowed, e.Availability, e.ToolDescriptors}
	}
	encoded, err := json.Marshal(projected)
	if err != nil {
		return agentschema.CapabilityIdentity{}, nil, fmt.Errorf("encode tool manifest validator identity: %w", err)
	}
	digest := sha256.Sum256(encoded)
	return agentschema.CapabilityIdentity{Kind: "denova.tools.manifest_validator", Version: 1, ConfigHash: hex.EncodeToString(digest[:])},
		func(ctx context.Context, defs []sdktool.ToolDefinition) error { return ValidateAgainstManifest(ctx, defs, cloned) }, nil
}

func Define(tool sdktool.Tool, d sdktool.ToolDescriptor) (sdktool.ToolDefinition, error) {
	def := sdktool.ToolDefinition{Tool: tool, Descriptor: d}
	return def, def.Validate(context.Background())
}

func BoundedReadDescriptor(source sdktool.ToolSource, capability string) sdktool.ToolDescriptor {
	return BoundedRecoverableReadDescriptor(source, capability, "")
}

func BoundedRecoverableReadDescriptor(source sdktool.ToolSource, capability string, recovery agentschema.ToolResultRecoveryKind) sdktool.ToolDescriptor {
	pres := sdktool.ToolPresentationGeneric
	if source == ToolSourceWeb {
		pres = sdktool.ToolPresentationWeb
	}
	return sdktool.ToolDescriptor{
		Source: source, Capability: capability, Execution: sdktool.ToolExecutionParallelRead,
		MutationScope: sdktool.ToolMutationNone, PostCheck: sdktool.ToolPostCheckNone,
		Recovery: sdktool.ToolRecoveryReadOnly, ResultRecoveryKind: recovery,
		ResultProjection: agentschema.ToolResultBoundedModelContext, ResultRetention: agentschema.ToolResultDeferred,
		Steering: sdktool.SteeringFinishCurrent, MaxResultBytes: defaultToolResultMaxBytes,
		Presentation: sdktool.UniformToolPresentation(pres),
	}
}

func WorkspaceWriteDescriptor(source sdktool.ToolSource, capability string, recovery sdktool.ToolRecoveryClass) sdktool.ToolDescriptor {
	pres := sdktool.ToolPresentationFile
	if source == ToolSourceImage {
		pres = sdktool.ToolPresentationImage
	}
	return sdktool.ToolDescriptor{
		Source: source, Capability: capability, Execution: sdktool.ToolExecutionWorkspaceExclusive,
		MutationScope: sdktool.ToolMutationWorkspace, PostCheck: sdktool.ToolPostCheckWorkspaceChange,
		Recovery: recovery, ResultProjection: agentschema.ToolResultBoundedModelContext,
		ResultRetention: agentschema.ToolResultProtected, Steering: sdktool.SteeringFinishCurrent,
		MaxResultBytes: defaultToolResultMaxBytes, Presentation: sdktool.UniformToolPresentation(pres),
	}
}

func interactiveStoryWorkflowDescriptor() sdktool.ToolDescriptor {
	return sdktool.ToolDescriptor{
		Source: ToolSourceHistory, Execution: sdktool.ToolExecutionSessionExclusive,
		MutationScope: sdktool.ToolMutationSession, PostCheck: sdktool.ToolPostCheckSessionState,
		Recovery: sdktool.ToolRecoveryReconcilable, ResultProjection: agentschema.ToolResultBoundedModelContext,
		ResultRetention: agentschema.ToolResultProtected, Steering: sdktool.SteeringFinishCurrent,
		MaxResultBytes: defaultToolResultMaxBytes,
	}
}

func normalizeToolName(name string) string { return strings.ToLower(strings.TrimSpace(name)) }
