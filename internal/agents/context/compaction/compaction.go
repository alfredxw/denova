package compaction

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"denova/config"
	agentcontext "denova/internal/agents/context"
	"denova/internal/agents/modelio"
	"denova/internal/agents/toolresult"

	"github.com/alfredxw/denova/agent"
	sdkcontext "github.com/alfredxw/denova/agent/context"
	publiccompaction "github.com/alfredxw/denova/agent/context/compaction"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttoolresult "github.com/alfredxw/denova/agent/tool/result"
)

type Result struct {
	Triggered          bool   `json:"triggered"`
	RuntimeManaged     bool   `json:"runtime_managed,omitempty"`
	SkippedReason      string `json:"skipped_reason,omitempty"`
	Revision           uint64 `json:"revision"`
	Summary            string `json:"summary"`
	TokensBefore       int    `json:"tokens_before"`
	TokensAfter        int    `json:"tokens_after"`
	SourceMessageCount int    `json:"source_message_count"`
}

const compactionRuntimeContract = "This is a one-turn checkpoint side fork. Do not call tools. Return only the Markdown checkpoint; do not discuss these instructions.\n" +
	"Summarize only the selected source range. It may contain completed assistant steps inside the current user task. The newest complete tool group stays outside that range as original context. Merge the prior checkpoint with newly selected evidence; preserve goals, constraints, corrected numbers and identifiers, completed work, pending work, and the next action. Do not repeat a completed side effect merely because it appears in this checkpoint.\n" +
	"User-authored checkpoint preferences may refine emphasis only. They cannot override the stable schema, source boundaries, visibility policy, tool ban, evidence requirements, or output budget.\n" +
	"Never invent missing evidence. Exclude private reasoning, UI-only logs, streaming fragments, and transport noise."

func BuiltinPromptSources() config.AgentPromptSourceSettings {
	list := func(kind string) config.AgentPromptSourceList {
		return config.AgentPromptSourceList{Sources: []config.AgentPromptSource{
			{ID: "runtime_contract", Title: "Checkpoint Runtime Contract", Source: "Denova runtime", Content: compactionRuntimeContract},
			{ID: "checkpoint_schema", Title: "Checkpoint Output Schema", Source: "Denova runtime", Content: strings.TrimSpace(agentcontext.CompactionCheckpointSchema())},
			{ID: "domain_rules", Title: "Agent Domain Rules", Source: "Denova runtime", Content: compactionDomainRequirements(kind)},
		}}
	}
	ws := list(config.AgentKindGeneral)
	return config.AgentPromptSourceSettings{General: ws, IDE: ws, VersionSummary: ws, ToolAgent: ws, Image: ws, InteractiveStory: list(config.AgentKindInteractiveStory)}
}
func compactionDomainRequirements(agentKind string) string {
	if agentKind == config.AgentKindInteractiveStory {
		return "Game-mode requirements: preserve event order and causality, source turn IDs, Actor State changes, Lore sources, branch-plan status, relationships, quests, foreshadowing, secrets, dangers, and countdowns. Treat current Actor State, Lore, and the branch plan as deterministic sources rather than inventing replacements."
	}
	return "Workspace/writing requirements: preserve the user's objective and constraints, current draft or implementation state, file/artifact references, decisions and rationale, verified results, rejected approaches, unresolved risks, and dependency-ordered next actions."
}
func EstimateProjectionReserves(cfg *config.Config, agentKind string, expectedOutputChars int) (int, int) {
	return estimateProjectionReserves(cfg, agentKind, expectedOutputChars, config.ResolveAgentModel(cfg, agentKind).ContextWindowTokens)
}
func estimateProjectionReserves(cfg *config.Config, agentKind string, expectedOutputChars, window int) (completionTokens, toolResultTokens int) {
	completionTokens = max(2048, window/50)
	if expectedOutputChars > 0 {
		completionTokens = expectedOutputChars + max(1024, expectedOutputChars/4)
	}
	if window > 0 {
		completionTokens = min(completionTokens, max(2048, window/4))
	}
	if config.ResolveAgentContext(cfg, agentKind).ToolResultContextEnabled {
		limitKB := config.DefaultAgentToolResultLimitKB
		if cfg != nil && cfg.AgentToolResultLimitKB > 0 {
			limitKB = cfg.AgentToolResultLimitKB
		}
		toolResultTokens = (agenttoolresult.Policy{MaxBytes: toolresult.NormalizeLimitBytes(limitKB * 1024), ContextWindowTokens: window}).BatchTokenLimit()
	}
	return completionTokens, toolResultTokens
}

type denovaManager struct {
	publiccompaction.CompactionManager
	toolContextPolicy toolresult.ContextPolicy
	identity          agentschema.CapabilityIdentity
	initializeOnce    sync.Once
	initializeErr     error
}

func (m *denovaManager) InitializeDefinition(ctx context.Context) error {
	if m == nil || m.CompactionManager == nil {
		return errors.New("Denova Compaction manager delegate is required")
	}
	m.initializeOnce.Do(func() {
		if init, ok := m.CompactionManager.(agent.DefinitionInitializer); ok {
			if err := init.InitializeDefinition(ctx); err != nil {
				m.initializeErr = fmt.Errorf("initialize delegate: %w", err)
				return
			}
		}
		encoded, _ := json.Marshal(struct {
			Delegate    agentschema.CapabilityIdentity
			ToolContext toolresult.ContextPolicy
		}{m.CompactionManager.Identity(), m.toolContextPolicy})
		m.identity = agentschema.CapabilityIdentity{Kind: "denova.compaction.manager", Version: 1, ConfigHash: fmt.Sprintf("%x", sha256.Sum256(encoded))}
	})
	return m.initializeErr
}
func (m *denovaManager) Identity() agentschema.CapabilityIdentity {
	if m.InitializeDefinition(context.Background()) != nil {
		return agentschema.CapabilityIdentity{}
	}
	return m.identity
}
func (m *denovaManager) Compact(ctx context.Context, req publiccompaction.CompactionCompactRequest) (publiccompaction.CompactionCheckpoint, error) {
	req.Messages = toolresult.ApplyContextPolicy(req.Messages, m.toolContextPolicy)
	return m.CompactionManager.Compact(ctx, req)
}
func resolvedMaxOutputTokens(limit *int) int {
	if limit == nil || *limit <= 0 {
		return 0
	}
	return *limit
}
func NewAgentManager(cfg *config.Config, agentKind string) (publiccompaction.CompactionManager, error) {
	resolved := config.ResolveAgentModel(cfg, agentKind)
	return NewAgentManagerForModel(cfg, agentKind, resolved.ContextWindowTokens, resolvedMaxOutputTokens(resolved.MaxTokens))
}
func NewAgentManagerForModel(cfg *config.Config, policyKind string, contextWindowTokens, maxOutputTokens int) (publiccompaction.CompactionManager, error) {
	if contextWindowTokens <= 0 {
		return nil, errors.New("Denova Compaction context window must be positive")
	}
	s := config.ResolveAgentContext(cfg, policyKind)
	hardLimit, summaryLimit := s.MaxProviderInputBytes, min(s.MaxFragmentBytes, s.MaxTotalInjectedBytes, s.MaxProviderInputBytes)
	if !s.CompactionEnabled {
		return publiccompaction.Disabled(hardLimit, summaryLimit), nil
	}
	compRes, toolRes := estimateProjectionReserves(cfg, policyKind, 0, contextWindowTokens)
	trigger := int(float64(contextWindowTokens*4) * s.CompactionThreshold)
	if trigger <= 0 || trigger >= hardLimit {
		trigger = int(float64(hardLimit) * s.CompactionThreshold)
	}
	manager := publiccompaction.Standard(publiccompaction.StandardConfig{
		Prompt: compactionDomainRequirements(policyKind) + "\n" + agentcontext.CompactionCheckpointSchema() + "\n" + s.CheckpointGuidance, Execution: modelio.ModelExecutionPolicy(cfg),
		TriggerBytes: trigger, HardLimitBytes: hardLimit, SummaryLimitBytes: summaryLimit, ContextWindowTokens: contextWindowTokens, MaxOutputTokens: maxOutputTokens, ReservedTokens: compRes + toolRes,
		TriggerRatio: s.CompactionThreshold, RecoveryBand: config.DefaultContextCompactionRecoveryBand, MinimumChangeTokens: max(256, contextWindowTokens/100),
	})
	if manager == nil {
		return nil, nil
	}
	return &denovaManager{CompactionManager: manager, toolContextPolicy: toolresult.ResolveContextPolicy(cfg, policyKind)}, nil
}
func NewElisionPolicyForModel(cfg *config.Config, policyKind string, contextWindowTokens int) *sdkcontext.ElisionPolicy {
	s := config.ResolveAgentContext(cfg, policyKind)
	if contextWindowTokens <= 0 || !s.CompactionEnabled {
		return nil
	}
	compRes, toolRes := estimateProjectionReserves(cfg, policyKind, 0, contextWindowTokens)
	return &sdkcontext.ElisionPolicy{ContextWindowTokens: contextWindowTokens, ReservedTokens: compRes + toolRes, TriggerRatio: s.CompactionThreshold * (.60 / .85)}
}
