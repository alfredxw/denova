// Package agentprofile projects an active user-owned Agent definition onto runtime capabilities.
package agentprofile

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"denova/config"

	agentcontext "github.com/alfredxw/denova/agent/context"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

const generalPurposeAgentID = "general-purpose"

func ContextSource(cfg *config.Config, runtimeKind string) agentcontext.ContextSource {
	def, ok := activeDefinition(cfg, runtimeKind)
	if !ok || len(def.ContextBindings) == 0 {
		return nil
	}
	fragments := make([]agentschema.ContextFragment, 0, len(def.ContextBindings))
	for _, b := range def.ContextBindings {
		if strings.TrimSpace(b.Content) == "" {
			continue
		}
		f := agentschema.ContextFragment{
			Source: "Custom Agent", Purpose: b.Purpose, Resource: fmt.Sprintf("agent://%s/context/%s", def.ID, b.ID),
			Revision:  identity("denova.custom_agent.context.fragment", b).ConfigHash,
			Rendering: agentschema.ContextRenderAttributed, Content: b.Content, HardLimit: b.HardLimitBytes,
		}
		switch b.Slot {
		case config.AgentContextSlotSession:
			f.Stability, f.Placement, f.StateID = agentschema.ContextSessionState, agentschema.ContextStateMessage, "custom-agent:"+def.ID+":"+b.ID
		case config.AgentContextSlotTurn:
			f.Stability, f.Placement = agentschema.ContextTurn, agentschema.ContextFinalUserPrefix
		default:
			f.Stability, f.Placement, f.Role = agentschema.ContextStablePrefix, agentschema.ContextLeadingMessage, agentschema.System
		}
		fragments = append(fragments, f)
	}
	if len(fragments) == 0 {
		return nil
	}
	return staticContextSource{
		identity: identity("denova.custom_agent.context", struct {
			ID       string
			Bindings []config.AgentContextBinding
		}{def.ID, def.ContextBindings}),
		fragments: fragments,
	}
}

func ApplyToolGuidance(ctx context.Context, cfg *config.Config, runtimeKind string, defs []agenttool.ToolDefinition) ([]agenttool.ToolDefinition, error) {
	profile, ok := activeDefinition(cfg, runtimeKind)
	if !ok || len(profile.ToolGuidance) == 0 {
		return append([]agenttool.ToolDefinition(nil), defs...), nil
	}
	limit := config.ResolveAgentContext(cfg, runtimeKind).MaxFragmentBytes
	out := append([]agenttool.ToolDefinition(nil), defs...)
	for i, d := range defs {
		if d.Tool == nil {
			continue
		}
		info, err := d.Tool.Info(ctx)
		if err != nil {
			return nil, fmt.Errorf("read tool description for custom Agent %s: %w", profile.ID, err)
		}
		if info == nil {
			continue
		}
		if g := strings.TrimSpace(profile.ToolGuidance[info.Name]); g != "" {
			if len(g) > limit {
				return nil, fmt.Errorf("custom Agent %s tool guidance for %s exceeds %d-byte context limit", profile.ID, info.Name, limit)
			}
			out[i].Tool = describedTool{Tool: d.Tool, guidance: g}
		}
	}
	return out, nil
}

func FilterSubAgents(cfg *config.Config, runtimeKind string, values []config.SubAgentConfig) []config.SubAgentConfig {
	profile, ok := activeDefinition(cfg, runtimeKind)
	if !ok || profile.Delegation.Mode == config.AgentDelegationCompatible {
		return append([]config.SubAgentConfig(nil), values...)
	}
	if profile.Delegation.Mode == config.AgentDelegationDisabled {
		return nil
	}
	out := make([]config.SubAgentConfig, 0, len(values))
	for _, v := range values {
		if slices.Contains(profile.Delegation.AgentIDs, config.NormalizeSubAgentID(v.ID)) {
			out = append(out, v)
		}
	}
	return out
}

func IncludeGeneralSubAgent(cfg *config.Config, runtimeKind string, configured bool) bool {
	profile, ok := activeDefinition(cfg, runtimeKind)
	if !ok || profile.Delegation.Mode == config.AgentDelegationCompatible {
		return configured
	}
	return profile.Delegation.Mode != config.AgentDelegationDisabled && slices.Contains(profile.Delegation.AgentIDs, generalPurposeAgentID)
}

func activeDefinition(cfg *config.Config, runtimeKind string) (config.CustomAgentConfig, bool) {
	def, ok := config.FindActiveCustomAgent(cfg)
	return def, ok && config.CustomAgentRuntimeKind(def) == strings.TrimSpace(runtimeKind)
}

type describedTool struct {
	agenttool.Tool
	guidance string
}

func (t describedTool) Info(ctx context.Context) (*agentschema.ToolInfo, error) {
	info, err := t.Tool.Info(ctx)
	if err != nil || info == nil {
		return info, err
	}
	cloned := *info
	if canonical := strings.TrimSpace(info.Desc); canonical == "" {
		cloned.Desc = "Agent-specific guidance:\n" + t.guidance
	} else {
		cloned.Desc = canonical + "\n\nAgent-specific guidance:\n" + t.guidance
	}
	return &cloned, nil
}

type staticContextSource struct {
	identity  agentschema.CapabilityIdentity
	fragments []agentschema.ContextFragment
}

func (s staticContextSource) Identity() agentschema.CapabilityIdentity { return s.identity }
func (s staticContextSource) Materialize(context.Context, agentcontext.ContextRequest) ([]agentschema.ContextFragment, error) {
	return append([]agentschema.ContextFragment(nil), s.fragments...), nil
}

func identity(kind string, cfg any) agentschema.CapabilityIdentity {
	encoded, _ := json.Marshal(cfg)
	digest := sha256.Sum256(encoded)
	return agentschema.CapabilityIdentity{Kind: kind, Version: 1, ConfigHash: hex.EncodeToString(digest[:])}
}
