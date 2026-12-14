package compaction

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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

// Result is the product response to an explicit Compaction command.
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
	return config.AgentPromptSourceSettings{
		General:          compactionPromptSourceList(config.AgentKindGeneral),
		IDE:              compactionPromptSourceList(config.AgentKindIDE),
		InteractiveStory: compactionPromptSourceList(config.AgentKindInteractiveStory),
		VersionSummary:   compactionPromptSourceList(config.AgentKindVersionSummary),
		ToolAgent:        compactionPromptSourceList(config.AgentKindToolAgent),
		Image:            compactionPromptSourceList(config.AgentKindImage),
	}
}

func compactionPromptSourceList(agentKind string) config.AgentPromptSourceList {
	return config.AgentPromptSourceList{Sources: []config.AgentPromptSource{
		{ID: "runtime_contract", Title: "Checkpoint Runtime Contract", Source: "Denova runtime", Content: compactionRuntimeContract},
		{ID: "checkpoint_schema", Title: "Checkpoint Output Schema", Source: "Denova runtime", Content: strings.TrimSpace(agentcontext.CompactionCheckpointSchema())},
		{ID: "domain_rules", Title: "Agent Domain Rules", Source: "Denova runtime", Content: compactionDomainRequirements(agentKind)},
	}}
}

func compactionDomainRequirements(agentKind string) string {
	if agentKind == config.AgentKindInteractiveStory {
		return "Game-mode requirements: preserve event order and causality, source turn IDs, Actor State changes, Lore sources, branch-plan status, relationships, quests, foreshadowing, secrets, dangers, and countdowns. Treat current Actor State, Lore, and the branch plan as deterministic sources rather than inventing replacements."
	}
	return "Workspace/writing requirements: preserve the user's objective and constraints, current draft or implementation state, file/artifact references, decisions and rationale, verified results, rejected approaches, unresolved risks, and dependency-ordered next actions."
}

func EstimateProjectionReserves(cfg *config.Config, agentKind string, expectedOutputChars int) (completionTokens, toolResultTokens int) {
	return EstimateProjectionReservesForModel(cfg, agentKind, expectedOutputChars, config.ResolveAgentModel(cfg, agentKind).ContextWindowTokens)
}

func EstimateProjectionReservesForModel(cfg *config.Config, agentKind string, expectedOutputChars, window int) (completionTokens, toolResultTokens int) {
	completionTokens = expectedOutputChars
	if completionTokens <= 0 {
		completionTokens = max(2048, window/50)
	} else {
		completionTokens += max(1024, expectedOutputChars/4)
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
	delegate          publiccompaction.CompactionManager
	toolContextPolicy toolresult.ContextPolicy
	identity          agentschema.CapabilityIdentity
	initializeOnce    sync.Once
	initializeErr     error
}

func (m *denovaManager) InitializeDefinition(ctx context.Context) error {
	if m == nil || m.delegate == nil {
		return errors.New("Denova Compaction manager delegate is required")
	}
	m.initializeOnce.Do(func() {
		if init, ok := m.delegate.(agent.DefinitionInitializer); ok {
			if err := init.InitializeDefinition(ctx); err != nil {
				m.initializeErr = fmt.Errorf("initialize delegate: %w", err)
				return
			}
		}
		encoded, _ := json.Marshal(struct {
			Delegate    agentschema.CapabilityIdentity
			ToolContext toolresult.ContextPolicy
		}{m.delegate.Identity(), m.toolContextPolicy})
		digest := sha256.Sum256(encoded)
		m.identity = agentschema.CapabilityIdentity{Kind: "denova.compaction.manager", Version: 1, ConfigHash: hex.EncodeToString(digest[:])}
	})
	return m.initializeErr
}

func (m *denovaManager) Identity() agentschema.CapabilityIdentity {
	if m.InitializeDefinition(context.Background()) != nil {
		return agentschema.CapabilityIdentity{}
	}
	return m.identity
}

func (m *denovaManager) SummaryLimitBytes() int {
	if m.InitializeDefinition(context.Background()) != nil {
		return 0
	}
	return m.delegate.SummaryLimitBytes()
}

func (m *denovaManager) Plan(ctx context.Context, req publiccompaction.CompactionPlanRequest) (publiccompaction.CompactionPlan, error) {
	if err := m.InitializeDefinition(ctx); err != nil {
		return publiccompaction.CompactionPlan{}, err
	}
	return m.delegate.Plan(ctx, req)
}

func (m *denovaManager) Compact(ctx context.Context, req publiccompaction.CompactionCompactRequest) (publiccompaction.CompactionCheckpoint, error) {
	if err := m.InitializeDefinition(ctx); err != nil {
		return publiccompaction.CompactionCheckpoint{}, err
	}
	req.Messages = toolresult.ApplyContextPolicy(req.Messages, m.toolContextPolicy)
	return m.delegate.Compact(ctx, req)
}

func NewAgentManager(cfg *config.Config, agentKind string) (publiccompaction.CompactionManager, error) {
	return NewAgentManagerForModel(cfg, agentKind, config.ResolveAgentModel(cfg, agentKind).ContextWindowTokens)
}

func NewAgentManagerForModel(cfg *config.Config, policyKind string, contextWindowTokens int) (publiccompaction.CompactionManager, error) {
	if contextWindowTokens <= 0 {
		return nil, errors.New("Denova Compaction context window must be positive")
	}
	settings := config.ResolveAgentContext(cfg, policyKind)
	hardLimit := settings.MaxProviderInputBytes
	summaryLimit := min(settings.MaxFragmentBytes, settings.MaxTotalInjectedBytes, settings.MaxProviderInputBytes)
	if !settings.CompactionEnabled {
		return publiccompaction.Disabled(hardLimit, summaryLimit), nil
	}
	completionReserve, toolReserve := EstimateProjectionReservesForModel(cfg, policyKind, 0, contextWindowTokens)
	trigger := int(float64(contextWindowTokens*4) * settings.CompactionThreshold)
	if trigger <= 0 || trigger >= hardLimit {
		trigger = int(float64(hardLimit) * settings.CompactionThreshold)
	}
	manager := publiccompaction.Standard(publiccompaction.StandardConfig{
		Prompt: compactionDomainRequirements(policyKind) + "\n" + agentcontext.CompactionCheckpointSchema() + "\n" + settings.CheckpointGuidance,
		Execution: modelio.ModelExecutionPolicy(cfg), TriggerBytes: trigger, HardLimitBytes: hardLimit,
		SummaryLimitBytes: summaryLimit, ContextWindowTokens: contextWindowTokens, ReservedTokens: completionReserve + toolReserve,
		TriggerRatio: settings.CompactionThreshold, RecoveryBand: config.DefaultContextCompactionRecoveryBand,
		MinimumChangeTokens: max(256, contextWindowTokens/100),
	})
	if manager == nil {
		return nil, nil
	}
	return &denovaManager{delegate: manager, toolContextPolicy: toolresult.ResolveContextPolicy(cfg, policyKind)}, nil
}

func NewElisionPolicyForModel(cfg *config.Config, policyKind string, contextWindowTokens int) *sdkcontext.ElisionPolicy {
	if contextWindowTokens <= 0 || !config.ResolveAgentContext(cfg, policyKind).CompactionEnabled {
		return nil
	}
	completionReserve, toolReserve := EstimateProjectionReservesForModel(cfg, policyKind, 0, contextWindowTokens)
	return &sdkcontext.ElisionPolicy{
		ContextWindowTokens: contextWindowTokens, ReservedTokens: completionReserve + toolReserve,
		TriggerRatio: config.ResolveAgentContext(cfg, policyKind).CompactionThreshold * (.60 / .85),
	}
}

var _ publiccompaction.CompactionManager = (*denovaManager)(nil)
var _ agent.DefinitionInitializer = (*denovaManager)(nil)
